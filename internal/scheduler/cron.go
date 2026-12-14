package scheduler

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// cronParser accepts the standard five fields plus descriptors. The
// descriptors are whitelisted separately in parseCron because the parser
// would otherwise also accept @every and the alias forms.
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

var allowedDescriptors = map[string]bool{
	"@hourly":  true,
	"@daily":   true,
	"@weekly":  true,
	"@monthly": true,
	"@yearly":  true,
}

// parseCron parses a five-field expression or one of the allowed
// descriptors and returns the schedule together with the normalized
// (trimmed) expression. Errors wrap ErrInvalidCron.
func parseCron(expr string) (cron.Schedule, string, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, "", fmt.Errorf("%w: expression is empty", ErrInvalidCron)
	}
	if strings.HasPrefix(expr, "@") {
		if !allowedDescriptors[expr] {
			return nil, "", fmt.Errorf("%w: %q is not supported (use @hourly, @daily, @weekly, @monthly or @yearly)", ErrInvalidCron, expr)
		}
	} else {
		if strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ=") {
			return nil, "", fmt.Errorf("%w: time zone prefixes are not supported", ErrInvalidCron)
		}
		if n := len(strings.Fields(expr)); n != 5 {
			return nil, "", fmt.Errorf("%w: expected 5 fields (minute hour day month weekday), found %d", ErrInvalidCron, n)
		}
	}
	sched, err := cronParser.Parse(expr)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidCron, err)
	}
	return sched, expr, nil
}

// checkCron is parseCron plus a check that the expression fires at all
// (e.g. "0 0 30 2 *" never does).
func checkCron(expr string, now time.Time) (cron.Schedule, string, error) {
	sched, norm, err := parseCron(expr)
	if err != nil {
		return nil, "", err
	}
	if sched.Next(now).IsZero() {
		return nil, "", fmt.Errorf("%w: %q never fires", ErrInvalidCron, norm)
	}
	return sched, norm, nil
}
