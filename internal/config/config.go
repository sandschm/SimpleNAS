// Package config loads and stores the SimpleNAS daemon configuration
// (/etc/simplenas/config.yaml by default).
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const DefaultPath = "/etc/simplenas/config.yaml"

// Config is the complete daemon configuration.
type Config struct {
	StateDir   string           `yaml:"state_dir"`
	HTTP       HTTPConfig       `yaml:"http"`
	HTTPS      HTTPSConfig      `yaml:"https"`
	LDAP       LDAPConfig       `yaml:"ldap"`
	Samba      SambaConfig      `yaml:"samba"`
	NFS        NFSConfig        `yaml:"nfs"`
	Storage    StorageConfig    `yaml:"storage"`
	Docker     DockerConfig     `yaml:"docker"`
	LocalAdmin LocalAdminConfig `yaml:"local_admin"`
	Session    SessionConfig    `yaml:"session"`
	Services   ServicesConfig   `yaml:"services"`
	Update     UpdateConfig     `yaml:"update"`

	path string
}

type HTTPConfig struct {
	Enabled       bool `yaml:"enabled"`
	Port          int  `yaml:"port"`
	RedirectHTTPS bool `yaml:"redirect_https"`
}

type HTTPSConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Port     int    `yaml:"port"`
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
	CAFile   string `yaml:"ca_file"`
	CAKey    string `yaml:"ca_key_file"`
}

type LDAPConfig struct {
	URI               string `yaml:"uri"`
	BaseDN            string `yaml:"base_dn"`
	AdminDN           string `yaml:"admin_dn"`
	AdminPasswordFile string `yaml:"admin_password_file"`
	CAFile            string `yaml:"ca_file"`
	CertFile          string `yaml:"cert_file"`
	KeyFile           string `yaml:"key_file"`
	UsersOU           string `yaml:"users_ou"`
	GroupsOU          string `yaml:"groups_ou"`
	UIDMin            int    `yaml:"uid_min"`
	GIDMin            int    `yaml:"gid_min"`
	UsersGroup        string `yaml:"users_group"`
	AdminGroup        string `yaml:"admin_group"`
	SudoGroup         string `yaml:"sudo_group"`
	DockerGroup       string `yaml:"docker_group"`
	HomeBase          string `yaml:"home_base"`
	DefaultShell      string `yaml:"default_shell"`
	NoLoginShell      string `yaml:"nologin_shell"`
	SkelDir           string `yaml:"skel_dir"`
}

type SambaConfig struct {
	Workgroup    string `yaml:"workgroup"`
	NetbiosName  string `yaml:"netbios_name"`
	ServerString string `yaml:"server_string"`
	ConfFile     string `yaml:"conf_file"`
	HomesShare   bool   `yaml:"homes_share"`
}

type NFSConfig struct {
	ExportsFile    string `yaml:"exports_file"`
	DefaultClients string `yaml:"default_clients"`
}

type StorageConfig struct {
	MountBase      string `yaml:"mount_base"`
	UnitDir        string `yaml:"unit_dir"`
	CredentialsDir string `yaml:"credentials_dir"`
	MdadmConf      string `yaml:"mdadm_conf"`
}

type DockerConfig struct {
	Socket string `yaml:"socket"`
	// ComposeDir holds the compose projects deployed from the web UI, one
	// directory per project.
	ComposeDir string `yaml:"compose_dir"`
}

type LocalAdminConfig struct {
	Enabled      bool   `yaml:"enabled"`
	Username     string `yaml:"username"`
	PasswordHash string `yaml:"password_hash"`
}

type SessionConfig struct {
	TTLHours int `yaml:"ttl_hours"`
}

// ServicesConfig lists optional system services the UI may toggle.
type ServicesConfig struct {
	Optional []string `yaml:"optional"`
}

// UpdateConfig controls where releases and plugins come from.
type UpdateConfig struct {
	Source        string `yaml:"source"`         // github | none
	GitHubRepo    string `yaml:"github_repo"`    // owner/repo
	Channel       string `yaml:"channel"`        // stable | prerelease
	Check         bool   `yaml:"check"`          // daily check via the scheduler
	AutoInstall   bool   `yaml:"auto_install"`   // install updates (never upgrades) automatically
	PluginCatalog string `yaml:"plugin_catalog"` // URL of the plugin catalog JSON, optional
}

