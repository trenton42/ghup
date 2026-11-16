package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"ghup/internal/config"
)

var (
	ErrNotModified = errors.New("release not modified (304)")
	packageExts    = []string{
		".rpm", ".deb", ".appimage", ".msi", ".dmg", ".pkg",
	}
	archiveExts = []string{
		".tar.gz", ".tgz", ".tar.xz", ".txz", ".tar.bz2", ".tbz2",
		".zip", ".gz", ".xz", ".bz2", ".7z",
	}
)

type Release struct {
	ID          int64     `json:"id"`
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
	HTMLURL     string    `json:"html_url"`
	Assets      []Asset   `json:"assets"`
}

type Asset struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	URL                string `json:"url"` // API URL: /repos/:owner/:repo/releases/assets/:id
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
	ContentType        string `json:"content_type"`
}

type ReleaseResult struct {
	Release     *Release
	ETag        string
	NotModified bool
}

type Client struct {
	BaseURL    string
	Token      string
	TokenEnv   string
	UserAgent  string
	HTTPClient *http.Client
}

func NewClient(baseURL, token, tokenEnv string) *Client {
	if baseURL == "" {
		baseURL = "https://api.github.com"
	}
	baseURL = strings.TrimRight(baseURL, "/")
	return &Client{
		BaseURL:   baseURL,
		Token:     token,
		TokenEnv:  tokenEnv,
		UserAgent: "ghup/0.1.0",
		HTTPClient: &http.Client{
			Timeout: 45 * time.Second,
		},
	}
}

// executeRequest performs an HTTP request with retry logic for transient errors.
func (c *Client) executeRequest(ctx context.Context, req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", c.UserAgent)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	maxRetries := 3
	backoff := 500 * time.Millisecond

	var resp *http.Response
	var err error

	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
				backoff *= 2
			}
		}

		resp, err = c.HTTPClient.Do(req)
		if err != nil {
			// Transient network error, retry
			continue
		}

		// Check rate limiting
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			rem := resp.Header.Get("X-RateLimit-Remaining")
			if rem == "0" || resp.StatusCode == http.StatusTooManyRequests {
				_ = resp.Body.Close()
				tokenAdvice := "Set a GitHub token via "
				if c.TokenEnv != "" {
					tokenAdvice += c.TokenEnv
				} else {
					tokenAdvice += "GITHUB_TOKEN"
				}
				tokenAdvice += " to raise your rate limit."
				return nil, fmt.Errorf("GitHub API rate limit exceeded (HTTP %d). %s", resp.StatusCode, tokenAdvice)
			}
		}

		// Retry on 5xx server errors or 429
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			_ = resp.Body.Close()
			continue
		}

		return resp, nil
	}

	if err != nil {
		return nil, fmt.Errorf("network error after %d retries: %w", maxRetries, err)
	}
	return nil, fmt.Errorf("server error (HTTP %d) after %d retries", resp.StatusCode, maxRetries)
}

// FetchRelease queries GitHub for the appropriate release for an app according to pin / prerelease rules.
func (c *Client) FetchRelease(ctx context.Context, repo string, pin string, prereleases bool, etag string) (*ReleaseResult, error) {
	var endpoint string
	if pin != "" {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/tags/%s", c.BaseURL, repo, pin)
	} else if prereleases {
		endpoint = fmt.Sprintf("%s/repos/%s/releases?per_page=20", c.BaseURL, repo)
	} else {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/latest", c.BaseURL, repo)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := c.executeRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return &ReleaseResult{NotModified: true, ETag: etag}, nil
	}

	if resp.StatusCode == http.StatusNotFound {
		if pin != "" {
			return nil, fmt.Errorf("release tag %q not found for %s", pin, repo)
		}
		return nil, fmt.Errorf("no releases found for %s", repo)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("GitHub API returned HTTP %d for %s: %s", resp.StatusCode, endpoint, strings.TrimSpace(string(body)))
	}

	newETag := resp.Header.Get("ETag")

	if prereleases && pin == "" {
		// List of releases, pick the first non-draft release
		var releases []Release
		if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
			return nil, fmt.Errorf("failed to decode releases JSON: %w", err)
		}
		for i := range releases {
			if !releases[i].Draft {
				return &ReleaseResult{
					Release: &releases[i],
					ETag:    newETag,
				}, nil
			}
		}
		return nil, fmt.Errorf("no published non-draft releases found for %s", repo)
	}

	var release Release
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return nil, fmt.Errorf("failed to decode release JSON: %w", err)
	}

	return &ReleaseResult{
		Release: &release,
		ETag:    newETag,
	}, nil
}

