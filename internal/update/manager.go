package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"simplenas/internal/config"
	"simplenas/internal/state"
	"simplenas/internal/version"
)

// Errors the manager returns; the HTTP layer maps them to status codes.
var (
	ErrRunning         = errors.New("an update is already running")
	ErrUpgradeRequired = errors.New("this release is an upgrade and needs explicit confirmation")
	ErrNoRollback      = errors.New("no rollback available")
	ErrUnknownVersion  = errors.New("unknown release version")
	ErrNoAsset         = errors.New("the release has no package for this architecture")
	ErrNoSource        = errors.New("update source is disabled")
	ErrNoInstaller     = errors.New("package contains no install.sh")
)

// CheckDoc is the state document "update-check" with the last check result.
const CheckDoc = "update-check"

type checkDoc struct {
	CheckedAt *time.Time `json:"checked_at"`
	Error     string     `json:"error,omitempty"`
	Release   *Release   `json:"release,omitempty"`
}

// Manager implements update checks, downloads and the hand-over to
// install.sh. All host paths are fields so that tests can redirect them.
type Manager struct {
	cfg      *config.Config
	stateDir string
	current  string
	arch     string
	src      Source
	runner   CommandRunner
	log      *slog.Logger
	now      func() time.Time
	store    *state.Store

	// InstallLog is the log file install.sh appends to.
	InstallLog string
	// Binary is the installed daemon binary; Binary+".prev" is the rollback copy.
	Binary string
	// ShareDir holds the install.sh copy install.sh itself leaves behind.
	ShareDir string
	// Client downloads release assets.
	Client *http.Client
	// Bash runs install.sh.
	Bash string

	mu        sync.Mutex
	last      *Release
	lastErr   string
	checkedAt *time.Time
	busy      atomic.Bool

	// statusHook observes every status the manager writes (tests).
	statusHook func(Status)
}

