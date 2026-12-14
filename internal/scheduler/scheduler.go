package scheduler

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"simplenas/internal/state"
)

// Sentinel errors. Errors returned by the API wrap one of these so that
// callers can map them with errors.Is.
var (
	// ErrNotFound is returned when no schedule has the given id.
	ErrNotFound = errors.New("schedule not found")
	// ErrUnknownKind is returned when the job kind is not registered.
	ErrUnknownKind = errors.New("unknown job kind")
	// ErrInvalidCron is returned when the cron expression cannot be parsed
	// or never fires.
	ErrInvalidCron = errors.New("invalid cron expression")
	// ErrInvalidParams is returned when params do not match the kind's
	// parameter specs.
	ErrInvalidParams = errors.New("invalid parameters")
	// ErrInvalidSpec is returned for an unusable name or timeout.
	ErrInvalidSpec = errors.New("invalid schedule")
	// ErrRunning is returned by RunNow while a run of the schedule is active.
	ErrRunning = errors.New("a run is already active")
)

// Limits and defaults.
const (
	// DefaultTimeoutMinutes is used when a spec leaves timeout_minutes at 0.
	DefaultTimeoutMinutes = 120
	// MaxTimeoutMinutes bounds timeout_minutes (24 hours).
	MaxTimeoutMinutes = 1440
	// MaxNameLength bounds the schedule name in characters.
	MaxNameLength = 80
	// DefaultHistory is the number of runs kept per schedule.
	DefaultHistory = 20
	// MaxLogLines caps the log of a single run; older lines are dropped
	// and replaced by a marker line.
	MaxLogLines = 500

	// TriggerCron and TriggerManual are the values of Run.Trigger.
	TriggerCron   = "cron"
	TriggerManual = "manual"

	schedulesDoc = "schedules"
	runsDir      = "runs"
)

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Opt configures a Scheduler (functional option; Option is taken by the
// select parameter choice in types.go).
type Opt func(*Scheduler)

// WithClock replaces the real clock (tests).
func WithClock(c Clock) Opt {
	return func(s *Scheduler) {
		if c != nil {
			s.clock = c
		}
	}
}

// WithLocation sets the time zone used to evaluate cron expressions
// (default: time.Local).
func WithLocation(loc *time.Location) Opt {
	return func(s *Scheduler) {
		if loc != nil {
			s.loc = loc
		}
	}
}

// WithHistory sets how many runs are kept per schedule (default 20).
func WithHistory(n int) Opt {
	return func(s *Scheduler) {
		if n > 0 {
			s.history = n
		}
	}
}

type registered struct {
	kind    Kind
	handler Handler
}

// Scheduler owns the registry of job kinds, the persisted schedules and
// the runner loop. All methods are safe for concurrent use.
type Scheduler struct {
	store   *state.Store
	log     *slog.Logger
	clock   Clock
	loc     *time.Location
	history int

	mu        sync.Mutex
	kinds     map[string]registered
	schedules []*Schedule
	active    map[string]*activeRun // keyed by schedule id
	runCtx    context.Context       // parent of all run contexts, cancelled at shutdown
	runCancel context.CancelCauseFunc
	wake      chan struct{}  // signalled whenever the loop must re-evaluate
	wg        sync.WaitGroup // in-flight runs
}

// New builds a scheduler on top of the state store and loads the persisted
// schedules. Kinds must be registered with Register before the matching
// schedules become runnable; until then they report Orphaned.
func New(store *state.Store, log *slog.Logger, opts ...Opt) *Scheduler {
	if log == nil {
		log = slog.Default()
	}
	s := &Scheduler{
		store:   store,
		log:     log,
		clock:   realClock{},
		loc:     time.Local,
		history: DefaultHistory,
		kinds:   map[string]registered{},
		active:  map[string]*activeRun{},
		wake:    make(chan struct{}, 1),
	}
	for _, o := range opts {
		o(s)
	}
	s.runCtx, s.runCancel = context.WithCancelCause(context.Background())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return s
}

// now returns the clock time in the scheduler's location.
func (s *Scheduler) now() time.Time { return s.clock.Now().In(s.loc) }

// notify wakes the runner loop without blocking.
func (s *Scheduler) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// ---------------------------------------------------------------------
// Registry

// Register adds a job kind; an existing kind with the same name is
// replaced. Schedules of that kind stop being orphaned.
func (s *Scheduler) Register(k Kind, h Handler) {
	if k.Kind == "" {
		s.log.Warn("scheduler: ignoring kind without a name")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kinds[k.Kind] = registered{kind: k, handler: h}
	s.refresh(s.now())
	s.notify()
}

// Unregister removes all kinds whose name starts with prefix. Schedules of
// those kinds stay persisted and report Orphaned until the kind returns.
// An empty prefix removes nothing.
func (s *Scheduler) Unregister(prefix string) {
	if prefix == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for name := range s.kinds {
		if strings.HasPrefix(name, prefix) {
			delete(s.kinds, name)
		}
	}
	s.refresh(s.now())
	s.notify()
}

// Kinds returns the registered kinds sorted by name.
func (s *Scheduler) Kinds() []Kind {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Kind, 0, len(s.kinds))
	for _, r := range s.kinds {
		out = append(out, r.kind)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

// ---------------------------------------------------------------------
// Schedules

// List returns all schedules (copies) in creation order.
func (s *Scheduler) List() ([]*Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Schedule, 0, len(s.schedules))
	for _, sc := range s.schedules {
		out = append(out, cloneSchedule(sc))
	}
	return out, nil
}

// Get returns one schedule (copy).
func (s *Scheduler) Get(id string) (*Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc := s.find(id)
	if sc == nil {
		return nil, ErrNotFound
	}
	return cloneSchedule(sc), nil
}

// Create validates the spec, persists a new schedule and wakes the loop.
func (s *Scheduler) Create(spec Spec) (*Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.create(spec)
}

// create is Create with the lock held.
func (s *Scheduler) create(spec Spec) (*Schedule, error) {
	now := s.now()
	sc := &Schedule{ID: s.newScheduleID(), Created: now}
	if err := s.applySpec(sc, spec, now); err != nil {
		return nil, err
	}
	s.schedules = append(s.schedules, sc)
	if err := s.persist(); err != nil {
		s.schedules = s.schedules[:len(s.schedules)-1]
		return nil, err
	}
	s.notify()
	s.log.Info("scheduler: schedule created", "id", sc.ID, "name", sc.Name, "kind", sc.Kind, "cron", sc.Cron)
	return cloneSchedule(sc), nil
}

// Update replaces the editable part of a schedule. LastRun and the run
// history are kept; NextRun is recomputed.
func (s *Scheduler) Update(id string, spec Spec) (*Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc := s.find(id)
	if sc == nil {
		return nil, ErrNotFound
	}
	now := s.now()
	updated := cloneSchedule(sc)
	if err := s.applySpec(updated, spec, now); err != nil {
		return nil, err
	}
	*sc = *updated
	if err := s.persist(); err != nil {
		return nil, err
	}
	s.notify()
	return cloneSchedule(sc), nil
}

// Delete removes a schedule and its run history; an active run is
// cancelled.
func (s *Scheduler) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i, sc := range s.schedules {
		if sc.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrNotFound
	}
	s.removeAt(idx)
	if err := s.persist(); err != nil {
		return err
	}
	s.notify()
	return nil
}

// removeAt drops schedules[idx], cancels its run and deletes its history.
// Lock held.
func (s *Scheduler) removeAt(idx int) {
	sc := s.schedules[idx]
	if ar := s.active[sc.ID]; ar != nil {
		ar.cancel(errDeleted)
		delete(s.active, sc.ID)
	}
	s.schedules = append(s.schedules[:idx], s.schedules[idx+1:]...)
	s.deleteRuns(sc.ID)
	s.log.Info("scheduler: schedule deleted", "id", sc.ID, "name", sc.Name, "kind", sc.Kind)
}

// Ensure creates the schedule unless a schedule of spec.Kind already
// exists. It returns the existing or new schedule and whether it was
// created.
func (s *Scheduler) Ensure(spec Spec) (*Schedule, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sc := range s.schedules {
		if sc.Kind == spec.Kind {
			return cloneSchedule(sc), false, nil
		}
	}
	sc, err := s.create(spec)
	if err != nil {
		return nil, false, err
	}
	return sc, true, nil
}

// DeleteByKindPrefix deletes all schedules whose kind starts with prefix
// (used when a plugin is purged) and returns how many were removed. An
// empty prefix deletes nothing.
func (s *Scheduler) DeleteByKindPrefix(prefix string) (int, error) {
	if prefix == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for i := len(s.schedules) - 1; i >= 0; i-- {
		if strings.HasPrefix(s.schedules[i].Kind, prefix) {
			s.removeAt(i)
			n++
		}
	}
	if n == 0 {
		return 0, nil
	}
	if err := s.persist(); err != nil {
		return n, err
	}
	s.notify()
	return n, nil
}

// find returns the live schedule or nil. Lock held.
func (s *Scheduler) find(id string) *Schedule {
	for _, sc := range s.schedules {
		if sc.ID == id {
			return sc
		}
	}
	return nil
}

// applySpec validates spec and writes it into sc. Lock held.
func (s *Scheduler) applySpec(sc *Schedule, spec Spec, now time.Time) error {
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidSpec)
	}
	if utf8.RuneCountInString(name) > MaxNameLength {
		return fmt.Errorf("%w: name longer than %d characters", ErrInvalidSpec, MaxNameLength)
	}
	kind := strings.TrimSpace(spec.Kind)
	reg, known := s.kinds[kind]
	// An orphaned schedule may still be edited (renamed, disabled, ...) as
	// long as its kind is not changed; params cannot be validated then.
	orphanEdit := !known && sc.Kind != "" && sc.Kind == kind
	if !known && !orphanEdit {
		return fmt.Errorf("%w: %q", ErrUnknownKind, kind)
	}
	cronSched, cronExpr, err := checkCron(spec.Cron, now)
	if err != nil {
		return err
	}
	timeout := spec.TimeoutMinutes
	if timeout == 0 {
		timeout = DefaultTimeoutMinutes
	}
	if timeout < 1 || timeout > MaxTimeoutMinutes {
		return fmt.Errorf("%w: timeout_minutes must be between 1 and %d", ErrInvalidSpec, MaxTimeoutMinutes)
	}
	var params json.RawMessage
	if orphanEdit {
		params, err = normalizeObject(spec.Params)
	} else {
		params, err = normalizeParams(spec.Params, reg.kind.Params)
	}
	if err != nil {
		return err
	}
	enabled := true
	if spec.Enabled != nil {
		enabled = *spec.Enabled
	}

	sc.Name = name
	sc.Kind = kind
	sc.Params = params
	sc.Cron = cronExpr
	sc.Enabled = enabled
	sc.TimeoutMinutes = timeout
	sc.Updated = now
	sc.Orphaned = !known
	sc.NextRun = nil
	if enabled && known {
		next := cronSched.Next(now)
		if !next.IsZero() {
			sc.NextRun = &next
		}
	}
	return nil
}

