// Package ldap manages users and groups in the local OpenLDAP directory,
// including the Samba attributes needed for SMB authentication.
package ldap

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	goldap "github.com/go-ldap/ldap/v3"

	"simplenas/internal/config"
)

// Errors returned by the client.
var (
	ErrNotFound         = errors.New("not found")
	ErrExists           = errors.New("already exists")
	ErrInvalidCreds     = errors.New("invalid credentials")
	ErrDisabled         = errors.New("account disabled")
	ErrInvalidName      = errors.New("invalid name")
	ErrProtected        = errors.New("protected object")
	ErrPasswordTooShort = errors.New("password too short")
)

var nameRe = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)

// MinPasswordLength is enforced for all password changes.
const MinPasswordLength = 8

// User is a directory user with derived SimpleNAS flags.
type User struct {
	Username    string   `json:"username"`
	UID         int      `json:"uid"`
	GID         int      `json:"gid"`
	DisplayName string   `json:"display_name"`
	Email       string   `json:"email,omitempty"`
	Home        string   `json:"home"`
	Shell       string   `json:"shell"`
	Groups      []string `json:"groups"`
	Admin       bool     `json:"admin"`
	Sudo        bool     `json:"sudo"`
	Docker      bool     `json:"docker"`
	LocalLogin  bool     `json:"local_login"`
	Disabled    bool     `json:"disabled"`
	PasswordSet int64    `json:"password_set"`
	SMBPassword bool     `json:"smb_password"` // sambaNTPassword present (false for taken-over local accounts until a password is set)
}

// Group is a POSIX group.
type Group struct {
	Name        string   `json:"name"`
	GID         int      `json:"gid"`
	Description string   `json:"description"`
	Members     []string `json:"members"`
	Builtin     bool     `json:"builtin"`
}

// UserSpec describes a user to create or update.
type UserSpec struct {
	Username    string   `json:"username"`
	DisplayName string   `json:"display_name"`
	Email       string   `json:"email"`
	Password    string   `json:"password,omitempty"`
	Groups      []string `json:"groups"`
	Admin       bool     `json:"admin"`
	Sudo        bool     `json:"sudo"`
	Docker      bool     `json:"docker"`
	LocalLogin  bool     `json:"local_login"`
	Disabled    bool     `json:"disabled"`
}

// GroupSpec describes a group to create or update.
type GroupSpec struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Members     []string `json:"members"`
}

// Client talks to the directory with the admin identity.
type Client struct {
	cfg *config.Config

	mu        sync.Mutex
	domainSID string
	tlsCfg    *tls.Config

	createMu sync.Mutex // serialises uid/gid allocation
}

// New creates a client. Connections are opened per operation.
func New(cfg *config.Config) *Client {
	return &Client{cfg: cfg}
}

func (c *Client) tlsConfig() (*tls.Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tlsCfg != nil {
		return c.tlsCfg, nil
	}
	u, err := url.Parse(c.cfg.LDAP.URI)
	if err != nil {
		return nil, fmt.Errorf("ldap uri: %w", err)
	}
	t := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}
	if c.cfg.LDAP.CAFile != "" {
		pem, err := os.ReadFile(c.cfg.LDAP.CAFile)
		if err == nil {
			pool := x509.NewCertPool()
			if pool.AppendCertsFromPEM(pem) {
				t.RootCAs = pool
			}
		}
	}
	c.tlsCfg = t
	return t, nil
}

// ResetTLS drops the cached TLS configuration (after certificate changes).
func (c *Client) ResetTLS() {
	c.mu.Lock()
	c.tlsCfg = nil
	c.mu.Unlock()
}

func (c *Client) dial() (*goldap.Conn, error) {
	t, err := c.tlsConfig()
	if err != nil {
		return nil, err
	}
	conn, err := goldap.DialURL(c.cfg.LDAP.URI, goldap.DialWithTLSConfig(t))
	if err != nil {
		return nil, fmt.Errorf("connect to LDAP %s: %w", c.cfg.LDAP.URI, err)
	}
	conn.SetTimeout(20 * time.Second)
	return conn, nil
}

// adminConn dials and binds with the admin DN.
func (c *Client) adminConn() (*goldap.Conn, error) {
	pw, err := c.cfg.AdminPassword()
	if err != nil {
		return nil, err
	}
	conn, err := c.dial()
	if err != nil {
		return nil, err
	}
	if err := conn.Bind(c.cfg.LDAP.AdminDN, pw); err != nil {
		conn.Close()
		return nil, fmt.Errorf("LDAP admin bind: %w", err)
	}
	return conn, nil
}

// Ping verifies connectivity and admin credentials.
func (c *Client) Ping() error {
	conn, err := c.adminConn()
	if err != nil {
		return err
	}
	conn.Close()
	return nil
}

