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
	statusCmd := StatusCmd{
		All: true,
	}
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
	t.Setenv("HOME", tmpDir)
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
	statusCmd := StatusCmd{
		All: true,
	}
	err = statusCmd.Run(globals)
	if err != nil {
		t.Fatalf("StatusCmd failed on imported config: %v", err)
	}

	outStr := outBuf.String()
	if !strings.Contains(outStr, "eza") || !strings.Contains(outStr, "rg") || !strings.Contains(outStr, "zellij") {
		t.Errorf("status output missing expected tools: %s", outStr)
	}
}

func TestStatusCmd_ColumnAlignmentAndZebra(t *testing.T) {
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "config.yaml")
	stateFile := filepath.Join(tmpDir, "state.json")

	configContent := fmt.Sprintf(`
defaults:
  install_dir: %s/bin
  state_file: %s
apps:
  - name: exceptionally-long-application-name-tool
    repo: some-org/very-long-repository-name-for-app
    asset_pattern: ".*"
  - name: tiny
    repo: org/repo
    asset_pattern: ".*"
  - name: medium-tool
    repo: medium/tool
    asset_pattern: ".*"
`, tmpDir, stateFile)

	if err := os.WriteFile(configFile, []byte(configContent), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Test with NoColor: true
	var outBuf, errBuf bytes.Buffer
	uiPlain := &UI{
		NoColor: true,
		Out:     &outBuf,
		Err:     &errBuf,
	}
	globalsPlain := &Globals{
		Config:  configFile,
		NoColor: true,
		UI:      uiPlain,
	}

	statusCmd := StatusCmd{}
	if err := statusCmd.Run(globalsPlain); err != nil {
		t.Fatalf("StatusCmd failed: %v", err)
	}

	plainOut := outBuf.String()
	lines := strings.Split(strings.TrimRight(plainOut, "\n"), "\n")
	if len(lines) < 5 {
		t.Fatalf("expected at least 5 lines (header, sep, 3 apps), got %d lines:\n%s", len(lines), plainOut)
	}

	// Header line
	headerLine := lines[0]
	repoIdx := strings.Index(headerLine, "REPO")
	instIdx := strings.Index(headerLine, "INSTALLED")
	availIdx := strings.Index(headerLine, "AVAILABLE")
	statusIdx := strings.Index(headerLine, "STATUS")

	if repoIdx == -1 || instIdx == -1 || availIdx == -1 || statusIdx == -1 {
		t.Fatalf("failed to locate header columns in header:\n%s", headerLine)
	}

	// Data rows start at index 2 (0: header, 1: separator)
	for i := 2; i < 5; i++ {
		row := lines[i]
		if len(row) < statusIdx {
			t.Errorf("row %d too short: %q", i, row)
			continue
		}
		// REPO column check
		repoChar := row[repoIdx]
		if repoChar == ' ' {
			t.Errorf("row %d has whitespace where REPO column should start: %q", i, row)
		}
		// Column before REPO should be spaces
		if row[repoIdx-1] != ' ' || row[repoIdx-2] != ' ' {
			t.Errorf("row %d does not have column spacing before REPO: %q", i, row)
		}
		// INSTALLED column check
		if row[instIdx] == ' ' {
			t.Errorf("row %d has whitespace where INSTALLED column should start: %q", i, row)
		}
		// AVAILABLE column check
		if row[availIdx] == ' ' {
			t.Errorf("row %d has whitespace where AVAILABLE column should start: %q", i, row)
		}
		// STATUS column check
		if row[statusIdx] == ' ' {
			t.Errorf("row %d has whitespace where STATUS column should start: %q", i, row)
		}
	}

	// Verify no escape codes in plain output
	if strings.Contains(plainOut, "\033[") {
		t.Errorf("expected no ANSI escape codes in NoColor mode, got:\n%s", plainOut)
	}

	// 2. Test with NoColor: false (Zebra striping enabled)
	outBuf.Reset()
	errBuf.Reset()
	uiColor := &UI{
		NoColor: false,
		Out:     &outBuf,
		Err:     &errBuf,
	}
	globalsColor := &Globals{
		Config:  configFile,
		NoColor: false,
		UI:      uiColor,
	}

	if err := statusCmd.Run(globalsColor); err != nil {
		t.Fatalf("StatusCmd with color failed: %v", err)
	}

	colorOut := outBuf.String()
	// Row 1 (tiny, 2nd app) should have zebra background code
	if !strings.Contains(colorOut, "\033[48;5;") {
		t.Errorf("expected zebra background escape code in colored output:\n%s", colorOut)
	}
}

