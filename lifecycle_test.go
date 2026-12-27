package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
)

// lifecycleCoord is a free slot that becomes held on claim. $HOME/expiry holds
// the lease expiry; TEST_HB and TEST_SLOW select heartbeat and stall behavior.
const lifecycleCoord = `row() {
  if [ -f "$HOME/claimed" ]; then
    printf '{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"test-actor","lease_expires_at":"%s"}' "$(cat "$HOME/expiry")"
  else
    printf '{"id":"x-slot","title":"Resource lease: slot","status":"open"}'
  fi
}
case "$1" in
  list)
    if [ "$TEST_SLOW" = wait ]; then
      echo '[{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"other-actor"}]'
      : > "$HOME/stalled"; exit 0
    fi
    echo "[$(row)]" ;;
  show)
    row ;;
  update)
    case "$*" in
      *--claim*)
        : > "$HOME/claimed"
        if [ "$TEST_SLOW" = claim ]; then : > "$HOME/stalled"; sleep 1; fi ;;
      *'--status open'*)
        if [ "$TEST_SLOW" = release ]; then : > "$HOME/stalled"; sleep 1; fi
        rm -f "$HOME/claimed" ;;
    esac ;;
  heartbeat)
    case "$TEST_HB" in
      flaky) echo "dial tcp: connection refused" >&2; exit 1 ;;
      hang) exec sleep 20 ;;
    esac ;;
  note) ;;
  *) exit 99 ;;
esac`

func newLifecycleSandbox(t *testing.T, lease time.Duration) *sandbox {
	t.Helper()
	s := newSandbox(t, lifecycleCoord)
	expiry := time.Now().Add(lease).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(filepath.Join(s.home, "expiry"), []byte(expiry), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *sandbox) countCalls(prefix string) (n int) {
	for _, c := range s.coordCalls() {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (s *sandbox) has(name string) bool {
	_, err := os.Stat(filepath.Join(s.home, name))
	return err == nil
}

func envelope(t *testing.T, out string) cliutil.Envelope {
	t.Helper()
	var e cliutil.Envelope
	if err := json.Unmarshal([]byte(out), &e); err != nil {
		t.Fatalf("stdout is not one JSON envelope: %v\n%s", err, out)
	}
	return e
}

// The lease can expire and be claimed by someone else between release's
// ownership lookup and its write. The write must be conditional on the holder.
func TestReleaseNeverClearsAnotherHoldersClaim(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, `case "$1" in
  list) echo '[{"id":"x-1","title":"Resource lease: a","status":"in_progress","assignee":"test-actor"}]' ;;
  update)
    case "$*" in *'--if-assignee test-actor'*)
      echo 'Error updating x-1: assignee mismatch: x-1 is held by "other-actor", expected "test-actor"' >&2; exit 13 ;;
    esac
    : > "$HOME/clobbered" ;;
esac`)
	out, stderr, code := s.run(nil, "release", "a", "--json")
	if s.has("clobbered") {
		t.Errorf("release wrote unconditionally: %q", s.coordCalls())
	}
	e := envelope(t, out)
	if code != cliutil.ExitContention || e.OK || e.Error == nil || e.Error.Reason != "not-claim-holder" {
		t.Errorf("exit %d, stdout=%s stderr=%s", code, out, stderr)
	}
	if n := s.countCalls("note "); n != 0 {
		t.Errorf("a refused release must not leave a released note: %q", s.coordCalls())
	}
}

func TestRunHeartbeatsShortLeaseBeforeExpiry(t *testing.T) {
	t.Parallel()
	s := newLifecycleSandbox(t, 6*time.Second)
	_, stderr, code := s.run(nil, "run", "slot", "--", "sleep", "4")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if n := s.countCalls("heartbeat "); n < 2 {
		t.Errorf("%d heartbeats during a 4s command under a 6s lease: %q", n, s.coordCalls())
	}
}

// One failed hub call is not a lost lease while the granted expiry is ahead.
func TestRunSurvivesTransientHeartbeatFailure(t *testing.T) {
	t.Parallel()
	s := newLifecycleSandbox(t, 9*time.Second)
	_, stderr, code := s.run(map[string]string{"TEST_HB": "flaky"}, "run", "slot", "--", "sleep", "5")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if n := s.countCalls("heartbeat "); n < 2 {
		t.Errorf("heartbeat was never attempted during the command: %q", s.coordCalls())
	}
}

// A lease that cannot be renewed must stop the worker by its expiry, whether
// heartbeats fail or hang.
func TestRunStopsWorkerWhenLeaseCannotBeRenewed(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"flaky", "hang"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			s := newLifecycleSandbox(t, 4*time.Second)
			start := time.Now()
			_, stderr, code := s.run(map[string]string{"TEST_HB": mode}, "run", "slot", "--", "sleep", "8")
			if code != cliutil.ExitInternal || !strings.Contains(stderr, "ownership lost") {
				t.Errorf("exit %d after %s: %s", code, time.Since(start), stderr)
			}
		})
	}
}