// refresh recomputes Orphaned and NextRun for every schedule after a
// registry change or a load. NextRun is only computed where it is missing
// so that a schedule which is due right now is not pushed past the loop.
// Lock held.
func (s *Scheduler) refresh(now time.Time) {
	for _, sc := range s.schedules {
		_, known := s.kinds[sc.Kind]
		sc.Orphaned = !known
		if !sc.Enabled || !known {
			sc.NextRun = nil
			continue
		}
		if sc.NextRun == nil {
			sc.NextRun = s.nextRun(sc, now)
		}
	}
}

// nextRun computes the next firing time of sc strictly after now, or nil
// when the expression is unusable.
func (s *Scheduler) nextRun(sc *Schedule, now time.Time) *time.Time {
	cronSched, _, err := parseCron(sc.Cron)
	if err != nil {
		s.log.Warn("scheduler: stored cron expression is invalid", "id", sc.ID, "cron", sc.Cron, "err", err)
		return nil
	}
	next := cronSched.Next(now)
	if next.IsZero() {
		return nil
	}
	return &next
}

// ---------------------------------------------------------------------
// Persistence

// load reads the schedules document and normalizes runtime fields. Runs
// that were active when the daemon last stopped are marked as interrupted.
// Lock held.
func (s *Scheduler) load() {
	var list []*Schedule
	if err := s.store.Load(schedulesDoc, &list); err != nil {
		p := filepath.Join(s.store.Dir(), schedulesDoc+".json")
		s.log.Error("scheduler: cannot read schedules, moving the file aside", "path", p, "err", err)
		_ = os.Rename(p, p+".corrupt")
		list = nil
	}
	now := s.now()
	changed := false
	s.schedules = s.schedules[:0]
	for _, sc := range list {
		if sc == nil || sc.ID == "" {
			changed = true
			continue
		}
		if sc.Running {
			sc.Running = false
			changed = true
		}
		if sc.LastRun != nil && sc.LastRun.OK == nil {
			markInterrupted(sc.LastRun, now)
			changed = true
			if runs, err := s.loadRuns(sc.ID, now); err == nil && len(runs) > 0 {
				if err := s.saveRuns(sc.ID, runs); err != nil {
					s.log.Warn("scheduler: save runs", "id", sc.ID, "err", err)
				}
			}
		}
		sc.NextRun = nil
		sc.Params = compactJSON(sc.Params)
		s.schedules = append(s.schedules, sc)
	}
	s.refresh(now)
	if changed {
		if err := s.persist(); err != nil {
			s.log.Warn("scheduler: persist schedules", "err", err)
		}
	}
}

