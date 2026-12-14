package pluginsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"simplenas/pkg/pluginapi"
)

// Host is a client for the core API (docs/architecture.md §7.7).
type Host struct {
	client *http.Client
	token  string
}

// NewHost connects to env.CoreSocket with env.Token.
func NewHost(env Env) *Host {
	socket := env.CoreSocket
	return &Host{
		token: env.Token,
		client: &http.Client{
			Timeout: 30 * time.Minute, // package installs take long; callers use ctx for shorter limits
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", socket)
				},
			},
		},
	}
}

// HostError is a non-2xx answer of the core.
type HostError struct {
	Status int
	Body   pluginapi.ErrorBody
}

func (e *HostError) Error() string {
	if e.Body.Error != "" {
		return fmt.Sprintf("core API: %s (%d)", e.Body.Error, e.Status)
	}
	return fmt.Sprintf("core API: status %d", e.Status)
}

func (h *Host) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://core"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		he := &HostError{Status: resp.StatusCode}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&he.Body)
		return he
	}
	if out != nil && resp.StatusCode != http.StatusNoContent {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// Info returns core version, own id and locale.
func (h *Host) Info(ctx context.Context) (*pluginapi.Info, error) {
	var out pluginapi.Info
	return &out, h.do(ctx, http.MethodGet, "/plugin/v1/info", nil, &out)
}

// Shares lists the shares with this plugin's options.
func (h *Host) Shares(ctx context.Context) ([]pluginapi.ShareInfo, error) {
	var out struct {
		Shares []pluginapi.ShareInfo `json:"shares"`
	}
	return out.Shares, h.do(ctx, http.MethodGet, "/plugin/v1/shares", nil, &out)
}

// Mounts lists the mounts.
func (h *Host) Mounts(ctx context.Context) ([]pluginapi.MountInfo, error) {
	var out struct {
		Mounts []pluginapi.MountInfo `json:"mounts"`
	}
	return out.Mounts, h.do(ctx, http.MethodGet, "/plugin/v1/mounts", nil, &out)
}

// ApplyShares asks the core to re-render Samba/NFS (calls the share hooks).
func (h *Host) ApplyShares(ctx context.Context) error {
	return h.do(ctx, http.MethodPost, "/plugin/v1/shares/apply", nil, nil)
}

// Settings returns this plugin's settings in clear text.
func (h *Host) Settings(ctx context.Context) (map[string]any, error) {
	var out struct {
		Settings map[string]any `json:"settings"`
	}
	return out.Settings, h.do(ctx, http.MethodGet, "/plugin/v1/settings", nil, &out)
}

// InstallPackages installs apt packages through the core (recorded for uninstall).
func (h *Host) InstallPackages(ctx context.Context, pkgs ...string) (*pluginapi.PackagesResponse, error) {
	var out pluginapi.PackagesResponse
	return &out, h.do(ctx, http.MethodPost, "/plugin/v1/packages", pluginapi.PackagesRequest{Packages: pkgs}, &out)
}

// WriteUnit writes a systemd unit owned by this plugin and reloads systemd.
func (h *Host) WriteUnit(ctx context.Context, name, content string) error {
	return h.do(ctx, http.MethodPut, "/plugin/v1/units/"+url.PathEscape(name), pluginapi.UnitRequest{Content: content}, nil)
}

// UnitAction runs start|stop|restart|enable|disable|reload on a unit.
func (h *Host) UnitAction(ctx context.Context, name, action string) error {
	return h.do(ctx, http.MethodPost, "/plugin/v1/units/"+url.PathEscape(name)+"/"+url.PathEscape(action), nil, nil)
}

// DeleteUnit removes a unit this plugin wrote.
func (h *Host) DeleteUnit(ctx context.Context, name string) error {
	return h.do(ctx, http.MethodDelete, "/plugin/v1/units/"+url.PathEscape(name), nil, nil)
}

// Schedules lists schedules of this plugin's job kinds.
func (h *Host) Schedules(ctx context.Context) ([]pluginapi.ScheduleInfo, error) {
	var out struct {
		Schedules []pluginapi.ScheduleInfo `json:"schedules"`
	}
	return out.Schedules, h.do(ctx, http.MethodGet, "/plugin/v1/schedules", nil, &out)
}

// CreateSchedule creates a schedule for one of this plugin's job kinds.
func (h *Host) CreateSchedule(ctx context.Context, req pluginapi.ScheduleRequest) (*pluginapi.ScheduleInfo, error) {
	var out pluginapi.ScheduleInfo
	return &out, h.do(ctx, http.MethodPost, "/plugin/v1/schedules", req, &out)
}

// DeleteSchedule deletes one of this plugin's schedules.
func (h *Host) DeleteSchedule(ctx context.Context, id string) error {
	return h.do(ctx, http.MethodDelete, "/plugin/v1/schedules/"+url.PathEscape(id), nil, nil)
}

// Log sends a log line to the core (in addition to stderr).
func (h *Host) Log(ctx context.Context, level, message string) error {
	return h.do(ctx, http.MethodPost, "/plugin/v1/log", pluginapi.LogRequest{Level: level, Message: message}, nil)
}
