package main

import (
	"bufio"
	"context"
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

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// hostPaths are the files and directories the plugin touches on the host;
// tests point them into a temporary directory.
type hostPaths struct {
	FreshclamBin  string // /usr/bin/freshclam
	ClamdBin      string // /usr/sbin/clamd
	ClamonaccBin  string // /usr/sbin/clamonacc
	SmbdBin       string // /usr/sbin/smbd
	ClamdConf     string // /etc/clamav/simplenas-clamd.conf
	WatchList     string // /etc/clamav/simplenas-onaccess.list (directories clamonacc watches)
	Socket        string // /run/clamav/clamd.ctl (the path the distribution's tools expect)
	ClamdLog      string // /var/log/clamav/simplenas-clamd.log
	OnaccLog      string // /var/log/clamav/simplenas-clamonacc.log
	DBDir         string // /var/lib/clamav
	AAProfile     string // /etc/apparmor.d/usr.sbin.clamd
	AALocal       string // /etc/apparmor.d/local/usr.sbin.clamd
	MountInfo     string // /proc/self/mountinfo
	MemInfo       string // /proc/meminfo
	ProcDir       string // /proc
	InotifyMax    string // /proc/sys/fs/inotify/max_user_watches
	SysctlFile    string // /etc/sysctl.d/60-simplenas-clamav.conf
	VFSModuleGlob string // /usr/lib/*/samba/vfs/virusfilter.so
	Quarantine    string // central quarantine in the plugin's data directory
}

// quarantineDirName is the quarantine directory at the root of other
// filesystems (a rename cannot cross filesystems).
const quarantineDirName = ".simplenas-quarantine"

func defaultPaths(env pluginsdk.Env) hostPaths {
	return hostPaths{
		FreshclamBin:  "/usr/bin/freshclam",
		ClamdBin:      "/usr/sbin/clamd",
		ClamonaccBin:  "/usr/sbin/clamonacc",
		SmbdBin:       "/usr/sbin/smbd",
		ClamdConf:     "/etc/clamav/simplenas-clamd.conf",
		WatchList:     "/etc/clamav/simplenas-onaccess.list",
		Socket:        "/run/clamav/clamd.ctl",
		ClamdLog:      "/var/log/clamav/simplenas-clamd.log",
		OnaccLog:      "/var/log/clamav/simplenas-clamonacc.log",
		DBDir:         "/var/lib/clamav",
		AAProfile:     "/etc/apparmor.d/usr.sbin.clamd",
		AALocal:       "/etc/apparmor.d/local/usr.sbin.clamd",
		MountInfo:     "/proc/self/mountinfo",
		MemInfo:       "/proc/meminfo",
		ProcDir:       "/proc",
		InotifyMax:    "/proc/sys/fs/inotify/max_user_watches",
		SysctlFile:    "/etc/sysctl.d/60-simplenas-clamav.conf",
		VFSModuleGlob: "/usr/lib/*/samba/vfs/virusfilter.so",
		Quarantine:    filepath.Join(env.DataDir, "quarantine"),
	}
}

// fixedRoots may always be scanned, in addition to share paths and mount
// points known to the core.
var fixedRoots = []string{"/srv", "/home", "/media", "/mnt", "/data", "/export"}

// cmdRunner runs a host command and feeds its combined output line by line
// to onLine.
type cmdRunner func(ctx context.Context, onLine func(string), name string, args ...string) error

func execRunner(ctx context.Context, onLine func(string), name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			if onLine != nil {
				onLine(sc.Text())
			}
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	err := cmd.Run()
	_ = pw.Close()
	wg.Wait()
	return err
}

// ----- rendering

// excludeRegexes turns the exclusions setting into clamd ExcludePath
// expressions: a plain absolute path excludes that folder, anything else is
// taken as a POSIX regular expression.
func excludeRegexes(text string) ([]string, error) {
	var out []string
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.ContainsAny(line, "\x00\"") {
			return nil, fmt.Errorf("line %d: quotes and control characters are not allowed", i+1)
		}
		re := line
		if strings.HasPrefix(line, "/") && !strings.ContainsAny(line, `^$*+?()[]{}|\`) {
			re = "^" + regexp.QuoteMeta(strings.TrimRight(filepath.Clean(line), "/")) + "(/|$)"
		}
		if _, err := regexp.CompilePOSIX(re); err != nil {
			return nil, fmt.Errorf("line %d: %v", i+1, err)
		}
		// clamd.conf splits values at blanks
		out = append(out, strings.ReplaceAll(re, " ", "[[:space:]]"))
	}
	return out, nil
}

// renderClamdConf builds the configuration of the plugin's clamd instance;
// clamonacc reads its OnAccess options from the same file. commandSwitches
// is set for ClamAV 1.5 and later, which can switch protocol commands off:
// the socket is open to every local user (smbd connects as the SMB user),
// so nobody may stop clamd or make it reload through it.
func renderClamdConf(p hostPaths, s settings, concurrentReload, commandSwitches bool) string {
	yn := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	maxScan := s.MaxFileMB * 4
	if maxScan > 4000 {
		maxScan = 4000
	}
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("# Managed by the SimpleNAS ClamAV plugin. Changes are overwritten;")
	w("# use the plugin settings in the web UI instead.")
	w("LocalSocket %s", p.Socket)
	w("LocalSocketMode 666")
	w("FixStaleSocket yes")
	w("DatabaseDirectory %s", p.DBDir)
	w("LogFile %s", p.ClamdLog)
	w("LogTime yes")
	w("LogClean no")
	w("LogFileMaxSize 10M")
	w("LogRotate yes")
	w("LogSyslog no")
	w("MaxThreads 12")
	w("MaxQueue 200")
	w("MaxConnectionQueueLength 50")
	w("ReadTimeout 180")
	w("CommandReadTimeout 30")
	w("SelfCheck 600")
	if commandSwitches {
		w("EnableShutdownCommand no")
		w("EnableReloadCommand no")
		w("EnableStatsCommand no")
		w("EnableVersionCommand yes")
	}
	w("ConcurrentDatabaseReload %s", yn(concurrentReload))
	w("ExitOnOOM yes")
	w("ScanArchive %s", yn(s.ScanArchives))
	w("DetectPUA %s", yn(s.DetectPUA))
	w("MaxFileSize %dM", s.MaxFileMB)
	w("MaxScanSize %dM", maxScan)
	w("StreamMaxLength %dM", s.MaxFileMB)
	w("MaxDirectoryRecursion 30")
	w("FollowDirectorySymlinks no")
	w("FollowFileSymlinks no")
	w("CrossFilesystems yes")
	w("ExcludePath ^/proc/")
	w("ExcludePath ^/sys/")
	w("ExcludePath ^/dev/")
	w("ExcludePath ^/run/")
	w("ExcludePath /%s(/|$)", regexp.QuoteMeta(quarantineDirName))
	w("ExcludePath ^%s(/|$)", strings.ReplaceAll(regexp.QuoteMeta(p.Quarantine), " ", "[[:space:]]"))
	extra, _ := excludeRegexes(s.Exclude)
	for _, re := range extra {
		w("ExcludePath %s", re)
	}
	// read by clamonacc (fanotify engine); root and clamd itself are not
	// held up, everybody else waits for the verdict before a file opens
	w("OnAccessPrevention yes")
	w("OnAccessExcludeUname clamav")
	w("OnAccessExcludeRootUID yes")
	w("OnAccessMaxFileSize %dM", s.MaxFileMB)
	w("OnAccessMaxThreads 6")
	w("OnAccessCurlTimeout 60000")
	w("OnAccessRetryAttempts 1")
	w("OnAccessDenyOnError %s", yn(s.BlockOnError))
	return b.String()
}

// renderUnit builds the systemd unit of the plugin's clamd. It runs as the
// clamav user with exactly one capability (read every file) on a read-only
// view of the system, so a parser bug in the scanner cannot change files.
func renderUnit(p hostPaths) string {
	return `[Unit]
Description=ClamAV daemon for SimpleNAS (on-access protection and scans)
Documentation=man:clamd(8) man:clamd.conf(5)
After=local-fs.target
Conflicts=clamav-daemon.service clamav-daemon.socket
ConditionPathExistsGlob=` + p.DBDir + `/main.{c[vl]d,inc}
ConditionPathExistsGlob=` + p.DBDir + `/daily.{c[vl]d,inc}

[Service]
ExecStart=` + p.ClamdBin + ` --foreground=true --config-file=` + p.ClamdConf + `
ExecReload=/bin/kill -USR2 $MAINPID
User=clamav
Group=clamav
RuntimeDirectory=clamav
RuntimeDirectoryMode=0755
Restart=on-failure
RestartSec=15
TimeoutStartSec=420
Nice=5
AmbientCapabilities=CAP_DAC_READ_SEARCH
CapabilityBoundingSet=CAP_DAC_READ_SEARCH
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=` + filepath.Dir(p.ClamdLog) + `
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_UNIX
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
SystemCallArchitectures=native

[Install]
WantedBy=multi-user.target
`
}

// Markers around the plugin's rules in the AppArmor local override.
const (
	aaBegin = "# BEGIN simplenas-clamav (managed by the SimpleNAS ClamAV plugin, do not edit)"
	aaEnd   = "# END simplenas-clamav"
)

// aaPath quotes a path for an AppArmor rule and escapes glob characters;
// glob (already in AppArmor syntax, e.g. "**") is appended unescaped.
func aaPath(path, glob string) string {
	var b strings.Builder
	for _, r := range path {
		if strings.ContainsRune(`\*?[]{}^"`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return `"` + b.String() + glob + `"`
}

// scanRoots merges the fixed roots with share paths and mount points and
// drops paths that another root already covers.
func scanRoots(extra []string) []string {
	set := map[string]bool{}
	for _, r := range append(append([]string(nil), fixedRoots...), extra...) {
		r = filepath.Clean(r)
		if r == "" || r == "/" || r == "." || !filepath.IsAbs(r) || strings.ContainsAny(r, "\x00\n\r") {
			continue
		}
		set[r] = true
	}
	var out []string
	for r := range set {
		covered := false
		for o := range set {
			if o != r && strings.HasPrefix(r, o+"/") {
				covered = true
			}
		}
		if !covered {
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}

// renderAppArmorBlock builds the plugin's rules for the distribution's
// clamd profile: the capability the unit grants, the plugin's config file
// and read access to everything that may be scanned.
func renderAppArmorBlock(p hostPaths, roots []string) string {
	var b strings.Builder
	b.WriteString(aaBegin + "\n")
	b.WriteString("capability dac_read_search,\n")
	fmt.Fprintf(&b, "%s r,\n", aaPath(p.ClamdConf, ""))
	fmt.Fprintf(&b, "%s rw,\n", aaPath(filepath.Dir(p.Socket)+"/", ""))
	fmt.Fprintf(&b, "%s rw,\n", aaPath(p.Socket, ""))
	for _, r := range roots {
		fmt.Fprintf(&b, "%s r,\n", aaPath(r+"/", ""))
		fmt.Fprintf(&b, "%s r,\n", aaPath(r+"/", "**"))
	}
	b.WriteString(aaEnd + "\n")
	return b.String()
}

// mergeManagedBlock replaces the plugin's block in an AppArmor local file
// (or appends it) and keeps everything else. An empty block removes it.
func mergeManagedBlock(existing, block string) string {
	start := strings.Index(existing, aaBegin)
	if start >= 0 {
		end := strings.Index(existing[start:], aaEnd)
		if end >= 0 {
			rest := existing[start+end+len(aaEnd):]
			rest = strings.TrimPrefix(rest, "\n")
			existing = existing[:start] + rest
		} else {
			existing = existing[:start]
		}
	}
	if block == "" {
		return existing
	}
	if existing != "" && !strings.HasSuffix(existing, "\n") {
		existing += "\n"
	}
	return existing + block
}

// memTotalMB reads MemTotal from /proc/meminfo (0 when unknown).
func memTotalMB(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			f := strings.Fields(line)
			if len(f) >= 2 {
				kb, _ := strconv.Atoi(f[1])
				return kb / 1024
			}
		}
	}
	return 0
}

// mountPointOf returns the mount point that contains path (longest match
// in /proc/self/mountinfo), "/" when unknown.
func mountPointOf(mountinfo []byte, path string) string {
	best := "/"
	for _, line := range strings.Split(string(mountinfo), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		mp := unescapeMount(f[4])
		if mp == "/" {
			continue
		}
		if (path == mp || strings.HasPrefix(path, mp+"/")) && len(mp) > len(best) {
			best = mp
		}
	}
	return best
}

// unescapeMount decodes the octal escapes of mountinfo (\040 for a blank).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// deviceOf returns the device id of the filesystem holding path.
func deviceOf(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Dev), nil
}

// ----- host state

// dbPresent reports whether the signature database has been downloaded.
func (p *plugin) dbPresent() bool {
	for _, base := range []string{"main", "daily"} {
		found := false
		for _, ext := range []string{".cvd", ".cld", ".inc"} {
			if _, err := os.Stat(filepath.Join(p.paths.DBDir, base+ext)); err == nil {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// vfsModulePresent reports whether Samba's virusfilter module is installed.
// Without it a share that names the module refuses every connection, so
// the share hook stays silent then.
func (p *plugin) vfsModulePresent() bool {
	m, _ := filepath.Glob(p.paths.VFSModuleGlob)
	return len(m) > 0
}

// knownRoots are the paths clamd may read: fixed roots, shares and mounts.
func (p *plugin) knownRoots(ctx context.Context) []string {
	var extra []string
	if shares, err := p.host.Shares(ctx); err == nil {
		for _, s := range shares {
			extra = append(extra, s.Path)
		}
	}
	if mounts, err := p.host.Mounts(ctx); err == nil {
		for _, m := range mounts {
			extra = append(extra, m.MountPoint)
		}
	}
	return scanRoots(extra)
}

// writeIfChanged writes content when the file differs; it reports a change.
func writeIfChanged(path, content string, mode os.FileMode) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && string(old) == content {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), mode); err != nil {
		return false, err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, path)
}

// applyConfig writes clamd's configuration and the AppArmor rules, restarts
// clamd when restart is set and the configuration changed, and brings the
// on-access scanner in line with engine and shares. It reports whether the
// clamd configuration changed.
func (p *plugin) applyConfig(ctx context.Context, logf pluginsdk.Logf, restart bool) (bool, error) {
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	s := p.currentSettings()
	// reloading into a second copy needs twice the memory for a moment
	concurrent := memTotalMB(p.paths.MemInfo) >= 7000
	major, minor := p.toolVersion(ctx, p.paths.ClamdBin)
	switches := major > 1 || (major == 1 && minor >= 5)
	confChanged, err := writeIfChanged(p.paths.ClamdConf, renderClamdConf(p.paths, s, concurrent, switches), 0o644)
	if err != nil {
		return false, fmt.Errorf("write %s: %w", p.paths.ClamdConf, err)
	}
	if confChanged {
		logf("wrote %s", p.paths.ClamdConf)
	}
	if _, err := os.Stat(p.paths.AAProfile); err == nil {
		existing, _ := os.ReadFile(p.paths.AALocal)
		merged := mergeManagedBlock(string(existing), renderAppArmorBlock(p.paths, p.knownRoots(ctx)))
		changed, err := writeIfChanged(p.paths.AALocal, merged, 0o644)
		if err != nil {
			return confChanged, fmt.Errorf("write %s: %w", p.paths.AALocal, err)
		}
		if changed {
			logf("updated AppArmor rules in %s", p.paths.AALocal)
			if err := p.reloadAppArmor(ctx, logf); err != nil {
				logf("warning: AppArmor profile not reloaded: %v", err)
			}
		}
	}
	if confChanged && restart {
		if err := p.host.UnitAction(ctx, unitName, "restart"); err != nil {
			return confChanged, fmt.Errorf("restart clamd: %w", err)
		}
		logf("restarted %s", unitName)
		p.forgetStatus()
	}
	if restart {
		// clamonacc reads the same file and its unit follows clamd's restarts
		if err := p.syncOnAccess(ctx, logf, confChanged); err != nil {
			return confChanged, fmt.Errorf("on-access scanner: %w", err)
		}
	}
	return confChanged, nil
}

func (p *plugin) reloadAppArmor(ctx context.Context, logf pluginsdk.Logf) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var out []string
	err := p.run(ctx, func(l string) { out = append(out, l) }, "apparmor_parser", "-r", "-T", "-W", p.paths.AAProfile)
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.Join(out, " "))
	}
	return nil
}

