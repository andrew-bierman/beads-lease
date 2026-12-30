# Contributing to beads-lease

Thank you for contributing to `beads-lease`. This repository is a small, zero-CGO Go CLI with strict exit-code, JSON envelope, and lease-fencing contracts.

## Prerequisites

- **Go 1.27+** (pinned in `go.mod` and `mise.toml`; `mise install` installs the exact toolchain)
- Optional for live shared-hub integration proofs:
  - Native `bd` (1.3.4, build `7ef2fd05e`) and `dolt` (2.7.6) on `PATH`
  - Stock `agent-coordination/bin/coord` wrapper (override with `BEADS_LEASE_TEST_COORD`)

## Local Development

```sh
make build        # builds ./beads-lease with version ldflags
make vet          # go vet ./...
make test         # go test ./...
make install-dev  # symlinks ./beads-lease to ~/.local/bin/beads-lease-dev
```

Keep temporary files out of `/tmp` when running local experiments or heavy suites by pointing `TMPDIR` at a workspace cache directory (for example, `TMPDIR=~/.cache/beads-lease/tmp`).

## Test Suites

The repository separates fast deterministic unit/sandbox tests from opt-in real-hub proofs:

1. **Unit & CLI contract suite (default CI gate):**
   ```sh
   go test -race ./...
   ```
   - `main_test.go`, `lifecycle_test.go`, `registration_test.go`, `release_failure_test.go`, `run_process_group_test.go` exercise the compiled CLI entrypoint (`cmd.Execute`), exit codes (`0`/`1`/`2`/`64`/`130`), `--json` envelopes, process-group cleanup, and failure recovery using isolated fake `coord` wrappers.
   - `internal/cliutil/*_test.go`, `internal/config/*_test.go`, `internal/cmd/dry_run_test.go`, `internal/hub/wait_deadline_test.go`, and `internal/lease/*_test.go` cover edge cases, config trust boundaries, and wait-deadline handling.

2. **Opt-in real shared-hub registration test:**
   ```sh
   BEADS_LEASE_TEST_REAL_HUB=1 go test -run '^TestSharedHubFirstRegistration$' -count=1 -v .
   ```
   Runs `registration_integration_test.go` against a throwaway loopback Dolt server and never touches your live coordination hub. Use distinct `BEADS_ACTOR` values when testing contention or reclaim manually against a throwaway hub.

3. **Cross-platform pure-Go verification:**
   ```sh
   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build .
   CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build .
   ```

## Contract & Compatibility Rules

- **JSON envelope stability:** `api_version` in `internal/cmd/doctor.go` (currently `1`) governs `version --json`, `doctor --json`, `list --json`, `status --json`, and write envelopes (`acquire`, `release`, `heartbeat`). Any breaking schema or exit-code change requires updating [`docs/json-contract.md`](docs/json-contract.md) and bumping `api_version`.
- **No silent local state:** Never persist lease state outside the Beads hub.
- **No untrusted project execution keys:** Keep `projectAllowed` in `internal/config/config.go` restricted to display/policy keys; never allow project configs to set `coordPath`, `actorEnv`, or `lowPriority*`.
- **Preserve legacy compatibility** while `legacySurface` is enabled (`--status`, `--release`, bare-resource acquire, `BEADLE_*` / `FLEET_LEASE_COORD` fallbacks).

## Commit & Pull Request Conventions

- Start commit subjects with a [Gitmoji](https://gitmoji.dev) followed by an imperative summary (for example, `🐛 Clean up the worker process group on lease loss and signals`).
- Keep commits small and logically focused.
- Do **not** manually edit version numbers or push `v*` tags: merges to `main` containing fixes or features are tagged automatically by `.github/workflows/version.yml` after CI passes (see `AGENTS.md`).
- Before opening a PR, confirm:
  - `gofmt -l .` produces no output
  - `go vet ./...` and `go test -race ./...` pass
  - Any CLI flag, exit code, or JSON contract change is covered by tests and reflected in `README.md` or `docs/json-contract.md`.
