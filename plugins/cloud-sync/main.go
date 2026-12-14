// Command simplenas-plugin-cloud-sync synchronises shares and folders of
// the NAS with cloud storage through rclone. It manages rclone remotes in
// its own rclone.conf (secrets directory), keeps a list of sync tasks
// (push, pull or two-way), runs them on demand or through core schedules
// and keeps a bounded run history per task. Build and package it with
// `make plugin-cloud-sync`.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// Version is injected at build time.
var Version = "0.1.1"

// pluginID is the manifest id; it determines all paths.
const pluginID = "cloud-sync"

// jobKindTask is the plugin-local job kind the core registers as
// plugin.cloud-sync.task.
const jobKindTask = "task"

// defaultTimeoutMinutes bounds a scheduled run when the task sets none.
const defaultTimeoutMinutes = 720

func intp(i int) *int { return &i }

func manifest() pluginapi.Manifest {
	return pluginapi.Manifest{
		ID:       pluginID,
		Name:     "Cloud-Sync",
		Version:  Version,
		Protocol: pluginapi.Protocol,
		Exec:     "bin/simplenas-plugin-cloud-sync",
		Description: pluginapi.Text{
			"de": "Synchronisiert Freigaben und Ordner mit Cloud-Speichern über rclone (S3, WebDAV/Nextcloud, Google Drive, OneDrive, Dropbox, SFTP, verschlüsselte Remotes und mehr).",
			"en": "Synchronises shares and folders with cloud storage through rclone (S3, WebDAV/Nextcloud, Google Drive, OneDrive, Dropbox, SFTP, encrypted remotes and more).",
		},
		Homepage: "https://github.com/sandschm/SimpleNAS/tree/main/plugins/cloud-sync",
		Requires: pluginapi.Requirements{Core: ">=0.3.0", Arch: []string{"arm64", "amd64"}},
		Nav:      &pluginapi.Nav{Label: pluginapi.Text{"de": "Cloud-Sync", "en": "Cloud sync"}, Icon: "folder-sync"},
		UI:       pluginapi.UI{Mode: "iframe", Entry: "ui/index.html"},
		Settings: []pluginapi.Field{
			{Key: "transfers", Type: pluginapi.FieldInt, Label: pluginapi.Text{"de": "Parallele Übertragungen", "en": "Parallel transfers"}, Default: 4, Min: intp(1), Max: intp(32),
				Help: pluginapi.Text{"de": "rclone --transfers: Dateien, die gleichzeitig übertragen werden.", "en": "rclone --transfers: files transferred at the same time."}},
			{Key: "checkers", Type: pluginapi.FieldInt, Label: pluginapi.Text{"de": "Parallele Prüfungen", "en": "Parallel checkers"}, Default: 8, Min: intp(1), Max: intp(64),
				Help: pluginapi.Text{"de": "rclone --checkers: Dateien, die gleichzeitig verglichen werden.", "en": "rclone --checkers: files compared at the same time."}},
			{Key: "bwlimit", Type: pluginapi.FieldString, Label: pluginapi.Text{"de": "Bandbreitenlimit", "en": "Bandwidth limit"}, Default: "",
				Help: pluginapi.Text{"de": "rclone --bwlimit für alle Aufträge, z. B. 10M oder ein Zeitplan wie 08:00,512k 19:00,10M 23:00,off. Leer = unbegrenzt.", "en": "rclone --bwlimit for all tasks, e.g. 10M or a timetable like 08:00,512k 19:00,10M 23:00,off. Empty = unlimited."}},
			{Key: "log_level", Type: pluginapi.FieldSelect, Label: pluginapi.Text{"de": "Protokollstufe", "en": "Log level"}, Default: "info",
				Options: []pluginapi.Option{
					{Value: "notice", Label: pluginapi.Text{"de": "Knapp (nur Zusammenfassung und Fehler)", "en": "Terse (summary and errors only)"}},
					{Value: "info", Label: pluginapi.Text{"de": "Normal (jede übertragene Datei)", "en": "Normal (every transferred file)"}},
					{Value: "debug", Label: pluginapi.Text{"de": "Debug", "en": "Debug"}},
				}},
			{Key: "keep_runs", Type: pluginapi.FieldInt, Label: pluginapi.Text{"de": "Aufbewahrte Läufe je Auftrag", "en": "Runs kept per task"}, Default: 20, Min: intp(5), Max: intp(200)},
		},
		Jobs: []pluginapi.Job{
			{Kind: jobKindTask, Label: pluginapi.Text{"de": "Sync-Auftrag ausführen", "en": "Run sync task"},
				Description: pluginapi.Text{"de": "Führt einen auf der Cloud-Sync-Seite angelegten Auftrag aus. Aufträge mit Zeitplan legen diesen Zeitplan selbst an.", "en": "Runs a task created on the cloud sync page. Tasks with a schedule create this schedule themselves."},
				Params: []pluginapi.Field{{Key: "task", Type: pluginapi.FieldString, Required: true, Label: pluginapi.Text{"de": "Auftrag", "en": "Task"},
					Help: pluginapi.Text{"de": "Name des Auftrags, wie auf der Cloud-Sync-Seite angelegt.", "en": "Name of the task as created on the cloud sync page."}}}},
		},
	}
}

