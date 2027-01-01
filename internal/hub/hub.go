// Package hub is beads-lease's Beads client. It shells out to the coordination
// hub's bin/coord wrapper (bd + dolt) — beads-lease owns no state of its own; the
// hub is the sole source of truth.
package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/config"
)

// Task is the subset of a bd issue beads-lease reads.
type Task struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Assignee *string `json:"assignee"`
	Status   string  `json:"status"`

	LeaseExpiresRaw string `json:"lease_expires_at"`
	LeaseExpiresAlt string `json:"leaseExpiresAt"`
	HeartbeatAtRaw  string `json:"heartbeat_at"`
	HeartbeatAtAlt  string `json:"heartbeatAt"`
}

// LeaseExpires parses the lease expiry in whatever shape bd emits.
func (t Task) LeaseExpires() *time.Time {
	return parseTimestamp(t.LeaseExpiresRaw, t.LeaseExpiresAlt)
}

// HeartbeatAt parses the last heartbeat timestamp in whatever shape bd emits.
func (t Task) HeartbeatAt() *time.Time {
	return parseTimestamp(t.HeartbeatAtRaw, t.HeartbeatAtAlt)
}

func parseTimestamp(candidates ...string) *time.Time {
	for _, raw := range candidates {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05.999999Z07:00",
			"2006-01-02 15:04:05Z07:00",
			"2006-01-02 15:04:05.999999",
			"2006-01-02 15:04:05",
		} {
			if v, err := time.Parse(layout, raw); err == nil {
				return &v
			}
		}
	}
	return nil
}

// Holder returns the trimmed assignee ("" when unassigned).
func (t Task) Holder() string {
	if t.Assignee == nil {
		return ""
	}
	return strings.TrimSpace(*t.Assignee)
}

// Client runs the coordination hub wrapper.
type Client struct {
	Coord string
}

// New verifies the actor identity (environment-provided, never stored) and
// resolves the coord wrapper path. Both come from configuration.
func New() (*Client, error) {
	cfg := config.Load()
	// bd only reads BEADS_ACTOR; pin the resolved identity (default, or from a
	// custom actorEnv) so the claim bd records is the one compared against later.
	if err := os.Setenv("BEADS_ACTOR", cfg.Actor()); err != nil {
		return nil, err
	}
	return &Client{Coord: cfg.ResolveCoord()}, nil
}

// Actor is the claiming identity (the configured actor env var; BEADS_ACTOR
// is always accepted as a fallback).
func Actor() string { return config.Load().Actor() }

// DeadlineError identifies a coord operation that did not complete in time.
type DeadlineError struct {
	Operation string
	Started   bool
}

func (e *DeadlineError) Error() string {
	if e.Started {
		return fmt.Sprintf("coord %s: acquisition deadline exceeded while waiting for the command", e.Operation)
	}
	return fmt.Sprintf("coord %s: acquisition deadline exceeded before command start", e.Operation)
}

func (e *DeadlineError) Unwrap() error { return context.DeadlineExceeded }

const maxOutputDrain = 25 * time.Millisecond

func (c *Client) run(args ...string) (string, error) {
	out, _, err := c.runContext(context.Background(), args[0], args...)
	return out, err
}