func TestRunSignalNeverLeaksLease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		phase string
		code  int
	}{{"claim", 130}, {"wait", 130}, {"release", 0}} {
		t.Run(tc.phase, func(t *testing.T) {
			t.Parallel()
			s := newLifecycleSandbox(t, time.Hour)
			cmd := exec.Command(binPath, "run", "slot", "-w", "30s", "--", "/bin/sh", "-c", `: > "$HOME/child"`)
			cmd.Env = []string{"HOME=" + s.home, "PATH=/usr/bin:/bin", "BEADS_LEASE_COORD=" + s.coord,
				"BEADS_ACTOR=test-actor", "TEST_SLOW=" + tc.phase}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(8 * time.Second); !s.has("stalled"); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					_ = cmd.Process.Kill()
					t.Fatalf("never reached %s: %q", tc.phase, s.coordCalls())
				}
			}
			if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			if got := cmd.ProcessState.ExitCode(); got != tc.code {
				t.Errorf("exit %d (%s), want %d", got, cmd.ProcessState, tc.code)
			}
			if s.has("claimed") {
				t.Errorf("lease left claimed: %q", s.coordCalls())
			}
			if s.has("child") != (tc.phase == "release") {
				t.Errorf("child started = %v", s.has("child"))
			}
		})
	}
}

func TestRunReportsFatalSignalExitCode(t *testing.T) {
	t.Parallel()
	for sig, want := range map[string]int{"INT": 130, "TERM": 130, "KILL": 137, "SEGV": 139} {
		s := newLifecycleSandbox(t, time.Hour)
		if _, stderr, code := s.run(nil, "run", "slot", "--", "/bin/sh", "-c", "kill -"+sig+" $$"); code != want {
			t.Errorf("SIG%s: exit %d, want %d: %s", sig, code, want, stderr)
		}
	}
}

