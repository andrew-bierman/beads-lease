// Package lease is beads-lease's domain logic: register/claim/release/status/
// heartbeat over hub tasks titled "Resource lease: <name>".
package lease

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/config"
	"github.com/andrew-bierman/beads-lease/internal/hub"
)

// Prefix and TitlePrefix come from configuration so a rebrand is a config
// edit, not a code change.
var (
	Prefix      = config.Load().ResourcePrefix
	TitlePrefix = config.Load().TitlePrefix
)

// Ref is a normalized resource name.
type Ref struct{ Key string }

// Normalize accepts "cpu-quiet-window" or "resource:cpu-quiet-window".
func Normalize(s string) Ref {
	return Ref{Key: strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), Prefix))}
}

func (r Ref) ID() string    { return Prefix + r.Key }
func (r Ref) Title() string { return TitlePrefix + r.Key }

// Holder returns the task's current holder ("" when free).
func Holder(t hub.Task) string { return t.Holder() }

// Held reports an assigned, in_progress claim. A claim whose lease expiry has
// passed still reports Held until a reaper reverts it; use ExpiredAt to check
// liveness and ReclaimableAt for the grace window before takeover.
func Held(t hub.Task) bool { return Holder(t) != "" && t.Status == "in_progress" }

// Expired reports whether t carries a parsed lease expiry at or before now.
func Expired(t hub.Task) bool { return ExpiredAt(t, time.Now()) }

// ExpiredAt reports whether t carries a parsed lease expiry at or before now.
func ExpiredAt(t hub.Task, now time.Time) bool {
	e := t.LeaseExpires()
	return e != nil && !now.Before(*e)
}

// defaultReclaimGrace is twice bd's default 5m lease TTL, matching
// `bd reclaim`'s own default --older-than window.
const defaultReclaimGrace = 10 * time.Minute

// reclaimGrace returns the pause window past lease expiry before another actor
// may reclaim the task: twice the lease TTL observed on the task, falling back
// to twice bd's default TTL when heartbeat_at is unavailable.
func reclaimGrace(t hub.Task) time.Duration {
	expires, heartbeat := t.LeaseExpires(), t.HeartbeatAt()
	if expires != nil && heartbeat != nil {
		if ttl := expires.Sub(*heartbeat); ttl > 0 {
			return 2 * ttl
		}
	}
	return defaultReclaimGrace
}

// Reclaimable reports whether t's lease expired longer ago than the reclaim
// grace window, so acquire may run a scoped bd reclaim and retry the claim.
func Reclaimable(t hub.Task) bool { return ReclaimableAt(t, time.Now()) }

// ReclaimableAt reports whether t's lease expired strictly longer ago than
// its reclaim grace window.
func ReclaimableAt(t hub.Task, now time.Time) bool {
	e := t.LeaseExpires()
	return e != nil && now.Sub(*e) > reclaimGrace(t)
}

const closedRegistryTask = "%s: registry task %s is closed"

func noteSuffix(note string) string {
	if strings.TrimSpace(note) == "" {
		return ""
	}
	return " — " + strings.TrimSpace(note)
}

// ExpirySuffix renders " (expires in 12m)" when bd granted a lease expiry.
func ExpirySuffix(t hub.Task) string {
	if e := t.LeaseExpires(); e != nil {
		return " (" + cliutil.Rel(*e) + ")"
	}
	return ""
}

// Resolve finds the registry task or registers it.
func Resolve(c *hub.Client, r Ref) (hub.Task, bool, error) {
	return resolve(context.Background(), c, r)
}

func resolve(ctx context.Context, c *hub.Client, r Ref) (hub.Task, bool, error) {
	t, found, err := c.FindByTitleContext(ctx, r.Title())
	if err != nil || found {
		return t, false, err
	}
	return c.RegisterContext(ctx, r.Title(), hub.Describe(r.Key))
}

