// Command simplenas-plugin-example is the reference plugin for SimpleNAS.
// It exercises every part of the plugin protocol: settings, a job, a share
// option that adds smb.conf lines, events, an own API and a small UI
// rendered in an iframe. Build and package it with `make plugin-example`.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// Version is injected at build time.
var Version = "0.1.0"

func manifest() pluginapi.Manifest {
	return pluginapi.Manifest{
		ID:          "example",
		Name:        "Example",
		Version:     Version,
		Protocol:    pluginapi.Protocol,
		Exec:        "bin/simplenas-plugin-example",
		Description: pluginapi.Text{"de": "Referenz-Plugin: zeigt Einstellungen, Jobs, Freigabe-Optionen und eine eigene Seite.", "en": "Reference plugin: shows settings, jobs, share options and an own page."},
		Homepage:    "https://github.com/simplenas/simplenas/tree/main/plugins/example",
		Requires:    pluginapi.Requirements{Core: ">=0.0.0", Arch: []string{"arm64", "amd64"}},
		Nav:         &pluginapi.Nav{Label: pluginapi.Text{"de": "Beispiel", "en": "Example"}, Icon: "puzzle"},
		UI:          pluginapi.UI{Mode: "iframe", Entry: "ui/index.html"},
		Settings: []pluginapi.Field{
			{Key: "greeting", Type: pluginapi.FieldString, Label: pluginapi.Text{"de": "Begrüßung", "en": "Greeting"}, Default: "Hallo", Required: true,
				Help: pluginapi.Text{"de": "Wird von der eigenen API zurückgegeben.", "en": "Returned by the plugin's own API."}},
			{Key: "api_token", Type: pluginapi.FieldPassword, Label: pluginapi.Text{"de": "Geheimnis", "en": "Secret"}, Secret: true,
				Help: pluginapi.Text{"de": "Nur zur Demonstration maskierter Werte.", "en": "Only demonstrates masked values."}},
			{Key: "max_runs", Type: pluginapi.FieldInt, Label: pluginapi.Text{"de": "Maximale Läufe", "en": "Maximum runs"}, Default: 100, Min: intp(1), Max: intp(100000)},
			{Key: "mode", Type: pluginapi.FieldSelect, Label: pluginapi.Text{"de": "Modus", "en": "Mode"}, Default: "quiet",
				Options: []pluginapi.Option{{Value: "quiet", Label: pluginapi.Text{"de": "Leise", "en": "Quiet"}}, {Value: "verbose", Label: pluginapi.Text{"de": "Ausführlich", "en": "Verbose"}}}},
		},
		ShareOptions: []pluginapi.Field{
			{Key: "tagged", Type: pluginapi.FieldBool, Label: pluginapi.Text{"de": "Freigabe markieren", "en": "Tag this share"}, Default: false,
				Help: pluginapi.Text{"de": "Schreibt eine parametrische Option example:tagged in die Freigabe.", "en": "Writes a parametric option example:tagged into the share."}},
		},
		Jobs: []pluginapi.Job{
			{Kind: "hello", Label: pluginapi.Text{"de": "Begrüßung protokollieren", "en": "Log a greeting"},
				Description: pluginapi.Text{"de": "Schreibt eine Zeile in das Arbeitsverzeichnis des Plugins.", "en": "Appends a line to the plugin's data directory."},
				Params:      []pluginapi.Field{{Key: "name", Type: pluginapi.FieldString, Label: pluginapi.Text{"de": "Name", "en": "Name"}, Default: "world"}}},
		},
		Events: []string{pluginapi.EventShareChanged, pluginapi.EventMountChanged},
	}
}

func intp(i int) *int { return &i }

type plugin struct {
	env  pluginsdk.Env
	host *pluginsdk.Host

	mu       sync.Mutex
	settings map[string]any
	runs     int
	events   []string
	started  time.Time
}

func (p *plugin) Manifest() pluginapi.Manifest { return manifest() }

func (p *plugin) Health(ctx context.Context) pluginapi.Health {
	p.mu.Lock()
	defer p.mu.Unlock()
	return pluginapi.Health{Status: pluginapi.HealthOK, Message: fmt.Sprintf("%d job runs, %d events", p.runs, len(p.events)),
		Details: map[string]any{"uptime_seconds": int(time.Since(p.started).Seconds())}}
}