// persist writes the schedules document. Lock held.
func (s *Scheduler) persist() error {
	if err := s.store.Save(schedulesDoc, s.schedules); err != nil {
		return fmt.Errorf("save schedules: %w", err)
	}
	return nil
}

func runsDoc(id string) string { return runsDir + "/" + id }

// loadRuns reads the history of one schedule (newest first). Runs that are
// neither finished nor active any more are marked as interrupted. Lock held.
func (s *Scheduler) loadRuns(id string, now time.Time) ([]Run, error) {
	var runs []Run
	if err := s.store.Load(runsDoc(id), &runs); err != nil {
		return nil, fmt.Errorf("load runs: %w", err)
	}
	ar := s.active[id]
	for i := range runs {
		if runs[i].OK == nil && (ar == nil || ar.run.ID != runs[i].ID) {
			markInterrupted(&runs[i].RunSummary, now)
		}
	}
	return runs, nil
}

// saveRuns writes the history of one schedule. Lock held.
func (s *Scheduler) saveRuns(id string, runs []Run) error {
	if err := os.MkdirAll(filepath.Join(s.store.Dir(), runsDir), 0o750); err != nil {
		return fmt.Errorf("create runs directory: %w", err)
	}
	if err := s.store.Save(runsDoc(id), runs); err != nil {
		return fmt.Errorf("save runs: %w", err)
	}
	return nil
}

