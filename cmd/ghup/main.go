package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ghup/internal/config"
	"ghup/internal/github"
	"ghup/internal/install"
	"ghup/internal/state"

	"github.com/alecthomas/kong"
)

type ConfigError struct {
	err error
}

func (e ConfigError) Error() string {
	return e.err.Error()
}

func (e ConfigError) Unwrap() error {
	return e.err
}

type Globals struct {
	Config  string
	Verbose bool
	NoColor bool
	UI      *UI
	Model   *kong.Application
}

type CLI struct {
	Config  string `help:"Path to config file" short:"c" type:"path" env:"GHUP_CONFIG"`
	Verbose bool   `help:"Enable verbose output" short:"v"`
	NoColor bool   `help:"Disable colored output" env:"NO_COLOR"`

	Refresh    RefreshCmd    `cmd:"" help:"Query GitHub and cache available releases (Stage 1)"`
	Status     StatusCmd     `cmd:"" aliases:"list" help:"Show installed and available versions offline"`
	Upgrade    UpgradeCmd    `cmd:"" help:"Install cached updates (Stage 2)"`
	Update     UpdateCmd     `cmd:"" help:"Refresh and upgrade in one step"`
	Revert     RevertCmd     `cmd:"" help:"Revert an app to a previously cached version"`
	GC         GCCmd         `cmd:"" help:"Remove old cached app versions"`
	Match      MatchCmd      `cmd:"" help:"Inspect release assets for a repo and test regex patterns"`
	Add        AddCmd        `cmd:"" help:"Add a new repository to the configuration"`
	ImportStew ImportStewCmd `cmd:"" name:"import-stew" help:"Import installed repositories from stew into ghup config"`
	Completion CompletionCmd `cmd:"" help:"Generate shell tab completion scripts (bash, zsh, fish)"`
	Complete   CompleteCmd   `cmd:"" name:"__complete" hidden:"" help:"Internal dynamic completion helper"`
}

func resolveConfig(cfgPath string) (*config.Config, string, error) {
	if cfgPath == "" {
		cfgPath = config.DefaultConfigPath()
	}
	cfgPath = config.ExpandPath(cfgPath)

	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		return nil, cfgPath, ConfigError{err: err}
	}
	return cfg, cfgPath, nil
}

func filterApps(cfg *config.Config, names []string) ([]config.AppConfig, error) {
	if len(names) == 0 {
		return cfg.Apps, nil
	}

	var res []config.AppConfig
	for _, name := range names {
		app := cfg.FindApp(name)
		if app == nil {
			return nil, fmt.Errorf("app %q not found in config", name)
		}
		res = append(res, *app)
	}
	return res, nil
}

func getGitHubClient(token, tokenEnv string) *github.Client {
	apiBase := os.Getenv("GHUP_GITHUB_API_URL")
	return github.NewClient(apiBase, token, tokenEnv)
}

type RefreshCmd struct {
	Names  []string `arg:"" optional:"" help:"Optional app names to refresh"`
	DryRun bool     `help:"Resolve releases without writing cache to state file"`
}

