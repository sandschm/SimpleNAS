package plugins

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"simplenas/internal/state"
)

func TestStore(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(state.New(dir))
	recs, err := s.Records()
	if err != nil || len(recs) != 0 {
		t.Fatalf("empty: %v %v", recs, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := s.Update("b", func(r *Record) *Record {
		if r != nil {
			t.Fatal("expected nil record")
		}
		return &Record{ID: "b", Version: "0.1.0", InstalledAt: now}
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Update("a", func(r *Record) *Record { return &Record{ID: "a", Version: "1.0.0", Enabled: true} })
	recs, _ = s.Records()
	if len(recs) != 2 || !recs["a"].Enabled || recs["b"].Version != "0.1.0" {
		t.Fatalf("records: %+v", recs)
	}
	// stored sorted by id
	data, _ := os.ReadFile(filepath.Join(dir, "plugins.json"))
	if string(data) == "" || indexOf(string(data), `"id": "a"`) > indexOf(string(data), `"id": "b"`) {
		t.Errorf("not sorted: %s", data)
	}
	_ = s.Update("a", func(r *Record) *Record { return nil })
	recs, _ = s.Records()
	if _, ok := recs["a"]; ok {
		t.Error("delete failed")
	}
	// settings
	if m, err := s.Settings("b"); err != nil || m != nil {
		t.Fatalf("no settings yet: %v %v", m, err)
	}
	if err := s.SaveSettings("b", map[string]any{"x": 1, "secret": "s"}); err != nil {
		t.Fatal(err)
	}
	m, err := s.Settings("b")
	if err != nil || m["x"] != float64(1) || m["secret"] != "s" {
		t.Fatalf("settings: %v %v", m, err)
	}
	st, _ := os.Stat(filepath.Join(dir, "plugins", "b", "settings.json"))
	if st.Mode().Perm() != 0o600 {
		t.Errorf("settings mode %v", st.Mode())
	}
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestLogRing(t *testing.T) {
	var sunk []string
	r := NewLogRing(3, func(l string) { sunk = append(sunk, l) })
	_, _ = r.Write([]byte("one\ntwo\nthr"))
	_, _ = r.Write([]byte("ee\r\nfour\n"))
	got := r.Lines(0)
	if len(got) != 3 || got[0] != "two" || got[2] != "four" {
		t.Errorf("lines %q", got)
	}
	if len(sunk) != 4 || sunk[2] != "three" {
		t.Errorf("sink %q", sunk)
	}
	if l := r.Lines(1); len(l) != 1 || l[0] != "four" {
		t.Errorf("tail %q", l)
	}
	r.Add("core note")
	if l := r.Lines(10); len(l) != 3 || l[2] != "core note" {
		t.Errorf("add %q", l)
	}
}
