package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseArgsFlagsAnywhere(t *testing.T) {
	pos, f, err := parseArgs([]string{"do the thing", "--behavior", "followUp", "--name", "other"}, []string{"behavior", "name"}, nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(pos) != 1 || pos[0] != "do the thing" {
		t.Fatalf("positionals = %v", pos)
	}
	if f.str("behavior", "") != "followUp" || f.str("name", "") != "other" {
		t.Fatalf("flags = %+v", f)
	}
}

func TestParseArgsEqualsForm(t *testing.T) {
	_, f, err := parseArgs([]string{"--name=alpha", "x"}, []string{"name"}, nil)
	if err != nil || f.str("name", "") != "alpha" {
		t.Fatalf("name = %q, err %v", f.str("name", ""), err)
	}
}

func TestParseArgsBooleanFlag(t *testing.T) {
	pos, f, err := parseArgs([]string{"dlg-1", "--cancel"}, []string{"name"}, []string{"cancel"})
	if err != nil || !f.flag("cancel") || len(pos) != 1 {
		t.Fatalf("pos=%v cancel=%v err=%v", pos, f.flag("cancel"), err)
	}
}

func TestParseArgsUnknownFlag(t *testing.T) {
	if _, _, err := parseArgs([]string{"--nope", "x"}, []string{"name"}, nil); err == nil {
		t.Fatal("an unknown flag must be an error, not silently dropped")
	}
}

func TestParseArgsDoubleDash(t *testing.T) {
	pos, _, err := parseArgs([]string{"--name", "a", "--", "--looks-like-a-flag"}, []string{"name"}, nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(pos) != 1 || pos[0] != "--looks-like-a-flag" {
		t.Fatalf("positionals = %v", pos)
	}
}

// Each command must reach its own parser. `dialogs` used to go to the generic caller, which
// rejected --all; `stop` never waited for the daemon. Both surfaced only when the binary was run.
func TestDispatchReachesEachCommand(t *testing.T) {
	t.Setenv("PI_SUP_STATE", t.TempDir())
	for _, tc := range []struct {
		cmd  string
		args []string
	}{
		{"dialogs", []string{"--all"}},
		{"stop", []string{"--timeout", "1"}},
		{"model", []string{"fake/model"}},
		{"thinking", nil},
		{"compact", []string{"keep the plan"}},
		{"new", nil},
		{"stats", []string{"--name", "x"}},
		{"ask", []string{"--resume", "--name", "x"}},
	} {
		err := run(tc.cmd, tc.args)
		var ce *cliError
		// Reaching the command's own parser and then failing to find a daemon is the pass:
		// the generic caller would have rejected the flag with exitUsage instead.
		if !errors.As(err, &ce) || ce.code != exitNoDaemon {
			t.Fatalf("%s %v: got %v, want exit %d", tc.cmd, tc.args, err, exitNoDaemon)
		}
	}
}

func TestControlArguments(t *testing.T) {
	t.Setenv("PI_SUP_STATE", t.TempDir())
	for _, args := range [][]string{{"model", "a", "b"}, {"new", "x"}, {"stats", "x"}} {
		var ce *cliError
		if err := run(args[0], args[1:]); !errors.As(err, &ce) || ce.code != exitUsage {
			t.Errorf("%v: got %v, want a usage error", args, err)
		}
	}
}

func TestListAndWaitAnyWithNoSessions(t *testing.T) {
	t.Setenv("PI_SUP_STATE", t.TempDir())
	if err := run("list", nil); err != nil {
		t.Fatalf("list with no sessions: %v", err)
	}
	var ce *cliError
	if err := run("wait", []string{"--script", "--any"}); !errors.As(err, &ce) || ce.code != exitNothing {
		t.Fatalf("wait --any with no sessions: got %v, want exit %d", err, exitNothing)
	}
	for _, args := range [][]string{{"--all", "--name", "x"}, {"--all", "../x"}, {"--all", "--interval", "0"}, {"--name", "x", "--stale", "5"}, {"--name", "x", "--exec", "true"}, {"-n", "3", "--interval", "2"}, {"--name", "x", "a"}} {
		if err := run("watch", args); !errors.As(err, &ce) || ce.code != exitUsage {
			t.Errorf("watch %v: got %v, want a usage error", args, err)
		}
	}
	// Without --script, wait refuses before it looks for a session: supervisors run watch.
	for _, args := range [][]string{{"--script", "x"}, {"--script", "--any", "--name", "x"}, {"--script", "--any", "../x"}, {}, {"--any"}, {"--until", "dialog", "--timeout", "60"}} {
		if err := run("wait", args); !errors.As(err, &ce) || ce.code != exitUsage {
			t.Errorf("wait %v: got %v, want a usage error", args, err)
		}
	}
}

func TestGateWritesTheExtension(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_SUP_STATE", dir)
	for range 2 { // a second run rewrites the same file
		if err := run("gate", nil); err != nil {
			t.Fatalf("gate: %v", err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "pi-sup-gate.ts"))
	if err != nil || !strings.Contains(string(b), "pi-sup gate: ") {
		t.Fatalf("gate file: %v", err)
	}
	var ce *cliError
	if err := run("gate", []string{"x"}); !errors.As(err, &ce) || ce.code != exitUsage {
		t.Fatalf("gate x: got %v, want a usage error", err)
	}
}

func TestDispatchUnknownCommand(t *testing.T) {
	err := run("nope", nil)
	var ce *cliError
	if !errors.As(err, &ce) || ce.code != exitUsage {
		t.Fatalf("unknown command: got %v, want exit %d", err, exitUsage)
	}
}
