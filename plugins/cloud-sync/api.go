package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// apiError is an error with an HTTP status for the plugin's own API.
type apiError struct {
	Status int
	Code   string
	Msg    string
	Field  string
}

func (e *apiError) Error() string { return e.Msg }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		writeJSON(w, ae.Status, pluginapi.ErrorBody{Error: ae.Msg, Code: ae.Code, Field: ae.Field})
		return
	}
	var fe *pluginapi.FieldError
	if errors.As(err, &fe) {
		writeJSON(w, http.StatusBadRequest, pluginapi.ErrorBody{Error: fe.Msg, Code: "invalid_field", Field: fe.Field})
		return
	}
	if errors.Is(err, errNotFound) {
		writeJSON(w, http.StatusNotFound, pluginapi.ErrorBody{Error: "not found", Code: "not_found"})
		return
	}
	if errors.Is(err, errRunning) {
		writeJSON(w, http.StatusConflict, pluginapi.ErrorBody{Error: "task is running", Code: "running"})
		return
	}
	writeJSON(w, http.StatusInternalServerError, pluginapi.ErrorBody{Error: err.Error(), Code: "internal"})
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return &apiError{Status: 400, Code: "bad_request", Msg: "invalid JSON: " + err.Error()}
	}
	return nil
}

type handlerFunc func(w http.ResponseWriter, r *http.Request) error

// API serves /api/v1/plugins/cloud-sync/api/… (the core strips the prefix
// and only lets administrators through; the admin check here is a second
// line of defence).
func (p *plugin) API() http.Handler {
	mux := http.NewServeMux()
	h := func(fn handlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if _, admin, _ := pluginsdk.Identity(r); !admin {
				writeJSON(w, http.StatusForbidden, pluginapi.ErrorBody{Error: "administrator rights required", Code: "admin_required"})
				return
			}
			if err := fn(w, r); err != nil {
				writeErr(w, err)
			}
		}
	}
	mux.HandleFunc("GET /status", h(p.apiStatus))
	mux.HandleFunc("GET /remote-types", h(func(w http.ResponseWriter, r *http.Request) error {
		writeJSON(w, 200, map[string]any{"types": remoteTypes})
		return nil
	}))
	mux.HandleFunc("GET /remotes", h(p.apiListRemotes))
	mux.HandleFunc("POST /remotes", h(p.apiCreateRemote))
	mux.HandleFunc("PUT /remotes/{name}", h(p.apiUpdateRemote))
	mux.HandleFunc("DELETE /remotes/{name}", h(p.apiDeleteRemote))
	mux.HandleFunc("POST /remotes/{name}/test", h(p.apiTestRemote))
	mux.HandleFunc("POST /obscure", h(func(w http.ResponseWriter, r *http.Request) error {
		var in struct {
			Value string `json:"value"`
		}
		if err := decodeBody(w, r, &in); err != nil {
			return err
		}
		ob, err := obscure(in.Value)
		if err != nil {
			return err
		}
		writeJSON(w, 200, map[string]any{"obscured": ob})
		return nil
	}))
	mux.HandleFunc("POST /onedrive/drives", h(p.apiOneDriveDrives))
	mux.HandleFunc("GET /locations", h(p.apiLocations))
	mux.HandleFunc("GET /tasks", h(p.apiListTasks))
	mux.HandleFunc("POST /tasks", h(p.apiCreateTask))
	mux.HandleFunc("PUT /tasks/{id}", h(p.apiUpdateTask))
	mux.HandleFunc("DELETE /tasks/{id}", h(p.apiDeleteTask))
	mux.HandleFunc("POST /tasks/{id}/run", h(p.apiRunTask))
	mux.HandleFunc("POST /tasks/{id}/cancel", h(p.apiCancelTask))
	mux.HandleFunc("GET /tasks/{id}/runs", h(p.apiListRuns))
	mux.HandleFunc("GET /tasks/{id}/runs/{run}", h(p.apiGetRun))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, pluginapi.ErrorBody{Error: "unknown endpoint", Code: "not_found"})
	})
	return mux
}

