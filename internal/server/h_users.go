package server

import (
	"net/http"
	"simplenas/pkg/pluginapi"

	"simplenas/internal/ldap"
)

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.ldap.ListUsers()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, users)
}

func (s *Server) handleGetUser(w http.ResponseWriter, r *http.Request) {
	u, err := s.ldap.GetUser(r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var spec ldap.UserSpec
	if !decode(w, r, &spec) {
		return
	}
	u, err := s.users.Create(spec)
	if err != nil {
		if u != nil {
			// created, but home failed: report as 207-ish success with warning
			writeJSON(w, http.StatusCreated, map[string]any{"user": u, "warning": err.Error()})
			return
		}
		fail(w, err)
		return
	}
	s.log.Info("user created", "user", u.Username, "by", principalFrom(r).Username)
	writeJSON(w, http.StatusCreated, map[string]any{"user": u})
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var spec ldap.UserSpec
	if !decode(w, r, &spec) {
		return
	}
	p := principalFrom(r)
	if !p.Local && p.Username == name && (!spec.Admin || spec.Disabled) {
		badRequest(w, "you cannot remove your own administrator rights or disable yourself")
		return
	}
	u, err := s.users.Update(name, spec)
	if err != nil {
		fail(w, err)
		return
	}
	if spec.Disabled || !spec.Admin {
		s.auth.Revoke(name)
	}
	s.log.Info("user updated", "user", name, "by", p.Username)
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p := principalFrom(r)
	if !p.Local && p.Username == name {
		badRequest(w, "you cannot delete yourself")
		return
	}
	deleteHome := r.URL.Query().Get("delete_home") == "1" || r.URL.Query().Get("delete_home") == "true"
	if err := s.users.Delete(name, deleteHome); err != nil {
		fail(w, err)
		return
	}
	s.auth.Revoke(name)
	if err := s.shares.RemoveSubject(bg(r), "user:"+name); err != nil {
		s.log.Warn("prune share ACLs", "user", name, "err", err)
	}
	s.log.Info("user deleted", "user", name, "home_deleted", deleteHome, "by", p.Username)
	s.emit(pluginapi.EventUserDeleted, map[string]any{"username": name})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSetPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := s.ldap.SetPassword(r.PathValue("name"), req.Password); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListGroups(w http.ResponseWriter, r *http.Request) {
	groups, err := s.ldap.ListGroups()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, groups)
}

func (s *Server) handleCreateGroup(w http.ResponseWriter, r *http.Request) {
	var spec ldap.GroupSpec
	if !decode(w, r, &spec) {
		return
	}
	g, err := s.users.CreateGroup(spec)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, g)
}

func (s *Server) handleUpdateGroup(w http.ResponseWriter, r *http.Request) {
	var spec ldap.GroupSpec
	if !decode(w, r, &spec) {
		return
	}
	name := r.PathValue("name")
	before, _ := s.ldap.GetGroup(name)
	g, err := s.users.UpdateGroup(name, spec)
	if err != nil {
		fail(w, err)
		return
	}
	// Sessions carry group memberships; log out everyone whose membership changed.
	if before != nil {
		for _, u := range symmetricDiff(before.Members, g.Members) {
			s.auth.Revoke(u)
		}
	}
	writeJSON(w, http.StatusOK, g)
}

func (s *Server) handleDeleteGroup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	before, _ := s.ldap.GetGroup(name)
	if err := s.users.DeleteGroup(name); err != nil {
		fail(w, err)
		return
	}
	if before != nil {
		for _, u := range before.Members {
			s.auth.Revoke(u)
		}
	}
	if err := s.shares.RemoveSubject(bg(r), "group:"+name); err != nil {
		s.log.Warn("prune share ACLs", "group", name, "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func symmetricDiff(a, b []string) []string {
	in := map[string]int{}
	for _, x := range a {
		in[x] |= 1
	}
	for _, x := range b {
		in[x] |= 2
	}
	var out []string
	for x, m := range in {
		if m != 3 {
			out = append(out, x)
		}
	}
	return out
}
