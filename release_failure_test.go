package main

import (
	"encoding/json"
	"testing"
)

// E2E: a release the hub rejects must exit non-zero with an error envelope,
// not print "released" and exit 0 while the lease stays held.
func TestReleaseHubWriteFailureExitsNonZero(t *testing.T) {
	s := newSandbox(t, `case "$1" in
  list) echo '[{"id":"x-1","title":"Resource lease: a","status":"in_progress","assignee":"test-actor"}]' ;;
  update) echo "dolt locked" >&2; exit 1 ;;
esac`)
	out, errOut, code := s.run(nil, "release", "a", "--json")
	if code != 1 {
		t.Fatalf("exit %d, want 1\nstdout=%s\nstderr=%s", code, out, errOut)
	}
	var env struct {
		OK    bool `json:"ok"`
		Error struct {
			Reason   string `json:"reason"`
			ExitCode int    `json:"exitCode"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("stdout is not one JSON envelope: %v\n%s", err, out)
	}
	if env.OK || env.Error.Reason != "hub-failure" || env.Error.ExitCode != 1 {
		t.Errorf("envelope = %+v", env)
	}
}
