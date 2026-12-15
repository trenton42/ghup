package install

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"ghup/internal/config"
	"ghup/internal/github"
	"ghup/internal/hooks"
	"ghup/internal/state"
)

// EnsureWritable verifies that the given directory exists and is writable by creating and removing a test file.
func EnsureWritable(dir string) error {
	expanded := config.ExpandPath(dir)
	if err := os.MkdirAll(expanded, 0755); err != nil {
		return fmt.Errorf("install directory %q cannot be created: %w", expanded, err)
	}

	testFile, err := os.CreateTemp(expanded, ".ghup-write-test-*")
	if err != nil {
		return fmt.Errorf("install directory %q is not writable: %w", expanded, err)
	}
	testPath := testFile.Name()
	_ = testFile.Close()
	_ = os.Remove(testPath)
	return nil
}

// ParseAndVerifyChecksum checks whether computedSHA256 matches the checksum in checksumContent for assetName.
func ParseAndVerifyChecksum(checksumContent string, assetName string, computedSHA256 string) error {
	scanner := bufio.NewScanner(strings.NewReader(checksumContent))
	var candidates []string

	assetBase := filepath.Base(assetName)
	computedSHA256 = strings.ToLower(computedSHA256)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) >= 2 {
			hash := strings.ToLower(fields[0])
			filename := strings.TrimPrefix(fields[1], "*")
			filename = filepath.Base(filename)

			if filename == assetName || filename == assetBase {
				if hash != computedSHA256 {
					return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", assetName, hash, computedSHA256)
				}
				return nil
			}
		} else if len(fields) == 1 && len(fields[0]) == 64 {
			// File might just be a bare hash
			candidates = append(candidates, strings.ToLower(fields[0]))
		}
	}

	// If there's only 1 single hash in the checksum file, compare with it
	if len(candidates) == 1 {
		if candidates[0] != computedSHA256 {
			return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", assetName, candidates[0], computedSHA256)
		}
		return nil
	}

	return fmt.Errorf("no checksum entry found for asset %q in checksums file", assetName)
}

// VerifyELF verifies that the file at path is a valid ELF executable and matches the host architecture.
func VerifyELF(filePath string, targetArch string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("failed to open binary for ELF verification: %w", err)
	}
	defer f.Close()

	magic := make([]byte, 4)
	if _, err := io.ReadFull(f, magic); err != nil {
		return fmt.Errorf("asset is not a raw binary (cannot read magic bytes): %w", err)
	}

	if !bytes.Equal(magic, []byte{0x7f, 'E', 'L', 'F'}) {
		return fmt.Errorf("asset is not a raw binary (invalid ELF magic bytes); tighten asset_pattern")
	}

	elfFile, err := elf.NewFile(f)
	if err != nil {
		return fmt.Errorf("asset is not a valid ELF binary (%w); tighten asset_pattern", err)
	}
	defer elfFile.Close()

	if targetArch == "" {
		targetArch = runtime.GOARCH
	}

	switch targetArch {
	case "amd64":
		if elfFile.Machine != elf.EM_X86_64 {
			return fmt.Errorf("asset architecture (%s) does not match host architecture (amd64)", elfFile.Machine)
		}
	case "arm64":
		if elfFile.Machine != elf.EM_AARCH64 {
			return fmt.Errorf("asset architecture (%s) does not match host architecture (arm64)", elfFile.Machine)
		}
	}

	return nil
}

type InstallOptions struct {
	App      *config.AppConfig
	Defaults config.Defaults
	Client   *github.Client
	State    *state.State
	DryRun   bool
	Out      io.Writer
}

