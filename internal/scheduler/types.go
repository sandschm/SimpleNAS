// Package scheduler runs cron-style schedules inside the daemon. Job kinds
// are registered by the core and by plugins; schedules are persisted in
// the state directory together with a short run history per schedule.
//
// This file is the public contract shared with the plugin manager and the
// update subsystem; keep its types stable.
package scheduler

import (
	"context"
	"encoding/json"
	"time"
)

// ParamType enumerates the parameter field types a job kind may declare.
type ParamType string

// Parameter field types.
const (
	ParamString ParamType = "string"
	ParamInt    ParamType = "int"
	ParamBool   ParamType = "bool"
	ParamSelect ParamType = "select"
	ParamPath   ParamType = "path"
	ParamText   ParamType = "text"
	ParamShare  ParamType = "share" // id of a share; rendered as a picker by the UI
	ParamMount  ParamType = "mount" // id of a mount
)

// Option is one choice of a select parameter.
type Option struct {
	Value string            `json:"value"`
	Label map[string]string `json:"label"`
}

// ParamSpec describes one parameter of a job kind.
type ParamSpec struct {
	Key      string            `json:"key"`
	Type     ParamType         `json:"type"`
	Label    map[string]string `json:"label"`
	Help     map[string]string `json:"help,omitempty"`
	Required bool              `json:"required,omitempty"`
	Default  any               `json:"default,omitempty"`
	Options  []Option          `json:"options,omitempty"`
	Min      *int              `json:"min,omitempty"`
	Max      *int              `json:"max,omitempty"`
}

// Kind is a schedulable job type.
type Kind struct {
	Kind        string            `json:"kind"`  // "core.backup", "plugin.clamav.scan"
	Label       map[string]string `json:"label"` // de/en
	Description map[string]string `json:"description,omitempty"`
	Params      []ParamSpec       `json:"params,omitempty"`
	Source      string            `json:"source"` // "core" or "plugin:<id>"
}

// Handler executes a job. params is the schedule's params document; log
// appends a line to the run log. Returning an error marks the run failed;
// the returned message (if any) is shown in the UI.
type Handler func(ctx context.Context, params json.RawMessage, log func(string)) (message string, err error)

// Spec is the user-editable part of a schedule.
type Spec struct {
	Name           string          `json:"name"`
	Kind           string          `json:"kind"`
	Params         json.RawMessage `json:"params,omitempty"`
	Cron           string          `json:"cron"`
	Enabled        *bool           `json:"enabled,omitempty"`         // default true
	TimeoutMinutes int             `json:"timeout_minutes,omitempty"` // default 120
}

// RunSummary is the outcome of the last run, embedded in a schedule.
type RunSummary struct {
	ID       string    `json:"id"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitempty"`
	OK       *bool     `json:"ok"` // nil while running
	Message  string    `json:"message,omitempty"`
	Skipped  bool      `json:"skipped,omitempty"` // previous run still active
}

// Schedule is a persisted schedule.
type Schedule struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Kind           string          `json:"kind"`
	Params         json.RawMessage `json:"params,omitempty"`
	Cron           string          `json:"cron"`
	Enabled        bool            `json:"enabled"`
	TimeoutMinutes int             `json:"timeout_minutes"`
	Created        time.Time       `json:"created"`
	Updated        time.Time       `json:"updated"`
	LastRun        *RunSummary     `json:"last_run,omitempty"`
	NextRun        *time.Time      `json:"next_run,omitempty"`
	Orphaned       bool            `json:"orphaned"` // kind currently not registered
	Running        bool            `json:"running"`
}

// Run is one execution record kept in the per-schedule history.
type Run struct {
	RunSummary
	ScheduleID string   `json:"schedule_id"`
	Kind       string   `json:"kind"`
	Trigger    string   `json:"trigger"` // "cron" or "manual"
	Log        []string `json:"log,omitempty"`
}

// Clock abstracts time for tests.
type Clock interface {
	Now() time.Time
	// After returns a channel that fires after d (like time.After).
	After(d time.Duration) <-chan time.Time
}