func (r *RefreshCmd) Run(g *Globals) error {
	ctx := context.Background()
	cfg, _, err := resolveConfig(g.Config)
	if err != nil {
		return err
	}

	apps, err := filterApps(cfg, r.Names)
	if err != nil {
		return err
	}

	statePath := config.ExpandPath(cfg.Defaults.StateFile)
	lock, err := state.AcquireLock(statePath)
	if err != nil {
		return err
	}
	defer lock.Release()

	st, err := state.Load(statePath)
	if err != nil {
		return err
	}
	st.InvalidateStale(cfg)

	token := os.Getenv(cfg.Defaults.TokenEnv)
	client := getGitHubClient(token, cfg.Defaults.TokenEnv)

	var succeeded, upToDate, failed int

	for _, app := range apps {
		g.UI.LogVerbose("Refreshing app %s (%s)", app.Name, app.Repo)

		var etag string
		if existing, ok := st.Apps[app.Name]; ok && existing.Available != nil {
			etag = existing.Available.ETag
		}

		res, err := client.FetchRelease(ctx, app.Repo, app.Pin, app.EffectivePrereleases(cfg.Defaults), etag)
		if err != nil {
			g.UI.LogVerbose("Failed fetching release for %s: %v", app.Name, err)
			st.SetAvailable(app.Name, state.AvailableInfo{
				RefreshedAt: time.Now().UTC(),
				ConfigHash:  app.ConfigHash(cfg.Defaults),
				Error:       err.Error(),
			})
			fmt.Fprintf(g.UI.Err, "%s %s: %v\n", g.UI.Red("error"), app.Name, err)
			failed++
			continue
		}

		if res.NotModified {
			// 304 Not Modified: release has not changed
			if existing, ok := st.Apps[app.Name]; ok && existing.Available != nil {
				existing.Available.RefreshedAt = time.Now().UTC()
				st.Apps[app.Name] = existing
			}
			fmt.Fprintf(g.UI.Out, "%s: %s (304 Not Modified)\n", app.Name, g.UI.Green("up to date"))
			upToDate++
			continue
		}

		asset, err := github.MatchAsset(res.Release, app.Repo, app.AssetPattern)
		if err != nil {
			g.UI.LogVerbose("Failed matching asset for %s: %v", app.Name, err)
			st.SetAvailable(app.Name, state.AvailableInfo{
				RefreshedAt: time.Now().UTC(),
				ConfigHash:  app.ConfigHash(cfg.Defaults),
				Error:       err.Error(),
			})
			fmt.Fprintf(g.UI.Err, "%s %s: %v\n", g.UI.Red("error"), app.Name, err)
			failed++
			continue
		}

		var csURL string
		if app.ChecksumPattern != "" {
			if cs := github.MatchChecksumAsset(res.Release, app.ChecksumPattern); cs != nil {
				csURL = cs.URL
			}
		}

		st.SetAvailable(app.Name, state.AvailableInfo{
			Tag:              res.Release.TagName,
			AssetName:        asset.Name,
			AssetURL:         asset.URL,
			AssetSize:        asset.Size,
			ChecksumAssetURL: csURL,
			PublishedAt:      res.Release.PublishedAt,
			ReleaseNotesURL:  res.Release.HTMLURL,
			RefreshedAt:      time.Now().UTC(),
			ETag:             res.ETag,
			ConfigHash:       app.ConfigHash(cfg.Defaults),
		})

		fmt.Fprintf(g.UI.Out, "%s: resolved %s (%s)\n", app.Name, g.UI.Cyan(res.Release.TagName), asset.Name)
		succeeded++
	}

	if !r.DryRun {
		if err := st.Save(); err != nil {
			return fmt.Errorf("failed to save state cache: %w", err)
		}
	} else {
		fmt.Fprintln(g.UI.Out, g.UI.Dim("[dry-run] Cache was not written to disk"))
	}

	fmt.Fprintf(g.UI.Out, "Refresh complete: %d resolved, %d unchanged, %d failed\n", succeeded, upToDate, failed)
	if failed > 0 {
		return errors.New("one or more apps failed to refresh")
	}
	return nil
}

// StatusCmd
type StatusCmd struct {
	Format string   `short:"f" default:"table" enum:"table,json" optional:"" help:"Output format. json or table"`
	Names  []string `arg:"" optional:"" help:"Optional app names to display"`
	All    bool     `short:"a" default:"false" optional:"" help:"Show all binaries, including those without updates."`
}

