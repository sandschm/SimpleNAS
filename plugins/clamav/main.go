// Command simplenas-plugin-clamav protects shares with ClamAV: on-access
// scanning per share (through Samba's vfs_virusfilter or, where that module
// cannot work, through the kernel's fanotify with clamonacc), scheduled and
// manual scans of shares and folders, signature updates with freshclam and
// a quarantine. It runs its own clamd instance (unit
// simplenas-clamd.service) as the unprivileged clamav user with read access
// to all files. Build and package it with `make plugin-clamav`.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// Version is injected at build time.
var Version = "0.2.0"

// pluginID is the manifest id; it determines all paths.
const pluginID = "clamav"

// Plugin-local job kinds (the core prefixes them with plugin.clamav.).
const (
	jobScan   = "scan"
	jobUpdate = "update"
)

// unitName is the clamd instance the plugin owns.
const unitName = "simplenas-clamd.service"

// stockUnits are the distribution's ClamAV units the plugin switches off:
// it runs its own clamd and schedules freshclam itself. Order matters (the
// socket would re-activate the daemon).
var stockUnits = []string{"clamav-daemon.socket", "clamav-daemon.service", "clamav-freshclam.service", "clamav-freshclam-once.timer", "clamav-clamonacc.service"}

func intp(i int) *int { return &i }

func txt(de, en string) pluginapi.Text { return pluginapi.Text{"de": de, "en": en} }

func opt(value, de, en string) pluginapi.Option {
	return pluginapi.Option{Value: value, Label: txt(de, en)}
}

