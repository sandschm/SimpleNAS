// Package pluginapi defines the contract between the SimpleNAS core and
// its plugins: the manifest (plugin.json), the field schema used for
// settings, share options and job parameters, the environment a plugin
// process receives, and the request/response bodies of the plugin
// protocol (served by the plugin) and of the core API (served by the
// core). It has no dependencies on the rest of SimpleNAS so that plugins
// written in Go can import it directly; plugins in other languages follow
// the JSON shapes documented in docs/plugins.md.
package pluginapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Protocol is the protocol version this package describes.
const Protocol = 1

// Environment variables handed to a plugin process.
const (
	EnvPluginID    = "SIMPLENAS_PLUGIN_ID"
	EnvPluginDir   = "SIMPLENAS_PLUGIN_DIR"
	EnvDataDir     = "SIMPLENAS_PLUGIN_DATA_DIR"
	EnvSecretsDir  = "SIMPLENAS_PLUGIN_SECRETS_DIR"
	EnvSocket      = "SIMPLENAS_PLUGIN_SOCKET"
	EnvCoreSocket  = "SIMPLENAS_CORE_SOCKET"
	EnvToken       = "SIMPLENAS_PLUGIN_TOKEN"
	EnvProtocol    = "SIMPLENAS_PROTOCOL"
	EnvCoreVersion = "SIMPLENAS_CORE_VERSION"
	EnvLocale      = "SIMPLENAS_LOCALE"
)

// Headers the core sets on proxied API requests.
const (
	HeaderUser   = "X-SimpleNAS-User"
	HeaderAdmin  = "X-SimpleNAS-Admin"
	HeaderGroups = "X-SimpleNAS-Groups"
)

// SecretPlaceholder is what the core sends to the browser instead of a
// secret value; a settings update carrying it leaves the stored value as is.
const SecretPlaceholder = "••••••"

// FieldType enumerates the field types of settings, share options and job
// parameters.
type FieldType string

// Field types.
const (
	FieldString   FieldType = "string"
	FieldPassword FieldType = "password"
	FieldBool     FieldType = "bool"
	FieldInt      FieldType = "int"
	FieldSelect   FieldType = "select"
	FieldPath     FieldType = "path"
	FieldText     FieldType = "text"
	FieldShare    FieldType = "share" // job params only
	FieldMount    FieldType = "mount" // job params only
)

// Text is a localized string: keys are language codes ("de", "en").
type Text map[string]string

// Get returns the text for locale, falling back to English, then to any.
func (t Text) Get(locale string) string {
	if t == nil {
		return ""
	}
	if s, ok := t[locale]; ok && s != "" {
		return s
	}
	if s, ok := t["en"]; ok && s != "" {
		return s
	}
	for _, s := range t {
		if s != "" {
			return s
		}
	}
	return ""
}

// Option is one choice of a select field.
type Option struct {
	Value string `json:"value"`
	Label Text   `json:"label"`
}

// Field describes one settings/option/parameter field.
type Field struct {
	Key      string    `json:"key"`
	Type     FieldType `json:"type"`
	Label    Text      `json:"label"`
	Help     Text      `json:"help,omitempty"`
	Required bool      `json:"required,omitempty"`
	Default  any       `json:"default,omitempty"`
	Secret   bool      `json:"secret,omitempty"`
	Options  []Option  `json:"options,omitempty"`
	Min      *int      `json:"min,omitempty"`
	Max      *int      `json:"max,omitempty"`
}

// Job is a schedulable job kind offered by a plugin.
type Job struct {
	Kind        string  `json:"kind"`
	Label       Text    `json:"label"`
	Description Text    `json:"description,omitempty"`
	Params      []Field `json:"params,omitempty"`
}

// Requirements a plugin has on the host.
type Requirements struct {
	Core        string   `json:"core,omitempty"`          // version constraint, e.g. ">=0.3.0"
	Arch        []string `json:"arch,omitempty"`          // GOARCH names; empty = any
	MinMemoryMB int      `json:"min_memory_mb,omitempty"` // total RAM
	Commands    []string `json:"commands,omitempty"`      // must exist in PATH
	Units       []string `json:"units,omitempty"`         // systemd units the plugin may control via the core API
}

