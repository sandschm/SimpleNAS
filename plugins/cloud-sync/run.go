package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// runOptions control one execution of a task.
type runOptions struct {
	Trigger string `json:"trigger"` // manual | schedule
	DryRun  bool   `json:"dry_run"`
	Resync  bool   `json:"resync"` // bisync: force --resync
	Force   bool   `json:"force"`  // skip the empty-source safety check
}

// Stats is the summary rclone reports at the end (and every 30 s).
type Stats struct {
	Transfers int64   `json:"transfers"`
	Bytes     int64   `json:"bytes"`
	Checks    int64   `json:"checks"`
	Deletes   int64   `json:"deletes"`
	Errors    int64   `json:"errors"`
	Elapsed   float64 `json:"elapsed_seconds"`
	LastError string  `json:"last_error,omitempty"`
}

// Run is one execution of a task.
type Run struct {
	ID       string     `json:"id"`
	TaskID   string     `json:"task_id"`
	TaskName string     `json:"task_name"`
	Trigger  string     `json:"trigger"`
	DryRun   bool       `json:"dry_run,omitempty"`
	Resync   bool       `json:"resync,omitempty"`
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
	OK       *bool      `json:"ok"` // nil while running
	Message  string     `json:"message,omitempty"`
	Stats    *Stats     `json:"stats,omitempty"`
	ExitCode int        `json:"exit_code,omitempty"`
	Command  string     `json:"command,omitempty"`
	Log      []string   `json:"log,omitempty"`
	Omitted  int        `json:"omitted,omitempty"` // log lines dropped between head and tail
}

// LogLines returns the stored log with a marker where lines were dropped.
func (r *Run) LogLines() []string {
	if r.Omitted == 0 || len(r.Log) < logHead {
		return r.Log
	}
	out := make([]string, 0, len(r.Log)+1)
	out = append(out, r.Log[:logHead]...)
	out = append(out, fmt.Sprintf("… %d lines omitted …", r.Omitted))
	out = append(out, r.Log[logHead:]...)
	return out
}

// summary is a Run without its log.
func (r *Run) summary() Run {
	cp := *r
	cp.Log = nil
	cp.Omitted = 0
	cp.Command = ""
	return cp
}

const (
	logHead = 100 // first lines kept
	logTail = 400 // last lines kept
)

// logBuf keeps the first logHead and the last logTail lines.
type logBuf struct {
	mu      sync.Mutex
	head    []string
	tail    []string // ring
	next    int
	full    bool
	omitted int
}

func newLogBuf() *logBuf { return &logBuf{tail: make([]string, logTail)} }

func (b *logBuf) Add(line string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.head) < logHead {
		b.head = append(b.head, line)
		return
	}
	if b.full {
		b.omitted++
	}
	b.tail[b.next] = line
	b.next = (b.next + 1) % logTail
	if b.next == 0 {
		b.full = true
	}
}

// Lines returns head+tail and the number of dropped lines.
func (b *logBuf) Lines() ([]string, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := append([]string(nil), b.head...)
	if b.full {
		out = append(out, b.tail[b.next:]...)
		out = append(out, b.tail[:b.next]...)
	} else {
		out = append(out, b.tail[:b.next]...)
	}
	return out, b.omitted
}

type activeRun struct {
	mu     sync.Mutex // guards the fields of run while rclone works; the page reads snapshots
	run    *Run
	buf    *logBuf
	cancel context.CancelFunc
}

// set changes the run record under the lock.
func (a *activeRun) set(fn func(r *Run)) {
	a.mu.Lock()
	fn(a.run)
	a.mu.Unlock()
}

// runner executes tasks, one at a time per task, and keeps the history.
type runner struct {
	p      *plugin
	mu     sync.Mutex
	active map[string]*activeRun // by task id
}

func newRunner(p *plugin) *runner { return &runner{p: p, active: map[string]*activeRun{}} }

// errRunning is returned when the task already runs.
var errRunning = errors.New("task is running")