// Acquire claims the resource within wait when positive. With zero wait it
// makes one immediate attempt without an acquisition deadline.
// bd's claim carries a real lease TTL configured by bd itself; `ttl` is the
// advisory intended hold time recorded in the task note.
func Acquire(c *hub.Client, r Ref, ttl time.Duration, note string, wait time.Duration) (hub.Task, error) {
	return AcquireUntil(nil, c, r, ttl, note, wait)
}

// AcquireUntil is Acquire that stops waiting for a busy lease once stop is
// closed. Hub calls already in flight finish, so a claim is never abandoned
// halfway.
func AcquireUntil(stop <-chan struct{}, c *hub.Client, r Ref, ttl time.Duration, note string, wait time.Duration) (hub.Task, error) {
	ctx := context.Background()
	if wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	}
	return acquire(ctx, c, r, ttl, note, func(ctx context.Context) bool { return waitForAcquirePoll(ctx, stop) })
}

func acquire(ctx context.Context, c *hub.Client, r Ref, ttl time.Duration, note string, waitForPoll func(context.Context) bool) (hub.Task, error) {
	actor := hub.Actor()
	var lastBusy error
	for polls := 1; ; polls++ {
		t, fresh, err := resolve(ctx, c, r)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				if lastBusy != nil {
					return hub.Task{}, lastBusy
				}
				return hub.Task{}, acquisitionHubFailure(r, err)
			}
			return hub.Task{}, err
		}
		if t.Status == "closed" {
			return hub.Task{}, cliutil.Contention(closedRegistryTask, r.ID(), t.ID)
		}
		if fresh {
			fmt.Fprintf(os.Stderr, "registered %s (task %s)\n", r.ID(), t.ID)
		}
		// A lapsed lease is not ours to take until it is older than the grace
		// window. Then bd reclaim scopes the revert to this task and re-checks
		// expiry atomically, so a concurrent heartbeat is never clobbered.
		takeover := Held(t) && Reclaimable(t)
		if takeover {
			if err := c.ReclaimContext(ctx, t.ID, reclaimGrace(t)); err != nil {
				return hub.Task{}, acquisitionHubFailure(r, err)
			}
		}
		if !Held(t) || Holder(t) == actor || takeover {
			claimed, err := claimResolved(ctx, c, r, t, ttl, actor, note)
			var refused *cliutil.E
			if err == nil || !errors.As(err, &refused) || refused.Reason != "already-claimed" {
				return claimed, err
			}
			// Another actor won between lookup and claim, or client clock skew
			// triggered an early reclaim attempt that the hub authoritatively refused.
			if Held(t) && Holder(t) != actor {
				lastBusy = busyClaim(r, t)
			} else {
				lastBusy = err
			}
		} else {
			lastBusy = busyClaim(r, t)
		}
		if ctx.Done() == nil || !waitForPoll(ctx) || acquisitionExpired(ctx) {
			return hub.Task{}, lastBusy
		}
		// Sync before every sixth local poll so remote releases become visible.
		if polls%6 == 0 {
			if err := c.SyncContext(ctx); errors.Is(err, context.DeadlineExceeded) || acquisitionExpired(ctx) {
				return hub.Task{}, lastBusy
			}
		}
	}
}

func waitForAcquirePoll(ctx context.Context, stop <-chan struct{}) bool {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-stop:
		return false
	case <-timer.C:
		return true
	}
}

func acquisitionExpired(ctx context.Context) bool {
	deadline, timed := ctx.Deadline()
	return timed && !time.Now().Before(deadline)
}