func (s *StatusCmd) Run(g *Globals) error {
	cfg, _, err := resolveConfig(g.Config)
	if err != nil {
		return err
	}

	g.UI.CheckPathWarning(config.ExpandPath(cfg.Defaults.InstallDir))

	apps, err := filterApps(cfg, s.Names)
	if err != nil {
		return err
	}

	statePath := config.ExpandPath(cfg.Defaults.StateFile)
	st, err := state.Load(statePath)
	if err != nil {
		return err
	}
	st.InvalidateStale(cfg)

	type statusRow struct {
		Name       string
		Repo       string
		InstTag    string `json:"InstalledVersion"`
		AvailTag   string `json:"AvailableVersion"`
		RawStatus  string `json:"Status"`
		statusText string
		StatusCode int
	}

	type statusSummary struct {
		InstalledCount    int
		UpgradeableCount  int
		NotInstalledCount int
		Applications      []statusRow
	}

	rows := make([]statusRow, 0, len(apps))
	var oldestRefreshed time.Time

	for _, app := range apps {
		appState := st.Apps[app.Name]
		var instTag, availTag, rawStatus, statusText string
		var statusCode int

		if appState.Installed != nil {
			instTag = appState.Installed.Tag
		} else {
			instTag = "-"
		}

		if appState.Available != nil {
			if !appState.Available.RefreshedAt.IsZero() {
				if oldestRefreshed.IsZero() || appState.Available.RefreshedAt.Before(oldestRefreshed) {
					oldestRefreshed = appState.Available.RefreshedAt
				}
			}

			if appState.Available.Error != "" {
				availTag = "error"
				rawStatus = "error: " + appState.Available.Error
				statusText = g.UI.Red(rawStatus)
			} else {
				availTag = appState.Available.Tag
				switch instTag {
				case "-":
					rawStatus = "not installed"
					statusText = g.UI.Cyan(rawStatus)
					statusCode = 0
				case availTag:
					rawStatus = "up to date"
					statusText = g.UI.Green(rawStatus)
					statusCode = 1
				default:
					rawStatus = fmt.Sprintf("update available (%s -> %s)", instTag, availTag)
					statusText = g.UI.Yellow(rawStatus)
					statusCode = 2
				}
			}
		} else {
			availTag = "-"
			rawStatus = "unknown (run 'ghup refresh')"
			statusText = g.UI.Dim(rawStatus)
		}

		if !s.All && statusCode == 1 {
			// Don't output anything for apps with no update unless the all flag is used.
			continue
		}

		rows = append(rows, statusRow{
			Name:       app.Name,
			Repo:       app.Repo,
			InstTag:    instTag,
			AvailTag:   availTag,
			RawStatus:  rawStatus,
			statusText: statusText,
			StatusCode: statusCode,
		})
	}

	if s.Format == "json" {
		var status statusSummary
		status.Applications = rows
		for _, r := range rows {
			switch r.StatusCode {
			case 0:
				status.NotInstalledCount++
			case 1:
				status.InstalledCount++
			case 2:
				status.UpgradeableCount++
			}
		}
		d, err := json.Marshal(status)
		if err != nil {
			fmt.Printf("Error outputting json: %s\n", err)
			os.Exit(2)
		}
		fmt.Printf("%s\n", string(d))
		os.Exit(0)
	}

	wName := len("NAME")
	wRepo := len("REPO")
	wInst := len("INSTALLED")
	wAvail := len("AVAILABLE")
	wStatus := len("STATUS")

	for _, r := range rows {
		if len(r.Name) > wName {
			wName = len(r.Name)
		}
		if len(r.Repo) > wRepo {
			wRepo = len(r.Repo)
		}
		if len(r.InstTag) > wInst {
			wInst = len(r.InstTag)
		}
		if len(r.AvailTag) > wAvail {
			wAvail = len(r.AvailTag)
		}
		if len(r.RawStatus) > wStatus {
			wStatus = len(r.RawStatus)
		}
	}

	totalWidth := wName + 2 + wRepo + 2 + wInst + 2 + wAvail + 2 + wStatus

	header := fmt.Sprintf("%-*s  %-*s  %-*s  %-*s  %s",
		wName, "NAME",
		wRepo, "REPO",
		wInst, "INSTALLED",
		wAvail, "AVAILABLE",
		"STATUS",
	)
	fmt.Fprintln(g.UI.Out, g.UI.Bold(header))
	fmt.Fprintln(g.UI.Out, g.UI.Dim(strings.Repeat("-", totalWidth)))

	for i, r := range rows {
		linePrefix := fmt.Sprintf("%-*s  %-*s  %-*s  %-*s  ",
			wName, r.Name,
			wRepo, r.Repo,
			wInst, r.InstTag,
			wAvail, r.AvailTag,
		)
		pad := strings.Repeat(" ", wStatus-len(r.RawStatus))
		if i%2 == 1 && !g.UI.NoColor {
			line := linePrefix + r.statusText + pad
			fmt.Fprintln(g.UI.Out, g.UI.Zebra(line))
		} else {
			fmt.Fprintf(g.UI.Out, "%s%s\n", linePrefix, r.statusText)
		}
	}

	if !oldestRefreshed.IsZero() {
		fmt.Fprintf(g.UI.Out, "\n%s: %s (%s)\n",
			g.UI.Dim("Cache age"),
			time.Since(oldestRefreshed).Truncate(time.Minute),
			oldestRefreshed.Local().Format("2006-01-02 15:04:05"),
		)
	}

	return nil
}

