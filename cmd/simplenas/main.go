// Command simplenas is the SimpleNAS daemon and management CLI.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"simplenas/internal/auth"
	"simplenas/internal/backup"
	"simplenas/internal/config"
	"simplenas/internal/migrate"
	"simplenas/internal/plugins"
	"simplenas/internal/samba"
	"simplenas/internal/scheduler"
	"simplenas/internal/server"
	"simplenas/internal/state"
	"simplenas/internal/sysutil"
	stls "simplenas/internal/tls"
	"simplenas/internal/update"
)

// Version is set at build time via -ldflags "-X main.Version=...".
var Version = "dev"

func usage() {
	fmt.Fprintf(os.Stderr, `SimpleNAS %s

Usage: simplenas [-config FILE] <command> [options]

Commands:
  serve                 run the web UI and API (default)
  init                  one-time setup: certificates, LDAP base entries, Samba SID, configs
      --local-admin-password PASS   set the emergency admin password
      --local-admin-password-stdin  read it from stdin
  render                regenerate smb.conf and NFS exports from the stored shares
  migrate-users         take the local login accounts of this host over into the directory
      --dry-run                     only list what would be taken over
      --only NAME[,NAME]            restrict to these accounts
  certs                 create the CA and server certificate if missing and hand them to slapd
  hash-password         print a bcrypt hash for config.yaml local_admin.password_hash
  migrate [--plan] [--upgrade]   apply pending state migrations (plan: exit 2 pending, 3 breaking)
  backup create [--reason TEXT] | list | restore FILE [--with-ldap] | prune [--keep N]
  update check | install [--version V] [--upgrade] | status | rollback
  plugin <cmd>          list | install FILE|URL | enable ID | disable ID | restart ID | uninstall ID|--all [--purge]
  schedule list         show the scheduler's schedules
  version               print the version
`, Version)
}

func main() {
	cfgPath := flag.String("config", config.DefaultPath, "configuration file")
	debug := flag.Bool("debug", false, "verbose logging")
	flag.Usage = usage
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	cmd := "serve"
	args := flag.Args()
	if len(args) > 0 {
		cmd = args[0]
		args = args[1:]
	}
	if cmd == "version" {
		fmt.Println(Version)
		return
	}
	if cmd == "hash-password" {
		pw := readPassword("Password: ")
		h, err := auth.HashPassword(pw)
		if err != nil {
			fatal(err)
		}
		fmt.Println(h)
		return
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fatal(err)
	}
	cfg.SetPath(*cfgPath)
	if err := cfg.Validate(); err != nil {
		fatal(fmt.Errorf("invalid configuration: %w", err))
	}

	switch cmd {
	case "serve":
		srv := server.New(cfg, Version, logger)
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		logger.Info("SimpleNAS starting", "version", Version, "config", cfg.Path())
		srv.Startup(ctx)
		if err := srv.Run(ctx); err != nil {
			fatal(err)
		}
		logger.Info("SimpleNAS stopped")
	case "init":
		runInit(cfg, logger, args)
	case "certs":
		if !sysutil.IsRoot() {
			fatal(fmt.Errorf("certs must run as root"))
		}
		ensureCerts(cfg)
		fmt.Println("✔ TLS certificates ready")
	case "migrate-users":
		fs := flag.NewFlagSet("migrate-users", flag.ExitOnError)
		dry := fs.Bool("dry-run", false, "only list what would be taken over")
		only := fs.String("only", "", "comma-separated account names; default: all regular local accounts")
		_ = fs.Parse(args)
		if !sysutil.IsRoot() {
			fatal(fmt.Errorf("migrate-users must run as root"))
		}
		srv := server.New(cfg, Version, logger)
		_, _, usersSvc := srv.Services()
		var names []string
		if *only != "" {
			names = strings.Split(*only, ",")
		}
		results, err := usersSvc.MigrateLocal(context.Background(), *dry, usersSvc.RecordDir(), names)
		if err != nil {
			fatal(err)
		}
		if len(results) == 0 {
			fmt.Println("no local login accounts to take over")
		}
		failed := 0
		for _, r := range results {
			if r.Err != nil {
				failed++
				fmt.Printf("✘ %s (uid %d): %v\n", r.Name, r.UID, r.Err)
			} else {
				fmt.Printf("✔ %s (uid %d): %s\n", r.Name, r.UID, r.Status)
			}
		}
		if failed > 0 {
			os.Exit(1)
		}
	case "render":
		srv := server.New(cfg, Version, logger)
		_, shares, _ := srv.Services()
		if err := shares.Apply(context.Background()); err != nil {
			fatal(err)
		}
		fmt.Println("smb.conf and exports regenerated")
	case "migrate":
		env := migrate.Env{Cfg: cfg, Store: state.New(cfg.StateDir), Log: logger}
		os.Exit(migrate.CLI(context.Background(), env, Version, args, os.Stdout))
	case "backup":
		if !sysutil.IsRoot() {
			fatal(fmt.Errorf("backup must run as root"))
		}
		o := backup.Options{EtcDir: filepath.Dir(cfg.Path()), StateDir: cfg.StateDir, Version: Version}
		os.Exit(backup.CLI(context.Background(), o, args, os.Stdout))
	case "update":
		if !sysutil.IsRoot() {
			fatal(fmt.Errorf("update must run as root"))
		}
		m := update.New(cfg, cfg.StateDir, Version, runtime.GOARCH, update.SourceFor(cfg), nil, logger, nil)
		os.Exit(m.CLI(context.Background(), args, os.Stdout))
	case "plugin":
		if !sysutil.IsRoot() {
			fatal(fmt.Errorf("plugin must run as root"))
		}
		srv := server.New(cfg, Version, logger)
		os.Exit(plugins.CLI(context.Background(), args, srv.PluginOptions(), os.Stdout))
	case "schedule":
		os.Exit(scheduler.New(state.New(cfg.StateDir), logger).CLI(context.Background(), args, os.Stdout))
	default:
		usage()
		os.Exit(2)
	}
}

