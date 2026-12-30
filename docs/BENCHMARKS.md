# Benchmarks & Performance Budgets

`beads-lease` is an interactive and automation CLI whose wall-clock latency is dominated by subprocess round-trips through `bin/coord` (`bd` + Dolt TCP server) rather than Go CPU time. This document defines the hot paths, target budgets, and reproducible measurement procedures.

## Hot-Path Call Counts

Each CLI verb issues a bounded number of `coord` invocations (`internal/hub/hub.go`, `internal/lease/lease.go`):

| Verb / Scenario | `coord` calls (happy path) | Notes |
| --- | --- | --- |
| `status <resource>` / `list` | `1` (`list --all --limit 0 --json` or `list --json`) | Scales linearly with total hub issue count (`O(N)` JSON parse). |
| `acquire` (existing task, free) | `4` (`list`, `update --claim`, `show`, `note`) | `show` and `note` are best-effort within `--wait` budget. |
| `acquire` (first registration) | `9` (`list` + 5 qualification probes + `create` + confirm `list` + `update --claim` + optional `show`/`note`) | Paid once per resource name across the hub lifetime (`internal/hub/registration.go`). |
| `acquire --wait <d>` (contended) | `1` `list` every `5s` + `1` `sync` every `30s` (6th poll) | Fixed `5s` poll interval (`waitForAcquirePoll`); stops immediately on `ctx.Done()` or `SIGINT`/`SIGTERM`. |
| `heartbeat` | `3` (`list`, `heartbeat`, `show`) | `run`'s `keepAlive` loop sends `heartbeat` directly (1 call per cadence, plus 1 initial `show` in `leaseTTL` to discover granted TTL). |
| `release` | `3` (`list`, `update --if-assignee`, `note`) | Atomic guard avoids TOCTOU race; `note` is best-effort. |
| `doctor` | `1` (`list --json`, 10s cap) | Local `actor`/`config`/`coord` checks do zero subprocesses. |

## Target Latency & Contention Budgets

Measured against a local/LAN non-embedded Dolt TCP server (2.7.6) with <= 500 hub issues:

| Operation | p50 target | p95 target | Failure / Saturation Signal |
| --- | --- | --- | --- |
| Fake-coord CLI dispatch (`cmd.Execute` overhead) | < 2 ms | < 5 ms | Regressions in `config.Resolve` or Cobra startup |
| `status` / `list` (live TCP Dolt hub) | < 120 ms | < 300 ms | Hub list growth (`--all --limit 0`) or Dolt lock contention |
| `acquire` (uncontended, pre-registered) | < 400 ms | < 900 ms | Slow `bd update --claim` or serial Dolt commits |
| `acquire` (N=8 concurrent contenders, same resource) | 1 winner < 600 ms; 7 losers exit `2` < 600 ms | < 1.2 s | Duplicate `claim-unconfirmed` (exit `1`) indicates `--wait` budget too tight for hub latency |
| `heartbeat` (inside `run` `keepAlive`) | < 120 ms | < 300 ms | `heartbeat failed, retrying` warnings on stderr |
| `release` (atomic `--if-assignee`) | < 300 ms | < 700 ms | Unexpected `hub-failure` instead of `0` or `2` |
| `run` lease-loss kill latency (`killCommand` to process-group exit) | < 50 ms | < 250 ms | Orphaned grandchildren ignoring `SIGTERM` (handled via `SIGKILL` to `-pgid`) |

### Renewal Cadence Math (`internal/cmd/run.go`)

- First heartbeat runs immediately (`next = 0`) because re-claiming an already-held lease does not extend `bd`'s expiry.
- Steady-state cadence: `clamp(ttl / 3, 1s, 60s)` (or `45s` when `leaseTTL` cannot read an expiry).
- Retry cadence after transient failure: `min(cadence, max(remaining/3, 1s), remaining)` so multiple renewal retries occur before expiry while keeping Dolt QPS bounded to at most 1 heartbeat/s per active worker during outages.
- `runContext` caps `cmd.WaitDelay` to `maxOutputDrain = 25ms` on timed claims to avoid tail stalls from leaked stderr file descriptors.

## Reproducible Measurement Methodology

### 1. In-Process Overhead & Contention Micro-Harness

Measure pure Go + fake-`coord` overhead without Dolt variance (keep CPU load gentle with `-p 3`):

```sh
export TMPDIR=~/.cache/beads-lease/tmp && mkdir -p "$TMPDIR"
nice -n 10 go test -p 3 -count=5 -v -run 'TestAcquire|TestWaitDeadline|TestRunProcessGroup' ./...
```

To profile JSON parsing or config resolution under repeated calls, add or run Go benchmarks with:

```sh
nice -n 10 go test -run='^$' -bench=. -benchmem -count=5 ./internal/...
```

### 2. Live Hub Contention & Renewal Harness

Run against a **throwaway** loopback Dolt hub (never a production hub) with distinct `BEADS_ACTOR` values:

```sh
export TMPDIR=~/.cache/beads-lease/tmp && mkdir -p "$TMPDIR"
# 1. Measure first-registration qualification & concurrent race proof
BEADS_LEASE_TEST_REAL_HUB=1 go test -run '^TestSharedHubFirstRegistration$' -count=1 -v .

# 2. Measure N-way acquire contention against an isolated coord wrapper
export BEADS_LEASE_COORD=/path/to/throwaway/bin/coord
for i in $(seq 1 8); do
  (
    start=$(python3 -c 'import time; print(int(time.time()*1000))')
    BEADS_ACTOR="bench-agent-$i" beads-lease acquire bench-slot --json >/dev/null
    rc=$?
    end=$(python3 -c 'import time; print(int(time.time()*1000))')
    echo "agent=$i rc=$rc ms=$((end-start))"
  ) &
done
wait
```

Verify that exactly **one** process exits `0`, seven exit `2` (`already-claimed`), and zero exit `1` (`hub-failure` or `claim-unconfirmed`). Record the `bd` build, Dolt server version, hub issue count, and host CPU/OS alongside any benchmark results.
