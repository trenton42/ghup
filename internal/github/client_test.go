package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMatchAsset(t *testing.T) {
	rel := &Release{
		TagName: "v1.0.0",
		Assets: []Asset{
			{Name: "app-linux-amd64", URL: "http://api/1"},
			{Name: "app-linux-arm64", URL: "http://api/2"},
			{Name: "app-darwin-amd64", URL: "http://api/3"},
			{Name: "app-linux-amd64.tar.gz", URL: "http://api/4"},
		},
	}

	// 1 match
	a, err := MatchAsset(rel, "owner/app", `app-linux-amd64$`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if a.Name != "app-linux-amd64" {
		t.Errorf("expected app-linux-amd64, got %s", a.Name)
	}

	// 0 matches
	_, err = MatchAsset(rel, "owner/app", `nomatch-.*`)
	if err == nil {
		t.Fatalf("expected error on 0 matches, got nil")
	}
	if !strings.Contains(err.Error(), "matched 0 assets") || !strings.Contains(err.Error(), "app-linux-amd64") {
		t.Errorf("expected 0 matches error listing assets, got: %v", err)
	}

	// Multiple matches
	_, err = MatchAsset(rel, "owner/app", `app-linux-.*`)
	if err == nil {
		t.Fatalf("expected error on multiple matches, got nil")
	}
	if !strings.Contains(err.Error(), "matched multiple assets") {
		t.Errorf("expected multiple matches error, got: %v", err)
	}

	// Archive match allowed
	a, err = MatchAsset(rel, "owner/app", `app-linux-amd64\.tar\.gz$`)
	if err != nil {
		t.Fatalf("unexpected error on archive asset: %v", err)
	}
	if a.Name != "app-linux-amd64.tar.gz" {
		t.Errorf("expected app-linux-amd64.tar.gz, got %s", a.Name)
	}

	// Package rejection (.deb/.rpm)
	pkgRel := &Release{
		TagName: "v1.0.0",
		Assets: []Asset{
			{Name: "app_amd64.deb", URL: "http://api/deb"},
		},
	}
	_, err = MatchAsset(pkgRel, "owner/app", `.*\.deb$`)
	if err == nil {
		t.Fatalf("expected error on package extension, got nil")
	}
	if !strings.Contains(err.Error(), "system package") {
		t.Errorf("expected package rejection error, got: %v", err)
	}
}

func TestFetchRelease_MockServer(t *testing.T) {
	mux := http.NewServeMux()

	// Mock /repos/owner/repo/releases/latest
	mux.HandleFunc("/repos/owner/repo/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"etag123"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"etag123"`)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Release{
			TagName: "v2.0.0",
			Assets: []Asset{
				{Name: "tool-linux-amd64", URL: "http://example.com/asset"},
			},
		})
	})

	// Mock rate limit
	mux.HandleFunc("/repos/owner/rate-limited/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message": "API rate limit exceeded"}`))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewClient(server.URL, "", "GITHUB_TOKEN")

	// 1. Fetch latest
	res, err := client.FetchRelease(context.Background(), "owner/repo", "", false, "")
	if err != nil {
		t.Fatalf("unexpected error fetching release: %v", err)
	}
	if res.Release.TagName != "v2.0.0" || res.ETag != `"etag123"` {
		t.Errorf("unexpected release result: %+v", res)
	}

	// 2. Fetch with ETag (304 Not Modified)
	res304, err := client.FetchRelease(context.Background(), "owner/repo", "", false, `"etag123"`)
	if err != nil {
		t.Fatalf("unexpected error on 304 request: %v", err)
	}
	if !res304.NotModified {
		t.Errorf("expected NotModified true")
	}

	// 3. Rate limited
	_, err = client.FetchRelease(context.Background(), "owner/rate-limited", "", false, "")
	if err == nil {
		t.Fatalf("expected rate limit error, got nil")
	}
	if !strings.Contains(err.Error(), "rate limit exceeded") || !strings.Contains(err.Error(), "GITHUB_TOKEN") {
		t.Errorf("unexpected rate limit error: %v", err)
	}
}
