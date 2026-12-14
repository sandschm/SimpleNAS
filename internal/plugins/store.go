package plugins

import (
	"sort"
	"time"

	"simplenas/internal/state"
)

const recordsDoc = "plugins"

// Record is the persisted state of one installed plugin.
type Record struct {
	ID            string    `json:"id"`
	Version       string    `json:"version"`
	Enabled       bool      `json:"enabled"`
	InstalledAt   time.Time `json:"installed_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	InstalledHook bool      `json:"installed_hook"` // POST /v1/lifecycle/install succeeded
	Packages      []string  `json:"packages,omitempty"`
	Source        string    `json:"source,omitempty"` // upload | catalog | url | cli
}

// Store persists plugin records and settings in the state directory.
type Store struct {
	st *state.Store
}

// NewStore wraps a state store.
func NewStore(st *state.Store) *Store { return &Store{st: st} }

// Records loads all records.
func (s *Store) Records() (map[string]*Record, error) {
	var list []*Record
	if err := s.st.Load(recordsDoc, &list); err != nil {
		return nil, err
	}
	out := make(map[string]*Record, len(list))
	for _, r := range list {
		out[r.ID] = r
	}
	return out, nil
}

// SaveRecords writes all records (sorted by id).
func (s *Store) SaveRecords(recs map[string]*Record) error {
	list := make([]*Record, 0, len(recs))
	for _, r := range recs {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return s.st.Save(recordsDoc, list)
}

// Update applies fn to the record of id under the document lock and saves.
// fn receives nil when the record does not exist and may return a new one.
func (s *Store) Update(id string, fn func(r *Record) *Record) error {
	unlock := s.st.Lock(recordsDoc)
	defer unlock()
	recs, err := s.Records()
	if err != nil {
		return err
	}
	r := fn(recs[id])
	if r == nil {
		delete(recs, id)
	} else {
		recs[id] = r
	}
	return s.SaveRecords(recs)
}

func settingsDoc(id string) string { return "plugins/" + id + "/settings" }

// Settings loads the stored settings of a plugin (nil when none).
func (s *Store) Settings(id string) (map[string]any, error) {
	var m map[string]any
	if err := s.st.Load(settingsDoc(id), &m); err != nil {
		return nil, err
	}
	return m, nil
}

// SaveSettings stores settings (mode 0600 via the state store).
func (s *Store) SaveSettings(id string, v map[string]any) error {
	return s.st.Save(settingsDoc(id), v)
}
