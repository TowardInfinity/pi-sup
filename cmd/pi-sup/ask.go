package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/daemon"
	"github.com/TowardInfinity/pi-sup/internal/gate"
)

// exitDialog: pi stopped on a dialog only the supervisor can answer.
const exitDialog = 6

// askTimeout stays under Claude Code's 600-second cap on a foreground Bash call, so ask returns
// on its own rather than being killed; --resume picks the wait up again.
const askTimeout = 540

// cmdAsk is delegation in one call: start pi if it is not running, hand it the task, wait until
// it settles, and print its final reply as plain text. A dialog ends the call with exit 6 and
// the line to answer; after `pi-sup answer`, `ask --resume` waits again.
func cmdAsk(args []string) error {
	pos, f, err := parseArgs(args, []string{"name", "dir", "timeout"}, []string{"resume"})
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	resume := f.flag("resume")
	if resume == (len(pos) == 1) || len(pos) > 1 {
		return fail(exitUsage, "usage: pi-sup ask \"the whole task\" [--name NAME] [--dir DIR] [--timeout SECONDS], or pi-sup ask --resume [--name NAME]")
	}
	timeout, err := f.num("timeout", askTimeout)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if timeout < 1 {
		return fail(exitUsage, "--timeout must be at least 1 second")
	}
	name := f.str("name", "pi")
	if err := daemon.ValidName(name); err != nil {
		return fail(exitUsage, "--name %q: %v", name, err)
	}
	resumeHint := "pi-sup ask --resume"
	if name != "pi" {
		resumeHint += " --name " + name
	}

	st, err := askStatus(name)
	switch {
	case errors.Is(err, daemon.ErrNotRunning) && !resume:
		dir := f.str("dir", "")
		if dir == "" {
			dir, _ = os.Getwd()
		}
		cfg := daemon.Config{Name: name, Dir: dir, Bin: envOr("PI_SUP_BIN", "pi"), Gate: gate.ModeDenylist}
		started, serr := startDaemon(cfg)
		if serr != nil {
			return serr
		}
		fmt.Fprintf(os.Stderr, "pi-sup: started %s in %s (stop it with pi-sup stop --name %s)\n", name, started["dir"], name)
	case errors.Is(err, daemon.ErrNotRunning):
		return callFail(err)
	case err != nil:
		return err
	case f.vals["dir"] != "" && !sameDir(f.vals["dir"], st.Dir):
		return fail(exitUsage, "%q already runs pi in %s; pass --name for a second worker in %s", name, st.Dir, f.vals["dir"])
	case len(st.Pending) > 0:
		return askDialog(name, st.Pending[0], resumeHint)
	case !resume && st.State == "working":
		return fail(exitNothing, "%q is still on another task; wait for it with %s, or pi-sup steer", name, resumeHint)
	}

	if !resume {
		resp, perr := daemon.Call(stateDir(), name, daemon.Request{Cmd: "prompt", Message: pos[0]}, 90*time.Second)
		if perr != nil {
			return callFail(perr)
		}
		if !resp.OK {
			return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
		}
	}

	resp, err := daemon.Call(stateDir(), name, daemon.Request{
		Cmd: "wait", Until: "settled", TimeoutMS: timeout * 1000,
	}, time.Duration(timeout+30)*time.Second)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	if st, err = decodeStatus(resp.Data); err != nil {
		return fail(exitUsage, "%v", err)
	}
	switch {
	case len(st.Pending) > 0:
		return askDialog(name, st.Pending[0], resumeHint)
	case st.State == "exited":
		return fail(5, "pi exited; see pi-sup log --name %s", name)
	case st.TimedOut:
		return fail(exitNothing, "pi is still working after %ds; keep waiting with %s", timeout, resumeHint)
	}

	last, err := daemon.Call(stateDir(), name, daemon.Request{Cmd: "last"}, 15*time.Second)
	if err != nil {
		return callFail(err)
	}
	if !last.OK {
		return fail(codeOr(last.Code, exitNothing), "%s", last.Error)
	}
	reply, _ := last.Data.(map[string]any)
	if current, _ := reply["current"].(bool); !current {
		return fail(exitNothing, "pi settled without replying to this task (an error, an abort or a stop); see pi-sup log -n 20 --name %s", name)
	}
	text, _ := reply["text"].(string)
	fmt.Println(strings.TrimSpace(text))
	return nil
}

func askStatus(name string) (daemon.Status, error) {
	resp, err := daemon.Call(stateDir(), name, daemon.Request{Cmd: "status"}, 5*time.Second)
	if errors.Is(err, daemon.ErrNotRunning) {
		return daemon.Status{}, err
	}
	if err != nil {
		return daemon.Status{}, callFail(err)
	}
	if !resp.OK {
		return daemon.Status{}, fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	st, err := decodeStatus(resp.Data)
	if err != nil {
		return st, fail(exitUsage, "%v", err)
	}
	return st, nil
}

// askDialog prints the dialog as watch would, with the two commands that answer it and go on.
func askDialog(name string, dg daemon.Dialog, resumeHint string) error {
	fmt.Println(watchEventLine(watchEvent{Name: name, Event: "dialog", Dialog: &dg}, time.Now()))
	// The line above is cut to 300 characters on one line; the command must be read whole.
	if _, command := gate.CommandOf(dg.Title, dg.Options); command != "" && oneLineCut(command) != command {
		fmt.Printf("full command:\n%s\n", command)
	}
	nameFlag := ""
	if name != "pi" {
		nameFlag = " --name " + name
	}
	fmt.Printf("answer with pi-sup answer %s once|deny%s, then %s\n", dg.ID, nameFlag, resumeHint)
	return &cliError{code: exitDialog}
}

func sameDir(a, b string) bool {
	a, _ = filepath.Abs(a)
	return filepath.Clean(a) == filepath.Clean(b)
}
