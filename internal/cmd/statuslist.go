package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/config"
	"github.com/andrew-bierman/beads-lease/internal/hub"
	"github.com/andrew-bierman/beads-lease/internal/lease"
)

var (
	statusFull     bool
	statusResource string
	filterHeld     bool
	filterFree     bool
	filterMine     bool
)

var statusCmd = &cobra.Command{
	Use:   "status [resource]",
	Short: "who holds what (one resource or all)",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		currentOp = "status"
		res := statusResource
		hasResource := res != ""
		if len(args) > 0 {
			if hasResource {
				return cliutil.Usagef("status takes either --resource or a positional resource, not both")
			}
			res, hasResource = args[0], true
		}
		var r lease.Ref
		if hasResource {
			var err error
			if r, err = parseResource(res); err != nil {
				return err
			}
		}
		c, err := hub.New()
		if err != nil {
			return err
		}
		if hasResource {
			currentRes = r.ID()
			row, registered, err := lease.Lookup(c, r)
			if err != nil {
				return err
			}
			found := registered
			env := &cliutil.Envelope{
				Operation: "status", Resource: row.Resource, Holder: row.Holder,
				State: row.State, ExpiresAt: row.ExpiresAt, TaskID: row.TaskID, Found: &found,
			}
			cliutil.Emit(env, jsonOut, statusText(row, registered))
			return nil
		}
		rows, err := lease.Rows(c)
		if err != nil {
			return err
		}
		rows = filterRows(rows, filterHeld, filterFree, filterMine, hub.Actor())
		env := &cliutil.Envelope{Operation: "status", Leases: rows, Hub: c.Coord, ProjectDir: config.ProjectDir()}
		cliutil.Emit(env, jsonOut, table(rows, statusFull))
		return nil
	},
}

var listCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "list every resource lease in the hub",
	RunE: func(cmd *cobra.Command, args []string) error {
		currentOp = "list"
		c, err := hub.New()
		if err != nil {
			return err
		}
		rows, err := lease.Rows(c)
		if err != nil {
			return err
		}
		rows = filterRows(rows, filterHeld, filterFree, filterMine, hub.Actor())
		env := &cliutil.Envelope{Operation: "list", Leases: rows, Hub: c.Coord, ProjectDir: config.ProjectDir()}
		cliutil.Emit(env, jsonOut, table(rows, statusFull))
		return nil
	},
}

// filterRows narrows a lease listing to held/free and/or the current actor.
func filterRows(rows []cliutil.LeaseRow, held, free, mine bool, actor string) []cliutil.LeaseRow {
	if !held && !free && !mine {
		return rows
	}
	out := make([]cliutil.LeaseRow, 0, len(rows))
	for _, row := range rows {
		if held && row.State != "held" {
			continue
		}
		if free && row.State != "free" {
			continue
		}
		if mine && row.Holder != actor {
			continue
		}
		out = append(out, row)
	}
	return out
}

func statusText(row cliutil.LeaseRow, registered bool) string {
	switch {
	case !registered:
		return fmt.Sprintf("%s: free (never registered)", row.Resource)
	case row.State == "held":
		e := ""
		if row.ExpiresAt != nil {
			e = " (" + cliutil.Rel(*row.ExpiresAt) + ")"
		}
		return fmt.Sprintf("%s: held by %s%s", row.Resource, row.Holder, e)
	case row.State == "stale":
		return fmt.Sprintf("%s: free (stale claim by %s, status %s)",
			row.Resource, row.Holder, orDash(row.Status))
	default:
		return fmt.Sprintf("%s: free (task %s, %s)",
			row.Resource, orDash(row.TaskID), orDash(row.Status))
	}
}

func init() {
	statusCmd.Flags().BoolVarP(&statusFull, "full", "f", false, "include status and task id")
	listCmd.Flags().BoolVarP(&statusFull, "full", "f", false, "include status and task id")
	statusCmd.Flags().StringVarP(&statusResource, "resource", "r", "", "resource name (or pass positionally)")
	for _, cmd := range []*cobra.Command{statusCmd, listCmd} {
		cmd.Flags().BoolVar(&filterHeld, "held", false, "show only leases currently held")
		cmd.Flags().BoolVar(&filterFree, "free", false, "show only free resources")
		cmd.Flags().BoolVar(&filterMine, "mine", false, "show only leases held by the current actor")
	}
}
