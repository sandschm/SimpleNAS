package update

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"simplenas/internal/sysutil"
)

// Paths and names shared with install.sh.
const (
	UpdateDirName  = "update"      // <state_dir>/update
	StatusFileName = "status.json" // <state_dir>/update/status.json
	LastBackupName = "last-backup" // <state_dir>/update/last-backup
	CurrentDirName = "current"     // <state_dir>/update/current/install.sh (rollback copy)
	UpdateUnit     = "simplenas-update.service"
	DefaultLogPath = "/var/log/simplenas-install.log"
	DefaultBinary  = "/usr/local/bin/simplenas"
	DefaultShare   = "/usr/local/share/simplenas"
)

// Phases install.sh and the manager write (docs/architecture.md 5.3).
const (
	PhaseIdle            = "idle"
	PhaseDownloading     = "downloading"
	PhaseVerifying       = "verifying"
	PhaseStaging         = "staging"
	PhasePlanning        = "planning"
	PhaseBackup          = "backup"
	PhasePackages        = "packages"
	PhaseBinary          = "binary"
	PhaseHost            = "host"
	PhaseMigrating       = "migrating"
	PhaseRestarting      = "restarting"
	PhaseDone            = "done"
	PhaseFailed          = "failed"
	PhaseUpgradeRequired = "upgrade_required"
	PhaseRolledBack      = "rolled_back"
)

// Status is the content of <state_dir>/update/status.json.
type Status struct {
	Phase   string     `json:"phase"`
	OK      *bool      `json:"ok"` // true/false only in end states
	Message string     `json:"message"`
	From    string     `json:"from"`
	To      string     `json:"to"`
	Mode    string     `json:"mode"` // update | upgrade | rollback | repair
	Started *time.Time `json:"started"`
	Updated *time.Time `json:"updated"`
	Log     string     `json:"log"`
}

// Final reports whether the phase is an end state.
func (s Status) Final() bool {
	switch s.Phase {
	case PhaseDone, PhaseFailed, PhaseUpgradeRequired, PhaseRolledBack:
		return true
	}
	return false
}

// StatusView is Status plus whether the transient update unit is running.
type StatusView struct {
	Status
	Active bool `json:"active"`
}

// idleStatus is what the UI sees before any update ran.
func idleStatus(logPath string) Status {
	return Status{Phase: PhaseIdle, Log: logPath}
}

// StatusPath returns <stateDir>/update/status.json.
func StatusPath(stateDir string) string {
	return filepath.Join(stateDir, UpdateDirName, StatusFileName)
}

// ReadStatus reads the status file. A missing file yields the idle status
// without error; an unreadable one yields idle plus the error.
func ReadStatus(stateDir string) (Status, error) {
	st := idleStatus(DefaultLogPath)
	data, err := os.ReadFile(StatusPath(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, err
	}
	var parsed Status
	if err := json.Unmarshal(data, &parsed); err != nil {
		return st, err
	}
	if parsed.Phase == "" {
		parsed.Phase = PhaseIdle
	}
	if parsed.Log == "" {
		parsed.Log = DefaultLogPath
	}
	return parsed, nil
}

// WriteStatus writes the status file atomically (0644: it holds no secrets
// and install.sh rewrites it as root).
func WriteStatus(stateDir string, st Status) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(StatusPath(stateDir)), 0o755); err != nil {
		return err
	}
	return sysutil.WriteFileAtomic(StatusPath(stateDir), append(data, '\n'), 0o644)
}

// CommandRunner executes an external command and returns its stdout. It is
// structurally identical to backup.CommandRunner, so one implementation
// serves both packages.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

type sysRunner struct{}

func (sysRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	return sysutil.Run(ctx, name, args...)
}

// DefaultRunner returns a CommandRunner backed by sysutil.Run.
func DefaultRunner() CommandRunner { return sysRunner{} }

// unitActive reports whether the transient update unit is running.
func unitActive(ctx context.Context, r CommandRunner) bool {
	out, _ := r.Run(ctx, "systemctl", "is-active", UpdateUnit)
	switch strings.TrimSpace(out) {
	case "active", "activating", "reloading", "deactivating":
		return true
	}
	return false
}
