// Package pluginsdk lets a Go program act as a SimpleNAS plugin: it serves
// the plugin protocol on the Unix socket the core hands over, dispatches
// the lifecycle, settings, hook and job calls to the Plugin implementation
// and offers a Host client for the core API.
//
// Minimal plugin:
//
//	type hello struct{}
//	func (hello) Manifest() pluginapi.Manifest { return manifest }
//	func (hello) Health(ctx context.Context) pluginapi.Health { return pluginapi.Health{Status: pluginapi.HealthOK} }
//	func main() { log.Fatal(pluginsdk.Serve(context.Background(), hello{})) }
//
// Optional capabilities are added by implementing the small interfaces
// below (SettingsReceiver, Installer, ShareConfigurer, EventHandler,
// JobRunner, Dashboarder, APIHandler).
package pluginsdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"simplenas/pkg/pluginapi"
)

// Logf appends a line to a log that the core shows to the administrator.
type Logf func(format string, a ...any)

// Plugin is the minimum a plugin implements.
type Plugin interface {
	Manifest() pluginapi.Manifest
	Health(ctx context.Context) pluginapi.Health
}

// SettingsReceiver gets the complete settings after the handshake and on
// every change. Return a *pluginapi.FieldError to reject a value; the core
// then keeps the previous settings.
type SettingsReceiver interface {
	ApplySettings(ctx context.Context, settings map[string]any) error
}

// Installer sets the host up once (packages, units, config files) and
// tears it down on uninstall. Both must be idempotent.
type Installer interface {
	Install(ctx context.Context, log Logf) error
	Uninstall(ctx context.Context, purge bool, log Logf) error
}

// ShareConfigurer contributes smb.conf lines ("key = value") to a share.
type ShareConfigurer interface {
	ShareConfig(ctx context.Context, share pluginapi.ShareInfo, options map[string]any) ([]string, error)
}

// EventHandler receives core events the manifest subscribed to.
type EventHandler interface {
	HandleEvent(ctx context.Context, ev pluginapi.Event) error
}

// JobRunner executes the job kinds declared in the manifest.
type JobRunner interface {
	RunJob(ctx context.Context, kind string, params map[string]any, log Logf) (message string, err error)
}

// Dashboarder provides the plugin's tile for the overview page. The
// manifest must set ui.dashboard for the core to ask.
type Dashboarder interface {
	Dashboard(ctx context.Context) pluginapi.DashboardTile
}

// APIHandler serves the plugin's own API. Requests arrive with the path
// below /v1/api stripped (so "/api/v1/plugins/<id>/api/status" becomes
// "/status") and carry the identity headers; use Identity to read them.
type APIHandler interface {
	API() http.Handler
}

// Env is what the core passes in the environment.
type Env struct {
	PluginID    string
	PluginDir   string
	DataDir     string
	SecretsDir  string
	Socket      string
	CoreSocket  string
	Token       string
	Protocol    int
	CoreVersion string
	Locale      string
}

// EnvFromProcess reads Env from the process environment.
func EnvFromProcess() (Env, error) {
	e := Env{
		PluginID:    os.Getenv(pluginapi.EnvPluginID),
		PluginDir:   os.Getenv(pluginapi.EnvPluginDir),
		DataDir:     os.Getenv(pluginapi.EnvDataDir),
		SecretsDir:  os.Getenv(pluginapi.EnvSecretsDir),
		Socket:      os.Getenv(pluginapi.EnvSocket),
		CoreSocket:  os.Getenv(pluginapi.EnvCoreSocket),
		Token:       os.Getenv(pluginapi.EnvToken),
		CoreVersion: os.Getenv(pluginapi.EnvCoreVersion),
		Locale:      os.Getenv(pluginapi.EnvLocale),
	}
	e.Protocol, _ = strconv.Atoi(os.Getenv(pluginapi.EnvProtocol))
	if e.Socket == "" {
		return e, fmt.Errorf("%s is not set: this program must be started by the SimpleNAS core", pluginapi.EnvSocket)
	}
	if e.Protocol != pluginapi.Protocol {
		return e, fmt.Errorf("core speaks protocol %d, this SDK implements %d", e.Protocol, pluginapi.Protocol)
	}
	return e, nil
}

// Serve runs the plugin until SIGTERM/SIGINT or ctx ends. It reads the
// environment, creates the data directory and serves the protocol.
func Serve(ctx context.Context, p Plugin) error {
	env, err := EnvFromProcess()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return ServeOn(ctx, env, p)
}

