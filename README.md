# fleet-lease (retired → beadle)

The fleet resource-lease CLI moved to **beadle** (`~/Code/beadle`): the same
Beads hub authority (bd remains the single source of truth) behind a
worklease-inspired Go CLI — `acquire`/`release`/`status`/`list`/`heartbeat`
/`run`, JSON envelopes, real bd lease TTLs with heartbeat supervision.

The `lease` script in this repo still works as a no-Go fallback; the
dotfiles `bin/lease` shim prefers the beadle binary when it is built. New
work happens in beadle; this repo is kept for the fallback and the v0.1
history.

## Lease TTL caveat

The minutes argument is **advisory** — it is recorded on the claim, but the
underlying bd lease expires on its own short default. For long windows,
renew with `bd heartbeat`, or wrap the whole job in
`lease run <resource> -t <minutes> -- <cmd>` (claim → exec → release, exit
code forwarded, refuses with the holder's name if busy).
