# Security Policy

## Reporting a Vulnerability

Please report security issues privately through
[GitHub Security Advisories](https://github.com/andrew-bierman/beads-lease/security/advisories/new)
rather than opening a public issue.

Include the affected commit or release tag, reproduction steps or proof of concept, and the impact on lease fencing, configuration trust boundaries, or subprocess execution. You can expect an initial response within 7 days.

## Supported Versions

Security fixes apply to `main` and the latest tagged release.

## Security Model & Trust Boundaries

`beads-lease` executes a coordination hub wrapper (`coord`) and, under `beads-lease run`, executes user-supplied commands under lease supervision.

### 1. Project Configuration Isolation (`internal/config/`)

Untrusted git repositories must not be able to hijack executed binaries or forge actor identities when a user runs `beads-lease` inside a checkout:

- **Allow-listed project keys (`projectAllowed` in `internal/config/config.go`):** `.beads-lease/config.json` may override only `name`, `tagline`, `resourcePrefix`, `titlePrefix`, `defaultTTL`, `contentionExit`, `legacySurface`, and `protocolDoc`. Execution- and identity-sensitive keys (`coordPath`, `actorEnv`, `lowPriorityLinux`, `lowPriorityDarwin`) are ignored with a warning to stderr.
- **Filesystem ownership & symlink rejection (`FindProject`, `internal/config/owner_unix.go`):** Project config discovery stops below `$HOME` (and outside `$HOME` inspects only the current directory), uses `os.Lstat` to reject symlinks and non-regular files, and on Unix requires `st.Uid == os.Getuid()` with no group or world write bits (`mode & 0o022 == 0`).
- **Explicit config override:** Setting `BEADS_LEASE_CONFIG` (or legacy `BEADLE_CONFIG`) disables project-level config layering entirely.

### 2. Subprocess & Argument Boundaries (`internal/hub/`, `internal/cmd/`)

- **No shell interpolation:** All hub calls run via `exec.CommandContext(ctx, c.Coord, args...)` and supervised workers run via `exec.Command(execArgv[0], execArgv[1:]...)` directly without `sh -c`.
- **Trusted operator paths:** `BEADS_LEASE_COORD`, `coordPath`, `lowPriorityLinux`, and `lowPriorityDarwin` are trusted user-level configuration. Do not populate them from untrusted environment or repository inputs.
- **Hub task ID validation (`FindByTitleContext` in `internal/hub/hub.go`):** Task IDs returned by the hub are validated before reuse in subsequent `coord` invocations; empty IDs, IDs starting with `-` (CWE-88 flag injection), or IDs containing whitespace or control characters cause an immediate fail-closed `hub-failure`.
- **Title validation (`RegisterContext` in `internal/hub/registration.go`):** Rejects empty, untrimmed, invalid-UTF-8, or NUL-containing titles before constructing deterministic IDs or invoking `coord create`.

### 3. Lease Fencing & Ownership Guarantees

- **Actor identity (`BEADS_ACTOR`):** `hub.New()` pins `BEADS_ACTOR` in the process environment to the resolved actor (`config.Actor()`) so every `bd` invocation compares and records the exact same identity. Multiple concurrent agents on one machine **must** set distinct `BEADS_ACTOR` values; relying on the `lease-<short hostname>` default lets co-located processes share and release one another's claims.
- **Scoped expired-lease reclaim (`ReclaimContext` in `internal/hub/hub.go`):** `acquire` only invokes `bd reclaim` for a specific validated task ID after its lease expired strictly longer than the grace window, passing `--id <task> --older-than <grace> --any-replica --json`. Scoping prevents sweeping unrelated foreign leases, and `bd` re-checks expiry atomically before reverting so a concurrent heartbeat is never clobbered. The subsequent `--claim` remains a separate compare-and-swap write.
- **Conditional release (`Reopen` in `internal/hub/hub.go`):** Releases clear status and assignee in one atomic write guarded by `--if-assignee <holder>`. If another actor reclaimed the lease after expiry, `bd` exits `13` (`guardMismatchExit`) and `beads-lease` fails closed with `not-claim-holder` without clearing the new holder's claim.
- **Shared-hub authority qualification (`verifiedRegistryPrefix` in `internal/hub/registration.go`):** First registration fails closed unless the hub wrapper reaches a non-embedded TCP Dolt primary matching `lease.registry.authority` (`<host>:<port>/<database>@<branch>`) and qualified `bd`/`dolt` builds. This prevents split-brain duplicate lease registrations across clones or stale branches.
- **Uncertain claim fail-closed (`claim-unconfirmed`):** When `--wait` expires after a `coord update --claim` subprocess has started, `beads-lease` refuses to treat the lease as held and `beads-lease run` does not start the worker. Operators must inspect `beads-lease status <resource>` before retrying.

### 4. Worker Process-Group Containment (`internal/cmd/process_unix.go`)

- On Unix, `beads-lease run` places the supervised worker in its own process group (`SysProcAttr{Setpgid: true}`).
- When `keepAlive` detects lease loss (explicit `ErrNotHolder` or expiry without successful renewal), `killCommand` sends `SIGKILL` to `-cmd.Process.Pid` so backgrounded worker subshells and child jobs cannot continue mutating a shared resource after ownership is lost.
- Note that `beads-lease` enforces cooperative process-group fencing, not OS container/namespace sandboxing; pair with cgroups or [leasehold](https://github.com/chalkworth/leasehold) on Linux when hard resource isolation is required.
