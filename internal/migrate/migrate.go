// Package migrate applies versioned migrations of the core state and keeps
// a ledger of what has been applied in <state_dir>/schema.json.
//
// A migration is identified by "NNNN-shortname" and applied in ascending ID
// order. Migrations flagged Breaking are only applied when the caller
// explicitly allows an upgrade; a pending breaking migration therefore
// turns an update into an upgrade (see docs/architecture.md, section 5).
package migrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"simplenas/internal/config"
	"simplenas/internal/state"
)

// LedgerDoc is the state document name of the ledger (schema.json).
const LedgerDoc = "schema"

// ErrBreaking is returned by Apply when a breaking migration is pending and
// the caller did not allow an upgrade. Nothing is applied in that case.
var ErrBreaking = errors.New("breaking migrations pending; an upgrade is required")

// Env is what a migration gets to work with. LDAP is the *ldap.Client of
// the daemon when available and nil otherwise (tests, early CLI use); it is
// typed any so that this package does not depend on the LDAP package.
type Env struct {
	Cfg    *config.Config
	Store  *state.Store
	Log    *slog.Logger
	DryRun bool
	LDAP   any
}

// logger returns the environment logger or a discarding one.
func (e Env) logger() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.New(slog.DiscardHandler)
}

// Migration is one versioned change of the core state.
type Migration struct {
	ID       string // "0002-shares-plugins"
	Title    string
	Breaking bool
	Up       func(ctx context.Context, env Env) error
}

// Applied is one ledger entry.
type Applied struct {
	ID      string    `json:"id"`
	Version string    `json:"version"` // core version that applied it
	At      time.Time `json:"at"`
}

// Ledger is the persisted record of applied migrations.
type Ledger struct {
	Applied     []Applied `json:"applied"`
	CoreVersion string    `json:"core_version"`
}

// has reports whether the ledger records id.
func (l *Ledger) has(id string) bool {
	for _, a := range l.Applied {
		if a.ID == id {
			return true
		}
	}
	return false
}

var (
	regMu    sync.Mutex
	registry []Migration
)

// Register adds a migration to the global registry. It panics on duplicate
// IDs or an ID that does not look like NNNN-shortname so that mistakes are
// caught at start-up, not at upgrade time.
func Register(m Migration) {
	if err := validateID(m.ID); err != nil {
		panic(fmt.Sprintf("migrate: %v", err))
	}
	if m.Up == nil {
		panic(fmt.Sprintf("migrate: migration %s has no Up function", m.ID))
	}
	regMu.Lock()
	defer regMu.Unlock()
	for _, r := range registry {
		if r.ID == m.ID {
			panic(fmt.Sprintf("migrate: duplicate migration ID %s", m.ID))
		}
	}
	registry = append(registry, m)
}

// All returns the registered migrations sorted by ID.
func All() []Migration {
	regMu.Lock()
	out := make([]Migration, len(registry))
	copy(out, registry)
	regMu.Unlock()
	sortMigrations(out)
	return out
}

func validateID(id string) error {
	parts := strings.SplitN(id, "-", 2)
	if len(parts) != 2 || len(parts[0]) != 4 || parts[1] == "" {
		return fmt.Errorf("invalid migration ID %q (want NNNN-shortname)", id)
	}
	for _, r := range parts[0] {
		if r < '0' || r > '9' {
			return fmt.Errorf("invalid migration ID %q (want NNNN-shortname)", id)
		}
	}
	for _, r := range parts[1] {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return fmt.Errorf("invalid migration ID %q (shortname must be [a-z0-9-])", id)
		}
	}
	return nil
}

func sortMigrations(ms []Migration) {
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].ID < ms[j].ID })
}

// Runner applies migrations against one environment.
type Runner struct {
	env        Env
	version    string
	migrations []Migration
}

// New returns a runner for the given environment. coreVersion is recorded
// in the ledger. Without explicit migration lists the global registry is
// used; several lists are concatenated (duplicates are an error at Apply).
func New(env Env, coreVersion string, ms ...[]Migration) *Runner {
	var list []Migration
	explicit := false
	for _, m := range ms {
		if m != nil {
			explicit = true
			list = append(list, m...)
		}
	}
	if !explicit {
		list = All()
	}
	sortMigrations(list)
	return &Runner{env: env, version: coreVersion, migrations: list}
}

