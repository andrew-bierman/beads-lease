package lease

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/hub"
)

func writeCoord(t *testing.T, body string) *hub.Client {
	t.Helper()
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "coord")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &hub.Client{Coord: wrapper}
}

// A release whose hub writes fail must not report success: the lease would
// still be held while the caller believes it is free.
func TestReleaseReportsHubWriteFailures(t *testing.T) {
	for _, tc := range []struct{ name, failOn string }{
		{"status update fails", `--status`},
		{"assignee clear fails", `--assignee`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BEADS_ACTOR", "agent-a")
			c := writeCoord(t, `
case "$1" in
  list) echo '[{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"agent-a"}]' ;;
  note) ;;
  update) case "$*" in *`+tc.failOn+`*) echo boom >&2; exit 1 ;; esac ;;
esac`)
			err := Release(c, Normalize("slot"), "done")
			if err == nil {
				t.Fatal("Release returned nil although the hub rejected the write")
			}
			if !strings.Contains(err.Error(), "boom") {
				t.Errorf("error %q does not carry the hub diagnostic", err)
			}
		})
	}
}

// Rows must not panic when titlePrefix has no colon, and must derive the
// resource name from the configured prefix rather than the first colon.
func TestRowsHonorsConfiguredTitlePrefix(t *testing.T) {
	old := TitlePrefix
	t.Cleanup(func() { TitlePrefix = old })
	for _, tc := range []struct{ prefix, title, want string }{
		{"Lease ", "Lease gpu", "resource:gpu"},
		{"Lease:Res ", "Lease:Res gpu:0", "resource:gpu:0"},
	} {
		TitlePrefix = tc.prefix
		c := writeCoord(t, `echo '[{"id":"x-1","title":"`+tc.title+`","status":"open"}]'`)
		rows, err := Rows(c)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Resource != tc.want {
			t.Errorf("prefix %q: rows = %+v, want resource %q", tc.prefix, rows, tc.want)
		}
	}
}

func TestNormalizeTrimsAfterPrefix(t *testing.T) {
	if got := Normalize("resource: gpu").Key; got != "gpu" {
		t.Errorf("Key = %q, want gpu: the same resource must map to one lease", got)
	}
}

// Losing the claim to another actor between lookup and claim is ordinary
// contention: --wait must keep waiting instead of giving up early.
func TestAcquireKeepsWaitingAfterLosingClaimRace(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	t.Setenv("STATE", t.TempDir())
	c := writeCoord(t, `
case "$1" in
  list) echo '[{"id":"x-slot","title":"Resource lease: slot","status":"open"}]' ;;
  update)
    if [ ! -f "$STATE/raced" ]; then : > "$STATE/raced"; echo 'issue already claimed by agent-b' >&2; exit 1; fi ;;
  show) echo '{"id":"x-slot","status":"in_progress","assignee":"agent-a"}' ;;
esac`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	polls := 0
	task, err := acquire(ctx, c, Normalize("slot"), time.Minute, "", func(context.Context) bool { polls++; return true })
	if err != nil || Holder(task) != "agent-a" || polls != 1 {
		t.Fatalf("acquire = (%+v, %v) after %d polls, want the claim on the second try", task, err, polls)
	}
}
