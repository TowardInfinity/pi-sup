// Command pi-sup supervises a pi coding agent over pi's own RPC protocol.
//
//	pi-sup ask    "do this task" [--name N] [--dir D] [--timeout 540]
//	pi-sup start  [--dir D] [--name N] [--idle-min 5] [--nudge "text"] [-- pi args...]
//	pi-sup status [--name N]
//	pi-sup wait   --script [--until settled|idle|dialog] [--timeout 300]
//	pi-sup prompt "do the next task" [--behavior steer|followUp]
//	pi-sup steer  "stop and do this instead"
//	pi-sup abort
//	pi-sup dialogs
//	pi-sup answer <id> [once|session|deny|stop|yes|no|#index|exact option] [--value TEXT] [--cancel]
//	pi-sup last
//	pi-sup log [-n 50]
//	pi-sup stop
//
// Everything prints JSON on stdout so a supervising agent can read it without parsing prose.
// Exit codes: 0 ok, 1 usage/protocol error, 2 nothing to do or pi refused, 3 no daemon,
// 4 refused by policy or token, 5 pi died mid-request, 6 ask stopped on a dialog.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/daemon"
	"github.com/TowardInfinity/pi-sup/internal/gate"
)

// version is stamped by the Makefile.
var version = "dev"

const usage = `pi-sup - supervise a pi coding agent over RPC

  pi-sup ask    <task> [--name NAME] [--dir DIR] [--timeout SECONDS]
                                   delegate in one call: start pi if needed, send the task, wait
                                   (default 540s), print pi's final reply. A dialog prints its line
                                   and exits 6: pi-sup answer it, then pi-sup ask --resume
  pi-sup ask    --resume [--name NAME] [--timeout SECONDS]   keep waiting for the same task
  pi-sup start  [--dir DIR] [--name NAME] [--idle-min MIN] [--nudge TEXT] [--no-auto-deny] [--no-gate]
                [--gate denylist|ask-all] [--deny REGEX]... [-- pi args...]
                                   denylist (default): a command runs without a dialog unless a part
                                   of it is on the denylist, or matches --deny or .pi-sup/deny;
                                   each such run shows in watch as "NAME auto ID COMMAND"
  pi-sup status [--name NAME]        also the branch's recent commits, and a warning when a
                                   pending commit repeats a topic the branch already has
  pi-sup list                      every session: its status, or "not-running" for a stale one
  pi-sup wait   --script [--until settled|idle|dialog] [--timeout SECONDS] [--name NAME]
  pi-sup wait   --script --any [NAME...] [--until ...] [--timeout SECONDS]
                                   for scripts only; a supervising agent runs one watch instead
                                   first busy session to finish or ask; idle ones are skipped
  pi-sup prompt <message> [--behavior steer|followUp] [--name NAME]
  pi-sup steer  <message> [--name NAME]
  pi-sup abort  [--name NAME]
  pi-sup dialogs [--name NAME]
  pi-sup answer <dialog-id> [once|session|deny|stop|yes|no|#INDEX|exact option] [--value TEXT] [--cancel]
                [--reason TEXT]    with deny or stop: pi reads the reason with the refused call
  pi-sup last   [--name NAME]
  pi-sup log    [-n N] [--name NAME]
  pi-sup watch  [NAME...] [--json] [--interval SECONDS] [--stale MINUTES] [--exec CMD]   (every session)
                                   one line per new dialog, per dialog unanswered for --stale
                                   (default 15, 0 off), and per worker that goes idle, exits,
                                   starts, hangs (unresponsive, then responsive) or stops (gone), for every
                                   session; never exits. --exec runs CMD per event, event JSON
                                   on stdin, PI_SUP_EVENT and PI_SUP_NAME set
  pi-sup watch  --name NAME [-n N] [--json] [--deltas]   (one session's log, until its daemon stops)
  pi-sup hook   session-start   (Claude Code SessionStart hook: names live workers under the cwd)
  pi-sup stop   [--name NAME]

  pi-sup model    [provider/id]    list models, or switch
  pi-sup thinking [level]          show levels, or set one (off..max, as the model allows)
  pi-sup compact  [instructions]   summarise pi's context to free it
  pi-sup new                       start a fresh pi session (only while idle)
  pi-sup stats                     tokens, cost and context use

  pi-sup skill install [--dir DIR] [--force]   install the supervisor skill for Claude Code
  pi-sup guide                     print the setup guide for an agent
  pi-sup gate                      write the gate extension to the state dir, print its path
                                   (for another pi runner: pi -e "$(pi-sup gate)")
  pi-sup version
  pi-sup serve  (foreground; what start spawns)

Exit codes: 0 ok, 1 usage, 2 nothing pending/refused (ask: still working), 3 no daemon,
4 policy or token refusal, 5 pi died mid-request, 6 ask stopped on a dialog.
`