func (r *runner) begin(t *Task, opts runOptions) (*activeRun, context.Context, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, busy := r.active[t.ID]; busy {
		return nil, nil, errRunning
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &Run{ID: newID(), TaskID: t.ID, TaskName: t.Name, Trigger: opts.Trigger, DryRun: opts.DryRun, Started: time.Now()}
	ar := &activeRun{run: run, buf: newLogBuf(), cancel: cancel}
	r.active[t.ID] = ar
	return ar, ctx, nil
}

func (r *runner) end(t *Task, ar *activeRun) {
	now := time.Now()
	ar.set(func(run *Run) {
		run.Log, run.Omitted = ar.buf.Lines()
		run.Finished = &now
	})
	r.mu.Lock()
	delete(r.active, t.ID)
	r.mu.Unlock()
	ar.cancel()
	r.appendHistory(ar.run)
}

// Start runs t in the background (manual runs from the UI).
func (r *runner) Start(t *Task, opts runOptions) (*Run, error) {
	ar, ctx, err := r.begin(t, opts)
	if err != nil {
		return nil, err
	}
	go func() {
		defer r.end(t, ar)
		r.execute(ctx, t, opts, ar)
	}()
	return r.snapshot(ar), nil
}

// RunSync runs t and waits; ctx (the schedule timeout) cancels rclone.
func (r *runner) RunSync(ctx context.Context, t *Task, opts runOptions) (*Run, error) {
	ar, runCtx, err := r.begin(t, opts)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, ar.cancel)
	defer stop()
	r.execute(runCtx, t, opts, ar)
	r.end(t, ar)
	return ar.run, nil
}

func (r *runner) snapshot(ar *activeRun) *Run {
	ar.mu.Lock()
	cp := *ar.run
	ar.mu.Unlock()
	cp.Log, cp.Omitted = ar.buf.Lines()
	return &cp
}

// IsRunning reports whether the task runs right now.
func (r *runner) IsRunning(taskID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.active[taskID]
	return ok
}

// Running returns a snapshot of the active run or nil.
func (r *runner) Running(taskID string) *Run {
	r.mu.Lock()
	ar, ok := r.active[taskID]
	r.mu.Unlock()
	if !ok {
		return nil
	}
	return r.snapshot(ar)
}

// RunningNames lists the names of running tasks.
func (r *runner) RunningNames() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []string{}
	for _, ar := range r.active {
		out = append(out, ar.run.TaskName)
	}
	sort.Strings(out)
	return out
}

// Cancel stops the active run of a task.
func (r *runner) Cancel(taskID string) bool {
	r.mu.Lock()
	ar, ok := r.active[taskID]
	r.mu.Unlock()
	if ok {
		ar.cancel()
	}
	return ok
}

// CancelAll stops every active run (uninstall).
func (r *runner) CancelAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ar := range r.active {
		ar.cancel()
	}
}

// ----- history

func (r *runner) historyPath(taskID string) string {
	return filepath.Join(r.p.env.DataDir, "runs", taskID+".json")
}

func (r *runner) loadHistory(taskID string) []Run {
	data, err := os.ReadFile(r.historyPath(taskID))
	if err != nil {
		return nil
	}
	var runs []Run
	_ = json.Unmarshal(data, &runs)
	return runs
}

func (r *runner) appendHistory(run *Run) {
	r.mu.Lock()
	defer r.mu.Unlock()
	runs := append([]Run{*run}, r.loadHistory(run.TaskID)...)
	keep := r.p.currentSettings().KeepRuns
	if keep < 1 {
		keep = 20
	}
	if len(runs) > keep {
		runs = runs[:keep]
	}
	data, err := json.Marshal(runs)
	if err != nil {
		return
	}
	path := r.historyPath(run.TaskID)
	_ = os.MkdirAll(filepath.Dir(path), 0o750)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err == nil {
		_ = os.Rename(tmp, path)
	}
}