func runInit(cfg *config.Config, logger *slog.Logger, args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	adminPw := fs.String("local-admin-password", "", "password for the local emergency administrator")
	adminPwStdin := fs.Bool("local-admin-password-stdin", false, "read the local admin password from stdin")
	_ = fs.Parse(args)
	if !sysutil.IsRoot() {
		fatal(fmt.Errorf("init must run as root"))
	}
	ctx := context.Background()

	// 1. TLS material
	ensureCerts(cfg)
	fmt.Println("✔ TLS certificates ready")

	// 2. local admin password
	if *adminPwStdin {
		*adminPw = strings.TrimSpace(readLine())
	}
	if *adminPw != "" {
		if len(*adminPw) < 8 {
			fatal(fmt.Errorf("local admin password must have at least 8 characters"))
		}
		h, err := auth.HashPassword(*adminPw)
		if err != nil {
			fatal(err)
		}
		cfg.LocalAdmin.PasswordHash = h
		cfg.LocalAdmin.Enabled = true
	}
	if err := cfg.Save(); err != nil {
		fatal(err)
	}

	// 3. directory base entries and Samba domain SID
	srv := server.New(cfg, Version, logger)
	ldapc, shares, _ := srv.Services()
	sid, err := ldapc.EnsureBase()
	if err != nil {
		fatal(fmt.Errorf("prepare LDAP directory: %w", err))
	}
	fmt.Printf("✔ LDAP base entries ready (domain SID %s)\n", sid)

	// 4. Samba: write config, store admin password, align SID
	if err := shares.Apply(ctx); err != nil {
		logger.Warn("render samba/nfs configuration", "err", err)
	}
	if sysutil.CommandExists("smbpasswd") {
		pw, err := cfg.AdminPassword()
		if err != nil {
			fatal(err)
		}
		if _, err := sysutil.RunInput(ctx, pw+"\n"+pw+"\n", "smbpasswd", "-W", "-s"); err != nil {
			logger.Warn("smbpasswd -W", "err", err)
		}
	}
	if sysutil.CommandExists("net") {
		if _, err := sysutil.Run(ctx, "net", "setlocalsid", sid); err != nil {
			logger.Warn("net setlocalsid", "err", err)
		}
		if _, err := sysutil.Run(ctx, "net", "setdomainsid", sid); err != nil {
			logger.Debug("net setdomainsid", "err", err)
		}
	}
	// smbd may have started before the LDAP credentials existed.
	if err := samba.Restart(ctx); err != nil {
		logger.Debug("samba restart", "err", err)
	}
	fmt.Println("✔ Samba configured for LDAP (ldapsam)")
	if err := os.MkdirAll(cfg.LDAP.HomeBase, 0o755); err != nil {
		logger.Warn("create home base", "err", err)
	}
	if err := os.MkdirAll(cfg.Storage.MountBase, 0o755); err != nil {
		logger.Warn("create mount base", "err", err)
	}
	fmt.Println("✔ SimpleNAS initialised")
}

// ensureCerts creates CA and server certificate when missing and deploys
// them to slapd (restarting it only when something changed).
func ensureCerts(cfg *config.Config) {
	caChanged, err := stls.EnsureCA(cfg.HTTPS.CAFile, cfg.HTTPS.CAKey, cfg.Samba.NetbiosName)
	if err != nil {
		fatal(fmt.Errorf("create CA: %w", err))
	}
	if _, err := stls.EnsureServerCert(cfg.HTTPS.CertFile, cfg.HTTPS.KeyFile, cfg.HTTPS.CAFile, cfg.HTTPS.CAKey, stls.DefaultHosts(), false); err != nil {
		fatal(fmt.Errorf("create web certificate: %w", err))
	}
	// slapd gets its own certificate so that user-uploaded web certificates
	// never affect LDAP clients.
	ldapChanged, err := stls.EnsureServerCert(cfg.LDAP.CertFile, cfg.LDAP.KeyFile, cfg.HTTPS.CAFile, cfg.HTTPS.CAKey, stls.DefaultHosts(), false)
	if err != nil {
		fatal(fmt.Errorf("create LDAP certificate: %w", err))
	}
	if caChanged || ldapChanged || !sysutil.FileExists("/etc/ldap/ssl/server.crt") {
		server.DeployLDAPCerts(context.Background(), cfg.LDAP.CertFile, cfg.LDAP.KeyFile, cfg.HTTPS.CAFile)
	}
}

func readPassword(prompt string) string {
	fmt.Fprint(os.Stderr, prompt)
	return strings.TrimSpace(readLine())
}

func readLine() string {
	r := bufio.NewReader(os.Stdin)
	line, _ := r.ReadString('\n')
	return line
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