func manifest() pluginapi.Manifest {
	return pluginapi.Manifest{
		ID:       pluginID,
		Name:     "ClamAV",
		Version:  Version,
		Protocol: pluginapi.Protocol,
		Exec:     "bin/simplenas-plugin-clamav",
		Description: txt(
			"Virenscanner: Zugriffsschutz je Freigabe, geplante Scans, automatische Signatur-Updates und Quarantäne.",
			"Antivirus: on-access protection per share, scheduled scans, automatic signature updates and a quarantine."),
		Homepage: "https://github.com/sandschm/SimpleNAS/tree/main/plugins/clamav",
		// newer than the 0.3.0 release: later cores wait for a long install hook
		// instead of rolling the update back, and re-render shares after a
		// settings change
		Requires: pluginapi.Requirements{Core: ">0.3.0", Arch: []string{"arm64", "amd64"}, MinMemoryMB: 3072, Commands: []string{"systemctl"},
			Units: stockUnits},
		Nav: &pluginapi.Nav{Label: txt("Virenscanner", "Antivirus"), Icon: "shield-check"},
		UI:  pluginapi.UI{Mode: "iframe", Entry: "ui/index.html", Dashboard: true},
		Settings: []pluginapi.Field{
			{Key: "on_access_engine", Type: pluginapi.FieldSelect, Default: engineAuto, Label: txt("Technik des Zugriffsschutzes", "On-access engine"),
				Options: []pluginapi.Option{
					opt(engineAuto, "Automatisch", "Automatic"),
					opt(engineSamba, "Samba-Modul (vfs_virusfilter, nur SMB)", "Samba module (vfs_virusfilter, SMB only)"),
					opt(engineFanotify, "Kernel (fanotify/clamonacc, alle Zugriffe)", "Kernel (fanotify/clamonacc, every access)")},
				Help: txt("Automatisch nimmt das Samba-Modul, wo es funktioniert (Samba vor 4.23), sonst die Kernel-Überwachung: Samba 4.23/4.24 kann wegen eines Fehlers keinen Scanner erreichen.", "Automatic uses the Samba module where it works (Samba before 4.23) and kernel monitoring otherwise: Samba 4.23/4.24 cannot reach a scanner because of a bug.")},
			{Key: "scan_action", Type: pluginapi.FieldSelect, Default: "quarantine", Label: txt("Funde bei geplanten Scans", "Findings of scheduled scans"),
				Options: []pluginapi.Option{opt("quarantine", "In Quarantäne verschieben", "Move to quarantine"), opt("report", "Nur melden", "Report only")},
				Help:    txt("Gilt für geplante und manuelle Scans. Der Zugriffsschutz wird je Freigabe eingestellt.", "Applies to scheduled and manual scans. On-access protection is configured per share.")},
			{Key: "max_file_mb", Type: pluginapi.FieldInt, Default: 100, Min: intp(1), Max: intp(2000), Label: txt("Maximale Dateigröße (MB)", "Maximum file size (MB)"),
				Help: txt("Größere Dateien werden nicht geprüft (ClamAV-Grenze: 2000 MB).", "Larger files are not scanned (ClamAV limit: 2000 MB).")},
			{Key: "scan_archives", Type: pluginapi.FieldBool, Default: true, Label: txt("Archive entpacken und prüfen", "Unpack and scan archives")},
			{Key: "detect_pua", Type: pluginapi.FieldBool, Default: false, Label: txt("Potenziell unerwünschte Programme melden", "Detect potentially unwanted applications"),
				Help: txt("Erhöht die Zahl der Fehlalarme (Packer, Fernwartungs-Tools, Keygens).", "Increases false positives (packers, remote admin tools, keygens).")},
			{Key: "exclude", Type: pluginapi.FieldText, Default: "", Label: txt("Ausnahmen", "Exclusions"),
				Help: txt("Ein Ordner (absoluter Pfad) oder ein regulärer Ausdruck je Zeile; passende Dateien prüft weder der Zugriffsschutz noch ein Scan.", "One folder (absolute path) or one regular expression per line; matching files are skipped by on-access protection and scans.")},
			{Key: "block_on_error", Type: pluginapi.FieldBool, Default: false, Label: txt("Zugriff sperren, wenn der Scanner nicht antwortet", "Block access when the scanner does not answer"),
				Help: txt("Aus: Dateien bleiben erreichbar, solange clamd neu lädt oder steht. An: Freigaben mit Zugriffsschutz liefern dann Fehler.", "Off: files stay accessible while clamd reloads or is down. On: protected shares return errors then.")},
			{Key: "max_db_age_days", Type: pluginapi.FieldInt, Default: 3, Min: intp(1), Max: intp(30), Label: txt("Warnen, wenn Signaturen älter sind als (Tage)", "Warn when signatures are older than (days)")},
			{Key: "keep_runs", Type: pluginapi.FieldInt, Default: 30, Min: intp(5), Max: intp(200), Label: txt("Aufbewahrte Läufe", "Runs kept")},
		},
		ShareOptions: []pluginapi.Field{
			{Key: "on_access", Type: pluginapi.FieldBool, Default: false, Label: txt("Beim Zugriff auf Viren prüfen", "Scan for viruses on access"),
				Help: txt("Jede Datei wird beim Öffnen von ClamAV geprüft; infizierte Dateien lassen sich nicht öffnen.", "Every file is checked by ClamAV when it is opened; infected files cannot be opened.")},
			{Key: "scan_on_close", Type: pluginapi.FieldBool, Default: true, Label: txt("Auch nach dem Schreiben prüfen", "Also scan after writing"),
				Help: txt("Nur mit dem Samba-Modul: prüft geänderte Dateien beim Schließen. Die Kernel-Überwachung prüft einen Upload beim ersten Öffnen.", "Samba module only: checks changed files on close. Kernel monitoring checks an upload when it is first opened.")},
			{Key: "infected_action", Type: pluginapi.FieldSelect, Default: "quarantine", Label: txt("Infizierte Datei", "Infected file"),
				Options: []pluginapi.Option{opt("quarantine", "In Quarantäne verschieben", "Move to quarantine"), opt("delete", "Löschen", "Delete"), opt("nothing", "Nur sperren (Datei bleibt liegen)", "Block only (file stays)")}},
		},
		Jobs: []pluginapi.Job{
			{Kind: jobScan, Label: txt("Virenscan", "Virus scan"),
				Description: txt("Prüft eine Freigabe oder einen Ordner mit ClamAV. Ohne Angabe werden alle aktivierten Freigaben geprüft.", "Scans a share or a folder with ClamAV. Without a target all enabled shares are scanned."),
				Params: []pluginapi.Field{
					{Key: "share", Type: pluginapi.FieldShare, Label: txt("Freigabe", "Share"), Help: txt("Leer = alle Freigaben.", "Empty = all shares.")},
					{Key: "path", Type: pluginapi.FieldPath, Label: txt("Ordner", "Folder"), Help: txt("Optional: stattdessen diesen Ordner prüfen, z. B. /srv/homes.", "Optional: scan this folder instead, e.g. /srv/homes.")},
				}},
			{Kind: jobUpdate, Label: txt("Virensignaturen aktualisieren", "Update virus signatures"),
				Description: txt("Lädt neue Signaturen mit freshclam und lässt clamd sie nachladen.", "Downloads new signatures with freshclam and makes clamd reload them.")},
		},
		Events: []string{pluginapi.EventShareChanged, pluginapi.EventMountChanged},
	}
}

