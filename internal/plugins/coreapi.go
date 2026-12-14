package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"simplenas/internal/httpx"
	"simplenas/internal/scheduler"
	"simplenas/pkg/pluginapi"
)

var (
	unitNameRe = regexp.MustCompile(`^[A-Za-z0-9_.@-]+\.(service|timer|socket|mount|path)$`)
	pkgNameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)
	unitAction = map[string]bool{"start": true, "stop": true, "restart": true, "enable": true, "disable": true, "reload": true}
)

type pluginCtxKey struct{}

// ServeCoreAPI listens on the core socket until ctx ends.
func (m *Manager) ServeCoreAPI(ctx context.Context) error {
	sock := m.paths.CoreSocket()
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		return err
	}
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", sock, err)
	}
	_ = os.Chmod(sock, 0o600)
	srv := &http.Server{Handler: m.CoreAPIHandler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		_ = os.Remove(sock)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// CoreAPIHandler serves /plugin/v1/* (token-authenticated, for plugins)
// and /admin/v1/* (for the local CLI; the socket itself is root-only).
func (m *Manager) CoreAPIHandler() http.Handler {
	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			in, ok := m.pluginByToken(token)
			if token == "" || !ok {
				httpx.Error(w, http.StatusUnauthorized, "unauthorized", "unknown plugin token")
				return
			}
			h(w, r.WithContext(context.WithValue(r.Context(), pluginCtxKey{}, in)))
		}
	}
	from := func(r *http.Request) *instance { return r.Context().Value(pluginCtxKey{}).(*instance) }

	mux.HandleFunc("GET /plugin/v1/info", auth(func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, 200, pluginapi.Info{CoreVersion: m.coreVersion, PluginID: from(r).id, Locale: m.locale, Protocol: pluginapi.Protocol})
	}))
	mux.HandleFunc("GET /plugin/v1/shares", auth(func(w http.ResponseWriter, r *http.Request) {
		if m.host == nil {
			httpx.Error(w, 501, "unavailable", "host services not available")
			return
		}
		recs, err := m.host.Shares(r.Context())
		if err != nil {
			httpx.Error(w, 500, "internal", err.Error())
			return
		}
		in := from(r)
		out := make([]pluginapi.ShareInfo, 0, len(recs))
		for _, rec := range recs {
			info := rec.Info
			opts := pluginapi.Defaults(in.manifest.ShareOptions)
			for k, v := range rec.Plugins[in.id] {
				opts[k] = v
			}
			if len(in.manifest.ShareOptions) > 0 {
				info.Options = opts
			}
			out = append(out, info)
		}
		httpx.JSON(w, 200, map[string]any{"shares": out})
	}))
	mux.HandleFunc("GET /plugin/v1/mounts", auth(func(w http.ResponseWriter, r *http.Request) {
		if m.host == nil {
			httpx.Error(w, 501, "unavailable", "host services not available")
			return
		}
		list, err := m.host.Mounts(r.Context())
		if err != nil {
			httpx.Error(w, 500, "internal", err.Error())
			return
		}
		if list == nil {
			list = []pluginapi.MountInfo{}
		}
		httpx.JSON(w, 200, map[string]any{"mounts": list})
	}))
	mux.HandleFunc("POST /plugin/v1/shares/apply", auth(func(w http.ResponseWriter, r *http.Request) {
		if m.host == nil {
			httpx.Error(w, 501, "unavailable", "host services not available")
			return
		}
		if err := m.host.ApplyShares(context.WithoutCancel(r.Context())); err != nil {
			httpx.Error(w, 500, "internal", err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /plugin/v1/settings", auth(func(w http.ResponseWriter, r *http.Request) {
		vals, _ := m.settingsFor(from(r))
		httpx.JSON(w, 200, map[string]any{"settings": vals})
	}))
	mux.HandleFunc("POST /plugin/v1/packages", auth(func(w http.ResponseWriter, r *http.Request) {
		in := from(r)
		var req pluginapi.PackagesRequest
		if !httpx.Decode(w, r, &req) {
			return
		}
		if len(req.Packages) == 0 || len(req.Packages) > 50 {
			httpx.BadRequest(w, "1 to 50 package names expected")
			return
		}
		for _, p := range req.Packages {
			if !pkgNameRe.MatchString(p) {
				httpx.BadRequest(w, "invalid package name "+p)
				return
			}
		}
		if m.host == nil {
			httpx.Error(w, 501, "unavailable", "host services not available")
			return
		}
		installed, already, err := m.host.InstallPackages(context.WithoutCancel(r.Context()), req.Packages)
		if err != nil {
			httpx.Error(w, 500, "install_failed", err.Error())
			return
		}
		if len(installed) > 0 {
			_ = m.store.Update(in.id, func(rec *Record) *Record {
				if rec != nil {
					rec.Packages = mergeStrings(rec.Packages, installed)
				}
				return rec
			})
			in.log.Add("core: installed packages " + strings.Join(installed, " "))
		}
		if installed == nil {
			installed = []string{}
		}
		if already == nil {
			already = []string{}
		}
		httpx.JSON(w, 200, pluginapi.PackagesResponse{Installed: installed, Already: already})
	}))
	mux.HandleFunc("PUT /plugin/v1/units/{name}", auth(func(w http.ResponseWriter, r *http.Request) {
		in := from(r)
		name := r.PathValue("name")
		if !unitNameRe.MatchString(name) {
			httpx.BadRequest(w, "invalid unit name")
			return
		}
		var req pluginapi.UnitRequest
		if !httpx.Decode(w, r, &req) {
			return
		}
		if m.host == nil {
			httpx.Error(w, 501, "unavailable", "host services not available")
			return
		}
		path := filepath.Join(m.host.UnitDir(), name)
		if existing, err := os.ReadFile(path); err == nil && !strings.Contains(string(existing), unitMarker(in.id)) {
			httpx.Error(w, http.StatusConflict, "exists", "unit exists and is not owned by this plugin")
			return
		}
		content, err := InjectUnitMarker(req.Content, in.id)
		if err != nil {
			httpx.BadRequest(w, err.Error())
			return
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			httpx.Error(w, 500, "internal", err.Error())
			return
		}
		_ = m.host.Systemctl(r.Context(), "daemon-reload", "")
		in.log.Add("core: wrote unit " + name)
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /plugin/v1/units/{name}/{action}", auth(func(w http.ResponseWriter, r *http.Request) {
		in := from(r)
		name, action := r.PathValue("name"), r.PathValue("action")
		if !unitNameRe.MatchString(name) || !unitAction[action] {
			httpx.BadRequest(w, "invalid unit name or action")
			return
		}
		if m.host == nil {
			httpx.Error(w, 501, "unavailable", "host services not available")
			return
		}
		if !m.unitAllowed(in, name) {
			httpx.Error(w, http.StatusForbidden, "forbidden", "unit is not owned by this plugin")
			return
		}
		if err := m.host.Systemctl(context.WithoutCancel(r.Context()), action, name); err != nil {
			httpx.Error(w, 500, "command_failed", err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /plugin/v1/units/{name}", auth(func(w http.ResponseWriter, r *http.Request) {
		in := from(r)
		name := r.PathValue("name")
		if !unitNameRe.MatchString(name) {
			httpx.BadRequest(w, "invalid unit name")
			return
		}
		if m.host == nil {
			httpx.Error(w, 501, "unavailable", "host services not available")
			return
		}
		path := filepath.Join(m.host.UnitDir(), name)
		data, err := os.ReadFile(path)
		if err != nil {
			httpx.Error(w, 404, "not_found", "unit not found")
			return
		}
		if !strings.Contains(string(data), unitMarker(in.id)) {
			httpx.Error(w, http.StatusForbidden, "forbidden", "unit is not owned by this plugin")
			return
		}
		ctx := context.WithoutCancel(r.Context())
		_ = m.host.Systemctl(ctx, "disable", name)
		_ = m.host.Systemctl(ctx, "stop", name)
		_ = os.Remove(path)
		_ = m.host.Systemctl(ctx, "daemon-reload", "")
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /plugin/v1/schedules", auth(func(w http.ResponseWriter, r *http.Request) {
		in := from(r)
		if m.jobs == nil {
			httpx.JSON(w, 200, map[string]any{"schedules": []pluginapi.ScheduleInfo{}})
			return
		}
		list, err := m.jobs.List()
		if err != nil {
			httpx.Error(w, 500, "internal", err.Error())
			return
		}
		out := []pluginapi.ScheduleInfo{}
		for _, s := range list {
			if strings.HasPrefix(s.Kind, jobPrefix(in.id)) {
				out = append(out, toScheduleInfo(in, s))
			}
		}
		httpx.JSON(w, 200, map[string]any{"schedules": out})
	}))
	mux.HandleFunc("POST /plugin/v1/schedules", auth(func(w http.ResponseWriter, r *http.Request) {
		in := from(r)
		var req pluginapi.ScheduleRequest
		if !httpx.Decode(w, r, &req) {
			return
		}
		if m.jobs == nil {
			httpx.Error(w, 501, "unavailable", "scheduler not available")
			return
		}
		known := false
		for _, j := range in.manifest.Jobs {
			if j.Kind == req.Kind {
				known = true
			}
		}
		if !known {
			httpx.Error(w, 400, "unknown_kind", "job kind not declared in the manifest")
			return
		}
		params, _ := json.Marshal(req.Params)
		if req.Params == nil {
			params = nil
		}
		s, err := m.jobs.Create(scheduler.Spec{Name: req.Name, Kind: jobPrefix(in.id) + req.Kind, Params: params, Cron: req.Cron, Enabled: req.Enabled, TimeoutMinutes: req.TimeoutMinutes})
		if err != nil {
			httpx.Error(w, 400, "invalid_schedule", err.Error())
			return
		}
		httpx.JSON(w, 201, toScheduleInfo(in, s))
	}))
	mux.HandleFunc("DELETE /plugin/v1/schedules/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		in := from(r)
		if m.jobs == nil {
			httpx.Error(w, 501, "unavailable", "scheduler not available")
			return
		}
		list, err := m.jobs.List()
		if err != nil {
			httpx.Error(w, 500, "internal", err.Error())
			return
		}
		for _, s := range list {
			if s.ID == r.PathValue("id") {
				if !strings.HasPrefix(s.Kind, jobPrefix(in.id)) {
					httpx.Error(w, 403, "forbidden", "schedule belongs to someone else")
					return
				}
				if err := m.jobs.Delete(s.ID); err != nil {
					httpx.Error(w, 500, "internal", err.Error())
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		httpx.Error(w, 404, "not_found", "schedule not found")
	}))
	mux.HandleFunc("POST /plugin/v1/log", auth(func(w http.ResponseWriter, r *http.Request) {
		in := from(r)
		var req pluginapi.LogRequest
		if !httpx.Decode(w, r, &req) {
			return
		}
		line := strings.TrimSpace(req.Message)
		if len(line) > 2000 {
			line = line[:2000]
		}
		in.log.Add(req.Level + ": " + line)
		switch req.Level {
		case "error":
			m.log.Error("plugin", "plugin", in.id, "msg", line)
		case "warn":
			m.log.Warn("plugin", "plugin", in.id, "msg", line)
		default:
			m.log.Info("plugin", "plugin", in.id, "msg", line)
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	// ----- admin API for the local CLI (socket is root-only)
	mux.HandleFunc("GET /admin/v1/plugins", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, 200, map[string]any{"plugins": m.List(r.Context(), ListOptions{Admin: true})})
	})
	mux.HandleFunc("POST /admin/v1/plugins/install", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
		}
		if !httpx.Decode(w, r, &req) {
			return
		}
		mf, err := m.InstallFromFile(context.WithoutCancel(r.Context()), req.Path, req.SHA256, "cli")
		if err != nil {
			httpx.Error(w, 400, "install_failed", err.Error())
			return
		}
		httpx.JSON(w, 200, map[string]any{"id": mf.ID, "version": mf.Version})
	})
	mux.HandleFunc("POST /admin/v1/plugins/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		id, action := r.PathValue("id"), r.PathValue("action")
		ctx := context.WithoutCancel(r.Context())
		var err error
		switch action {
		case "enable":
			err = m.Enable(ctx, id)
		case "disable":
			err = m.Disable(ctx, id)
		case "restart":
			err = m.Restart(ctx, id)
		case "uninstall":
			err = m.Uninstall(ctx, id, r.URL.Query().Get("purge") == "true")
		default:
			httpx.BadRequest(w, "unknown action")
			return
		}
		if err != nil {
			status := 500
			if errors.Is(err, ErrNotFound) {
				status = 404
			}
			httpx.Error(w, status, "failed", err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		httpx.Error(w, 404, "not_found", "unknown core API endpoint")
	})
	return mux
}

func (m *Manager) unitAllowed(in *instance, name string) bool {
	for _, u := range in.manifest.Requires.Units {
		if u == name {
			return true
		}
	}
	data, err := os.ReadFile(filepath.Join(m.host.UnitDir(), name))
	return err == nil && strings.Contains(string(data), unitMarker(in.id))
}

func toScheduleInfo(in *instance, s *scheduler.Schedule) pluginapi.ScheduleInfo {
	var params map[string]any
	if len(s.Params) > 0 {
		_ = json.Unmarshal(s.Params, &params)
	}
	return pluginapi.ScheduleInfo{ID: s.ID, Name: s.Name, Kind: strings.TrimPrefix(s.Kind, jobPrefix(in.id)), Params: params, Cron: s.Cron, Enabled: s.Enabled}
}

func mergeStrings(a, b []string) []string {
	set := map[string]bool{}
	for _, s := range a {
		set[s] = true
	}
	for _, s := range b {
		set[s] = true
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// InjectUnitMarker adds "X-SimpleNAS-Plugin=<id>" to the [Unit] section of
// a systemd unit (creating the section when missing) and rejects content
// with control characters other than newline/tab.
func InjectUnitMarker(content, id string) (string, error) {
	if len(content) > 64<<10 {
		return "", fmt.Errorf("unit content too large")
	}
	for _, r := range content {
		if r < 0x20 && r != '\n' && r != '\t' && r != '\r' {
			return "", fmt.Errorf("unit content contains control characters")
		}
	}
	marker := unitMarker(id)
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []string
	injected := false
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "X-SimpleNAS-Plugin=") {
			continue // never trust a marker from the plugin
		}
		out = append(out, l)
		if !injected && strings.TrimSpace(l) == "[Unit]" {
			out = append(out, marker)
			injected = true
		}
	}
	if !injected {
		out = append([]string{"[Unit]", marker, ""}, out...)
	}
	res := strings.Join(out, "\n")
	if !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res, nil
}

// ----- default host helpers (used by the server wiring)

// CommandRunner runs a command and returns its combined output.
type CommandRunner func(ctx context.Context, name string, args ...string) (string, error)

// InstallAptPackages installs missing packages with apt-get and appends the
// newly installed ones to recordFile (one per line, as install.sh does).
func InstallAptPackages(ctx context.Context, run CommandRunner, recordFile string, pkgs []string) (installed, already []string, err error) {
	var missing []string
	for _, p := range pkgs {
		out, _ := run(ctx, "dpkg-query", "-W", "-f=${db:Status-Status}", p)
		if strings.TrimSpace(out) == "installed" {
			already = append(already, p)
		} else {
			missing = append(missing, p)
		}
	}
	if len(missing) == 0 {
		return nil, already, nil
	}
	args := append([]string{"-o", "DPkg::Lock::Timeout=900", "install", "-y", "--no-install-recommends"}, missing...)
	if _, err := run(ctx, "apt-get", args...); err != nil {
		return nil, already, err
	}
	for _, p := range missing {
		out, _ := run(ctx, "dpkg-query", "-W", "-f=${db:Status-Status}", p)
		if strings.TrimSpace(out) == "installed" {
			installed = append(installed, p)
		}
	}
	if recordFile != "" && len(installed) > 0 {
		existing, _ := os.ReadFile(recordFile)
		have := map[string]bool{}
		for _, l := range strings.Split(string(existing), "\n") {
			have[strings.TrimSpace(l)] = true
		}
		f, err := os.OpenFile(recordFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			for _, p := range installed {
				if !have[p] {
					_, _ = f.WriteString(p + "\n")
				}
			}
			f.Close()
		}
	}
	return installed, already, nil
}

// RemoveAptPackages removes packages (never purge: keep their config).
func RemoveAptPackages(ctx context.Context, run CommandRunner, pkgs []string) error {
	if len(pkgs) == 0 {
		return nil
	}
	args := append([]string{"-o", "DPkg::Lock::Timeout=900", "remove", "-y"}, pkgs...)
	_, err := run(ctx, "apt-get", args...)
	return err
}
