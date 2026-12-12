// Package raid manages Linux md software RAID arrays via mdadm.
package raid

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"simplenas/internal/storage"
	"simplenas/internal/sysutil"
)

// Member is one array component.
type Member struct {
	Path  string `json:"path"`
	State string `json:"state"`
}

// Array describes an md device.
type Array struct {
	Name       string   `json:"name"`  // md127
	Path       string   `json:"path"`  // /dev/md127
	Label      string   `json:"label"` // mdadm "Name:" (e.g. nas:data)
	Level      string   `json:"level"` // raid1
	Size       uint64   `json:"size"`  // bytes
	State      string   `json:"state"` // clean, active, degraded, ...
	Degraded   bool     `json:"degraded"`
	Devices    []Member `json:"devices"`
	UUID       string   `json:"uuid"`
	FSType     string   `json:"fstype"`
	FSUUID     string   `json:"fs_uuid"`
	Mountpoint string   `json:"mountpoint"`
	Sync       *Sync    `json:"sync,omitempty"`
	Managed    string   `json:"managed,omitempty"`
}

// Sync is a resync/rebuild progress snapshot.
type Sync struct {
	Action  string  `json:"action"`
	Percent float64 `json:"percent"`
	Finish  string  `json:"finish"`
	Speed   string  `json:"speed"`
}

// CreateRequest describes a new array.
type CreateRequest struct {
	Name    string   `json:"name"`
	Level   string   `json:"level"` // 0,1,5,6,10
	Devices []string `json:"devices"`
	Spares  int      `json:"spares"`
}

var levelMin = map[string]int{"0": 2, "1": 2, "5": 3, "6": 4, "10": 4}

var (
	reMdstat = regexp.MustCompile(`^(md\d+)\s*:\s*(\S+)\s+(\S+)\s+(.*)$`)
	reSync   = regexp.MustCompile(`\[[=>.]+\]\s+(\w+)\s*=\s*([\d.]+)%.*finish=([\d.]+min)\s+speed=(\S+)`)
)

// List returns all md arrays.
func List(ctx context.Context) ([]Array, error) {
	f, err := os.Open("/proc/mdstat")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Array{}, nil
		}
		return nil, err
	}
	defer f.Close()
	var names []string
	syncs := map[string]*Sync{}
	var last string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if m := reMdstat.FindStringSubmatch(line); m != nil {
			names = append(names, m[1])
			last = m[1]
			continue
		}
		if m := reSync.FindStringSubmatch(line); m != nil && last != "" {
			pct, _ := strconv.ParseFloat(m[2], 64)
			syncs[last] = &Sync{Action: m[1], Percent: pct, Finish: m[3], Speed: m[4]}
		}
	}
	devs, _ := storage.ListBlockDevices(ctx)
	arrays := make([]Array, 0, len(names))
	for _, n := range names {
		a := Array{Name: n, Path: "/dev/" + n, Devices: []Member{}, Sync: syncs[n]}
		detail(ctx, &a)
		if bd := storage.FindDevice(devs, a.Path); bd != nil {
			a.Size = bd.Size
			a.FSType = storage.NormalizeFSType(bd.FSType)
			a.FSUUID = bd.UUID
			if len(bd.Mountpoints) > 0 {
				a.Mountpoint = bd.Mountpoints[0]
			}
			if a.FSType == "" && len(bd.Children) > 0 {
				c := bd.Children[0]
				a.FSType = storage.NormalizeFSType(c.FSType)
				a.FSUUID = c.UUID
				if len(c.Mountpoints) > 0 {
					a.Mountpoint = c.Mountpoints[0]
				}
			}
		}
		arrays = append(arrays, a)
	}
	sort.Slice(arrays, func(i, j int) bool { return arrays[i].Name < arrays[j].Name })
	return arrays, nil
}

func detail(ctx context.Context, a *Array) {
	out, err := sysutil.Run(ctx, "mdadm", "--detail", a.Path)
	if err != nil {
		return
	}
	parseDetail(out, a)
}

