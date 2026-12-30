# Distribution & Packaging Contract

`beads-lease` ships as a standalone, static (`CGO_ENABLED=0`) Go binary for macOS and Linux (`amd64` and `arm64`) plus standard Go module installation. It does **not** expose an MCP server and therefore ships no `server.json`.

## Distribution Channels

| Channel | Artifact / Install Command | Notes |
| --- | --- | --- |
| GitHub Releases | `beads-lease-{linux,darwin}-{amd64,arm64}.tar.gz` + `SHA256SUMS` | Built by `make cross` inside `.github/workflows/release.yml`. |
| Go Module Proxy | `go install github.com/andrew-bierman/beads-lease@latest` | Embeds tag version automatically via `runtime/debug.ReadBuildInfo()` (`internal/cmd/root.go`). |
| Source Clone | `make install-dev` | Builds `./beads-lease` with `git describe` ldflags and symlinks it to `~/.local/bin/beads-lease-dev`, leaving an installed release alone. |

## Release Automation Pipeline

1. **Tagging (`.github/workflows/version.yml`):** Merges to `main` containing fix/feature commits are automatically tagged `vX.Y.Z` once `.github/workflows/ci.yml` passes (docs/test/CI-only merges do not trigger a tag). Never hand-edit version strings in source.
2. **Archive Build & Publish (`.github/workflows/release.yml`):** Dispatched on a `v*` tag (`workflow_dispatch`, also invokable manually via `gh workflow run release.yml --ref vX.Y.Z`).
   - Runs `make cross` with `CGO_ENABLED=0` and `-ldflags "-X github.com/andrew-bierman/beads-lease/internal/cmd.version=$(VERSION)"`.
   - Extracts `dist/beads-lease-linux-amd64.tar.gz` and asserts `beads-lease-linux-amd64 version --json | jq -r .version == $GITHUB_REF_NAME`.
   - Uploads all four `.tar.gz` archives and `dist/SHA256SUMS` to the GitHub Release via `gh release create --verify-tag`.

## Archive Contents Contract

Each release tarball produced by `Makefile` (`cross` target) contains a single top-level binary named for its platform:

| Tarball | Contained Entry | Build Flags |
| --- | --- | --- |
| `beads-lease-linux-amd64.tar.gz` | `beads-lease-linux-amd64` | `CGO_ENABLED=0 GOOS=linux GOARCH=amd64` |
| `beads-lease-linux-arm64.tar.gz` | `beads-lease-linux-arm64` | `CGO_ENABLED=0 GOOS=linux GOARCH=arm64` |
| `beads-lease-darwin-amd64.tar.gz` | `beads-lease-darwin-amd64` | `CGO_ENABLED=0 GOOS=darwin GOARCH=amd64` |
| `beads-lease-darwin-arm64.tar.gz` | `beads-lease-darwin-arm64` | `CGO_ENABLED=0 GOOS=darwin GOARCH=arm64` |

`SHA256SUMS` contains SHA-256 digests (`shasum -a 256`) for all four `.tar.gz` archives.

## Packaging & Release Verification Checklist

Before approving a release candidate or manually dispatching `release.yml`:

- [ ] `go vet ./...` and `go test -race ./...` pass on the candidate commit.
- [ ] `make cross` builds all four static binaries cleanly with zero CGO linkage (`file dist/...` or `ldd`/`otool -L` confirms static/system-only linkage).
- [ ] Every tarball lists exactly one executable binary (`tar -tzf dist/beads-lease-<os>-<arch>.tar.gz`) and `shasum -a 256 -c dist/SHA256SUMS` succeeds.
- [ ] Extracted binary reports the expected tag and JSON contract version:
  ```sh
  ./beads-lease version --json
  # {"api_version":1,"name":"beads-lease","version":"vX.Y.Z"}
  ```
- [ ] `beads-lease doctor --json` exits `0` with valid JSON when pointed at a healthy hub wrapper (and `skip` cleanly when unconfigured).
- [ ] For shared-hub registration changes, `BEADS_LEASE_TEST_REAL_HUB=1 go test -run '^TestSharedHubFirstRegistration$' -count=1 -v .` passes against qualified `bd` (`1.3.4`, build `7ef2fd05e`) and Dolt (`2.7.6`), and the candidate SHA + versions are recorded with release notes.
- [ ] No untracked build artifacts (`dist/`, `./beads-lease`) are committed to git.
