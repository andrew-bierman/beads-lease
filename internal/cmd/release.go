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
	releaseResource string
	releaseReason   string
	releaseDryRun   bool
)

var releaseCmd = &cobra.Command{
	Use:   "release <resource> [reason...]",
	Short: "release your claim (refuses someone else's)",
	Args:  cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		currentOp = "release"
		currentDryRun = releaseDryRun
		res := releaseResource
		if res == "" && len(args) > 0 {
			res, args = args[0], args[1:]
		}
		parts := make([]string, 0, 1+len(args))
		if strings.TrimSpace(releaseReason) != "" {
			parts = append(parts, strings.TrimSpace(releaseReason))
		}
		parts = append(parts, args...)
		trimmedReason := strings.TrimSpace(strings.Join(parts, " "))
		r, err := parseResource(res)
		if err != nil {
			return err
		}
		c, err := hub.New()
		if err != nil {
			return err
		}
		currentRes = r.ID()
		if releaseDryRun {
			t, err := lease.ReleaseDryRun(c, r)
			if err != nil {
				return err
			}
			env := &cliutil.Envelope{
				DryRun:    true,
				Operation: "release",
				Resource:  r.ID(),
				Holder:    hub.Actor(),
				Note:      trimmedReason,
				TaskID:    t.ID,
			}
			reasonText := ""
			if trimmedReason != "" {
				reasonText = " — " + trimmedReason
			}
			cliutil.Emit(env, jsonOut, fmt.Sprintf("dry-run: %s: would release%s", r.ID(), reasonText))
			return nil
		}
		t, err := lease.ReleaseReceipt(c, r, trimmedReason)
		if err != nil {
			return err
		}
		cliutil.Emit(&cliutil.Envelope{
			Operation: "release",
			Resource:  r.ID(),
			Holder:    hub.Actor(),
			Note:      trimmedReason,
			TaskID:    t.ID,
		}, jsonOut, fmt.Sprintf("%s: released", r.ID()))
		return nil
	},
}

func init() {
	releaseCmd.Flags().StringVarP(&releaseResource, "resource", "r", "", "resource name (or pass positionally)")
	releaseCmd.Flags().StringVarP(&releaseReason, "reason", "m", "", "why you released it")
	releaseCmd.Flags().BoolVar(&releaseDryRun, "dry-run", false, "preview the release without modifying the hub")
}
