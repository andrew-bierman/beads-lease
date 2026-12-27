package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
)

var binPath string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "bl-bin")
	if err != nil {
		panic(err)
	}
	binPath = filepath.Join(dir, "beads-lease")
	if out, err := exec.Command("go", "build", "-ldflags", "-X github.com/andrew-bierman/beads-lease/internal/cmd.version=v1.2.3", "-o", binPath, ".").CombinedOutput(); err != nil {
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
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binPath, args...)
	cmd.WaitDelay = time.Second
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
	if ctx.Err() != nil {
		s.t.Fatalf("%v: %v", args, ctx.Err())
	}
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
	want := "beads-lease v1.2.3 — the fleet's keeper of leases (resource claims over the Beads hub)\n"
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
	if v["version"] != "v1.2.3" {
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
	if c := find(t, cs, "actor"); c.Status != "ok" || !strings.Contains(c.Detail, "default identity") {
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
	if calls := s.coordCalls(); !slices.Equal(calls, []string{"list --json", "list --json"}) {
		t.Errorf("aggregate list coord calls = %q, want the default listing", calls)
	}
}

func TestDryRunSandboxContract(t *testing.T) {
	coordBody := `if [ "$1" = "list" ]; then
  cat <<'EOF'
[
  {"id":"x-free","title":"Resource lease: free-slot","status":"open"},
  {"id":"x-owned","title":"Resource lease: owned-slot","status":"in_progress","assignee":"test-actor","lease_expires_at":"2099-01-01T00:00:00Z"},
  {"id":"x-busy","title":"Resource lease: busy-slot","status":"in_progress","assignee":"other-actor","lease_expires_at":"2099-01-01T00:00:00Z"},
  {"id":"x-no-expiry","title":"Resource lease: no-expiry","status":"in_progress","assignee":"test-actor"},
  {"id":"x-malformed-expiry","title":"Resource lease: malformed-expiry","status":"in_progress","assignee":"test-actor","lease_expires_at":"not-a-timestamp"}
]
EOF
  exit 0
fi
echo "unexpected mutating coord call: $*" >&2
exit 99`
	s := newSandbox(t, coordBody)

	assertJSON := func(args []string, wantCode int, wantOK bool, wantOp, wantRes, wantErrReason string) map[string]any {
		t.Helper()
		n := len(s.coordCalls())
		out, stderr, code := s.run(nil, args...)
		if calls := s.coordCalls()[n:]; !slices.Equal(calls, []string{"list --all --limit 0 --json"}) {
			t.Errorf("%v: coord calls = %q, want exactly one complete list", args, calls)
		}
		if code != wantCode {
			t.Fatalf("%v: code=%d want %d; stdout=%s stderr=%s", args, code, wantCode, out, stderr)
		}
		var env map[string]any
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatalf("%v: invalid JSON: %v; out=%q", args, err, out)
		}
		if env["schemaVersion"] != float64(1) {
			t.Errorf("%v: schemaVersion=%v want 1", args, env["schemaVersion"])
		}
		if env["ok"] != wantOK {
			t.Errorf("%v: ok=%v want %v; out=%s", args, env["ok"], wantOK, out)
		}
		if env["dryRun"] != true {
			t.Errorf("%v: dryRun=%v want true; out=%s", args, env["dryRun"], out)
		}
		if wantOp != "" && env["operation"] != wantOp {
			t.Errorf("%v: operation=%v want %q", args, env["operation"], wantOp)
		}
		if wantRes != "" && env["resource"] != wantRes {
			t.Errorf("%v: resource=%v want %q", args, env["resource"], wantRes)
		}
		if wantErrReason != "" {
			errObj, _ := env["error"].(map[string]any)
			if errObj["reason"] != wantErrReason || errObj["exitCode"] != float64(code) {
				t.Errorf("%v: error=%v want reason %q and exitCode %d", args, env["error"], wantErrReason, code)
			}
		}
		return env
	}

	// The sandbox deadline is shorter than --wait, so each preview must return promptly.
	env := assertJSON([]string{"acquire", "free-slot", "--wait", "30s", "--dry-run", "--json"}, 0, true, "acquire", "resource:free-slot", "")
	if env["found"] != true || env["task"] != "x-free" || env["holder"] != "test-actor" {
		t.Errorf("acquire free-slot envelope = %v", env)
	}
	env = assertJSON([]string{"acquire", "new-slot", "--wait", "30s", "--dry-run", "--json"}, 0, true, "acquire", "resource:new-slot", "")
	if _, hasTask := env["task"]; hasTask || env["found"] != false || env["holder"] != "test-actor" {
		t.Errorf("acquire new-slot envelope = %v", env)
	}
	assertJSON([]string{"acquire", "busy-slot", "--wait", "30s", "--dry-run", "--json"}, 2, false, "", "", "already-claimed")

	// release --dry-run --json: owned and not-owned
	assertJSON([]string{"release", "owned-slot", "-m", "done", "--dry-run", "--json"}, 0, true, "release", "resource:owned-slot", "")
	assertJSON([]string{"release", "busy-slot", "--dry-run", "--json"}, 2, false, "", "", "not-claim-holder")

	// heartbeat --dry-run --json: owned and unregistered
	env = assertJSON([]string{"heartbeat", "owned-slot", "--dry-run", "--json"}, 0, true, "heartbeat", "resource:owned-slot", "")
	if env["task"] != "x-owned" || env["holder"] != "test-actor" || env["expiresAt"] != "2099-01-01T00:00:00Z" {
		t.Errorf("heartbeat owned-slot envelope = %v", env)
	}
	for _, resource := range []string{"no-expiry", "malformed-expiry"} {
		env := assertJSON([]string{"heartbeat", resource, "--dry-run", "--json"}, 0, true, "heartbeat", "resource:"+resource, "")
		if expiry, present := env["expiresAt"]; present {
			t.Errorf("heartbeat %s: expiresAt=%v, want key omitted", resource, expiry)
		}
		if env["task"] != "x-"+resource || env["holder"] != "test-actor" {
			t.Errorf("heartbeat %s envelope = %v", resource, env)
		}
	}
	assertJSON([]string{"heartbeat", "new-slot", "--dry-run", "--json"}, 2, false, "", "", "not-claim-holder")

	// Human-readable text previews
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"acquire", "free-slot", "--dry-run"}, "would claim"},
		{[]string{"release", "owned-slot", "-m", "done", "--dry-run"}, "release"},
		{[]string{"heartbeat", "owned-slot", "--dry-run"}, "would refresh"},
	} {
		out, stderr, code := s.run(nil, tc.args...)
		if code != 0 || !strings.Contains(out, "dry-run") || !strings.Contains(out, tc.want) {
			t.Errorf("%v: code=%d out=%q stderr=%q", tc.args, code, out, stderr)
		}
	}

	s.dir = s.project(`{"contentionExit":5}`)
	assertJSON([]string{"heartbeat", "busy-slot", "--dry-run", "--json"}, 5, false, "", "", "not-claim-holder")

	// Every preview must use the complete read-only lookup.
	calls := s.coordCalls()
	if len(calls) == 0 {
		t.Fatal("expected coord list calls")
	}
	for _, c := range calls {
		if c != "list --all --limit 0 --json" {
			t.Errorf("unexpected coord call %q in %v", c, calls)
		}
	}
}