// hostAPI is the part of the core API the plugin uses (pluginsdk.Host
// satisfies it; tests use a fake).
type hostAPI interface {
	Info(ctx context.Context) (*pluginapi.Info, error)
	Shares(ctx context.Context) ([]pluginapi.ShareInfo, error)
	Mounts(ctx context.Context) ([]pluginapi.MountInfo, error)
	InstallPackages(ctx context.Context, pkgs ...string) (*pluginapi.PackagesResponse, error)
	Schedules(ctx context.Context) ([]pluginapi.ScheduleInfo, error)
	CreateSchedule(ctx context.Context, req pluginapi.ScheduleRequest) (*pluginapi.ScheduleInfo, error)
	DeleteSchedule(ctx context.Context, id string) error
}

// settings are the manifest settings in Go form.
type settings struct {
	Transfers int
	Checkers  int
	BWLimit   string
	LogLevel  string
	KeepRuns  int
}

func defaultSettings() settings {
	return settings{Transfers: 4, Checkers: 8, LogLevel: "info", KeepRuns: 20}
}

// settingsFrom converts the validated settings map the core pushes
// (numbers arrive as float64) into settings; missing keys keep defaults.
func settingsFrom(m map[string]any) settings {
	s := defaultSettings()
	if v, ok := asInt(m["transfers"]); ok && v > 0 {
		s.Transfers = v
	}
	if v, ok := asInt(m["checkers"]); ok && v > 0 {
		s.Checkers = v
	}
	if v, ok := m["bwlimit"].(string); ok {
		s.BWLimit = strings.TrimSpace(v)
	}
	if v, ok := m["log_level"].(string); ok && v != "" {
		s.LogLevel = v
	}
	if v, ok := asInt(m["keep_runs"]); ok && v > 0 {
		s.KeepRuns = v
	}
	return s
}

func asInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	case json.Number:
		i, err := x.Int64()
		return int(i), err == nil
	}
	return 0, false
}

type plugin struct {
	env     pluginsdk.Env
	host    hostAPI
	conf    *confStore
	tasks   *taskStore
	runner  *runner
	locale  string
	started time.Time

	mu       sync.Mutex
	settings settings
	rclone   string // path of the rclone binary, "" when missing

	reconcileOnce sync.Once
}

func newPlugin(env pluginsdk.Env, host hostAPI) *plugin {
	p := &plugin{env: env, host: host, locale: env.Locale, started: time.Now(), settings: defaultSettings()}
	if p.locale != "de" {
		p.locale = "en"
	}
	p.conf = newConfStore(filepath.Join(env.SecretsDir, "rclone.conf"))
	p.tasks = newTaskStore(filepath.Join(env.DataDir, "tasks.json"))
	p.runner = newRunner(p)
	p.rclone = findRclone()
	return p
}

// findRclone locates the rclone binary.
func findRclone() string {
	if path, err := exec.LookPath("rclone"); err == nil {
		return path
	}
	for _, c := range []string{"/usr/bin/rclone", "/usr/local/bin/rclone"} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func (p *plugin) rclonePath() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rclone == "" {
		p.rclone = findRclone()
	}
	return p.rclone
}

func (p *plugin) currentSettings() settings {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.settings
}

// tr returns the host-locale text of a de/en pair (messages the core shows
// in run histories and health).
func (p *plugin) tr(de, en string) string {
	if p.locale == "de" {
		return de
	}
	return en
}

func (p *plugin) Manifest() pluginapi.Manifest { return manifest() }

func (p *plugin) Health(ctx context.Context) pluginapi.Health {
	details := map[string]any{"uptime_seconds": int(time.Since(p.started).Seconds()), "version": Version}
	remotes, _ := p.conf.List()
	details["remotes"] = len(remotes)
	tasks := p.tasks.List()
	details["tasks"] = len(tasks)
	details["running"] = p.runner.RunningNames()
	rc := p.rclonePath()
	if rc == "" {
		return pluginapi.Health{Status: pluginapi.HealthDegraded, Details: details,
			Message: p.tr("rclone ist nicht installiert – Plugin deaktivieren und erneut aktivieren, damit der Install-Hook es nachinstalliert.", "rclone is not installed – disable and re-enable the plugin so the install hook installs it.")}
	}
	details["rclone"] = p.rcloneVersion(ctx)
	failed := 0
	for _, t := range tasks {
		if last := p.runner.LastRun(t.ID); last != nil && last.OK != nil && !*last.OK {
			failed++
		}
	}
	if failed > 0 {
		return pluginapi.Health{Status: pluginapi.HealthDegraded, Details: details,
			Message: fmt.Sprintf(p.tr("%d Auftrag/Aufträge mit fehlgeschlagenem letzten Lauf", "%d task(s) whose last run failed"), failed)}
	}
	return pluginapi.Health{Status: pluginapi.HealthOK, Details: details,
		Message: fmt.Sprintf(p.tr("%d Remotes, %d Aufträge", "%d remotes, %d tasks"), len(remotes), len(tasks))}
}

