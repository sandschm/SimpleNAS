package update

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"simplenas/internal/httpx"
)

// RegisterRoutes mounts the update API on mux; adm wraps every handler
// with the server's admin authentication.
//
//	GET  /api/v1/system/update           View
//	POST /api/v1/system/update/check     View (after contacting the source)
//	POST /api/v1/system/update/install   {"version":"v0.3.0","upgrade":false} -> 202 View
//	POST /api/v1/system/update/upload    multipart: package, [sha256], [upgrade=true] -> 202 View
//	POST /api/v1/system/update/rollback  202 View
func (m *Manager) RegisterRoutes(mux *http.ServeMux, adm func(http.HandlerFunc) http.HandlerFunc) {
	if adm == nil {
		adm = func(h http.HandlerFunc) http.HandlerFunc { return h }
	}
	mux.HandleFunc("GET /api/v1/system/update", adm(func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusOK, m.View(r.Context()))
	}))
	mux.HandleFunc("POST /api/v1/system/update/check", adm(func(w http.ResponseWriter, r *http.Request) {
		// The view carries check_error; the request itself succeeded.
		v, _ := m.Check(r.Context())
		httpx.JSON(w, http.StatusOK, v)
	}))
	mux.HandleFunc("POST /api/v1/system/update/install", adm(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Version string `json:"version"`
			Upgrade bool   `json:"upgrade"`
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, httpx.MaxBody))
		if err != nil {
			httpx.BadRequest(w, "read body: "+err.Error())
			return
		}
		if strings.TrimSpace(string(raw)) != "" {
			r.Body = io.NopCloser(strings.NewReader(string(raw)))
			if !httpx.Decode(w, r, &body) {
				return
			}
		}
		ctx := context.WithoutCancel(r.Context())
		if err := m.Install(ctx, body.Version, body.Upgrade); err != nil {
			m.writeErr(w, err)
			return
		}
		httpx.JSON(w, http.StatusAccepted, m.View(ctx))
	}))
	mux.HandleFunc("POST /api/v1/system/update/upload", adm(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, MaxPackageBytes+1<<20)
		mr, err := r.MultipartReader()
		if err != nil {
			httpx.BadRequest(w, "multipart form expected: "+err.Error())
			return
		}
		if err := os.MkdirAll(m.updateDir(), 0o700); err != nil {
			httpx.Error(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		tmp := filepath.Join(m.updateDir(), ".upload.tar.gz")
		var (
			sha, upgrade string
			gotFile      bool
		)
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				os.Remove(tmp)
				httpx.BadRequest(w, "read multipart: "+err.Error())
				return
			}
			switch part.FormName() {
			case "package":
				if err := saveUpload(part, tmp, MaxPackageBytes); err != nil {
					os.Remove(tmp)
					httpx.Error(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
					return
				}
				gotFile = true
			case "sha256":
				sha = readField(part)
			case "upgrade":
				upgrade = readField(part)
			}
		}
		if !gotFile {
			httpx.BadRequest(w, "form field 'package' is required")
			return
		}
		ctx := context.WithoutCancel(r.Context())
		if err := m.InstallFile(ctx, tmp, sha, upgrade == "true" || upgrade == "1"); err != nil {
			os.Remove(tmp)
			m.writeErr(w, err)
			return
		}
		httpx.JSON(w, http.StatusAccepted, m.View(ctx))
	}))
	mux.HandleFunc("POST /api/v1/system/update/rollback", adm(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithoutCancel(r.Context())
		if err := m.Rollback(ctx); err != nil {
			m.writeErr(w, err)
			return
		}
		httpx.JSON(w, http.StatusAccepted, m.View(ctx))
	}))
}

func (m *Manager) writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrRunning):
		httpx.Error(w, http.StatusConflict, "update_running", err.Error())
	case errors.Is(err, ErrUpgradeRequired):
		httpx.Error(w, http.StatusConflict, "upgrade_required", err.Error())
	case errors.Is(err, ErrNoRollback):
		httpx.Error(w, http.StatusConflict, "no_rollback", err.Error())
	case errors.Is(err, ErrNoSource):
		httpx.Error(w, http.StatusConflict, "no_source", err.Error())
	case errors.Is(err, ErrUnknownVersion):
		httpx.Error(w, http.StatusNotFound, "unknown_version", err.Error())
	case errors.Is(err, ErrNoAsset):
		httpx.Error(w, http.StatusConflict, "no_asset", err.Error())
	case errors.Is(err, ErrChecksum):
		httpx.Error(w, http.StatusBadRequest, "checksum_mismatch", err.Error())
	case errors.Is(err, ErrBadArchive), errors.Is(err, ErrNoInstaller):
		httpx.Error(w, http.StatusBadRequest, "bad_package", err.Error())
	default:
		httpx.Error(w, http.StatusInternalServerError, "update_failed", err.Error())
	}
}

func saveUpload(part *multipart.Part, dst string, max int64) error {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(part, max+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n > max {
		return errors.New("package exceeds 200 MB")
	}
	return nil
}

func readField(part *multipart.Part) string {
	b, _ := io.ReadAll(io.LimitReader(part, 4096))
	return strings.TrimSpace(string(b))
}
