package server

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"simplenas/internal/auth"
	"simplenas/internal/docker"
	"simplenas/internal/nfs"
	"simplenas/internal/samba"
	"simplenas/internal/storage"
	"simplenas/internal/system"
	"simplenas/internal/sysutil"
	stls "simplenas/internal/tls"
)

//go:embed assets/join-linux.sh
var joinScript string

func (s *Server) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.monitor.Info())
}

func (s *Server) handleSystemStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.monitor.Stats())
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := map[string]any{}
	if users, err := s.ldap.ListUsers(); err == nil {
		out["users"] = len(users)
		out["ldap_ok"] = true
	} else {
		out["users"] = 0
		out["ldap_ok"] = false
		out["ldap_error"] = err.Error()
	}
	if groups, err := s.ldap.ListGroups(); err == nil {
		out["groups"] = len(groups)
	}
	if list, err := s.shares.List(); err == nil {
		out["shares"] = len(list)
	}
	if mounts, err := s.mounts.List(ctx); err == nil {
		out["mounts"] = mounts
	}
	if devs, err := storage.ListBlockDevices(ctx); err == nil {
		usb := 0
		for _, d := range devs {
			if d.USB && d.Type == "disk" {
				usb++
			}
		}
		out["usb_disks"] = usb
		out["disks"] = len(devs)
	}
	if s.docker.Available() {
		if cs, err := s.docker.ListContainers(ctx); err == nil {
			running := 0
			for _, c := range cs {
				if c.State == "running" {
					running++
				}
			}
			out["containers"] = len(cs)
			out["containers_running"] = running
		}
	}
	out["samba"] = samba.GetStatus(ctx)
	out["nfs"] = nfs.Status(ctx)
	svc := map[string]string{}
	for _, u := range []string{"slapd", "sssd", "smbd", "nmbd", "nfs-server", "docker", "avahi-daemon"} {
		a, _ := sysutil.UnitState(ctx, u)
		svc[u] = a
	}
	// WS-Discovery: the unit is wsdd-server on newer distributions, wsdd on
	// older ones; report whichever exists under the stable key "wsdd".
	svc["wsdd"] = "not-found"
	for _, u := range []string{"wsdd-server.service", "wsdd.service"} {
		if sysutil.UnitExists(ctx, u) {
			svc["wsdd"], _ = sysutil.UnitState(ctx, u)
			break
		}
	}
	out["services"] = svc
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleServices(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, system.ListServices(r.Context(), s.cfg.Services.Optional))
}

var unitNameRe = regexp.MustCompile(`^[A-Za-z0-9_.@-]+$`)

