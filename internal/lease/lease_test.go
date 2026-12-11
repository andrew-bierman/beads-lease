package lease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/hub"
)

func TestAcquireWaitDeadlinePolling(t *testing.T) {
	const list = "list --all --limit 0 --json"
	const sync = "sync --json"
	for _, tc := range []struct {
		name      string
		mode      string
		releaseAt int
		expireAt  int
		wantPolls int
		wantCalls []string
	}{
		{"release before expiration", "", 1, 0, 1, []string{list, list, "update x-slot --claim --json", "show x-slot --json", "note x-slot reserved ~1m by agent-a"}},
		{"release after expiration", "", 1, 1, 1, []string{list}},
		{"sync on sixth poll", "release-on-sync", 0, 0, 6, []string{list, list, list, list, list, list, sync, list, "update x-slot --claim --json", "show x-slot --json", "note x-slot reserved ~1m by agent-a"}},
		{"expiration on sixth poll", "", 0, 6, 6, []string{list, list, list, list, list, list}},
		{"stalled poll", "stall-poll", 0, 0, 1, []string{list, list}},
		{"stalled sync", "stall-sync", 0, 0, 6, []string{list, list, list, list, list, list, sync}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BEADS_ACTOR", "agent-a")
			t.Setenv("TEST_MODE", tc.mode)
			dir := t.TempDir()
			t.Setenv("TEST_STATE", dir)
			wrapper := filepath.Join(dir, "coord")
			const body = `#!/bin/sh
set -eu
echo "$*" >> "$TEST_STATE/log"
case "$1" in
  list)
    if [ "$TEST_MODE" = stall-poll ] && [ -f "$TEST_STATE/observed" ]; then
      : > "$TEST_STATE/stalled"
      exec sleep 5
    fi
    : > "$TEST_STATE/observed"
    if [ -f "$TEST_STATE/released" ]; then
      echo '[{"id":"x-slot","title":"Resource lease: slot","status":"open"}]'
    else
      echo '[{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"agent-b","lease_expires_at":"2099-01-01T00:00:00Z"}]'
    fi ;;
  sync)
    if [ "$TEST_MODE" = stall-sync ]; then
      : > "$TEST_STATE/stalled"
      exec sleep 5
    fi
    : > "$TEST_STATE/released"
    exit 18 ;;
  update) [ -f "$TEST_STATE/released" ]; : > "$TEST_STATE/claimed" ;;
  show) echo '{"id":"x-slot","status":"in_progress","assignee":"agent-a"}' ;;
  note) ;;
  *) exit 99 ;;
esac
`
			if err := os.WriteFile(wrapper, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
			defer cancel()
			polls := 0
			start := time.Now()
			task, err := acquire(ctx, &hub.Client{Coord: wrapper}, Normalize("slot"), time.Minute, "", func(ctx context.Context) bool {
				polls++
				if polls == tc.expireAt {
					<-ctx.Done()
				}
				if polls == tc.releaseAt {
					if err := os.WriteFile(filepath.Join(dir, "released"), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				// Let acquire check the absolute deadline even when the poll wins.
				return true
			})
			if elapsed := time.Since(start); elapsed >= 3*time.Second {
				t.Fatalf("acquire took %s with a 750ms budget", elapsed)
			}
			if polls != tc.wantPolls {
				t.Errorf("poll count = %d, want %d", polls, tc.wantPolls)
			}
			if tc.name == "release before expiration" || tc.mode == "release-on-sync" {
				if err != nil || task.ID != "x-slot" || Holder(task) != "agent-a" {
					t.Fatalf("acquire after release = (%+v, %v)", task, err)
				}
				if _, err := os.Stat(filepath.Join(dir, "claimed")); err != nil {
					t.Fatal(err)
				}
			} else {
				var e *cliutil.E
				if !errors.As(err, &e) || e.Reason != "already-claimed" ||
					!strings.Contains(e.Msg, "agent-b (expires in ") {
					t.Fatalf("acquire error = %v, want last observed holder and expiry", err)
				}
				if _, err := os.Stat(filepath.Join(dir, "claimed")); !os.IsNotExist(err) {
					t.Fatalf("claim marker after expiration: %v", err)
				}
			}
			if strings.HasPrefix(tc.mode, "stall-") {
				if _, err := os.Stat(filepath.Join(dir, "stalled")); err != nil {
					t.Fatalf("stall did not start: %v", err)
				}
			}
			raw, err := os.ReadFile(filepath.Join(dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			if calls := strings.Split(strings.TrimSpace(string(raw)), "\n"); !slices.Equal(calls, tc.wantCalls) {
				t.Errorf("coord calls = %q, want %q", calls, tc.wantCalls)
			}
		})
	}
}

func TestAcquireWaitDeadlineFreeAtClaimBoundary(t *testing.T) {
	c, logPath := writeFakeCoord(t, "[]")
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := claimResolved(ctx, c, Normalize("slot"), hub.Task{ID: "x-slot", Status: "open"}, time.Minute, "agent-a", "")
	var e *cliutil.E
	if !errors.As(err, &e) || e.Code != cliutil.ExitInternal || e.Reason != "hub-failure" ||
		!strings.Contains(e.Msg, "before command start") {
		t.Fatalf("expired claim for free task = %v, want pre-claim hub failure", err)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("claim reached wrapper after deadline: %v", err)
	}
}

func TestNormalize(t *testing.T) {
	for _, in := range []string{"cpu-q", "resource:cpu-q", " resource:cpu-q "} {
		if got := Normalize(in); got.Key != "cpu-q" {
			t.Errorf("Normalize(%q).Key = %q", in, got.Key)
		}
	}
	if got := Normalize("cpu-q").ID(); got != "resource:cpu-q" {
		t.Errorf("ID() = %q", got)
	}
	if got := Normalize("cpu-q").Title(); got != "Resource lease: cpu-q" {
		t.Errorf("Title() = %q", got)
	}
}

func writeFakeCoord(t *testing.T, listJSON string) (*hub.Client, string) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "coord.log")
	jsonPath := filepath.Join(dir, "list.json")
	if err := os.WriteFile(jsonPath, []byte(listJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(dir, "coord")
	script := "#!/bin/sh\necho \"$*\" >> \"" + logPath + "\"\nif [ \"$1\" = \"list\" ]; then cat \"" + jsonPath + "\"; exit 0; fi\necho \"unexpected write verb: $1\" >&2\nexit 99\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return &hub.Client{Coord: scriptPath}, logPath
}

func TestDryRunReadOnlyContract(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	listJSON := `[
		{"id":"bl-1","title":"Resource lease: free-slot","assignee":null,"status":"open"},
		{"id":"bl-2","title":"Resource lease: owned-slot","assignee":"agent-a","status":"in_progress","lease_expires_at":"2099-01-01T00:00:00Z"},
		{"id":"bl-3","title":"Resource lease: busy-slot","assignee":"agent-b","status":"in_progress","lease_expires_at":"2099-01-01T00:00:00Z"},
		{"id":"bl-4","title":"Resource lease: stale-slot","assignee":"agent-b","status":"open"},
		{"id":"bl-5","title":"Resource lease: stale-own-slot","assignee":"agent-a","status":"open"}
	]`
	c, logPath := writeFakeCoord(t, listJSON)

	if _, found, err := AcquireDryRun(c, Normalize("new-slot")); err != nil || found {
		t.Fatalf("AcquireDryRun(unregistered) = (%v, %v), want (false, nil)", found, err)
	}
	if task, found, err := AcquireDryRun(c, Normalize("free-slot")); err != nil || !found || task.ID != "bl-1" {
		t.Fatalf("AcquireDryRun(free) = (%+v, %v, %v)", task, found, err)
	}
	if task, found, err := AcquireDryRun(c, Normalize("owned-slot")); err != nil || !found || task.ID != "bl-2" {
		t.Fatalf("AcquireDryRun(owned) = (%+v, %v, %v)", task, found, err)
	}
	if task, found, err := AcquireDryRun(c, Normalize("stale-slot")); err != nil || !found || task.ID != "bl-4" {
		t.Fatalf("AcquireDryRun(stale) = (%+v, %v, %v)", task, found, err)
	}
	if _, _, err := AcquireDryRun(c, Normalize("busy-slot")); err == nil {
		t.Fatal("AcquireDryRun(busy) expected contention error")
	}

	if task, err := ReleaseDryRun(c, Normalize("owned-slot")); err != nil || task.ID != "bl-2" {
		t.Fatalf("ReleaseDryRun(owned) = (%+v, %v)", task, err)
	}
	if _, err := ReleaseDryRun(c, Normalize("new-slot")); err == nil {
		t.Fatal("ReleaseDryRun(unregistered) expected not-yours error")
	}
	if _, err := ReleaseDryRun(c, Normalize("free-slot")); err == nil {
		t.Fatal("ReleaseDryRun(free) expected not-yours error")
	}
	if _, err := ReleaseDryRun(c, Normalize("busy-slot")); err == nil {
		t.Fatal("ReleaseDryRun(busy) expected not-yours error")
	}

	if task, err := HeartbeatDryRun(c, Normalize("owned-slot")); err != nil || task.ID != "bl-2" {
		t.Fatalf("HeartbeatDryRun(owned) = (%+v, %v)", task, err)
	}
	if _, err := HeartbeatDryRun(c, Normalize("new-slot")); err == nil {
		t.Fatal("HeartbeatDryRun(unregistered) expected not-yours error")
	}
	if _, err := HeartbeatDryRun(c, Normalize("stale-own-slot")); err == nil {
		t.Fatal("HeartbeatDryRun(stale-own) expected claim-lost error")
	}
	if _, err := HeartbeatDryRun(c, Normalize("busy-slot")); err == nil {
		t.Fatal("HeartbeatDryRun(busy) expected not-yours error")
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if line != "list --all --limit 0 --json" {
			t.Fatalf("dry-run invoked non-read command %q", line)
		}
	}
}

func TestResolveUsesCompleteRegistry(t *testing.T) {
	tasks := make([]hub.Task, 125)
	for i := range tasks {
		tasks[i] = hub.Task{ID: fmt.Sprintf("bl-%d", i), Title: fmt.Sprintf("Resource lease: other-%d", i)}
	}
	// The requested title sorts beyond a default page, is closed, and uses
	// a legacy spelling with a Unicode case-fold variant of K.
	tasks = append(tasks, hub.Task{ID: "bl-legacy", Title: "  RESOURCE LEASE: KEY  ", Status: "closed"})
	raw, err := json.Marshal(tasks)
	if err != nil {
		t.Fatal(err)
	}
	c, logPath := writeFakeCoord(t, string(raw))
	task, fresh, err := Resolve(c, Normalize("key"))
	if err != nil || fresh || task.ID != "bl-legacy" || task.Status != "closed" {
		t.Fatalf("Resolve(key) = (%+v, %v, %v), want the original closed record", task, fresh, err)
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(calls)); got != "list --all --limit 0 --json" {
		t.Errorf("coord calls = %q, want exactly one complete list", got)
	}
}

func TestResolveRejectsInvalidRegistry(t *testing.T) {
	for _, tc := range []struct {
		name, output, message string
	}{
		{"invalid JSON", "[", "could not parse hub list output"},
		{"wrong JSON shape", "{}", "could not parse hub list output"},
		{"null list", "null", "expected an array"},
		{"null row", "[null]", "expected a task object"},
		{"missing title", `[{"id":"bl-legacy"}]`, "missing or empty title"},
		{"null title", `[{"id":"bl-legacy","title":null}]`, "missing or empty title"},
		{"missing ID", "[{\"title\":\"Resource lease: key\"}]", "unusable task ID"},
		{"blank ID", "[{\"id\":\" \",\"title\":\"Resource lease: key\"}]", "unusable task ID"},
		{"flag instead of ID", "[{\"id\":\"--all\",\"title\":\"Resource lease: key\"}]", "unusable task ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, logPath := writeFakeCoord(t, tc.output)
			_, _, err := Resolve(c, Normalize("key"))
			var hubErr *cliutil.E
			if !errors.As(err, &hubErr) || hubErr.Code != cliutil.ExitInternal ||
				hubErr.Reason != "hub-failure" || !strings.Contains(hubErr.Msg, tc.message) {
				t.Fatalf("Resolve(key) error = %v, want hub-failure containing %q", err, tc.message)
			}
			calls, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(string(calls)); got != "list --all --limit 0 --json" {
				t.Errorf("coord calls = %q, want exactly one complete list", got)
			}
		})
	}
}