func (p *plugin) apiStatus(w http.ResponseWriter, r *http.Request) error {
	remotes, err := p.conf.List()
	if err != nil {
		return err
	}
	rc := p.rclonePath()
	st := p.currentSettings()
	writeJSON(w, 200, map[string]any{
		"version":      Version,
		"core_version": p.env.CoreVersion,
		"locale":       p.locale,
		"rclone":       map[string]any{"available": rc != "", "path": rc, "version": p.rcloneVersion(r.Context())},
		"remotes":      len(remotes),
		"tasks":        len(p.tasks.List()),
		"running":      p.runner.RunningNames(),
		"settings":     map[string]any{"transfers": st.Transfers, "checkers": st.Checkers, "bwlimit": st.BWLimit, "log_level": st.LogLevel, "keep_runs": st.KeepRuns},
		"placeholder":  pluginapi.SecretPlaceholder,
	})
	return nil
}

// ----- remotes

func (p *plugin) remotesInUse() map[string][]string {
	use := map[string][]string{}
	for _, t := range p.tasks.List() {
		use[t.Remote] = append(use[t.Remote], t.Name)
	}
	return use
}

func (p *plugin) apiListRemotes(w http.ResponseWriter, r *http.Request) error {
	remotes, err := p.conf.List()
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"remotes": remotes, "in_use": p.remotesInUse()})
	return nil
}

type remoteInput struct {
	Name   string         `json:"name"`
	Type   string         `json:"type"`
	Fields map[string]any `json:"fields"`
}

func (p *plugin) apiCreateRemote(w http.ResponseWriter, r *http.Request) error {
	var in remoteInput
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validRemoteName(in.Name) {
		return &pluginapi.FieldError{Field: "name", Msg: p.tr("Buchstaben, Ziffern, _ . - (1–64 Zeichen, beginnt mit Buchstabe oder Ziffer)", "letters, digits, _ . - (1–64 characters, starting with a letter or digit)")}
	}
	rt := remoteTypeByName(in.Type)
	if rt == nil {
		return &pluginapi.FieldError{Field: "type", Msg: p.tr("unbekannter Remote-Typ", "unknown remote type")}
	}
	sec, err := buildSection(in.Name, rt, in.Fields, nil)
	if err != nil {
		return err
	}
	err = p.conf.Update(func(c *rcloneConf) error {
		if c.Section(in.Name) != nil {
			return &pluginapi.FieldError{Field: "name", Msg: p.tr("Remote gibt es schon", "remote already exists")}
		}
		c.Put(sec)
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, 201, map[string]any{"remote": viewOf(sec)})
	return nil
}

func (p *plugin) apiUpdateRemote(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	var in remoteInput
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	prev, err := p.conf.Get(name)
	if err != nil {
		return err
	}
	rt := remoteTypeByName(prev.Type())
	if rt == nil {
		rt = remoteTypeByName(customType)
	}
	if in.Type != "" && in.Type != rt.Type {
		return &pluginapi.FieldError{Field: "type", Msg: p.tr("der Typ eines Remotes lässt sich nicht ändern", "the type of a remote cannot be changed")}
	}
	sec, err := buildSection(name, rt, in.Fields, prev)
	if err != nil {
		return err
	}
	if err := p.conf.Update(func(c *rcloneConf) error {
		if c.Section(name) == nil {
			return errNotFound
		}
		c.Put(sec)
		return nil
	}); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"remote": viewOf(sec)})
	return nil
}