// Nav is the navigation entry of a plugin in the web UI.
type Nav struct {
	Label Text   `json:"label"`
	Icon  string `json:"icon,omitempty"`
}

// UI describes how the web UI renders the plugin page.
type UI struct {
	Mode      string `json:"mode,omitempty"`      // none | generic | iframe
	Entry     string `json:"entry,omitempty"`     // iframe entry, relative to the plugin dir (default ui/index.html)
	Users     bool   `json:"users,omitempty"`     // non-admin users may open the page and the proxied API
	Dashboard bool   `json:"dashboard,omitempty"` // the plugin serves a tile for the overview page (GET /v1/dashboard)
}

// Manifest is plugin.json.
type Manifest struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Version      string       `json:"version"`
	Protocol     int          `json:"protocol"`
	Exec         string       `json:"exec"`
	Description  Text         `json:"description,omitempty"`
	Homepage     string       `json:"homepage,omitempty"`
	Requires     Requirements `json:"requires,omitempty"`
	Nav          *Nav         `json:"nav,omitempty"`
	UI           UI           `json:"ui,omitempty"`
	Settings     []Field      `json:"settings,omitempty"`
	ShareOptions []Field      `json:"share_options,omitempty"`
	Jobs         []Job        `json:"jobs,omitempty"`
	Events       []string     `json:"events,omitempty"`
}

var (
	idRe      = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	keyRe     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	kindRe    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	versionRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)
)

// ErrInvalidManifest marks manifest validation errors.
var ErrInvalidManifest = errors.New("invalid manifest")

// ValidID reports whether s is an acceptable plugin id.
func ValidID(s string) bool { return idRe.MatchString(s) }

// ParseManifest decodes and validates a manifest.
func ParseManifest(data []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks the manifest for consistency.
func (m *Manifest) Validate() error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidManifest, fmt.Sprintf(format, a...))
	}
	if !ValidID(m.ID) {
		return bad("id %q must match %s", m.ID, idRe)
	}
	if strings.TrimSpace(m.Name) == "" {
		return bad("name is required")
	}
	if !versionRe.MatchString(m.Version) {
		return bad("version %q is not a semantic version", m.Version)
	}
	if m.Protocol != Protocol {
		return bad("protocol %d is not supported (core speaks %d)", m.Protocol, Protocol)
	}
	if m.Exec == "" || strings.HasPrefix(m.Exec, "/") || strings.Contains(m.Exec, "..") {
		return bad("exec must be a relative path inside the plugin directory")
	}
	switch m.UI.Mode {
	case "", "none", "generic", "iframe":
	default:
		return bad("ui.mode %q must be none, generic or iframe", m.UI.Mode)
	}
	if m.UI.Entry != "" && (strings.HasPrefix(m.UI.Entry, "/") || strings.Contains(m.UI.Entry, "..")) {
		return bad("ui.entry must be a relative path inside the plugin directory")
	}
	if m.Nav != nil && m.Nav.Label.Get("en") == "" {
		return bad("nav.label needs at least one language")
	}
	if err := ValidateFields(m.Settings, false); err != nil {
		return bad("settings: %v", err)
	}
	if err := ValidateFields(m.ShareOptions, false); err != nil {
		return bad("share_options: %v", err)
	}
	seen := map[string]bool{}
	for _, j := range m.Jobs {
		if !kindRe.MatchString(j.Kind) {
			return bad("job kind %q must match %s", j.Kind, kindRe)
		}
		if seen[j.Kind] {
			return bad("job kind %q declared twice", j.Kind)
		}
		seen[j.Kind] = true
		if j.Label.Get("en") == "" {
			return bad("job %q needs a label", j.Kind)
		}
		if err := ValidateFields(j.Params, true); err != nil {
			return bad("job %q params: %v", j.Kind, err)
		}
	}
	for _, e := range m.Events {
		if !knownEvents[e] {
			return bad("unknown event %q", e)
		}
	}
	return nil
}

// Event types the core emits.
const (
	EventShareChanged = "share.changed" // payload: {"action":"created|updated|deleted","share":{…}}
	EventMountChanged = "mount.changed" // payload: {"action":"added|removed|mounted|unmounted","mount":{…}}
	EventUserDeleted  = "user.deleted"  // payload: {"username":"…"}
)

