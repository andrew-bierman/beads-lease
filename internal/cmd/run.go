package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/config"
	"github.com/andrew-bierman/beads-lease/internal/hub"
	"github.com/andrew-bierman/beads-lease/internal/lease"
)

var (
	runResource string
	runTTL      string
	runWait     string
	runNote     string
	runPriority bool
)

var runCmd = &cobra.Command{
	Use:     "run [flags] <resource> [minutes] [note...] -- <command> [args...]",
	Aliases: []string{"exec"},
	Short:   "claim a resource, run a command while holding it, release on exit",
	Long: `Claims the resource (refusing — or waiting, with --wait — if another
actor holds it), runs the command, heartbeats the lease for as long as the
command lives, and releases on exit whatever the outcome. If the lease is
lost (expired and reclaimed), the worker is stopped: a claim you no longer
hold must not keep running.`,
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		currentOp = "run"
		dash := cmd.ArgsLenAtDash()
		if dash < 0 || dash >= len(args) {
			return cliutil.Usagef("run needs a command after -- (beads-lease run <resource> -- <cmd...>)")
		}
		argv := args[dash:]
		res, ttlRaw, note := parseCompatArgs(args[:dash], runResource, runTTL, runNote)
		r, err := parseResource(res)
		if err != nil {
			return err
		}
		ttl, err := cliutil.ParseTTL(ttlRaw)
		if err != nil {
			return err
		}
		wait, err := parseWait(runWait)
		if err != nil {
			return err
		}
		c, err := hub.New()
		if err != nil {
			return err
		}
		currentRes = r.ID()
		// A claimed lease must be released, so from the claim on an interrupt
		// may stop the wait or the worker but not this process.
		sig := make(chan os.Signal, 2)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(sig)
		t, interrupted, err := acquireInterruptible(sig, c, r, ttl, note, wait)
		if err != nil {
			if interrupted {
				return cliutil.WithReason(&cliutil.E{Code: cliutil.ExitInterrupt,
					Msg: fmt.Sprintf("interrupted while acquiring: %v", err)}, "interrupted")
			}
			return err
		}
		if interrupted {
			if err := lease.Release(c, r, "run interrupted before start"); err != nil {
				fmt.Fprintf(os.Stderr, "%s: release failed: %v\n", config.Load().Name, err)
			}
			return cliutil.WithReason(&cliutil.E{
				Code: cliutil.ExitInterrupt,
				Msg:  fmt.Sprintf("%s: interrupted before starting command", r.ID()),
			}, "interrupted")
		}
		fmt.Fprintf(os.Stderr, "%s: held by %s for: %s%s\n",
			r.ID(), hub.Actor(), strings.Join(argv, " "), lease.ExpirySuffix(t))

		rc, lost := supervise(c, t, argv, runPriority, sig)

		if err := lease.Release(c, r, fmt.Sprintf("run exited rc=%d", rc)); err != nil {
			fmt.Fprintf(os.Stderr, "%s: release failed: %v\n", config.Load().Name, err)
		} else {
			fmt.Fprintf(os.Stderr, "%s: released (rc=%d)\n", r.ID(), rc)
		}
		if lost {
			return cliutil.WithReason(cliutil.Internal("%s: ownership lost — worker stopped", r.ID()), "claim-lost")
		}
		if rc != 0 {
			return cliutil.ChildExit(rc)
		}
		return nil
	},
}

// acquireInterruptible acquires the lease; a first signal ends the wait for a
// busy lease and is reported, a second one gives up on a stalled hub.
func acquireInterruptible(sig <-chan os.Signal, c *hub.Client, r lease.Ref, ttl time.Duration, note string, wait time.Duration) (hub.Task, bool, error) {
	stop, acquired, watched := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-sig:
			close(stop)
		case <-acquired:
			return
		}
		select {
		case <-sig:
			os.Exit(cliutil.ExitInterrupt)
		case <-acquired:
		}
	}()
	t, err := lease.AcquireUntil(stop, c, r, ttl, note, wait)
	close(acquired)
	<-watched
	select {
	case <-stop:
		return t, true, err
	default:
		return t, false, err
	}
}

// supervise runs the worker under the held lease: it heartbeats while the
// worker lives and stops the worker if the lease is lost.
func supervise(c *hub.Client, t hub.Task, argv []string, lowPriority bool, sig <-chan os.Signal) (int, bool) {
	ctx, cancel := context.WithCancel(context.Background())
	lost := make(chan struct{})
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		if keepAlive(ctx, c, t) {
			close(lost)
		}
	}()
	// Wait for keepAlive to exit before returning so lease.Release never races
	// against an in-flight heartbeat or show call.
	defer func() {
		cancel()
		<-hbDone
	}()

	execArgv := argv
	if lowPriority {
		cfg := config.Load()
		var prefix []string
		switch runtime.GOOS {
		case "linux":
			prefix = strings.Fields(cfg.LowPriorityLinux)
		case "darwin":
			prefix = strings.Fields(cfg.LowPriorityDarwin)
		}
		if len(prefix) == 0 {
			fmt.Fprintf(os.Stderr, "%s: --low-priority unsupported on %s; running unprioritized\n", cfg.Name, runtime.GOOS)
		} else {
			execArgv = append(prefix, argv...)
		}
	}

	child := exec.Command(execArgv[0], execArgv[1:]...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	prepareCommand(child)
	if err := child.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", config.Load().Name, err)
		return cliutil.ExitUsage, false
	}

	done := make(chan struct{})
	go func() { _ = child.Wait(); close(done) }()

	for {
		select {
		case s := <-sig:
			_ = signalCommand(child, s)
		case <-done:
			return childExitCode(child), false
		case <-lost:
			_ = killCommand(child)
			<-done
			return childExitCode(child), true
		}
	}
}