// exit codes
const (
	exitOK       = 0
	exitUsage    = 1
	exitNothing  = 2
	exitNoDaemon = 3
	exitPolicy   = 4
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(exitUsage)
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		var ce *cliError
		if errors.As(err, &ce) {
			if ce.msg != "" { // ask has printed what to do already
				fmt.Fprintf(os.Stderr, "pi-sup: %s\n", ce.msg)
			}
			os.Exit(ce.code)
		}
		fmt.Fprintf(os.Stderr, "pi-sup: %v\n", err)
		os.Exit(exitUsage)
	}
}

// run is the dispatch table on its own so a test can prove which parser each command reaches.
// Every command here must be routed to its own function: sending `dialogs` to the generic caller
// silently dropped `--all`, and `stop` returned before the daemon was gone.
func run(cmd string, args []string) error {
	switch cmd {
	case "start":
		return cmdStart(args)
	case "serve":
		return cmdServe(args)
	case "status":
		return cmdStatus(args)
	case "hook":
		return cmdHook(args)
	case "list", "ls":
		return cmdList(args)
	case "dialogs":
		return cmdDialogs(args)
	case "abort":
		return cmdCall(args, daemon.Request{Cmd: "abort"}, 60*time.Second)
	case "stop":
		return cmdStop(args)
	case "log":
		return cmdLog(args)
	case "watch":
		return cmdWatch(args)
	case "last":
		return cmdLast(args)
	case "wait":
		return cmdWait(args)
	case "ask":
		return cmdAsk(args)
	case "prompt", "send":
		return cmdPrompt(args)
	case "steer":
		return cmdSteer(args)
	case "answer":
		return cmdAnswer(args)
	case "skill":
		return cmdSkill(args)
	case "guide":
		return cmdGuide(args)
	case "gate":
		return cmdGate(args)
	case "model", "thinking", "compact", "new", "stats":
		return cmdControl(cmd, args)
	case "version", "-v", "--version":
		fmt.Println(version)
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fail(exitUsage, "unknown command %q\n\n%s", cmd, usage)
}

type cliError struct {
	msg  string
	code int
}

func (e *cliError) Error() string { return e.msg }

func fail(code int, format string, args ...any) *cliError {
	return &cliError{msg: fmt.Sprintf(format, args...), code: code}
}

func stateDir() string { return daemon.DefaultStateDir() }

// nameFlags is the flag set every client command shares.
func nameFlags(cmd string, args []string) (name string, rest []string, err error) {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&name, "name", "pi", "instance name")
	if err := fs.Parse(args); err != nil {
		return "", nil, fail(exitUsage, "%v", err)
	}
	return name, fs.Args(), nil
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func cmdStart(args []string) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var cfg daemon.Config
	fs.StringVar(&cfg.Name, "name", "pi", "instance name")
	fs.StringVar(&cfg.Dir, "dir", "", "working directory for pi (default: current)")
	fs.StringVar(&cfg.Bin, "bin", envOr("PI_SUP_BIN", "pi"), "pi binary")
	fs.IntVar(&cfg.IdleMin, "idle-min", 0, "nudge pi after this many idle minutes (0 = off)")
	fs.StringVar(&cfg.Nudge, "nudge", "", "nudge text (default: <dir>/.pi-nudge, then a generic line)")
	fs.BoolVar(&cfg.NoAutoDeny, "no-auto-deny", false, "leave dialogs that break the floor for the human instead of auto-denying")
	fs.BoolVar(&cfg.NoGate, "no-gate", false, "do not load pi-sup's gate extension (only use with your own permission extension)")
	fs.StringVar(&cfg.Gate, "gate", gate.ModeDenylist, "denylist: run commands outside the denylist without a dialog; ask-all: a dialog for every command")
	fs.Var((*stringList)(&cfg.Deny), "deny", "a regular expression: a command part that matches opens a dialog (repeatable)")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "%v", err)
	}
	cfg.Args = fs.Args() // anything after the flags goes to pi itself
	started, err := startDaemon(cfg)
	if err != nil {
		return err
	}
	started["next"] = watchHint
	return printJSON(started)
}

