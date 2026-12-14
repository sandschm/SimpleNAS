package plugins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"simplenas/pkg/pluginapi"
)

// State of a plugin as shown to the UI.
type State string

// Plugin states (docs/architecture.md §7.2).
const (
	StateInstalled    State = "installed" // never started since the daemon came up, disabled
	StateStarting     State = "starting"
	StateRunning      State = "running"
	StateStopped      State = "stopped"
	StateRestarting   State = "restarting"
	StateError        State = "error"
	StateIncompatible State = "incompatible"
)

// Supervision parameters.
const (
	stopGrace       = 10 * time.Second
	crashWindow     = 10 * time.Minute
	crashLimit      = 5
	backoffStart    = time.Second
	backoffMax      = 60 * time.Second
	handshakePoll   = 100 * time.Millisecond
	logRingLines    = 200
	installingState = "installing" // message while the install hook runs
)

// Clock abstracts time for the supervisor (tests use a fake).
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// instance is the runtime of one installed plugin.
type instance struct {
	id       string
	manifest *pluginapi.Manifest // from the installed package

	mu       sync.Mutex
	state    State
	message  string // error or progress detail
	health   pluginapi.Health
	healthAt time.Time
	proc     Process
	client   *Client
	token    string
	cancel   context.CancelFunc
	done     chan struct{} // closed when the supervise loop has ended
	crashes  []time.Time
	ready    chan struct{} // closed once the first handshake succeeded in the current run
	log      *LogRing
}

func newInstance(id string, m *pluginapi.Manifest, sink func(string)) *instance {
	return &instance{id: id, manifest: m, state: StateInstalled, log: NewLogRing(logRingLines, sink)}
}

func (in *instance) setState(s State, msg string) {
	in.mu.Lock()
	in.state, in.message = s, msg
	in.mu.Unlock()
}

func (in *instance) snapshot() (State, string, pluginapi.Health) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.state, in.message, in.health
}

func (in *instance) isRunning() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.state == StateRunning
}

func newToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// startSpec builds the process description for a plugin.
func (m *Manager) startSpec(in *instance, token string) StartSpec {
	p := m.paths
	env := append(os.Environ(),
		pluginapi.EnvPluginID+"="+in.id,
		pluginapi.EnvPluginDir+"="+p.PluginDir(in.id),
		pluginapi.EnvDataDir+"="+p.DataDir(in.id),
		pluginapi.EnvSecretsDir+"="+p.SecretsDir(in.id),
		pluginapi.EnvSocket+"="+p.Socket(in.id),
		pluginapi.EnvCoreSocket+"="+p.CoreSocket(),
		pluginapi.EnvToken+"="+token,
		pluginapi.EnvProtocol+"="+strconv.Itoa(pluginapi.Protocol),
		pluginapi.EnvCoreVersion+"="+m.coreVersion,
		pluginapi.EnvLocale+"="+m.locale,
	)
	return StartSpec{
		ID:   in.id,
		Path: filepath.Join(p.PluginDir(in.id), filepath.FromSlash(in.manifest.Exec)),
		Dir:  p.PluginDir(in.id),
		Env:  env,
	}
}

// supervise runs the plugin process until ctx ends, restarting it after
// crashes with exponential backoff. It is the only goroutine that touches
// in.proc.
func (m *Manager) supervise(ctx context.Context, in *instance) {
	defer close(in.done)
	backoff := backoffStart
	for {
		if err := m.prepareDirs(in.id); err != nil {
			in.setState(StateError, "prepare directories: "+err.Error())
			return
		}
		token := newToken()
		in.mu.Lock()
		in.token = token
		in.client = NewClient(m.paths.Socket(in.id))
		in.ready = make(chan struct{})
		in.state, in.message = StateStarting, ""
		in.mu.Unlock()
		m.registerToken(in.id, token)

		proc, err := m.launcher.Start(ctx, m.startSpec(in, token), in.log)
		if err != nil {
			in.log.Add("core: start failed: " + err.Error())
			in.setState(StateError, "start failed: "+err.Error())
			m.unregisterToken(in.id)
			return
		}
		in.mu.Lock()
		in.proc = proc
		in.mu.Unlock()

		ok := m.handshake(ctx, in, proc)
		if !ok {
			// handshake failed: the state has been set by handshake; stop the process
			m.terminate(proc)
			m.unregisterToken(in.id)
			if s, _, _ := in.snapshot(); s == StateIncompatible || s == StateError {
				return
			}
		} else {
			select {
			case <-proc.Done():
			case <-ctx.Done():
				m.terminate(proc)
				m.unregisterToken(in.id)
				in.setState(StateStopped, "")
				return
			}
			m.unregisterToken(in.id)
		}
		if ctx.Err() != nil {
			in.setState(StateStopped, "")
			return
		}
		// crashed
		exitMsg := "exited"
		if proc.Err() != nil {
			exitMsg = proc.Err().Error()
		}
		in.log.Add("core: plugin " + exitMsg)
		now := m.clock.Now()
		in.mu.Lock()
		in.crashes = append(in.crashes, now)
		recent := in.crashes[:0]
		for _, t := range in.crashes {
			if now.Sub(t) <= crashWindow {
				recent = append(recent, t)
			}
		}
		in.crashes = recent
		n := len(recent)
		in.mu.Unlock()
		if n >= crashLimit {
			in.setState(StateError, fmt.Sprintf("crashed %d times within %s; not restarting (disable and enable again)", n, crashWindow))
			m.log.Warn("plugin gave up", "plugin", in.id, "crashes", n)
			return
		}
		in.setState(StateRestarting, fmt.Sprintf("restart in %s after: %s", backoff, exitMsg))
		select {
		case <-m.clock.After(backoff):
		case <-ctx.Done():
			in.setState(StateStopped, "")
			return
		}
		backoff *= 2
		if backoff > backoffMax {
			backoff = backoffMax
		}
	}
}

