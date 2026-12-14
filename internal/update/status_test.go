package update

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatusRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, err := ReadStatus(dir)
	if err != nil || st.Phase != PhaseIdle || st.Log != DefaultLogPath || st.OK != nil {
		t.Fatalf("missing file: %+v %v", st, err)
	}
	started := time.Date(2026, 12, 14, 1, 2, 3, 0, time.UTC)
	updated := started.Add(37 * time.Second)
	ok := true
	in := Status{Phase: PhaseDone, OK: &ok, Message: "Updated", From: "v0.2.0", To: "v0.3.0", Mode: "update", Started: &started, Updated: &updated, Log: DefaultLogPath}
	if err := WriteStatus(dir, in); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(StatusPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	// Exact key set of section 5.3.
	var keys map[string]any
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"phase", "ok", "message", "from", "to", "mode", "started", "updated", "log"} {
		if _, present := keys[k]; !present {
			t.Errorf("key %s missing in %s", k, raw)
		}
	}
	if len(keys) != 9 {
		t.Fatalf("unexpected keys: %s", raw)
	}
	if !strings.Contains(string(raw), `"started":"2026-12-14T01:02:03Z"`) {
		t.Fatalf("timestamps must be RFC3339 in UTC: %s", raw)
	}
	out, err := ReadStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if out.Phase != PhaseDone || out.OK == nil || !*out.OK || out.From != "v0.2.0" || out.To != "v0.3.0" || !out.Started.Equal(started) || !out.Updated.Equal(updated) {
		t.Fatalf("round trip: %+v", out)
	}
	if !out.Final() || (Status{Phase: PhaseMigrating}).Final() {
		t.Fatal("Final() wrong")
	}

	// What install.sh writes (null ok, no nanoseconds) parses too.
	shell := `{"phase":"migrating","ok":null,"message":"Applying 2 migrations","from":"v0.2.0","to":"v0.3.0","mode":"update","started":"2026-12-14T01:02:03Z","updated":"2026-12-14T01:02:40Z","log":"/var/log/simplenas-install.log"}` + "\n"
	if err := os.WriteFile(StatusPath(dir), []byte(shell), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = ReadStatus(dir)
	if err != nil || out.Phase != PhaseMigrating || out.OK != nil || out.Message != "Applying 2 migrations" || out.Updated.Minute() != 2 || out.Updated.Second() != 40 {
		t.Fatalf("shell status: %+v %v", out, err)
	}

	// Corrupt file: idle status plus error.
	if err := os.WriteFile(StatusPath(dir), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = ReadStatus(dir)
	if err == nil || out.Phase != PhaseIdle {
		t.Fatalf("corrupt: %+v %v", out, err)
	}
	if StatusPath("/var/lib/simplenas") != filepath.Join("/var/lib/simplenas", "update", "status.json") {
		t.Fatal("StatusPath")
	}
}
