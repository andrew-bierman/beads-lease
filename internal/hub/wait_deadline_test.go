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
)

func newDeadlineCoord(t *testing.T, body string) (*Client, func() string, string) {
	t.Helper()
	dir := t.TempDir()
	coord := filepath.Join(dir, "coord")
	script := `#!/bin/sh
set -eu
cd "${0%/*}"
printf '%s\n' "$*" >> calls
` + body + "\n"
	if err := os.WriteFile(coord, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	calls := func() string {
		t.Helper()
		log, err := os.ReadFile(filepath.Join(dir, "calls"))
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(log))
	}
	return &Client{Coord: coord}, calls, dir
}

func requireDeadlineError(t *testing.T, err error, operation string, started bool) {
	t.Helper()
	var deadline *DeadlineError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &deadline) ||
		deadline.Operation != operation || deadline.Started != started {
		t.Fatalf("wanted %s deadline error (started=%v), got %v", operation, started, err)
	}
}

func TestWaitDeadlineCancelsCoord(t *testing.T) {
	client, calls, _ := newDeadlineCoord(t, "exec sleep 5")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := client.FindByTitleContext(ctx, "resource")
	requireDeadlineError(t, err, "list", true)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("lookup cancellation took %v", elapsed)
	}
	if got := calls(); got != "list --all --limit 0 --json" {
		t.Errorf("lookup called %q", got)
	}
}

func TestWaitDeadlineBoundsInheritedOutput(t *testing.T) {
	for _, operation := range []string{"claim", "show"} {
		t.Run(operation, func(t *testing.T) {
			// The direct coord process exits successfully. The child retains
			// both descriptors and has a bounded lifetime if cleanup cannot run.
			client, calls, dir := newDeadlineCoord(t, `
sleep 5 &
printf '%s\n' "$!" > child
printf '{"id":"task-1"}\n'
`)
			cleanCoordOutputChild(t, dir)

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			start := time.Now()
			if operation == "claim" {
				if err := client.ClaimContext(ctx, "task-1"); err != nil {
					t.Fatalf("successful claim with inherited descriptors: %v", err)
				}
				if got := calls(); got != "update task-1 --claim --json" {
					t.Errorf("claim called %q", got)
				}
			} else {
				_, err := client.ShowContext(ctx, "task-1")
				if err == nil || !strings.Contains(err.Error(), exec.ErrWaitDelay.Error()) {
					t.Fatalf("show accepted an incomplete response: %v", err)
				}
			}
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Errorf("output drain took %v", elapsed)
			}
		})
	}
}

