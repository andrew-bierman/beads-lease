package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
)

const ownedCoord = `case "$1" in
  list) echo "[{\"id\":\"x-1\",\"title\":\"Resource lease: a\",\"status\":\"$TEST_STATUS\",\"assignee\":\"test-actor\"}]" ;;
  update|note) ;;
  *) exit 99 ;;
esac`

func TestHeartbeatRefusesInactiveOwnClaim(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, ownedCoord)
	out, stderr, code := s.run(map[string]string{"TEST_STATUS": "open"}, "heartbeat", "a", "--json")
	e := envelope(t, out)
	if code != cliutil.ExitInternal || e.Error == nil || e.Error.Reason != "claim-lost" {
		t.Errorf("exit %d, stdout=%s stderr=%s", code, out, stderr)
	}
	if n := s.countCalls("heartbeat "); n != 0 {
		t.Errorf("renewed an inactive claim: %q", s.coordCalls())
	}
}

func TestReleaseReportsTaskAndKeepsEveryReasonWord(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, ownedCoord)
	out, stderr, code := s.run(map[string]string{"TEST_STATUS": "in_progress"},
		"release", "a", "-m", "done", "for", "today", "--json")
	e := envelope(t, out)
	if code != 0 || e.TaskID != "x-1" || e.Note != "done for today" {
		t.Errorf("exit %d, stdout=%s stderr=%s", code, out, stderr)
	}
}

// bd prints its --json failure on stdout with nothing useful on stderr.
func TestHubFailureReportsJSONErrorFromStdout(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, `echo '{"error":"database is locked"}'; exit 1`)
	_, stderr, code := s.run(nil, "status", "a")
	if code != cliutil.ExitInternal || !strings.Contains(stderr, "database is locked") {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

func TestDoctorReportsProjectConfigWithoutGlobalFile(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, "")
	s.dir = s.project(`{`)
	cs, _ := doctor(t, s, nil)
	if c := find(t, cs, "config"); c.Status != "warn" {
		t.Errorf("config check = %+v", c)
	}
}

// A renewal whose TTL cannot be read must not replace a known future expiry:
// the next failed heartbeat is still retried, not treated as a loss.
func TestRunKeepsKnownExpiryWhenTTLIsUnknown(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, `case "$1" in
  list)
    if [ -f "$HOME/claimed" ]; then
      printf '[{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"test-actor","lease_expires_at":"%s"}]' "$(cat "$HOME/expiry")"
    else
      echo '[{"id":"x-slot","title":"Resource lease: slot","status":"open"}]'
    fi ;;
  show)
    # The claim confirmation succeeds; every later read fails.
    if [ -f "$HOME/shown" ]; then exit 1; fi
    : > "$HOME/shown"
    printf '{"id":"x-slot","status":"in_progress","assignee":"test-actor","lease_expires_at":"%s"}' "$(cat "$HOME/expiry")" ;;
  update)
    case "$*" in *--claim*) : > "$HOME/claimed" ;; *) rm -f "$HOME/claimed" ;; esac ;;
  heartbeat)
    if [ -f "$HOME/renewed" ]; then exit 1; fi
    : > "$HOME/renewed" ;;
  note) ;;
  *) exit 99 ;;
esac`)
	expiry := time.Now().Add(9 * time.Second).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(filepath.Join(s.home, "expiry"), []byte(expiry), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := s.run(nil, "run", "slot", "--", "sleep", "5")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}
