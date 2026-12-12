// Package state persists small JSON documents (shares, mounts, ...) under
// the daemon's state directory with a process-wide lock per document.
package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"simplenas/internal/sysutil"
)

// Store keeps JSON documents in a directory.
type Store struct {
	dir   string
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// New returns a store rooted at dir (created on demand).
func New(dir string) *Store {
	return &Store{dir: dir, locks: map[string]*sync.Mutex{}}
}

// Dir returns the state directory.
func (s *Store) Dir() string { return s.dir }

func (s *Store) lock(name string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.locks[name]
	if !ok {
		l = &sync.Mutex{}
		s.locks[name] = l
	}
	return l
}

// Lock acquires the per-document mutex; the caller must call the returned
// function to release it.
func (s *Store) Lock(name string) func() {
	l := s.lock(name)
	l.Lock()
	return l.Unlock
}

func (s *Store) path(name string) string { return filepath.Join(s.dir, name+".json") }

// Load decodes the document into v. A missing document leaves v untouched
// and returns nil.
func (s *Store) Load(name string, v any) error {
	data, err := os.ReadFile(s.path(name))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, v)
}

// Save encodes v and writes it atomically (mode 0600).
func (s *Store) Save(name string, v any) error {
	if err := os.MkdirAll(s.dir, 0o750); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return sysutil.WriteFileAtomic(s.path(name), append(data, '\n'), 0o600)
}