// hostAPI is the part of the core API the plugin uses (pluginsdk.Host
// satisfies it; tests use a fake).
type hostAPI interface {
	Shares(ctx context.Context) ([]pluginapi.ShareInfo, error)
	Mounts(ctx context.Context) ([]pluginapi.MountInfo, error)
	InstallPackages(ctx context.Context, pkgs ...string) (*pluginapi.PackagesResponse, error)
	WriteUnit(ctx context.Context, name, content string) error
	UnitAction(ctx context.Context, name, action string) error
	Schedules(ctx context.Context) ([]pluginapi.ScheduleInfo, error)
	CreateSchedule(ctx context.Context, req pluginapi.ScheduleRequest) (*pluginapi.ScheduleInfo, error)
}

// settings are the manifest settings in Go form.
type settings struct {
	Engine       string
	ScanAction   string
	MaxFileMB    int
	ScanArchives bool
	DetectPUA    bool
	Exclude      string
	BlockOnError bool
	MaxDBAgeDays int
	KeepRuns     int
}

func defaultSettings() settings {
	return settings{Engine: engineAuto, ScanAction: "quarantine", MaxFileMB: 100, ScanArchives: true, MaxDBAgeDays: 3, KeepRuns: 30}
}

// settingsFrom converts the validated settings map the core pushes
// (numbers arrive as float64) into settings; missing keys keep defaults.
func settingsFrom(m map[string]any) settings {
	s := defaultSettings()
	if v, ok := m["on_access_engine"].(string); ok && v != "" {
		s.Engine = v
	}
	if v, ok := m["scan_action"].(string); ok && v != "" {
		s.ScanAction = v
	}
	if v, ok := asInt(m["max_file_mb"]); ok && v > 0 {
		s.MaxFileMB = v
	}
	if v, ok := m["scan_archives"].(bool); ok {
		s.ScanArchives = v
	}
	if v, ok := m["detect_pua"].(bool); ok {
		s.DetectPUA = v
	}
	if v, ok := m["exclude"].(string); ok {
		s.Exclude = v
	}
	if v, ok := m["block_on_error"].(bool); ok {
		s.BlockOnError = v
	}
	if v, ok := asInt(m["max_db_age_days"]); ok && v > 0 {
		s.MaxDBAgeDays = v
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
	paths   hostPaths
	run     cmdRunner
	clamd   *clamdClient
	locale  string
	started time.Time
	// clamdWait bounds waiting for clamd to load the signatures after a start.
	clamdWait time.Duration

	state *stateStore
	det   *detStore
	quar  *quarantine
	ops   *ops
	tail  *logTail

	mu       sync.Mutex
	settings settings
	versions map[string][2]int // major, minor of host tools by binary

	applyMu   sync.Mutex // serialises applyConfig and the on-access audit
	collectMu sync.Mutex // serialises reading clamd's log

	statusMu   sync.Mutex
	statusAt   time.Time
	statusInfo clamdInfo
	sharesAt   time.Time
	shares     []pluginapi.ShareInfo
}

func newPlugin(env pluginsdk.Env, host hostAPI, paths hostPaths, run cmdRunner) *plugin {
	p := &plugin{env: env, host: host, paths: paths, run: run, locale: env.Locale, started: time.Now(), settings: defaultSettings(), clamdWait: 4 * time.Minute, versions: map[string][2]int{}}
	if p.locale != "de" {
		p.locale = "en"
	}
	p.clamd = &clamdClient{socket: paths.Socket}
	p.state = newStateStore(filepath.Join(env.DataDir, "state.json"))
	p.det = newDetStore(filepath.Join(env.DataDir, "detections.json"), 500)
	p.quar = newQuarantine(paths)
	p.ops = newOps(p)
	p.tail = &logTail{path: paths.ClamdLog}
	return p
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

// ApplySettings validates the exclusions, stores the settings and brings
// clamd's configuration in line in the background (the core pushes the
// settings after every handshake, before the install hook on first start).
func (p *plugin) ApplySettings(ctx context.Context, m map[string]any) error {
	s := settingsFrom(m)
	if _, err := excludeRegexes(s.Exclude); err != nil {
		return &pluginapi.FieldError{Field: "exclude", Msg: err.Error()}
	}
	p.mu.Lock()
	p.settings = s
	p.mu.Unlock()
	if p.state.Get().Installed {
		go func() {
			if _, err := p.applyConfig(context.Background(), func(f string, a ...any) { log.Printf(f, a...) }, true); err != nil {
				log.Printf("apply configuration: %v", err)
			}
		}()
	}
	return nil
}

// HandleEvent reacts to share and mount changes: the AppArmor rules list
// the paths clamd may read, and the cached share list is stale.
func (p *plugin) HandleEvent(ctx context.Context, ev pluginapi.Event) error {
	p.statusMu.Lock()
	p.sharesAt = time.Time{}
	p.statusMu.Unlock()
	if p.state.Get().Installed {
		go func() {
			if _, err := p.applyConfig(context.Background(), func(f string, a ...any) { log.Printf(f, a...) }, true); err != nil {
				log.Printf("apply configuration after %s: %v", ev.Type, err)
			}
		}()
	}
	return nil
}

// cachedShares returns the shares with this plugin's options, cached for a
// few seconds (health and the log tailer ask often).
func (p *plugin) cachedShares(ctx context.Context) []pluginapi.ShareInfo {
	p.statusMu.Lock()
	if time.Since(p.sharesAt) < 15*time.Second {
		defer p.statusMu.Unlock()
		return p.shares
	}
	p.statusMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	list, err := p.host.Shares(ctx)
	p.statusMu.Lock()
	defer p.statusMu.Unlock()
	if err == nil {
		p.shares = list
		p.sharesAt = time.Now()
	}
	return p.shares
}

// onAccessShares lists the shares with on-access protection switched on.
func onAccessShares(shares []pluginapi.ShareInfo) []pluginapi.ShareInfo {
	var out []pluginapi.ShareInfo
	for _, s := range shares {
		if s.Enabled && s.SMB && s.Options["on_access"] == true {
			out = append(out, s)
		}
	}
	return out
}

// shareForPath finds the share whose path contains path (longest match).
func shareForPath(shares []pluginapi.ShareInfo, path string) *pluginapi.ShareInfo {
	var best *pluginapi.ShareInfo
	for i := range shares {
		sp := filepath.Clean(shares[i].Path)
		if sp == "" || sp == "/" {
			continue
		}
		if path == sp || strings.HasPrefix(path, sp+"/") {
			if best == nil || len(sp) > len(filepath.Clean(best.Path)) {
				best = &shares[i]
			}
		}
	}
	return best
}

// onAccessStatus describes whether on-access protection really works.
type onAccessStatus struct {
	Engine        string `json:"engine"`         // samba | fanotify
	EngineSetting string `json:"engine_setting"` // auto | samba | fanotify
	Samba         string `json:"samba_version,omitempty"`
	Protected     int    `json:"protected_shares"`
	Working       bool   `json:"working"`
	Problem       string `json:"problem,omitempty"`
	Dirs          int    `json:"watched_dirs,omitempty"`
	Unwatched     int    `json:"unwatched_dirs,omitempty"`
}

// onAccess evaluates the on-access protection: engine in use, number of
// protected shares and what keeps it from working, if anything.
func (p *plugin) onAccess(ctx context.Context, clamdRunning bool) onAccessStatus {
	st := p.state.Get()
	out := onAccessStatus{Engine: p.engine(ctx), EngineSetting: p.currentSettings().Engine, Protected: len(onAccessShares(p.cachedShares(ctx)))}
	if major, minor := p.toolVersion(ctx, p.paths.SmbdBin); major > 0 {
		out.Samba = fmt.Sprintf("%d.%d", major, minor)
	}
	switch {
	case !clamdRunning:
		out.Problem = p.tr("clamd läuft nicht", "clamd is not running")
	case out.Engine == engineSamba && !p.vfsModulePresent():
		out.Problem = p.tr("Samba-Modul virusfilter fehlt (Paket samba-vfs-modules)", "Samba module virusfilter is missing (package samba-vfs-modules)")
	case out.Engine == engineSamba && !p.sambaModuleWorks(ctx):
		out.Problem = fmt.Sprintf(p.tr("Samba %s kann clamd nicht erreichen (Samba-Fehler 15969): Dateien gehen ungeprüft durch. Technik auf „Automatisch“ oder „Kernel“ stellen.", "Samba %s cannot reach clamd (Samba bug 15969): files pass unchecked. Set the engine to “Automatic” or “Kernel”."), out.Samba)
	case out.Engine == engineFanotify && out.Protected > 0:
		out.Dirs, out.Unwatched = st.OnAccessDirs, 0
		switch {
		case !p.unitActive(ctx, onaccUnit):
			out.Problem = p.tr("Die Kernel-Überwachung (clamonacc) läuft nicht", "kernel monitoring (clamonacc) is not running")
		case st.AuditMisses >= 3 && st.UnwatchedDirs > 0:
			out.Unwatched = st.UnwatchedDirs
			out.Problem = fmt.Sprintf(p.tr("%d Ordner werden nicht überwacht (inotify-Limit oder nicht lesbar)", "%d folders are not watched (inotify limit or unreadable)"), st.UnwatchedDirs)
		case st.OnAccessTruncated:
			out.Problem = fmt.Sprintf(p.tr("Mehr als %d Ordner: nur ein Teil wird überwacht", "more than %d folders: only part of them is watched"), maxWatchDirs)
		}
	}
	out.Working = out.Problem == ""
	return out
}

func (p *plugin) Health(ctx context.Context) pluginapi.Health {
	st := p.state.Get()
	details := map[string]any{"version": Version, "uptime_seconds": int(time.Since(p.started).Seconds())}
	if !st.Installed {
		return pluginapi.Health{Status: pluginapi.HealthDegraded, Details: details, Message: p.tr("Einrichtung läuft oder ist fehlgeschlagen (siehe Plugin-Log)", "setup is running or failed (see the plugin log)")}
	}
	info := p.clamdStatus(ctx)
	oa := p.onAccess(ctx, info.Running)
	details["clamd"] = info.Running
	details["protected_shares"] = oa.Protected
	details["on_access_engine"] = oa.Engine
	if info.Running {
		details["engine"] = info.Engine
		details["signatures"] = info.DBVersion
		if !info.DBTime.IsZero() {
			details["signatures_time"] = info.DBTime.Format(time.RFC3339)
		}
	}
	recent := p.det.Since(time.Now().Add(-24 * time.Hour))
	open := 0
	for _, d := range recent {
		if d.Action == actionReported || d.Action == actionBlocked || d.Action == actionFailed {
			open++
		}
	}
	details["detections_24h"] = len(recent)
	switch {
	case !info.Running && oa.Protected > 0:
		return pluginapi.Health{Status: pluginapi.HealthError, Details: details,
			Message: fmt.Sprintf(p.tr("clamd läuft nicht: %d Freigabe(n) ohne Zugriffsschutz", "clamd is not running: %d share(s) without on-access protection"), oa.Protected)}
	case !info.Running:
		msg := p.tr("clamd läuft nicht", "clamd is not running")
		if !p.dbPresent() {
			msg = p.tr("Virensignaturen fehlen noch (Aufgabe „Virensignaturen aktualisieren“ ausführen)", "virus signatures are missing (run the task “Update virus signatures”)")
		}
		return pluginapi.Health{Status: pluginapi.HealthDegraded, Details: details, Message: msg}
	case !oa.Working && oa.Protected > 0:
		return pluginapi.Health{Status: pluginapi.HealthError, Details: details, Message: p.tr("Kein Zugriffsschutz: ", "No on-access protection: ") + oa.Problem}
	case open > 0:
		return pluginapi.Health{Status: pluginapi.HealthDegraded, Details: details,
			Message: fmt.Sprintf(p.tr("%d infizierte Datei(en) in den letzten 24 h gefunden und nicht entfernt", "%d infected file(s) found in the last 24 h and not removed"), open)}
	case !info.DBTime.IsZero() && time.Since(info.DBTime) > time.Duration(p.currentSettings().MaxDBAgeDays)*24*time.Hour:
		return pluginapi.Health{Status: pluginapi.HealthDegraded, Details: details,
			Message: fmt.Sprintf(p.tr("Virensignaturen sind %d Tage alt", "virus signatures are %d days old"), int(time.Since(info.DBTime).Hours()/24))}
	}
	msg := fmt.Sprintf(p.tr("%d Freigabe(n) mit Zugriffsschutz, Signaturen %d", "%d share(s) protected on access, signatures %d"), oa.Protected, info.DBVersion)
	if len(recent) > 0 {
		msg += fmt.Sprintf(p.tr(", %d Fund/Funde in 24 h", ", %d detection(s) in 24 h"), len(recent))
	}
	return pluginapi.Health{Status: pluginapi.HealthOK, Details: details, Message: msg}
}

// RunJob runs a scheduled scan or signature update and waits for it.
func (p *plugin) RunJob(ctx context.Context, kind string, params map[string]any, logf pluginsdk.Logf) (string, error) {
	var (
		run *runRec
		err error
	)
	switch kind {
	case jobScan:
		share, _ := params["share"].(string)
		path, _ := params["path"].(string)
		run, err = p.ops.RunSync(ctx, opScan, scanRequest{ShareID: strings.TrimSpace(share), Path: strings.TrimSpace(path)}, "schedule")
	case jobUpdate:
		run, err = p.ops.RunSync(ctx, opUpdate, scanRequest{}, "schedule")
	default:
		return "", fmt.Errorf("unknown job kind %q", kind)
	}
	if err != nil {
		return "", err
	}
	for _, l := range run.LogLines() {
		logf("%s", l)
	}
	if run.OK == nil || !*run.OK {
		return run.Message, fmt.Errorf("failed")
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
	if env.DataDir != "" {
		_ = os.MkdirAll(env.DataDir, 0o750)
		_ = os.Chdir(env.DataDir)
	}
	p := newPlugin(env, pluginsdk.NewHost(env), defaultPaths(env), execRunner)
	go p.backgroundLoop(context.Background())
	if err := pluginsdk.Serve(context.Background(), p); err != nil {
		log.Fatal(err)
	}
}
