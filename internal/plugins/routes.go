package plugins

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"simplenas/internal/httpx"
	"simplenas/pkg/pluginapi"
)

// Wrap is the server's auth middleware shape.
type Wrap func(http.HandlerFunc) http.HandlerFunc

// IdentityFunc extracts the caller identity from an authenticated request.
type IdentityFunc func(r *http.Request) Identity

// fail maps manager errors to responses.
func fail(w http.ResponseWriter, err error) {
	var fe *pluginapi.FieldError
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.Error(w, http.StatusNotFound, "not_found", err.Error())
	case errors.As(err, &fe):
		httpx.JSON(w, http.StatusBadRequest, pluginapi.ErrorBody{Error: fe.Msg, Code: "invalid_settings", Field: fe.Field})
	case errors.Is(err, ErrRequirements):
		httpx.Error(w, http.StatusConflict, "requirements", err.Error())
	case errors.Is(err, ErrBadPackage), errors.Is(err, pluginapi.ErrInvalidManifest):
		httpx.Error(w, http.StatusBadRequest, "bad_package", err.Error())
	case errors.Is(err, ErrBusy):
		httpx.Error(w, http.StatusConflict, "busy", err.Error())
	case errors.Is(err, ErrNotRunning):
		httpx.Error(w, http.StatusConflict, "not_running", err.Error())
	case errors.Is(err, ErrNoCatalog):
		httpx.Error(w, http.StatusNotFound, "no_catalog", err.Error())
	default:
		httpx.Error(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// RegisterRoutes mounts the UI-facing API. adm wraps admin-only handlers,
// usr any authenticated user; identity reads the session.
func (m *Manager) RegisterRoutes(mux *http.ServeMux, adm, usr Wrap, identity IdentityFunc) {
	mux.HandleFunc("GET /api/v1/plugins", usr(func(w http.ResponseWriter, r *http.Request) {
		id := identity(r)
		httpx.JSON(w, 200, map[string]any{
			"plugins":            m.List(r.Context(), ListOptions{Admin: id.Admin}),
			"protocol":           pluginapi.Protocol,
			"catalog_configured": m.CatalogConfigured(),
		})
	}))
	mux.HandleFunc("GET /api/v1/plugins/dashboard", usr(func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, 200, map[string]any{"tiles": m.Dashboard(r.Context(), identity(r).Admin)})
	}))
	mux.HandleFunc("GET /api/v1/plugins/catalog", adm(func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, 200, m.Catalog(r.Context()))
	}))
	mux.HandleFunc("POST /api/v1/plugins/install", adm(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     string `json:"id"`
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		}
		if !httpx.Decode(w, r, &req) {
			return
		}
		var task *Task
		switch {
		case req.ID != "":
			if !pluginapi.ValidID(req.ID) {
				httpx.BadRequest(w, "invalid plugin id")
				return
			}
			t, err := m.InstallFromCatalog(r.Context(), req.ID)
			if err != nil {
				fail(w, err)
				return
			}
			task = t
		case req.URL != "":
			task = m.InstallFromURL(req.URL, req.SHA256, "url", "")
		default:
			httpx.BadRequest(w, "id or url required")
			return
		}
		httpx.JSON(w, http.StatusAccepted, map[string]string{"task": task.ID})
	}))
	mux.HandleFunc("POST /api/v1/plugins/upload", adm(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, MaxDownloadBytes+1<<20)
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			httpx.BadRequest(w, "multipart form with a package file expected")
			return
		}
		f, _, err := r.FormFile("package")
		if err != nil {
			httpx.BadRequest(w, "package file missing")
			return
		}
		defer f.Close()
		if err := os.MkdirAll(m.downloadDir(), 0o700); err != nil {
			fail(w, err)
			return
		}
		tmp, err := os.CreateTemp(m.downloadDir(), "upload-*.tar.gz")
		if err != nil {
			fail(w, err)
			return
		}
		if _, err := io.Copy(tmp, f); err != nil {
			tmp.Close()
			_ = os.Remove(tmp.Name())
			fail(w, err)
			return
		}
		tmp.Close()
		task := m.InstallUpload(tmp.Name(), strings.TrimSpace(r.FormValue("sha256")))
		httpx.JSON(w, http.StatusAccepted, map[string]string{"task": task.ID})
	}))
	mux.HandleFunc("GET /api/v1/plugins/{id}", usr(func(w http.ResponseWriter, r *http.Request) {
		v, mf, err := m.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			fail(w, err)
			return
		}
		if !identity(r).Admin && !mf.UI.Users {
			httpx.Error(w, 403, "admin_required", "administrator rights required")
			return
		}
		httpx.JSON(w, 200, map[string]any{"plugin": v, "manifest": mf})
	}))
	for _, action := range []string{"enable", "disable", "restart"} {
		action := action
		mux.HandleFunc("POST /api/v1/plugins/{id}/"+action, adm(func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			ctx := context.WithoutCancel(r.Context())
			var err error
			switch action {
			case "enable":
				err = m.Enable(ctx, id)
			case "disable":
				err = m.Disable(ctx, id)
			case "restart":
				err = m.Restart(ctx, id)
			}
			if err != nil && !errors.Is(err, ErrNotRunning) {
				fail(w, err)
				return
			}
			v, _, gerr := m.Get(r.Context(), id)
			if gerr != nil {
				fail(w, gerr)
				return
			}
			m.log.Info("plugin "+action, "plugin", id, "by", identity(r).User, "err", err)
			out := map[string]any{"plugin": v}
			if err != nil {
				out["error"] = err.Error()
			}
			httpx.JSON(w, 200, out)
		}))
	}
	mux.HandleFunc("DELETE /api/v1/plugins/{id}", adm(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		purge := r.URL.Query().Get("purge") == "true"
		if err := m.Uninstall(context.WithoutCancel(r.Context()), id, purge); err != nil {
			fail(w, err)
			return
		}
		m.log.Warn("plugin removed", "plugin", id, "purge", purge, "by", identity(r).User)
		w.WriteHeader(http.StatusNoContent)
	}))
	// GET /api/v1/plugins/tasks/{task}, /{id}/settings and /{id}/log share one
	// pattern: Go's mux cannot order "tasks/{x}" against "{id}/settings".
	mux.HandleFunc("GET /api/v1/plugins/{id}/{sub}", adm(func(w http.ResponseWriter, r *http.Request) {
		id, sub := r.PathValue("id"), r.PathValue("sub")
		switch {
		case id == "tasks":
			t, ok := m.Task(sub)
			if !ok {
				httpx.Error(w, 404, "not_found", "unknown task")
				return
			}
			httpx.JSON(w, 200, t)
		case sub == "settings":
			vals, schema, err := m.Settings(id)
			if err != nil {
				fail(w, err)
				return
			}
			httpx.JSON(w, 200, map[string]any{"settings": vals, "schema": schema})
		case sub == "log":
			tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
			lines, err := m.Log(id, tail)
			if err != nil {
				fail(w, err)
				return
			}
			if lines == nil {
				lines = []string{}
			}
			httpx.JSON(w, 200, map[string]any{"lines": lines})
		default:
			httpx.Error(w, 404, "not_found", "unknown plugin endpoint")
		}
	}))
	mux.HandleFunc("PUT /api/v1/plugins/{id}/settings", adm(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Settings map[string]any `json:"settings"`
		}
		if !httpx.Decode(w, r, &req) {
			return
		}
		vals, err := m.UpdateSettings(context.WithoutCancel(r.Context()), r.PathValue("id"), req.Settings)
		if err != nil {
			fail(w, err)
			return
		}
		_, schema, _ := m.Settings(r.PathValue("id"))
		httpx.JSON(w, 200, map[string]any{"settings": vals, "schema": schema})
	}))
	mux.HandleFunc("/api/v1/plugins/{id}/api/{rest...}", usr(func(w http.ResponseWriter, r *http.Request) {
		in, ok := m.get(r.PathValue("id"))
		if !ok {
			httpx.Error(w, 404, "not_found", "plugin not installed")
			return
		}
		id := identity(r)
		if !id.Admin && !in.manifest.UI.Users {
			httpx.Error(w, 403, "admin_required", "administrator rights required")
			return
		}
		in.mu.Lock()
		client, running := in.client, in.state == StateRunning
		in.mu.Unlock()
		if !running || client == nil {
			httpx.Error(w, http.StatusServiceUnavailable, "plugin_unavailable", "plugin is not running")
			return
		}
		client.Proxy(id, r.PathValue("rest")).ServeHTTP(w, r)
	}))
}

// ServeUI serves the static UI files of a plugin; mount it at
// "GET /plugins/{id}/ui/{path...}" behind the user auth wrapper.
func (m *Manager) ServeUI(identity IdentityFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, ok := m.get(r.PathValue("id"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		if !identity(r).Admin && !in.manifest.UI.Users {
			httpx.Error(w, 403, "admin_required", "administrator rights required")
			return
		}
		uiDir := filepath.Join(m.paths.PluginDir(in.id), "ui")
		p := filepath.Clean("/" + r.PathValue("path"))
		if p == "/" {
			p = "/index.html"
		}
		full := filepath.Join(uiDir, p)
		if !strings.HasPrefix(full, uiDir+string(filepath.Separator)) {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(full)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || st.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		// ServeContent, not ServeFile: ServeFile redirects ".../index.html" to "./".
		http.ServeContent(w, r, filepath.Base(full), st.ModTime(), f)
	}
}
