// Command pi-sup supervises a pi coding agent over pi's own RPC protocol.
//
//	pi-sup start  [--dir D] [--name N] [--idle-min 5] [--nudge "text"] [-- pi args...]
//	pi-sup status [--name N]
//	pi-sup wait   [--until settled|idle|dialog] [--timeout 300]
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
// 4 refused by policy or token, 5 pi died mid-request.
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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/daemon"
)

// version is stamped by the Makefile.
var version = "dev"

const usage = `pi-sup - supervise a pi coding agent over RPC

  pi-sup start  [--dir DIR] [--name NAME] [--idle-min MIN] [--nudge TEXT] [--no-auto-deny] [-- pi args...]
  pi-sup status [--name NAME]
  pi-sup wait   [--until settled|idle|dialog] [--timeout SECONDS] [--name NAME]
  pi-sup prompt <message> [--behavior steer|followUp] [--name NAME]
  pi-sup steer  <message> [--name NAME]
  pi-sup abort  [--name NAME]
  pi-sup dialogs [--name NAME]
  pi-sup answer <dialog-id> [once|session|deny|stop|yes|no|#INDEX|exact option] [--value TEXT] [--cancel]
  pi-sup last   [--name NAME]
  pi-sup log    [-n N] [--name NAME]
  pi-sup stop   [--name NAME]
  pi-sup version
  pi-sup serve  (foreground; what start spawns)

Exit codes: 0 ok, 1 usage, 2 nothing pending/refused, 3 no daemon, 4 policy or token
refusal, 5 pi died mid-request.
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
	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "start":
		err = cmdStart(args)
	case "serve":
		err = cmdServe(args)
	case "status":
		err = cmdCall(args, daemon.Request{Cmd: "status"}, 0)
	case "dialogs":
		err = cmdCall(args, daemon.Request{Cmd: "dialogs"}, 0)
	case "abort":
		err = cmdCall(args, daemon.Request{Cmd: "abort"}, 60*time.Second)
	case "stop":
		err = cmdCall(args, daemon.Request{Cmd: "stop"}, 30*time.Second)
	case "log":
		err = cmdLog(args)
	case "last":
		err = cmdLast(args)
	case "wait":
		err = cmdWait(args)
	case "prompt", "send":
		err = cmdPrompt(args)
	case "steer":
		err = cmdSteer(args)
	case "answer":
		err = cmdAnswer(args)
	case "version", "-v", "--version":
		fmt.Println(version)
		return
	case "help", "-h", "--help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "pi-sup: unknown command %q\n\n%s", cmd, usage)
		os.Exit(exitUsage)
	}

	if err != nil {
		var ce *cliError
		if errors.As(err, &ce) {
			fmt.Fprintf(os.Stderr, "pi-sup: %s\n", ce.msg)
			os.Exit(ce.code)
		}
		fmt.Fprintf(os.Stderr, "pi-sup: %v\n", err)
		os.Exit(exitUsage)
	}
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
	fs.BoolVar(&cfg.NoAutoDeny, "no-auto-deny", false, "leave denylisted dialogs for the human instead of auto-denying")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "%v", err)
	}
	cfg.Args = fs.Args() // anything after the flags goes to pi itself
	cfg.StateDir = stateDir()

	if cfg.Dir == "" {
		cfg.Dir, _ = os.Getwd()
	}
	// Refuse to start twice for the same name.
	if _, err := daemon.Call(cfg.StateDir, cfg.Name, daemon.Request{Cmd: "status"}, 2*time.Second); err == nil {
		return fail(exitNothing, "a daemon named %q is already running", cfg.Name)
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StateDir, 0o755); err != nil {
		return err
	}
	logPath := filepath.Join(cfg.StateDir, cfg.Name+".daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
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
	if len(cfg.Args) > 0 {
		childArgs = append(append(childArgs, "--"), cfg.Args...)
	}

	cmd := exec.Command(exe, childArgs...)
	cmd.Dir = cfg.Dir
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = detachAttr()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn daemon: %w", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()

	// Ready means pi answered get_state, not merely that the control port is listening:
	// a big extension set can take seconds to compile before pi says anything.
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := daemon.Call(cfg.StateDir, cfg.Name, daemon.Request{Cmd: "status"}, 3*time.Second)
		var st daemon.Status
		if raw, mErr := json.Marshal(resp.Data); mErr == nil {
			_ = json.Unmarshal(raw, &st)
		}
		if err == nil && resp.OK && st.Ready {
			return printJSON(map[string]any{
				"started": true,
				"name":    cfg.Name,
				"pid":     pid,
				"dir":     cfg.Dir,
				"log":     logPath,
				"status":  resp.Data,
			})
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fail(exitUsage, "daemon did not become ready in 90s; see %s", logPath)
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
	fs.BoolVar(&cfg.NoAutoDeny, "no-auto-deny", false, "do not auto-deny denylisted dialogs")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "%v", err)
	}
	cfg.Args = fs.Args()
	cfg.StateDir = stateDir()
	if cfg.Dir == "" {
		cfg.Dir, _ = os.Getwd()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := daemon.New(cfg)
	if err := d.Start(ctx); err != nil {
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
		return fail(exitNoDaemon, "%v", err)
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
		return fail(exitNoDaemon, "%v", err)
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

func cmdWait(args []string) error {
	pos, f, err := parseArgs(args, []string{"until", "timeout", "name"}, nil)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) > 0 {
		return fail(exitUsage, "usage: pi-sup wait [--until settled|idle|dialog] [--timeout SECONDS]")
	}
	timeout, err := f.num("timeout", 300)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	resp, err := daemon.Call(stateDir(), f.str("name", "pi"), daemon.Request{
		Cmd: "wait", Until: f.str("until", "settled"), TimeoutMS: timeout * 1000,
	}, time.Duration(timeout+30)*time.Second)
	if err != nil {
		return fail(exitNoDaemon, "%v", err)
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
		return fail(exitNoDaemon, "%v", err)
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
	if len(pos) == 0 {
		return fail(exitUsage, "usage: pi-sup steer <message>")
	}
	resp, err := daemon.Call(stateDir(), f.str("name", "pi"), daemon.Request{Cmd: "steer", Message: pos[0]}, 60*time.Second)
	if err != nil {
		return fail(exitNoDaemon, "%v", err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func cmdAnswer(args []string) error {
	pos, f, err := parseArgs(args, []string{"name", "value"}, []string{"cancel"})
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
	}, 60*time.Second)
	if err != nil {
		return fail(exitNoDaemon, "%v", err)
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
		return fail(exitNoDaemon, "%v", err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func codeOr(code, def int) int {
	if code == 0 {
		return def
	}
	return code
}
