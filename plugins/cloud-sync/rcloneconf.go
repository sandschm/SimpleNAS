package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"simplenas/pkg/pluginapi"
)

// ----- rclone.conf (INI) model

// kv is one line of a section; Key "" marks a raw line (comment, blank)
// that is written back unchanged.
type kv struct {
	Key   string
	Value string
}

// section is one remote in rclone.conf.
type section struct {
	Name  string
	Lines []kv
}

// Get returns the value of key.
func (s *section) Get(key string) (string, bool) {
	for _, l := range s.Lines {
		if l.Key == key {
			return l.Value, true
		}
	}
	return "", false
}

// Set replaces or appends key.
func (s *section) Set(key, value string) {
	for i, l := range s.Lines {
		if l.Key == key {
			s.Lines[i].Value = value
			return
		}
	}
	s.Lines = append(s.Lines, kv{Key: key, Value: value})
}

// Delete removes key.
func (s *section) Delete(key string) {
	out := s.Lines[:0]
	for _, l := range s.Lines {
		if l.Key != key {
			out = append(out, l)
		}
	}
	s.Lines = out
}

// Keys lists the keys in file order.
func (s *section) Keys() []string {
	var out []string
	for _, l := range s.Lines {
		if l.Key != "" {
			out = append(out, l.Key)
		}
	}
	return out
}

// Type is the backend type of the remote.
func (s *section) Type() string {
	t, _ := s.Get("type")
	return t
}

// rcloneConf is a parsed rclone.conf.
type rcloneConf struct {
	Preamble []string // lines before the first section
	Sections []*section
}

var sectionRe = regexp.MustCompile(`^\[(.+)\]\s*$`)

// parseConf parses rclone's INI dialect: [name] sections with "key = value"
// lines; comments start with # or ;.
func parseConf(data []byte) *rcloneConf {
	c := &rcloneConf{}
	var cur *section
	for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimRight(raw, " \t")
		if m := sectionRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			cur = &section{Name: strings.TrimSpace(m[1])}
			c.Sections = append(c.Sections, cur)
			continue
		}
		if cur == nil {
			if strings.TrimSpace(line) != "" {
				c.Preamble = append(c.Preamble, line)
			}
			continue
		}
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, ";") {
			if trim != "" {
				cur.Lines = append(cur.Lines, kv{Value: line})
			}
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			cur.Lines = append(cur.Lines, kv{Value: line})
			continue
		}
		cur.Lines = append(cur.Lines, kv{Key: strings.TrimSpace(key), Value: strings.TrimSpace(val)})
	}
	return c
}

