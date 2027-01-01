# Architecture

`beads-lease` is a single static Go binary (`github.com/andrew-bierman/beads-lease`) that coordinates exclusive resource leases across agents and machines on top of a [Beads](https://github.com/gastownhall/beads) coordination hub. It stores no local database, lockfile, or daemon state; the Beads hub is the sole source of truth.

## High-Level Design

```
CLI invocation (main.go -> internal/cmd.Execute)
  │
  ├─► internal/config.Resolve(cwd)
  │     Defaults -> ~/.config/beads-lease/config.json -> .beads-lease/config.json (allow-listed keys)
  │     + Env overrides (BEADS_LEASE_COORD, BEADS_ACTOR, BEADS_LEASE_CONFIG)
  │
  ├─► internal/lease (domain verbs: Acquire, Release, Heartbeat, Lookup, Rows, *DryRun)
  │     Resource normalization ("resource:<name>" <-> "Resource lease: <name>")
  │     Poll loop (5s local poll, Sync every 6th poll / ~30s), deadline accounting
  │
  ├─► internal/hub (Beads subprocess client over bin/coord -> bd + Dolt)
  │     ├─ FindByTitleContext   (list --all --limit 0 --json, ambiguity + ID validation)
  │     ├─ RegisterContext      (qualified shared-hub probe + deterministic SHA-256 task ID)
  │     ├─ ClaimContext         (update <id> --claim --json, bounded WaitDelay pipe)
  │     ├─ ReclaimContext       (reclaim --id <id> --older-than <grace> --any-replica --json)
  │     ├─ HeartbeatContext     (heartbeat <id>)
  │     ├─ Reopen               (update <id> --status open --assignee "" --if-assignee <holder>)
  │     └─ Show / Note / Sync
  │
  └─► internal/cmd/run.go (guarded execution supervisor)
        acquireInterruptible -> supervise(Setpgid process group + keepAlive renewal loop) -> Release
```

## Package Map

| Path | Responsibility |
| --- | --- |
| `main.go` | Process entrypoint; forwards `os.Args[1:]` to `cmd.Execute` and exits with its code. |
| `internal/cmd/` | Cobra CLI surface (`root.go`, `acquire.go`, `release.go`, `heartbeat.go`, `statuslist.go`, `run.go`, `doctor.go`, `config.go`), legacy `lease` argument translation (`--status`, `--release`, bare positional claims), process-group helpers (`process_unix.go`, `process_other.go`), and `apiVersion` (`1`). |
| `internal/lease/` | Stateless domain logic over hub tasks (`lease.go`): resource reference normalization (`Ref`), held/expired/reclaimable predicates (`Held`, `ExpiredAt`, `ReclaimableAt`), wait-deadline acquisition loop (`AcquireUntil`, including scoped reclaim past the grace window), read-only previews (`AcquireDryRun`, `HeartbeatDryRun`, `ReleaseDryRun`), guarded `Release`, `Heartbeat`, `Lookup`, and sorted `Rows`. |
| `internal/hub/` | Subprocess transport to the coordination hub wrapper `bin/coord` (`hub.go`) and qualified shared-hub first registration (`registration.go`). Parses `bd` JSON shapes, enforces `context.Context` deadlines, and classifies refusal vs hub failure (`ClaimRefused`, `ErrNotHolder`, `DeadlineError`). |
| `internal/config/` | Layered configuration resolution (`config.go`) and Unix file ownership/permission checks (`owner_unix.go`, `owner_other.go`). Enforces the trust boundary between user-level config and project-level `.beads-lease/config.json`. |
| `internal/cliutil/` | Stable exit-code constants (`ExitOK=0`, `ExitInternal=1`, `ExitContention=2`, `ExitUsage=64`, `ExitInterrupt=130`), structured `*cliutil.E` errors, the versioned `--json` `Envelope`, `LeaseRow`, `ConfigInfo`, TTL parsing (`ParseTTL`), and human relative time formatting. |

## Core Storage & Coordination Invariants

### 1. Resource-to-Task Mapping
- Every resource `<name>` normalizes via `lease.Normalize` to `Ref{Key: "<name>"}` with canonical ID `resource:<name>` (`config.ResourcePrefix`) and hub task title `Resource lease: <name>` (`config.TitlePrefix`).
- A task is considered **held** (`lease.Held`) only when `t.Holder() != ""` and `t.Status == "in_progress"`. A non-empty assignee with a different status is reported as `stale`; an empty assignee is `free`; a missing task is `unregistered`.
- A `closed` registry task refuses acquisition and release with contention (`closedRegistryTask`).

### 2. Qualified Shared-Hub First Registration (`internal/hub/registration.go`)
When `lease.Resolve` does not find an existing task via `FindByTitleContext`, `Client.RegisterContext` refuses to create a resource task until `verifiedRegistryPrefix` proves every writer shares one authoritative Dolt primary:
1. `coord version --json` matches qualified native Beads (`1.3.4`, build `7ef2fd05e`).
2. `coord dolt show --json` reports a reachable, non-embedded Dolt TCP server (`connection_ok: true`, valid host/port, no Unix socket and unset `BEADS_DOLT_SERVER_SOCKET`).
3. `coord sql 'SELECT DATABASE() ...' --json` returns one effective database matching `dolt show`, an active branch, and qualified Dolt server version (`2.7.6`).
4. `coord config get lease.registry.authority --json` exactly matches `<host>:<port>/<database>@<branch>`.
5. `coord config get issue_prefix --json` matches `^[a-zA-Z_][a-zA-Z0-9_-]*$`.

The task ID is computed deterministically by `registryID(prefix, title)`: `<prefix>-lease-<first 16 bytes of SHA-256(unicode.SimpleFold-canonicalized title)>`. Concurrent first registrations across hosts therefore target the same primary key instead of minting duplicate tasks. After `coord create`, `RegisterContext` always confirms persistence with `FindByTitleContext` and verifies the returned ID matches the deterministic ID.

### 3. Atomic Acquire, Scoped Reclaim, Conditional Release, and Unconfirmed Writes
- **Acquire (`ClaimContext`)**: runs `coord update <id> --claim --json` with `BEADS_ACTOR` pinned to `config.Load().Actor()`. When a `--wait` deadline is active, `runContext` attaches a direct `os.Pipe()` for stderr and bounds `cmd.WaitDelay` to `maxOutputDrain` (`25ms`) so descendant processes inheriting pipes cannot stall deadline detection. If the deadline expires after `cmd.Start()`, `claimResolved` returns `error.reason = "claim-unconfirmed"` (exit `1`) so callers (including `run`) never proceed on an uncertain claim.
- **Reclaim grace (`ReclaimContext`)**: `Held` keeps treating an assigned `in_progress` task as held after its `lease_expires_at` passes. `ReclaimableAt` waits until the expiry is strictly older than twice the TTL observed between `heartbeat_at` and `lease_expires_at` (or `10m`, twice bd's default 5m TTL, when `heartbeat_at` is absent). Only then does `acquire` call `coord reclaim --id <id> --older-than <grace> --any-replica --json` before retrying the claim. The per-task scope plus `--any-replica` avoids sweeping other foreign leases, and bd re-checks expiry atomically inside the reclaim transaction so a concurrent heartbeat rescues the lease. No background reaper is required for takeover, though `status`/`list` keep showing a lapsed task as held until a reclaim writes.
- **Polling & Sync (`acquire`)**: under `--wait > 0`, `acquire` polls every `5s` (`waitForAcquirePoll`) and triggers `c.SyncContext(ctx)` before every 6th poll (~30s) to pull remote releases in legacy clone workflows.
- **Conditional Release (`Reopen`)**: calls `coord update <id> --status open --assignee "" --if-assignee <holder> --json`. If another actor reclaimed the task between lookup and write, `bd` exits with `guardMismatchExit` (`13`), mapped to `hub.ErrNotHolder` (`not-claim-holder`, exit `2`), preventing an accidental release of another actor's lease.

### 4. Guarded Supervision (`internal/cmd/run.go`)
`beads-lease run` enforces lease-bound execution:
1. Installs a `SIGINT`/`SIGTERM` handler (`acquireInterruptible`): the first signal cancels a busy wait (and releases if a claim completed right as the signal arrived); a second signal exits immediately (`130`).
2. Spawns the worker command in its own Unix process group (`prepareCommand` sets `SysProcAttr{Setpgid: true}` in `internal/cmd/process_unix.go`), optionally prefixed by `lowPriorityLinux` (`nice -n 10`) or `lowPriorityDarwin` (`taskpolicy -c utility`) when `--low-priority` is passed.
3. Starts `keepAlive`, which heartbeats immediately (re-claiming an already-held lease does not extend its expiry), learns the hub-granted TTL via `leaseTTL` (10s timeout), and schedules renewals at `min(max(ttl/3, 1s), 60s)` (default `45s` if expiry is unknown). Transient failures retry with `min(cadence, max(left/3, 1s), left)` until `hub.ErrNotHolder` or `expiry` is reached.
4. On lease loss, `killCommand` sends `SIGKILL` to the entire worker process group (`-cmd.Process.Pid`) so orphaned grandchildren cannot keep using the resource; `Release` still runs on exit and reports the outcome.

## Wire & Tool Contract

The JSON contract (`schemaVersion: 1`, `api_version: 1`) is documented in [`docs/json-contract.md`](docs/json-contract.md). Every mutating verb supports `--dry-run` using read-only hub calls (`list --json`), and `doctor` checks `actor`, `config`, `coord`, and `hub` without performing any writes.
