package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/hub"
)

func writeCmdCoord(t *testing.T, body string) (*hub.Client, string) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "coord.log")
	scriptPath := filepath.Join(dir, "coord")
	script := "#!/bin/sh\nset -eu\necho \"$*\" >> \"" + logPath + "\"\n" + body + "\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return &hub.Client{Coord: scriptPath}, logPath
}

func TestLeaseTTLClockSkewImmune(t *testing.T) {
	for _, tc := range []struct {
		name    string
		offset  time.Duration // simulated server clock minus client clock
		withHB  bool
		wantTTL time.Duration
	}{
		{"server 10m behind client with heartbeat_at", -10 * time.Minute, true, 15 * time.Minute},
		{"server 10m ahead of client with heartbeat_at", +10 * time.Minute, true, 15 * time.Minute},
		{"no heartbeat_at falls back to time.Until", 0, false, 15 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverNow := time.Now().Add(tc.offset).UTC()
			exp := serverNow.Add(tc.wantTTL).Format(time.RFC3339Nano)
			hbField := ""
			if tc.withHB {
				hbField = fmt.Sprintf(`,"heartbeat_at":"%s"`, serverNow.Format(time.RFC3339Nano))
			}
			c, _ := writeCmdCoord(t, fmt.Sprintf(`echo '{"id":"x-1","status":"in_progress","assignee":"agent-a","lease_expires_at":"%s"%s}'`, exp, hbField))
			got, err := leaseTTL(context.Background(), c, "x-1")
			if err != nil {
				t.Fatalf("leaseTTL error = %v", err)
			}
			diff := got - tc.wantTTL
			if diff < 0 {
				diff = -diff
			}
			if diff > 5*time.Second {
				t.Fatalf("leaseTTL = %v, want ~%v", got, tc.wantTTL)
			}
		})
	}
}

func TestKeepAliveStopsAtExpiryWithoutOverrun(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	state := t.TempDir()
	t.Setenv("TEST_STATE", state)
	// First heartbeat fails quickly; if keepAlive improperly retries past expiry
	// with the 45s unknownCadence budget, the second call sleeps 10s.
	c, _ := writeCmdCoord(t, `
case "$1" in
  heartbeat)
    if [ ! -f "$TEST_STATE/tried" ]; then
      : > "$TEST_STATE/tried"
      echo "temporary outage" >&2
      exit 1
    fi
    : > "$TEST_STATE/overran"
    exec sleep 10 ;;
  show)
    echo '{"id":"x-1","status":"in_progress","assignee":"agent-a"}' ;;
esac`)

	task := hub.Task{
		ID:              "x-1",
		Status:          "in_progress",
		LeaseExpiresRaw: time.Now().Add(350 * time.Millisecond).UTC().Format(time.RFC3339Nano),
	}
	start := time.Now()
	lost := keepAlive(context.Background(), c, task)
	elapsed := time.Since(start)
	if !lost {
		t.Fatal("keepAlive returned false, want true on expired unrenewed lease")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("keepAlive overran expiry by taking %v", elapsed)
	}
	if _, err := os.Stat(filepath.Join(state, "overran")); !os.IsNotExist(err) {
		t.Fatalf("keepAlive issued another heartbeat after expiry")
	}
}

func TestKeepAlivePreservesExpiryOnTransientShowFailure(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	state := t.TempDir()
	t.Setenv("TEST_STATE", state)
	// Beat 1 succeeds, show fails (ttl remains 0 -> must NOT clobber expiry with start).
	// Beat 2 fails transiently -> must retry because initial expiry is still ahead.
	// Beat 3 succeeds -> show succeeds and records recovery.
	c, _ := writeCmdCoord(t, `
case "$1" in
  heartbeat)
    n=$(cat "$TEST_STATE/hb" 2>/dev/null || echo 0)
    n=$((n + 1))
    echo "$n" > "$TEST_STATE/hb"
    if [ "$n" -eq 2 ]; then
      echo "transient blip" >&2
      exit 1
    fi
    exit 0 ;;
  show)
    sn=$(cat "$TEST_STATE/sh" 2>/dev/null || echo 0)
    sn=$((sn + 1))
    echo "$sn" > "$TEST_STATE/sh"
    if [ "$sn" -eq 1 ]; then
      echo "show failed" >&2
      exit 1
    fi
    if [ "$sn" -ge 3 ]; then
      : > "$TEST_STATE/recovered"
    fi
    echo '{"id":"x-1","status":"in_progress","assignee":"agent-a","heartbeat_at":"2026-12-29T12:00:00Z","lease_expires_at":"2026-12-29T12:00:03Z"}' ;;
esac`)

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	task := hub.Task{
		ID:              "x-1",
		Status:          "in_progress",
		LeaseExpiresRaw: time.Now().Add(3 * time.Second).UTC().Format(time.RFC3339Nano),
	}
	done := make(chan bool, 1)
	go func() {
		done <- keepAlive(ctx, c, task)
	}()

	deadline := time.Now().Add(3500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(state, "recovered")); err == nil {
			cancel()
			if lost := <-done; lost {
				t.Fatal("keepAlive reported lease loss despite transient recovery")
			}
			return
		}
		select {
		case lost := <-done:
			t.Fatalf("keepAlive exited early (lost=%v) before recovering from transient show+heartbeat failures", lost)
		case <-time.After(30 * time.Millisecond):
		}
	}
	cancel()
	<-done
	t.Fatal("timed out waiting for keepAlive to recover after transient show failure")
}