// ----- lifecycle

func (p *plugin) Install(ctx context.Context, logf pluginsdk.Logf) error {
	for _, d := range []string{p.env.DataDir, p.paths.Quarantine} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	_ = os.Chmod(p.paths.Quarantine, 0o700)

	logf("installing ClamAV through the core")
	res, err := p.host.InstallPackages(ctx, "clamav-daemon", "clamav-freshclam")
	if err != nil {
		return fmt.Errorf("install ClamAV: %w", err)
	}
	logf("packages installed: %v, already present: %v", res.Installed, res.Already)
	if _, err := os.Stat(p.paths.ClamdBin); err != nil {
		return fmt.Errorf("%s is missing after the installation", p.paths.ClamdBin)
	}
	if !p.vfsModulePresent() {
		if res, err := p.host.InstallPackages(ctx, "samba-vfs-modules"); err == nil {
			logf("samba-vfs-modules: installed %v, already present %v", res.Installed, res.Already)
		}
		if !p.vfsModulePresent() {
			logf("warning: Samba module virusfilter not found; on-access protection stays off")
		}
	}

	// The plugin runs its own clamd and schedules freshclam itself.
	for _, u := range stockUnits {
		for _, action := range []string{"stop", "disable"} {
			_ = p.host.UnitAction(ctx, u, action)
		}
	}
	logf("distribution units switched off: %s", strings.Join(stockUnits, ", "))

	if _, err := p.applyConfig(ctx, logf, false); err != nil {
		return err
	}

	if !p.dbPresent() {
		logf("downloading the virus signatures (first run, this takes a few minutes)")
		fctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
		err := p.run(fctx, func(l string) {
			if strings.TrimSpace(l) != "" {
				logf("freshclam: %s", l)
			}
		}, p.paths.FreshclamBin, "--stdout")
		cancel()
		if err != nil {
			logf("warning: signature download failed (%v); run the task “Update virus signatures” once the NAS is online", err)
		}
	}

	if err := p.host.WriteUnit(ctx, unitName, renderUnit(p.paths)); err != nil {
		return fmt.Errorf("write %s: %w", unitName, err)
	}
	if err := p.host.WriteUnit(ctx, onaccUnit, renderOnaccUnit(p.paths)); err != nil {
		return fmt.Errorf("write %s: %w", onaccUnit, err)
	}
	if err := p.host.UnitAction(ctx, unitName, "enable"); err != nil {
		return fmt.Errorf("enable %s: %w", unitName, err)
	}
	if err := p.host.UnitAction(ctx, unitName, "restart"); err != nil {
		return fmt.Errorf("start %s: %w", unitName, err)
	}
	if p.dbPresent() {
		logf("waiting for clamd to load the signatures")
		if p.waitForClamd(ctx, p.clamdWait) {
			info := p.clamdStatus(ctx)
			logf("clamd %s is running, signatures %d", info.Engine, info.DBVersion)
		} else {
			logf("warning: clamd does not answer yet (journalctl -u %s)", unitName)
		}
	}

	if !p.state.Get().DefaultSchedules {
		p.createDefaultSchedules(ctx, logf)
		_ = p.state.Update(func(s *state) { s.DefaultSchedules = true })
	}
	if err := p.state.Update(func(s *state) { s.Installed = true }); err != nil {
		return err
	}
	major, minor := p.toolVersion(ctx, p.paths.SmbdBin)
	logf("on-access engine: %s (Samba %d.%d, virusfilter module present: %v)", p.engine(ctx), major, minor, p.vfsModulePresent())
	if err := p.syncOnAccess(ctx, logf, true); err != nil {
		logf("warning: on-access scanner: %v", err)
	}
	logf("clamav plugin %s installed", Version)
	return nil
}

