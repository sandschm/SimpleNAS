package shares

import (
	"context"
	"errors"
	"testing"

	"simplenas/internal/config"
	"simplenas/internal/state"
	"simplenas/pkg/pluginapi"
)

type fakeHook struct {
	validateErr error
	seen        map[string]map[string]any
}

func (f *fakeHook) ValidateShareOptions(opts map[string]map[string]any) (map[string]map[string]any, error) {
	f.seen = opts
	if f.validateErr != nil {
		return nil, f.validateErr
	}
	out := map[string]map[string]any{}
	for id, v := range opts {
		c := map[string]any{}
		for k, x := range v {
			if x == "yes" {
				x = true
			}
			c[k] = x
		}
		out[id] = c
	}
	return out, nil
}

func (f *fakeHook) ShareFragments(_ context.Context, sh pluginapi.ShareInfo, opts map[string]map[string]any) []string {
	if opts["clamav"]["scan"] == true {
		return []string{"vfs objects = virusfilter", "virusfilter:name = " + sh.Name}
	}
	return nil
}

func newTestService(t *testing.T, hook PluginHook) *Service {
	cfg := config.Default()
	cfg.StateDir = t.TempDir()
	svc := New(cfg, state.New(cfg.StateDir), nil, nil, nil)
	svc.Plugins = hook
	return svc
}

func TestValidatePluginOptions(t *testing.T) {
	hook := &fakeHook{}
	svc := newTestService(t, hook)
	spec := &Spec{Name: "media", Path: "/srv/media", Plugins: map[string]map[string]any{"clamav": {"scan": "yes"}, "other": {}}}
	if err := svc.validate(spec, nil, ""); err != nil {
		t.Fatal(err)
	}
	if spec.Plugins["clamav"]["scan"] != true || hook.seen["clamav"]["scan"] != "yes" {
		t.Fatalf("coerced options: %v", spec.Plugins)
	}
	// bad plugin id
	spec = &Spec{Name: "media", Path: "/srv/media", Plugins: map[string]map[string]any{"Bad!": {}}}
	if err := svc.validate(spec, nil, ""); !errors.Is(err, ErrBadOption) {
		t.Fatalf("bad id: %v", err)
	}
	// hook rejects
	hook.validateErr = errors.New("scan must be a boolean")
	spec = &Spec{Name: "media", Path: "/srv/media", Plugins: map[string]map[string]any{"clamav": {"scan": 3}}}
	err := svc.validate(spec, nil, "")
	if !errors.Is(err, ErrBadOption) || err.Error() != "invalid plugin option: scan must be a boolean" {
		t.Fatalf("reject: %v", err)
	}
	// nil plugins and no hook are fine
	spec = &Spec{Name: "media", Path: "/srv/media"}
	if err := svc.validate(spec, nil, ""); err != nil || spec.Plugins != nil {
		t.Fatalf("nil: %v %v", err, spec.Plugins)
	}
	svc.Plugins = nil
	spec = &Spec{Name: "media", Path: "/srv/media", Plugins: map[string]map[string]any{"clamav": {"scan": true}}}
	if err := svc.validate(spec, nil, ""); err != nil || spec.Plugins["clamav"]["scan"] != true {
		t.Fatalf("no hook keeps options: %v %v", err, spec.Plugins)
	}
}

func TestFragmentsAndInfo(t *testing.T) {
	svc := newTestService(t, &fakeHook{})
	sh := &Share{ID: "s1", Name: "media", Path: "/srv/media", Enabled: true, SMB: true, Plugins: map[string]map[string]any{"clamav": {"scan": true}}}
	frag := svc.fragments(context.Background(), sh)
	if len(frag) != 2 || frag[1] != "virusfilter:name = media" {
		t.Fatalf("fragments: %v", frag)
	}
	sh.Plugins = nil
	if frag := svc.fragments(context.Background(), sh); frag != nil {
		t.Fatalf("no options: %v", frag)
	}
	svc.Plugins = nil
	if frag := svc.fragments(context.Background(), sh); frag != nil {
		t.Fatal("no hook")
	}
	info := Info(&Share{ID: "x", Name: "n", Path: "/p", SMB: true, NFS: true, MountID: "m", GuestOK: true})
	if info.ID != "x" || !info.SMB || !info.NFS || info.MountID != "m" || !info.GuestOK {
		t.Fatalf("info: %+v", info)
	}
	if out := compactOptions(map[string]map[string]any{"a": {}, "b": {"k": 1}}); len(out) != 1 || out["b"]["k"] != 1 {
		t.Fatalf("compact: %v", out)
	}
	if out := compactOptions(nil); out != nil {
		t.Fatal("compact nil")
	}
}
