package main

import "testing"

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