// String renders the file in rclone's format.
func (c *rcloneConf) String() string {
	var b strings.Builder
	for _, l := range c.Preamble {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	if len(c.Preamble) > 0 && len(c.Sections) > 0 {
		b.WriteByte('\n')
	}
	for i, s := range c.Sections {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "[%s]\n", s.Name)
		for _, l := range s.Lines {
			if l.Key == "" {
				b.WriteString(l.Value)
			} else {
				fmt.Fprintf(&b, "%s = %s", l.Key, l.Value)
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// Section finds a remote by name.
func (c *rcloneConf) Section(name string) *section {
	for _, s := range c.Sections {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// Put replaces a section of the same name or appends it.
func (c *rcloneConf) Put(sec *section) {
	for i, s := range c.Sections {
		if s.Name == sec.Name {
			c.Sections[i] = sec
			return
		}
	}
	c.Sections = append(c.Sections, sec)
}

// Remove deletes a section; false when it did not exist.
func (c *rcloneConf) Remove(name string) bool {
	for i, s := range c.Sections {
		if s.Name == name {
			c.Sections = append(c.Sections[:i], c.Sections[i+1:]...)
			return true
		}
	}
	return false
}

// ----- store

// errNotFound marks a missing remote or task.
var errNotFound = errors.New("not found")

// confStore serialises access to rclone.conf. rclone itself rewrites the
// file when it refreshes OAuth tokens, so every change here is a short
// read-modify-write under the lock.
type confStore struct {
	path string
	mu   sync.Mutex
}

func newConfStore(path string) *confStore { return &confStore{path: path} }

// Path is the file location (passed to rclone as --config).
func (s *confStore) Path() string { return s.path }

// EnsureExists creates an empty 0600 file when there is none.
func (s *confStore) EnsureExists() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(s.path); err == nil {
		return os.Chmod(s.path, 0o600)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(s.path, nil, 0o600)
}

func (s *confStore) load() (*rcloneConf, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &rcloneConf{}, nil
		}
		return nil, err
	}
	return parseConf(data), nil
}

func (s *confStore) save(c *rcloneConf) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(c.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Update applies fn to the current file and writes it back.
func (s *confStore) Update(fn func(c *rcloneConf) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.load()
	if err != nil {
		return err
	}
	if err := fn(c); err != nil {
		return err
	}
	return s.save(c)
}

// Get returns a copy of one remote.
func (s *confStore) Get(name string) (*section, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.load()
	if err != nil {
		return nil, err
	}
	sec := c.Section(name)
	if sec == nil {
		return nil, errNotFound
	}
	cp := &section{Name: sec.Name, Lines: append([]kv(nil), sec.Lines...)}
	return cp, nil
}

// List returns all remotes as API views (secrets masked), sorted by name.
func (s *confStore) List() ([]remoteView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.load()
	if err != nil {
		return nil, err
	}
	out := make([]remoteView, 0, len(c.Sections))
	for _, sec := range c.Sections {
		out = append(out, viewOf(sec))
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// ----- remote types offered by the UI

// remoteField is one form field of a remote type; Key is the rclone option
// name (except for the custom type).
type remoteField struct {
	Key         string             `json:"key"`
	Type        string             `json:"type"` // string | password | int | bool | select | text | path
	Label       pluginapi.Text     `json:"label"`
	Help        pluginapi.Text     `json:"help,omitempty"`
	Placeholder string             `json:"placeholder,omitempty"`
	Required    bool               `json:"required,omitempty"`
	Secret      bool               `json:"secret,omitempty"`  // masked in views
	Obscure     bool               `json:"obscure,omitempty"` // stored rclone-obscured
	Default     any                `json:"default,omitempty"`
	Options     []pluginapi.Option `json:"options,omitempty"`
}

// remoteType describes one backend the UI can configure.
type remoteType struct {
	Type   string         `json:"type"`
	Label  string         `json:"label"`
	Group  string         `json:"group"` // cloud | server | special
	OAuth  bool           `json:"oauth,omitempty"`
	Help   pluginapi.Text `json:"help,omitempty"`
	Fields []remoteField  `json:"fields"`
}

// customType is the pseudo type for arbitrary rclone backends.
const customType = "custom"

func txt(de, en string) pluginapi.Text { return pluginapi.Text{"de": de, "en": en} }

func opt(value, de, en string) pluginapi.Option {
	return pluginapi.Option{Value: value, Label: txt(de, en)}
}

var tokenField = remoteField{Key: "token", Type: "text", Required: true, Secret: true, Label: txt("OAuth-Token (JSON)", "OAuth token (JSON)"),
	Help: txt("Auf einem Rechner mit Browser rclone installieren und `rclone authorize \"<typ>\"` ausführen; das ausgegebene JSON ({\"access_token\":…}) hier einfügen.", "Install rclone on a computer with a browser, run `rclone authorize \"<type>\"` and paste the printed JSON ({\"access_token\":…}) here.")}
var clientIDField = remoteField{Key: "client_id", Type: "string", Label: txt("Eigene Client-ID (optional)", "Own client ID (optional)"),
	Help: txt("Nur nötig, wenn das Token mit einer eigenen OAuth-App erzeugt wurde.", "Only needed when the token was created with your own OAuth app.")}
var clientSecretField = remoteField{Key: "client_secret", Type: "password", Secret: true, Label: txt("Eigenes Client-Secret (optional)", "Own client secret (optional)")}

var remoteTypes = []remoteType{
	{Type: "s3", Label: "S3 (AWS, MinIO, Wasabi, …)", Group: "cloud", Fields: []remoteField{
		{Key: "provider", Type: "select", Required: true, Default: "AWS", Label: txt("Anbieter", "Provider"), Options: []pluginapi.Option{
			opt("AWS", "Amazon S3", "Amazon S3"), opt("Minio", "MinIO", "MinIO"), opt("Wasabi", "Wasabi", "Wasabi"), opt("Ceph", "Ceph", "Ceph"),
			opt("DigitalOcean", "DigitalOcean Spaces", "DigitalOcean Spaces"), opt("Scaleway", "Scaleway", "Scaleway"), opt("IDrive", "IDrive e2", "IDrive e2"),
			opt("Storj", "Storj", "Storj"), opt("Synology", "Synology C2", "Synology C2"), opt("Cloudflare", "Cloudflare R2", "Cloudflare R2"), opt("Other", "Anderer S3-kompatibler Dienst", "Other S3-compatible service")}},
		{Key: "access_key_id", Type: "string", Required: true, Label: txt("Access Key ID", "Access key ID")},
		{Key: "secret_access_key", Type: "password", Required: true, Secret: true, Label: txt("Secret Access Key", "Secret access key")},
		{Key: "region", Type: "string", Label: txt("Region", "Region"), Placeholder: "eu-central-1", Help: txt("Bei AWS Pflicht; bei anderen Anbietern oft leer oder laut Anbieter.", "Required for AWS; often empty or as documented by other providers.")},
		{Key: "endpoint", Type: "string", Label: txt("Endpunkt", "Endpoint"), Placeholder: "https://s3.example.com", Help: txt("Für MinIO, Wasabi, Ceph und andere Anbieter; bei AWS leer.", "For MinIO, Wasabi, Ceph and other providers; empty for AWS.")},
	}},
	{Type: "b2", Label: "Backblaze B2", Group: "cloud", Fields: []remoteField{
		{Key: "account", Type: "string", Required: true, Label: txt("Key ID (Account)", "Key ID (account)")},
		{Key: "key", Type: "password", Required: true, Secret: true, Label: txt("Application Key", "Application key")},
	}},
	{Type: "azureblob", Label: "Azure Blob Storage", Group: "cloud", Fields: []remoteField{
		{Key: "account", Type: "string", Required: true, Label: txt("Speicherkonto", "Storage account")},
		{Key: "key", Type: "password", Required: true, Secret: true, Label: txt("Zugriffsschlüssel", "Access key")},
	}},
	{Type: "webdav", Label: "WebDAV / Nextcloud / ownCloud", Group: "server", Fields: []remoteField{
		{Key: "url", Type: "string", Required: true, Label: txt("URL", "URL"), Placeholder: "https://cloud.example.com/remote.php/dav/files/BENUTZER/",
			Help: txt("Nextcloud: https://<host>/remote.php/dav/files/<benutzer>/", "Nextcloud: https://<host>/remote.php/dav/files/<user>/")},
		{Key: "vendor", Type: "select", Required: true, Default: "nextcloud", Label: txt("Server", "Server"), Options: []pluginapi.Option{
			opt("nextcloud", "Nextcloud", "Nextcloud"), opt("owncloud", "ownCloud", "ownCloud"), opt("sharepoint", "SharePoint Online", "SharePoint Online"), opt("sharepoint-ntlm", "SharePoint (NTLM)", "SharePoint (NTLM)"), opt("other", "Anderer WebDAV-Server", "Other WebDAV server")}},
		{Key: "user", Type: "string", Label: txt("Benutzer", "User")},
		{Key: "pass", Type: "password", Secret: true, Obscure: true, Label: txt("Passwort / App-Passwort", "Password / app password")},
	}},
	{Type: "sftp", Label: "SFTP (SSH)", Group: "server", Fields: []remoteField{
		{Key: "host", Type: "string", Required: true, Label: txt("Host", "Host")},
		{Key: "port", Type: "int", Default: 22, Label: txt("Port", "Port")},
		{Key: "user", Type: "string", Required: true, Label: txt("Benutzer", "User")},
		{Key: "pass", Type: "password", Secret: true, Obscure: true, Label: txt("Passwort", "Password"), Help: txt("Leer lassen, wenn ein Schlüssel verwendet wird.", "Leave empty when a key is used.")},
		{Key: "key_file", Type: "path", Label: txt("Privater Schlüssel (Datei auf dem NAS)", "Private key (file on the NAS)")},
	}},
	{Type: "ftp", Label: "FTP / FTPS", Group: "server", Fields: []remoteField{
		{Key: "host", Type: "string", Required: true, Label: txt("Host", "Host")},
		{Key: "port", Type: "int", Default: 21, Label: txt("Port", "Port")},
		{Key: "user", Type: "string", Label: txt("Benutzer", "User")},
		{Key: "pass", Type: "password", Secret: true, Obscure: true, Label: txt("Passwort", "Password")},
		{Key: "explicit_tls", Type: "bool", Default: true, Label: txt("Explizites TLS (FTPS, Port 21)", "Explicit TLS (FTPS, port 21)")},
		{Key: "tls", Type: "bool", Default: false, Label: txt("Implizites TLS (Port 990)", "Implicit TLS (port 990)")},
	}},
	{Type: "smb", Label: "SMB / Windows-Freigabe", Group: "server", Fields: []remoteField{
		{Key: "host", Type: "string", Required: true, Label: txt("Host", "Host")},
		{Key: "port", Type: "int", Default: 445, Label: txt("Port", "Port")},
		{Key: "user", Type: "string", Label: txt("Benutzer", "User")},
		{Key: "pass", Type: "password", Secret: true, Obscure: true, Label: txt("Passwort", "Password")},
		{Key: "domain", Type: "string", Label: txt("Domäne", "Domain"), Placeholder: "WORKGROUP"},
	}},
	{Type: "drive", Label: "Google Drive", Group: "cloud", OAuth: true, Fields: []remoteField{
		tokenField,
		{Key: "scope", Type: "select", Default: "drive", Label: txt("Zugriff", "Scope"), Options: []pluginapi.Option{
			opt("drive", "Voller Zugriff", "Full access"), opt("drive.readonly", "Nur lesen", "Read only"), opt("drive.file", "Nur selbst erzeugte Dateien", "Only files created by rclone")}},
		{Key: "root_folder_id", Type: "string", Label: txt("Wurzelordner-ID (optional)", "Root folder ID (optional)")},
		{Key: "team_drive", Type: "string", Label: txt("Geteilte Ablage (ID, optional)", "Shared drive (ID, optional)")},
		clientIDField, clientSecretField,
	}},
	{Type: "onedrive", Label: "Microsoft OneDrive", Group: "cloud", OAuth: true, Fields: []remoteField{
		tokenField,
		{Key: "drive_type", Type: "select", Required: true, Default: "personal", Label: txt("Laufwerkstyp", "Drive type"), Options: []pluginapi.Option{
			opt("personal", "Persönlich", "Personal"), opt("business", "Business", "Business"), opt("documentLibrary", "SharePoint-Dokumentbibliothek", "SharePoint document library")}},
		{Key: "drive_id", Type: "string", Required: true, Label: txt("Laufwerks-ID", "Drive ID"), Help: txt("Nach dem Einfügen des Tokens über „Laufwerke ermitteln“ ausfüllen lassen.", "Use “Discover drives” after pasting the token.")},
		clientIDField, clientSecretField,
	}},
	{Type: "dropbox", Label: "Dropbox", Group: "cloud", OAuth: true, Fields: []remoteField{tokenField, clientIDField, clientSecretField}},
	{Type: "pcloud", Label: "pCloud", Group: "cloud", OAuth: true, Fields: []remoteField{
		tokenField,
		{Key: "hostname", Type: "select", Default: "api.pcloud.com", Label: txt("Region", "Region"), Options: []pluginapi.Option{opt("api.pcloud.com", "Global (US)", "Global (US)"), opt("eapi.pcloud.com", "Europa", "Europe")}},
	}},
	{Type: "box", Label: "Box", Group: "cloud", OAuth: true, Fields: []remoteField{tokenField, clientIDField, clientSecretField}},
	{Type: "yandex", Label: "Yandex Disk", Group: "cloud", OAuth: true, Fields: []remoteField{tokenField, clientIDField, clientSecretField}},
	{Type: "mega", Label: "MEGA", Group: "cloud", Fields: []remoteField{
		{Key: "user", Type: "string", Required: true, Label: txt("E-Mail", "Email")},
		{Key: "pass", Type: "password", Required: true, Secret: true, Obscure: true, Label: txt("Passwort", "Password")},
	}},
	{Type: "crypt", Label: "Verschlüsselt (crypt) / Encrypted", Group: "special",
		Help: txt("Verschlüsselt Dateinamen und Inhalte clientseitig und legt sie in einem anderen Remote ab. Passwort gut aufbewahren: ohne es sind die Daten verloren.", "Encrypts file names and contents on the NAS and stores them in another remote. Keep the password safe: without it the data is lost."),
		Fields: []remoteField{
			{Key: "remote", Type: "string", Required: true, Label: txt("Ziel-Remote und Pfad", "Target remote and path"), Placeholder: "gdrive:backup-encrypted",
				Help: txt("Ein bereits angelegtes Remote, gefolgt von Doppelpunkt und Ordner.", "An existing remote followed by a colon and a folder.")},
			{Key: "password", Type: "password", Required: true, Secret: true, Obscure: true, Label: txt("Passwort", "Password")},
			{Key: "password2", Type: "password", Secret: true, Obscure: true, Label: txt("Salt (zweites Passwort, optional)", "Salt (second password, optional)")},
			{Key: "filename_encryption", Type: "select", Default: "standard", Label: txt("Dateinamen", "File names"), Options: []pluginapi.Option{
				opt("standard", "Verschlüsseln", "Encrypt"), opt("obfuscate", "Verschleiern", "Obfuscate"), opt("off", "Klartext (nur Inhalte verschlüsseln)", "Plain (encrypt contents only)")}},
			{Key: "directory_name_encryption", Type: "bool", Default: true, Label: txt("Ordnernamen verschlüsseln", "Encrypt directory names")},
		}},
	{Type: customType, Label: "Eigener rclone-Typ / Custom rclone type", Group: "special",
		Help: txt("Beliebiges rclone-Backend: Typ und Optionen wie in rclone.conf (eine Option je Zeile, `schlüssel = wert`). Passwörter vorher über „Verschleiern“ in das rclone-Format bringen.", "Any rclone backend: type and options as in rclone.conf (one option per line, `key = value`). Run passwords through “Obscure” first."),
		Fields: []remoteField{
			{Key: "rclone_type", Type: "string", Required: true, Label: txt("rclone-Typ", "rclone type"), Placeholder: "seafile"},
			{Key: "extra", Type: "text", Label: txt("Optionen", "Options"), Placeholder: "url = https://…\nuser = …\npass = <obscured>"},
		}},
}

func remoteTypeByName(t string) *remoteType {
	for i := range remoteTypes {
		if remoteTypes[i].Type == t {
			return &remoteTypes[i]
		}
	}
	return nil
}

// genericSecretKeys are masked in views of remotes whose type the UI does
// not know.
var genericSecretKeys = map[string]bool{
	"pass": true, "password": true, "password2": true, "token": true, "key": true, "secret_access_key": true, "client_secret": true,
	"access_grant": true, "api_key": true, "auth_key": true, "service_account_credentials": true, "sas_url": true, "session_token": true,
	"encryption_key": true, "private_key": true, "key_pem": true, "trust_token": true, "cookies": true, "app_key": true, "secret": true,
}

var remoteNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// validRemoteName accepts a conservative subset of what rclone allows so
// that names are safe on the command line and in paths.
func validRemoteName(name string) bool { return remoteNameRe.MatchString(name) }

// remoteView is a remote as the API shows it.
type remoteView struct {
	Name   string         `json:"name"`
	Type   string         `json:"type"`   // rclone type
	Form   string         `json:"form"`   // remote type the editor uses (custom for unknown)
	Known  bool           `json:"known"`  // true when the UI has a form for Type
	Fields map[string]any `json:"fields"` // secrets masked
}

// viewOf converts a section to its masked API view.
func viewOf(sec *section) remoteView {
	v := remoteView{Name: sec.Name, Type: sec.Type(), Fields: map[string]any{}}
	rt := remoteTypeByName(v.Type)
	if rt == nil {
		// unknown backend → the custom form: type + the other keys as lines
		v.Form = customType
		var lines []string
		for _, k := range sec.Keys() {
			if k == "type" {
				continue
			}
			val, _ := sec.Get(k)
			if genericSecretKeys[k] && val != "" {
				val = pluginapi.SecretPlaceholder
			}
			lines = append(lines, k+" = "+val)
		}
		v.Fields["rclone_type"] = v.Type
		v.Fields["extra"] = strings.Join(lines, "\n")
		return v
	}
	v.Form = rt.Type
	v.Known = true
	for _, f := range rt.Fields {
		val, ok := sec.Get(f.Key)
		switch {
		case !ok:
			if f.Default != nil {
				v.Fields[f.Key] = f.Default
			}
		case f.Secret && val != "":
			v.Fields[f.Key] = pluginapi.SecretPlaceholder
		case f.Type == "bool":
			v.Fields[f.Key] = strings.EqualFold(val, "true")
		case f.Type == "int":
			if n, err := strconv.Atoi(val); err == nil {
				v.Fields[f.Key] = n
			} else {
				v.Fields[f.Key] = val
			}
		default:
			v.Fields[f.Key] = val
		}
	}
	return v
}

// buildSection turns form values into a section. prev (may be nil) supplies
// the stored values for secret fields that arrive as the placeholder.
func buildSection(name string, rt *remoteType, fields map[string]any, prev *section) (*section, error) {
	sec := &section{Name: name}
	if rt.Type == customType {
		return buildCustomSection(sec, fields, prev)
	}
	sec.Set("type", rt.Type)
	for _, f := range rt.Fields {
		raw, present := fields[f.Key]
		val := ""
		if present && raw != nil {
			switch x := raw.(type) {
			case bool:
				val = strconv.FormatBool(x)
			case float64:
				val = strconv.FormatInt(int64(x), 10)
			case json.Number:
				val = x.String()
			case string:
				val = strings.TrimSpace(x)
			default:
				return nil, &pluginapi.FieldError{Field: f.Key, Msg: "unsupported value"}
			}
		}
		if strings.ContainsAny(val, "\x00\r") || (f.Type != "text" && strings.Contains(val, "\n")) {
			return nil, &pluginapi.FieldError{Field: f.Key, Msg: "must not contain control characters"}
		}
		if val == pluginapi.SecretPlaceholder {
			if prev != nil {
				if old, ok := prev.Get(f.Key); ok {
					sec.Set(f.Key, old)
					continue
				}
			}
			val = ""
		}
		if val == "" {
			if f.Required {
				return nil, &pluginapi.FieldError{Field: f.Key, Msg: "required"}
			}
			continue
		}
		switch f.Type {
		case "int":
			if _, err := strconv.Atoi(val); err != nil {
				return nil, &pluginapi.FieldError{Field: f.Key, Msg: "must be a whole number"}
			}
		case "select":
			ok := false
			for _, o := range f.Options {
				if o.Value == val {
					ok = true
				}
			}
			if !ok {
				return nil, &pluginapi.FieldError{Field: f.Key, Msg: "must be one of the offered options"}
			}
		case "path":
			if !strings.HasPrefix(val, "/") {
				return nil, &pluginapi.FieldError{Field: f.Key, Msg: "must be an absolute path"}
			}
		}
		if f.Key == "token" {
			var tok map[string]any
			if err := json.Unmarshal([]byte(val), &tok); err != nil || tok["access_token"] == nil {
				return nil, &pluginapi.FieldError{Field: f.Key, Msg: "must be the token JSON printed by rclone authorize ({\"access_token\": …})"}
			}
			// rclone stores the token compact on one line
			b, _ := json.Marshal(tok)
			val = string(b)
		}
		if f.Obscure {
			ob, err := obscure(val)
			if err != nil {
				return nil, err
			}
			val = ob
		}
		sec.Set(f.Key, val)
	}
	return sec, nil
}

// buildCustomSection handles the custom pseudo type: rclone_type plus free
// "key = value" lines. Lines whose value is the placeholder keep the stored
// value.
func buildCustomSection(sec *section, fields map[string]any, prev *section) (*section, error) {
	t, _ := fields["rclone_type"].(string)
	t = strings.TrimSpace(t)
	if t == "" {
		return nil, &pluginapi.FieldError{Field: "rclone_type", Msg: "required"}
	}
	if !regexp.MustCompile(`^[a-z0-9_-]{1,40}$`).MatchString(t) {
		return nil, &pluginapi.FieldError{Field: "rclone_type", Msg: "must be an rclone backend name (lowercase letters, digits, - or _)"}
	}
	if t == customType {
		return nil, &pluginapi.FieldError{Field: "rclone_type", Msg: "that is not an rclone backend"}
	}
	sec.Set("type", t)
	extra, _ := fields["extra"].(string)
	for i, line := range strings.Split(strings.ReplaceAll(extra, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			return nil, &pluginapi.FieldError{Field: "extra", Msg: fmt.Sprintf("line %d: section headers are not allowed", i+1)}
		}
		key, val, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if !ok || !regexp.MustCompile(`^[a-z0-9_]{1,64}$`).MatchString(key) {
			return nil, &pluginapi.FieldError{Field: "extra", Msg: fmt.Sprintf("line %d: expected key = value", i+1)}
		}
		if key == "type" {
			return nil, &pluginapi.FieldError{Field: "extra", Msg: fmt.Sprintf("line %d: set the type in the field above", i+1)}
		}
		if strings.ContainsAny(val, "\x00") {
			return nil, &pluginapi.FieldError{Field: "extra", Msg: fmt.Sprintf("line %d: control characters", i+1)}
		}
		if val == pluginapi.SecretPlaceholder {
			if prev != nil {
				if old, ok := prev.Get(key); ok {
					sec.Set(key, old)
					continue
				}
			}
			return nil, &pluginapi.FieldError{Field: "extra", Msg: fmt.Sprintf("line %d: the placeholder has no stored value", i+1)}
		}
		sec.Set(key, val)
	}
	return sec, nil
}
