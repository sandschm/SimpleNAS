// Package system reports host information and resource statistics.
package system

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"simplenas/internal/sysutil"
)

// Info is static host information.
type Info struct {
	Hostname    string   `json:"hostname"`
	OS          string   `json:"os"`
	OSID        string   `json:"os_id"`
	Kernel      string   `json:"kernel"`
	Arch        string   `json:"arch"`
	Model       string   `json:"model"`
	BootTime    int64    `json:"boot_time"`
	IPs         []string `json:"ips"`
	Version     string   `json:"version"`
	CPUs        int      `json:"cpus"`
	MemoryTotal uint64   `json:"memory_total"`
}

// Stats are live resource numbers.
type Stats struct {
	Timestamp  int64      `json:"timestamp"`
	Uptime     float64    `json:"uptime"`
	Load       [3]float64 `json:"load"`
	CPUPercent float64    `json:"cpu_percent"`
	MemTotal   uint64     `json:"mem_total"`
	MemUsed    uint64     `json:"mem_used"`
	MemAvail   uint64     `json:"mem_available"`
	SwapTotal  uint64     `json:"swap_total"`
	SwapUsed   uint64     `json:"swap_used"`
	TempC      float64    `json:"temp_c"`
	NetRxBytes uint64     `json:"net_rx_bytes"`
	NetTxBytes uint64     `json:"net_tx_bytes"`
	NetRxRate  float64    `json:"net_rx_rate"`
	NetTxRate  float64    `json:"net_tx_rate"`
	RootUsed   uint64     `json:"root_used"`
	RootTotal  uint64     `json:"root_total"`
}

// Monitor samples /proc for statistics.
type Monitor struct {
	version string

	mu       sync.Mutex
	prevCPU  [2]uint64 // idle, total
	prevNet  [2]uint64
	prevTime time.Time
}

// NewMonitor returns a monitor reporting the given software version.
func NewMonitor(version string) *Monitor {
	m := &Monitor{version: version}
	m.sample() // prime
	return m
}

func osRelease() (pretty, id string) {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return runtime.GOOS, runtime.GOOS
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			pretty = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
		}
		if strings.HasPrefix(line, "ID=") {
			id = strings.Trim(strings.TrimPrefix(line, "ID="), `"`)
		}
	}
	return
}

// IPv4Addresses lists non-loopback IPv4 addresses of physical interfaces.
func IPv4Addresses() []string {
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagUp == 0 {
			continue
		}
		n := ifc.Name
		if strings.HasPrefix(n, "docker") || strings.HasPrefix(n, "br-") || strings.HasPrefix(n, "veth") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				out = append(out, ipn.IP.String())
			}
		}
	}
	sort.Strings(out)
	return out
}

// PrimarySubnet guesses the LAN subnet (CIDR) of the first physical interface.
func PrimarySubnet() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagUp == 0 {
			continue
		}
		n := ifc.Name
		if strings.HasPrefix(n, "docker") || strings.HasPrefix(n, "br-") || strings.HasPrefix(n, "veth") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				return ipn.IP.Mask(ipn.Mask).String() + "/" + strconv.Itoa(maskBits(ipn.Mask))
			}
		}
	}
	return ""
}

func maskBits(m net.IPMask) int {
	ones, _ := m.Size()
	return ones
}

// Info returns static host info.
func (m *Monitor) Info() *Info {
	host, _ := os.Hostname()
	pretty, id := osRelease()
	kernel := ""
	if out, err := sysutil.Run(context.Background(), "uname", "-r"); err == nil {
		kernel = strings.TrimSpace(out)
	}
	model := strings.TrimRight(sysutil.ReadTrimmed("/proc/device-tree/model"), "\x00")
	if model == "" {
		model = sysutil.ReadTrimmed("/sys/devices/virtual/dmi/id/product_name")
	}
	mem := readMeminfo()
	var boot int64
	if up := uptimeSeconds(); up > 0 {
		boot = time.Now().Unix() - int64(up)
	}
	return &Info{
		Hostname: host, OS: pretty, OSID: id, Kernel: kernel, Arch: runtime.GOARCH, Model: model,
		BootTime: boot, IPs: IPv4Addresses(), Version: m.version, CPUs: runtime.NumCPU(),
		MemoryTotal: mem["MemTotal"] * 1024,
	}
}

func uptimeSeconds() float64 {
	f := sysutil.ReadTrimmed("/proc/uptime")
	if f == "" {
		return 0
	}
	parts := strings.Fields(f)
	v, _ := strconv.ParseFloat(parts[0], 64)
	return v
}

