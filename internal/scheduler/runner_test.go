package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// startLoop runs Start in the background and stops it when the test ends.
func startLoop(t *testing.T, s *Scheduler) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Start(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("Start did not return")
		}
	})
}

func TestRunnerFiresDueScheduleOnce(t *testing.T) {
	s, clk, _ := newTestScheduler(t)
	var calls atomic.Int32
	var gotParams atomic.Value
	s.Register(Kind{Kind: "core.count", Label: map[string]string{"de": "Z", "en": "C"}, Source: "core",
		Params: []ParamSpec{{Key: "n", Type: ParamInt, Default: 2}}},
		func(ctx context.Context, params json.RawMessage, log func(string)) (string, error) {
			calls.Add(1)
			gotParams.Store(string(params))
			log("counting")
			return "counted", nil
		})
	startLoop(t, s)

	// a disabled schedule never fires
	off := mustCreate(t, s, Spec{Name: "off", Kind: "core.count", Cron: "* * * * *", Enabled: boolp(false)})
	sc := mustCreate(t, s, Spec{Name: "every5", Kind: "core.count", Cron: "*/5 * * * *"})
	first := testStart.Add(5 * time.Minute)
	if sc.NextRun == nil || !sc.NextRun.Equal(first) {
		t.Fatalf("NextRun = %v", sc.NextRun)
	}
	clk.awaitWaiterAt(t, first)

	// not yet due
	clk.Advance(4 * time.Minute)
	if calls.Load() != 0 {
		t.Fatalf("fired early")
	}
	clk.Advance(time.Minute) // exactly at NextRun
	waitFor(t, "first run", func() bool { return calls.Load() == 1 })
	var run Run
	waitFor(t, "run recorded", func() bool {
		runs := finishedRuns(t, s, sc.ID)
		if len(runs) == 1 && runs[0].OK != nil {
			run = runs[0]
			return true
		}
		return false
	})
	if !*run.OK || run.Trigger != TriggerCron || run.Message != "counted" || run.Kind != "core.count" ||
		run.ScheduleID != sc.ID || !run.Started.Equal(first) || !run.Finished.Equal(first) || run.Skipped {
		t.Fatalf("unexpected run: %+v", run)
	}
	if len(run.Log) != 1 || run.Log[0] != "counting" {
		t.Fatalf("log = %v", run.Log)
	}
	if gotParams.Load() != `{"n":2}` {
		t.Fatalf("handler params = %v", gotParams.Load())
	}
	got, _ := s.Get(sc.ID)
	if got.LastRun == nil || got.LastRun.ID != run.ID || got.Running {
		t.Fatalf("schedule after run: %+v", got)
	}
	second := first.Add(5 * time.Minute)
	if got.NextRun == nil || !got.NextRun.Equal(second) {
		t.Fatalf("NextRun after run = %v, want %s", got.NextRun, second)
	}
	clk.awaitWaiterAt(t, second)

	// jumping far past several due times fires once (no catch-up)
	clk.Advance(17 * time.Minute)
	waitFor(t, "second run", func() bool { return calls.Load() == 2 })
	got, _ = s.Get(sc.ID)
	third := testStart.Add(25 * time.Minute)
	if got.NextRun == nil || !got.NextRun.Equal(third) {
		t.Fatalf("NextRun after jump = %v, want %s", got.NextRun, third)
	}
	clk.awaitWaiterAt(t, third)
	if calls.Load() != 2 {
		t.Fatalf("calls = %d", calls.Load())
	}
	if runs := finishedRuns(t, s, off.ID); len(runs) != 0 {
		t.Fatalf("disabled schedule ran: %+v", runs)
	}
	if offSc, _ := s.Get(off.ID); offSc.NextRun != nil {
		t.Fatalf("disabled schedule has NextRun")
	}
}

