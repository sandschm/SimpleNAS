package docker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// composeRunner records docker invocations and answers by compose sub
// command ("config", "up", "down").
type composeRunner struct {
	calls   []string
	outputs map[string]string
	fail    string
	// onRun is called before a step answers, to look at the files on disk.
	onRun func(sub string, args []string)
}

func (f *composeRunner) run(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	sub := ""
	for _, a := range args {
		if a == "config" || a == "up" || a == "down" {
			sub = a
		}
	}
	if f.onRun != nil {
		f.onRun(sub, args)
	}
	if sub == f.fail {
		return f.outputs[sub], errors.New("exit status 1")
	}
	return f.outputs[sub], nil
}

// deployRig is a client with a fake engine, a fake compose and a compose
// directory in a temp dir.
func deployRig(t *testing.T) (*Client, *composeRunner, *fakeEngine, string) {
	t.Helper()
	e := &fakeEngine{}
	c := e.serve(t)
	dir := filepath.Join(t.TempDir(), "compose")
	c.SetComposeDir(dir + "/") // cleaned
	fr := &composeRunner{outputs: map[string]string{"up": " Container web-app-1 Started\n", "down": " Container web-app-1 Removed\n"}}
	c.run = fr.run
	return c, fr, e, dir
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

const testCompose = "services:\r\n  app:\r\n    image: nginx\r\n\r\n\r\n"

func TestValidProjectName(t *testing.T) {
	for _, ok := range []string{"web", "a", "0day", "my-stack_2", strings.Repeat("a", 63)} {
		if !ValidProjectName(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "Web", "-web", "_web", "we b", "web/x", "..", "web.yaml", "wéb", strings.Repeat("a", 64)} {
		if ValidProjectName(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestDeployProject(t *testing.T) {
	ctx := context.Background()
	c, fr, _, dir := deployRig(t)
	file, envFile := filepath.Join(dir, "web", ComposeFile), filepath.Join(dir, "web", EnvFile)
	// while compose checks the files nothing is in place yet
	fr.onRun = func(sub string, _ []string) {
		if sub == "config" && (exists(file) || !exists(filepath.Join(dir, "web", newComposeFile))) {
			t.Error("config must check the new file before it replaces anything")
		}
		if sub == "up" && (exists(filepath.Join(dir, "web", newComposeFile)) || exists(filepath.Join(dir, "web", newEnvFile))) {
			t.Error("temporary files must be gone before up")
		}
	}
	var streamed []string
	log, err := c.DeployProject(ctx, DeployInput{Name: "web", Compose: "\xef\xbb\xbf" + testCompose, Env: "TOKEN=secret", Create: true, Log: func(l string) { streamed = append(streamed, l) }})
	if err != nil {
		t.Fatal(err)
	}
	pd := filepath.Join(dir, "web")
	wantCalls := []string{
		"docker compose -p web -f " + filepath.Join(pd, newComposeFile) + " --project-directory " + pd + " --env-file " + filepath.Join(pd, newEnvFile) + " config --quiet",
		"docker compose -p web -f " + file + " --project-directory " + pd + " up -d --remove-orphans",
	}
	if !reflect.DeepEqual(fr.calls, wantCalls) {
		t.Fatalf("calls: %q", fr.calls)
	}
	if want := "$ " + wantCalls[0] + "\n$ " + wantCalls[1] + "\n Container web-app-1 Started\n"; log != want || strings.Join(streamed, "\n")+"\n" != want {
		t.Fatalf("log:\n%s", log)
	}
	if got := read(t, file); got != "services:\n  app:\n    image: nginx\n" {
		t.Fatalf("compose.yaml: %q", got)
	}
	if got := read(t, envFile); got != "TOKEN=secret\n" {
		t.Fatalf(".env: %q", got)
	}
	if fi, _ := os.Stat(envFile); fi.Mode().Perm() != 0o600 {
		t.Fatalf(".env must be private: %v", fi.Mode())
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o640 {
		t.Fatalf("compose.yaml mode: %v", fi.Mode())
	}
	// the arguments match what an update builds from the container labels
	p := Project{Name: "web", ConfigFiles: []string{file}, WorkingDir: pd}
	if got, want := strings.Join(composeArgs(p), " "), strings.Join(c.managedArgs("web", file), " "); got != want {
		t.Fatalf("composeArgs %q != managedArgs %q", got, want)
	}

	// the name is taken now
	if _, err := c.DeployProject(ctx, DeployInput{Name: "web", Compose: testCompose, Create: true}); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("want ErrProjectExists, got %v", err)
	}
	// replace: an empty .env removes the file
	fr.calls, fr.onRun = nil, nil
	if _, err := c.DeployProject(ctx, DeployInput{Name: "web", Compose: "services: {}\n", Env: " \n"}); err != nil {
		t.Fatal(err)
	}
	if read(t, file) != "services: {}\n" || exists(envFile) || len(fr.calls) != 2 {
		t.Fatalf("after replace: env exists=%v calls=%q", exists(envFile), fr.calls)
	}
	files, err := c.ReadProject("web")
	if err != nil || files.Compose != "services: {}\n" || files.Env != "" || files.File != file || files.Dir != pd || files.Name != "web" {
		t.Fatalf("ReadProject: %+v %v", files, err)
	}
}

func TestDeployProjectRejects(t *testing.T) {
	ctx := context.Background()
	c, fr, e, dir := deployRig(t)
	cases := []struct {
		in   DeployInput
		want error
	}{
		{DeployInput{Name: "Web", Compose: testCompose, Create: true}, ErrInvalidProjectName},
		{DeployInput{Name: "../x", Compose: testCompose, Create: true}, ErrInvalidProjectName},
		{DeployInput{Name: "", Compose: testCompose, Create: true}, ErrInvalidProjectName},
		{DeployInput{Name: "web", Compose: " \n\t", Create: true}, ErrInvalidCompose},
		{DeployInput{Name: "web", Compose: strings.Repeat("#", maxComposeBytes+1), Create: true}, ErrInvalidCompose},
		{DeployInput{Name: "web", Compose: testCompose, Env: strings.Repeat("A", maxEnvBytes+1), Create: true}, ErrInvalidCompose},
		{DeployInput{Name: "web", Compose: testCompose}, ErrNotManaged}, // replace needs a deployed project
	}
	for _, tc := range cases {
		if _, err := c.DeployProject(ctx, tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%q: want %v, got %v", tc.in.Name, tc.want, err)
		}
	}
	if len(fr.calls) != 0 || exists(dir) {
		t.Fatalf("nothing may run or be written: %q", fr.calls)
	}
	// a project of that name runs from another compose file: hands off
	e.containers = []map[string]any{{"Id": "abcdef123456", "Names": []string{"/web-app-1"}, "Image": "nginx", "State": "running",
		"Labels": map[string]string{labelProject: "web", labelConfigFiles: "/home/me/web/compose.yaml"}}}
	if _, err := c.DeployProject(ctx, DeployInput{Name: "web", Compose: testCompose, Create: true}); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("foreign project: want ErrProjectExists, got %v", err)
	}
	if len(fr.calls) != 0 || exists(dir) {
		t.Fatalf("nothing may run or be written: %q", fr.calls)
	}
	// without a compose directory deploying is off
	c.SetComposeDir("")
	if _, err := c.DeployProject(ctx, DeployInput{Name: "web", Compose: testCompose, Create: true}); !errors.Is(err, ErrNoComposeDir) {
		t.Fatalf("want ErrNoComposeDir, got %v", err)
	}
	if c.managed("web") || len(c.AnnotateProjects(nil)) != 0 {
		t.Fatal("no compose directory: nothing is managed")
	}
	// no containers at all: an empty list, not null in JSON
	for _, dir := range []string{"", dir} {
		c.SetComposeDir(dir)
		if b, _ := json.Marshal(c.AnnotateProjects(Projects(nil))); string(b) != "[]" {
			t.Fatalf("compose dir %q: %s", dir, b)
		}
	}
}

func TestDeployProjectInvalidFile(t *testing.T) {
	ctx := context.Background()
	c, fr, _, dir := deployRig(t)
	fr.fail = "config"
	fr.outputs["config"] = "validating compose.yaml: services.app Additional property imag is not allowed\n"
	log, err := c.DeployProject(ctx, DeployInput{Name: "web", Compose: "services:\n  app:\n    imag: nginx\n", Create: true})
	var ue *UpdateError
	if !errors.As(err, &ue) || ue.Step != "config" || !strings.Contains(log, "imag is not allowed") || ue.Output != log {
		t.Fatalf("want UpdateError config, got %v\n%s", err, log)
	}
	if len(fr.calls) != 1 || exists(filepath.Join(dir, "web")) {
		t.Fatalf("a rejected new project leaves nothing behind: %q", fr.calls)
	}
	// a rejected change keeps the deployed files
	fr.fail = ""
	if _, err := c.DeployProject(ctx, DeployInput{Name: "web", Compose: testCompose, Env: "A=1", Create: true}); err != nil {
		t.Fatal(err)
	}
	fr.fail, fr.calls = "config", nil
	if _, err := c.DeployProject(ctx, DeployInput{Name: "web", Compose: "broken", Env: "A=2"}); !errors.As(err, &ue) || ue.Step != "config" {
		t.Fatalf("want UpdateError config, got %v", err)
	}
	pd := filepath.Join(dir, "web")
	if read(t, filepath.Join(pd, ComposeFile)) != "services:\n  app:\n    image: nginx\n" || read(t, filepath.Join(pd, EnvFile)) != "A=1\n" ||
		exists(filepath.Join(pd, newComposeFile)) || exists(filepath.Join(pd, newEnvFile)) || len(fr.calls) != 1 {
		t.Fatalf("the deployed files must survive a rejected change: %q", fr.calls)
	}
	// compose's messages name the final file, not the temporary one
	fr.outputs["config"] = "validating " + filepath.Join(pd, newComposeFile) + ": services.app additional properties 'imag' not allowed\n"
	if log, _ := c.DeployProject(ctx, DeployInput{Name: "web", Compose: "broken"}); !strings.Contains(log, "validating "+filepath.Join(pd, ComposeFile)+": services.app") {
		t.Fatalf("log should name compose.yaml:\n%s", log)
	}
	// a failed start of a changed project keeps the new files so that they can be corrected
	fr.calls = nil
	fr.fail, fr.outputs["up"] = "up", "Error response from daemon: pull access denied for nginxx\n"
	log, err = c.DeployProject(ctx, DeployInput{Name: "web", Compose: "services:\n  app:\n    image: nginxx\n"})
	if !errors.As(err, &ue) || ue.Step != "up" || !strings.Contains(log, "pull access denied") {
		t.Fatalf("want UpdateError up, got %v", err)
	}
	if !strings.Contains(read(t, filepath.Join(pd, ComposeFile)), "nginxx") || exists(filepath.Join(pd, EnvFile)) || len(fr.calls) != 2 {
		t.Fatalf("after a failed start the new files are in place and nothing is taken down: %q", fr.calls)
	}
	// a failed start of a new project is taken back: down, files gone, name free
	fr.calls = nil
	nd := filepath.Join(dir, "fresh")
	log, err = c.DeployProject(ctx, DeployInput{Name: "fresh", Compose: testCompose, Env: "A=1", Create: true})
	wantDown := "docker compose -p fresh -f " + filepath.Join(nd, ComposeFile) + " --project-directory " + nd + " down --remove-orphans"
	if !errors.As(err, &ue) || ue.Step != "up" || len(fr.calls) != 3 || fr.calls[2] != wantDown || exists(nd) || !strings.Contains(ue.Output, "$ "+wantDown) || ue.Output != log {
		t.Fatalf("failed new project: %v %q\n%s", err, fr.calls, log)
	}
	if c.managed("fresh") {
		t.Fatal("the name must be free again")
	}
	// data compose created next to the file survives; the project is gone all the same
	fr.calls = nil
	fr.onRun = func(sub string, _ []string) {
		if sub == "up" {
			_ = os.MkdirAll(filepath.Join(nd, "www"), 0o755)
		}
	}
	if _, err := c.DeployProject(ctx, DeployInput{Name: "fresh", Compose: testCompose, Create: true}); !errors.As(err, &ue) || c.managed("fresh") || !exists(filepath.Join(nd, "www")) || exists(filepath.Join(nd, ComposeFile)) {
		t.Fatalf("failed new project with data: %v", err)
	}
	fr.onRun = nil
	// one deploy per project at a time
	if !c.lockUpdate("web") {
		t.Fatal("lock")
	}
	if _, err := c.DeployProject(ctx, DeployInput{Name: "web", Compose: testCompose}); !errors.Is(err, ErrUpdateRunning) {
		t.Fatalf("want ErrUpdateRunning, got %v", err)
	}
	if _, err := c.RemoveProject(ctx, "web", RemoveOptions{}); !errors.Is(err, ErrUpdateRunning) {
		t.Fatalf("want ErrUpdateRunning, got %v", err)
	}
}

func TestAnnotateProjects(t *testing.T) {
	ctx := context.Background()
	c, _, _, dir := deployRig(t)
	for _, name := range []string{"web", "idle", "clash"} {
		if _, err := c.DeployProject(ctx, DeployInput{Name: name, Compose: testCompose, Create: true}); err != nil {
			t.Fatal(err)
		}
	}
	// not projects: a file, a directory without compose.yaml, a bad name, a symlinked compose file
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "empty"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "Bad Name"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "Bad Name", ComposeFile), []byte("x"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "linked"), 0o755)
	_ = os.Symlink("/etc/passwd", filepath.Join(dir, "linked", ComposeFile))
	in := Projects([]Container{
		{Name: "web-app-1", Project: "web", State: "running", ConfigFiles: []string{filepath.Join(dir, "web", ComposeFile)}, WorkingDir: filepath.Join(dir, "web")},
		{Name: "clash-app-1", Project: "clash", State: "running", ConfigFiles: []string{"/home/me/clash/compose.yaml"}},
		{Name: "ext-app-1", Project: "ext", State: "exited", ConfigFiles: []string{"/opt/ext/docker-compose.yml"}},
		{Name: "solo", State: "running"},
	})
	out := c.AnnotateProjects(in)
	type row struct {
		name               string
		managed, updatable bool
		containers         int
	}
	var got []row
	for _, p := range out {
		if p.Containers == nil || p.ConfigFiles == nil {
			t.Errorf("%q: lists must not be nil (JSON null): %+v", p.Name, p)
		}
		got = append(got, row{p.Name, p.Managed, p.Updatable, len(p.Containers)})
	}
	want := []row{{"clash", false, true, 1}, {"ext", false, true, 1}, {"idle", true, false, 0}, {"web", true, true, 1}, {"", false, false, 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("projects:\n got %+v\nwant %+v", got, want)
	}
	if in[0].Managed || len(in) != 4 {
		t.Fatal("the input must not be changed")
	}
	if out[2].ConfigFiles[0] != filepath.Join(dir, "idle", ComposeFile) || out[2].WorkingDir != filepath.Join(dir, "idle") {
		t.Fatalf("idle project: %+v", out[2])
	}
	for _, name := range []string{"linked", "empty", "Bad Name", "nope"} {
		if _, err := c.ReadProject(name); !errors.Is(err, ErrNotManaged) && !errors.Is(err, ErrInvalidProjectName) {
			t.Errorf("ReadProject(%q): %v", name, err)
		}
	}
}

func TestRemoveProject(t *testing.T) {
	ctx := context.Background()
	c, fr, _, dir := deployRig(t)
	for _, name := range []string{"web", "data"} {
		if _, err := c.DeployProject(ctx, DeployInput{Name: name, Compose: testCompose, Env: "A=1", Create: true}); err != nil {
			t.Fatal(err)
		}
	}
	pd := filepath.Join(dir, "web")
	file := filepath.Join(pd, ComposeFile)
	// down only: the files stay and the project can be deployed again
	fr.calls = nil
	log, err := c.RemoveProject(ctx, "web", RemoveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := "docker compose -p web -f " + file + " --project-directory " + pd + " down --remove-orphans"
	if !reflect.DeepEqual(fr.calls, []string{want}) || log != "$ "+want+"\n Container web-app-1 Removed\n" || !exists(file) {
		t.Fatalf("down: %q\n%s", fr.calls, log)
	}
	// a failing down deletes nothing
	fr.fail = "down"
	var ue *UpdateError
	if _, err := c.RemoveProject(ctx, "web", RemoveOptions{Volumes: true, DeleteFiles: true}); !errors.As(err, &ue) || ue.Step != "down" || !exists(file) {
		t.Fatalf("want UpdateError down and the files kept, got %v", err)
	}
	// with volumes and files: an empty project directory goes too
	fr.fail, fr.calls = "", nil
	log, err = c.RemoveProject(ctx, "web", RemoveOptions{Volumes: true, DeleteFiles: true})
	if err != nil || !reflect.DeepEqual(fr.calls, []string{want + " --volumes"}) || exists(pd) || !strings.Contains(log, "removed "+file) {
		t.Fatalf("remove: %v %q\n%s", err, fr.calls, log)
	}
	// data next to the compose file is never deleted
	dd := filepath.Join(dir, "data")
	_ = os.MkdirAll(filepath.Join(dd, "config"), 0o755)
	_ = os.WriteFile(filepath.Join(dd, "config", "app.db"), []byte("precious"), 0o644)
	log, err = c.RemoveProject(ctx, "data", RemoveOptions{DeleteFiles: true})
	if err != nil || exists(filepath.Join(dd, ComposeFile)) || exists(filepath.Join(dd, EnvFile)) || read(t, filepath.Join(dd, "config", "app.db")) != "precious" || !strings.Contains(log, "kept "+dd) {
		t.Fatalf("remove with data: %v\n%s", err, log)
	}
	// gone or foreign projects are refused
	for name, wantErr := range map[string]error{"web": ErrNotManaged, "data": ErrNotManaged, "other": ErrNotManaged, "../web": ErrInvalidProjectName} {
		if _, err := c.RemoveProject(ctx, name, RemoveOptions{DeleteFiles: true}); !errors.Is(err, wantErr) {
			t.Errorf("%q: want %v, got %v", name, wantErr, err)
		}
	}
}
