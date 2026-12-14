package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Errors of the image functions. Callers map them with errors.Is.
var (
	ErrImageNotFound = errors.New("image not found")
	// ErrImageInUse is returned when a container (running or stopped) was
	// created from the image.
	ErrImageInUse = errors.New("image is in use")
)

// Image is one local image.
type Image struct {
	ID      string   `json:"id"`       // sha256:…
	ShortID string   `json:"short_id"` // first 12 hex digits
	Tags    []string `json:"tags"`     // repo:tag; empty for untagged images
	// Repos names the repositories of an image that has no tag (pulled by
	// digest, or left behind when its tag moved to a newer image).
	Repos   []string `json:"repos"`
	Size    int64    `json:"size"`
	Created int64    `json:"created"`
	// InUse is true when a container, running or stopped, uses the image.
	InUse      bool     `json:"in_use"`
	Containers []string `json:"containers"` // names of those containers
	// refs are all names of the image (tags and repo@digest), for removal.
	refs []string
}

// ImageUsage sums up what deleting all unused images would touch. Images
// share layers, so Size is an upper bound for the space gained.
type ImageUsage struct {
	Count int   `json:"count"`
	Size  int64 `json:"size"`
}

const noneRef = "<none>"

var imageIDRe = regexp.MustCompile(`^(sha256:)?[0-9a-f]{12,64}$`)

// shortImageID returns the first 12 hex digits of an image id.
func shortImageID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	return id[:min(12, len(id))]
}

// defaultTag completes an image name as docker does: "nginx" means
// "nginx:latest". Names with a tag or a digest are returned unchanged.
func defaultTag(name string) string {
	if name == "" || strings.Contains(name, "@") {
		return name
	}
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		return name
	}
	return name + ":latest"
}

