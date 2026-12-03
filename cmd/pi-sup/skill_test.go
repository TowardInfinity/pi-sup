package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
}

func TestSkillInstallFreshAndRepeat(t *testing.T) {
	root := t.TempDir()
	if _, err := installSkill(root, false); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "skills", "pi-supervisor", "SKILL.md"))
	if err != nil || !strings.Contains(string(b), "name: pi-supervisor") {
		t.Fatalf("skill not installed: %v", err)
	}
	out, err := installSkill(root, false)
	if err != nil || !strings.HasPrefix(out[0], "up to date") {
		t.Fatalf("a second run must be a no-op: %v %v", out, err)
	}
}

func TestSkillInstallKeepsEditedFile(t *testing.T) {
	root := t.TempDir()
	cmd := filepath.Join(root, "commands", "pi.md")
	_ = os.MkdirAll(filepath.Dir(cmd), 0o755)
	_ = os.WriteFile(cmd, []byte("mine"), 0o644)
	if _, err := installSkill(root, false); err == nil {
		t.Fatal("an edited file must not be overwritten without --force")
	}
	// nothing at all is written when one target is refused
	if _, err := os.Stat(filepath.Join(root, "skills")); !os.IsNotExist(err) {
		t.Fatal("a refused install wrote some files anyway")
	}
	if _, err := installSkill(root, true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(cmd); string(b) == "mine" {
		t.Fatal("--force did not replace the file")
	}
}

// A dotfiles repo often owns skills/pi-supervisor through a link. The installer must not write
// into it, and --force must replace the link, never the files it points at.
func TestSkillInstallNeverWritesThroughALink(t *testing.T) {
	root, dotfiles := t.TempDir(), t.TempDir()
	theirs := filepath.Join(dotfiles, "SKILL.md")
	_ = os.WriteFile(theirs, []byte("dotfiles copy"), 0o644)
	_ = os.MkdirAll(filepath.Join(root, "skills"), 0o755)
	link := filepath.Join(root, "skills", "pi-supervisor")
	symlinkOrSkip(t, dotfiles, link)

	if _, err := installSkill(root, false); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("a linked skill dir must be refused: %v", err)
	}
	if _, err := installSkill(root, true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(theirs); string(b) != "dotfiles copy" {
		t.Fatal("--force wrote through the link into the other checkout")
	}
	if isLink(link) {
		t.Fatal("--force left the link in place")
	}
}

func TestSkillInstallRefusesLinkedSkillsDir(t *testing.T) {
	root, elsewhere := t.TempDir(), t.TempDir()
	symlinkOrSkip(t, elsewhere, filepath.Join(root, "skills"))
	if _, err := installSkill(root, true); err == nil {
		t.Fatal("a linked skills/ dir holds other skills; even --force must leave it alone")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatal("wrote into the linked skills dir")
	}
}

// The printed hook must paste into settings.json as valid JSON on each OS, and the Windows one
// must not lean on POSIX shell syntax that cmd.exe rejects.
func TestSessionStartHook(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		var v struct {
			SessionStart []struct {
				Hooks []struct{ Command string }
			}
		}
		if err := json.Unmarshal([]byte("{"+sessionStartHook(goos)+"}"), &v); err != nil {
			t.Fatalf("%s: not JSON: %v\n%s", goos, err, sessionStartHook(goos))
		}
		cmd := v.SessionStart[0].Hooks[0].Command
		if !strings.Contains(cmd, "pi-sup hook session-start") {
			t.Errorf("%s: %q does not run the hook", goos, cmd)
		}
		if goos == "windows" && strings.ContainsAny(cmd, "&|>") {
			t.Errorf("windows: %q uses POSIX shell syntax", cmd)
		}
	}
}
