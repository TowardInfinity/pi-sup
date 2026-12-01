// Command pi-sup supervises a pi coding agent over pi's own RPC protocol.
//
//	pi-sup start  [--dir D] [--name N] [--idle-min 5] [--nudge "text"] [-- pi args...]
//	pi-sup status [--name N]
//	pi-sup wait   [--until settled|idle|dialog] [--timeout 300]
//	pi-sup prompt "do the next task" [--behavior steer|followUp]
//	pi-sup steer  "stop and do this instead"
//	pi-sup abort
//	pi-sup dialogs
//	pi-sup answer <id> <once|session|deny|stop|yes|no|index|exact option>
//	pi-sup log [-n 50]
//	pi-sup stop
//
// Everything prints JSON on stdout so a supervising agent can read it without parsing prose.
// Exit codes: 0 ok, 1 usage/protocol error, 2 nothing to do or pi refused, 3 no daemon,
// 4 refused by policy.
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
  pi-sup answer <dialog-id> <once|session|deny|stop|yes|no|INDEX|exact option> [--name NAME]
  pi-sup log    [-n N] [--name NAME]
  pi-sup stop   [--name NAME]
  pi-sup serve  (foreground; what start spawns)

Exit codes: 0 ok, 1 usage, 2 refused/nothing to do, 3 no daemon, 4 policy refusal.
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
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		cancel()
	}()

	d := daemon.New(cfg)
	if err := d.Start(ctx); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "pi-sup: serving %q (pi in %s)\n", cfg.Name, cfg.Dir)
	<-d.Done()
	return nil
}

func cmdCall(args []string, req daemon.Request, timeout time.Duration) error {
	name, rest, err := nameFlags(req.Cmd, args)
	if err != nil {
		return err
	}
	_ = rest
	resp, err := daemon.Call(stateDir(), name, req, timeout)
	if err != nil {
		return fail(exitNoDaemon, "%v", err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func cmdLog(args []string) error {
	fs := flag.NewFlagSet("log", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	n := fs.Int("n", 20, "number of records")
	name := fs.String("name", "pi", "instance name")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "%v", err)
	}
	resp, err := daemon.Call(stateDir(), *name, daemon.Request{Cmd: "log", N: *n}, 0)
	if err != nil {
		return fail(exitNoDaemon, "%v", err)
	}
	if !resp.OK {
		return fail(exitNothing, "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func cmdWait(args []string) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	until := fs.String("until", "settled", "settled | idle | dialog")
	timeout := fs.Int("timeout", 300, "seconds to wait")
	name := fs.String("name", "pi", "instance name")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "%v", err)
	}
	resp, err := daemon.Call(stateDir(), *name, daemon.Request{
		Cmd: "wait", Until: *until, TimeoutMS: *timeout * 1000,
	}, time.Duration(*timeout+30)*time.Second)
	if err != nil {
		return fail(exitNoDaemon, "%v", err)
	}
	if !resp.OK {
		return fail(exitNothing, "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func cmdPrompt(args []string) error {
	fs := flag.NewFlagSet("prompt", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	behavior := fs.String("behavior", "", "steer | followUp (required while pi is running)")
	name := fs.String("name", "pi", "instance name")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "%v", err)
	}
	rest := fs.Args()
	if len(rest) == 0 {
		// Allow `prompt -- <message>` and messages with leading dashes.
		return fail(exitUsage, "usage: pi-sup prompt <message>")
	}
	msg := rest[0]
	resp, err := daemon.Call(stateDir(), *name, daemon.Request{
		Cmd: "prompt", Message: msg, Behavior: *behavior,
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
	fs := flag.NewFlagSet("steer", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	name := fs.String("name", "pi", "instance name")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "%v", err)
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return fail(exitUsage, "usage: pi-sup steer <message>")
	}
	resp, err := daemon.Call(stateDir(), *name, daemon.Request{Cmd: "steer", Message: rest[0]}, 60*time.Second)
	if err != nil {
		return fail(exitNoDaemon, "%v", err)
	}
	if !resp.OK {
		return fail(exitNothing, "%s", resp.Error)
	}
	return printJSON(resp.Data)
}

func cmdAnswer(args []string) error {
	fs := flag.NewFlagSet("answer", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	name := fs.String("name", "pi", "instance name")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "%v", err)
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return fail(exitUsage, "usage: pi-sup answer <dialog-id> <choice>")
	}
	id, choice := rest[0], rest[1]
	resp, err := daemon.Call(stateDir(), *name, daemon.Request{Cmd: "answer", ID: id, Choice: choice}, 60*time.Second)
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
