package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

const cliUsage = `Usage: simplenas plugin <command>

Commands:
  list                                   installed plugins
  install FILE|URL [--sha256 HEX]        install or update from a package
  enable ID | disable ID | restart ID    lifecycle
  uninstall ID [--purge]                 remove one plugin (purge: settings, data, packages)
  uninstall --all [--purge]              remove every plugin (used by uninstall.sh)

When the daemon is running the CLI talks to it over /run/simplenas/core.sock;
otherwise it operates on the files directly (plugins are started briefly for
their hooks) and enable/disable only take effect at the next daemon start.
`

// CLI implements "simplenas plugin ...". opts builds an offline manager
// when the daemon is not reachable.
func CLI(ctx context.Context, args []string, opts Options, stdout io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stdout, cliUsage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	flags := map[string]string{}
	var positional []string
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "--purge" || a == "--all":
			flags[a] = "true"
		case a == "--sha256" && i+1 < len(rest):
			flags[a] = rest[i+1]
			i++
		case strings.HasPrefix(a, "--"):
			fmt.Fprintf(stdout, "unknown option %s\n", a)
			return 2
		default:
			positional = append(positional, a)
		}
	}
	online := newAdminClient(opts.Paths.CoreSocket())
	if !online.reachable(ctx) {
		online = nil
	}
	switch cmd {
	case "list":
		if online != nil {
			var out struct {
				Plugins []View `json:"plugins"`
			}
			if err := online.call(ctx, "GET", "/admin/v1/plugins", nil, &out); err != nil {
				return cliErr(stdout, err)
			}
			printViews(stdout, out.Plugins)
			return 0
		}
		m := New(opts)
		recs, err := m.store.Records()
		if err != nil {
			return cliErr(stdout, err)
		}
		for id := range recs {
			_, _ = m.loadInstance(id)
		}
		printViews(stdout, m.List(ctx, ListOptions{Admin: true, SkipHealth: true}))
		fmt.Fprintln(stdout, "(daemon not running: states reflect the stored configuration)")
		return 0
	case "install":
		if len(positional) != 1 {
			fmt.Fprint(stdout, cliUsage)
			return 2
		}
		src := positional[0]
		if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
			m := New(opts)
			m.ctx = ctx
			path, err := m.download(ctx, src)
			if err != nil {
				return cliErr(stdout, err)
			}
			src = path
		} else if !filepath.IsAbs(src) {
			abs, err := filepath.Abs(src)
			if err != nil {
				return cliErr(stdout, err)
			}
			src = abs
		}
		if online != nil {
			var out struct {
				ID, Version string
			}
			if err := online.call(ctx, "POST", "/admin/v1/plugins/install", map[string]string{"path": src, "sha256": flags["--sha256"]}, &out); err != nil {
				return cliErr(stdout, err)
			}
			fmt.Fprintf(stdout, "✔ %s %s installed\n", out.ID, out.Version)
			return 0
		}
		m := New(opts)
		m.ctx = ctx
		mf, err := m.InstallFromFile(ctx, src, flags["--sha256"], "cli")
		m.Stop()
		if err != nil {
			return cliErr(stdout, err)
		}
		fmt.Fprintf(stdout, "✔ %s %s installed (daemon not running)\n", mf.ID, mf.Version)
		return 0
	case "enable", "disable", "restart":
		if len(positional) != 1 {
			fmt.Fprint(stdout, cliUsage)
			return 2
		}
		id := positional[0]
		if online != nil {
			if err := online.call(ctx, "POST", "/admin/v1/plugins/"+id+"/"+cmd, nil, nil); err != nil {
				return cliErr(stdout, err)
			}
			fmt.Fprintf(stdout, "✔ %s: %s\n", id, cmd)
			return 0
		}
		if cmd == "restart" {
			return cliErr(stdout, fmt.Errorf("daemon not running"))
		}
		m := New(opts)
		if _, err := m.loadInstance(id); err != nil {
			return cliErr(stdout, ErrNotFound)
		}
		err := m.store.Update(id, func(r *Record) *Record {
			if r != nil {
				r.Enabled = cmd == "enable"
				r.UpdatedAt = time.Now()
			}
			return r
		})
		if err != nil {
			return cliErr(stdout, err)
		}
		fmt.Fprintf(stdout, "✔ %s: %sd (takes effect when the daemon starts)\n", id, cmd)
		return 0
	case "uninstall":
		purge := flags["--purge"] == "true"
		var ids []string
		if flags["--all"] == "true" {
			m := New(opts)
			recs, err := m.store.Records()
			if err != nil {
				return cliErr(stdout, err)
			}
			for id := range recs {
				ids = append(ids, id)
			}
			if len(ids) == 0 {
				fmt.Fprintln(stdout, "no plugins installed")
				return 0
			}
		} else if len(positional) == 1 {
			ids = positional
		} else {
			fmt.Fprint(stdout, cliUsage)
			return 2
		}
		rc := 0
		var offline *Manager
		if online == nil {
			offline = New(opts)
			offline.ctx = ctx
			for _, id := range ids {
				_, _ = offline.loadInstance(id)
			}
		}
		for _, id := range ids {
			var err error
			if online != nil {
				q := ""
				if purge {
					q = "?purge=true"
				}
				err = online.call(ctx, "POST", "/admin/v1/plugins/"+id+"/uninstall"+q, nil, nil)
			} else {
				err = offline.Uninstall(ctx, id, purge)
			}
			if err != nil {
				fmt.Fprintf(stdout, "✘ %s: %v\n", id, err)
				rc = 1
			} else {
				fmt.Fprintf(stdout, "✔ %s removed\n", id)
			}
		}
		if offline != nil {
			offline.Stop()
		}
		return rc
	default:
		fmt.Fprint(stdout, cliUsage)
		return 2
	}
}

func cliErr(w io.Writer, err error) int {
	fmt.Fprintf(w, "error: %v\n", err)
	return 1
}

func printViews(w io.Writer, views []View) {
	if len(views) == 0 {
		fmt.Fprintln(w, "no plugins installed")
		return
	}
	for _, v := range views {
		en := "disabled"
		if v.Enabled {
			en = "enabled"
		}
		extra := ""
		if v.Error != nil {
			extra = " – " + *v.Error
		}
		fmt.Fprintf(w, "%-20s %-10s %-9s %s%s\n", v.ID, v.Version, en, v.State, extra)
	}
}

// adminClient talks to the daemon's admin API on the core socket.
type adminClient struct{ http *http.Client }

func newAdminClient(socket string) *adminClient {
	return &adminClient{http: &http.Client{Transport: unixTransport(socket), Timeout: 35 * time.Minute}}
}

func (c *adminClient) reachable(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://core/admin/v1/plugins", nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

func (c *adminClient) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://core"+path, body)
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
	if resp.StatusCode >= 300 {
		var eb struct{ Error string }
		_ = json.NewDecoder(resp.Body).Decode(&eb)
		if eb.Error == "" {
			eb.Error = fmt.Sprintf("status %d", resp.StatusCode)
		}
		return fmt.Errorf("%s", eb.Error)
	}
	if out != nil && resp.StatusCode != http.StatusNoContent {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
