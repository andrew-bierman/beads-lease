package hub

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	registryAuthorityKey = "lease.registry.authority"
	registryProbeSQL     = "SELECT DATABASE() AS database_name, ACTIVE_BRANCH() AS branch_name, DOLT_VERSION() AS dolt_version"
	registryBeadsVersion = "1.3.4"
	registryBeadsBuild   = "7ef2fd05e"
	registryDoltVersion  = "2.7.6"
)

var (
	registryHostname = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?)*\.?$`)
	registryPrefix   = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_-]*$`)
)

// Register creates a task at its deterministic ID and confirms it before a
// caller can claim it. An uncertain create can recover the same persisted task.
func (c *Client) Register(title, description string) (Task, bool, error) {
	return c.RegisterContext(context.Background(), title, description)
}

// RegisterContext creates and confirms a registry task within the context budget.
func (c *Client) RegisterContext(ctx context.Context, title, description string) (Task, bool, error) {
	if title == "" || title != strings.TrimSpace(title) || !utf8.ValidString(title) || strings.ContainsRune(title, 0) {
		return Task{}, false, hubFailure("lease task title %q cannot round-trip through the registry lookup; check the resource and titlePrefix", title)
	}
	prefix, err := c.verifiedRegistryPrefix(ctx)
	if err != nil {
		return Task{}, false, err
	}

	id := registryID(prefix, title)
	out, createStarted, createErr := c.runContext(ctx, "create", "create", "--id", id, "--title", title, "--description", description, "--type", "task", "--json")
	if errors.Is(createErr, context.DeadlineExceeded) || errors.Is(createErr, context.Canceled) {
		if createStarted {
			createErr = fmt.Errorf("registration for %q (%s) may persist: %w", title, id, createErr)
		}
		return Task{}, false, createErr
	}

	prefixMismatch := false
	var receipt struct{ ID string }
	switch {
	case createErr != nil:
		// Native Beads can return its diagnostic on stdout in JSON mode.
		var diagnostic struct{ Error string }
		if json.Unmarshal([]byte(out), &diagnostic) == nil && diagnostic.Error != "" {
			createErr = hubFailure("coord create failed: %s", diagnostic.Error)
		}
		prefixMismatch = strings.Contains(createErr.Error(), "prefix mismatch")
		if prefixMismatch {
			createErr = hubFailure("workspace rejected authoritative issue_prefix %q for %s; check the hub's issue-prefix override (%v)", prefix, id, createErr)
		}
	case json.Unmarshal([]byte(out), &receipt) != nil || receipt.ID == "":
		receipt.ID = ""
		createErr = hubFailure("coord create returned no usable receipt for %q (%s)", title, id)
	case receipt.ID != id:
		createErr = hubFailure("coord create returned task %s for %q; expected %s", receipt.ID, title, id)
	}

	task, found, err := c.FindByTitleContext(ctx, title)
	if err != nil {
		if createStarted && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
			err = fmt.Errorf("registration for %q (%s) may persist: could not confirm create: %w", title, id, err)
		}
		return Task{}, false, err
	}
	if found && task.ID != id {
		return Task{}, false, hubFailure("registry lookup for %q returned task %s after create; expected %s", title, task.ID, id)
	}
	if prefixMismatch || (receipt.ID != "" && receipt.ID != id) {
		return Task{}, false, createErr
	}
	if !found {
		if createErr != nil {
			return Task{}, false, createErr
		}
		return Task{}, false, hubFailure("could not confirm registry task %s for %q after create", id, title)
	}
	return task, createErr == nil, nil
}