func TestWaitDeadlineClaimNearExpiry(t *testing.T) {
	client, calls, dir := newDeadlineCoord(t, `
sleep 5 &
printf '%s\n' "$!" > child
read -r release < claim-gate
`)
	cleanCoordOutputChild(t, dir)
	gatePath := filepath.Join(dir, "claim-gate")
	if err := syscall.Mkfifo(gatePath, 0600); err != nil {
		t.Fatal(err)
	}
	gate, err := os.OpenFile(gatePath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()

	// Release the wrapper less than one drain allowance before expiry.
	// The descendant retains stderr across the deadline.
	deadline := time.Now().Add(300 * time.Millisecond)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	released := make(chan error, 1)
	time.AfterFunc(time.Until(deadline)-20*time.Millisecond, func() {
		_, err := gate.WriteString("finish claim\n")
		released <- err
	})
	claimErr := client.ClaimContext(ctx, "task-1")
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if claimErr != nil {
		t.Fatalf("timely claim with a descendant holding stderr: %v", claimErr)
	}
	if got := calls(); got != "update task-1 --claim --json" {
		t.Errorf("claim called %q", got)
	}
}

func cleanCoordOutputChild(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() {
		raw, err := os.ReadFile(filepath.Join(dir, "child"))
		if err != nil {
			t.Error(err)
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 1 {
			t.Errorf("bad child PID %q", raw)
			return
		}
		child, err := os.FindProcess(pid)
		if err != nil {
			t.Error(err)
			return
		}
		if err := child.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
	})
}

func TestWaitDeadlineClaimReceipt(t *testing.T) {
	t.Run("started without receipt", func(t *testing.T) {
		client, calls, dir := newDeadlineCoord(t, `
printf 'recorded\n' > claim
exec sleep 5
`)
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		requireDeadlineError(t, client.ClaimContext(ctx, "task-1"), "claim", true)
		if _, err := os.Stat(filepath.Join(dir, "claim")); err != nil {
			t.Errorf("claim write was not recorded: %v", err)
		}
		if got := calls(); got != "update task-1 --claim --json" {
			t.Errorf("claim called %q", got)
		}
	})

	t.Run("timely unsuccessful exit", func(t *testing.T) {
		client, _, _ := newDeadlineCoord(t, "echo 'claim rejected' >&2\nexit 3")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err := client.ClaimContext(ctx, "task-1")
		if err == nil || err.Error() != "coord update failed: claim rejected" {
			t.Fatalf("unexpected claim error: %v", err)
		}
	})

	t.Run("expired before launch", func(t *testing.T) {
		client, calls, _ := newDeadlineCoord(t, "exit 0")
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		requireDeadlineError(t, client.ClaimContext(ctx, "task-1"), "claim", false)
		requireDeadlineError(t, client.SyncContext(ctx), "sync", false)
		requireDeadlineError(t, client.NoteContext(ctx, "task-1", "note text"), "note", false)
		_, err := client.ShowContext(ctx, "task-1")
		requireDeadlineError(t, err, "show", false)
		if got := calls(); got != "" {
			t.Errorf("expired operations called %q", got)
		}
	})
}

const deadlineRegistrationCoord = `
case "$1" in
  version)
    if [ "$STALL" = version ]; then exec sleep 5; fi
    echo '{"version":"1.3.4","build":"7ef2fd05e"}' ;;
  dolt)
    echo '{"backend":"dolt","embedded":false,"connection_ok":true,"host":"127.0.0.1","port":3307,"database":"leases"}' ;;
  sql)
    echo '[{"database_name":"leases","branch_name":"main","dolt_version":"2.7.6"}]' ;;
  config)
    case "$3" in
      lease.registry.authority)
        echo '{"key":"lease.registry.authority","value":"127.0.0.1:3307/leases@main"}' ;;
      issue_prefix)
        echo '{"key":"issue_prefix","value":"lease"}' ;;
      *) exit 99 ;;
    esac ;;
  create)
    printf '{"id":"%s","title":"%s"}\n' "$3" "$5" > registry
    if [ "$STALL" = create ]; then exec sleep 5; fi
    if [ "$STALL" = uncertain ]; then echo '{"error":"reply lost"}'; exit 1; fi
    cat registry ;;
  list)
    if [ "$STALL" = list ]; then exec sleep 5; fi
    printf '[%s]\n' "$(cat registry)" ;;
  *) exit 99 ;;
esac
`

func TestWaitDeadlineRegistrationTransitions(t *testing.T) {
	t.Setenv("BEADS_DOLT_SERVER_SOCKET", "")
	for _, tc := range []struct {
		operation string
		wantCalls int
		persisted bool
	}{
		{operation: "version", wantCalls: 1},
		{operation: "create", wantCalls: 6, persisted: true},
		{operation: "list", wantCalls: 7, persisted: true},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			t.Setenv("STALL", tc.operation)
			client, calls, dir := newDeadlineCoord(t, deadlineRegistrationCoord)
			ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
			defer cancel()
			start := time.Now()
			_, _, err := client.RegisterContext(ctx, "resource", "description")
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("registration cancellation took %v", elapsed)
			}
			requireDeadlineError(t, err, tc.operation, true)
			if got := strings.Contains(err.Error(), "registration for \"resource\"") &&
				strings.Contains(err.Error(), "may persist"); got != tc.persisted {
				t.Errorf("registration persistence diagnostic: %v", err)
			}
			_, statErr := os.Stat(filepath.Join(dir, "registry"))
			if tc.persisted && statErr != nil || !tc.persisted && !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("unexpected registration marker: %v", statErr)
			}
			if got := strings.Split(calls(), "\n"); len(got) != tc.wantCalls ||
				!strings.HasPrefix(got[len(got)-1], tc.operation+" ") {
				t.Errorf("unexpected registration commands: %q", got)
			}
		})
	}

	t.Run("recovers uncertain create within budget", func(t *testing.T) {
		t.Setenv("STALL", "uncertain")
		client, calls, _ := newDeadlineCoord(t, deadlineRegistrationCoord)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		task, fresh, err := client.RegisterContext(ctx, "resource", "description")
		if err != nil || fresh || task.ID != registryID("lease", "resource") {
			t.Fatalf("registration recovery got task=%+v fresh=%v err=%v", task, fresh, err)
		}
		if got := calls(); !strings.HasSuffix(got, "\nlist --all --limit 0 --json") {
			t.Errorf("missing registration read-back: %q", got)
		}
	})
}
