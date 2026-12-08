package lease

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		if line != "list --json" {
			t.Fatalf("dry-run invoked non-read command %q", line)
		}
	}
}