// History lists the runs of a task, newest first, the active one included
// (without logs).
func (r *runner) History(taskID string) []Run {
	var out []Run
	if a := r.Running(taskID); a != nil {
		out = append(out, a.summary())
	}
	for _, run := range r.loadHistory(taskID) {
		out = append(out, run.summary())
	}
	if out == nil {
		out = []Run{}
	}
	return out
}

// GetRun returns one run with its log, or nil.
func (r *runner) GetRun(taskID, runID string) *Run {
	if a := r.Running(taskID); a != nil && a.ID == runID {
		return a
	}
	for _, run := range r.loadHistory(taskID) {
		if run.ID == runID {
			cp := run
			return &cp
		}
	}
	return nil
}

// LastRun is the active or most recent run (without log), or nil.
func (r *runner) LastRun(taskID string) *Run {
	h := r.History(taskID)
	if len(h) == 0 {
		return nil
	}
	return &h[0]
}

// DeleteHistory removes the run file of a task.
func (r *runner) DeleteHistory(taskID string) { _ = os.Remove(r.historyPath(taskID)) }

// ----- execution

// rcLog is one --use-json-log line.
type rcLog struct {
	Level  string   `json:"level"`
	Msg    string   `json:"msg"`
	Object string   `json:"object"`
	Time   string   `json:"time"`
	Stats  *rcStats `json:"stats"`
}

type rcStats struct {
	Bytes       int64   `json:"bytes"`
	Checks      int64   `json:"checks"`
	Deletes     int64   `json:"deletes"`
	DeletedDirs int64   `json:"deletedDirs"`
	ElapsedTime float64 `json:"elapsedTime"`
	Errors      int64   `json:"errors"`
	LastError   string  `json:"lastError"`
	Transfers   int64   `json:"transfers"`
}

func (s *rcStats) toStats() *Stats {
	return &Stats{Transfers: s.Transfers, Bytes: s.Bytes, Checks: s.Checks, Deletes: s.Deletes + s.DeletedDirs, Errors: s.Errors, Elapsed: s.ElapsedTime, LastError: s.LastError}
}

// buildArgs assembles the rclone command line (without the binary).
func buildArgs(t *Task, opts runOptions, st settings, confPath, workDir, filterFile string, resync bool) []string {
	var args []string
	local, remote := t.LocalPath, t.RemoteSpec()
	switch t.Direction {
	case dirPush:
		args = append(args, t.Mode, local, remote)
	case dirPull:
		args = append(args, t.Mode, remote, local)
	case dirBisync:
		args = append(args, "bisync", local, remote, "--workdir", workDir, "--resilient", "--recover", "--max-lock", "2m")
		if resync {
			args = append(args, "--resync")
		}
	}
	level := strings.ToUpper(st.LogLevel)
	if level == "" {
		level = "INFO"
	}
	args = append(args, "--config", confPath, "--use-json-log", "--log-level", level, "--stats", "30s", "--stats-log-level", "NOTICE",
		"--transfers", strconv.Itoa(st.Transfers), "--checkers", strconv.Itoa(st.Checkers), "--create-empty-src-dirs")
	bw := t.BWLimit
	if bw == "" {
		bw = st.BWLimit
	}
	if bw != "" {
		args = append(args, "--bwlimit", bw)
	}
	if filterFile != "" {
		args = append(args, "--filter-from", filterFile)
	}
	if opts.DryRun {
		args = append(args, "--dry-run")
	}
	return args
}

// filterRules turns the exclude text into rclone filter rules: plain lines
// become "- pattern", lines that already start with + or - are kept.
func filterRules(exclude string) []string {
	var out []string
	for _, line := range strings.Split(exclude, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "+ ") || strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "! ") {
			out = append(out, line)
			continue
		}
		out = append(out, "- "+line)
	}
	return out
}

// localEmpty reports whether the directory has no entries.
func localEmpty(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	if err == io.EOF {
		return true, nil
	}
	return false, err
}

