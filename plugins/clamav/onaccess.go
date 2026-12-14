package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// On-access protection has two engines:
//
//   - "samba": Samba's vfs_virusfilter asks clamd before a file is opened
//     over SMB. Samba 4.23 and 4.24 cannot reach any scanner (Samba bug
//     15969: the Unix socket is opened with the TCP protocol), so the
//     module silently lets every file through there.
//   - "fanotify": ClamAV's clamonacc asks clamd through the kernel's
//     fanotify permission events, for every access by a non-root user,
//     whatever the protocol.
//
// "auto" picks the Samba module where it is known to work and fanotify
// everywhere else. In both engines clamd scans by path and logs the
// detection; the plugin then applies the share's action to the file.
const (
	engineAuto     = "auto"
	engineSamba    = "samba"
	engineFanotify = "fanotify"
)

// onaccUnit is the clamonacc instance the plugin owns.
const onaccUnit = "simplenas-clamonacc.service"

// maxWatchDirs bounds the directory list handed to clamonacc.
const maxWatchDirs = 500000

var versionRe = regexp.MustCompile(`(\d+)\.(\d+)`)

// output runs a host command and returns its combined output.
func (p *plugin) output(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var lines []string
	err := p.run(ctx, func(l string) { lines = append(lines, l) }, name, args...)
	return strings.TrimSpace(strings.Join(lines, "\n")), err
}

// toolVersion returns major and minor of "smbd --version" or
// "clamd --version" (0, 0 when unknown), cached for the process lifetime.
func (p *plugin) toolVersion(ctx context.Context, bin string) (int, int) {
	p.mu.Lock()
	if v, ok := p.versions[bin]; ok {
		p.mu.Unlock()
		return v[0], v[1]
	}
	p.mu.Unlock()
	var v [2]int
	if out, err := p.output(ctx, bin, "--version"); err == nil {
		if m := versionRe.FindStringSubmatch(out); m != nil {
			v[0], _ = strconv.Atoi(m[1])
			v[1], _ = strconv.Atoi(m[2])
		}
	}
	if v[0] > 0 {
		p.mu.Lock()
		p.versions[bin] = v
		p.mu.Unlock()
	}
	return v[0], v[1]
}

// sambaModuleWorks reports whether vfs_virusfilter can reach clamd: the
// module must be installed and Samba older than 4.23. Newer versions are
// treated as broken until a fixed release is known; an unknown version
// counts as broken too, because the failure mode is silent.
func (p *plugin) sambaModuleWorks(ctx context.Context) bool {
	if !p.vfsModulePresent() {
		return false
	}
	major, minor := p.toolVersion(ctx, p.paths.SmbdBin)
	return major > 0 && (major < 4 || (major == 4 && minor < 23))
}

// engine resolves the setting to the engine in use.
func (p *plugin) engine(ctx context.Context) string {
	switch s := p.currentSettings().Engine; s {
	case engineSamba, engineFanotify:
		return s
	}
	if p.sambaModuleWorks(ctx) {
		return engineSamba
	}
	return engineFanotify
}

// renderOnaccUnit builds the unit of the plugin's clamonacc. It needs root
// for fanotify; it never reads file contents itself (clamd does), so it is
// confined to the capabilities fanotify asks for and a read-only system.
func renderOnaccUnit(p hostPaths) string {
	return `[Unit]
Description=ClamAV on-access scanner for SimpleNAS (fanotify)
Documentation=man:clamonacc(8)
After=` + unitName + `
PartOf=` + unitName + `

[Service]
ExecStart=` + p.ClamonaccBin + ` --foreground --wait --ping 90:2 --config-file=` + p.ClamdConf + ` --log=` + p.OnaccLog + ` --watch-list=` + p.WatchList + `
Restart=on-failure
RestartSec=15
TimeoutStopSec=10
LimitNOFILE=65536
CapabilityBoundingSet=CAP_SYS_ADMIN CAP_DAC_READ_SEARCH CAP_DAC_OVERRIDE
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=` + filepath.Dir(p.OnaccLog) + `
RestrictAddressFamilies=AF_UNIX
LockPersonality=yes
RestrictRealtime=yes
SystemCallArchitectures=native

[Install]
WantedBy=multi-user.target
`
}