func TestNonDryRunJSONOmitsDryRun(t *testing.T) {
	coordBody := `case "$1" in
  list)
    if [ -f "$HOME/claimed" ]; then
      echo '[{"id":"x-free","title":"Resource lease: free-slot","status":"in_progress","assignee":"test-actor"},{"id":"x-owned","title":"Resource lease: owned-slot","status":"in_progress","assignee":"test-actor","lease_expires_at":"2099-01-01T00:00:00Z"}]'
    else
      echo '[{"id":"x-free","title":"Resource lease: free-slot","status":"open"},{"id":"x-owned","title":"Resource lease: owned-slot","status":"in_progress","assignee":"test-actor","lease_expires_at":"2099-01-01T00:00:00Z"}]'
    fi
    ;;
  show)
    echo '{"id":"x-free","title":"Resource lease: free-slot","status":"in_progress","assignee":"test-actor"}'
    ;;
  update)
    touch "$HOME/claimed"
    echo '{"id":"x-free","status":"in_progress","assignee":"test-actor"}'
    ;;
  note|heartbeat|sync)
    ;;
  *)
    echo "unexpected coord verb: $*" >&2
    exit 99
    ;;
esac`
	for _, args := range [][]string{
		{"acquire", "free-slot", "--json"},
		{"heartbeat", "owned-slot", "--json"},
		{"release", "owned-slot", "--json"},
	} {
		s := newSandbox(t, coordBody)
		out, stderr, code := s.run(nil, args...)
		if code != 0 {
			t.Fatalf("%v: code=%d stdout=%s stderr=%s", args, code, out, stderr)
		}
		if strings.Contains(out, `"dryRun"`) {
			t.Errorf("%v: non-dry-run JSON must omit dryRun, got %s", args, out)
		}
	}
}

