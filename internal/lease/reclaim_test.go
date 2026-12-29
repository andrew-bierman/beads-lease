package lease

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/hub"
)

func TestExpiredAt(t *testing.T) {
	now := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		expiry string
		want   bool
	}{
		{"empty expiry", "", false},
		{"malformed expiry", "not-a-timestamp", false},
		{"future expiry", now.Add(time.Second).Format(time.RFC3339), false},
		{"exact boundary", now.Format(time.RFC3339), true},
		{"past expiry", now.Add(-time.Minute).Format(time.RFC3339), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := hub.Task{Status: "in_progress", LeaseExpiresRaw: tc.expiry}
			if got := ExpiredAt(task, now); got != tc.want {
				t.Errorf("ExpiredAt(%q) = %v, want %v", tc.expiry, got, tc.want)
			}
		})
	}
}

func TestAcquireReclaimsExpiredLease(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	state := t.TempDir()
	t.Setenv("TEST_STATE", state)
	c := writeCoord(t, `
case "$1" in
  list)
    if [ -f "$TEST_STATE/claimed" ]; then
      echo '[{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"agent-a","lease_expires_at":"2099-01-01T00:00:00Z"}]'
    else
      echo '[{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"crashed-agent","lease_expires_at":"2020-01-01T00:00:00Z"}]'
    fi ;;
  update)
    : > "$TEST_STATE/claimed"
    echo '{"id":"x-slot","status":"in_progress","assignee":"agent-a"}' ;;
  show)
    echo '{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"agent-a","lease_expires_at":"2099-01-01T00:00:00Z"}' ;;
  note) ;;
  *) exit 99 ;;
esac`)

	task, err := Acquire(c, Normalize("slot"), 15*time.Minute, "recovery", 0)
	if err != nil {
		t.Fatalf("Acquire on expired lease failed: %v", err)
	}
	if task.ID != "x-slot" || Holder(task) != "agent-a" {
		t.Fatalf("reclaimed task = %+v, want x-slot held by agent-a", task)
	}
	if _, err := os.Stat(filepath.Join(state, "claimed")); err != nil {
		t.Fatalf("expected hub claim to execute: %v", err)
	}
}

func TestAcquireClockSkewRefusedByHub(t *testing.T) {
	t.Run("immediate acquire reports contention with holder", func(t *testing.T) {
		t.Setenv("BEADS_ACTOR", "agent-a")
		c := writeCoord(t, `
case "$1" in
  list) echo '[{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"agent-b","lease_expires_at":"2020-01-01T00:00:00Z"}]' ;;
  update) echo '{"error":"issue already claimed by agent-b"}'; exit 1 ;;
  *) exit 99 ;;
esac`)
		_, err := Acquire(c, Normalize("slot"), 15*time.Minute, "", 0)
		var e *cliutil.E
		if !errors.As(err, &e) || e.Reason != "already-claimed" || !strings.Contains(e.Msg, "agent-b") {
			t.Fatalf("Acquire clock-skew refusal = %v, want already-claimed naming agent-b", err)
		}
	})

	t.Run("wait keeps polling after hub refuses early reclaim", func(t *testing.T) {
		t.Setenv("BEADS_ACTOR", "agent-a")
		state := t.TempDir()
		t.Setenv("TEST_STATE", state)
		c := writeCoord(t, `
case "$1" in
  list) echo '[{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"agent-b","lease_expires_at":"2020-01-01T00:00:00Z"}]' ;;
  update)
    if [ ! -f "$TEST_STATE/ready" ]; then
      : > "$TEST_STATE/ready"
      echo 'issue already claimed by agent-b' >&2
      exit 1
    fi
    : > "$TEST_STATE/claimed" ;;
  show) echo '{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"agent-a","lease_expires_at":"2099-01-01T00:00:00Z"}' ;;
  note) ;;
  *) exit 99 ;;
esac`)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		polls := 0
		task, err := acquire(ctx, c, Normalize("slot"), time.Minute, "", func(context.Context) bool {
			polls++
			return true
		})
		if err != nil || Holder(task) != "agent-a" || polls != 1 {
			t.Fatalf("acquire = (%+v, %v) after %d polls, want reclaim on second try", task, err, polls)
		}
	})
}