func (s *Server) handleServiceAction(w http.ResponseWriter, r *http.Request) {
	name, action := r.PathValue("name"), r.PathValue("action")
	if !unitNameRe.MatchString(name) {
		badRequest(w, "invalid unit name")
		return
	}
	allowed := false
	for _, n := range append([]string{"simplenas", "slapd", "sssd", "smbd", "nmbd"}, s.cfg.Services.Optional...) {
		if n == name {
			allowed = true
		}
	}
	if !allowed {
		badRequest(w, "service is not managed by SimpleNAS")
		return
	}
	if err := system.ServiceAction(bg(r), name, action); err != nil {
		fail(w, err)
		return
	}
	s.log.Info("service action", "unit", name, "action", action, "by", principalFrom(r).Username)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePower(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	by := principalFrom(r).Username
	switch action {
	case "reboot":
		s.log.Warn("reboot requested", "by", by)
		system.Reboot()
	case "shutdown":
		s.log.Warn("shutdown requested", "by", by)
		system.Shutdown()
	case "restart-service":
		s.log.Warn("service restart requested", "by", by)
		go func() {
			time.Sleep(time.Second)
			_ = sysutil.Systemctl(context.Background(), "restart", "simplenas")
		}()
	default:
		badRequest(w, "unknown power action")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ----- settings

type settingsView struct {
	HTTP struct {
		Enabled       bool `json:"enabled"`
		Port          int  `json:"port"`
		RedirectHTTPS bool `json:"redirect_https"`
	} `json:"http"`
	HTTPS struct {
		Enabled bool `json:"enabled"`
		Port    int  `json:"port"`
	} `json:"https"`
	Samba struct {
		Workgroup    string `json:"workgroup"`
		NetbiosName  string `json:"netbios_name"`
		ServerString string `json:"server_string"`
		HomesShare   bool   `json:"homes_share"`
	} `json:"samba"`
	NFS struct {
		DefaultClients string `json:"default_clients"`
	} `json:"nfs"`
	LDAP struct {
		BaseDN      string `json:"base_dn"`
		URI         string `json:"uri"`
		HomeBase    string `json:"home_base"`
		UsersGroup  string `json:"users_group"`
		AdminGroup  string `json:"admin_group"`
		SudoGroup   string `json:"sudo_group"`
		DockerGroup string `json:"docker_group"`
	} `json:"ldap"`
	Storage struct {
		MountBase string `json:"mount_base"`
	} `json:"storage"`
	LocalAdmin struct {
		Enabled  bool   `json:"enabled"`
		Username string `json:"username"`
	} `json:"local_admin"`
	Session struct {
		TTLHours int `json:"ttl_hours"`
	} `json:"session"`
	Services []string `json:"optional_services"`
}

func (s *Server) settingsView() settingsView {
	c := s.cfg
	var v settingsView
	v.HTTP.Enabled, v.HTTP.Port, v.HTTP.RedirectHTTPS = c.HTTP.Enabled, c.HTTP.Port, c.HTTP.RedirectHTTPS
	v.HTTPS.Enabled, v.HTTPS.Port = c.HTTPS.Enabled, c.HTTPS.Port
	v.Samba.Workgroup, v.Samba.NetbiosName, v.Samba.ServerString, v.Samba.HomesShare = c.Samba.Workgroup, c.Samba.NetbiosName, c.Samba.ServerString, c.Samba.HomesShare
	v.NFS.DefaultClients = c.NFS.DefaultClients
	v.LDAP.BaseDN, v.LDAP.URI, v.LDAP.HomeBase = c.LDAP.BaseDN, c.LDAP.URI, c.LDAP.HomeBase
	v.LDAP.UsersGroup, v.LDAP.AdminGroup, v.LDAP.SudoGroup, v.LDAP.DockerGroup = c.LDAP.UsersGroup, c.LDAP.AdminGroup, c.LDAP.SudoGroup, c.LDAP.DockerGroup
	v.Storage.MountBase = c.Storage.MountBase
	v.LocalAdmin.Enabled, v.LocalAdmin.Username = c.LocalAdmin.Enabled, c.LocalAdmin.Username
	v.Session.TTLHours = c.Session.TTLHours
	v.Services = c.Services.Optional
	return v
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.settingsView())
}

var (
	netbiosRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,14}$`)
	serverRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.:-]{0,253}$`)
)

