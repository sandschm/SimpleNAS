package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"simplenas/pkg/pluginapi"
)

// Task is one sync job between a local folder and a remote path.
type Task struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Remote         string    `json:"remote"`
	RemotePath     string    `json:"remote_path"`
	LocalPath      string    `json:"local_path"`
	Direction      string    `json:"direction"` // push | pull | bisync
	Mode           string    `json:"mode"`      // sync | copy (ignored for bisync)
	Exclude        string    `json:"exclude"`   // one pattern per line
	BWLimit        string    `json:"bwlimit"`
	Cron           string    `json:"cron"` // "" = manual only
	TimeoutMinutes int       `json:"timeout_minutes"`
	Enabled        bool      `json:"enabled"` // schedule active
	ScheduleID     string    `json:"schedule_id,omitempty"`
	BisyncReady    bool      `json:"bisync_ready,omitempty"` // a successful --resync happened
	Created        time.Time `json:"created"`
	Updated        time.Time `json:"updated"`
}

// RemoteSpec is "remote:path" as rclone wants it. A leading slash is kept:
// for a local-type remote it makes the path absolute, other backends
// ignore it.
func (t *Task) RemoteSpec() string {
	return t.Remote + ":" + t.RemotePath
}

// Directions and modes.
const (
	dirPush   = "push"
	dirPull   = "pull"
	dirBisync = "bisync"
	modeSync  = "sync"
	modeCopy  = "copy"
)

type taskFile struct {
	Version int     `json:"version"`
	Tasks   []*Task `json:"tasks"`
}

// taskStore persists tasks.json.
type taskStore struct {
	path   string
	mu     sync.Mutex
	loaded bool
	tasks  []*Task
}

func newTaskStore(path string) *taskStore { return &taskStore{path: path} }

func (s *taskStore) load() {
	if s.loaded {
		return
	}
	s.loaded = true
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var f taskFile
	if err := json.Unmarshal(data, &f); err == nil {
		s.tasks = f.Tasks
	}
}

func (s *taskStore) save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o750); err != nil {
		return err
	}
	data, err := json.MarshalIndent(taskFile{Version: 1, Tasks: s.tasks}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// List returns copies of all tasks sorted by name.
func (s *taskStore) List() []*Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	out := make([]*Task, 0, len(s.tasks))
	for _, t := range s.tasks {
		cp := *t
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// ByID returns a copy or nil.
func (s *taskStore) ByID(id string) *Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	for _, t := range s.tasks {
		if t.ID == id {
			cp := *t
			return &cp
		}
	}
	return nil
}

// ByName returns a copy (case-insensitive match) or nil.
func (s *taskStore) ByName(name string) *Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	for _, t := range s.tasks {
		if strings.EqualFold(t.Name, name) {
			cp := *t
			return &cp
		}
	}
	return nil
}

// Upsert stores a copy of t (by ID).
func (s *taskStore) Upsert(t *Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	cp := *t
	for i, old := range s.tasks {
		if old.ID == t.ID {
			s.tasks[i] = &cp
			return s.save()
		}
	}
	s.tasks = append(s.tasks, &cp)
	return s.save()
}

// Delete removes a task; errNotFound when missing.
func (s *taskStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	for i, t := range s.tasks {
		if t.ID == id {
			s.tasks = append(s.tasks[:i], s.tasks[i+1:]...)
			return s.save()
		}
	}
	return errNotFound
}

