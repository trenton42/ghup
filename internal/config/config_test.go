package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestLoad_ValidConfig(t *testing.T) {
	yamlInput := `
defaults:
  install_dir: ~/.local/bin
  state_file: ~/.local/state/ghup/state.json
  token_env: GITHUB_TOKEN
  prereleases: false
  keep_backup: true

apps:
  - name: sops
    repo: getsops/sops
    asset_pattern: 'sops-v.*\.linux\.amd64$'
    install_as: sops
    install_dir: ~/.local/bin
    verify_elf: true
    pin: "3.9.0"
    checksum_pattern: 'sha256'
    pre_update:
      - echo "pre"
    post_update:
      - echo "post"
    hook_timeout: 45s
    rollback_on_post_failure: true
`
	cfg, err := Load(strings.NewReader(yamlInput))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.Defaults.InstallDir != "~/.local/bin" {
		t.Errorf("expected install_dir ~/.local/bin, got %s", cfg.Defaults.InstallDir)
	}
	if !cfg.Defaults.IsKeepBackup() {
		t.Errorf("expected keep_backup true")
	}

	if len(cfg.Apps) != 1 {
		t.Fatalf("expected 1 app, got %d", len(cfg.Apps))
	}

	app := cfg.Apps[0]
	if app.Name != "sops" || app.Repo != "getsops/sops" {
		t.Errorf("unexpected app name or repo: %+v", app)
	}
	if app.EffectiveInstallAs() != "sops" {
		t.Errorf("expected install_as sops, got %s", app.EffectiveInstallAs())
	}
	if !app.EffectiveVerifyELF() {
		t.Errorf("expected verify_elf true")
	}
	if app.EffectiveHookTimeout() != 45*time.Second {
		t.Errorf("expected hook_timeout 45s, got %v", app.EffectiveHookTimeout())
	}
	if !app.RollbackOnPostFailure {
		t.Errorf("expected rollback_on_post_failure true")
	}
}

func TestLoad_StrictUnknownFields(t *testing.T) {
	yamlInput := `
defaults:
  unknown_field: true
apps:
  - name: test
    repo: owner/repo
    asset_pattern: '.*'
`
	_, err := Load(strings.NewReader(yamlInput))
	if err == nil {
		t.Fatalf("expected error on unknown field, got nil")
	}
	if !strings.Contains(err.Error(), "unknown") {
		t.Logf("got error: %v", err)
	}
}

func TestValidation(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name: "duplicate app name",
			yaml: `
apps:
  - name: tool
    repo: a/b
    asset_pattern: '.*'
  - name: tool
    repo: c/d
    asset_pattern: '.*'
`,
			wantErr: `duplicate app name "tool"`,
		},
		{
			name: "missing repo",
			yaml: `
apps:
  - name: tool
    asset_pattern: '.*'
`,
			wantErr: `missing 'repo'`,
		},
		{
			name: "invalid repo format",
			yaml: `
apps:
  - name: tool
    repo: invalid-no-slash
    asset_pattern: '.*'
`,
			wantErr: `invalid repo format`,
		},
		{
			name: "missing asset_pattern",
			yaml: `
apps:
  - name: tool
    repo: owner/repo
`,
			wantErr: `missing required 'asset_pattern'`,
		},
		{
			name: "invalid asset_pattern regex",
			yaml: `
apps:
  - name: tool
    repo: owner/repo
    asset_pattern: '[unclosed'
`,
			wantErr: `invalid asset_pattern regex`,
		},
		{
			name: "invalid checksum_pattern regex",
			yaml: `
apps:
  - name: tool
    repo: owner/repo
    asset_pattern: '.*'
    checksum_pattern: '(unclosed'
`,
			wantErr: `invalid checksum_pattern regex`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(strings.NewReader(tt.yaml))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("expected error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestExpandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}

	if got := ExpandPath("~"); got != home {
		t.Errorf("ExpandPath('~') = %q, want %q", got, home)
	}
	if got := ExpandPath("~/bin"); got != home+"/bin" {
		t.Errorf("ExpandPath('~/bin') = %q, want %q", got, home+"/bin")
	}

	os.Setenv("TEST_GHUP_VAR", "mycustomdir")
	defer os.Unsetenv("TEST_GHUP_VAR")

	if got := ExpandPath("/opt/$TEST_GHUP_VAR/bin"); got != "/opt/mycustomdir/bin" {
		t.Errorf("ExpandPath with env = %q, want /opt/mycustomdir/bin", got)
	}
}

func TestExpandPattern(t *testing.T) {
	pattern := `^tool-{version}-{os}-{arch}{ext}$`

	amd64Exp := ExpandPattern(pattern, "linux", "amd64")
	if amd64Exp != `^tool-(?:[0-9]+\.[0-9]+\.[0-9]+)-(?:linux|Linux)-(?:amd64|x86_64)(?:\.tar\.gz|\.tgz|\.zip|\.tar\.bz2|\.gz)$` {
		t.Errorf("unexpected amd64 expansion: %s", amd64Exp)
	}

	arm64Exp := ExpandPattern(pattern, "linux", "arm64")
	if arm64Exp != `^tool-(?:[0-9]+\.[0-9]+\.[0-9]+)-(?:linux|Linux)-(?:arm64|aarch64)(?:\.tar\.gz|\.tgz|\.zip|\.tar\.bz2|\.gz)$` {
		t.Errorf("unexpected arm64 expansion: %s", arm64Exp)
	}
}

func TestConfigHash(t *testing.T) {
	def := DefaultConfig().Defaults
	app1 := AppConfig{
		Name:         "sops",
		Repo:         "getsops/sops",
		AssetPattern: "sops-v.*",
	}
	app2 := AppConfig{
		Name:         "sops",
		Repo:         "getsops/sops",
		AssetPattern: "sops-v.*",
	}
	app3 := AppConfig{
		Name:         "sops",
		Repo:         "getsops/sops",
		AssetPattern: "sops-v2.*",
	}

	h1 := app1.ConfigHash(def)
	h2 := app2.ConfigHash(def)
	h3 := app3.ConfigHash(def)

	if h1 != h2 {
		t.Errorf("expected identical hashes, got %s and %s", h1, h2)
	}
	if h1 == h3 {
		t.Errorf("expected different hashes when pattern changes")
	}
}
