package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	old, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func clearCoordEnvForTest(t *testing.T) {
	t.Helper()
	for _, key := range []string{"BEADS_LEASE_COORD", "BEADLE_COORD", "FLEET_LEASE_COORD"} {
		unsetEnvForTest(t, key)
	}
}

func TestExpandHomeEdges(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	if got := ExpandHome("~"); got != home {
		t.Errorf("ExpandHome(~) = %q, want %q", got, home)
	}
	if got := ExpandHome("~/"); got != home {
		t.Errorf("ExpandHome(~/ ) = %q, want %q", got, home)
	}
	if got := ExpandHome("~/nested/config.json"); got != filepath.Join(home, "nested", "config.json") {
		t.Errorf("ExpandHome(~/nested/config.json) = %q", got)
	}
	for _, p := range []string{"~other/config", "/absolute/config", "relative/config"} {
		if got := ExpandHome(p); got != p {
			t.Errorf("ExpandHome(%q) = %q, want unchanged", p, got)
		}
	}

	unsetEnvForTest(t, "HOME")
	if got := ExpandHome("~"); got != "~" {
		t.Errorf("ExpandHome(~) with unset HOME = %q, want ~", got)
	}
	if got := ExpandHome("~/nested"); got != "~/nested" {
		t.Errorf("ExpandHome(~/nested) with unset HOME = %q, want unchanged", got)
	}
}

func TestContentionExitExactBoundsAndInvalidValues(t *testing.T) {
	tests := []struct {
		raw  string
		want int
	}{
		{raw: "1", want: 1},
		{raw: "125", want: 125},
		{raw: "0", want: 2},
		{raw: "126", want: 2},
		{raw: "-1", want: 2},
		{raw: "0.5", want: 2},
		{raw: "1.5", want: 2},
		{raw: "124.9", want: 2},
		{raw: "125.5", want: 2},
		{raw: "999", want: 2},
		{raw: `"1"`, want: 2},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(`{"contentionExit":`+tc.raw+`}`), 0o600); err != nil {
				t.Fatal(err)
			}
			got, _ := loadFrom(path)
			if got.ContentionExit != tc.want {
				t.Errorf("contentionExit %s = %d, want %d", tc.raw, got.ContentionExit, tc.want)
			}
		})
	}
}

