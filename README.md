# beads-lease

[![ci](https://github.com/andrew-bierman/beads-lease/actions/workflows/ci.yml/badge.svg)](https://github.com/andrew-bierman/beads-lease/actions/workflows/ci.yml)

The fleet's keeper of leases. `beads-lease` keeps shared resources — machine-heavy
work, measurement quiet windows, anything two agents might grab at once —
honestly held across every agent and machine, with **one binary and one CLI
surface on macOS and Linux**.

Claims are ordinary Beads claims on the coordination hub: atomic, leased
(expiry + heartbeat + reclaim come from `bd`), cross-machine via git sync.
**bd is the sole authority; beads-lease owns no state of its own.** On Linux boxes,
[leasehold](https://github.com/chalkworth/leasehold) sits underneath as
optional capacity admission (queueing, sizing, containment); on macOS the
claims are the whole system.

## Install

```sh
# Release binaries (macOS / Linux, amd64 + arm64):
# New releases use beads-lease-<os>-<arch>.tar.gz. Until the next release:
go install github.com/andrew-bierman/beads-lease@main

# From a clone (needs Go 1.27+, provisioned via mise in dotfiles setup):
make install     # builds + links ~/.local/bin/beads-lease
```

The legacy `lease` command forms remain supported. To invoke the new binary
as `lease`, point that alias or symlink at `beads-lease`. Existing fleet
installations can continue using their installed Beadle binary until upgraded.

## Usage

```sh
export BEADS_ACTOR=glm-andrew-bierman        # your identity, same as the hub

beads-lease acquire cpu-quiet-window -t 15m -m "exp-001 measurement"
beads-lease acquire cpu-quiet-window -t 15m -m "exp-001" --dry-run --json
beads-lease status cpu-quiet-window               # held by you (expires in 12m)
beads-lease heartbeat cpu-quiet-window            # push the expiry forward
beads-lease heartbeat cpu-quiet-window --dry-run  # preview without hub write
beads-lease release cpu-quiet-window -m done
beads-lease release cpu-quiet-window --dry-run    # preview release check

# Guarded command: claim, run, heartbeat while it lives, release on exit —
# whatever the outcome. A busy resource fails the run without starting it.
beads-lease run resource-bench -- pytest -n auto

# Wait for a busy resource instead of failing (syncs the hub while polling)
beads-lease acquire deploy-slot -w 2m

beads-lease status                                # every lease in the hub
beads-lease --json list                           # one JSON envelope

beads-lease version [--json]                      # --json: {name, version, api_version}
beads-lease doctor [--json]                       # read-only health checks
```

Legacy `lease` surface is kept: `beads-lease <resource> [minutes] [note...]`,
`beads-lease --status [resource]`, `beads-lease --release <resource> [note...]`.

Environment: `BEADS_ACTOR` (required — unique per machine+agent, never reuse
another's), `BEADS_LEASE_COORD` / `FLEET_LEASE_COORD` (override the hub wrapper
path; default `~/Code/agent-coordination/bin/coord`).

## Semantics

- Resource ids are `resource:<name>`, stored as hub tasks titled
  `Resource lease: <name>` — visible next to the work agents already read.
- Contention is a structured outcome: exit `2`, holder named, expiry shown.
  With `--wait`, acquire polls the local clone every 5s and git-syncs the hub
  every 30s until free or the deadline passes.
- `run` heartbeats the lease for as long as the worker lives and **stops the
  worker if the lease is lost** (expired and reclaimed) — a claim you no
  longer hold must not keep running. Exit codes propagate; interruption
  exits `130`.
- The `-t/--ttl` you pass is the *advisory* intended hold time recorded in
  the task note; bd configures the real lease TTL, and `status`/`list` show
  the live expiry.

## Configuration

Optional config at `~/.config/beads-lease/config.json` (override location with
`BEADS_LEASE_CONFIG`); missing file = defaults. Identity, hub wiring and policy
are all config — **a rename is an edit here, not a code change**, and the
binary's help text follows the name it is invoked as (`argv[0]`):

```json
{
  "name": "beads-lease",
  "tagline": "the fleet's keeper of leases",
  "coordPath": "~/Code/agent-coordination/bin/coord",
  "actorEnv": "BEADS_ACTOR",
  "resourcePrefix": "resource:",
  "titlePrefix": "Resource lease: ",
  "defaultTTL": "15m",
  "contentionExit": 2,
  "legacySurface": true,
  "lowPriorityLinux": "nice -n 10",
  "lowPriorityDarwin": "taskpolicy -c utility",
  "protocolDoc": "dotfiles docs/guides/agent-resource-protocol.md"
}
```

`contentionExit` is the exit code for already-claimed / not-yours (worklease
convention: 2). `legacySurface` toggles the old `lease` forms (bare-resource
claim, `--status`, `--release`). `coordPath`/`actorEnv` have env overrides
that win: `BEADS_LEASE_COORD`/`FLEET_LEASE_COORD` and `BEADS_ACTOR`. See
`config.example.json`. An invalid config file warns and falls back to
defaults — a broken config never breaks the tool.

### Project and user level

Two levels, project wins **per key**: built-in defaults, then the user file
above, then an optional project file `.beads-lease/config.json` found at or
above the working directory (never at or above `$HOME`; outside `$HOME` only
the working directory itself). The project file must be a regular file you own
and nobody else can write; otherwise it is refused with a warning.

A project file may set `name`, `tagline`, `resourcePrefix`, `titlePrefix`,
`defaultTTL`, `contentionExit`, `legacySurface`, `protocolDoc`. It may **not**
set `coordPath`, `actorEnv`, `lowPriorityLinux` or `lowPriorityDarwin`: those
choose what runs or who claims, so a cloned repository must not be able to set
them. They are ignored with a warning. Environment overrides
(`BEADS_LEASE_COORD`, `BEADS_ACTOR`, ...) still win over both files.
`BEADS_LEASE_CONFIG` names one file that is used alone, with no project layer.

```sh
beads-lease config path                 # both file paths
beads-lease config show [--json]        # effective values and the level that set each
beads-lease config show --global        # only the user file
beads-lease config show --project       # only the project file
```

`list --json` / `status --json` envelopes carry `hub` (the coord wrapper that
answered) and, inside a project, `projectDir`. Leases belong to the hub, which
is shared by every project on the machine, so `list` is already the
machine-wide view and rows carry no project of their own.

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | success |
| `1` | internal failure |
| `2` | ownership/contention (already-claimed, not-yours) |
| `64` | invalid input or configuration |
| `130` | interrupted |

`doctor` exits `1` only when a check is `fail` (it still prints the whole
report); warnings and skips exit `0`.

## Tool contract

beads-lease follows the Beads-family tool contract (abacus `docs/tool-contract.md`)
so umbrella tools can compose it without parsing prose:

- **Versioning (`api_version`):** `beads-lease version --json` prints
  `{"name","version","api_version"}`. `api_version` is an integer, currently
  `1` (same as `schemaVersion` in every `--json` envelope). Both read surfaces
  (`version`, `doctor`, `list`, `status`) and write envelopes (`acquire`,
  `release`, `heartbeat`, including `--dry-run`) are covered by `api_version`;
  any breaking schema change bumps `api_version`.
- **Hub and identity selection:**
  - Set `BEADS_LEASE_COORD` (legacy `FLEET_LEASE_COORD` / `BEADLE_COORD` also
    supported) to select the hub `coord` wrapper for an isolated run
    (default: `~/Code/agent-coordination/bin/coord`).
  - Acting identity is always read from `BEADS_ACTOR` (never cached or
    inferred). A human UI or confirm-before-write client must set its own
    distinct `BEADS_ACTOR` and **must never reuse a fleet agent's identity**.
- **Diagnostic surface:** `beads-lease doctor [--json]` prints an array of
  `{"name","status","detail","fix"?}` with `status` one of `ok`, `warn`,
  `fail`, `skip`. Checks: `actor` (identity env var set), `config` (file
  parses; a broken one is a `warn` since defaults apply), `coord` (wrapper
  exists and is executable), `hub` (wrapper answers `list --json`; skipped
  when the actor or wrapper check failed). Doctor is strictly read-only: the
  only hub call is `coord list --json` — never claim, release, heartbeat,
  create, update or sync.
- **Write verb `--json` envelopes (`acquire`, `release`, `heartbeat`):**
  Every write verb prints a single JSON object (`schemaVersion: 1`, `ok: bool`,
  `operation`, `resource`, optional `dryRun: true` when `--dry-run` is passed):
  - Success (`ok: true`, exit `0`):
    - `acquire`: `schemaVersion`, `ok`, `operation` (`"acquire"`), `resource`,
      `holder`, `ttl`, optional `note`, optional `expiresAt` (RFC 3339),
      optional `task` (hub task ID), optional `found` (`--dry-run`), optional
      `dryRun` (`true` on `--dry-run`).
    - `heartbeat`: `schemaVersion`, `ok`, `operation` (`"heartbeat"`),
      `resource`, `holder`, optional `expiresAt`, optional `task`, optional
      `dryRun` (`true` on `--dry-run`).
    - `release`: `schemaVersion`, `ok`, `operation` (`"release"`), `resource`,
      optional `holder`, optional `note` (when reason supplied), optional
      `task` (`--dry-run`), optional `dryRun` (`true` on `--dry-run`).
  - Failure (`ok: false`): adds `"error": {"reason","exitCode","message","details"?}`:
    - `acquire`: `0` acquired / dry-run clear; `2` `already-claimed` (held by
      another actor); `64` invalid input (`resource`/`--ttl`/`--wait` or missing
      `BEADS_ACTOR`); `1` hub failure (`hub-failure`); `130` interrupted.
    - `release`: `0` released / dry-run owned; `2` `not-claim-holder`
      (unregistered or held by another actor); `64` invalid input or missing
      `BEADS_ACTOR`; `1` hub failure; `130` interrupted.
    - `heartbeat`: `0` refreshed / dry-run active claim owned; `2`
      `not-claim-holder` (unregistered or held by another actor); `64` invalid
      input or missing `BEADS_ACTOR`; `1` `claim-lost` or `hub-failure`; `130`
      interrupted.
  - `--dry-run` performs **only read-only hub calls (`list --json`)** and never
    creates, claims, notes, heartbeats, reopens, or syncs.

## What was copied from worklease — and what wasn't

[worklease](https://github.com/brettinternet/worklease) is the design
reference (its CLI is good). Adopted: the verb set (`acquire`/`release`/
`status`/`list`/`heartbeat`/`run`), short flags (`-r -t -w -m -j -f`), exit
families, the JSON envelope with stable reasons, relative expiry display,
and run-supervision semantics.

Deliberately skipped: any second authority (its local SQLite handles and
TLS/invite remote server) — the Beads hub is canonical for this fleet and
git sync is the cross-machine transport; plus TUI, MCP, completions,
`watch`/`events`/`history` (bd notes + hub git history cover these),
`transfer`/`checkpoint`/`replace-file`/operation replay (bd claims + notes
cover the need), and provider policies.

## Guardrails

- The Beads hub is canonical; beads-lease adds no second coordination system and
  stores nothing outside it.
- Sync before claiming on a different machine (`bin/coord sync --json`);
  `--wait` syncs while it polls.
- Protocol: `dotfiles docs/guides/agent-resource-protocol.md`.

## License

[MIT](LICENSE)

## Renamed from Beadle

This CLI is now **beads-lease**. Abacus is the separate unified app concept.
Install the new binary with `make install` or the Go install command above.
Existing `BEADLE_CONFIG` and `BEADLE_COORD` variables remain accepted; the new
`BEADS_LEASE_CONFIG` and `BEADS_LEASE_COORD` variables take precedence.
If no config path is explicitly set, `~/.config/beads-lease/config.json` wins,
with `~/.config/beadle/config.json` used when the new file is absent.
The `lease` compatibility commands and Beads resource records are unchanged.