// IsPackage checks if a filename ends with a known OS package manager extension.
func IsPackage(filename string) bool {
	lower := strings.ToLower(filename)
	for _, ext := range packageExts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// IsArchive checks if a filename ends with a supported archive extension.
func IsArchive(filename string) bool {
	lower := strings.ToLower(filename)
	for _, ext := range archiveExts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// IsArchiveOrPackage is retained for compatibility and checks if a file is an archive or package.
func IsArchiveOrPackage(filename string) bool {
	return IsArchive(filename) || IsPackage(filename)
}

// MatchAsset selects the target asset from release assets using the configured asset_pattern.
func MatchAsset(release *Release, repo, pattern string) (*Asset, error) {
	if release == nil {
		return nil, errors.New("cannot match asset: release is nil")
	}

	expandedPattern := config.ExpandPattern(pattern, "", "")
	re, err := regexp.Compile(expandedPattern)
	if err != nil {
		return nil, fmt.Errorf("invalid asset regex %q: %w", pattern, err)
	}

	var matched []Asset
	for _, a := range release.Assets {
		if re.MatchString(a.Name) {
			matched = append(matched, a)
		}
	}

	if len(matched) == 0 {
		var available []string
		for _, a := range release.Assets {
			available = append(available, fmt.Sprintf("  - %s", a.Name))
		}
		availStr := "(none)"
		if len(available) > 0 {
			availStr = strings.Join(available, "\n")
		}
		return nil, fmt.Errorf("asset pattern %q matched 0 assets in %s %s. Available assets:\n%s",
			pattern, repo, release.TagName, availStr)
	}

	if len(matched) > 1 {
		var matches []string
		for _, a := range matched {
			matches = append(matches, fmt.Sprintf("  - %s", a.Name))
		}
		return nil, fmt.Errorf("asset pattern %q matched multiple assets (%d) in %s %s:\n%s",
			pattern, len(matched), repo, release.TagName, strings.Join(matches, "\n"))
	}

	asset := matched[0]
	if IsPackage(asset.Name) {
		ext := filepath.Ext(asset.Name)
		return nil, fmt.Errorf("asset %q is a system package (%s); ghup only supports raw binaries or binary archives, please tighten asset_pattern", asset.Name, ext)
	}

	return &asset, nil
}

// MatchChecksumAsset locates an asset matching checksum_pattern if configured.
func MatchChecksumAsset(release *Release, pattern string) *Asset {
	if release == nil || pattern == "" {
		return nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil
	}
	for _, a := range release.Assets {
		if re.MatchString(a.Name) {
			return &a
		}
	}
	return nil
}

// DownloadAsset streams the raw asset content. It sends Accept: application/octet-stream to the asset API URL.
func (c *Client) DownloadAsset(ctx context.Context, assetURL string) (io.ReadCloser, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to create download request: %w", err)
	}
	req.Header.Set("Accept", "application/octet-stream")

	// Custom HTTP client for download that strips Authorization if redirected to AWS S3/Cloudfront/etc.
	downloadClient := &http.Client{
		Timeout: 30 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			// If redirecting across host (e.g. from api.github.com to github-releases.githubusercontent.com / s3), strip Auth
			if len(via) > 0 && req.URL.Host != via[0].URL.Host {
				req.Header.Del("Authorization")
			}
			return nil
		},
	}

	req.Header.Set("User-Agent", c.UserAgent)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := downloadClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("download error: %w", err)
	}

	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, 0, fmt.Errorf("asset URL 404 Not Found (release or asset may have been deleted/modified; run 'ghup refresh' first)")
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		return nil, 0, fmt.Errorf("download failed with HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	return resp.Body, resp.ContentLength, nil
}
