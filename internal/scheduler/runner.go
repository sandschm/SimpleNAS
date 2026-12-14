package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"
)

// Cancellation causes of run contexts.
var (
	errTimeout  = errors.New("run timed out")
	errDeleted  = errors.New("schedule deleted")
	errShutdown = errors.New("daemon shutting down")
)

// shutdownGrace bounds how long Start waits for in-flight runs after its
// context is cancelled.
const shutdownGrace = 5 * time.Second

// activeRun is the in-memory state of a run in progress.
type activeRun struct {
	mu      sync.Mutex
	run     Run
	dropped int // log lines removed because of MaxLogLines
	cancel  context.CancelCauseFunc
}

// appendLog adds a line to the run log, keeping at most MaxLogLines lines
// (the first line becomes a marker once lines were dropped).
func (a *activeRun) appendLog(line string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.run.Log, a.dropped = appendCapped(a.run.Log, a.dropped, line)
}

// snapshot returns a copy of the run as it is right now.
func (a *activeRun) snapshot() Run {
	a.mu.Lock()
	defer a.mu.Unlock()
	return cloneRun(a.run)
}

// appendCapped appends line to log, dropping the oldest content lines so
// that the result never exceeds MaxLogLines. Slot 0 holds a marker that
// says how many lines were dropped.
func appendCapped(log []string, dropped int, line string) ([]string, int) {
	if len(log) < MaxLogLines {
		return append(log, line), dropped
	}
	if dropped == 0 {
		// First overflow: the two oldest lines make room for the marker
		// and for the new line.
		log = append([]string{""}, log[2:]...)
		dropped = 2
	} else {
		copy(log[1:], log[2:])
		log = log[:len(log)-1]
		dropped++
	}
	log[0] = fmt.Sprintf("[%d earlier lines dropped]", dropped)
	return append(log, line), dropped
}

// clockRecheck bounds how long the loop trusts a timer. Timers measure
// elapsed time, NextRun is wall-clock time: when the clock is stepped (NTP
// after booting a board without a battery-backed clock, often weeks or
// months), a timer armed before the step fires at the wrong moment or not
// for weeks. Re-evaluating against the wall clock this often keeps runs on
// time after any step.
const clockRecheck = 30 * time.Second

// Start runs the loop until ctx is done: it fires due schedules, waits for
// the earliest NextRun (or a change, or clockRecheck) and repeats. Missed
// runs are not caught up. After ctx is cancelled it waits briefly for
// in-flight runs, which receive the cancellation through their context.
func (s *Scheduler) Start(ctx context.Context) {
	s.log.Info("scheduler: started")
	for {
		timer := s.tick()
		select {
		case <-ctx.Done():
			s.runCancel(errShutdown)
			s.waitRuns()
			s.log.Info("scheduler: stopped")
			return
		case <-s.wake:
		case <-timer:
		case <-s.clock.After(clockRecheck):
		}
	}
}

// tick fires every due schedule and returns a channel that fires when the
// next schedule is due (nil when nothing is scheduled).
func (s *Scheduler) tick() <-chan time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var next time.Time
	changed := false
	for _, sc := range s.schedules {
		if sc.NextRun == nil {
			continue
		}
		if sc.NextRun.After(now) {
			if next.IsZero() || sc.NextRun.Before(next) {
				next = *sc.NextRun
			}
			continue
		}
		s.fireCron(sc, now)
		sc.NextRun = s.nextRun(sc, now)
		changed = true
		if sc.NextRun != nil && (next.IsZero() || sc.NextRun.Before(next)) {
			next = *sc.NextRun
		}
	}
	if changed {
		if err := s.persist(); err != nil {
			s.log.Warn("scheduler: persist schedules", "err", err)
		}
	}
	if next.IsZero() {
		return nil
	}
	return s.clock.After(next.Sub(now))
}

// fireCron starts a cron-triggered run of sc or records a skipped run when
// one is still active. Lock held.
func (s *Scheduler) fireCron(sc *Schedule, now time.Time) {
	reg, ok := s.kinds[sc.Kind]
	if !ok {
		return
	}
	if _, running := s.active[sc.ID]; running {
		f := false
		skipped := Run{
			RunSummary: RunSummary{
				ID: randomID(), Started: now, Finished: now, OK: &f,
				Message: "skipped: previous run still active", Skipped: true,
			},
			ScheduleID: sc.ID, Kind: sc.Kind, Trigger: TriggerCron,
		}
		if err := s.appendRun(skipped, now); err != nil {
			s.log.Warn("scheduler: record skipped run", "id", sc.ID, "err", err)
		}
		s.log.Warn("scheduler: run skipped, previous run still active", "schedule", sc.ID, "name", sc.Name, "kind", sc.Kind)
		return
	}
	s.startRun(sc, reg, TriggerCron, now)
}

// RunNow starts a manual run immediately and returns its id. A disabled
// schedule can be run manually; an orphaned one cannot.
func (s *Scheduler) RunNow(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc := s.find(id)
	if sc == nil {
		return "", ErrNotFound
	}
	reg, ok := s.kinds[sc.Kind]
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrUnknownKind, sc.Kind)
	}
	if _, running := s.active[sc.ID]; running {
		return "", ErrRunning
	}
	run := s.startRun(sc, reg, TriggerManual, s.now())
	return run.ID, nil
}

