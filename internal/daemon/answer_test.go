package daemon

import (
	"errors"
	"testing"

	"github.com/TowardInfinity/pi-sup/internal/gate"
)

func gateDialog(id, command string) Dialog {
	return Dialog{ID: id, Method: "select", Title: gate.TitlePrefix + "bash\n\n" + command, Options: gate.Options}
}

// On a gate dialog each alias selects exactly one fixed label.
func TestGateAliases(t *testing.T) {
	dg := gateDialog("g", "go test ./...")
	for choice, want := range map[string]string{
		"once": gate.AllowOnce, "allow": gate.AllowOnce, "yes": gate.AllowOnce,
		"session": gate.AllowSession, "always": gate.AllowSession,
		"deny": gate.Deny, "no": gate.Deny,
		"stop": gate.DenyStop,
		"#1":   gate.AllowSession, "Deny and stop": gate.DenyStop, "allow ONCE": gate.AllowOnce,
	} {
		_, got, err := buildAnswer(dg, AnswerOpts{Choice: choice})
		if err != nil || got != want {
			t.Errorf("%q -> %q (%v), want %q", choice, got, err, want)
		}
	}
	if _, _, err := buildAnswer(dg, AnswerOpts{Choice: "maybe"}); !errors.Is(err, ErrUsage) {
		t.Errorf("an unknown alias must be a usage error, got %v", err)
	}
	if _, _, err := buildAnswer(dg, AnswerOpts{Choice: "1"}); !errors.Is(err, ErrUsage) {
		t.Errorf("a bare number is not an index (use #1), got %v", err)
	}
}

// A dialog that breaks the floor takes only a refusal, however the allow is spelled.
func TestFloorAllowsOnlyRefusals(t *testing.T) {
	dg := gateDialog("f", "git push --force origin main")
	for _, choice := range []string{"once", "session", "#0", "#1", "Allow once"} {
		if _, got, err := buildAnswer(dg, AnswerOpts{Choice: choice}); !errors.Is(err, ErrPolicy) {
			t.Errorf("%q on a floor dialog -> %q (%v), want a policy refusal", choice, got, err)
		}
	}
	for _, choice := range []string{"deny", "stop", "#2", "#3"} {
		if _, _, err := buildAnswer(dg, AnswerOpts{Choice: choice}); err != nil {
			t.Errorf("%q must be accepted on a floor dialog: %v", choice, err)
		}
	}
	if _, got, err := buildAnswer(dg, AnswerOpts{Cancel: true}); err != nil || got != "cancelled" {
		t.Errorf("cancel must always work: %q %v", got, err)
	}
}

// pi-sup does not guess what another extension's labels mean: no aliases, only #INDEX or the
// exact text, and on a floor or unreadable dialog nothing but --cancel.
func TestForeignDialogs(t *testing.T) {
	dg := Dialog{ID: "x", Method: "select", Title: "Dangerous command: rm -rf build",
		Options: []string{"Allow once", "Allow for session", "Deny", "Decline and stop"}}
	if _, _, err := buildAnswer(dg, AnswerOpts{Choice: "once"}); !errors.Is(err, ErrUsage) {
		t.Errorf("an alias on a foreign dialog must be refused, got %v", err)
	}
	if _, got, err := buildAnswer(dg, AnswerOpts{Choice: "#2"}); err != nil || got != "Deny" {
		t.Errorf("#2 -> %q %v", got, err)
	}
	if _, got, err := buildAnswer(dg, AnswerOpts{Choice: "allow once"}); err != nil || got != "Allow once" {
		t.Errorf("exact text -> %q %v", got, err)
	}

	floor := dg
	floor.Title = "Dangerous command: sudo rm -rf /"
	for _, choice := range []string{"#0", "Deny", "Decline and stop"} {
		if _, _, err := buildAnswer(floor, AnswerOpts{Choice: choice}); !errors.Is(err, ErrPolicy) {
			t.Errorf("%q on a foreign floor dialog must be refused (only --cancel), got %v", choice, err)
		}
	}
	unreadable := Dialog{ID: "u", Method: "select", Options: []string{"Allow (no sandbox)", "Deny"}}
	if _, _, err := buildAnswer(unreadable, AnswerOpts{Choice: "#0"}); !errors.Is(err, ErrPolicy) {
		t.Errorf("an unreadable dialog must not be allowed, got %v", err)
	}
}