// remoteEmpty lists the remote path one level deep; a missing directory
// counts as empty.
func (r *runner) remoteEmpty(ctx context.Context, rclone string, t *Task) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, rclone, "lsjson", "--max-depth", "1", "--config", r.p.conf.Path(), t.RemoteSpec())
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 3 {
			return true, nil
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return false, errors.New(lastLine(msg))
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(out, &entries); err != nil {
		return false, fmt.Errorf("unexpected lsjson output")
	}
	return len(entries) == 0, nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

var resyncHintRe = regexp.MustCompile(`(?i)--resync|resync required|must run --resync`)

func (r *runner) execute(ctx context.Context, t *Task, opts runOptions, ar *activeRun) {
	p := r.p
	run := ar.run // only this goroutine writes it, through ar.set
	logf := func(format string, a ...any) {
		ar.buf.Add(time.Now().Format("15:04:05") + " " + fmt.Sprintf(format, a...))
	}
	fail := func(msg string) {
		ok := false
		ar.set(func(x *Run) { x.OK, x.Message = &ok, msg })
		logf("error: %s", msg)
	}
	st := p.currentSettings()
	rclone := p.rclonePath()
	if rclone == "" {
		fail(p.tr("rclone ist nicht installiert", "rclone is not installed"))
		return
	}
	if _, err := p.conf.Get(t.Remote); err != nil {
		fail(fmt.Sprintf(p.tr("Remote %q gibt es nicht mehr", "remote %q no longer exists"), t.Remote))
		return
	}
	if err := p.checkLocalPath(ctx, t.LocalPath); err != nil {
		fail(p.tr("Lokaler Ordner: ", "local folder: ") + err.Error())
		return
	}
	if mounts, err := p.host.Mounts(ctx); err == nil {
		for _, m := range mounts {
			if m.MountPoint != "" && (t.LocalPath == m.MountPoint || strings.HasPrefix(t.LocalPath, m.MountPoint+"/")) && !m.Mounted {
				fail(fmt.Sprintf(p.tr("Datenträger %s ist nicht eingehängt", "drive %s is not mounted"), m.MountPoint))
				return
			}
		}
	} else {
		logf("warning: mounts could not be checked: %v", err)
	}
	if t.Direction != dirBisync && t.Mode == modeSync && !opts.DryRun && !opts.Force {
		switch t.Direction {
		case dirPush:
			empty, err := localEmpty(t.LocalPath)
			if err != nil {
				fail(err.Error())
				return
			}
			if empty {
				fail(p.tr("Sicherheitsstopp: der lokale Ordner ist leer; eine Spiegelung würde alle Dateien im Remote löschen. Ordner prüfen, Modus „Kopieren“ wählen oder den Lauf erzwingen.",
					"Safety stop: the local folder is empty; mirroring would delete every file in the remote. Check the folder, choose “copy” mode or force the run."))
				return
			}
		case dirPull:
			logf("checking %s", t.RemoteSpec())
			rEmpty, err := r.remoteEmpty(ctx, rclone, t)
			if err != nil {
				fail(p.tr("Remote nicht erreichbar: ", "remote not reachable: ") + err.Error())
				return
			}
			lEmpty, _ := localEmpty(t.LocalPath)
			if rEmpty && !lEmpty {
				fail(p.tr("Sicherheitsstopp: der Remote-Pfad ist leer oder fehlt; eine Spiegelung würde alle lokalen Dateien löschen. Pfad prüfen, Modus „Kopieren“ wählen oder den Lauf erzwingen.",
					"Safety stop: the remote path is empty or missing; mirroring would delete every local file. Check the path, choose “copy” mode or force the run."))
				return
			}
		}
	}
	filterFile := ""
	if rules := filterRules(t.Exclude); len(rules) > 0 {
		tmpDir := filepath.Join(p.env.DataDir, "tmp")
		_ = os.MkdirAll(tmpDir, 0o750)
		filterFile = filepath.Join(tmpDir, run.ID+".filter")
		if err := os.WriteFile(filterFile, []byte(strings.Join(rules, "\n")+"\n"), 0o600); err != nil {
			fail(err.Error())
			return
		}
		defer os.Remove(filterFile)
	}
	resync := t.Direction == dirBisync && (opts.Resync || !t.BisyncReady)
	workDir := filepath.Join(p.env.DataDir, "bisync")
	_ = os.MkdirAll(workDir, 0o750)
	args := buildArgs(t, opts, st, p.conf.Path(), workDir, filterFile, resync)
	ar.set(func(x *Run) { x.Resync, x.Command = resync, "rclone "+strings.Join(args, " ") })
	logf("$ %s", run.Command)

	cmd := exec.CommandContext(ctx, rclone, args...)
	// own process group: a cancel reaches helper processes too, so the output
	// pipes close and the readers below finish
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	stderr, err := cmd.StderrPipe()
	if err != nil {
		fail(err.Error())
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fail(err.Error())
		return
	}
	if err := cmd.Start(); err != nil {
		fail(err.Error())
		return
	}
	var (
		wg        sync.WaitGroup
		statsMu   sync.Mutex
		lastStats *rcStats
		sawResync bool
	)
	consume := func(rd io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(rd)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			var l rcLog
			if json.Unmarshal([]byte(line), &l) != nil || l.Msg == "" && l.Stats == nil {
				if strings.TrimSpace(line) != "" {
					ar.buf.Add(line)
					if resyncHintRe.MatchString(line) {
						sawResync = true
					}
				}
				continue
			}
			if l.Stats != nil {
				statsMu.Lock()
				lastStats = l.Stats
				statsMu.Unlock()
				ar.buf.Add(formatStatsLine(l, p.locale))
				continue
			}
			if resyncHintRe.MatchString(l.Msg) {
				sawResync = true
			}
			ar.buf.Add(formatLogLine(l))
		}
	}
	wg.Add(2)
	go consume(stderr)
	go consume(stdout)
	// Read both pipes to the end before Wait: Wait closes them, and output
	// rclone printed just before exiting (the final statistics) would be lost.
	wg.Wait()
	waitErr := cmd.Wait()

	var stats *Stats
	statsMu.Lock()
	if lastStats != nil {
		stats = lastStats.toStats()
	}
	statsMu.Unlock()
	exit := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exit = ee.ExitCode()
		} else {
			exit = -1
		}
	}
	ok := waitErr == nil
	ar.set(func(x *Run) { x.Stats, x.ExitCode = stats, exit })
	var msg string
	switch {
	case ok:
		msg = successMessage(t, run, p.locale)
	case errors.Is(ctx.Err(), context.Canceled):
		msg = p.tr("abgebrochen", "cancelled")
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		msg = p.tr("Zeitlimit erreicht, rclone beendet", "time limit reached, rclone stopped")
	default:
		msg = failureMessage(exit, stats, waitErr, p.locale)
	}
	logf("%s", msg)
	if t.Direction == dirBisync {
		if ok {
			_ = p.tasks.Patch(t.ID, func(x *Task) { x.BisyncReady = true })
		} else if sawResync {
			_ = p.tasks.Patch(t.ID, func(x *Task) { x.BisyncReady = false })
			msg += p.tr(" – der nächste Lauf macht automatisch einen Resync", " – the next run resyncs automatically")
		}
	}
	ar.set(func(x *Run) { x.OK, x.Message = &ok, msg })
}