func TestDoctorFreshMachineIsNotAFailure(t *testing.T) {
	s := newSandbox(t, "")
	cs, code := doctor(t, s, map[string]string{"BEADS_ACTOR": "", "BEADS_LEASE_COORD": "", "FLEET_LEASE_COORD": "", "BEADLE_COORD": "", "HOME": t.TempDir()})
	if code != 0 {
		t.Fatalf("exit %d, want 0: %+v", code, cs)
	}
	if c := find(t, cs, "coord"); c.Status != "skip" || c.Fix == "" {
		t.Errorf("coord = %+v", c)
	}
	if c := find(t, cs, "config"); c.Status != "ok" {
		t.Errorf("config = %+v", c)
	}
}

func TestHubOperationsWorkWithoutActor(t *testing.T) {
	s := newSandbox(t, "")
	_, stderr, code := s.run(map[string]string{"BEADS_ACTOR": ""}, "status")
	if code != 0 {
		t.Fatalf("status without BEADS_ACTOR: exit %d: %s", code, stderr)
	}
}

func TestSingleResourceCommandsRejectAmbiguousRegistry(t *testing.T) {
	coordBody := `case "$*" in
  'list --all --limit 0 --json')
    echo '[{"id":"x-z","title":"Resource lease: Key","status":"in_progress","assignee":"test-actor"},{"id":"x-a","title":"  RESOURCE LEASE: KEY  ","status":"closed"}]' ;;
  *) exit 99 ;;
esac`
	for _, tc := range []struct {
		command string
		dryRun  bool
	}{
		{"acquire", false}, {"status", false}, {"release", false}, {"heartbeat", false},
		{"acquire", true}, {"release", true}, {"heartbeat", true},
	} {
		name := tc.command
		if tc.dryRun {
			name += "-dry-run"
		}
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t, coordBody)
			args := []string{tc.command, "key", "--json"}
			if tc.dryRun {
				args = append(args, "--dry-run")
				if tc.command == "acquire" {
					args = append(args, "--wait", "30s")
				}
			}
			out, stderr, code := s.run(nil, args...)
			if code != cliutil.ExitInternal {
				t.Fatalf("%v: exit %d, want %d; stdout=%s stderr=%s", args, code, cliutil.ExitInternal, out, stderr)
			}
			var receipt cliutil.Envelope
			if err := json.Unmarshal([]byte(out), &receipt); err != nil {
				t.Fatalf("%v: invalid JSON: %v; out=%s", args, err, out)
			}
			if receipt.OK || receipt.DryRun != tc.dryRun || receipt.Error == nil ||
				receipt.Error.ExitCode != cliutil.ExitInternal || receipt.Error.Reason != "hub-failure" ||
				!strings.Contains(receipt.Error.Message, "ambiguous") ||
				!strings.Contains(receipt.Error.Message, "Resource lease: key") ||
				!strings.Contains(receipt.Error.Message, "x-a, x-z") {
				t.Fatalf("%v: unexpected receipt %s", args, out)
			}
			if calls := s.coordCalls(); !slices.Equal(calls, []string{"list --all --limit 0 --json"}) {
				t.Errorf("coord calls = %q, want exactly one complete list", calls)
			}
		})
	}
}

