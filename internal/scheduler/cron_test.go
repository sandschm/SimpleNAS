package scheduler

import (
	"errors"
	"testing"
	"time"
)

func TestParseCron(t *testing.T) {
	now := time.Date(2026, 3, 10, 10, 17, 0, 0, time.UTC)
	cases := []struct {
		expr string
		ok   bool
	}{
		{"*/5 * * * *", true},
		{"0 3 * * *", true},
		{"  0 3 * * *  ", true},
		{"0 0 1 * *", true},
		{"30 2 * * 1-5", true},
		{"0 12 * * MON,WED", true},
		{"0 0 1 JAN,JUL *", true},
		{"15 */2 * * ?", true},
		{"@hourly", true},
		{"@daily", true},
		{"@weekly", true},
		{"@monthly", true},
		{"@yearly", true},
		{"", false},
		{"   ", false},
		{"@every 1h", false},
		{"@every 30m", false},
		{"@annually", false},
		{"@midnight", false},
		{"@Daily", false},
		{"* * * * * *", false}, // 6 fields (seconds)
		{"* * * *", false},     // 4 fields
		{"60 * * * *", false},
		{"0 25 * * *", false},
		{"0 0 32 * *", false},
		{"0 0 * 13 *", false},
		{"0 0 * * 8", false},
		{"foo bar baz qux quux", false},
		{"TZ=UTC 0 3 * * *", false},
		{"CRON_TZ=Europe/Berlin 0 3 * * *", false},
		{"0 0 30 2 *", false}, // never fires
		{"0 0 31 4,6,9,11 *", false},
	}
	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			sched, norm, err := checkCron(tc.expr, now)
			if tc.ok {
				if err != nil {
					t.Fatalf("expected %q to parse, got %v", tc.expr, err)
				}
				if sched == nil || norm == "" {
					t.Fatalf("expected schedule and normalized expression")
				}
				if sched.Next(now).IsZero() {
					t.Fatalf("expected a next time")
				}
				return
			}
			if err == nil {
				t.Fatalf("expected %q to be rejected", tc.expr)
			}
			if !errors.Is(err, ErrInvalidCron) {
				t.Fatalf("expected ErrInvalidCron, got %v", err)
			}
		})
	}
}

func TestNextRun(t *testing.T) {
	// 2026-03-10 is a Tuesday.
	now := time.Date(2026, 3, 10, 10, 17, 0, 0, time.UTC)
	cases := []struct {
		expr string
		want time.Time
	}{
		{"*/5 * * * *", time.Date(2026, 3, 10, 10, 20, 0, 0, time.UTC)},
		{"17 10 * * *", time.Date(2026, 3, 11, 10, 17, 0, 0, time.UTC)}, // strictly after now
		{"0 3 * * *", time.Date(2026, 3, 11, 3, 0, 0, 0, time.UTC)},
		{"0 9 * * 1", time.Date(2026, 3, 16, 9, 0, 0, 0, time.UTC)},
		{"@hourly", time.Date(2026, 3, 10, 11, 0, 0, 0, time.UTC)},
		{"@daily", time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC)},
		{"@weekly", time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)},
		{"@monthly", time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		{"@yearly", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
	}
	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			sched, _, err := checkCron(tc.expr, now)
			if err != nil {
				t.Fatal(err)
			}
			got := sched.Next(now)
			if !got.Equal(tc.want) {
				t.Fatalf("Next(%s) = %s, want %s", now, got, tc.want)
			}
		})
	}
}

// TestNextRunLocation checks that Create evaluates the expression in the
// configured location and reports NextRun in it.
func TestNextRunLocation(t *testing.T) {
	zone := time.FixedZone("plus2", 2*3600)
	store := newTestStore(t)
	clk := newFakeClock(time.Date(2026, 3, 10, 10, 17, 0, 0, time.UTC)) // 12:17 in plus2
	s := New(store, testLogger(), WithClock(clk), WithLocation(zone))
	s.Register(simpleKind("core.simple"), okHandler)
	sc := mustCreate(t, s, Spec{Name: "n", Kind: "core.simple", Cron: "0 13 * * *"})
	want := time.Date(2026, 3, 10, 13, 0, 0, 0, zone)
	if sc.NextRun == nil || !sc.NextRun.Equal(want) {
		t.Fatalf("NextRun = %v, want %s", sc.NextRun, want)
	}
	if sc.NextRun.Location().String() != zone.String() {
		t.Fatalf("NextRun location = %s, want %s", sc.NextRun.Location(), zone)
	}
	if sc.Created.Location().String() != zone.String() {
		t.Fatalf("Created location = %s, want %s", sc.Created.Location(), zone)
	}
}
