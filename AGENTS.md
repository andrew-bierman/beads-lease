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

## Releases

Nobody picks a version number or pushes a tag. When a merge to `main` contains a
fix or a feature and CI passes on that commit,
[version.yml](.github/workflows/version.yml) tags it with the next version and
starts [release.yml](.github/workflows/release.yml), which builds the archives and
publishes the GitHub release.

- A feature or a breaking change raises the minor number, and any other change
  that ships raises the patch. Merges with only docs, tests or CI commits release
  nothing. The commit subjects decide: see the
  [table](https://github.com/andrew-bierman/.github#versionyml).
- To choose the next number yourself, raise `start` in
  [version.json](.github/version.json) in a PR.
