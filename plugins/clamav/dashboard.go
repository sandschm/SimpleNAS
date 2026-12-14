package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"simplenas/pkg/pluginapi"
)

// ageText describes how old something is, for German and English.
func ageText(d time.Duration) (de, en string) {
	h := int(d.Hours())
	switch {
	case h < 1:
		return "weniger als 1 Std.", "less than 1 h"
	case h < 48:
		return fmt.Sprintf("%d Std.", h), fmt.Sprintf("%d h", h)
	}
	return fmt.Sprintf("%d Tage", h/24), fmt.Sprintf("%d days", h/24)
}

// Dashboard is the plugin's tile on the overview page: the five figures of
// the plugin page's header.
func (p *plugin) Dashboard(ctx context.Context) pluginapi.DashboardTile {
	health := p.Health(ctx)
	tile := pluginapi.DashboardTile{Status: health.Status}
	if health.Status != pluginapi.HealthOK {
		tile.Message = pluginapi.Plain(health.Message)
	}
	if !p.state.Get().Installed {
		tile.Items = []pluginapi.DashboardItem{}
		return tile
	}
	info := p.clamdStatus(ctx)
	oa := p.onAccess(ctx, info.Running)
	shares := p.cachedShares(ctx)

	scanner := pluginapi.DashboardItem{Label: txt("Scanner", "Scanner"), Icon: "shield-check", Status: "error", Value: txt("gestoppt", "stopped")}
	if info.Running {
		scanner.Status, scanner.Value = "ok", txt("läuft", "running")
		scanner.Detail = pluginapi.Plain("ClamAV " + info.Engine)
	}

	sigs := pluginapi.DashboardItem{Label: txt("Signaturen", "Signatures"), Icon: "database", Status: "warn", Value: txt("unbekannt", "unknown")}
	if info.DBVersion > 0 {
		sigs.Value, sigs.Status = pluginapi.Plain(strconv.Itoa(info.DBVersion)), "ok"
	}
	if !info.DBTime.IsZero() {
		age := time.Since(info.DBTime)
		de, en := ageText(age)
		if age > time.Duration(p.currentSettings().MaxDBAgeDays)*24*time.Hour {
			sigs.Status, sigs.Detail = "warn", txt("veraltet: "+de+" alt", "outdated: "+en+" old")
		} else {
			sigs.Detail = txt("vor "+de, en+" ago")
		}
	}

	protection := pluginapi.DashboardItem{
		Label: txt("Freigaben mit Zugriffsschutz", "Shares protected on access"), Icon: "lock",
		Value: pluginapi.Plain(fmt.Sprintf("%d / %d", oa.Protected, len(shares))),
	}
	if oa.Engine == engineFanotify {
		protection.Detail = txt("über den Kernel (fanotify)", "through the kernel (fanotify)")
	} else {
		protection.Detail = txt("über das Samba-Modul", "through the Samba module")
	}
	switch {
	case oa.Protected == 0:
	case oa.Working:
		protection.Status = "ok"
	default:
		protection.Status = "error"
	}

	recent := len(p.det.Since(time.Now().Add(-24 * time.Hour)))
	detections := pluginapi.DashboardItem{Label: txt("Funde in 24 h", "Detections in 24 h"), Icon: "bug", Value: pluginapi.Plain(strconv.Itoa(recent)), Status: "ok"}
	if recent > 0 {
		detections.Status = "warn"
	}

	held := len(p.quar.List(p.quar.Stores(ctx, p)))
	quarantine := pluginapi.DashboardItem{Label: txt("In Quarantäne", "In quarantine"), Icon: "archive", Value: pluginapi.Plain(strconv.Itoa(held)), Detail: txt("Datei(en)", "file(s)")}
	if held > 0 {
		quarantine.Status = "warn"
	}

	tile.Items = []pluginapi.DashboardItem{scanner, sigs, protection, detections, quarantine}
	return tile
}