// Ledger loads the ledger (empty when none exists yet).
func (r *Runner) Ledger() (Ledger, error) {
	var l Ledger
	if r.env.Store == nil {
		return l, errors.New("migrate: no state store")
	}
	if err := r.env.Store.Load(LedgerDoc, &l); err != nil {
		return l, fmt.Errorf("read migration ledger: %w", err)
	}
	return l, nil
}

func (r *Runner) saveLedger(l *Ledger) error {
	l.CoreVersion = r.version
	if err := r.env.Store.Save(LedgerDoc, l); err != nil {
		return fmt.Errorf("write migration ledger: %w", err)
	}
	return nil
}

// Pending returns the migrations not yet recorded in the ledger, in the
// order they would be applied, and whether any of them is breaking.
func (r *Runner) Pending() ([]Migration, bool, error) {
	l, err := r.Ledger()
	if err != nil {
		return nil, false, err
	}
	seen := map[string]bool{}
	var pending []Migration
	breaking := false
	for _, m := range r.migrations {
		if seen[m.ID] {
			return nil, false, fmt.Errorf("migrate: duplicate migration ID %s", m.ID)
		}
		seen[m.ID] = true
		if l.has(m.ID) {
			continue
		}
		pending = append(pending, m)
		if m.Breaking {
			breaking = true
		}
	}
	return pending, breaking, nil
}

// Apply runs the pending migrations in order and records each successful
// one immediately, so a failure leaves the earlier ones applied. When a
// breaking migration is pending and allowBreaking is false nothing is
// applied and ErrBreaking is returned. In dry-run mode the Up functions are
// still called (they must honour env.DryRun) but the ledger is not written.
func (r *Runner) Apply(ctx context.Context, allowBreaking bool) ([]string, error) {
	pending, breaking, err := r.Pending()
	if err != nil {
		return nil, err
	}
	if breaking && !allowBreaking {
		return nil, ErrBreaking
	}
	l, err := r.Ledger()
	if err != nil {
		return nil, err
	}
	log := r.env.logger()
	var applied []string
	for _, m := range pending {
		if err := ctx.Err(); err != nil {
			return applied, err
		}
		log.Info("applying migration", "id", m.ID, "title", m.Title, "breaking", m.Breaking, "dry_run", r.env.DryRun)
		if err := m.Up(ctx, r.env); err != nil {
			return applied, fmt.Errorf("migration %s (%s): %w", m.ID, m.Title, err)
		}
		applied = append(applied, m.ID)
		if r.env.DryRun {
			continue
		}
		l.Applied = append(l.Applied, Applied{ID: m.ID, Version: r.version, At: time.Now().UTC().Truncate(time.Second)})
		if err := r.saveLedger(&l); err != nil {
			return applied, err
		}
	}
	// Keep core_version current even when nothing was pending.
	if !r.env.DryRun && l.CoreVersion != r.version {
		if err := r.saveLedger(&l); err != nil {
			return applied, err
		}
	}
	return applied, nil
}

// Plan renders the pending migrations as human-readable text.
func (r *Runner) Plan() string {
	pending, breaking, err := r.Pending()
	if err != nil {
		return "cannot determine pending migrations: " + err.Error()
	}
	if len(pending) == 0 {
		return "No pending migrations."
	}
	var b strings.Builder
	n := 0
	for _, m := range pending {
		if m.Breaking {
			n++
		}
	}
	fmt.Fprintf(&b, "Pending migrations: %d", len(pending))
	if breaking {
		fmt.Fprintf(&b, " (%d breaking - upgrade required)", n)
	}
	b.WriteString("\n")
	for _, m := range pending {
		fmt.Fprintf(&b, "  %-24s %s", m.ID, m.Title)
		if m.Breaking {
			b.WriteString("  [BREAKING]")
		}
		b.WriteString("\n")
	}
	return b.String()
}
