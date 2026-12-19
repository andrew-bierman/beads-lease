# Migration and compatibility

## Upgrading from Beadle

The CLI formerly named Beadle is now `beads-lease`. Install the binary from the [latest release](https://github.com/andrew-bierman/beads-lease/releases/latest), with `go install github.com/andrew-bierman/beads-lease@latest`, or with `make install` from a clone.

Existing environment variables and config paths remain supported during upgrades:

- `BEADLE_CONFIG` and `BEADLE_COORD` are still accepted. `BEADS_LEASE_CONFIG` and `BEADS_LEASE_COORD` take precedence when set.
- When no config path env var is set, `~/.config/beads-lease/config.json` takes precedence, falling back to `~/.config/beadle/config.json` if the new file is absent.
- Beads resource records (`resource:<name>`, titled `Resource lease: <name>`) are unchanged, so active claims and task IDs survive upgrading or rolling back.
- The binary's help text follows the name it is invoked as (`argv[0]`), and display identity (`name`, `tagline`, prefixes) is configurable in `config.json`.

## Legacy `lease` CLI compatibility

With `legacySurface: true` (the default), the older `lease` invocation forms remain supported:

```sh
beads-lease <resource> [minutes] [note...]
beads-lease --status [resource]
beads-lease --release <resource> [note...]
```

To keep invoking the binary as `lease`, symlink or alias `lease` to `beads-lease`.

## Differences from `worklease`

[worklease](https://github.com/brettinternet/worklease) is the CLI design reference.

Adopted:

- Verb set: `acquire`, `release`, `status`, `list`, `heartbeat`, `run`
- Short flags: `-r`, `-t`, `-w`, `-m`, `-j`, `-f`
- Exit code families, JSON envelope with stable `error.reason` values, relative expiry display, and `run` supervision semantics

Omitted:

- Any second authority (local SQLite handles or a TLS/invite remote server), because the Beads hub is canonical
- TUI, MCP server, shell completions, `watch`/`events`/`history` (covered by `bd` notes and hub history), `transfer`/`checkpoint`/`replace-file`/operation replay (covered by `bd` claims and notes), and provider policies