func TestClosedLegacyRegistryClaimRefusal(t *testing.T) {
	for _, fixture := range []struct {
		name, assignee string
	}{
		{"unassigned", ""},
		{"assigned", `, "assignee":"test-actor"`},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			coordBody := `case "$*" in
  'list --all --limit 0 --json')
    echo '[{"id":"x-closed","title":"  RESOURCE LEASE: KEY  ","status":"closed"` + fixture.assignee + `}]' ;;
  *) exit 99 ;;
esac`
			for _, tc := range []struct {
				command string
				dryRun  bool
				reason  string
			}{
				{command: "status"},
				{"acquire", false, "already-claimed"},
				{"acquire", true, "already-claimed"},
				{"release", false, "not-claim-holder"},
				{"release", true, "not-claim-holder"},
				{"heartbeat", false, "not-claim-holder"},
				{"heartbeat", true, "not-claim-holder"},
			} {
				name := tc.command
				if tc.dryRun {
					name += "-dry-run"
				}
				t.Run(name, func(t *testing.T) {
					s := newSandbox(t, coordBody)
					args := []string{tc.command, "key", "--json"}
					if tc.command == "acquire" {
						args = append(args, "--wait", "30s")
					}
					if tc.dryRun {
						args = append(args, "--dry-run")
					}
					out, stderr, code := s.run(nil, args...)
					var receipt cliutil.Envelope
					if err := json.Unmarshal([]byte(out), &receipt); err != nil {
						t.Fatalf("%v: invalid JSON: %v, stdout=%s stderr=%s", args, err, out, stderr)
					}
					if tc.command == "status" {
						if code != cliutil.ExitOK || !receipt.OK || receipt.Found == nil ||
							!*receipt.Found || receipt.TaskID != "x-closed" {
							t.Errorf("status: exit %d, stdout=%s stderr=%s", code, out, stderr)
						}
					} else if code != cliutil.ExitContention || receipt.OK || receipt.DryRun != tc.dryRun ||
						receipt.Error == nil || receipt.Error.Reason != tc.reason ||
						!strings.Contains(receipt.Error.Message, "registry task x-closed is closed") {
						t.Errorf("%v: exit %d, stdout=%s stderr=%s", args, code, out, stderr)
					}
					if calls := s.coordCalls(); !slices.Equal(calls, []string{"list --all --limit 0 --json"}) {
						t.Errorf("coord calls = %q, want exactly one complete list", calls)
					}
				})
			}
		})
	}
}

