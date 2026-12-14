// Package plugins manages external plugin processes: packages under
// /usr/lib/simplenas/plugins, their lifecycle, the protocol client, the
// reverse proxy for plugin APIs and UIs, the core API plugins call back
// into, and the hooks that let plugins extend shares and the scheduler.
// The contract is docs/architecture.md §7 and pkg/pluginapi.
package plugins

import "path/filepath"

// Paths are the directories the manager uses; tests point them at temp dirs.
type Paths struct {
	LibDir   string // /usr/lib/simplenas/plugins
	StateDir string // /var/lib/simplenas
	EtcDir   string // /etc/simplenas
	RunDir   string // /run/simplenas
}

// DefaultPaths are the production locations.
func DefaultPaths(stateDir string) Paths {
	return Paths{LibDir: "/usr/lib/simplenas/plugins", StateDir: stateDir, EtcDir: "/etc/simplenas", RunDir: "/run/simplenas"}
}

// PluginDir is where a plugin package is installed.
func (p Paths) PluginDir(id string) string { return filepath.Join(p.LibDir, id) }

// DataDir is the plugin's working directory.
func (p Paths) DataDir(id string) string { return filepath.Join(p.StateDir, "plugins", id, "data") }

// SecretsDir holds the plugin's own secrets.
func (p Paths) SecretsDir(id string) string { return filepath.Join(p.EtcDir, "plugins", id) }

// Socket is the plugin's protocol socket.
func (p Paths) Socket(id string) string { return filepath.Join(p.RunDir, "plugins", id+".sock") }

// CoreSocket is the core API socket.
func (p Paths) CoreSocket() string { return filepath.Join(p.RunDir, "core.sock") }

// PackageRecord is the file install.sh/uninstall.sh use for installed packages.
func (p Paths) PackageRecord() string { return filepath.Join(p.EtcDir, "installed-packages") }
