// Package config carries everything about beads-lease that might be renamed or
// retuned: its display identity, where the hub lives, registry conventions,
// and policy knobs. Missing file = documented defaults; no config is required.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Config is the on-disk (optional) configuration. Zero values are replaced
// by Defaults(); consumers never see unset fields.
type Config struct {
	Name              string `json:"name"`              // display name (help, version); the binary name itself comes from argv[0]
	Tagline           string `json:"tagline"`           // one-line description shown in help/version
	CoordPath         string `json:"coordPath"`         // hub wrapper (bin/coord); env BEADS_LEASE_COORD / FLEET_LEASE_COORD win
	ActorEnv          string `json:"actorEnv"`          // identity env var; BEADS_ACTOR is always accepted too
	ResourcePrefix    string `json:"resourcePrefix"`    // canonical resource id prefix
	TitlePrefix       string `json:"titlePrefix"`       // registry task title prefix
	DefaultTTL        string `json:"defaultTTL"`        // advisory hold time when -t is not given
	ContentionExit    int    `json:"contentionExit"`    // exit code for already-claimed / not-yours
	LegacySurface     bool   `json:"legacySurface"`     // bare-resource claim + --status/--release flags
	LowPriorityLinux  string `json:"lowPriorityLinux"`  // --low-priority prefix command (Linux)
	LowPriorityDarwin string `json:"lowPriorityDarwin"` // --low-priority prefix command (macOS)
	ProtocolDoc       string `json:"protocolDoc"`       // where the protocol lives (referenced in descriptions)
}

// Defaults returns the shipped configuration.
func Defaults() *Config {
	return &Config{
		Name:              "beads-lease",
		Tagline:           "the fleet's keeper of leases (resource claims over the Beads hub)",
		CoordPath:         "",
		ActorEnv:          "BEADS_ACTOR",
		ResourcePrefix:    "resource:",
		TitlePrefix:       "Resource lease: ",
		DefaultTTL:        "15m",
		ContentionExit:    2,
		LegacySurface:     true,
		LowPriorityLinux:  "nice -n 10",
		LowPriorityDarwin: "taskpolicy -c utility",
		ProtocolDoc:       "dotfiles docs/guides/agent-resource-protocol.md",
	}
}

var (
	once     sync.Once
	loaded   *Config
	loadWarn string
	res      *Resolution
)

// Path prefers the new config location while retaining existing Beadle setups.
func Path() string {
	for _, key := range []string{"BEADS_LEASE_CONFIG", "BEADLE_CONFIG"} {
		if p := os.Getenv(key); p != "" {
			return p
		}
	}
	current := filepath.Join(os.Getenv("HOME"), ".config", "beads-lease", "config.json")
	if _, err := os.Stat(current); os.IsNotExist(err) {
		legacy := filepath.Join(os.Getenv("HOME"), ".config", "beadle", "config.json")
		if _, err := os.Stat(legacy); err == nil {
			return legacy
		}
	}
	return current
}

// Load reads the config once per process. A missing file is fine (defaults);
// an unreadable or invalid file warns on stderr and falls back to defaults —
// a broken config must not break the tool.
func Load() *Config {
	once.Do(func() {
		cwd, _ := os.Getwd()
		res = Resolve(cwd)
		loaded = res.Config
		loadWarn = strings.Join(res.Warnings, "; ")
		for _, w := range res.Warnings {
			fmt.Fprintln(os.Stderr, "beads-lease: "+w)
		}
	})
	return loaded
}

// projectAllowed lists the keys a project file may set. Keys that choose
// what the tool executes (coordPath, lowPriority*) or who it claims as
// (actorEnv) stay user-level: a cloned repository must not be able to run a
// program of its choosing the next time someone runs beads-lease in it.
var projectAllowed = map[string]bool{
	"name": true, "tagline": true, "resourcePrefix": true, "titlePrefix": true,
	"defaultTTL": true, "contentionExit": true, "legacySurface": true, "protocolDoc": true,
}

var allKeys = []string{"name", "tagline", "coordPath", "actorEnv", "resourcePrefix",
	"titlePrefix", "defaultTTL", "contentionExit", "legacySurface",
	"lowPriorityLinux", "lowPriorityDarwin", "protocolDoc"}

// Source levels reported per key.
const (
	SourceDefault = "default"
	SourceGlobal  = "global"
	SourceProject = "project"
)

// Resolution is the layered result: defaults, then the user file, then the
// project file (project wins per key). Sources says which level set each key.
type Resolution struct {
	Config      *Config
	GlobalPath  string            // the user-level file (or BEADS_LEASE_CONFIG)
	ProjectPath string            // "" when no project file applies
	Explicit    bool              // BEADS_LEASE_CONFIG chose the file: no project layer
	Sources     map[string]string // key -> default|global|project
	Ignored     []string          // project keys refused (user-level only)
	Warnings    []string
}

