package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"ghup/internal/config"
)

type InstalledInfo struct {
	Tag           string    `json:"tag"`
	AssetName     string    `json:"asset_name"`
	AssetSHA256   string    `json:"asset_sha256"`
	InstalledPath string    `json:"installed_path"`
	InstalledAt   time.Time `json:"installed_at"`
}

type AvailableInfo struct {
	Tag              string    `json:"tag,omitempty"`
	AssetName        string    `json:"asset_name,omitempty"`
	AssetURL         string    `json:"asset_url,omitempty"`
	AssetSize        int64     `json:"asset_size,omitempty"`
	ChecksumAssetURL string    `json:"checksum_asset_url,omitempty"`
	PublishedAt      time.Time `json:"published_at,omitempty"`
	ReleaseNotesURL  string    `json:"release_notes_url,omitempty"`
	RefreshedAt      time.Time `json:"refreshed_at"`
	ETag             string    `json:"etag,omitempty"`
	ConfigHash       string    `json:"config_hash,omitempty"`
	Error            string    `json:"error,omitempty"`
}

type AppState struct {
	Installed *InstalledInfo           `json:"installed,omitempty"`
	Available *AvailableInfo           `json:"available,omitempty"`
	Versions  map[string]InstalledInfo `json:"versions,omitempty"`
}

type State struct {
	Version int                 `json:"version"`
	Apps    map[string]AppState `json:"apps"`
	path    string              `json:"-"`
}

func NewState(path string) *State {
	return &State{
		Version: 1,
		Apps:    make(map[string]AppState),
		path:    path,
	}
}

// Load loads the state file from path. If file does not exist, returns a new empty State.
func Load(path string) (*State, error) {
	expandedPath := config.ExpandPath(path)
	s := NewState(expandedPath)

	data, err := os.ReadFile(expandedPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("failed to read state file %s: %w", expandedPath, err)
	}

	if len(data) == 0 {
		return s, nil
	}

	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("corrupted state file %s: %w", expandedPath, err)
	}

	if s.Apps == nil {
		s.Apps = make(map[string]AppState)
	}
	s.path = expandedPath
	return s, nil
}

// InvalidateStale discards available entries if config fields affecting release matching have changed.
func (s *State) InvalidateStale(cfg *config.Config) {
	for _, app := range cfg.Apps {
		appState, ok := s.Apps[app.Name]
		if !ok || appState.Available == nil {
			continue
		}
		currentHash := app.ConfigHash(cfg.Defaults)
		if appState.Available.ConfigHash != currentHash {
			// Hash mismatch: invalidate cached resolution
			appState.Available = nil
			s.Apps[app.Name] = appState
		}
	}
}

// Save atomically writes state to its path using a temp file and rename.
func (s *State) Save() error {
	if s.path == "" {
		return errors.New("cannot save state: path is empty")
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory for state file: %w", err)
	}

	tempFile, err := os.CreateTemp(dir, fmt.Sprintf(".%s.tmp.*", filepath.Base(s.path)))
	if err != nil {
		return fmt.Errorf("failed to create temp file for state: %w", err)
	}
	tempPath := tempFile.Name()
	defer func() {
		_ = os.Remove(tempPath)
	}()

	encoder := json.NewEncoder(tempFile)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(s); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("failed to encode state JSON: %w", err)
	}

	if err := tempFile.Sync(); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("failed to sync state file: %w", err)
	}
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("failed to close temp state file: %w", err)
	}

	if err := os.Rename(tempPath, s.path); err != nil {
		return fmt.Errorf("failed to atomically write state file to %s: %w", s.path, err)
	}

	return nil
}

// SetAvailable records the latest resolved release and asset in the cache.
func (s *State) SetAvailable(name string, info AvailableInfo) {
	app := s.Apps[name]
	app.Available = &info
	s.Apps[name] = app
}

// SetInstalled records a successfully installed release in the state and marks Available current.
func (s *State) SetInstalled(name string, info InstalledInfo) {
	app := s.Apps[name]
	app.Installed = &info
	if app.Versions == nil {
		app.Versions = make(map[string]InstalledInfo)
	}
	app.Versions[info.Tag] = info
	if app.Available != nil && app.Available.Tag == info.Tag {
		// Keep metadata if tag matches, but error is cleared
		app.Available.Error = ""
	}
	s.Apps[name] = app
}

// RemoveVersion removes a garbage-collected version entry from an app's cached version history.
func (s *State) RemoveVersion(name, tag string) {
	app, ok := s.Apps[name]
	if !ok || app.Versions == nil {
		return
	}
	delete(app.Versions, tag)
	if len(app.Versions) == 0 {
		app.Versions = nil
	}
	s.Apps[name] = app
}

// IsUpgradable checks whether the app has an available update different from installed.
func (s *State) IsUpgradable(name string) bool {
	app, ok := s.Apps[name]
	if !ok || app.Available == nil {
		return false
	}
	if app.Available.Error != "" || app.Available.Tag == "" {
		return false
	}
	if app.Installed == nil {
		return true
	}
	return app.Installed.Tag != app.Available.Tag
}
