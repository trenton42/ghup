# ghup: GitHub Releases Raw Binary Updater for Linux

`ghup` is a lightweight, zero-dependency CLI that keeps bare Linux binaries up to date directly from GitHub Releases, driven by a simple YAML configuration file.

Targeted specifically for desktop and server Linux, including immutable and image-based systems (Fedora Silverblue, Kinoite, Bazzite, Fedora Atomic):
- **Raw binaries & Archive extraction:** Supports raw executable assets as well as archives (`.tar.gz`, `.tgz`, `.zip`, `.tar.bz2`, `.gz`) containing an executable binary. Extracts the target binary without leaving leftover extraction clutter. Does not manage system packages (`.rpm`, `.deb`, Flatpak, AppImage).
- **Non-root & Atomic:** Installs into user-writable directories (defaulting to `~/.local/bin`). Does not touch `/usr` or invoke package managers or `sudo`.
- **Atomic updates & versioned symlinks:** Stores each binary in a versioned directory (`~/.local/state/ghup/versions/<app>/<tag>/`) and atomically swaps a symlink in `install_dir` via `rename()`. Supports instant offline `revert`, configurable version garbage collection (`gc`), and automatic rollback if post-update hooks fail.
- **Two-stage workflow:** Fast, offline-first workflow separating update checking (`ghup refresh` with ETag caching) from installation (`ghup upgrade`).
- **Stew Migration:** Seamless one-step import of existing repositories from `stew` via `ghup import-stew`.

---

## Installation

### Static Binary

