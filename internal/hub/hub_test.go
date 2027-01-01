package hub

import (
	"context"
	"errors"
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

func TestTaskTimestamps(t *testing.T) {
	want := time.Date(2026, 12, 29, 14, 30, 45, 0, time.UTC)
	for _, tc := range []struct {
		name string
		task Task
		want *time.Time
		hb   *time.Time
	}{
		{
			name: "rfc3339",
			task: Task{LeaseExpiresRaw: "2026-12-29T14:30:45Z", HeartbeatAtRaw: "2026-12-29T14:15:45Z"},
			want: &want,
			hb:   ptrTime(want.Add(-15 * time.Minute)),
		},
		{
			name: "rfc3339nano with offset",
			task: Task{LeaseExpiresRaw: "2026-12-29T09:30:45.000000-05:00"},
			want: &want,
		},
		{
			name: "sql space separated utc",
			task: Task{LeaseExpiresRaw: "2026-12-29 14:30:45", HeartbeatAtRaw: "2026-12-29 14:15:45.000000"},
			want: &want,
			hb:   ptrTime(want.Add(-15 * time.Minute)),
		},
		{
			name: "sql space separated with zone",
			task: Task{LeaseExpiresRaw: "2026-12-29 14:30:45Z", HeartbeatAtAlt: "2026-12-29 14:15:45+00:00"},
			want: &want,
			hb:   ptrTime(want.Add(-15 * time.Minute)),
		},
		{
			name: "fallback to camelCase alt when primary invalid",
			task: Task{LeaseExpiresRaw: "bad", LeaseExpiresAlt: "  2026-12-29T14:30:45Z  "},
			want: &want,
		},
		{
			name: "empty and malformed",
			task: Task{LeaseExpiresRaw: "not-a-time", HeartbeatAtRaw: "   "},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.task.LeaseExpires()
			if tc.want == nil {
				if got != nil {
					t.Fatalf("LeaseExpires() = %v, want nil", got)
				}
			} else if got == nil || !got.Equal(*tc.want) {
				t.Fatalf("LeaseExpires() = %v, want %v", got, *tc.want)
			}
			gotHB := tc.task.HeartbeatAt()
			if tc.hb == nil {
				if gotHB != nil {
					t.Fatalf("HeartbeatAt() = %v, want nil", gotHB)
				}
			} else if gotHB == nil || !gotHB.Equal(*tc.hb) {
				t.Fatalf("HeartbeatAt() = %v, want %v", gotHB, *tc.hb)
			}
		})
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestTaskHolder(t *testing.T) {
	s := "  agent-alpha \t"
	blank := "   "
	if got := (Task{}).Holder(); got != "" {
		t.Errorf("nil Assignee Holder() = %q, want empty", got)
	}
	if got := (Task{Assignee: &blank}).Holder(); got != "" {
		t.Errorf("blank Assignee Holder() = %q, want empty", got)
	}
	if got := (Task{Assignee: &s}).Holder(); got != "agent-alpha" {
		t.Errorf("padded Assignee Holder() = %q, want agent-alpha", got)
	}
}

func TestClaimRefused(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("issue already claimed by other"), true},
		{errors.New("Issue ALREADY CLAIMED by other"), true},
		{errors.New("already-claimed"), true},
		{errors.New("status closed: Not Claimable"), true},
		{errors.New("dial tcp 127.0.0.1:3307: connection refused"), false},
	} {
		if got := ClaimRefused(tc.err); got != tc.want {
			t.Errorf("ClaimRefused(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestCoordFailureExtractsJSONStdoutError(t *testing.T) {
	t.Run("json error on stdout with empty stderr", func(t *testing.T) {
		client, _, _ := newDeadlineCoord(t, `echo '{"error":"issue already claimed by agent-b"}'; exit 1`)
		err := client.Claim("bl-1")
		if err == nil {
			t.Fatal("expected error")
		}
		if !ClaimRefused(err) {
			t.Errorf("ClaimRefused(%v) = false, want true", err)
		}
		if !strings.Contains(err.Error(), "issue already claimed by agent-b") {
			t.Errorf("error = %q, want stdout JSON diagnostic", err)
		}
	})

	t.Run("stderr takes precedence over stdout", func(t *testing.T) {
		client, _, _ := newDeadlineCoord(t, `echo '{"error":"stdout-msg"}'; echo 'stderr-msg' >&2; exit 1`)
		err := client.Claim("bl-1")
		if err == nil || !strings.Contains(err.Error(), "stderr-msg") {
			t.Fatalf("error = %v, want stderr-msg", err)
		}
	})
}

func TestReclaimContextScopedAndAnyReplica(t *testing.T) {
	client, calls, _ := newDeadlineCoord(t, `echo '{"reclaimed":[],"count":0,"scoped":true}'`)
	if err := client.ReclaimContext(context.Background(), "bl-1", 10*time.Minute); err != nil {
		t.Fatalf("ReclaimContext error = %v", err)
	}
	want := "reclaim --id bl-1 --older-than 10m0s --any-replica --json"
	if got := calls(); got != want {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

func TestReopenConditionalGuard(t *testing.T) {
	t.Run("success sends if-assignee", func(t *testing.T) {
		client, calls, _ := newDeadlineCoord(t, `exit 0`)
		if err := client.Reopen("bl-1", "agent-a"); err != nil {
			t.Fatalf("Reopen error = %v", err)
		}
		want := "update bl-1 --status open --assignee  --if-assignee agent-a --json"
		if got := calls(); got != want {
			t.Errorf("calls = %q, want %q", got, want)
		}
	})

	t.Run("exit 13 maps to ErrNotHolder", func(t *testing.T) {
		client, _, _ := newDeadlineCoord(t, `echo 'assignee mismatch' >&2; exit 13`)
		err := client.Reopen("bl-1", "agent-a")
		if !errors.Is(err, ErrNotHolder) {
			t.Fatalf("Reopen error = %v, want ErrNotHolder", err)
		}
	})

	t.Run("other exit stays hub failure", func(t *testing.T) {
		client, _, _ := newDeadlineCoord(t, `echo 'dolt locked' >&2; exit 1`)
		err := client.Reopen("bl-1", "agent-a")
		var e *cliutil.E
		if err == nil || errors.Is(err, ErrNotHolder) || !errors.As(err, &e) || e.Reason != "hub-failure" {
			t.Fatalf("Reopen error = %v, want hub-failure without ErrNotHolder", err)
		}
	})
}

func TestShowContextShapes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		wantID  string
		wantErr bool
	}{
		{"object", `echo '{"id":"bl-1","title":"Resource lease: a","status":"in_progress","assignee":"agent-a"}'`, "bl-1", false},
		{"array", `echo '[{"id":"bl-2","title":"Resource lease: a","status":"open"}]'`, "bl-2", false},
		{"empty array", `echo '[]'`, "", true},
		{"invalid json", `echo 'not-json'`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, _, _ := newDeadlineCoord(t, tc.body)
			task, err := client.ShowContext(context.Background(), "bl-1")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ShowContext = %+v, want error", task)
				}
				return
			}
			if err != nil || task.ID != tc.wantID {
				t.Fatalf("ShowContext = (%+v, %v), want ID %q", task, err, tc.wantID)
			}
		})
	}
}

func TestListContextCancelsProcessGroup(t *testing.T) {
	client, _, dir := newDeadlineCoord(t, `
sleep 30 &
echo "$!" > child
wait
`)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := client.ListContext(ctx)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("ListContext cancellation took %v", elapsed)
	}
	requireDeadlineError(t, err, "list", true)

	raw, readErr := os.ReadFile(filepath.Join(dir, "child"))
	if readErr != nil {
		t.Fatalf("child pid not recorded: %v", readErr)
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if convErr != nil || pid <= 1 {
		t.Fatalf("bad child pid %q: %v", raw, convErr)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		out, psErr := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if psErr != nil || strings.TrimSpace(string(out)) == "" || strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("coord descendant pid %d survived ListContext cancellation", pid)
}
