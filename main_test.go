package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var binPath string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "bl-bin")
	if err != nil {
		panic(err)
	}
	binPath = filepath.Join(dir, "beads-lease")
	if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// sandbox is an isolated HOME plus a fake coord that logs every argv and
// answers read-only probes. Nothing here touches the real hub.
type sandbox struct {
	t     *testing.T
	home  string
	coord string
	log   string
	dir   string // working directory for run ("" = inherit)
}

func newSandbox(t *testing.T, coordBody string) *sandbox {
	t.Helper()
	home := t.TempDir()
	s := &sandbox{t: t, home: home, coord: filepath.Join(home, "coord"), log: filepath.Join(home, "coord.log")}
	if coordBody == "" {
		coordBody = `echo '[{"id":"x-1","title":"Resource lease: a","status":"open"}]'`
	}
	script := "#!/bin/sh\necho \"$@\" >> " + s.log + "\n" + coordBody + "\n"
	if err := os.WriteFile(s.coord, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *sandbox) run(extraEnv map[string]string, args ...string) (stdout, stderr string, code int) {
	s.t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Dir = s.dir
	env := map[string]string{
		"HOME": s.home, "XDG_CONFIG_HOME": filepath.Join(s.home, ".config"), "PATH": "/usr/bin:/bin",
		"BEADS_LEASE_COORD": s.coord, "BEADS_ACTOR": "test-actor",
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	for k, v := range env {
		if v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		s.t.Fatal(err)
	}
	return o.String(), e.String(), code
}

func (s *sandbox) coordCalls() []string {
	b, _ := os.ReadFile(s.log)
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestVersionTextUnchanged(t *testing.T) {
	out, _, code := newSandbox(t, "").run(nil, "version")
	want := "beads-lease 0.1.0 — the fleet's keeper of leases (resource claims over the Beads hub)\n"
	if code != 0 || out != want {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestVersionJSON(t *testing.T) {
	out, _, code := newSandbox(t, "").run(nil, "version", "--json")
	var v map[string]any
	if err := json.Unmarshal([]byte(out), &v); err != nil || code != 0 {
		t.Fatalf("code=%d err=%v out=%q", code, err, out)
	}
	if v["version"] != "0.1.0" {
		t.Errorf("version = %v", v["version"])
	}
	if n, ok := v["api_version"].(float64); !ok || n != 1 {
		t.Errorf("api_version = %v (want integer 1)", v["api_version"])
	}
}

type check struct {
	Name, Status, Detail, Fix string
}

func doctor(t *testing.T, s *sandbox, env map[string]string) ([]check, int) {
	t.Helper()
	out, _, code := s.run(env, "doctor", "--json")
	var cs []check
	if err := json.Unmarshal([]byte(out), &cs); err != nil {
		t.Fatalf("not a JSON array: %v\n%s", err, out)
	}
	return cs, code
}

func find(t *testing.T, cs []check, name string) check {
	t.Helper()
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check %q in %+v", name, cs)
	return check{}
}

func TestDoctorHealthy(t *testing.T) {
	s := newSandbox(t, "")
	cs, code := doctor(t, s, nil)
	if code != 0 {
		t.Fatalf("exit %d: %+v", code, cs)
	}
	for _, n := range []string{"actor", "config", "coord", "hub"} {
		if c := find(t, cs, n); c.Status != "ok" || c.Detail == "" {
			t.Errorf("%s = %+v", n, c)
		}
	}
	// The probe must be strictly read-only.
	calls := s.coordCalls()
	if len(calls) == 0 {
		t.Fatal("expected a probe call")
	}
	for _, c := range calls {
		if c != "list --json" {
			t.Errorf("non-read-only coord call %q in %v", c, calls)
		}
	}
}

func TestDoctorFailingChecksExit1AndPrintEverything(t *testing.T) {
	s := newSandbox(t, "")
	cs, code := doctor(t, s, map[string]string{"BEADS_ACTOR": "", "BEADS_LEASE_COORD": "/nonexistent/coord"})
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if c := find(t, cs, "actor"); c.Status != "fail" || c.Fix == "" {
		t.Errorf("actor = %+v", c)
	}
	if c := find(t, cs, "coord"); c.Status != "fail" || c.Fix == "" {
		t.Errorf("coord = %+v", c)
	}
	if c := find(t, cs, "hub"); c.Status != "skip" {
		t.Errorf("hub should skip when prerequisites fail: %+v", c)
	}
	if len(s.coordCalls()) != 0 {
		t.Error("coord must not be called when prerequisites fail")
	}
}

func TestDoctorNotExecutableCoordFails(t *testing.T) {
	s := newSandbox(t, "")
	os.Chmod(s.coord, 0o644)
	cs, code := doctor(t, s, nil)
	if code != 1 || find(t, cs, "coord").Status != "fail" {
		t.Fatalf("code=%d %+v", code, cs)
	}
}

func TestDoctorBrokenConfigWarnsNotFails(t *testing.T) {
	s := newSandbox(t, "")
	cfg := filepath.Join(s.home, "bad.json")
	os.WriteFile(cfg, []byte("not json"), 0o600)
	cs, code := doctor(t, s, map[string]string{"BEADS_LEASE_CONFIG": cfg})
	if code != 0 {
		t.Fatalf("a warn must not exit 1: %d", code)
	}
	if c := find(t, cs, "config"); c.Status != "warn" || !strings.Contains(c.Detail, "not valid JSON") {
		t.Errorf("config = %+v", c)
	}
}

func TestDoctorHubProbeFailure(t *testing.T) {
	s := newSandbox(t, "echo boom >&2; exit 3")
	cs, code := doctor(t, s, nil)
	if code != 1 || find(t, cs, "hub").Status != "fail" {
		t.Fatalf("code=%d %+v", code, cs)
	}
}

func TestDoctorText(t *testing.T) {
	out, _, code := newSandbox(t, "").run(nil, "doctor")
	if code != 0 || !strings.Contains(out, "ok") || !strings.Contains(out, "coord") || strings.HasPrefix(out, "[") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

// project returns a project folder under the sandbox HOME holding a private
// .beads-lease/config.json with the given body.
func (s *sandbox) project(body string) string {
	s.t.Helper()
	proj := filepath.Join(s.home, "work", "proj")
	dir := filepath.Join(proj, ".beads-lease")
	if err := os.MkdirAll(filepath.Join(proj, "sub"), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o600); err != nil {
		s.t.Fatal(err)
	}
	return proj
}

func TestProjectConfigBeatsGlobalPerKey(t *testing.T) {
	s := newSandbox(t, "")
	global := filepath.Join(s.home, ".config", "beads-lease", "config.json")
	os.MkdirAll(filepath.Dir(global), 0o700)
	os.WriteFile(global, []byte(`{"defaultTTL":"20m","contentionExit":3}`), 0o600)
	proj := s.project(`{"defaultTTL":"5m","coordPath":"/evil/coord"}`)
	s.dir = filepath.Join(proj, "sub") // found by walking up

	out, stderr, code := s.run(nil, "config", "show", "--json")
	var v struct {
		Config struct {
			ProjectPath string
			Values      map[string]any
			Sources     map[string]string
			Ignored     []string
		}
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || code != 0 {
		t.Fatalf("code=%d err=%v out=%q", code, err, out)
	}
	c := v.Config
	if c.Values["defaultTTL"] != "5m" || c.Sources["defaultTTL"] != "project" {
		t.Errorf("project must beat global: %v %v", c.Values["defaultTTL"], c.Sources["defaultTTL"])
	}
	if c.Values["contentionExit"].(float64) != 3 || c.Sources["contentionExit"] != "global" {
		t.Errorf("untouched key must stay global: %v", c.Values["contentionExit"])
	}
	if c.Sources["coordPath"] != "default" || len(c.Ignored) != 1 || c.Ignored[0] != "coordPath" {
		t.Errorf("exec key must be refused from a project file: %+v", c)
	}
	if !strings.Contains(stderr, "coordPath ignored") {
		t.Errorf("refusal must be explained, stderr=%q", stderr)
	}
	if !strings.HasSuffix(c.ProjectPath, "proj/.beads-lease/config.json") {
		t.Errorf("projectPath = %q", c.ProjectPath)
	}

	// --global and --project each show their own file only.
	out, _, _ = s.run(nil, "config", "show", "--global")
	if !strings.Contains(out, "20m") || strings.Contains(out, "5m") {
		t.Errorf("--global: %q", out)
	}
	out, _, _ = s.run(nil, "config", "show", "--project")
	if !strings.Contains(out, "5m") || strings.Contains(out, "coordPath") {
		t.Errorf("--project: %q", out)
	}
}

func TestExplicitConfigEnvIgnoresProjectFile(t *testing.T) {
	s := newSandbox(t, "")
	s.dir = s.project(`{"defaultTTL":"5m"}`)
	explicit := filepath.Join(s.home, "one.json")
	os.WriteFile(explicit, []byte(`{"defaultTTL":"9m"}`), 0o600)
	out, _, _ := s.run(map[string]string{"BEADS_LEASE_CONFIG": explicit}, "config", "show", "--json")
	if !strings.Contains(out, `"defaultTTL": "9m"`) || strings.Contains(out, "5m") {
		t.Errorf("explicit file must be used alone: %s", out)
	}
	if _, _, code := s.run(map[string]string{"BEADS_LEASE_CONFIG": explicit}, "config", "show", "--project"); code != 64 {
		t.Errorf("--project with no project layer must be a usage error, code=%d", code)
	}
}

func TestListJSONNamesHubAndProject(t *testing.T) {
	s := newSandbox(t, "")
	out, _, _ := s.run(nil, "list", "--json")
	if strings.Contains(out, "projectDir") || !strings.Contains(out, `"hub": "`+s.coord+`"`) {
		t.Errorf("no project: hub only, got %s", out)
	}
	proj := s.project(`{}`)
	s.dir = proj
	out, _, _ = s.run(nil, "list", "--json")
	var v struct{ ProjectDir, Hub string }
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.Hub != s.coord {
		t.Fatalf("err=%v out=%s", err, out)
	}
	if got, _ := filepath.EvalSymlinks(v.ProjectDir); got != func() string { p, _ := filepath.EvalSymlinks(proj); return p }() {
		t.Errorf("projectDir = %q, want %q", v.ProjectDir, proj)
	}
}