func TestAcquireReusesLegacyRegistryTask(t *testing.T) {
	coordBody := `case "$*" in
  'list --all --limit 0 --json')
    if [ -f "$HOME/claimed" ]; then
      printf '[{"id":"x-legacy","title":"  RESOURCE LEASE: KEY  ","status":"in_progress","assignee":"%s"}]\n' "$(cat "$HOME/claimed")"
    else
      echo '[{"id":"x-legacy","title":"  RESOURCE LEASE: KEY  ","status":"open"}]'
    fi ;;
  'update x-legacy --claim --json') printf '%s\n' "$BEADS_ACTOR" > "$HOME/claimed" ;;
  'show x-legacy --json')
    printf '{"id":"x-legacy","title":"  RESOURCE LEASE: KEY  ","status":"in_progress","assignee":"%s"}\n' "$(cat "$HOME/claimed")" ;;
  'update x-legacy --status open --assignee  --if-assignee test-actor --json') rm "$HOME/claimed" ;;
  'note x-legacy '*) ;;
  *) echo "unexpected coord call: $*" >&2; exit 99 ;;
esac`
	s := newSandbox(t, coordBody)
	other := map[string]string{"BEADS_ACTOR": "other-actor"}
	run := func(actor map[string]string, command string) (cliutil.Envelope, int) {
		t.Helper()
		out, stderr, code := s.run(actor, command, "key", "--json")
		var receipt cliutil.Envelope
		if err := json.Unmarshal([]byte(out), &receipt); err != nil {
			t.Fatalf("%s: exit %d, stdout=%s stderr=%s", command, code, out, stderr)
		}
		return receipt, code
	}
	acquire := func(actor map[string]string) {
		t.Helper()
		receipt, code := run(actor, "acquire")
		if code != cliutil.ExitOK || !receipt.OK || receipt.TaskID != "x-legacy" {
			t.Fatalf("acquire: exit %d, receipt=%+v", code, receipt)
		}
	}
	acquire(nil)
	acquire(nil)

	n := len(s.coordCalls())
	busy, code := run(other, "acquire")
	if code != cliutil.ExitContention || busy.OK || busy.Error == nil ||
		busy.Error.Reason != "already-claimed" || !strings.Contains(busy.Error.Message, "test-actor") {
		t.Fatalf("contending acquire: exit %d, receipt=%+v", code, busy)
	}
	if calls := s.coordCalls()[n:]; !slices.Equal(calls, []string{"list --all --limit 0 --json"}) {
		t.Fatalf("contending acquire: coord calls = %q, want exactly one complete list", calls)
	}

	released, code := run(nil, "release")
	if code != cliutil.ExitOK || !released.OK {
		t.Fatalf("release: exit %d, receipt=%+v", code, released)
	}
	acquire(other)
	status, code := run(nil, "status")
	if code != cliutil.ExitOK || !status.OK || status.TaskID != "x-legacy" || status.Holder != "other-actor" {
		t.Fatalf("status after reacquire: exit %d, receipt=%+v", code, status)
	}
	var updates []string
	for _, call := range s.coordCalls() {
		if strings.HasPrefix(call, "create ") {
			t.Errorf("unexpected registry write: %s", call)
		}
		if strings.HasPrefix(call, "update ") {
			updates = append(updates, call)
		}
	}
	const claim = "update x-legacy --claim --json"
	want := []string{claim, claim, "update x-legacy --status open --assignee  --if-assignee test-actor --json", claim}
	if !slices.Equal(updates, want) {
		t.Errorf("updates = %q, want %q", updates, want)
	}
}

const waitDeadlineCoord = `case "$1" in
  list)
    case "$TEST_MODE" in
      stall-list) : > "$HOME/stalled"; exec sleep 6 ;;
      stall-registration) echo '[]'; exit 0 ;;
      fail-list) echo "registry lookup failed" >&2; exit 17 ;;
      busy)
        echo '[{"id":"x-slot","title":"Resource lease: slot","status":"in_progress","assignee":"other-actor","lease_expires_at":"2099-01-01T00:00:00Z"}]'
        exit 0 ;;
    esac
    echo '[{"id":"x-slot","title":"Resource lease: slot","status":"open"}]' ;;
  version)
    if [ "$TEST_MODE" = stall-registration ]; then : > "$HOME/stalled"; exec sleep 6; fi
    exit 99 ;;
  update)
    if [ "$TEST_MODE" = fail-claim ]; then echo 'issue already claimed by other-actor' >&2; exit 1; fi
    : > "$HOME/claimed"
    case "$TEST_MODE" in
      stall-claim|pipe-claim)
        sleep 6 &
        echo "$!" > "$HOME/descendant"
        if [ "$TEST_MODE" = stall-claim ]; then wait "$!"; fi
        ;;
    esac ;;
  show)
    if [ "$TEST_MODE" = stall-show ]; then : > "$HOME/stalled"; exec sleep 6; fi
    echo '{"id":"x-slot","status":"in_progress","assignee":"test-actor","lease_expires_at":"2099-01-01T00:00:00Z"}' ;;
  note)
    if [ "$TEST_MODE" = stall-note ]; then : > "$HOME/stalled"; exec sleep 6; fi ;;
  *) exit 99 ;;
esac`