// Patch applies fn to the stored task (for state flags like BisyncReady).
func (s *taskStore) Patch(id string, fn func(t *Task)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	for _, t := range s.tasks {
		if t.ID == id {
			fn(t)
			return s.save()
		}
	}
	return errNotFound
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ----- validation

var taskNameRe = regexp.MustCompile(`^[^\x00-\x1f"]{1,60}$`)

// fixedRoots are always acceptable parents of a local path, in addition to
// share paths and mount points known to the core.
var fixedRoots = []string{"/srv", "/home", "/media", "/mnt", "/data", "/export"}

// localPathAllowed reports whether path lies inside one of roots (or equals
// one).
func localPathAllowed(path string, roots []string) bool {
	for _, r := range roots {
		r = filepath.Clean(r)
		if r == "/" || r == "" {
			continue
		}
		if path == r || strings.HasPrefix(path, r+"/") {
			return true
		}
	}
	return false
}

// allowedRoots collects share paths and mount points from the core plus the
// fixed roots. Core errors are not fatal (the fixed roots still apply).
func (p *plugin) allowedRoots(ctx context.Context) []string {
	roots := append([]string(nil), fixedRoots...)
	if shares, err := p.host.Shares(ctx); err == nil {
		for _, s := range shares {
			if s.Path != "" {
				roots = append(roots, s.Path)
			}
		}
	}
	if mounts, err := p.host.Mounts(ctx); err == nil {
		for _, m := range mounts {
			if m.MountPoint != "" {
				roots = append(roots, m.MountPoint)
			}
		}
	}
	return roots
}

// checkLocalPath validates the local side of a task against the host.
func (p *plugin) checkLocalPath(ctx context.Context, path string) error {
	if path == "" || !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\n\r") {
		return &pluginapi.FieldError{Field: "local_path", Msg: p.tr("muss ein absoluter Pfad sein", "must be an absolute path")}
	}
	clean := filepath.Clean(path)
	if clean == "/" {
		return &pluginapi.FieldError{Field: "local_path", Msg: p.tr("das Wurzelverzeichnis ist nicht erlaubt", "the root directory is not allowed")}
	}
	if !localPathAllowed(clean, p.allowedRoots(ctx)) {
		return &pluginapi.FieldError{Field: "local_path", Msg: p.tr("liegt außerhalb der erlaubten Bereiche (Freigaben, Datenträger, /srv, /home, /media, /mnt)", "lies outside the allowed areas (shares, mounts, /srv, /home, /media, /mnt)")}
	}
	st, err := os.Stat(clean)
	if err != nil {
		return &pluginapi.FieldError{Field: "local_path", Msg: p.tr("Ordner existiert nicht (über „Dateien“ anlegen)", "folder does not exist (create it under “Files”)")}
	}
	if !st.IsDir() {
		return &pluginapi.FieldError{Field: "local_path", Msg: p.tr("ist kein Ordner", "is not a directory")}
	}
	return nil
}

var cronDescriptors = map[string]bool{"@hourly": true, "@daily": true, "@weekly": true, "@monthly": true, "@yearly": true}

// validCron checks a five-field expression (numeric, with * , - /) or one
// of the @descriptors the core accepts. The core parses it for real; this
// catches typos before anything is stored.
func validCron(expr string) bool {
	expr = strings.Join(strings.Fields(expr), " ")
	if expr == "" {
		return false
	}
	if strings.HasPrefix(expr, "@") {
		return cronDescriptors[expr]
	}
	fields := strings.Split(expr, " ")
	if len(fields) != 5 {
		return false
	}
	limits := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, f := range fields {
		for _, part := range strings.Split(f, ",") {
			rng, step, hasStep := strings.Cut(part, "/")
			if hasStep {
				if n, err := strconv.Atoi(step); err != nil || n < 1 {
					return false
				}
			}
			if rng == "*" {
				continue
			}
			lo, hi, isRange := strings.Cut(rng, "-")
			a, err := strconv.Atoi(lo)
			if err != nil || a < limits[i][0] || a > limits[i][1] {
				return false
			}
			if isRange {
				b, err := strconv.Atoi(hi)
				if err != nil || b < a || b > limits[i][1] {
					return false
				}
			} else if hasStep && !isRange {
				// "5/10" means "5-max/10" in most cron dialects; accept
			}
		}
	}
	return true
}

// normalizeTask trims and defaults the editable fields.
func normalizeTask(t *Task) {
	t.Name = strings.TrimSpace(t.Name)
	t.Remote = strings.TrimSpace(t.Remote)
	t.RemotePath = strings.TrimRight(strings.TrimSpace(t.RemotePath), "/")
	if t.RemotePath == "/" {
		t.RemotePath = ""
	}
	if t.LocalPath != "" {
		t.LocalPath = filepath.Clean(strings.TrimSpace(t.LocalPath))
	}
	t.Exclude = strings.TrimSpace(strings.ReplaceAll(t.Exclude, "\r\n", "\n"))
	t.BWLimit = strings.TrimSpace(t.BWLimit)
	t.Cron = strings.Join(strings.Fields(t.Cron), " ")
	if t.Mode == "" {
		t.Mode = modeSync
	}
	if t.Direction == dirBisync {
		t.Mode = modeSync
	}
}

