// Package nfs renders the exports file and reloads the NFS server.
package nfs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"simplenas/internal/config"
	"simplenas/internal/sysutil"
)

// Client is one export target.
type Client struct {
	Host      string
	ReadWrite bool
}

// Export is one exported path.
type Export struct {
	Path    string
	Clients []Client
}

// Render produces the exports file content.
func Render(exports []Export) string {
	var b strings.Builder
	b.WriteString("# Managed by SimpleNAS. Manual edits are overwritten.\n")
	for _, e := range exports {
		if len(e.Clients) == 0 {
			continue
		}
		fmt.Fprintf(&b, "%q", e.Path)
		for _, c := range e.Clients {
			mode := "ro"
			if c.ReadWrite {
				mode = "rw"
			}
			fmt.Fprintf(&b, " %s(%s,sync,no_subtree_check,root_squash,insecure,sec=sys)", c.Host, mode)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Apply writes the exports file and re-exports.
func Apply(ctx context.Context, cfg *config.Config, exports []Export) error {
	path := cfg.NFS.ExportsFile
	if path == "" {
		path = "/etc/exports.d/simplenas.exports"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	changed, err := sysutil.WriteFileIfChanged(path, []byte(Render(exports)), 0o644)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	if !sysutil.CommandExists("exportfs") {
		return nil
	}
	if active, _ := sysutil.UnitState(ctx, "nfs-server.service"); active != "active" {
		if len(exports) > 0 {
			_ = sysutil.Systemctl(ctx, "enable", "--now", "nfs-server")
		} else {
			return nil
		}
	}
	_, err = sysutil.Run(ctx, "exportfs", "-ra")
	return err
}

// Status reports whether the NFS server is active.
func Status(ctx context.Context) bool {
	active, _ := sysutil.UnitState(ctx, "nfs-server.service")
	return active == "active"
}