func TestAcquireWaitDeadlineCLI(t *testing.T) {
	const list = "list --all --limit 0 --json"
	const claim = "update x-slot --claim --json"
	const show = "show x-slot --json"
	const note = "note x-slot reserved ~15m by test-actor"
	for _, tc := range []struct {
		name, mode, wait, reason, message string
		code                              int
		calls                             []string
		wantExpiry                        bool
	}{
		{"short wait while held", "busy", "600ms", "already-claimed", "other-actor (expires in ", 5, []string{list}, false},
		{"stalled initial lookup", "stall-list", "600ms", "hub-failure", "coord list: acquisition deadline exceeded", 1, []string{list}, false},
		{"stalled registration from an empty registry", "stall-registration", "600ms", "hub-failure", "coord version: acquisition deadline exceeded", 1, []string{list, "version --json"}, false},
		{"timely lookup failure", "fail-list", "600ms", "hub-failure", "registry lookup failed", 1, []string{list}, false},
		{"timely claim refusal", "fail-claim", "600ms", "already-claimed", "claim failed", 5, []string{list, claim}, false},
		{"stalled show keeps resolved task", "stall-show", "600ms", "", "", 0, []string{list, claim, show}, false},
		{"stalled note keeps timely show", "stall-note", "600ms", "", "", 0, []string{list, claim, show, note}, true},
		{"timely claim with inherited output pipe", "pipe-claim", "600ms", "", "", 0, []string{list, claim, show, note}, true},
		{"omitted wait while held", "busy", "", "already-claimed", "other-actor", 5, []string{list}, false},
		{"zero wait while held", "busy", "0s", "already-claimed", "other-actor", 5, []string{list}, false},
		{"omitted wait while free", "free", "", "", "", 0, []string{list, claim, show, note}, true},
		{"zero wait while free", "free", "0s", "", "", 0, []string{list, claim, show, note}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSandbox(t, waitDeadlineCoord)
			s.dir = s.project(`{"contentionExit":5,"defaultTTL":"15m"}`)
			if tc.mode == "pipe-claim" {
				cleanWaitDeadlineDescendant(t, s.home)
			}
			args := []string{"acquire", "slot", "--json"}
			if tc.wait != "" {
				args = append(args, "--wait", tc.wait)
			}
			start := time.Now()
			out, stderr, code := s.run(map[string]string{"TEST_MODE": tc.mode}, args...)
			elapsed := time.Since(start)
			if elapsed >= 3*time.Second {
				t.Fatalf("acquire took %s (wait %q)", elapsed, tc.wait)
			}
			if (strings.HasPrefix(tc.mode, "stall-") || tc.mode == "busy" && tc.wait == "600ms") && elapsed < 500*time.Millisecond {
				t.Errorf("acquire returned before the deadline after %s", elapsed)
			}
			if strings.HasPrefix(tc.mode, "stall-") {
				if _, err := os.Stat(filepath.Join(s.home, "stalled")); err != nil {
					t.Fatalf("stall did not start: %v", err)
				}
			}
			if tc.mode == "pipe-claim" {
				if _, err := os.Stat(filepath.Join(s.home, "descendant")); err != nil {
					t.Fatalf("output-pipe descendant did not start: %v", err)
				}
			}
			receipt := waitDeadlineEnvelope(t, out, stderr, code, tc.code, "acquire")
			if tc.reason != "" {
				if !strings.Contains(receipt.Error.Message, tc.message) || receipt.Error.Reason != tc.reason {
					t.Fatalf("error = %+v, want %s containing %q", receipt.Error, tc.reason, tc.message)
				}
			} else if receipt.TaskID != "x-slot" || receipt.Holder != "test-actor" || receipt.TTL != "15m" ||
				(receipt.ExpiresAt != nil) != tc.wantExpiry {
				t.Fatalf("success receipt = %+v", receipt)
			}
			if calls := s.coordCalls(); !slices.Equal(calls, tc.calls) {
				t.Errorf("coord calls = %q, want %q", calls, tc.calls)
			}
		})
	}
}

