package lease

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/hub"
)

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
