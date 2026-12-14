package update

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

const cliUsage = `Usage: simplenas update <command> [options]

  check                              ask the update source for the latest release
  install [--version V] [--upgrade]  download, verify and start install.sh in simplenas-update.service
  status                             show the state of the last/current run
  rollback                           start install.sh --rollback (previous binary + backup of the last update)
`

// CLI implements `simplenas update ...` and returns the process exit code:
// 0 ok, 1 error, 2 usage, 3 upgrade confirmation required.
func (m *Manager) CLI(ctx context.Context, args []string, stdout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, cliUsage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "check":
		v, err := m.Check(ctx)
		m.printView(stdout, v)
		if err != nil {
			fmt.Fprintln(stdout, "error:", err)
			return 1
		}
		return 0

	case "install":
		fs := flag.NewFlagSet("update install", flag.ContinueOnError)
		fs.SetOutput(stdout)
		ver := fs.String("version", "", "release to install (default: latest)")
		upgrade := fs.Bool("upgrade", false, "allow an upgrade (breaking migrations / new major version)")
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if m.cfg.Update.Source == "none" {
			fmt.Fprintln(stdout, "error: update.source is none; use install.sh --update with a release archive")
			return 1
		}
		if err := m.Install(ctx, *ver, *upgrade); err != nil {
			if errors.Is(err, ErrUpgradeRequired) {
				fmt.Fprintln(stdout, "this release is an upgrade (breaking changes or a new major version)")
				fmt.Fprintln(stdout, "a backup is created automatically; confirm with: simplenas update install --upgrade")
				return 3
			}
			fmt.Fprintln(stdout, "error:", err)
			return 1
		}
		v := m.View(ctx)
		fmt.Fprintf(stdout, "update to %s started in %s\n", v.Status.To, UpdateUnit)
		fmt.Fprintf(stdout, "follow it with: simplenas update status   or   tail -f %s\n", m.InstallLog)
		return 0

	case "status":
		v := m.View(ctx)
		st := v.Status
		fmt.Fprintf(stdout, "phase:    %s", st.Phase)
		if st.Active {
			fmt.Fprint(stdout, " (running)")
		}
		fmt.Fprintln(stdout)
		if st.Message != "" {
			fmt.Fprintf(stdout, "message:  %s\n", st.Message)
		}
		if st.From != "" || st.To != "" {
			fmt.Fprintf(stdout, "versions: %s -> %s (%s)\n", st.From, st.To, st.Mode)
		}
		if st.Started != nil {
			fmt.Fprintf(stdout, "started:  %s\n", st.Started.Local().Format("2006-01-02 15:04:05"))
		}
		if st.Updated != nil {
			fmt.Fprintf(stdout, "updated:  %s\n", st.Updated.Local().Format("2006-01-02 15:04:05"))
		}
		if st.OK != nil {
			fmt.Fprintf(stdout, "ok:       %v\n", *st.OK)
		}
		fmt.Fprintf(stdout, "log:      %s\n", st.Log)
		fmt.Fprintf(stdout, "rollback: %s\n", yesNo(v.RollbackAvailable))
		return 0

	case "rollback":
		if err := m.Rollback(ctx); err != nil {
			fmt.Fprintln(stdout, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "rollback started in %s; follow it with: simplenas update status\n", UpdateUnit)
		return 0

	case "-h", "--help", "help":
		fmt.Fprint(stdout, cliUsage)
		return 0
	}
	fmt.Fprintf(stdout, "update: unknown command %q\n%s", cmd, cliUsage)
	return 2
}

func (m *Manager) printView(w io.Writer, v *View) {
	fmt.Fprintf(w, "current:  %s (%s)\n", v.Current, v.Arch)
	fmt.Fprintf(w, "source:   %s %s, channel %s\n", v.Source, v.Repo, v.Channel)
	if v.CheckedAt != nil {
		fmt.Fprintf(w, "checked:  %s\n", v.CheckedAt.Local().Format("2006-01-02 15:04:05"))
	}
	if v.Latest == nil {
		fmt.Fprintln(w, "latest:   none")
		return
	}
	fmt.Fprintf(w, "latest:   %s (published %s)\n", v.Latest.Version, v.Latest.Published.Local().Format("2006-01-02"))
	if v.Available {
		fmt.Fprintf(w, "status:   %s available", *v.Kind)
		if v.Latest.Breaking {
			fmt.Fprint(w, " (release marked Breaking: yes)")
		}
		fmt.Fprintln(w)
		if notes := strings.TrimSpace(v.Latest.Notes); notes != "" {
			fmt.Fprintln(w, "notes:")
			for _, line := range strings.Split(notes, "\n") {
				fmt.Fprintln(w, "  "+strings.TrimRight(line, "\r"))
			}
		}
	} else {
		fmt.Fprintln(w, "status:   up to date")
	}
}

func yesNo(b bool) string {
	if b {
		return "available"
	}
	return "not available"
}
