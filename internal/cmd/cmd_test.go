package cmd

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/config"
)

func TestParseArgs(t *testing.T) {
	for _, tc := range []struct {
		args                       []string
		resFlag, ttlFlag, note     string
		wantRes, wantTTL, wantNote string
	}{
		{args: []string{"gpu"}, wantRes: "gpu"},
		{args: []string{"gpu", "20", "long", "run"}, wantRes: "gpu", wantTTL: "20", wantNote: "long run"},
		{args: []string{"gpu", "reason"}, wantRes: "gpu", wantNote: "reason"},
		{args: []string{"extra"}, resFlag: "cpu", ttlFlag: "5m", note: " flag ", wantRes: "cpu", wantTTL: "5m", wantNote: "flag extra"},
	} {
		res, ttl, gotNote := parseCompatArgs(tc.args, tc.resFlag, tc.ttlFlag, tc.note)
		if res != tc.wantRes || ttl != tc.wantTTL || gotNote != tc.wantNote {
			t.Errorf("parseCompatArgs(%q) = (%q,%q,%q), want (%q,%q,%q)", tc.args, res, ttl, gotNote, tc.wantRes, tc.wantTTL, tc.wantNote)
		}
	}
	if r, err := parseResource(" resource:gpu "); err != nil || r.ID() != "resource:gpu" {
		t.Errorf("parseResource = %+v, %v", r, err)
	}
	if _, err := parseResource("resource:"); err == nil {
		t.Error("empty resource should fail")
	}
	if d, err := parseWait("30s"); err != nil || d.String() != "30s" {
		t.Errorf("parseWait(30s) = %v, %v", d, err)
	}
	if _, err := parseWait("-1s"); err == nil {
		t.Error("negative wait should fail")
	}
}

func TestTableAndStatusText(t *testing.T) {
	if got := table(nil, false); got != "no resource leases registered" {
		t.Fatalf("empty table = %q", got)
	}
	rows := []cliutil.LeaseRow{
		{Resource: "resource:gpu", State: "free", Status: "open", TaskID: "x-1"},
		{Resource: "resource:cpu", Holder: "me", State: "held", Status: "in_progress", TaskID: "x-2"},
	}
	for _, want := range []string{"STATE", "RESOURCE", "LEASE", "resource:gpu", "me", "—", "x-1"} {
		if plain := table(rows, false); !strings.Contains(plain, want) {
			t.Errorf("table(false) missing %q: %s", want, plain)
		}
	}
	if full := table(rows, true); !strings.Contains(full, "STATUS") || !strings.Contains(full, "open") {
		t.Errorf("table(true) missing status: %s", full)
	}
	for _, tc := range []struct {
		row        cliutil.LeaseRow
		registered bool
		want       string
	}{
		{cliutil.LeaseRow{Resource: "resource:gpu"}, false, "resource:gpu: free (never registered)"},
		{cliutil.LeaseRow{Resource: "resource:gpu", Holder: "me", State: "held"}, true, "resource:gpu: held by me"},
		{cliutil.LeaseRow{Resource: "resource:gpu", Holder: "bob", State: "stale", Status: "in_progress"}, true, "resource:gpu: free (stale claim by bob, status in_progress)"},
		{cliutil.LeaseRow{Resource: "resource:gpu", State: "free", Status: "open", TaskID: "x-1"}, true, "resource:gpu: free (task x-1, open)"},
	} {
		if got := statusText(tc.row, tc.registered); got != tc.want {
			t.Errorf("statusText = %q, want %q", got, tc.want)
		}
	}
}

func TestFilterRows(t *testing.T) {
	rows := []cliutil.LeaseRow{
		{Resource: "held-me", State: "held", Holder: "me"},
		{Resource: "held-other", State: "held", Holder: "other"},
		{Resource: "free", State: "free"},
		{Resource: "stale-me", State: "stale", Holder: "me"},
	}
	for _, tc := range []struct {
		held, free, mine bool
		want             []string
	}{
		{false, false, false, []string{"held-me", "held-other", "free", "stale-me"}},
		{true, false, false, []string{"held-me", "held-other"}},
		{false, true, false, []string{"free"}},
		{false, false, true, []string{"held-me", "stale-me"}},
		{true, false, true, []string{"held-me"}},
	} {
		var got []string
		for _, r := range filterRows(rows, tc.held, tc.free, tc.mine, "me") {
			got = append(got, r.Resource)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("filterRows(%v,%v,%v) = %v, want %v", tc.held, tc.free, tc.mine, got, tc.want)
		}
	}
}

