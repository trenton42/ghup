package state

import (
	"path/filepath"
	"testing"
	"time"

	"ghup/internal/config"
)

func TestState_RoundTrip(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "state.json")

	s, err := Load(statePath)
	if err != nil {
		t.Fatalf("failed to load initial state: %v", err)
	}

	now := time.Now().Truncate(time.Second)
	s.SetInstalled("sops", InstalledInfo{
		Tag:           "v3.8.0",
		AssetName:     "sops-v3.8.0.linux.amd64",
		AssetSHA256:   "abcd",
		InstalledPath: "/bin/sops",
		InstalledAt:   now,
	})

	s.SetAvailable("sops", AvailableInfo{
		Tag:         "v3.9.0",
		AssetName:   "sops-v3.9.0.linux.amd64",
		AssetURL:    "https://api.github.com/...",
		RefreshedAt: now,
		ConfigHash:  "hash1",
	})

	if !s.IsUpgradable("sops") {
		t.Errorf("expected sops to be upgradable")
	}

	if err := s.Save(); err != nil {
		t.Fatalf("failed to save state: %v", err)
	}

	// Reload
	s2, err := Load(statePath)
	if err != nil {
		t.Fatalf("failed to reload state: %v", err)
	}

	app, ok := s2.Apps["sops"]
	if !ok || app.Installed == nil || app.Available == nil {
		t.Fatalf("reloaded state missing sops: %+v", s2)
	}

	if app.Installed.Tag != "v3.8.0" || app.Available.Tag != "v3.9.0" {
		t.Errorf("unexpected tags: %+v", app)
	}

	// Test invalidation when config changes
	cfg := &config.Config{
		Defaults: config.DefaultConfig().Defaults,
		Apps: []config.AppConfig{
			{
				Name:         "sops",
				Repo:         "getsops/sops",
				AssetPattern: "different-pattern",
			},
		},
	}
	s2.InvalidateStale(cfg)

	if s2.Apps["sops"].Available != nil {
		t.Errorf("expected Available to be invalidated on hash mismatch")
	}
	if s2.IsUpgradable("sops") {
		t.Errorf("expected sops to not be upgradable after invalidation")
	}
}

func TestLock(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "state.json")

	l1, err := AcquireLock(statePath)
	if err != nil {
		t.Fatalf("failed to acquire lock 1: %v", err)
	}
	defer l1.Release()

	// Try acquiring again on same path: should fail
	_, err = AcquireLock(statePath)
	if err == nil {
		t.Fatalf("expected error acquiring locked file, got nil")
	}

	// Release lock 1
	if err := l1.Release(); err != nil {
		t.Fatalf("failed to release lock 1: %v", err)
	}

	// Now lock 2 should succeed
	l2, err := AcquireLock(statePath)
	if err != nil {
		t.Fatalf("failed to acquire lock 2 after release: %v", err)
	}
	defer l2.Release()
}