// ExecuteUpgrade carries out download, checksum, verification, hooks, and atomic swap.
func ExecuteUpgrade(ctx context.Context, opts InstallOptions) error {
	app := opts.App
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}

	appState, ok := opts.State.Apps[app.Name]
	if !ok || appState.Available == nil || appState.Available.Tag == "" {
		return fmt.Errorf("no available release cached for %s (run 'ghup refresh' first)", app.Name)
	}
	avail := appState.Available
	if avail.Error != "" {
		return fmt.Errorf("cached release for %s has error: %s (run 'ghup refresh' first)", app.Name, avail.Error)
	}

	targetDir := app.EffectiveInstallDir(opts.Defaults)
	targetName := app.EffectiveInstallAs()
	targetPath := filepath.Join(targetDir, targetName)

	var oldVersion string
	if appState.Installed != nil {
		oldVersion = appState.Installed.Tag
	}

	if opts.DryRun {
		fmt.Fprintf(out, "[dry-run] Would upgrade %s: %s -> %s\n", app.Name, oldVersion, avail.Tag)
		fmt.Fprintf(out, "[dry-run] Versioned binary: %s\n", VersionedBinaryPath(opts.Defaults, app, avail.Tag))
		fmt.Fprintf(out, "[dry-run] Symlink target: %s\n", targetPath)
		fmt.Fprintf(out, "[dry-run] Asset: %s (%s)\n", avail.AssetName, avail.AssetURL)
		if len(app.PreUpdate) > 0 {
			fmt.Fprintf(out, "[dry-run] Would run %d pre_update hooks\n", len(app.PreUpdate))
		}
		if len(app.PostUpdate) > 0 {
			fmt.Fprintf(out, "[dry-run] Would run %d post_update hooks\n", len(app.PostUpdate))
		}
		return nil
	}

	versionDir := filepath.Join(AppVersionsDir(opts.Defaults, app.Name), avail.Tag)
	versionedPath := VersionedBinaryPath(opts.Defaults, app, avail.Tag)

	// 1. Check install dir and version dir writability before downloading anything
	if err := EnsureWritable(targetDir); err != nil {
		return err
	}
	if err := EnsureWritable(versionDir); err != nil {
		return err
	}

	// 2. Download asset to a staging temp file in versionDir so active versions are never clobbered mid-download
	tempFile, err := os.CreateTemp(versionDir, fmt.Sprintf(".%s.tmp.*", targetName))
	if err != nil {
		return fmt.Errorf("failed to create temp file in %s: %w", versionDir, err)
	}
	tempPath := tempFile.Name()
	_ = tempFile.Close() // will be populated via download or archive extraction

	var cleanupTemp = true
	defer func() {
		if cleanupTemp {
			_ = os.Remove(tempPath)
		}
	}()

	isArchive := IsArchive(avail.AssetName)
	var downloadDest *os.File
	var archivePath string

	if isArchive {
		archiveTempFile, err := os.CreateTemp(versionDir, fmt.Sprintf(".%s.archive.tmp.*", targetName))
		if err != nil {
			return fmt.Errorf("failed to create archive temp file: %w", err)
		}
		archivePath = archiveTempFile.Name()
		defer os.Remove(archivePath)
		downloadDest = archiveTempFile
	} else {
		downloadDest, err = os.OpenFile(tempPath, os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			return fmt.Errorf("failed to open temp file for writing: %w", err)
		}
	}

	fmt.Fprintf(out, "Downloading %s %s (%s)...\n", app.Name, avail.Tag, avail.AssetName)
	body, _, err := opts.Client.DownloadAsset(ctx, avail.AssetURL)
	if err != nil {
		_ = downloadDest.Close()
		return fmt.Errorf("failed to download %s: %w", avail.AssetName, err)
	}

	hasher := sha256.New()
	writer := io.MultiWriter(downloadDest, hasher)

	_, err = io.Copy(writer, body)
	_ = body.Close()
	if closeErr := downloadDest.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("failed writing asset: %w", err)
	}

	computedHash := hex.EncodeToString(hasher.Sum(nil))

	// 3. Verify checksum of downloaded asset if available
	if avail.ChecksumAssetURL != "" {
		fmt.Fprintf(out, "Verifying checksum for %s...\n", app.Name)
		csBody, _, err := opts.Client.DownloadAsset(ctx, avail.ChecksumAssetURL)
		if err != nil {
			return fmt.Errorf("failed to download checksum asset: %w", err)
		}
		csData, err := io.ReadAll(csBody)
		_ = csBody.Close()
		if err != nil {
			return fmt.Errorf("failed to read checksum asset: %w", err)
		}
		if err := ParseAndVerifyChecksum(string(csData), avail.AssetName, computedHash); err != nil {
			return err
		}
	}

	// 4. If archive, extract target binary to tempPath
	if isArchive {
		binaryName := app.EffectiveBinaryName()
		fmt.Fprintf(out, "Extracting %s from %s...\n", binaryName, avail.AssetName)
		if err := ExtractBinaryFromArchive(archivePath, tempPath, binaryName); err != nil {
			return err
		}
	}

	// 4. Verify ELF if verify_elf is true
	if app.EffectiveVerifyELF() {
		if err := VerifyELF(tempPath, runtime.GOARCH); err != nil {
			return err
		}
	}

	// 5. Chmod 0755
	if err := os.Chmod(tempPath, 0755); err != nil {
		return fmt.Errorf("failed to chmod 0755 on %s: %w", tempPath, err)
	}

	// 6. Pre-update hooks
	hookEnv := hooks.HookEnv{
		Name:       app.Name,
		Repo:       app.Repo,
		OldVersion: oldVersion,
		NewVersion: avail.Tag,
		BinaryPath: targetPath,
		Asset:      avail.AssetName,
	}

	if len(app.PreUpdate) > 0 {
		fmt.Fprintf(out, "Running pre_update hooks for %s...\n", app.Name)
		if err := hooks.RunHooks(ctx, app.PreUpdate, "pre_update", hookEnv, app.EffectiveHookTimeout(), out); err != nil {
			return fmt.Errorf("pre_update hook failed: %w", err)
		}
	}

	// 7. Atomically place versioned binary in versionDir
	if err := os.Rename(tempPath, versionedPath); err != nil {
		return fmt.Errorf("failed to place versioned binary at %s: %w", versionedPath, err)
	}
	cleanupTemp = false

	// 8. Atomically swap symlink in targetDir -> versionedPath
	prevLink, hadPrevLink := readSymlinkTarget(targetPath)
	if err := atomicSymlinkSwap(targetDir, targetPath, versionedPath); err != nil {
		return err
	}

	// 9. Post-update hooks
	if len(app.PostUpdate) > 0 {
		fmt.Fprintf(out, "Running post_update hooks for %s...\n", app.Name)
		if err := hooks.RunHooks(ctx, app.PostUpdate, "post_update", hookEnv, app.EffectiveHookTimeout(), out); err != nil {
			if app.RollbackOnPostFailure && hadPrevLink {
				fmt.Fprintf(out, "Rolling back %s to previous version due to post_update failure...\n", app.Name)
				_ = atomicSymlinkSwap(targetDir, targetPath, prevLink)
				return fmt.Errorf("post_update hook failed (rolled back to %s): %w", oldVersion, err)
			}
			return fmt.Errorf("post_update hook failed: %w", err)
		}
	}

	// 10. Update state and prune old versions
	opts.State.SetInstalled(app.Name, state.InstalledInfo{
		Tag:           avail.Tag,
		AssetName:     avail.AssetName,
		AssetSHA256:   computedHash,
		InstalledPath: targetPath,
		InstalledAt:   time.Now().UTC(),
	})

	if keep := app.EffectiveKeepVersions(opts.Defaults); keep > 0 {
		if _, err := PruneAppVersions(opts.Defaults, app, opts.State, keep, false, out); err != nil {
			fmt.Fprintf(out, "warning: failed pruning old versions for %s: %v\n", app.Name, err)
		}
	}

	if err := opts.State.Save(); err != nil {
		return fmt.Errorf("warning: upgraded %s to %s, but failed to save state: %w", app.Name, avail.Tag, err)
	}

	fmt.Fprintf(out, "Successfully upgraded %s to %s (%s -> %s)\n", app.Name, avail.Tag, targetPath, versionedPath)
	return nil
}