func (p *plugin) ApplySettings(ctx context.Context, s map[string]any) error {
	if g, _ := s["greeting"].(string); len(g) > 40 {
		return &pluginapi.FieldError{Field: "greeting", Msg: "at most 40 characters"}
	}
	p.mu.Lock()
	p.settings = s
	p.mu.Unlock()
	log.Printf("settings applied (mode=%v)", s["mode"])
	return nil
}

func (p *plugin) Install(ctx context.Context, logf pluginsdk.Logf) error {
	// A real plugin installs packages here via p.host.InstallPackages and
	// writes units via p.host.WriteUnit. The example only prepares its data
	// directory and tells the core what it sees.
	if err := os.MkdirAll(p.env.DataDir, 0o750); err != nil {
		return err
	}
	if info, err := p.host.Info(ctx); err == nil {
		logf("core %s, locale %s", info.CoreVersion, info.Locale)
	}
	if shares, err := p.host.Shares(ctx); err == nil {
		logf("%d shares visible", len(shares))
	}
	logf("example plugin installed")
	return nil
}

func (p *plugin) Uninstall(ctx context.Context, purge bool, logf pluginsdk.Logf) error {
	logf("example plugin uninstalled (purge=%v)", purge)
	return nil
}

func (p *plugin) ShareConfig(ctx context.Context, share pluginapi.ShareInfo, options map[string]any) ([]string, error) {
	if options["tagged"] == true {
		return []string{"example:tagged = yes"}, nil
	}
	return nil, nil
}

func (p *plugin) HandleEvent(ctx context.Context, ev pluginapi.Event) error {
	p.mu.Lock()
	p.events = append(p.events, ev.Type)
	if len(p.events) > 50 {
		p.events = p.events[len(p.events)-50:]
	}
	p.mu.Unlock()
	log.Printf("event %s: %s", ev.Type, string(ev.Payload))
	return nil
}

func (p *plugin) RunJob(ctx context.Context, kind string, params map[string]any, logf pluginsdk.Logf) (string, error) {
	p.mu.Lock()
	p.runs++
	runs := p.runs
	greeting, _ := p.settings["greeting"].(string)
	max, _ := p.settings["max_runs"].(float64)
	p.mu.Unlock()
	if max > 0 && float64(runs) > max {
		return "", fmt.Errorf("max_runs (%d) reached", int(max))
	}
	name, _ := params["name"].(string)
	if name == "" {
		name = "world"
	}
	line := fmt.Sprintf("%s %s, %s (run %d)\n", time.Now().Format(time.RFC3339), greeting, name, runs)
	f, err := os.OpenFile(filepath.Join(p.env.DataDir, "hello.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return "", err
	}
	_, _ = f.WriteString(line)
	f.Close()
	logf("wrote: %s", line)
	return fmt.Sprintf("%s %s", greeting, name), nil
}

// API answers under /api/v1/plugins/example/api/... (the core strips the prefix).
func (p *plugin) API() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		user, admin, groups := pluginsdk.Identity(r)
		p.mu.Lock()
		defer p.mu.Unlock()
		masked := map[string]any{}
		for k, v := range p.settings {
			if k == "api_token" {
				if s, _ := v.(string); s != "" {
					v = "(set)"
				}
			}
			masked[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"greeting": p.settings["greeting"], "settings": masked, "runs": p.runs, "events": p.events,
			"caller":  map[string]any{"user": user, "admin": admin, "groups": groups},
			"version": Version, "core": p.env.CoreVersion,
		})
	})
	mux.HandleFunc("GET /shares", func(w http.ResponseWriter, r *http.Request) {
		shares, err := p.host.Shares(r.Context())
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"shares": shares})
	})
	return mux
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(manifest())
		return
	}
	env, err := pluginsdk.EnvFromProcess()
	if err != nil {
		log.Fatal(err)
	}
	p := &plugin{env: env, host: pluginsdk.NewHost(env), started: time.Now()}
	log.SetFlags(0)
	if err := pluginsdk.Serve(context.Background(), p); err != nil {
		log.Fatal(err)
	}
}
