//go:build unix

package hub

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A timed-out coord call must not leave the processes it started running.
func TestCancelledCallKillsDescendants(t *testing.T) {
	client, _, dir := newDeadlineCoord(t, `
sleep 30 &
printf '%s\n' "$!" > child
wait
`)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := client.HeartbeatContext(ctx, "task-1"); err == nil {
		t.Fatal("stalled heartbeat succeeded")
	}
	b, err := os.ReadFile(filepath.Join(dir, "child"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		// Signal 0 also succeeds on a zombie awaiting its reaper.
		stat, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if syscall.Kill(pid, 0) != nil || strings.Contains(string(stat), ") Z ") {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("descendant %d still running", pid)
		}
	}
}
