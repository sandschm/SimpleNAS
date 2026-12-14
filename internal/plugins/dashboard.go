package plugins

import (
	"context"
	"sort"
	"sync"

	"simplenas/pkg/pluginapi"
)

// DashboardView is one plugin's tile on the overview page.
type DashboardView struct {
	Plugin string         `json:"plugin"`
	Name   string         `json:"name"`
	Nav    *pluginapi.Nav `json:"nav"`
	pluginapi.DashboardTile
}

// Dashboard collects the tiles of all running plugins whose manifest sets
// ui.dashboard. Non-admins only get tiles of plugins with ui.users. A
// plugin that does not answer in time is left out: the overview page must
// not wait for it.
func (m *Manager) Dashboard(ctx context.Context, admin bool) []DashboardView {
	m.mu.Lock()
	list := make([]*instance, 0, len(m.insts))
	for _, in := range m.insts {
		if in.manifest.UI.Dashboard && (admin || in.manifest.UI.Users) && in.isRunning() {
			list = append(list, in)
		}
	}
	m.mu.Unlock()
	out := make([]DashboardView, 0, len(list))
	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for _, in := range list {
		wg.Add(1)
		go func(in *instance) {
			defer wg.Done()
			tile, err := in.client.Dashboard(ctx)
			if err != nil {
				return
			}
			if len(tile.Items) > pluginapi.MaxDashboardItems {
				tile.Items = tile.Items[:pluginapi.MaxDashboardItems]
			}
			if tile.Items == nil {
				tile.Items = []pluginapi.DashboardItem{}
			}
			switch tile.Status {
			case pluginapi.HealthOK, pluginapi.HealthDegraded, pluginapi.HealthError:
			default:
				tile.Status = ""
			}
			mu.Lock()
			out = append(out, DashboardView{Plugin: in.id, Name: in.manifest.Name, Nav: in.manifest.Nav, DashboardTile: tile})
			mu.Unlock()
		}(in)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].Plugin < out[j].Plugin })
	return out
}