func formatLogLine(l rcLog) string {
	ts := ""
	if t, err := time.Parse(time.RFC3339Nano, l.Time); err == nil {
		ts = t.Local().Format("15:04:05") + " "
	}
	level := strings.ToUpper(l.Level)
	if level == "" {
		level = "INFO"
	}
	msg := strings.TrimSpace(strings.ReplaceAll(l.Msg, "\n", " "))
	if l.Object != "" {
		return fmt.Sprintf("%s%-6s %s: %s", ts, level, l.Object, msg)
	}
	return fmt.Sprintf("%s%-6s %s", ts, level, msg)
}

func formatStatsLine(l rcLog, locale string) string {
	ts := ""
	if t, err := time.Parse(time.RFC3339Nano, l.Time); err == nil {
		ts = t.Local().Format("15:04:05") + " "
	}
	s := l.Stats
	if locale == "de" {
		return fmt.Sprintf("%sSTATS  %d Dateien, %s, %d geprüft, %d gelöscht, %d Fehler, %s", ts, s.Transfers, fmtBytes(s.Bytes, locale), s.Checks, s.Deletes+s.DeletedDirs, s.Errors, fmtElapsed(s.ElapsedTime))
	}
	return fmt.Sprintf("%sSTATS  %d files, %s, %d checked, %d deleted, %d errors, %s", ts, s.Transfers, fmtBytes(s.Bytes, locale), s.Checks, s.Deletes+s.DeletedDirs, s.Errors, fmtElapsed(s.ElapsedTime))
}

