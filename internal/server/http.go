package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"

	"simplenas/internal/auth"
	"simplenas/internal/docker"
	"simplenas/internal/files"
	"simplenas/internal/httpx"
	"simplenas/internal/ldap"
	"simplenas/internal/shares"
	"simplenas/internal/storage"
	"simplenas/internal/sysutil"
	"simplenas/internal/users"
)

const (
	sessionCookie = "simplenas_session"
	csrfHeader    = "X-CSRF-Token"
)

type ctxKey int

const sessionKey ctxKey = 1

func writeJSON(w http.ResponseWriter, status int, v any) { httpx.JSON(w, status, v) }

func writeError(w http.ResponseWriter, status int, code, msg string) {
	httpx.Error(w, status, code, msg)
}

// fail maps domain errors to HTTP responses.
func fail(w http.ResponseWriter, err error) {
	var cmdErr *sysutil.CmdError
	switch {
	case errors.Is(err, ldap.ErrNotFound), errors.Is(err, shares.ErrNotFound), errors.Is(err, storage.ErrNotFound), errors.Is(err, files.ErrNotFound), errors.Is(err, docker.ErrProjectNotFound), errors.Is(err, docker.ErrImageNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, docker.ErrImageInUse):
		writeError(w, http.StatusConflict, "in_use", err.Error())
	case errors.Is(err, docker.ErrInvalidProjectName):
		writeError(w, http.StatusBadRequest, "invalid_name", err.Error())
	case errors.Is(err, docker.ErrProjectExists):
		writeError(w, http.StatusConflict, "exists", err.Error())
	case errors.Is(err, docker.ErrNotManaged):
		writeError(w, http.StatusBadRequest, "not_managed", err.Error())
	case errors.Is(err, docker.ErrInvalidCompose):
		writeError(w, http.StatusBadRequest, "invalid_compose", err.Error())
	case errors.Is(err, docker.ErrNoComposeDir):
		writeError(w, http.StatusConflict, "no_compose_dir", err.Error())
	case errors.Is(err, docker.ErrNotUpdatable):
		writeError(w, http.StatusBadRequest, "not_updatable", err.Error())
	case errors.Is(err, docker.ErrUpdateRunning):
		writeError(w, http.StatusConflict, "running", err.Error())
	case errors.Is(err, users.ErrLocalAccount):
		writeError(w, http.StatusConflict, "local_account", err.Error())
	case errors.Is(err, ldap.ErrExists), errors.Is(err, shares.ErrNameTaken):
		writeError(w, http.StatusConflict, "exists", err.Error())
	case errors.Is(err, ldap.ErrInvalidName), errors.Is(err, shares.ErrInvalidName):
		writeError(w, http.StatusBadRequest, "invalid_name", err.Error())
	case errors.Is(err, ldap.ErrPasswordTooShort):
		writeError(w, http.StatusBadRequest, "password_too_short", err.Error())
	case errors.Is(err, shares.ErrBadPath), errors.Is(err, files.ErrBadPath):
		writeError(w, http.StatusBadRequest, "bad_path", err.Error())
	case errors.Is(err, shares.ErrBadSubject):
		writeError(w, http.StatusBadRequest, "bad_subject", err.Error())
	case errors.Is(err, shares.ErrBadOption):
		writeError(w, http.StatusBadRequest, "bad_plugin_option", err.Error())
	case errors.Is(err, ldap.ErrProtected):
		writeError(w, http.StatusForbidden, "protected", err.Error())
	case errors.Is(err, files.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, auth.ErrInvalidCredentials), errors.Is(err, ldap.ErrInvalidCreds):
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "invalid username or password")
	case errors.Is(err, auth.ErrDisabled), errors.Is(err, ldap.ErrDisabled):
		writeError(w, http.StatusForbidden, "disabled", "account is disabled")
	case errors.Is(err, auth.ErrTooManyAttempts):
		writeError(w, http.StatusTooManyRequests, "too_many_attempts", err.Error())
	case errors.As(err, &cmdErr):
		writeError(w, http.StatusInternalServerError, "command_failed", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func badRequest(w http.ResponseWriter, msg string) { httpx.BadRequest(w, msg) }

func decode(w http.ResponseWriter, r *http.Request, v any) bool { return httpx.Decode(w, r, v) }

func sessionFrom(r *http.Request) *auth.Session {
	s, _ := r.Context().Value(sessionKey).(*auth.Session)
	return s
}

func principalFrom(r *http.Request) auth.Principal {
	if s := sessionFrom(r); s != nil {
		return s.Principal
	}
	return auth.Principal{}
}

// bg returns a context for operations that must finish even when the
// browser disconnects (formatting, mounting, config rewrites).
func bg(r *http.Request) context.Context {
	return context.WithoutCancel(r.Context())
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// requireAuth validates the session cookie (and CSRF header on writes).
func (s *Server) requireAuth(admin bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "login required")
			return
		}
		sess, ok := s.auth.Get(c.Value)
		if !ok {
			s.clearCookie(w, r)
			writeError(w, http.StatusUnauthorized, "unauthenticated", "session expired")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get(csrfHeader) != sess.CSRF {
				writeError(w, http.StatusForbidden, "csrf", "missing or invalid CSRF token")
				return
			}
		}
		if admin && !sess.Principal.IsAdmin() {
			writeError(w, http.StatusForbidden, "admin_required", "administrator rights required")
			return
		}
		ctx := context.WithValue(r.Context(), sessionKey, sess)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) setCookie(w http.ResponseWriter, r *http.Request, value string) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", HttpOnly: true,
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", HttpOnly: true, MaxAge: -1,
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode,
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		pluginUI := strings.HasPrefix(r.URL.Path, "/plugins/")
		if pluginUI {
			// plugin pages are embedded by the SPA in an iframe (same origin)
			h.Set("X-Frame-Options", "SAMEORIGIN")
			h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; font-src 'self' data:; connect-src 'self'; frame-ancestors 'self'")
		} else {
			h.Set("X-Frame-Options", "DENY")
			if !strings.HasPrefix(r.URL.Path, "/api/") {
				h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; font-src 'self' data:; connect-src 'self'; frame-src 'self'; frame-ancestors 'none'")
			}
		}
		next.ServeHTTP(w, r)
	})
}
