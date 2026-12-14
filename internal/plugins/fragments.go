package plugins

import (
	"regexp"
	"strings"
)

// smb.conf keys the core owns; plugin fragments may not override them.
var protectedSMBKeys = map[string]bool{
	"path": true, "include": true, "copy": true, "config file": true,
	"valid users": true, "invalid users": true, "read list": true, "write list": true, "admin users": true,
	"guest ok": true, "guest only": true, "browseable": true, "browsable": true, "read only": true,
	"writable": true, "writeable": true, "write ok": true, "force user": true, "force group": true,
	"available": true, "comment": true,
}

var smbLineRe = regexp.MustCompile(`^([a-z][a-z0-9 :_-]*[a-z0-9])\s*=\s*(.*)$`)

// SanitizeSMB keeps only well-formed "key = value" lines that do not touch
// protected keys. It returns the accepted lines (normalised to
// "key = value") and the rejected ones.
func SanitizeSMB(lines []string) (ok []string, rejected []string) {
	seen := map[string]bool{}
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if len(line) > 512 || strings.ContainsAny(line, "\x00\n\r\t") || strings.HasPrefix(line, "[") || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			rejected = append(rejected, raw)
			continue
		}
		m := smbLineRe.FindStringSubmatch(strings.ToLower(line[:strings.Index(line+"=", "=")]) + line[strings.Index(line+"=", "="):])
		if m == nil {
			rejected = append(rejected, raw)
			continue
		}
		key := strings.Join(strings.Fields(m[1]), " ")
		if protectedSMBKeys[key] || seen[key] {
			rejected = append(rejected, raw)
			continue
		}
		seen[key] = true
		ok = append(ok, key+" = "+strings.TrimSpace(m[2]))
	}
	return ok, rejected
}