func (c *Client) runContext(ctx context.Context, operation string, args ...string) (string, bool, error) {
	cmd := exec.CommandContext(ctx, c.Coord, args...)
	var out, errb strings.Builder
	var claimStderr, claimStderrWriter *os.File
	if operation == "claim" && ctx.Done() != nil {
		// A claim is confirmed by the wrapper's exit status. Give it a
		// file descriptor directly so Wait never drains descendant output.
		// Stdout is unused. Capture stderr separately for a failed claim.
		var err error
		claimStderr, claimStderrWriter, err = os.Pipe()
		if err != nil {
			return "", false, coordFailure(args[0], "", "", err)
		}
		defer claimStderr.Close()
		defer claimStderrWriter.Close()
		cmd.Stderr = claimStderrWriter
	} else {
		cmd.Stdout, cmd.Stderr = &out, &errb
	}
	if ctx.Done() != nil {
		prepareCoordCommand(cmd)
		cmd.WaitDelay = maxOutputDrain
	}
	deadline, timed := ctx.Deadline()
	if err := ctx.Err(); err != nil {
		return "", false, commandContextError(operation, false, err)
	}
	if timed {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return "", false, &DeadlineError{Operation: operation}
		}
		cmd.WaitDelay = min(maxOutputDrain, remaining)
	}

	if err := cmd.Start(); err != nil {
		if timed && !time.Now().Before(deadline) {
			return "", false, &DeadlineError{Operation: operation}
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", false, commandContextError(operation, false, ctxErr)
		}
		return "", false, coordFailure(args[0], "", "", err)
	}
	var claimDiagnostic chan string
	if claimStderr != nil {
		claimStderrWriter.Close()
		claimDiagnostic = make(chan string, 1)
		go func() {
			diagnostic, _ := io.ReadAll(claimStderr)
			claimDiagnostic <- string(diagnostic)
		}()
	}
	err := cmd.Wait()
	if timed && !time.Now().Before(deadline) {
		return out.String(), true, &DeadlineError{Operation: operation, Started: true}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return out.String(), true, commandContextError(operation, true, ctxErr)
	}

	if err != nil {
		diagnostic := errb.String()
		if claimStderr != nil {
			drainUntil := time.Now().Add(maxOutputDrain)
			if timed && deadline.Before(drainUntil) {
				drainUntil = deadline
			}
			if claimStderr.SetReadDeadline(drainUntil) != nil {
				claimStderr.Close()
			}
			diagnostic = <-claimDiagnostic
		}
		return out.String(), true, coordFailure(args[0], diagnostic, out.String(), err)
	}
	return out.String(), true, nil
}

func commandContextError(operation string, started bool, err error) error {
	if err == context.DeadlineExceeded {
		return &DeadlineError{Operation: operation, Started: started}
	}
	return fmt.Errorf("coord %s: %w", operation, err)
}

func coordFailure(command, stderr, stdout string, err error) *cliutil.E {
	msg := strings.TrimSpace(stderr)
	if msg == "" && strings.TrimSpace(stdout) != "" {
		// Native Beads can report diagnostics as JSON on stdout in --json mode.
		var diagnostic struct {
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(stdout), &diagnostic) == nil && strings.TrimSpace(diagnostic.Error) != "" {
			msg = strings.TrimSpace(diagnostic.Error)
		}
	}
	if msg == "" {
		msg = err.Error()
	}
	e := hubFailure("coord %s failed: %s", command, msg)
	e.Cause = err
	return e
}

func hubFailure(format string, args ...any) *cliutil.E {
	return cliutil.WithReason(cliutil.Internal(format, args...), "hub-failure")
}

// List returns the hub's default issue listing.
func (c *Client) List() ([]Task, error) {
	return c.ListContext(context.Background())
}

// ListContext returns the hub's default issue listing within the context budget.
func (c *Client) ListContext(ctx context.Context) ([]Task, error) {
	out, _, err := c.runContext(ctx, "list", "list", "--json")
	if err != nil {
		return nil, err
	}
	var tasks []Task
	if err := json.Unmarshal([]byte(out), &tasks); err != nil {
		return nil, cliutil.Internal("could not parse hub list output: %v", err)
	}
	return tasks, nil
}

// Show returns one issue, tolerating both bd shapes (object and array).
func (c *Client) Show(id string) (Task, error) {
	return c.ShowContext(context.Background(), id)
}

// ShowContext returns one issue within the context budget.
func (c *Client) ShowContext(ctx context.Context, id string) (Task, error) {
	out, _, err := c.runContext(ctx, "show", "show", id, "--json")
	if err != nil {
		return Task{}, err
	}
	var one Task
	if err := json.Unmarshal([]byte(out), &one); err == nil && one.ID != "" {
		return one, nil
	}
	var arr []Task
	if err := json.Unmarshal([]byte(out), &arr); err == nil && len(arr) > 0 {
		return arr[0], nil
	}
	return Task{}, cliutil.Internal("could not parse hub show output for %s", id)
}

// FindByTitle locates a unique task by case-insensitive title, including closed tasks.
func (c *Client) FindByTitle(title string) (Task, bool, error) {
	return c.FindByTitleContext(context.Background(), title)
}