// UpgradeCmd
type UpgradeCmd struct {
	Names   []string      `arg:"" optional:"" help:"Optional app names to upgrade"`
	DryRun  bool          `help:"Print upgrade actions without downloading or running hooks"`
	Force   bool          `help:"Reinstall even if currently up to date"`
	Version string        `help:"Upgrade a single app to a specific release tag (bypasses cache)"`
	Refresh bool          `help:"Run refresh before upgrading"`
	MaxAge  time.Duration `help:"With --refresh, only refresh if cache is older than duration"`
}

func (u *UpgradeCmd) Run(g *Globals) error {
	ctx := context.Background()

	if u.Version != "" && len(u.Names) != 1 {
		return errors.New("--version requires specifying exactly one app name")
	}

	cfg, _, err := resolveConfig(g.Config)
	if err != nil {
		return err
	}

	apps, err := filterApps(cfg, u.Names)
	if err != nil {
		return err
	}

	statePath := config.ExpandPath(cfg.Defaults.StateFile)
	lock, err := state.AcquireLock(statePath)
	if err != nil {
		return err
	}
	defer lock.Release()

	st, err := state.Load(statePath)
	if err != nil {
		return err
	}
	st.InvalidateStale(cfg)

	token := os.Getenv(cfg.Defaults.TokenEnv)
	client := getGitHubClient(token, cfg.Defaults.TokenEnv)

	// If --refresh was requested:
	if u.Refresh {
		needsRefresh := true
		if u.MaxAge > 0 {
			needsRefresh = false
			for _, app := range apps {
				appState := st.Apps[app.Name]
				if appState.Available == nil || time.Since(appState.Available.RefreshedAt) > u.MaxAge {
					needsRefresh = true
					break
				}
			}
		}

		if needsRefresh {
			refCmd := RefreshCmd{Names: u.Names, DryRun: u.DryRun}
			if err := refCmd.Run(g); err != nil {
				return err
			}
			st, _ = state.Load(statePath)
		}
	}

	// If --version is passed, live-resolve that single app
	if u.Version != "" {
		app := apps[0]
		g.UI.LogVerbose("Live resolving version %s for %s", u.Version, app.Name)
		res, err := client.FetchRelease(ctx, app.Repo, u.Version, false, "")
		if err != nil {
			return fmt.Errorf("failed to fetch version %s for %s: %w", u.Version, app.Name, err)
		}
		asset, err := github.MatchAsset(res.Release, app.Repo, app.AssetPattern)
		if err != nil {
			return err
		}
		var csURL string
		if app.ChecksumPattern != "" {
			if cs := github.MatchChecksumAsset(res.Release, app.ChecksumPattern); cs != nil {
				csURL = cs.URL
			}
		}
		st.SetAvailable(app.Name, state.AvailableInfo{
			Tag:              res.Release.TagName,
			AssetName:        asset.Name,
			AssetURL:         asset.URL,
			AssetSize:        asset.Size,
			ChecksumAssetURL: csURL,
			PublishedAt:      res.Release.PublishedAt,
			ReleaseNotesURL:  res.Release.HTMLURL,
			RefreshedAt:      time.Now().UTC(),
			ConfigHash:       app.ConfigHash(cfg.Defaults),
		})
	}

	var upgraded, skipped, failed int

	for _, app := range apps {
		appState, ok := st.Apps[app.Name]
		if !ok || appState.Available == nil {
			fmt.Fprintf(g.UI.Err, "%s: %s has no cached release (run 'ghup refresh' first)\n", g.UI.Red("error"), app.Name)
			failed++
			continue
		}

		if appState.Available.Error != "" {
			fmt.Fprintf(g.UI.Err, "%s: %s cached release has error: %s\n", g.UI.Red("error"), app.Name, appState.Available.Error)
			failed++
			continue
		}

		// Check if up to date
		if !u.Force && appState.Installed != nil && appState.Installed.Tag == appState.Available.Tag {
			g.UI.LogVerbose("%s: already up to date (%s)", app.Name, appState.Installed.Tag)
			skipped++
			continue
		}

		opts := install.InstallOptions{
			App:      &app,
			Defaults: cfg.Defaults,
			Client:   client,
			State:    st,
			DryRun:   u.DryRun,
			Out:      g.UI.Out,
		}

		if err := install.ExecuteUpgrade(ctx, opts); err != nil {
			fmt.Fprintf(g.UI.Err, "%s upgrading %s: %v\n", g.UI.Red("error"), app.Name, err)
			failed++
			continue
		}

		upgraded++
	}

	if upgraded > 0 {
		fmt.Fprintln(g.UI.Out)
	}
	fmt.Fprintf(g.UI.Out, "Upgrade summary: %d upgraded, %d skipped, %d failed\n", upgraded, skipped, failed)
	if failed > 0 {
		return errors.New("one or more apps failed to upgrade")
	}
	return nil
}