// validateTask checks everything that does not need the host; the local
// path is checked separately (checkLocalPath). remotes maps remote names to
// their rclone type, others are the other tasks.
func (p *plugin) validateTask(t *Task, remotes map[string]string, others []*Task) error {
	if !taskNameRe.MatchString(t.Name) {
		return &pluginapi.FieldError{Field: "name", Msg: p.tr("1–60 Zeichen, keine Anführungszeichen", "1–60 characters, no quotes")}
	}
	for _, o := range others {
		if o.ID != t.ID && strings.EqualFold(o.Name, t.Name) {
			return &pluginapi.FieldError{Field: "name", Msg: p.tr("Name wird schon verwendet", "name already in use")}
		}
	}
	rtype, found := remotes[t.Remote]
	if !found {
		return &pluginapi.FieldError{Field: "remote", Msg: p.tr("Remote gibt es nicht", "remote does not exist")}
	}
	if strings.ContainsAny(t.RemotePath, "\x00\n\r") || strings.Contains(t.RemotePath, "..") {
		return &pluginapi.FieldError{Field: "remote_path", Msg: p.tr("ungültiger Pfad", "invalid path")}
	}
	if rtype == "local" && !strings.HasPrefix(t.RemotePath, "/") {
		return &pluginapi.FieldError{Field: "remote_path", Msg: p.tr("bei einem lokalen Remote muss der Pfad absolut sein (/…)", "the path of a local remote must be absolute (/…)")}
	}
	switch t.Direction {
	case dirPush, dirPull, dirBisync:
	default:
		return &pluginapi.FieldError{Field: "direction", Msg: "must be push, pull or bisync"}
	}
	switch t.Mode {
	case modeSync, modeCopy:
	default:
		return &pluginapi.FieldError{Field: "mode", Msg: "must be sync or copy"}
	}
	if t.BWLimit != "" && strings.ContainsAny(t.BWLimit, "\n\r\x00") {
		return &pluginapi.FieldError{Field: "bwlimit", Msg: p.tr("ungültiges Format", "invalid format")}
	}
	if t.Cron != "" && !validCron(t.Cron) {
		return &pluginapi.FieldError{Field: "cron", Msg: p.tr("ungültiger Cron-Ausdruck (fünf Felder, z. B. 0 3 * * *)", "invalid cron expression (five fields, e.g. 0 3 * * *)")}
	}
	if t.TimeoutMinutes < 0 || t.TimeoutMinutes > 1440 {
		return &pluginapi.FieldError{Field: "timeout_minutes", Msg: p.tr("0 (Standard) bis 1440 Minuten", "0 (default) to 1440 minutes")}
	}
	for i, line := range strings.Split(t.Exclude, "\n") {
		if strings.ContainsAny(line, "\x00") {
			return &pluginapi.FieldError{Field: "exclude", Msg: fmt.Sprintf("line %d: control characters", i+1)}
		}
	}
	return nil
}

// ----- core schedules

func scheduleName(t *Task) string { return "Cloud-Sync: " + t.Name }

// desiredSchedule is the core schedule a task wants, or nil for manual-only
// tasks.
func desiredSchedule(t *Task) *pluginapi.ScheduleRequest {
	if t.Cron == "" {
		return nil
	}
	enabled := t.Enabled
	timeout := t.TimeoutMinutes
	if timeout == 0 {
		timeout = defaultTimeoutMinutes
	}
	return &pluginapi.ScheduleRequest{Name: scheduleName(t), Kind: jobKindTask, Params: map[string]any{"task": t.Name}, Cron: t.Cron, Enabled: &enabled, TimeoutMinutes: timeout}
}

// scheduleMatches reports whether an existing schedule already is what req
// asks for (the core does not report the timeout, so it is not compared).
func scheduleMatches(s pluginapi.ScheduleInfo, req *pluginapi.ScheduleRequest) bool {
	if req == nil {
		return false
	}
	task, _ := s.Params["task"].(string)
	return s.Name == req.Name && s.Kind == req.Kind && s.Cron == req.Cron && task == req.Params["task"] && (req.Enabled == nil || s.Enabled == *req.Enabled)
}

// saveTask validates t, creates the core schedule it needs, persists it and
// finally removes a schedule the previous version had. prev is nil for new
// tasks.
func (p *plugin) saveTask(ctx context.Context, t *Task, prev *Task) error {
	normalizeTask(t)
	if prev == nil {
		if t.ID == "" {
			t.ID = newID()
		}
		t.Created = time.Now()
	} else {
		t.ID = prev.ID
		t.Created = prev.Created
		t.BisyncReady = prev.BisyncReady && prev.Direction == dirBisync && t.Direction == dirBisync && prev.LocalPath == t.LocalPath && prev.RemoteSpec() == t.RemoteSpec()
	}
	t.Updated = time.Now()
	remotes, err := p.conf.List()
	if err != nil {
		return err
	}
	types := make(map[string]string, len(remotes))
	for _, r := range remotes {
		types[r.Name] = r.Type
	}
	if err := p.validateTask(t, types, p.tasks.List()); err != nil {
		return err
	}
	if err := p.checkLocalPath(ctx, t.LocalPath); err != nil {
		return err
	}
	if p.runner.IsRunning(t.ID) {
		return &apiError{Status: 409, Code: "running", Msg: p.tr("Auftrag läuft gerade", "task is running")}
	}

	want := desiredSchedule(t)
	oldID := ""
	if prev != nil {
		oldID = prev.ScheduleID
	}
	t.ScheduleID = ""
	if want != nil {
		keep := false
		if oldID != "" {
			if list, err := p.host.Schedules(ctx); err == nil {
				for _, s := range list {
					if s.ID == oldID && scheduleMatches(s, want) && (prev == nil || prev.TimeoutMinutes == t.TimeoutMinutes) {
						keep = true
					}
				}
			}
		}
		if keep {
			t.ScheduleID = oldID
		} else {
			created, err := p.host.CreateSchedule(ctx, *want)
			if err != nil {
				return &pluginapi.FieldError{Field: "cron", Msg: coreErrorText(err)}
			}
			t.ScheduleID = created.ID
		}
	}
	if err := p.tasks.Upsert(t); err != nil {
		if t.ScheduleID != "" && t.ScheduleID != oldID {
			_ = p.host.DeleteSchedule(ctx, t.ScheduleID)
		}
		return err
	}
	if oldID != "" && oldID != t.ScheduleID {
		_ = p.host.DeleteSchedule(ctx, oldID)
	}
	return nil
}

