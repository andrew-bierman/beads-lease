package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/andrew-bierman/beads-lease/internal/cliutil"
)

// The fake reports the pinned native Beads response shapes and reconciles
// every create through the same registry that the acquire command reads.
const registrationCoord = `case "$*" in
  'version --json')
    if [ -n "$REG_VERSION" ]; then echo "$REG_VERSION"; else
      echo '{"version":"1.3.4","build":"7ef2fd05e"}'
    fi ;;
  'dolt show --json')
    if [ -n "$REG_DOLT" ]; then echo "$REG_DOLT"; else
      echo '{"backend":"dolt","embedded":false,"connection_ok":true,"host":"127.0.0.1","port":3307,"database":"leases"}'
    fi ;;
  'sql SELECT DATABASE() AS database_name, ACTIVE_BRANCH() AS branch_name, DOLT_VERSION() AS dolt_version --json')
    printf '[{"database_name":"%s","branch_name":"%s","dolt_version":"%s"}]\n' "${REG_DATABASE:-leases}" "${REG_BRANCH:-main}" "${REG_DOLT_VERSION:-2.7.6}" ;;
  'config get lease.registry.authority --json')
    authority=${REG_AUTHORITY:-127.0.0.1:3307/leases@main}
    if [ "$authority" = missing ]; then authority=; fi
    printf '{"key":"lease.registry.authority","value":"%s"}\n' "$authority" ;;
  'config get issue_prefix --json')
    echo '{"key":"issue_prefix","value":"Shared_Registry"}' ;;
  'list --all --limit 0 --json')
    if [ -f "$HOME/claimed" ]; then
      printf '[{"id":"%s","title":"%s","status":"in_progress","assignee":"test-actor"}]\n' "$REG_ID" "$REG_TITLE"
    elif [ -f "$HOME/task" ]; then
      printf '[%s]\n' "$(cat "$HOME/task")"
    else
      echo '[]'
    fi ;;
  'create --id '*)
    if [ "$3" != "$REG_ID" ] || [ "$4" != --title ] || [ "$5" != "$REG_TITLE" ] ||
       [ "$6" != --description ] || [ "$7" != "Fleet resource lease. Claim with beads-lease $REG_RESOURCE, release when done. Protocol: dotfiles docs/guides/agent-resource-protocol.md" ] ||
       [ "$8" != --type ] || [ "$9" != task ] || [ "${10}" != --json ]; then
      echo "wrong create arguments: $*" >&2
      exit 98
    fi
    case "$REG_CREATE" in
      collision)
        printf '{"id":"%s","title":"Unrelated task","status":"open"}' "$3" > "$HOME/task"
        echo "ID already exists" >&2
        exit 1 ;;
      prefix)
        echo '{"error":"prefix mismatch: issue ID does not match configured prefix local"}'
        exit 1 ;;
      ambiguous)
        printf '{"id":"%s","title":"%s","status":"open"},{"id":"other-task","title":"%s","status":"open"}' "$3" "$5" "$5" > "$HOME/task"
        echo "ID already exists" >&2
        exit 1 ;;
      inconsistent)
        printf '{"id":"other-task","title":"%s","status":"open"}' "$5" > "$HOME/task"
        echo "ID already exists" >&2
        exit 1 ;;
      absent)
        printf '{"id":"%s"}\n' "$3"
        exit 0 ;;
    esac
    printf '{"id":"%s","title":"%s","status":"open"}' "$3" "$5" > "$HOME/task"
    case "$REG_CREATE" in
      race) echo "ID already exists" >&2; exit 1 ;;
      lost) exit 0 ;;
      malformed) echo '[]'; exit 0 ;;
      wrong-receipt) echo '{"id":"other-task"}'; exit 0 ;;
    esac
    cat "$HOME/task" ;;
  'update '*' --claim --json')
    [ "$2" = "$REG_ID" ] || exit 97
    touch "$HOME/claimed" ;;
  'show '*)
    [ -f "$HOME/claimed" ] && printf '{"id":"%s","status":"in_progress","assignee":"test-actor","lease_expires_at":"2099-01-01T00:00:00Z"}\n' "$2" ;;
  'update '*' --status open --assignee  --if-assignee test-actor --json') rm "$HOME/claimed" ;;
  'note '*) ;;
  *) echo "unexpected coord call: $*" >&2; exit 99 ;;
esac`

const kelvinTaskID = "Shared_Registry-lease-56419c0e6b3d0473cb5730224ca72275"

func TestAcquireRegistersDeterministicTask(t *testing.T) {
	for _, tc := range []struct {
		resource string
		retry    string
	}{
		{"Kelvin", "kelvin"},
		{"kelvin", "Kelvin"},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			s := newSandbox(t, registrationCoord)
			env := map[string]string{"REG_ID": kelvinTaskID, "REG_TITLE": "Resource lease: " + tc.resource, "REG_RESOURCE": tc.resource}
			for _, step := range []struct{ operation, resource string }{
				{"acquire", tc.resource}, {"acquire", tc.retry}, {"release", tc.retry}, {"acquire", tc.retry},
			} {
				out, stderr, code := s.run(env, step.operation, step.resource, "--json")
				var receipt cliutil.Envelope
				if err := json.Unmarshal([]byte(out), &receipt); err != nil || code != cliutil.ExitOK || !receipt.OK {
					t.Fatalf("%v: exit %d, stdout=%s stderr=%s", step, code, out, stderr)
				}
				if step.operation == "acquire" && (receipt.TaskID != kelvinTaskID || receipt.ExpiresAt == nil) {
					t.Fatalf("%v: bad claim receipt: %s", step, out)
				}
				wantFresh := step.operation == "acquire" && step.resource == tc.resource
				if strings.Contains(stderr, "registered resource:") != wantFresh {
					t.Fatalf("%v: unexpected registration announcement %q", step, stderr)
				}
			}
			var creates, versions int
			for _, call := range s.coordCalls() {
				if strings.HasPrefix(call, "create ") {
					creates++
				}
				if call == "version --json" {
					versions++
				}
			}
			if creates != 1 || versions != 1 {
				t.Fatalf("wanted one create and one qualification, got %q", s.coordCalls())
			}
		})
	}
}

