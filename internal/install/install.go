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
		fmt.Fprintf(out, "[dry-run] Target binary: %s\n", targetPath)
		fmt.Fprintf(out, "[dry-run] Asset: %s (%s)\n", avail.AssetName, avail.AssetURL)
		if len(app.PreUpdate) > 0 {
			fmt.Fprintf(out, "[dry-run] Would run %d pre_update hooks\n", len(app.PreUpdate))
		}
		if opts.Defaults.IsKeepBackup() {
			fmt.Fprintf(out, "[dry-run] Would backup current binary to %s.bak\n", targetPath)
		}
		if len(app.PostUpdate) > 0 {
			fmt.Fprintf(out, "[dry-run] Would run %d post_update hooks\n", len(app.PostUpdate))
		}
		return nil
	}

	// 1. Check install dir writability before downloading anything
	if err := EnsureWritable(targetDir); err != nil {
		return err
	}

	// 2. Download asset to a temp file in the SAME directory
	tempFile, err := os.CreateTemp(targetDir, fmt.Sprintf(".%s.tmp.*", targetName))
	if err != nil {
		return fmt.Errorf("failed to create temp file in %s: %w", targetDir, err)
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
		archiveTempFile, err := os.CreateTemp(targetDir, fmt.Sprintf(".%s.archive.tmp.*", targetName))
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

	// 7. Backup existing binary if keep_backup is true
	backupPath := targetPath + ".bak"
	hasBackup := false
	if _, err := os.Stat(targetPath); err == nil {
		if opts.Defaults.IsKeepBackup() {
			if err := os.Rename(targetPath, backupPath); err != nil {
				return fmt.Errorf("failed to backup existing binary to %s: %w", backupPath, err)
			}
			hasBackup = true
		} else {
			_ = os.Remove(targetPath)
		}
	}

	// 8. Atomic swap: rename new file over target
	if err := os.Rename(tempPath, targetPath); err != nil {
		// Try restoring backup if we moved it
		if hasBackup {
			_ = os.Rename(backupPath, targetPath)
		}
		return fmt.Errorf("failed to rename %s to %s: %w", tempPath, targetPath, err)
	}
	cleanupTemp = false

	// 9. Post-update hooks
	if len(app.PostUpdate) > 0 {
		fmt.Fprintf(out, "Running post_update hooks for %s...\n", app.Name)
		if err := hooks.RunHooks(ctx, app.PostUpdate, "post_update", hookEnv, app.EffectiveHookTimeout(), out); err != nil {
			if app.RollbackOnPostFailure && hasBackup {
				fmt.Fprintf(out, "Rolling back %s to previous binary due to post_update failure...\n", app.Name)
				_ = os.Rename(backupPath, targetPath)
				return fmt.Errorf("post_update hook failed (rolled back to %s): %w", oldVersion, err)
			}
			return fmt.Errorf("post_update hook failed: %w", err)
		}
	}

	// 10. Update state
	opts.State.SetInstalled(app.Name, state.InstalledInfo{
		Tag:           avail.Tag,
		AssetName:     avail.AssetName,
		AssetSHA256:   computedHash,
		InstalledPath: targetPath,
		InstalledAt:   time.Now().UTC(),
	})

	if err := opts.State.Save(); err != nil {
		return fmt.Errorf("warning: upgraded %s to %s, but failed to save state: %w", app.Name, avail.Tag, err)
	}

	fmt.Fprintf(out, "Successfully upgraded %s to %s (%s)\n", app.Name, avail.Tag, targetPath)
	return nil
}