// shellQuote returns s as a single-quoted POSIX shell literal.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HTTP *struct {
			Enabled       bool `json:"enabled"`
			Port          int  `json:"port"`
			RedirectHTTPS bool `json:"redirect_https"`
		} `json:"http"`
		HTTPS *struct {
			Enabled bool `json:"enabled"`
			Port    int  `json:"port"`
		} `json:"https"`
		Samba *struct {
			Workgroup    string `json:"workgroup"`
			NetbiosName  string `json:"netbios_name"`
			ServerString string `json:"server_string"`
			HomesShare   bool   `json:"homes_share"`
		} `json:"samba"`
		NFS *struct {
			DefaultClients string `json:"default_clients"`
		} `json:"nfs"`
		Session *struct {
			TTLHours int `json:"ttl_hours"`
		} `json:"session"`
	}
	if !decode(w, r, &req) {
		return
	}
	old := *s.cfg
	restart := false
	sambaChanged := false
	if req.HTTP != nil {
		s.cfg.HTTP.Enabled, s.cfg.HTTP.Port, s.cfg.HTTP.RedirectHTTPS = req.HTTP.Enabled, req.HTTP.Port, req.HTTP.RedirectHTTPS
	}
	if req.HTTPS != nil {
		s.cfg.HTTPS.Enabled, s.cfg.HTTPS.Port = req.HTTPS.Enabled, req.HTTPS.Port
	}
	if req.Samba != nil {
		wg := strings.ToUpper(strings.TrimSpace(req.Samba.Workgroup))
		nb := strings.ToUpper(strings.TrimSpace(req.Samba.NetbiosName))
		if !netbiosRe.MatchString(wg) || !netbiosRe.MatchString(nb) {
			*s.cfg = old
			badRequest(w, "workgroup and NetBIOS name must be 1-15 characters (letters, digits, hyphen)")
			return
		}
		if nb != old.Samba.NetbiosName {
			*s.cfg = old
			badRequest(w, "the NetBIOS name is bound to the Samba domain SID and cannot be changed here; reinstall with a different name")
			return
		}
		s.cfg.Samba.Workgroup, s.cfg.Samba.ServerString, s.cfg.Samba.HomesShare = wg, strings.TrimSpace(req.Samba.ServerString), req.Samba.HomesShare
		sambaChanged = true
	}
	if req.NFS != nil {
		s.cfg.NFS.DefaultClients = strings.TrimSpace(req.NFS.DefaultClients)
	}
	if req.Session != nil && req.Session.TTLHours > 0 {
		s.cfg.Session.TTLHours = req.Session.TTLHours
	}
	if err := s.cfg.Validate(); err != nil {
		*s.cfg = old
		badRequest(w, err.Error())
		return
	}
	if err := s.cfg.Save(); err != nil {
		*s.cfg = old
		fail(w, err)
		return
	}
	if old.HTTP != s.cfg.HTTP || old.HTTPS.Enabled != s.cfg.HTTPS.Enabled || old.HTTPS.Port != s.cfg.HTTPS.Port {
		restart = true
	}
	if sambaChanged {
		if err := s.shares.Apply(bg(r)); err != nil {
			s.log.Warn("apply after settings", "err", err)
		}
		if old.Samba.Workgroup != s.cfg.Samba.Workgroup {
			_ = samba.Restart(bg(r))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.settingsView(), "restart_required": restart})
}

func (s *Server) handleLocalAdmin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled  bool   `json:"enabled"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decode(w, r, &req) {
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Enabled && req.Username == "" {
		badRequest(w, "username required")
		return
	}
	if req.Password != "" {
		if len(req.Password) < 8 {
			badRequest(w, "password must have at least 8 characters")
			return
		}
		h, err := auth.HashPassword(req.Password)
		if err != nil {
			fail(w, err)
			return
		}
		s.cfg.LocalAdmin.PasswordHash = h
	}
	if req.Enabled && s.cfg.LocalAdmin.PasswordHash == "" {
		badRequest(w, "a password is required to enable the local administrator")
		return
	}
	s.cfg.LocalAdmin.Enabled = req.Enabled
	s.cfg.LocalAdmin.Username = req.Username
	if err := s.cfg.Save(); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleHomes(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HomeBase string `json:"home_base"`
		Move     bool   `json:"move"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := s.users.MigrateHomes(req.HomeBase, req.Move); err != nil {
		fail(w, err)
		return
	}
	s.log.Warn("home base changed", "home_base", req.HomeBase, "moved", req.Move, "by", principalFrom(r).Username)
	writeJSON(w, http.StatusOK, map[string]any{"home_base": s.cfg.LDAP.HomeBase})
}

// ----- TLS

func (s *Server) handleTLSInfo(w http.ResponseWriter, r *http.Request) {
	info, err := stls.Describe(s.cfg.HTTPS.CertFile)
	if err != nil {
		fail(w, err)
		return
	}
	ca, _ := stls.Describe(s.cfg.HTTPS.CAFile)
	writeJSON(w, http.StatusOK, map[string]any{"server": info, "ca": ca, "hosts": stls.DefaultHosts()})
}

func (s *Server) handleTLSUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
	if err := r.ParseMultipartForm(512 << 10); err != nil {
		badRequest(w, "multipart form with cert and key expected")
		return
	}
	certPEM, err := formFile(r, "cert")
	if err != nil {
		badRequest(w, "certificate file missing")
		return
	}
	keyPEM, err := formFile(r, "key")
	if err != nil {
		badRequest(w, "key file missing")
		return
	}
	// Only the web UI uses uploaded certificates; slapd keeps its own
	// certificate from the SimpleNAS CA so LDAP clients keep working.
	if err := stls.Install(s.cfg.HTTPS.CertFile, s.cfg.HTTPS.KeyFile, certPEM, keyPEM); err != nil {
		badRequest(w, err.Error())
		return
	}
	if err := s.ReloadCert(); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func formFile(r *http.Request, field string) ([]byte, error) {
	f, _, err := r.FormFile(field)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 256<<10))
}

