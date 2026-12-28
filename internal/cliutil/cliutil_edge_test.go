package cliutil

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseTTLEdgeCases(t *testing.T) {
	successes := []struct {
		in   string
		want time.Duration
	}{
		{in: " 15m ", want: 15 * time.Minute},
		{in: "\t1h\n", want: time.Hour},
		{in: "  20  ", want: 20 * time.Minute},
		{in: "   ", want: 15 * time.Minute},
		{in: "1.5h", want: 90 * time.Minute},
		{in: "0.5m", want: 30 * time.Second},
		{in: "1.25m", want: 75 * time.Second},
	}
	for _, c := range successes {
		got, err := ParseTTL(c.in)
		if err != nil {
			t.Errorf("ParseTTL(%q): unexpected error %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("ParseTTL(%q) = %v, want %v", c.in, got, c.want)
		}
	}

	failures := []string{
		"0", " 0 ", "00", "000", // bare zero means minutes, which is not a positive TTL
		"0s", "0m", "0h",
		"-5m", "-1h", "-0.5h", "-1.5h",
		"999999999999999999h", "999999999999999999",
		"2562048h",
	}
	for _, in := range failures {
		got, err := ParseTTL(in)
		if err == nil {
			t.Errorf("ParseTTL(%q) = %v, want error", in, got)
			continue
		}
		if got != 0 {
			t.Errorf("ParseTTL(%q) returned duration %v alongside error", in, got)
		}
		var e *E
		if !errors.As(err, &e) {
			t.Errorf("ParseTTL(%q) error = %T, want *E", in, err)
			continue
		}
		if e.Code != ExitUsage || e.Reason != "invalid-argument" {
			t.Errorf("ParseTTL(%q) error = %+v, want usage invalid-argument", in, e)
		}
	}
}

func TestHumanBoundaries(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{in: 0, want: "0s"},
		{in: 30 * time.Second, want: "30s"},
		{in: 59 * time.Second, want: "59s"},
		{in: 60 * time.Second, want: "1m"},
		{in: 90 * time.Second, want: "1m"},
		{in: 119 * time.Second, want: "1m"},
		{in: time.Hour, want: "1h00m"},
		{in: time.Hour + 5*time.Minute, want: "1h05m"},
		{in: 2*time.Hour + 5*time.Minute, want: "2h05m"},
	}
	for _, c := range cases {
		if got := Human(c.in); got != c.want {
			t.Errorf("Human(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRelBoundaries(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		at   time.Time
		want string
	}{
		{name: "future 90s", at: now.Add(90 * time.Second), want: "expires in 1m"},
		{name: "past 90s", at: now.Add(-90 * time.Second), want: "expired 1m ago"},
		{name: "future 1h5m", at: now.Add(time.Hour + 5*time.Minute), want: "expires in 1h05m"},
		{name: "past 1h5m", at: now.Add(-(time.Hour + 5*time.Minute)), want: "expired 1h05m ago"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Rel(c.at); got != c.want {
				t.Errorf("Rel(%v) = %q, want %q", c.at, got, c.want)
			}
		})
	}
}

func TestEmitSchemaVersionDefault(t *testing.T) {
	env := &Envelope{Operation: "claim"}
	var code int
	stdout, stderr := captureOutput(t, func() {
		code = Emit(env, true, "")
	})
	if code != ExitOK {
		t.Errorf("Emit exit = %d, want %d", code, ExitOK)
	}
	if env.SchemaVersion != 1 {
		t.Errorf("SchemaVersion default = %d, want 1", env.SchemaVersion)
	}
	if !env.OK {
		t.Errorf("Emit JSON should set OK=true when Error is nil")
	}
	if stderr != "" {
		t.Errorf("Emit JSON wrote stderr %q", stderr)
	}

	var got Envelope
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("unmarshal Emit output %q: %v", stdout, err)
	}
	if got.SchemaVersion != 1 {
		t.Errorf("JSON schemaVersion = %d, want 1", got.SchemaVersion)
	}
	if !got.OK || got.Operation != "claim" {
		t.Errorf("JSON envelope = %+v, want ok=true operation=claim", got)
	}

	env = &Envelope{SchemaVersion: 9}
	stdout, _ = captureOutput(t, func() {
		code = Emit(env, true, "")
	})
	if code != ExitOK || env.SchemaVersion != 9 {
		t.Errorf("Emit changed explicit SchemaVersion: code=%d version=%d", code, env.SchemaVersion)
	}
	if !strings.Contains(stdout, `"schemaVersion": 9`) {
		t.Errorf("JSON output lost explicit schemaVersion: %s", stdout)
	}
}