// New returns a manager. src may be nil (treated like NoneSource), runner
// nil (DefaultRunner), log nil (discard), now nil (time.Now).
func New(cfg *config.Config, stateDir, currentVersion, arch string, src Source, runner CommandRunner, log *slog.Logger, now func() time.Time) *Manager {
	if cfg == nil {
		cfg = config.Default()
	}
	if src == nil {
		src = NoneSource{}
	}
	if runner == nil {
		runner = DefaultRunner()
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if now == nil {
		now = time.Now
	}
	m := &Manager{
		cfg: cfg, stateDir: stateDir, current: currentVersion, arch: arch, src: src, runner: runner, log: log, now: now,
		store:      state.New(stateDir),
		InstallLog: DefaultLogPath,
		Binary:     DefaultBinary,
		ShareDir:   DefaultShare,
		Client:     &http.Client{Timeout: 15 * time.Minute},
		Bash:       "/bin/bash",
	}
	var doc checkDoc
	if err := m.store.Load(CheckDoc, &doc); err == nil {
		m.last, m.lastErr, m.checkedAt = doc.Release, doc.Error, doc.CheckedAt
	}
	return m
}

// SourceFor builds the Source matching the configuration.
func SourceFor(cfg *config.Config) Source {
	if cfg == nil || cfg.Update.Source == "none" {
		return NoneSource{}
	}
	return GitHubSource{Repo: cfg.Update.GitHubRepo}
}

func (m *Manager) updateDir() string { return filepath.Join(m.stateDir, UpdateDirName) }

func (m *Manager) channel() string {
	if m.cfg.Update.Channel == ChannelPrerelease {
		return ChannelPrerelease
	}
	return ChannelStable
}

func (m *Manager) sourceName() string {
	if m.cfg.Update.Source == "" {
		return "github"
	}
	return m.cfg.Update.Source
}

// Check asks the source for the latest release, remembers the result in
// the state document update-check and returns the resulting view. A failed
// check keeps the previous release and reports the error in the view.
func (m *Manager) Check(ctx context.Context) (*View, error) {
	var (
		rel *Release
		err error
	)
	if m.cfg.Update.Source == "none" {
		rel = nil
	} else {
		rel, err = m.src.Latest(ctx, m.channel())
	}
	now := m.now().UTC().Truncate(time.Second)
	m.mu.Lock()
	m.checkedAt = &now
	if err != nil {
		m.lastErr = err.Error()
	} else {
		m.lastErr = ""
		m.last = rel
	}
	doc := checkDoc{CheckedAt: m.checkedAt, Error: m.lastErr, Release: m.last}
	m.mu.Unlock()
	if serr := m.store.Save(CheckDoc, doc); serr != nil {
		m.log.Warn("save update check", "err", serr)
	}
	if err != nil {
		m.log.Warn("update check failed", "err", err)
	} else if rel != nil {
		m.log.Info("update check", "latest", rel.Version, "breaking", rel.Breaking)
	}
	return m.View(ctx), err
}

// LatestView is the release part of View.
type LatestView struct {
	Version   string    `json:"version"`
	Published time.Time `json:"published"`
	Notes     string    `json:"notes"`
	URL       string    `json:"url"`
	Breaking  bool      `json:"breaking"`
	Asset     string    `json:"asset"`
}

// View is the JSON document of GET /api/v1/system/update.
type View struct {
	Current           string      `json:"current"`
	Arch              string      `json:"arch"`
	Source            string      `json:"source"`
	Repo              string      `json:"repo"`
	Channel           string      `json:"channel"`
	Check             bool        `json:"check"`
	AutoInstall       bool        `json:"auto_install"`
	CheckedAt         *time.Time  `json:"checked_at"`
	CheckError        *string     `json:"check_error"`
	Latest            *LatestView `json:"latest"`
	Available         bool        `json:"available"`
	Kind              *string     `json:"kind"` // "update" | "upgrade" | null
	Status            StatusView  `json:"status"`
	RollbackAvailable bool        `json:"rollback_available"`
}

// Kinds of a pending release.
const (
	KindUpdate  = "update"
	KindUpgrade = "upgrade"
)

// Decide classifies latest against current: available when latest is newer
// (a development build counts as older than every release), kind is
// "upgrade" for a breaking release or a different major, else "update".
func Decide(current string, latest *Release) (available bool, kind string) {
	if latest == nil {
		return false, ""
	}
	cur, err := version.Parse(current)
	if err != nil {
		cur = version.Version{Dev: true}
	}
	lat, err := version.Parse(latest.Version)
	if err != nil {
		return false, ""
	}
	if version.Compare(lat, cur) <= 0 {
		return false, ""
	}
	if latest.Breaking || (!cur.Dev && lat.Major != cur.Major) {
		return true, KindUpgrade
	}
	return true, KindUpdate
}

// View assembles the current state without contacting the source.
func (m *Manager) View(ctx context.Context) *View {
	m.mu.Lock()
	last, lastErr, checkedAt := m.last, m.lastErr, m.checkedAt
	m.mu.Unlock()

	v := &View{
		Current: m.current, Arch: m.arch, Source: m.sourceName(), Repo: m.cfg.Update.GitHubRepo,
		Channel: m.channel(), Check: m.cfg.Update.Check, AutoInstall: m.cfg.Update.AutoInstall,
		CheckedAt: checkedAt, RollbackAvailable: m.RollbackAvailable(),
	}
	if lastErr != "" {
		e := lastErr
		v.CheckError = &e
	}
	if last != nil {
		v.Latest = &LatestView{Version: last.Version, Published: last.Published, Notes: last.Notes, URL: last.URL, Breaking: last.Breaking, Asset: AssetName(last.Version, m.arch)}
		if avail, kind := Decide(m.current, last); avail {
			v.Available = true
			k := kind
			v.Kind = &k
		}
	}
	st, err := ReadStatus(m.stateDir)
	if err != nil {
		m.log.Warn("read update status", "err", err)
	}
	if st.Log == "" || st.Phase == PhaseIdle {
		st.Log = m.InstallLog
	}
	v.Status = StatusView{Status: st, Active: m.Active(ctx) || m.busy.Load()}
	return v
}

// Active reports whether install.sh is running in the transient unit.
func (m *Manager) Active(ctx context.Context) bool { return unitActive(ctx, m.runner) }

// RollbackAvailable reports whether the previous binary and the backup of
// the last update both exist.
// RollbackAvailable reports whether install.sh --rollback has something to
// restore: the previous binary. The backup of the last update is optional
// (an update from a version without a backup command restores the binary
// only, as install.sh says).
func (m *Manager) RollbackAvailable() bool {
	_, err := os.Stat(m.Binary + ".prev")
	return err == nil
}

func (m *Manager) writeStatus(st Status) {
	now := m.now().UTC().Truncate(time.Second)
	st.Updated = &now
	if st.Started == nil {
		st.Started = &now
	}
	if st.Log == "" {
		st.Log = m.InstallLog
	}
	if m.statusHook != nil {
		m.statusHook(st)
	}
	if err := WriteStatus(m.stateDir, st); err != nil {
		m.log.Warn("write update status", "err", err)
	}
}

// Install downloads the release named by version (the last checked one
// when empty), verifies it against SHA256SUMS, unpacks it under
// <state>/update/<version>/ and starts install.sh --update (or --upgrade)
// in the transient unit simplenas-update. It returns once the unit has
// been started; progress is in the status file.
func (m *Manager) Install(ctx context.Context, ver string, upgrade bool) error {
	if m.cfg.Update.Source == "none" {
		return ErrNoSource
	}
	if !m.busy.CompareAndSwap(false, true) {
		return ErrRunning
	}
	defer m.busy.Store(false)
	if m.Active(ctx) {
		return ErrRunning
	}
	m.mu.Lock()
	rel := m.last
	m.mu.Unlock()
	if rel == nil || (ver != "" && rel.Version != ver) {
		if _, err := m.Check(ctx); err != nil {
			return err
		}
		m.mu.Lock()
		rel = m.last
		m.mu.Unlock()
	}
	if rel == nil || (ver != "" && rel.Version != ver) {
		return fmt.Errorf("%w: %s", ErrUnknownVersion, ver)
	}
	ver = rel.Version
	if _, kind := Decide(m.current, rel); kind == KindUpgrade && !upgrade {
		return ErrUpgradeRequired
	}
	assetName := AssetName(ver, m.arch)
	asset, ok := rel.Assets[assetName]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNoAsset, assetName)
	}
	sums, ok := rel.Assets[SumsName]
	if !ok {
		return fmt.Errorf("release %s has no %s asset", ver, SumsName)
	}

	mode := KindUpdate
	if upgrade {
		mode = KindUpgrade
	}
	started := m.now().UTC().Truncate(time.Second)
	base := Status{From: m.current, To: ver, Mode: mode, Started: &started}
	fail := func(err error) error {
		st := base
		st.Phase, st.Message = PhaseFailed, err.Error()
		f := false
		st.OK = &f
		m.writeStatus(st)
		m.log.Error("update failed before hand-over", "version", ver, "err", err)
		return err
	}

	dir := filepath.Join(m.updateDir(), ver)
	if err := os.RemoveAll(dir); err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fail(err)
	}
	st := base
	st.Phase, st.Message = PhaseDownloading, "Downloading "+assetName
	m.writeStatus(st)
	pkg := filepath.Join(dir, assetName)
	if err := m.download(ctx, asset.URL, pkg, MaxPackageBytes); err != nil {
		return fail(fmt.Errorf("download %s: %w", assetName, err))
	}
	sumsPath := filepath.Join(dir, SumsName)
	if err := m.download(ctx, sums.URL, sumsPath, 1<<20); err != nil {
		return fail(fmt.Errorf("download %s: %w", SumsName, err))
	}

	st.Phase, st.Message = PhaseVerifying, "Verifying "+assetName
	m.writeStatus(st)
	sf, err := os.Open(sumsPath)
	if err != nil {
		return fail(err)
	}
	want := ParseSHA256SUMS(sf)[assetName]
	sf.Close()
	if want == "" {
		return fail(fmt.Errorf("%s does not list %s", SumsName, assetName))
	}
	if err := VerifySHA256(pkg, want); err != nil {
		return fail(err)
	}

	st.Phase, st.Message = PhaseStaging, "Unpacking "+assetName
	m.writeStatus(st)
	root, err := Extract(pkg, dir, MaxPackageBytes)
	if err != nil {
		return fail(err)
	}
	return m.launch(ctx, root, mode, base, fail)
}