func TestUpgradeCmd_OnlyShowsUpgradedApps(t *testing.T) {
	tmpDir := t.TempDir()
	installDir := filepath.Join(tmpDir, "bin")
	stateFile := filepath.Join(tmpDir, "state.json")
	configFile := filepath.Join(tmpDir, "config.yaml")

	configContent := fmt.Sprintf(`
defaults:
  install_dir: %s
  state_file: %s

apps:
  - name: up-to-date-app
    repo: org/up-to-date
    asset_pattern: 'app-linux-amd64$'

  - name: pending-app
    repo: org/pending
    asset_pattern: 'pending-linux-amd64$'
`, installDir, stateFile)

	if err := os.WriteFile(configFile, []byte(configContent), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.LoadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}

	st, err := state.Load(stateFile)
	if err != nil {
		t.Fatal(err)
	}

	st.SetInstalled("up-to-date-app", state.InstalledInfo{
		Tag:           "v1.0.0",
		AssetName:     "app-linux-amd64",
		InstalledPath: filepath.Join(installDir, "up-to-date-app"),
	})
	st.SetAvailable("up-to-date-app", state.AvailableInfo{
		Tag:        "v1.0.0",
		AssetName:  "app-linux-amd64",
		AssetURL:   "http://example.invalid/app-linux-amd64",
		ConfigHash: cfg.Apps[0].ConfigHash(cfg.Defaults),
	})

	st.SetInstalled("pending-app", state.InstalledInfo{
		Tag:           "v1.0.0",
		AssetName:     "pending-linux-amd64",
		InstalledPath: filepath.Join(installDir, "pending-app"),
	})
	st.SetAvailable("pending-app", state.AvailableInfo{
		Tag:        "v2.0.0",
		AssetName:  "pending-linux-amd64",
		AssetURL:   "http://example.invalid/pending-linux-amd64",
		ConfigHash: cfg.Apps[1].ConfigHash(cfg.Defaults),
	})

	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	var outBuf, errBuf bytes.Buffer
	ui := &UI{
		NoColor: true,
		Verbose: false,
		Out:     &outBuf,
		Err:     &errBuf,
	}
	globals := &Globals{
		Config:  configFile,
		NoColor: true,
		UI:      ui,
	}

	upCmd := UpgradeCmd{DryRun: true}
	if err := upCmd.Run(globals); err != nil {
		t.Fatalf("UpgradeCmd failed: %v", err)
	}

	out := outBuf.String()
	if !strings.Contains(out, "pending-app") {
		t.Errorf("expected pending-app in output:\n%s", out)
	}
	if strings.Contains(out, "up-to-date-app") {
		t.Errorf("did not expect up-to-date-app in non-verbose upgrade output:\n%s", out)
	}
	if strings.Contains(out, "already up to date") {
		t.Errorf("did not expect 'already up to date' in non-verbose upgrade output:\n%s", out)
	}
	if !strings.Contains(out, "Upgrade summary: 1 upgraded, 1 skipped, 0 failed") {
		t.Errorf("unexpected upgrade summary:\n%s", out)
	}

	// Verify when all apps are up to date, nothing is printed per-app
	st.SetInstalled("pending-app", state.InstalledInfo{
		Tag:           "v2.0.0",
		AssetName:     "pending-linux-amd64",
		InstalledPath: filepath.Join(installDir, "pending-app"),
	})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	outBuf.Reset()
	errBuf.Reset()
	if err := upCmd.Run(globals); err != nil {
		t.Fatalf("UpgradeCmd (all up to date) failed: %v", err)
	}

	out = outBuf.String()
	if strings.Contains(out, "up-to-date-app") || strings.Contains(out, "pending-app") {
		t.Errorf("did not expect any app names when all are up to date:\n%s", out)
	}
	if out != "Upgrade summary: 0 upgraded, 2 skipped, 0 failed\n" {
		t.Errorf("expected clean summary only, got %q", out)
	}
}