func TestKeepAliveSurvivesExpiryWhileHeartbeatsSucceed(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	c, _ := writeCmdCoord(t, `
case "$1" in
  heartbeat) exit 0 ;;
  show) echo "show failed" >&2; exit 1 ;;
esac`)

	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	task := hub.Task{
		ID:              "x-1",
		Status:          "in_progress",
		LeaseExpiresRaw: time.Now().Add(1500 * time.Millisecond).UTC().Format(time.RFC3339Nano),
	}
	if keepAlive(ctx, c, task) {
		t.Fatal("keepAlive reported lease loss although every heartbeat succeeded")
	}
}

func TestKeepAliveStopsImmediatelyOnErrNotHolder(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	c, _ := writeCmdCoord(t, `
case "$1" in
  heartbeat) echo "not holder" >&2; exit 1 ;;
  show) echo '{"id":"x-1","status":"in_progress","assignee":"other-actor"}' ;;
esac`)

	task := hub.Task{
		ID:              "x-1",
		Status:          "in_progress",
		LeaseExpiresRaw: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}
	start := time.Now()
	if lost := keepAlive(context.Background(), c, task); !lost {
		t.Fatal("keepAlive returned false, want true when another actor holds task")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("keepAlive took %v to detect reclaimed lease", elapsed)
	}
}

func TestSuperviseDrainsKeepAliveBeforeReturning(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	state := t.TempDir()
	t.Setenv("TEST_STATE", state)
	c, _ := writeCmdCoord(t, `
case "$1" in
  heartbeat)
    : > "$TEST_STATE/hb-started"
    exec sleep 5 ;;
  show) echo '{"id":"x-1","status":"in_progress","assignee":"agent-a"}' ;;
esac`)

	task := hub.Task{
		ID:              "x-1",
		Status:          "in_progress",
		LeaseExpiresRaw: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}
	sig := make(chan os.Signal, 1)
	start := time.Now()
	rc, lost := supervise(c, task, []string{"/bin/sh", "-c", "sleep 0.15"}, false, sig)
	elapsed := time.Since(start)
	if rc != 0 || lost {
		t.Fatalf("supervise = (rc=%d, lost=%v), want (0, false)", rc, lost)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("supervise took %v waiting for keepAlive drain", elapsed)
	}
	if _, err := os.Stat(filepath.Join(state, "hb-started")); err != nil {
		t.Fatalf("expected heartbeat to start before child exited: %v", err)
	}
}

func TestRunJSONClaimLostReason(t *testing.T) {
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "coord")
	script := `#!/bin/sh
case "$1" in
  list) echo '[{"id":"bl-7","title":"Resource lease: slot","status":"open"}]' ;;
  update) echo '{"id":"bl-7","status":"in_progress","assignee":"agent-a"}' ;;
  show) echo '{"id":"bl-7","status":"in_progress","assignee":"other-actor","lease_expires_at":"2099-01-01T00:00:00Z"}' ;;
  heartbeat) echo "reclaimed" >&2; exit 1 ;;
  note) ;;
esac
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BEADS_LEASE_CONFIG", filepath.Join(dir, "missing.json"))
	t.Setenv("BEADS_LEASE_COORD", scriptPath)
	t.Setenv("BEADS_ACTOR", "agent-a")

	code, out := runCapture(t, []string{"run", "--json", "slot", "--", "/bin/sh", "-c", "sleep 5"})
	if code != cliutil.ExitInternal {
		t.Fatalf("run exit = %d, want %d; out=%s", code, cliutil.ExitInternal, out)
	}
	var env cliutil.Envelope
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("invalid JSON envelope: %v; out=%q", err, out)
	}
	if env.OK || env.Error == nil || env.Error.Reason != "claim-lost" || !strings.Contains(env.Error.Message, "ownership lost") {
		t.Fatalf("unexpected envelope: %+v", env)
	}
}