// InstallFile installs an uploaded package. sha256 is optional; without it
// the archive is only checked structurally. The version comes from the
// top-level directory of the archive (simplenas-<version>) or its VERSION
// file; a different major than the running one requires upgrade=true. A
// breaking migration is caught later by install.sh (status upgrade_required).
func (m *Manager) InstallFile(ctx context.Context, tarGz, sha256 string, upgrade bool) error {
	if !m.busy.CompareAndSwap(false, true) {
		return ErrRunning
	}
	defer m.busy.Store(false)
	if m.Active(ctx) {
		return ErrRunning
	}
	mode := KindUpdate
	if upgrade {
		mode = KindUpgrade
	}
	started := m.now().UTC().Truncate(time.Second)
	base := Status{From: m.current, To: "", Mode: mode, Started: &started}
	fail := func(err error) error {
		st := base
		st.Phase, st.Message = PhaseFailed, err.Error()
		f := false
		st.OK = &f
		m.writeStatus(st)
		m.log.Error("update from file failed before hand-over", "file", tarGz, "err", err)
		return err
	}
	st := base
	st.Phase, st.Message = PhaseVerifying, "Verifying "+filepath.Base(tarGz)
	m.writeStatus(st)
	if strings.TrimSpace(sha256) != "" {
		if err := VerifySHA256(tarGz, sha256); err != nil {
			return fail(err)
		}
	}
	st.Phase, st.Message = PhaseStaging, "Unpacking "+filepath.Base(tarGz)
	m.writeStatus(st)
	tmp := filepath.Join(m.updateDir(), ".upload-"+started.Format("20060102-150405"))
	_ = os.RemoveAll(tmp)
	root, err := Extract(tarGz, tmp, MaxPackageBytes)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return fail(err)
	}
	ver := strings.TrimPrefix(filepath.Base(root), "simplenas-")
	if b, err := os.ReadFile(filepath.Join(root, "VERSION")); err == nil && strings.TrimSpace(string(b)) != "" {
		ver = strings.TrimSpace(string(b))
	}
	if ver == "" || ver == filepath.Base(root) {
		_ = os.RemoveAll(tmp)
		return fail(fmt.Errorf("%w: cannot determine the package version from %q", ErrBadArchive, filepath.Base(root)))
	}
	base.To = ver
	if cur, err := version.Parse(m.current); err == nil && !cur.Dev {
		if lat, err := version.Parse(ver); err == nil && lat.Major != cur.Major && !upgrade {
			_ = os.RemoveAll(tmp)
			return fail(ErrUpgradeRequired)
		}
	}
	dir := filepath.Join(m.updateDir(), ver)
	if err := os.RemoveAll(dir); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		return fail(err)
	}
	root = filepath.Join(dir, filepath.Base(root))
	// Keep the uploaded archive next to the unpacked tree like a download.
	_ = os.Rename(tarGz, filepath.Join(dir, AssetName(ver, m.arch)))
	st = base
	st.Phase, st.Message = PhaseStaging, "Unpacked "+ver
	m.writeStatus(st)
	return m.launch(ctx, root, mode, base, fail)
}