func TestRunWaitDeadlineUnconfirmedClaim(t *testing.T) {
	s := newSandbox(t, waitDeadlineCoord)
	s.dir = s.project(`{"contentionExit":5}`)
	cleanWaitDeadlineDescendant(t, s.home)
	start := time.Now()
	out, stderr, code := s.run(map[string]string{"TEST_MODE": "stall-claim"},
		"run", "slot", "--json", "--wait", "600ms", "--", "/bin/sh", "-c", `: > "$HOME/child-started"`)
	if elapsed := time.Since(start); elapsed < 500*time.Millisecond || elapsed >= 3*time.Second {
		t.Fatalf("run returned after %s with a 600ms acquisition deadline", elapsed)
	}
	receipt := waitDeadlineEnvelope(t, out, stderr, code, cliutil.ExitInternal, "run")
	if receipt.Error.Reason != "claim-unconfirmed" ||
		!strings.Contains(receipt.Error.Message, "write may have taken effect") ||
		!strings.Contains(receipt.Error.Message, "Refresh the hub view if needed") ||
		!strings.Contains(receipt.Error.Message, "beads-lease status slot") {
		t.Fatalf("unconfirmed claim error = %+v", receipt.Error)
	}
	for _, marker := range []string{"claimed", "descendant"} {
		if _, err := os.Stat(filepath.Join(s.home, marker)); err != nil {
			t.Fatalf("missing %s marker: %v", marker, err)
		}
	}
	if _, err := os.Stat(filepath.Join(s.home, "child-started")); !os.IsNotExist(err) {
		t.Fatalf("guarded command started: %v", err)
	}
	if calls := s.coordCalls(); !slices.Equal(calls, []string{"list --all --limit 0 --json", "update x-slot --claim --json"}) {
		t.Errorf("unexpected coord calls after claim timeout: %q", calls)
	}
}

func waitDeadlineEnvelope(t *testing.T, out, stderr string, code, wantCode int, operation string) cliutil.Envelope {
	t.Helper()
	var receipt cliutil.Envelope
	if err := json.Unmarshal([]byte(out), &receipt); err != nil {
		t.Fatalf("exit %d, stdout=%s stderr=%s: %v", code, out, stderr, err)
	}
	if code != wantCode || receipt.SchemaVersion != 1 || receipt.OK != (wantCode == 0) ||
		receipt.Operation != operation || receipt.Resource != "resource:slot" || receipt.DryRun {
		t.Fatalf("exit %d, want %d with v1 %s receipt for slot: %s", code, wantCode, operation, out)
	}
	if wantCode == 0 && receipt.Error != nil ||
		wantCode != 0 && (receipt.Error == nil || receipt.Error.ExitCode != wantCode) {
		t.Fatalf("exit %d, unexpected error receipt: %+v", code, receipt.Error)
	}
	return receipt
}

func cleanWaitDeadlineDescendant(t *testing.T, home string) {
	t.Helper()
	t.Cleanup(func() {
		raw, err := os.ReadFile(filepath.Join(home, "descendant"))
		if os.IsNotExist(err) {
			return
		}
		if err != nil {
			t.Error(err)
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 1 {
			t.Errorf("invalid descendant PID %q", raw)
			return
		}
		child, err := os.FindProcess(pid)
		if err != nil {
			t.Error(err)
			return
		}
		if err := child.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
	})
}
