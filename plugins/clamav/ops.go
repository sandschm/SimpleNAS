package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"simplenas/pkg/pluginapi"
)

// Operation kinds.
const (
	opScan   = "scan"
	opUpdate = "update"
)

// scanRequest names what a scan covers; both empty means all shares.
type scanRequest struct {
	ShareID string `json:"share_id"`
	Path    string `json:"path"`
}

// runRec is one scan or signature update.
type runRec struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	Trigger     string     `json:"trigger"` // manual | schedule
	Target      string     `json:"target,omitempty"`
	Started     time.Time  `json:"started"`
	Finished    *time.Time `json:"finished,omitempty"`
	OK          *bool      `json:"ok"` // nil while running
	Message     string     `json:"message,omitempty"`
	Infected    int        `json:"infected"`
	Quarantined int        `json:"quarantined"`
	Errors      int        `json:"errors"`
	Log         []string   `json:"log,omitempty"`
	Omitted     int        `json:"omitted,omitempty"`
}

const (
	logHead     = 100 // first lines kept
	logTailSize = 400 // last lines kept
)

// LogLines returns the stored log with a marker where lines were dropped.
func (r *runRec) LogLines() []string {
	if r.Omitted == 0 || len(r.Log) < logHead {
		return r.Log
	}
	out := make([]string, 0, len(r.Log)+1)
	out = append(out, r.Log[:logHead]...)
	out = append(out, fmt.Sprintf("… %d lines omitted …", r.Omitted))
	out = append(out, r.Log[logHead:]...)
	return out
}

func (r *runRec) summary() runRec {
	cp := *r
	cp.Log, cp.Omitted = nil, 0
	return cp
}

// logBuf keeps the first logHead and the last logTail lines.
type logBuf struct {
	mu      sync.Mutex
	head    []string
	tail    []string
	next    int
	full    bool
	omitted int
}

func newLogBuf() *logBuf { return &logBuf{tail: make([]string, logTailSize)} }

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
	b.next = (b.next + 1) % logTailSize
	if b.next == 0 {
		b.full = true
	}
}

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

type activeOp struct {
	mu     sync.Mutex // guards the fields of run while the operation works on it
	run    *runRec
	buf    *logBuf
	cancel context.CancelFunc
	roots  []string // directories a scan is working on
}

// set changes the run record; the status page reads it concurrently.
func (a *activeOp) set(fn func(r *runRec)) {
	a.mu.Lock()
	fn(a.run)
	a.mu.Unlock()
}

// finish records the outcome.
func (a *activeOp) finish(ok bool, msg string) {
	a.set(func(r *runRec) { r.OK, r.Message = &ok, msg })
}

func (a *activeOp) logf(format string, args ...any) {
	a.buf.Add(time.Now().Format("15:04:05") + " " + fmt.Sprintf(format, args...))
}

// ops runs scans and signature updates, one of each kind at a time, and
// keeps a bounded history.
type ops struct {
	p      *plugin
	mu     sync.Mutex
	active map[string]*activeOp
}

func newOps(p *plugin) *ops { return &ops{p: p, active: map[string]*activeOp{}} }

// errBusy is returned when an operation of the same kind is running.
var errBusy = errors.New("already running")

func (o *ops) begin(kind, trigger string) (*activeOp, context.Context, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, busy := o.active[kind]; busy {
		return nil, nil, errBusy
	}
	ctx, cancel := context.WithCancel(context.Background())
	ar := &activeOp{run: &runRec{ID: newID(), Kind: kind, Trigger: trigger, Started: time.Now()}, buf: newLogBuf(), cancel: cancel}
	o.active[kind] = ar
	return ar, ctx, nil
}

func (o *ops) end(ar *activeOp) {
	now := time.Now()
	ar.set(func(r *runRec) {
		r.Log, r.Omitted = ar.buf.Lines()
		r.Finished = &now
	})
	o.mu.Lock()
	delete(o.active, ar.run.Kind)
	o.appendHistoryLocked(ar.run)
	o.mu.Unlock()
	ar.cancel()
}