var knownEvents = map[string]bool{EventShareChanged: true, EventMountChanged: true, EventUserDeleted: true}

// ValidateFields checks a field list. jobParams allows the share/mount types.
func ValidateFields(fields []Field, jobParams bool) error {
	seen := map[string]bool{}
	for _, f := range fields {
		if !keyRe.MatchString(f.Key) {
			return fmt.Errorf("key %q must match %s", f.Key, keyRe)
		}
		if seen[f.Key] {
			return fmt.Errorf("key %q declared twice", f.Key)
		}
		seen[f.Key] = true
		if f.Label.Get("en") == "" {
			return fmt.Errorf("field %q needs a label", f.Key)
		}
		switch f.Type {
		case FieldString, FieldPassword, FieldBool, FieldInt, FieldPath, FieldText:
		case FieldSelect:
			if len(f.Options) == 0 {
				return fmt.Errorf("select field %q needs options", f.Key)
			}
		case FieldShare, FieldMount:
			if !jobParams {
				return fmt.Errorf("field %q: type %s is only allowed for job parameters", f.Key, f.Type)
			}
		default:
			return fmt.Errorf("field %q has unknown type %q", f.Key, f.Type)
		}
		if f.Secret && f.Type != FieldPassword && f.Type != FieldString && f.Type != FieldText {
			return fmt.Errorf("field %q: only string, password and text fields can be secret", f.Key)
		}
		if f.Default != nil {
			if _, err := CoerceValue(f, f.Default); err != nil {
				return fmt.Errorf("field %q: default %v", f.Key, err)
			}
		}
	}
	return nil
}

// ErrInvalidValue marks value validation errors; FieldError carries the key.
var ErrInvalidValue = errors.New("invalid value")

// FieldError reports which field was wrong.
type FieldError struct {
	Field string
	Msg   string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Msg }

// Unwrap lets errors.Is(err, ErrInvalidValue) work.
func (e *FieldError) Unwrap() error { return ErrInvalidValue }

// CoerceValue converts v (as decoded from JSON) to the canonical Go type of
// the field: string, bool, int (int64 in JSON numbers becomes int). Strings
// are accepted for int ("5") and bool ("true"/"false") so that form input
// round-trips.
func CoerceValue(f Field, v any) (any, error) {
	switch f.Type {
	case FieldString, FieldPassword, FieldPath, FieldText, FieldShare, FieldMount:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("must be a string")
		}
		if f.Type == FieldPath && s != "" && !strings.HasPrefix(s, "/") {
			return nil, fmt.Errorf("must be an absolute path")
		}
		if strings.ContainsAny(s, "\x00\n\r") {
			return nil, fmt.Errorf("must not contain control characters")
		}
		return s, nil
	case FieldBool:
		switch b := v.(type) {
		case bool:
			return b, nil
		case string:
			switch strings.ToLower(b) {
			case "true", "1", "yes", "on":
				return true, nil
			case "false", "0", "no", "off", "":
				return false, nil
			}
		}
		return nil, fmt.Errorf("must be true or false")
	case FieldInt:
		var n int
		switch x := v.(type) {
		case int:
			n = x
		case int64:
			n = int(x)
		case float64:
			if x != float64(int(x)) {
				return nil, fmt.Errorf("must be a whole number")
			}
			n = int(x)
		case json.Number:
			i, err := x.Int64()
			if err != nil {
				return nil, fmt.Errorf("must be a whole number")
			}
			n = int(i)
		case string:
			var err error
			if _, err = fmt.Sscanf(strings.TrimSpace(x), "%d", &n); err != nil || strings.TrimSpace(x) == "" {
				return nil, fmt.Errorf("must be a whole number")
			}
		default:
			return nil, fmt.Errorf("must be a whole number")
		}
		if f.Min != nil && n < *f.Min {
			return nil, fmt.Errorf("must be at least %d", *f.Min)
		}
		if f.Max != nil && n > *f.Max {
			return nil, fmt.Errorf("must be at most %d", *f.Max)
		}
		return n, nil
	case FieldSelect:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("must be a string")
		}
		for _, o := range f.Options {
			if o.Value == s {
				return s, nil
			}
		}
		return nil, fmt.Errorf("must be one of the offered options")
	}
	return nil, fmt.Errorf("unknown field type %q", f.Type)
}