// ListImages returns the local images with the containers that use them,
// unused images first, then by name.
func (c *Client) ListImages(ctx context.Context) ([]Image, error) {
	var raw []struct {
		ID          string   `json:"Id"`
		RepoTags    []string `json:"RepoTags"`
		RepoDigests []string `json:"RepoDigests"`
		Size        int64    `json:"Size"`
		Created     int64    `json:"Created"`
	}
	if err := c.getJSON(ctx, "/images/json", &raw); err != nil {
		return nil, err
	}
	var cs []struct {
		Names   []string `json:"Names"`
		Image   string   `json:"Image"`
		ImageID string   `json:"ImageID"`
	}
	if err := c.getJSON(ctx, "/containers/json?all=1", &cs); err != nil {
		return nil, err
	}
	// A container names its image by id; the name it was created with is
	// matched as well, so an image is never taken for unused by mistake.
	byID, byName := map[string][]string{}, map[string][]string{}
	for _, ct := range cs {
		name := ct.Image
		if len(ct.Names) > 0 {
			name = strings.TrimPrefix(ct.Names[0], "/")
		}
		if ct.ImageID != "" {
			byID[ct.ImageID] = append(byID[ct.ImageID], name)
		}
		if ct.Image != "" && !strings.HasPrefix(ct.Image, "sha256:") {
			byName[defaultTag(ct.Image)] = append(byName[defaultTag(ct.Image)], name)
		}
	}
	out := make([]Image, 0, len(raw))
	for _, r := range raw {
		img := Image{ID: r.ID, ShortID: shortImageID(r.ID), Tags: []string{}, Repos: []string{}, Size: r.Size, Created: r.Created, Containers: []string{}}
		for _, t := range r.RepoTags {
			if t != "" && !strings.HasPrefix(t, noneRef) {
				img.Tags = append(img.Tags, t)
				img.refs = append(img.refs, t)
			}
		}
		seenRepo := map[string]bool{}
		for _, d := range r.RepoDigests {
			repo, _, ok := strings.Cut(d, "@")
			if !ok || repo == "" || repo == noneRef {
				continue
			}
			img.refs = append(img.refs, d)
			if len(img.Tags) == 0 && !seenRepo[repo] {
				seenRepo[repo] = true
				img.Repos = append(img.Repos, repo)
			}
		}
		sort.Strings(img.Tags)
		seen := map[string]bool{}
		use := func(names []string) {
			for _, n := range names {
				if !seen[n] {
					seen[n] = true
					img.Containers = append(img.Containers, n)
				}
			}
		}
		use(byID[r.ID])
		for _, t := range img.Tags {
			use(byName[t])
		}
		sort.Strings(img.Containers)
		img.InUse = len(img.Containers) > 0
		out = append(out, img)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].InUse != out[j].InUse {
			return !out[i].InUse
		}
		a, b := imageSortName(out[i]), imageSortName(out[j])
		if a != b {
			return a < b
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// imageSortName orders named images before unnamed ones.
func imageSortName(img Image) string {
	switch {
	case len(img.Tags) > 0:
		return "0" + img.Tags[0]
	case len(img.Repos) > 0:
		return "1" + img.Repos[0]
	}
	return "2"
}

// Unused sums up the images no container uses.
func Unused(images []Image) ImageUsage {
	var u ImageUsage
	for _, img := range images {
		if !img.InUse {
			u.Count++
			u.Size += img.Size
		}
	}
	return u
}

// deleteImageRef removes one name or id of an image. The engine deletes
// the image itself with its last name and refuses (409) while a container
// uses it; nothing is ever forced.
func (c *Client) deleteImageRef(ctx context.Context, ref string) error {
	resp, err := c.do(ctx, http.MethodDelete, "/images/"+url.PathEscape(ref), nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// RemoveImage deletes the image with the given id (full or short) with all
// its tags. Images used by a container are refused with ErrImageInUse.
func (c *Client) RemoveImage(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if !imageIDRe.MatchString(id) {
		return fmt.Errorf("%w: %q", ErrImageNotFound, id)
	}
	images, err := c.ListImages(ctx)
	if err != nil {
		return err
	}
	var img *Image
	want := strings.TrimPrefix(id, "sha256:")
	for i := range images {
		if strings.HasPrefix(strings.TrimPrefix(images[i].ID, "sha256:"), want) {
			if img != nil {
				return fmt.Errorf("%w: %q is ambiguous", ErrImageNotFound, id)
			}
			img = &images[i]
		}
	}
	if img == nil {
		return fmt.Errorf("%w: %q", ErrImageNotFound, id)
	}
	if img.InUse {
		return fmt.Errorf("%w by %s", ErrImageInUse, strings.Join(img.Containers, ", "))
	}
	// Name by name, then by id: an image with several names cannot be
	// deleted by id without force, and force would also take an image a
	// stopped container still needs.
	for _, ref := range append(append([]string(nil), img.refs...), img.ID) {
		err := c.deleteImageRef(ctx, ref)
		switch apiStatus(err) {
		case http.StatusNotFound: // already gone with an earlier name
			continue
		case http.StatusConflict:
			return fmt.Errorf("%w: %v", ErrImageInUse, err)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// PruneResult is the outcome of PruneImages.
type PruneResult struct {
	Removed   int   `json:"removed"`   // images deleted
	Reclaimed int64 `json:"reclaimed"` // bytes freed, as the engine reports them
}

// PruneImages deletes every image no container uses, tagged or not
// (docker image prune -a). The caller's context bounds the call.
func (c *Client) PruneImages(ctx context.Context) (PruneResult, error) {
	before, err := c.ListImages(ctx)
	if err != nil {
		return PruneResult{}, err
	}
	filters, _ := json.Marshal(map[string][]string{"dangling": {"false"}})
	resp, err := c.doWith(ctx, c.long, http.MethodPost, "/images/prune?filters="+url.QueryEscape(string(filters)), nil)
	if err != nil {
		return PruneResult{}, err
	}
	defer resp.Body.Close()
	var raw struct {
		SpaceReclaimed int64 `json:"SpaceReclaimed"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return PruneResult{}, fmt.Errorf("docker: prune answer: %w", err)
	}
	res := PruneResult{Reclaimed: raw.SpaceReclaimed}
	if after, err := c.ListImages(ctx); err == nil {
		res.Removed = max(0, len(before)-len(after))
	}
	return res, nil
}
