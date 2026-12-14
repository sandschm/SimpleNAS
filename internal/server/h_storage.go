package server

import (
	"net/http"
	"os"
	"path/filepath"
	"simplenas/pkg/pluginapi"
	"sort"
	"strings"

	"simplenas/internal/raid"
	"simplenas/internal/shares"
	"simplenas/internal/storage"
)

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	devs, err := storage.ListBlockDevices(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	// annotate devices used by managed mounts
	mounts, _ := s.mounts.List(r.Context())
	byUUID := map[string]string{}
	for _, m := range mounts {
		if m.Kind == storage.KindDisk {
			byUUID[strings.TrimPrefix(m.Source, "UUID=")] = m.ID
		}
	}
	var annotate func(list []storage.BlockDevice)
	annotate = func(list []storage.BlockDevice) {
		for i := range list {
			if id, ok := byUUID[list[i].UUID]; ok && list[i].UUID != "" {
				list[i].Managed = id
			}
			annotate(list[i].Children)
		}
	}
	annotate(devs)
	writeJSON(w, http.StatusOK, devs)
}

func (s *Server) handleFilesystems(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"filesystems": storage.SupportedFilesystems(r.Context()),
		"zfs":         storage.ZFSAvailable(r.Context()),
		"mdadm":       raid.Available(),
		"mount_base":  s.cfg.Storage.MountBase,
	})
}

// handleBrowse lists subdirectories for the path picker.
func (s *Server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		p = "/"
	}
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		badRequest(w, "absolute path required")
		return
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		fail(w, err)
		return
	}
	type dir struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	dirs := []dir{}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		full := filepath.Join(p, e.Name())
		if !browsable(full) {
			continue
		}
		dirs = append(dirs, dir{Name: e.Name(), Path: full})
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name) })
	parent := filepath.Dir(p)
	writeJSON(w, http.StatusOK, map[string]any{"path": p, "parent": parent, "dirs": dirs})
}

// browsable hides system locations from the path picker (top-level
// directories stay visible so that their children can be reached).
func browsable(p string) bool {
	if strings.Count(p, "/") == 1 {
		switch p {
		case "/proc", "/sys", "/dev", "/run", "/boot", "/etc", "/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/snap", "/lost+found", "/root", "/tmp":
			return false
		}
		return true
	}
	return shares.PathAllowed(p)
}

func (s *Server) handleListMounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.mounts.List(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateMount(w http.ResponseWriter, r *http.Request) {
	var req storage.MountRequest
	if !decode(w, r, &req) {
		return
	}
	mt, err := s.mounts.Create(bg(r), req)
	if err != nil {
		fail(w, err)
		return
	}
	s.log.Info("mount created", "name", mt.Name, "kind", mt.Kind, "source", mt.Source, "by", principalFrom(r).Username)
	s.emit(pluginapi.EventMountChanged, mountEvent("added", mt.ID))
	writeJSON(w, http.StatusCreated, mt)
}

func (s *Server) handleRemoveMount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q := r.URL.Query()
	mt, err := s.mounts.Get(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	affected, err := s.shares.SharesUnder(mt.ID, mt.MountPoint)
	if err != nil {
		fail(w, err)
		return
	}
	ctx := bg(r)
	removedShares := []string{}
	if len(affected) > 0 && q.Get("remove_shares") != "1" && q.Get("remove_shares") != "true" {
		names := make([]string, 0, len(affected))
		for _, sh := range affected {
			names = append(names, sh.Name)
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "mount is used by shares", "code": "shares_in_use", "shares": names,
		})
		return
	}
	// Unmount first: if that fails (busy), the share definitions stay intact.
	if mt.Mounted {
		if err := s.mounts.Deactivate(ctx, id); err != nil {
			fail(w, err)
			return
		}
	}
	if len(affected) > 0 {
		removedShares, err = s.shares.DeleteByMount(ctx, mt.ID, mt.MountPoint)
		if err != nil {
			fail(w, err)
			return
		}
	}
	export := q.Get("export") == "1" || q.Get("export") == "true"
	removed, err := s.mounts.Remove(ctx, id, export)
	if err != nil {
		fail(w, err)
		return
	}
	resp := map[string]any{"ok": true, "removed_shares": removedShares, "device": removed.Device}
	if q.Get("eject") == "1" || q.Get("eject") == "true" {
		disk := parentDisk(r, removed.Device)
		if disk != "" {
			if err := storage.Eject(ctx, disk); err != nil {
				resp["eject_error"] = err.Error()
			} else {
				resp["ejected"] = disk
			}
		}
	}
	s.log.Info("mount removed", "name", removed.Name, "by", principalFrom(r).Username)
	s.emit(pluginapi.EventMountChanged, mountEvent("removed", id))
	writeJSON(w, http.StatusOK, resp)
}

