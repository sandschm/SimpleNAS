package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsBreaking(t *testing.T) {
	cases := map[string]bool{
		"Breaking: yes":                        true,
		"breaking: YES":                        true,
		"Notes\n\nBreaking: yes\n\nmore":       true,
		"**Breaking:** yes":                    true,
		"- Breaking: yes":                      true,
		"Breaking : yes":                       true,
		"Breaking: no":                         false,
		"This is not breaking: yes it is fine": false,
		"Breaking: yesterday we shipped":       false,
		"":                                     false,
		"Breaking:\nyes":                       false,
	}
	for in, want := range cases {
		if got := IsBreaking(in); got != want {
			t.Errorf("IsBreaking(%q)=%v want %v", in, got, want)
		}
	}
}

func TestGitHubSourceLatest(t *testing.T) {
	f := newFixture(t)
	f.release(t, "v0.2.0", "old", false)
	f.release(t, "v0.3.0", "## Changes\n\nBreaking: yes\n", false)
	f.release(t, "v0.4.0-rc.1", "candidate", true)
	// A draft on top must be skipped.
	f.mu.Lock()
	f.releases = append([]ghRel{{Tag: "v9.9.9", Draft: true, Assets: nil}}, f.releases...)
	f.mu.Unlock()

	src := GitHubSource{Repo: "owner/repo", BaseURL: f.srv.URL}
	rel, err := src.Latest(context.Background(), ChannelStable)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "v0.3.0" || !rel.Breaking || rel.URL == "" || rel.Published.IsZero() {
		t.Fatalf("stable: %+v", rel)
	}
	if _, ok := rel.Assets[AssetName("v0.3.0", "arm64")]; !ok {
		t.Fatalf("assets: %v", rel.Assets)
	}
	if a := rel.Assets[SumsName]; a.URL == "" || a.Size == 0 || !strings.HasSuffix(a.URL, "/dl/SHA256SUMS-v0.3.0") {
		t.Fatalf("sums asset: %+v", a)
	}
	rel, err = src.Latest(context.Background(), ChannelPrerelease)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "v0.4.0-rc.1" || rel.Breaking {
		t.Fatalf("prerelease: %+v", rel)
	}

	// Only drafts -> no release, no error.
	f.mu.Lock()
	f.releases = []ghRel{{Tag: "v1.0.0", Draft: true}}
	f.mu.Unlock()
	rel, err = src.Latest(context.Background(), ChannelStable)
	if err != nil || rel != nil {
		t.Fatalf("drafts only: %+v %v", rel, err)
	}

	if _, err := (GitHubSource{Repo: "nope", BaseURL: f.srv.URL}).Latest(context.Background(), ChannelStable); err == nil {
		t.Fatal("invalid repo accepted")
	}
	if _, err := (GitHubSource{Repo: "other/repo", BaseURL: f.srv.URL}).Latest(context.Background(), ChannelStable); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("404: %v", err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	}))
	defer bad.Close()
	if _, err := (GitHubSource{Repo: "owner/repo", BaseURL: bad.URL}).Latest(context.Background(), ChannelStable); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("403: %v", err)
	}
	if rel, err := (NoneSource{}).Latest(context.Background(), ChannelStable); rel != nil || err != nil {
		t.Fatal("NoneSource must return nil, nil")
	}
}

func TestAssetName(t *testing.T) {
	if got := AssetName("v0.3.0", "arm64"); got != "simplenas_v0.3.0_linux-arm64.tar.gz" {
		t.Fatalf("got %s", got)
	}
	if got := AssetName("v1.0.0-rc.1", "amd64"); got != "simplenas_v1.0.0-rc.1_linux-amd64.tar.gz" {
		t.Fatalf("got %s", got)
	}
}
