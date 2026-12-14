package plugins

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
)

// StartSpec describes the process to start.
type StartSpec struct {
	ID   string
	Path string   // executable
	Dir  string   // working directory
	Env  []string // complete environment
}

// Process is a running plugin process.
type Process interface {
	Done() <-chan struct{}
	Err() error // valid after Done is closed
	Signal(sig os.Signal) error
	Kill() error
	PID() int
}

// Launcher starts plugin processes; tests substitute it.
type Launcher interface {
	Start(ctx context.Context, spec StartSpec, output io.Writer) (Process, error)
}

// ExecLauncher runs real processes.
type ExecLauncher struct{}

type execProcess struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func (p *execProcess) Done() <-chan struct{}    { return p.done }
func (p *execProcess) Err() error               { return p.err }
func (p *execProcess) Signal(s os.Signal) error { return p.cmd.Process.Signal(s) }
func (p *execProcess) Kill() error              { return p.cmd.Process.Kill() }
func (p *execProcess) PID() int                 { return p.cmd.Process.Pid }

// Start launches spec.Path with stdout and stderr copied to output.
func (ExecLauncher) Start(ctx context.Context, spec StartSpec, output io.Writer) (Process, error) {
	cmd := exec.Command(spec.Path)
	cmd.Dir = spec.Dir
	cmd.Env = spec.Env
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // own group: signals do not hit the core
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &execProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

// LogRing keeps the last n lines a plugin wrote and forwards each complete
// line to an optional sink (the core logger).
type LogRing struct {
	mu    sync.Mutex
	lines []string
	n     int
	buf   bytes.Buffer
	sink  func(line string)
}

// NewLogRing creates a ring of n lines.
func NewLogRing(n int, sink func(line string)) *LogRing {
	return &LogRing{n: n, sink: sink}
}

// Write implements io.Writer; partial lines are buffered until newline.
func (r *LogRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf.Write(p)
	for {
		i := bytes.IndexByte(r.buf.Bytes(), '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(r.buf.Next(i+1)), "\r\n")
		r.add(line)
	}
	if r.buf.Len() > 64<<10 { // a very long line without newline
		r.add(r.buf.String())
		r.buf.Reset()
	}
	return len(p), nil
}

// Add appends a line directly (used for core-side notes).
func (r *LogRing) Add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.add(line)
}

func (r *LogRing) add(line string) {
	r.lines = append(r.lines, line)
	if len(r.lines) > r.n {
		r.lines = r.lines[len(r.lines)-r.n:]
	}
	if r.sink != nil {
		r.sink(line)
	}
}

// Lines returns the last tail lines (all when tail <= 0).
func (r *LogRing) Lines(tail int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if tail <= 0 || tail > len(r.lines) {
		tail = len(r.lines)
	}
	out := make([]string, tail)
	copy(out, r.lines[len(r.lines)-tail:])
	return out
}
