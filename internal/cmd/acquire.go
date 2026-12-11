package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/hub"
	"github.com/andrew-bierman/beads-lease/internal/lease"
)

var (
	acquireResource string
	acquireTTL      string
	acquireWait     string
	acquireNote     string
	acquireDryRun   bool
)

var acquireCmd = &cobra.Command{
	Use:     "acquire [resource] [minutes] [note...]",
	Aliases: []string{"claim"},
	Short:   "claim a resource (registers it on first use)",
	Args:    cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		currentOp = "acquire"
		currentDryRun = acquireDryRun
		res, ttlRaw, note := parseCompatArgs(args, acquireResource, acquireTTL, acquireNote)
		if strings.TrimSpace(res) == "" {
			return cliutil.Usagef("resource name is required")
		}
		ttl, err := cliutil.ParseTTL(ttlRaw)
		if err != nil {
			return err
		}
		wait, err := parseWait(acquireWait)
		if err != nil {
			return err
		}
		c, err := hub.New()
		if err != nil {
			return err
		}
		r := lease.Normalize(res)
		currentRes = r.ID()
		ttlHuman := cliutil.Human(ttl)
		trimmedNote := strings.TrimSpace(note)
		if acquireDryRun {
			t, found, err := lease.AcquireDryRun(c, r)
			if err != nil {
				return err
			}
			env := &cliutil.Envelope{
				DryRun:    true,
				Operation: "acquire",
				Resource:  r.ID(),
				Holder:    hub.Actor(),
				TTL:       ttlHuman,
				Note:      trimmedNote,
				ExpiresAt: t.LeaseExpires(),
				Found:     &found,
				TaskID:    t.ID,
			}
			noteText := ""
			if trimmedNote != "" {
				noteText = " — " + trimmedNote
			}
			text := fmt.Sprintf("dry-run: resource:%s: would claim for %s (~%s%s)",
				r.Key, hub.Actor(), ttlHuman, noteText)
			cliutil.Emit(env, jsonOut, text)
			return nil
		}
		t, err := lease.Acquire(c, r, ttl, note, wait)
		if err != nil {
			return err
		}
		env := &cliutil.Envelope{
			Operation: "acquire",
			Resource:  r.ID(),
			Holder:    hub.Actor(),
			TTL:       ttlHuman,
			Note:      trimmedNote,
			ExpiresAt: t.LeaseExpires(),
			TaskID:    t.ID,
		}
		text := fmt.Sprintf("resource:%s: claimed by %s%s. Release with: beads-lease release %s",
			r.Key, hub.Actor(), lease.ExpirySuffix(t), r.Key)
		cliutil.Emit(env, jsonOut, text)
		return nil
	},
}

func init() {
	acquireCmd.Flags().StringVarP(&acquireResource, "resource", "r", "", "resource name (or pass positionally)")
	acquireCmd.Flags().StringVarP(&acquireTTL, "ttl", "t", "", "advisory hold time (default: config defaultTTL)")
	acquireCmd.Flags().StringVarP(&acquireWait, "wait", "w", "0s", "time limit for acquiring a lease (e.g. 2m, or 0 for one immediate attempt). Dry-run makes one lookup with no wait deadline")
	acquireCmd.Flags().StringVarP(&acquireNote, "note", "m", "", "why you hold it")
	acquireCmd.Flags().BoolVar(&acquireDryRun, "dry-run", false, "preview the acquire without modifying the hub")
}
