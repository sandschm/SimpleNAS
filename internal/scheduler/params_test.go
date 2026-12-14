package scheduler

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestNormalizeParams(t *testing.T) {
	specs := testKind("k").Params
	full := `{"name":"x","share_id":"s1"}`
	cases := []struct {
		name    string
		in      string
		want    string // exact normalized output when ok
		wantErr string // substring of the error when not ok
	}{
		{"defaults filled", full, `{"count":3,"mode":"a","name":"x","share_id":"s1","verbose":false}`, ""},
		{"all given", `{"name":"x","share_id":"s1","count":7,"verbose":true,"mode":"b","dir":"/srv","mount_id":"m1","notes":"hi"}`,
			`{"count":7,"dir":"/srv","mode":"b","mount_id":"m1","name":"x","notes":"hi","share_id":"s1","verbose":true}`, ""},
		{"integral float accepted", `{"name":"x","share_id":"s1","count":5.0}`, `{"count":5,"mode":"a","name":"x","share_id":"s1","verbose":false}`, ""},
		{"null optional dropped", `{"name":"x","share_id":"s1","dir":null}`, `{"count":3,"mode":"a","name":"x","share_id":"s1","verbose":false}`, ""},
		{"missing required string", `{"share_id":"s1"}`, "", `missing required parameter "name"`},
		{"missing required share", `{"name":"x"}`, "", `missing required parameter "share_id"`},
		{"empty required string", `{"name":"  ","share_id":"s1"}`, "", `"name" must not be empty`},
		{"string not a string", `{"name":5,"share_id":"s1"}`, "", `"name" must be a string`},
		{"path not a string", `{"name":"x","share_id":"s1","dir":5}`, "", `"dir" must be a string`},
		{"text not a string", `{"name":"x","share_id":"s1","notes":true}`, "", `"notes" must be a string`},
		{"mount not a string", `{"name":"x","share_id":"s1","mount_id":[]}`, "", `"mount_id" must be a string`},
		{"int as string", `{"name":"x","share_id":"s1","count":"5"}`, "", `"count" must be a number`},
		{"int fractional", `{"name":"x","share_id":"s1","count":5.5}`, "", `"count" must be an integer`},
		{"int below min", `{"name":"x","share_id":"s1","count":0}`, "", `"count" must be at least 1`},
		{"int above max", `{"name":"x","share_id":"s1","count":11}`, "", `"count" must be at most 10`},
		{"bool as string", `{"name":"x","share_id":"s1","verbose":"true"}`, "", `"verbose" must be a boolean`},
		{"bool as number", `{"name":"x","share_id":"s1","verbose":1}`, "", `"verbose" must be a boolean`},
		{"select invalid", `{"name":"x","share_id":"s1","mode":"c"}`, "", `"mode" must be one of a, b`},
		{"select not a string", `{"name":"x","share_id":"s1","mode":1}`, "", `"mode" must be a string`},
		{"unknown key", `{"name":"x","share_id":"s1","extra":1}`, "", `unknown parameter "extra"`},
		{"not an object", `[1,2]`, "", "must be a JSON object"},
		{"scalar", `"x"`, "", "must be a JSON object"},
		{"trailing data", `{"name":"x","share_id":"s1"} {}`, "", "unexpected data"},
		{"empty with required", ``, "", "missing required parameter"},
		{"null with required", `null`, "", "missing required parameter"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeParams(json.RawMessage(tc.in), specs)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got %s", tc.wantErr, got)
				}
				if !errors.Is(err, ErrInvalidParams) {
					t.Fatalf("expected ErrInvalidParams, got %v", err)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %q does not contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestNormalizeParamsNoSpecs(t *testing.T) {
	for _, in := range []string{``, `null`, `{}`, ` { } `} {
		got, err := normalizeParams(json.RawMessage(in), nil)
		if err != nil || string(got) != `{}` {
			t.Fatalf("normalizeParams(%q) = %s, %v; want {}", in, got, err)
		}
	}
	if _, err := normalizeParams(json.RawMessage(`{"a":1}`), nil); !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("expected unknown key error, got %v", err)
	}
}

// A default that violates its own spec is reported at validation time so
// the kind author notices.
func TestNormalizeParamsBadDefault(t *testing.T) {
	specs := []ParamSpec{{Key: "n", Type: ParamInt, Min: intp(5), Default: 1}}
	if _, err := normalizeParams(nil, specs); !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("expected ErrInvalidParams for bad default, got %v", err)
	}
	specs = []ParamSpec{{Key: "n", Type: ParamInt, Default: 1, Required: true}}
	got, err := normalizeParams(nil, specs)
	if err != nil || string(got) != `{"n":1}` {
		t.Fatalf("default should satisfy required: %s, %v", got, err)
	}
}
