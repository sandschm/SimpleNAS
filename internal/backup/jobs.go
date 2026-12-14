package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"simplenas/internal/scheduler"
)

// Job kinds the backup package contributes to the scheduler.
const (
	KindBackup = "core.backup"
	KindPrune  = "core.prune-backups"
)

// Job pairs a scheduler kind with its handler.
type Job struct {
	Kind    scheduler.Kind
	Handler scheduler.Handler
}

// Jobs returns the scheduler job kinds core.backup and core.prune-backups
// bound to the given options. The scheduler registers them at start-up.
func Jobs(o Options) []Job {
	return []Job{
		{
			Kind: scheduler.Kind{
				Kind:        KindBackup,
				Label:       map[string]string{"de": "Sicherung erstellen", "en": "Create backup"},
				Description: map[string]string{"de": "Sichert Konfiguration, Zustand und LDAP-Verzeichnis nach " + o.outDir() + ".", "en": "Archives configuration, state and the LDAP directory into " + o.outDir() + "."},
				Params: []scheduler.ParamSpec{{
					Key: "reason", Type: scheduler.ParamString,
					Label: map[string]string{"de": "Grund", "en": "Reason"},
					Help:  map[string]string{"de": "Freitext, erscheint in der Liste der Sicherungen.", "en": "Free text shown in the backup list."},
				}},
				Source: "core",
			},
			Handler: backupHandler(o),
		},
		{
			Kind: scheduler.Kind{
				Kind:        KindPrune,
				Label:       map[string]string{"de": "Alte Sicherungen löschen", "en": "Prune backups"},
				Description: map[string]string{"de": "Behält die neuesten N Sicherungen und löscht die übrigen.", "en": "Keeps the newest N backups and deletes the rest."},
				Params: []scheduler.ParamSpec{{
					Key: "keep", Type: scheduler.ParamInt, Default: DefaultKeep, Min: intPtr(1),
					Label: map[string]string{"de": "Behalten", "en": "Keep"},
					Help:  map[string]string{"de": "Anzahl der Sicherungen, die bleiben.", "en": "Number of backups to keep."},
				}},
				Source: "core",
			},
			Handler: pruneHandler(o),
		},
	}
}

func intPtr(i int) *int { return &i }

func backupHandler(o Options) scheduler.Handler {
	return func(ctx context.Context, params json.RawMessage, log func(string)) (string, error) {
		var p struct {
			Reason string `json:"reason"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return "", fmt.Errorf("invalid params: %w", err)
			}
		}
		opts := o
		opts.Reason = strings.TrimSpace(p.Reason)
		if opts.Reason == "" {
			opts.Reason = "scheduled"
		}
		log("creating backup in " + opts.outDir())
		info, err := Create(ctx, opts)
		if err != nil {
			return "", err
		}
		log(fmt.Sprintf("wrote %s (%s, ldap=%v)", info.Name, humanSize(info.Size), info.HasLDAP))
		return fmt.Sprintf("created %s (%s)", info.Name, humanSize(info.Size)), nil
	}
}

func pruneHandler(o Options) scheduler.Handler {
	return func(ctx context.Context, params json.RawMessage, log func(string)) (string, error) {
		var p struct {
			Keep *int `json:"keep"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return "", fmt.Errorf("invalid params: %w", err)
			}
		}
		keep := DefaultKeep
		if p.Keep != nil {
			keep = *p.Keep
		}
		removed, err := Prune(o.outDir(), keep)
		for _, n := range removed {
			log("removed " + n)
		}
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("removed %d backup(s), kept %d", len(removed), keep), nil
	}
}
