# JSON output and tool contract

`beads-lease` follows the Beads-family tool contract so wrapper tools can compose it without parsing text output.

## Versioning (`api_version`)

`beads-lease version --json` prints `{"name","version","api_version"}`. `api_version` is an integer, currently `1` (matching `schemaVersion: 1` in every `--json` envelope).

`api_version` governs the `--json` write envelopes for `acquire`, `release`, and `heartbeat` (including `--dry-run`) as well as `version`, `doctor`, `list`, and `status`. Any breaking change to their fields, `ok`/`error` shapes, or exit-code contract requires bumping `api_version`. Plain `beads-lease version` output is unchanged.

## Diagnostic surface (`doctor`)

`beads-lease doctor [--json]` prints an array of `{"name","status","detail","fix"?}` with `status` one of `ok`, `warn`, `fail`, or `skip`:

- `actor`: checks whether the identity env var is set (falls back to `lease-<short hostname>` when unset).
- `config`: parses the active config file (`warn` on invalid config because defaults still apply).
- `coord`: checks that the wrapper exists and is executable.
- `hub`: checks that the wrapper answers `list --json` (`skip` if `coord` did not pass).

`doctor` is read-only. Its only hub call is `coord list --json`; it never claims, releases, heartbeats, creates, updates, or syncs. It exits `1` only when at least one check is `fail`.

## Read envelopes (`list`, `status`)

`list --json` and `status --json` envelopes include `hub` (the `coord` wrapper path that answered) and, inside a configured project, `projectDir`. Leases belong to the hub shared across projects on the machine, so `list` returns the machine-wide view and rows carry no per-project field.

## Write envelopes (`acquire`, `release`, `heartbeat`)

With `--json`, `acquire`, `release`, and `heartbeat` print a single JSON envelope to stdout (`cliutil.Envelope`):

- **Common fields:** `schemaVersion` (integer `1`), `ok` (boolean), `operation` (`"acquire"` | `"release"` | `"heartbeat"`), `resource` (normalized `"resource:<name>"`; omitted if validation fails before normalization), and optional `dryRun` (`true` when `--dry-run` is passed).
- **Success fields (`ok: true`, exit `0`):**
  - `acquire`: `holder`, `ttl` (human duration such as `"15m"`), optional `note` (when `--note`/`-m` or a positional note is passed), optional `expiresAt` (RFC3339 timestamp when granted by `bd`), optional `task` (hub task ID), and optional `found` (`--dry-run`).
  - `heartbeat`: `holder`, optional `expiresAt` (RFC3339 timestamp when granted by `bd`), and optional `task` (hub task ID).
  - `release`: `holder`, optional `note` (when `--reason`/`-m` or a positional reason is passed), and optional `task` (`--dry-run`).
- **Failure `error` object (`ok: false`):** `reason` (string), `exitCode` (integer), `message` (string), and optional `details` (`map[string]string`, omitted when empty).
- `--dry-run` performs only read-only hub calls (`list --json`) and never creates, claims, reclaims, notes, heartbeats, reopens, or syncs. `acquire --dry-run` reports a foreign claim as `already-claimed` only while its lease is within the reclaim grace window; a lease expired longer ago is previewed as acquirable because a real acquire would run the scoped reclaim first.

### Examples

Success (`acquire`):

```json
{
  "schemaVersion": 1,
  "ok": true,
  "operation": "acquire",
  "resource": "resource:cpu-quiet-window",
  "holder": "your-name",
  "ttl": "15m",
  "expiresAt": "2026-12-06T16:57:00Z",
  "task": "bl-123"
}
```

Success (`release`):

```json
{
  "schemaVersion": 1,
  "ok": true,
  "operation": "release",
  "resource": "resource:cpu-quiet-window",
  "holder": "your-name"
}
```

Failure (`acquire` contention):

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

## Per-verb exit codes and error reasons

| Exit code | Constant | `error.reason` and verb behavior |
| --- | --- | --- |
| `0` | `ExitOK` | Operation succeeded (`ok: true`) on `acquire`, `release`, or `heartbeat`, or `--dry-run` check passed. |
| `1` | `ExitInternal` | `hub-failure` (`coord` failed, or the acquisition deadline expired before a claim started without a last reliable observation of another holder), `claim-unconfirmed` (claim result unavailable by the acquisition deadline on `acquire` or `run`), `internal` (parse or internal error), or `claim-lost` (on `heartbeat` when the lease was lost or reclaimed, or `--dry-run` when inactive). |
| `2` | `ExitContention` | `already-claimed` on `acquire` or `run` when held by another actor. `not-claim-holder` on `release` or `heartbeat` when unregistered or held by another actor. Also `not-claim-holder` when another actor took the lease before `release` wrote. Configurable via `contentionExit` (default `2`, range `1`-`125`). |
| `64` | `ExitUsage` | `invalid-argument`: `*cliutil.E` errors (such as missing resource name or invalid `--ttl`/`--wait`) print the JSON `error` envelope on stdout and exit `64`. Cobra flag or argument parse errors print to stderr and exit `64` without a JSON envelope. |
| `130` | `ExitInterrupt` | Interrupted (`SIGINT`/`SIGTERM`). `interrupted` on `run` when stopped before acquiring the lease. |
