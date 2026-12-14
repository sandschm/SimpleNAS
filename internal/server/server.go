// Package server wires the HTTP API and the embedded frontend.
package server

import (
	"context"
	stdtls "crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"simplenas/internal/auth"
	"simplenas/internal/backup"
	"simplenas/internal/bootclock"
	"simplenas/internal/config"
	"simplenas/internal/docker"
	"simplenas/internal/files"
	"simplenas/internal/ldap"
	"simplenas/internal/migrate"
	"simplenas/internal/plugins"
	"simplenas/internal/scheduler"
	"simplenas/internal/shares"
	"simplenas/internal/state"
	"simplenas/internal/storage"
	"simplenas/internal/system"
	"simplenas/internal/update"
	"simplenas/internal/users"
	"simplenas/pkg/pluginapi"
	"simplenas/web"
)

// Server holds all services.
type Server struct {
	cfg     *config.Config
	store   *state.Store
	ldap    *ldap.Client
	users   *users.Service
	auth    *auth.Manager
	mounts  *storage.Manager
	shares  *shares.Service
	files   *files.Service
	docker  *docker.Client
	monitor *system.Monitor
	sched   *scheduler.Scheduler
	plugins *plugins.Manager
	update  *update.Manager
	backups backup.Options
	version string
	log     *slog.Logger

	cert atomic.Pointer[stdtls.Certificate]

	maintMu sync.Mutex
	maint   string // "upgrade_required" while breaking migrations are pending

	gidMu   sync.Mutex
	gidVal  int
	gidTime time.Time
}

// New builds the server and its services from the configuration.
func New(cfg *config.Config, version string, logger *slog.Logger) *Server {
	s := &Server{cfg: cfg, version: version, log: logger}
	s.store = state.New(cfg.StateDir)
	s.ldap = ldap.New(cfg)
	s.users = users.New(cfg, s.ldap)
	s.auth = auth.New(cfg, s.ldap)
	s.mounts = storage.NewManager(cfg, s.store, s.usersGID)
	s.shares = shares.New(cfg, s.store, s.ldap, s.mounts, s.usersGID)
	s.shares.OnApply = func(err error) {
		if err != nil {
			logger.Warn("apply shares", "err", err)
		}
	}
	s.files = files.New(s.shares)
	s.docker = docker.New(cfg.Docker.Socket)
	s.docker.SetComposeDir(cfg.Docker.ComposeDir)
	s.monitor = system.NewMonitor(version)
	s.sched = scheduler.New(s.store, logger)
	s.backups = backup.Options{EtcDir: filepath.Dir(cfg.Path()), StateDir: cfg.StateDir, Version: version}
	s.update = update.New(cfg, cfg.StateDir, version, runtime.GOARCH, update.SourceFor(cfg), nil, logger, nil)
	s.plugins = plugins.New(s.PluginOptions())
	s.shares.Plugins = s.plugins
	s.shares.OnChange = func(action string, sh *shares.Share) {
		s.emit(pluginapi.EventShareChanged, map[string]any{"action": action, "share": shares.Info(sh)})
	}
	return s
}

// Services exposes components to the CLI (init/render).
func (s *Server) Services() (*ldap.Client, *shares.Service, *users.Service) {
	return s.ldap, s.shares, s.users
}

// usersGID resolves the gid of the users group (cached for 10 minutes).
func (s *Server) usersGID() int {
	s.gidMu.Lock()
	defer s.gidMu.Unlock()
	if s.gidVal > 0 && time.Since(s.gidTime) < 10*time.Minute {
		return s.gidVal
	}
	if g, err := s.ldap.GetGroup(s.cfg.LDAP.UsersGroup); err == nil && g.GID > 0 {
		s.gidVal, s.gidTime = g.GID, time.Now()
		return g.GID
	}
	if s.gidVal > 0 {
		return s.gidVal
	}
	return 10000
}

// Startup brings the host in line with the persisted configuration before
// serving: mount units that went missing (after a reinstall) are re-created
// and the Samba/NFS configuration is re-rendered.
func (s *Server) Startup(ctx context.Context) {
	// non-breaking migrations run automatically; a breaking one puts the
	// UI into maintenance until `simplenas migrate --upgrade` ran
	mig := migrate.New(migrate.Env{Cfg: s.cfg, Store: s.store, Log: s.log, LDAP: s.ldap}, s.version)
	if applied, err := mig.Apply(ctx, false); errors.Is(err, migrate.ErrBreaking) {
		s.SetMaintenance("upgrade_required")
		s.log.Warn("breaking migrations pending; run `simplenas migrate --upgrade` or install.sh --upgrade")
	} else if err != nil {
		s.log.Error("apply migrations", "err", err)
	} else if len(applied) > 0 {
		s.log.Info("migrations applied", "ids", applied)
	}
	if err := s.mounts.Reconcile(ctx); err != nil {
		s.log.Warn("reconcile mounts", "err", err)
	}
	// plugins first: their share options render into smb.conf
	go func() {
		if err := s.plugins.ServeCoreAPI(ctx); err != nil {
			s.log.Error("plugin core API", "err", err)
		}
	}()
	if err := s.plugins.Start(ctx); err != nil {
		s.log.Warn("start plugins", "err", err)
	}
	if err := s.shares.Apply(ctx); err != nil {
		s.log.Warn("apply shares", "err", err)
	}
	s.registerJobs()
	go s.sched.Start(ctx)
}