func TestRevertAndGC_Integration(t *testing.T) {
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "config.yaml")
	stateFile := filepath.Join(tmpDir, "state.json")
	installDir := filepath.Join(tmpDir, "bin")
	versionsDir := filepath.Join(tmpDir, "versions")

	configContent := fmt.Sprintf(`
defaults:
  install_dir: %s
  state_file: %s
  versions_dir: %s
  keep_versions: 3
apps:
  - name: myapp
    repo: org/myapp
    asset_pattern: "myapp-linux"
`, installDir, stateFile, versionsDir)

	if err := os.WriteFile(configFile, []byte(configContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(installDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Create two cached versions on disk
	for _, tag := range []string{"v1.0.0", "v1.1.0"} {
		verDir := filepath.Join(versionsDir, "myapp", tag)
		if err := os.MkdirAll(verDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(verDir, "myapp"), []byte(tag), 0755); err != nil {
			t.Fatal(err)
		}
	}

	binLink := filepath.Join(installDir, "myapp")
	if err := os.Symlink(filepath.Join(versionsDir, "myapp", "v1.1.0", "myapp"), binLink); err != nil {
		t.Fatal(err)
	}

	st := state.NewState(stateFile)
	st.SetInstalled("myapp", state.InstalledInfo{
		Tag:           "v1.0.0",
		AssetName:     "myapp-linux",
		InstalledPath: binLink,
	})
	st.SetInstalled("myapp", state.InstalledInfo{
		Tag:           "v1.1.0",
		AssetName:     "myapp-linux",
		InstalledPath: binLink,
	})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	var outBuf, errBuf bytes.Buffer
	globals := &Globals{
		Config:  configFile,
		NoColor: true,
		UI: &UI{
			NoColor: true,
			Out:     &outBuf,
			Err:     &errBuf,
		},
	}

	// List cached versions
	if err := (&RevertCmd{Name: "myapp", List: true}).Run(globals); err != nil {
		t.Fatalf("RevertCmd --list failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "v1.0.0") || !strings.Contains(outBuf.String(), "* v1.1.0") {
		t.Errorf("unexpected --list output:\n%s", outBuf.String())
	}

	// Revert to v1.0.0
	outBuf.Reset()
	if err := (&RevertCmd{Name: "myapp", Version: "v1.0.0"}).Run(globals); err != nil {
		t.Fatalf("RevertCmd failed: %v", err)
	}
	dest, err := os.Readlink(binLink)
	if err != nil {
		t.Fatal(err)
	}
	if dest != filepath.Join(versionsDir, "myapp", "v1.0.0", "myapp") {
		t.Errorf("symlink = %q, want v1.0.0", dest)
	}

	// GC with --keep 1 removes v1.1.0 and keeps active v1.0.0
	outBuf.Reset()
	if err := (&GCCmd{Keep: 1}).Run(globals); err != nil {
		t.Fatalf("GCCmd failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(versionsDir, "myapp", "v1.1.0")); !os.IsNotExist(err) {
		t.Errorf("expected v1.1.0 to be removed by GC")
	}
	if _, err := os.Stat(filepath.Join(versionsDir, "myapp", "v1.0.0")); err != nil {
		t.Errorf("expected active v1.0.0 to be preserved by GC: %v", err)
	}
}