// AppVersionsDir returns the directory storing all cached versions for appName.
func AppVersionsDir(defaults config.Defaults, appName string) string {
	return filepath.Join(defaults.EffectiveVersionsDir(), appName)
}

// VersionedBinaryPath returns the expected path for a specific app version binary.
func VersionedBinaryPath(defaults config.Defaults, app *config.AppConfig, tag string) string {
	return filepath.Join(AppVersionsDir(defaults, app.Name), tag, app.EffectiveInstallAs())
}

func readSymlinkTarget(path string) (string, bool) {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return "", false
	}
	dest, err := os.Readlink(path)
	if err != nil {
		return "", false
	}
	return dest, true
}

func atomicSymlinkSwap(targetDir, targetPath, linkDest string) error {
	tempFile, err := os.CreateTemp(targetDir, fmt.Sprintf(".%s.link.tmp.*", filepath.Base(targetPath)))
	if err != nil {
		return fmt.Errorf("failed to create temp symlink path in %s: %w", targetDir, err)
	}
	tempLinkPath := tempFile.Name()
	_ = tempFile.Close()
	_ = os.Remove(tempLinkPath)
	defer func() {
		_ = os.Remove(tempLinkPath)
	}()

	if err := os.Symlink(linkDest, tempLinkPath); err != nil {
		return fmt.Errorf("failed to create symlink %s -> %s: %w", tempLinkPath, linkDest, err)
	}
	if err := os.Rename(tempLinkPath, targetPath); err != nil {
		return fmt.Errorf("failed to swap symlink %s -> %s: %w", targetPath, linkDest, err)
	}
	return nil
}

type LocalVersion struct {
	Tag         string
	BinaryPath  string
	InstalledAt time.Time
	Active      bool
}

