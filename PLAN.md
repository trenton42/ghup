# Plan: `ghup`, a GitHub Releases binary updater for Linux

## 1. Goal

Build a small CLI that keeps bare Linux binaries up to date from GitHub Releases. It is driven by a simple YAML file. For each tracked repo, the config remembers which release asset to download, what to name the installed binary, and which commands to run before and after an update.

**Raw binaries only.** The release asset must itself be the executable. The tool does not unpack archives (no tar, zip, gz) and does not handle packages.

Non-goals: archive extraction, package management or installation (no `.rpm`, `.deb`, AppImage, Flatpak), dependency resolution, non-GitHub sources, Windows/macOS support.

## 1a. Target platform: Fedora Atomic

The tool runs on an image-based, immutable Fedora variant (Silverblue/Kinoite/Bazzite-style). That drives these rules:

- `/usr` is read-only. The tool must never write there and must never invoke `rpm-ostree`, `dnf`, `flatpak`, `sudo`, or any other package/privilege tooling.
- Default `install_dir` is `~/.local/bin`, owned by the user, so no root is needed. On startup, warn (once, non-fatal) if the install dir is not on `$PATH`.
- An app may override `install_dir` to any directory the user can write to. If it is not writable, fail that app with a clear message before downloading anything. Do not try to escalate.
- Create the temp file in the destination directory so it gets the right SELinux context and the final `rename()` is atomic. Do not shell out to `restorecon`; mention it in the README only as a troubleshooting tip.
- Hooks that manage services use user units (`systemctl --user ...`). Anything needing root is the user's business and outside the tool.
- Ship the tool itself as a static binary (`CGO_ENABLED=0`) so it runs on the host and inside toolbox/distrobox containers alike.

## 2. Suggested stack (override if you have a better reason)