// walkDirs lists every directory below roots (roots included) and the
// inode numbers of these directories. clamonacc 1.5 marks only the listed
// directories themselves, so the list has to be complete. Symlinks are not
// followed and quarantine directories are left out.
func walkDirs(roots []string, limit int) (dirs []string, inodes map[uint64]bool, truncated bool) {
	inodes = map[uint64]bool{}
	seen := map[string]bool{}
	for _, root := range roots {
		root = filepath.Clean(root)
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if !d.IsDir() {
				return nil
			}
			if d.Name() == quarantineDirName || strings.ContainsAny(path, "\n\r") {
				return fs.SkipDir
			}
			if seen[path] {
				return fs.SkipDir
			}
			if len(dirs) >= limit {
				truncated = true
				return fs.SkipAll
			}
			seen[path] = true
			dirs = append(dirs, path)
			if info, err := d.Info(); err == nil {
				if st, ok := info.Sys().(*syscall.Stat_t); ok {
					inodes[uint64(st.Ino)] = true
				}
			}
			return nil
		})
	}
	sort.Strings(dirs)
	return dirs, inodes, truncated
}

// fanotifyMarks reads the inode numbers a process holds fanotify marks on
// from /proc/<pid>/fdinfo ("fanotify ino:23278 sdev:b300002 …").
func fanotifyMarks(procDir string, pid int) (map[uint64]bool, error) {
	dir := filepath.Join(procDir, strconv.Itoa(pid), "fdinfo")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	marks := map[uint64]bool{}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil || !strings.Contains(string(data), "fanotify ") {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(line, "fanotify ino:") {
				continue
			}
			field := strings.Fields(strings.TrimPrefix(line, "fanotify ino:"))
			if len(field) == 0 {
				continue
			}
			if ino, err := strconv.ParseUint(field[0], 16, 64); err == nil {
				marks[ino] = true
			}
		}
	}
	return marks, nil
}

// unitActive asks systemd whether a unit runs.
func (p *plugin) unitActive(ctx context.Context, unit string) bool {
	out, _ := p.output(ctx, "systemctl", "is-active", unit)
	return strings.TrimSpace(out) == "active"
}

// unitPID returns the main PID of a unit (0 when it is not running).
func (p *plugin) unitPID(ctx context.Context, unit string) int {
	out, err := p.output(ctx, "systemctl", "show", "-p", "MainPID", "--value", unit)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(out))
	return pid
}

// protectedPaths returns the paths of the shares with on-access protection.
func protectedPaths(shares []pluginapi.ShareInfo) []string {
	var out []string
	for _, s := range onAccessShares(shares) {
		if s.Path != "" {
			out = append(out, filepath.Clean(s.Path))
		}
	}
	sort.Strings(out)
	return out
}

// ensureInotifyLimit raises fs.inotify.max_user_watches when the directory
// list needs more watches than the kernel allows (clamonacc follows new
// directories with one inotify watch per directory).
func (p *plugin) ensureInotifyLimit(ctx context.Context, dirs int, logf pluginsdk.Logf) {
	data, err := os.ReadFile(p.paths.InotifyMax)
	if err != nil {
		return
	}
	current, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	need := dirs + dirs/4 + 4096
	if current == 0 || need <= current {
		return
	}
	want := need * 2
	if want < 524288 {
		want = 524288
	}
	content := fmt.Sprintf("# Managed by the SimpleNAS ClamAV plugin: on-access protection watches every\n# directory of the protected shares.\nfs.inotify.max_user_watches = %d\n", want)
	if _, err := writeIfChanged(p.paths.SysctlFile, content, 0o644); err != nil {
		logf("warning: %s not written: %v", p.paths.SysctlFile, err)
		return
	}
	if out, err := p.output(ctx, "sysctl", "-p", p.paths.SysctlFile); err != nil {
		logf("warning: sysctl not applied: %v %s", err, out)
		return
	}
	logf("raised fs.inotify.max_user_watches from %d to %d for %d directories", current, want, dirs)
}

