package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"simplenas/internal/httpx"
)

// RegisterRoutes mounts the backup API on mux. adm wraps every handler with
// the server's admin authentication.
//
//	GET    /api/v1/system/backups          {"backups":[Info...]}
//	POST   /api/v1/system/backups          body optional {"reason":"..."} -> 201 Info
//	GET    /api/v1/system/backups/{name}   download
//	DELETE /api/v1/system/backups/{name}   204
func RegisterRoutes(mux *http.ServeMux, adm func(http.HandlerFunc) http.HandlerFunc, o Options) {
	if adm == nil {
		adm = func(h http.HandlerFunc) http.HandlerFunc { return h }
	}
	mux.HandleFunc("GET /api/v1/system/backups", adm(func(w http.ResponseWriter, r *http.Request) {
		list, err := List(o.outDir())
		if err != nil {
			httpx.Error(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"backups": list})
	}))
	mux.HandleFunc("POST /api/v1/system/backups", adm(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Reason string `json:"reason"`
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, httpx.MaxBody))
		if err != nil {
			httpx.BadRequest(w, "read body: "+err.Error())
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&body); err != nil {
				httpx.BadRequest(w, "invalid JSON: "+err.Error())
				return
			}
		}
		opts := o
		opts.Reason = strings.TrimSpace(body.Reason)
		if opts.Reason == "" {
			opts.Reason = "manual"
		}
		// Finish even when the browser gives up: a half-written archive is
		// never left behind, but the work should not be wasted either.
		info, err := Create(context.WithoutCancel(r.Context()), opts)
		if err != nil {
			httpx.Error(w, http.StatusInternalServerError, "backup_failed", err.Error())
			return
		}
		httpx.JSON(w, http.StatusCreated, info)
	}))
	mux.HandleFunc("GET /api/v1/system/backups/{name}", adm(func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		info, err := Stat(o.outDir(), name)
		if err != nil {
			writeErr(w, err)
			return
		}
		f, err := os.Open(info.Path)
		if err != nil {
			writeErr(w, err)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, name, info.Created, f)
	}))
	mux.HandleFunc("DELETE /api/v1/system/backups/{name}", adm(func(w http.ResponseWriter, r *http.Request) {
		if err := Delete(o.outDir(), r.PathValue("name")); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrBadName):
		httpx.Error(w, http.StatusBadRequest, "invalid_name", err.Error())
	case errors.Is(err, ErrNotFound), errors.Is(err, os.ErrNotExist):
		httpx.Error(w, http.StatusNotFound, "not_found", "backup not found")
	default:
		httpx.Error(w, http.StatusInternalServerError, "internal", err.Error())
	}
}