// registerJobs adds the core job kinds and their default schedules.
func (s *Server) registerJobs() {
	for _, j := range backup.Jobs(s.backups) {
		s.sched.Register(j.Kind, j.Handler)
	}
	k, h := s.update.CheckJob()
	s.sched.Register(k, h)
	ck, ch := s.docker.ComposeUpdateJob()
	s.sched.Register(ck, ch)
	if s.cfg.Update.Check {
		if _, created, err := s.sched.Ensure(scheduler.Spec{Name: "Update-Prüfung", Kind: "core.update-check", Cron: "0 4 * * *"}); err != nil {
			s.log.Warn("ensure update-check schedule", "err", err)
		} else if created {
			s.log.Info("created the daily update check schedule")
		}
	}
}

// ReloadCert (re)loads the TLS certificate from disk.
func (s *Server) ReloadCert() error {
	c, err := stdtls.LoadX509KeyPair(s.cfg.HTTPS.CertFile, s.cfg.HTTPS.KeyFile)
	if err != nil {
		return err
	}
	s.cert.Store(&c)
	s.ldap.ResetTLS()
	return nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	adm := func(h http.HandlerFunc) http.HandlerFunc { return s.requireAuth(true, h) }
	usr := func(h http.HandlerFunc) http.HandlerFunc { return s.requireAuth(false, h) }

	// public
	mux.HandleFunc("GET /api/v1/public/info", s.handlePublicInfo)
	mux.HandleFunc("GET /api/v1/public/update", s.handlePublicUpdate)
	mux.HandleFunc("GET /api/v1/public/ca.crt", s.handleCADownload)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)

	// any user
	mux.HandleFunc("GET /api/v1/auth/me", usr(s.handleMe))
	mux.HandleFunc("POST /api/v1/auth/password", usr(s.handleOwnPassword))
	mux.HandleFunc("GET /api/v1/me/shares", usr(s.handleMyShares))
	mux.HandleFunc("GET /api/v1/system/info", usr(s.handleSystemInfo))
	mux.HandleFunc("GET /api/v1/system/stats", usr(s.handleSystemStats))
	mux.HandleFunc("GET /api/v1/files/roots", usr(s.handleFileRoots))
	mux.HandleFunc("GET /api/v1/files/list", usr(s.handleFileList))
	mux.HandleFunc("GET /api/v1/files/download", usr(s.handleFileDownload))
	mux.HandleFunc("POST /api/v1/files/upload", usr(s.handleFileUpload))
	mux.HandleFunc("POST /api/v1/files/mkdir", usr(s.handleFileMkdir))
	mux.HandleFunc("POST /api/v1/files/rename", usr(s.handleFileRename))
	mux.HandleFunc("POST /api/v1/files/delete", usr(s.handleFileDelete))

	// admin
	mux.HandleFunc("GET /api/v1/system/overview", adm(s.handleOverview))
	mux.HandleFunc("GET /api/v1/system/services", adm(s.handleServices))
	mux.HandleFunc("POST /api/v1/system/services/{name}/{action}", adm(s.handleServiceAction))
	mux.HandleFunc("POST /api/v1/system/power/{action}", adm(s.handlePower))
	mux.HandleFunc("GET /api/v1/settings", adm(s.handleGetSettings))
	mux.HandleFunc("PUT /api/v1/settings", adm(s.handlePutSettings))
	mux.HandleFunc("PUT /api/v1/settings/local-admin", adm(s.handleLocalAdmin))
	mux.HandleFunc("POST /api/v1/settings/homes", adm(s.handleHomes))
	mux.HandleFunc("GET /api/v1/settings/tls", adm(s.handleTLSInfo))
	mux.HandleFunc("POST /api/v1/settings/tls/upload", adm(s.handleTLSUpload))
	mux.HandleFunc("POST /api/v1/settings/tls/regenerate", adm(s.handleTLSRegenerate))
	mux.HandleFunc("GET /api/v1/clients/join-linux.sh", adm(s.handleJoinScript))

	mux.HandleFunc("GET /api/v1/users", adm(s.handleListUsers))
	mux.HandleFunc("POST /api/v1/users", adm(s.handleCreateUser))
	mux.HandleFunc("GET /api/v1/users/{name}", adm(s.handleGetUser))
	mux.HandleFunc("PUT /api/v1/users/{name}", adm(s.handleUpdateUser))
	mux.HandleFunc("DELETE /api/v1/users/{name}", adm(s.handleDeleteUser))
	mux.HandleFunc("POST /api/v1/users/{name}/password", adm(s.handleSetPassword))
	mux.HandleFunc("GET /api/v1/groups", adm(s.handleListGroups))
	mux.HandleFunc("POST /api/v1/groups", adm(s.handleCreateGroup))
	mux.HandleFunc("PUT /api/v1/groups/{name}", adm(s.handleUpdateGroup))
	mux.HandleFunc("DELETE /api/v1/groups/{name}", adm(s.handleDeleteGroup))

	mux.HandleFunc("GET /api/v1/shares", adm(s.handleListShares))
	mux.HandleFunc("POST /api/v1/shares", adm(s.handleCreateShare))
	mux.HandleFunc("POST /api/v1/shares/apply", adm(s.handleApplyShares))
	mux.HandleFunc("GET /api/v1/shares/{id}", adm(s.handleGetShare))
	mux.HandleFunc("PUT /api/v1/shares/{id}", adm(s.handleUpdateShare))
	mux.HandleFunc("DELETE /api/v1/shares/{id}", adm(s.handleDeleteShare))

	mux.HandleFunc("GET /api/v1/storage/devices", adm(s.handleDevices))
	mux.HandleFunc("GET /api/v1/storage/filesystems", adm(s.handleFilesystems))
	mux.HandleFunc("GET /api/v1/storage/browse", adm(s.handleBrowse))
	mux.HandleFunc("GET /api/v1/storage/mounts", adm(s.handleListMounts))
	mux.HandleFunc("POST /api/v1/storage/mounts", adm(s.handleCreateMount))
	mux.HandleFunc("DELETE /api/v1/storage/mounts/{id}", adm(s.handleRemoveMount))
	mux.HandleFunc("POST /api/v1/storage/mounts/{id}/mount", adm(s.handleActivateMount))
	mux.HandleFunc("POST /api/v1/storage/mounts/{id}/unmount", adm(s.handleDeactivateMount))
	mux.HandleFunc("POST /api/v1/storage/format", adm(s.handleFormat))
	mux.HandleFunc("POST /api/v1/storage/eject", adm(s.handleEject))
	mux.HandleFunc("GET /api/v1/storage/raid", adm(s.handleListRaid))
	mux.HandleFunc("POST /api/v1/storage/raid", adm(s.handleCreateRaid))
	mux.HandleFunc("DELETE /api/v1/storage/raid/{name}", adm(s.handleStopRaid))
	mux.HandleFunc("GET /api/v1/storage/zfs", adm(s.handleZFS))
	mux.HandleFunc("POST /api/v1/storage/zfs/import", adm(s.handleZFSImport))

	mux.HandleFunc("GET /api/v1/docker/info", adm(s.handleDockerInfo))
	mux.HandleFunc("GET /api/v1/docker/containers", adm(s.handleDockerContainers))
	mux.HandleFunc("POST /api/v1/docker/containers/{id}/{action}", adm(s.handleDockerAction))
	mux.HandleFunc("GET /api/v1/docker/containers/{id}/logs", adm(s.handleDockerLogs))
	mux.HandleFunc("POST /api/v1/docker/projects/{name}/update", adm(s.handleDockerUpdateProject))
	mux.HandleFunc("POST /api/v1/docker/projects", adm(s.handleDockerDeployProject))
	mux.HandleFunc("GET /api/v1/docker/projects/{name}/compose", adm(s.handleDockerProjectFiles))
	mux.HandleFunc("PUT /api/v1/docker/projects/{name}/compose", adm(s.handleDockerDeployProject))
	mux.HandleFunc("DELETE /api/v1/docker/projects/{name}", adm(s.handleDockerRemoveProject))
	mux.HandleFunc("GET /api/v1/docker/images", adm(s.handleDockerImages))
	mux.HandleFunc("POST /api/v1/docker/images/prune", adm(s.handleDockerPruneImages))
	mux.HandleFunc("DELETE /api/v1/docker/images/{id}", adm(s.handleDockerRemoveImage))

	s.sched.RegisterRoutes(mux, adm)
	s.update.RegisterRoutes(mux, adm)
	backup.RegisterRoutes(mux, adm, s.backups)
	s.plugins.RegisterRoutes(mux, adm, usr, s.identity)
	mux.HandleFunc("GET /plugins/{id}/ui/{path...}", usr(s.plugins.ServeUI(s.identity)))

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "unknown API endpoint")
	})
	mux.Handle("/", s.staticHandler())
	return securityHeaders(s.logging(mux))
}