// syncOnAccess brings clamonacc in line with the engine and the protected
// shares: it runs exactly when the fanotify engine is in use and at least
// one share is protected. With force (or when the set of shares changed)
// the directory list is rebuilt and clamonacc restarted.
func (p *plugin) syncOnAccess(ctx context.Context, logf pluginsdk.Logf, force bool) error {
	shares, err := p.host.Shares(ctx)
	if err != nil {
		return fmt.Errorf("list shares: %w", err)
	}
	roots := protectedPaths(shares)
	st := p.state.Get()
	want := p.engine(ctx) == engineFanotify && len(roots) > 0
	if !want {
		if st.OnAccessRoots != "" || p.unitActive(ctx, onaccUnit) {
			_ = p.host.UnitAction(ctx, onaccUnit, "stop")
			_ = p.host.UnitAction(ctx, onaccUnit, "disable")
			_ = os.Remove(p.paths.WatchList)
			_ = p.state.Update(func(s *state) {
				s.OnAccessRoots, s.AuditMisses, s.UnwatchedDirs, s.OnAccessDirs, s.OnAccessTruncated = "", 0, 0, 0, false
			})
			logf("on-access scanner stopped (engine %s, %d protected share(s))", p.engine(ctx), len(roots))
		}
		return nil
	}
	if _, err := os.Stat(p.paths.ClamonaccBin); err != nil {
		return fmt.Errorf("%s is missing", p.paths.ClamonaccBin)
	}
	key := strings.Join(roots, "\n")
	if !force && key == st.OnAccessRoots && p.unitActive(ctx, onaccUnit) {
		return nil
	}
	dirs, _, truncated := walkDirs(roots, maxWatchDirs)
	p.ensureInotifyLimit(ctx, len(dirs), logf)
	if _, err := writeIfChanged(p.paths.WatchList, strings.Join(dirs, "\n")+"\n", 0o644); err != nil {
		return fmt.Errorf("write %s: %w", p.paths.WatchList, err)
	}
	if err := p.host.UnitAction(ctx, onaccUnit, "enable"); err != nil {
		return fmt.Errorf("enable %s: %w", onaccUnit, err)
	}
	if err := p.host.UnitAction(ctx, onaccUnit, "restart"); err != nil {
		return fmt.Errorf("start %s: %w", onaccUnit, err)
	}
	_ = p.state.Update(func(s *state) { s.OnAccessRoots, s.OnAccessDirs, s.OnAccessTruncated = key, len(dirs), truncated })
	logf("on-access scanner (re)started: %d share(s), %d directories", len(roots), len(dirs))
	p.forgetStatus()
	return nil
}

// auditOnAccess checks that clamonacc holds a mark on every directory of
// the protected shares. Directories created through normal use are marked
// by clamonacc itself; a tree moved in from elsewhere is not, and neither
// is anything clamonacc failed to mark at start. Missing marks are fixed
// by rebuilding the list and restarting clamonacc. It returns the number of
// unmarked directories it found.
func (p *plugin) auditOnAccess(ctx context.Context, logf pluginsdk.Logf) int {
	st := p.state.Get()
	if st.OnAccessRoots == "" || p.engine(ctx) != engineFanotify {
		return 0
	}
	pid := p.unitPID(ctx, onaccUnit)
	if pid <= 0 {
		// not running although it should: start it again
		if err := p.syncOnAccess(ctx, logf, true); err != nil {
			logf("on-access scanner not started: %v", err)
		}
		return 0
	}
	marks, err := fanotifyMarks(p.paths.ProcDir, pid)
	if err != nil {
		return 0
	}
	dirs, inodes, _ := walkDirs(strings.Split(st.OnAccessRoots, "\n"), maxWatchDirs)
	missing := 0
	for ino := range inodes {
		if !marks[ino] {
			missing++
		}
	}
	if missing == 0 {
		if st.AuditMisses != 0 || st.UnwatchedDirs != 0 || st.OnAccessDirs != len(dirs) {
			_ = p.state.Update(func(s *state) { s.AuditMisses, s.UnwatchedDirs, s.OnAccessDirs = 0, 0, len(dirs) })
		}
		return 0
	}
	if st.AuditMisses >= 3 {
		// restarting did not help (inotify limit, unreadable directories):
		// keep running and let health report it
		_ = p.state.Update(func(s *state) { s.UnwatchedDirs = missing })
		return missing
	}
	logf("%d of %d directories are not watched by the on-access scanner; rebuilding its list", missing, len(dirs))
	_ = p.state.Update(func(s *state) { s.AuditMisses++; s.UnwatchedDirs = missing })
	if err := p.syncOnAccess(ctx, logf, true); err != nil {
		logf("on-access scanner not restarted: %v", err)
	}
	return missing
}
