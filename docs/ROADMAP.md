# Beads Lease go-live roadmap

Go-live means the fleet can upgrade to a supported release, share a single lease per resource, and retry or roll back without disturbing another holder. Verify that against an isolated hub before rolling out to the fleet.

## Baseline

- [v0.3.1](https://github.com/andrew-bierman/beads-lease/releases/tag/v0.3.1) publishes Linux and macOS archives for amd64 and arm64, with `SHA256SUMS`. It includes write previews, the version 1 JSON contract, project config, and the hostname-based actor default.
- `main` at `f1357e7` adds:
  - heartbeat preview and contention receipt coverage (`6db128e`, #17)
  - atomic first registration with duplicate-title ambiguity refusal and the shared-hub proof `TestSharedHubFirstRegistration` (`18a6dda`, #19)
  - refusal of lease operations on closed registry tasks (`0e3bfc1`, #20)
  - single-deadline `--wait` enforcement across lookups, polling, sync, and claim (`f1357e7`, #21)
- Remaining rig work covers holder-conditional release, child process cleanup on renewal failure, error classification and release receipts, packaged-binary verification against Board Beads, and release archive verification.

## Launch gates in order

1. **Prove lease ownership.**
   - Done on `main`: atomic first registration (`internal/hub/registration.go`) with concurrent first-claim convergence, preserved existing task IDs, fail-closed duplicate detection, and closed-task refusal (#19, #20).
   - Remaining: complete holder-conditional release and child process cleanup on renewal failure.
2. **Prove caller-visible behavior.**
   - Done on `main`: single `--wait` acquisition deadline enforced in `internal/lease/lease.go` and `internal/hub/hub.go`, including sub-poll waits, stalled coordination calls, and boundary timing (#21).
   - Remaining: finish queued error classification and release receipt work while keeping v1 envelopes and read-only previews.
3. **Verify the candidate and rehearse rollout.**
   - Run the packaged-binary and archive checklists against the same `main` SHA.
   - Rehearse upgrading from Beadle and rolling back with distinct identities against an isolated hub.
   - Run the legacy `lease` entry point, preserve the default resource namespace and config compatibility, and confirm the existing holder and task ID survive each binary switch.

## Release decision

- Require merged fixes, green Linux and macOS CI on the candidate SHA, and recorded isolated-hub results using the supported `coord` and `bd` versions that will run in the fleet.
- Build the four archives with `make cross` and verify `dist/SHA256SUMS`. The release owner tags the verified SHA and records the release workflow and published assets. See [the release workflow](../.github/workflows/release.yml).
- Pilot one Linux and one macOS installation after the upgrade and rollback rehearsal passes. Hold broader adoption on duplicate task IDs, ownership mismatches, expired waits that start work, or a failed rollback.