// bd only reads BEADS_ACTOR, so the identity from a custom actorEnv must be
// handed to it or the caller cannot release its own claim.
func TestCustomActorEnvReachesHub(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, `echo "actor=$BEADS_ACTOR" >> "$HOME/actors"; echo '[]'`)
	cfg := filepath.Join(s.home, "c.json")
	if err := os.WriteFile(cfg, []byte(`{"actorEnv":"AGENT_ID"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ambient := range []string{"", "someone-else"} {
		_ = os.Remove(filepath.Join(s.home, "actors"))
		s.run(map[string]string{"BEADS_LEASE_CONFIG": cfg, "AGENT_ID": "zed", "BEADS_ACTOR": ambient}, "status", "slot")
		if b, _ := os.ReadFile(filepath.Join(s.home, "actors")); string(b) != "actor=zed\n" {
			t.Errorf("BEADS_ACTOR=%q: hub saw %q, want zed", ambient, b)
		}
	}
}

func TestShellCompletionDoesNotAcquire(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"__complete", "__completeNoDesc"} {
		s := newSandbox(t, "")
		out, stderr, code := s.run(nil, verb, "rel")
		if code != 0 || !strings.Contains(out, "release") {
			t.Errorf("%s: exit %d, stdout=%q stderr=%q", verb, code, out, stderr)
		}
		if calls := s.coordCalls(); len(calls) != 0 {
			t.Errorf("%s reached the hub: %q", verb, calls)
		}
	}
}

func TestEmptyResourceIsUsageError(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"acquire", "release", "heartbeat", "status", "run"} {
		for _, res := range []string{"", " ", "resource:", "resource: "} {
			s := newSandbox(t, "")
			args := []string{verb, "--json", res}
			if verb == "run" {
				args = append(args, "--", "true")
			}
			out, stderr, code := s.run(nil, args...)
			if code != cliutil.ExitUsage || len(s.coordCalls()) != 0 {
				t.Errorf("%s %q: exit %d calls=%q stdout=%s stderr=%s", verb, res, code, s.coordCalls(), out, stderr)
			}
		}
	}
}

func TestExplicitFlagsKeepPositionalText(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, `echo '[{"id":"x-1","title":"Resource lease: a","status":"in_progress","assignee":"test-actor"}]'`)
	out, _, _ := s.run(nil, "acquire", "a", "-t", "1h", "3", "benchmarks", "--dry-run", "--json")
	if e := envelope(t, out); e.TTL != "1h00m" || e.Note != "3 benchmarks" {
		t.Errorf("acquire -t 1h: ttl=%q note=%q", e.TTL, e.Note)
	}
	out, _, _ = s.run(nil, "acquire", "a", "20", "why", "--dry-run", "--json")
	if e := envelope(t, out); e.TTL != "20m" || e.Note != "why" {
		t.Errorf("legacy minutes: ttl=%q note=%q", e.TTL, e.Note)
	}
	out, _, _ = s.run(nil, "release", "-r", "a", "all", "done", "--dry-run", "--json")
	if e := envelope(t, out); e.Note != "all done" {
		t.Errorf("release -r: note=%q", e.Note)
	}
}

// A hub outage during the claim is not contention (docs/json-contract.md).
func TestClaimFailureClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stderr, reason string
		code           int
	}{
		{"Error updating x-1: issue already claimed by other-actor", "already-claimed", 2},
		{"Error updating x-1: issue not claimable: status blocked", "already-claimed", 2},
		{"dial tcp 127.0.0.1:3307: connection refused", "hub-failure", 1},
	} {
		s := newSandbox(t, fmt.Sprintf(`case "$1" in
  list) echo '[{"id":"x-1","title":"Resource lease: a","status":"open"}]' ;;
  update) echo '%s' >&2; exit 1 ;;
esac`, tc.stderr))
		out, _, code := s.run(nil, "acquire", "a", "--json")
		e := envelope(t, out)
		if code != tc.code || e.Error == nil || e.Error.Reason != tc.reason || !strings.Contains(e.Error.Message, tc.stderr) {
			t.Errorf("%q: exit %d, %s", tc.stderr, code, out)
		}
	}
}

// Once bd accepted the heartbeat, a failed read-back must not report failure.
func TestHeartbeatSucceedsWhenReadBackFails(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, `case "$1" in
  list) echo '[{"id":"x-1","title":"Resource lease: a","status":"in_progress","assignee":"test-actor","lease_expires_at":"2020-01-01T00:00:00Z"}]' ;;
  show) echo boom >&2; exit 1 ;;
esac`)
	out, _, code := s.run(nil, "heartbeat", "a", "--json")
	e := envelope(t, out)
	if code != 0 || !e.OK || e.TaskID != "x-1" || e.ExpiresAt != nil {
		t.Errorf("exit %d, %s", code, out)
	}
	if !slices.Contains(s.coordCalls(), "heartbeat x-1") {
		t.Errorf("calls = %q", s.coordCalls())
	}
}
