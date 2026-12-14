// Package update finds new SimpleNAS releases, downloads and verifies them
// and hands the installation over to install.sh --update running in a
// transient systemd unit. It also reads the status file install.sh writes.
// See docs/architecture.md, sections 4 and 5.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Asset is one downloadable file of a release.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Size int64  `json:"size"`
}

// Release describes a core release as offered by a Source.
type Release struct {
	Version   string           `json:"version"`
	Published time.Time        `json:"published"`
	Notes     string           `json:"notes"`
	URL       string           `json:"url"`
	Breaking  bool             `json:"breaking"`
	Assets    map[string]Asset `json:"assets"` // by asset name
}

// Source offers the latest release of a channel. It returns (nil, nil)
// when the source has no release at all (fresh repository, NoneSource).
type Source interface {
	Latest(ctx context.Context, channel string) (*Release, error)
}

// Channels.
const (
	ChannelStable     = "stable"
	ChannelPrerelease = "prerelease"
)

// SumsName is the checksum asset every release carries.
const SumsName = "SHA256SUMS"

// AssetName returns the package name for a version and architecture, e.g.
// simplenas_v0.3.0_linux-arm64.tar.gz.
func AssetName(version, arch string) string {
	return fmt.Sprintf("simplenas_%s_linux-%s.tar.gz", version, arch)
}

// breakingRe matches a release-notes line such as "Breaking: yes",
// "**Breaking:** yes" or "- breaking: YES" (whole line, case-insensitive).
var breakingRe = regexp.MustCompile(`(?i)^\s*[-*_#>\s]*breaking\s*[*_]*\s*:\s*[*_]*\s*yes\b`)

// IsBreaking reports whether the release notes contain a "Breaking: yes"
// marker line.
func IsBreaking(notes string) bool {
	for _, line := range strings.Split(notes, "\n") {
		if breakingRe.MatchString(strings.TrimRight(line, "\r")) {
			return true
		}
	}
	return false
}

// NoneSource never offers a release (update.source: none).
type NoneSource struct{}

// Latest implements Source.
func (NoneSource) Latest(context.Context, string) (*Release, error) { return nil, nil }

// GitHubSource reads releases from the GitHub REST API.
type GitHubSource struct {
	Repo    string       // owner/repo
	BaseURL string       // default https://api.github.com
	Client  *http.Client // default: 30 s timeout
}

const defaultGitHubAPI = "https://api.github.com"

// ghRelease is the subset of the GitHub release object we use.
type ghRelease struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	Assets      []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

// Latest returns the newest non-draft release; pre-releases only for the
// prerelease channel. GitHub lists releases newest first.
func (g GitHubSource) Latest(ctx context.Context, channel string) (*Release, error) {
	if !validRepo(g.Repo) {
		return nil, fmt.Errorf("invalid github_repo %q (want owner/repo)", g.Repo)
	}
	base := strings.TrimRight(g.BaseURL, "/")
	if base == "" {
		base = defaultGitHubAPI
	}
	client := g.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	url := fmt.Sprintf("%s/repos/%s/releases?per_page=30", base, g.Repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "simplenas-update")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("github: read response: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("github: repository %s not found", g.Repo)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github: HTTP %d: %s", resp.StatusCode, firstLine(string(body)))
	}
	var list []ghRelease
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("github: decode releases: %w", err)
	}
	for _, r := range list {
		if r.Draft || r.TagName == "" {
			continue
		}
		if r.Prerelease && channel != ChannelPrerelease {
			continue
		}
		rel := &Release{
			Version:   r.TagName,
			Published: r.PublishedAt,
			Notes:     r.Body,
			URL:       r.HTMLURL,
			Breaking:  IsBreaking(r.Body),
			Assets:    map[string]Asset{},
		}
		for _, a := range r.Assets {
			rel.Assets[a.Name] = Asset{Name: a.Name, URL: a.URL, Size: a.Size}
		}
		return rel, nil
	}
	return nil, nil
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func validRepo(repo string) bool { return repoRe.MatchString(repo) }

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}