func (s *Server) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(rw, r)
		if strings.HasPrefix(r.URL.Path, "/api/") && (rw.status >= 400 || s.log.Enabled(r.Context(), slog.LevelDebug)) {
			s.log.Info("http", "method", r.Method, "path", r.URL.Path, "status", rw.status, "ms", time.Since(start).Milliseconds(), "ip", clientIP(r))
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

const fallbackHTML = `<!doctype html><html><head><meta charset="utf-8"><title>SimpleNAS</title>
<style>body{font-family:system-ui,sans-serif;background:#0f172a;color:#e2e8f0;display:grid;place-items:center;height:100vh;margin:0}
.card{background:#1e293b;padding:2rem 3rem;border-radius:1rem;text-align:center}code{background:#334155;padding:.2em .4em;border-radius:.3em}</style></head>
<body><div class="card"><h1>SimpleNAS</h1><p>The web frontend has not been built.</p><p>Run <code>make web</code> and rebuild the binary.</p>
<p>The API is available under <code>/api/v1/</code>.</p></div></body></html>`

func (s *Server) staticHandler() http.Handler {
	dist, err := fs.Sub(web.Dist, "dist")
	if err != nil {
		panic(err)
	}
	_, indexErr := fs.Stat(dist, "index.html")
	fileServer := http.FileServer(http.FS(dist))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if indexErr != nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(fallbackHTML))
			return
		}
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if f, err := dist.Open(p); err == nil {
			st, _ := f.Stat()
			f.Close()
			if st != nil && !st.IsDir() {
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "no-cache")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		// SPA fallback
		w.Header().Set("Cache-Control", "no-cache")
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/"
		fileServer.ServeHTTP(w, r2)
	})
}