// FindByTitleContext locates a unique task within the context budget.
func (c *Client) FindByTitleContext(ctx context.Context, title string) (Task, bool, error) {
	out, _, err := c.runContext(ctx, "list", "list", "--all", "--limit", "0", "--json")
	if err != nil {
		return Task{}, false, err
	}
	var tasks []*Task
	if err := json.Unmarshal([]byte(out), &tasks); err != nil {
		return Task{}, false, hubFailure("could not parse hub list output: %v", err)
	}
	if tasks == nil {
		return Task{}, false, hubFailure("could not parse hub list output: expected an array")
	}

	var match Task
	var ids []string
	for _, task := range tasks {
		if task == nil {
			return Task{}, false, hubFailure("could not parse hub list output: expected a task object")
		}
		storedTitle := strings.TrimSpace(task.Title)
		if storedTitle == "" {
			return Task{}, false, hubFailure("hub task %q has a missing or empty title", task.ID)
		}
		if !strings.EqualFold(storedTitle, title) {
			continue
		}
		if task.ID == "" || strings.HasPrefix(task.ID, "-") ||
			strings.ContainsFunc(task.ID, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return Task{}, false, hubFailure("hub task matching title %q has an unusable task ID", title)
		}
		match = *task
		ids = append(ids, task.ID)
	}
	switch len(ids) {
	case 0:
		return Task{}, false, nil
	case 1:
		return match, true, nil
	default:
		slices.Sort(ids)
		return Task{}, false, hubFailure("ambiguous hub task title %q: matching task IDs: %s", title, strings.Join(ids, ", "))
	}
}

// Claim atomically claims the task for BEADS_ACTOR (bd semantics: idempotent
// when the holder is you).
func (c *Client) Claim(id string) error {
	return c.ClaimContext(context.Background(), id)
}

// ClaimContext claims the task within the context budget.
func (c *Client) ClaimContext(ctx context.Context, id string) error {
	_, _, err := c.runContext(ctx, "claim", "update", id, "--claim", "--json")
	return err
}

// ReclaimContext runs bd's reaper for one task, reverting its claim only when
// the lease expired at least olderThan ago. The per-task scope and
// --any-replica let a waiting actor recover a dead holder's lease without
// sweeping other foreign leases; bd re-checks expiry atomically before writing.
func (c *Client) ReclaimContext(ctx context.Context, id string, olderThan time.Duration) error {
	_, _, err := c.runContext(ctx, "reclaim", "reclaim", "--id", id, "--older-than", olderThan.String(), "--any-replica", "--json")
	return err
}

// Note appends a provenance line (best effort; never fails a command).
func (c *Client) Note(id, text string) {
	_ = c.NoteContext(context.Background(), id, text)
}

// NoteContext appends a provenance line within the context budget.
func (c *Client) NoteContext(ctx context.Context, id, text string) error {
	_, _, err := c.runContext(ctx, "note", "note", id, text)
	return err
}

// guardMismatchExit is bd's exit code when an --if-assignee precondition no
// longer holds; nothing was written.
const guardMismatchExit = 13

// ErrNotHolder reports that a conditional write found another holder.
var ErrNotHolder = errors.New("no longer held by this actor")

// Reopen clears status and assignee in one write, only while holder still has
// the task. A separate lookup or a second write could erase the claim of an
// actor who took the lease in between. Failures are returned so a release
// that did not take effect is never reported as success.
func (c *Client) Reopen(id, holder string) error {
	_, err := c.run("update", id, "--status", "open", "--assignee", "", "--if-assignee", holder, "--json")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == guardMismatchExit {
		return fmt.Errorf("%w: %v", ErrNotHolder, err)
	}
	return err
}

// ClaimRefused reports whether bd itself refused the claim (held by another
// actor or in an unclaimable status), as opposed to a hub that failed.
func ClaimRefused(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already claimed") ||
		strings.Contains(msg, "already-claimed") ||
		strings.Contains(msg, "not claimable")
}

// Heartbeat pushes the lease expiry forward (bd: only the holder may).
func (c *Client) Heartbeat(id string) error {
	return c.HeartbeatContext(context.Background(), id)
}

// HeartbeatContext renews the lease within the context budget.
func (c *Client) HeartbeatContext(ctx context.Context, id string) error {
	_, _, err := c.runContext(ctx, "heartbeat", "heartbeat", id)
	return err
}

// Sync git-round-trips the hub so cross-machine claims become visible.
func (c *Client) Sync() error {
	return c.SyncContext(context.Background())
}

// SyncContext refreshes the hub within the context budget.
func (c *Client) SyncContext(ctx context.Context) error {
	_, _, err := c.runContext(ctx, "sync", "sync", "--json")
	return err
}

// Describe is the registry task's description on first registration.
func Describe(key string) string {
	return fmt.Sprintf(
		"Fleet resource lease. Claim with %s %s, release when done. Protocol: %s",
		config.Load().Name, key, config.Load().ProtocolDoc)
}