// keepAlive renews the lease until ctx ends (false) or the lease is lost
// (true). A failed or stalled heartbeat is retried while the granted expiry is
// ahead, unless the hub confirms that the lease is no longer ours. Without a
// known expiry ahead, the first failure is a loss.
func keepAlive(ctx context.Context, c *hub.Client, t hub.Task) bool {
	const unknownCadence = 45 * time.Second
	var expiry time.Time
	if e := t.LeaseExpires(); e != nil {
		expiry = *e
	}
	var ttl time.Duration // full lease TTL, learned after the first renewal
	cadence := unknownCadence
	var lastErr error
	// Re-claiming a lease we already hold does not renew it, so the first
	// heartbeat is immediate.
	for next := time.Duration(0); ; {
		if next > 0 {
			timer := time.NewTimer(next)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false
			case <-timer.C:
			}
		} else if ctx.Err() != nil {
			return false
		}
		start := time.Now()
		budget := cadence
		if left := expiry.Sub(start); left > 0 {
			budget = min(budget, left)
		} else if ttl > 0 || (lastErr != nil && !expiry.IsZero()) {
			// A lapsed preserved expiry is only a loss after a failed beat: a
			// successful one renewed the lease even if its TTL is unreadable.
			return true
		}
		err := beat(ctx, c, t.ID, budget)
		lastErr = err
		if ctx.Err() != nil {
			return false
		}
		if err == nil {
			if ttl == 0 {
				ttl, _ = leaseTTL(ctx, c, t.ID)
				// Stay well under the TTL so a renewal can be retried in time.
				if ttl > 0 {
					cadence = min(max(ttl/3, time.Second), 60*time.Second)
				}
			}
			if ttl > 0 {
				expiry, next = start.Add(ttl), cadence
			} else if !expiry.IsZero() {
				// Preserve the known expiry instead of clobbering it with start,
				// and retry TTL discovery before that window lapses.
				if left := time.Until(expiry); left > 0 {
					next = min(cadence, max(left/3, time.Second), left)
				} else {
					next = cadence
				}
			} else {
				next = cadence
			}
			continue
		}
		left := time.Until(expiry)
		if errors.Is(err, hub.ErrNotHolder) || left <= 0 {
			return true
		}
		fmt.Fprintf(os.Stderr, "%s: heartbeat failed, retrying until the lease expires: %v\n", config.Load().Name, err)
		next = min(cadence, max(left/3, time.Second), left)
	}
}

// beat sends one heartbeat within budget. On failure it returns
// hub.ErrNotHolder when the hub confirms the lease is no longer ours.
func beat(ctx context.Context, c *hub.Client, taskID string, budget time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	err := c.HeartbeatContext(ctx, taskID)
	if err == nil {
		return nil
	}
	if t, showErr := c.ShowContext(ctx, taskID); showErr == nil && (!lease.Held(t) || lease.Holder(t) != hub.Actor()) {
		return hub.ErrNotHolder
	}
	return err
}

// leaseTTL asks the hub how long a just-renewed lease lasts (0 when unknown).
// When the hub stamps both heartbeat_at and lease_expires_at on its own clock,
// their difference is immune to client-server clock skew.
func leaseTTL(ctx context.Context, c *hub.Client, taskID string) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	t, err := c.ShowContext(ctx, taskID)
	if err != nil {
		return 0, err
	}
	e := t.LeaseExpires()
	if e == nil {
		return 0, fmt.Errorf("no lease expiry recorded")
	}
	if hb := t.HeartbeatAt(); hb != nil {
		if d := e.Sub(*hb); d > 0 {
			return d, nil
		}
	}
	return max(0, time.Until(*e)), nil
}

func childExitCode(c *exec.Cmd) int {
	if c.ProcessState == nil {
		return 1
	}
	if ws, ok := c.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		if s := ws.Signal(); s != syscall.SIGINT && s != syscall.SIGTERM {
			return 128 + int(s) // a crash or an OOM kill is not an interrupt
		}
		return cliutil.ExitInterrupt
	}
	return c.ProcessState.ExitCode()
}

func init() {
	runCmd.Flags().StringVarP(&runResource, "resource", "r", "", "resource name (or pass positionally)")
	runCmd.Flags().StringVarP(&runTTL, "ttl", "t", "", "advisory hold time (default: config defaultTTL)")
	runCmd.Flags().StringVarP(&runWait, "wait", "w", "0s", "acquisition time limit (e.g. 2m, or 0 for one immediate attempt)")
	runCmd.Flags().StringVarP(&runNote, "note", "m", "", "why you hold it")
	runCmd.Flags().BoolVar(&runPriority, "low-priority", false,
		"run the command deprioritized (nice 10 on Linux, taskpolicy -c utility on macOS); opt-in, never the default")
}