// Run serves HTTP/HTTPS until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	handler := s.routes()
	var servers []*http.Server
	errCh := make(chan error, 2)

	if s.cfg.HTTPS.Enabled {
		if err := s.ReloadCert(); err != nil {
			return fmt.Errorf("load TLS certificate: %w", err)
		}
		tlsCfg := &stdtls.Config{
			MinVersion: stdtls.VersionTLS12,
			GetCertificate: func(*stdtls.ClientHelloInfo) (*stdtls.Certificate, error) {
				if c := s.cert.Load(); c != nil {
					return c, nil
				}
				return nil, errors.New("no certificate loaded")
			},
		}
		srv := &http.Server{
			Addr: ":" + strconv.Itoa(s.cfg.HTTPS.Port), Handler: handler, TLSConfig: tlsCfg,
			ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 120 * time.Second,
		}
		servers = append(servers, srv)
		go func() {
			s.log.Info("listening", "https", srv.Addr)
			if err := srv.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("https: %w", err)
			}
		}()
	}
	if s.cfg.HTTP.Enabled {
		h := handler
		if s.cfg.HTTPS.Enabled && s.cfg.HTTP.RedirectHTTPS {
			h = s.redirectHandler()
		}
		srv := &http.Server{
			Addr: ":" + strconv.Itoa(s.cfg.HTTP.Port), Handler: h,
			ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 120 * time.Second,
		}
		servers = append(servers, srv)
		go func() {
			s.log.Info("listening", "http", srv.Addr)
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("http: %w", err)
			}
		}()
	}
	if len(servers) == 0 {
		return errors.New("neither http nor https enabled")
	}
	go s.certRenewLoop(ctx)
	// Saves the time for the next boot (no RTC); the last save is the
	// shutdown time, so Run waits for it before returning.
	clockCtx, stopClock := context.WithCancel(ctx)
	clockDone := make(chan struct{})
	go func() {
		defer close(clockDone)
		bootclock.Default().Keep(clockCtx, s.log)
	}()
	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errCh:
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(shutdownCtx)
	}
	s.plugins.Stop()
	stopClock()
	<-clockDone
	return runErr
}

func (s *Server) redirectHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// allow the CA download over plain HTTP so clients can bootstrap trust
		if r.URL.Path == "/api/v1/public/ca.crt" {
			s.handleCADownload(w, r)
			return
		}
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if s.cfg.HTTPS.Port != 443 {
			host = net.JoinHostPort(host, strconv.Itoa(s.cfg.HTTPS.Port))
		}
		target := "https://" + host + r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
	})
}