// startDaemon spawns `pi-sup serve` for cfg, detached, and returns once pi answers, with what
// start prints.
func startDaemon(cfg daemon.Config) (map[string]any, error) {
	cfg.StateDir = stateDir()
	cfg.Version = version
	if err := daemon.ValidName(cfg.Name); err != nil {
		return nil, fail(exitUsage, "--name %q: %v", cfg.Name, err)
	}

	if cfg.Dir == "" {
		cfg.Dir, _ = os.Getwd()
	}
	// An absolute path: the daemon both chdirs to it and passes it to pi, so a relative one
	// used to become DIR/DIR and fail.
	if abs, aerr := filepath.Abs(cfg.Dir); aerr == nil {
		cfg.Dir = abs
	}
	if st, serr := os.Stat(cfg.Dir); serr != nil || !st.IsDir() {
		return nil, fail(exitUsage, "no such directory: %s", cfg.Dir)
	}
	// A bad --deny or .pi-sup/deny pattern fails here, not in the detached daemon.
	if _, derr := daemon.Denylist(cfg); derr != nil {
		return nil, fail(exitUsage, "%v", derr)
	}
	// Refuse to start twice for the same name.
	if resp, cerr := daemon.Call(cfg.StateDir, cfg.Name, daemon.Request{Cmd: "status"}, 2*time.Second); cerr == nil {
		if resp.OK {
			return nil, fail(exitNothing, "a daemon named %q is already running", cfg.Name)
		}
		return nil, fail(exitUsage, "something else is listening on the recorded port for %q (%s); remove %s and retry",
			cfg.Name, resp.Error, filepath.Join(cfg.StateDir, cfg.Name+".state.json"))
	}

	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, err
	}
	logPath := filepath.Join(cfg.StateDir, cfg.Name+".daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()

	childArgs := []string{"serve", "--name", cfg.Name, "--dir", cfg.Dir, "--bin", cfg.Bin,
		"--idle-min", fmt.Sprint(cfg.IdleMin)}
	if cfg.Nudge != "" {
		childArgs = append(childArgs, "--nudge", cfg.Nudge)
	}
	if cfg.NoAutoDeny {
		childArgs = append(childArgs, "--no-auto-deny")
	}
	if cfg.NoGate {
		childArgs = append(childArgs, "--no-gate")
	}
	childArgs = append(childArgs, "--gate", cfg.Gate)
	for _, p := range cfg.Deny {
		childArgs = append(childArgs, "--deny", p)
	}
	if len(cfg.Args) > 0 {
		childArgs = append(append(childArgs, "--"), cfg.Args...)
	}

	cmd := exec.Command(exe, childArgs...)
	cmd.Dir = cfg.Dir
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = detachAttr()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("spawn daemon: %w", err)
	}
	pid := cmd.Process.Pid

	// Keep the handle so an early death is noticed instead of polled for 90 seconds, and so a
	// failed start can clean up after itself.
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	// Ready means pi answered get_state, not merely that the control port is listening:
	// a big extension set can take seconds to compile before pi says anything.
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case werr := <-exited:
			var ee *exec.ExitError
			if errors.As(werr, &ee) && ee.ExitCode() == exitNothing {
				// Another start won the race for this name between our check and the lock.
				return nil, fail(exitNothing, "a daemon named %q is already running", cfg.Name)
			}
			return nil, fail(exitNoDaemon, "the daemon exited immediately (%v); %s", werr, logTail(logPath, 8))
		default:
		}
		resp, err := daemon.Call(cfg.StateDir, cfg.Name, daemon.Request{Cmd: "status"}, 3*time.Second)
		var st daemon.Status
		if raw, mErr := json.Marshal(resp.Data); mErr == nil {
			_ = json.Unmarshal(raw, &st)
		}
		if err == nil && resp.OK && st.Ready {
			if cfg.Gate != gate.ModeAskAll && !cfg.NoGate && !sandboxed(cfg) {
				fmt.Fprintln(os.Stderr, "pi-sup: warning: pi is not running under pi-sandbox, so the denylist gate cannot stop every dangerous command (a script pi writes and then runs gets through); use --gate=ask-all to review every command")
			}
			if runtime.GOOS == "windows" && cfg.Gate != gate.ModeAskAll && !cfg.NoGate {
				fmt.Fprintln(os.Stderr, "pi-sup: note: every powershell command opens a dialog, since the denylist reads POSIX shell only; tell pi to use its bash tool (Git Bash) so routine commands run without one")
			}
			return map[string]any{
				"started": true,
				"name":    cfg.Name,
				"pid":     pid,
				"dir":     cfg.Dir,
				"log":     logPath,
				"status":  resp.Data,
			}, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Timed out: do not leave a half-started daemon and a pi nobody supervises.
	if err := cmd.Process.Kill(); err == nil {
		<-exited
	}
	return nil, fail(exitUsage, "daemon did not become ready in 90s and was killed; %s", logTail(logPath, 8))
}

