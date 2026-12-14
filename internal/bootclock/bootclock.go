// Package bootclock keeps the timestamp file that systemd uses to set the
// clock early at boot.
//
// A Raspberry Pi has no battery-backed clock: it boots with the time systemd
// finds in its "epoch" files and only gets the real time once NTP answers,
// often 20 seconds or more later. systemd (PID 1) advances the clock at boot
// to the newest of its build time, the mtime of /usr/lib/clock-epoch and the
// mtime of /var/lib/systemd/timesync/clock. systemd-timesyncd keeps the
// latter current, but Ubuntu now ships chrony instead, so on such systems the
// Pi starts every boot months in the past and the clock jumps when NTP syncs.
// Keeping the file's mtime current makes the next boot start at the time the
// NAS was last running, so the jump shrinks to the time it was switched off.
package bootclock

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// File is the timestamp file systemd reads at boot.
const File = "/var/lib/systemd/timesync/clock"

// timesyncd is the daemon that owns File when it is installed.
const timesyncd = "/usr/lib/systemd/systemd-timesyncd"

// Interval is how often Keep saves the time.
const Interval = 15 * time.Minute

// Saver writes the current time into a timestamp file.
type Saver struct {
	Path string
	// Owner, when its binary exists, keeps the file itself; Save then does
	// nothing (systemd-timesyncd writes it as its own user).
	Owner string
	Now   func() time.Time
}

// Default is the saver for the real system.
func Default() *Saver { return &Saver{Path: File, Owner: timesyncd, Now: time.Now} }

// Save sets the file's mtime to now, creating the file (and its directory)
// when missing. It never moves the timestamp backwards: a clock that is
// still wrong after boot must not undo the last good save. It reports
// whether it wrote.
func (s *Saver) Save() (bool, error) {
	if s.Owner != "" {
		if _, err := os.Stat(s.Owner); err == nil {
			return false, nil
		}
	}
	now := s.Now()
	fi, err := os.Stat(s.Path)
	switch {
	case err == nil:
		if !fi.Mode().IsRegular() {
			return false, errors.New(s.Path + " is not a regular file")
		}
		if !now.After(fi.ModTime()) {
			return false, nil
		}
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil {
			return false, err
		}
		f, err := os.OpenFile(s.Path, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return false, err
		}
		_ = f.Close()
	default:
		return false, err
	}
	return true, os.Chtimes(s.Path, now, now)
}

// Keep saves the time at once, every Interval and when ctx ends (the
// service stops at shutdown, so the last save is the shutdown time).
func (s *Saver) Keep(ctx context.Context, log *slog.Logger) {
	save := func() {
		if _, err := s.Save(); err != nil {
			log.Warn("boot clock: save time", "file", s.Path, "err", err)
		}
	}
	save()
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			save()
			return
		case <-t.C:
			save()
		}
	}
}