// launch keeps a copy of install.sh for later rollbacks and starts it in
// the transient unit. From here on install.sh owns the status file.
func (m *Manager) launch(ctx context.Context, root, mode string, base Status, fail func(error) error) error {
	script := filepath.Join(root, "install.sh")
	if _, err := os.Stat(script); err != nil {
		return fail(ErrNoInstaller)
	}
	if err := m.stageCurrent(root); err != nil {
		m.log.Warn("keep rollback copy of install.sh", "err", err)
	}
	flag := "--update"
	if mode == KindUpgrade {
		flag = "--upgrade"
	}
	args := m.systemdRunArgs(script, flag, "-y", "--status-file", StatusPath(m.stateDir))
	m.log.Info("starting install.sh in transient unit", "unit", UpdateUnit, "mode", mode, "to", base.To)
	if _, err := m.runner.Run(ctx, args[0], args[1:]...); err != nil {
		return fail(fmt.Errorf("start %s: %w", UpdateUnit, err))
	}
	return nil
}

// systemdRunArgs builds the exact systemd-run command line (section 5.4).
func (m *Manager) systemdRunArgs(script string, scriptArgs ...string) []string {
	args := []string{
		"systemd-run", "--unit", strings.TrimSuffix(UpdateUnit, ".service"), "--collect", "--quiet",
		"-p", "StandardOutput=append:" + m.InstallLog,
		"-p", "StandardError=append:" + m.InstallLog,
		m.Bash, script,
	}
	return append(args, scriptArgs...)
}

