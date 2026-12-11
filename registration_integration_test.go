package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
	"github.com/andrew-bierman/beads-lease/internal/hub"
)

const sharedHubCoord = `#!/bin/sh
set -eu
stock="$(dirname "$0")/bin/coord"
if [ "$*" = "list --all --limit 0 --json" ] && [ -n "${REG_BARRIER:-}" ] &&
   [ ! -f "$REG_BARRIER/$BEADS_ACTOR" ]; then
    result=$("$stock" "$@")
    [ "$result" = '[]' ] || { echo "expected empty registry: $result" >&2; exit 1; }
    touch "$REG_BARRIER/$BEADS_ACTOR"
    attempts=0
    until [ -f "$REG_BARRIER/actor-a" ] && [ -f "$REG_BARRIER/actor-b" ]; do
        [ "$attempts" -lt 150 ] || { echo "registration barrier timed out" >&2; exit 1; }
        attempts=$((attempts + 1))
        sleep 0.1
    done
    printf '%s\n' "$result"
    exit
fi
if [ "${REG_LOST:-}" ] && [ "$1" = create ]; then
    printf 'attempt %s\n' "$3" >> "$REG_LOST"
    "$stock" "$@" >/dev/null
    printf 'discarded %s\n' "$3" >> "$REG_LOST"
    echo "create response lost after insert" >&2
    exit 1
fi
exec "$stock" "$@"
`

