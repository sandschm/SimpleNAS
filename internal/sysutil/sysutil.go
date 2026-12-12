// Package sysutil wraps external commands and small OS helpers used by the
// daemon (systemctl, atomic file writes, ...).
package sysutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// CmdError carries the exit status and stderr of a failed command.
type CmdError struct {
	Cmd    string
	Stderr string
	Err    error
}

func (e *CmdError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("%s: %s", e.Cmd, msg)
}

func (e *CmdError) Unwrap() error { return e.Err }

// DefaultTimeout bounds a single external command.
var DefaultTimeout = 2 * time.Minute

// Run executes a command and returns its stdout. Stderr is folded into the
// returned error on failure.
func Run(ctx context.Context, name string, args ...string) (string, error) {
	return RunInput(ctx, "", name, args...)
}

// RunInput is Run with data on stdin.
func RunInput(ctx context.Context, stdin string, name string, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C")
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return out.String(), &CmdError{Cmd: name + " " + strings.Join(args, " "), Stderr: errb.String(), Err: err}
	}
	return out.String(), nil
}

// RunOK returns true when the command exits 0.
func RunOK(ctx context.Context, name string, args ...string) bool {
	_, err := Run(ctx, name, args...)
	return err == nil
}

// CommandExists reports whether name is found in PATH.
func CommandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// Systemctl runs systemctl with the given action and units.
func Systemctl(ctx context.Context, action string, units ...string) error {
	args := append([]string{action}, units...)
	_, err := Run(ctx, "systemctl", args...)
	return err
}

// SystemctlDaemonReload reloads unit files.
func SystemctlDaemonReload(ctx context.Context) error {
	return Systemctl(ctx, "daemon-reload")
}

// UnitState returns (active, enabled) states of a unit as strings.
func UnitState(ctx context.Context, unit string) (active string, enabled string) {
	a, _ := Run(ctx, "systemctl", "is-active", unit)
	e, _ := Run(ctx, "systemctl", "is-enabled", unit)
	return strings.TrimSpace(a), strings.TrimSpace(e)
}

// UnitExists reports whether a unit file is known to systemd.
func UnitExists(ctx context.Context, unit string) bool {
	out, _ := Run(ctx, "systemctl", "list-unit-files", "--no-legend", "--no-pager", unit)
	if strings.TrimSpace(out) != "" {
		return true
	}
	out, _ = Run(ctx, "systemctl", "list-units", "--all", "--no-legend", "--no-pager", unit)
	return strings.TrimSpace(out) != ""
}

// WriteFileAtomic writes data to path via a temp file and rename.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// WriteFileIfChanged writes data only when the content differs; returns
// true when the file was written.
func WriteFileIfChanged(path string, data []byte, mode os.FileMode) (bool, error) {
	old, err := os.ReadFile(path)
	if err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, WriteFileAtomic(path, data, mode)
}

// IsRoot reports whether the process runs as uid 0.
func IsRoot() bool { return os.Geteuid() == 0 }

// SanitizeName turns an arbitrary label into a safe identifier made of
// [a-z0-9-_]. Empty results become fallback.
func SanitizeName(s, fallback string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
			lastDash = false
		case r == '-', r == ' ', r == '.':
			if !lastDash && b.Len() > 0 {
				b.WriteRune('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return fallback
	}
	if len(out) > 48 {
		out = out[:48]
	}
	return out
}

// FileExists reports whether a path exists.
func FileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ReadTrimmed reads a file and trims whitespace; empty on error.
func ReadTrimmed(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
