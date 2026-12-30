package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/config"
)

func TestConfigCheckProjectOnlyAndWarnings(t *testing.T) {
	dir := t.TempDir()
	globalPath := filepath.Join(dir, "global.json")
	projectPath := filepath.Join(dir, "proj", ".beads-lease", "config.json")

	t.Run("no files", func(t *testing.T) {
		c := configCheckFor(&config.Resolution{GlobalPath: globalPath}, "")
		if c.Status != "ok" || !strings.Contains(c.Detail, "no config file") {
			t.Fatalf("got %+v", c)
		}
	})

	t.Run("project only without warning", func(t *testing.T) {
		c := configCheckFor(&config.Resolution{GlobalPath: globalPath, ProjectPath: projectPath}, "")
		if c.Status != "ok" || !strings.Contains(c.Detail, "using defaults with project file "+projectPath) {
			t.Fatalf("got %+v", c)
		}
	})

	t.Run("project only with warning reports warn not ok", func(t *testing.T) {
		c := configCheckFor(&config.Resolution{GlobalPath: globalPath, ProjectPath: projectPath}, "project config "+projectPath+": coordPath ignored")
		if c.Status != "warn" || !strings.Contains(c.Detail, "coordPath ignored") || !strings.Contains(c.Fix, projectPath) {
			t.Fatalf("got %+v", c)
		}
	})

	if err := os.WriteFile(globalPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("global only", func(t *testing.T) {
		c := configCheckFor(&config.Resolution{GlobalPath: globalPath}, "")
		if c.Status != "ok" || c.Detail != "parsed "+globalPath {
			t.Fatalf("got %+v", c)
		}
	})

	t.Run("global and project with warning mentions both", func(t *testing.T) {
		c := configCheckFor(&config.Resolution{GlobalPath: globalPath, ProjectPath: projectPath}, "unknown key")
		if c.Status != "warn" || !strings.Contains(c.Fix, globalPath) || !strings.Contains(c.Fix, projectPath) {
			t.Fatalf("got %+v", c)
		}
	})
}

func TestHubCheckTimeoutCancelsSubprocess(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	c, _ := writeCmdCoord(t, `
sleep 30 &
echo "$!" > "`+pidFile+`"
wait
`)
	start := time.Now()
	chk := hubCheckWithTimeout(c, 200*time.Millisecond)
	elapsed := time.Since(start)
	if chk.Status != "fail" || !strings.Contains(chk.Detail, "timed out") {
		t.Fatalf("hubCheckWithTimeout = %+v, want timeout fail", chk)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("hubCheckWithTimeout took %v", elapsed)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("child pid not recorded: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		t.Fatalf("bad pid %q: %v", raw, err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		out, psErr := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if psErr != nil || strings.TrimSpace(string(out)) == "" || strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("hubCheck descendant pid %d survived timeout", pid)
}

func TestReleaseReceiptJSONAndCombinedReason(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "coord.log")
	scriptPath := filepath.Join(dir, "coord")
	script := `#!/bin/sh
echo "$*" >> "` + logPath + `"
case "$1" in
  list) echo '[{"id":"bl-42","title":"Resource lease: deploy-slot","status":"in_progress","assignee":"agent-a"}]' ;;
  update|note) ;;
  *) exit 99 ;;
esac
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BEADS_LEASE_CONFIG", filepath.Join(dir, "missing.json"))
	t.Setenv("BEADS_LEASE_COORD", scriptPath)
	t.Setenv("BEADS_ACTOR", "agent-a")

	code, out := runCapture(t, []string{"release", "deploy-slot", "-m", "deploy done", "cleanly", "--json"})
	if code != cliutil.ExitOK {
		t.Fatalf("release exit = %d, want 0; out=%s", code, out)
	}
	var env cliutil.Envelope
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("invalid JSON: %v; out=%q", err, out)
	}
	if !env.OK || env.Operation != "release" || env.Resource != "resource:deploy-slot" ||
		env.Holder != "agent-a" || env.TaskID != "bl-42" || env.Note != "deploy done cleanly" {
		t.Fatalf("unexpected release receipt: %+v", env)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "note bl-42 released by agent-a — deploy done cleanly") {
		t.Errorf("coord log missing combined release note:\n%s", raw)
	}
}