func TestOverlappingTriggerSkipped(t *testing.T) {
	s, clk, _ := newTestScheduler(t)
	release := make(chan struct{})
	s.Register(simpleKind("core.slow"), blockingHandler(release))
	startLoop(t, s)
	sc := mustCreate(t, s, Spec{Name: "slow", Kind: "core.slow", Cron: "*/5 * * * *"})

	first := testStart.Add(5 * time.Minute)
	clk.awaitWaiterAt(t, first)
	clk.Advance(5 * time.Minute)
	waitFor(t, "run to start", func() bool {
		got, _ := s.Get(sc.ID)
		return got.Running
	})
	got, _ := s.Get(sc.ID)
	if got.LastRun == nil || got.LastRun.OK != nil {
		t.Fatalf("running schedule: %+v", got.LastRun)
	}
	runningID := got.LastRun.ID
	// The run counts as running before its handler writes the first line.
	var runs []Run
	waitFor(t, "first log line", func() bool {
		runs = finishedRuns(t, s, sc.ID)
		return len(runs) == 1 && len(runs[0].Log) > 0
	})
	if runs[0].OK != nil || len(runs[0].Log) != 1 || runs[0].Log[0] != "started" {
		t.Fatalf("live log of the active run not reported: %+v", runs)
	}
	if _, err := s.RunNow(sc.ID); !errors.Is(err, ErrRunning) {
		t.Fatalf("RunNow while running: %v", err)
	}

	second := first.Add(5 * time.Minute)
	clk.awaitWaiterAt(t, second)
	clk.Advance(5 * time.Minute)
	waitFor(t, "skipped record", func() bool { return len(finishedRuns(t, s, sc.ID)) == 2 })
	runs = finishedRuns(t, s, sc.ID)
	skipped := runs[0]
	if !skipped.Skipped || skipped.OK == nil || *skipped.OK || skipped.Trigger != TriggerCron ||
		!skipped.Started.Equal(second) || !strings.Contains(skipped.Message, "still active") {
		t.Fatalf("skipped run: %+v", skipped)
	}
	if runs[1].ID != runningID || runs[1].OK != nil {
		t.Fatalf("active run should still be running: %+v", runs[1])
	}
	got, _ = s.Get(sc.ID)
	if !got.Running || got.LastRun.ID != runningID {
		t.Fatalf("LastRun must stay on the active run: %+v", got)
	}

	close(release)
	run := waitFinished(t, s, sc.ID, runningID)
	if !*run.OK || run.Message != "released" {
		t.Fatalf("finished run: %+v", run)
	}
	got, _ = s.Get(sc.ID)
	if got.Running || got.LastRun.ID != runningID || got.LastRun.OK == nil || !*got.LastRun.OK {
		t.Fatalf("schedule after release: %+v", got)
	}
	if _, err := s.RunNow(sc.ID); err != nil {
		t.Fatalf("RunNow after finish: %v", err)
	}
}

