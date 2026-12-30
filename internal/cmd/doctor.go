package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/config"
	"github.com/andrew-bierman/beads-lease/internal/hub"
)

// apiVersion versions the --json surface (version, doctor, list/status, and
// write verb envelopes). Bump only for breaking changes.
const apiVersion = 1

// Check is one doctor result; the JSON shape is fixed by abacus's tool contract.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | warn | fail | skip
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// runChecks is read-only: the only hub call is `coord list --json`.
func runChecks(cfg *config.Config) []Check {
	var out []Check
	if cfg.ExplicitActor() != "" {
		out = append(out, Check{Name: "actor", Status: "ok", Detail: "identity set: " + cfg.Actor()})
	} else {
		out = append(out, Check{Name: "actor", Status: "ok",
			Detail: "using the default identity " + cfg.Actor() + " (derived from the hostname)",
			Fix:    fmt.Sprintf("optional: export %s=<agent-machine> to give each agent its own identity", cfg.ActorEnv)})
	}

	out = append(out, configCheck())

	coord := cfg.ResolveCoord()
	coordOK := false
	st, err := os.Stat(coord)
	switch {
	case err != nil && !cfg.CoordExplicit():
		out = append(out, Check{Name: "coord", Status: "skip", Detail: "no coordination hub on this machine (looked for " + coord + "); leases need one",
			Fix: "set BEADS_LEASE_COORD or coordPath to the hub's bin/coord"})
	case err != nil:
		out = append(out, Check{Name: "coord", Status: "fail", Detail: "coord wrapper not found: " + coord,
			Fix: "set BEADS_LEASE_COORD or coordPath to the hub's bin/coord"})
	case st.IsDir() || st.Mode().Perm()&0o111 == 0:
		out = append(out, Check{Name: "coord", Status: "fail", Detail: "coord wrapper is not an executable file: " + coord,
			Fix: "chmod +x " + coord})
	default:
		coordOK = true
		out = append(out, Check{Name: "coord", Status: "ok", Detail: "coord wrapper: " + coord})
	}

	if !coordOK {
		return append(out, Check{Name: "hub", Status: "skip", Detail: "needs a usable coord wrapper"})
	}
	return append(out, hubCheck(&hub.Client{Coord: coord}))
}

func configCheck() Check {
	return configCheckFor(config.Loaded(), config.LoadWarning())
}

func configCheckFor(r *config.Resolution, warn string) Check {
	path := r.GlobalPath
	_, globalErr := os.Stat(path)
	hasGlobal := globalErr == nil
	if warn != "" {
		target := path
		switch {
		case !hasGlobal && r.ProjectPath != "":
			target = r.ProjectPath
		case hasGlobal && r.ProjectPath != "":
			target = path + " or " + r.ProjectPath
		}
		return Check{Name: "config", Status: "warn", Detail: warn,
			Fix: "fix or remove " + target + " (defaults are used meanwhile)"}
	}
	switch {
	case hasGlobal && r.ProjectPath != "":
		return Check{Name: "config", Status: "ok", Detail: "parsed " + path + " with project file " + r.ProjectPath}
	case hasGlobal:
		return Check{Name: "config", Status: "ok", Detail: "parsed " + path}
	case r.ProjectPath != "":
		return Check{Name: "config", Status: "ok", Detail: "using defaults with project file " + r.ProjectPath}
	default:
		return Check{Name: "config", Status: "ok", Detail: "no config file at " + path + "; using defaults"}
	}
}

const hubCheckTimeout = 10 * time.Second

func hubCheck(c *hub.Client) Check {
	return hubCheckWithTimeout(c, hubCheckTimeout)
}

func hubCheckWithTimeout(c *hub.Client, timeout time.Duration) Check {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tasks, err := c.ListContext(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return Check{Name: "hub", Status: "fail", Detail: fmt.Sprintf("coord list --json timed out after %s", timeout),
				Fix: "check hub connectivity"}
		}
		return Check{Name: "hub", Status: "fail", Detail: err.Error(),
			Fix: "run the coord wrapper's list --json by hand and check bd/dolt"}
	}
	return Check{Name: "hub", Status: "ok", Detail: fmt.Sprintf("coord list --json answered (%d issues)", len(tasks))}
}

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "read-only health checks (exit 1 only when a check fails)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		checks := runChecks(config.Load())
		failed := false
		for _, c := range checks {
			failed = failed || c.Status == "fail"
		}
		if jsonOut {
			b, _ := json.MarshalIndent(checks, "", "  ")
			fmt.Println(string(b))
		} else {
			for _, c := range checks {
				fmt.Printf("%-4s %-6s %s\n", c.Status, c.Name, c.Detail)
				if c.Fix != "" {
					fmt.Printf("      fix: %s\n", c.Fix)
				}
			}
		}
		if failed {
			return cliutil.ChildExit(cliutil.ExitInternal) // report already printed
		}
		return nil
	},
}
