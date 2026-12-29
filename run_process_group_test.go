package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
)

func waitDescendantPID(t *testing.T, s *sandbox) int {
	t.Helper()
	path := filepath.Join(s.home, "descendant")
	for deadline := time.Now().Add(8 * time.Second); !s.has("descendant"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("worker never started: %q", s.coordCalls())
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		t.Fatalf("bad descendant pid %q: %v", b, err)
	}
	t.Cleanup(func() {
		if !processGone(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return pid
}

func processGone(pid int) bool {
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return true
	}
	state := strings.TrimSpace(string(out))
	return state == "" || strings.HasPrefix(state, "Z")
}

func waitProcessGone(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(8 * time.Second); !processGone(pid); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("descendant %d is still running after the worker exited", pid)
		}
	}
}

// Lease loss must clean up the whole process tree the worker spawned, not just
// the direct child.
func TestRunKillsProcessGroupWhenLeaseLost(t *testing.T) {
	t.Parallel()
	s := newLifecycleSandbox(t, 4*time.Second)
	_, stderr, code := s.run(map[string]string{"TEST_HB": "flaky"}, "run", "slot", "--", "/bin/sh", "-c",
		`/bin/sh -c 'echo $$ > "$HOME/descendant"; exec sleep 30'`)
	if code != cliutil.ExitInternal || !strings.Contains(stderr, "ownership lost") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	pid := waitDescendantPID(t, s)
	waitProcessGone(t, pid)
}

// Foreground signals forwarded by run must reach spawned descendants too.
func TestRunForwardsSignalToProcessGroup(t *testing.T) {
	t.Parallel()
	s := newLifecycleSandbox(t, time.Hour)
	cmd := exec.Command(binPath, "run", "slot", "--", "/bin/sh", "-c",
		`/bin/sh -c 'echo $$ > "$HOME/descendant"; exec sleep 30'`)
	cmd.Env = []string{"HOME=" + s.home, "PATH=/usr/bin:/bin", "BEADS_LEASE_COORD=" + s.coord,
		"BEADS_ACTOR=test-actor"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	pid := waitDescendantPID(t, s)
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if got := cmd.ProcessState.ExitCode(); got != 130 {
		t.Errorf("exit %d (%s), want 130", got, cmd.ProcessState)
	}
	waitProcessGone(t, pid)
	if s.has("claimed") {
		t.Errorf("lease left claimed: %q", s.coordCalls())
	}
}
