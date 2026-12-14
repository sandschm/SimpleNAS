package docker

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// fakeEngine is a tiny Docker engine on a Unix socket: images, containers,
// image removal with the engine's conflict rules, and prune.
type fakeEngine struct {
	mu         sync.Mutex
	images     []fakeImage
	containers []map[string]any
	deleted    []string // refs passed to DELETE /images/…
	pruneQuery string
}

type fakeImage struct {
	ID      string
	Tags    []string
	Digests []string
	Size    int64
}

func (e *fakeEngine) usedIDs() map[string]bool {
	used := map[string]bool{}
	for _, c := range e.containers {
		if id, _ := c["ImageID"].(string); id != "" {
			used[id] = true
		}
	}
	return used
}

func (e *fakeEngine) serve(t *testing.T) *Client {
	t.Helper()
	// macOS temp paths are too long for a Unix socket
	dir, err := os.MkdirTemp("/tmp", "sndk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	conflict := func(w http.ResponseWriter, msg string) {
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /images/json", func(w http.ResponseWriter, _ *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		out := []map[string]any{}
		for _, img := range e.images {
			tags, digests := img.Tags, img.Digests
			if len(tags) == 0 {
				tags = []string{"<none>:<none>"}
			}
			if len(digests) == 0 {
				digests = []string{"<none>@<none>"}
			}
			out = append(out, map[string]any{"Id": img.ID, "RepoTags": tags, "RepoDigests": digests, "Size": img.Size, "Created": 1700000000})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, _ *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		cs := e.containers
		if cs == nil {
			cs = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(cs)
	})
	mux.HandleFunc("DELETE /images/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		ref := r.PathValue("ref")
		e.deleted = append(e.deleted, ref)
		if r.URL.Query().Get("force") != "" {
			t.Errorf("image removal must never be forced: %s", r.URL)
		}
		used := e.usedIDs()
		for i := range e.images {
			img := &e.images[i]
			byID := img.ID == ref
			idx, list := -1, &img.Tags
			for j, tg := range img.Tags {
				if tg == ref {
					idx = j
				}
			}
			if idx < 0 {
				for j, d := range img.Digests {
					if d == ref {
						idx, list = j, &img.Digests
					}
				}
			}
			if !byID && idx < 0 {
				continue
			}
			last := byID || len(img.Tags)+len(img.Digests) == 1 || (list == &img.Tags && len(img.Tags) == 1)
			if last && used[img.ID] {
				conflict(w, "conflict: unable to remove repository reference (must force) - container abc is using its referenced image")
				return
			}
			if byID && len(img.Tags)+len(img.Digests) > 1 {
				conflict(w, "conflict: unable to delete (must be forced) - image is referenced in multiple repositories")
				return
			}
			if last {
				e.images = append(e.images[:i], e.images[i+1:]...)
			} else {
				*list = append((*list)[:idx], (*list)[idx+1:]...)
			}
			_, _ = w.Write([]byte(`[{"Untagged":"x"}]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image: " + ref})
	})
	mux.HandleFunc("POST /images/prune", func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.pruneQuery = r.URL.Query().Get("filters")
		used := e.usedIDs()
		var keep []fakeImage
		var freed int64
		for _, img := range e.images {
			if used[img.ID] {
				keep = append(keep, img)
			} else {
				freed += img.Size
			}
		}
		e.images = keep
		_ = json.NewEncoder(w).Encode(map[string]any{"ImagesDeleted": []any{}, "SpaceReclaimed": freed})
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return New(sock)
}

func sha(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func testEngine() *fakeEngine {
	return &fakeEngine{
		images: []fakeImage{
			{ID: sha("a"), Tags: []string{"nginx:latest"}, Digests: []string{"nginx@sha256:111"}, Size: 100},
			{ID: sha("b"), Tags: []string{"redis:latest"}, Size: 50},
			{ID: sha("c"), Tags: []string{"old/app:1", "old/app:stable"}, Digests: []string{"old/app@sha256:222"}, Size: 30},
			{ID: sha("d"), Size: 7}, // dangling
			{ID: sha("e"), Digests: []string{"ghcr.io/x/pinned@sha256:333"}, Size: 5},
		},
		containers: []map[string]any{
			{"Names": []string{"/web"}, "Image": "nginx", "ImageID": sha("a")},
			{"Names": []string{"/web2"}, "Image": "nginx:latest", "ImageID": sha("a")},
			// the engine reports another id here: the name still protects the image
			{"Names": []string{"/cache"}, "Image": "redis", "ImageID": sha("f")},
		},
	}
}

func TestListImages(t *testing.T) {
	c := testEngine().serve(t)
	images, err := c.ListImages(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		id    string
		tags  []string
		repos []string
		used  []string
	}
	var got []row
	for _, img := range images {
		if img.ShortID != strings.TrimPrefix(img.ID, "sha256:")[:12] || img.InUse != (len(img.Containers) > 0) {
			t.Errorf("image %+v", img)
		}
		got = append(got, row{img.ID[7:8], img.Tags, img.Repos, img.Containers})
	}
	want := []row{
		// unused first: tagged, digest only, dangling
		{"c", []string{"old/app:1", "old/app:stable"}, []string{}, []string{}},
		{"e", []string{}, []string{"ghcr.io/x/pinned"}, []string{}},
		{"d", []string{}, []string{}, []string{}},
		{"a", []string{"nginx:latest"}, []string{}, []string{"web", "web2"}},
		{"b", []string{"redis:latest"}, []string{}, []string{"cache"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("images:\n got %+v\nwant %+v", got, want)
	}
	if u := Unused(images); u.Count != 3 || u.Size != 42 {
		t.Fatalf("unused: %+v", u)
	}
}

func TestDefaultTag(t *testing.T) {
	for in, want := range map[string]string{
		"nginx": "nginx:latest", "nginx:1.27": "nginx:1.27", "localhost:5000/app": "localhost:5000/app:latest",
		"localhost:5000/app:2": "localhost:5000/app:2", "app@sha256:abc": "app@sha256:abc", "": "",
	} {
		if got := defaultTag(in); got != want {
			t.Errorf("defaultTag(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRemoveImage(t *testing.T) {
	ctx := context.Background()
	e := testEngine()
	c := e.serve(t)
	// in use (by id, and by name only): refused before the engine is asked
	for _, id := range []string{sha("a"), sha("b")} {
		if err := c.RemoveImage(ctx, id); !errors.Is(err, ErrImageInUse) {
			t.Fatalf("%s: want ErrImageInUse, got %v", id[:9], err)
		}
	}
	if err := c.RemoveImage(ctx, sha("a")); err == nil || !strings.Contains(err.Error(), "web, web2") {
		t.Fatalf("the error names the containers: %v", err)
	}
	for _, id := range []string{sha("9"), "nginx:latest", "../etc", "", "sha256:abc"} {
		if err := c.RemoveImage(ctx, id); !errors.Is(err, ErrImageNotFound) {
			t.Fatalf("%q: want ErrImageNotFound, got %v", id, err)
		}
	}
	if len(e.deleted) != 0 {
		t.Fatalf("nothing may be deleted so far: %q", e.deleted)
	}
	// several names: removed name by name, never by force; short ids work
	if err := c.RemoveImage(ctx, strings.Repeat("c", 12)); err != nil {
		t.Fatal(err)
	}
	if want := []string{"old/app:1", "old/app:stable", "old/app@sha256:222", sha("c")}; !reflect.DeepEqual(e.deleted, want) {
		t.Fatalf("deleted refs: %q", e.deleted)
	}
	// untagged images go by id or by their digest name
	e.deleted = nil
	if err := c.RemoveImage(ctx, sha("d")); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveImage(ctx, sha("e")); err != nil {
		t.Fatal(err)
	}
	if want := []string{sha("d"), "ghcr.io/x/pinned@sha256:333", sha("e")}; !reflect.DeepEqual(e.deleted, want) {
		t.Fatalf("deleted refs: %q", e.deleted)
	}
	images, _ := c.ListImages(ctx)
	if len(images) != 2 || Unused(images).Count != 0 {
		t.Fatalf("left: %+v", images)
	}
	// a container created in the meantime: the engine's refusal is passed on
	e.mu.Lock()
	e.images = append(e.images, fakeImage{ID: sha("7"), Tags: []string{"late:1"}, Size: 1})
	e.mu.Unlock()
	if _, err := c.ListImages(ctx); err != nil {
		t.Fatal(err)
	}
	orig := c.http
	c.http = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete {
			e.mu.Lock()
			if len(e.containers) == 3 {
				e.containers = append(e.containers, map[string]any{"Names": []string{"/late"}, "Image": sha("7"), "ImageID": sha("7")})
			}
			e.mu.Unlock()
		}
		return orig.Transport.RoundTrip(r)
	})}
	if err := c.RemoveImage(ctx, sha("7")); !errors.Is(err, ErrImageInUse) {
		t.Fatalf("want the engine's conflict as ErrImageInUse, got %v", err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPruneImages(t *testing.T) {
	e := testEngine()
	c := e.serve(t)
	res, err := c.PruneImages(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// "b" is protected by name only in ListImages; this fake engine goes by
	// id like the real one would for its own bookkeeping
	if res.Reclaimed != 92 || res.Removed != 4 {
		t.Fatalf("result: %+v", res)
	}
	var filters map[string][]string
	if err := json.Unmarshal([]byte(e.pruneQuery), &filters); err != nil || !reflect.DeepEqual(filters["dangling"], []string{"false"}) {
		t.Fatalf("prune must ask for all unused images, not only untagged ones: %q", e.pruneQuery)
	}
}

func TestAPIError(t *testing.T) {
	c := testEngine().serve(t)
	_, err := c.do(context.Background(), http.MethodDelete, "/images/nope", nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 404 || apiStatus(err) != 404 || err.Error() != "docker: No such image: nope (404)" {
		t.Fatalf("error: %#v", err)
	}
	if apiStatus(errors.New("x")) != 0 {
		t.Fatal("other errors have no status")
	}
}
