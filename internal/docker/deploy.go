package docker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Compose projects deployed from the web UI live in the compose directory,
// one directory per project:
//
//	<compose dir>/<name>/compose.yaml
//	<compose dir>/<name>/.env          (optional)
//
// Relative paths in the compose file refer to that directory. Projects
// started elsewhere (by hand over SSH) are shown and can be updated, but
// only projects in the compose directory are edited or removed here.

// File names inside a project directory.
const (
	ComposeFile = "compose.yaml"
	EnvFile     = ".env"

	newComposeFile = ".compose.yaml.new"
	newEnvFile     = ".env.new"

	maxComposeBytes = 512 << 10
	maxEnvBytes     = 128 << 10

	// undoTimeout bounds taking back a new project whose start failed.
	undoTimeout = 2 * time.Minute
)

// Errors of the deploy functions. Callers map them with errors.Is.
var (
	ErrInvalidProjectName = errors.New("invalid project name")
	ErrProjectExists      = errors.New("compose project already exists")
	// ErrNotManaged is returned for projects without a compose file in the
	// compose directory.
	ErrNotManaged = errors.New("compose project was not deployed from SimpleNAS")
	// ErrInvalidCompose is returned for an empty or oversized compose file;
	// a file docker compose rejects comes back as *UpdateError, step "config".
	ErrInvalidCompose = errors.New("invalid compose file")
	ErrNoComposeDir   = errors.New("no compose directory configured")
)

// projectNameRe is docker compose's rule for project names.
var projectNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ValidProjectName reports whether name can be a compose project name:
// lowercase letters, digits, dashes and underscores, starting with a letter
// or digit.
func ValidProjectName(name string) bool { return projectNameRe.MatchString(name) }

// SetComposeDir sets the directory for projects deployed from the web UI.
func (c *Client) SetComposeDir(dir string) {
	dir = strings.TrimSpace(dir)
	if dir != "" {
		dir = filepath.Clean(dir)
	}
	c.composeDir = dir
}

// ComposeDir returns the directory for deployed projects ("" when unset).
func (c *Client) ComposeDir() string { return c.composeDir }

func (c *Client) projectDir(name string) string { return filepath.Join(c.composeDir, name) }

// managed reports whether name has a compose file in the compose directory.
func (c *Client) managed(name string) bool {
	if c.composeDir == "" || !ValidProjectName(name) {
		return false
	}
	fi, err := os.Lstat(filepath.Join(c.projectDir(name), ComposeFile))
	return err == nil && fi.Mode().IsRegular()
}

// samePath compares two paths, also after resolving symlinks.
func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// AnnotateProjects marks the projects deployed from the web UI and adds
// those that currently have no containers (deployed and stopped with
// "down", or whose start failed). A running project that merely shares its
// name with a directory, but was started from another compose file, is not
// marked.
func (c *Client) AnnotateProjects(projects []Project) []Project {
	// never nil: the UI reads projects.length
	out := append(make([]Project, 0, len(projects)), projects...)
	if c.composeDir == "" {
		return out
	}
	seen := map[string]bool{}
	for i := range out {
		p := &out[i]
		seen[p.Name] = true
		if p.Name == "" || !c.managed(p.Name) {
			continue
		}
		file := filepath.Join(c.projectDir(p.Name), ComposeFile)
		p.Managed = len(p.ConfigFiles) == 1 && samePath(p.ConfigFiles[0], file)
	}
	entries, _ := os.ReadDir(c.composeDir)
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || seen[name] || !c.managed(name) {
			continue
		}
		dir := c.projectDir(name)
		out = append(out, Project{
			Name: name, Containers: []Container{}, ConfigFiles: []string{filepath.Join(dir, ComposeFile)}, WorkingDir: dir, Managed: true,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Name == "") != (out[j].Name == "") {
			return out[j].Name == ""
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ProjectFiles are the files of a deployed project.
type ProjectFiles struct {
	Name    string `json:"name"`
	Dir     string `json:"dir"`
	File    string `json:"file"`
	Compose string `json:"compose"`
	Env     string `json:"env"`
}

// ReadProject returns the compose file and the .env of a deployed project.
func (c *Client) ReadProject(name string) (*ProjectFiles, error) {
	if !ValidProjectName(name) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidProjectName, name)
	}
	if !c.managed(name) {
		return nil, fmt.Errorf("%w: %q", ErrNotManaged, name)
	}
	dir := c.projectDir(name)
	out := &ProjectFiles{Name: name, Dir: dir, File: filepath.Join(dir, ComposeFile)}
	b, err := os.ReadFile(out.File)
	if err != nil {
		return nil, err
	}
	out.Compose = string(b)
	if b, err := os.ReadFile(filepath.Join(dir, EnvFile)); err == nil {
		out.Env = string(b)
	}
	return out, nil
}

// normalizeText turns Windows line ends into Unix ones and ends the text
// with exactly one line break; blank text stays empty.
func normalizeText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimPrefix(s, "\xef\xbb\xbf") // byte order mark of Windows editors
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return strings.TrimRight(s, "\n") + "\n"
}

