package migrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"simplenas/internal/config"
	"simplenas/internal/state"
)

func testEnv(t *testing.T) Env {
	t.Helper()
	dir := t.TempDir()
	return Env{Cfg: config.Default(), Store: state.New(dir)}
}

func noop(context.Context, Env) error { return nil }

func TestRegistryHasBaselineAndRejectsDuplicates(t *testing.T) {
	all := All()
	if len(all) == 0 || all[0].ID != "0001-baseline" {
		t.Fatalf("expected 0001-baseline first, got %+v", all)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate Register did not panic")
		}
	}()
	Register(Migration{ID: "0001-baseline", Title: "dup", Up: noop})
}

func TestRegisterRejectsBadIDs(t *testing.T) {
	for _, id := range []string{"1-x", "abcd-x", "0002", "0002-", "0002-Bad_Name"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%q: expected panic", id)
				}
			}()
			Register(Migration{ID: id, Up: noop})
		}()
	}
}

func TestOrderingAndLedger(t *testing.T) {
	env := testEnv(t)
	var order []string
	mk := func(id string) Migration {
		return Migration{ID: id, Title: "t " + id, Up: func(context.Context, Env) error {
			order = append(order, id)
			return nil
		}}
	}
	// Deliberately out of order.
	r := New(env, "v0.3.0", []Migration{mk("0003-c"), mk("0001-a"), mk("0002-b")})
	applied, err := r.Apply(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"0001-a", "0002-b", "0003-c"}
	if strings.Join(applied, ",") != strings.Join(want, ",") || strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("applied=%v order=%v", applied, order)
	}

	// Ledger file shape.
	raw, err := os.ReadFile(filepath.Join(env.Store.Dir(), "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["core_version"] != "v0.3.0" {
		t.Fatalf("core_version=%v", doc["core_version"])
	}
	entries := doc["applied"].([]any)
	if len(entries) != 3 {
		t.Fatalf("applied entries=%d", len(entries))
	}
	first := entries[0].(map[string]any)
	if first["id"] != "0001-a" || first["version"] != "v0.3.0" || first["at"] == "" {
		t.Fatalf("entry=%v", first)
	}

	// Round trip through the typed Ledger.
	l, err := r.Ledger()
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Applied) != 3 || !l.has("0002-b") || l.CoreVersion != "v0.3.0" {
		t.Fatalf("ledger=%+v", l)
	}
}

