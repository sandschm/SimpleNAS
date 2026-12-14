package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"simplenas/pkg/pluginapi"
)

// writeJSONFile writes v atomically.
func writeJSONFile(path string, v any, mode os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ----- plugin state

// state is what the plugin remembers about its own setup.
type state struct {
	Installed        bool   `json:"installed"`         // the install hook completed
	DefaultSchedules bool   `json:"default_schedules"` // default schedules were offered once
	LogOffset        int64  `json:"log_offset"`        // position in clamd's log
	LogInode         uint64 `json:"log_inode"`

	// fanotify engine
	OnAccessRoots     string `json:"on_access_roots,omitempty"` // share paths clamonacc was started for (newline separated)
	OnAccessDirs      int    `json:"on_access_dirs,omitempty"`  // directories in its list
	OnAccessTruncated bool   `json:"on_access_truncated,omitempty"`
	AuditMisses       int    `json:"audit_misses,omitempty"`   // consecutive audits that found unwatched directories
	UnwatchedDirs     int    `json:"unwatched_dirs,omitempty"` // found by the last such audit
}

type stateStore struct {
	path   string
	mu     sync.Mutex
	loaded bool
	s      state
}

func newStateStore(path string) *stateStore { return &stateStore{path: path} }

func (st *stateStore) load() {
	if st.loaded {
		return
	}
	st.loaded = true
	if data, err := os.ReadFile(st.path); err == nil {
		_ = json.Unmarshal(data, &st.s)
	}
}

func (st *stateStore) Get() state {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	return st.s
}

func (st *stateStore) Update(fn func(s *state)) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	fn(&st.s)
	return writeJSONFile(st.path, st.s, 0o640)
}

// ----- detections

// What happened to an infected file.
const (
	actionQuarantined = "quarantined"
	actionDeleted     = "deleted"
	actionBlocked     = "blocked"  // on-access: access denied, file stays
	actionReported    = "reported" // scan: reported only
	actionFailed      = "failed"   // quarantine failed
)

// detection is one infected file ClamAV found.
type detection struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Path      string    `json:"path"`
	Signature string    `json:"signature"`
	Source    string    `json:"source"` // scan | on-access
	Action    string    `json:"action"`
	Share     string    `json:"share,omitempty"`
	Detail    string    `json:"detail,omitempty"`
}

// detStore keeps the most recent detections, newest first.
type detStore struct {
	path   string
	max    int
	mu     sync.Mutex
	loaded bool
	items  []detection
}

func newDetStore(path string, max int) *detStore { return &detStore{path: path, max: max} }

func (d *detStore) load() {
	if d.loaded {
		return
	}
	d.loaded = true
	if data, err := os.ReadFile(d.path); err == nil {
		_ = json.Unmarshal(data, &d.items)
	}
}

// Add records a detection. The same file with the same signature within a
// minute is one event (a client retries a blocked open several times).
func (d *detStore) Add(det detection) bool { return d.add(det, false) }

// AddAlways records a detection even when the same file was listed a moment
// ago: something was done to the file this time.
func (d *detStore) AddAlways(det detection) { d.add(det, true) }

func (d *detStore) add(det detection, always bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.load()
	for _, old := range d.items {
		if always || det.Time.Sub(old.Time) > time.Minute {
			break
		}
		if old.Path == det.Path && old.Signature == det.Signature && old.Time.Sub(det.Time) < time.Minute {
			return false
		}
	}
	if det.ID == "" {
		det.ID = newID()
	}
	d.items = append([]detection{det}, d.items...)
	if len(d.items) > d.max {
		d.items = d.items[:d.max]
	}
	_ = writeJSONFile(d.path, d.items, 0o640)
	return true
}

// List returns up to limit detections, newest first.
func (d *detStore) List(limit int) []detection {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.load()
	n := len(d.items)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]detection, n)
	copy(out, d.items[:n])
	return out
}

// Since returns the detections after t.
func (d *detStore) Since(t time.Time) []detection {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.load()
	var out []detection
	for _, it := range d.items {
		if it.Time.After(t) {
			out = append(out, it)
		}
	}
	return out
}

// Recent reports whether the same file with the same signature was already
// recorded within a minute of t.
func (d *detStore) Recent(path, signature string, t time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.load()
	for _, old := range d.items {
		if t.Sub(old.Time) > time.Minute {
			break
		}
		if old.Path == path && old.Signature == signature && old.Time.Sub(t) < time.Minute {
			return true
		}
	}
	return false
}

// Clear empties the list.
func (d *detStore) Clear() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.loaded = true
	d.items = nil
	_ = writeJSONFile(d.path, []detection{}, 0o640)
}

// ----- clamd log

// logFound is one "FOUND" line of clamd's log.
type logFound struct {
	Time      time.Time
	Path      string
	Signature string
}

// "Mon Dec 14 14:02:11 2026 -> /srv/x/file: Win.Test.EICAR_HDB-1 FOUND"
// Only detections with a path count: a file descriptor handed to clamd is
// logged as "fd[13]: … FOUND" and names no file.
var logFoundRe = regexp.MustCompile(`^(\w{3} \w{3} [ \d]\d \d\d:\d\d:\d\d \d{4}) -> (/.+): (\S+) FOUND$`)

