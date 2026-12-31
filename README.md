# quadwatch

<p align="center"><strong>Find container image updates in Quadlet files.</strong></p>

<p align="center">
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/go-1.26.12%2B-00ADD8.svg" alt="Go 1.26.12+" /></a>
  <img src="https://img.shields.io/badge/quadlet-container%20images-blue.svg" alt="Quadlet container images" />
  <img src="https://img.shields.io/badge/output-json%20%7C%20csv%20%7C%20table-555.svg" alt="JSON, CSV, and table output" />
</p>

Small Go CLI for finding container images in Quadlet files and checking registry tags for newer compatible versions.

<code>quadwatch</code> recursively scans Quadlet files, extracts registry image references, lists remote tags, and reports the newest compatible tag using conservative prefix/suffix matching.

## Why use quadwatch

- Quadlet-aware scanning: reads `*.container`, `*.image`, and `*.volume` files.
- Registry lookup: checks public registries with a 30-second request timeout and uses Docker credential auth through the default Docker keychain.
- Automation-friendly output: supports `json`, `csv`, and human-readable `table` formats.
- Update-only by default: `fetch` reports only images with available updates unless `--all` is used.
- Colorized human output: table output and `--progress` statuses use terminal colors by default.
- Progress reporting: `--progress` shows lookup status on stderr while keeping machine-readable output on stdout.
- Conservative tag matching: compares version-like tags with the same prefix and suffix shape.
- Supports prefixed tags: handles tags such as `release-4.0.16.2944`, `v2.7.0`, and `1.2.3-alpine`.
- Optional digest handling: checks digest-pinned images and resolves the top-level digest for newer tags when requested.
- Safe file updates: replaces image tags, optionally pins updated images, and preserves unrelated Quadlet text.

## Quick Start

### 1. Install

```bash
curl -fsSL https://github.com/pgilad/quadwatch/releases/latest/download/install.sh | sh
```

Or build and install from the source checkout.

```fish
mise run install
```

Both methods install to `~/.local/bin` by default. If that directory is missing from your `PATH`, add it in fish.

```fish
fish_add_path ~/.local/bin
```

### 2. List images

```bash
quadwatch images --format table /path/to/quadlets
```

### 3. Fetch available updates

```bash
quadwatch fetch --format csv /path/to/quadlets
```

### 4. Show all images and lookup progress

```bash
quadwatch fetch --all --progress --format table /path/to/quadlets
```

To check digest-pinned images and report the top-level digest for each newer tag:

```bash
quadwatch fetch --check-digest-pinned --resolve-digests --format table /path/to/quadlets
```

### 5. Update or pin Quadlet images

Replace current tags with the newest compatible tags:

```bash
quadwatch update /path/to/quadlets
```

Update tags and pin the updated images to their top-level digests:

```bash
quadwatch update --pin /path/to/quadlets
```

To make all `update` commands pin updated images, add this top-level setting to `quadwatch.yaml`:

```yaml
always_pin: true
```

Pin each unpinned image at its current tag:

```bash
quadwatch pin /path/to/quadlets
```

Add `--dry-run` to either write command to show all planned edits without changing files.

By default, `fetch`, `update`, and `pin` report failed image lookups and continue with successful results. Use `--break-on-error` to fail if a lookup fails. For `update` and `pin`, this option also fails on unsafe image sources. The commands finish these checks before they change any files.

## Commands

| Command | Purpose |
|---|---|
| `images PATH` | List detected images and current tags |
| `fetch PATH` | List images with newer compatible remote tags |
| `update PATH` | Replace image tags with newer compatible tags |
| `update --pin PATH` | Replace tags and pin updated images to their top-level digests |
| `pin PATH` | Pin unpinned images to the digest of their current tag |
| `self-update` | Check the latest GitHub release and update the installed binary |
| `uninstall` | Remove the current `quadwatch` binary |
| `version` | Print the current version |
| `help` | Print usage |

Common options:

- `--format json|csv|table`
- `--color auto|always|never`: colorize human-readable table/progress output (default `auto`)
- `--all` for `fetch`: show all images, including those without updates
- `--break-on-error` for `fetch`, `update`, and `pin` fails on image lookup errors. For `update` and `pin`, it also fails on unsafe image sources before any file changes.
- `--check-digest-pinned` for `fetch`: check tagged digest-pinned images for newer compatible tags
- `--config PATH` for `fetch`: load a YAML config file. If omitted, lookup uses `./quadwatch.yaml`, then `$XDG_CONFIG_HOME/quadwatch/config.yaml` (typically `~/.config/quadwatch/config.yaml`).
- `--config PATH` for `update`: use the same configuration as `fetch`.
- `--dry-run` for `update` and `pin`: show planned edits without writing files.
- `--pin` for `update`: update the tag and top-level digest together.
- `--progress` for `fetch`: show remote lookup progress on stderr
- `--resolve-digests` for `fetch`: resolve the top-level registry digest for each newer tag

## Quadlet scanning

`images` and `fetch` recursively scan `PATH` for:

- `*.container`
- `*.image`
- `*.volume`

The scanner extracts image references from:

- `[Container] Image=`
- `[Image] Image=`
- `[Volume] Image=`

`update` and `pin` require a registry in the image name, for example `docker.io/library/postgres:16`. They warn and skip short names and `docker-daemon:` images. Podman can resolve a short name to a different registry from the Docker Hub default that Quadwatch uses for read commands.

Quadwatch warns and skips a unit if a matching `.conf` drop-in in the scan tree assigns `Image=`. It checks unit, template, instance, dash-prefix, and type drop-ins. For a single-file scan, it checks the directories next to the file. Include all related Quadlet source directories under the scan path when they contain overrides.

`update` and `pin` warn and skip symbolic links. With `--break-on-error`, a symbolic link stops the batch before any files change. The commands preserve comments, spacing, supported transport prefixes, the final newline, file ownership, and permission bits. Quadwatch locks each affected directory against other Quadwatch writers. It checks the batch before it replaces any files and rechecks each file just before it renames a temporary file over it.

The parser intentionally mirrors the subset used by Renovate's Quadlet manager:

- Skips local/non-registry transports like `dir:`, `oci:`, `docker-archive:`, `oci-archive:`, `containers-storage:`, and `sif:`.
- Skips local `.image` and `.build` unit references in `[Container]` and `[Volume]`. It scans the registry reference in the referenced `.image` file when that file is under `PATH`.
- Strips `docker://` and `docker-daemon:` prefixes.
- Applies Docker-style defaults for lookups. `images` and `fetch` default to `docker.io` when a registry is missing. All commands default to the `latest` tag when a tag is missing.
- Detects digest-pinned references such as `repo:tag@sha256:...`; `fetch` skips them with `skip_reason=digest-pinned image` by default because the digest, not the tag, controls what runs. Use `--check-digest-pinned` to include tagged pinned images in the compatible-tag search.

## Tag compatibility

Version selection is heuristic. Tags are split into this shape:

```text
<prefix><version><suffix>
```

- `prefix`: any non-numeric prefix, including an empty prefix
- `version`: 1 to 4 dot-separated numeric segments, for example `1`, `1.2`, `1.2.3`, `1.2.3.4`
- `suffix`: anything after the version, including an empty suffix

Examples:

| Tag | Prefix | Version | Suffix |
|---|---|---|---|
| `v2.7.0` | `v` | `2.7.0` | empty |
| `release-4.0.16.2944` | `release-` | `4.0.16.2944` | empty |
| `nightly-1.2.3` | `nightly-` | `1.2.3` | empty |
| `foo_bar_10.5-alpine` | `foo_bar_` | `10.5` | `-alpine` |
| `5.2.3-1` | empty | `5.2.3` | numeric image revision `-1` |
| `2026.04.25.123345` | empty | `2026.04.25.123345` | empty |

