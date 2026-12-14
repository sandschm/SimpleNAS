package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"simplenas/internal/scheduler"
)

// KindComposeUpdate is the scheduler job kind that updates one compose
// project (docker compose pull, up -d --remove-orphans).
const KindComposeUpdate = "core.compose-update"

// ComposeUpdateJob returns the scheduler kind and handler for
// core.compose-update. The handler runs UpdateProject for the project named
// in the params and streams the compose output into the run log.
func (c *Client) ComposeUpdateJob() (scheduler.Kind, scheduler.Handler) {
	kind := scheduler.Kind{
		Kind:  KindComposeUpdate,
		Label: map[string]string{"de": "Compose-Projekt aktualisieren", "en": "Update compose project"},
		Description: map[string]string{
			"de": "Zieht neue Images für ein Docker-Compose-Projekt und erstellt dessen Container neu (docker compose pull, up -d --remove-orphans).",
			"en": "Pulls new images for a Docker Compose project and recreates its containers (docker compose pull, up -d --remove-orphans).",
		},
		Params: []scheduler.ParamSpec{
			{
				Key: "project", Type: scheduler.ParamString, Required: true,
				Label: map[string]string{"de": "Compose-Projekt", "en": "Compose project"},
				Help:  map[string]string{"de": "Name des Projekts, wie ihn die Docker-Seite zeigt.", "en": "Project name as shown on the Docker page."},
			},
			{
				Key: "prune", Type: scheduler.ParamBool, Default: false,
				Label: map[string]string{"de": "Alte Images löschen", "en": "Prune old images"},
				Help:  map[string]string{"de": "Führt danach docker image prune -f aus (entfernt ungenutzte Images ohne Tag).", "en": "Runs docker image prune -f afterwards (removes unused, untagged images)."},
			},
		},
		Source: "core",
	}
	handler := func(ctx context.Context, params json.RawMessage, log func(string)) (string, error) {
		var p struct {
			Project string `json:"project"`
			Prune   bool   `json:"prune"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return "", fmt.Errorf("invalid params: %w", err)
			}
		}
		if strings.TrimSpace(p.Project) == "" {
			return "", errors.New("parameter project is required")
		}
		if !c.Available() {
			return "", errors.New("docker is not available (socket missing)")
		}
		out, err := c.UpdateProject(ctx, p.Project, UpdateOptions{Prune: p.Prune, Log: log})
		if err != nil {
			return "", err
		}
		return updateSummary(strings.TrimSpace(p.Project), out), nil
	}
	return kind, handler
}