func (s *Server) handleTLSRegenerate(w http.ResponseWriter, r *http.Request) {
	hosts := stls.DefaultHosts()
	if _, err := stls.EnsureServerCert(s.cfg.HTTPS.CertFile, s.cfg.HTTPS.KeyFile, s.cfg.HTTPS.CAFile, s.cfg.HTTPS.CAKey, hosts, true); err != nil {
		fail(w, err)
		return
	}
	if err := s.ReloadCert(); err != nil {
		fail(w, err)
		return
	}
	if _, err := s.RenewLDAPCert(bg(r), true); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "hosts": hosts})
}

// RenewLDAPCert issues (or renews) slapd's certificate from the SimpleNAS
// CA and deploys it. It returns true when slapd received a new pair.
func (s *Server) RenewLDAPCert(ctx context.Context, force bool) (bool, error) {
	changed, err := stls.EnsureServerCert(s.cfg.LDAP.CertFile, s.cfg.LDAP.KeyFile, s.cfg.HTTPS.CAFile, s.cfg.HTTPS.CAKey, stls.DefaultHosts(), force)
	if err != nil {
		return false, err
	}
	if changed || !sysutil.FileExists("/etc/ldap/ssl/server.crt") {
		DeployLDAPCerts(ctx, s.cfg.LDAP.CertFile, s.cfg.LDAP.KeyFile, s.cfg.HTTPS.CAFile)
		s.ldap.ResetTLS()
	}
	return changed, nil
}

// certRenewLoop renews certificates issued by the own CA before expiry.
func (s *Server) certRenewLoop(ctx context.Context) {
	run := func() {
		if info, err := stls.Describe(s.cfg.HTTPS.CertFile); err == nil && info.SelfCA {
			if changed, err := stls.EnsureServerCert(s.cfg.HTTPS.CertFile, s.cfg.HTTPS.KeyFile, s.cfg.HTTPS.CAFile, s.cfg.HTTPS.CAKey, stls.DefaultHosts(), false); err != nil {
				s.log.Warn("renew web certificate", "err", err)
			} else if changed {
				s.log.Info("web certificate renewed")
				_ = s.ReloadCert()
			}
		}
		if changed, err := s.RenewLDAPCert(ctx, false); err != nil {
			s.log.Warn("renew LDAP certificate", "err", err)
		} else if changed {
			s.log.Info("LDAP certificate renewed")
		}
	}
	run()
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

// DeployLDAPCerts copies the certificate pair to slapd's directory and
// restarts slapd. Best effort; used by init as well.
func DeployLDAPCerts(ctx context.Context, cert, key, ca string) {
	dir := "/etc/ldap/ssl"
	if !sysutil.FileExists("/etc/ldap") {
		return
	}
	_ = os.MkdirAll(dir, 0o755)
	copyFile := func(src, dst string, mode os.FileMode) {
		b, err := os.ReadFile(src)
		if err != nil {
			return
		}
		_ = sysutil.WriteFileAtomic(dst, b, mode)
		_, _ = sysutil.Run(ctx, "chown", "openldap:openldap", dst)
	}
	copyFile(cert, dir+"/server.crt", 0o644)
	copyFile(key, dir+"/server.key", 0o640)
	copyFile(ca, dir+"/ca.crt", 0o644)
	if sysutil.UnitExists(ctx, "slapd.service") {
		_ = sysutil.Systemctl(ctx, "restart", "slapd")
	}
}

func (s *Server) handleCADownload(w http.ResponseWriter, r *http.Request) {
	data, err := os.ReadFile(s.cfg.HTTPS.CAFile)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="simplenas-ca.crt"`)
	_, _ = w.Write(data)
}

// handleJoinScript renders the Linux client join script with this server's
// address, base DN and CA embedded.
func (s *Server) handleJoinScript(w http.ResponseWriter, r *http.Request) {
	ca, err := os.ReadFile(s.cfg.HTTPS.CAFile)
	if err != nil {
		fail(w, err)
		return
	}
	host, _ := os.Hostname()
	host = strings.Split(host, ".")[0]
	server := host + ".local"
	if ips := system.IPv4Addresses(); len(ips) > 0 {
		server = ips[0]
	}
	if q := r.URL.Query().Get("server"); q != "" {
		if !serverRe.MatchString(q) {
			badRequest(w, "invalid server name")
			return
		}
		server = q
	}
	vars := fmt.Sprintf("SERVER=%s\nBASE_DN=%s\nSUDO_GROUP=%s\nDOCKER_GROUP=%s\nCA_PEM=\"$(cat <<'__SIMPLENAS_CA__'\n%s\n__SIMPLENAS_CA__\n)\"\n",
		shellQuote(server), shellQuote(s.cfg.LDAP.BaseDN), shellQuote(s.cfg.LDAP.SudoGroup), shellQuote(s.cfg.LDAP.DockerGroup),
		strings.TrimSpace(string(ca)))
	script := strings.Replace(joinScript, "#__SIMPLENAS_VARS__", vars, 1)
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="join-simplenas.sh"`)
	_, _ = w.Write([]byte(script))
}