// handshake waits for the manifest, validates it, pushes settings and runs
// the install hook once. It returns false when the plugin must not be
// treated as running.
func (m *Manager) handshake(ctx context.Context, in *instance, proc Process) bool {
	deadline := time.Now().Add(handshakeTimeout)
	var got *pluginapi.Manifest
	for {
		hctx, cancel := context.WithTimeout(ctx, handshakePoll*5)
		mf, err := in.client.Manifest(hctx)
		cancel()
		if err == nil {
			got = mf
			break
		}
		select {
		case <-proc.Done():
			in.setState(StateRestarting, "exited during handshake")
			return false
		case <-ctx.Done():
			in.setState(StateStopped, "")
			return false
		case <-time.After(handshakePoll):
		}
		if time.Now().After(deadline) {
			in.log.Add("core: handshake timed out: " + err.Error())
			in.setState(StateRestarting, "handshake timed out")
			return false
		}
	}
	switch {
	case got.ID != in.id:
		in.setState(StateIncompatible, fmt.Sprintf("plugin reports id %q, package says %q", got.ID, in.id))
		return false
	case got.Protocol != pluginapi.Protocol:
		in.setState(StateIncompatible, fmt.Sprintf("plugin speaks protocol %d, core speaks %d", got.Protocol, pluginapi.Protocol))
		return false
	case got.Version != in.manifest.Version:
		in.setState(StateIncompatible, fmt.Sprintf("plugin reports version %s, package says %s", got.Version, in.manifest.Version))
		return false
	}
	settings, err := m.settingsFor(in)
	if err != nil {
		in.log.Add("core: load settings: " + err.Error())
	}
	if err := in.client.PutSettings(ctx, settings); err != nil {
		in.log.Add("core: plugin rejected the stored settings: " + err.Error())
	}
	rec, _ := m.record(in.id)
	if rec != nil && !rec.InstalledHook {
		in.setState(StateStarting, installingState)
		resp, err := in.client.Install(ctx)
		if err != nil {
			in.log.Add("core: install hook failed: " + err.Error())
			in.setState(StateError, "install hook failed: "+err.Error())
			return false
		}
		for _, line := range splitLines(resp.Log) {
			in.log.Add("install: " + line)
		}
		_ = m.store.Update(in.id, func(r *Record) *Record {
			if r != nil {
				r.InstalledHook = true
			}
			return r
		})
		m.sharesDirty(in)
	}
	in.mu.Lock()
	in.state, in.message = StateRunning, ""
	close(in.ready)
	in.mu.Unlock()
	m.log.Info("plugin running", "plugin", in.id, "version", got.Version)
	return true
}

// terminate stops a process gracefully, then by force.
func (m *Manager) terminate(proc Process) {
	if proc == nil {
		return
	}
	select {
	case <-proc.Done():
		return
	default:
	}
	_ = proc.Signal(syscall.SIGTERM)
	select {
	case <-proc.Done():
	case <-time.After(stopGrace):
		_ = proc.Kill()
		<-proc.Done()
	}
}

func (m *Manager) prepareDirs(id string) error {
	for _, d := range []struct {
		path string
		mode os.FileMode
	}{
		{filepath.Dir(m.paths.Socket(id)), 0o700},
		{m.paths.DataDir(id), 0o750},
		{m.paths.SecretsDir(id), 0o700},
	} {
		if err := os.MkdirAll(d.path, d.mode); err != nil {
			return err
		}
	}
	_ = os.Remove(m.paths.Socket(id))
	return nil
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