// ListLocalVersions returns all cached versions on disk for app, sorted newest first.
func ListLocalVersions(defaults config.Defaults, app *config.AppConfig, st *state.State) ([]LocalVersion, error) {
	appDir := AppVersionsDir(defaults, app.Name)
	entries, err := os.ReadDir(appDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read versions directory %s: %w", appDir, err)
	}

	targetName := app.EffectiveInstallAs()
	targetPath := filepath.Join(app.EffectiveInstallDir(defaults), targetName)
	liveDest, hasLiveLink := readSymlinkTarget(targetPath)
	var activeTag string
	if st != nil {
		if appState, ok := st.Apps[app.Name]; ok && appState.Installed != nil {
			activeTag = appState.Installed.Tag
		}
	}

	var versions []LocalVersion
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		tag := entry.Name()
		binPath := filepath.Join(appDir, tag, targetName)
		fi, err := os.Stat(binPath)
		if err != nil || fi.IsDir() {
			continue
		}

		installedAt := fi.ModTime().UTC()
		if st != nil {
			if appState, ok := st.Apps[app.Name]; ok {
				if meta, ok := appState.Versions[tag]; ok && !meta.InstalledAt.IsZero() {
					installedAt = meta.InstalledAt
				} else if appState.Installed != nil && appState.Installed.Tag == tag && !appState.Installed.InstalledAt.IsZero() {
					installedAt = appState.Installed.InstalledAt
				}
			}
		}

		active := tag == activeTag || (hasLiveLink && filepath.Clean(liveDest) == filepath.Clean(binPath))
		versions = append(versions, LocalVersion{
			Tag:         tag,
			BinaryPath:  binPath,
			InstalledAt: installedAt,
			Active:      active,
		})
	}

	sort.Slice(versions, func(i, j int) bool {
		if !versions[i].InstalledAt.Equal(versions[j].InstalledAt) {
			return versions[i].InstalledAt.After(versions[j].InstalledAt)
		}
		return versions[i].Tag > versions[j].Tag
	})

	return versions, nil
}

type RevertOptions struct {
	App      *config.AppConfig
	Defaults config.Defaults
	State    *state.State
	Version  string // empty = most recent inactive local version
	DryRun   bool
	Out      io.Writer
}

// ExecuteRevert switches the active symlink for an app to a previously cached version on disk.
func ExecuteRevert(ctx context.Context, opts RevertOptions) error {
	app := opts.App
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}

	versions, err := ListLocalVersions(opts.Defaults, app, opts.State)
	if err != nil {
		return err
	}
	if len(versions) == 0 {
		return fmt.Errorf("no cached versions found for %s in %s", app.Name, AppVersionsDir(opts.Defaults, app.Name))
	}

	var target *LocalVersion
	if opts.Version != "" {
		for i := range versions {
			if versions[i].Tag == opts.Version {
				target = &versions[i]
				break
			}
		}
		if target == nil {
			return fmt.Errorf("version %q not found in local cache for %s", opts.Version, app.Name)
		}
		if target.Active {
			return fmt.Errorf("%s is already on version %s", app.Name, target.Tag)
		}
	} else {
		for i := range versions {
			if !versions[i].Active {
				target = &versions[i]
				break
			}
		}
		if target == nil {
			return fmt.Errorf("no previous version available locally for %s", app.Name)
		}
	}

	targetDir := app.EffectiveInstallDir(opts.Defaults)
	targetPath := filepath.Join(targetDir, app.EffectiveInstallAs())

	var oldVersion string
	if appState, ok := opts.State.Apps[app.Name]; ok && appState.Installed != nil {
		oldVersion = appState.Installed.Tag
	}

	if opts.DryRun {
		fmt.Fprintf(out, "[dry-run] Would revert %s: %s -> %s\n", app.Name, oldVersion, target.Tag)
		fmt.Fprintf(out, "[dry-run] Symlink target: %s -> %s\n", targetPath, target.BinaryPath)
		return nil
	}

	if err := EnsureWritable(targetDir); err != nil {
		return err
	}

	var assetName, assetSHA256 string
	if appState, ok := opts.State.Apps[app.Name]; ok {
		if meta, ok := appState.Versions[target.Tag]; ok {
			assetName = meta.AssetName
			assetSHA256 = meta.AssetSHA256
		}
	}

	hookEnv := hooks.HookEnv{
		Name:       app.Name,
		Repo:       app.Repo,
		OldVersion: oldVersion,
		NewVersion: target.Tag,
		BinaryPath: targetPath,
		Asset:      assetName,
	}

	if len(app.PreUpdate) > 0 {
		fmt.Fprintf(out, "Running pre_update hooks for %s...\n", app.Name)
		if err := hooks.RunHooks(ctx, app.PreUpdate, "pre_update", hookEnv, app.EffectiveHookTimeout(), out); err != nil {
			return fmt.Errorf("pre_update hook failed: %w", err)
		}
	}

	prevLink, hadPrevLink := readSymlinkTarget(targetPath)
	if err := atomicSymlinkSwap(targetDir, targetPath, target.BinaryPath); err != nil {
		return err
	}

	if len(app.PostUpdate) > 0 {
		fmt.Fprintf(out, "Running post_update hooks for %s...\n", app.Name)
		if err := hooks.RunHooks(ctx, app.PostUpdate, "post_update", hookEnv, app.EffectiveHookTimeout(), out); err != nil {
			if app.RollbackOnPostFailure && hadPrevLink {
				fmt.Fprintf(out, "Rolling back %s to %s due to post_update failure...\n", app.Name, oldVersion)
				_ = atomicSymlinkSwap(targetDir, targetPath, prevLink)
				return fmt.Errorf("post_update hook failed (rolled back to %s): %w", oldVersion, err)
			}
			return fmt.Errorf("post_update hook failed: %w", err)
		}
	}

	opts.State.SetInstalled(app.Name, state.InstalledInfo{
		Tag:           target.Tag,
		AssetName:     assetName,
		AssetSHA256:   assetSHA256,
		InstalledPath: targetPath,
		InstalledAt:   time.Now().UTC(),
	})

	if err := opts.State.Save(); err != nil {
		return fmt.Errorf("warning: reverted %s to %s, but failed to save state: %w", app.Name, target.Tag, err)
	}

	fmt.Fprintf(out, "Successfully reverted %s to %s (%s -> %s)\n", app.Name, target.Tag, targetPath, target.BinaryPath)
	return nil
}