func (p *plugin) apiDeleteRemote(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if users := p.remotesInUse()[name]; len(users) > 0 {
		return &apiError{Status: 409, Code: "in_use", Msg: fmt.Sprintf(p.tr("wird von Aufträgen verwendet: %s", "used by tasks: %s"), strings.Join(users, ", "))}
	}
	err := p.conf.Update(func(c *rcloneConf) error {
		if !c.Remove(name) {
			return errNotFound
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (p *plugin) apiTestRemote(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if _, err := p.conf.Get(name); err != nil {
		return err
	}
	rc := p.rclonePath()
	if rc == "" {
		return &apiError{Status: 503, Code: "rclone_missing", Msg: p.tr("rclone ist nicht installiert", "rclone is not installed")}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	started := time.Now()
	cmd := exec.CommandContext(ctx, rc, "lsjson", "--max-depth", "1", "--config", p.conf.Path(), name+":")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	res := map[string]any{"ok": err == nil, "seconds": time.Since(started).Seconds()}
	if err != nil {
		msg := lastLine(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if ctx.Err() != nil {
			msg = p.tr("Zeitüberschreitung", "timed out")
		}
		res["message"] = msg
		writeJSON(w, 200, res)
		return nil
	}
	var entries []map[string]any
	_ = json.Unmarshal(out, &entries)
	res["entries"] = len(entries)
	names := []string{}
	for i, e := range entries {
		if i >= 8 {
			break
		}
		n, _ := e["Name"].(string)
		if dir, _ := e["IsDir"].(bool); dir {
			n += "/"
		}
		names = append(names, n)
	}
	res["sample"] = names
	actx, acancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer acancel()
	if about, err := exec.CommandContext(actx, rc, "about", "--json", "--config", p.conf.Path(), name+":").Output(); err == nil {
		var a map[string]any
		if json.Unmarshal(about, &a) == nil {
			res["about"] = a
		}
	}
	res["message"] = fmt.Sprintf(p.tr("Verbindung ok, %d Einträge auf oberster Ebene", "connection ok, %d top-level entries"), len(entries))
	writeJSON(w, 200, res)
	return nil
}

// apiOneDriveDrives lists the drives an OneDrive token can see so the UI
// can fill drive_id/drive_type (rclone needs both).
func (p *plugin) apiOneDriveDrives(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Token  string `json:"token"`
		Remote string `json:"remote"` // use the stored token of this remote instead
	}
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	if in.Token == "" || in.Token == pluginapi.SecretPlaceholder {
		if in.Remote == "" {
			return &pluginapi.FieldError{Field: "token", Msg: p.tr("zuerst das Token einfügen", "paste the token first")}
		}
		sec, err := p.conf.Get(in.Remote)
		if err != nil {
			return err
		}
		in.Token, _ = sec.Get("token")
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal([]byte(in.Token), &tok); err != nil || tok.AccessToken == "" {
		return &pluginapi.FieldError{Field: "token", Msg: p.tr("kein gültiges Token-JSON", "not a valid token JSON")}
	}
	drives, err := listOneDrives(r.Context(), tok.AccessToken)
	if err != nil {
		return &apiError{Status: 502, Code: "graph_failed", Msg: err.Error()}
	}
	writeJSON(w, 200, map[string]any{"drives": drives})
	return nil
}

type oneDrive struct {
	ID    string `json:"id"`
	Type  string `json:"drive_type"`
	Name  string `json:"name"`
	Owner string `json:"owner,omitempty"`
}

// graphDrivesURL is overridable in tests.
var graphDrivesURL = "https://graph.microsoft.com/v1.0/me/drives"

func listOneDrives(ctx context.Context, accessToken string) ([]oneDrive, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, graphDrivesURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		var ge struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &ge)
		if ge.Error.Message != "" {
			return nil, fmt.Errorf("Microsoft Graph: %s", ge.Error.Message)
		}
		return nil, fmt.Errorf("Microsoft Graph: status %d", resp.StatusCode)
	}
	var out struct {
		Value []struct {
			ID        string `json:"id"`
			DriveType string `json:"driveType"`
			Name      string `json:"name"`
			Owner     struct {
				User struct {
					DisplayName string `json:"displayName"`
				} `json:"user"`
			} `json:"owner"`
		} `json:"value"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("Microsoft Graph: unexpected answer")
	}
	drives := []oneDrive{}
	for _, d := range out.Value {
		drives = append(drives, oneDrive{ID: d.ID, Type: d.DriveType, Name: d.Name, Owner: d.Owner.User.DisplayName})
	}
	return drives, nil
}

// ----- locations (for the local path picker)

func (p *plugin) apiLocations(w http.ResponseWriter, r *http.Request) error {
	type loc struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	shares := []loc{}
	if list, err := p.host.Shares(r.Context()); err == nil {
		for _, s := range list {
			shares = append(shares, loc{Name: s.Name, Path: s.Path})
		}
	}
	type mnt struct {
		Path    string `json:"path"`
		Label   string `json:"label"`
		Mounted bool   `json:"mounted"`
	}
	mounts := []mnt{}
	if list, err := p.host.Mounts(r.Context()); err == nil {
		for _, m := range list {
			mounts = append(mounts, mnt{Path: m.MountPoint, Label: m.Label, Mounted: m.Mounted})
		}
	}
	writeJSON(w, 200, map[string]any{"shares": shares, "mounts": mounts, "roots": fixedRoots})
	return nil
}

// ----- tasks

type taskInput struct {
	Name           string `json:"name"`
	Remote         string `json:"remote"`
	RemotePath     string `json:"remote_path"`
	LocalPath      string `json:"local_path"`
	Direction      string `json:"direction"`
	Mode           string `json:"mode"`
	Exclude        string `json:"exclude"`
	BWLimit        string `json:"bwlimit"`
	Cron           string `json:"cron"`
	TimeoutMinutes int    `json:"timeout_minutes"`
	Enabled        *bool  `json:"enabled"`
}

func (in taskInput) toTask() *Task {
	t := &Task{Name: in.Name, Remote: in.Remote, RemotePath: in.RemotePath, LocalPath: in.LocalPath, Direction: in.Direction, Mode: in.Mode,
		Exclude: in.Exclude, BWLimit: in.BWLimit, Cron: in.Cron, TimeoutMinutes: in.TimeoutMinutes, Enabled: true}
	if in.Enabled != nil {
		t.Enabled = *in.Enabled
	}
	return t
}

// taskView is a task plus its run state.
type taskView struct {
	*Task
	Running bool `json:"running"`
	LastRun *Run `json:"last_run"`
}

func (p *plugin) viewTask(t *Task) taskView {
	v := taskView{Task: t, Running: p.runner.IsRunning(t.ID)}
	if last := p.runner.LastRun(t.ID); last != nil {
		v.LastRun = last
	}
	return v
}

func (p *plugin) apiListTasks(w http.ResponseWriter, r *http.Request) error {
	tasks := p.tasks.List()
	views := make([]taskView, 0, len(tasks))
	for _, t := range tasks {
		views = append(views, p.viewTask(t))
	}
	writeJSON(w, 200, map[string]any{"tasks": views})
	return nil
}

func (p *plugin) apiCreateTask(w http.ResponseWriter, r *http.Request) error {
	var in taskInput
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	t := in.toTask()
	if err := p.saveTask(r.Context(), t, nil); err != nil {
		return err
	}
	writeJSON(w, 201, map[string]any{"task": p.viewTask(t)})
	return nil
}

func (p *plugin) apiUpdateTask(w http.ResponseWriter, r *http.Request) error {
	prev := p.tasks.ByID(r.PathValue("id"))
	if prev == nil {
		return errNotFound
	}
	var in taskInput
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	t := in.toTask()
	if err := p.saveTask(r.Context(), t, prev); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"task": p.viewTask(t)})
	return nil
}

func (p *plugin) apiDeleteTask(w http.ResponseWriter, r *http.Request) error {
	if err := p.deleteTask(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (p *plugin) apiRunTask(w http.ResponseWriter, r *http.Request) error {
	t := p.tasks.ByID(r.PathValue("id"))
	if t == nil {
		return errNotFound
	}
	var opts runOptions
	if err := decodeBody(w, r, &opts); err != nil {
		return err
	}
	opts.Trigger = "manual"
	run, err := p.runner.Start(t, opts)
	if err != nil {
		return err
	}
	writeJSON(w, 202, map[string]any{"run": run.summary()})
	return nil
}

func (p *plugin) apiCancelTask(w http.ResponseWriter, r *http.Request) error {
	if p.tasks.ByID(r.PathValue("id")) == nil {
		return errNotFound
	}
	if !p.runner.Cancel(r.PathValue("id")) {
		return &apiError{Status: 409, Code: "not_running", Msg: p.tr("Auftrag läuft nicht", "task is not running")}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (p *plugin) apiListRuns(w http.ResponseWriter, r *http.Request) error {
	if p.tasks.ByID(r.PathValue("id")) == nil {
		return errNotFound
	}
	writeJSON(w, 200, map[string]any{"runs": p.runner.History(r.PathValue("id"))})
	return nil
}

func (p *plugin) apiGetRun(w http.ResponseWriter, r *http.Request) error {
	if p.tasks.ByID(r.PathValue("id")) == nil {
		return errNotFound
	}
	run := p.runner.GetRun(r.PathValue("id"), r.PathValue("run"))
	if run == nil {
		return errNotFound
	}
	out := *run
	out.Log = run.LogLines()
	writeJSON(w, 200, map[string]any{"run": out})
	return nil
}
