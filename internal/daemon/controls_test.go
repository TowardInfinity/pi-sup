package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/TowardInfinity/pi-sup/internal/rpc"
	"strings"
	"testing"
	"time"
)

func TestResolveModel(t *testing.T) {
	models := []Model{
		{Provider: "fake", ID: "model"},
		{Provider: "fake", ID: "shared"},
		{Provider: "other", ID: "shared"},
		{Provider: "router", ID: "vendor/slashed"},
	}
	for spec, want := range map[string]string{
		"model":                 "fake/model",
		"fake/model":            "fake/model",
		"OTHER/shared":          "other/shared",
		"vendor/slashed":        "router/vendor/slashed", // a slash in the id is not a provider
		"router/vendor/slashed": "router/vendor/slashed",
	} {
		m, err := resolveModel(spec, models)
		if err != nil || m.Ref() != want {
			t.Errorf("%q -> %q, %v; want %q", spec, m.Ref(), err, want)
		}
	}
	for _, spec := range []string{"shared", "nope", "fake/nope"} {
		if _, err := resolveModel(spec, models); !errors.Is(err, ErrBadArg) {
			t.Errorf("%q: want a usage error, got %v", spec, err)
		}
	}
	if _, err := resolveModel("shared", models); !strings.Contains(err.Error(), "fake/shared, other/shared") {
		t.Errorf("an ambiguous id must list its matches: %v", err)
	}
}

// Every control goes through the control protocol, as the CLI sends it, and status follows.
func TestControls(t *testing.T) {
	d, stateDir := startDaemon(t, buildFakePi(t))
	waitFor(t, "get_state", func() bool { return d.Status().Ready })
	call := func(cmd, arg string) Response {
		t.Helper()
		resp, err := Call(stateDir, "t", Request{Cmd: cmd, Message: arg}, 10*time.Second)
		if err != nil {
			t.Fatalf("%s %s: %v", cmd, arg, err)
		}
		return resp
	}

	if st := d.Status(); st.Model != "fake/model" || st.Thinking != "medium" || st.SessionID != "fake-session-1" {
		t.Fatalf("status before: %+v", st)
	}
	if r := call("model", ""); !r.OK || !strings.Contains(asJSON(t, r.Data), "vendor/slashed") {
		t.Fatalf("model list: %+v", r)
	}
	if r := call("model", "shared"); r.OK || r.Code != 1 {
		t.Fatalf("ambiguous model must be a usage error: %+v", r)
	}
	if r := call("thinking", "high"); !r.OK || d.Status().Thinking != "high" {
		t.Fatalf("thinking high: %+v, status %q", r, d.Status().Thinking)
	}
	if r := call("model", "other/shared"); !r.OK || d.Status().Model != "other/shared" {
		t.Fatalf("model switch: %+v, status %q", r, d.Status().Model)
	}
	// the new model has no reasoning, so only "off" is left
	if r := call("thinking", "high"); r.OK || r.Code != 1 || !strings.Contains(r.Error, "off") {
		t.Fatalf("unsupported level must be refused with the supported ones: %+v", r)
	}
	if r := call("compact", "keep the plan"); !r.OK || strings.Contains(asJSON(t, r.Data), "long text") {
		t.Fatalf("compact: %+v", r)
	}
	if r := call("stats", ""); !r.OK {
		t.Fatalf("stats: %+v", r)
	}
	if r := call("new", ""); !r.OK || d.Status().SessionID != "fake-session-2" {
		t.Fatalf("new: %+v, session %q", r, d.Status().SessionID)
	}

	// A fresh session while a dialog is open would strand it.
	if _, err := d.Prompt(context.Background(), "run npm test", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "dialog", func() bool { return len(d.Status().Pending) == 1 })
	if r := call("new", ""); r.OK || r.Code != 2 {
		t.Fatalf("new while a dialog is pending must be refused: %+v", r)
	}
	if r := call("bash", "ls"); r.OK {
		t.Fatal("there must be no raw pass-through: pi's own bash command skips the gate")
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// pi can answer a prompt with no data; the CLI must still print that it was taken.
func TestAccepted(t *testing.T) {
	if got := accepted(rpc.Record{"type": "response"}); got["accepted"] != true || len(got) != 1 {
		t.Fatalf("no data: %v", got)
	}
	if got := accepted(rpc.Record{"data": map[string]any{"disposition": "started"}}); got["accepted"] != true || got["disposition"] != "started" {
		t.Fatalf("with data: %v", got)
	}
}