func (c *Client) verifiedRegistryPrefix(ctx context.Context) (string, error) {
	var native struct {
		Version string `json:"version"`
		Build   string `json:"build"`
	}
	if err := c.registryProbe(ctx, &native, "version", "--json"); err != nil {
		return "", err
	}
	if native.Version != registryBeadsVersion || native.Build != registryBeadsBuild {
		return "", hubFailure("new lease registration requires native Beads %s build %s; coord reported version %q build %q",
			registryBeadsVersion, registryBeadsBuild, native.Version, native.Build)
	}

	var dolt struct {
		Backend      string `json:"backend"`
		Database     string `json:"database"`
		Embedded     *bool  `json:"embedded"`
		ConnectionOK bool   `json:"connection_ok"`
		Host         string `json:"host"`
		Port         int    `json:"port"`
		Socket       string `json:"socket"`
	}
	if err := c.registryProbe(ctx, &dolt, "dolt", "show", "--json"); err != nil {
		return "", err
	}
	if dolt.Backend != "dolt" || dolt.Embedded == nil || *dolt.Embedded {
		return "", hubFailure("new lease registration requires a non-embedded Dolt server in coord dolt show")
	}
	if !dolt.ConnectionOK || dolt.Port < 1 || dolt.Port > 65535 || !validRegistryHost(dolt.Host) ||
		dolt.Socket != "" || os.Getenv("BEADS_DOLT_SERVER_SOCKET") != "" {
		return "", hubFailure("new lease registration requires a reachable Dolt TCP host and port in coord dolt show")
	}

	var rows []struct {
		Database string `json:"database_name"`
		Branch   string `json:"branch_name"`
		Version  string `json:"dolt_version"`
	}
	if err := c.registryProbe(ctx, &rows, "sql", registryProbeSQL, "--json"); err != nil {
		return "", err
	}
	if len(rows) != 1 || !validAuthorityName(rows[0].Database) || strings.Contains(rows[0].Database, "/") ||
		!validAuthorityName(rows[0].Branch) {
		return "", hubFailure("coord sql must report a single effective Dolt database and branch for new lease registration")
	}
	route := rows[0]
	if route.Database != dolt.Database {
		return "", hubFailure("effective Dolt database %q differs from coord dolt show database %q; check the hub route", route.Database, dolt.Database)
	}
	if route.Version != registryDoltVersion {
		return "", hubFailure("new lease registration requires Dolt server %s; coord sql reported %q", registryDoltVersion, route.Version)
	}

	authority, err := c.registrySetting(ctx, registryAuthorityKey)
	if err != nil {
		return "", err
	}
	endpoint := net.JoinHostPort(dolt.Host, strconv.Itoa(dolt.Port))
	expected := endpoint + "/" + route.Database + "@" + route.Branch
	if authority != expected {
		return "", hubFailure("lease.registry.authority is %q; expected %q for the verified Dolt route", authority, expected)
	}

	prefix, err := c.registrySetting(ctx, "issue_prefix")
	if err != nil {
		return "", err
	}
	if !registryPrefix.MatchString(prefix) {
		return "", hubFailure("invalid authoritative issue_prefix %q in coord config; check the hub's issue prefix", prefix)
	}
	return prefix, nil
}

func (c *Client) registryProbe(ctx context.Context, result any, args ...string) error {
	out, _, err := c.runContext(ctx, args[0], args...)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return fmt.Errorf("could not qualify lease registry with coord %s: %w", strings.Join(args, " "), err)
		}
		return hubFailure("could not qualify lease registry with coord %s: %v", strings.Join(args, " "), err)
	}
	if err := json.Unmarshal([]byte(out), result); err != nil {
		return hubFailure("could not parse coord %s output for lease registration: %v", strings.Join(args, " "), err)
	}
	return nil
}

func (c *Client) registrySetting(ctx context.Context, key string) (string, error) {
	var setting struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if err := c.registryProbe(ctx, &setting, "config", "get", key, "--json"); err != nil {
		return "", err
	}
	if setting.Key != key || setting.Value == "" {
		return "", hubFailure("coord config did not report %s; configure it in the authoritative lease database", key)
	}
	return setting.Value, nil
}

func validRegistryHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return !ip.IsUnspecified()
	}
	return registryHostname.MatchString(host)
}

func validAuthorityName(name string) bool {
	return name != "" && !strings.ContainsFunc(name, func(r rune) bool {
		return r == '@' || unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

func registryID(prefix, title string) string {
	var folded strings.Builder
	for _, r := range title {
		canonical := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			canonical = min(canonical, f)
		}
		folded.WriteRune(canonical)
	}
	digest := sha256.Sum256([]byte(folded.String()))
	return fmt.Sprintf("%s-lease-%x", prefix, digest[:16])
}
