package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/TowardInfinity/pi-sup/internal/daemon"
)

// cmdHook answers an agent harness's lifecycle hook. `hook session-start` reads Claude Code's
// SessionStart payload on stdin and prints context for the session when pi workers run under
// its folder: the reminder that a restarted or compacted supervisor otherwise forgets. It prints
// nothing when there is nothing to say, and it never fails, so it cannot break a session start.
func cmdHook(args []string) error {
	if len(args) != 1 || args[0] != "session-start" {
		return fail(exitUsage, "usage: pi-sup hook session-start   (reads the hook's JSON on stdin)")
	}
	var payload struct {
		Cwd string `json:"cwd"`
	}
	raw, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	_ = json.Unmarshal(raw, &payload)
	if payload.Cwd == "" {
		payload.Cwd, _ = os.Getwd()
	}
	sessions, _ := daemon.Sessions(stateDir())
	if text := sessionStartContext(payload.Cwd, sessions, pidAlive); text != "" {
		fmt.Println(text)
	}
	return nil
}

// sessionStartContext names the live workers under cwd, or inside whose dir cwd is. Workers in
// other folders belong to some other supervisor: telling this session about them would make it a
// second one answering the same dialogs.
// Liveness is pi's pid: a crash leftover whose pid was reused shows as live, which costs one
// needless reminder and nothing else.
func sessionStartContext(cwd string, sessions []daemon.Session, alive func(int) bool) string {
	var lines []string
	for _, s := range sessions {
		if s.PID <= 0 || !alive(s.PID) || !related(cwd, s.Dir) {
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s in %s", s.Name, s.Dir))
	}
	if len(lines) == 0 {
		return ""
	}
	return "pi workers supervised with pi-sup are running under this folder:\n" + strings.Join(lines, "\n") +
		"\nIf this session supervises them: `pi-sup list` shows their state; `pi-sup ask --resume --name NAME`" +
		" waits for the reply to a task already sent, and `pi-sup ask --name NAME \"TASK\"` sends the next." +
		" With several busy at once and no `pi-sup watch` stream running, start one in the Monitor tool; do not" +
		" loop `pi-sup wait`."
}

// related reports whether one of the two folders contains the other, as written or with
// symlinks resolved: resolving fails for a folder that no longer exists, so either can match.
func related(cwd, dir string) bool {
	if cwd == "" || dir == "" {
		return false
	}
	resolve := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	nested := func(a, b string) bool { return within(a, b) || within(b, a) }
	return nested(filepath.Clean(cwd), filepath.Clean(dir)) || nested(resolve(cwd), resolve(dir))
}

func within(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