Download the latest static binary for your architecture from [Releases](https://github.com/yourusername/ghup/releases). Expand the archive, and move ghup to `~/.local/bin`


Make sure `~/.local/bin` is in your `$PATH`.

### From Source

```bash
git clone https://github.com/trenton42/ghup.git
cd ghup
CGO_ENABLED=0 go build -o ghup ./cmd/ghup
cp ghup ~/.local/bin/
```

---

## Quick Start

1. Create a configuration file at `~/.config/ghup/config.yaml`:

```yaml
defaults:
  install_dir: ~/.local/bin
  token_env: GITHUB_TOKEN
  keep_versions: 3

apps:
  - name: yq
    repo: mikefarah/yq
    asset_pattern: 'yq_linux_{arch}$'
    install_as: yq

  - name: sops
    repo: getsops/sops
    asset_pattern: 'sops-v.*\.linux\.{arch}$'
    install_as: sops
    checksum_pattern: 'checksums\.txt$'
```

2. Check for releases and cache available versions (Stage 1):
```bash
ghup refresh
```

3. View status and pending updates offline:
```bash
ghup status
# or alias
ghup list
```

4. Install updates (Stage 2):
```bash
ghup upgrade
```

Or perform both steps in one command:
```bash
ghup update
```

---

## Commands & Usage

```
Usage: ghup <command> [flags]

GitHub Releases raw binary updater for Linux

Flags:
  -h, --help             Show help
  -c, --config=PATH      Path to config file ($GHUP_CONFIG)
  -v, --verbose          Enable verbose output
      --no-color         Disable colored output ($NO_COLOR)

Commands:
  refresh [<names> ...] [flags]
    Query GitHub and cache available releases (Stage 1)
    Flags:
      --dry-run          Resolve releases without writing cache to state file

  status (list) [<names> ...]
    Show installed and available versions offline (never accesses the network)

  upgrade [<names> ...] [flags]
    Download and install cached updates (Stage 2)
    Flags:
      --dry-run          Print upgrade actions without downloading or running hooks
      --force            Reinstall even if already at the latest version
      --version=TAG      Upgrade a single app to a specific tag (bypasses cache)
      --refresh          Run refresh before upgrading
      --max-age=DUR      With --refresh, only refresh if cache is older than duration

  update [<names> ...] [flags]
    Convenience shortcut: run refresh followed by upgrade.
    Flags:
      --dry-run          Print upgrade actions without modifying files
      --force            Reinstall even if already at the latest version

  revert <name> [<version>] [flags]
    Switch an app's symlink back to a previously cached version on disk (offline)
    Flags:
      -l, --list         List locally cached versions for the app
      --dry-run          Print revert actions without modifying symlinks or running hooks

  gc [<names> ...] [flags]
    Remove old cached app versions beyond keep_versions (always preserves active versions)
    Flags:
      -k, --keep=N       Override number of versions to keep per app (must be >= 1)
      --dry-run          Print versions that would be removed without deleting them

  match <owner/repo> [--pattern REGEX]
    Inspect release assets for a repository and test asset_pattern regexes

  add <owner/repo> [--pattern REGEX] [--name NAME]
    Interactively or automatically detect and append a repository to your configuration

  import-stew [--stew-file PATH] [--write]
    Import installed repositories and versions from stew into ghup config and state

  completion <bash|zsh|fish>
    Generate shell tab completion scripts (bash, zsh, fish)
```

---

## Shell Tab Completions

`ghup` can generate tab completion scripts for `bash`, `zsh`, and `fish` (including dynamic completion of configured app names):

```bash
# Zsh (add to ~/.zshrc):
source <(ghup completion zsh)

# Or save to a directory in your $fpath (e.g. ~/.zsh/completions):
mkdir -p ~/.zsh/completions
ghup completion zsh > ~/.zsh/completions/_ghup

# Bash (add to ~/.bashrc):
source <(ghup completion bash)

# Fish:
ghup completion fish > ~/.config/fish/completions/ghup.fish
```

---

## Configuration Reference

The configuration file is located at `~/.config/ghup/config.yaml` by default. You can override it using `--config` or the `GHUP_CONFIG` environment variable.

Paths support `~` expansion and environment variables like `$HOME` or `${VAR}`.

```yaml
defaults:
  # Where installed binaries will be placed. Must be user-writable.
  install_dir: ~/.local/bin          # default: ~/.local/bin

  # State file storing installed versions and available update cache.
  state_file: ~/.local/state/ghup/state.json # default: ~/.local/state/ghup/state.json

  # Directory where versioned binaries are stored (default: "versions" next to state_file).
  versions_dir: ~/.local/state/ghup/versions

  # Environment variable holding your GitHub Personal Access Token (for higher API rate limits).
  token_env: GITHUB_TOKEN            # default: GITHUB_TOKEN

  # Whether to include prereleases by default.
  prereleases: false                 # default: false

  # Number of cached versions to retain per app (0 disables automatic GC after upgrades).
  keep_versions: 3                   # default: 3

apps:
  - name: sops                       # Unique app identifier (used on CLI)
    repo: getsops/sops               # GitHub repository (owner/repo)
    asset_pattern: '^sops-v{version}\.{os}\.{arch}$' # Go regex matching release asset (required)
    install_as: sops                 # Installed binary name (default: app name)
    binary_name: sops                # Name of binary inside archive if asset is tar.gz/zip (default: install_as)
    install_dir: ~/.local/bin        # Optional per-app override
    verify_elf: true                 # Verify ELF magic and architecture (default: true)
    pin: ""                          # Optional exact release tag to stay on (e.g. "v3.9.0")
    prereleases: false               # Optional per-app prerelease override
    checksum_pattern: 'checksums\.txt$' # Regex matching release checksum file
    pre_update:                      # Shell commands executed prior to replacement
      - echo "Stopping service before updating..."
    post_update:                     # Shell commands executed after replacement
      - echo "Starting service..."
    hook_timeout: 60s                # Timeout for each hook command (default: 60s)
    rollback_on_post_failure: true   # Restore backup if post_update fails (default: false)
```

### Placeholder Expansion

The `asset_pattern` regex supports platform placeholders that expand according to the host architecture:
- `{os}`: Expands to `(?:linux)`.
- `{arch}`: Expands to `(?:amd64|x86_64)` on 64-bit x86 systems, and `(?:arm64|aarch64)` on 64-bit ARM systems.  
- `{version}`: Expands to `(?:[0-9]+\.[0-9]+\.[0-9]+)`.
- `{ext}`: Expands to `(?:\.tar\.gz|\.tgz|\.zip|\.tar\.bz2|\.gz)`.

For example, `tool-{os}-{arch}$` allows one portable config entry to match `tool-linux-amd64` on x86_64 machines and `tool-linux-arm64` on ARM machines.
The matching rule for `ghup` itself is `^ghup_{version}_{os}_{arch}{ext}$`

---

## Migrating from Stew

If you currently use `stew`, `ghup` can automatically read your `~/.config/stew/stew.config.json` and `Stewfile.lock.json` to generate an equivalent `ghup` configuration and import all your currently installed versions:

```bash
# Preview generated configuration:
ghup import-stew

# Import and write to ~/.config/ghup/config.yaml and ~/.local/state/ghup/state.json:
ghup import-stew --write
```

Once imported, `ghup status` will immediately recognize your existing installations, and `ghup refresh` followed by `ghup upgrade` will handle all future updates!

---

## Hooks & Environment Variables

Hooks are executed using `sh -c` in the context of the running user. If any command in `pre_update` fails, the update aborts immediately and the existing binary remains untouched.

The following environment variables are supplied to every hook:

| Variable | Description |
|---|---|
| `GHUP_NAME` | The configured application name |
| `GHUP_REPO` | The GitHub repository (`owner/repo`) |
| `GHUP_OLD_VERSION` | Currently installed version tag (empty on initial install) |
| `GHUP_NEW_VERSION` | Version tag being installed |
| `GHUP_BINARY_PATH` | Full filesystem path to the target binary |
| `GHUP_ASSET` | Release asset filename |

Output from hooks is streamed in real-time with a prefix:
```
[sops pre_update] Stopping service before updating...
[sops post_update] Starting service...
```

If `rollback_on_post_failure: true` is configured and a `post_update` hook exits with a non-zero status, `ghup` automatically rolls back the binary to the `.bak` file and reports the failure.

---

## Fedora Atomic & SELinux Safety

On Fedora Silverblue, Kinoite, Bazzite, and other image-based distributions:
1. `/usr` is read-only. `ghup` operates exclusively in user directories such as `~/.local/bin` and requires no root privileges.
2. Temporary files are created inside the target directory before being atomically renamed over the destination. Because the file is created in the destination directory, it inherits the correct SELinux file label context (`bin_t`).
3. If an SELinux label ever needs resetting manually on your system:
   ```bash
   restorecon -v ~/.local/bin/*
   ```

---

## Automated Scheduling with systemd (User Timers)

To automatically check for updates in the background, you can set up a user-level systemd service and timer.

### 1. Create the systemd service unit

`~/.config/systemd/user/ghup.service`:

```ini
[Unit]
Description=ghup background release refresh
Documentation=https://github.com/yourusername/ghup

[Service]
Type=oneshot
ExecStart=%h/.local/bin/ghup refresh
Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin
```

*(Note: If you also want updates installed automatically on schedule, change `ExecStart` to `%h/.local/bin/ghup update`.)*

### 2. Create the systemd timer unit

`~/.config/systemd/user/ghup.timer`:

```ini
[Unit]
Description=Check for GitHub binary updates daily
Documentation=https://github.com/trenton42/ghup

[Timer]
OnCalendar=daily
Persistent=true
RandomizedDelaySec=1h

[Install]
WantedBy=timers.target
```

### 3. Enable and start the timer

```bash
systemctl --user daemon-reload
systemctl --user enable --now ghup.timer
```

Check status anytime with:
```bash
systemctl --user list-timers ghup.timer
```

---

## Self-Updating `ghup`

`ghup` can update itself using its own configuration:

```yaml
apps:
  - name: ghup
    repo: trenton42/ghup
    asset_pattern: '^ghup_{version}_{os}_{arch}{ext}$'
    install_as: ghup
```