// MemoryTotalMB returns the installed RAM in MB (0 when unknown).
func MemoryTotalMB() int {
	return int(readMeminfo()["MemTotal"] / 1024)
}

func readMeminfo() map[string]uint64 {
	m := map[string]uint64{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Fields(sc.Text())
		if len(parts) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(parts[1], 10, 64)
		m[strings.TrimSuffix(parts[0], ":")] = v
	}
	return m
}

func readCPU() (idle, total uint64) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Fields(sc.Text())
		if len(parts) < 5 || parts[0] != "cpu" {
			continue
		}
		for i, p := range parts[1:] {
			v, _ := strconv.ParseUint(p, 10, 64)
			total += v
			if i == 3 || i == 4 { // idle + iowait
				idle += v
			}
		}
		return
	}
	return
}

func readNet() (rx, tx uint64) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		i := strings.IndexByte(line, ':')
		if i < 0 {
			continue
		}
		name := strings.TrimSpace(line[:i])
		if name == "lo" || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "br-") {
			continue
		}
		parts := strings.Fields(line[i+1:])
		if len(parts) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(parts[0], 10, 64)
		t, _ := strconv.ParseUint(parts[8], 10, 64)
		rx += r
		tx += t
	}
	return
}

func readTemp() float64 {
	matches, _ := filepath.Glob("/sys/class/thermal/thermal_zone*/temp")
	for _, p := range matches {
		if v, err := strconv.ParseFloat(sysutil.ReadTrimmed(p), 64); err == nil && v > 0 {
			return v / 1000
		}
	}
	return 0
}

func (m *Monitor) sample() (cpuPct float64, rxRate, txRate float64, rx, tx uint64) {
	idle, total := readCPU()
	rx, tx = readNet()
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.prevCPU[1] > 0 && total > m.prevCPU[1] {
		dIdle := float64(idle - m.prevCPU[0])
		dTotal := float64(total - m.prevCPU[1])
		cpuPct = 100 * (1 - dIdle/dTotal)
	}
	if !m.prevTime.IsZero() {
		dt := now.Sub(m.prevTime).Seconds()
		if dt > 0 {
			if rx >= m.prevNet[0] {
				rxRate = float64(rx-m.prevNet[0]) / dt
			}
			if tx >= m.prevNet[1] {
				txRate = float64(tx-m.prevNet[1]) / dt
			}
		}
	}
	m.prevCPU = [2]uint64{idle, total}
	m.prevNet = [2]uint64{rx, tx}
	m.prevTime = now
	return
}

// Stats returns a fresh sample.
func (m *Monitor) Stats() *Stats {
	cpu, rxr, txr, rx, tx := m.sample()
	mem := readMeminfo()
	s := &Stats{
		Timestamp:  time.Now().Unix(),
		Uptime:     uptimeSeconds(),
		CPUPercent: round1(cpu),
		MemTotal:   mem["MemTotal"] * 1024,
		MemAvail:   mem["MemAvailable"] * 1024,
		SwapTotal:  mem["SwapTotal"] * 1024,
		TempC:      round1(readTemp()),
		NetRxBytes: rx, NetTxBytes: tx, NetRxRate: rxr, NetTxRate: txr,
	}
	if s.MemTotal >= s.MemAvail {
		s.MemUsed = s.MemTotal - s.MemAvail
	}
	if mem["SwapTotal"] >= mem["SwapFree"] {
		s.SwapUsed = (mem["SwapTotal"] - mem["SwapFree"]) * 1024
	}
	if la := sysutil.ReadTrimmed("/proc/loadavg"); la != "" {
		parts := strings.Fields(la)
		for i := 0; i < 3 && i < len(parts); i++ {
			s.Load[i], _ = strconv.ParseFloat(parts[i], 64)
		}
	}
	if total, used, err := DiskUsage("/"); err == nil {
		s.RootTotal, s.RootUsed = total, used
	}
	return s
}

func round1(v float64) float64 { return float64(int(v*10+0.5)) / 10 }

// Power actions

// Reboot schedules a reboot in two seconds.
func Reboot() {
	go func() {
		time.Sleep(2 * time.Second)
		_ = sysutil.Systemctl(context.Background(), "reboot")
	}()
}

// Shutdown schedules a power off in two seconds.
func Shutdown() {
	go func() {
		time.Sleep(2 * time.Second)
		_ = sysutil.Systemctl(context.Background(), "poweroff")
	}()
}

// FormatBytes renders a human readable size.
func FormatBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
