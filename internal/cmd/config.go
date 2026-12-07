package cmd

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/config"
)

var cfgGlobal, cfgProject bool

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "show where config comes from (project file beats the user file)",
}

func exists(p string) string {
	if p == "" {
		return "none"
	}
	if _, err := os.Stat(p); err != nil {
		return p + " (missing)"
	}
	return p
}

var configPathCmd = &cobra.Command{
	Use:   "path",
	Short: "print the user-level and project-level config file paths",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		currentOp = "config path"
		r := config.Loaded()
		text := fmt.Sprintf("global:  %s\nproject: %s", exists(r.GlobalPath), exists(r.ProjectPath))
		cliutil.Emit(&cliutil.Envelope{Operation: "config path", Config: &cliutil.ConfigInfo{
			GlobalPath: r.GlobalPath, ProjectPath: r.ProjectPath, Explicit: r.Explicit}}, jsonOut, text)
		return nil
	},
}

var configShowCmd = &cobra.Command{
	Use:   "show",
	Short: "print the effective config and which level set each key (--global/--project: one file only)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		currentOp = "config show"
		if cfgGlobal && cfgProject {
			return cliutil.Usagef("--global and --project are mutually exclusive")
		}
		r := config.Loaded()
		info := &cliutil.ConfigInfo{GlobalPath: r.GlobalPath, ProjectPath: r.ProjectPath, Explicit: r.Explicit}
		var b strings.Builder
		switch {
		case cfgGlobal || cfgProject:
			level := config.SourceGlobal
			if cfgProject {
				level = config.SourceProject
			}
			path, vals := r.Level(level)
			if path == "" {
				return cliutil.Usagef("no %s config file applies here (project config is .beads-lease/config.json at or below your home)", level)
			}
			info.Level, info.Values = level, vals
			fmt.Fprintf(&b, "%s: %s\n", level, path)
			for _, k := range sortedKeys(vals) {
				fmt.Fprintf(&b, "  %s = %v\n", k, vals[k])
			}
		default:
			info.Level = "effective"
			vals := r.Values()
			info.Values, info.Sources = vals, r.Sources
			for _, k := range sortedKeys(vals) {
				fmt.Fprintf(&b, "%-18s %-24v (%s)\n", k, vals[k], r.Sources[k])
			}
			if len(r.Ignored) > 0 {
				fmt.Fprintf(&b, "ignored in project file (user-level only): %s\n", strings.Join(r.Ignored, ", "))
			}
			info.Ignored = r.Ignored
		}
		cliutil.Emit(&cliutil.Envelope{Operation: "config show", Config: info}, jsonOut, strings.TrimRight(b.String(), "\n"))
		return nil
	},
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func init() {
	configShowCmd.Flags().BoolVar(&cfgGlobal, "global", false, "show only the user-level file")
	configShowCmd.Flags().BoolVar(&cfgProject, "project", false, "show only the project-level file")
	configCmd.AddCommand(configPathCmd, configShowCmd)
}
