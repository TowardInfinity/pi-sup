package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	pisup "github.com/TowardInfinity/pi-sup"
)

// skillFiles maps each embedded file to where Claude Code looks for it, relative to its config dir.
var skillFiles = []struct{ src, dst string }{
	{pisup.SkillPath, filepath.Join("skills", "pi-supervisor", "SKILL.md")},
	{pisup.ReferencePath, filepath.Join("skills", "pi-supervisor", "reference.md")},
	{pisup.CommandPath, filepath.Join("commands", "pi.md")},
}

func cmdGuide(args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, "usage: pi-sup guide")
	}
	return printEmbedded(pisup.GuidePath)
}

func cmdSkill(args []string) error {
	pos, f, err := parseArgs(args, []string{"dir"}, []string{"force"})
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	switch {
	case len(pos) == 1 && pos[0] == "print":
		return printEmbedded(pisup.SkillPath)
	case len(pos) == 1 && pos[0] == "install":
	default:
		return fail(exitUsage, "usage: pi-sup skill install [--dir CLAUDE_DIR] [--force] | pi-sup skill print")
	}
	root := f.str("dir", os.Getenv("CLAUDE_CONFIG_DIR"))
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fail(exitUsage, "no home directory; pass --dir")
		}
		root = filepath.Join(home, ".claude")
	}
	written, err := installSkill(root, f.flag("force"))
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	for _, line := range written {
		fmt.Println(line)
	}
	if b, err := os.ReadFile(filepath.Join(root, "settings.json")); err == nil && !bytes.Contains(b, []byte("pi-sup hook session-start")) {
		fmt.Fprintln(os.Stderr, "pi-sup: tip: add the SessionStart hook so a restarted supervisor is told its workers are live\n"+
			"(merge it into an existing SessionStart list rather than replacing it):\n"+sessionStartHook(runtime.GOOS))
	}
	return nil
}

// sessionStartHook is the settings.json entry for `pi-sup hook session-start`. pi-sup prints it
// rather than writing it: settings.json is the owner's file, often a link into a dotfiles repo.
// The POSIX form fails under cmd.exe, so Windows gets one that hands the check to Windows
// PowerShell, which every Windows 10 and 11 machine has and any shell can start. The timeout
// leaves room for a slow process start: two of them took over 6 s on a scanned Windows machine.
func sessionStartHook(goos string) string {
	command := `command -v pi-sup >/dev/null && pi-sup hook session-start || true`
	if goos == "windows" {
		command = `powershell -NoProfile -Command \"if (Get-Command pi-sup -ErrorAction SilentlyContinue) { pi-sup hook session-start }\"`
	}
	return `  "SessionStart": [{"hooks": [{"type": "command", "timeout": 15,
    "command": "` + command + `"}]}]`
}

func printEmbedded(name string) error {
	b, err := pisup.Files.ReadFile(name)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(b)
	return err
}

// installSkill copies the embedded skill and command under root. It checks every target before
// it writes any, and it never writes through a symlink: a link here usually points into another
// checkout (a dotfiles repo), and writing through it would change that repo. --force replaces a
// link to the skill dir or to a file with a real one, never the link's target. A linked skills/
// or commands/ dir holds more than pi-sup's files, so even --force leaves it alone.
func installSkill(root string, force bool) ([]string, error) {
	type job struct {
		dst      string
		data     []byte
		unlink   string // a symlink to remove first (only with --force)
		upToDate bool
	}
	var jobs []job
	for _, f := range skillFiles {
		data, err := pisup.Files.ReadFile(f.src)
		if err != nil {
			return nil, err
		}
		j := job{dst: filepath.Join(root, f.dst), data: data}
		// Walk down from root: skills/ (or commands/), then skills/pi-supervisor/, then the file.
		parts := strings.Split(f.dst, string(filepath.Separator))
		p := root
		for i, part := range parts {
			p = filepath.Join(p, part)
			if !isLink(p) {
				continue
			}
			if i == 0 {
				return nil, fmt.Errorf("%s is a symlink to %s; pi-sup will not write into it. Use --dir for another config dir", p, readLink(p))
			}
			if !force {
				return nil, fmt.Errorf("%s is a symlink to %s (another checkout owns it); move it aside, or pass --force to replace the link (its target is left alone)", p, readLink(p))
			}
			j.unlink = p
			break
		}
		if j.unlink == "" {
			old, err := os.ReadFile(j.dst)
			switch {
			case err == nil && bytes.Equal(old, data):
				j.upToDate = true
			case err == nil && !force:
				return nil, fmt.Errorf("%s exists and differs from this version's copy; move it aside or pass --force", j.dst)
			case err != nil && !errors.Is(err, fs.ErrNotExist):
				return nil, err
			}
		}
		jobs = append(jobs, j)
	}

	var out []string
	for _, j := range jobs {
		if j.upToDate {
			out = append(out, "up to date "+j.dst)
			continue
		}
		if j.unlink != "" && isLink(j.unlink) { // two files in one linked dir: the first removed it
			if err := os.Remove(j.unlink); err != nil {
				return out, err
			}
			out = append(out, "removed link "+j.unlink)
		}
		if err := os.MkdirAll(filepath.Dir(j.dst), 0o755); err != nil {
			return out, err
		}
		if err := os.WriteFile(j.dst, j.data, 0o644); err != nil {
			return out, err
		}
		out = append(out, "installed "+j.dst)
	}
	return out, nil
}

func isLink(p string) bool {
	fi, err := os.Lstat(p)
	// A Windows junction is a reparse point that Lstat reports as irregular, not as a symlink;
	// writing through it changes another tree just the same.
	return err == nil && fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0
}

func readLink(p string) string {
	t, err := os.Readlink(p)
	if err != nil {
		return "?"
	}
	return t
}