// parseDetail fills the array from `mdadm --detail` output.
func parseDetail(out string, a *Array) {
	inDevices := false
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if inDevices {
			f := strings.Fields(t)
			last := f[len(f)-1]
			switch {
			case len(f) >= 5 && strings.HasPrefix(last, "/dev/"):
				a.Devices = append(a.Devices, Member{Path: last, State: strings.Join(f[4:len(f)-1], " ")})
			case len(f) >= 5 && (last == "removed" || last == "spare" || last == "faulty"):
				a.Devices = append(a.Devices, Member{Path: "", State: last})
			}
			continue
		}
		// device table header: "Number   Major   Minor   RaidDevice State"
		if strings.HasPrefix(t, "Number") && strings.Contains(t, "RaidDevice") {
			inDevices = true
			continue
		}
		k, v, ok := strings.Cut(t, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "Raid Level":
			a.Level = v
		case "State":
			a.State = v
			a.Degraded = strings.Contains(v, "degraded") || strings.Contains(v, "FAILED")
		case "Name":
			if fs := strings.Fields(v); len(fs) > 0 {
				a.Label = strings.TrimPrefix(fs[0], "any:")
			}
		case "UUID":
			a.UUID = v
		}
	}
}

// Create builds a new array and records it in mdadm.conf.
func Create(ctx context.Context, req CreateRequest, confPath string) (*Array, error) {
	level := strings.TrimPrefix(strings.ToLower(req.Level), "raid")
	min, ok := levelMin[level]
	if !ok {
		return nil, fmt.Errorf("unsupported RAID level %q (use 0, 1, 5, 6, 10)", req.Level)
	}
	n := len(req.Devices)
	if req.Spares < 0 || req.Spares >= n {
		return nil, errors.New("invalid spare count")
	}
	active := n - req.Spares
	if active < min {
		return nil, fmt.Errorf("RAID %s needs at least %d active devices (plus spares)", level, min)
	}
	if level == "10" && active%2 != 0 {
		return nil, errors.New("RAID 10 needs an even number of active devices")
	}
	name := sysutil.SanitizeName(req.Name, "raid")
	devs, err := storage.ListBlockDevices(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, d := range req.Devices {
		if seen[d] {
			return nil, fmt.Errorf("device %s listed twice", d)
		}
		seen[d] = true
		bd := storage.FindDevice(devs, d)
		if bd == nil {
			return nil, fmt.Errorf("device %s not found", d)
		}
		if bd.System {
			return nil, fmt.Errorf("%s is a system device", d)
		}
		if bd.Type != "disk" && bd.Type != "part" {
			return nil, fmt.Errorf("%s is not a disk or partition", d)
		}
		for _, x := range storage.Flatten([]storage.BlockDevice{*bd}) {
			if len(x.Mountpoints) > 0 {
				return nil, fmt.Errorf("%s is mounted at %s", x.Path, x.Mountpoints[0])
			}
			if x.RaidMember {
				return nil, fmt.Errorf("%s already belongs to a RAID array", x.Path)
			}
		}
	}
	for _, d := range req.Devices {
		bd := storage.FindDevice(devs, d)
		for _, c := range storage.Flatten(bd.Children) {
			_, _ = sysutil.Run(ctx, "wipefs", "-a", "-f", c.Path)
		}
		if _, err := sysutil.Run(ctx, "wipefs", "-a", "-f", d); err != nil {
			return nil, fmt.Errorf("wipe %s: %w", d, err)
		}
	}
	_, _ = sysutil.Run(ctx, "udevadm", "settle")

	mdPath := "/dev/md/" + name
	args := []string{"--create", mdPath, "--run", "--force", "--metadata=1.2", "--homehost=any",
		"--name=" + name, "--level=" + level, "--raid-devices=" + strconv.Itoa(n-req.Spares)}
	if req.Spares > 0 {
		args = append(args, "--spare-devices="+strconv.Itoa(req.Spares))
	}
	if level != "0" {
		args = append(args, "--bitmap=internal")
	}
	args = append(args, req.Devices...)
	ctx2, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if _, err := sysutil.Run(ctx2, "mdadm", args...); err != nil {
		return nil, fmt.Errorf("mdadm --create: %w", err)
	}
	_, _ = sysutil.Run(ctx, "udevadm", "settle")
	if err := UpdateConf(ctx, confPath); err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(mdPath)
	if err != nil {
		real = mdPath
	}
	arrays, err := List(ctx)
	if err != nil {
		return nil, err
	}
	for i := range arrays {
		if arrays[i].Path == real {
			return &arrays[i], nil
		}
	}
	return &Array{Name: filepath.Base(real), Path: real, Level: "raid" + level, Label: name}, nil
}

// Stop stops an array; with zero set, member superblocks are erased so the
// disks can be reused.
func Stop(ctx context.Context, path string, zero bool, confPath string) error {
	arrays, err := List(ctx)
	if err != nil {
		return err
	}
	var a *Array
	for i := range arrays {
		if arrays[i].Path == path || arrays[i].Name == path {
			a = &arrays[i]
		}
	}
	if a == nil {
		return fmt.Errorf("array %s not found", path)
	}
	if a.Mountpoint != "" {
		return fmt.Errorf("array is mounted at %s; remove the mount first", a.Mountpoint)
	}
	devs, _ := storage.ListBlockDevices(ctx)
	if bd := storage.FindDevice(devs, a.Path); bd != nil && bd.System {
		return errors.New("refusing to stop a system array")
	}
	if _, err := sysutil.Run(ctx, "mdadm", "--stop", a.Path); err != nil {
		return fmt.Errorf("mdadm --stop: %w", err)
	}
	if zero {
		for _, m := range a.Devices {
			if m.Path != "" {
				_, _ = sysutil.Run(ctx, "mdadm", "--zero-superblock", m.Path)
				_, _ = sysutil.Run(ctx, "wipefs", "-a", "-f", m.Path)
			}
		}
	}
	return UpdateConf(ctx, confPath)
}

const (
	markBegin = "# BEGIN SimpleNAS managed arrays"
	markEnd   = "# END SimpleNAS managed arrays"
)

// UpdateConf rewrites the SimpleNAS block of mdadm.conf from the running
// arrays and refreshes the initramfs when available. ARRAY lines that were
// present outside the block (foreign configuration) are kept and not
// duplicated.
func UpdateConf(ctx context.Context, confPath string) error {
	if confPath == "" || !sysutil.CommandExists("mdadm") {
		return nil
	}
	scan, _ := sysutil.Run(ctx, "mdadm", "--detail", "--scan")
	existing, _ := os.ReadFile(confPath)
	content := stripBlock(string(existing))
	if content == "" {
		content = "# mdadm.conf created by SimpleNAS\nDEVICE partitions containers\nCREATE owner=root group=disk mode=0660 auto=yes\nHOMEHOST <ignore>\nMAILADDR root\n"
	}
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	known := map[string]bool{}
	for _, line := range strings.Split(content, "\n") {
		if u := arrayUUID(line); u != "" {
			known[u] = true
		}
	}
	var block strings.Builder
	block.WriteString(markBegin + "\n")
	for _, line := range strings.Split(strings.TrimSpace(scan), "\n") {
		if strings.HasPrefix(line, "ARRAY") && !known[arrayUUID(line)] {
			block.WriteString(line + "\n")
		}
	}
	block.WriteString(markEnd + "\n")
	content += block.String()
	if _, err := sysutil.WriteFileIfChanged(confPath, []byte(content), 0o644); err != nil {
		return err
	}
	if sysutil.CommandExists("update-initramfs") {
		go func() {
			c, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancel()
			_, _ = sysutil.Run(c, "update-initramfs", "-u")
		}()
	}
	return nil
}

func arrayUUID(line string) string {
	if !strings.HasPrefix(line, "ARRAY") {
		return ""
	}
	for _, f := range strings.Fields(line) {
		if strings.HasPrefix(f, "UUID=") {
			return strings.ToLower(strings.TrimPrefix(f, "UUID="))
		}
	}
	return ""
}

// stripBlock removes the SimpleNAS managed block, keeping everything else.
func stripBlock(s string) string {
	start := strings.Index(s, markBegin)
	if start < 0 {
		return s
	}
	end := strings.Index(s, markEnd)
	if end < 0 {
		return s[:start]
	}
	rest := strings.TrimLeft(s[end+len(markEnd):], "\n")
	return s[:start] + rest
}

// Available reports whether mdadm is installed.
func Available() bool { return sysutil.CommandExists("mdadm") }
