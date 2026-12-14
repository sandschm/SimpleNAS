package update

import (
	"context"
	"encoding/json"
	"fmt"

	"simplenas/internal/scheduler"
)

// KindCheck is the scheduler job kind of the periodic update check.
const KindCheck = "core.update-check"

// CheckJob returns the scheduler kind and handler for core.update-check.
// The handler checks for a release and, when update.auto_install is set and
// the release is a plain update (never an upgrade), starts the installation.
func (m *Manager) CheckJob() (scheduler.Kind, scheduler.Handler) {
	kind := scheduler.Kind{
		Kind:        KindCheck,
		Label:       map[string]string{"de": "Nach Updates suchen", "en": "Check for updates"},
		Description: map[string]string{"de": "Fragt die Update-Quelle nach einem neuen Release; mit update.auto_install werden Updates (keine Upgrades) sofort eingespielt.", "en": "Asks the update source for a new release; with update.auto_install plain updates (never upgrades) are installed right away."},
		Source:      "core",
	}
	handler := func(ctx context.Context, _ json.RawMessage, log func(string)) (string, error) {
		if m.cfg.Update.Source == "none" {
			return "update source disabled", nil
		}
		v, err := m.Check(ctx)
		if err != nil {
			return "", err
		}
		if v.Latest == nil {
			log("no release published yet")
			return "no release available", nil
		}
		if !v.Available {
			log(fmt.Sprintf("latest release %s, running %s", v.Latest.Version, v.Current))
			return "up to date (" + v.Current + ")", nil
		}
		kindStr := ""
		if v.Kind != nil {
			kindStr = *v.Kind
		}
		log(fmt.Sprintf("%s %s available (running %s)", kindStr, v.Latest.Version, v.Current))
		if kindStr == KindUpgrade {
			return fmt.Sprintf("upgrade %s available (needs manual confirmation)", v.Latest.Version), nil
		}
		if !m.cfg.Update.AutoInstall {
			return fmt.Sprintf("update %s available", v.Latest.Version), nil
		}
		if v.Status.Active {
			return fmt.Sprintf("update %s available; an update is already running", v.Latest.Version), nil
		}
		if err := m.Install(ctx, v.Latest.Version, false); err != nil {
			return "", fmt.Errorf("auto-install %s: %w", v.Latest.Version, err)
		}
		log("install.sh --update started in " + UpdateUnit)
		return fmt.Sprintf("installing update %s", v.Latest.Version), nil
	}
	return kind, handler
}
