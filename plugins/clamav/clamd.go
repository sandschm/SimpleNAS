package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// clamdClient speaks clamd's socket protocol (null-terminated "z"
// commands) on the daemon's Unix socket.
type clamdClient struct {
	socket string
}

func (c *clamdClient) dial(ctx context.Context) (net.Conn, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	return d.DialContext(ctx, "unix", c.socket)
}

// simple sends one command and returns the single reply.
func (c *clamdClient) simple(ctx context.Context, cmd string) (string, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write([]byte("z" + cmd + "\x00")); err != nil {
		return "", err
	}
	reply, err := bufio.NewReader(io.LimitReader(conn, 64<<10)).ReadString(0)
	if err != nil && !(errors.Is(err, io.EOF) && reply != "") {
		return "", err
	}
	return strings.TrimRight(reply, "\x00\r\n"), nil
}

// Ping reports whether clamd answers.
func (c *clamdClient) Ping(ctx context.Context) error {
	r, err := c.simple(ctx, "PING")
	if err != nil {
		return err
	}
	if r != "PONG" {
		return fmt.Errorf("unexpected answer %q", r)
	}
	return nil
}

// Version returns clamd's VERSION answer, e.g.
// "ClamAV 1.5.5/27845/Mon Dec 14 09:26:02 2026".
func (c *clamdClient) Version(ctx context.Context) (string, error) {
	return c.simple(ctx, "VERSION")
}

// Reply states of a scan.
const (
	replyFound = "FOUND"
	replyError = "ERROR"
	replyOK    = "OK"
)

// scanReply is one answer line of a scan.
type scanReply struct {
	Status string // FOUND | ERROR | OK | "" (unknown)
	Path   string
	Detail string // signature (FOUND) or error text (ERROR)
}

// parseScanReply splits "path: Signature FOUND", "path: message ERROR" and
// "path: OK". Signatures contain no ": ", error messages may, so FOUND
// splits at the last and ERROR at the first separator.
func parseScanReply(s string) scanReply {
	s = strings.TrimRight(s, "\x00\r\n")
	switch {
	case strings.HasSuffix(s, " FOUND"):
		body := strings.TrimSuffix(s, " FOUND")
		if i := strings.LastIndex(body, ": "); i >= 0 {
			return scanReply{Status: replyFound, Path: body[:i], Detail: body[i+2:]}
		}
		return scanReply{Status: replyFound, Detail: body}
	case strings.HasSuffix(s, " ERROR"):
		body := strings.TrimSuffix(s, " ERROR")
		if i := strings.Index(body, ": "); i >= 0 && strings.HasPrefix(body, "/") {
			return scanReply{Status: replyError, Path: body[:i], Detail: body[i+2:]}
		}
		return scanReply{Status: replyError, Detail: body}
	case strings.HasSuffix(s, ": OK"):
		return scanReply{Status: replyOK, Path: strings.TrimSuffix(s, ": OK")}
	}
	return scanReply{Detail: s}
}

// Scan lets clamd scan a file or a directory tree with all its threads
// (MULTISCAN) and calls onReply for every answer: one per infected file or
// error, and a single OK for a clean target. Cancelling ctx closes the
// connection, which makes clamd abandon the scan.
func (c *clamdClient) Scan(ctx context.Context, path string, onReply func(scanReply)) error {
	if strings.ContainsRune(path, 0) {
		return errors.New("invalid path")
	}
	conn, err := c.dial(ctx)
	if err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	defer conn.Close()
	if _, err := conn.Write([]byte("zMULTISCAN " + path + "\x00")); err != nil {
		return err
	}
	br := bufio.NewReaderSize(conn, 64<<10)
	for {
		line, err := br.ReadString(0)
		if strings.TrimRight(line, "\x00\r\n") != "" {
			onReply(parseScanReply(line))
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// clamdInfo is what the status page shows about the daemon.
type clamdInfo struct {
	Running   bool      `json:"running"`
	Engine    string    `json:"engine,omitempty"`
	DBVersion int       `json:"db_version,omitempty"`
	DBTime    time.Time `json:"db_time,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// parseVersion reads "ClamAV 1.5.5/27845/Mon Dec 14 09:26:02 2026". The
// database part is missing while no database is loaded.
func parseVersion(s string) clamdInfo {
	info := clamdInfo{Running: true}
	parts := strings.SplitN(strings.TrimSpace(s), "/", 3)
	info.Engine = strings.TrimSpace(strings.TrimPrefix(parts[0], "ClamAV"))
	if len(parts) >= 2 {
		info.DBVersion, _ = strconv.Atoi(strings.TrimSpace(parts[1]))
	}
	if len(parts) == 3 {
		for _, layout := range []string{"Mon Jan _2 15:04:05 2006", time.ANSIC} {
			if t, err := time.ParseInLocation(layout, strings.TrimSpace(parts[2]), time.Local); err == nil {
				info.DBTime = t
				break
			}
		}
	}
	return info
}

// clamdStatus asks clamd for its version, cached for a few seconds so that
// health checks and the status page stay cheap.
func (p *plugin) clamdStatus(ctx context.Context) clamdInfo {
	p.statusMu.Lock()
	if time.Since(p.statusAt) < 10*time.Second {
		defer p.statusMu.Unlock()
		return p.statusInfo
	}
	p.statusMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var info clamdInfo
	if v, err := p.clamd.Version(ctx); err != nil {
		info = clamdInfo{Error: err.Error()}
	} else {
		info = parseVersion(v)
	}
	p.statusMu.Lock()
	p.statusInfo, p.statusAt = info, time.Now()
	p.statusMu.Unlock()
	return info
}

// forgetStatus drops the cached clamd status (after restarts and updates).
func (p *plugin) forgetStatus() {
	p.statusMu.Lock()
	p.statusAt = time.Time{}
	p.statusMu.Unlock()
}

// waitForClamd polls until clamd answers or the time is up.
func (p *plugin) waitForClamd(ctx context.Context, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := p.clamd.Ping(pctx)
		cancel()
		if err == nil {
			p.forgetStatus()
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
		}
	}
}
