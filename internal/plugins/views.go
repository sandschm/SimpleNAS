package plugins

import (
	"context"
	"sort"
	"sync"
	"time"

	"simplenas/pkg/pluginapi"
)

const healthMaxAge = 30 * time.Second

// Requirements is the result of the requirement check for the UI.
type Requirements struct {
	OK       bool     `json:"ok"`
	Problems []string `json:"problems"`
}

// View is a plugin as the UI sees it (docs/architecture.md §7.8).
type View struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Version         string            `json:"version"`
	Description     pluginapi.Text    `json:"description"`
	Homepage        string            `json:"homepage,omitempty"`
	Enabled         bool              `json:"enabled"`
	State           State             `json:"state"`
	Error           *string           `json:"error"`
	Health          pluginapi.Health  `json:"health"`
	Nav             *pluginapi.Nav    `json:"nav"`
	UI              pluginapi.UI      `json:"ui"`
	HasSettings     bool              `json:"has_settings"`
	Settings        []pluginapi.Field `json:"settings"`
	ShareOptions    []pluginapi.Field `json:"share_options"`
	Jobs            []pluginapi.Job   `json:"jobs"`
	Requirements    Requirements      `json:"requirements"`
	UpdateAvailable *string           `json:"update_available"`
	InstalledAt     time.Time         `json:"installed_at"`
	Source          string            `json:"source,omitempty"`
}

// ListOptions filter the list for the caller.
type ListOptions struct {
	Admin       bool // non-admins only see plugins with ui.users
	SkipHealth  bool // do not refresh health (fast path)
	UpdateHints map[string]string
}

// List returns all installed plugins.
func (m *Manager) List(ctx context.Context, o ListOptions) []View {
	recs, _ := m.store.Records()
	m.mu.Lock()
	list := make([]*instance, 0, len(m.insts))
	for _, in := range m.insts {
		list = append(list, in)
	}
	m.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].id < list[j].id })
	if !o.SkipHealth {
		m.refreshHealth(ctx, list)
	}
	out := make([]View, 0, len(list))
	for _, in := range list {
		if !o.Admin && !in.manifest.UI.Users {
			continue
		}
		out = append(out, m.view(in, recs[in.id], o.UpdateHints[in.id]))
	}
	return out
}

// Get returns one plugin's view and raw manifest.
func (m *Manager) Get(ctx context.Context, id string) (*View, *pluginapi.Manifest, error) {
	in, ok := m.get(id)
	if !ok {
		return nil, nil, ErrNotFound
	}
	m.refreshHealth(ctx, []*instance{in})
	rec, _ := m.record(id)
	v := m.view(in, rec, "")
	return &v, in.manifest, nil
}

// Manifest returns the installed manifest of a plugin.
func (m *Manager) Manifest(id string) (*pluginapi.Manifest, bool) {
	in, ok := m.get(id)
	if !ok {
		return nil, false
	}
	return in.manifest, true
}

// Log returns the last lines a plugin wrote.
func (m *Manager) Log(id string, tail int) ([]string, error) {
	in, ok := m.get(id)
	if !ok {
		return nil, ErrNotFound
	}
	return in.log.Lines(tail), nil
}

func (m *Manager) view(in *instance, rec *Record, update string) View {
	state, msg, health := in.snapshot()
	v := View{
		ID: in.id, Name: in.manifest.Name, Version: in.manifest.Version, Description: in.manifest.Description,
		Homepage: in.manifest.Homepage, State: state, Health: health, Nav: in.manifest.Nav, UI: in.manifest.UI,
		HasSettings: len(in.manifest.Settings) > 0, Settings: in.manifest.Settings, ShareOptions: in.manifest.ShareOptions,
		Jobs: in.manifest.Jobs, Requirements: Requirements{Problems: []string{}},
	}
	if v.Description == nil {
		v.Description = pluginapi.Text{}
	}
	if v.Settings == nil {
		v.Settings = []pluginapi.Field{}
	}
	if v.ShareOptions == nil {
		v.ShareOptions = []pluginapi.Field{}
	}
	if v.Jobs == nil {
		v.Jobs = []pluginapi.Job{}
	}
	if v.UI.Mode == "" {
		if len(in.manifest.Settings) > 0 {
			v.UI.Mode = "generic"
		} else {
			v.UI.Mode = "none"
		}
	}
	if v.UI.Mode == "iframe" && v.UI.Entry == "" {
		v.UI.Entry = "ui/index.html"
	}
	if msg != "" && (state == StateError || state == StateIncompatible || state == StateRestarting || state == StateStarting) {
		v.Error = &msg
	}
	if v.Health.Status == "" {
		v.Health.Status = "unknown"
	}
	if rec != nil {
		v.Enabled, v.InstalledAt, v.Source = rec.Enabled, rec.InstalledAt, rec.Source
	}
	problems := m.requirementProblems(in.manifest)
	if problems == nil {
		problems = []string{}
	}
	v.Requirements = Requirements{OK: len(problems) == 0, Problems: problems}
	if update != "" {
		v.UpdateAvailable = &update
	}
	return v
}

// refreshHealth polls running plugins whose cached health is stale.
func (m *Manager) refreshHealth(ctx context.Context, list []*instance) {
	var wg sync.WaitGroup
	for _, in := range list {
		in.mu.Lock()
		stale := in.state == StateRunning && time.Since(in.healthAt) > healthMaxAge
		client := in.client
		in.mu.Unlock()
		if !stale || client == nil {
			continue
		}
		wg.Add(1)
		go func(in *instance) {
			defer wg.Done()
			h, err := client.Health(ctx)
			in.mu.Lock()
			defer in.mu.Unlock()
			if err != nil {
				in.health = pluginapi.Health{Status: pluginapi.HealthError, Message: "health check failed: " + err.Error()}
			} else {
				in.health = h
			}
			in.healthAt = time.Now()
		}(in)
	}
	wg.Wait()
}