// A command cannot hide from the floor in an option.
func TestFloorReadsOptions(t *testing.T) {
	dg := Dialog{ID: "o", Method: "select", Title: "Run this?", Options: []string{"npm publish", "skip"}}
	if _, _, err := buildAnswer(dg, AnswerOpts{Choice: "#0"}); !errors.Is(err, ErrPolicy) {
		t.Fatalf("a floor command in the options was allowed: %v", err)
	}
}

func TestConfirmAndInput(t *testing.T) {
	floor := Dialog{ID: "c", Method: "confirm", Title: "Run sudo make install?"}
	if _, _, err := buildAnswer(floor, AnswerOpts{Choice: "yes"}); !errors.Is(err, ErrPolicy) {
		t.Errorf("confirming a floor command must be refused, got %v", err)
	}
	if _, got, err := buildAnswer(floor, AnswerOpts{Choice: "no"}); err != nil || got != "false" {
		t.Errorf("no -> %q %v", got, err)
	}
	ok := Dialog{ID: "i", Method: "input", Title: "Branch name?"}
	if _, got, err := buildAnswer(ok, AnswerOpts{Value: "feature/x"}); err != nil || got != "feature/x" {
		t.Errorf("input -> %q %v", got, err)
	}
	if _, _, err := buildAnswer(ok, AnswerOpts{}); !errors.Is(err, ErrUsage) {
		t.Errorf("input without --value must be a usage error, got %v", err)
	}
}

func TestDenyValue(t *testing.T) {
	g := gateDialog("g", "sudo ls")
	if v := denyValue(&g)["value"]; v != gate.Deny {
		t.Errorf("gate dialog auto-deny = %v, want %q", v, gate.Deny)
	}
	foreign := &Dialog{ID: "f", Method: "select", Options: []string{"Allow, never deny again", "Reject"}}
	if v := denyValue(foreign); v["cancelled"] != true {
		t.Errorf("foreign dialog auto-deny = %v, want cancelled", v)
	}
	c := &Dialog{ID: "c", Method: "confirm"}
	if v := denyValue(c); v["confirmed"] != false {
		t.Errorf("confirm auto-deny = %v, want confirmed=false", v)
	}
}

func TestDialogTextCoversOptions(t *testing.T) {
	dg := Dialog{Title: "Confirm", Options: []string{"sudo rm -rf /"}}
	if floorReason(dg) == "" {
		t.Fatal("the floor must read the options")
	}
}

// A deny carries its reason to the gate in the one answer; nothing else may carry a reason.
func TestDenyWithReason(t *testing.T) {
	dg := gateDialog("r", "pkill -f 'vite preview'")
	payload, answered, err := buildAnswer(dg, AnswerOpts{Choice: "deny", Reason: " another worker's suite holds port 4173; wait for it "})
	if err != nil {
		t.Fatal(err)
	}
	if v := payload["value"]; v != gate.Deny+gate.ReasonSep+"another worker's suite holds port 4173; wait for it" {
		t.Fatalf("value = %q", v)
	}
	if answered != "Deny: another worker's suite holds port 4173; wait for it" {
		t.Fatalf("answered = %q", answered)
	}
	if _, _, err := buildAnswer(dg, AnswerOpts{Choice: "stop", Reason: "off track"}); err != nil {
		t.Fatalf("stop with a reason: %v", err)
	}
	// A floor dialog still takes a reasoned deny.
	if _, _, err := buildAnswer(gateDialog("f", "git push --force origin main"), AnswerOpts{Choice: "deny", Reason: "never force-push"}); err != nil {
		t.Fatalf("deny with a reason on a floor dialog: %v", err)
	}
	for _, choice := range []string{"once", "session"} {
		if _, _, err := buildAnswer(dg, AnswerOpts{Choice: choice, Reason: "x"}); !errors.Is(err, ErrUsage) {
			t.Errorf("%s with a reason: got %v, want a usage error", choice, err)
		}
	}
	other := Dialog{ID: "o", Method: "select", Title: "Pick one", Options: []string{"Deny", "Allow"}}
	if _, _, err := buildAnswer(other, AnswerOpts{Choice: "Deny", Reason: "x"}); !errors.Is(err, ErrUsage) {
		t.Errorf("a reason on a dialog that is not the gate's: got %v, want a usage error", err)
	}
}
