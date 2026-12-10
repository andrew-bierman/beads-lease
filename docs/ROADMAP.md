# Beads Lease go-live roadmap

Go-live means the fleet can upgrade to a supported release, share a single
lease per resource, and retry or roll back without disturbing another
holder. Verify that against an isolated hub before rolling out to the fleet.

## Baseline

- [v0.3.1](https://github.com/andrew-bierman/beads-lease/releases/tag/v0.3.1)
  publishes Linux and macOS archives for amd64 and arm64, with SHA256SUMS.
  It includes write previews, the version 1 JSON contract, project config,
  and the hostname-based actor default.
- Main at `6db128e` adds heartbeat preview and contention receipt coverage
  and passed [Linux and macOS CI](https://github.com/andrew-bierman/beads-lease/actions/runs/48541426697).
- The Dec. 10 backlog review found no open GitHub issues, milestones, or
  pull requests. The rig already tracks guarded release, child cleanup on
  renewal failure, error classification, release receipts, packaged-binary
  verification against Board Beads, and release archive verification.

## Launch gates in order

1. **Prove lease ownership.** Complete the queued holder-conditional release
   and renewal-failure cleanup. Close the separate first-registration race.
   `internal/lease/lease.go` currently looks up the resource by title before
   `internal/hub/hub.go` creates it. Verify concurrent first claims converge
   on one task and only one actor can hold it. Check that existing resource
   records keep their IDs and that ambiguous duplicates fail closed.
2. **Prove caller-visible behavior.** Finish the queued error and receipt
   work, keeping the v1 envelopes and read-only previews. Enforce the
   advertised `--wait` limit in `internal/lease/lease.go` and its hub calls.
   Exercise sub-poll waits, stalled coordination calls, and the case where a
   resource becomes free just before or after the deadline.
3. **Verify the candidate and rehearse rollout.** Run the existing
   packaged-binary and archive checklists against the same main SHA. Rehearse
   upgrading from Beadle and rolling back with distinct identities against
   an isolated hub. Run the legacy `lease` entry point, preserve the default
   resource namespace and config compatibility, and confirm the existing
   holder and task ID survive each binary switch.

## Release decision

- Require merged fixes, green Linux and macOS CI on the candidate SHA, and
  recorded isolated-hub results. Use the supported `coord` and `bd`
  versions that will run in the fleet.
- Build the four archives with `make cross` and verify `dist/SHA256SUMS`.
  The release owner tags the verified SHA and records the release workflow
  and published assets. See [the release workflow](../.github/workflows/release.yml).
- Pilot one Linux and one macOS installation after the upgrade and rollback
  rehearsal passes. Hold broader adoption on duplicate task IDs, ownership
  mismatches, expired waits that start work, or a failed rollback.