// ServeOn serves the protocol on env.Socket until ctx ends.
func ServeOn(ctx context.Context, env Env, p Plugin) error {
	if env.DataDir != "" {
		if err := os.MkdirAll(env.DataDir, 0o750); err != nil {
			return fmt.Errorf("create data dir: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(env.Socket), 0o700); err != nil {
		return err
	}
	_ = os.Remove(env.Socket)
	ln, err := net.Listen("unix", env.Socket)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", env.Socket, err)
	}
	_ = os.Chmod(env.Socket, 0o600)
	srv := &http.Server{Handler: Handler(p, env), ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		_ = os.Remove(env.Socket)
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// Handler builds the protocol handler (exported for tests and for plugins
// that want to serve over their own listener).
func Handler(p Plugin, env Env) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/manifest", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, p.Manifest())
	})
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		h := p.Health(r.Context())
		if h.Status == "" {
			h.Status = pluginapi.HealthOK
		}
		writeJSON(w, http.StatusOK, h)
	})
	mux.HandleFunc("GET /v1/dashboard", func(w http.ResponseWriter, r *http.Request) {
		d, ok := p.(Dashboarder)
		if !ok {
			writeJSON(w, http.StatusNotFound, pluginapi.ErrorBody{Error: "plugin has no dashboard tile", Code: "not_found"})
			return
		}
		tile := d.Dashboard(r.Context())
		if tile.Items == nil {
			tile.Items = []pluginapi.DashboardItem{}
		}
		writeJSON(w, http.StatusOK, tile)
	})
	mux.HandleFunc("PUT /v1/settings", func(w http.ResponseWriter, r *http.Request) {
		var settings map[string]any
		if !decode(w, r, &settings) {
			return
		}
		if sr, ok := p.(SettingsReceiver); ok {
			if err := sr.ApplySettings(r.Context(), settings); err != nil {
				var fe *pluginapi.FieldError
				if errors.As(err, &fe) {
					writeJSON(w, http.StatusBadRequest, pluginapi.SettingsError{Error: fe.Msg, Field: fe.Field})
					return
				}
				writeJSON(w, http.StatusBadRequest, pluginapi.SettingsError{Error: err.Error()})
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/lifecycle/install", func(w http.ResponseWriter, r *http.Request) {
		var sb strings.Builder
		logf := collect(&sb)
		if in, ok := p.(Installer); ok {
			if err := in.Install(r.Context(), logf); err != nil {
				logf("error: %v", err)
				writeJSON(w, http.StatusInternalServerError, pluginapi.ErrorBody{Error: err.Error(), Code: "install_failed"})
				return
			}
		}
		writeJSON(w, http.StatusOK, pluginapi.LifecycleResponse{OK: true, Log: sb.String()})
	})
	mux.HandleFunc("POST /v1/lifecycle/uninstall", func(w http.ResponseWriter, r *http.Request) {
		var req pluginapi.UninstallRequest
		if r.ContentLength != 0 && !decode(w, r, &req) {
			return
		}
		var sb strings.Builder
		logf := collect(&sb)
		if in, ok := p.(Installer); ok {
			if err := in.Uninstall(r.Context(), req.Purge, logf); err != nil {
				logf("error: %v", err)
				writeJSON(w, http.StatusInternalServerError, pluginapi.ErrorBody{Error: err.Error(), Code: "uninstall_failed"})
				return
			}
		}
		writeJSON(w, http.StatusOK, pluginapi.LifecycleResponse{OK: true, Log: sb.String()})
	})
	mux.HandleFunc("POST /v1/hooks/share-config", func(w http.ResponseWriter, r *http.Request) {
		var req pluginapi.ShareConfigRequest
		if !decode(w, r, &req) {
			return
		}
		lines := []string{}
		if sc, ok := p.(ShareConfigurer); ok {
			var err error
			lines, err = sc.ShareConfig(r.Context(), req.Share, req.Options)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, pluginapi.ErrorBody{Error: err.Error(), Code: "hook_failed"})
				return
			}
			if lines == nil {
				lines = []string{}
			}
		}
		writeJSON(w, http.StatusOK, pluginapi.ShareConfigResponse{SMB: lines})
	})
	mux.HandleFunc("POST /v1/events", func(w http.ResponseWriter, r *http.Request) {
		var ev pluginapi.Event
		if !decode(w, r, &ev) {
			return
		}
		if eh, ok := p.(EventHandler); ok {
			if err := eh.HandleEvent(r.Context(), ev); err != nil {
				writeJSON(w, http.StatusInternalServerError, pluginapi.ErrorBody{Error: err.Error(), Code: "event_failed"})
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/jobs/run", func(w http.ResponseWriter, r *http.Request) {
		var req pluginapi.JobRunRequest
		if !decode(w, r, &req) {
			return
		}
		jr, ok := p.(JobRunner)
		if !ok {
			writeJSON(w, http.StatusNotFound, pluginapi.ErrorBody{Error: "plugin runs no jobs", Code: "unknown_kind"})
			return
		}
		known := false
		for _, j := range p.Manifest().Jobs {
			if j.Kind == req.Kind {
				known = true
			}
		}
		if !known {
			writeJSON(w, http.StatusNotFound, pluginapi.ErrorBody{Error: "unknown job kind " + req.Kind, Code: "unknown_kind"})
			return
		}
		var sb strings.Builder
		msg, err := jr.RunJob(r.Context(), req.Kind, req.Params, collect(&sb))
		resp := pluginapi.JobRunResponse{OK: err == nil, Message: msg, Log: sb.String()}
		if err != nil {
			if resp.Message == "" {
				resp.Message = err.Error()
			} else {
				resp.Message += ": " + err.Error()
			}
		}
		writeJSON(w, http.StatusOK, resp)
	})
	if ah, ok := p.(APIHandler); ok {
		mux.Handle("/v1/api/", http.StripPrefix("/v1/api", ah.API()))
	} else {
		mux.HandleFunc("/v1/api/", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusNotFound, pluginapi.ErrorBody{Error: "plugin has no API", Code: "not_found"})
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, pluginapi.ErrorBody{Error: "unknown protocol endpoint", Code: "not_found"})
	})
	return mux
}

// Identity reads the user identity the core attached to a proxied request.
func Identity(r *http.Request) (user string, admin bool, groups []string) {
	user = r.Header.Get(pluginapi.HeaderUser)
	admin = r.Header.Get(pluginapi.HeaderAdmin) == "true"
	if g := r.Header.Get(pluginapi.HeaderGroups); g != "" {
		groups = strings.Split(g, ",")
	}
	return
}

// collect gathers hook log lines for the response; the core shows them in
// the plugin log, so they are not echoed to stderr (that would duplicate them).
func collect(sb *strings.Builder) Logf {
	return func(format string, a ...any) {
		sb.WriteString(fmt.Sprintf(format, a...))
		sb.WriteByte('\n')
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, pluginapi.ErrorBody{Error: "invalid JSON: " + err.Error(), Code: "bad_request"})
		return false
	}
	return true
}
