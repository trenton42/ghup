package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ghup/internal/config"
	"ghup/internal/github"
	"ghup/internal/state"
)

func TestIntegration_EndToEnd(t *testing.T) {
	exePath, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	elfBytes, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatal(err)
	}
	hasher := sha256.New()
	hasher.Write(elfBytes)
	elfHash := hex.EncodeToString(hasher.Sum(nil))

	mux := http.NewServeMux()

	// Mock releases for mock/sops
	mux.HandleFunc("/repos/mock/sops/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(github.Release{
			TagName: "v3.9.0",
			Assets: []github.Asset{
				{
					Name: "sops-v3.9.0.linux.amd64",
					URL:  "http://" + r.Host + "/download/sops-bin",
					Size: int64(len(elfBytes)),
				},
				{
					Name: "sops-v3.9.0.checksums.txt",
					URL:  "http://" + r.Host + "/download/sops-checksums",
					Size: 100,
				},
				{
					Name: "sops-v3.9.0.tar.gz",
					URL:  "http://" + r.Host + "/download/sops-tar",
					Size: 200,
				},
			},
		})
	})

	// Mock release for pinned app
	mux.HandleFunc("/repos/mock/pinned/releases/tags/v1.0.0", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(github.Release{
			TagName: "v1.0.0",
			Assets: []github.Asset{
				{
					Name: "pinned-linux-amd64",
					URL:  "http://" + r.Host + "/download/pinned-bin",
					Size: int64(len(elfBytes)),
				},
			},
		})
	})

	// Downloads
	mux.HandleFunc("/download/sops-bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(elfBytes)
	})
	mux.HandleFunc("/download/sops-checksums", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  sops-v3.9.0.linux.amd64\n", elfHash)
	})
	mux.HandleFunc("/download/pinned-bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(elfBytes)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	os.Setenv("GHUP_GITHUB_API_URL", server.URL)
	defer os.Unsetenv("GHUP_GITHUB_API_URL")

	tmpDir := t.TempDir()
	installDir := filepath.Join(tmpDir, "bin")
	stateFile := filepath.Join(tmpDir, "state.json")
	configFile := filepath.Join(tmpDir, "config.yaml")

	configContent := fmt.Sprintf(`
defaults:
  install_dir: %s
  state_file: %s
  token_env: GITHUB_TOKEN
  keep_backup: true

apps:
  - name: sops
    repo: mock/sops
    asset_pattern: 'sops-v.*\.linux\.amd64$'
    install_as: sops
    checksum_pattern: 'checksums\.txt$'
    pre_update:
      - echo "pre-sops"
    post_update:
      - echo "post-sops"

  - name: pinned-tool
    repo: mock/pinned
    pin: "v1.0.0"
    asset_pattern: 'pinned-linux-amd64$'
`, installDir, stateFile)

	if err := os.WriteFile(configFile, []byte(configContent), 0644); err != nil {
		t.Fatal(err)
	}

	var outBuf bytes.Buffer
	ui := &UI{
		NoColor: true,
		Verbose: true,
		Out:     &outBuf,
		Err:     &outBuf,
	}
	globals := &Globals{
		Config:  configFile,
		NoColor: true,
		UI:      ui,
	}

	// Step 1: Refresh
	refCmd := RefreshCmd{}
	if err := refCmd.Run(globals); err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}

	st, err := state.Load(stateFile)
	if err != nil {
		t.Fatalf("failed to load state after refresh: %v", err)
	}

	if st.Apps["sops"].Available == nil || st.Apps["sops"].Available.Tag != "v3.9.0" {
		t.Fatalf("sops was not refreshed correctly: %+v", st.Apps["sops"])
	}
	if st.Apps["pinned-tool"].Available == nil || st.Apps["pinned-tool"].Available.Tag != "v1.0.0" {
		t.Fatalf("pinned-tool was not refreshed correctly: %+v", st.Apps["pinned-tool"])
	}

	// Step 2: Status (offline)
	statusCmd := StatusCmd{}
	outBuf.Reset()
	if err := statusCmd.Run(globals); err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	statusOut := outBuf.String()
	if !strings.Contains(statusOut, "not installed") {
		t.Errorf("expected 'not installed' in status output:\n%s", statusOut)
	}

	// Step 3: Upgrade
	upCmd := UpgradeCmd{}
	outBuf.Reset()
	if err := upCmd.Run(globals); err != nil {
		t.Fatalf("Upgrade failed: %v", err)
	}

	// Verify installed files
	sopsBin := filepath.Join(installDir, "sops")
	if fi, err := os.Stat(sopsBin); err != nil || fi.Mode()&0111 == 0 {
		t.Fatalf("sops binary not installed or not executable: %v", err)
	}

	pinnedBin := filepath.Join(installDir, "pinned-tool")
	if fi, err := os.Stat(pinnedBin); err != nil || fi.Mode()&0111 == 0 {
		t.Fatalf("pinned-tool binary not installed or not executable: %v", err)
	}

	// Verify state updated
	st, err = state.Load(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	if st.Apps["sops"].Installed == nil || st.Apps["sops"].Installed.Tag != "v3.9.0" {
		t.Errorf("sops installed state not recorded: %+v", st.Apps["sops"])
	}

	// Step 4: Status shows up to date
	outBuf.Reset()
	if err := statusCmd.Run(globals); err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	statusOut = outBuf.String()
	if !strings.Contains(statusOut, "up to date") {
		t.Errorf("expected 'up to date' in status output:\n%s", statusOut)
	}

	// Step 5: Second upgrade is a no-op
	outBuf.Reset()
	if err := upCmd.Run(globals); err != nil {
		t.Fatalf("Second upgrade failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "already up to date") {
		t.Errorf("expected 'already up to date' in output:\n%s", outBuf.String())
	}

	// Step 6: Config change invalidates cache for modified app only
	modifiedConfig := strings.Replace(configContent, "sops-v.*\\.linux\\.amd64$", "sops-newpattern.*", 1)
	if err := os.WriteFile(configFile, []byte(modifiedConfig), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.LoadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}
	st.InvalidateStale(cfg)

	if st.Apps["sops"].Available != nil {
		t.Errorf("expected sops Available cache to be invalidated after pattern change")
	}
	if st.Apps["pinned-tool"].Available == nil {
		t.Errorf("expected pinned-tool Available cache to remain intact")
	}
}

func TestImportStew_Integration(t *testing.T) {
	stewPath := config.ExpandPath("~/.local/share/stew/Stewfile.lock.json")
	if _, err := os.Stat(stewPath); err != nil {
		t.Skip("no stew lockfile found")
	}

	tmpDir := t.TempDir()
	cfgFile := filepath.Join(tmpDir, "config.yaml")

	var outBuf bytes.Buffer
	ui := &UI{
		NoColor: true,
		Out:     &outBuf,
		Err:     &outBuf,
	}
	globals := &Globals{
		Config:  cfgFile,
		NoColor: true,
		UI:      ui,
	}

	importCmd := ImportStewCmd{
		StewFile: stewPath,
		Write:    true,
	}

	err := importCmd.Run(globals)
	if err != nil {
		t.Fatalf("ImportStewCmd failed: %v", err)
	}

	// Verify config was written and can be loaded
	cfg, err := config.LoadFile(cfgFile)
	if err != nil {
		t.Fatalf("failed loading imported config: %v", err)
	}

	if len(cfg.Apps) != 16 {
		t.Errorf("expected 16 imported apps, got %d", len(cfg.Apps))
	}

	// Verify status command works offline with imported state
	outBuf.Reset()
	statusCmd := StatusCmd{}
	err = statusCmd.Run(globals)
	if err != nil {
		t.Fatalf("StatusCmd failed on imported config: %v", err)
	}

	outStr := outBuf.String()
	if !strings.Contains(outStr, "eza") || !strings.Contains(outStr, "rg") || !strings.Contains(outStr, "zellij") {
		t.Errorf("status output missing expected tools: %s", outStr)
	}
}