// logTail returns the last n lines of a log file for an error message. Best effort: a missing
// log must not hide the real error.
func logTail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return "(no daemon log)"
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return "daemon log:\n  " + strings.Join(lines, "\n  ")
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var cfg daemon.Config
	fs.StringVar(&cfg.Name, "name", "pi", "instance name")
	fs.StringVar(&cfg.Dir, "dir", "", "working directory for pi")
	fs.StringVar(&cfg.Bin, "bin", envOr("PI_SUP_BIN", "pi"), "pi binary")
	fs.IntVar(&cfg.IdleMin, "idle-min", 0, "nudge after this many idle minutes")
	fs.StringVar(&cfg.Nudge, "nudge", "", "nudge text")
	fs.BoolVar(&cfg.NoAutoDeny, "no-auto-deny", false, "do not auto-deny dialogs that break the floor")
	fs.BoolVar(&cfg.NoGate, "no-gate", false, "do not load pi-sup's gate extension")
	fs.StringVar(&cfg.Gate, "gate", gate.ModeDenylist, "denylist or ask-all")
	fs.Var((*stringList)(&cfg.Deny), "deny", "extra denylist pattern (repeatable)")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "%v", err)
	}
	cfg.Args = fs.Args()
	cfg.StateDir = stateDir()
	cfg.Version = version
	if cfg.Dir == "" {
		cfg.Dir, _ = os.Getwd()
	}
	// An absolute path: the daemon both chdirs to it and passes it to pi, so a relative one
	// used to become DIR/DIR and fail.
	if abs, aerr := filepath.Abs(cfg.Dir); aerr == nil {
		cfg.Dir = abs
	}
	if st, serr := os.Stat(cfg.Dir); serr != nil || !st.IsDir() {
		return fail(exitUsage, "no such directory: %s", cfg.Dir)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := daemon.New(cfg)
	if err := d.Start(ctx); err != nil {
		if errors.Is(err, daemon.ErrAlreadyRunning) {
			// start reads this exit code to tell a lost race from a crash.
			return fail(exitNothing, "%v", err)
		}
		return err
	}

	// A signal must actually stop the daemon: catching it without acting turned Ctrl+C and
	// `kill` into no-ops that left pi running unsupervised.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		cancel()
		d.Stop("signal")
	}()
	fmt.Fprintf(os.Stderr, "pi-sup: serving %q (pi in %s)\n", cfg.Name, cfg.Dir)
	<-d.Done()
	return nil
}