// appendRun prepends a run to the history and trims it. Lock held.
func (s *Scheduler) appendRun(run Run, now time.Time) error {
	runs, err := s.loadRuns(run.ScheduleID, now)
	if err != nil {
		return err
	}
	runs = append([]Run{run}, runs...)
	if len(runs) > s.history {
		runs = runs[:s.history]
	}
	return s.saveRuns(run.ScheduleID, runs)
}

// updateRun replaces the stored record with the same id. A run that has
// already been evicted from the history is dropped. Lock held.
func (s *Scheduler) updateRun(run Run, now time.Time) error {
	runs, err := s.loadRuns(run.ScheduleID, now)
	if err != nil {
		return err
	}
	for i := range runs {
		if runs[i].ID == run.ID {
			runs[i] = run
			return s.saveRuns(run.ScheduleID, runs)
		}
	}
	return nil
}

// deleteRuns removes the history document of a schedule. Lock held.
func (s *Scheduler) deleteRuns(id string) {
	p := filepath.Join(s.store.Dir(), runsDir, id+".json")
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Warn("scheduler: remove run history", "path", p, "err", err)
	}
}

func markInterrupted(sum *RunSummary, now time.Time) {
	ok := false
	sum.OK = &ok
	sum.Finished = now
	sum.Message = "interrupted by daemon restart"
}

// ---------------------------------------------------------------------
// Helpers

// randomID returns 8 hex characters from crypto/rand.
func randomID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return hex.EncodeToString(b[:])
}

// newScheduleID returns a random id not used by another schedule. Lock held.
func (s *Scheduler) newScheduleID() string {
	for {
		id := randomID()
		if s.find(id) == nil {
			return id
		}
	}
}

// compactJSON strips the indentation that MarshalIndent adds to raw
// documents embedded in the schedules file; unusable input is returned as is.
func compactJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return raw
	}
	return buf.Bytes()
}

func cloneSchedule(in *Schedule) *Schedule {
	out := *in
	if in.Params != nil {
		out.Params = append(json.RawMessage(nil), in.Params...)
	}
	if in.LastRun != nil {
		lr := cloneSummary(*in.LastRun)
		out.LastRun = &lr
	}
	if in.NextRun != nil {
		nr := *in.NextRun
		out.NextRun = &nr
	}
	return &out
}

func cloneSummary(in RunSummary) RunSummary {
	out := in
	if in.OK != nil {
		ok := *in.OK
		out.OK = &ok
	}
	return out
}

func cloneRun(in Run) Run {
	out := in
	out.RunSummary = cloneSummary(in.RunSummary)
	if in.Log != nil {
		out.Log = append([]string(nil), in.Log...)
	}
	return out
}