func (o *ops) execute(ctx context.Context, ar *activeOp, req scanRequest) {
	if ar.run.Kind == opScan {
		o.execScan(ctx, ar, req)
	} else {
		o.execUpdate(ctx, ar)
	}
	if ar.run.OK == nil {
		ar.finish(false, ar.run.Message)
	}
	ar.logf("%s", ar.run.Message)
}

// Start runs an operation in the background (manual runs from the page).
func (o *ops) Start(kind string, req scanRequest, trigger string) (*runRec, error) {
	ar, ctx, err := o.begin(kind, trigger)
	if err != nil {
		return nil, err
	}
	go func() {
		defer o.end(ar)
		if kind == opUpdate {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 30*time.Minute)
			defer cancel()
		}
		o.execute(ctx, ar, req)
	}()
	return o.snapshot(ar), nil
}

// RunSync runs an operation and waits; ctx (the schedule's time limit)
// cancels it.
func (o *ops) RunSync(ctx context.Context, kind string, req scanRequest, trigger string) (*runRec, error) {
	ar, runCtx, err := o.begin(kind, trigger)
	if err != nil {
		return nil, errors.New(o.p.tr("läuft bereits", "already running"))
	}
	stop := context.AfterFunc(ctx, ar.cancel)
	defer stop()
	o.execute(runCtx, ar, req)
	o.end(ar)
	return ar.run, nil
}

func (o *ops) snapshot(ar *activeOp) *runRec {
	ar.mu.Lock()
	cp := *ar.run
	ar.mu.Unlock()
	cp.Log, cp.Omitted = ar.buf.Lines()
	return &cp
}

// Running returns a snapshot of the active operation of a kind, or nil.
func (o *ops) Running(kind string) *runRec {
	o.mu.Lock()
	ar, ok := o.active[kind]
	o.mu.Unlock()
	if !ok {
		return nil
	}
	return o.snapshot(ar)
}

// Cancel stops the active operation of a kind.
func (o *ops) Cancel(kind string) bool {
	o.mu.Lock()
	ar, ok := o.active[kind]
	o.mu.Unlock()
	if ok {
		ar.cancel()
	}
	return ok
}

// CancelAll stops everything (uninstall).
func (o *ops) CancelAll() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, ar := range o.active {
		ar.cancel()
	}
}

// ScanCovers reports whether a running scan works on a directory that
// contains path.
func (o *ops) ScanCovers(path string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[opScan]
	if !ok {
		return false
	}
	for _, r := range ar.roots {
		if path == r || strings.HasPrefix(path, r+"/") {
			return true
		}
	}
	return false
}

// ----- history

func (o *ops) historyPath() string { return filepath.Join(o.p.env.DataDir, "runs.json") }

func (o *ops) loadHistory() []runRec {
	data, err := os.ReadFile(o.historyPath())
	if err != nil {
		return nil
	}
	var runs []runRec
	_ = json.Unmarshal(data, &runs)
	return runs
}

func (o *ops) appendHistoryLocked(run *runRec) {
	runs := append([]runRec{*run}, o.loadHistory()...)
	keep := o.p.currentSettings().KeepRuns
	if keep < 1 {
		keep = 30
	}
	if len(runs) > keep {
		runs = runs[:keep]
	}
	data, err := json.Marshal(runs)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(o.historyPath()), 0o750)
	tmp := o.historyPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err == nil {
		_ = os.Rename(tmp, o.historyPath())
	}
}