// rcloneVersion returns the first line of `rclone version` ("" on error).
func (p *plugin) rcloneVersion(ctx context.Context) string {
	rc := p.rclonePath()
	if rc == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, rc, "version").Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(line)
}

func (p *plugin) ApplySettings(ctx context.Context, s map[string]any) error {
	if bw, _ := s["bwlimit"].(string); strings.ContainsAny(bw, " \t") && !bwlimitTimetableOK(bw) {
		return &pluginapi.FieldError{Field: "bwlimit", Msg: p.tr("ungültiges Format (z. B. 10M oder 08:00,512k 19:00,10M 23:00,off)", "invalid format (e.g. 10M or 08:00,512k 19:00,10M 23:00,off)")}
	}
	p.mu.Lock()
	p.settings = settingsFrom(s)
	p.mu.Unlock()
	// The core pushes the settings right after every handshake: a good
	// moment to make sure the core schedules match the tasks. The job kinds
	// are registered after the install hook, so this waits a little and
	// retries (startupReconcile).
	p.reconcileOnce.Do(func() { go p.startupReconcile(context.Background()) })
	return nil
}

// bwlimitTimetableOK accepts rclone's "HH:MM,limit" / "Day-HH:MM,limit"
// timetable form loosely (rclone validates it for real on the next run).
func bwlimitTimetableOK(s string) bool {
	for _, part := range strings.Fields(s) {
		clock, limit, ok := strings.Cut(part, ",")
		if !ok || limit == "" {
			return false
		}
		if i := strings.IndexByte(clock, '-'); i >= 0 {
			clock = clock[i+1:]
		}
		if len(clock) != 5 || clock[2] != ':' {
			return false
		}
	}
	return true
}

func (p *plugin) Install(ctx context.Context, logf pluginsdk.Logf) error {
	for _, d := range []string{p.env.DataDir, filepath.Join(p.env.DataDir, "runs"), filepath.Join(p.env.DataDir, "bisync"), filepath.Join(p.env.DataDir, "tmp")} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(p.env.SecretsDir, 0o700); err != nil {
		return err
	}
	if err := p.conf.EnsureExists(); err != nil {
		return err
	}
	if p.rclonePath() == "" {
		logf("installing rclone through the core")
		res, err := p.host.InstallPackages(ctx, "rclone")
		if err != nil {
			return fmt.Errorf("install rclone: %w", err)
		}
		logf("packages installed: %v, already present: %v", res.Installed, res.Already)
		p.mu.Lock()
		p.rclone = ""
		p.mu.Unlock()
		if p.rclonePath() == "" {
			return fmt.Errorf("rclone is still not in PATH after installation")
		}
	}
	logf("%s at %s", p.rcloneVersion(ctx), p.rclonePath())
	n, err := p.reconcileAll(ctx)
	if err != nil {
		logf("warning: schedules not fully reconciled: %v", err)
	} else {
		logf("%d schedule(s) checked", n)
	}
	logf("cloud-sync %s installed: %d remote(s), %d task(s)", Version, len(p.remoteNames()), len(p.tasks.List()))
	return nil
}

func (p *plugin) remoteNames() []string {
	remotes, _ := p.conf.List()
	names := make([]string, 0, len(remotes))
	for _, r := range remotes {
		names = append(names, r.Name)
	}
	return names
}

func (p *plugin) Uninstall(ctx context.Context, purge bool, logf pluginsdk.Logf) error {
	p.runner.CancelAll()
	if purge {
		logf("purge: the core removes rclone.conf, task list, run history and the rclone package")
	} else {
		logf("rclone.conf and the task list stay in place (use --purge to remove them)")
	}
	return nil
}

// RunJob runs the task named in params (core schedules).
func (p *plugin) RunJob(ctx context.Context, kind string, params map[string]any, logf pluginsdk.Logf) (string, error) {
	if kind != jobKindTask {
		return "", fmt.Errorf("unknown job kind %q", kind)
	}
	name, _ := params["task"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("parameter task is required")
	}
	t := p.tasks.ByName(name)
	if t == nil {
		return "", fmt.Errorf(p.tr("Auftrag %q gibt es nicht", "task %q does not exist"), name)
	}
	run, err := p.runner.RunSync(ctx, t, runOptions{Trigger: "schedule"})
	if err != nil {
		return "", err
	}
	for _, l := range run.LogLines() {
		logf("%s", l)
	}
	if run.OK == nil || !*run.OK {
		return run.Message, fmt.Errorf("rclone failed")
	}
	return run.Message, nil
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(manifest())
		return
	}
	env, err := pluginsdk.EnvFromProcess()
	if err != nil {
		log.Fatal(err)
	}
	log.SetFlags(0)
	// Relative paths handed to rclone (a local-type remote without a leading
	// slash) must never land in the plugin's package directory.
	if env.DataDir != "" {
		_ = os.MkdirAll(env.DataDir, 0o750)
		_ = os.Chdir(env.DataDir)
	}
	p := newPlugin(env, pluginsdk.NewHost(env))
	if err := pluginsdk.Serve(context.Background(), p); err != nil {
		log.Fatal(err)
	}
}
