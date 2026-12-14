package docker

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestSplitPaths(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"  ", nil},
		{"/srv/compose/test/compose.yaml", []string{"/srv/compose/test/compose.yaml"}},
		{"/a/compose.yaml,/a/compose.override.yaml", []string{"/a/compose.yaml", "/a/compose.override.yaml"}},
		{" /a/x.yml , , /a/y.yml,/a/x.yml ", []string{"/a/x.yml", "/a/y.yml"}},
	}
	for _, c := range cases {
		if got := splitPaths(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitPaths(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestProjectsComposeMetadata(t *testing.T) {
	cs := []Container{
		{Name: "test-web-1", Project: "test", State: "running"}, // older container without labels
		{Name: "test-db-1", Project: "test", State: "running", ConfigFiles: []string{"/srv/compose/test/compose.yaml"}, WorkingDir: "/srv/compose/test", EnvFiles: []string{"/srv/compose/test/prod.env"}},
		{Name: "plain", State: "running", ConfigFiles: []string{"/x/compose.yaml"}}, // standalone: labels ignored
		{Name: "legacy-1", Project: "legacy", State: "exited"},
	}
	ps := Projects(cs)
	if len(ps) != 3 {
		t.Fatalf("want 3 projects, got %+v", ps)
	}
	byName := map[string]Project{}
	for _, p := range ps {
		byName[p.Name] = p
	}
	test := byName["test"]
	if !test.Updatable || test.WorkingDir != "/srv/compose/test" || !reflect.DeepEqual(test.ConfigFiles, []string{"/srv/compose/test/compose.yaml"}) || !reflect.DeepEqual(test.EnvFiles, []string{"/srv/compose/test/prod.env"}) {
		t.Errorf("test project: %+v", test)
	}
	if legacy := byName["legacy"]; legacy.Updatable || len(legacy.ConfigFiles) != 0 || legacy.ConfigFiles == nil {
		t.Errorf("legacy project must not be updatable and must serialize config_files as []: %+v", legacy)
	}
	if standalone := byName[""]; standalone.Updatable || len(standalone.ConfigFiles) != 0 {
		t.Errorf("standalone group must not be updatable: %+v", standalone)
	}
}

func TestComposeArgs(t *testing.T) {
	cases := []struct {
		name string
		p    Project
		want []string
	}{
		{
			"single file", Project{Name: "test", ConfigFiles: []string{"/srv/compose/test/compose.yaml"}, WorkingDir: "/srv/compose/test"},
			[]string{"compose", "-p", "test", "-f", "/srv/compose/test/compose.yaml", "--project-directory", "/srv/compose/test"},
		},
		{
			"two files, env file", Project{Name: "stack", ConfigFiles: []string{"/a/compose.yaml", "/a/compose.prod.yaml"}, WorkingDir: "/a", EnvFiles: []string{"/a/prod.env"}},
			[]string{"compose", "-p", "stack", "-f", "/a/compose.yaml", "-f", "/a/compose.prod.yaml", "--project-directory", "/a", "--env-file", "/a/prod.env"},
		},
		{
			"no working dir", Project{Name: "x", ConfigFiles: []string{"/b/docker-compose.yml"}},
			[]string{"compose", "-p", "x", "-f", "/b/docker-compose.yml"},
		},
	}
	for _, c := range cases {
		if got := composeArgs(c.p); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestUpdateSteps(t *testing.T) {
	p := Project{Name: "test", ConfigFiles: []string{"/c/compose.yaml"}, WorkingDir: "/c"}
	base := "compose -p test -f /c/compose.yaml --project-directory /c "
	cases := []struct {
		prune bool
		want  []string
	}{
		{false, []string{base + "pull --ignore-buildable", base + "up -d --remove-orphans"}},
		{true, []string{base + "pull --ignore-buildable", base + "up -d --remove-orphans", "image prune -f"}},
	}
	for _, c := range cases {
		var got []string
		for _, st := range updateSteps(p, c.prune) {
			got = append(got, strings.Join(st.Args, " "))
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("prune=%v: got %q, want %q", c.prune, got, c.want)
		}
	}
	// the steps must not share backing arrays with each other
	steps := updateSteps(p, false)
	steps[0].Args[len(steps[0].Args)-1] = "CHANGED"
	if strings.Contains(strings.Join(steps[1].Args, " "), "CHANGED") {
		t.Error("steps share a backing array")
	}
}

func TestFindProject(t *testing.T) {
	ps := Projects([]Container{
		{Name: "a", Project: "ok", ConfigFiles: []string{"/x/compose.yaml"}, WorkingDir: "/x"},
		{Name: "b", Project: "legacy"},
		{Name: "c"},
	})
	if p, err := findProject(ps, " ok "); err != nil || p.Name != "ok" {
		t.Errorf("ok: %v %+v", err, p)
	}
	if _, err := findProject(ps, "legacy"); !errors.Is(err, ErrNotUpdatable) {
		t.Errorf("legacy: %v", err)
	}
	if _, err := findProject(ps, "missing"); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("missing: %v", err)
	}
	if _, err := findProject(ps, ""); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("empty name must not match the standalone group: %v", err)
	}
}

func TestOutputLines(t *testing.T) {
	got := outputLines(" nginx Pulling \r nginx Pulled\r\n\n Container test-web-1 Recreated\n")
	want := []string{" nginx Pulling", " nginx Pulled", " Container test-web-1 Recreated"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	if outputLines("") != nil {
		t.Error("empty output must give no lines")
	}
}

func TestUpdateSummary(t *testing.T) {
	cases := []struct{ log, want string }{
		{"", "test: up to date"},
		{" nginx Pulled\n Container test-web-1 Running\n", "test: up to date"},
		{" Container test-web-1 Recreated\n Container test-db-1 Created\n Container test-web-1 Started\n", "test: 2 container(s) recreated"},
	}
	for _, c := range cases {
		if got := updateSummary("test", c.log); got != c.want {
			t.Errorf("%q: got %q, want %q", c.log, got, c.want)
		}
	}
}

// fakeRunner records every invocation and answers from a script.
type fakeRunner struct {
	calls   []string
	outputs map[string]string // keyed by the step's sub command ("pull", "up", "image")
	fail    string            // sub command that fails
}

func (f *fakeRunner) run(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	sub := args[0]
	if sub == "compose" {
		for i, a := range args {
			if a == "pull" || a == "up" {
				sub = a
				break
			}
			_ = i
		}
	}
	out := f.outputs[sub]
	if sub == f.fail {
		return out, errors.New("exit status 1")
	}
	return out, nil
}

func TestRunUpdate(t *testing.T) {
	p := Project{Name: "test", ConfigFiles: []string{"/c/compose.yaml"}, WorkingDir: "/c", Updatable: true}
	fr := &fakeRunner{outputs: map[string]string{"pull": " nginx Pulled\n", "up": " Container test-web-1 Recreated\n Container test-web-1 Started\n", "image": "Total reclaimed space: 0B\n"}}
	var logged []string
	log, err := runUpdate(context.Background(), fr.run, p, UpdateOptions{Prune: true, Log: func(l string) { logged = append(logged, l) }})
	if err != nil {
		t.Fatal(err)
	}
	wantCalls := []string{
		"docker compose -p test -f /c/compose.yaml --project-directory /c pull --ignore-buildable",
		"docker compose -p test -f /c/compose.yaml --project-directory /c up -d --remove-orphans",
		"docker image prune -f",
	}
	if !reflect.DeepEqual(fr.calls, wantCalls) {
		t.Errorf("calls: %q", fr.calls)
	}
	wantLog := "$ " + wantCalls[0] + "\n nginx Pulled\n$ " + wantCalls[1] + "\n Container test-web-1 Recreated\n Container test-web-1 Started\n$ " + wantCalls[2] + "\nTotal reclaimed space: 0B\n"
	if log != wantLog {
		t.Errorf("log:\n%s", log)
	}
	if strings.Join(logged, "\n")+"\n" != wantLog {
		t.Errorf("streamed log differs:\n%s", strings.Join(logged, "\n"))
	}
	if got := updateSummary(p.Name, log); got != "test: 1 container(s) recreated" {
		t.Errorf("summary %q", got)
	}
}

func TestRunUpdateFailureStopsEarly(t *testing.T) {
	p := Project{Name: "test", ConfigFiles: []string{"/c/compose.yaml"}, WorkingDir: "/c", Updatable: true}
	fr := &fakeRunner{outputs: map[string]string{"pull": "Error response from daemon: manifest unknown\n"}, fail: "pull"}
	log, err := runUpdate(context.Background(), fr.run, p, UpdateOptions{Prune: true})
	var ue *UpdateError
	if !errors.As(err, &ue) || ue.Step != "pull" {
		t.Fatalf("want UpdateError for pull, got %v", err)
	}
	if len(fr.calls) != 1 {
		t.Errorf("up must not run after a failed pull: %q", fr.calls)
	}
	if !strings.Contains(log, "manifest unknown") || !strings.Contains(log, "error: exit status 1") || ue.Output != log {
		t.Errorf("log:\n%s", log)
	}
}

func TestUpdateProjectLock(t *testing.T) {
	c := &Client{}
	if !c.lockUpdate("a") {
		t.Fatal("first lock must succeed")
	}
	if c.lockUpdate("a") {
		t.Fatal("second lock must fail")
	}
	if !c.lockUpdate("b") {
		t.Fatal("other project must be independent")
	}
	c.unlockUpdate("a")
	if !c.lockUpdate("a") {
		t.Fatal("lock must be free after unlock")
	}
}