// stageCurrent copies install.sh (and the unit file when present) of the
// package being installed to <state>/update/current/ so that a rollback can
// run it after the package directory is gone.
func (m *Manager) stageCurrent(root string) error {
	dst := filepath.Join(m.updateDir(), CurrentDirName)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(root, "install.sh"), filepath.Join(dst, "install.sh"), 0o755); err != nil {
		return err
	}
	if src := filepath.Join(root, "scripts", "simplenas.service"); fileExists(src) {
		_ = copyFile(src, filepath.Join(dst, "simplenas.service"), 0o644)
	}
	return nil
}

// rollbackScript returns the install.sh to use for a rollback: the staged
// copy of the last update, else the copy install.sh leaves in ShareDir.
func (m *Manager) rollbackScript() string {
	for _, p := range []string{filepath.Join(m.updateDir(), CurrentDirName, "install.sh"), filepath.Join(m.ShareDir, "install.sh")} {
		if fileExists(p) {
			return p
		}
	}
	return ""
}

// Rollback starts install.sh --rollback in the transient unit.
func (m *Manager) Rollback(ctx context.Context) error {
	if !m.RollbackAvailable() {
		return ErrNoRollback
	}
	if !m.busy.CompareAndSwap(false, true) {
		return ErrRunning
	}
	defer m.busy.Store(false)
	if m.Active(ctx) {
		return ErrRunning
	}
	script := m.rollbackScript()
	if script == "" {
		return fmt.Errorf("%w: no install.sh found under %s or %s", ErrNoRollback, filepath.Join(m.updateDir(), CurrentDirName), m.ShareDir)
	}
	args := m.systemdRunArgs(script, "--rollback", "-y", "--status-file", StatusPath(m.stateDir))
	m.log.Info("starting rollback in transient unit", "unit", UpdateUnit, "script", script)
	if _, err := m.runner.Run(ctx, args[0], args[1:]...); err != nil {
		return fmt.Errorf("start %s: %w", UpdateUnit, err)
	}
	return nil
}

// download fetches url into dst (0600), refusing bodies above max bytes.
func (m *Manager) download(ctx context.Context, url, dst string, max int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "simplenas-update")
	req.Header.Set("Accept", "application/octet-stream")
	client := m.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > max {
		return fmt.Errorf("file is larger than %d bytes", max)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, max+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst)
		return err
	}
	if n > max {
		os.Remove(dst)
		return fmt.Errorf("file is larger than %d bytes", max)
	}
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
