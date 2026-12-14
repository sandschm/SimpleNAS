package backup

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"
)

const cliUsage = `Usage: simplenas backup <command> [options]

  create [--reason TEXT] [--out DIR]   write a new archive (prints its path)
  list                                 list archives, newest first
  restore FILE [--with-ldap]           restore configuration and state from FILE
                                       (--with-ldap also reloads the LDAP directory; slapd is restarted)
  prune [--keep N]                     keep the newest N archives (default 5)
`

// CLI implements `simplenas backup ...` and returns the process exit code.
func CLI(ctx context.Context, o Options, args []string, stdout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, cliUsage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "create":
		fs := flag.NewFlagSet("backup create", flag.ContinueOnError)
		fs.SetOutput(stdout)
		reason := fs.String("reason", "manual", "reason recorded in the archive")
		out := fs.String("out", "", "target directory (default <state_dir>/backups)")
		if err := fs.Parse(rest); err != nil {
			return exitFlag(err)
		}
		opts := o
		opts.Reason = *reason
		if *out != "" {
			opts.OutDir = *out
		}
		info, err := Create(ctx, opts)
		if err != nil {
			fmt.Fprintln(stdout, "error:", err)
			return 1
		}
		// The path is the last line so that scripts can take it with tail -n1.
		fmt.Fprintln(stdout, info.Path)
		return 0

	case "list":
		list, err := List(o.outDir())
		if err != nil {
			fmt.Fprintln(stdout, "error:", err)
			return 1
		}
		if len(list) == 0 {
			fmt.Fprintf(stdout, "no backups in %s\n", o.outDir())
			return 0
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tCREATED\tVERSION\tSIZE\tLDAP\tREASON")
		for _, b := range list {
			ldap := "no"
			if b.HasLDAP {
				ldap = "yes"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", b.Name, b.Created.Local().Format("2006-01-02 15:04:05"), b.Version, humanSize(b.Size), ldap, b.Reason)
		}
		tw.Flush()
		return 0

	case "restore":
		fs := flag.NewFlagSet("backup restore", flag.ContinueOnError)
		fs.SetOutput(stdout)
		withLDAP := fs.Bool("with-ldap", false, "also reload the LDAP directory with slapadd")
		if err := fs.Parse(rest); err != nil {
			return exitFlag(err)
		}
		if fs.NArg() != 1 {
			fmt.Fprint(stdout, cliUsage)
			return 2
		}
		file := fs.Arg(0)
		// A bare archive name refers to the backup directory.
		if filepath.Base(file) == file && NameRe.MatchString(file) {
			file = filepath.Join(o.outDir(), file)
		}
		if err := Restore(ctx, file, o.EtcDir, o.StateDir, *withLDAP, o.runner()); err != nil {
			fmt.Fprintln(stdout, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "restored %s into %s and %s", file, o.EtcDir, o.StateDir)
		if *withLDAP {
			fmt.Fprint(stdout, " (LDAP directory reloaded)")
		}
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "restart the service to pick up the restored state: systemctl restart simplenas")
		return 0

	case "prune":
		fs := flag.NewFlagSet("backup prune", flag.ContinueOnError)
		fs.SetOutput(stdout)
		keep := fs.Int("keep", DefaultKeep, "number of archives to keep")
		if err := fs.Parse(rest); err != nil {
			return exitFlag(err)
		}
		removed, err := Prune(o.outDir(), *keep)
		for _, n := range removed {
			fmt.Fprintln(stdout, "removed", n)
		}
		if err != nil {
			fmt.Fprintln(stdout, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "%d archive(s) removed, %d kept\n", len(removed), *keep)
		return 0

	case "-h", "--help", "help":
		fmt.Fprint(stdout, cliUsage)
		return 0
	}
	fmt.Fprintf(stdout, "backup: unknown command %q\n%s", cmd, cliUsage)
	return 2
}

func exitFlag(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}
