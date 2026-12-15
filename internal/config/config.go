package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

var (
	repoPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)
)

type Duration time.Duration

func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	if node.Value == "" {
		*d = Duration(60 * time.Second)
		return nil
	}
	dur, err := time.ParseDuration(node.Value)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", node.Value, err)
	}
	*d = Duration(dur)
	return nil
}

func (d Duration) Duration() time.Duration {
	if time.Duration(d) == 0 {
		return 60 * time.Second
	}
	return time.Duration(d)
}

func (d Duration) MarshalYAML() (any, error) {
	return time.Duration(d).String(), nil
}

type Defaults struct {
	InstallDir   string `yaml:"install_dir,omitempty"`
	StateFile    string `yaml:"state_file,omitempty"`
	VersionsDir  string `yaml:"versions_dir,omitempty"`
	TokenEnv     string `yaml:"token_env,omitempty"`
	Prereleases  bool   `yaml:"prereleases,omitempty"`
	KeepBackup   *bool  `yaml:"keep_backup,omitempty"`
	KeepVersions *int   `yaml:"keep_versions,omitempty"`
}

const DefaultKeepVersions = 3

func (d Defaults) IsKeepBackup() bool {
	if d.KeepBackup == nil {
		return true
	}
	return *d.KeepBackup
}

// EffectiveVersionsDir returns the directory where versioned binaries are stored.
// Defaults to a "versions" subdirectory next to StateFile.
func (d Defaults) EffectiveVersionsDir() string {
	if d.VersionsDir != "" {
		return ExpandPath(d.VersionsDir)
	}
	if d.StateFile != "" {
		return filepath.Join(filepath.Dir(ExpandPath(d.StateFile)), "versions")
	}
	return ExpandPath("~/.local/state/ghup/versions")
}

// EffectiveKeepVersions returns the number of versions to retain per app (0 disables automatic GC).
func (d Defaults) EffectiveKeepVersions() int {
	if d.KeepVersions == nil {
		return DefaultKeepVersions
	}
	return *d.KeepVersions
}

type AppConfig struct {
	Name                  string   `yaml:"name"`
	Repo                  string   `yaml:"repo"`
	AssetPattern          string   `yaml:"asset_pattern"`
	InstallAs             string   `yaml:"install_as,omitempty"`
	InstallDir            string   `yaml:"install_dir,omitempty"`
	BinaryName            string   `yaml:"binary_name,omitempty"`
	VerifyELF             *bool    `yaml:"verify_elf,omitempty"`
	Pin                   string   `yaml:"pin,omitempty"`
	Prereleases           *bool    `yaml:"prereleases,omitempty"`
	ChecksumPattern       string   `yaml:"checksum_pattern,omitempty"`
	PreUpdate             []string `yaml:"pre_update,omitempty"`
	PostUpdate            []string `yaml:"post_update,omitempty"`
	HookTimeout           Duration `yaml:"hook_timeout,omitempty"`
	RollbackOnPostFailure bool     `yaml:"rollback_on_post_failure,omitempty"`
	KeepVersions          *int     `yaml:"keep_versions,omitempty"`
}

func (a AppConfig) EffectiveInstallAs() string {
	if a.InstallAs != "" {
		return a.InstallAs
	}
	return a.Name
}

func (a AppConfig) EffectiveBinaryName() string {
	if a.BinaryName != "" {
		return a.BinaryName
	}
	return a.EffectiveInstallAs()
}

func (a AppConfig) EffectiveInstallDir(defaults Defaults) string {
	if a.InstallDir != "" {
		return ExpandPath(a.InstallDir)
	}
	return ExpandPath(defaults.InstallDir)
}

func (a AppConfig) EffectiveVerifyELF() bool {
	if a.VerifyELF == nil {
		return true
	}
	return *a.VerifyELF
}

func (a AppConfig) EffectivePrereleases(defaults Defaults) bool {
	if a.Prereleases != nil {
		return *a.Prereleases
	}
	return defaults.Prereleases
}

func (a AppConfig) EffectiveHookTimeout() time.Duration {
	return a.HookTimeout.Duration()
}