// Defaults returns the default value map of a field list (fields without a
// default get the zero value of their type).
func Defaults(fields []Field) map[string]any {
	out := map[string]any{}
	for _, f := range fields {
		if f.Default != nil {
			if v, err := CoerceValue(f, f.Default); err == nil {
				out[f.Key] = v
				continue
			}
		}
		switch f.Type {
		case FieldBool:
			out[f.Key] = false
		case FieldInt:
			out[f.Key] = 0
		default:
			out[f.Key] = ""
		}
	}
	return out
}

// ValidateValues checks values against fields and returns the coerced map
// with defaults filled in. Unknown keys are rejected. A required field may
// not be empty (string "" / nil).
func ValidateValues(fields []Field, values map[string]any) (map[string]any, error) {
	out := Defaults(fields)
	known := map[string]Field{}
	for _, f := range fields {
		known[f.Key] = f
	}
	for k, v := range values {
		f, ok := known[k]
		if !ok {
			return nil, &FieldError{Field: k, Msg: "unknown field"}
		}
		if v == nil {
			continue
		}
		c, err := CoerceValue(f, v)
		if err != nil {
			return nil, &FieldError{Field: k, Msg: err.Error()}
		}
		out[k] = c
	}
	for _, f := range fields {
		if f.Required {
			if s, ok := out[f.Key].(string); ok && s == "" {
				return nil, &FieldError{Field: f.Key, Msg: "required"}
			}
		}
	}
	return out, nil
}

// MaskSecrets replaces secret values with SecretPlaceholder for display.
func MaskSecrets(fields []Field, values map[string]any) map[string]any {
	out := make(map[string]any, len(values))
	for k, v := range values {
		out[k] = v
	}
	for _, f := range fields {
		if f.Secret {
			if s, ok := out[f.Key].(string); ok && s != "" {
				out[f.Key] = SecretPlaceholder
			}
		}
	}
	return out
}

// MergeSecrets copies stored secret values into incoming where incoming
// still carries the placeholder (or omits the key).
func MergeSecrets(fields []Field, stored, incoming map[string]any) map[string]any {
	out := make(map[string]any, len(incoming))
	for k, v := range incoming {
		out[k] = v
	}
	for _, f := range fields {
		if !f.Secret {
			continue
		}
		v, present := out[f.Key]
		if !present || v == SecretPlaceholder {
			if sv, ok := stored[f.Key]; ok {
				out[f.Key] = sv
			} else {
				delete(out, f.Key)
			}
		}
	}
	return out
}

// ----- plugin protocol bodies (served by the plugin)