// deleteTask removes a task, its schedule and its run history.
func (p *plugin) deleteTask(ctx context.Context, id string) error {
	t := p.tasks.ByID(id)
	if t == nil {
		return errNotFound
	}
	if p.runner.IsRunning(id) {
		return &apiError{Status: 409, Code: "running", Msg: p.tr("Auftrag läuft gerade", "task is running")}
	}
	if t.ScheduleID != "" {
		_ = p.host.DeleteSchedule(ctx, t.ScheduleID)
	}
	if err := p.tasks.Delete(id); err != nil {
		return err
	}
	p.runner.DeleteHistory(id)
	return nil
}

// reconcileAll makes the core schedules match the tasks: missing ones are
// created, changed ones replaced, schedules of deleted tasks removed. It
// returns the number of tasks with a schedule.
func (p *plugin) reconcileAll(ctx context.Context) (int, error) {
	list, err := p.host.Schedules(ctx)
	if err != nil {
		return 0, err
	}
	byID := map[string]pluginapi.ScheduleInfo{}
	for _, s := range list {
		byID[s.ID] = s
	}
	referenced := map[string]bool{}
	var firstErr error
	n := 0
	for _, t := range p.tasks.List() {
		want := desiredSchedule(t)
		if want == nil {
			if t.ScheduleID != "" {
				if _, ok := byID[t.ScheduleID]; ok {
					_ = p.host.DeleteSchedule(ctx, t.ScheduleID)
				}
				_ = p.tasks.Patch(t.ID, func(x *Task) { x.ScheduleID = "" })
			}
			continue
		}
		n++
		if s, ok := byID[t.ScheduleID]; ok && scheduleMatches(s, want) {
			referenced[t.ScheduleID] = true
			continue
		}
		// adopt an identical schedule we lost track of (e.g. after a restore)
		adopted := false
		for _, s := range list {
			if !referenced[s.ID] && scheduleMatches(s, want) {
				referenced[s.ID] = true
				_ = p.tasks.Patch(t.ID, func(x *Task) { x.ScheduleID = s.ID })
				adopted = true
				break
			}
		}
		if adopted {
			continue
		}
		created, err := p.host.CreateSchedule(ctx, *want)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("task %q: %w", t.Name, err)
			}
			continue
		}
		referenced[created.ID] = true
		if t.ScheduleID != "" {
			if _, ok := byID[t.ScheduleID]; ok {
				_ = p.host.DeleteSchedule(ctx, t.ScheduleID)
			}
		}
		_ = p.tasks.Patch(t.ID, func(x *Task) { x.ScheduleID = created.ID })
	}
	// schedules this plugin created for tasks that no longer exist
	for _, s := range list {
		if !referenced[s.ID] && strings.HasPrefix(s.Name, "Cloud-Sync: ") {
			if name, _ := s.Params["task"].(string); p.tasks.ByName(name) == nil {
				_ = p.host.DeleteSchedule(ctx, s.ID)
			}
		}
	}
	return n, firstErr
}

// startupReconcile waits for the core to register the job kinds (they come
// after the install hook) and then reconciles, retrying for a minute.
func (p *plugin) startupReconcile(ctx context.Context) {
	delay := 3 * time.Second
	for attempt := 0; attempt < 6; attempt++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if _, err := p.reconcileAll(ctx); err == nil {
			return
		} else if attempt == 5 {
			fmt.Fprintf(os.Stderr, "schedule reconciliation failed: %v\n", err)
		}
		delay *= 2
	}
}

// coreErrorText extracts the message of a core API error.
func coreErrorText(err error) string {
	var he interface{ Error() string }
	if errors.As(err, &he) {
		return strings.TrimPrefix(he.Error(), "core API: ")
	}
	return err.Error()
}