// parentDisk resolves the whole-disk path for a partition path.
func parentDisk(r *http.Request, dev string) string {
	if dev == "" {
		return ""
	}
	devs, err := storage.ListBlockDevices(r.Context())
	if err != nil {
		return ""
	}
	bd := storage.FindDevice(devs, dev)
	if bd == nil {
		return ""
	}
	for bd.Parent != "" {
		p := storage.FindDevice(devs, "/dev/"+bd.Parent)
		if p == nil {
			break
		}
		bd = p
	}
	if bd.Type != "disk" {
		return ""
	}
	return bd.Path
}

func (s *Server) handleActivateMount(w http.ResponseWriter, r *http.Request) {
	if err := s.mounts.Activate(bg(r), r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	mt, _ := s.mounts.Get(r.Context(), r.PathValue("id"))
	s.emit(pluginapi.EventMountChanged, mountEvent("mounted", r.PathValue("id")))
	writeJSON(w, http.StatusOK, mt)
}

func (s *Server) handleDeactivateMount(w http.ResponseWriter, r *http.Request) {
	if err := s.mounts.Deactivate(bg(r), r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	mt, _ := s.mounts.Get(r.Context(), r.PathValue("id"))
	s.emit(pluginapi.EventMountChanged, mountEvent("unmounted", r.PathValue("id")))
	writeJSON(w, http.StatusOK, mt)
}

func (s *Server) handleFormat(w http.ResponseWriter, r *http.Request) {
	var req storage.FormatRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Device == "" || req.FSType == "" {
		badRequest(w, "device and fstype required")
		return
	}
	mounts, _ := s.mounts.List(r.Context())
	managed := map[string]string{}
	for _, m := range mounts {
		if m.Kind == storage.KindDisk {
			managed[strings.TrimPrefix(m.Source, "UUID=")] = m.Name
		}
	}
	res, err := storage.Format(bg(r), req, managed)
	if err != nil {
		fail(w, err)
		return
	}
	s.log.Warn("device formatted", "device", req.Device, "fstype", req.FSType, "by", principalFrom(r).Username)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleEject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Device string `json:"device"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := storage.Eject(bg(r), req.Device); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListRaid(w http.ResponseWriter, r *http.Request) {
	arrays, err := raid.List(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	mounts, _ := s.mounts.List(r.Context())
	for i := range arrays {
		for _, m := range mounts {
			if m.Kind == storage.KindDisk && arrays[i].FSUUID != "" && m.Source == "UUID="+arrays[i].FSUUID {
				arrays[i].Managed = m.ID
			}
		}
	}
	writeJSON(w, http.StatusOK, arrays)
}

func (s *Server) handleCreateRaid(w http.ResponseWriter, r *http.Request) {
	var req raid.CreateRequest
	if !decode(w, r, &req) {
		return
	}
	a, err := raid.Create(bg(r), req, s.cfg.Storage.MdadmConf)
	if err != nil {
		fail(w, err)
		return
	}
	s.log.Warn("raid created", "array", a.Path, "level", a.Level, "devices", req.Devices, "by", principalFrom(r).Username)
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) handleStopRaid(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	zero := r.URL.Query().Get("zero") == "1" || r.URL.Query().Get("zero") == "true"
	if err := raid.Stop(bg(r), "/dev/"+strings.TrimPrefix(name, "/dev/"), zero, s.cfg.Storage.MdadmConf); err != nil {
		fail(w, err)
		return
	}
	s.log.Warn("raid stopped", "array", name, "zeroed", zero, "by", principalFrom(r).Username)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleZFS(w http.ResponseWriter, r *http.Request) {
	pools, err := storage.ZFSListPools(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	importable, _ := storage.ZFSImportable(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"available": storage.ZFSAvailable(r.Context()), "pools": pools, "importable": importable,
	})
}

func (s *Server) handleZFSImport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pool string `json:"pool"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := storage.ZFSImport(bg(r), req.Pool); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