// DeployInput is a compose project to deploy.
type DeployInput struct {
	Name    string
	Compose string // content of compose.yaml
	Env     string // content of .env; empty removes the file
	// Create deploys a new project and fails with ErrProjectExists when the
	// name is taken; without it an existing deployed project is replaced.
	Create bool
	// Log, when set, receives every log line as soon as it is known.
	Log func(string)
}

// managedArgs are the compose arguments for a deployed project. They match
// what composeArgs builds later from the labels of its containers.
func (c *Client) managedArgs(name, file string) []string {
	return []string{"compose", "-p", name, "-f", file, "--project-directory", c.projectDir(name)}
}

// DeployProject validates the compose file with `docker compose config`,
// stores it in the project's directory and starts the project with
// `docker compose up -d --remove-orphans`. It returns the log of both
// steps. A file compose rejects is not stored (*UpdateError, step
// "config"). When the start fails (*UpdateError, step "up") a new project
// is taken back completely, so that the name is free for the next try; a
// changed project keeps the new files so that they can be corrected.
func (c *Client) DeployProject(ctx context.Context, in DeployInput) (string, error) {
	if c.composeDir == "" {
		return "", ErrNoComposeDir
	}
	if !ValidProjectName(in.Name) {
		return "", fmt.Errorf("%w: %q (lowercase letters, digits, - and _, starting with a letter or digit)", ErrInvalidProjectName, in.Name)
	}
	compose, env := normalizeText(in.Compose), normalizeText(in.Env)
	switch {
	case compose == "":
		return "", fmt.Errorf("%w: the file is empty", ErrInvalidCompose)
	case len(compose) > maxComposeBytes:
		return "", fmt.Errorf("%w: larger than %d KiB", ErrInvalidCompose, maxComposeBytes>>10)
	case len(env) > maxEnvBytes:
		return "", fmt.Errorf("%w: the .env file is larger than %d KiB", ErrInvalidCompose, maxEnvBytes>>10)
	}
	if !c.lockUpdate(in.Name) {
		return "", fmt.Errorf("%w: %q", ErrUpdateRunning, in.Name)
	}
	defer c.unlockUpdate(in.Name)

	dir := c.projectDir(in.Name)
	file := filepath.Join(dir, ComposeFile)
	if in.Create {
		if c.managed(in.Name) {
			return "", fmt.Errorf("%w: %q", ErrProjectExists, in.Name)
		}
		// A project of that name started from somewhere else must not be
		// taken over: "up --remove-orphans" would remove its containers.
		containers, err := c.ListContainers(ctx)
		if err != nil {
			return "", err
		}
		for _, p := range Projects(containers) {
			if p.Name == in.Name {
				return "", fmt.Errorf("%w: a project called %q is running from another compose file", ErrProjectExists, in.Name)
			}
		}
	} else if !c.managed(in.Name) {
		return "", fmt.Errorf("%w: %q", ErrNotManaged, in.Name)
	}

	var log strings.Builder
	emit := func(line string) {
		log.WriteString(line)
		log.WriteByte('\n')
		if in.Log != nil {
			in.Log(line)
		}
	}
	run := c.run
	if run == nil {
		run = defaultRunner
	}
	newFile, newEnv := filepath.Join(dir, newComposeFile), filepath.Join(dir, newEnvFile)
	envFile := filepath.Join(dir, EnvFile)
	// compose names the files it complains about: show the final names
	final := strings.NewReplacer(newFile, file, newEnv, envFile)
	step := func(name string, args []string) error {
		emit("$ docker " + strings.Join(args, " "))
		out, err := run(ctx, "docker", args...)
		for _, line := range outputLines(out) {
			emit(final.Replace(line))
		}
		if err != nil {
			emit("error: " + err.Error())
			return &UpdateError{Step: name, Output: log.String(), Err: err}
		}
		return nil
	}

	_, statErr := os.Stat(dir)
	createdDir := os.IsNotExist(statErr)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	discard := func() {
		_ = os.Remove(newFile)
		_ = os.Remove(newEnv)
		if createdDir {
			_ = os.Remove(dir)
		}
	}
	if err := os.WriteFile(newFile, []byte(compose), 0o640); err != nil {
		discard()
		return "", err
	}
	// .env may hold passwords: owner only
	if err := os.WriteFile(newEnv, []byte(env), 0o600); err != nil {
		discard()
		return "", err
	}
	// 1. let compose check the new files before they replace anything
	check := append(c.managedArgs(in.Name, newFile), "--env-file", newEnv, "config", "--quiet")
	if err := step("config", check); err != nil {
		discard()
		return log.String(), err
	}
	// 2. put them in place
	if err := os.Rename(newFile, file); err != nil {
		discard()
		return log.String(), err
	}
	if env == "" {
		_ = os.Remove(newEnv)
		if err := os.Remove(envFile); err != nil && !os.IsNotExist(err) {
			return log.String(), err
		}
	} else if err := os.Rename(newEnv, envFile); err != nil {
		return log.String(), err
	}
	// 3. start (or converge) the project
	if err := step("up", append(c.managedArgs(in.Name, file), "up", "-d", "--remove-orphans")); err != nil {
		if in.Create {
			// take the half started project back; its own context, the
			// caller's may be the reason for the failure
			undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
			defer cancel()
			args := append(c.managedArgs(in.Name, file), "down", "--remove-orphans")
			emit("$ docker " + strings.Join(args, " "))
			out, downErr := run(undo, "docker", args...)
			for _, line := range outputLines(out) {
				emit(line)
			}
			if downErr != nil {
				emit("error: " + downErr.Error())
			}
			_ = os.Remove(file)
			_ = os.Remove(envFile)
			_ = os.Remove(dir) // only when empty
			var ue *UpdateError
			if errors.As(err, &ue) {
				ue.Output = log.String()
			}
		}
		return log.String(), err
	}
	return log.String(), nil
}

