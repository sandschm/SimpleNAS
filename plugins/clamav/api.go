package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// apiError is an error with an HTTP status for the plugin's own API.
type apiError struct {
	Status int
	Code   string
	Msg    string
}

func (e *apiError) Error() string { return e.Msg }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	var ae *apiError
	var fe *pluginapi.FieldError
	switch {
	case errors.As(err, &ae):
		writeJSON(w, ae.Status, pluginapi.ErrorBody{Error: ae.Msg, Code: ae.Code})
	case errors.As(err, &fe):
		writeJSON(w, http.StatusBadRequest, pluginapi.ErrorBody{Error: fe.Msg, Code: "invalid_field", Field: fe.Field})
	case errors.Is(err, errNotFound):
		writeJSON(w, http.StatusNotFound, pluginapi.ErrorBody{Error: "not found", Code: "not_found"})
	case errors.Is(err, errBusy):
		writeJSON(w, http.StatusConflict, pluginapi.ErrorBody{Error: "already running", Code: "running"})
	case errors.Is(err, errConflict):
		writeJSON(w, http.StatusConflict, pluginapi.ErrorBody{Error: "a file with this name exists at the original location", Code: "exists"})
	default:
		writeJSON(w, http.StatusInternalServerError, pluginapi.ErrorBody{Error: err.Error(), Code: "internal"})
	}
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return &apiError{Status: 400, Code: "bad_request", Msg: "invalid JSON: " + err.Error()}
	}
	return nil
}

type handlerFunc func(w http.ResponseWriter, r *http.Request) error