// EffectiveKeepVersions returns the number of versions to retain for this app.
func (a AppConfig) EffectiveKeepVersions(defaults Defaults) int {
	if a.KeepVersions != nil {
		return *a.KeepVersions
	}
	return defaults.EffectiveKeepVersions()
}

// ConfigHash generates a SHA256 hash of the configuration fields that affect asset matching.
// If any of these fields change, cached release resolution must be discarded.
func (a AppConfig) ConfigHash(defaults Defaults) string {
	h := sha256.New()
	prerelease := a.EffectivePrereleases(defaults)
	fmt.Fprintf(h, "repo:%s\npattern:%s\npin:%s\nprerelease:%t\nchecksum:%s\nbinary:%s\n",
		a.Repo, a.AssetPattern, a.Pin, prerelease, a.ChecksumPattern, a.EffectiveBinaryName())
	return hex.EncodeToString(h.Sum(nil))
}

type Config struct {
	Defaults Defaults    `yaml:"defaults"`
	Apps     []AppConfig `yaml:"apps"`
}

// ExpandPath expands `~` to the user's home directory and expands environment variables ($VAR or ${VAR}).
func ExpandPath(p string) string {
	if p == "" {
		return ""
	}
	expanded := os.ExpandEnv(p)
	if expanded == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
	} else if strings.HasPrefix(expanded, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, expanded[2:])
		}
	}
	return filepath.Clean(expanded)
}

// ExpandPattern expands {os} and {arch} and {version} in an asset regex pattern according to target GOOS and GOARCH.
func ExpandPattern(pattern, targetOS, targetArch string) string {
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	if targetArch == "" {
		targetArch = runtime.GOARCH
	}

	var osExpansion string
	switch targetOS {
	case "linux":
		osExpansion = `(?:linux|Linux)`
	default:
		osExpansion = regexp.QuoteMeta(targetOS)
	}

	var archExpansion string
	switch targetArch {
	case "amd64":
		archExpansion = `(?:amd64|x86_64)`
	case "arm64":
		archExpansion = `(?:arm64|aarch64)`
	case "386":
		archExpansion = `(?:386|i386|i686)`
	case "arm":
		archExpansion = `(?:arm|armv[0-9]+)`
	default:
		archExpansion = regexp.QuoteMeta(targetArch)
	}

	res := strings.ReplaceAll(pattern, "{os}", osExpansion)
	res = strings.ReplaceAll(res, "{arch}", archExpansion)
	res = strings.ReplaceAll(res, "{version}", "(?:[0-9]+\\.[0-9]+\\.[0-9]+)")
	res = strings.ReplaceAll(res, "{ext}", "(?:\\.tar\\.gz|\\.tgz|\\.zip|\\.tar\\.bz2|\\.gz)")
	return res
}

// DefaultConfig returns a Config with default values populated.
func DefaultConfig() *Config {
	t := true
	return &Config{
		Defaults: Defaults{
			InstallDir:  "~/.local/bin",
			StateFile:   "~/.local/state/ghup/state.json",
			TokenEnv:    "GITHUB_TOKEN",
			Prereleases: false,
			KeepBackup:  &t,
		},
		Apps: nil,
	}
}

// DefaultConfigPath returns the default path to config.yaml (~/.config/ghup/config.yaml or GHUP_CONFIG).
func DefaultConfigPath() string {
	if env := os.Getenv("GHUP_CONFIG"); env != "" {
		return ExpandPath(env)
	}
	return ExpandPath("~/.config/ghup/config.yaml")
}