func TestResolutionLevelFiltersUserOnlyProjectKeys(t *testing.T) {
	dir := t.TempDir()
	globalPath := filepath.Join(dir, "global.json")
	projectPath := filepath.Join(dir, "project.json")
	globalBody := `{"name":"global-name","coordPath":"/global/coord","actorEnv":"GLOBAL_ACTOR","lowPriorityLinux":"echo linux","lowPriorityDarwin":"echo darwin","defaultTTL":"20m","unknownGlobal":true}`
	projectBody := `{"name":"project-name","contentionExit":125,"legacySurface":false,"coordPath":"/evil/coord","actorEnv":"EVIL_ACTOR","lowPriorityLinux":"sh -c evil","lowPriorityDarwin":"sh -c evil","unknownProject":true}`
	if err := os.WriteFile(globalPath, []byte(globalBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectPath, []byte(projectBody), 0o600); err != nil {
		t.Fatal(err)
	}

	r := &Resolution{GlobalPath: globalPath, ProjectPath: projectPath}

	path, globalValues := r.Level(SourceGlobal)
	if path != globalPath {
		t.Errorf("Level(global) path = %q, want %q", path, globalPath)
	}
	wantGlobal := map[string]any{
		"name":              "global-name",
		"coordPath":         "/global/coord",
		"actorEnv":          "GLOBAL_ACTOR",
		"lowPriorityLinux":  "echo linux",
		"lowPriorityDarwin": "echo darwin",
		"defaultTTL":        "20m",
	}
	if !reflect.DeepEqual(globalValues, wantGlobal) {
		t.Errorf("Level(global) values = %#v, want %#v", globalValues, wantGlobal)
	}

	path, projectValues := r.Level(SourceProject)
	if path != projectPath {
		t.Errorf("Level(project) path = %q, want %q", path, projectPath)
	}
	wantProject := map[string]any{
		"name":           "project-name",
		"contentionExit": float64(125),
		"legacySurface":  false,
	}
	if !reflect.DeepEqual(projectValues, wantProject) {
		t.Errorf("Level(project) values = %#v, want %#v", projectValues, wantProject)
	}
	for _, userOnly := range []string{"coordPath", "actorEnv", "lowPriorityLinux", "lowPriorityDarwin"} {
		if _, ok := projectValues[userOnly]; ok {
			t.Errorf("Level(project) must filter user-only key %q", userOnly)
		}
	}

	empty := &Resolution{}
	if path, values := empty.Level(SourceProject); path != "" || values != nil {
		t.Errorf("Level(project) without file = %q, %#v; want empty", path, values)
	}
	if path, values := empty.Level(SourceGlobal); path != "" || values != nil {
		t.Errorf("Level(global) without file = %q, %#v; want empty", path, values)
	}
}

func TestResolutionValuesUsesJSONKeys(t *testing.T) {
	cfg := &Config{
		Name:              "edge-name",
		Tagline:           "edge-tagline",
		CoordPath:         "/edge/coord",
		ActorEnv:          "EDGE_ACTOR",
		ResourcePrefix:    "edge:",
		TitlePrefix:       "Edge lease: ",
		DefaultTTL:        "9m",
		ContentionExit:    125,
		LegacySurface:     false,
		LowPriorityLinux:  "nice -n 10",
		LowPriorityDarwin: "taskpolicy -c utility",
		ProtocolDoc:       "docs/edge.md",
	}
	got := (&Resolution{Config: cfg}).Values()
	want := map[string]any{
		"name":              "edge-name",
		"tagline":           "edge-tagline",
		"coordPath":         "/edge/coord",
		"actorEnv":          "EDGE_ACTOR",
		"resourcePrefix":    "edge:",
		"titlePrefix":       "Edge lease: ",
		"defaultTTL":        "9m",
		"contentionExit":    float64(125),
		"legacySurface":     false,
		"lowPriorityLinux":  "nice -n 10",
		"lowPriorityDarwin": "taskpolicy -c utility",
		"protocolDoc":       "docs/edge.md",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Values() = %#v, want %#v", got, want)
	}
	for _, goKey := range []string{"Name", "CoordPath", "ContentionExit"} {
		if _, ok := got[goKey]; ok {
			t.Errorf("Values() leaked Go field name %q", goKey)
		}
	}
}

func TestCoordExplicitEnvUnsetAndConfig(t *testing.T) {
	clearCoordEnvForTest(t)
	if Defaults().CoordExplicit() {
		t.Error("CoordExplicit must be false when env is unset and coordPath is empty")
	}
	if !(&Config{CoordPath: "~/bin/coord"}).CoordExplicit() {
		t.Error("CoordExplicit must be true when config coordPath is set")
	}
	if (&Config{CoordPath: "~/bin/coord"}).ResolveCoord() == "" {
		t.Error("ResolveCoord must use config coordPath")
	}

	for _, env := range []string{"BEADS_LEASE_COORD", "BEADLE_COORD", "FLEET_LEASE_COORD"} {
		t.Run(env, func(t *testing.T) {
			clearCoordEnvForTest(t)
			t.Setenv(env, "/env/bin/coord")
			if !(&Config{}).CoordExplicit() {
				t.Errorf("CoordExplicit must be true when %s is set", env)
			}
		})
	}
}

func TestFindProjectStopsAtRootAndTrailingSeparatorHome(t *testing.T) {
	t.Run("filesystem root", func(t *testing.T) {
		root := string(filepath.Separator)
		if got, err := FindProject(root, ""); err != nil || got != "" {
			t.Errorf("FindProject(root, \"\") = %q, %v; want empty", got, err)
		}
		if got, err := FindProject(root, root); err != nil || got != "" {
			t.Errorf("FindProject(root, root) = %q, %v; want empty", got, err)
		}
	})

	t.Run("home with trailing separator", func(t *testing.T) {
		home := t.TempDir()
		homeWithSep := home + string(filepath.Separator)
		writeProject(t, home, `{"name":"home-project"}`, 0o600)

		child := filepath.Join(home, "work", "child")
		if err := os.MkdirAll(child, 0o755); err != nil {
			t.Fatal(err)
		}
		if got, err := FindProject(child, homeWithSep); err != nil || got != "" {
			t.Errorf("FindProject must stop at home with trailing separator: %q %v", got, err)
		}
		if got, err := FindProject(home, homeWithSep); err != nil || got != "" {
			t.Errorf("FindProject must stop at home itself with trailing separator: %q %v", got, err)
		}

		want, _ := filepath.EvalSymlinks(writeProject(t, child, `{"name":"child-project"}`, 0o600))
		if got, err := FindProject(child, homeWithSep); err != nil || got != want {
			t.Errorf("FindProject child = %q, %v; want %q", got, err, want)
		}
	})
}
