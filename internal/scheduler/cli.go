package scheduler

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"
	"time"
)

const cliUsage = `usage: simplenas schedule list

  list    show the persisted schedules and their last run
`

// CLI implements the "schedule" subcommand on the persisted state. args
// are the arguments after "schedule" (a leading "schedule" is tolerated).
// Only "list" is supported; kinds are not registered in CLI mode, so
// next-run and orphan information is not shown.
func (s *Scheduler) CLI(_ context.Context, args []string, stdout io.Writer) int {
	if len(args) > 0 && args[0] == "schedule" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprint(stdout, cliUsage)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, cliUsage)
		return 0
	case "list":
		list, err := s.List()
		if err != nil {
			fmt.Fprintln(stdout, "error:", err)
			return 1
		}
		tw := tabwriter.NewWriter(stdout, 0, 8, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tKIND\tCRON\tENABLED\tLAST RUN")
		for _, sc := range list {
			last := "-"
			if lr := sc.LastRun; lr != nil {
				status := "running"
				switch {
				case lr.Skipped:
					status = "skipped"
				case lr.OK != nil && *lr.OK:
					status = "ok"
				case lr.OK != nil:
					status = "failed"
				}
				last = lr.Started.In(s.loc).Format(time.DateTime) + " " + status
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%t\t%s\n", sc.ID, sc.Name, sc.Kind, sc.Cron, sc.Enabled, last)
		}
		_ = tw.Flush()
		return 0
	default:
		fmt.Fprintf(stdout, "unknown subcommand %q\n%s", args[0], cliUsage)
		return 2
	}
}
