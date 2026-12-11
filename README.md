# beads-lease

[![ci](https://github.com/andrew-bierman/beads-lease/actions/workflows/ci.yml/badge.svg)](https://github.com/andrew-bierman/beads-lease/actions/workflows/ci.yml)

The fleet's keeper of leases. `beads-lease` keeps shared resources — machine-heavy
work, measurement quiet windows, anything two agents might grab at once —
honestly held across every agent and machine, with **one binary and one CLI
surface on macOS and Linux**.

Claims use Beads on the coordination hub for atomic acquisition, expiry,
heartbeat, and reclaim. For cross-machine first registration, use the
[shared-hub setup](#first-registration-on-a-shared-hub). Legacy clone
workflows use Git sync.
**bd is the sole authority; beads-lease owns no state of its own.** On Linux boxes,
[leasehold](https://github.com/chalkworth/leasehold) sits underneath as
optional capacity admission (queueing, sizing, containment); on macOS the
claims are the whole system.

See the [go-live roadmap](docs/ROADMAP.md) for the remaining launch gates.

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

# Allow up to two minutes to acquire the lease
beads-lease acquire deploy-slot -w 2m

beads-lease status                                # every lease in the hub
beads-lease --json list                           # one JSON envelope

beads-lease version [--json]                      # --json: {name, version, api_version}
beads-lease doctor [--json]                       # read-only health checks
```

Legacy `lease` surface is kept: `beads-lease <resource> [minutes] [note...]`,
`beads-lease --status [resource]`, `beads-lease --release <resource> [note...]`.

Environment: `BEADS_ACTOR` (optional — unique per machine+agent, never reuse
another's), `BEADS_LEASE_COORD` / `FLEET_LEASE_COORD` (override the hub wrapper
path; default `~/Code/agent-coordination/bin/coord`).

## Semantics

- Resource ids are `resource:<name>`, stored as hub tasks titled
  `Resource lease: <name>` — visible next to the work agents already read.
- A positive `--wait` sets one deadline for lease acquisition in `acquire` and
  `run`. It covers the initial lookup, registration if needed, polling every 5s,
  a sync about every 30s while polling, the claim, and best-effort follow-up
  calls. Acquisition starts no further hub calls after the deadline. A claim
  confirmed in time still succeeds if a follow-up times out. Omitting
  `--wait` or setting it to zero makes one immediate attempt without an
  acquisition deadline. For `run`, the flag applies only to acquisition.
  With `acquire --dry-run`, the CLI validates `--wait` and makes one read-only
  lookup without an acquisition deadline.
- If the deadline expires and the last reliable lookup showed another holder,
  acquisition reports `already-claimed` with the configured contention exit
  code (default `2`), the holder, and the expiry when available. If a claim
  started but could not be confirmed by the deadline, acquisition reports
  `claim-unconfirmed` with exit `1`. In that case `run` leaves the guarded
  command unstarted.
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
  `1` (matching `schemaVersion: 1` in every `--json` envelope). `api_version`
  governs the `--json` write envelopes for `acquire`, `release`, and
  `heartbeat` (including `--dry-run`) as well as `version`, `doctor`, `list`,
  and `status`; any breaking change to their fields, `ok`/`error` shapes, or
  exit-code contract requires bumping `api_version`. The plain `version` line
  is unchanged.
- **Diagnostic surface:** `beads-lease doctor [--json]` prints an array of
  `{"name","status","detail","fix"?}` with `status` one of `ok`, `warn`,
  `fail`, `skip`. Checks: `actor` (identity env var set), `config` (file
  parses; a broken one is a `warn` since defaults apply), `coord` (wrapper
  exists and is executable), `hub` (wrapper answers `list --json`; skipped
  when the actor or wrapper check failed). Doctor is strictly read-only: the
  only hub call is `coord list --json` — never claim, release, heartbeat,
  create, update or sync.

### Write envelopes (`--json acquire`, `release`, `heartbeat`)

With `--json`, `acquire`, `release`, and `heartbeat` emit a single JSON
envelope on stdout (`cliutil.Envelope`):

- **Common fields:** `schemaVersion` (integer `1`), `ok` (boolean),
  `operation` (`"acquire"` | `"release"` | `"heartbeat"`), `resource`
  (normalized `"resource:<name>"`; omitted if validation fails before resource
  normalization), and optional `dryRun` (`true` when `--dry-run` is passed).
- **Success fields (`ok: true`, exit `0`):**
  - `acquire`: `holder` (acting identity), `ttl` (human duration, e.g. `"15m"`),
    optional `note` (when `--note`/`-m` or positional note is provided),
    optional `expiresAt` (RFC3339 timestamp when granted by `bd`), optional
    `task` (hub task ID), and optional `found` (`--dry-run`).
  - `heartbeat`: `holder` (acting identity), optional `expiresAt` (RFC3339
    timestamp when granted by `bd`), and optional `task` (hub task ID).
  - `release`: `holder` (acting identity), optional `note` (when
    `--reason`/`-m` or positional reason is provided), and optional `task`
    (`--dry-run`).
- **Failure `error` object (`ok: false`):** `reason` (string), `exitCode`
  (integer), `message` (string), and optional `details` (`map[string]string`,
  omitted when empty).
- `--dry-run` performs **only read-only hub calls (`list --json`)** and never
  creates, claims, notes, heartbeats, reopens, or syncs.

Success (`acquire`) example:

```json
{
  "schemaVersion": 1,
  "ok": true,
  "operation": "acquire",
  "resource": "resource:cpu-quiet-window",
  "holder": "glm-andrew-bierman",
  "ttl": "15m",
  "expiresAt": "2026-12-06T16:57:00Z",
  "task": "bl-123"
}
```

Success (`release`) example:

```json
{
  "schemaVersion": 1,
  "ok": true,
  "operation": "release",
  "resource": "resource:cpu-quiet-window",
  "holder": "glm-andrew-bierman"
}
```

Failure (`acquire` contention) example:

```json
{
  "schemaVersion": 1,
  "ok": false,
  "operation": "acquire",
  "resource": "resource:cpu-quiet-window",
  "error": {
    "reason": "already-claimed",
    "exitCode": 2,
    "message": "resource:cpu-quiet-window: already-claimed by other-agent (expires in 12m) — defer heavy work or message them (beads-lease status cpu-quiet-window re-checks)"
  }
}
```

### Per-verb exit codes and error reasons

| Exit code | Constant | `error.reason` & verb behavior |
| --- | --- | --- |
| `0` | `ExitOK` | Operation succeeded (`ok: true`) on `acquire`, `release`, or `heartbeat` (or `--dry-run` check passed). |
| `1` | `ExitInternal` | `hub-failure` (`coord` failed or the acquisition deadline expired before a claim started, without a last reliable observation of another holder), `claim-unconfirmed` (claim result unavailable by the acquisition deadline on `acquire` or `run`), `internal` (parse/internal error), or `claim-lost` (on `heartbeat` when the lease was lost or reclaimed, or `--dry-run` when inactive). |
| `2` | `ExitContention` | `already-claimed` on `acquire` or `run` when held by another actor. `not-claim-holder` on `release` or `heartbeat` when unregistered or held by another actor. The code is configurable via `contentionExit` and defaults to `2`. |
| `64` | `ExitUsage` | `invalid-argument`: `*cliutil.E` errors (e.g., missing `BEADS_ACTOR`, missing resource name, invalid `--ttl` or `--wait`) emit the JSON `error` envelope on stdout and exit `64`; Cobra flag/argument parse errors print to stderr and exit `64` without a JSON envelope. |
| `130` | `ExitInterrupt` | Interrupted (`SIGINT`/`SIGTERM`). |

### Recovering after an acquisition timeout

A hub write that was already in flight may still take effect after the local
deadline. Registration creates the resource's hub task. Ownership requires an
active claim on that task.

After `claim-unconfirmed`, refresh the configured hub view if needed. For a
legacy clone, run `<configured-coord> sync --json` using the same wrapper as
the timed-out command. Then run `beads-lease status <resource>` against the
same hub and compare the active holder with your configured actor before
retrying or starting guarded work.

### Isolated hub and identity selection

- **Hub selection (`BEADS_LEASE_COORD`):** Point to an isolated `coord`
  wrapper via `BEADS_LEASE_COORD`. Resolution precedence:
  `BEADS_LEASE_COORD` > `BEADLE_COORD` > `FLEET_LEASE_COORD` > config
  `coordPath` > `~/Code/agent-coordination/bin/coord`.
- **Identity selection (`BEADS_ACTOR`):** Set `BEADS_ACTOR` per agent
  (configured via `actorEnv` with `BEADS_ACTOR` fallback). When unset, the
  identity is `lease-<short hostname>`, so single-agent machines work without
  setup; several agents on one machine must set their own. Human clients and isolated callers must use their own
  distinct identity and **never reuse a fleet agent's identity**.

### First registration on a shared hub

Use the stock `agent-coordination/bin/coord` wrapper (qualified at
`d4e00a1`), native Beads 1.3.4 build `7ef2fd05e`, and Dolt server 2.7.6.
Every writer must reach the same writable TCP endpoint, database, and branch
and use the same stable `issue_prefix`. Keep lookup, create, and claim on
that route. Independently writable clones and branches cannot safely
register resources through later Git sync.

During the maintenance window, pause first registrations and run these
checks through the configured wrapper in each writer workspace.

```sh
coord version --json
coord dolt show --json
coord sql 'SELECT DATABASE() AS database_name, ACTIVE_BRANCH() AS branch_name, DOLT_VERSION() AS dolt_version' --json
coord config get issue_prefix --json
```

From each writer workspace, verify that the canonical TCP endpoint reaches
the same writable Dolt primary. Confirm that each wrapper reports a
reachable, non-embedded Dolt server and the expected host, port, database,
branch, and prefix. Use a loopback endpoint only when all writers run on
the same host.

Inspect any legacy duplicate titles using the task IDs in the ambiguity error
(`coord show <id> --json`). Coordinate with the record owners and reconcile
the duplicates by ID until the complete registry has one matching title.
Keep existing unique task IDs.

Set the marker in the authoritative database after verifying the route.
Replace the example with the actual `host:port/database@branch` and read it
back through each writer's wrapper.

```sh
coord config set lease.registry.authority 'hub.example:3307/leases@main'
coord config get lease.registry.authority --json
```

Before exposing any clone or replica to writers, remove its copied marker
with `coord config unset lease.registry.authority` against that copy.

Resume first registrations after all writers have upgraded and the shared-hub
proof passes for the deployed versions. Before rollback, pause first
registrations and run `coord config unset lease.registry.authority`.
Older binaries ignore this marker and can create a second task for a title,
so keep the pause in place while mixed-version writers are active. Preserve
the authoritative database and existing task IDs through the cutover.

The opt-in proof uses the pinned `bd` and `dolt` on `PATH` and starts a
throwaway loopback server. Set `BEADS_LEASE_TEST_COORD` to the stock wrapper
path if it lives outside `~/Code/agent-coordination/bin/coord`.

```sh
BEADS_LEASE_TEST_REAL_HUB=1 go test -run '^TestSharedHubFirstRegistration$' -count=1 -v .
```

## What was copied from worklease — and what wasn't

[worklease](https://github.com/brettinternet/worklease) is the design
reference (its CLI is good). Adopted: the verb set (`acquire`/`release`/
`status`/`list`/`heartbeat`/`run`), short flags (`-r -t -w -m -j -f`), exit
families, the JSON envelope with stable reasons, relative expiry display,
and run-supervision semantics.

Deliberately skipped: any second authority (its local SQLite handles and
TLS/invite remote server) since the Beads hub is canonical for this fleet.
The implementation also omits TUI, MCP, completions,
`watch`/`events`/`history` (bd notes + hub git history cover these),
`transfer`/`checkpoint`/`replace-file`/operation replay (bd claims + notes
cover the need), and provider policies.

## Guardrails

- The Beads hub is canonical; beads-lease adds no second coordination system and
  stores nothing outside it.
- Follow the [shared-hub setup](#first-registration-on-a-shared-hub) for
  first registration. In legacy clone workflows, sync before claiming on a
  different machine (`bin/coord sync --json`).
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
