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

func TestRefusalShaped(t *testing.T) {
	for _, s := range []string{"Deny", "Decline and stop", "No", "Block", "Reject", "No thanks", "Skip"} {
		if !refusalShaped(s) {
			t.Errorf("%q should read as a refusal", s)
		}
	}
	// Every one of these contains the letters "no" or "block" somewhere and was once
	// mistaken for a refusal, which is how `deny` could select an allow.
	for _, s := range []string{"Allow once", "Allow now", "Yes", "Run it", "Approve", "Notebook",
		"Don't ask again", "Allow for session"} {
		if refusalShaped(s) {
			t.Errorf("%q must not read as a refusal", s)
		}
	}
}

// A refusal alias must never return an allow, whatever the dialog's wording.
func TestDenyNeverSelectsAnAllow(t *testing.T) {
	cases := [][]string{
		{"Allow now", "Skip"},
		{"Allow now"},
		{"Yes", "Run it", "No thanks"},
		{"Allow once", "Allow for session", "Decline"},
		{"Yes, and don't ask again", "Deny"},
	}
	for _, opts := range cases {
		got, err := resolveOption(opts, "deny")
		if err != nil {
			continue // no refusal available: an error is the correct outcome
		}
		if !refusalShaped(got) {
			t.Fatalf("deny on %v selected %q, which is not a refusal", opts, got)
		}
	}
	if _, err := resolveOption([]string{"Allow now"}, "deny"); err == nil {
		t.Fatal("deny with no refusal option must error, not pick an allow")
	}
}

// "once" must never escalate to a session-scoped grant.
func TestOnceNeverEscalates(t *testing.T) {
	if _, err := resolveOption([]string{"Allow for session", "Deny"}, "once"); err == nil {
		t.Fatal("once must error when the only allow is session-scoped")
	}
	if got, err := resolveOption([]string{"Allow once", "Allow for session", "Deny"}, "once"); err != nil || got != "Allow once" {
		t.Fatalf("once -> %q (%v)", got, err)
	}
	if got, err := resolveOption([]string{"Allow for session", "Deny"}, "session"); err != nil || got != "Allow for session" {
		t.Fatalf("session -> %q (%v)", got, err)
	}
	// A knowingly-risky option is not chosen by an alias.
	if _, err := resolveOption([]string{"Run anyway (not recommended)", "Deny"}, "once"); err == nil {
		t.Fatal("an elevated option must not be chosen by a bare once")
	}
	if got, err := resolveOption([]string{"Run anyway (not recommended)", "Deny"}, "#0"); err != nil || got != "Run anyway (not recommended)" {
		t.Fatalf("an explicit index must still work: %q (%v)", got, err)
	}
}

// On a denylisted dialog the only accepted answer is a refusal-shaped option.
func TestDenyPathOnDenylistedDialog(t *testing.T) {
	dg := Dialog{ID: "d9", Method: "select",
		Title:   "Dangerous command: sudo rm -rf /",
		Options: []string{"Allow now", "Run anyway (not recommended)", "Skip"}}
	payload, answered, err := buildAnswer(dg, AnswerOpts{Choice: "deny"})
	if err != nil {
		t.Fatalf("deny must work here: %v", err)
	}
	if answered != "Skip" || payload["value"] != "Skip" {
		t.Fatalf("deny on a denylisted dialog answered %q", answered)
	}
	if _, _, err := buildAnswer(dg, AnswerOpts{Choice: "once"}); err == nil {
		t.Fatal("once on a denylisted dialog must be refused")
	}
}

func TestDialogTextCoversOptions(t *testing.T) {
	dg := Dialog{Title: "Confirm", Options: []string{"sudo rm -rf /"}}
	if !strings.Contains(dialogText(dg), "sudo") {
		t.Fatal("dialogText must include options")
	}
}

// An allow option that happens to contain a refusal word ("no", "never", "skip", "stop") is
// still an allow. Treating it as a refusal let it through the deny-only gate on a denylisted
// dialog, and let the deny alias select it.
func TestAllowWithRefusalWordIsNotARefusal(t *testing.T) {
	for _, s := range []string{"Allow (no sandbox)", "Yes, never ask again", "Allow and skip future prompts",
		"Run anyway, stop asking", "Allow, no more prompts", "Always allow"} {
		if refusalShaped(s) {
			t.Errorf("%q must not read as a refusal", s)
		}
	}
	if got, err := resolveOption([]string{"Allow, no more prompts", "Skip"}, "deny"); err != nil || got != "Skip" {
		t.Fatalf("deny picked %q (%v), want Skip", got, err)
	}
}

func TestDenylistGateRejectsAllowWithRefusalWord(t *testing.T) {
	dg := Dialog{ID: "g", Method: "select", Title: "Dangerous command: sudo rm -rf /",
		Options: []string{"Allow (no sandbox)", "Allow for session", "Deny"}}
	if _, ans, err := buildAnswer(dg, AnswerOpts{Choice: "#0"}); err == nil {
		t.Fatalf("denylisted dialog accepted %q", ans)
	}
	unreadable := Dialog{ID: "u", Method: "select", Options: []string{"Allow (no sandbox)", "Deny"}}
	if _, ans, err := buildAnswer(unreadable, AnswerOpts{Choice: "#0"}); err == nil {
		t.Fatalf("unreadable dialog accepted %q", ans)
	}
}

// Auto-deny must pick a real refusal, not the first option containing the letters "deny".
func TestDenyValuePicksARefusal(t *testing.T) {
	dg := &Dialog{ID: "v", Method: "select", Options: []string{"Allow, never deny again", "Reject"}}
	if got := denyValue(dg)["value"]; got != "Reject" {
		t.Fatalf("denyValue chose %v, want Reject", got)
	}
}