// Load loads and parses a YAML config from reader with strict unknown-field checking.
func Load(r io.Reader) (*Config, error) {
	cfg := DefaultConfig()

	loader, err := yaml.NewLoader(r, yaml.WithKnownFields(), yaml.WithUniqueKeys())
	if err != nil {
		return nil, fmt.Errorf("config error: failed to initialize YAML loader: %w", err)
	}

	if err := loader.Load(cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return cfg, nil
		}
		var loadErrors *yaml.LoadErrors
		if errors.As(err, &loadErrors) {
			var b strings.Builder
			b.WriteString("config validation error:\n")
			for _, e := range loadErrors.Errors {
				if e.Mark.Line > 0 {
					fmt.Fprintf(&b, "  line %d, column %d: %s\n", e.Mark.Line, e.Mark.Column, e.Message)
				} else {
					fmt.Fprintf(&b, "  %s\n", e.Message)
				}
			}
			return nil, errors.New(strings.TrimRight(b.String(), "\n"))
		}
		var loadErr *yaml.LoadError
		if errors.As(err, &loadErr) {
			if loadErr.Mark.Line > 0 {
				return nil, fmt.Errorf("config error at line %d, column %d: %s", loadErr.Mark.Line, loadErr.Mark.Column, loadErr.Message)
			}
			return nil, fmt.Errorf("config error: %s", loadErr.Message)
		}
		return nil, fmt.Errorf("config error: %w", err)
	}

	// Apply default values if not explicitly set
	if cfg.Defaults.InstallDir == "" {
		cfg.Defaults.InstallDir = "~/.local/bin"
	}
	if cfg.Defaults.StateFile == "" {
		cfg.Defaults.StateFile = "~/.local/state/ghup/state.json"
	}
	if cfg.Defaults.TokenEnv == "" {
		cfg.Defaults.TokenEnv = "GITHUB_TOKEN"
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

// LoadFile reads and parses a config file from path.
func LoadFile(path string) (*Config, error) {
	expanded := ExpandPath(path)
	f, err := os.Open(expanded)
	if err != nil {
		return nil, fmt.Errorf("failed to open config file %s: %w", expanded, err)
	}
	defer f.Close()
	return Load(f)
}

// Validate checks configuration semantics: duplicate apps, valid repo names, valid regexes.
func (c *Config) Validate() error {
	if c.Defaults.KeepVersions != nil && *c.Defaults.KeepVersions < 0 {
		return fmt.Errorf("defaults.keep_versions must be >= 0, got %d", *c.Defaults.KeepVersions)
	}
	seenNames := make(map[string]bool)

	for i, app := range c.Apps {
		if strings.TrimSpace(app.Name) == "" {
			return fmt.Errorf("app at index %d has no name", i)
		}
		if seenNames[app.Name] {
			return fmt.Errorf("duplicate app name %q", app.Name)
		}
		seenNames[app.Name] = true

		if strings.TrimSpace(app.Repo) == "" {
			return fmt.Errorf("app %q is missing 'repo'", app.Name)
		}
		if !repoPattern.MatchString(app.Repo) {
			return fmt.Errorf("app %q has invalid repo format %q (expected owner/repo)", app.Name, app.Repo)
		}

		if strings.TrimSpace(app.AssetPattern) == "" {
			return fmt.Errorf("app %q is missing required 'asset_pattern'", app.Name)
		}

		expandedPattern := ExpandPattern(app.AssetPattern, "", "")
		if _, err := regexp.Compile(expandedPattern); err != nil {
			return fmt.Errorf("app %q has invalid asset_pattern regex %q: %w", app.Name, app.AssetPattern, err)
		}

		if app.ChecksumPattern != "" {
			if _, err := regexp.Compile(app.ChecksumPattern); err != nil {
				return fmt.Errorf("app %q has invalid checksum_pattern regex %q: %w", app.Name, app.ChecksumPattern, err)
			}
		}

		if app.KeepVersions != nil && *app.KeepVersions < 0 {
			return fmt.Errorf("app %q has invalid keep_versions %d (must be >= 0)", app.Name, *app.KeepVersions)
		}
	}

	return nil
}

// Dump writes the Config to w in YAML format using v4 dumper.
func (c *Config) Dump(w io.Writer) error {
	dumper, err := yaml.NewDumper(w)
	if err != nil {
		return fmt.Errorf("failed to create YAML dumper: %w", err)
	}
	if err := dumper.Dump(c); err != nil {
		return fmt.Errorf("failed to dump YAML: %w", err)
	}
	return dumper.Close()
}

// FindApp returns an AppConfig by name, or nil if not found.
func (c *Config) FindApp(name string) *AppConfig {
	for i := range c.Apps {
		if c.Apps[i].Name == name {
			return &c.Apps[i]
		}
	}
	return nil
}
