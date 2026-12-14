package server

import (
	"context"
	"encoding/json"
	"net/http"

	"simplenas/internal/plugins"
	"simplenas/internal/shares"
	"simplenas/internal/system"
	"simplenas/internal/sysutil"
	"simplenas/pkg/pluginapi"
)

// hostServices gives plugins access to the host through the core API.
type hostServices struct{ s *Server }

func (h hostServices) Shares(ctx context.Context) ([]plugins.ShareRecord, error) {
	list, err := h.s.shares.List()
	if err != nil {
		return nil, err
	}
	out := make([]plugins.ShareRecord, 0, len(list))
	for _, sh := range list {
		out = append(out, plugins.ShareRecord{Info: shares.Info(sh), Plugins: sh.Plugins})
	}
	return out, nil
}

func (h hostServices) Mounts(ctx context.Context) ([]pluginapi.MountInfo, error) {
	list, err := h.s.mounts.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]pluginapi.MountInfo, 0, len(list))
	for _, m := range list {
		out = append(out, pluginapi.MountInfo{ID: m.ID, MountPoint: m.MountPoint, FSType: m.FSType, Mounted: m.Mounted, Total: m.Total, Used: m.Used, Label: m.Name})
	}
	return out, nil
}

func (h hostServices) ApplyShares(ctx context.Context) error { return h.s.shares.Apply(ctx) }

func (h hostServices) InstallPackages(ctx context.Context, pkgs []string) ([]string, []string, error) {
	return plugins.InstallAptPackages(ctx, sysutil.Run, h.s.pluginPaths().PackageRecord(), pkgs)
}

func (h hostServices) RemovePackages(ctx context.Context, pkgs []string) error {
	return plugins.RemoveAptPackages(ctx, sysutil.Run, pkgs)
}

func (h hostServices) Systemctl(ctx context.Context, action, unit string) error {
	if action == "daemon-reload" {
		return sysutil.SystemctlDaemonReload(ctx)
	}
	return sysutil.Systemctl(ctx, action, unit)
}

func (h hostServices) UnitDir() string { return h.s.cfg.Storage.UnitDir }

func (s *Server) pluginPaths() plugins.Paths { return plugins.DefaultPaths(s.cfg.StateDir) }

// PluginOptions builds the manager options; the CLI uses them for offline
// operation (daemon not running).
func (s *Server) PluginOptions() plugins.Options {
	return plugins.Options{
		Paths:       s.pluginPaths(),
		Store:       plugins.NewStore(s.store),
		Log:         s.log,
		CoreVersion: s.version,
		Locale:      "de",
		MemoryMB:    system.MemoryTotalMB,
		Jobs:        s.sched,
		Host:        hostServices{s},
		Catalog:     s.cfg.Update.PluginCatalog,
		OnShares:    func(ctx context.Context) error { return s.shares.Apply(ctx) },
	}
}

// identity extracts the caller for plugin proxying.
func (s *Server) identity(r *http.Request) plugins.Identity {
	p := principalFrom(r)
	return plugins.Identity{User: p.Username, Admin: p.IsAdmin(), Groups: p.Groups}
}

// emit sends an event to the plugins (payload marshalled to JSON).
func (s *Server) emit(typ string, payload any) {
	if s.plugins == nil {
		return
	}
	b, err := json.Marshal(payload)
	if err != nil {
		s.log.Warn("marshal plugin event", "type", typ, "err", err)
		return
	}
	s.plugins.Emit(pluginapi.Event{Type: typ, Payload: b})
}

func mountEvent(action string, id string) map[string]any {
	return map[string]any{"action": action, "mount": map[string]any{"id": id}}
}

// maintenance reports a pending condition the UI should show (nil = none).
func (s *Server) maintenance() *string {
	s.maintMu.Lock()
	defer s.maintMu.Unlock()
	if s.maint == "" {
		return nil
	}
	m := s.maint
	return &m
}

// SetMaintenance sets or clears (empty) the maintenance marker.
func (s *Server) SetMaintenance(state string) {
	s.maintMu.Lock()
	s.maint = state
	s.maintMu.Unlock()
}
