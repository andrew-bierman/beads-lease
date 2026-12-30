package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/hub"
	"github.com/andrew-bierman/beads-lease/internal/lease"
)

var (
	hbResource string
	hbDryRun   bool
)

var heartbeatCmd = &cobra.Command{
	Use:   "heartbeat <resource>",
	Short: "renew your lease (bd pushes the expiry forward)",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		currentOp = "heartbeat"
		currentDryRun = hbDryRun
		res := hbResource
		if res != "" && len(args) > 0 {
			return cliutil.Usagef("heartbeat takes either --resource or a positional resource, not both")
		}
		if res == "" && len(args) > 0 {
			res = args[0]
		}
		r, err := parseResource(res)
		if err != nil {
			return err
		}
		c, err := hub.New()
		if err != nil {
			return err
		}
		currentRes = r.ID()
		if hbDryRun {
			t, err := lease.HeartbeatDryRun(c, r)
			if err != nil {
				return err
			}
			env := &cliutil.Envelope{
				DryRun:    true,
				Operation: "heartbeat",
				Resource:  r.ID(),
				Holder:    hub.Actor(),
				ExpiresAt: t.LeaseExpires(),
				TaskID:    t.ID,
			}
			cliutil.Emit(env, jsonOut, fmt.Sprintf("dry-run: %s: would refresh lease%s", r.ID(), lease.ExpirySuffix(t)))
			return nil
		}
		t, err := lease.Heartbeat(c, r)
		if err != nil {
			return err
		}
		env := &cliutil.Envelope{
			Operation: "heartbeat", Resource: r.ID(), Holder: hub.Actor(),
			ExpiresAt: t.LeaseExpires(), TaskID: t.ID,
		}
		cliutil.Emit(env, jsonOut, fmt.Sprintf("%s: lease refreshed%s", r.ID(), lease.ExpirySuffix(t)))
		return nil
	},
}

func init() {
	heartbeatCmd.Flags().StringVarP(&hbResource, "resource", "r", "", "resource name (or pass positionally)")
	heartbeatCmd.Flags().BoolVar(&hbDryRun, "dry-run", false, "preview the heartbeat without modifying the hub")
}
