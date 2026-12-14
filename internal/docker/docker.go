// Package docker talks to the Docker Engine API over its Unix socket.
package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client is a minimal Docker API client.
type Client struct {
	socket string
	http   *http.Client
	long   *http.Client // no overall timeout: for calls bounded by their context (image prune)
	run    Runner       // executes docker compose; defaultRunner when nil
	// composeDir holds the compose projects deployed from the web UI, one
	// directory per project (deploy.go). Empty: deploying is switched off.
	composeDir string

	updMu    sync.Mutex
	updating map[string]bool // compose projects with an update in progress
}

// New returns a client for the given socket path.
func New(socket string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	return &Client{
		socket: socket, http: &http.Client{Transport: tr, Timeout: 60 * time.Second}, long: &http.Client{Transport: tr},
		run: defaultRunner, updating: map[string]bool{},
	}
}

// APIError is an error answer of the Docker engine.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("docker: %s (%d)", e.Message, e.Status) }

// apiStatus returns the HTTP status of an engine error, 0 for other errors.
func apiStatus(err error) int {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

// Available reports whether the socket exists.
func (c *Client) Available() bool {
	_, err := os.Stat(c.socket)
	return err == nil
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	return c.doWith(ctx, c.http, method, path, body)
}

func (c *Client) doWith(ctx context.Context, hc *http.Client, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("docker: %w", err)
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(b))
		}
		return nil, &APIError{Status: resp.StatusCode, Message: e.Message}
	}
	return resp, nil
}

func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	resp, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(v)
}

// Container is a summarized container.
type Container struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Image   string   `json:"image"`
	State   string   `json:"state"`
	Status  string   `json:"status"`
	Created int64    `json:"created"`
	Ports   []string `json:"ports"`
	Project string   `json:"project,omitempty"`
	Service string   `json:"service,omitempty"`
	// Compose metadata from the container labels; empty for standalone
	// containers and for projects started by older compose versions.
	ConfigFiles []string `json:"config_files,omitempty"`
	WorkingDir  string   `json:"working_dir,omitempty"`
	EnvFiles    []string `json:"env_files,omitempty"`
}

// Compose labels read from containers.
const (
	labelProject     = "com.docker.compose.project"
	labelService     = "com.docker.compose.service"
	labelConfigFiles = "com.docker.compose.project.config_files"
	labelWorkingDir  = "com.docker.compose.project.working_dir"
	labelEnvFiles    = "com.docker.compose.project.environment_file"
)

type apiContainer struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	State   string            `json:"State"`
	Status  string            `json:"Status"`
	Created int64             `json:"Created"`
	Labels  map[string]string `json:"Labels"`
	Ports   []struct {
		IP          string `json:"IP"`
		PrivatePort int    `json:"PrivatePort"`
		PublicPort  int    `json:"PublicPort"`
		Type        string `json:"Type"`
	} `json:"Ports"`
}