// createDefaultSchedules adds the signature update (every three hours) and
// a weekly scan of all shares, unless schedules of these kinds exist.
func (p *plugin) createDefaultSchedules(ctx context.Context, logf pluginsdk.Logf) {
	existing := map[string]bool{}
	if list, err := p.host.Schedules(ctx); err == nil {
		for _, s := range list {
			existing[s.Kind] = true
		}
	}
	defaults := []pluginapi.ScheduleRequest{
		{Name: p.tr("ClamAV: Virensignaturen aktualisieren", "ClamAV: update virus signatures"), Kind: jobUpdate, Cron: "23 */3 * * *", TimeoutMinutes: 30},
		{Name: p.tr("ClamAV: alle Freigaben prüfen", "ClamAV: scan all shares"), Kind: jobScan, Cron: "30 2 * * 0", TimeoutMinutes: 720},
	}
	for _, d := range defaults {
		if existing[d.Kind] {
			continue
		}
		if _, err := p.host.CreateSchedule(ctx, d); err != nil {
			logf("warning: schedule %q not created: %v", d.Name, err)
			continue
		}
		logf("schedule created: %s (%s)", d.Name, d.Cron)
	}
}

func (p *plugin) Uninstall(ctx context.Context, purge bool, logf pluginsdk.Logf) error {
	p.ops.CancelAll()
	_ = p.host.UnitAction(ctx, onaccUnit, "stop")
	_ = p.host.UnitAction(ctx, unitName, "stop")
	for _, f := range []string{p.paths.ClamdConf, p.paths.WatchList, p.paths.SysctlFile} {
		_ = os.Remove(f)
	}
	if existing, err := os.ReadFile(p.paths.AALocal); err == nil && strings.Contains(string(existing), aaBegin) {
		if _, err := writeIfChanged(p.paths.AALocal, mergeManagedBlock(string(existing), ""), 0o644); err == nil {
			if _, err := os.Stat(p.paths.AAProfile); err == nil {
				if err := p.reloadAppArmor(ctx, logf); err != nil {
					logf("warning: AppArmor profile not reloaded: %v", err)
				}
			}
			logf("AppArmor rules removed")
		}
	}
	if purge {
		for _, store := range p.quar.Stores(ctx, p) {
			if err := os.RemoveAll(store); err == nil {
				logf("quarantine removed: %s", store)
			}
		}
		for _, pattern := range []string{p.paths.ClamdLog + "*", p.paths.OnaccLog + "*"} {
			logs, _ := filepath.Glob(pattern)
			for _, l := range logs {
				_ = os.Remove(l)
			}
		}
	} else {
		logf("quarantined files and the ClamAV packages stay; the distribution's ClamAV units remain switched off")
	}
	// the core removes the plugin's schedules with it, so a later install
	// starts from scratch and offers the default schedules again
	_ = p.state.Update(func(s *state) { *s = state{} })
	logf("clamav plugin uninstalled (purge=%v)", purge)
	return nil
}