func TestAcquireDryRunExpiredLeaseIsReclaimable(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	c, _ := writeFakeCoord(t, `[
		{"id":"bl-expired","title":"Resource lease: expired-slot","assignee":"crashed-agent","status":"in_progress","lease_expires_at":"2020-01-01T00:00:00Z"},
		{"id":"bl-live","title":"Resource lease: live-slot","assignee":"active-agent","status":"in_progress","lease_expires_at":"2099-01-01T00:00:00Z"}
	]`)

	task, found, err := AcquireDryRun(c, Normalize("expired-slot"))
	if err != nil || !found || task.ID != "bl-expired" {
		t.Fatalf("AcquireDryRun(expired-slot) = (%+v, %v, %v), want reclaimable task bl-expired", task, found, err)
	}
	if _, _, err := AcquireDryRun(c, Normalize("live-slot")); err == nil {
		t.Fatal("AcquireDryRun(live-slot) expected already-claimed error")
	}
}

func TestHeartbeatRefusesStaleOwnClaimWithoutHubWrite(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	c, logPath := writeFakeCoord(t, `[{"id":"bl-stale","title":"Resource lease: slot","assignee":"agent-a","status":"open"}]`)

	_, err := Heartbeat(c, Normalize("slot"))
	var e *cliutil.E
	if !errors.As(err, &e) || e.Code != cliutil.ExitInternal || e.Reason != "claim-lost" || !strings.Contains(e.Msg, "not active") {
		t.Fatalf("Heartbeat(stale) error = %v, want claim-lost", err)
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(calls)); got != "list --all --limit 0 --json" {
		t.Errorf("coord calls = %q, want only read-only lookup", got)
	}
}

func TestReleaseReceiptReturnsTaskID(t *testing.T) {
	t.Setenv("BEADS_ACTOR", "agent-a")
	c := writeCoord(t, `
case "$1" in
  list) echo '[{"id":"bl-9","title":"Resource lease: slot","status":"in_progress","assignee":"agent-a"}]' ;;
  update|note) ;;
  *) exit 99 ;;
esac`)

	task, err := ReleaseReceipt(c, Normalize("slot"), "finished")
	if err != nil {
		t.Fatalf("ReleaseReceipt error = %v", err)
	}
	if task.ID != "bl-9" {
		t.Errorf("task.ID = %q, want bl-9", task.ID)
	}
}

func TestRowsAndLookupStates(t *testing.T) {
	c := writeCoord(t, `echo '[
		{"id":"bl-1","title":"Unrelated task","status":"open"},
		{"id":"bl-2","title":"Resource lease: z-slot","status":"in_progress","assignee":"agent-a","lease_expires_at":"2099-01-01T00:00:00Z"},
		{"id":"bl-3","title":"RESOURCE LEASE: a-slot","status":"open","assignee":"agent-b"},
		{"id":"bl-4","title":"Resource lease: m-slot","status":"open"}
	]'`)

	rows, err := Rows(c)
	if err != nil {
		t.Fatalf("Rows error = %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("len(rows) = %d, want 3: %+v", len(rows), rows)
	}
	want := []struct{ res, state, holder string }{
		{"resource:a-slot", "stale", "agent-b"},
		{"resource:m-slot", "free", ""},
		{"resource:z-slot", "held", "agent-a"},
	}
	for i, w := range want {
		if rows[i].Resource != w.res || rows[i].State != w.state || rows[i].Holder != w.holder {
			t.Errorf("row[%d] = %+v, want %+v", i, rows[i], w)
		}
	}

	row, found, err := Lookup(c, Normalize("missing-slot"))
	if err != nil || found || row.State != "unregistered" || row.Resource != "resource:missing-slot" {
		t.Fatalf("Lookup(missing) = (%+v, %v, %v)", row, found, err)
	}
}