Registry candidate tags must keep the same prefix and suffix as the current tag. A trailing numeric suffix is treated as an image-build revision, so numeric revisions are compatible with one another and participate in version ordering; for example, `5.1.4-2` can update to `5.2.3-1`, while neither tag matches `5.2.3-alpine`. GitHub Release lookups additionally treat a single leading `v` as optional and report the result using the current image tag's prefix style.

For current tag `release-4.0.16.2944`, accepted candidates include:

- `release-4.0.17.2952`
- `release-4.1.0.0000`

Ignored candidates include:

- `nightly-4.0.17.2952`
- `4.0.17.2952`
- `release-9831336`

For non-empty prefixes other than `v`, the candidate version must also have the same number of numeric segments as the current version. This avoids treating commit-like tags such as `release-9831336` as newer versions of tags like `release-4.0.16.2944`.

Shorter versions are normally skipped to avoid floating major and minor tags. A new major version may change its release format from `major.minor.patch` to `major.minor`, such as Jellyfin's `10.11.11` to `12.4`. Quadwatch accepts that change only when the new major has no more precise compatible tags. Prefix, flavor suffix, and numeric image revision rules still apply. Shorter tags within the current major, major-only aliases, and shortened custom-prefixed or four-part versions remain excluded.

## Configuration

`fetch` can use a YAML config to source selected image updates from GitHub Releases instead of registry tag listing. This is useful for GHCR repositories with very large tag lists.

Default config lookup order:

1. `./quadwatch.yaml`
2. `$XDG_CONFIG_HOME/quadwatch/config.yaml` (typically `~/.config/quadwatch/config.yaml`)

Use `--config PATH` to load a specific file instead.

```yaml
fetch:
  check_digest_pinned: true
  resolve_digests: true

always_pin: true

github_releases:
  ghcr.io/immich-app/immich-server: immich-app/immich
  ghcr.io/immich-app/immich-machine-learning: immich-app/immich

repositories:
  ghcr.io/we-promise/sure:
    github_release: we-promise/sure
    include_prereleases: true

quadlets:
  sure-db.container:
    same_major: true
```

`same_major: true` limits `fetch` and `update` to newer compatible tags in the current tag's major version. Use the exact Quadlet filename with its extension as the key. The rule applies to each file with that name in the scan, including files in subdirectories. If a container uses an image from a local `.image` unit, use the `.image` filename.

If Sure and Paperless both start with PostgreSQL 18, `quadwatch update --pin` can update Sure to a newer 18.x tag. Paperless can also update to a compatible 19.x tag. The command pins the selected tag in each file to its digest.

The `fetch.check_digest_pinned` and `fetch.resolve_digests` settings have the same effect as the related CLI flags. A CLI flag also enables its option when the config value is omitted or false.

`check_digest_pinned` only changes update discovery. Quadwatch does not edit the Quadlet file. A digest-pinned reference without a tag cannot take part in version comparison and is still skipped as an unsupported tag shape.

`resolve_digests` adds the selected tag's top-level registry digest to the result. This is an image index digest for a multi-platform tag and an image manifest digest for a single-platform tag.

The `fetch.check_digest_pinned` and `fetch.resolve_digests` settings do not enable pinning for `update`. Use an explicit `update --pin` or set the top-level `always_pin: true` option to change digests during an update. The CLI flag enables pinning when `always_pin` is false or omitted. The `pin` command does not search for newer tags.

`update` skips an existing digest-pinned image unless pinning is enabled with `--pin` or `always_pin: true`. When pinning is enabled, it changes the tag and digest together, but only when it finds a newer tag. `pin` skips images that already have a digest. For an untagged image, `pin` adds the explicit `latest` tag before the digest. Failed lookups produce a warning on stderr. The command skips those images, applies successful changes, and exits successfully. With `--break-on-error`, any failed lookup causes an error and prevents all file changes. Configuration, scan, and file write errors still cause the command to fail in either mode.

Keys in `repositories` and `github_releases` use Quadwatch's normalized repository names. Quadwatch normalizes Docker Hub images to `index.docker.io` and adds the `library/` namespace for official images. Use the repository name without the tag.

Examples:

