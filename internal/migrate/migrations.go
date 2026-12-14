package migrate

import "context"

// Real migrations live here. Add a new one whenever a state document
// changes its format; never edit or remove a migration that has shipped.
//
// Guidelines:
//   - IDs are NNNN-shortname and strictly increasing.
//   - Up must be idempotent and honour env.DryRun (change nothing, only
//     report what would change through env.Log).
//   - Breaking means the new daemon cannot read the state the migration
//     produces with the old binary any more; a rollback then needs the
//     backup install.sh --update created. Mark such migrations Breaking so
//     that the update path demands a confirmed upgrade.

func init() {
	Register(Migration{
		ID:    "0001-baseline",
		Title: "Create the migration ledger",
		Up: func(ctx context.Context, env Env) error {
			// Nothing to change: the first migration only records that the
			// ledger exists from this version on.
			return nil
		},
	})
}
