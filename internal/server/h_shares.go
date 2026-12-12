package server

import (
	"net/http"

	"simplenas/internal/shares"
)

type shareResponse struct {
	*shares.Share
	Connect shares.ConnectInfo `json:"connect"`
}

func (s *Server) shareResp(sh *shares.Share) shareResponse {
	return shareResponse{Share: sh, Connect: s.shares.Connect(sh)}
}

func (s *Server) handleListShares(w http.ResponseWriter, r *http.Request) {
	list, err := s.shares.List()
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]shareResponse, 0, len(list))
	for _, sh := range list {
		out = append(out, s.shareResp(sh))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetShare(w http.ResponseWriter, r *http.Request) {
	sh, err := s.shares.Get(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.shareResp(sh))
}

func (s *Server) handleCreateShare(w http.ResponseWriter, r *http.Request) {
	var spec shares.Spec
	if !decode(w, r, &spec) {
		return
	}
	sh, err := s.shares.Create(r.Context(), spec)
	if err != nil && sh == nil {
		fail(w, err)
		return
	}
	resp := map[string]any{"share": s.shareResp(sh)}
	if err != nil {
		resp["warning"] = err.Error()
	}
	s.log.Info("share created", "share", sh.Name, "path", sh.Path, "by", principalFrom(r).Username)
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleUpdateShare(w http.ResponseWriter, r *http.Request) {
	var spec shares.Spec
	if !decode(w, r, &spec) {
		return
	}
	sh, err := s.shares.Update(r.Context(), r.PathValue("id"), spec)
	if err != nil && sh == nil {
		fail(w, err)
		return
	}
	resp := map[string]any{"share": s.shareResp(sh)}
	if err != nil {
		resp["warning"] = err.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDeleteShare(w http.ResponseWriter, r *http.Request) {
	if err := s.shares.Delete(r.Context(), r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleApplyShares(w http.ResponseWriter, r *http.Request) {
	if err := s.shares.Apply(r.Context()); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