func TestTimeoutCancelsHandler(t *testing.T) {
	s, clk, _ := newTestScheduler(t)
	s.Register(simpleKind("core.hang"), blockingHandler(nil))
	sc := mustCreate(t, s, Spec{Name: "hang", Kind: "core.hang", Cron: "@daily", TimeoutMinutes: 3})
	runID, err := s.RunNow(sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	clk.awaitWaiterAt(t, testStart.Add(3*time.Minute))
	clk.Advance(2 * time.Minute)
	if got, _ := s.Get(sc.ID); !got.Running {
		t.Fatalf("run ended before the timeout")
	}
	clk.Advance(time.Minute)
	run := waitFinished(t, s, sc.ID, runID)
	if *run.OK || run.Message != "timed out after 3 minutes" || run.Trigger != TriggerManual {
		t.Fatalf("timed-out run: %+v", run)
	}
	if !run.Finished.Equal(testStart.Add(3 * time.Minute)) {
		t.Fatalf("Finished = %s", run.Finished)
	}
	got, _ := s.Get(sc.ID)
	if got.Running || got.LastRun.OK == nil || *got.LastRun.OK {
		t.Fatalf("schedule after timeout: %+v", got)
	}
}

func TestTimeoutKeepsHandlerError(t *testing.T) {
	s, clk, _ := newTestScheduler(t)
	s.Register(simpleKind("core.hang"), func(ctx context.Context, _ json.RawMessage, _ func(string)) (string, error) {
		<-ctx.Done()
		return "", errors.New("rsync killed")
	})
	sc := mustCreate(t, s, Spec{Name: "hang", Kind: "core.hang", Cron: "@daily", TimeoutMinutes: 1})
	runID, _ := s.RunNow(sc.ID)
	clk.awaitWaiterAt(t, testStart.Add(time.Minute))
	clk.Advance(time.Minute)
	run := waitFinished(t, s, sc.ID, runID)
	if run.Message != "timed out after 1 minutes: rsync killed" {
		t.Fatalf("message = %q", run.Message)
	}
}

func TestPanicRecovered(t *testing.T) {
	s, _, _ := newTestScheduler(t)
	s.Register(simpleKind("core.boom"), func(ctx context.Context, _ json.RawMessage, log func(string)) (string, error) {
		log("before")
		panic("kaboom")
	})
	sc := mustCreate(t, s, Spec{Name: "boom", Kind: "core.boom", Cron: "@daily"})
	runID, err := s.RunNow(sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	run := waitFinished(t, s, sc.ID, runID)
	if *run.OK || run.Message != "panic: kaboom" {
		t.Fatalf("panicked run: %+v", run)
	}
	if len(run.Log) != 2 || run.Log[0] != "before" || run.Log[1] != "panic: kaboom" {
		t.Fatalf("log = %v", run.Log)
	}
	got, _ := s.Get(sc.ID)
	if got.Running {
		t.Fatalf("still running after panic")
	}
	// the scheduler keeps working
	if _, err := s.RunNow(sc.ID); err != nil {
		t.Fatalf("RunNow after panic: %v", err)
	}
}

func TestFailedRunMessage(t *testing.T) {
	s, _, _ := newTestScheduler(t)
	s.Register(simpleKind("core.fail"), func(ctx context.Context, _ json.RawMessage, _ func(string)) (string, error) {
		return "partial", errors.New("disk full")
	})
	sc := mustCreate(t, s, Spec{Name: "f", Kind: "core.fail", Cron: "@daily"})
	runID, _ := s.RunNow(sc.ID)
	run := waitFinished(t, s, sc.ID, runID)
	if *run.OK || run.Message != "disk full" {
		t.Fatalf("failed run: %+v", run)
	}
}

func TestRunNowErrors(t *testing.T) {
	s, _, _ := newTestScheduler(t)
	release := make(chan struct{})
	s.Register(simpleKind("core.slow"), blockingHandler(release))
	if _, err := s.RunNow("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RunNow unknown: %v", err)
	}
	// disabled schedules can be run manually
	sc := mustCreate(t, s, Spec{Name: "slow", Kind: "core.slow", Cron: "@daily", Enabled: boolp(false)})
	runID, err := s.RunNow(sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunNow(sc.ID); !errors.Is(err, ErrRunning) {
		t.Fatalf("second RunNow: %v", err)
	}
	close(release)
	run := waitFinished(t, s, sc.ID, runID)
	if !*run.OK || run.Trigger != TriggerManual {
		t.Fatalf("manual run: %+v", run)
	}
}

func TestHistoryAndLogCaps(t *testing.T) {
	s, _, store := newTestScheduler(t, WithHistory(3))
	s.Register(simpleKind("core.chatty"), func(ctx context.Context, _ json.RawMessage, log func(string)) (string, error) {
		for i := 0; i < 1000; i++ {
			log(fmt.Sprintf("line %d", i))
		}
		return "", nil
	})
	sc := mustCreate(t, s, Spec{Name: "c", Kind: "core.chatty", Cron: "@daily"})
	var ids []string
	for i := 0; i < 5; i++ {
		runID, err := s.RunNow(sc.ID)
		if err != nil {
			t.Fatal(err)
		}
		waitFinished(t, s, sc.ID, runID)
		ids = append(ids, runID)
	}
	runs := finishedRuns(t, s, sc.ID)
	if len(runs) != 3 {
		t.Fatalf("history has %d runs, want 3", len(runs))
	}
	for i, r := range runs {
		if r.ID != ids[4-i] {
			t.Fatalf("history order: got %s at %d, want %s", r.ID, i, ids[4-i])
		}
		if len(r.Log) != MaxLogLines {
			t.Fatalf("log has %d lines, want %d", len(r.Log), MaxLogLines)
		}
		if r.Log[0] != "[501 earlier lines dropped]" || r.Log[1] != "line 501" || r.Log[len(r.Log)-1] != "line 999" {
			t.Fatalf("log boundaries: %q %q %q", r.Log[0], r.Log[1], r.Log[len(r.Log)-1])
		}
	}
	// the cap is what is on disk as well
	var onDisk []Run
	if err := store.Load("runs/"+sc.ID, &onDisk); err != nil || len(onDisk) != 3 || len(onDisk[0].Log) != MaxLogLines {
		t.Fatalf("on disk: %d runs, err %v", len(onDisk), err)
	}
}

func TestAppendCappedSmall(t *testing.T) {
	var log []string
	dropped := 0
	for i := 0; i < MaxLogLines; i++ {
		log, dropped = appendCapped(log, dropped, fmt.Sprint(i))
	}
	if len(log) != MaxLogLines || dropped != 0 || log[0] != "0" {
		t.Fatalf("exactly full: len=%d dropped=%d", len(log), dropped)
	}
	log, dropped = appendCapped(log, dropped, "x")
	if len(log) != MaxLogLines || dropped != 2 || log[0] != "[2 earlier lines dropped]" || log[1] != "2" || log[len(log)-1] != "x" {
		t.Fatalf("first overflow: len=%d dropped=%d first=%q second=%q", len(log), dropped, log[0], log[1])
	}
	log, dropped = appendCapped(log, dropped, "y")
	if len(log) != MaxLogLines || dropped != 3 || log[0] != "[3 earlier lines dropped]" || log[1] != "3" || log[len(log)-1] != "y" {
		t.Fatalf("second overflow: len=%d dropped=%d first=%q second=%q", len(log), dropped, log[0], log[1])
	}
}

func TestDeleteWhileRunning(t *testing.T) {
	s, _, store := newTestScheduler(t)
	s.Register(simpleKind("core.slow"), blockingHandler(nil))
	sc := mustCreate(t, s, Spec{Name: "slow", Kind: "core.slow", Cron: "@daily"})
	if _, err := s.RunNow(sc.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(sc.ID); err != nil {
		t.Fatal(err)
	}
	// the cancelled handler returns and finishRun must not resurrect anything
	waitFor(t, "run goroutine to end", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.active) == 0
	})
	s.wg.Wait()
	var onDisk []Run
	if err := store.Load("runs/"+sc.ID, &onDisk); err != nil || len(onDisk) != 0 {
		t.Fatalf("history resurrected: %d runs, %v", len(onDisk), err)
	}
	if list, _ := s.List(); len(list) != 0 {
		t.Fatalf("schedule resurrected")
	}
}

func TestShutdownCancelsRuns(t *testing.T) {
	s, _, _ := newTestScheduler(t)
	s.Register(simpleKind("core.slow"), blockingHandler(nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Start(ctx)
		close(done)
	}()
	sc := mustCreate(t, s, Spec{Name: "slow", Kind: "core.slow", Cron: "@daily"})
	runID, err := s.RunNow(sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "run to start", func() bool {
		got, _ := s.Get(sc.ID)
		return got.Running
	})
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return after cancel")
	}
	run := waitFinished(t, s, sc.ID, runID)
	if *run.OK || run.Message != "cancelled: daemon shutting down" {
		t.Fatalf("run at shutdown: %+v", run)
	}
}

// A run that was active when the process died is reported as interrupted
// by the next instance.
func TestInterruptedRunOnRestart(t *testing.T) {
	s, clk, store := newTestScheduler(t)
	release := make(chan struct{})
	defer close(release)
	s.Register(simpleKind("core.slow"), blockingHandler(release))
	sc := mustCreate(t, s, Spec{Name: "slow", Kind: "core.slow", Cron: "@daily"})
	runID, err := s.RunNow(sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)
	s2 := New(store, testLogger(), WithClock(clk), WithLocation(time.UTC))
	s2.Register(simpleKind("core.slow"), okHandler)
	got, err := s2.Get(sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Running || got.LastRun == nil || got.LastRun.OK == nil || *got.LastRun.OK ||
		got.LastRun.Message != "interrupted by daemon restart" || !got.LastRun.Finished.Equal(testStart.Add(time.Hour)) {
		t.Fatalf("schedule after restart: %+v", got.LastRun)
	}
	runs, _ := s2.Runs(sc.ID)
	if len(runs) != 1 || runs[0].ID != runID || runs[0].OK == nil || *runs[0].OK {
		t.Fatalf("runs after restart: %+v", runs)
	}
	if got.NextRun == nil {
		t.Fatalf("NextRun missing after restart")
	}
}

// Creating a schedule while the loop waits wakes it up: the loop must pick
// up the new, earlier deadline without any timer firing.
func TestLoopWakesOnChange(t *testing.T) {
	s, clk, _ := newTestScheduler(t)
	var calls atomic.Int32
	s.Register(simpleKind("core.c"), func(ctx context.Context, _ json.RawMessage, _ func(string)) (string, error) {
		calls.Add(1)
		return "", nil
	})
	startLoop(t, s)
	mustCreate(t, s, Spec{Name: "hourly", Kind: "core.c", Cron: "@hourly"})
	clk.awaitWaiterAt(t, testStart.Add(time.Hour))
	quick := mustCreate(t, s, Spec{Name: "quick", Kind: "core.c", Cron: "* * * * *"})
	clk.awaitWaiterAt(t, testStart.Add(time.Minute))
	clk.Advance(time.Minute)
	waitFor(t, "quick run", func() bool { return calls.Load() == 1 })
	runs := finishedRuns(t, s, quick.ID)
	if len(runs) != 1 {
		t.Fatalf("quick runs = %d", len(runs))
	}
	// Register of a kind for an orphaned schedule also wakes the loop
	s.Unregister("core.c")
	clk.awaitWaiterAt(t, testStart.Add(2*time.Minute)) // waiter registered before unregister may remain
	clk.Advance(time.Minute)
	if calls.Load() != 1 {
		t.Fatalf("orphaned schedule fired")
	}
	s.Register(simpleKind("core.c"), func(ctx context.Context, _ json.RawMessage, _ func(string)) (string, error) {
		calls.Add(1)
		return "", nil
	})
	clk.awaitWaiterAt(t, testStart.Add(3*time.Minute))
	clk.Advance(time.Minute)
	waitFor(t, "run after re-register", func() bool { return calls.Load() == 2 })
}

// TestClockStep: after the wall clock is stepped forward (NTP after booting
// a Pi without RTC) a due schedule fires within clockRecheck, although the
// timer armed before the step would wait far longer.
func TestClockStep(t *testing.T) {
	s, clk, _ := newTestScheduler(t)
	var calls atomic.Int32
	s.Register(simpleKind("core.c"), func(ctx context.Context, _ json.RawMessage, _ func(string)) (string, error) {
		calls.Add(1)
		return "", nil
	})
	startLoop(t, s)
	sc := mustCreate(t, s, Spec{Name: "daily", Kind: "core.c", Cron: "0 4 * * *"})
	due := testStart.Add(4 * time.Hour)
	clk.awaitWaiterAt(t, due)

	// the clock jumps 30 days ahead; no time passes, no timer fires
	step := 30 * 24 * time.Hour
	clk.Step(step)
	if calls.Load() != 0 {
		t.Fatal("fired on the step itself")
	}
	// the next recheck sees the new time: the missed run fires once
	clk.Advance(clockRecheck)
	waitFor(t, "run after the clock step", func() bool { return calls.Load() == 1 })
	want := testStart.Add(step + 4*time.Hour)
	// Wait for the end of the run too: were it still active at the next due
	// time, the scheduler would rightly skip that one.
	waitFor(t, "NextRun after the step", func() bool {
		got, _ := s.Get(sc.ID)
		return !got.Running && got.NextRun != nil && got.NextRun.Equal(want)
	})
	// and the loop waits for that, measured from the new time
	clk.awaitWaiterAt(t, want)
	clk.Advance(4*time.Hour - clockRecheck)
	waitFor(t, "run at the next due time", func() bool { return calls.Load() == 2 })
}