// ListContainers returns all containers (running and stopped).
func (c *Client) ListContainers(ctx context.Context) ([]Container, error) {
	var raw []apiContainer
	if err := c.getJSON(ctx, "/containers/json?all=1", &raw); err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(raw))
	for _, r := range raw {
		ct := Container{
			ID: r.ID[:min(12, len(r.ID))], Image: r.Image, State: r.State, Status: r.Status, Created: r.Created,
			Project: r.Labels[labelProject], Service: r.Labels[labelService],
			ConfigFiles: splitPaths(r.Labels[labelConfigFiles]), WorkingDir: strings.TrimSpace(r.Labels[labelWorkingDir]),
			EnvFiles: splitPaths(r.Labels[labelEnvFiles]),
			Ports:    []string{},
		}
		if len(r.Names) > 0 {
			ct.Name = strings.TrimPrefix(r.Names[0], "/")
		}
		seen := map[string]bool{}
		for _, p := range r.Ports {
			var s string
			if p.PublicPort > 0 {
				ip := p.IP
				if ip == "0.0.0.0" || ip == "::" {
					ip = ""
				} else {
					ip += ":"
				}
				s = fmt.Sprintf("%s%d->%d/%s", ip, p.PublicPort, p.PrivatePort, p.Type)
			} else {
				s = fmt.Sprintf("%d/%s", p.PrivatePort, p.Type)
			}
			if !seen[s] {
				seen[s] = true
				ct.Ports = append(ct.Ports, s)
			}
		}
		sort.Strings(ct.Ports)
		out = append(out, ct)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Action starts, stops or restarts a container.
func (c *Client) Action(ctx context.Context, id, action string) error {
	switch action {
	case "start", "stop", "restart", "kill", "pause", "unpause":
	default:
		return fmt.Errorf("unsupported action %q", action)
	}
	resp, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/"+action, nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// Logs returns the last `tail` log lines of a container.
func (c *Client) Logs(ctx context.Context, id string, tail int) (string, error) {
	var inspect struct {
		Config struct {
			Tty bool `json:"Tty"`
		} `json:"Config"`
	}
	if err := c.getJSON(ctx, "/containers/"+url.PathEscape(id)+"/json", &inspect); err != nil {
		return "", err
	}
	if tail <= 0 {
		tail = 200
	}
	resp, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/containers/%s/logs?stdout=1&stderr=1&timestamps=1&tail=%d", url.PathEscape(id), tail), nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	if inspect.Config.Tty {
		return string(data), nil
	}
	return demux(data), nil
}

// demux decodes the Docker multiplexed stream format.
func demux(data []byte) string {
	var out bytes.Buffer
	for len(data) >= 8 {
		size := binary.BigEndian.Uint32(data[4:8])
		data = data[8:]
		if uint32(len(data)) < size {
			out.Write(data)
			break
		}
		out.Write(data[:size])
		data = data[size:]
	}
	return out.String()
}

// Info summarizes the engine.
type Info struct {
	Version           string `json:"version"`
	APIVersion        string `json:"api_version"`
	Containers        int    `json:"containers"`
	ContainersRunning int    `json:"containers_running"`
	Images            int    `json:"images"`
	OperatingSystem   string `json:"operating_system"`
	ComposeVersion    string `json:"compose_version"`
}

// Info returns engine information.
func (c *Client) Info(ctx context.Context) (*Info, error) {
	var raw struct {
		ServerVersion     string `json:"ServerVersion"`
		Containers        int    `json:"Containers"`
		ContainersRunning int    `json:"ContainersRunning"`
		Images            int    `json:"Images"`
		OperatingSystem   string `json:"OperatingSystem"`
	}
	if err := c.getJSON(ctx, "/info", &raw); err != nil {
		return nil, err
	}
	var ver struct {
		APIVersion string `json:"ApiVersion"`
	}
	_ = c.getJSON(ctx, "/version", &ver)
	return &Info{
		Version: raw.ServerVersion, APIVersion: ver.APIVersion, Containers: raw.Containers,
		ContainersRunning: raw.ContainersRunning, Images: raw.Images, OperatingSystem: raw.OperatingSystem,
	}, nil
}

// Project groups compose containers.
type Project struct {
	Name       string      `json:"name"`
	Containers []Container `json:"containers"`
	Running    int         `json:"running"`
	// ConfigFiles, WorkingDir and EnvFiles come from the labels of the
	// project's containers (all containers of a project carry the same
	// values; the first container that has them wins).
	ConfigFiles []string `json:"config_files"`
	WorkingDir  string   `json:"working_dir,omitempty"`
	EnvFiles    []string `json:"env_files,omitempty"`
	// Updatable is true when UpdateProject can run docker compose for the
	// project: it has a name and at least one config file.
	Updatable bool `json:"updatable"`
	// Managed is true for projects deployed from the web UI: their compose
	// file lives in the compose directory and can be edited there
	// (AnnotateProjects sets it).
	Managed bool `json:"managed"`
}

// Projects groups containers by compose project; standalone containers are
// returned under the empty project name.
func Projects(containers []Container) []Project {
	byName := map[string]*Project{}
	for _, ct := range containers {
		p, ok := byName[ct.Project]
		if !ok {
			p = &Project{Name: ct.Project, ConfigFiles: []string{}}
			byName[ct.Project] = p
		}
		p.Containers = append(p.Containers, ct)
		if ct.State == "running" {
			p.Running++
		}
		if len(p.ConfigFiles) == 0 && len(ct.ConfigFiles) > 0 && p.Name != "" {
			p.ConfigFiles = append([]string(nil), ct.ConfigFiles...)
			p.WorkingDir = ct.WorkingDir
			p.EnvFiles = append([]string(nil), ct.EnvFiles...)
		}
	}
	for _, p := range byName {
		p.Updatable = p.Name != "" && len(p.ConfigFiles) > 0
	}
	out := make([]Project, 0, len(byName))
	for _, p := range byName {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Name == "") != (out[j].Name == "") {
			return out[j].Name == ""
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ParsePort is a tiny helper used by the UI handlers.
func ParsePort(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// splitPaths parses a comma-separated label value (compose writes
// config_files and environment_file that way) into trimmed, non-empty,
// de-duplicated paths in their original order.
func splitPaths(label string) []string {
	if strings.TrimSpace(label) == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(label, ",") {
		part = strings.TrimSpace(part)
		if part == "" || seen[part] {
			continue
		}
		seen[part] = true
		out = append(out, part)
	}
	return out
}