// Resolve layers configuration for a working directory. An explicit
// BEADS_LEASE_CONFIG / BEADLE_CONFIG file is used alone (as before).
func Resolve(cwd string) *Resolution {
	r := &Resolution{Sources: map[string]string{}, GlobalPath: Path()}
	for _, k := range allKeys {
		r.Sources[k] = SourceDefault
	}
	r.Explicit = os.Getenv("BEADS_LEASE_CONFIG") != "" || os.Getenv("BEADLE_CONFIG") != ""
	r.Config = Defaults()
	overrides, warn := readFile(r.GlobalPath)
	if warn != "" {
		r.Warnings = append(r.Warnings, warn)
	}
	for _, k := range r.Config.apply(overrides, nil) {
		r.Sources[k] = SourceGlobal
	}
	r.Warnings = append(r.Warnings, unknownKeys(r.GlobalPath, overrides)...)
	if r.Explicit || cwd == "" {
		return r
	}
	proj, err := FindProject(cwd, os.Getenv("HOME"))
	if err != nil {
		r.Warnings = append(r.Warnings, err.Error())
		return r
	}
	if proj == "" {
		return r
	}
	r.ProjectPath = proj
	overrides, warn = readFile(proj)
	if warn != "" {
		r.Warnings = append(r.Warnings, warn)
	}
	for _, k := range r.Config.apply(overrides, func(k string) bool { return projectAllowed[k] }) {
		r.Sources[k] = SourceProject
	}
	for k := range overrides {
		if !projectAllowed[k] && contains(allKeys, k) {
			r.Ignored = append(r.Ignored, k)
		}
	}
	sort.Strings(r.Ignored)
	if len(r.Ignored) > 0 {
		r.Warnings = append(r.Warnings, fmt.Sprintf("project config %s: %s ignored (user-level only)", proj, strings.Join(r.Ignored, ", ")))
	}
	r.Warnings = append(r.Warnings, unknownKeys(proj, overrides)...)
	return r
}

// FindProject returns the nearest .beads-lease/config.json at or above start,
// never at or above home (a start outside home checks only start itself).
// The file must be a regular file (not a symlink) that only its owner can
// write; anything else is an error, not a silent skip.
func FindProject(start, home string) (string, error) {
	// Resolve links so a symlinked home (macOS /var -> /private/var) compares equal.
	if r, err := filepath.EvalSymlinks(start); err == nil {
		start = r
	}
	if r, err := filepath.EvalSymlinks(home); err == nil {
		home = r
	}
	start, home = filepath.Clean(start), filepath.Clean(home)
	sep := string(filepath.Separator)
	under := home != "" && home != "." && strings.HasPrefix(start+sep, home+sep)
	for dir := start; ; dir = filepath.Dir(dir) {
		if under && dir == home {
			return "", nil
		}
		p := filepath.Join(dir, ".beads-lease", "config.json")
		if fi, err := os.Lstat(p); err == nil {
			if !fi.Mode().IsRegular() {
				return "", fmt.Errorf("project config %s is not a regular file; ignored", p)
			}
			if !ownedAndPrivate(fi) {
				return "", fmt.Errorf("project config %s is not owned by you or is group/world-writable; ignored", p)
			}
			return p, nil
		}
		if !under || filepath.Dir(dir) == dir {
			return "", nil
		}
	}
}

func contains(l []string, k string) bool {
	for _, v := range l {
		if v == k {
			return true
		}
	}
	return false
}

// readFile parses one config file. A missing file is (nil, ""); an unreadable
// or invalid one is (nil, warning).
func readFile(path string) (map[string]any, string) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		return nil, fmt.Sprintf("config %s could not be read (%v); using defaults", path, err)
	}
	var overrides map[string]any
	if err := json.Unmarshal(raw, &overrides); err != nil {
		return nil, fmt.Sprintf("config %s is not valid JSON (%v); using defaults", path, err)
	}
	return overrides, ""
}

// unknownKeys warns about keys no layer recognizes, so a typo cannot silently
// rename behavior.
func unknownKeys(path string, overrides map[string]any) []string {
	var out []string
	for k := range overrides {
		if !contains(allKeys, k) {
			out = append(out, fmt.Sprintf("config %s: unknown key %q ignored", path, k))
		}
	}
	sort.Strings(out)
	return out
}

// loadFrom reads and overlays one config file onto the defaults. Warn is
// non-empty when the file was invalid or carried unknown keys.
func loadFrom(path string) (*Config, string) {
	cfg := Defaults()
	overrides, warn := readFile(path)
	cfg.apply(overrides, nil)
	if u := unknownKeys(path, overrides); warn == "" && len(u) > 0 {
		warn = u[len(u)-1]
	}
	return cfg, warn
}

