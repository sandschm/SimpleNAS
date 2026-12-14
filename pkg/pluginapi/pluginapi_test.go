package pluginapi

import (
	"errors"
	"strings"
	"testing"
)

const goodManifest = `{
  "id": "example", "name": "Example", "version": "0.1.0", "protocol": 1, "exec": "bin/example",
  "description": {"de": "Beispiel", "en": "Example"},
  "requires": {"core": ">=0.3.0", "arch": ["arm64", "amd64"], "min_memory_mb": 256},
  "nav": {"label": {"de": "Beispiel", "en": "Example"}, "icon": "puzzle"},
  "ui": {"mode": "generic"},
  "settings": [
    {"key": "greeting", "type": "string", "label": {"en": "Greeting"}, "default": "hello", "required": true},
    {"key": "token", "type": "password", "label": {"en": "Token"}, "secret": true},
    {"key": "level", "type": "int", "label": {"en": "Level"}, "default": 3, "min": 1, "max": 5},
    {"key": "mode", "type": "select", "label": {"en": "Mode"}, "default": "fast", "options": [{"value": "fast", "label": {"en": "Fast"}}, {"value": "safe", "label": {"en": "Safe"}}]},
    {"key": "verbose", "type": "bool", "label": {"en": "Verbose"}},
    {"key": "dir", "type": "path", "label": {"en": "Dir"}, "default": "/srv/x"}
  ],
  "share_options": [{"key": "scan", "type": "bool", "label": {"en": "Scan"}, "default": false}],
  "jobs": [{"kind": "hello", "label": {"en": "Say hello"}, "params": [{"key": "share_id", "type": "share", "label": {"en": "Share"}, "required": true}]}],
  "events": ["share.changed"]
}`

func TestParseManifestGood(t *testing.T) {
	m, err := ParseManifest([]byte(goodManifest))
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "example" || len(m.Settings) != 6 || len(m.Jobs) != 1 || m.Nav.Label.Get("de") != "Beispiel" {
		t.Fatalf("unexpected manifest %+v", m)
	}
	if m.Description.Get("fr") != "Example" {
		t.Error("Text fallback to en failed")
	}
}

func TestParseManifestBad(t *testing.T) {
	mutate := func(from, to string) string { return strings.Replace(goodManifest, from, to, 1) }
	cases := map[string]string{
		"bad id":               mutate(`"id": "example"`, `"id": "Example!"`),
		"bad version":          mutate(`"version": "0.1.0"`, `"version": "1"`),
		"bad protocol":         mutate(`"protocol": 1`, `"protocol": 2`),
		"abs exec":             mutate(`"exec": "bin/example"`, `"exec": "/bin/sh"`),
		"dotdot exec":          mutate(`"exec": "bin/example"`, `"exec": "../x"`),
		"bad ui mode":          mutate(`"mode": "generic"`, `"mode": "popup"`),
		"bad key":              mutate(`"key": "greeting"`, `"key": "Greeting"`),
		"dup key":              mutate(`"key": "token"`, `"key": "greeting"`),
		"select no options":    mutate(`"options": [{"value": "fast", "label": {"en": "Fast"}}, {"value": "safe", "label": {"en": "Safe"}}]`, `"options": []`),
		"share in settings":    mutate(`"type": "string", "label": {"en": "Greeting"}`, `"type": "share", "label": {"en": "Greeting"}`),
		"secret on int":        mutate(`"type": "int", "label": {"en": "Level"}`, `"type": "int", "secret": true, "label": {"en": "Level"}`),
		"default out of range": mutate(`"default": 3, "min": 1, "max": 5`, `"default": 9, "min": 1, "max": 5`),
		"bad job kind":         mutate(`"kind": "hello"`, `"kind": "Hello World"`),
		"unknown event":        mutate(`"share.changed"`, `"disk.full"`),
		"no name":              mutate(`"name": "Example"`, `"name": " "`),
		"invalid json":         "{",
	}
	for name, src := range cases {
		if _, err := ParseManifest([]byte(src)); err == nil {
			t.Errorf("%s: expected error", name)
		} else if !errors.Is(err, ErrInvalidManifest) {
			t.Errorf("%s: error %v is not ErrInvalidManifest", name, err)
		}
	}
}

