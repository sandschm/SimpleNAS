package server

import (
	"net/http"
	"os"
	"strings"

	"simplenas/internal/ldap"
	"simplenas/internal/shares"
	"simplenas/pkg/pluginapi"
)

func (s *Server) handlePublicInfo(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	writeJSON(w, http.StatusOK, map[string]any{
		"hostname":    strings.Split(host, ".")[0],
		"version":     s.version,
		"https":       r.TLS != nil,
		"maintenance": s.maintenance(),
		"protocols":   []int{pluginapi.Protocol},
	})
}

// handlePublicUpdate exposes the progress of a running update or rollback
// without a session: install.sh restarts the daemon, which drops all
// sessions, and the UI still has to show how the run ended.
func (s *Server) handlePublicUpdate(w http.ResponseWriter, r *http.Request) {
	v := s.update.View(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"current": v.Current, "status": v.Status})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decode(w, r, &req) {
		return
	}
	req.Username = strings.TrimSpace(strings.ToLower(req.Username))
	sess, err := s.auth.Login(req.Username, req.Password, clientIP(r))
	if err != nil {
		s.log.Warn("login failed", "user", req.Username, "ip", clientIP(r), "err", err)
		fail(w, err)
		return
	}
	s.setCookie(w, r, sess.ID)
	writeJSON(w, http.StatusOK, map[string]any{"user": sess.Principal, "csrf": sess.CSRF})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.auth.Logout(c.Value)
	}
	s.clearCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	if sess == nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "session expired")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": sess.Principal, "csrf": sess.CSRF})
}

func (s *Server) handleOwnPassword(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	if p.Local {
		badRequest(w, "the local administrator password is changed under settings")
		return
	}
	var req struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if !decode(w, r, &req) {
		return
	}
	if _, err := s.ldap.Authenticate(p.Username, req.Current); err != nil {
		fail(w, ldap.ErrInvalidCreds)
		return
	}
	if err := s.ldap.SetPassword(p.Username, req.New); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleMyShares lists shares the current user can reach.
func (s *Server) handleMyShares(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	list, err := s.shares.List()
	if err != nil {
		fail(w, err)
		return
	}
	type item struct {
		*shares.Share
		Write   bool               `json:"write"`
		Connect shares.ConnectInfo `json:"connect"`
	}
	out := []item{}
	for _, sh := range list {
		if !sh.Enabled {
			continue
		}
		read, write := sh.Access(p.Username, p.Groups)
		if p.IsAdmin() {
			read, write = true, true
		}
		if !read {
			continue
		}
		out = append(out, item{Share: sh, Write: write, Connect: s.shares.Connect(sh)})
	}
	writeJSON(w, http.StatusOK, out)
}