// ----- docker

func (s *Server) handleDockerInfo(w http.ResponseWriter, r *http.Request) {
	if !s.docker.Available() {
		writeJSON(w, http.StatusOK, map[string]any{"available": false})
		return
	}
	info, err := s.docker.Info(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "error": err.Error()})
		return
	}
	if out, err := sysutil.Run(r.Context(), "docker", "compose", "version", "--short"); err == nil {
		info.ComposeVersion = strings.TrimSpace(out)
	}
	// The engine's own count includes layers it does not list as images
	// (containerd image store); show the number the image list has.
	if images, err := s.docker.ListImages(r.Context()); err == nil {
		info.Images = len(images)
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "info": info, "compose_dir": s.docker.ComposeDir()})
}

func (s *Server) handleDockerContainers(w http.ResponseWriter, r *http.Request) {
	if !s.docker.Available() {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "containers": []docker.Container{}, "projects": []docker.Project{}})
		return
	}
	cs, err := s.docker.ListContainers(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "containers": cs, "projects": s.docker.AnnotateProjects(docker.Projects(cs))})
}

func (s *Server) handleDockerAction(w http.ResponseWriter, r *http.Request) {
	if err := s.docker.Action(bg(r), r.PathValue("id"), r.PathValue("action")); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDockerLogs(w http.ResponseWriter, r *http.Request) {
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	logs, err := s.docker.Logs(r.Context(), r.PathValue("id"), tail)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"logs": logs})
}

// composeUpdateTimeout bounds a manual compose update started from the UI.
const composeUpdateTimeout = 10 * time.Minute

// handleDockerUpdateProject runs docker compose pull + up -d for one
// project synchronously and answers {ok, log}. The optional body
// {"prune": true} also prunes dangling images afterwards. A failed compose
// step answers 500 compose_failed with the log collected so far.
func (s *Server) handleDockerUpdateProject(w http.ResponseWriter, r *http.Request) {
	if !s.docker.Available() {
		writeError(w, http.StatusServiceUnavailable, "docker_unavailable", "docker is not available (socket missing)")
		return
	}
	var body struct {
		Prune bool `json:"prune"`
	}
	if r.ContentLength != 0 && !decode(w, r, &body) {
		return
	}
	// The update must finish even when the browser gives up: a half
	// recreated stack is worse than a late answer.
	ctx, cancel := context.WithTimeout(bg(r), composeUpdateTimeout)
	defer cancel()
	name := r.PathValue("name")
	s.log.Info("compose update started", "project", name, "prune", body.Prune, "user", principalFrom(r).Username)
	log, err := s.docker.UpdateProject(ctx, name, docker.UpdateOptions{Prune: body.Prune})
	if err != nil {
		var ue *docker.UpdateError
		if errors.As(err, &ue) {
			s.log.Warn("compose update failed", "project", name, "step", ue.Step, "err", ue.Err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "compose_failed", "log": ue.Output})
			return
		}
		fail(w, err)
		return
	}
	s.log.Info("compose update finished", "project", name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "log": log})
}
