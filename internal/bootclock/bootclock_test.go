package bootclock

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSave(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 14, 20, 42, 0, 0, time.UTC)
	s := &Saver{Path: filepath.Join(dir, "timesync", "clock"), Owner: filepath.Join(dir, "no-timesyncd"), Now: func() time.Time { return now }}

	// missing file and directory: created with the current time
	if wrote, err := s.Save(); err != nil || !wrote {
		t.Fatalf("first save: %v %v", wrote, err)
	}
	fi, err := os.Stat(s.Path)
	if err != nil || !fi.ModTime().Equal(now) || fi.Size() != 0 || fi.Mode().Perm() != 0o644 {
		t.Fatalf("file: %v %v", fi, err)
	}
	// later: moved forward
	now = now.Add(15 * time.Minute)
	if wrote, err := s.Save(); err != nil || !wrote {
		t.Fatalf("second save: %v %v", wrote, err)
	}
	if fi, _ := os.Stat(s.Path); !fi.ModTime().Equal(now) {
		t.Fatalf("mtime %v, want %v", fi.ModTime(), now)
	}
	// a clock that is behind (boot before NTP) never moves it back
	good := now
	now = time.Date(2026, 10, 12, 9, 0, 3, 0, time.UTC)
	if wrote, err := s.Save(); err != nil || wrote {
		t.Fatalf("save with an old clock: %v %v", wrote, err)
	}
	if fi, _ := os.Stat(s.Path); !fi.ModTime().Equal(good) {
		t.Fatalf("mtime moved back to %v", fi.ModTime())
	}
	// systemd-timesyncd installed: it owns the file, hands off
	if err := os.WriteFile(s.Owner, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	now = good.Add(time.Hour)
	if wrote, err := s.Save(); err != nil || wrote {
		t.Fatalf("save with timesyncd: %v %v", wrote, err)
	}
	if fi, _ := os.Stat(s.Path); !fi.ModTime().Equal(good) {
		t.Fatalf("mtime changed although timesyncd owns the file")
	}
	// not a regular file: refused
	odd := &Saver{Path: dir, Now: func() time.Time { return now }}
	if _, err := odd.Save(); err == nil {
		t.Fatal("a directory must be refused")
	}
}

func TestKeepSavesAtStartAndStop(t *testing.T) {
	dir := t.TempDir()
	var (
		mu  sync.Mutex
		now = time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	s := &Saver{Path: filepath.Join(dir, "clock"), Now: clock}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Keep(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if fi, err := os.Stat(s.Path); err == nil && fi.ModTime().Equal(time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no save at start")
		}
		time.Sleep(time.Millisecond)
	}
	// the save at stop is the shutdown time
	stop := time.Date(2026, 12, 14, 20, 42, 0, 0, time.UTC)
	mu.Lock()
	now = stop
	mu.Unlock()
	cancel()
	<-done
	if fi, _ := os.Stat(s.Path); !fi.ModTime().Equal(stop) {
		t.Fatalf("mtime after stop %v, want %v", fi.ModTime(), stop)
	}
}
