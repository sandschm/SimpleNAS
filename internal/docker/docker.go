// Package docker talks to the Docker Engine API over its Unix socket.
package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Client is a minimal Docker API client.
type Client struct {
	socket string
	http   *http.Client
}

// New returns a client for the given socket path.
func New(socket string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	return &Client{socket: socket, http: &http.Client{Transport: tr, Timeout: 60 * time.Second}}
}

// Available reports whether the socket exists.
func (c *Client) Available() bool {
	_, err := os.Stat(c.socket)
	return err == nil
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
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
		return nil, fmt.Errorf("docker: %s (%d)", e.Message, resp.StatusCode)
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
}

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
			Project: r.Labels["com.docker.compose.project"], Service: r.Labels["com.docker.compose.service"],
			Ports: []string{},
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
}

// Projects groups containers by compose project; standalone containers are
// returned under the empty project name.
func Projects(containers []Container) []Project {
	byName := map[string]*Project{}
	for _, ct := range containers {
		p, ok := byName[ct.Project]
		if !ok {
			p = &Project{Name: ct.Project}
			byName[ct.Project] = p
		}
		p.Containers = append(p.Containers, ct)
		if ct.State == "running" {
			p.Running++
		}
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