// RemoveOptions tunes RemoveProject.
type RemoveOptions struct {
	// Volumes also deletes the named volumes of the project (down --volumes).
	Volumes bool
	// DeleteFiles deletes compose.yaml and .env afterwards, and the
	// project directory when nothing else is left in it. Without it the
	// project stays in the list, stopped, and can be deployed again.
	DeleteFiles bool
	Log         func(string)
}

// RemoveProject stops a deployed project and removes its containers and
// networks with `docker compose down --remove-orphans`. Other files in the
// project directory (data of relative bind mounts) are never deleted.
func (c *Client) RemoveProject(ctx context.Context, name string, opts RemoveOptions) (string, error) {
	if !ValidProjectName(name) {
		return "", fmt.Errorf("%w: %q", ErrInvalidProjectName, name)
	}
	if !c.managed(name) {
		return "", fmt.Errorf("%w: %q", ErrNotManaged, name)
	}
	if !c.lockUpdate(name) {
		return "", fmt.Errorf("%w: %q", ErrUpdateRunning, name)
	}
	defer c.unlockUpdate(name)
	var log strings.Builder
	emit := func(line string) {
		log.WriteString(line)
		log.WriteByte('\n')
		if opts.Log != nil {
			opts.Log(line)
		}
	}
	run := c.run
	if run == nil {
		run = defaultRunner
	}
	dir := c.projectDir(name)
	file := filepath.Join(dir, ComposeFile)
	args := append(c.managedArgs(name, file), "down", "--remove-orphans")
	if opts.Volumes {
		args = append(args, "--volumes")
	}
	emit("$ docker " + strings.Join(args, " "))
	out, err := run(ctx, "docker", args...)
	for _, line := range outputLines(out) {
		emit(line)
	}
	if err != nil {
		emit("error: " + err.Error())
		return log.String(), &UpdateError{Step: "down", Output: log.String(), Err: err}
	}
	if opts.DeleteFiles {
		if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
			return log.String(), err
		}
		if err := os.Remove(filepath.Join(dir, EnvFile)); err != nil && !os.IsNotExist(err) {
			return log.String(), err
		}
		emit("removed " + file)
		// only an empty directory goes; data next to the compose file stays
		if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
			emit("kept " + dir + ": it holds other files")
		}
	}
	return log.String(), nil
}