func parseLogLine(line string) (logFound, bool) {
	m := logFoundRe.FindStringSubmatch(strings.TrimRight(line, "\r"))
	if m == nil {
		return logFound{}, false
	}
	t, err := time.ParseInLocation("Mon Jan _2 15:04:05 2006", m[1], time.Local)
	if err != nil {
		t = time.Now()
	}
	return logFound{Time: t, Path: m[2], Signature: m[3]}, true
}

// logTail reads what clamd appended to its log since the last call. clamd
// writes every detection there, also the ones Samba asked for, which is how
// the plugin learns about blocked accesses.
type logTail struct {
	path   string
	mu     sync.Mutex
	offset int64
	inode  uint64
	primed bool
}

// Read returns the detections logged since the last call and the new
// position. Only complete lines are consumed.
func (t *logTail) Read(st state) ([]logFound, int64, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.primed {
		t.offset, t.inode, t.primed = st.LogOffset, st.LogInode, true
	}
	f, err := os.Open(t.path)
	if err != nil {
		return nil, t.offset, t.inode
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, t.offset, t.inode
	}
	var ino uint64
	if sys, ok := info.Sys().(*syscall.Stat_t); ok {
		ino = uint64(sys.Ino)
	}
	if ino != t.inode || info.Size() < t.offset {
		t.offset, t.inode = 0, ino // rotated or truncated
	}
	if info.Size() == t.offset {
		return nil, t.offset, t.inode
	}
	const maxChunk = 4 << 20
	size := info.Size() - t.offset
	if size > maxChunk {
		t.offset = info.Size() - maxChunk
		size = maxChunk
	}
	buf := make([]byte, size)
	n, _ := f.ReadAt(buf, t.offset)
	buf = buf[:n]
	last := bytes.LastIndexByte(buf, '\n')
	if last < 0 {
		return nil, t.offset, t.inode
	}
	var out []logFound
	for _, line := range strings.Split(string(buf[:last]), "\n") {
		if lf, ok := parseLogLine(line); ok {
			out = append(out, lf)
		}
	}
	t.offset += int64(last + 1)
	return out, t.offset, t.inode
}

// collectLogDetections turns new log lines into on-access detections and
// applies the share's action to the file: both engines only deny access,
// moving or deleting the file is the plugin's job. Files below a directory
// that a scan is working on are skipped: the scan handles them itself.
func (p *plugin) collectLogDetections(ctx context.Context) int {
	p.collectMu.Lock()
	defer p.collectMu.Unlock()
	before := p.state.Get()
	found, offset, inode := p.tail.Read(before)
	added := 0
	if len(found) > 0 {
		shares := p.cachedShares(ctx)
		for _, lf := range found {
			if p.ops.ScanCovers(lf.Path) {
				continue
			}
			// A client retries a blocked open, so the same file shows up
			// several times within seconds. The action is tried every time
			// (the file may have been restored or uploaded again); the list
			// gets a second entry only when something was done.
			repeat := p.det.Recent(lf.Path, lf.Signature, lf.Time)
			det := detection{Time: lf.Time, Path: lf.Path, Signature: lf.Signature, Source: sourceOnAccess, Action: actionReported}
			if sh := shareForPath(shares, lf.Path); sh != nil {
				det.Share = sh.Name
				if sh.Options["on_access"] == true {
					det.Action, det.Detail = p.applyOnAccessAction(lf, sh)
				}
			}
			switch {
			case !repeat:
				if p.det.Add(det) {
					added++
				}
			case det.Action == actionQuarantined || det.Action == actionDeleted || det.Action == actionFailed:
				p.det.AddAlways(det)
				added++
			}
		}
	}
	if offset != before.LogOffset || inode != before.LogInode {
		_ = p.state.Update(func(s *state) { s.LogOffset, s.LogInode = offset, inode })
	}
	return added
}

// applyOnAccessAction carries out what the share wants done with an
// infected file the on-access protection blocked. It returns the action
// for the detection list and a detail text on failure.
func (p *plugin) applyOnAccessAction(lf logFound, sh *pluginapi.ShareInfo) (string, string) {
	action, _ := sh.Options["infected_action"].(string)
	switch action {
	case "nothing":
		return actionBlocked, ""
	case "delete":
		if st, err := os.Lstat(lf.Path); err != nil || !st.Mode().IsRegular() {
			return actionBlocked, "file is gone or not a regular file"
		}
		if err := os.Remove(lf.Path); err != nil {
			return actionFailed, err.Error()
		}
		return actionDeleted, ""
	default:
		if _, err := p.quar.Add(lf.Path, lf.Signature, sh.Name, sourceOnAccess); err != nil {
			if os.IsNotExist(err) {
				return actionBlocked, "file is gone"
			}
			return actionFailed, err.Error()
		}
		return actionQuarantined, ""
	}
}

// backgroundLoop watches clamd's log for detections and audits the
// on-access scanner's directory marks.
func (p *plugin) backgroundLoop(ctx context.Context) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	// first audit two minutes after the start (clamonacc has set its marks
	// by then, also after a boot), then every ten minutes
	audit := time.NewTimer(2 * time.Minute)
	defer audit.Stop()
	logf := func(f string, a ...any) { log.Printf(f, a...) }
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if p.state.Get().Installed {
				p.collectLogDetections(ctx)
			}
		case <-audit.C:
			if p.state.Get().Installed {
				p.applyMu.Lock()
				p.auditOnAccess(ctx, logf)
				p.applyMu.Unlock()
			}
			audit.Reset(10 * time.Minute)
		}
	}
}
