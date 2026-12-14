package migrate

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
)

// Exit codes of the migrate command (docs/architecture.md, section 5.5).
const (
	ExitOK       = 0 // nothing pending / applied successfully
	ExitError    = 1
	ExitPending  = 2 // --plan: compatible migrations pending
	ExitBreaking = 3 // --plan: a breaking migration is pending; apply: refused without --upgrade
)

// CLI implements `simplenas migrate [--plan] [--upgrade]` and returns the
// process exit code.
//
//	--plan     list pending migrations: exit 0 none, 2 compatible, 3 breaking
//	--upgrade  also apply breaking migrations
//
// Without --plan the pending migrations are applied: exit 0 on success, 1
// on error (earlier migrations stay recorded), 3 when a breaking migration
// is pending and --upgrade was not given (nothing is applied then).
func CLI(ctx context.Context, env Env, coreVersion string, args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(stdout)
	plan := fs.Bool("plan", false, "only list pending migrations")
	upgrade := fs.Bool("upgrade", false, "also apply breaking migrations")
	dry := fs.Bool("dry-run", false, "run migrations in dry-run mode without recording them")
	fs.Usage = func() {
		fmt.Fprintln(stdout, "Usage: simplenas migrate [--plan] [--upgrade] [--dry-run]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitError
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stdout, "migrate: unexpected argument %q\n", fs.Arg(0))
		return ExitError
	}
	env.DryRun = env.DryRun || *dry
	r := New(env, coreVersion)

	if *plan {
		pending, breaking, err := r.Pending()
		if err != nil {
			fmt.Fprintln(stdout, "error:", err)
			return ExitError
		}
		fmt.Fprint(stdout, r.Plan())
		switch {
		case len(pending) == 0:
			return ExitOK
		case breaking:
			return ExitBreaking
		default:
			return ExitPending
		}
	}

	applied, err := r.Apply(ctx, *upgrade)
	for _, id := range applied {
		if env.DryRun {
			fmt.Fprintf(stdout, "would apply %s\n", id)
		} else {
			fmt.Fprintf(stdout, "applied %s\n", id)
		}
	}
	if err != nil {
		if errors.Is(err, ErrBreaking) {
			fmt.Fprint(stdout, r.Plan())
			fmt.Fprintln(stdout, "refusing to apply breaking migrations without --upgrade")
			return ExitBreaking
		}
		fmt.Fprintln(stdout, "error:", err)
		return ExitError
	}
	if len(applied) == 0 {
		fmt.Fprintln(stdout, "no pending migrations")
	}
	return ExitOK
}