// ----- share hook

// ShareConfig returns the smb.conf lines that put vfs_virusfilter in front
// of a share. It answers only for the Samba engine and only once the
// scanner is set up, so a share never names a module or socket that does
// not exist. Samba just denies access to an infected file; the plugin sees
// the detection in clamd's log and applies the share's action (quarantine,
// delete) itself, the same way as with the fanotify engine.
func (p *plugin) ShareConfig(ctx context.Context, share pluginapi.ShareInfo, options map[string]any) ([]string, error) {
	if options["on_access"] != true || !p.state.Get().Installed || !p.vfsModulePresent() || p.engine(ctx) != engineSamba {
		return nil, nil
	}
	s := p.currentSettings()
	yn := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	scanOnClose := true
	if v, ok := options["scan_on_close"].(bool); ok {
		scanOnClose = v
	}
	return []string{
		"vfs objects = virusfilter",
		"virusfilter:scanner = clamav",
		"virusfilter:socket path = " + p.paths.Socket,
		"virusfilter:connect timeout = 10000",
		"virusfilter:io timeout = 120000",
		"virusfilter:scan on open = yes",
		"virusfilter:scan on close = " + yn(scanOnClose),
		fmt.Sprintf("virusfilter:max file size = %d", int64(s.MaxFileMB)*1024*1024),
		"virusfilter:cache entry limit = 1000",
		"virusfilter:cache time limit = 30",
		"virusfilter:block access on error = " + yn(s.BlockOnError),
		"virusfilter:infected file action = nothing",
		"virusfilter:infected file errno on open = EACCES",
		"virusfilter:infected file errno on close = EACCES",
	}, nil
}

// errNotFound marks a missing quarantine item or run.
var errNotFound = errors.New("not found")

// statFile is os.Stat (a seam for readability at call sites that only care
// about existence).
func statFile(path string) (os.FileInfo, error) { return os.Stat(path) }