func TestAcquireRecoversUncertainRegistration(t *testing.T) {
	for _, mode := range []string{"race", "lost", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			s := newSandbox(t, registrationCoord)
			env := map[string]string{"REG_ID": kelvinTaskID, "REG_TITLE": "Resource lease: kelvin", "REG_RESOURCE": "kelvin", "REG_CREATE": mode}
			for range 2 {
				out, stderr, code := s.run(env, "acquire", "kelvin", "--json")
				var receipt cliutil.Envelope
				if err := json.Unmarshal([]byte(out), &receipt); err != nil || code != cliutil.ExitOK ||
					!receipt.OK || receipt.TaskID != kelvinTaskID || strings.Contains(stderr, "registered resource:") {
					t.Fatalf("exit %d, stdout=%s stderr=%s", code, out, stderr)
				}
			}
			var attempts int
			for _, call := range s.coordCalls() {
				if strings.HasPrefix(call, "create ") {
					attempts++
					if !strings.HasPrefix(call, "create --id "+kelvinTaskID+" ") {
						t.Errorf("unexpected create: %s", call)
					}
				}
			}
			if attempts != 1 {
				t.Fatalf("wanted exactly one create, got %q", s.coordCalls())
			}
		})
	}
}

func TestAcquireRejectsUnsafeRegistration(t *testing.T) {
	for _, tc := range []struct {
		name, key, value, message string
		wantCreate                bool
	}{
		{"invalid title", "", "", "title", false},
		{"malformed version", "REG_VERSION", "{broken", "version", false},
		{"unqualified build", "REG_VERSION", `{"version":"1.3.4","build":"other"}`, "7ef2fd05e", false},
		{"embedded field missing", "REG_DOLT", `{"backend":"dolt","connection_ok":true,"host":"127.0.0.1","port":3307,"database":"leases"}`, "embedded", false},
		{"embedded", "REG_DOLT", `{"backend":"dolt","embedded":true,"database":"leases"}`, "embedded", false},
		{"unreachable", "REG_DOLT", `{"backend":"dolt","embedded":false,"connection_ok":false,"host":"127.0.0.1","port":3307,"database":"leases"}`, "reachable", false},
		{"missing attestation", "REG_AUTHORITY", "missing", "lease.registry.authority", false},
		{"wrong endpoint", "REG_AUTHORITY", "127.0.0.1:3308/leases@main", "127.0.0.1:3307/leases@main", false},
		{"wrong branch", "REG_BRANCH", "other", "leases@other", false},
		{"wrong database", "REG_DATABASE", "other", "database", false},
		{"unsupported server version", "REG_DOLT_VERSION", "2.7.7", "2.7.6", false},
		{"prefix override", "REG_CREATE", "prefix", "authoritative issue_prefix", true},
		{"unrelated collision", "REG_CREATE", "collision", "ID already exists", true},
		{"unexpected matching ID", "REG_CREATE", "inconsistent", "other-task", true},
		{"ambiguous after create", "REG_CREATE", "ambiguous", "ambiguous", true},
		{"wrong receipt ID", "REG_CREATE", "wrong-receipt", "other-task", true},
		{"missing after reported success", "REG_CREATE", "absent", "confirm", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSandbox(t, registrationCoord)
			resource := "kelvin"
			env := map[string]string{"REG_ID": kelvinTaskID, "REG_TITLE": "Resource lease: kelvin", "REG_RESOURCE": resource}
			if tc.key == "" {
				s.dir = s.project(`{"titlePrefix":" Resource lease: "}`)
			} else {
				env[tc.key] = tc.value
			}
			out, stderr, code := s.run(env, "acquire", resource, "--json")
			var receipt cliutil.Envelope
			if err := json.Unmarshal([]byte(out), &receipt); err != nil || code != cliutil.ExitInternal ||
				receipt.OK || receipt.Error == nil || receipt.Error.Reason != "hub-failure" ||
				!strings.Contains(receipt.Error.Message, tc.message) || strings.Contains(stderr, "registered resource:") {
				t.Fatalf("wanted hub failure mentioning %q, got exit %d, stdout=%s stderr=%s", tc.message, code, out, stderr)
			}
			var creates int
			for _, call := range s.coordCalls() {
				switch {
				case strings.HasPrefix(call, "create --id "+kelvinTaskID+" "):
					creates++
				case strings.HasPrefix(call, "create "), strings.HasPrefix(call, "update "), strings.HasPrefix(call, "note "):
					t.Errorf("unexpected write: %s", call)
				}
			}
			if (tc.wantCreate && creates != 1) || (!tc.wantCreate && creates != 0) {
				t.Errorf("unexpected create count %d, calls %q", creates, s.coordCalls())
			}
			if tc.wantCreate {
				calls := s.coordCalls()
				if len(calls) == 0 || calls[len(calls)-1] != "list --all --limit 0 --json" {
					t.Errorf("missing recovery lookup after create: %q", calls)
				}
			}
		})
	}
}
