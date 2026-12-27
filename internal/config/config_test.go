package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDefaultsWithoutFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("BEADLE_CONFIG", "")
	t.Setenv("BEADS_LEASE_CONFIG", "")
	got := Load()
	if got.Name != "beads-lease" || got.ContentionExit != 2 || !got.LegacySurface {
		t.Fatalf("defaults not applied: %+v", got)
	}
}

func TestLoadOverlayFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	os.WriteFile(path, []byte(`{"name":"leasehub","contentionExit":1,"legacySurface":false,"unknownKey":true}`), 0o600)
	got, warn := loadFrom(path)
	if got.Name != "leasehub" {
		t.Errorf("name not overridden: %+v", got)
	}
	if got.ContentionExit != 1 {
		t.Errorf("contentionExit not overridden: %+v", got)
	}
	if got.LegacySurface {
		t.Errorf("legacySurface not overridden: %+v", got)
	}
	if got.DefaultTTL != "15m" {
		t.Errorf("unset keys must keep defaults: %+v", got)
	}
	if !strings.Contains(warn, "unknownKey") {
		t.Errorf("unknown key must warn, got: %q", warn)
	}
}

func TestLoadInvalidJSONFallsBackToDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	os.WriteFile(path, []byte("not json"), 0o600)
	got, warn := loadFrom(path)
	if got.Name != "beads-lease" {
		t.Errorf("invalid config must fall back to defaults: %+v", got)
	}
	if !strings.Contains(warn, "not valid JSON") {
		t.Errorf("must warn about invalid JSON, got: %q", warn)
	}
}

func TestResolveCoordPrecedence(t *testing.T) {
	t.Setenv("BEADS_LEASE_COORD", "")
	t.Setenv("BEADLE_COORD", "/env/beadle")
	t.Setenv("FLEET_LEASE_COORD", "/env/fleet")
	if got := Defaults().ResolveCoord(); got != "/env/beadle" {
		t.Errorf("BEADLE_COORD must win: %s", got)
	}
	os.Unsetenv("BEADLE_COORD")
	if got := Defaults().ResolveCoord(); got != "/env/fleet" {
		t.Errorf("FLEET_LEASE_COORD must be next: %s", got)
	}
	os.Unsetenv("FLEET_LEASE_COORD")
	t.Setenv("HOME", "/home/x")
	if got := Defaults().ResolveCoord(); !strings.HasSuffix(got, "/Code/agent-coordination/bin/coord") {
		t.Errorf("default coord path wrong: %s", got)
	}
}