// cmdStop asks the daemon to shut down and then waits for it to be gone, so a caller that starts
// again immediately cannot end up with two pi processes in the same directory.
func cmdStop(args []string) error {
	pos, f, err := parseArgs(args, []string{"name", "timeout"}, nil)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) > 0 {
		return fail(exitUsage, "usage: pi-sup stop [--name NAME] [--timeout SECONDS]  (waits until the daemon is gone)")
	}
	wait, err := f.num("timeout", 30)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	name := f.str("name", "pi")
	resp, err := daemon.Call(stateDir(), name, daemon.Request{Cmd: "stop"}, 10*time.Second)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	start := time.Now()
	deadline := start.Add(time.Duration(wait) * time.Second)
	for time.Now().Before(deadline) {
		if _, cerr := daemon.Call(stateDir(), name, daemon.Request{Cmd: "status"}, 2*time.Second); cerr != nil {
			out := map[string]any{"stopped": true, "name": name, "waited_seconds": int(time.Since(start).Seconds())}
			// pi's last reply that nobody read would be lost with the daemon: hand it over.
			if data, ok := resp.Data.(map[string]any); ok && data["unread_reply"] != nil {
				out["unread_reply"] = data["unread_reply"]
			}
			return printJSON(out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fail(exitNothing, "stop was accepted but %q was still answering after %ds — check `pi-sup status` and the daemon log", name, wait)
}

// cmdDialogs prints the dialogs pi is waiting on. `--all` also prints the history, which is what
// the daemon holds; the default is the live set, because that is what a supervisor acts on.
func cmdDialogs(args []string) error {
	pos, f, err := parseArgs(args, []string{"name"}, []string{"all"})
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) > 0 {
		return fail(exitUsage, "usage: pi-sup dialogs [--all] [--name NAME]  (--all includes the answered history)")
	}
	name := f.str("name", "pi")
	if f.bools["all"] {
		return cmdCall([]string{"--name", name}, daemon.Request{Cmd: "dialogs"}, 10*time.Second)
	}
	resp, err := daemon.Call(stateDir(), name, daemon.Request{Cmd: "status"}, 10*time.Second)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	pending := []daemon.Dialog{}
	if raw, mErr := json.Marshal(resp.Data); mErr == nil {
		var st daemon.Status
		if json.Unmarshal(raw, &st) == nil && st.Pending != nil {
			pending = st.Pending
		}
	}
	return printJSON(pending)
}

func cmdCall(args []string, req daemon.Request, timeout time.Duration) error {
	pos, f, err := parseArgs(args, []string{"name"}, nil)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) > 0 {
		return fail(exitUsage, "%s takes no arguments (flags: --name)", req.Cmd)
	}
	resp, err := daemon.Call(stateDir(), f.str("name", "pi"), req, timeout)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func cmdLog(args []string) error {
	pos, f, err := parseArgs(args, []string{"n", "name"}, nil)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) > 0 {
		return fail(exitUsage, "usage: pi-sup log [-n N]")
	}
	n, err := f.num("n", 20)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	resp, err := daemon.Call(stateDir(), f.str("name", "pi"), daemon.Request{Cmd: "log", N: n}, 0)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

// --- argument parsing -------------------------------------------------------------------------
//
// Go's flag package stops at the first positional argument, so `prompt "do X" --behavior
// followUp` silently dropped the flag and `answer <id> deny --name other` went to the wrong
// instance. These helpers pull known flags out of anywhere in the argument list instead.

type flags struct {
	vals  map[string]string
	bools map[string]bool
}

func (f flags) str(name, def string) string {
	if v, ok := f.vals[name]; ok {
		return v
	}
	return def
}

func (f flags) num(name string, def int) (int, error) {
	v, ok := f.vals[name]
	if !ok {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("--%s expects a number, got %q", name, v)
	}
	return n, nil
}

func (f flags) flag(name string) bool { return f.bools[name] }

// parseArgs splits args into positionals and known flags. A flag is --name value or --name=value;
// --name is a boolean when its name is in boolNames. Unknown flags are an error, not a silent
// pass-through, and "--" ends flag parsing so a message can start with a dash.
func parseArgs(args []string, valueNames, boolNames []string) ([]string, flags, error) {
	f := flags{vals: map[string]string{}, bools: map[string]bool{}}
	isValue := map[string]bool{}
	for _, n := range valueNames {
		isValue[n] = true
	}
	isBool := map[string]bool{}
	for _, n := range boolNames {
		isBool[n] = true
	}

	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		val := ""
		hasVal := false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name, val, hasVal = name[:eq], name[eq+1:], true
		}
		switch {
		case isBool[name]:
			b := true
			if hasVal {
				b = val == "true" || val == "1" || val == "yes"
			}
			f.bools[name] = b
		case isValue[name]:
			if !hasVal {
				if i+1 >= len(args) {
					return nil, f, fmt.Errorf("--%s needs a value", name)
				}
				i++
				val = args[i]
			}
			f.vals[name] = val
		default:
			return nil, f, fmt.Errorf("unknown flag %q", a)
		}
	}
	return pos, f, nil
}

