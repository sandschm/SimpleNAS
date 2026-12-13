package system

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"simplenas/internal/sysutil"
)

// Service describes a systemd unit for the UI.
type Service struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Active      string `json:"active"`
	Enabled     string `json:"enabled"`
	Exists      bool   `json:"exists"`
	Core        bool   `json:"core"`
}

// coreServices are required by SimpleNAS and cannot be disabled in the UI.
var coreServices = map[string]bool{
	"slapd": true, "sssd": true, "smbd": true, "nmbd": true, "simplenas": true,
}

// ListServices reports the state of the given units.
func ListServices(ctx context.Context, names []string) []Service {
	out := make([]Service, 0, len(names))
	seen := map[string]bool{}
	all := append([]string{"simplenas", "slapd", "sssd", "smbd", "nmbd"}, names...)
	for _, n := range all {
		if seen[n] {
			continue
		}
		seen[n] = true
		unit := n
		if !strings.Contains(unit, ".") {
			unit += ".service"
		}
		s := Service{Name: n, Core: coreServices[n]}
		show, err := sysutil.Run(ctx, "systemctl", "show", unit, "-p", "LoadState,ActiveState,UnitFileState,Description", "--no-pager")
		if err == nil {
			for _, line := range strings.Split(show, "\n") {
				k, v, ok := strings.Cut(line, "=")
				if !ok {
					continue
				}
				switch k {
				case "LoadState":
					s.Exists = v == "loaded"
				case "ActiveState":
					s.Active = v
				case "UnitFileState":
					s.Enabled = v
				case "Description":
					s.Description = v
				}
			}
		}
		if !s.Exists {
			// Optional units that this distribution does not ship (for
			// example wsdd vs. wsdd-server) are noise in the list.
			if !s.Core && n != "simplenas" {
				continue
			}
			s.Active = "not-found"
			s.Enabled = ""
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Core != out[j].Core {
			return out[i].Core
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ServiceAction applies start/stop/restart/enable/disable to a unit.
func ServiceAction(ctx context.Context, name, action string) error {
	if coreServices[name] && (action == "stop" || action == "disable") {
		return fmt.Errorf("%s is required by SimpleNAS and cannot be %sd", name, action)
	}
	switch action {
	case "start", "stop", "restart":
		return sysutil.Systemctl(ctx, action, name)
	case "enable":
		return sysutil.Systemctl(ctx, "enable", "--now", name)
	case "disable":
		return sysutil.Systemctl(ctx, "disable", "--now", name)
	}
	return fmt.Errorf("unknown action %q", action)
}