// UpdateCmd: refresh then upgrade
type UpdateCmd struct {
	Names  []string `arg:"" optional:"" help:"Optional app names to update"`
	DryRun bool     `help:"Print actions without modifying files"`
	Force  bool     `help:"Reinstall even if currently up to date"`
}

func (u *UpdateCmd) Run(g *Globals) error {
	refCmd := RefreshCmd{Names: u.Names, DryRun: u.DryRun}
	if err := refCmd.Run(g); err != nil {
		return err
	}

	upCmd := UpgradeCmd{
		Names:  u.Names,
		DryRun: u.DryRun,
		Force:  u.Force,
	}
	return upCmd.Run(g)
}

// RevertCmd switches an app's symlink to a previously cached version on disk.
type RevertCmd struct {
	Name    string `arg:"" help:"App name to revert"`
	Version string `arg:"" optional:"" help:"Specific cached version tag to revert to (default: most recent previous version)"`
	List    bool   `short:"l" help:"List locally cached versions for the app"`
	DryRun  bool   `help:"Print revert actions without modifying symlinks or running hooks"`
}

func (r *RevertCmd) Run(g *Globals) error {
	ctx := context.Background()
	cfg, _, err := resolveConfig(g.Config)
	if err != nil {
		return err
	}

	app := cfg.FindApp(r.Name)
	if app == nil {
		return fmt.Errorf("app %q not found in config", r.Name)
	}

	statePath := config.ExpandPath(cfg.Defaults.StateFile)

	if r.List {
		st, err := state.Load(statePath)
		if err != nil {
			return err
		}
		versions, err := install.ListLocalVersions(cfg.Defaults, app, st)
		if err != nil {
			return err
		}
		if len(versions) == 0 {
			fmt.Fprintf(g.UI.Out, "No cached versions found for %s\n", app.Name)
			return nil
		}
		for _, v := range versions {
			marker := "  "
			if v.Active {
				marker = g.UI.Green("* ")
			}
			fmt.Fprintf(g.UI.Out, "%s%s\t(%s)\n", marker, v.Tag, v.InstalledAt.Local().Format("2006-01-02 15:04:05"))
		}
		return nil
	}

	lock, err := state.AcquireLock(statePath)
	if err != nil {
		return err
	}
	defer lock.Release()

	st, err := state.Load(statePath)
	if err != nil {
		return err
	}

	return install.ExecuteRevert(ctx, install.RevertOptions{
		App:      app,
		Defaults: cfg.Defaults,
		State:    st,
		Version:  r.Version,
		DryRun:   r.DryRun,
		Out:      g.UI.Out,
	})
}