// watchHint is the next step after a start. A supervisor that already ran wait loops keeps doing
// so unless the command output says otherwise.
const watchHint = "hand pi a task with `pi-sup ask \"TASK\"` (add --name for a named worker): it waits and prints the reply. With several workers busy at once, run one `pi-sup watch` (Claude Code: in the Monitor tool) instead of a wait loop"

func cmdWait(args []string) error {
	pos, f, err := parseArgs(args, []string{"until", "timeout", "name"}, []string{"any", "script"})
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	// A supervising agent that loops wait misses every other worker's dialogs between two
	// waits, and reminders did not stop the habit: the refusal does, at the moment it happens.
	if !f.flag("script") {
		return fail(exitUsage, "wait is for scripts and needs --script; to supervise, run one `pi-sup watch` (Claude Code: in the Monitor tool) for every session instead of a wait loop")
	}
	anyOf := f.flag("any")
	if anyOf && f.vals["name"] != "" {
		return fail(exitUsage, "wait --any takes session names as arguments, not --name")
	}
	if len(pos) > 0 && !anyOf {
		return fail(exitUsage, "usage: pi-sup wait [--until settled|idle|dialog] [--timeout SECONDS], or wait --any [NAME...]")
	}
	timeout, err := f.num("timeout", 300)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if timeout < 1 {
		// The daemon reads 0 as its 5-minute default while this side would give up after 30s.
		return fail(exitUsage, "--timeout must be at least 1 second (use `pi-sup status` for a snapshot)")
	}
	until := f.str("until", "settled")
	switch until {
	case "settled", "idle", "dialog":
	default:
		return fail(exitUsage, "--until must be settled, idle or dialog (got %q)", until)
	}
	var resp daemon.Response
	if anyOf {
		names := pos
		if len(names) == 0 {
			if names, err = daemon.Names(stateDir()); err != nil {
				return fail(exitUsage, "%v", err)
			}
		}
		for _, n := range names {
			if err := daemon.ValidName(n); err != nil {
				return fail(exitUsage, "%q: %v", n, err)
			}
		}
		resp, err = daemon.WaitAny(stateDir(), names, until, time.Duration(timeout)*time.Second)
		if errors.Is(err, daemon.ErrNothingToWaitFor) {
			return fail(exitNothing, "%v", err)
		}
	} else {
		resp, err = daemon.Call(stateDir(), f.str("name", "pi"), daemon.Request{
			Cmd: "wait", Until: until, TimeoutMS: timeout * 1000,
		}, time.Duration(timeout+30)*time.Second)
	}
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func cmdPrompt(args []string) error {
	pos, f, err := parseArgs(args, []string{"behavior", "name"}, nil)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) == 0 {
		return fail(exitUsage, "usage: pi-sup prompt <message> [--behavior steer|followUp]")
	}
	if len(pos) > 1 {
		return fail(exitUsage, "prompt takes one message; quote it: pi-sup prompt \"the whole message\"")
	}
	resp, err := daemon.Call(stateDir(), f.str("name", "pi"), daemon.Request{
		Cmd: "prompt", Message: pos[0], Behavior: f.str("behavior", ""),
	}, 90*time.Second)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func cmdSteer(args []string) error {
	pos, f, err := parseArgs(args, []string{"name"}, nil)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) != 1 || pos[0] == "" {
		// More than one word unquoted used to send only the first one.
		return fail(exitUsage, "usage: pi-sup steer \"the whole message\"")
	}
	resp, err := daemon.Call(stateDir(), f.str("name", "pi"), daemon.Request{Cmd: "steer", Message: pos[0]}, 60*time.Second)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func cmdAnswer(args []string) error {
	pos, f, err := parseArgs(args, []string{"name", "value", "reason"}, []string{"cancel"})
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) == 0 {
		return fail(exitUsage, "usage: pi-sup answer <dialog-id> [choice] [--value TEXT] [--cancel]")
	}
	choice := ""
	if len(pos) > 1 {
		choice = pos[1]
	}
	if choice == "" && !f.flag("cancel") && f.str("value", "") == "" {
		return fail(exitUsage, "answer needs a choice, --value TEXT, or --cancel")
	}
	resp, err := daemon.Call(stateDir(), f.str("name", "pi"), daemon.Request{
		Cmd: "answer", ID: pos[0], Choice: choice, Value: f.str("value", ""), Cancel: f.flag("cancel"),
		Reason: f.str("reason", ""),
	}, 60*time.Second)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func cmdLast(args []string) error {
	pos, f, err := parseArgs(args, []string{"name"}, nil)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) > 0 {
		return fail(exitUsage, "usage: pi-sup last")
	}
	resp, err := daemon.Call(stateDir(), f.str("name", "pi"), daemon.Request{Cmd: "last"}, 15*time.Second)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

// cmdGate writes the gate extension where start puts it and prints the path, so a runner that is
// not pi-sup can load the same gate with `pi -e`. Writing it again is harmless: same bytes.
func cmdGate(args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, "gate takes no arguments")
	}
	path, err := gate.Install(stateDir())
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	fmt.Println(path)
	return nil
}

