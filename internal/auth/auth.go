// Package auth implements web sessions for LDAP users and the local
// emergency administrator.
package auth

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"simplenas/internal/config"
	"simplenas/internal/ldap"
)

// Role of a logged-in principal.
type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

// Errors.
var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrTooManyAttempts    = errors.New("too many failed attempts, try again later")
	ErrDisabled           = errors.New("account disabled")
)

// Principal is the identity attached to a session.
type Principal struct {
	Username    string   `json:"username"`
	DisplayName string   `json:"display_name"`
	Role        Role     `json:"role"`
	Groups      []string `json:"groups"`
	UID         int      `json:"uid"`
	GID         int      `json:"gid"`
	Home        string   `json:"home,omitempty"`
	Local       bool     `json:"local"`
}

// IsAdmin reports whether the principal has administrative rights.
func (p Principal) IsAdmin() bool { return p.Role == RoleAdmin }

// Session is a logged-in browser session.
type Session struct {
	ID        string
	CSRF      string
	Principal Principal
	Created   time.Time
	Expires   time.Time
}

type attempt struct {
	count int
	last  time.Time
}

// Manager stores sessions in memory.
type Manager struct {
	cfg  *config.Config
	ldap *ldap.Client
	ttl  time.Duration

	mu       sync.Mutex
	sessions map[string]*Session
	attempts map[string]*attempt
}

// New creates a manager.
func New(cfg *config.Config, l *ldap.Client) *Manager {
	ttl := time.Duration(cfg.Session.TTLHours) * time.Hour
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	m := &Manager{cfg: cfg, ldap: l, ttl: ttl, sessions: map[string]*Session{}, attempts: map[string]*attempt{}}
	go m.janitor()
	return m
}

func (m *Manager) janitor() {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for range t.C {
		now := time.Now()
		m.mu.Lock()
		for id, s := range m.sessions {
			if now.After(s.Expires) {
				delete(m.sessions, id)
			}
		}
		for ip, a := range m.attempts {
			if now.Sub(a.last) > 15*time.Minute {
				delete(m.attempts, ip)
			}
		}
		m.mu.Unlock()
	}
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

const (
	maxFailures  = 5
	lockoutDelay = time.Minute
)

func (m *Manager) blocked(ip string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.attempts[ip]
	if !ok {
		return false
	}
	if a.count >= maxFailures && time.Since(a.last) < lockoutDelay {
		return true
	}
	if time.Since(a.last) >= lockoutDelay {
		a.count = 0
	}
	return false
}

func (m *Manager) recordFailure(ip string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.attempts[ip]
	if !ok {
		a = &attempt{}
		m.attempts[ip] = a
	}
	a.count++
	a.last = time.Now()
}

func (m *Manager) clearFailures(ip string) {
	m.mu.Lock()
	delete(m.attempts, ip)
	m.mu.Unlock()
}

// Login authenticates and creates a session. ip is used for rate limiting.
func (m *Manager) Login(username, password, ip string) (*Session, error) {
	if m.blocked(ip) {
		return nil, ErrTooManyAttempts
	}
	p, err := m.authenticate(username, password)
	if err != nil {
		if !errors.Is(err, ErrDisabled) {
			m.recordFailure(ip)
		}
		return nil, err
	}
	m.clearFailures(ip)
	now := time.Now()
	s := &Session{
		ID:        randomToken(32),
		CSRF:      randomToken(24),
		Principal: *p,
		Created:   now,
		Expires:   now.Add(m.ttl),
	}
	m.mu.Lock()
	m.sessions[s.ID] = s
	m.mu.Unlock()
	return s, nil
}

func (m *Manager) authenticate(username, password string) (*Principal, error) {
	if username == "" || password == "" {
		return nil, ErrInvalidCredentials
	}
	la := m.cfg.LocalAdmin
	if la.Enabled && la.Username != "" && username == la.Username && la.PasswordHash != "" {
		if err := bcrypt.CompareHashAndPassword([]byte(la.PasswordHash), []byte(password)); err == nil {
			return &Principal{Username: username, DisplayName: "Local administrator", Role: RoleAdmin, Groups: []string{}, Local: true}, nil
		}
		return nil, ErrInvalidCredentials
	}
	if m.ldap == nil {
		return nil, ErrInvalidCredentials
	}
	u, err := m.ldap.Authenticate(username, password)
	if err != nil {
		switch {
		case errors.Is(err, ldap.ErrInvalidCreds):
			return nil, ErrInvalidCredentials
		case errors.Is(err, ldap.ErrDisabled):
			return nil, ErrDisabled
		default:
			return nil, err
		}
	}
	role := RoleUser
	if u.Admin {
		role = RoleAdmin
	}
	return &Principal{
		Username: u.Username, DisplayName: u.DisplayName, Role: role,
		Groups: u.Groups, UID: u.UID, GID: u.GID, Home: u.Home,
	}, nil
}

// Get returns a live session.
func (m *Manager) Get(id string) (*Session, bool) {
	if id == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, false
	}
	if time.Now().After(s.Expires) {
		delete(m.sessions, id)
		return nil, false
	}
	s.Expires = time.Now().Add(m.ttl)
	return s, true
}

// Logout removes a session.
func (m *Manager) Logout(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}

// Revoke ends all sessions of a user (after disable/delete/role change).
func (m *Manager) Revoke(username string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, s := range m.sessions {
		if s.Principal.Username == username && !s.Principal.Local {
			delete(m.sessions, id)
		}
	}
}

// HashPassword returns a bcrypt hash for the local administrator.
func HashPassword(pw string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	return string(b), err
}