// GCCmd garbage collects old cached app versions from the versions directory.
type GCCmd struct {
	Names  []string `arg:"" optional:"" help:"Optional app names to garbage collect"`
	Keep   int      `short:"k" default:"-1" help:"Override number of versions to keep per app (must be >= 1)"`
	DryRun bool     `help:"Print versions that would be removed without deleting them"`
}

func (c *GCCmd) Run(g *Globals) error {
	if c.Keep == 0 || c.Keep < -1 {
		return errors.New("--keep must be >= 1")
	}

	cfg, _, err := resolveConfig(g.Config)
	if err != nil {
		return err
	}

	apps, err := filterApps(cfg, c.Names)
	if err != nil {
		return err
	}

	statePath := config.ExpandPath(cfg.Defaults.StateFile)
	lock, err := state.AcquireLock(statePath)
	if err != nil {
		return err
	}
	defer lock.Release()

	st, err := state.Load(statePath)
	if err != nil {
		return err
	}

	totalRemoved := 0
	for i := range apps {
		app := &apps[i]
		keep := app.EffectiveKeepVersions(cfg.Defaults)
		if c.Keep > 0 {
			keep = c.Keep
		}
		if keep <= 0 {
			continue
		}
		removed, err := install.PruneAppVersions(cfg.Defaults, app, st, keep, c.DryRun, g.UI.Out)
		if err != nil {
			return err
		}
		if !c.DryRun {
			for _, tag := range removed {
				fmt.Fprintf(g.UI.Out, "Removed %s %s\n", app.Name, tag)
			}
		}
		totalRemoved += len(removed)
	}

	if len(c.Names) == 0 {
		orphans, err := install.PruneOrphanedApps(cfg, st, c.DryRun, g.UI.Out)
		if err != nil {
			return err
		}
		if !c.DryRun {
			for _, name := range orphans {
				fmt.Fprintf(g.UI.Out, "Removed orphaned app cache %s\n", name)
			}
		}
		totalRemoved += len(orphans)
	}

	if !c.DryRun && totalRemoved > 0 {
		if err := st.Save(); err != nil {
			return fmt.Errorf("failed to save state after garbage collection: %w", err)
		}
	}

	fmt.Fprintf(g.UI.Out, "Garbage collection complete: %d removed\n", totalRemoved)
	return nil
}

// MatchCmd
type MatchCmd struct {
	Repo    string `arg:"" help:"GitHub repository (owner/repo)"`
	Pattern string `help:"Optional asset regex pattern to test against releases"`
}