func runCaptureIO(t *testing.T, args []string) (int, string, string) {
	t.Helper()
	origOut, origErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	code := Execute(args)
	_ = outW.Close()
	_ = errW.Close()
	os.Stdout, os.Stderr = origOut, origErr
	out, _ := io.ReadAll(outR)
	errOut, _ := io.ReadAll(errR)
	_ = outR.Close()
	_ = errR.Close()
	return code, string(out), string(errOut)
}

func TestListAndStatusFiltersInProcess(t *testing.T) {
	setupFakeCoordCLI(t, `[
		{"id":"x-free","title":"Resource lease: free-slot","status":"open"},
		{"id":"x-mine","title":"Resource lease: owned-slot","status":"in_progress","assignee":"human-ui-test","lease_expires_at":"2099-01-01T00:00:00Z"},
		{"id":"x-other","title":"Resource lease: busy-slot","status":"in_progress","assignee":"agent-x","lease_expires_at":"2099-01-01T00:00:00Z"}]`)
	leases := func(args ...string) map[string]bool {
		t.Helper()
		code, out, stderr := runCaptureIO(t, args)
		if code != 0 {
			t.Fatalf("%v: code=%d stdout=%s stderr=%s", args, code, out, stderr)
		}
		var env cliutil.Envelope
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatalf("%v: %v; out=%s", args, err, out)
		}
		got := map[string]bool{}
		for _, row := range env.Leases {
			got[row.Resource] = true
		}
		return got
	}
	if got := leases("list", "--json"); len(got) != 3 {
		t.Fatalf("unfiltered list = %v", got)
	}
	if got := leases("list", "--held", "--json"); len(got) != 2 || !got["resource:owned-slot"] || !got["resource:busy-slot"] {
		t.Errorf("list --held = %v", got)
	}
	if got := leases("list", "--free", "--json"); len(got) != 1 || !got["resource:free-slot"] {
		t.Errorf("list --free = %v", got)
	}
	if got := leases("status", "--mine", "--json"); len(got) != 1 || !got["resource:owned-slot"] {
		t.Errorf("status --mine = %v", got)
	}
	if got := leases("list", "--json"); len(got) != 3 {
		t.Errorf("filters leaked into next Execute: %v", got)
	}
	code, out, stderr := runCaptureIO(t, []string{"status", "-r", "busy-slot", "--json"})
	var env cliutil.Envelope
	if err := json.Unmarshal([]byte(out), &env); err != nil || code != 0 || env.Resource != "resource:busy-slot" || env.Holder != "agent-x" {
		t.Fatalf("status -r busy-slot: code=%d env=%+v err=%v stderr=%s out=%s", code, env, err, stderr, out)
	}
}

