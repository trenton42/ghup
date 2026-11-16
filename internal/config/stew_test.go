package config

import (
	"os"
	"regexp"
	"testing"
)

func TestGenerateAssetPattern(t *testing.T) {
	tests := []struct {
		asset string
		want  string
	}{
		{
			asset: "eza_x86_64-unknown-linux-gnu.tar.gz",
			want:  `^eza_{arch}-unknown-linux-gnu\.tar\.gz$`,
		},
		{
			asset: "caddy_2.11.9_linux_amd64.tar.gz",
			want:  `^caddy_.*_linux_{arch}\.tar\.gz$`,
		},
		{
			asset: "posh-linux-amd64",
			want:  `^posh-linux-{arch}$`,
		},
		{
			asset: "ripgrep-15.2.0-x86_64-unknown-linux-musl.tar.gz",
			want:  `^ripgrep-.*-{arch}-unknown-linux-musl\.tar\.gz$`,
		},
		{
			asset: "gh_2.103.3_linux_amd64.tar.gz",
			want:  `^gh_.*_linux_{arch}\.tar\.gz$`,
		},
	}

	for _, tt := range tests {
		got := GenerateAssetPattern(tt.asset)
		if got != tt.want {
			t.Errorf("GenerateAssetPattern(%q) = %q, want %q", tt.asset, got, tt.want)
		}
		// Test that expanding and compiling the regex works
		expanded := ExpandPattern(got, "linux", "amd64")
		re, err := regexp.Compile(expanded)
		if err != nil {
			t.Fatalf("failed compiling regex %q: %v", expanded, err)
		}
		if !re.MatchString(tt.asset) {
			t.Errorf("compiled regex %q did not match original asset %q", expanded, tt.asset)
		}
	}
}

func TestGenerateFromStew_RealFile(t *testing.T) {
	stewPath := ExpandPath("~/.local/share/stew/Stewfile.lock.json")
	if _, err := os.Stat(stewPath); err != nil {
		t.Skip("stew lockfile not found on host")
	}

	cfg, installedMap, err := GenerateFromStew(stewPath, "~/.local/bin")
	if err != nil {
		t.Fatalf("GenerateFromStew failed: %v", err)
	}

	if len(cfg.Apps) != 16 {
		t.Errorf("expected 16 apps from Stewfile.lock.json, got %d", len(cfg.Apps))
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("generated config failed validation: %v", err)
	}

	for _, app := range cfg.Apps {
		meta, ok := installedMap[app.Name]
		if !ok || meta.Tag == "" {
			t.Errorf("missing metadata for %s", app.Name)
		}
		// Test regex compilation
		exp := ExpandPattern(app.AssetPattern, "linux", "amd64")
		re, err := regexp.Compile(exp)
		if err != nil {
			t.Errorf("invalid regex for %s (%s): %v", app.Name, exp, err)
		}
		if !re.MatchString(meta.AssetName) {
			t.Errorf("app %s regex %s did not match asset %s", app.Name, exp, meta.AssetName)
		}
	}
}