- A current stable Go release, a single static binary (`CGO_ENABLED=0`). Stdlib `net/http`, `crypto/sha256`, `debug/elf` (or just check the magic bytes). No archive libraries.
- YAML: `go.yaml.in/yaml/v4` (v4.0.0 or newer; `go get go.yaml.in/yaml/v4@latest`). This is the official YAML-org-maintained successor to `gopkg.in/yaml.v3`, which was archived in April 2025. Do **not** use `gopkg.in/yaml.v3`. Load the config with strict/unknown-field checking enabled (see the v4 options guide) and surface its structured errors, which include position, in the config error output. Note that v4's classic `Unmarshal`/`Marshal` keep v3 defaults, while `NewLoader`/`NewDumper` use the v4 defaults; use the loader/dumper API and be consistent.
- CLI parsing: **do not use cobra** (or `fang`, which is only a styling wrapper around cobra). Use [`alecthomas/kong`](https://github.com/alecthomas/kong): the CLI is a plain Go struct with tags, subcommands are nested structs with a `Run()` method, and help, flag parsing and validation come for free. Take the latest release.
- Optional polish: Charm libraries (lipgloss for styled tables/output, `log` for logging) are fine for the human-facing output of `status`, `refresh` and `upgrade`, but must not be a requirement. Output must degrade to plain text when stdout is not a TTY or `NO_COLOR` is set. Check the current import paths, since Charm's v2 libraries have moved to `charm.land/...`.
- No GitHub SDK needed. Use the REST API directly.

## 3. Config file

Default location: `~/.config/ghup/config.yaml`. Override with `--config` or `GHUP_CONFIG`.

```yaml
defaults:
  install_dir: ~/.local/bin          # where binaries land (must be user-writable)
  state_file: ~/.local/state/ghup/state.json
  token_env: GITHUB_TOKEN            # optional; raises API rate limit, needed for private repos
  prereleases: false
  keep_backup: true                  # keep previous binary as <name>.bak

apps:
  - name: sops                       # unique key; used on the CLI
    repo: getsops/sops               # owner/repo
    asset_pattern: 'sops-v.*\.linux\.amd64$'   # regex, required; must match a raw binary asset
    install_as: sops                 # installed filename; default = `name` (NOT the asset filename)
    install_dir: ~/.local/bin        # optional per-app override
    verify_elf: true                 # optional, default true; false allows scripts/non-ELF files
    pin: ""                          # optional: exact tag to stay on (e.g. "14.1.0")
    checksum_pattern: 'sha256'       # optional: regex for a checksum asset
    pre_update:
      - systemctl --user stop myservice
    post_update:
      - systemctl --user start myservice
    hook_timeout: 60s                # optional, default 60s
    rollback_on_post_failure: true   # optional, default false
```

Rules:
- Unknown keys are an error (strict parse) so typos get caught.
- `asset_pattern` is a Go regex matched against asset filenames. Support the placeholders `{os}` (`linux`) and `{arch}` (`amd64`, `arm64`, with aliases `x86_64`, `aarch64`) expanded into an alternation, so one config can be portable across machines. Example: `tool-{os}-{arch}$`.
- Asset names usually carry a version or platform suffix, so the installed filename comes from `install_as`, defaulting to the app `name`. Release asset names are never used as the installed name.
- If the pattern matches 0 assets, fail with an error that lists all asset names in that release. If it matches more than 1, fail and list the matches. Never guess.
- `~` and `$ENV` expand in paths.
- Validate at load: duplicate names, bad regex, missing `repo`, bad `owner/repo` format.

## 4. State file (installed state + available-updates cache)

JSON, written atomically (temp file + rename). It has two sections per app, both owned by the tool, never by the config:

- `installed`: tag, asset name, asset SHA-256, installed path, installed-at timestamp. This is how "up to date" is decided.
- `available`: written by `refresh`. Holds the latest resolved release tag, the chosen asset (name, API download URL, size), the checksum asset URL if any, the release published-at date, the release notes URL, and a `refreshed_at` timestamp. If the pattern failed to match for that app, store the error text here instead so `status` can show it.

`status` and `upgrade` read from this cache and never need the network to decide what is pending. An app is "upgradable" when `available.tag != installed.tag`. After a successful upgrade, clear that app's `available` entry or mark it current.

Cache invalidation: `refresh` rewrites `available` for every app it processes. If an app's config changes (repo, pattern, pin, prereleases), its cached entry is discarded on the next load, since a stale match would be wrong. Store a hash of the relevant config fields with each entry to detect this.

## 5. CLI

| Command | Behavior |
|---|---|
| `ghup refresh [name...]` | **Stage 1.** Query GitHub, resolve the release and asset for each app, and write the results to the `available` cache. Downloads no binaries and runs no hooks. Does not touch installed binaries. |
| `ghup status [name...]` | Offline. Show installed vs available (from cache) for each app, how old the cache is, and any per-app match errors. Exit 0 always. Alias: `list`. |
| `ghup upgrade [name...]` | **Stage 2.** Download and install every app marked upgradable in the cache (or just the named ones). Flags: `--dry-run`, `--force` (reinstall even if current), `--version TAG` (single app; resolves live and bypasses the cache), `--refresh` (run stage 1 first), `--max-age DUR` (with `--refresh`, only refresh if cache is older than this). |
| `ghup update [name...]` | Convenience: `refresh` then `upgrade`. |
| `ghup match <owner/repo> [--pattern REGEX]` | Helper: print the latest release's assets and which ones a pattern would match. For writing configs. |
| `ghup add <owner/repo>` | Optional nicety: run an interactive flow that picks an asset and appends an entry to the config. Lowest priority. |

Global flags: `--config`, `--verbose`, `--no-color`. Exit codes: 0 success or nothing to do, 1 one or more apps failed, 2 config error.

One app failing must not stop the others. Report a summary at the end.

## 6. Two-stage flow (per app)

### Stage 1: refresh (`ghup refresh`)

1. Resolve release: `pin` → `GET /repos/{repo}/releases/tags/{pin}`; otherwise latest stable via `/releases/latest`, or newest from `/releases` when `prereleases: true`. Skip drafts.
2. Select the asset via `asset_pattern` (section 3 rules). Also locate the checksum asset if `checksum_pattern` is set.
3. Write the result to the `available` cache (section 4). On a match failure or API error, record the error for that app and continue with the others.
4. Use conditional requests (`If-None-Match` with the stored ETag) so unchanged repos cost no rate limit.

Compare tags as strings; do not require semver.

### Stage 2: upgrade (`ghup upgrade`)

Start from the cache. For each upgradable app (or `--force`), run steps 4-11 below using the cached asset URL. If the cache has no entry for a named app, say "run `ghup refresh` first" (or do it automatically with `--refresh`). If the download URL 404s because the release was edited or deleted, fail that app with a message to refresh again.

4. Download to a temp file in the **same directory as the target** (guarantees atomic rename on one filesystem). Stream to disk, show progress only when stdout is a TTY, and use the asset API URL with `Accept: application/octet-stream` so private repos work.
5. Verify the checksum if `checksum_pattern` is set: download the matching asset, parse `sha256sum` format, and compare. Mismatch means abort and delete the temp file. If not configured, record the computed SHA-256 in state anyway.
6. Sanity-check that the download really is a raw binary. With `verify_elf` (default true) require the ELF magic bytes (`\x7fELF`) and ideally a matching architecture. If the file is an archive or anything else, fail with a message like "asset X is not a raw binary; tighten asset_pattern". Never attempt to unpack it. Also fail early at refresh time if the matched asset name ends in a known archive/package extension (`.tar.gz`, `.tgz`, `.zip`, `.gz`, `.xz`, `.rpm`, `.deb`, `.AppImage`).
7. `chmod 0755` the new binary.
8. Run `pre_update` hooks. A non-zero exit aborts this app's update with the existing binary untouched.
9. Back up the current binary to `<target>.bak` if `keep_backup` is true, then `rename()` the new file over the target. A running binary can be replaced this way on Linux. Do not write in place.
10. Run `post_update` hooks. On failure, log it, and if `rollback_on_post_failure` is true, restore the `.bak` and mark the app failed. If false, keep the new binary and mark the app failed.
11. Update state only after the swap succeeds.

Dry-run performs steps 1-3 and prints what it would do, including hooks. It downloads nothing and runs no hooks.

## 7. Hooks

- Each entry is a shell string run via `sh -c`, in order, stopping on first failure.
- Environment passed to hooks: `GHUP_NAME`, `GHUP_REPO`, `GHUP_OLD_VERSION` (empty on first install), `GHUP_NEW_VERSION`, `GHUP_BINARY_PATH`, `GHUP_ASSET`.
- Stdout/stderr stream through with a prefix (`[ripgrep pre_update]`). Enforce `hook_timeout`, killing the process group.
- Hooks are only run for apps that are actually being updated.
- Hooks run with the invoking user's privileges. The tool never invokes sudo or any package manager itself.

## 8. Error handling and safety

- Never leave a half-written binary at the target path. Every failure path cleans up temp files.
- Handle GitHub rate limiting (403/429 with `X-RateLimit-Remaining: 0`) with a clear message that suggests setting a token.
- Retry transient network errors up to 3 times with backoff. Do not retry 4xx other than 429.
- Use an HTTP client timeout and a User-Agent header (`ghup/<version>`).
- Never print the token. Redact it in verbose logs.
- Prevent concurrent runs with a lock file next to the state file (`flock`).
- Refuse to `upgrade` an app if its `install_dir` is not writable, with a message that says so before any download. Never escalate privileges.

## 9. Project layout

```
cmd/ghup/main.go
internal/config/      load, validate, expand
internal/github/      release + asset client
internal/install/     download, verify (checksum + ELF), atomic swap
internal/hooks/       hook runner
internal/state/       state file
README.md             quick start, full config reference, hook env vars
config.example.yaml
```

## 10. Testing

- Unit tests: config validation, placeholder expansion, pattern match (0/1/many), checksum parsing, ELF check (accepts an ELF, rejects a tarball/HTML/empty file), archive-extension rejection at refresh, state round-trip.
- Integration tests against an `httptest` server that mimics the GitHub releases API. Cover: fresh install, up to date, new version, pin, prerelease, hook failure aborting, post-hook rollback, checksum mismatch.
- Manual smoke test against two real repos that publish raw binaries alongside other artifacts (e.g. getsops/sops, mikefarah/yq), including one where the pattern must pick the right asset out of many, and one with a `.sha256`/checksums asset.

## 11. Milestones

1. Config loader + state (installed + available cache) + `status`.
2. GitHub client + `refresh` (with ETag caching) + `match`.
3. Download, verify, atomic install, `upgrade` without hooks.
4. Hooks, backup/rollback, checksum verification.
5. Dry-run, lock file, rate-limit handling, retries.
6. README, example config, CI (build + test), release workflow producing a `linux-amd64` and `linux-arm64` binary. The tool should be able to update itself via its own config.

## 12. Acceptance criteria

- A 6-line config entry is enough to install and update a typical single-binary repo.
- Multi-artifact releases pick the right asset deterministically, or fail with a clear list.
- Renaming via `install_as` works (e.g. `sops-v3.9.0.linux.amd64` installs as `sops`).
- A pattern that matches an archive or package asset is rejected with a clear message, and nothing is installed.
- Nothing is ever written outside the configured install dir, state file and lock file, and no package manager or sudo is invoked.
- A failing `pre_update` leaves the old binary byte-identical.
- `refresh` followed by `status` (offline) shows exactly which apps have updates, without any further network access.
- `upgrade` only downloads apps that `refresh` marked upgradable; it never silently re-resolves releases (except with `--refresh` or `--version`).
- Running `update` twice in a row is a no-op the second time.
- Editing an app's `asset_pattern` invalidates only that app's cached entry.
- `--dry-run` makes no filesystem changes outside reading config/state (and `refresh --dry-run` does not write the cache).

## 13. Open decisions the builder should flag, not silently choose

- Whether `add` ships in v1 (default: only if time allows).
- Scheduling: leave to cron/systemd timers, but include sample **user** units (`~/.config/systemd/user/ghup.service` and `ghup.timer`) in the README, running `ghup refresh` on a timer. Whether the timer also runs `upgrade` automatically is left to the user.
