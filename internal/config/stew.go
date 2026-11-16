package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type StewConfigFile struct {
	StewPath    string `json:"stewPath"`
	StewBinPath string `json:"stewBinPath"`
}

type StewPackage struct {
	Source     string `json:"source"`
	Owner      string `json:"owner"`
	Repo       string `json:"repo"`
	Tag        string `json:"tag"`
	Asset      string `json:"asset"`
	Binary     string `json:"binary"`
	URL        string `json:"url"`
	BinaryHash string `json:"binaryHash"`
}

type StewLockFile struct {
	OS       string        `json:"os"`
	Arch     string        `json:"arch"`
	Packages []StewPackage `json:"packages"`
}

// FindStewLockFile discovers the Stewfile.lock.json and stew bin path on the system.
func FindStewLockFile(customPath string) (string, string, error) {
	if customPath != "" {
		expanded := ExpandPath(customPath)
		if fi, err := os.Stat(expanded); err == nil && !fi.IsDir() {
			return expanded, "~/.local/bin", nil
		}
	}

	// 1. Try reading ~/.config/stew/stew.config.json
	cfgPath := ExpandPath("~/.config/stew/stew.config.json")
	var stewBinPath = "~/.local/bin"
	if data, err := os.ReadFile(cfgPath); err == nil {
		var stewCfg StewConfigFile
		if err := json.Unmarshal(data, &stewCfg); err == nil {
			if stewCfg.StewBinPath != "" {
				stewBinPath = stewCfg.StewBinPath
			}
			if stewCfg.StewPath != "" {
				lockCandidate := filepath.Join(ExpandPath(stewCfg.StewPath), "Stewfile.lock.json")
				if _, err := os.Stat(lockCandidate); err == nil {
					return lockCandidate, stewBinPath, nil
				}
			}
		}
	}

	// 2. Try default location ~/.local/share/stew/Stewfile.lock.json
	defaultLock := ExpandPath("~/.local/share/stew/Stewfile.lock.json")
	if _, err := os.Stat(defaultLock); err == nil {
		return defaultLock, stewBinPath, nil
	}

	return "", "", errors.New("Stewfile.lock.json not found in ~/.local/share/stew or ~/.config/stew")
}

var (
	versionRegex = regexp.MustCompile(`v?[0-9]+(\.[0-9]+)+`)
	archRegex    = regexp.MustCompile(`(x86_64|amd64|aarch64|arm64)`)
	osRegex      = regexp.MustCompile(`(linux|Linux)`)
)

// GenerateAssetPattern creates a portable Go regex for an asset filename.
func GenerateAssetPattern(assetName string) string {
	// 1. Mark architecture
	pat := archRegex.ReplaceAllString(assetName, "___GHUP_ARCH___")

	// 2. Mark OS (linux/Linux)
	pat = osRegex.ReplaceAllString(pat, "___GHUP_OS___")

	// 3. Mark version numbers
	pat = versionRegex.ReplaceAllString(pat, "___GHUP_VER___")

	// 4. Escape regex special characters safely
	pat = regexp.QuoteMeta(pat)

	// 5. Restore architecture placeholder
	pat = strings.ReplaceAll(pat, "___GHUP_ARCH___", "{arch}")

	// 6. Restore OS placeholder
	pat = strings.ReplaceAll(pat, "___GHUP_OS___", "{os}")

	// 7. Restore version wildcard
	pat = strings.ReplaceAll(pat, "___GHUP_VER___", ".*")

	// 8. Collapse multiple .* into a single .*
	multiDots := regexp.MustCompile(`(\.\*)+`)
	pat = multiDots.ReplaceAllString(pat, ".*")

	// 9. Anchor
	if !strings.HasPrefix(pat, "^") {
		pat = "^" + pat
	}
	if !strings.HasSuffix(pat, "$") {
		pat = pat + "$"
	}

	return pat
}

type InstalledMetadata struct {
	Tag           string
	AssetName     string
	AssetSHA256   string
	InstalledPath string
	InstalledAt   time.Time
}

// GenerateFromStew reads a Stewfile.lock.json and returns a ghup Config and existing installed metadata.
func GenerateFromStew(lockPath string, installDir string) (*Config, map[string]InstalledMetadata, error) {
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read %s: %w", lockPath, err)
	}

	var lock StewLockFile
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, nil, fmt.Errorf("failed to parse %s: %w", lockPath, err)
	}

	if installDir == "" {
		installDir = "~/.local/bin"
	}

	cfg := DefaultConfig()
	cfg.Defaults.InstallDir = installDir

	installedMap := make(map[string]InstalledMetadata)

	for _, pkg := range lock.Packages {
		if pkg.Source != "github" || pkg.Owner == "" || pkg.Repo == "" {
			continue
		}

		repo := fmt.Sprintf("%s/%s", pkg.Owner, pkg.Repo)
		appName := pkg.Repo
		installAs := pkg.Binary
		if installAs == "" {
			installAs = appName
		}

		// If name collides or binary is different (e.g. BurntSushi/ripgrep -> rg)
		if appName != installAs && (installAs == "rg" || installAs == "gh") {
			appName = installAs
		}

		assetPattern := GenerateAssetPattern(pkg.Asset)

		appCfg := AppConfig{
			Name:         appName,
			Repo:         repo,
			AssetPattern: assetPattern,
		}
		if installAs != appName {
			appCfg.InstallAs = installAs
			appCfg.BinaryName = installAs
		}

		cfg.Apps = append(cfg.Apps, appCfg)

		installedMap[appName] = InstalledMetadata{
			Tag:           pkg.Tag,
			AssetName:     pkg.Asset,
			AssetSHA256:   pkg.BinaryHash,
			InstalledPath: filepath.Join(ExpandPath(installDir), installAs),
			InstalledAt:   time.Now().UTC(),
		}
	}

	return cfg, installedMap, nil
}