func TestSharedHubFirstRegistration(t *testing.T) {
	if os.Getenv("BEADS_LEASE_TEST_REAL_HUB") != "1" {
		t.Skip("set BEADS_LEASE_TEST_REAL_HUB=1 to run the shared Dolt proof")
	}
	bd, err := exec.LookPath("bd")
	if err != nil {
		t.Fatal(err)
	}
	dolt, err := exec.LookPath("dolt")
	if err != nil {
		t.Fatal(err)
	}
	stockPath := os.Getenv("BEADS_LEASE_TEST_COORD")
	if stockPath == "" {
		stockPath = filepath.Join(os.Getenv("HOME"), "Code", "agent-coordination", "bin", "coord")
	}
	stock, err := os.ReadFile(stockPath)
	if err != nil {
		t.Fatal(err)
	}
	// agent-coordination d4e00a1:bin/coord
	if fmt.Sprintf("%x", sha256.Sum256(stock)) != "28cf41f90f6f0adefafbe7eb8d96dda147e10d7c70e1199203c4b059b02e131b" {
		t.Fatalf("%s does not match the stock coord wrapper from d4e00a1", stockPath)
	}

	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + root, "XDG_CONFIG_HOME=" + filepath.Join(root, ".config"),
		"PATH=/usr/bin:/bin", "TMPDIR=" + root, "BEADS_CLI=" + bd, "DOLT_CLI=" + dolt,
		"DO_NOT_TRACK=1", "GOMAXPROCS=4", "GIT_CONFIG_NOSYSTEM=1"}
	port := startRegistrationDolt(t, data, dolt, env)
	const database, prefix = "leaseproof", "proof"
	authority := "127.0.0.1:" + port + "/" + database + "@main"

	type client struct {
		actor, dir, coord string
		env               []string
	}
	clients := []client{{actor: "actor-a"}, {actor: "actor-b"}}
	for i := range clients {
		c := &clients[i]
		c.dir = filepath.Join(root, c.actor)
		c.coord = filepath.Join(c.dir, "coord")
		c.env = append(append([]string{}, env...), "BEADS_ACTOR="+c.actor, "BEADS_LEASE_COORD="+c.coord)
		if err := os.MkdirAll(filepath.Join(c.dir, "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(c.dir, "bin", "coord"), stock, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(c.coord, []byte(sharedHubCoord), 0o700); err != nil {
			t.Fatal(err)
		}
		runSharedHubCommand(t, c.dir, c.env, "git", "init", "-q")
		runSharedHubCommand(t, c.dir, c.env, c.coord, "init", "--server", "--external",
			"--server-host", "127.0.0.1", "--server-port", port, "--database", database,
			"--prefix", prefix, "--skip-agents", "--skip-hooks", "--non-interactive", "--quiet")
	}
	first := clients[0]
	runSharedHubCommand(t, first.dir, first.env, first.coord, "config", "set", "lease.registry.authority", authority)
	for _, c := range clients {
		read := func(args ...string) string { return runSharedHubCommand(t, c.dir, c.env, c.coord, args...) }
		version := read("version", "--json")
		tcp := read("dolt", "show", "--json")
		route := read("sql", "SELECT DATABASE() AS database_name, ACTIVE_BRANCH() AS branch_name, DOLT_VERSION() AS dolt_version", "--json")
		prefixSetting := read("config", "get", "issue_prefix", "--json")
		marker := read("config", "get", "lease.registry.authority", "--json")
		t.Logf("%s stock coord d4e00a1: version=%s tcp=%s route=%s prefix=%s authority=%s", c.actor,
			strings.TrimSpace(version), strings.TrimSpace(tcp), strings.TrimSpace(route), strings.TrimSpace(prefixSetting), strings.TrimSpace(marker))
		var setting struct{ Key, Value string }
		if err := json.Unmarshal([]byte(prefixSetting), &setting); err != nil || setting.Key != "issue_prefix" || setting.Value != prefix {
			t.Fatalf("%s: wanted shared issue prefix %q, got %s", c.actor, prefix, prefixSetting)
		}
	}

	type result struct {
		client
		receipt        cliutil.Envelope
		stdout, stderr string
		exit           int
		err            error
	}
	cli := func(c client, override, verb, resource string) result {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binPath, verb, resource, "--json")
		cmd.Dir, cmd.Env = c.dir, c.env
		if override != "" {
			cmd.Env = append(append([]string{}, c.env...), override)
		}
		cmd.WaitDelay = time.Second
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.Output()
		r := result{client: c, stdout: string(stdout), stderr: stderr.String()}
		if e, ok := err.(*exec.ExitError); ok && ctx.Err() == nil {
			r.exit, err = e.ExitCode(), nil
		}
		if err == nil {
			err = json.Unmarshal(stdout, &r.receipt)
		}
		r.err = err
		return r
	}
	requireSuccess := func(r result) {
		t.Helper()
		if r.err != nil || r.exit != cliutil.ExitOK || !r.receipt.OK {
			t.Fatalf("%s: expected success, got exit %d, err=%v, stdout=%s stderr=%s", r.actor, r.exit, r.err, r.stdout, r.stderr)
		}
	}
	assertPersisted := func(c client, resource, id, actor string) {
		t.Helper()
		out := runSharedHubCommand(t, c.dir, c.env, c.coord, "list", "--all", "--limit", "0", "--json")
		var tasks []hub.Task
		if err := json.Unmarshal([]byte(out), &tasks); err != nil {
			t.Fatalf("parse persisted tasks: %v (%s)", err, out)
		}
		var matches []hub.Task
		for _, task := range tasks {
			if strings.EqualFold(strings.TrimSpace(task.Title), "Resource lease: "+resource) {
				matches = append(matches, task)
			}
		}
		if id == "" || len(matches) != 1 || matches[0].ID != id || matches[0].Holder() != actor || matches[0].Status != "in_progress" {
			t.Fatalf("%s: wanted one active task %q held by %q, got %+v", resource, id, actor, matches)
		}
	}

	const raced = "first-shared"
	barrier := filepath.Join(root, "barrier")
	if err := os.Mkdir(barrier, 0o700); err != nil {
		t.Fatal(err)
	}
	results := make(chan result, len(clients))
	for _, c := range clients {
		go func() { results <- cli(c, "REG_BARRIER="+barrier, "acquire", raced) }()
	}
	winner, loser := <-results, <-results
	if winner.exit != cliutil.ExitOK {
		winner, loser = loser, winner
	}
	requireSuccess(winner)
	if loser.err != nil || loser.exit != cliutil.ExitContention || loser.receipt.OK ||
		loser.receipt.Error == nil || loser.receipt.Error.Reason != "already-claimed" {
		t.Fatalf("%s: expected contention, got exit %d, err=%v, stdout=%s stderr=%s", loser.actor, loser.exit, loser.err, loser.stdout, loser.stderr)
	}
	id := winner.receipt.TaskID
	assertPersisted(loser.client, raced, id, winner.actor)
	requireSuccess(cli(winner.client, "", "release", raced))
	reacquired := cli(loser.client, "", "acquire", raced)
	requireSuccess(reacquired)
	if reacquired.receipt.TaskID != id {
		t.Fatalf("reacquire returned %q, wanted %q", reacquired.receipt.TaskID, id)
	}
	assertPersisted(winner.client, raced, id, loser.actor)

	const lostResource = "lost-receipt"
	lostLog := filepath.Join(root, "lost-create")
	recovered := cli(first, "REG_LOST="+lostLog, "acquire", lostResource)
	requireSuccess(recovered)
	retried := cli(first, "REG_LOST="+lostLog, "acquire", lostResource)
	requireSuccess(retried)
	lostID := recovered.receipt.TaskID
	if retried.receipt.TaskID != lostID {
		t.Fatalf("retry returned %q, wanted %q", retried.receipt.TaskID, lostID)
	}
	writes, err := os.ReadFile(lostLog)
	if err != nil || string(writes) != "attempt "+lostID+"\ndiscarded "+lostID+"\n" {
		t.Fatalf("wanted one successful create with its receipt dropped for %q, got %q (%v)", lostID, writes, err)
	}
	assertPersisted(clients[1], lostResource, lostID, first.actor)
	t.Logf("race: %s won, %s contended and reacquired %s after release; lost receipt: recovered and reused %s", winner.actor, loser.actor, id, lostID)

	t.Run("legacy duplicates stay unchanged", func(t *testing.T) {
		const resource = "legacy-duplicate"
		const heldID, closedID = "proof-duplicate-a", "proof-duplicate-b"
		const heldNote, closedNote = "Keep the active claim note", "Keep the closed record note"
		run := func(args ...string) string {
			t.Helper()
			return runSharedHubCommand(t, first.dir, first.env, first.coord, args...)
		}
		run("create", "--id", heldID, "--title", "Resource lease: "+resource, "--type", "task", "--json")
		run("create", "--id", closedID, "--title", "RESOURCE LEASE: LEGACY-DUPLICATE", "--type", "task", "--json")
		run("update", heldID, "--claim", "--json")
		run("note", heldID, heldNote)
		run("note", closedID, closedNote)
		run("close", closedID, "--json")

		snapshot := func() [3]string {
			return [3]string{
				run("list", "--all", "--limit", "0", "--json"),
				run("show", heldID, "--json"),
				run("show", closedID, "--json"),
			}
		}
		before := snapshot()
		var tasks []hub.Task
		if err := json.Unmarshal([]byte(before[0]), &tasks); err != nil {
			t.Fatalf("parse registry listing: %v (%s)", err, before[0])
		}
		matches := make(map[string]hub.Task)
		for _, task := range tasks {
			if strings.EqualFold(strings.TrimSpace(task.Title), "Resource lease: "+resource) {
				matches[task.ID] = task
			}
		}
		if len(matches) != 2 || matches[heldID].Status != "in_progress" ||
			matches[heldID].Holder() != first.actor || matches[closedID].Status != "closed" {
			t.Fatalf("expected one held and one closed legacy match, got %+v", matches)
		}
		if !strings.Contains(before[1], heldNote) || !strings.Contains(before[2], closedNote) {
			t.Fatalf("legacy notes missing from detailed snapshots: %q, %q", before[1], before[2])
		}

		blocked := cli(first, "", "acquire", resource)
		if blocked.err != nil || blocked.exit != cliutil.ExitInternal || blocked.receipt.OK ||
			blocked.receipt.Error == nil || blocked.receipt.Error.Reason != "hub-failure" ||
			!strings.Contains(blocked.receipt.Error.Message, "ambiguous") ||
			!strings.Contains(blocked.receipt.Error.Message, heldID+", "+closedID) {
			t.Fatalf("expected duplicate refusal, got exit %d, err=%v, stdout=%s stderr=%s",
				blocked.exit, blocked.err, blocked.stdout, blocked.stderr)
		}

		after := snapshot()
		for i, name := range []string{"registry listing", heldID, closedID} {
			if before[i] != after[i] {
				t.Errorf("%s changed during acquire:\nbefore: %s\nafter: %s", name, before[i], after[i])
			}
		}
	})
}

func runSharedHubCommand(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %v: %v\nstdout: %s\nstderr: %s", name, args, err, out, &stderr)
	}
	return string(out)
}

func startRegistrationDolt(t *testing.T, dir, dolt string, env []string) string {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd := exec.Command(dolt, "sql-server", "-H", "127.0.0.1", "-P", port)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	var output []byte
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		output, err = os.ReadFile(log.Name())
		if err != nil {
			t.Fatal(err)
		}
		// Wait for this process to bind the port before writing to the test hub.
		if bytes.Contains(output, []byte("Server ready. Accepting connections.")) {
			return port
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("Dolt server did not start: %s", output)
	return ""
}
