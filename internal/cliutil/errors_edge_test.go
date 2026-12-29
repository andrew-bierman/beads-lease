package cliutil

import (
	"errors"
	"testing"

	"github.com/andrew-bierman/beads-lease/internal/config"
)

func TestContentionAndNotYoursReasons(t *testing.T) {
	want := config.Load().ContentionExit

	c := Contention("resource %q is already claimed", "gpu")
	if c.Code != want {
		t.Errorf("Contention code = %d, want %d", c.Code, want)
	}
	if c.Reason != "already-claimed" {
		t.Errorf("Contention reason = %q, want %q", c.Reason, "already-claimed")
	}
	if c.Msg != `resource "gpu" is already claimed` {
		t.Errorf("Contention msg = %q", c.Msg)
	}

	n := NotYours("resource %q is held by someone else", "gpu")
	if n.Code != want {
		t.Errorf("NotYours code = %d, want %d", n.Code, want)
	}
	if n.Reason != "not-claim-holder" {
		t.Errorf("NotYours reason = %q, want %q", n.Reason, "not-claim-holder")
	}
	if n.Msg != `resource "gpu" is held by someone else` {
		t.Errorf("NotYours msg = %q", n.Msg)
	}
}

func TestWithReasonOverridesReasonInPlace(t *testing.T) {
	e := Usagef("bad flag %q", "--ttl")
	before := e
	got := WithReason(e, "unknown-ttl")
	if got != before {
		t.Errorf("WithReason returned a different pointer")
	}
	if got.Reason != "unknown-ttl" {
		t.Errorf("WithReason reason = %q, want %q", got.Reason, "unknown-ttl")
	}
	if got.Code != ExitUsage {
		t.Errorf("WithReason changed code to %d, want %d", got.Code, ExitUsage)
	}
	if got.Msg != `bad flag "--ttl"` {
		t.Errorf("WithReason changed msg to %q", got.Msg)
	}
}

func TestChildExitCarriesChildCode(t *testing.T) {
	for _, code := range []int{0, 1, 2, 130} {
		e := ChildExit(code)
		if e.Code != code {
			t.Errorf("ChildExit(%d) code = %d", code, e.Code)
		}
		if e.Reason != "child-exit" {
			t.Errorf("ChildExit(%d) reason = %q, want %q", code, e.Reason, "child-exit")
		}
		if e.Msg != "" {
			t.Errorf("ChildExit(%d) msg = %q, want empty", code, e.Msg)
		}
	}
}

func TestErrorAndUnwrap(t *testing.T) {
	cause := errors.New("hub unreachable")
	e := &E{Code: ExitInternal, Reason: "internal", Msg: "cannot reach hub", Cause: cause}

	if e.Error() != "cannot reach hub" {
		t.Errorf("Error() = %q, want %q", e.Error(), "cannot reach hub")
	}
	if !errors.Is(e, cause) {
		t.Errorf("errors.Is did not find the cause")
	}
	if errors.Unwrap(e) != cause {
		t.Errorf("Unwrap() did not return the cause")
	}

	plain := &E{Code: ExitInternal, Msg: "no cause"}
	if errors.Unwrap(plain) != nil {
		t.Errorf("Unwrap() on a causeless error = %v, want nil", errors.Unwrap(plain))
	}
	if !errors.Is(plain, plain) {
		t.Errorf("errors.Is should match the error itself")
	}
}

func TestFailKeepsAnAlreadySetError(t *testing.T) {
	env := &Envelope{Error: &ErrBody{Reason: "already-claimed", ExitCode: ExitContention, Message: "held"}}
	code := Fail(env, false, Usagef("something else"))
	if code != ExitUsage {
		t.Errorf("Fail exit = %d, want %d (the failure being reported decides)", code, ExitUsage)
	}
	if env.ExitCode != ExitUsage {
		t.Errorf("env.ExitCode = %d, want %d", env.ExitCode, ExitUsage)
	}
	if env.Error.Reason != "already-claimed" {
		t.Errorf("Fail overwrote the pre-set reason with %q", env.Error.Reason)
	}
	if env.Error.Message != "held" {
		t.Errorf("Fail overwrote the pre-set message with %q", env.Error.Message)
	}
}

func TestFailPropagatesDetails(t *testing.T) {
	env := &Envelope{}
	e := &E{Code: ExitUsage, Reason: "invalid-argument", Msg: "bad", Detail: map[string]string{"flag": "--ttl"}}
	Fail(env, false, e)
	if env.Error == nil {
		t.Fatalf("Fail did not set env.Error")
	}
	if env.Error.Details["flag"] != "--ttl" {
		t.Errorf("env.Error.Details = %#v", env.Error.Details)
	}
}