// cmdList prints every session in the state directory. A state file whose daemon does not answer
// is a crash's leftover; it is listed as not-running so the supervisor can see it, not skipped.
func cmdList(args []string) error {
	pos, _, err := parseArgs(args, nil, nil)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) > 0 {
		return fail(exitUsage, "list takes no arguments")
	}
	names, err := daemon.Names(stateDir())
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	out := []any{}
	for _, n := range names {
		resp, err := daemon.Call(stateDir(), n, daemon.Request{Cmd: "status"}, 5*time.Second)
		if err != nil || !resp.OK {
			out = append(out, map[string]string{"name": n, "state": "not-running"})
			continue
		}
		out = append(out, resp.Data)
	}
	return printJSON(out)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// callFail maps a failed daemon.Call onto an exit code. Only a missing daemon is exit 3: a bad
// name is a usage error, and a daemon that stopped answering mid-call is a protocol error, not
// proof that nothing is running.
func callFail(err error) *cliError {
	if errors.Is(err, daemon.ErrNotRunning) {
		return fail(exitNoDaemon, "%v", err)
	}
	return fail(exitUsage, "%v", err)
}

func codeOr(code, def int) int {
	if code == 0 {
		return def
	}
	return code
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ", ") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// sandboxed is a best guess at whether pi runs under pi-sandbox: an argument naming it, or,
// unless extensions are off, a pi settings file that loads it.
func sandboxed(cfg daemon.Config) bool {
	noExt := false
	for _, a := range cfg.Args {
		if strings.Contains(strings.ToLower(a), "sandbox") {
			return true
		}
		if a == "--no-extensions" || a == "-ne" {
			noExt = true
		}
	}
	if noExt {
		return false
	}
	home, _ := os.UserHomeDir()
	for _, p := range []string{filepath.Join(home, ".pi", "agent", "settings.json"), filepath.Join(cfg.Dir, ".pi", "settings.json")} {
		if b, err := os.ReadFile(p); err == nil && strings.Contains(strings.ToLower(string(b)), "pi-sandbox") {
			return true
		}
	}
	return false
}
