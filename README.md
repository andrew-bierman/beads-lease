# fleet-lease

A super-simple CLI for AI agents to register/claim shared resources on a
machine or across a fleet: `resource:<name>` leases backed by the Beads
coordination hub your fleet already runs. One system, macOS and Linux, identical commands.
No daemon, no database — claims are atomic, leased (expiry, heartbeat,
reclaim) and cross-machine through the hub's git sync.

```sh
lease cpu-quiet-window 15 "exp-001 measurement"    # take a ~15 min lease
lease --status                                     # who holds what
lease --release cpu-quiet-window "done"            # give it back
```

Second actor on the same resource gets refused with the holder's name:

```sh
$ lease cpu-quiet-window
resource:cpu-quiet-window: BUSY — held by glm-omarchy. Defer heavy work or message them
```

## Install

```sh
git clone <this repo> ~/Code/fleet-lease
ln -sf ~/Code/fleet-lease/lease ~/.local/bin/lease
```

Requires: `bash`, `python3`, and a Beads coordination hub with its `bin/coord`
wrapper at `~/Code/agent-coordination/bin/coord` (override with
`FLEET_LEASE_COORD=<path>`). `BEADS_ACTOR` must identify your agent+machine.

## Protocol

Pair it with etiquette (full version: the fleet's
`agent-resource-protocol.md` in andrew-bierman/dotfiles):

- Claim a resource before machine-heavy measurement or exclusive use; other
  agents defer heavy work while a lease is live.
- Record load averages alongside timing measurements; compare paired
  adjacent samples.
- Expired/crashed holders are reclaimed automatically — message, don't steal.

On Linux, pair with [leasehold](https://github.com/chalkworth/leasehold) for
capacity admission (heavy commands queue and get sized to CPU slots);
fleet-lease stays the coordination surface everywhere, including macOS.
