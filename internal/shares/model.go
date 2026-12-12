// Package shares holds the share model and applies it to Samba, NFS and
// filesystem ACLs.
package shares

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

// Access level of an ACL entry.
type Access string

const (
	ReadOnly  Access = "ro"
	ReadWrite Access = "rw"
)

// ACLEntry grants access to a user ("user:alice") or group ("group:staff").
type ACLEntry struct {
	Subject string `json:"subject"`
	Access  Access `json:"access"`
}

// Kind returns "user" or "group" and the name.
func (e ACLEntry) Kind() (kind, name string) {
	kind, name, _ = strings.Cut(e.Subject, ":")
	return
}

// NFSClient is an NFS export target.
type NFSClient struct {
	Host   string `json:"host"` // IP, CIDR, hostname or *
	Access Access `json:"access"`
}

// Share is a network share.
type Share struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Path        string      `json:"path"`
	Comment     string      `json:"comment"`
	Enabled     bool        `json:"enabled"`
	Browseable  bool        `json:"browseable"`
	GuestOK     bool        `json:"guest_ok"`
	GuestAccess Access      `json:"guest_access"`
	ACL         []ACLEntry  `json:"acl"`
	SMB         bool        `json:"smb"`
	NFS         bool        `json:"nfs"`
	NFSClients  []NFSClient `json:"nfs_clients"`
	TimeMachine bool        `json:"time_machine"`
	TMMaxGB     int         `json:"time_machine_max_gb"`
	RecycleBin  bool        `json:"recycle_bin"`
	MountID     string      `json:"mount_id,omitempty"`
	Created     time.Time   `json:"created"`
	Updated     time.Time   `json:"updated"`

	// live
	FSType   string `json:"fstype,omitempty"`
	PosixACL bool   `json:"posix_acl"`
	Exists   bool   `json:"exists"`
	Total    uint64 `json:"total,omitempty"`
	Used     uint64 `json:"used,omitempty"`
}

// Spec is the user-editable part of a share.
type Spec struct {
	Name        string      `json:"name"`
	Path        string      `json:"path"`
	Comment     string      `json:"comment"`
	Enabled     *bool       `json:"enabled"`
	Browseable  *bool       `json:"browseable"`
	GuestOK     bool        `json:"guest_ok"`
	GuestAccess Access      `json:"guest_access"`
	ACL         []ACLEntry  `json:"acl"`
	SMB         *bool       `json:"smb"`
	NFS         bool        `json:"nfs"`
	NFSClients  []NFSClient `json:"nfs_clients"`
	TimeMachine bool        `json:"time_machine"`
	TMMaxGB     int         `json:"time_machine_max_gb"`
	RecycleBin  bool        `json:"recycle_bin"`
	MountID     string      `json:"mount_id"`
	CreateDir   bool        `json:"create_dir"`
	ApplyACL    bool        `json:"apply_acl_recursive"`
}

var (
	shareNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]{0,39}$`)
	reserved    = map[string]bool{"global": true, "homes": true, "printers": true, "print$": true, "ipc$": true}
	hostRe      = regexp.MustCompile(`^(\*|[A-Za-z0-9*?._-]+|[0-9]{1,3}(\.[0-9]{1,3}){3}(/[0-9]{1,2})?|[0-9a-fA-F:]+(/[0-9]{1,3})?)$`)
)

// Errors.
var (
	ErrNotFound    = errors.New("share not found")
	ErrInvalidName = errors.New("invalid share name")
	ErrNameTaken   = errors.New("share name already used")
	ErrBadPath     = errors.New("path not allowed")
	ErrBadSubject  = errors.New("unknown ACL subject")
)

// ValidName checks a share name.
func ValidName(n string) bool {
	return shareNameRe.MatchString(n) && !reserved[strings.ToLower(n)] && !strings.HasSuffix(n, " ") && !strings.HasSuffix(n, ".")
}

// ValidHost checks an NFS client spec.
func ValidHost(h string) bool { return hostRe.MatchString(h) }

var forbiddenPrefixes = []string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/boot", "/proc", "/sys", "/dev", "/run",
	"/root", "/var/lib", "/var/log", "/var/cache", "/var/spool", "/snap"}

// PathAllowed rejects system locations.
func PathAllowed(p string) bool {
	if p == "/" || !strings.HasPrefix(p, "/") {
		return false
	}
	for _, f := range forbiddenPrefixes {
		if p == f || strings.HasPrefix(p, f+"/") {
			return false
		}
	}
	return true
}

// Normalize fills defaults and sorts entries.
func (s *Share) Normalize() {
	if s.ACL == nil {
		s.ACL = []ACLEntry{}
	}
	if s.NFSClients == nil {
		s.NFSClients = []NFSClient{}
	}
	if s.GuestAccess == "" {
		s.GuestAccess = ReadOnly
	}
	for i := range s.ACL {
		if s.ACL[i].Access != ReadWrite {
			s.ACL[i].Access = ReadOnly
		}
	}
	for i := range s.NFSClients {
		if s.NFSClients[i].Access != ReadWrite {
			s.NFSClients[i].Access = ReadOnly
		}
	}
}

// Subjects returns user and group names split by access.
func (s *Share) Subjects() (roUsers, rwUsers, roGroups, rwGroups []string) {
	for _, e := range s.ACL {
		kind, name := e.Kind()
		switch {
		case kind == "user" && e.Access == ReadWrite:
			rwUsers = append(rwUsers, name)
		case kind == "user":
			roUsers = append(roUsers, name)
		case kind == "group" && e.Access == ReadWrite:
			rwGroups = append(rwGroups, name)
		case kind == "group":
			roGroups = append(roGroups, name)
		}
	}
	return
}

// Access evaluates the share ACL for a user with the given groups.
func (s *Share) Access(user string, groups []string) (read, write bool) {
	gset := map[string]bool{}
	for _, g := range groups {
		gset[g] = true
	}
	for _, e := range s.ACL {
		kind, name := e.Kind()
		match := (kind == "user" && name == user) || (kind == "group" && gset[name])
		if !match {
			continue
		}
		read = true
		if e.Access == ReadWrite {
			write = true
		}
	}
	if s.GuestOK {
		read = true
		if s.GuestAccess == ReadWrite {
			write = true
		}
	}
	return
}