// Default returns a configuration populated with sensible defaults.
func Default() *Config {
	host, _ := os.Hostname()
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	if host == "" {
		host = "simplenas"
	}
	return &Config{
		StateDir: "/var/lib/simplenas",
		HTTP:     HTTPConfig{Enabled: true, Port: 80, RedirectHTTPS: true},
		HTTPS: HTTPSConfig{
			Enabled:  true,
			Port:     443,
			CertFile: "/etc/simplenas/tls/server.crt",
			KeyFile:  "/etc/simplenas/tls/server.key",
			CAFile:   "/etc/simplenas/tls/ca.crt",
			CAKey:    "/etc/simplenas/tls/ca.key",
		},
		LDAP: LDAPConfig{
			URI:               "ldaps://localhost",
			BaseDN:            "dc=simplenas,dc=lan",
			AdminDN:           "cn=admin,dc=simplenas,dc=lan",
			AdminPasswordFile: "/etc/simplenas/ldap.secret",
			CAFile:            "/etc/simplenas/tls/ca.crt",
			CertFile:          "/etc/simplenas/tls/ldap.crt",
			KeyFile:           "/etc/simplenas/tls/ldap.key",
			UsersOU:           "ou=users",
			GroupsOU:          "ou=groups",
			UIDMin:            10000,
			GIDMin:            10100,
			UsersGroup:        "nas-users",
			AdminGroup:        "nas-admins",
			SudoGroup:         "nas-sudo",
			DockerGroup:       "nas-docker",
			HomeBase:          "/srv/homes",
			DefaultShell:      "/bin/bash",
			NoLoginShell:      "/usr/sbin/nologin",
			SkelDir:           "/etc/skel",
		},
		Samba: SambaConfig{
			Workgroup:    "WORKGROUP",
			NetbiosName:  strings.ToUpper(host),
			ServerString: "SimpleNAS",
			ConfFile:     "/etc/samba/smb.conf",
			HomesShare:   true,
		},
		NFS: NFSConfig{
			ExportsFile:    "/etc/exports.d/simplenas.exports",
			DefaultClients: "",
		},
		Storage: StorageConfig{
			MountBase:      "/media/simplenas",
			UnitDir:        "/etc/systemd/system",
			CredentialsDir: "/etc/simplenas/credentials",
			MdadmConf:      "/etc/mdadm/mdadm.conf",
		},
		Docker:     DockerConfig{Socket: "/var/run/docker.sock", ComposeDir: "/srv/compose"},
		LocalAdmin: LocalAdminConfig{Enabled: true, Username: "admin"},
		Session:    SessionConfig{TTLHours: 12},
		Services: ServicesConfig{Optional: []string{
			"bluetooth", "hciuart", "wpa_supplicant", "ModemManager",
			"cups", "cups-browsed", "triggerhappy", "snapd", "avahi-daemon",
			"nfs-server", "smbd", "nmbd", "wsdd-server", "wsdd", "docker", "slapd", "sssd",
		}},
		Update: UpdateConfig{Source: "github", GitHubRepo: "sandschm/SimpleNAS", Channel: "stable", Check: true},
	}
}

// Load reads the YAML file at path, applying defaults for missing keys.
// A missing file yields the defaults without error.
func Load(path string) (*Config, error) {
	cfg := Default()
	cfg.path = path
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("read config: %w", err)
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

// Path returns the file this configuration was loaded from.
func (c *Config) Path() string {
	if c.path == "" {
		return DefaultPath
	}
	return c.path
}

// SetPath sets the file used by Save.
func (c *Config) SetPath(p string) { c.path = p }

// Save writes the configuration to its path (mode 0600).
func (c *Config) Save() error {
	data, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	header := "# SimpleNAS configuration. Managed by the SimpleNAS web UI and install.sh.\n"
	p := c.Path()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append([]byte(header), data...), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// UsersDN returns the DN of the users OU.
func (c *Config) UsersDN() string { return c.LDAP.UsersOU + "," + c.LDAP.BaseDN }

// GroupsDN returns the DN of the groups OU.
func (c *Config) GroupsDN() string { return c.LDAP.GroupsOU + "," + c.LDAP.BaseDN }

// AdminPassword reads the LDAP admin password from the secret file.
func (c *Config) AdminPassword() (string, error) {
	b, err := os.ReadFile(c.LDAP.AdminPasswordFile)
	if err != nil {
		return "", fmt.Errorf("read LDAP admin secret: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// Validate checks the configuration for obvious mistakes.
func (c *Config) Validate() error {
	if c.HTTP.Enabled && (c.HTTP.Port < 1 || c.HTTP.Port > 65535) {
		return fmt.Errorf("http.port out of range")
	}
	if c.HTTPS.Enabled && (c.HTTPS.Port < 1 || c.HTTPS.Port > 65535) {
		return fmt.Errorf("https.port out of range")
	}
	if c.HTTP.Enabled && c.HTTPS.Enabled && c.HTTP.Port == c.HTTPS.Port {
		return fmt.Errorf("http and https ports must differ")
	}
	if !c.HTTP.Enabled && !c.HTTPS.Enabled {
		return fmt.Errorf("at least one of http/https must be enabled")
	}
	if c.LDAP.BaseDN == "" {
		return fmt.Errorf("ldap.base_dn is required")
	}
	if !filepath.IsAbs(c.LDAP.HomeBase) {
		return fmt.Errorf("ldap.home_base must be an absolute path")
	}
	switch c.Update.Source {
	case "", "github", "none":
	default:
		return fmt.Errorf("update.source must be github or none")
	}
	switch c.Update.Channel {
	case "", "stable", "prerelease":
	default:
		return fmt.Errorf("update.channel must be stable or prerelease")
	}
	return nil
}