func successMessage(t *Task, run *Run, locale string) string {
	st := run.Stats
	if st == nil {
		st = &Stats{}
	}
	var msg string
	if locale == "de" {
		msg = fmt.Sprintf("%d Dateien übertragen (%s), %d gelöscht, %d geprüft", st.Transfers, fmtBytes(st.Bytes, locale), st.Deletes, st.Checks)
	} else {
		msg = fmt.Sprintf("%d files transferred (%s), %d deleted, %d checked", st.Transfers, fmtBytes(st.Bytes, locale), st.Deletes, st.Checks)
	}
	if t.Direction == dirBisync {
		if locale == "de" {
			msg = "Bisync: " + msg
		} else {
			msg = "Bisync: " + msg
		}
		if run.Resync {
			msg += " (Resync)"
		}
	}
	if run.DryRun {
		if locale == "de" {
			msg = "Probelauf: " + msg
		} else {
			msg = "Dry run: " + msg
		}
	}
	return msg
}

var exitTexts = map[int][2]string{
	1:  {"Syntax- oder Verwendungsfehler", "syntax or usage error"},
	2:  {"nicht näher eingeordneter Fehler", "uncategorised error"},
	3:  {"Verzeichnis nicht gefunden", "directory not found"},
	4:  {"Datei nicht gefunden", "file not found"},
	5:  {"vorübergehender Fehler, Wiederholungen ausgeschöpft", "temporary error, retries exhausted"},
	6:  {"einige Dateien konnten nicht übertragen werden", "some files could not be transferred"},
	7:  {"schwerer Fehler", "fatal error"},
	8:  {"Übertragungslimit überschritten", "transfer limit exceeded"},
	9:  {"keine Dateien übertragen", "no files transferred"},
	10: {"Zeitlimit überschritten", "duration limit exceeded"},
}

func failureMessage(exit int, st *Stats, err error, locale string) string {
	var msg string
	if txt, ok := exitTexts[exit]; ok {
		if locale == "de" {
			msg = fmt.Sprintf("rclone: %s (Code %d)", txt[0], exit)
		} else {
			msg = fmt.Sprintf("rclone: %s (exit code %d)", txt[1], exit)
		}
	} else if exit > 0 {
		msg = fmt.Sprintf("rclone: exit code %d", exit)
	} else if err != nil {
		msg = "rclone: " + err.Error()
	} else {
		msg = "rclone failed"
	}
	if st != nil {
		if st.Errors > 0 {
			if locale == "de" {
				msg += fmt.Sprintf(", %d Fehler", st.Errors)
			} else {
				msg += fmt.Sprintf(", %d errors", st.Errors)
			}
		}
		if st.LastError != "" {
			msg += ": " + strings.TrimSpace(st.LastError)
		}
	}
	return msg
}

// fmtBytes formats a byte count (1024-based) in the host locale.
func fmtBytes(n int64, locale string) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	var s string
	if i == 0 {
		s = strconv.FormatInt(n, 10)
	} else {
		s = strconv.FormatFloat(f, 'f', 1, 64)
		if locale == "de" {
			s = strings.Replace(s, ".", ",", 1)
		}
	}
	return s + " " + units[i]
}

func fmtElapsed(sec float64) string {
	d := time.Duration(sec * float64(time.Second)).Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}