func TestHeartbeatRejectsPositionalWithResourceFlag(t *testing.T) {
	code, stdout, stderr := runCaptureIO(t, []string{"heartbeat", "-r", "gpu", "extra", "--dry-run"})
	if code != cliutil.ExitUsage || stdout != "" || !strings.Contains(stderr, "not both") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestTranslateLegacyArgsDoesNotMutateCaller(t *testing.T) {
	for _, tc := range []struct {
		legacy   bool
		in, want []string
	}{
		{true, []string{"--status", "gpu"}, []string{"status", "gpu"}},
		{true, []string{"--release", "gpu", "done"}, []string{"release", "gpu", "done"}},
		{true, []string{"gpu", "15", "note"}, []string{"acquire", "gpu", "15", "note"}},
		{true, []string{"list", "--json"}, []string{"list", "--json"}},
		{true, []string{"--json", "list"}, []string{"--json", "list"}},
		{false, []string{"--status", "gpu"}, []string{"--status", "gpu"}},
	} {
		orig := append([]string(nil), tc.in...)
		if got := translateLegacyArgs(tc.legacy, tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("translateLegacyArgs(%v, %v) = %v, want %v", tc.legacy, orig, got, tc.want)
		}
		if !reflect.DeepEqual(tc.in, orig) {
			t.Errorf("caller args mutated: %v, want %v", tc.in, orig)
		}
	}
}

func TestResetCommandVars(t *testing.T) {
	jsonOut = true
	acquireResource, acquireTTL, acquireWait, acquireNote, acquireDryRun = "a", "1m", "2m", "n", true
	releaseResource, releaseReason, releaseDryRun = "r", "why", true
	hbResource, hbDryRun = "h", true
	runResource, runTTL, runWait, runNote, runPriority = "run", "3m", "4m", "note", true
	statusFull, statusResource = true, "s"
	filterHeld, filterFree, filterMine = true, true, true
	cfgGlobal, cfgProject = true, true
	resetCommandVars()
	if jsonOut || acquireResource != "" || acquireTTL != "" || acquireWait != "0s" || acquireNote != "" || acquireDryRun ||
		releaseResource != "" || releaseReason != "" || releaseDryRun || hbResource != "" || hbDryRun ||
		runResource != "" || runTTL != "" || runWait != "0s" || runNote != "" || runPriority ||
		statusFull || statusResource != "" || filterHeld || filterFree || filterMine || cfgGlobal || cfgProject {
		t.Fatal("resetCommandVars left command state behind")
	}
}

func TestConfigPathShowAndCustomErrorRendering(t *testing.T) {
	cfg := config.Load()
	oldCfg := *cfg
	t.Cleanup(func() { *cfg = oldCfg })
	res := config.Loaded()
	oldRes := *res
	t.Cleanup(func() { *res = oldRes })
	dir := t.TempDir()
	global, project := filepath.Join(dir, "global.json"), filepath.Join(dir, "project.json")
	if err := os.WriteFile(global, []byte(`{"name":"leasehub","defaultTTL":"20m"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte(`{"defaultTTL":"5m"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgCopy := oldCfg
	cfgCopy.Name, cfgCopy.DefaultTTL, cfgCopy.ContentionExit = "leasehub", "5m", 5
	*cfg = cfgCopy
	res.Config = &cfgCopy
	res.GlobalPath, res.ProjectPath, res.Explicit = global, project, false
	sources := map[string]string{}
	for k, v := range oldRes.Sources {
		sources[k] = v
	}
	sources["defaultTTL"], sources["name"], sources["contentionExit"] = config.SourceProject, config.SourceGlobal, config.SourceGlobal
	res.Sources = sources
	if code, out, stderr := runCaptureIO(t, []string{"config", "path"}); code != 0 || !strings.Contains(out, global) || !strings.Contains(out, project) {
		t.Fatalf("config path: code=%d out=%q stderr=%q", code, out, stderr)
	}
	if code, out, stderr := runCaptureIO(t, []string{"config", "show", "--global"}); code != 0 || !strings.Contains(out, "leasehub") {
		t.Fatalf("config show --global: code=%d out=%q stderr=%q", code, out, stderr)
	}
	if code, _, _ := runCaptureIO(t, []string{"config", "show", "--global", "--project"}); code != cliutil.ExitUsage {
		t.Errorf("mutually exclusive config flags code = %d, want %d", code, cliutil.ExitUsage)
	}
	setupFakeCoordCLI(t, `[{"id":"x-busy","title":"Resource lease: busy-slot","status":"in_progress","assignee":"agent-x","lease_expires_at":"2099-01-01T00:00:00Z"}]`)
	code, out, stderr := runCaptureIO(t, []string{"acquire", "busy-slot", "--dry-run", "--json"})
	var env cliutil.Envelope
	if err := json.Unmarshal([]byte(out), &env); err != nil || code != 5 || env.Error == nil || env.Error.ExitCode != 5 {
		t.Fatalf("custom contention exit: code=%d env=%+v err=%v stderr=%q out=%q", code, env, err, stderr, out)
	}
	setupFakeCoordCLI(t, "not-json")
	code, stdout, stderr := runCaptureIO(t, []string{"list"})
	if code != cliutil.ExitInternal || stdout != "" || !strings.Contains(stderr, "leasehub: ") {
		t.Fatalf("custom error prefix: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}
