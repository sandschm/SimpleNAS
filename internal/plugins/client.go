package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"simplenas/pkg/pluginapi"
)

// Timeouts of the core towards a plugin (docs/architecture.md §7.6).
const (
	handshakeTimeout = 10 * time.Second
	healthTimeout    = 5 * time.Second
	hookTimeout      = 15 * time.Second
	lifecycleTimeout = 30 * time.Minute
)

// Client speaks the plugin protocol over a Unix socket.
type Client struct {
	socket string
	http   *http.Client
}

// NewClient creates a client for the socket path.
func NewClient(socket string) *Client {
	return &Client{socket: socket, http: &http.Client{Transport: unixTransport(socket)}}
}

func unixTransport(socket string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:          4,
		IdleConnTimeout:       60 * time.Second,
		DisableCompression:    true,
		ResponseHeaderTimeout: 0,
	}
}

// ProtocolError is a non-2xx answer from a plugin.
type ProtocolError struct {
	Status int
	Body   pluginapi.ErrorBody
}

func (e *ProtocolError) Error() string {
	if e.Body.Error != "" {
		if e.Body.Field != "" {
			return fmt.Sprintf("%s: %s", e.Body.Field, e.Body.Error)
		}
		return e.Body.Error
	}
	return fmt.Sprintf("plugin answered status %d", e.Status)
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://plugin"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		pe := &ProtocolError{Status: resp.StatusCode}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&pe.Body)
		return pe
	}
	if out != nil && resp.StatusCode != http.StatusNoContent {
		return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
	}
	return nil
}

// Manifest fetches GET /v1/manifest.
func (c *Client) Manifest(ctx context.Context) (*pluginapi.Manifest, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	var m pluginapi.Manifest
	if err := c.do(ctx, http.MethodGet, "/v1/manifest", nil, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// Health fetches GET /v1/health.
func (c *Client) Health(ctx context.Context) (pluginapi.Health, error) {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	var h pluginapi.Health
	err := c.do(ctx, http.MethodGet, "/v1/health", nil, &h)
	return h, err
}

// Dashboard fetches the plugin's tile for the overview page.
func (c *Client) Dashboard(ctx context.Context) (pluginapi.DashboardTile, error) {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	var t pluginapi.DashboardTile
	err := c.do(ctx, http.MethodGet, "/v1/dashboard", nil, &t)
	return t, err
}

// PutSettings pushes settings; a 400 comes back as *ProtocolError with Field.
func (c *Client) PutSettings(ctx context.Context, settings map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()
	if settings == nil {
		settings = map[string]any{}
	}
	return c.do(ctx, http.MethodPut, "/v1/settings", settings, nil)
}

// Install calls the install lifecycle hook.
func (c *Client) Install(ctx context.Context) (*pluginapi.LifecycleResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, lifecycleTimeout)
	defer cancel()
	var out pluginapi.LifecycleResponse
	err := c.do(ctx, http.MethodPost, "/v1/lifecycle/install", pluginapi.InstallRequest{}, &out)
	return &out, err
}

// Uninstall calls the uninstall lifecycle hook.
func (c *Client) Uninstall(ctx context.Context, purge bool) (*pluginapi.LifecycleResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, lifecycleTimeout)
	defer cancel()
	var out pluginapi.LifecycleResponse
	err := c.do(ctx, http.MethodPost, "/v1/lifecycle/uninstall", pluginapi.UninstallRequest{Purge: purge}, &out)
	return &out, err
}

// ShareConfig asks for smb.conf lines of one share.
func (c *Client) ShareConfig(ctx context.Context, share pluginapi.ShareInfo, options map[string]any) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()
	if options == nil {
		options = map[string]any{}
	}
	var out pluginapi.ShareConfigResponse
	err := c.do(ctx, http.MethodPost, "/v1/hooks/share-config", pluginapi.ShareConfigRequest{Share: share, Options: options}, &out)
	return out.SMB, err
}

// Event delivers an event.
func (c *Client) Event(ctx context.Context, ev pluginapi.Event) error {
	ctx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()
	return c.do(ctx, http.MethodPost, "/v1/events", ev, nil)
}

// RunJob runs a job synchronously; the caller's ctx carries the timeout.
func (c *Client) RunJob(ctx context.Context, req pluginapi.JobRunRequest) (*pluginapi.JobRunResponse, error) {
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	var out pluginapi.JobRunResponse
	err := c.do(ctx, http.MethodPost, "/v1/jobs/run", req, &out)
	return &out, err
}

// Identity is what the proxy tells the plugin about the caller.
type Identity struct {
	User   string
	Admin  bool
	Groups []string
}

// Proxy returns a reverse proxy that forwards rest (the path below
// /api/v1/plugins/<id>/api) to the plugin's /v1/api/<rest>, stripping
// cookies and authorization and attaching the identity headers.
func (c *Client) Proxy(identity Identity, rest string) http.Handler {
	target := &url.URL{Scheme: "http", Host: "plugin"}
	rp := &httputil.ReverseProxy{
		Transport: c.http.Transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = "/v1/api/" + strings.TrimPrefix(rest, "/")
			pr.Out.URL.RawPath = ""
			pr.Out.Host = "plugin"
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("X-CSRF-Token")
			for _, h := range []string{pluginapi.HeaderUser, pluginapi.HeaderAdmin, pluginapi.HeaderGroups} {
				pr.Out.Header.Del(h)
			}
			pr.Out.Header.Set(pluginapi.HeaderUser, identity.User)
			pr.Out.Header.Set(pluginapi.HeaderAdmin, fmt.Sprint(identity.Admin))
			if len(identity.Groups) > 0 {
				pr.Out.Header.Set(pluginapi.HeaderGroups, strings.Join(identity.Groups, ","))
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(pluginapi.ErrorBody{Error: "plugin not reachable: " + err.Error(), Code: "plugin_unavailable"})
		},
	}
	return rp
}

// IsUnavailable reports connection-level failures (plugin down).
func IsUnavailable(err error) bool {
	if err == nil {
		return false
	}
	var pe *ProtocolError
	if errors.As(err, &pe) {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "connect:")
}