// Health is the answer of GET /v1/health.
type Health struct {
	Status  string         `json:"status"` // ok | degraded | error
	Message string         `json:"message,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// Health states.
const (
	HealthOK       = "ok"
	HealthDegraded = "degraded"
	HealthError    = "error"
)

// DashboardTile is what a plugin shows on the overview page: a handful of
// key figures under the plugin's name. The core asks for it with
// GET /v1/dashboard when the manifest sets ui.dashboard.
type DashboardTile struct {
	Status  string          `json:"status,omitempty"`  // ok | degraded | error: colours the tile's badge
	Message Text            `json:"message,omitempty"` // one line under the title, e.g. what is wrong
	Items   []DashboardItem `json:"items"`             // at most MaxDashboardItems are shown
}

// DashboardItem is one figure of a dashboard tile.
type DashboardItem struct {
	Label  Text   `json:"label"`
	Value  Text   `json:"value"`            // use Plain for numbers and other text that needs no translation
	Detail Text   `json:"detail,omitempty"` // small print under the value
	Status string `json:"status,omitempty"` // "" | ok | warn | error: colours the icon
	Icon   string `json:"icon,omitempty"`   // a name from the UI's icon list (nav.icon)
}

// MaxDashboardItems bounds the items of a tile.
const MaxDashboardItems = 8

// Plain wraps text that is the same in every language (numbers, versions).
func Plain(s string) Text { return Text{"en": s} }

// ShareInfo is the share representation plugins see (share-config hook and
// core API).
type ShareInfo struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Path       string         `json:"path"`
	Comment    string         `json:"comment,omitempty"`
	Enabled    bool           `json:"enabled"`
	SMB        bool           `json:"smb"`
	NFS        bool           `json:"nfs"`
	MountID    string         `json:"mount_id,omitempty"`
	GuestOK    bool           `json:"guest_ok"`
	RecycleBin bool           `json:"recycle_bin"`
	Options    map[string]any `json:"options,omitempty"` // this plugin's share options
}

// MountInfo is the mount representation plugins see.
type MountInfo struct {
	ID         string `json:"id"`
	MountPoint string `json:"mount_point"`
	FSType     string `json:"fstype,omitempty"`
	Mounted    bool   `json:"mounted"`
	Total      uint64 `json:"total,omitempty"`
	Used       uint64 `json:"used,omitempty"`
	Label      string `json:"label,omitempty"`
}

// ShareConfigRequest is the body of POST /v1/hooks/share-config.
type ShareConfigRequest struct {
	Share   ShareInfo      `json:"share"`
	Options map[string]any `json:"options"`
}

// ShareConfigResponse carries extra smb.conf lines ("key = value").
type ShareConfigResponse struct {
	SMB []string `json:"smb"`
}

// Event is the body of POST /v1/events.
type Event struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// InstallRequest is the body of POST /v1/lifecycle/install (reserved).
type InstallRequest struct{}

// UninstallRequest is the body of POST /v1/lifecycle/uninstall.
type UninstallRequest struct {
	Purge bool `json:"purge"`
}

// LifecycleResponse answers install/uninstall.
type LifecycleResponse struct {
	OK  bool   `json:"ok"`
	Log string `json:"log,omitempty"`
}

// JobRunRequest is the body of POST /v1/jobs/run.
type JobRunRequest struct {
	Kind   string         `json:"kind"`
	Params map[string]any `json:"params"`
	RunID  string         `json:"run_id"`
}

// JobRunResponse answers a job run.
type JobRunResponse struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
	Log     string `json:"log,omitempty"`
}

// SettingsError is returned by PUT /v1/settings with status 400.
type SettingsError struct {
	Error string `json:"error"`
	Field string `json:"field,omitempty"`
}

// ErrorBody is the generic error envelope of both APIs.
type ErrorBody struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
	Field string `json:"field,omitempty"`
}

// ----- core API bodies (served by the core)

// Info answers GET /plugin/v1/info.
type Info struct {
	CoreVersion string `json:"core_version"`
	PluginID    string `json:"plugin_id"`
	Locale      string `json:"locale"`
	Protocol    int    `json:"protocol"`
}

// PackagesRequest is the body of POST /plugin/v1/packages.
type PackagesRequest struct {
	Packages []string `json:"packages"`
}

// PackagesResponse answers a package installation.
type PackagesResponse struct {
	Installed []string `json:"installed"`
	Already   []string `json:"already"`
}

// UnitRequest is the body of PUT /plugin/v1/units/{name}.
type UnitRequest struct {
	Content string `json:"content"`
}

// LogRequest is the body of POST /plugin/v1/log.
type LogRequest struct {
	Level   string `json:"level"` // debug | info | warn | error
	Message string `json:"message"`
}

// ScheduleRequest is the body of POST /plugin/v1/schedules. Kind is the
// plugin-local job kind (e.g. "scan"); the core prefixes it.
type ScheduleRequest struct {
	Name           string         `json:"name"`
	Kind           string         `json:"kind"`
	Params         map[string]any `json:"params,omitempty"`
	Cron           string         `json:"cron"`
	Enabled        *bool          `json:"enabled,omitempty"`
	TimeoutMinutes int            `json:"timeout_minutes,omitempty"`
}

// ScheduleInfo is a schedule as seen by a plugin.
type ScheduleInfo struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Kind    string         `json:"kind"` // plugin-local kind
	Params  map[string]any `json:"params,omitempty"`
	Cron    string         `json:"cron"`
	Enabled bool           `json:"enabled"`
}
