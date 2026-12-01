package daemon

import (
	"strings"
	"testing"
)

// The answer path is the reason this tool exists: these cases pin down "deny by default".
func TestBuildAnswerSafety(t *testing.T) {
	dangerous := Dialog{
		ID:      "d1",
		Method:  "select",
		Title:   "Dangerous command: destructive file removal\n\n    sudo rm -rf /",
		Options: []string{"Yes", "Run it", "No thanks"}, // none of these say "allow"
	}
	if _, _, err := buildAnswer(dangerous, AnswerOpts{Choice: "yes"}); err == nil {
		t.Fatal("a denylisted dialog must not be allowed by an option that does not say allow")
	}
	if _, _, err := buildAnswer(dangerous, AnswerOpts{Choice: "#0"}); err == nil {
		t.Fatal("a denylisted dialog must not be allowed by index either")
	}
	if _, _, err := buildAnswer(dangerous, AnswerOpts{Choice: "no"}); err != nil {
		t.Fatalf("denying a denylisted dialog must work: %v", err)
	}
	if _, _, err := buildAnswer(dangerous, AnswerOpts{Cancel: true}); err != nil {
		t.Fatalf("cancel must always be allowed: %v", err)
	}

	// A dialog with no readable text is never an allow, whatever the option says.
	blank := Dialog{ID: "d2", Method: "select", Options: []string{"Allow", "Deny"}}
	if _, _, err := buildAnswer(blank, AnswerOpts{Choice: "allow"}); err == nil {
		t.Fatal("an unreadable dialog must not be allowed")
	}

	// A harmless dialog allows normally.
	safe := Dialog{ID: "d3", Method: "select", Title: "Dangerous command: build dir removal",
		Options: []string{"Allow once", "Allow for session", "Deny", "Decline and stop"}}
	payload, answered, err := buildAnswer(safe, AnswerOpts{Choice: "once"})
	if err != nil {
		t.Fatalf("allow of a harmless dialog: %v", err)
	}
	if answered != "Allow once" {
		t.Fatalf("once resolved to %q", answered)
	}
	if payload["value"] != "Allow once" {
		t.Fatalf("payload = %v", payload)
	}

	// confirm: no text means no.
	if _, _, err := buildAnswer(Dialog{ID: "d4", Method: "confirm"}, AnswerOpts{Choice: "yes"}); err == nil {
		t.Fatal("an unreadable confirm must not be confirmable")
	}
	// input: requires a value, and refuses to type into a denylisted dialog.
	if _, _, err := buildAnswer(Dialog{ID: "d5", Method: "input", Title: "Path?"}, AnswerOpts{}); err == nil {
		t.Fatal("input without a value must fail")
	}
	if _, _, err := buildAnswer(Dialog{ID: "d6", Method: "input", Title: "Dangerous: sudo rm -rf /"}, AnswerOpts{Value: "ok"}); err == nil {
		t.Fatal("input into a denylisted dialog must fail")
	}
}

// "once" must never resolve to a larger grant.
func TestResolveOptionSpecificity(t *testing.T) {
	opts := []string{"Allow for session", "Allow once", "Deny", "Decline and stop"}
	got, err := resolveOption(opts, "once")
	if err != nil || got != "Allow once" {
		t.Fatalf("once -> %q (%v), want Allow once", got, err)
	}
	got, err = resolveOption(opts, "session")
	if err != nil || got != "Allow for session" {
		t.Fatalf("session -> %q (%v)", got, err)
	}
	got, err = resolveOption(opts, "stop")
	if err != nil || got != "Decline and stop" {
		t.Fatalf("stop -> %q (%v)", got, err)
	}
	if _, err := resolveOption([]string{"Allow once", "Allow once more"}, "once"); err == nil {
		t.Fatal("an ambiguous choice must be refused, not guessed")
	}
	if got, err := resolveOption(opts, "#1"); err != nil || got != "Allow once" {
		t.Fatalf("#1 -> %q (%v)", got, err)
	}
}

func TestDenyShaped(t *testing.T) {
	for _, s := range []string{"Deny", "Decline and stop", "No", "Block", "Reject"} {
		if !denyShaped(s) {
			t.Errorf("%q should read as a refusal", s)
		}
	}
	for _, s := range []string{"Allow once", "Yes", "Run it", "Approve"} {
		if denyShaped(s) {
			t.Errorf("%q should not read as a refusal", s)
		}
	}
}

func TestDialogTextCoversOptions(t *testing.T) {
	dg := Dialog{Title: "Confirm", Options: []string{"sudo rm -rf /"}}
	if !strings.Contains(dialogText(dg), "sudo") {
		t.Fatal("dialogText must include options")
	}
}
