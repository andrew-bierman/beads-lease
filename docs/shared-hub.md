# Shared-hub setup and recovery

## First registration on a shared hub

Use the stock `agent-coordination/bin/coord` wrapper (qualified at `d4e00a1`), native Beads 1.3.4 build `7ef2fd05e`, and Dolt server 2.7.6. Every writer must reach the same writable TCP endpoint, database, and branch and share the same stable `issue_prefix`. Keep lookup, create, and claim on that route. Independently writable clones and branches cannot safely register resources through later Git sync.

During the maintenance window, pause first registrations and run these checks through the configured wrapper in each writer workspace:

```sh
coord version --json
coord dolt show --json
coord sql 'SELECT DATABASE() AS database_name, ACTIVE_BRANCH() AS branch_name, DOLT_VERSION() AS dolt_version' --json
coord config get issue_prefix --json
```

From each writer workspace, verify that the canonical TCP endpoint reaches the same writable Dolt primary. Confirm that each wrapper reports a reachable, non-embedded Dolt server and the expected host, port, database, branch, and prefix. Use a loopback endpoint only when all writers run on the same host.

Inspect any legacy duplicate titles using the task IDs in the ambiguity error (`coord show <id> --json`). Coordinate with the record owners and reconcile duplicates by ID until the registry has one matching title. Keep existing unique task IDs.

Set the authority marker in the authoritative database after verifying the route. Replace the example with the actual `host:port/database@branch` and read it back through each writer's wrapper:

```sh
coord config set lease.registry.authority 'hub.example:3307/leases@main'
coord config get lease.registry.authority --json
```

Before exposing any clone or replica to writers, remove its copied marker with `coord config unset lease.registry.authority` against that copy.

Resume first registrations after all writers have upgraded and the shared-hub proof passes for the deployed versions. Before rollback, pause first registrations and run `coord config unset lease.registry.authority`. Older binaries ignore this marker and can create a second task for a title, so keep the pause in place while mixed-version writers are active. Preserve the authoritative database and existing task IDs through the cutover.

### Shared-hub verification test

The opt-in integration proof uses `bd` and `dolt` on `PATH` and starts a throwaway loopback server. Set `BEADS_LEASE_TEST_COORD` to the stock wrapper path if it lives outside `~/Code/agent-coordination/bin/coord`:

```sh
BEADS_LEASE_TEST_REAL_HUB=1 go test -run '^TestSharedHubFirstRegistration$' -count=1 -v .
```

## Recovering after an acquisition timeout

When `--wait` expires:

- If the last reliable lookup showed another holder, acquisition reports `already-claimed` with the configured contention exit code (default `2`), the holder, and the expiry when available.
- If a claim started but could not be confirmed by the deadline, acquisition reports `claim-unconfirmed` with exit `1`. In that case `run` leaves the guarded command unstarted.
- A claim confirmed before the deadline still succeeds if a best-effort follow-up call (`show` or `note`) times out.

A hub write that was already in flight may still take effect after the local deadline. Registration creates the resource's hub task; ownership requires an active claim on that task.

After `claim-unconfirmed`, refresh the configured hub view if needed. For a legacy clone, run `<configured-coord> sync --json` using the same wrapper as the timed-out command. Then run `beads-lease status <resource>` against the same hub and compare the active holder with your configured actor before retrying or starting guarded work.

## Isolated hub and identity selection

- **Hub selection (`BEADS_LEASE_COORD`):** Point to an isolated `coord` wrapper via `BEADS_LEASE_COORD`. Resolution precedence is `BEADS_LEASE_COORD` > `BEADLE_COORD` > `FLEET_LEASE_COORD` > config `coordPath` > `~/Code/agent-coordination/bin/coord`.
- **Identity selection (`BEADS_ACTOR`):** Set `BEADS_ACTOR` per agent (configured via `actorEnv` with `BEADS_ACTOR` fallback). When unset, the identity defaults to `lease-<short hostname>`, so single-agent machines work without setup; multiple agents on one machine must set their own. Human clients and isolated callers must use their own distinct identity and never reuse another agent's identity.

## Guardrails

- The Beads hub is the only authority; `beads-lease` stores no state outside it.
- On Linux, [leasehold](https://github.com/chalkworth/leasehold) can sit underneath as optional capacity admission (queueing, sizing, containment). On macOS, Beads claims are the whole system.
- Follow the shared-hub setup above for cross-machine first registration. In legacy clone workflows, sync before claiming on another machine (`bin/coord sync --json`).