func (m *MatchCmd) Run(g *Globals) error {
	ctx := context.Background()
	client := getGitHubClient(os.Getenv("GITHUB_TOKEN"), "GITHUB_TOKEN")

	res, err := client.FetchRelease(ctx, m.Repo, "", false, "")
	if err != nil {
		return fmt.Errorf("failed to fetch release for %s: %w", m.Repo, err)
	}

	fmt.Fprintf(g.UI.Out, "Latest release: %s (%s)\n", g.UI.Bold(res.Release.TagName), res.Release.HTMLURL)
	fmt.Fprintf(g.UI.Out, "Assets (%d total):\n", len(res.Release.Assets))

	var expandedPattern string
	if m.Pattern != "" {
		expandedPattern = config.ExpandPattern(m.Pattern, "", "")
		fmt.Fprintf(g.UI.Out, "Testing pattern: %s (expanded: %s)\n\n", m.Pattern, expandedPattern)
	}

	var matchCount int
	for _, asset := range res.Release.Assets {
		status := "      "
		if m.Pattern != "" {
			if matched, _ := filepath.Match(expandedPattern, asset.Name); matched || strings.Contains(asset.Name, expandedPattern) {
				// regex check
			}
			matchedAsset, _ := github.MatchAsset(&github.Release{TagName: res.Release.TagName, Assets: []github.Asset{asset}}, m.Repo, m.Pattern)
			if matchedAsset != nil {
				status = g.UI.Green("[MATCH]")
				matchCount++
			} else {
				status = g.UI.Dim("[     ]")
			}
		}
		isPackage := github.IsPackage(asset.Name)
		archiveNote := ""
		if isPackage {
			archiveNote = g.UI.Yellow(" (package format, disallowed)")
		} else if github.IsArchive(asset.Name) {
			archiveNote = g.UI.Dim(" (archive)")
		}

		fmt.Fprintf(g.UI.Out, "%s %-45s %8.2f MB%s\n",
			status,
			asset.Name,
			float64(asset.Size)/(1024*1024),
			archiveNote,
		)
	}

	if m.Pattern != "" {
		fmt.Fprintf(g.UI.Out, "\nPattern matched %d asset(s).\n", matchCount)
		switch matchCount {
		case 1:
			fmt.Fprintln(g.UI.Out, g.UI.Green("✓ Exactly 1 asset matched. Ready for config!"))
		case 0:
			fmt.Fprintln(g.UI.Out, g.UI.Red("✗ 0 assets matched. Tighten or fix pattern."))
		default:
			fmt.Fprintln(g.UI.Out, g.UI.Yellow("✗ Multiple assets matched. Specify a more specific regex."))
		}
	}

	return nil
}

// AddCmd: appends a repo to config
type AddCmd struct {
	Repo    string `arg:"" help:"GitHub repository (owner/repo)"`
	Name    string `help:"App name (default: repository name)"`
	Pattern string `help:"Asset regex pattern"`
}

func (a *AddCmd) Run(g *Globals) error {
	ctx := context.Background()
	parts := strings.Split(a.Repo, "/")
	if len(parts) != 2 {
		return fmt.Errorf("invalid repository %q (expected owner/repo)", a.Repo)
	}

	appName := a.Name
	if appName == "" {
		appName = parts[1]
	}

	cfgPath := g.Config
	if cfgPath == "" {
		cfgPath = config.DefaultConfigPath()
	}
	cfgPath = config.ExpandPath(cfgPath)

	client := getGitHubClient(os.Getenv("GITHUB_TOKEN"), "GITHUB_TOKEN")
	res, err := client.FetchRelease(ctx, a.Repo, "", false, "")
	if err != nil {
		return fmt.Errorf("failed to fetch repository release: %w", err)
	}

	pattern := a.Pattern
	if pattern == "" {
		// Try finding a suitable Linux binary or archive asset
		for _, asset := range res.Release.Assets {
			if !github.IsPackage(asset.Name) && strings.Contains(strings.ToLower(asset.Name), "linux") {
				pattern = fmt.Sprintf("^%s$", asset.Name)
				break
			}
		}
	}
	if pattern == "" {
		return errors.New("could not auto-detect a raw Linux binary asset; please provide --pattern")
	}

	expandedPath := config.ExpandPath(cfgPath)

	cfg, err := config.LoadFile(expandedPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("failed to load config %s: %w", expandedPath, err)
		}
		cfg = config.DefaultConfig()
	}

	cfg.Apps = append(cfg.Apps, config.AppConfig{
		Name:         appName,
		Repo:         a.Repo,
		AssetPattern: pattern,
	})

	if err := cfg.Validate(); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(expandedPath), 0o755); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	f, err := os.OpenFile(expandedPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("failed writing config to %s: %w", expandedPath, err)
	}
	if err := cfg.Dump(f); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("failed closing config %s: %w", expandedPath, err)
	}

	fmt.Fprintf(g.UI.Out, "Added %s to %s with asset_pattern %q\n", appName, expandedPath, pattern)
	return nil
}

