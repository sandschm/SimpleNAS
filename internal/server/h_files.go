package server

import (
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
)

func (s *Server) handleFileRoots(w http.ResponseWriter, r *http.Request) {
	roots, err := s.files.Roots(principalFrom(r))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, roots)
}

func (s *Server) handleFileList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	entries, err := s.files.List(principalFrom(r), q.Get("root"), q.Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

// inlineSafe lists content types a browser may render inline without
// executing script. Everything else is delivered as a download.
func inlineSafe(ctype string) bool {
	switch {
	case strings.HasPrefix(ctype, "image/") && ctype != "image/svg+xml":
		return true
	case strings.HasPrefix(ctype, "video/"), strings.HasPrefix(ctype, "audio/"):
		return true
	case ctype == "application/pdf", ctype == "text/plain":
		return true
	}
	return false
}

func (s *Server) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p := principalFrom(r)
	st, err := s.files.Stat(p, q.Get("root"), q.Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	name := filepath.Base(q.Get("path"))
	if name == "." || name == "/" || name == "" {
		name = "download"
	}
	// Never let user content run on our origin.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if st.IsDir() {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"; filename*=UTF-8''%s.zip`, asciiName(name), url.PathEscape(name)))
		if err := s.files.Zip(p, q.Get("root"), q.Get("path"), w); err != nil {
			s.log.Warn("zip download failed", "err", err)
		}
		return
	}
	f, root, info, err := s.files.Open(p, q.Get("root"), q.Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	defer root.Close()
	defer f.Close()
	ctype := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if i := strings.IndexByte(ctype, ';'); i > 0 {
		ctype = ctype[:i]
	}
	disp := "attachment"
	if q.Get("inline") == "1" && inlineSafe(ctype) {
		disp = "inline"
		if ctype == "text/plain" {
			ctype = "text/plain; charset=utf-8"
		}
	} else {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, disp, asciiName(name), url.PathEscape(name)))
	http.ServeContent(w, r, name, info.ModTime(), f)
}

func asciiName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 32 || r > 126 || r == '"' || r == '\\' {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (s *Server) handleFileUpload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p := principalFrom(r)
	mr, err := r.MultipartReader()
	if err != nil {
		badRequest(w, "multipart upload expected")
		return
	}
	var uploaded []string
	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		if part.FormName() != "file" || part.FileName() == "" {
			part.Close()
			continue
		}
		name := filepath.Base(part.FileName())
		if _, err := s.files.Upload(p, q.Get("root"), q.Get("path"), name, part); err != nil {
			part.Close()
			fail(w, err)
			return
		}
		part.Close()
		uploaded = append(uploaded, name)
	}
	if uploaded == nil {
		uploaded = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploaded": uploaded})
}

func (s *Server) handleFileMkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Root string `json:"root"`
		Path string `json:"path"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := s.files.Mkdir(principalFrom(r), req.Root, req.Path); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleFileRename(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Root string `json:"root"`
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := s.files.Rename(principalFrom(r), req.Root, req.From, req.To); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleFileDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Root  string   `json:"root"`
		Paths []string `json:"paths"`
	}
	if !decode(w, r, &req) {
		return
	}
	for _, p := range req.Paths {
		if err := s.files.Delete(principalFrom(r), req.Root, p); err != nil {
			fail(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
