package scheduler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"simplenas/internal/state"
)

// fakeClock is a manually advanced clock. After registers a waiter that
// fires once Advance moves the clock to or past its deadline.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []fakeWaiter
}

type fakeWaiter struct {
	at time.Time
	ch chan time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{now: t} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.waiters = append(c.waiters, fakeWaiter{at: c.now.Add(d), ch: ch})
	return ch
}

// Advance moves the clock forward and fires every waiter that is due.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	keep := c.waiters[:0]
	for _, w := range c.waiters {
		if w.at.After(c.now) {
			keep = append(keep, w)
			continue
		}
		w.ch <- c.now
	}
	c.waiters = keep
}

// Step sets the wall clock forward without letting time pass, like NTP
// stepping the clock after boot: waiters keep their remaining durations
// (timers measure elapsed time), so none of them fires.
func (c *fakeClock) Step(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for i := range c.waiters {
		c.waiters[i].at = c.waiters[i].at.Add(d)
	}
}

// hasWaiterAt reports whether a waiter with exactly this deadline exists.
func (c *fakeClock) hasWaiterAt(at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range c.waiters {
		if w.at.Equal(at) {
			return true
		}
	}
	return false
}

// awaitWaiterAt blocks until the loop (or a timeout goroutine) waits for
// the given instant. Tests call it before advancing the clock so that the
// scheduler has observed the current time.
func (c *fakeClock) awaitWaiterAt(t *testing.T, at time.Time) {
	t.Helper()
	waitFor(t, "waiter at "+at.Format(time.RFC3339), func() bool { return c.hasWaiterAt(at) })
}

// waitFor polls cond with a short deadline.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

var testStart = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// newTestScheduler returns a scheduler on a temp store with a fake clock
// at testStart (UTC) and the given extra options.
func newTestScheduler(t *testing.T, opts ...Opt) (*Scheduler, *fakeClock, *state.Store) {
	t.Helper()
	store := state.New(t.TempDir())
	clk := newFakeClock(testStart)
	all := append([]Opt{WithClock(clk), WithLocation(time.UTC)}, opts...)
	s := New(store, testLogger(), all...)
	t.Cleanup(func() { waitRunsDone(t, s) })
	return s, clk, store
}

// waitRunsDone waits (bounded) for in-flight runs so that no goroutine
// writes into the temp dir after the test ended.
func waitRunsDone(t *testing.T, s *Scheduler) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Errorf("runs still active at test end")
	}
}

func intp(i int) *int { return &i }

func boolp(b bool) *bool { return &b }

// testKind is a kind with one parameter of every type.
func testKind(name string) Kind {
	return Kind{
		Kind:   name,
		Label:  map[string]string{"de": "Test", "en": "Test"},
		Source: "core",
		Params: []ParamSpec{
			{Key: "name", Type: ParamString, Required: true, Label: map[string]string{"de": "Name", "en": "Name"}},
			{Key: "count", Type: ParamInt, Min: intp(1), Max: intp(10), Default: 3},
			{Key: "verbose", Type: ParamBool, Default: false},
			{Key: "mode", Type: ParamSelect, Default: "a", Options: []Option{{Value: "a"}, {Value: "b"}}},
			{Key: "dir", Type: ParamPath},
			{Key: "share_id", Type: ParamShare, Required: true},
			{Key: "mount_id", Type: ParamMount},
			{Key: "notes", Type: ParamText},
		},
	}
}

// simpleKind has no params.
func simpleKind(name string) Kind {
	return Kind{Kind: name, Label: map[string]string{"de": "Einfach", "en": "Simple"}, Source: "core"}
}

func okHandler(ctx context.Context, params json.RawMessage, log func(string)) (string, error) {
	log("hello")
	return "done", nil
}

// blockingHandler blocks until release is closed or ctx is done.
func blockingHandler(release <-chan struct{}) Handler {
	return func(ctx context.Context, _ json.RawMessage, log func(string)) (string, error) {
		log("started")
		select {
		case <-release:
			return "released", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func mustCreate(t *testing.T, s *Scheduler, spec Spec) *Schedule {
	t.Helper()
	sc, err := s.Create(spec)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return sc
}

func finishedRuns(t *testing.T, s *Scheduler, id string) []Run {
	t.Helper()
	runs, err := s.Runs(id)
	if err != nil {
		t.Fatalf("Runs: %v", err)
	}
	return runs
}

// waitFinished polls until the run with runID is finished and returns it.
func waitFinished(t *testing.T, s *Scheduler, id, runID string) Run {
	t.Helper()
	var found Run
	waitFor(t, "run "+runID+" to finish", func() bool {
		for _, r := range finishedRuns(t, s, id) {
			if r.ID == runID && r.OK != nil {
				found = r
				return true
			}
		}
		return false
	})
	return found
}
