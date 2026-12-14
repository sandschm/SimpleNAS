package scheduler

import (
	"errors"
	"net/http"

	"simplenas/internal/httpx"
)

// RegisterRoutes mounts the scheduler API on mux. adm wraps every handler
// (admin authentication); nil means no wrapping.
func (s *Scheduler) RegisterRoutes(mux *http.ServeMux, adm func(http.HandlerFunc) http.HandlerFunc) {
	if adm == nil {
		adm = func(h http.HandlerFunc) http.HandlerFunc { return h }
	}
	mux.HandleFunc("GET /api/v1/jobs", adm(s.handleKinds))
	mux.HandleFunc("GET /api/v1/schedules", adm(s.handleList))
	mux.HandleFunc("POST /api/v1/schedules", adm(s.handleCreate))
	mux.HandleFunc("GET /api/v1/schedules/{id}", adm(s.handleGet))
	mux.HandleFunc("PUT /api/v1/schedules/{id}", adm(s.handleUpdate))
	mux.HandleFunc("DELETE /api/v1/schedules/{id}", adm(s.handleDelete))
	mux.HandleFunc("POST /api/v1/schedules/{id}/run", adm(s.handleRun))
	mux.HandleFunc("GET /api/v1/schedules/{id}/runs", adm(s.handleRuns))
}

// writeErr maps scheduler errors to API error codes.
func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.Error(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrUnknownKind):
		httpx.Error(w, http.StatusBadRequest, "unknown_kind", err.Error())
	case errors.Is(err, ErrInvalidCron):
		httpx.Error(w, http.StatusBadRequest, "invalid_cron", err.Error())
	case errors.Is(err, ErrInvalidParams):
		httpx.Error(w, http.StatusBadRequest, "invalid_params", err.Error())
	case errors.Is(err, ErrRunning):
		httpx.Error(w, http.StatusConflict, "running", err.Error())
	case errors.Is(err, ErrInvalidSpec):
		httpx.BadRequest(w, err.Error())
	default:
		httpx.Error(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func (s *Scheduler) handleKinds(w http.ResponseWriter, _ *http.Request) {
	httpx.JSON(w, http.StatusOK, map[string]any{"kinds": s.Kinds()})
}

func (s *Scheduler) handleList(w http.ResponseWriter, _ *http.Request) {
	list, err := s.List()
	if err != nil {
		writeErr(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"schedules": list})
}

func (s *Scheduler) handleCreate(w http.ResponseWriter, r *http.Request) {
	var spec Spec
	if !httpx.Decode(w, r, &spec) {
		return
	}
	sc, err := s.Create(spec)
	if err != nil {
		writeErr(w, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, sc)
}

func (s *Scheduler) handleGet(w http.ResponseWriter, r *http.Request) {
	sc, err := s.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, sc)
}

func (s *Scheduler) handleUpdate(w http.ResponseWriter, r *http.Request) {
	var spec Spec
	if !httpx.Decode(w, r, &spec) {
		return
	}
	sc, err := s.Update(r.PathValue("id"), spec)
	if err != nil {
		writeErr(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, sc)
}

func (s *Scheduler) handleDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Delete(r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Scheduler) handleRun(w http.ResponseWriter, r *http.Request) {
	runID, err := s.RunNow(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	httpx.JSON(w, http.StatusAccepted, map[string]string{"run_id": runID})
}

func (s *Scheduler) handleRuns(w http.ResponseWriter, r *http.Request) {
	runs, err := s.Runs(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if runs == nil {
		runs = []Run{}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"runs": runs})
}