func (c *Client) userDN(name string) string {
	return fmt.Sprintf("uid=%s,%s", goldap.EscapeDN(name), c.cfg.UsersDN())
}

func (c *Client) groupDN(name string) string {
	return fmt.Sprintf("cn=%s,%s", goldap.EscapeDN(name), c.cfg.GroupsDN())
}

// ValidName reports whether a user or group name is acceptable.
func ValidName(n string) bool { return nameRe.MatchString(n) }

// BuiltinGroups returns the names of groups SimpleNAS manages itself.
func (c *Client) BuiltinGroups() []string {
	l := c.cfg.LDAP
	return []string{l.UsersGroup, l.AdminGroup, l.SudoGroup, l.DockerGroup}
}

func (c *Client) isBuiltin(name string) bool {
	for _, g := range c.BuiltinGroups() {
		if g == name {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- domain

// DomainSID returns the Samba domain SID stored in the directory.
func (c *Client) DomainSID() (string, error) {
	c.mu.Lock()
	sid := c.domainSID
	c.mu.Unlock()
	if sid != "" {
		return sid, nil
	}
	conn, err := c.adminConn()
	if err != nil {
		return "", err
	}
	defer conn.Close()
	sid, err = c.domainSIDConn(conn)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.domainSID = sid
	c.mu.Unlock()
	return sid, nil
}

func (c *Client) domainSIDConn(conn *goldap.Conn) (string, error) {
	req := goldap.NewSearchRequest(c.cfg.LDAP.BaseDN, goldap.ScopeSingleLevel, goldap.NeverDerefAliases, 0, 0, false,
		"(objectClass=sambaDomain)", []string{"sambaSID", "sambaDomainName"}, nil)
	res, err := conn.Search(req)
	if err != nil {
		return "", fmt.Errorf("search sambaDomain: %w", err)
	}
	for _, e := range res.Entries {
		if e.GetAttributeValue("sambaDomainName") == c.cfg.Samba.NetbiosName {
			return e.GetAttributeValue("sambaSID"), nil
		}
	}
	if len(res.Entries) > 0 {
		return res.Entries[0].GetAttributeValue("sambaSID"), nil
	}
	return "", fmt.Errorf("no sambaDomain entry in directory; run 'simplenas init'")
}

// EnsureBase creates the OUs, the Samba domain entry and the builtin groups
// if missing. It returns the domain SID in use.
func (c *Client) EnsureBase() (string, error) {
	conn, err := c.adminConn()
	if err != nil {
		return "", err
	}
	defer conn.Close()

	for _, ou := range []string{c.cfg.LDAP.UsersOU, c.cfg.LDAP.GroupsOU} {
		name := strings.TrimPrefix(ou, "ou=")
		add := goldap.NewAddRequest(ou+","+c.cfg.LDAP.BaseDN, nil)
		add.Attribute("objectClass", []string{"top", "organizationalUnit"})
		add.Attribute("ou", []string{name})
		if err := conn.Add(add); err != nil && !goldap.IsErrorWithCode(err, goldap.LDAPResultEntryAlreadyExists) {
			return "", fmt.Errorf("create %s: %w", ou, err)
		}
	}

	sid, err := c.domainSIDConn(conn)
	if err != nil || sid == "" {
		sid, err = NewDomainSID()
		if err != nil {
			return "", err
		}
		dn := fmt.Sprintf("sambaDomainName=%s,%s", goldap.EscapeDN(c.cfg.Samba.NetbiosName), c.cfg.LDAP.BaseDN)
		add := goldap.NewAddRequest(dn, nil)
		add.Attribute("objectClass", []string{"top", "sambaDomain"})
		add.Attribute("sambaDomainName", []string{c.cfg.Samba.NetbiosName})
		add.Attribute("sambaSID", []string{sid})
		add.Attribute("sambaAlgorithmicRidBase", []string{"1000"})
		add.Attribute("sambaNextUserRid", []string{"1000"})
		add.Attribute("sambaNextGroupRid", []string{"1000"})
		add.Attribute("sambaMinPwdLength", []string{strconv.Itoa(MinPasswordLength)})
		add.Attribute("sambaPwdHistoryLength", []string{"0"})
		add.Attribute("sambaLogonToChgPwd", []string{"0"})
		add.Attribute("sambaMaxPwdAge", []string{"-1"})
		add.Attribute("sambaMinPwdAge", []string{"0"})
		add.Attribute("sambaLockoutDuration", []string{"30"})
		add.Attribute("sambaLockoutObservationWindow", []string{"30"})
		add.Attribute("sambaLockoutThreshold", []string{"0"})
		add.Attribute("sambaForceLogoff", []string{"-1"})
		add.Attribute("sambaRefuseMachinePwdChange", []string{"0"})
		if err := conn.Add(add); err != nil && !goldap.IsErrorWithCode(err, goldap.LDAPResultEntryAlreadyExists) {
			return "", fmt.Errorf("create sambaDomain: %w", err)
		}
	}
	c.mu.Lock()
	c.domainSID = sid
	c.mu.Unlock()

	l := c.cfg.LDAP
	builtins := []struct {
		name string
		gid  int
		rid  int
		desc string
	}{
		{l.UsersGroup, 10000, RIDDomainUsers, "All SimpleNAS users (Domain Users)"},
		{l.AdminGroup, 10001, RIDDomainAdmins, "SimpleNAS web UI administrators (Domain Admins)"},
		{l.SudoGroup, 10002, GroupRID(10002), "Members may use sudo on the NAS"},
		{l.DockerGroup, 10003, GroupRID(10003), "Members may use the Docker socket"},
	}
	for _, g := range builtins {
		add := goldap.NewAddRequest(c.groupDN(g.name), nil)
		add.Attribute("objectClass", []string{"top", "posixGroup", "sambaGroupMapping"})
		add.Attribute("cn", []string{g.name})
		add.Attribute("gidNumber", []string{strconv.Itoa(g.gid)})
		add.Attribute("description", []string{g.desc})
		add.Attribute("sambaSID", []string{fmt.Sprintf("%s-%d", sid, g.rid)})
		add.Attribute("sambaGroupType", []string{"2"})
		if err := conn.Add(add); err != nil && !goldap.IsErrorWithCode(err, goldap.LDAPResultEntryAlreadyExists) {
			return "", fmt.Errorf("create group %s: %w", g.name, err)
		}
	}
	return sid, nil
}

// ---------------------------------------------------------------- users

var userAttrs = []string{"uid", "uidNumber", "gidNumber", "cn", "displayName", "mail",
	"homeDirectory", "loginShell", "sambaAcctFlags", "sambaPwdLastSet", "sambaNTPassword"}

func (c *Client) entryToUser(e *goldap.Entry, groups []string) *User {
	u := &User{
		Username:    e.GetAttributeValue("uid"),
		DisplayName: e.GetAttributeValue("displayName"),
		Email:       e.GetAttributeValue("mail"),
		Home:        e.GetAttributeValue("homeDirectory"),
		Shell:       e.GetAttributeValue("loginShell"),
		Groups:      groups,
	}
	if u.DisplayName == "" {
		u.DisplayName = e.GetAttributeValue("cn")
	}
	u.UID, _ = strconv.Atoi(e.GetAttributeValue("uidNumber"))
	u.GID, _ = strconv.Atoi(e.GetAttributeValue("gidNumber"))
	u.PasswordSet, _ = strconv.ParseInt(e.GetAttributeValue("sambaPwdLastSet"), 10, 64)
	u.SMBPassword = e.GetAttributeValue("sambaNTPassword") != ""
	flags := e.GetAttributeValue("sambaAcctFlags")
	u.Disabled = strings.Contains(flags, "D")
	u.LocalLogin = u.Shell != "" && u.Shell != c.cfg.LDAP.NoLoginShell && !strings.HasSuffix(u.Shell, "/false")
	if groups == nil {
		u.Groups = []string{}
	}
	for _, g := range groups {
		switch g {
		case c.cfg.LDAP.AdminGroup:
			u.Admin = true
		case c.cfg.LDAP.SudoGroup:
			u.Sudo = true
		case c.cfg.LDAP.DockerGroup:
			u.Docker = true
		}
	}
	return u
}

// membership returns a map user -> sorted group names.
func (c *Client) membership(conn *goldap.Conn) (map[string][]string, error) {
	req := goldap.NewSearchRequest(c.cfg.GroupsDN(), goldap.ScopeSingleLevel, goldap.NeverDerefAliases, 0, 0, false,
		"(objectClass=posixGroup)", []string{"cn", "memberUid"}, nil)
	res, err := conn.Search(req)
	if err != nil {
		return nil, fmt.Errorf("search groups: %w", err)
	}
	m := map[string][]string{}
	for _, e := range res.Entries {
		cn := e.GetAttributeValue("cn")
		for _, u := range e.GetAttributeValues("memberUid") {
			m[u] = append(m[u], cn)
		}
	}
	for k := range m {
		sort.Strings(m[k])
	}
	return m, nil
}

// ListUsers returns all users sorted by name.
func (c *Client) ListUsers() ([]*User, error) {
	conn, err := c.adminConn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	members, err := c.membership(conn)
	if err != nil {
		return nil, err
	}
	req := goldap.NewSearchRequest(c.cfg.UsersDN(), goldap.ScopeSingleLevel, goldap.NeverDerefAliases, 0, 0, false,
		"(objectClass=posixAccount)", userAttrs, nil)
	res, err := conn.Search(req)
	if err != nil {
		return nil, fmt.Errorf("search users: %w", err)
	}
	users := make([]*User, 0, len(res.Entries))
	for _, e := range res.Entries {
		u := c.entryToUser(e, members[e.GetAttributeValue("uid")])
		users = append(users, u)
	}
	sort.Slice(users, func(i, j int) bool { return users[i].Username < users[j].Username })
	return users, nil
}

func (c *Client) findUser(conn *goldap.Conn, name string) (*goldap.Entry, error) {
	req := goldap.NewSearchRequest(c.cfg.UsersDN(), goldap.ScopeSingleLevel, goldap.NeverDerefAliases, 1, 0, false,
		fmt.Sprintf("(&(objectClass=posixAccount)(uid=%s))", goldap.EscapeFilter(name)), userAttrs, nil)
	res, err := conn.Search(req)
	if err != nil {
		if goldap.IsErrorWithCode(err, goldap.LDAPResultNoSuchObject) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("search user: %w", err)
	}
	if len(res.Entries) == 0 {
		return nil, ErrNotFound
	}
	return res.Entries[0], nil
}

func (c *Client) userGroups(conn *goldap.Conn, name string) ([]string, error) {
	req := goldap.NewSearchRequest(c.cfg.GroupsDN(), goldap.ScopeSingleLevel, goldap.NeverDerefAliases, 0, 0, false,
		fmt.Sprintf("(&(objectClass=posixGroup)(memberUid=%s))", goldap.EscapeFilter(name)), []string{"cn"}, nil)
	res, err := conn.Search(req)
	if err != nil {
		return nil, fmt.Errorf("search memberships: %w", err)
	}
	out := make([]string, 0, len(res.Entries))
	for _, e := range res.Entries {
		out = append(out, e.GetAttributeValue("cn"))
	}
	sort.Strings(out)
	return out, nil
}

// GetUser returns one user.
func (c *Client) GetUser(name string) (*User, error) {
	conn, err := c.adminConn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	e, err := c.findUser(conn, name)
	if err != nil {
		return nil, err
	}
	groups, err := c.userGroups(conn, name)
	if err != nil {
		return nil, err
	}
	return c.entryToUser(e, groups), nil
}

func (c *Client) nextID(conn *goldap.Conn, base, filter, attr string, min int) (int, error) {
	req := goldap.NewSearchRequest(base, goldap.ScopeSingleLevel, goldap.NeverDerefAliases, 0, 0, false,
		filter, []string{attr}, nil)
	res, err := conn.Search(req)
	if err != nil {
		return 0, err
	}
	next := min
	for _, e := range res.Entries {
		n, _ := strconv.Atoi(e.GetAttributeValue(attr))
		if n >= next {
			next = n + 1
		}
	}
	return next, nil
}

func splitName(display, fallback string) (cn, sn, given string) {
	display = strings.TrimSpace(display)
	if display == "" {
		display = fallback
	}
	parts := strings.Fields(display)
	switch len(parts) {
	case 0:
		return fallback, fallback, ""
	case 1:
		return display, parts[0], ""
	default:
		return display, parts[len(parts)-1], strings.Join(parts[:len(parts)-1], " ")
	}
}

// effectiveGroups merges explicit groups with the flag-driven builtin groups.
func (c *Client) effectiveGroups(spec UserSpec) []string {
	l := c.cfg.LDAP
	set := map[string]bool{l.UsersGroup: true}
	for _, g := range spec.Groups {
		if g != "" && !c.isBuiltin(g) {
			set[g] = true
		}
	}
	if spec.Admin {
		set[l.AdminGroup] = true
	}
	if spec.Sudo {
		set[l.SudoGroup] = true
	}
	if spec.Docker {
		set[l.DockerGroup] = true
	}
	out := make([]string, 0, len(set))
	for g := range set {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

func (c *Client) shellFor(spec UserSpec) string {
	if spec.LocalLogin && !spec.Disabled {
		return c.cfg.LDAP.DefaultShell
	}
	return c.cfg.LDAP.NoLoginShell
}

func acctFlags(disabled bool) string {
	if disabled {
		return "[DU         ]"
	}
	return "[U          ]"
}

// CreateUser adds a new user. Home directory creation is the caller's job.
func (c *Client) CreateUser(spec UserSpec) (*User, error) {
	if !ValidName(spec.Username) {
		return nil, ErrInvalidName
	}
	if len(spec.Password) < MinPasswordLength {
		return nil, ErrPasswordTooShort
	}
	c.createMu.Lock()
	defer c.createMu.Unlock()
	conn, err := c.adminConn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := c.findUser(conn, spec.Username); err == nil {
		return nil, ErrExists
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	sid, err := c.domainSIDConn(conn)
	if err != nil {
		return nil, err
	}
	uid, err := c.nextID(conn, c.cfg.UsersDN(), "(objectClass=posixAccount)", "uidNumber", c.cfg.LDAP.UIDMin)
	if err != nil {
		return nil, err
	}
	usersGroup, err := c.findGroup(conn, c.cfg.LDAP.UsersGroup)
	if err != nil {
		return nil, fmt.Errorf("users group %s: %w", c.cfg.LDAP.UsersGroup, err)
	}
	gid, _ := strconv.Atoi(usersGroup.GetAttributeValue("gidNumber"))

	ssha, err := SSHA(spec.Password)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	cn, sn, given := splitName(spec.DisplayName, spec.Username)
	home := c.cfg.LDAP.HomeBase + "/" + spec.Username

	add := goldap.NewAddRequest(c.userDN(spec.Username), nil)
	add.Attribute("objectClass", []string{"top", "person", "organizationalPerson", "inetOrgPerson",
		"posixAccount", "shadowAccount", "sambaSamAccount"})
	add.Attribute("uid", []string{spec.Username})
	add.Attribute("cn", []string{cn})
	add.Attribute("sn", []string{sn})
	if given != "" {
		add.Attribute("givenName", []string{given})
	}
	add.Attribute("displayName", []string{cn})
	if strings.TrimSpace(spec.Email) != "" {
		add.Attribute("mail", []string{strings.TrimSpace(spec.Email)})
	}
	add.Attribute("uidNumber", []string{strconv.Itoa(uid)})
	add.Attribute("gidNumber", []string{strconv.Itoa(gid)})
	add.Attribute("homeDirectory", []string{home})
	add.Attribute("loginShell", []string{c.shellFor(spec)})
	add.Attribute("userPassword", []string{ssha})
	add.Attribute("shadowLastChange", []string{strconv.FormatInt(now/86400, 10)})
	add.Attribute("shadowMax", []string{"99999"})
	add.Attribute("shadowWarning", []string{"7"})
	add.Attribute("sambaSID", []string{fmt.Sprintf("%s-%d", sid, UserRID(uid))})
	add.Attribute("sambaPrimaryGroupSID", []string{fmt.Sprintf("%s-%d", sid, RIDDomainUsers)})
	add.Attribute("sambaAcctFlags", []string{acctFlags(spec.Disabled)})
	add.Attribute("sambaNTPassword", []string{NTHash(spec.Password)})
	add.Attribute("sambaPwdLastSet", []string{strconv.FormatInt(now, 10)})
	if err := conn.Add(add); err != nil {
		if goldap.IsErrorWithCode(err, goldap.LDAPResultEntryAlreadyExists) {
			return nil, ErrExists
		}
		return nil, fmt.Errorf("add user: %w", err)
	}
	if err := c.setGroups(conn, spec.Username, c.effectiveGroups(spec)); err != nil {
		return nil, err
	}
	return c.GetUser(spec.Username)
}

// ImportSpec describes a local account that is taken over into the directory.
// Unlike UserSpec it keeps the numeric ids, home, shell and the crypt(3)
// password hash of the account, so file ownership and logins keep working.
type ImportSpec struct {
	Username    string
	DisplayName string
	UID         int
	Home, Shell string
	CryptHash   string // hash from /etc/shadow; "" leaves the account without a password
	Admin       bool
	Sudo        bool
	Docker      bool
}

// ImportUser adds a directory entry for an existing local account. slapd
// verifies {CRYPT} hashes with the system crypt(3), so the old password keeps
// working for SSH, sudo and the web UI. SMB needs an NT hash that cannot be
// derived from a crypt hash, so sambaNTPassword stays unset until a password
// is set through SimpleNAS. The primary group becomes the users group like
// for every other account: Samba (ldapsam:trusted) insists on a directory
// group there, and a local private group cannot be one.
func (c *Client) ImportUser(spec ImportSpec) (*User, error) {
	if !ValidName(spec.Username) {
		return nil, ErrInvalidName
	}
	if spec.UID <= 0 || spec.Home == "" || spec.Shell == "" {
		return nil, errors.New("import: uid, home and shell are required")
	}
	c.createMu.Lock()
	defer c.createMu.Unlock()
	conn, err := c.adminConn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := c.findUser(conn, spec.Username); err == nil {
		return nil, ErrExists
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	sid, err := c.domainSIDConn(conn)
	if err != nil {
		return nil, err
	}
	usersGroup, err := c.findGroup(conn, c.cfg.LDAP.UsersGroup)
	if err != nil {
		return nil, fmt.Errorf("users group %s: %w", c.cfg.LDAP.UsersGroup, err)
	}
	gid, _ := strconv.Atoi(usersGroup.GetAttributeValue("gidNumber"))
	now := time.Now().Unix()
	cn, sn, given := splitName(spec.DisplayName, spec.Username)

	add := goldap.NewAddRequest(c.userDN(spec.Username), nil)
	add.Attribute("objectClass", []string{"top", "person", "organizationalPerson", "inetOrgPerson",
		"posixAccount", "shadowAccount", "sambaSamAccount"})
	add.Attribute("uid", []string{spec.Username})
	add.Attribute("cn", []string{cn})
	add.Attribute("sn", []string{sn})
	if given != "" {
		add.Attribute("givenName", []string{given})
	}
	add.Attribute("displayName", []string{cn})
	add.Attribute("uidNumber", []string{strconv.Itoa(spec.UID)})
	add.Attribute("gidNumber", []string{strconv.Itoa(gid)})
	add.Attribute("homeDirectory", []string{spec.Home})
	add.Attribute("loginShell", []string{spec.Shell})
	if spec.CryptHash != "" {
		add.Attribute("userPassword", []string{"{CRYPT}" + spec.CryptHash})
	}
	add.Attribute("shadowLastChange", []string{strconv.FormatInt(now/86400, 10)})
	add.Attribute("shadowMax", []string{"99999"})
	add.Attribute("shadowWarning", []string{"7"})
	add.Attribute("sambaSID", []string{fmt.Sprintf("%s-%d", sid, UserRID(spec.UID))})
	add.Attribute("sambaPrimaryGroupSID", []string{fmt.Sprintf("%s-%d", sid, RIDDomainUsers)})
	add.Attribute("sambaAcctFlags", []string{acctFlags(false)})
	add.Attribute("sambaPwdLastSet", []string{"0"})
	if err := conn.Add(add); err != nil {
		if goldap.IsErrorWithCode(err, goldap.LDAPResultEntryAlreadyExists) {
			return nil, ErrExists
		}
		return nil, fmt.Errorf("add user: %w", err)
	}
	groups := c.effectiveGroups(UserSpec{Admin: spec.Admin, Sudo: spec.Sudo, Docker: spec.Docker})
	if err := c.setGroups(conn, spec.Username, groups); err != nil {
		return nil, err
	}
	return c.GetUser(spec.Username)
}

// UpdateUser changes display name, email, flags and group memberships.
// An empty Password leaves the password untouched.
func (c *Client) UpdateUser(name string, spec UserSpec) (*User, error) {
	conn, err := c.adminConn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	e, err := c.findUser(conn, name)
	if err != nil {
		return nil, err
	}
	cn, sn, given := splitName(spec.DisplayName, name)
	mod := goldap.NewModifyRequest(e.DN, nil)
	mod.Replace("cn", []string{cn})
	mod.Replace("sn", []string{sn})
	mod.Replace("displayName", []string{cn})
	if given != "" {
		mod.Replace("givenName", []string{given})
	} else if len(e.GetAttributeValues("givenName")) > 0 {
		mod.Delete("givenName", nil)
	}
	if m := strings.TrimSpace(spec.Email); m != "" {
		mod.Replace("mail", []string{m})
	} else if e.GetAttributeValue("mail") != "" {
		mod.Delete("mail", nil)
	}
	mod.Replace("loginShell", []string{c.shellFor(spec)})
	mod.Replace("sambaAcctFlags", []string{acctFlags(spec.Disabled)})
	if spec.Password != "" {
		if len(spec.Password) < MinPasswordLength {
			return nil, ErrPasswordTooShort
		}
		ssha, err := SSHA(spec.Password)
		if err != nil {
			return nil, err
		}
		now := time.Now().Unix()
		mod.Replace("userPassword", []string{ssha})
		mod.Replace("sambaNTPassword", []string{NTHash(spec.Password)})
		mod.Replace("sambaPwdLastSet", []string{strconv.FormatInt(now, 10)})
		mod.Replace("shadowLastChange", []string{strconv.FormatInt(now/86400, 10)})
	}
	if err := conn.Modify(mod); err != nil {
		return nil, fmt.Errorf("modify user: %w", err)
	}
	if err := c.setGroups(conn, name, c.effectiveGroups(spec)); err != nil {
		return nil, err
	}
	return c.GetUser(name)
}

// SetPassword changes a user's password (LDAP and Samba hashes).
func (c *Client) SetPassword(name, password string) error {
	if len(password) < MinPasswordLength {
		return ErrPasswordTooShort
	}
	conn, err := c.adminConn()
	if err != nil {
		return err
	}
	defer conn.Close()
	e, err := c.findUser(conn, name)
	if err != nil {
		return err
	}
	ssha, err := SSHA(password)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	mod := goldap.NewModifyRequest(e.DN, nil)
	mod.Replace("userPassword", []string{ssha})
	mod.Replace("sambaNTPassword", []string{NTHash(password)})
	mod.Replace("sambaPwdLastSet", []string{strconv.FormatInt(now, 10)})
	mod.Replace("shadowLastChange", []string{strconv.FormatInt(now/86400, 10)})
	if err := conn.Modify(mod); err != nil {
		return fmt.Errorf("set password: %w", err)
	}
	return nil
}

// UpdateHome changes a user's home directory attribute.
func (c *Client) UpdateHome(name, home string) error {
	conn, err := c.adminConn()
	if err != nil {
		return err
	}
	defer conn.Close()
	mod := goldap.NewModifyRequest(c.userDN(name), nil)
	mod.Replace("homeDirectory", []string{home})
	if err := conn.Modify(mod); err != nil {
		return fmt.Errorf("update home: %w", err)
	}
	return nil
}

// DeleteUser removes the user and all memberships.
func (c *Client) DeleteUser(name string) error {
	conn, err := c.adminConn()
	if err != nil {
		return err
	}
	defer conn.Close()
	e, err := c.findUser(conn, name)
	if err != nil {
		return err
	}
	if err := c.setGroups(conn, name, nil); err != nil {
		return err
	}
	if err := conn.Del(goldap.NewDelRequest(e.DN, nil)); err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	return nil
}

// Authenticate verifies a password by binding as the user.
func (c *Client) Authenticate(name, password string) (*User, error) {
	if password == "" || !ValidName(name) {
		return nil, ErrInvalidCreds
	}
	u, err := c.GetUser(name)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrInvalidCreds
		}
		return nil, err
	}
	if u.Disabled {
		return nil, ErrDisabled
	}
	conn, err := c.dial()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := conn.Bind(c.userDN(name), password); err != nil {
		if goldap.IsErrorWithCode(err, goldap.LDAPResultInvalidCredentials) {
			return nil, ErrInvalidCreds
		}
		return nil, fmt.Errorf("bind: %w", err)
	}
	return u, nil
}

// ---------------------------------------------------------------- groups

var groupAttrs = []string{"cn", "gidNumber", "description", "memberUid"}

func (c *Client) entryToGroup(e *goldap.Entry) *Group {
	g := &Group{
		Name:        e.GetAttributeValue("cn"),
		Description: e.GetAttributeValue("description"),
		Members:     e.GetAttributeValues("memberUid"),
	}
	if g.Members == nil {
		g.Members = []string{}
	}
	sort.Strings(g.Members)
	g.GID, _ = strconv.Atoi(e.GetAttributeValue("gidNumber"))
	g.Builtin = c.isBuiltin(g.Name)
	return g
}

func (c *Client) findGroup(conn *goldap.Conn, name string) (*goldap.Entry, error) {
	req := goldap.NewSearchRequest(c.cfg.GroupsDN(), goldap.ScopeSingleLevel, goldap.NeverDerefAliases, 1, 0, false,
		fmt.Sprintf("(&(objectClass=posixGroup)(cn=%s))", goldap.EscapeFilter(name)), groupAttrs, nil)
	res, err := conn.Search(req)
	if err != nil {
		if goldap.IsErrorWithCode(err, goldap.LDAPResultNoSuchObject) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("search group: %w", err)
	}
	if len(res.Entries) == 0 {
		return nil, ErrNotFound
	}
	return res.Entries[0], nil
}

// ListGroups returns all groups sorted by name.
func (c *Client) ListGroups() ([]*Group, error) {
	conn, err := c.adminConn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	req := goldap.NewSearchRequest(c.cfg.GroupsDN(), goldap.ScopeSingleLevel, goldap.NeverDerefAliases, 0, 0, false,
		"(objectClass=posixGroup)", groupAttrs, nil)
	res, err := conn.Search(req)
	if err != nil {
		return nil, fmt.Errorf("search groups: %w", err)
	}
	groups := make([]*Group, 0, len(res.Entries))
	for _, e := range res.Entries {
		groups = append(groups, c.entryToGroup(e))
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	return groups, nil
}

// GetGroup returns one group.
func (c *Client) GetGroup(name string) (*Group, error) {
	conn, err := c.adminConn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	e, err := c.findGroup(conn, name)
	if err != nil {
		return nil, err
	}
	return c.entryToGroup(e), nil
}

// CreateGroup adds a group with Samba group mapping.
func (c *Client) CreateGroup(spec GroupSpec) (*Group, error) {
	if !ValidName(spec.Name) {
		return nil, ErrInvalidName
	}
	c.createMu.Lock()
	defer c.createMu.Unlock()
	conn, err := c.adminConn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := c.findGroup(conn, spec.Name); err == nil {
		return nil, ErrExists
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	sid, err := c.domainSIDConn(conn)
	if err != nil {
		return nil, err
	}
	gid, err := c.nextID(conn, c.cfg.GroupsDN(), "(objectClass=posixGroup)", "gidNumber", c.cfg.LDAP.GIDMin)
	if err != nil {
		return nil, err
	}
	add := goldap.NewAddRequest(c.groupDN(spec.Name), nil)
	add.Attribute("objectClass", []string{"top", "posixGroup", "sambaGroupMapping"})
	add.Attribute("cn", []string{spec.Name})
	add.Attribute("gidNumber", []string{strconv.Itoa(gid)})
	if d := strings.TrimSpace(spec.Description); d != "" {
		add.Attribute("description", []string{d})
	}
	add.Attribute("sambaSID", []string{fmt.Sprintf("%s-%d", sid, GroupRID(gid))})
	add.Attribute("sambaGroupType", []string{"2"})
	if members := uniqueSorted(spec.Members); len(members) > 0 {
		add.Attribute("memberUid", members)
	}
	if err := conn.Add(add); err != nil {
		if goldap.IsErrorWithCode(err, goldap.LDAPResultEntryAlreadyExists) {
			return nil, ErrExists
		}
		return nil, fmt.Errorf("add group: %w", err)
	}
	return c.GetGroup(spec.Name)
}

// UpdateGroup replaces description and members.
func (c *Client) UpdateGroup(name string, spec GroupSpec) (*Group, error) {
	conn, err := c.adminConn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	e, err := c.findGroup(conn, name)
	if err != nil {
		return nil, err
	}
	mod := goldap.NewModifyRequest(e.DN, nil)
	if d := strings.TrimSpace(spec.Description); d != "" {
		mod.Replace("description", []string{d})
	} else if e.GetAttributeValue("description") != "" {
		mod.Delete("description", nil)
	}
	members := uniqueSorted(spec.Members)
	if len(members) > 0 {
		mod.Replace("memberUid", members)
	} else if len(e.GetAttributeValues("memberUid")) > 0 {
		mod.Delete("memberUid", nil)
	}
	if len(mod.Changes) > 0 {
		if err := conn.Modify(mod); err != nil {
			return nil, fmt.Errorf("modify group: %w", err)
		}
	}
	return c.GetGroup(name)
}

// DeleteGroup removes a non-builtin group.
func (c *Client) DeleteGroup(name string) error {
	if c.isBuiltin(name) {
		return ErrProtected
	}
	conn, err := c.adminConn()
	if err != nil {
		return err
	}
	defer conn.Close()
	e, err := c.findGroup(conn, name)
	if err != nil {
		return err
	}
	if err := conn.Del(goldap.NewDelRequest(e.DN, nil)); err != nil {
		return fmt.Errorf("delete group: %w", err)
	}
	return nil
}

// setGroups makes the user a member of exactly the given groups.
func (c *Client) setGroups(conn *goldap.Conn, user string, want []string) error {
	current, err := c.userGroups(conn, user)
	if err != nil {
		return err
	}
	wantSet := map[string]bool{}
	for _, g := range want {
		wantSet[g] = true
	}
	curSet := map[string]bool{}
	for _, g := range current {
		curSet[g] = true
	}
	for g := range wantSet {
		if curSet[g] {
			continue
		}
		mod := goldap.NewModifyRequest(c.groupDN(g), nil)
		mod.Add("memberUid", []string{user})
		if err := conn.Modify(mod); err != nil {
			if goldap.IsErrorWithCode(err, goldap.LDAPResultAttributeOrValueExists) {
				continue
			}
			if goldap.IsErrorWithCode(err, goldap.LDAPResultNoSuchObject) {
				return fmt.Errorf("group %s: %w", g, ErrNotFound)
			}
			return fmt.Errorf("add %s to %s: %w", user, g, err)
		}
	}
	for g := range curSet {
		if wantSet[g] {
			continue
		}
		mod := goldap.NewModifyRequest(c.groupDN(g), nil)
		mod.Delete("memberUid", []string{user})
		if err := conn.Modify(mod); err != nil && !goldap.IsErrorWithCode(err, goldap.LDAPResultNoSuchAttribute) {
			return fmt.Errorf("remove %s from %s: %w", user, g, err)
		}
	}
	return nil
}

func uniqueSorted(in []string) []string {
	set := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" {
			set[s] = true
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
