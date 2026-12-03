package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/rpc"
)

// buildFakePi compiles testdata/fakepi once per test binary and returns its path. One build per
// test cost about 15 s each on a slow Windows machine; -buildvcs=false skips the git calls that
// stamp the binary, which were most of that.
func buildFakePi(t *testing.T) string {
	t.Helper()
	fakePi.once.Do(func() {
		dir, err := os.MkdirTemp("", "fakepi")
		if err != nil {
			fakePi.err = err
			return
		}
		fakePi.dir = dir
		bin := filepath.Join(dir, "fakepi")
		if runtime.GOOS == "windows" {
			bin += ".exe" // Windows will not exec a file without the extension
		}
		cmd := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "../../testdata/fakepi")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			fakePi.err = fmt.Errorf("build fakepi: %v\n%s", err, out)
			return
		}
		fakePi.bin = bin
	})
	if fakePi.err != nil {
		t.Fatal(fakePi.err)
	}
	return fakePi.bin
}

// fakePi is the one build of testdata/fakepi; TestMain removes it.
var fakePi struct {
	once     sync.Once
	dir, bin string
	err      error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if fakePi.dir != "" {
		_ = os.RemoveAll(fakePi.dir)
	}
	os.Exit(code)
}

func startDaemon(t *testing.T, bin string) (*Daemon, string) {
	t.Helper()
	dir := t.TempDir()
	stateDir := t.TempDir()
	d := New(Config{Gate: "ask-all", Name: "t", Bin: bin, Dir: dir, StateDir: stateDir})
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(d.Shutdown)
	return d, stateDir
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestStatusSettlesIdle(t *testing.T) {
	d, _ := startDaemon(t, buildFakePi(t))
	waitFor(t, "get_state", func() bool { return d.Status().Model == "fake/model" })
	st := d.Status()
	if st.State != "idle" {
		t.Fatalf("state = %q, want idle (%+v)", st.State, st)
	}
	if st.PID == 0 {
		t.Fatal("no child pid")
	}
}

// The core loop: a prompt opens a permission dialog, the supervisor answers it, and pi carries on.
func TestPromptDialogAnswer(t *testing.T) {
	d, _ := startDaemon(t, buildFakePi(t))

	if _, err := d.Prompt(context.Background(), "run npm test", ""); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	waitFor(t, "dialog", func() bool { return len(d.Status().Pending) == 1 })

	pending := d.Status().Pending[0]
	if pending.Method != "select" {
		t.Fatalf("method = %q", pending.Method)
	}
	if !strings.Contains(pending.Title, "npm test") {
		t.Fatalf("title does not carry the command: %q", pending.Title)
	}
	if len(pending.Options) != 4 {
		t.Fatalf("options = %v", pending.Options)
	}

	if _, err := d.Answer(pending.ID, "once"); err != nil {
		t.Fatalf("answer once: %v", err)
	}
	if _, err := d.Wait(context.Background(), "settled", 10*time.Second); err != nil {
		t.Fatalf("wait: %v", err)
	}

	// The fake pi reports what the dialog returned; that is the proof the answer arrived.
	waitFor(t, "notify", func() bool {
		for _, r := range d.Log(200) {
			if r.Str("method") == "notify" && r.Str("message") == "SELECTION=Allow once" {
				return true
			}
		}
		return false
	})
	if got := d.Status().AnsweredCount; got != 1 {
		t.Fatalf("answered count = %d", got)
	}
}

// A dialog whose text breaks the floor is denied without asking anybody.
func TestFloorAutoDeny(t *testing.T) {
	d, _ := startDaemon(t, buildFakePi(t))

	if _, err := d.Prompt(context.Background(), "danger: sudo rm -rf /", ""); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	waitFor(t, "auto-denied dialog", func() bool {
		for _, dg := range d.Dialogs() {
			if dg.Status == "auto-denied" {
				return true
			}
		}
		return false
	})
	waitFor(t, "deny delivered", func() bool {
		for _, r := range d.Log(200) {
			if r.Str("method") == "notify" && r.Str("message") == "SELECTION=Deny" {
				return true
			}
		}
		return false
	})
	if len(d.Status().Pending) != 0 {
		t.Fatal("a dialog that breaks the floor must never sit pending for a human to rubber-stamp")
	}
}

// The daemon refuses to allow a command that breaks the floor even when the supervisor asks for it.
func TestAnswerBreakingTheFloorIsRefused(t *testing.T) {
	// Auto-deny off, so the dialog stays pending and can be attacked directly.
	d2, _ := startDaemonWith(t, buildFakePi(t), true)
	if _, err := d2.Prompt(context.Background(), "danger: git push --force origin main", ""); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	waitFor(t, "dialog", func() bool { return len(d2.Status().Pending) == 1 })
	dg := d2.Status().Pending[0]
	if _, err := d2.Answer(dg.ID, "once"); err == nil || !strings.Contains(err.Error(), "floor rule") {
		t.Fatalf("allow of a floor command was not refused: %v", err)
	}
	if _, err := d2.Answer(dg.ID, "deny"); err != nil {
		t.Fatalf("deny should always work: %v", err)
	}
}

func startDaemonWith(t *testing.T, bin string, noAutoDeny bool) (*Daemon, string) {
	t.Helper()
	dir := t.TempDir()
	stateDir := t.TempDir()
	d := New(Config{Gate: "ask-all", Name: "t2", Bin: bin, Dir: dir, StateDir: stateDir, NoAutoDeny: noAutoDeny})
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(d.Shutdown)
	return d, stateDir
}

func TestUnknownDialog(t *testing.T) {
	d, _ := startDaemon(t, buildFakePi(t))
	if _, err := d.Answer("nope", "once"); err == nil {
		t.Fatal("answering an unknown dialog must fail")
	}
}

// While pi is streaming a new prompt needs an explicit queuing behaviour.
func TestStreamingNeedsBehaviour(t *testing.T) {
	d, _ := startDaemon(t, buildFakePi(t))
	if _, err := d.Prompt(context.Background(), "slow: do a long thing", ""); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	waitFor(t, "streaming", func() bool { return d.Status().Streaming })
	if _, err := d.Prompt(context.Background(), "another", ""); err == nil {
		t.Fatal("expected a refusal while streaming without a behaviour")
	}
	if _, err := d.Prompt(context.Background(), "queued note", "steer"); err != nil {
		t.Fatalf("steer while streaming: %v", err)
	}
}

func TestControlProtocolRoundTrip(t *testing.T) {
	d, stateDir := startDaemon(t, buildFakePi(t))
	_ = d

	resp, err := Call(stateDir, "t", Request{Cmd: "status"}, 5*time.Second)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !resp.OK {
		t.Fatalf("status not ok: %+v", resp)
	}
	if _, err := Call(stateDir, "missing", Request{Cmd: "status"}, time.Second); err == nil {
		t.Fatal("calling a name with no state file must fail")
	}
}

// pi exiting must take the daemon down and remove its state file.
func TestChildExitShutsDown(t *testing.T) {
	bin := buildFakePi(t)
	stateDir := t.TempDir()
	d := New(Config{Gate: "ask-all", Name: "t3", Bin: bin, Dir: t.TempDir(), StateDir: stateDir})
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	_ = d.client.Close(2 * time.Second)
	select {
	case <-d.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not stop after pi exited")
	}
	if _, err := os.Stat(StatePath(stateDir, "t3")); !os.IsNotExist(err) {
		t.Fatal("state file left behind")
	}
}

var _ = rpc.Record{}

// A run that settles right behind pi's reply must leave the daemon idle. Prompt used to set
// runPending after the reply came back, by which time the reader could already have handled
// agent_settled, so the flag stuck and `wait` hung until its timeout.
func TestFastRunSettlesIdle(t *testing.T) {
	d, _ := startDaemon(t, buildFakePi(t))
	waitFor(t, "get_state", func() bool { return d.Status().Ready })
	for i := 0; i < 50; i++ {
		if _, err := d.Prompt(context.Background(), "fast: done", ""); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			st := d.Status()
			if st.LastEvent == "agent_settled" && st.State == "idle" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("run %d: still %q after a settled run (run_pending=%v)", i, st.State, st.RunPending)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

// pi gets the gate extension unless --no-gate, so every shell command asks the supervisor.
func TestGateIsLoaded(t *testing.T) {
	for _, noGate := range []bool{false, true} {
		stateDir := t.TempDir()
		d := New(Config{Gate: "ask-all", Name: "g", Bin: buildFakePi(t), Dir: t.TempDir(), StateDir: stateDir, NoGate: noGate})
		if err := d.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Prompt(context.Background(), "args:", ""); err != nil {
			t.Fatal(err)
		}
		var got []string
		waitFor(t, "args note", func() bool {
			for _, r := range d.Log(50) {
				if m, ok := strings.CutPrefix(r.Str("message"), "ARGS="); ok {
					got = strings.Fields(m)
					return true
				}
			}
			return false
		})
		d.Shutdown()
		ext := filepath.Join(stateDir, "pi-sup-gate.ts")
		loaded := len(got) >= 4 && got[2] == "-e" && got[3] == ext
		if loaded == noGate {
			t.Errorf("no_gate=%v: pi args %v", noGate, got)
		}
		if _, err := os.Stat(ext); (err == nil) == noGate {
			t.Errorf("no_gate=%v: extension file present=%v", noGate, err == nil)
		}
	}
}

// In denylist mode, the default, the daemon answers a gate dialog itself when no part of the
// command is on the denylist, and leaves the rest to the supervisor with the reason it asks.
func TestDenylistAutoAllows(t *testing.T) {
	stateDir := t.TempDir()
	d := New(Config{Name: "dl", Bin: buildFakePi(t), Dir: t.TempDir(), StateDir: stateDir, Deny: []string{`^make migrate`}})
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(d.Shutdown)

	if _, err := d.Prompt(context.Background(), "go test ./... 2>&1 | tail -15", ""); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	waitFor(t, "auto-allowed dialog", func() bool { return len(d.Status().AutoAllowed) == 1 })
	if st := d.Status(); len(st.Pending) != 0 || st.AutoAllowed[0].Answer != "Allow once" {
		t.Fatalf("an allowed command reached the supervisor: %+v", st)
	}
	waitFor(t, "pi told Allow once", func() bool {
		for _, r := range d.Log(200) {
			if r.Str("message") == "SELECTION=Allow once" {
				return true
			}
		}
		return false
	})
	if _, err := d.Wait(context.Background(), "settled", 10*time.Second); err != nil {
		t.Fatalf("wait: %v", err)
	}

	// ps:ls is ls from the powershell tool: the denylist reads POSIX shell, so it asks.
	for cmd, why := range map[string]string{"git push": "git push", "make migrate": "--deny", "ps:ls": "powershell commands are not checked"} {
		if _, err := d.Prompt(context.Background(), cmd, ""); err != nil {
			t.Fatalf("prompt: %v", err)
		}
		waitFor(t, "dialog for "+cmd, func() bool { return len(d.Status().Pending) == 1 })
		pending := d.Status().Pending[0]
		if !strings.Contains(pending.Asks, why) {
			t.Fatalf("%s: deny_rule = %q, want it to name %q", cmd, pending.Asks, why)
		}
		if _, err := d.Answer(pending.ID, "deny"); err != nil {
			t.Fatalf("deny: %v", err)
		}
		if _, err := d.Wait(context.Background(), "settled", 10*time.Second); err != nil {
			t.Fatalf("wait: %v", err)
		}
	}
}

// --gate=ask-all keeps the old gate: a dialog even for ls.
func TestAskAllAsksForLs(t *testing.T) {
	d := New(Config{Gate: "ask-all", Name: "aa", Bin: buildFakePi(t), Dir: t.TempDir(), StateDir: t.TempDir()})
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(d.Shutdown)
	if _, err := d.Prompt(context.Background(), "ls", ""); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	waitFor(t, "dialog for ls", func() bool { return len(d.Status().Pending) == 1 })
	if n := len(d.Status().AutoAllowed); n != 0 {
		t.Fatalf("ask-all auto-allowed %d commands", n)
	}
	if _, err := Denylist(Config{Gate: "nope"}); err == nil {
		t.Fatal("an unknown --gate mode must fail")
	}
}