func TestIdempotent(t *testing.T) {
	env := testEnv(t)
	calls := 0
	ms := []Migration{{ID: "0001-a", Up: func(context.Context, Env) error { calls++; return nil }}}
	r := New(env, "v1", ms)
	if _, err := r.Apply(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	applied, err := r.Apply(context.Background(), false)
	if err != nil || len(applied) != 0 || calls != 1 {
		t.Fatalf("second apply: applied=%v err=%v calls=%d", applied, err, calls)
	}
	// A newer binary with the same migrations only bumps core_version.
	r2 := New(env, "v2", ms)
	if _, err := r2.Apply(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	l, _ := r2.Ledger()
	if l.CoreVersion != "v2" || len(l.Applied) != 1 {
		t.Fatalf("ledger=%+v", l)
	}
}

func TestBreakingGate(t *testing.T) {
	env := testEnv(t)
	ran := map[string]bool{}
	mk := func(id string, breaking bool) Migration {
		return Migration{ID: id, Breaking: breaking, Up: func(context.Context, Env) error { ran[id] = true; return nil }}
	}
	r := New(env, "v1", []Migration{mk("0001-a", false), mk("0002-b", true), mk("0003-c", false)})
	pending, breaking, err := r.Pending()
	if err != nil || len(pending) != 3 || !breaking {
		t.Fatalf("pending=%d breaking=%v err=%v", len(pending), breaking, err)
	}
	applied, err := r.Apply(context.Background(), false)
	if !errors.Is(err, ErrBreaking) || len(applied) != 0 || len(ran) != 0 {
		t.Fatalf("expected ErrBreaking with nothing applied, got applied=%v err=%v ran=%v", applied, err, ran)
	}
	if _, err := os.Stat(filepath.Join(env.Store.Dir(), "schema.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ledger must not be written when refusing: %v", err)
	}
	applied, err = r.Apply(context.Background(), true)
	if err != nil || len(applied) != 3 {
		t.Fatalf("upgrade apply: %v %v", applied, err)
	}
	if !strings.Contains(New(env, "v1", []Migration{mk("0004-d", true)}).Plan(), "[BREAKING]") {
		t.Fatal("plan should flag breaking migrations")
	}
}

func TestFailureStopsAndRecordsEarlier(t *testing.T) {
	env := testEnv(t)
	fail := true
	ms := []Migration{
		{ID: "0001-a", Up: noop},
		{ID: "0002-b", Title: "boom", Up: func(context.Context, Env) error {
			if fail {
				return errors.New("disk full")
			}
			return nil
		}},
		{ID: "0003-c", Up: noop},
	}
	r := New(env, "v1", ms)
	applied, err := r.Apply(context.Background(), false)
	if err == nil || !strings.Contains(err.Error(), "0002-b") || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err=%v", err)
	}
	if len(applied) != 1 || applied[0] != "0001-a" {
		t.Fatalf("applied=%v", applied)
	}
	l, _ := r.Ledger()
	if len(l.Applied) != 1 || l.Applied[0].ID != "0001-a" {
		t.Fatalf("ledger=%+v", l)
	}
	fail = false
	applied, err = r.Apply(context.Background(), false)
	if err != nil || strings.Join(applied, ",") != "0002-b,0003-c" {
		t.Fatalf("retry: applied=%v err=%v", applied, err)
	}
}

func TestDryRunDoesNotRecord(t *testing.T) {
	env := testEnv(t)
	env.DryRun = true
	r := New(env, "v1", []Migration{{ID: "0001-a", Up: noop}})
	applied, err := r.Apply(context.Background(), false)
	if err != nil || len(applied) != 1 {
		t.Fatalf("%v %v", applied, err)
	}
	if _, err := os.Stat(filepath.Join(env.Store.Dir(), "schema.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry run must not write the ledger")
	}
}

func TestCLIExitCodes(t *testing.T) {
	// The CLI uses the global registry: baseline only, so compatible.
	env := testEnv(t)
	var out bytes.Buffer
	if rc := CLI(context.Background(), env, "v0.3.0", []string{"--plan"}, &out); rc != ExitPending {
		t.Fatalf("plan with pending baseline: rc=%d out=%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "0001-baseline") {
		t.Fatalf("plan output: %s", out.String())
	}
	out.Reset()
	if rc := CLI(context.Background(), env, "v0.3.0", nil, &out); rc != ExitOK || !strings.Contains(out.String(), "applied 0001-baseline") {
		t.Fatalf("apply: rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := CLI(context.Background(), env, "v0.3.0", []string{"--plan"}, &out); rc != ExitOK {
		t.Fatalf("plan after apply: rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := CLI(context.Background(), env, "v0.3.0", []string{"--bogus"}, &out); rc != ExitError {
		t.Fatalf("bad flag: rc=%d", rc)
	}
	// Unreadable ledger -> error exit.
	bad := testEnv(t)
	if err := os.MkdirAll(bad.Store.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad.Store.Dir(), "schema.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if rc := CLI(context.Background(), bad, "v0.3.0", []string{"--plan"}, &out); rc != ExitError {
		t.Fatalf("corrupt ledger: rc=%d out=%s", rc, out.String())
	}
}

func TestCLIBreakingExitCodes(t *testing.T) {
	// Register a breaking test migration in the global registry once; the
	// registry is process-wide, so give it an ID far away from real ones.
	Register(Migration{ID: "9999-test-breaking", Title: "test only", Breaking: true, Up: noop})
	env := testEnv(t)
	var out bytes.Buffer
	if rc := CLI(context.Background(), env, "v9", []string{"--plan"}, &out); rc != ExitBreaking {
		t.Fatalf("plan: rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := CLI(context.Background(), env, "v9", nil, &out); rc != ExitBreaking || !strings.Contains(out.String(), "--upgrade") {
		t.Fatalf("apply without --upgrade: rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := CLI(context.Background(), env, "v9", []string{"--upgrade"}, &out); rc != ExitOK {
		t.Fatalf("apply with --upgrade: rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := CLI(context.Background(), env, "v9", []string{"--plan"}, &out); rc != ExitOK {
		t.Fatalf("plan after upgrade: rc=%d out=%s", rc, out.String())
	}
}
