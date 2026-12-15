package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"ghup/internal/config"
	"ghup/internal/github"
	"ghup/internal/state"
)

func TestEnsureWritable(t *testing.T) {
	tmpDir := t.TempDir()
	if err := EnsureWritable(tmpDir); err != nil {
		t.Fatalf("expected tmpDir to be writable: %v", err)
	}

	roDir := filepath.Join(tmpDir, "ro")
	if err := os.MkdirAll(roDir, 0555); err != nil {
		t.Fatalf("failed to create roDir: %v", err)
	}
	defer os.Chmod(roDir, 0755)

	err := EnsureWritable(roDir)
	if err == nil {
		t.Logf("Note: root or container may allow writing to 0555 directories")
	} else if !strings.Contains(err.Error(), "not writable") {
		t.Errorf("expected not writable error, got: %v", err)
	}
}

func TestParseAndVerifyChecksum(t *testing.T) {
	hash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	content := fmt.Sprintf("%s  myasset-linux-amd64\n12345  other-asset\n", hash)

	// Matching
	if err := ParseAndVerifyChecksum(content, "myasset-linux-amd64", hash); err != nil {
		t.Errorf("unexpected error: %v", err)
	}

	// Mismatch
	err := ParseAndVerifyChecksum(content, "myasset-linux-amd64", "wronghash")
	if err == nil {
		t.Errorf("expected error on hash mismatch, got nil")
	}

	// Not found
	err = ParseAndVerifyChecksum(content, "unknown-asset", hash)
	if err == nil {
		t.Errorf("expected error on missing asset, got nil")
	}

	// Single bare hash
	bareContent := hash + "\n"
	if err := ParseAndVerifyChecksum(bareContent, "anything", hash); err != nil {
		t.Errorf("unexpected error for single bare hash: %v", err)
	}
}