func TestEmitText(t *testing.T) {
	env := &Envelope{}
	var code int
	stdout, stderr := captureOutput(t, func() {
		code = Emit(env, false, "hello world")
	})
	if code != ExitOK {
		t.Errorf("Emit text exit = %d, want %d", code, ExitOK)
	}
	if stdout != "hello world\n" {
		t.Errorf("Emit text stdout = %q, want %q", stdout, "hello world\n")
	}
	if stderr != "" {
		t.Errorf("Emit text wrote stderr %q", stderr)
	}
	if env.SchemaVersion != 1 {
		t.Errorf("SchemaVersion default in text mode = %d, want 1", env.SchemaVersion)
	}

	env = &Envelope{}
	stdout, _ = captureOutput(t, func() {
		code = Emit(env, false, "")
	})
	if code != ExitOK || stdout != "" {
		t.Errorf("Emit empty text: code=%d stdout=%q", code, stdout)
	}
	if env.SchemaVersion != 1 {
		t.Errorf("SchemaVersion default for empty text = %d, want 1", env.SchemaVersion)
	}
}

func TestFailJSONEnvelope(t *testing.T) {
	env := &Envelope{Operation: "claim", Resource: "gpu"}
	failure := &E{
		Code:   ExitUsage,
		Reason: "invalid-argument",
		Msg:    "bad flag",
		Detail: map[string]string{"flag": "--ttl"},
	}
	var code int
	stdout, stderr := captureOutput(t, func() {
		code = Fail(env, true, failure)
	})
	if code != ExitUsage {
		t.Errorf("Fail exit = %d, want %d", code, ExitUsage)
	}
	if stderr != "" {
		t.Errorf("Fail JSON wrote stderr %q", stderr)
	}
	if env.SchemaVersion != 1 {
		t.Errorf("Fail SchemaVersion default = %d, want 1", env.SchemaVersion)
	}
	if env.Error == nil {
		t.Fatalf("Fail did not set env.Error")
	}
	if env.Error.Reason != "invalid-argument" || env.Error.ExitCode != ExitUsage || env.Error.Message != "bad flag" {
		t.Errorf("env.Error = %+v", env.Error)
	}
	if !reflect.DeepEqual(env.Error.Details, map[string]string{"flag": "--ttl"}) {
		t.Errorf("env.Error.Details = %#v", env.Error.Details)
	}
	if env.ExitCode != ExitUsage {
		t.Errorf("env.ExitCode = %d, want %d", env.ExitCode, ExitUsage)
	}

	var got Envelope
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("unmarshal Fail output %q: %v", stdout, err)
	}
	if got.SchemaVersion != 1 || got.OK || got.Operation != "claim" || got.Resource != "gpu" {
		t.Errorf("JSON envelope = %+v", got)
	}
	if got.Error == nil {
		t.Fatalf("JSON output has no error object: %s", stdout)
	}
	if got.Error.Reason != "invalid-argument" || got.Error.ExitCode != ExitUsage || got.Error.Message != "bad flag" {
		t.Errorf("JSON error = %+v", got.Error)
	}
	if !reflect.DeepEqual(got.Error.Details, map[string]string{"flag": "--ttl"}) {
		t.Errorf("JSON error details = %#v", got.Error.Details)
	}
}

func TestFailTextStderr(t *testing.T) {
	cases := []struct {
		name       string
		failure    *E
		wantCode   int
		wantStderr string
	}{
		{
			name:       "usage",
			failure:    Usagef("bad arg"),
			wantCode:   ExitUsage,
			wantStderr: "bad arg\n",
		},
		{
			name:       "contention",
			failure:    Contention("busy"),
			wantCode:   ExitContention,
			wantStderr: "busy\n",
		},
		{
			name:       "internal",
			failure:    Internal("boom"),
			wantCode:   ExitInternal,
			wantStderr: "beads-lease: boom\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := &Envelope{}
			var code int
			stdout, stderr := captureOutput(t, func() {
				code = Fail(env, false, c.failure)
			})
			if code != c.wantCode {
				t.Errorf("Fail exit = %d, want %d", code, c.wantCode)
			}
			if stdout != "" {
				t.Errorf("Fail text wrote stdout %q", stdout)
			}
			if stderr != c.wantStderr {
				t.Errorf("Fail stderr = %q, want %q", stderr, c.wantStderr)
			}
			if env.SchemaVersion != 1 {
				t.Errorf("Fail SchemaVersion default = %d, want 1", env.SchemaVersion)
			}
		})
	}
}

func captureOutput(t *testing.T, fn func()) (stdout, stderr string) {
	t.Helper()
	oldStdout, oldStderr := os.Stdout, os.Stderr

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		t.Fatalf("create stderr pipe: %v", err)
	}

	os.Stdout, os.Stderr = outW, errW
	defer func() {
		os.Stdout, os.Stderr = oldStdout, oldStderr
		outR.Close()
		errR.Close()
	}()

	fn()
	if err := outW.Close(); err != nil {
		t.Errorf("close stdout writer: %v", err)
	}
	if err := errW.Close(); err != nil {
		t.Errorf("close stderr writer: %v", err)
	}

	outBytes, err := io.ReadAll(outR)
	if err != nil {
		t.Errorf("read stdout: %v", err)
	}
	errBytes, err := io.ReadAll(errR)
	if err != nil {
		t.Errorf("read stderr: %v", err)
	}
	return string(outBytes), string(errBytes)
}