// Runs returns the history of a schedule, newest first. The active run
// (if any) is reported with its log so far.
func (s *Scheduler) Runs(id string) ([]Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.find(id) == nil {
		return nil, ErrNotFound
	}
	runs, err := s.loadRuns(id, s.now())
	if err != nil {
		return nil, err
	}
	if ar := s.active[id]; ar != nil {
		for i := range runs {
			if runs[i].ID == ar.run.ID {
				runs[i] = ar.snapshot()
			}
		}
	}
	for i := range runs {
		runs[i] = cloneRun(runs[i])
	}
	return runs, nil
}

// startRun records a new run, marks the schedule running and executes the
// handler in a goroutine. Lock held.
func (s *Scheduler) startRun(sc *Schedule, reg registered, trigger string, now time.Time) Run {
	run := Run{
		RunSummary: RunSummary{ID: randomID(), Started: now},
		ScheduleID: sc.ID, Kind: sc.Kind, Trigger: trigger,
	}
	rctx, cancel := context.WithCancelCause(s.runCtx)
	ar := &activeRun{run: run, cancel: cancel}
	s.active[sc.ID] = ar
	if err := s.appendRun(run, now); err != nil {
		s.log.Warn("scheduler: record run", "id", sc.ID, "err", err)
	}
	lr := run.RunSummary
	sc.LastRun = &lr
	sc.Running = true
	if err := s.persist(); err != nil {
		s.log.Warn("scheduler: persist schedules", "err", err)
	}
	s.log.Info("scheduler: run started", "schedule", sc.ID, "name", sc.Name, "kind", sc.Kind, "run", run.ID, "trigger", trigger)

	timeout := time.Duration(sc.TimeoutMinutes) * time.Minute
	params := append(json.RawMessage(nil), sc.Params...)
	s.wg.Add(1)
	go s.runJob(rctx, ar, reg.handler, params, timeout)
	return run
}

// runJob executes the handler with a clock-driven timeout and records the
// outcome.
func (s *Scheduler) runJob(ctx context.Context, ar *activeRun, h Handler, params json.RawMessage, timeout time.Duration) {
	defer s.wg.Done()
	defer ar.cancel(nil)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-s.clock.After(timeout):
			ar.cancel(errTimeout)
		case <-stop:
		}
	}()

	msg, err := s.execute(ctx, ar, h, params)
	if err != nil {
		ctxErr := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
		switch {
		case errors.Is(context.Cause(ctx), errTimeout):
			reason := fmt.Sprintf("timed out after %d minutes", int(timeout.Minutes()))
			if !ctxErr {
				reason += ": " + err.Error()
			}
			err = errors.New(reason)
		case errors.Is(context.Cause(ctx), errShutdown):
			reason := "cancelled: daemon shutting down"
			if !ctxErr {
				reason += ": " + err.Error()
			}
			err = errors.New(reason)
		}
	}
	s.finishRun(ar, msg, err)
}

// execute calls the handler and turns a panic into an error.
func (s *Scheduler) execute(ctx context.Context, ar *activeRun, h Handler, params json.RawMessage) (msg string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
			ar.appendLog(err.Error())
			s.log.Error("scheduler: handler panicked", "schedule", ar.run.ScheduleID, "run", ar.run.ID, "panic", r, "stack", string(debug.Stack()))
		}
	}()
	if h == nil {
		return "", errors.New("job kind has no handler")
	}
	return h(ctx, params, ar.appendLog)
}

// finishRun stores the outcome of a run and updates the schedule.
func (s *Scheduler) finishRun(ar *activeRun, msg string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	run := ar.snapshot()
	if cur := s.active[run.ScheduleID]; cur == ar {
		delete(s.active, run.ScheduleID)
	}
	sc := s.find(run.ScheduleID)
	if sc == nil {
		// Deleted while running; the history is gone as well.
		return
	}
	ok := err == nil
	run.Finished = now
	run.OK = &ok
	run.Message = msg
	if err != nil {
		run.Message = err.Error()
	}
	if uerr := s.updateRun(run, now); uerr != nil {
		s.log.Warn("scheduler: record run result", "id", sc.ID, "err", uerr)
	}
	lr := run.RunSummary
	sc.LastRun = &lr
	sc.Running = false
	if perr := s.persist(); perr != nil {
		s.log.Warn("scheduler: persist schedules", "err", perr)
	}
	s.log.Info("scheduler: run finished", "schedule", sc.ID, "name", sc.Name, "kind", sc.Kind, "run", run.ID,
		"ok", ok, "message", run.Message, "duration", now.Sub(run.Started).Round(time.Millisecond).String())
}

// waitRuns waits up to shutdownGrace for in-flight runs to finish.
func (s *Scheduler) waitRuns() {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(shutdownGrace):
		s.log.Warn("scheduler: runs still active at shutdown")
	}
}