// API serves /api/v1/plugins/clamav/api/… (the core strips the prefix and
// only lets administrators through; the check here is a second line).
func (p *plugin) API() http.Handler {
	mux := http.NewServeMux()
	h := func(fn handlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if _, admin, _ := pluginsdk.Identity(r); !admin {
				writeJSON(w, http.StatusForbidden, pluginapi.ErrorBody{Error: "administrator rights required", Code: "admin_required"})
				return
			}
			if err := fn(w, r); err != nil {
				writeErr(w, err)
			}
		}
	}
	mux.HandleFunc("GET /status", h(p.apiStatus))
	mux.HandleFunc("GET /detections", h(p.apiDetections))
	mux.HandleFunc("DELETE /detections", h(func(w http.ResponseWriter, r *http.Request) error {
		p.det.Clear()
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
	mux.HandleFunc("GET /quarantine", h(p.apiQuarantine))
	mux.HandleFunc("POST /quarantine/{id}/restore", h(p.apiQuarantineRestore))
	mux.HandleFunc("DELETE /quarantine/{id}", h(p.apiQuarantineDelete))
	mux.HandleFunc("DELETE /quarantine", h(p.apiQuarantineClear))
	mux.HandleFunc("GET /runs", h(func(w http.ResponseWriter, r *http.Request) error {
		writeJSON(w, 200, map[string]any{"runs": p.ops.History()})
		return nil
	}))
	mux.HandleFunc("GET /runs/{id}", h(func(w http.ResponseWriter, r *http.Request) error {
		run := p.ops.GetRun(r.PathValue("id"))
		if run == nil {
			return errNotFound
		}
		out := *run
		out.Log = run.LogLines()
		writeJSON(w, 200, map[string]any{"run": out})
		return nil
	}))
	mux.HandleFunc("POST /scan", h(p.apiScan))
	mux.HandleFunc("POST /scan/cancel", h(func(w http.ResponseWriter, r *http.Request) error {
		if !p.ops.Cancel(opScan) {
			return &apiError{Status: 409, Code: "not_running", Msg: p.tr("Es läuft kein Scan", "no scan is running")}
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
	mux.HandleFunc("POST /update", h(func(w http.ResponseWriter, r *http.Request) error {
		run, err := p.ops.Start(opUpdate, scanRequest{}, "manual")
		if err != nil {
			return err
		}
		writeJSON(w, 202, map[string]any{"run": run.summary()})
		return nil
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, pluginapi.ErrorBody{Error: "unknown endpoint", Code: "not_found"})
	})
	return mux
}

func (p *plugin) apiStatus(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	st := p.state.Get()
	info := p.clamdStatus(ctx)
	s := p.currentSettings()
	shares := p.cachedShares(ctx)
	type shareView struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Path     string `json:"path"`
		Enabled  bool   `json:"enabled"`
		OnAccess bool   `json:"on_access"`
		Action   string `json:"infected_action,omitempty"`
	}
	views := []shareView{}
	for _, sh := range shares {
		v := shareView{ID: sh.ID, Name: sh.Name, Path: sh.Path, Enabled: sh.Enabled, OnAccess: sh.Enabled && sh.SMB && sh.Options["on_access"] == true}
		if v.OnAccess {
			v.Action, _ = sh.Options["infected_action"].(string)
			if v.Action == "" {
				v.Action = "quarantine"
			}
		}
		views = append(views, v)
	}
	p.collectLogDetections(ctx)
	_, aaErr := statFile(p.paths.AAProfile)
	out := map[string]any{
		"version":         Version,
		"core_version":    p.env.CoreVersion,
		"locale":          p.locale,
		"installed":       st.Installed,
		"clamd":           info,
		"db_present":      p.dbPresent(),
		"vfs_module":      p.vfsModulePresent(),
		"on_access":       p.onAccess(ctx, info.Running),
		"apparmor":        aaErr == nil,
		"shares":          views,
		"settings":        map[string]any{"scan_action": s.ScanAction, "max_file_mb": s.MaxFileMB, "max_db_age_days": s.MaxDBAgeDays, "block_on_error": s.BlockOnError},
		"detections_24h":  len(p.det.Since(time.Now().Add(-24 * time.Hour))),
		"quarantine":      len(p.quar.List(p.quar.Stores(ctx, p))),
		"scan_running":    p.ops.Running(opScan) != nil,
		"update_running":  p.ops.Running(opUpdate) != nil,
		"last_scan":       p.ops.LastRun(opScan),
		"last_update":     p.ops.LastRun(opUpdate),
		"quarantine_dirs": p.quar.Stores(ctx, p),
	}
	if !info.DBTime.IsZero() {
		out["db_age_hours"] = int(time.Since(info.DBTime).Hours())
	}
	writeJSON(w, 200, out)
	return nil
}

func (p *plugin) apiDetections(w http.ResponseWriter, r *http.Request) error {
	p.collectLogDetections(r.Context())
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	list := p.det.List(limit)
	if list == nil {
		list = []detection{}
	}
	writeJSON(w, 200, map[string]any{"detections": list})
	return nil
}

// quarantineItems lists the quarantine of all stores.
func (p *plugin) quarantineItems(r *http.Request) []qItem {
	items := p.quar.List(p.quar.Stores(r.Context(), p))
	if items == nil {
		items = []qItem{}
	}
	return items
}

func (p *plugin) apiQuarantine(w http.ResponseWriter, r *http.Request) error {
	p.collectLogDetections(r.Context())
	writeJSON(w, 200, map[string]any{"items": p.quarantineItems(r)})
	return nil
}

func (p *plugin) apiQuarantineRestore(w http.ResponseWriter, r *http.Request) error {
	it, err := p.quar.Find(p.quar.Stores(r.Context(), p), r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := p.quar.Restore(it); err != nil {
		if errors.Is(err, errConflict) {
			return err
		}
		return &apiError{Status: 409, Code: "restore_failed", Msg: err.Error()}
	}
	writeJSON(w, 200, map[string]any{"restored": it.Original})
	return nil
}

func (p *plugin) apiQuarantineDelete(w http.ResponseWriter, r *http.Request) error {
	it, err := p.quar.Find(p.quar.Stores(r.Context(), p), r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := p.quar.Delete(it); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (p *plugin) apiQuarantineClear(w http.ResponseWriter, r *http.Request) error {
	deleted := 0
	for _, it := range p.quar.List(p.quar.Stores(r.Context(), p)) {
		item := it
		if p.quar.Delete(&item) == nil {
			deleted++
		}
	}
	writeJSON(w, 200, map[string]any{"deleted": deleted})
	return nil
}

func (p *plugin) apiScan(w http.ResponseWriter, r *http.Request) error {
	var req scanRequest
	if err := decodeBody(w, r, &req); err != nil {
		return err
	}
	// validate the target before the run starts so the form gets the error
	if _, _, err := p.resolveTargets(r.Context(), req); err != nil {
		return err
	}
	run, err := p.ops.Start(opScan, req, "manual")
	if err != nil {
		return err
	}
	writeJSON(w, 202, map[string]any{"run": run.summary()})
	return nil
}