// ImportStewCmd imports packages from stew's lockfile
type ImportStewCmd struct {
	StewFile string `help:"Path to Stewfile.lock.json (default: searches ~/.local/share/stew or ~/.config/stew)" short:"s"`
	Write    bool   `help:"Write generated config to config file and import installed state" short:"w"`
}

func (i *ImportStewCmd) Run(g *Globals) error {
	lockPath, stewBinPath, err := config.FindStewLockFile(i.StewFile)
	if err != nil {
		return fmt.Errorf("failed to locate stew lockfile: %w", err)
	}

	cfgPath := g.Config
	if cfgPath == "" {
		cfgPath = config.DefaultConfigPath()
	}
	cfgPath = config.ExpandPath(cfgPath)

	cfg, installedMeta, err := config.GenerateFromStew(lockPath, stewBinPath)
	if err != nil {
		return err
	}

	if !i.Write {
		fmt.Fprintf(g.UI.Out, "# Generated ghup configuration from %s\n", lockPath)
		fmt.Fprintf(g.UI.Out, "# Use --write / -w to write this configuration to %s\n\n", cfgPath)
		return cfg.Dump(g.UI.Out)
	}

	// Create config directory if needed
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0755); err != nil {
		return fmt.Errorf("failed creating config directory: %w", err)
	}

	f, err := os.OpenFile(cfgPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("failed writing config to %s: %w", cfgPath, err)
	}
	if err := cfg.Dump(f); err != nil {
		_ = f.Close()
		return err
	}
	_ = f.Close()

	// Also record current installed state in state.json
	statePath := config.ExpandPath(cfg.Defaults.StateFile)
	st, err := state.Load(statePath)
	if err != nil {
		return err
	}

	for appName, meta := range installedMeta {
		st.SetInstalled(appName, state.InstalledInfo{
			Tag:           meta.Tag,
			AssetName:     meta.AssetName,
			AssetSHA256:   meta.AssetSHA256,
			InstalledPath: meta.InstalledPath,
			InstalledAt:   meta.InstalledAt,
		})
	}

	if err := st.Save(); err != nil {
		return fmt.Errorf("failed to save imported state: %w", err)
	}

	fmt.Fprintf(g.UI.Out, "%s Imported %d packages from %s into %s and state %s\n",
		g.UI.Green("✓"), len(cfg.Apps), lockPath, cfgPath, statePath)
	return nil
}

func main() {
	var cli CLI
	ctx := kong.Parse(&cli,
		kong.Name("ghup"),
		kong.Description("GitHub Releases raw binary updater for Linux"),
		kong.UsageOnError(),
	)

	ui := NewUI(cli.NoColor, cli.Verbose)
	globals := Globals{
		Config:  cli.Config,
		Verbose: cli.Verbose,
		NoColor: cli.NoColor,
		UI:      ui,
		Model:   ctx.Model,
	}

	err := ctx.Run(&globals)
	if err != nil {
		var cfgErr ConfigError
		if errors.As(err, &cfgErr) {
			fmt.Fprintf(os.Stderr, "%s: %v\n", ui.Red("configuration error"), cfgErr)
			os.Exit(2)
		}

		fmt.Fprintf(os.Stderr, "%s: %v\n", ui.Red("error"), err)
		os.Exit(1)
	}
}