func TestVerifyELF(t *testing.T) {
	exePath, err := os.Executable()
	if err != nil {
		t.Skip("cannot get current executable path")
	}

	// Current test binary should be valid ELF on Linux
	if runtime.GOOS == "linux" {
		if err := VerifyELF(exePath, runtime.GOARCH); err != nil {
			t.Errorf("expected current executable to pass ELF check: %v", err)
		}
	}

	// Non-ELF file (e.g. text file)
	tmpFile := filepath.Join(t.TempDir(), "not-elf")
	if err := os.WriteFile(tmpFile, []byte("plain text content"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyELF(tmpFile, runtime.GOARCH); err == nil {
		t.Errorf("expected error verifying non-ELF file, got nil")
	}
}

func TestExecuteUpgrade_Flow(t *testing.T) {
	exePath, err := os.Executable()
	if err != nil {
		t.Skip("cannot get executable")
	}
	elfBytes, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatal(err)
	}
	hasher := sha256.New()
	hasher.Write(elfBytes)
	elfHash := hex.EncodeToString(hasher.Sum(nil))

	mux := http.NewServeMux()
	mux.HandleFunc("/asset-bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(elfBytes)
	})
	mux.HandleFunc("/asset-checksum", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  mytool-linux\n", elfHash)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := github.NewClient(server.URL, "", "")

	tmpDir := t.TempDir()
	installDir := filepath.Join(tmpDir, "bin")
	stateFile := filepath.Join(tmpDir, "state.json")

	st := state.NewState(stateFile)
	st.SetAvailable("mytool", state.AvailableInfo{
		Tag:              "v1.0.0",
		AssetName:        "mytool-linux",
		AssetURL:         server.URL + "/asset-bin",
		ChecksumAssetURL: server.URL + "/asset-checksum",
	})

	vElf := true
	app := &config.AppConfig{
		Name:            "mytool",
		Repo:            "owner/mytool",
		AssetPattern:    "mytool-linux",
		InstallDir:      installDir,
		VerifyELF:       &vElf,
		ChecksumPattern: "checksum",
		PreUpdate:       []string{`test -n "$GHUP_NEW_VERSION"`},
		PostUpdate:      []string{`test "$GHUP_NEW_VERSION" = "v1.0.0"`},
	}

	defaults := config.DefaultConfig().Defaults
	defaults.StateFile = stateFile

	opts := InstallOptions{
		App:      app,
		Defaults: defaults,
		Client:   client,
		State:    st,
	}

	// 1. Upgrade successfully
	err = ExecuteUpgrade(context.Background(), opts)
	if err != nil {
		t.Fatalf("ExecuteUpgrade failed: %v", err)
	}

	installedBin := filepath.Join(installDir, "mytool")
	linfo, err := os.Lstat(installedBin)
	if err != nil {
		t.Fatalf("installed binary not found: %v", err)
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		t.Errorf("expected %s to be a symlink, got mode %v", installedBin, linfo.Mode())
	}
	linkTarget, err := os.Readlink(installedBin)
	if err != nil {
		t.Fatalf("failed to readlink %s: %v", installedBin, err)
	}
	expectedTarget := filepath.Join(tmpDir, "versions", "mytool", "v1.0.0", "mytool")
	if linkTarget != expectedTarget {
		t.Errorf("symlink target = %q, want %q", linkTarget, expectedTarget)
	}
	info, err := os.Stat(installedBin)
	if err != nil {
		t.Fatalf("installed binary target not found: %v", err)
	}
	if info.Mode()&0111 == 0 {
		t.Errorf("installed binary is not executable: %v", info.Mode())
	}

	// 2. Pre-update failure aborts and leaves existing binary unchanged
	oldContent := []byte("original-binary")
	_ = os.WriteFile(installedBin, oldContent, 0755)

	app.PreUpdate = []string{"exit 1"}
	err = ExecuteUpgrade(context.Background(), opts)
	if err == nil {
		t.Fatalf("expected error from failing pre-update hook")
	}

	curContent, _ := os.ReadFile(installedBin)
	if string(curContent) != string(oldContent) {
		t.Errorf("expected existing binary to remain untouched on pre_update failure")
	}

	// 3. Post-update failure with rollback restores previous version symlink
	app.PreUpdate = nil
	app.PostUpdate = []string{"exit 1"}
	app.RollbackOnPostFailure = true
	st.SetAvailable("mytool", state.AvailableInfo{
		Tag:              "v1.0.1",
		AssetName:        "mytool-linux",
		AssetURL:         server.URL + "/asset-bin",
		ChecksumAssetURL: server.URL + "/asset-checksum",
	})

	err = ExecuteUpgrade(context.Background(), opts)
	if err == nil {
		t.Fatalf("expected error from failing post-update hook")
	}
	if !strings.Contains(err.Error(), "rolled back") {
		t.Errorf("expected rolled back error message, got: %v", err)
	}

	restoredContent, _ := os.ReadFile(installedBin)
	if string(restoredContent) != string(oldContent) {
		t.Errorf("expected binary to be rolled back to original content, got %s", string(restoredContent))
	}
}

func TestExecuteUpgrade_ArchiveTarGz(t *testing.T) {
	exePath, err := os.Executable()
	if err != nil {
		t.Skip("cannot get executable")
	}
	elfBytes, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatal(err)
	}

	tarGzPath := createTestTarGz(t, map[string][]byte{
		"mytool-v2.0.0/bin/tool": elfBytes,
	})
	archiveBytes, err := os.ReadFile(tarGzPath)
	if err != nil {
		t.Fatal(err)
	}

	hasher := sha256.New()
	hasher.Write(archiveBytes)
	archiveHash := hex.EncodeToString(hasher.Sum(nil))

	mux := http.NewServeMux()
	mux.HandleFunc("/asset-archive.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(archiveBytes)
	})
	mux.HandleFunc("/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  tool_linux_amd64.tar.gz\n", archiveHash)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := github.NewClient(server.URL, "", "")
	tmpDir := t.TempDir()
	installDir := filepath.Join(tmpDir, "bin")
	stateFile := filepath.Join(tmpDir, "state.json")

	st := state.NewState(stateFile)
	st.SetAvailable("tool", state.AvailableInfo{
		Tag:              "v2.0.0",
		AssetName:        "tool_linux_amd64.tar.gz",
		AssetURL:         server.URL + "/asset-archive.tar.gz",
		ChecksumAssetURL: server.URL + "/checksums.txt",
	})

	app := &config.AppConfig{
		Name:            "tool",
		Repo:            "owner/tool",
		AssetPattern:    "tool_linux_amd64.tar.gz",
		InstallDir:      installDir,
		BinaryName:      "tool",
		ChecksumPattern: "checksums",
	}

	defaults := config.DefaultConfig().Defaults
	defaults.StateFile = stateFile

	opts := InstallOptions{
		App:      app,
		Defaults: defaults,
		Client:   client,
		State:    st,
	}

	err = ExecuteUpgrade(context.Background(), opts)
	if err != nil {
		t.Fatalf("ExecuteUpgrade from archive failed: %v", err)
	}

	installedBin := filepath.Join(installDir, "tool")
	info, err := os.Stat(installedBin)
	if err != nil {
		t.Fatalf("extracted binary not installed: %v", err)
	}
	if info.Mode()&0111 == 0 {
		t.Errorf("extracted binary is not executable: %v", info.Mode())
	}
}

