# beads-lease

[![ci](https://github.com/andrew-bierman/beads-lease/actions/workflows/ci.yml/badge.svg)](https://github.com/andrew-bierman/beads-lease/actions/workflows/ci.yml)

Leases for shared resources when several agents or machines might grab the same thing at once: a deploy slot, a quiet CPU window for benchmarks, a GPU. One Go binary, same CLI on macOS and Linux.

Claims live in [Beads](https://github.com/gastownhall/beads) on your coordination hub, which handles atomic acquire, heartbeat, and lease expiry. Expiry alone does not free a claim: after a reclaim grace window, `beads-lease acquire` runs a scoped `bd reclaim` for that task and claims it. The hub does not run a background reaper, so a supervisor may also run `bd reclaim --older-than <window>` on a timer to revert stale claims proactively. beads-lease keeps no state of its own. On Linux, [leasehold](https://github.com/chalkworth/leasehold) can sit underneath for queueing and capacity limits; on macOS the claims are the whole system.

## Install

Download a binary for macOS or Linux (amd64/arm64) from the [latest release](https://github.com/andrew-bierman/beads-lease/releases/latest) and check it against `SHA256SUMS`.

Or build it:

```sh
go install github.com/andrew-bierman/beads-lease@latest
# or, from a clone (Go 1.27+; mise.toml included), as beads-lease-dev
make install-dev
```

## Try it

```sh
export BEADS_ACTOR=your-name
beads-lease acquire deploy-slot -t 15m -m "release 1.2"
beads-lease status deploy-slot
beads-lease release deploy-slot -m done

# Claim, run, heartbeat while it runs, release on exit. Fails fast if the slot is busy.
beads-lease run deploy-slot -- ./deploy.sh
```

## Usage

```sh
export BEADS_ACTOR=your-name                      # unique per agent+machine

beads-lease acquire cpu-quiet-window -t 15m -m "exp-001 measurement"
beads-lease acquire cpu-quiet-window -t 15m -m "exp-001" --dry-run --json
beads-lease acquire deploy-slot -w 2m             # wait up to 2m for the lease
beads-lease status cpu-quiet-window               # check one resource
beads-lease heartbeat cpu-quiet-window            # extend expiry
beads-lease heartbeat cpu-quiet-window --dry-run  # preview without hub write
beads-lease release cpu-quiet-window -m done
beads-lease release cpu-quiet-window --dry-run    # preview release check

# Guarded command: claim, run, heartbeat while it lives, release on exit.
# A busy resource fails without starting the command.
beads-lease run resource-bench -- pytest -n auto

beads-lease status                                # every lease in the hub
beads-lease --json list                           # one JSON envelope
beads-lease version [--json]                      # --json: {name, version, api_version}
beads-lease doctor [--json]                       # read-only health checks
beads-lease config path                           # user and project config paths
beads-lease config show [--json|--global|--project]
```

### Environment

- `BEADS_ACTOR` sets the claiming identity. When unset, `beads-lease` defaults to `lease-<short hostname>`, so a single-agent machine works without setup. Multiple agents on one machine must set distinct `BEADS_ACTOR` values and never reuse another agent's identity.
- `BEADS_LEASE_COORD` overrides the coordination hub wrapper path; see [isolated hub and identity selection](docs/shared-hub.md#isolated-hub-and-identity-selection) for the default and legacy variable precedence.
- `BEADS_LEASE_CONFIG` points to a single config file and disables project-level config layering.

### Semantics

- Resource IDs use `resource:<name>` and map to hub tasks titled `Resource lease: <name>`.
- A positive `--wait` sets one deadline across lookup, registration, polling every 5s, sync about every 30s, the claim, and best-effort follow-up calls. Omitting `--wait` or setting it to `0` makes one immediate attempt without an acquisition deadline. With `acquire --dry-run`, `--wait` is validated and one read-only lookup runs without a deadline.
- `run` heartbeats while the command runs and retries a failed heartbeat until the lease expires. It stops the command if the lease expires unrenewed or the hub reports it lost, and propagates the command's exit code. It exits `130` when the command dies from `SIGINT`/`SIGTERM` or is interrupted before it starts, and `128+N` when another signal N kills the command.
- A held task stays busy during a reclaim grace window: twice the lease TTL observed between `heartbeat_at` and `lease_expires_at` on the task, or `10m` (twice Beads' default 5m TTL) when `heartbeat_at` is absent. Once the lease expired strictly longer ago than that window, `acquire` (including `run`'s acquire) runs `bd reclaim --id <task> --older-than <grace> --any-replica --json` and then retries its conditional claim. `bd` re-checks expiry atomically, so a concurrent heartbeat is not clobbered and a competing claim still wins safely. `status` and `list` keep showing the task as held until a reclaim writes.
- `acquire --dry-run` uses only read-only lookups. It reports a foreign claim inside the grace window as contention; one past the window is previewed as acquirable because a real acquire would scope-reclaim it first.
- `release` clears the claim in one write conditional on the holder (`bd update --if-assignee`, present in Beads 1.3.4), so it never erases a claim another actor took in the meantime.
- `-t`/`--ttl` records an advisory hold duration in the task note. `bd` controls the real lease expiry, which `status` and `list` display.

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Internal, hub, or unconfirmed-claim failure |
| `2` | Ownership or contention (`already-claimed`, `not-claim-holder`; configurable via `contentionExit`, `1`-`125`) |
| `64` | Invalid input or configuration |
| `130` | Interrupted |

`doctor` exits `1` only when a check has status `fail` (it still prints the full report). Warnings and skips exit `0`.

## Configuration

Configuration is optional. Without a file, `beads-lease` uses built-in defaults (see [`config.example.json`](config.example.json)).

Settings layer in order, with later levels overriding per key:

1. Built-in defaults
2. User config at `~/.config/beads-lease/config.json` (or `BEADS_LEASE_CONFIG`)
3. Project config at `.beads-lease/config.json` at or above the working directory (never at or above `$HOME`; outside `$HOME`, only the working directory itself)

A project file must be a regular file owned by you and not group- or world-writable. Project files may set `name`, `tagline`, `resourcePrefix`, `titlePrefix`, `defaultTTL`, `contentionExit`, `legacySurface`, and `protocolDoc`. They may not set `coordPath`, `actorEnv`, `lowPriorityLinux`, or `lowPriorityDarwin`, which are ignored with a warning so a cloned repository cannot change what runs or who claims. Environment variables override both files. Invalid JSON warns on stderr and falls back to defaults.

## Docs

- [Shared-hub setup and timeout recovery](docs/shared-hub.md): atomic first registration, cutover and rollback, `claim-unconfirmed` recovery, and isolated hub selection.
- [JSON output and tool contract](docs/json-contract.md): `api_version`, `--json` write envelopes, per-verb error reasons, and `doctor` checks.
- [Migration from Beadle and `lease`](docs/migration.md): upgrading from Beadle, legacy `lease` CLI forms, and design differences from `worklease`.
- [Go-live roadmap](docs/ROADMAP.md): remaining launch gates and release verification steps.

## License

[MIT](LICENSE)