func TestValidateValues(t *testing.T) {
	m, err := ParseManifest([]byte(goodManifest))
	if err != nil {
		t.Fatal(err)
	}
	def := Defaults(m.Settings)
	if def["greeting"] != "hello" || def["level"] != 3 || def["mode"] != "fast" || def["verbose"] != false || def["token"] != "" || def["dir"] != "/srv/x" {
		t.Fatalf("defaults: %+v", def)
	}
	out, err := ValidateValues(m.Settings, map[string]any{"greeting": "hi", "level": "4", "verbose": "true", "token": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if out["greeting"] != "hi" || out["level"] != 4 || out["verbose"] != true || out["token"] != "s3cret" || out["mode"] != "fast" {
		t.Fatalf("coerced: %+v", out)
	}
	bad := []struct {
		name string
		in   map[string]any
		fld  string
	}{
		{"unknown", map[string]any{"nope": 1}, "nope"},
		{"required empty", map[string]any{"greeting": ""}, "greeting"},
		{"int range", map[string]any{"level": 7}, "level"},
		{"int float", map[string]any{"level": 2.5}, "level"},
		{"int string", map[string]any{"level": "abc"}, "level"},
		{"bool", map[string]any{"verbose": "maybe"}, "verbose"},
		{"select", map[string]any{"mode": "turbo"}, "mode"},
		{"path relative", map[string]any{"dir": "srv/x"}, "dir"},
		{"control chars", map[string]any{"greeting": "a\nb"}, "greeting"},
		{"type", map[string]any{"greeting": 5}, "greeting"},
	}
	for _, c := range bad {
		_, err := ValidateValues(m.Settings, c.in)
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != c.fld || !errors.Is(err, ErrInvalidValue) {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
	// nil values are ignored (keep default)
	out, err = ValidateValues(m.Settings, map[string]any{"level": nil})
	if err != nil || out["level"] != 3 {
		t.Errorf("nil value: %v %v", out, err)
	}
}

func TestSecrets(t *testing.T) {
	m, _ := ParseManifest([]byte(goodManifest))
	stored := map[string]any{"greeting": "hi", "token": "s3cret", "level": 2}
	masked := MaskSecrets(m.Settings, stored)
	if masked["token"] != SecretPlaceholder || masked["greeting"] != "hi" || stored["token"] != "s3cret" {
		t.Fatalf("mask: %+v", masked)
	}
	// placeholder keeps the stored secret, a new value replaces it, omission keeps it
	merged := MergeSecrets(m.Settings, stored, map[string]any{"greeting": "yo", "token": SecretPlaceholder})
	if merged["token"] != "s3cret" || merged["greeting"] != "yo" {
		t.Fatalf("merge placeholder: %+v", merged)
	}
	merged = MergeSecrets(m.Settings, stored, map[string]any{"token": "new"})
	if merged["token"] != "new" {
		t.Fatalf("merge new: %+v", merged)
	}
	merged = MergeSecrets(m.Settings, stored, map[string]any{"greeting": "x"})
	if merged["token"] != "s3cret" {
		t.Fatalf("merge omitted: %+v", merged)
	}
	empty := MaskSecrets(m.Settings, map[string]any{"token": ""})
	if empty["token"] != "" {
		t.Error("empty secret must not be masked")
	}
}

func TestTextGet(t *testing.T) {
	var nilText Text
	if nilText.Get("de") != "" {
		t.Error("nil text")
	}
	tx := Text{"de": "Hallo"}
	if tx.Get("en") != "Hallo" {
		t.Error("fallback to any language")
	}
}