func claimResolved(ctx context.Context, c *hub.Client, r Ref, t hub.Task, ttl time.Duration, actor, note string) (hub.Task, error) {
	if err := c.ClaimContext(ctx, t.ID); err != nil {
		var deadline *hub.DeadlineError
		if errors.As(err, &deadline) {
			if deadline.Started {
				return hub.Task{}, cliutil.WithReason(cliutil.Internal(
					"%s: acquisition deadline exceeded before claim confirmation. The write may have taken effect. Refresh the hub view if needed, then recheck ownership with %s status %s before retrying.",
					r.ID(), config.Load().Name, r.Key), "claim-unconfirmed")
			}
			return hub.Task{}, acquisitionHubFailure(r, err)
		}
		if !hub.ClaimRefused(err) {
			return hub.Task{}, acquisitionHubFailure(r, err)
		}
		return hub.Task{}, cliutil.Contention("%s: claim failed (%v)", r.ID(), err)
	}

	confirmed := t
	if !acquisitionExpired(ctx) {
		if shown, err := c.ShowContext(ctx, t.ID); err == nil && shown.ID != "" {
			confirmed = shown
		}
	}
	if !acquisitionExpired(ctx) {
		_ = c.NoteContext(ctx, t.ID, fmt.Sprintf("reserved ~%s by %s%s",
			cliutil.Human(ttl), actor, noteSuffix(note)))
	}
	return confirmed, nil
}

func acquisitionHubFailure(r Ref, err error) *cliutil.E {
	return cliutil.WithReason(cliutil.Internal("%s: %v", r.ID(), err), "hub-failure")
}

func busyClaim(r Ref, t hub.Task) *cliutil.E {
	return cliutil.Contention(
		"%s: already-claimed by %s%s — defer heavy work or message them (%s status %s re-checks)",
		r.ID(), Holder(t), ExpirySuffix(t), config.Load().Name, r.Key)
}

// AcquireDryRun validates whether the caller could acquire r using only
// read-only hub lookups. It returns the existing registry task
// when registered (zero value when unregistered) without creating, claiming,
// noting, or polling.
func AcquireDryRun(c *hub.Client, r Ref) (hub.Task, bool, error) {
	actor := hub.Actor()
	t, found, err := c.FindByTitle(r.Title())
	if err != nil {
		return hub.Task{}, false, err
	}
	if found && t.Status == "closed" {
		return hub.Task{}, true, cliutil.Contention(closedRegistryTask, r.ID(), t.ID)
	}
	// A lease still inside the reclaim grace window refuses. One past it would
	// be scoped-reclaimed by Acquire before claiming, so the read-only preview
	// reports it as acquirable without performing the reclaim.
	if found && Held(t) && Holder(t) != actor && !Reclaimable(t) {
		return hub.Task{}, true, busyClaim(r, t)
	}
	return t, found, nil
}

func requireOwnedClaim(c *hub.Client, r Ref, unregisteredDetail string) (hub.Task, error) {
	t, found, err := c.FindByTitle(r.Title())
	if err != nil {
		return hub.Task{}, err
	}
	if !found {
		return hub.Task{}, cliutil.NotYours("%s: %s", r.ID(), unregisteredDetail)
	}
	if t.Status == "closed" {
		return hub.Task{}, cliutil.NotYours(closedRegistryTask, r.ID(), t.ID)
	}
	h := Holder(t)
	if h != hub.Actor() {
		return hub.Task{}, cliutil.NotYours("%s: not yours (held by '%s') — refusing",
			r.ID(), orNobody(h))
	}
	return t, nil
}

// ReleaseDryRun verifies that r is registered and held by the caller without
// mutating the hub task.
func ReleaseDryRun(c *hub.Client, r Ref) (hub.Task, error) {
	return requireOwnedClaim(c, r, "nothing to release (never registered)")
}

