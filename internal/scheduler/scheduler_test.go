package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"simplenas/internal/state"
)

func newTestStore(t *testing.T) *state.Store {
	t.Helper()
	return state.New(t.TempDir())
}

var idRe = regexp.MustCompile(`^[0-9a-f]{8}$`)

func TestCreateDefaultsAndValidation(t *testing.T) {
	s, _, _ := newTestScheduler(t)
	s.Register(testKind("core.test"), okHandler)

	sc := mustCreate(t, s, Spec{Name: "  Nightly  ", Kind: "core.test", Cron: "0 3 * * *",
		Params: json.RawMessage(`{"name":"x","share_id":"s1"}`)})
	if !idRe.MatchString(sc.ID) {
		t.Fatalf("id %q is not 8 hex chars", sc.ID)
	}
	if sc.Name != "Nightly" || !sc.Enabled || sc.TimeoutMinutes != 120 || sc.Orphaned || sc.Running {
		t.Fatalf("unexpected defaults: %+v", sc)
	}
	if string(sc.Params) != `{"count":3,"mode":"a","name":"x","share_id":"s1","verbose":false}` {
		t.Fatalf("params not normalized: %s", sc.Params)
	}
	if !sc.Created.Equal(testStart) || !sc.Updated.Equal(testStart) {
		t.Fatalf("timestamps not from clock: %+v", sc)
	}
	if sc.NextRun == nil || !sc.NextRun.Equal(time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("NextRun = %v", sc.NextRun)
	}
	if sc.LastRun != nil {
		t.Fatalf("LastRun should be nil")
	}

	cases := []struct {
		name string
		spec Spec
		want error
	}{
		{"missing name", Spec{Kind: "core.test", Cron: "@daily", Params: json.RawMessage(`{"name":"x","share_id":"s"}`)}, ErrInvalidSpec},
		{"name too long", Spec{Name: strings.Repeat("x", 81), Kind: "core.test", Cron: "@daily", Params: json.RawMessage(`{"name":"x","share_id":"s"}`)}, ErrInvalidSpec},
		{"unknown kind", Spec{Name: "n", Kind: "core.nope", Cron: "@daily"}, ErrUnknownKind},
		{"bad cron", Spec{Name: "n", Kind: "core.test", Cron: "@every 1h", Params: json.RawMessage(`{"name":"x","share_id":"s"}`)}, ErrInvalidCron},
		{"bad params", Spec{Name: "n", Kind: "core.test", Cron: "@daily", Params: json.RawMessage(`{"name":"x"}`)}, ErrInvalidParams},
		{"timeout too big", Spec{Name: "n", Kind: "core.test", Cron: "@daily", TimeoutMinutes: 1441, Params: json.RawMessage(`{"name":"x","share_id":"s"}`)}, ErrInvalidSpec},
		{"timeout negative", Spec{Name: "n", Kind: "core.test", Cron: "@daily", TimeoutMinutes: -1, Params: json.RawMessage(`{"name":"x","share_id":"s"}`)}, ErrInvalidSpec},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.Create(tc.spec); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	list, _ := s.List()
	if len(list) != 1 {
		t.Fatalf("failed creates must not persist, have %d", len(list))
	}
	name80 := strings.Repeat("ä", 80)
	if sc, err := s.Create(Spec{Name: name80, Kind: "core.test", Cron: "@daily", TimeoutMinutes: 1440,
		Params: json.RawMessage(`{"name":"x","share_id":"s"}`), Enabled: boolp(false)}); err != nil || sc.Name != name80 || sc.NextRun != nil || sc.Enabled {
		t.Fatalf("80-char name / max timeout / disabled: %+v %v", sc, err)
	}
}

func TestPersistenceRoundTrip(t *testing.T) {
	store := newTestStore(t)
	clk := newFakeClock(testStart)
	open := func() *Scheduler {
		s := New(store, testLogger(), WithClock(clk), WithLocation(time.UTC))
		s.Register(testKind("core.test"), okHandler)
		return s
	}

	s1 := open()
	created := mustCreate(t, s1, Spec{Name: "a", Kind: "core.test", Cron: "*/10 * * * *",
		Params: json.RawMessage(`{"name":"x","share_id":"s1"}`), TimeoutMinutes: 30})
	if _, err := os.Stat(filepath.Join(store.Dir(), "schedules.json")); err != nil {
		t.Fatalf("schedules.json missing: %v", err)
	}

	s2 := open()
	got, err := s2.Get(created.ID)
	if err != nil {
		t.Fatalf("Get after reload: %v", err)
	}
	if got.Name != "a" || got.Kind != "core.test" || got.Cron != "*/10 * * * *" || got.TimeoutMinutes != 30 ||
		string(got.Params) != string(created.Params) || !got.Created.Equal(created.Created) {
		t.Fatalf("reloaded schedule differs: %+v vs %+v", got, created)
	}
	if got.NextRun == nil || !got.NextRun.Equal(*created.NextRun) {
		t.Fatalf("NextRun after reload = %v, want %v", got.NextRun, created.NextRun)
	}

	clk.Advance(time.Minute)
	upd, err := s2.Update(created.ID, Spec{Name: "b", Kind: "core.test", Cron: "0 4 * * *", Enabled: boolp(false),
		Params: json.RawMessage(`{"name":"y","share_id":"s2","count":9}`)})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if upd.ID != created.ID || upd.Name != "b" || upd.Cron != "0 4 * * *" || upd.Enabled || upd.NextRun != nil ||
		upd.TimeoutMinutes != 120 || !upd.Created.Equal(created.Created) || !upd.Updated.Equal(testStart.Add(time.Minute)) {
		t.Fatalf("Update result: %+v", upd)
	}
	if string(upd.Params) != `{"count":9,"mode":"a","name":"y","share_id":"s2","verbose":false}` {
		t.Fatalf("Update params: %s", upd.Params)
	}
	// invalid update leaves the schedule untouched
	if _, err := s2.Update(created.ID, Spec{Name: "c", Kind: "core.test", Cron: "bogus"}); !errors.Is(err, ErrInvalidCron) {
		t.Fatalf("expected ErrInvalidCron, got %v", err)
	}
	if _, err := s2.Update("nope", Spec{Name: "c", Kind: "core.test", Cron: "@daily"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	s3 := open()
	got, err = s3.Get(created.ID)
	if err != nil || got.Name != "b" || got.Enabled || got.NextRun != nil {
		t.Fatalf("reload after update: %+v %v", got, err)
	}
	// re-enabling computes NextRun again
	en, err := s3.Update(created.ID, Spec{Name: "b", Kind: "core.test", Cron: "0 4 * * *",
		Params: json.RawMessage(`{"name":"y","share_id":"s2"}`)})
	if err != nil || en.NextRun == nil || !en.NextRun.Equal(time.Date(2026, 1, 1, 4, 0, 0, 0, time.UTC)) {
		t.Fatalf("re-enable: %+v %v", en, err)
	}
	// run once so a history document exists
	runID, err := s3.RunNow(created.ID)
	if err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	waitFinished(t, s3, created.ID, runID)
	runsPath := filepath.Join(store.Dir(), "runs", created.ID+".json")
	if _, err := os.Stat(runsPath); err != nil {
		t.Fatalf("runs document missing: %v", err)
	}
	if err := s3.Delete(created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := s3.Delete(created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete: %v", err)
	}
	if _, err := os.Stat(runsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("runs document should be removed, stat err = %v", err)
	}

	s4 := open()
	if _, err := s4.Get(created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after delete: %v", err)
	}
	if _, err := s4.Runs(created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Runs after delete: %v", err)
	}
	list, _ := s4.List()
	if len(list) != 0 {
		t.Fatalf("List after delete: %d", len(list))
	}
}

func TestEnsureCreatesOnce(t *testing.T) {
	s, _, store := newTestScheduler(t)
	s.Register(simpleKind("core.update-check"), okHandler)
	spec := Spec{Name: "Update check", Kind: "core.update-check", Cron: "0 4 * * *"}
	a, created, err := s.Ensure(spec)
	if err != nil || !created {
		t.Fatalf("first Ensure: created=%v err=%v", created, err)
	}
	b, created, err := s.Ensure(Spec{Name: "other name", Kind: "core.update-check", Cron: "@hourly"})
	if err != nil || created || b.ID != a.ID || b.Name != "Update check" {
		t.Fatalf("second Ensure: created=%v err=%v sched=%+v", created, err, b)
	}
	// survives a restart
	s2 := New(store, testLogger(), WithClock(newFakeClock(testStart)), WithLocation(time.UTC))
	s2.Register(simpleKind("core.update-check"), okHandler)
	c, created, err := s2.Ensure(spec)
	if err != nil || created || c.ID != a.ID {
		t.Fatalf("Ensure after reload: created=%v err=%v", created, err)
	}
	list, _ := s2.List()
	if len(list) != 1 {
		t.Fatalf("expected one schedule, got %d", len(list))
	}
	if _, _, err := s.Ensure(Spec{Name: "x", Kind: "core.unknown", Cron: "@daily"}); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("Ensure unknown kind: %v", err)
	}
}

func TestRegistryKindsAndOrphans(t *testing.T) {
	s, _, _ := newTestScheduler(t)
	s.Register(simpleKind("plugin.x.b"), okHandler)
	s.Register(simpleKind("plugin.x.a"), okHandler)
	s.Register(simpleKind("core.c"), okHandler)
	s.Register(simpleKind("plugin.y.a"), okHandler)
	kinds := s.Kinds()
	var names []string
	for _, k := range kinds {
		names = append(names, k.Kind)
	}
	if strings.Join(names, ",") != "core.c,plugin.x.a,plugin.x.b,plugin.y.a" {
		t.Fatalf("Kinds not sorted: %v", names)
	}
	// Register replaces
	k := simpleKind("core.c")
	k.Label = map[string]string{"de": "Neu", "en": "New"}
	s.Register(k, okHandler)
	if kinds = s.Kinds(); len(kinds) != 4 || kinds[0].Label["en"] != "New" {
		t.Fatalf("Register did not replace: %+v", kinds)
	}
	// nameless kinds are ignored
	s.Register(Kind{}, okHandler)
	if len(s.Kinds()) != 4 {
		t.Fatalf("empty kind registered")
	}

	xa := mustCreate(t, s, Spec{Name: "xa", Kind: "plugin.x.a", Cron: "@hourly"})
	xb := mustCreate(t, s, Spec{Name: "xb", Kind: "plugin.x.b", Cron: "@hourly"})
	ya := mustCreate(t, s, Spec{Name: "ya", Kind: "plugin.y.a", Cron: "@hourly"})
	cc := mustCreate(t, s, Spec{Name: "c", Kind: "core.c", Cron: "@hourly"})

	s.Unregister("plugin.x.")
	if names = nil; true {
		for _, k := range s.Kinds() {
			names = append(names, k.Kind)
		}
	}
	if strings.Join(names, ",") != "core.c,plugin.y.a" {
		t.Fatalf("after Unregister: %v", names)
	}
	for _, id := range []string{xa.ID, xb.ID} {
		sc, err := s.Get(id)
		if err != nil || !sc.Orphaned || sc.NextRun != nil {
			t.Fatalf("expected orphaned without NextRun: %+v %v", sc, err)
		}
		if _, err := s.RunNow(id); !errors.Is(err, ErrUnknownKind) {
			t.Fatalf("RunNow on orphan: %v", err)
		}
	}
	for _, id := range []string{ya.ID, cc.ID} {
		if sc, _ := s.Get(id); sc.Orphaned || sc.NextRun == nil {
			t.Fatalf("unaffected schedule changed: %+v", sc)
		}
	}
	// orphaned schedules can still be edited when the kind stays the same
	upd, err := s.Update(xa.ID, Spec{Name: "xa off", Kind: "plugin.x.a", Cron: "@daily", Enabled: boolp(false), Params: json.RawMessage(`{"foo":1}`)})
	if err != nil || !upd.Orphaned || upd.Name != "xa off" || string(upd.Params) != `{"foo":1}` {
		t.Fatalf("Update orphan: %+v %v", upd, err)
	}
	if _, err := s.Update(xa.ID, Spec{Name: "xa", Kind: "plugin.x.b", Cron: "@daily"}); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("Update orphan to other orphan kind: %v", err)
	}
	// re-registering un-orphans and recomputes NextRun for enabled ones
	s.Register(simpleKind("plugin.x.b"), okHandler)
	if sc, _ := s.Get(xb.ID); sc.Orphaned || sc.NextRun == nil {
		t.Fatalf("re-registered kind still orphaned: %+v", sc)
	}
	// Unregister with empty prefix is a no-op
	s.Unregister("")
	if len(s.Kinds()) != 3 {
		t.Fatalf("Unregister(\"\") removed kinds")
	}

	n, err := s.DeleteByKindPrefix("plugin.x.")
	if err != nil || n != 2 {
		t.Fatalf("DeleteByKindPrefix: n=%d err=%v", n, err)
	}
	list, _ := s.List()
	if len(list) != 2 {
		t.Fatalf("expected 2 schedules left, got %d", len(list))
	}
	for _, sc := range list {
		if sc.ID == xa.ID || sc.ID == xb.ID {
			t.Fatalf("plugin.x schedule survived: %+v", sc)
		}
	}
	if n, _ := s.DeleteByKindPrefix("plugin.x."); n != 0 {
		t.Fatalf("second DeleteByKindPrefix: %d", n)
	}
	if n, _ := s.DeleteByKindPrefix(""); n != 0 {
		t.Fatalf("DeleteByKindPrefix(\"\") deleted %d", n)
	}
}

func TestCLIList(t *testing.T) {
	s, _, store := newTestScheduler(t)
	s.Register(simpleKind("core.c"), okHandler)
	sc := mustCreate(t, s, Spec{Name: "Nightly backup", Kind: "core.c", Cron: "0 3 * * *"})
	runID, err := s.RunNow(sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitFinished(t, s, sc.ID, runID)

	// a fresh instance without kinds, like the CLI process
	cli := New(store, testLogger(), WithLocation(time.UTC))
	var out bytes.Buffer
	if code := cli.CLI(context.Background(), []string{"schedule", "list"}, &out); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	text := out.String()
	for _, want := range []string{sc.ID, "Nightly backup", "core.c", "0 3 * * *", "true", "2026-01-01 00:00:00 ok"} {
		if !strings.Contains(text, want) {
			t.Fatalf("output lacks %q:\n%s", want, text)
		}
	}
	out.Reset()
	if code := cli.CLI(context.Background(), []string{"bogus"}, &out); code != 2 || !strings.Contains(out.String(), "usage") {
		t.Fatalf("unknown subcommand: exit %d, %s", code, out.String())
	}
	out.Reset()
	if code := cli.CLI(context.Background(), nil, &out); code != 2 {
		t.Fatalf("no args: exit %d", code)
	}
	out.Reset()
	if code := cli.CLI(context.Background(), []string{"help"}, &out); code != 0 {
		t.Fatalf("help: exit %d", code)
	}
}

// A corrupt schedules document is moved aside instead of being silently
// overwritten.
func TestCorruptSchedulesMovedAside(t *testing.T) {
	store := newTestStore(t)
	p := filepath.Join(store.Dir(), "schedules.json")
	if err := os.MkdirAll(store.Dir(), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(store, testLogger(), WithClock(newFakeClock(testStart)))
	if list, _ := s.List(); len(list) != 0 {
		t.Fatalf("expected empty list")
	}
	if _, err := os.Stat(p + ".corrupt"); err != nil {
		t.Fatalf("corrupt file not preserved: %v", err)
	}
}
