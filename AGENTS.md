# Beads Lease agent notes

- Run `go test ./...` for CLI changes. The sandbox in `main_test.go` verifies
  exit codes and JSON envelopes with an isolated `coord` wrapper. Use a
  throwaway Beads hub and distinct actor identities for tests that depend on
  actual claims, renewal, reclaim, or sync behavior.
- Check [published releases](https://github.com/andrew-bierman/beads-lease/releases)
  and the rig's open tasks before opening release work. README install
  guidance can lag an existing tag, and a green archive build does not
  exercise legacy upgrade or rollback.
- Record the exact candidate SHA and supported `coord`/`bd` versions with
  go-live evidence so the release owner can reproduce the results.