// History lists the runs, newest first, active ones included (no logs).
func (o *ops) History() []runRec {
	out := []runRec{}
	for _, kind := range []string{opScan, opUpdate} {
		if a := o.Running(kind); a != nil {
			out = append(out, a.summary())
		}
	}
	o.mu.Lock()
	stored := o.loadHistory()
	o.mu.Unlock()
	for _, r := range stored {
		out = append(out, r.summary())
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	return out
}

// GetRun returns one run with its log.
func (o *ops) GetRun(id string) *runRec {
	for _, kind := range []string{opScan, opUpdate} {
		if a := o.Running(kind); a != nil && a.ID == id {
			return a
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, r := range o.loadHistory() {
		if r.ID == id {
			cp := r
			return &cp
		}
	}
	return nil
}

// LastRun returns the most recent finished run of a kind (no log), or nil.
func (o *ops) LastRun(kind string) *runRec {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, r := range o.loadHistory() {
		if r.Kind == kind {
			s := r.summary()
			return &s
		}
	}
	return nil
}

// ----- scan

// scanDir is one directory (or file) a scan covers.
type scanDir struct {
	Path  string
	Share string
}

// pathAllowed reports whether path lies inside one of roots.
func pathAllowed(path string, roots []string) bool {
	for _, r := range roots {
		if path == r || strings.HasPrefix(path, r+"/") {
			return true
		}
	}
	return false
}

// resolveTargets turns a request into directories and a label for the run.
func (p *plugin) resolveTargets(ctx context.Context, req scanRequest) ([]scanDir, string, error) {
	shares, err := p.host.Shares(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("list shares: %w", err)
	}
	if req.Path != "" {
		path := filepath.Clean(req.Path)
		if !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\n\r") {
			return nil, "", &pluginapi.FieldError{Field: "path", Msg: p.tr("muss ein absoluter Pfad sein", "must be an absolute path")}
		}
		if !pathAllowed(path, p.knownRoots(ctx)) {
			return nil, "", &pluginapi.FieldError{Field: "path", Msg: p.tr("liegt außerhalb der erlaubten Bereiche (Freigaben, Datenträger, /srv, /home, /media, /mnt)", "lies outside the allowed areas (shares, mounts, /srv, /home, /media, /mnt)")}
		}
		if _, err := os.Stat(path); err != nil {
			return nil, "", &pluginapi.FieldError{Field: "path", Msg: p.tr("existiert nicht", "does not exist")}
		}
		d := scanDir{Path: path}
		if sh := shareForPath(shares, path); sh != nil {
			d.Share = sh.Name
		}
		return []scanDir{d}, path, nil
	}
	if req.ShareID != "" {
		for _, s := range shares {
			if s.ID == req.ShareID {
				return []scanDir{{Path: filepath.Clean(s.Path), Share: s.Name}}, p.tr("Freigabe ", "share ") + s.Name, nil
			}
		}
		return nil, "", &pluginapi.FieldError{Field: "share", Msg: p.tr("Freigabe gibt es nicht", "share does not exist")}
	}
	var dirs []scanDir
	for _, s := range shares {
		if !s.Enabled || s.Path == "" {
			continue
		}
		path := filepath.Clean(s.Path)
		nested := false
		for _, o := range shares {
			op := filepath.Clean(o.Path)
			if o.ID != s.ID && o.Enabled && o.Path != "" && (strings.HasPrefix(path, op+"/") || (path == op && o.ID < s.ID)) {
				nested = true
			}
		}
		if !nested {
			dirs = append(dirs, scanDir{Path: path, Share: s.Name})
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Path < dirs[j].Path })
	return dirs, p.tr("alle Freigaben", "all shares"), nil
}

func (o *ops) execScan(ctx context.Context, ar *activeOp, req scanRequest) {
	p := o.p
	run := ar.run // only this goroutine writes it, through ar.set
	fail := func(msg string) { ar.finish(false, msg) }
	dirs, label, err := p.resolveTargets(ctx, req)
	if err != nil {
		fail(err.Error())
		return
	}
	ar.set(func(r *runRec) { r.Target = label })
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = p.clamd.Ping(pctx)
	cancel()
	if err != nil {
		fail(p.tr("clamd läuft nicht: ", "clamd is not running: ") + err.Error())
		return
	}
	if len(dirs) == 0 {
		ar.finish(true, p.tr("Keine Freigaben zu prüfen", "No shares to scan"))
		return
	}
	roots := make([]string, 0, len(dirs))
	for _, d := range dirs {
		roots = append(roots, d.Path)
	}
	o.mu.Lock()
	ar.roots = roots
	o.mu.Unlock()
	s := p.currentSettings()
	unmounted := map[string]bool{}
	if mounts, err := p.host.Mounts(ctx); err == nil {
		for _, m := range mounts {
			if m.MountPoint != "" && !m.Mounted {
				unmounted[m.MountPoint] = true
			}
		}
	}
	shares, _ := p.host.Shares(ctx)
	scanned := 0
	var fatal error
	for _, d := range dirs {
		if ctx.Err() != nil {
			break
		}
		skip := false
		for mp := range unmounted {
			if d.Path == mp || strings.HasPrefix(d.Path, mp+"/") {
				skip = true
			}
		}
		if _, err := os.Stat(d.Path); err != nil || skip {
			ar.logf(p.tr("übersprungen (nicht vorhanden oder nicht eingehängt): %s", "skipped (missing or not mounted): %s"), d.Path)
			ar.set(func(r *runRec) { r.Errors++ })
			continue
		}
		ar.logf(p.tr("prüfe %s", "scanning %s"), d.Path)
		start := time.Now()
		err := p.clamd.Scan(ctx, d.Path, func(r scanReply) {
			switch r.Status {
			case replyFound:
				ar.set(func(rec *runRec) { rec.Infected++ })
				o.handleFinding(ar, r, d, shares, s)
			case replyError:
				ar.set(func(rec *runRec) { rec.Errors++ })
				if run.Errors <= 50 {
					ar.logf("%s: %s: %s", p.tr("Fehler", "error"), r.Path, r.Detail)
				}
			case replyOK:
			default:
				ar.logf("clamd: %s", r.Detail)
			}
		})
		if err != nil {
			if ctx.Err() == nil {
				fatal = err
			}
			break
		}
		scanned++
		ar.logf(p.tr("%s fertig nach %s", "%s done after %s"), d.Path, time.Since(start).Round(time.Second))
	}
	// pick up clamd's log lines for this scan while its directories are
	// still registered, so they are not counted as on-access detections
	p.collectLogDetections(context.Background())
	switch {
	case fatal != nil:
		fail(p.tr("Verbindung zu clamd abgebrochen: ", "connection to clamd lost: ") + fatal.Error())
		return
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		fail(p.tr("Zeitlimit erreicht, Scan abgebrochen", "time limit reached, scan stopped") + " – " + scanSummary(p.locale, scanned, run))
		return
	case ctx.Err() != nil:
		fail(p.tr("abgebrochen", "cancelled") + " – " + scanSummary(p.locale, scanned, run))
		return
	}
	ar.finish(true, scanSummary(p.locale, scanned, run))
}

func scanSummary(locale string, scanned int, run *runRec) string {
	var b strings.Builder
	if locale == "de" {
		fmt.Fprintf(&b, "%d Ordner geprüft", scanned)
		if run.Infected == 0 {
			b.WriteString(", keine Funde")
		} else {
			fmt.Fprintf(&b, ", %d Fund(e), %d in Quarantäne", run.Infected, run.Quarantined)
		}
		if run.Errors > 0 {
			fmt.Fprintf(&b, ", %d Fehler", run.Errors)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "%d folder(s) scanned", scanned)
	if run.Infected == 0 {
		b.WriteString(", nothing found")
	} else {
		fmt.Fprintf(&b, ", %d detection(s), %d quarantined", run.Infected, run.Quarantined)
	}
	if run.Errors > 0 {
		fmt.Fprintf(&b, ", %d error(s)", run.Errors)
	}
	return b.String()
}

// handleFinding records an infected file and quarantines it when the
// settings say so.
func (o *ops) handleFinding(ar *activeOp, r scanReply, d scanDir, shares []pluginapi.ShareInfo, s settings) {
	p := o.p
	det := detection{Time: time.Now(), Path: r.Path, Signature: r.Detail, Source: sourceScan, Action: actionReported, Share: d.Share}
	if sh := shareForPath(shares, r.Path); sh != nil {
		det.Share = sh.Name
	}
	if s.ScanAction == "quarantine" && r.Path != "" {
		if _, err := p.quar.Add(r.Path, r.Detail, det.Share, sourceScan); err != nil {
			det.Action, det.Detail = actionFailed, err.Error()
			ar.logf("FOUND %s: %s – %s: %v", r.Path, r.Detail, p.tr("Quarantäne fehlgeschlagen", "quarantine failed"), err)
		} else {
			det.Action = actionQuarantined
			ar.set(func(rec *runRec) { rec.Quarantined++ })
			ar.logf("FOUND %s: %s → %s", r.Path, r.Detail, p.tr("Quarantäne", "quarantine"))
		}
	} else {
		ar.logf("FOUND %s: %s", r.Path, r.Detail)
	}
	p.det.Add(det)
}

// ----- signature update

// "daily.cld updated (version: 27846, …" / "main.cvd database is up-to-date (version: 62, …"
var freshclamLineRe = regexp.MustCompile(`^(\w+)\.(?:cvd|cld) (database is up-to-date|updated) \(version: (\d+)`)

// freshclam prefixes its lines with a timestamp when LogTime is set
// ("Mon Dec 14 14:21:08 2026 -> …", after "WARNING: " for warnings).
var freshclamTimeRe = regexp.MustCompile(`\w{3} \w{3} [ \d]\d \d\d:\d\d:\d\d \d{4} -> `)

func (o *ops) execUpdate(ctx context.Context, ar *activeOp) {
	p := o.p
	fail := func(msg string) { ar.finish(false, msg) }
	if _, err := os.Stat(p.paths.FreshclamBin); err != nil {
		fail(p.tr("freshclam ist nicht installiert", "freshclam is not installed"))
		return
	}
	ar.set(func(r *runRec) { r.Target = p.tr("Virensignaturen", "virus signatures") })
	var updated, current []string
	notified := false
	lastProblem := ""
	err := p.run(ctx, func(l string) {
		l = strings.TrimSpace(freshclamTimeRe.ReplaceAllString(l, ""))
		// freshclam tries the distribution's clamd configuration, which is
		// not the daemon in use; the plugin reloads clamd itself below
		if l == "" || strings.Contains(l, "Clamd was NOT notified") {
			return
		}
		ar.logf("%s", l)
		if m := freshclamLineRe.FindStringSubmatch(l); m != nil {
			if m[2] == "updated" {
				updated = append(updated, m[1]+" "+m[3])
			} else {
				current = append(current, m[1]+" "+m[3])
			}
		}
		if strings.Contains(l, "successfully notified") {
			notified = true
		}
		if strings.HasPrefix(l, "ERROR:") || strings.HasPrefix(l, "WARNING:") {
			lastProblem = l
		}
	}, p.paths.FreshclamBin, "--stdout")
	if err != nil {
		msg := p.tr("freshclam fehlgeschlagen", "freshclam failed")
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			msg = p.tr("Zeitlimit erreicht", "time limit reached")
		case ctx.Err() != nil:
			msg = p.tr("abgebrochen", "cancelled")
		case lastProblem != "":
			msg += ": " + lastProblem
		default:
			msg += ": " + err.Error()
		}
		fail(msg)
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	running := p.clamd.Ping(pctx) == nil
	cancel()
	switch {
	case !running && p.dbPresent():
		// first signatures after an offline installation, or clamd was down
		if err := p.host.UnitAction(ctx, unitName, "start"); err != nil {
			ar.logf("%s: %v", p.tr("clamd nicht gestartet", "clamd not started"), err)
		} else if p.waitForClamd(ctx, p.clamdWait) {
			ar.logf("%s", p.tr("clamd gestartet", "clamd started"))
		}
	case running && len(updated) > 0 && !notified:
		// SIGUSR2 through systemd: the socket command is switched off
		if err := p.host.UnitAction(ctx, unitName, "reload"); err != nil {
			ar.logf("%s: %v", p.tr("clamd lädt die Signaturen beim nächsten Selbsttest", "clamd picks the signatures up at its next self-check"), err)
		} else {
			ar.logf("%s", p.tr("clamd lädt die neuen Signaturen", "clamd is loading the new signatures"))
		}
	}
	p.forgetStatus()
	msg := p.tr("Signaturen sind aktuell", "Signatures are up to date")
	if len(updated) > 0 {
		msg = p.tr("Aktualisiert: ", "Updated: ") + strings.Join(updated, ", ")
	} else if len(current) > 0 {
		msg += " (" + strings.Join(current, ", ") + ")"
	}
	ar.finish(true, msg)
}
