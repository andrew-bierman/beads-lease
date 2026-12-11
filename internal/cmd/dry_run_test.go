package cmd

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
)

func setupFakeCoordCLI(t *testing.T, listJSON string) string {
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
	t.Setenv("BEADS_LEASE_CONFIG", filepath.Join(dir, "missing-config.json"))
	t.Setenv("BEADS_LEASE_COORD", scriptPath)
	t.Setenv("BEADS_ACTOR", "human-ui-test")
	return logPath
}

func runCapture(t *testing.T, args []string) (int, string) {
	t.Helper()
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := Execute(args)
	_ = w.Close()
	os.Stdout = origStdout
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	return code, string(out)
}

func TestDryRunJSONEnvelopesAndExitCodes(t *testing.T) {
	listJSON := `[
		{"id":"bl-owned","title":"Resource lease: cpu-window","assignee":"human-ui-test","status":"in_progress","lease_expires_at":"2099-01-01T00:00:00Z"},
		{"id":"bl-other","title":"Resource lease: deploy-slot","assignee":"agent-x","status":"in_progress","lease_expires_at":"2099-01-01T00:00:00Z"}
	]`
	logPath := setupFakeCoordCLI(t, listJSON)

	// acquire --dry-run on unregistered resource
	code, out := runCapture(t, []string{"acquire", "bench-box", "-t", "20m", "-m", "preview check", "--dry-run", "--json"})
	if code != cliutil.ExitOK {
		t.Fatalf("acquire dry-run code = %d, want 0; out=%s", code, out)
	}
	var acq cliutil.Envelope
	if err := json.Unmarshal([]byte(out), &acq); err != nil {
		t.Fatalf("unmarshal acquire dry-run: %v; out=%s", err, out)
	}
	if !acq.OK || !acq.DryRun || acq.Operation != "acquire" || acq.Resource != "resource:bench-box" || acq.Holder != "human-ui-test" || acq.TTL != "20m" || acq.Note != "preview check" {
		t.Fatalf("unexpected acquire envelope: %+v", acq)
	}

	// acquire --dry-run on busy resource returns exit 2 with dryRun: true
	code, out = runCapture(t, []string{"acquire", "deploy-slot", "--dry-run", "--json"})
	if code != cliutil.ExitContention {
		t.Fatalf("acquire busy dry-run code = %d, want %d; out=%s", code, cliutil.ExitContention, out)
	}
	var busy cliutil.Envelope
	if err := json.Unmarshal([]byte(out), &busy); err != nil {
		t.Fatalf("unmarshal acquire busy dry-run: %v", err)
	}
	if busy.OK || !busy.DryRun || busy.Error == nil || busy.Error.Reason != "already-claimed" || busy.Error.ExitCode != cliutil.ExitContention {
		t.Fatalf("unexpected busy envelope: %+v", busy)
	}

	// heartbeat --dry-run on owned active resource
	code, out = runCapture(t, []string{"heartbeat", "cpu-window", "--dry-run", "--json"})
	if code != cliutil.ExitOK {
		t.Fatalf("heartbeat dry-run code = %d, want 0; out=%s", code, out)
	}
	var hb cliutil.Envelope
	if err := json.Unmarshal([]byte(out), &hb); err != nil {
		t.Fatalf("unmarshal heartbeat dry-run: %v", err)
	}
	if !hb.OK || !hb.DryRun || hb.Operation != "heartbeat" || hb.Resource != "resource:cpu-window" || hb.TaskID != "bl-owned" {
		t.Fatalf("unexpected heartbeat envelope: %+v", hb)
	}

	// release --dry-run on owned resource with reason
	code, out = runCapture(t, []string{"release", "cpu-window", "-m", "done testing", "--dry-run", "--json"})
	if code != cliutil.ExitOK {
		t.Fatalf("release dry-run code = %d, want 0; out=%s", code, out)
	}
	var rel cliutil.Envelope
	if err := json.Unmarshal([]byte(out), &rel); err != nil {
		t.Fatalf("unmarshal release dry-run: %v", err)
	}
	if !rel.OK || !rel.DryRun || rel.Operation != "release" || rel.Resource != "resource:cpu-window" || rel.Note != "done testing" || rel.TaskID != "bl-owned" {
		t.Fatalf("unexpected release envelope: %+v", rel)
	}

	// release --dry-run on resource held by someone else returns exit 2
	code, out = runCapture(t, []string{"release", "deploy-slot", "--dry-run", "--json"})
	if code != cliutil.ExitContention {
		t.Fatalf("release other dry-run code = %d, want %d; out=%s", code, cliutil.ExitContention, out)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if line != "list --all --limit 0 --json" {
			t.Fatalf("expected only read-only list calls, got %q", line)
		}
	}
}

func TestDryRunTextOutputAndClaimAlias(t *testing.T) {
	listJSON := `[
		{"id":"bl-owned","title":"Resource lease: cpu-window","assignee":"human-ui-test","status":"in_progress","lease_expires_at":"2099-01-01T00:00:00Z"},
		{"id":"bl-other","title":"Resource lease: deploy-slot","assignee":"agent-x","status":"in_progress","lease_expires_at":"2099-01-01T00:00:00Z"}
	]`
	logPath := setupFakeCoordCLI(t, listJSON)

	// claim alias --dry-run in human-readable text mode
	code, out := runCapture(t, []string{"claim", "bench-box", "-t", "15m", "-m", "check alias", "--dry-run"})
	if code != cliutil.ExitOK {
		t.Fatalf("claim dry-run code = %d, want 0; out=%s", code, out)
	}
	if !strings.Contains(out, "dry-run: resource:bench-box: would claim for human-ui-test (~15m — check alias)") {
		t.Fatalf("unexpected claim dry-run text: %q", out)
	}

	// acquire --dry-run with -w on busy resource fails immediately without waiting
	code, out = runCapture(t, []string{"acquire", "deploy-slot", "-w", "30s", "--dry-run", "--json"})
	if code != cliutil.ExitContention {
		t.Fatalf("acquire busy -w dry-run code = %d, want %d; out=%s", code, cliutil.ExitContention, out)
	}

	// release --dry-run in text mode includes non-empty reason
	code, out = runCapture(t, []string{"release", "cpu-window", "-m", "done testing", "--dry-run"})
	if code != cliutil.ExitOK {
		t.Fatalf("release dry-run text code = %d, want 0; out=%s", code, out)
	}
	if !strings.Contains(out, "dry-run: resource:cpu-window: would release — done testing") {
		t.Fatalf("unexpected release dry-run text: %q", out)
	}

	// release --dry-run in text mode without reason
	code, out = runCapture(t, []string{"release", "cpu-window", "--dry-run"})
	if code != cliutil.ExitOK {
		t.Fatalf("release dry-run text (no reason) code = %d, want 0; out=%s", code, out)
	}
	if strings.TrimSpace(out) != "dry-run: resource:cpu-window: would release" {
		t.Fatalf("unexpected release dry-run text without reason: %q", out)
	}

	// heartbeat --dry-run in text mode
	code, out = runCapture(t, []string{"heartbeat", "cpu-window", "--dry-run"})
	if code != cliutil.ExitOK {
		t.Fatalf("heartbeat dry-run text code = %d, want 0; out=%s", code, out)
	}
	if !strings.Contains(out, "dry-run: resource:cpu-window: would refresh lease") {
		t.Fatalf("unexpected heartbeat dry-run text: %q", out)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if line != "list --all --limit 0 --json" {
			t.Fatalf("expected only read-only list calls, got %q", line)
		}
	}
}
