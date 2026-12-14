package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Runner executes a command and returns its combined stdout and stderr
// (docker compose writes its progress to stderr). The client's runner is
// injected so that tests never start docker.
type Runner func(ctx context.Context, name string, args ...string) (string, error)

// Errors returned by UpdateProject. Callers map them with errors.Is.
var (
	// ErrProjectNotFound is returned when no container belongs to the project.
	ErrProjectNotFound = errors.New("compose project not found")
	// ErrNotUpdatable is returned for projects whose containers carry no
	// config_files label (standalone containers, very old compose versions).
	ErrNotUpdatable = errors.New("compose project has no config files")
	// ErrUpdateRunning is returned while another update of the same project runs.
	ErrUpdateRunning = errors.New("an update of this project is already running")
)

// UpdateError is returned when a compose step fails; Output holds the whole
// log of the update up to and including the failed step.
type UpdateError struct {
	Step   string // "pull", "up", "prune"; deploying adds "config" and "down"
	Output string
	Err    error
}

func (e *UpdateError) Error() string {
	return fmt.Sprintf("docker compose %s failed: %v", e.Step, e.Err)
}
func (e *UpdateError) Unwrap() error { return e.Err }

// UpdateOptions tunes UpdateProject.
type UpdateOptions struct {
	// Prune runs `docker image prune -f` after a successful update so that
	// the images the update replaced do not pile up.
	Prune bool
	// Log, when set, receives every log line as soon as the step that
	// produced it has finished (the scheduler feeds it into the run log).
	Log func(string)
}

// step is one docker invocation of an update.
type step struct {
	Name string   // "pull", "up", "prune"
	Args []string // arguments after "docker"
}

// composeArgs returns the global compose arguments that pin the project
// exactly as it was started: its name, every config file, the project
// directory (where compose also reads .env) and explicit env files.
func composeArgs(p Project) []string {
	args := []string{"compose", "-p", p.Name}
	for _, f := range p.ConfigFiles {
		args = append(args, "-f", f)
	}
	if p.WorkingDir != "" {
		args = append(args, "--project-directory", p.WorkingDir)
	}
	for _, f := range p.EnvFiles {
		args = append(args, "--env-file", f)
	}
	return args
}

// updateSteps returns the docker invocations that update p: pull the
// images, recreate the containers whose image changed (dropping services
// that no longer exist) and, with prune, delete dangling images.
func updateSteps(p Project, prune bool) []step {
	base := composeArgs(p)
	steps := []step{
		{Name: "pull", Args: append(append([]string(nil), base...), "pull", "--ignore-buildable")},
		{Name: "up", Args: append(append([]string(nil), base...), "up", "-d", "--remove-orphans")},
	}
	if prune {
		steps = append(steps, step{Name: "prune", Args: []string{"image", "prune", "-f"}})
	}
	return steps
}

// findProject returns the project called name from a Projects() listing.
func findProject(projects []Project, name string) (Project, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Project{}, fmt.Errorf("%w: empty project name", ErrProjectNotFound)
	}
	for _, p := range projects {
		if p.Name != name {
			continue
		}
		if !p.Updatable {
			return Project{}, fmt.Errorf("%w: %q", ErrNotUpdatable, name)
		}
		return p, nil
	}
	return Project{}, fmt.Errorf("%w: %q", ErrProjectNotFound, name)
}

// runUpdate executes the update steps for p with run and returns the
// combined log. Every step is echoed as a shell-style command line before
// its output. The first failing step ends the update with an *UpdateError.
func runUpdate(ctx context.Context, run Runner, p Project, opts UpdateOptions) (string, error) {
	var log strings.Builder
	emit := func(line string) {
		log.WriteString(line)
		log.WriteByte('\n')
		if opts.Log != nil {
			opts.Log(line)
		}
	}
	for _, st := range updateSteps(p, opts.Prune) {
		emit("$ docker " + strings.Join(st.Args, " "))
		out, err := run(ctx, "docker", st.Args...)
		for _, line := range outputLines(out) {
			emit(line)
		}
		if err != nil {
			emit("error: " + err.Error())
			return log.String(), &UpdateError{Step: st.Name, Output: log.String(), Err: err}
		}
	}
	return log.String(), nil
}

// outputLines splits command output into lines, treating carriage returns
// (progress redraws) as line breaks and dropping blank lines.
func outputLines(out string) []string {
	out = strings.ReplaceAll(out, "\r\n", "\n")
	out = strings.ReplaceAll(out, "\r", "\n")
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, strings.TrimRight(l, " \t"))
		}
	}
	return lines
}

// updateSummary condenses an update log into one line: how many
// containers compose created or recreated, or that the project was already
// up to date. Compose prints " Container <name> Recreated" style lines in
// plain progress mode.
func updateSummary(name, log string) string {
	changed := 0
	for _, l := range strings.Split(log, "\n") {
		f := strings.Fields(l)
		if len(f) >= 3 && f[0] == "Container" && (f[len(f)-1] == "Recreated" || f[len(f)-1] == "Created") {
			changed++
		}
	}
	if changed == 0 {
		return fmt.Sprintf("%s: up to date", name)
	}
	return fmt.Sprintf("%s: %d container(s) recreated", name, changed)
}

// UpdateProject updates the compose project called name: it pulls the
// images and recreates the containers with `docker compose up -d
// --remove-orphans`, using the config files, project directory and env
// files recorded in the containers' labels. It returns the combined log of
// all steps; on failure the error is an *UpdateError that also carries the
// log. Only one update per project runs at a time.
func (c *Client) UpdateProject(ctx context.Context, name string, opts UpdateOptions) (string, error) {
	containers, err := c.ListContainers(ctx)
	if err != nil {
		return "", err
	}
	p, err := findProject(Projects(containers), name)
	if err != nil {
		return "", err
	}
	if !c.lockUpdate(p.Name) {
		return "", fmt.Errorf("%w: %q", ErrUpdateRunning, p.Name)
	}
	defer c.unlockUpdate(p.Name)
	run := c.run
	if run == nil {
		run = defaultRunner
	}
	return runUpdate(ctx, run, p, opts)
}

// lockUpdate marks name as updating; false when it already is.
func (c *Client) lockUpdate(name string) bool {
	c.updMu.Lock()
	defer c.updMu.Unlock()
	if c.updating == nil {
		c.updating = map[string]bool{}
	}
	if c.updating[name] {
		return false
	}
	c.updating[name] = true
	return true
}

func (c *Client) unlockUpdate(name string) {
	c.updMu.Lock()
	defer c.updMu.Unlock()
	delete(c.updating, name)
}

// defaultRunner runs a command with stdout and stderr interleaved into one
// buffer. Compose is told to print plain, colourless progress so the log
// stays readable in the UI; the variables are ignored by versions that do
// not know them.
func defaultRunner(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C", "COMPOSE_ANSI=never", "COMPOSE_PROGRESS=plain", "DOCKER_CLI_HINTS=false")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("%w (%v)", ctx.Err(), err)
	}
	return buf.String(), err
}