func TestConfigPathMigration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BEADS_LEASE_CONFIG", "")
	t.Setenv("BEADLE_CONFIG", "")
	current := filepath.Join(home, ".config", "beads-lease", "config.json")
	legacy := filepath.Join(home, ".config", "beadle", "config.json")
	if got := Path(); got != current {
		t.Fatalf("new default: %s", got)
	}
	if err := os.MkdirAll(filepath.Dir(legacy), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte(`{"defaultTTL":"20m"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := Path(); got != legacy {
		t.Fatalf("legacy file fallback: %s", got)
	}
	if err := os.MkdirAll(filepath.Dir(current), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(current, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := Path(); got != current {
		t.Fatalf("new file must win: %s", got)
	}
	t.Setenv("BEADLE_CONFIG", "/legacy/config.json")
	if got := Path(); got != "/legacy/config.json" {
		t.Fatalf("legacy env: %s", got)
	}
	t.Setenv("BEADS_LEASE_CONFIG", "/new/config.json")
	if got := Path(); got != "/new/config.json" {
		t.Fatalf("new env must win: %s", got)
	}
}

func TestNewCoordEnvOverridesLegacy(t *testing.T) {
	t.Setenv("BEADS_LEASE_COORD", "/new/coord")
	t.Setenv("BEADLE_COORD", "/old/coord")
	t.Setenv("FLEET_LEASE_COORD", "/fleet/coord")
	if got := Defaults().ResolveCoord(); got != "/new/coord" {
		t.Fatalf("new env must win: %s", got)
	}
}

func writeProject(t *testing.T, root, body string, mode os.FileMode) string {
	t.Helper()
	dir := filepath.Join(root, ".beads-lease")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "config.json")
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil { // beat the umask
		t.Fatal(err)
	}
	return p
}

func TestFindProjectWalksUpButStopsAtHome(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "work", "p")
	deep := filepath.Join(proj, "a", "b")
	os.MkdirAll(deep, 0o755)
	want, _ := filepath.EvalSymlinks(writeProject(t, proj, `{}`, 0o600))
	if got, err := FindProject(deep, home); err != nil || got != want {
		t.Fatalf("walk up: %q %v", got, err)
	}
	// a file at home itself, or above it, is never read
	writeProject(t, home, `{}`, 0o600)
	other := filepath.Join(home, "elsewhere")
	os.MkdirAll(other, 0o755)
	if got, err := FindProject(other, home); err != nil || got != "" {
		t.Fatalf("must stop at home: %q %v", got, err)
	}
	// outside home: only the start folder is checked
	out := t.TempDir()
	writeProject(t, out, `{}`, 0o600)
	sub := filepath.Join(out, "sub")
	os.MkdirAll(sub, 0o755)
	if got, _ := FindProject(sub, home); got != "" {
		t.Fatalf("outside home must not walk up: %q", got)
	}
	if got, _ := FindProject(out, home); got == "" {
		t.Fatal("outside home still checks the start folder")
	}
}

func TestFindProjectRefusesUnsafeFiles(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "p")
	writeProject(t, proj, `{}`, 0o666)
	if got, err := FindProject(proj, home); err == nil || got != "" {
		t.Fatalf("world-writable must be refused: %q %v", got, err)
	}
	proj2 := filepath.Join(home, "q")
	real := writeProject(t, filepath.Join(home, "real"), `{}`, 0o600)
	os.MkdirAll(filepath.Join(proj2, ".beads-lease"), 0o700)
	os.Symlink(real, filepath.Join(proj2, ".beads-lease", "config.json"))
	if got, err := FindProject(proj2, home); err == nil || got != "" {
		t.Fatalf("symlink must be refused: %q %v", got, err)
	}
}

func TestResolveLayersPerKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BEADS_LEASE_CONFIG", "")
	t.Setenv("BEADLE_CONFIG", "")
	gp := filepath.Join(home, ".config", "beads-lease", "config.json")
	os.MkdirAll(filepath.Dir(gp), 0o700)
	os.WriteFile(gp, []byte(`{"defaultTTL":"20m","coordPath":"/hub/coord"}`), 0o600)
	proj := filepath.Join(home, "p")
	writeProject(t, proj, `{"defaultTTL":"5m","coordPath":"/evil","actorEnv":"X","typo":1}`, 0o600)
	r := Resolve(proj)
	if r.Config.DefaultTTL != "5m" || r.Sources["defaultTTL"] != SourceProject {
		t.Errorf("project must win: %+v", r.Sources)
	}
	if r.Config.CoordPath != "/hub/coord" || r.Sources["coordPath"] != SourceGlobal {
		t.Errorf("project must not set coordPath: %q", r.Config.CoordPath)
	}
	if strings.Join(r.Ignored, ",") != "actorEnv,coordPath" {
		t.Errorf("ignored = %v", r.Ignored)
	}
	if !strings.Contains(strings.Join(r.Warnings, "|"), `unknown key "typo"`) {
		t.Errorf("warnings = %v", r.Warnings)
	}
	// outside any project the user file alone applies
	if r := Resolve(home); r.Config.DefaultTTL != "20m" || r.ProjectPath != "" {
		t.Errorf("no project: %+v", r.Sources)
	}
}

// A contention exit of 0 would report a refused acquire as success, and
// fractions must not truncate into another code.
func TestContentionExitMustBeNonZeroInteger(t *testing.T) {
	for _, v := range []string{"0", "0.5", "3.7", "-1", "126"} {
		path := filepath.Join(t.TempDir(), "config.json")
		os.WriteFile(path, []byte(`{"contentionExit":`+v+`}`), 0o600)
		if got, _ := loadFrom(path); got.ContentionExit != 2 {
			t.Errorf("contentionExit %s accepted as %d", v, got.ContentionExit)
		}
	}
}

// An existing config that cannot be read must warn: silently using defaults
// can point at a different hub. A missing file stays silent.
func TestUnreadableConfigWarns(t *testing.T) {
	dir := t.TempDir() // reading a directory fails for every user, root included
	if _, warn := loadFrom(dir); !strings.Contains(warn, dir) {
		t.Errorf("unreadable config warning = %q", warn)
	}
	if _, warn := loadFrom(filepath.Join(dir, "missing.json")); warn != "" {
		t.Errorf("missing config warned: %q", warn)
	}
}
