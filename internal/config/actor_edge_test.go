package config

import (
	"os"
	"strings"
	"testing"
)

// unsetActorEnv clears every variable that can name a claiming identity so a
// test starts from a known-empty environment.
func unsetActorEnv(t *testing.T) {
	t.Helper()
	unsetEnvForTest(t, "BEADS_ACTOR")
	for _, key := range []string{"BEADS_LEASE_ACTOR", "LEASE_ACTOR", "ACTOR"} {
		unsetEnvForTest(t, key)
	}
}

func TestExplicitActorPrefersConfiguredEnv(t *testing.T) {
	unsetActorEnv(t)
	t.Setenv("BEADS_ACTOR", "hub-actor")
	t.Setenv("BEADS_LEASE_ACTOR", "lease-actor")

	c := &Config{ActorEnv: "BEADS_LEASE_ACTOR"}
	if got := c.ExplicitActor(); got != "lease-actor" {
		t.Errorf("ExplicitActor() = %q, want %q", got, "lease-actor")
	}
	if got := c.Actor(); got != "lease-actor" {
		t.Errorf("Actor() = %q, want %q", got, "lease-actor")
	}
}

func TestExplicitActorFallsBackToHubContract(t *testing.T) {
	unsetActorEnv(t)
	t.Setenv("BEADS_ACTOR", "hub-actor")

	c := &Config{ActorEnv: "BEADS_LEASE_ACTOR"}
	if got := c.ExplicitActor(); got != "hub-actor" {
		t.Errorf("ExplicitActor() = %q, want %q", got, "hub-actor")
	}
	if got := c.Actor(); got != "hub-actor" {
		t.Errorf("Actor() = %q, want %q", got, "hub-actor")
	}
}

func TestExplicitActorIgnoresBlankValues(t *testing.T) {
	unsetActorEnv(t)
	t.Setenv("BEADS_ACTOR", "   ")
	t.Setenv("BEADS_LEASE_ACTOR", "\t\n")

	c := &Config{ActorEnv: "BEADS_LEASE_ACTOR"}
	if got := c.ExplicitActor(); got != "" {
		t.Errorf("ExplicitActor() = %q, want empty for whitespace-only values", got)
	}
}

func TestExplicitActorEmptyWhenUnset(t *testing.T) {
	unsetActorEnv(t)

	c := &Config{ActorEnv: "BEADS_LEASE_ACTOR"}
	if got := c.ExplicitActor(); got != "" {
		t.Errorf("ExplicitActor() = %q, want empty", got)
	}
}

func TestExplicitActorTrimsSurroundingSpace(t *testing.T) {
	unsetActorEnv(t)
	t.Setenv("BEADS_LEASE_ACTOR", "  spaced-actor  ")

	c := &Config{ActorEnv: "BEADS_LEASE_ACTOR"}
	if got := c.ExplicitActor(); got != "spaced-actor" {
		t.Errorf("ExplicitActor() = %q, want %q", got, "spaced-actor")
	}
}

func TestExplicitActorWithEmptyActorEnv(t *testing.T) {
	unsetActorEnv(t)
	t.Setenv("BEADS_ACTOR", "hub-actor")

	// An unset actorEnv must not shadow the hub-wide BEADS_ACTOR contract.
	c := &Config{ActorEnv: ""}
	if got := c.ExplicitActor(); got != "hub-actor" {
		t.Errorf("ExplicitActor() = %q, want %q", got, "hub-actor")
	}
}

func TestActorFallsBackToDefault(t *testing.T) {
	unsetActorEnv(t)

	c := &Config{ActorEnv: "BEADS_LEASE_ACTOR"}
	if got := c.Actor(); got != DefaultActor() {
		t.Errorf("Actor() = %q, want %q", got, DefaultActor())
	}
}

func TestDefaultActorShape(t *testing.T) {
	got := DefaultActor()
	if !strings.HasPrefix(got, "lease-") {
		t.Errorf("DefaultActor() = %q, want a lease- prefix", got)
	}
	if strings.Contains(got, ".") {
		t.Errorf("DefaultActor() = %q, want no dot (hostname is cut at the first dot)", got)
	}
	if got != DefaultActor() {
		t.Errorf("DefaultActor() is not stable across calls: %q vs %q", got, DefaultActor())
	}

	host, _ := os.Hostname()
	host, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		host = "local"
	}
	if want := "lease-" + host; got != want {
		t.Errorf("DefaultActor() = %q, want %q", got, want)
	}
}

func TestLoadedAndLoadWarningAreConsistent(t *testing.T) {
	if Loaded() == nil {
		t.Fatalf("Loaded() returned nil")
	}
	if Loaded().Config == nil {
		t.Fatalf("Loaded().Config returned nil")
	}
	// A warning is only recorded for an unreadable or invalid config file, so
	// it is either empty or a human-readable sentence.
	if w := LoadWarning(); w != "" && strings.TrimSpace(w) == "" {
		t.Errorf("LoadWarning() = %q, want empty or readable", w)
	}
}

func TestProjectDirMatchesResolvedProjectPath(t *testing.T) {
	got := ProjectDir()
	path := Loaded().ProjectPath
	if path == "" {
		if got != "" {
			t.Errorf("ProjectDir() = %q, want empty with no project config", got)
		}
		return
	}
	// The project file lives in <project>/.beads-lease/config.json.
	if !strings.HasSuffix(path, "/.beads-lease/config.json") {
		t.Fatalf("unexpected project config path %q", path)
	}
	if want := strings.TrimSuffix(path, "/.beads-lease/config.json"); got != want {
		t.Errorf("ProjectDir() = %q, want %q", got, want)
	}
}