// ReleaseReceipt ends the caller's own claim and returns the released task;
// anyone else's is refused.
func ReleaseReceipt(c *hub.Client, r Ref, reason string) (hub.Task, error) {
	t, err := requireOwnedClaim(c, r, "nothing to release (never registered)")
	if err != nil {
		return hub.Task{}, err
	}
	if err := c.Reopen(t.ID, Holder(t)); errors.Is(err, hub.ErrNotHolder) {
		return hub.Task{}, cliutil.NotYours("%s: not yours — lease lost before release (%v)", r.ID(), err)
	} else if err != nil {
		return hub.Task{}, cliutil.WithReason(cliutil.Internal(
			"%s: release did not take effect; the lease may still be held (%v)", r.ID(), err),
			"hub-failure")
	}
	c.Note(t.ID, fmt.Sprintf("released by %s%s", hub.Actor(), noteSuffix(reason)))
	return t, nil
}

// Release ends the caller's own claim; anyone else's is refused.
func Release(c *hub.Client, r Ref, reason string) error {
	_, err := ReleaseReceipt(c, r, reason)
	return err
}

// HeartbeatDryRun verifies that r is registered and actively held by the caller
// without renewing the lease or mutating the hub.
func HeartbeatDryRun(c *hub.Client, r Ref) (hub.Task, error) {
	t, err := requireOwnedClaim(c, r, "never registered")
	if err != nil {
		return hub.Task{}, err
	}
	if !Held(t) {
		return hub.Task{}, cliutil.WithReason(cliutil.Internal(
			"%s: lease is not active (status %s)", r.ID(), orNobody(t.Status)),
			"claim-lost")
	}
	return t, nil
}

// Heartbeat renews the caller's own lease.
func Heartbeat(c *hub.Client, r Ref) (hub.Task, error) {
	t, err := requireOwnedClaim(c, r, "never registered")
	if err != nil {
		return hub.Task{}, err
	}
	if !Held(t) {
		return hub.Task{}, cliutil.WithReason(cliutil.Internal(
			"%s: lease is not active (status %s)", r.ID(), orNobody(t.Status)),
			"claim-lost")
	}
	if err := c.Heartbeat(t.ID); err != nil {
		return hub.Task{}, cliutil.WithReason(cliutil.Internal(
			"%s: heartbeat refused — lease lost or reclaimed (%v)", r.ID(), err),
			"claim-lost")
	}
	shown, err := c.Show(t.ID)
	if err != nil {
		// The renewal took effect; only the new expiry is unknown.
		t.LeaseExpiresRaw, t.LeaseExpiresAlt = "", ""
		return t, nil
	}
	return shown, nil
}

func rowOf(t hub.Task, key string) cliutil.LeaseRow {
	row := cliutil.LeaseRow{
		Resource:  Prefix + key,
		Holder:    Holder(t),
		Status:    t.Status,
		ExpiresAt: t.LeaseExpires(),
		TaskID:    t.ID,
	}
	switch {
	case Held(t):
		row.State = "held"
	case Holder(t) != "":
		row.State = "stale"
	default:
		row.State = "free"
	}
	return row
}

// Lookup returns one resource's row; registered=false when never claimed.
func Lookup(c *hub.Client, r Ref) (cliutil.LeaseRow, bool, error) {
	t, found, err := c.FindByTitle(r.Title())
	if err != nil || !found {
		return cliutil.LeaseRow{Resource: r.ID(), State: "unregistered"}, false, err
	}
	return rowOf(t, r.Key), true, nil
}

// Rows lists every resource lease in the hub, sorted by name.
func Rows(c *hub.Client) ([]cliutil.LeaseRow, error) {
	tasks, err := c.List()
	if err != nil {
		return nil, err
	}
	var rows []cliutil.LeaseRow
	for _, t := range tasks {
		title := strings.TrimSpace(t.Title)
		if len(title) < len(TitlePrefix) || !strings.EqualFold(title[:len(TitlePrefix)], TitlePrefix) {
			continue
		}
		name := strings.TrimSpace(title[len(TitlePrefix):])
		rows = append(rows, rowOf(t, name))
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Resource < rows[j].Resource })
	return rows, nil
}

func orNobody(h string) string {
	if h == "" {
		return "nobody"
	}
	return h
}