func TestRevertAndGarbageCollect(t *testing.T) {
	exePath, err := os.Executable()
	if err != nil {
		t.Skip("cannot get executable")
	}
	elfBytes, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatal(err)
	}
	elfHash := sha256.Sum256(elfBytes)
	elfHex := hex.EncodeToString(elfHash[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/asset-bin":
			_, _ = w.Write(elfBytes)
		case "/asset-checksum":
			_, _ = fmt.Fprintf(w, "%s  mytool-linux\n", elfHex)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := github.NewClient(server.URL, "", "")
	tmpDir := t.TempDir()
	installDir := filepath.Join(tmpDir, "bin")
	stateFile := filepath.Join(tmpDir, "state.json")

	keepTwo := 2
	defaults := config.DefaultConfig().Defaults
	defaults.StateFile = stateFile
	defaults.KeepVersions = &keepTwo

	vElf := true
	app := &config.AppConfig{
		Name:            "mytool",
		Repo:            "owner/mytool",
		AssetPattern:    "mytool-linux",
		InstallDir:      installDir,
		VerifyELF:       &vElf,
		ChecksumPattern: "checksum",
	}

	st := state.NewState(stateFile)
	installVersion := func(tag string) {
		t.Helper()
		st.SetAvailable("mytool", state.AvailableInfo{
			Tag:              tag,
			AssetName:        "mytool-linux",
			AssetURL:         server.URL + "/asset-bin",
			ChecksumAssetURL: server.URL + "/asset-checksum",
		})
		if err := ExecuteUpgrade(context.Background(), InstallOptions{
			App:      app,
			Defaults: defaults,
			Client:   client,
			State:    st,
		}); err != nil {
			t.Fatalf("ExecuteUpgrade(%s) failed: %v", tag, err)
		}
	}

	installVersion("v1.0.0")
	time.Sleep(5 * time.Millisecond)
	installVersion("v1.1.0")
	time.Sleep(5 * time.Millisecond)
	installVersion("v1.2.0")

	// With keep_versions=2, v1.0.0 should have been auto-pruned while v1.1.0 and v1.2.0 remain.
	versions, err := ListLocalVersions(defaults, app, st)
	if err != nil {
		t.Fatalf("ListLocalVersions failed: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("expected 2 kept versions, got %d (%+v)", len(versions), versions)
	}
	if versions[0].Tag != "v1.2.0" || !versions[0].Active {
		t.Errorf("expected v1.2.0 to be newest and active, got %+v", versions[0])
	}
	if versions[1].Tag != "v1.1.0" || versions[1].Active {
		t.Errorf("expected v1.1.0 to be inactive, got %+v", versions[1])
	}

	// Revert without explicit version should switch to v1.1.0
	if err := ExecuteRevert(context.Background(), RevertOptions{
		App:      app,
		Defaults: defaults,
		State:    st,
	}); err != nil {
		t.Fatalf("ExecuteRevert failed: %v", err)
	}

	installedBin := filepath.Join(installDir, "mytool")
	linkDest, err := os.Readlink(installedBin)
	if err != nil {
		t.Fatalf("Readlink failed: %v", err)
	}
	wantDest := filepath.Join(tmpDir, "versions", "mytool", "v1.1.0", "mytool")
	if linkDest != wantDest {
		t.Errorf("reverted symlink = %q, want %q", linkDest, wantDest)
	}
	if st.Apps["mytool"].Installed == nil || st.Apps["mytool"].Installed.Tag != "v1.1.0" {
		t.Errorf("state Installed.Tag = %+v, want v1.1.0", st.Apps["mytool"].Installed)
	}

	// Post-update hook failure with RollbackOnPostFailure restores v1.1.0 symlink
	app.PostUpdate = []string{"exit 1"}
	app.RollbackOnPostFailure = true
	err = ExecuteRevert(context.Background(), RevertOptions{
		App:      app,
		Defaults: defaults,
		State:    st,
		Version:  "v1.2.0",
	})
	if err == nil {
		t.Fatalf("expected error from failing post_update hook")
	}
	linkDest, _ = os.Readlink(installedBin)
	if linkDest != wantDest {
		t.Errorf("symlink after rollback = %q, want %q", linkDest, wantDest)
	}

	// Explicit GC with keep=1 removes inactive v1.2.0 and keeps active v1.1.0
	app.PostUpdate = nil
	removed, err := PruneAppVersions(defaults, app, st, 1, false, nil)
	if err != nil {
		t.Fatalf("PruneAppVersions failed: %v", err)
	}
	if len(removed) != 1 || removed[0] != "v1.2.0" {
		t.Errorf("removed = %v, want [v1.2.0]", removed)
	}

	// Orphan cleanup removes directories for apps not in config
	orphanDir := filepath.Join(defaults.EffectiveVersionsDir(), "removed-app", "v0.1.0")
	if err := os.MkdirAll(orphanDir, 0755); err != nil {
		t.Fatalf("mkdir orphan failed: %v", err)
	}
	cfg := &config.Config{Defaults: defaults, Apps: []config.AppConfig{*app}}
	orphans, err := PruneOrphanedApps(cfg, st, false, nil)
	if err != nil {
		t.Fatalf("PruneOrphanedApps failed: %v", err)
	}
	if len(orphans) != 1 || orphans[0] != "removed-app" {
		t.Errorf("orphans = %v, want [removed-app]", orphans)
	}
}