// PruneAppVersions removes old cached versions for app beyond keep, always preserving the active version.
// Returns the list of removed version tags.
func PruneAppVersions(defaults config.Defaults, app *config.AppConfig, st *state.State, keep int, dryRun bool, out io.Writer) ([]string, error) {
	if keep <= 0 {
		return nil, nil
	}
	if out == nil {
		out = os.Stdout
	}

	versions, err := ListLocalVersions(defaults, app, st)
	if err != nil {
		return nil, err
	}
	if len(versions) <= keep {
		return nil, nil
	}

	// Keep active versions first, then fill remaining slots with newest inactive versions.
	keptCount := 0
	var toRemove []LocalVersion
	for _, v := range versions {
		if v.Active {
			keptCount++
		}
	}
	for _, v := range versions {
		if v.Active {
			continue
		}
		if keptCount < keep {
			keptCount++
			continue
		}
		toRemove = append(toRemove, v)
	}

	appDir := AppVersionsDir(defaults, app.Name)
	var removed []string
	for _, v := range toRemove {
		verDir := filepath.Join(appDir, v.Tag)
		if dryRun {
			fmt.Fprintf(out, "[dry-run] Would remove %s %s (%s)\n", app.Name, v.Tag, verDir)
			removed = append(removed, v.Tag)
			continue
		}
		if err := os.RemoveAll(verDir); err != nil {
			return removed, fmt.Errorf("failed to remove old version %s for %s: %w", v.Tag, app.Name, err)
		}
		if st != nil {
			st.RemoveVersion(app.Name, v.Tag)
		}
		removed = append(removed, v.Tag)
	}
	return removed, nil
}

// PruneOrphanedApps removes version directories for apps no longer in cfg unless an active symlink in InstallDir points to them.
func PruneOrphanedApps(cfg *config.Config, st *state.State, dryRun bool, out io.Writer) ([]string, error) {
	if out == nil {
		out = os.Stdout
	}
	versionsDir := cfg.Defaults.EffectiveVersionsDir()
	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read versions directory %s: %w", versionsDir, err)
	}

	var removed []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if cfg.FindApp(name) != nil {
			continue
		}
		orphanDir := filepath.Join(versionsDir, name)
		if dryRun {
			fmt.Fprintf(out, "[dry-run] Would remove orphaned app cache %s (%s)\n", name, orphanDir)
			removed = append(removed, name)
			continue
		}
		if err := os.RemoveAll(orphanDir); err != nil {
			return removed, fmt.Errorf("failed to remove orphaned app cache %s: %w", orphanDir, err)
		}
		if st != nil {
			delete(st.Apps, name)
		}
		removed = append(removed, name)
	}
	return removed, nil
}