| Quadlet `Image=` value | Config key |
|---|---|
| `postgres:16` | `index.docker.io/library/postgres` |
| `docker.io/library/postgres:16` | `index.docker.io/library/postgres` |
| `ghcr.io/immich-app/immich-server:v2.1.0` | `ghcr.io/immich-app/immich-server` |
| `quay.io/prometheus/prometheus:v3.0.0` | `quay.io/prometheus/prometheus` |

You can run `quadwatch images --format table PATH` to see the exact repository names to use as config keys.

`github_releases` is a shorthand for stable GitHub release lookups. For per-repository options, use `repositories`. Set `include_prereleases: true` to opt a specific normalized repository into prerelease-aware matching for tags such as `v0.7.2-alpha.10` and `v0.7.2-rc.1`. This option applies to both registry tag listing and GitHub release lookups; omit `github_release` to keep using registry tags.

Configured stable GitHub release entries run `gh release view -R <repo> --json tagName -q .tagName` by default. With `same_major: true` or `include_prereleases: true`, Quadwatch uses `gh release list` to check up to 100 releases. It excludes drafts and includes prereleases only when `include_prereleases` is true. The `gh` CLI must be installed and authenticated if the GitHub request requires it.

`update` checks that the selected tag from GitHub Releases is valid and has a manifest in the image registry before it changes a Quadlet file.

GitHub Release lookups normalize an optional leading `v` to match the current image tag. For example, an image at `0.7.3-alpha.1` can use a GitHub release tagged `v0.7.3-alpha.4`; quadwatch reports the image-compatible tag `0.7.3-alpha.4`.

Prerelease matching is opt-in because Docker tag suffixes can also describe image flavors such as `-alpine`; only enable it for repositories where prerelease-style suffixes should be treated as part of the version.

## Output

### Images CSV

```csv
quadlet,image_name,current_tag
/path/app.container,index.docker.io/library/postgres,18.4-trixie
```

### Updates CSV

```csv
quadlet,image_name,current_tag,newest_tag,update,skip_reason,error
/path/sonarr.container,ghcr.io/hotio/sonarr,release-4.0.16.2944,release-4.0.17.2952,true,,
```

Table output uses `STATUS` (`ok`, `update`, `skipped`, or `error`) and `DETAILS` columns for skip reasons or errors. CSV output includes both `skip_reason` and `error` columns.

`fetch` keeps failed lookups in its output and reports a warning on stderr. Lookup failures affect the exit status only when `--break-on-error` is supplied.

With `--resolve-digests`, CSV and table output add a `newest_digest` or `NEWEST DIGEST` column. JSON update objects add `newestDigest` when resolution succeeds.

Non-version-like current tags, such as `latest`, are skipped before any registry/GitHub lookup and reported with `skip_reason=unsupported tag shape` when included with `fetch --all`; they are not treated as lookup errors.

## Install and update

Install the latest release:

```bash
curl -fsSL https://github.com/pgilad/quadwatch/releases/latest/download/install.sh | sh
```

Install a specific release:

```bash
curl -fsSL https://github.com/pgilad/quadwatch/releases/download/2026.05.23-5/install.sh | sh
```

Update or uninstall later:

```bash
quadwatch self-update
quadwatch uninstall
```

The installer verifies the downloaded archive against the SHA-256 digest published in `checksums.txt`. To cryptographically verify that a release and its assets have not changed since publication, use GitHub CLI:

```bash
gh release verify 2026.05.23-5 --repo pgilad/quadwatch
```

To verify that a downloaded archive was produced by this repository's release workflow, download it and verify its build-provenance attestation:

```bash
version=2026.05.23-5
target=linux-amd64
archive="quadwatch-${target}.tar.gz"

gh release download "${version}" --repo pgilad/quadwatch --pattern "${archive}"
gh attestation verify "${archive}" \
  --repo pgilad/quadwatch \
  --signer-workflow pgilad/quadwatch/.github/workflows/release.yaml
```

## Development

```bash
go test ./...
go build -o quadwatch .
```