// apply overlays recognized keys (those allow accepts; nil allows all) and
// returns the keys it applied.
func (cfg *Config) apply(overrides map[string]any, allow func(string) bool) []string {
	var applied []string
	ok := func(k string) bool { return allow == nil || allow(k) }
	str := func(k string, dst *string, nonEmpty bool) {
		if s, is := overrides[k].(string); is && ok(k) && (!nonEmpty || strings.TrimSpace(s) != "") {
			*dst = s
			applied = append(applied, k)
		}
	}
	str("name", &cfg.Name, true)
	str("tagline", &cfg.Tagline, false)
	str("coordPath", &cfg.CoordPath, false)
	str("actorEnv", &cfg.ActorEnv, true)
	str("resourcePrefix", &cfg.ResourcePrefix, true)
	str("titlePrefix", &cfg.TitlePrefix, true)
	str("defaultTTL", &cfg.DefaultTTL, true)
	str("lowPriorityLinux", &cfg.LowPriorityLinux, false)
	str("lowPriorityDarwin", &cfg.LowPriorityDarwin, false)
	str("protocolDoc", &cfg.ProtocolDoc, false)
	// 0 would report a refused claim as success.
	if f, is := overrides["contentionExit"].(float64); is && ok("contentionExit") && f >= 1 && f <= 125 && f == math.Trunc(f) {
		cfg.ContentionExit = int(f)
		applied = append(applied, "contentionExit")
	}
	if b, is := overrides["legacySurface"].(bool); is && ok("legacySurface") {
		cfg.LegacySurface = b
		applied = append(applied, "legacySurface")
	}
	return applied
}

// ExpandHome resolves a leading ~ to HOME (config paths may use it).
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home := os.Getenv("HOME"); home != "" {
			return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
		}
	}
	return p
}

// ResolveCoord returns the coordination hub wrapper path. Precedence:
// env BEADS_LEASE_COORD, env BEADLE_COORD, env FLEET_LEASE_COORD, config coordPath,
// then the default hub location.
func (c *Config) ResolveCoord() string {
	if p := os.Getenv("BEADS_LEASE_COORD"); p != "" {
		return p
	}
	if p := os.Getenv("BEADLE_COORD"); p != "" {
		return p
	}
	if p := os.Getenv("FLEET_LEASE_COORD"); p != "" {
		return p
	}
	if c.CoordPath != "" {
		return ExpandHome(c.CoordPath)
	}
	return filepath.Join(os.Getenv("HOME"), "Code", "agent-coordination", "bin", "coord")
}

// Actor returns the claiming identity from the configured identity env var,
// falling back to BEADS_ACTOR (the hub-wide contract) when they differ, and
// finally to DefaultActor so an unset variable is never a hard failure.
func (c *Config) Actor() string {
	if v := c.ExplicitActor(); v != "" {
		return v
	}
	return DefaultActor()
}

// ExplicitActor is the identity the environment sets, or "" when none is.
func (c *Config) ExplicitActor() string {
	for _, env := range []string{c.ActorEnv, "BEADS_ACTOR"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
	}
	return ""
}

// DefaultActor is "lease-<short hostname>": unique per machine, stable across
// runs, so claims made without BEADS_ACTOR can still be released and
// heartbeated. Several agents on one machine share it; set BEADS_ACTOR per agent.
func DefaultActor() string {
	host, _ := os.Hostname()
	host, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		host = "local"
	}
	return "lease-" + host
}

// CoordExplicit reports whether the coord wrapper path was chosen by the user
// (env or config) rather than falling back to the default hub location.
func (c *Config) CoordExplicit() bool {
	for _, env := range []string{"BEADS_LEASE_COORD", "BEADLE_COORD", "FLEET_LEASE_COORD"} {
		if os.Getenv(env) != "" {
			return true
		}
	}
	return c.CoordPath != ""
}

// LoadWarning is the warning Load recorded for the active config file ("" if none).
func LoadWarning() string { Load(); return loadWarn }

// Loaded returns the layered resolution Load computed for this process.
func Loaded() *Resolution { Load(); return res }

// Level returns the raw recognized keys of one level's own file ("global" or
// "project"); path is "" when that level has no file. Project keys that are
// user-level only are left out (they are ignored at runtime).
func (r *Resolution) Level(level string) (path string, values map[string]any) {
	path = r.GlobalPath
	if level == SourceProject {
		path = r.ProjectPath
	}
	if path == "" {
		return "", nil
	}
	raw, _ := readFile(path)
	values = map[string]any{}
	for k, v := range raw {
		if contains(allKeys, k) && (level == SourceGlobal || projectAllowed[k]) {
			values[k] = v
		}
	}
	return path, values
}

// Values is the effective configuration keyed by its JSON names.
func (r *Resolution) Values() map[string]any {
	b, _ := json.Marshal(r.Config)
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	return m
}

// ProjectDir is the folder holding the project config in effect ("" if none).
func ProjectDir() string {
	if p := Loaded().ProjectPath; p != "" {
		return filepath.Dir(filepath.Dir(p))
	}
	return ""
}
