package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestAsk drives the real binary against fakepi: start on first use, the reply as plain text, a
// dialog that stops the call, and --resume after answering it.
func TestAsk(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the binary")
	}
	bin := t.TempDir()
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	sup, fake := filepath.Join(bin, "pi-sup"+exe), filepath.Join(bin, "fakepi"+exe)
	for out, pkg := range map[string]string{sup: ".", fake: "../../testdata/fakepi"} {
		if b, err := exec.Command("go", "build", "-buildvcs=false", "-o", out, pkg).CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", pkg, err, b)
		}
	}
	state, dir := t.TempDir(), t.TempDir()
	run := func(args ...string) (stdout, stderr string, code int) {
		t.Helper()
		cmd := exec.Command(sup, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PI_SUP_STATE="+state, "PI_SUP_BIN="+fake)
		var o, e bytes.Buffer
		cmd.Stdout, cmd.Stderr = &o, &e
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return o.String(), e.String(), code
	}
	t.Cleanup(func() { run("stop", "--name", "w") })

	out, errOut, code := run("ask", "say:hello there", "--name", "w")
	if code != 0 || out != "hello there\n" || !strings.Contains(errOut, "started w in") {
		t.Fatalf("first ask: exit %d, stdout %q, stderr %q", code, out, errOut)
	}

	// A command off the denylist runs without a dialog; the call returns pi's reply.
	if out, _, code = run("ask", "go test ./...", "--name", "w"); code != 0 || out != "SELECTION=Allow once\n" {
		t.Fatalf("allowed command: exit %d, stdout %q", code, out)
	}

	// A denylisted one stops the call with the line to answer and the two commands. A command too
	// long for that line is printed whole as well.
	long := "gh pr merge 5 && echo " + strings.Repeat("x", 320)
	out, _, code = run("ask", long, "--name", "w")
	m := regexp.MustCompile(`answer with pi-sup answer (\S+) once\|deny --name w, then pi-sup ask --resume --name w`).FindStringSubmatch(out)
	if code != exitDialog || !strings.Contains(out, "w dialog ") || !strings.Contains(out, "[asks: leaves the machine") || m == nil || !strings.Contains(out, "full command:\n"+long+"\n") {
		t.Fatalf("dialog: exit %d, stdout %q", code, out)
	}
	if out, _, code = run("ask", "say:another", "--name", "w"); code != exitDialog {
		t.Fatalf("a new task over an open dialog: exit %d, stdout %q", code, out)
	}
	if _, e, c := run("answer", m[1], "deny", "--name", "w"); c != 0 {
		t.Fatalf("answer: exit %d: %s", c, e)
	}
	if out, _, code = run("ask", "--resume", "--name", "w"); code != 0 || !strings.HasPrefix(out, "SELECTION=") || strings.Contains(out, "Allow") {
		t.Fatalf("resume: exit %d, stdout %q", code, out)
	}

	// A run that ends with no reply must not hand back the one before it.
	if out, errOut, code = run("ask", "fast:no reply", "--name", "w"); code != exitNothing || out != "" || !strings.Contains(errOut, "without replying") {
		t.Fatalf("no reply: exit %d, stdout %q, stderr %q", code, out, errOut)
	}

	// A wait that runs out says so and leaves pi working; --resume picks it up.
	if _, errOut, code = run("ask", "slow:go vet", "--name", "w", "--timeout", "1"); code != exitNothing || !strings.Contains(errOut, "--resume") {
		t.Fatalf("timeout: exit %d, stderr %q", code, errOut)
	}
	if out, _, code = run("ask", "--resume", "--name", "w"); code != 0 || out != "SELECTION=Allow once\n" {
		t.Fatalf("resume after timeout: exit %d, stdout %q", code, out)
	}

	if _, errOut, code = run("ask", "say:x", "--name", "w", "--dir", t.TempDir()); code != exitUsage || !strings.Contains(errOut, "already runs pi in") {
		t.Fatalf("other dir: exit %d, stderr %q", code, errOut)
	}
	if _, _, code = run("ask", "--resume", "--name", "nobody"); code != exitNoDaemon {
		t.Fatalf("resume with no daemon: exit %d", code)
	}
	if _, _, code = run("ask"); code != exitUsage {
		t.Fatalf("no task: exit %d", code)
	}
	if _, _, code = run("ask", "x", "--resume"); code != exitUsage {
		t.Fatalf("task and --resume: exit %d", code)
	}

	// A reply ask already printed is not handed over again by stop; one nobody read is.
	if out, _, code = run("stop", "--name", "w"); code != 0 || strings.Contains(out, "unread_reply") {
		t.Fatalf("stop after ask: exit %d, stdout %q", code, out)
	}
	if _, _, code = run("ask", "say:back", "--name", "w"); code != 0 {
		t.Fatalf("ask after stop: exit %d", code)
	}
	if out, _, code = run("prompt", "say:never read", "--name", "w"); code != 0 || !strings.Contains(out, `"accepted": true`) {
		t.Fatalf("prompt: exit %d, stdout %q", code, out)
	}
	if _, _, code = run("wait", "--script", "--until", "idle", "--name", "w", "--timeout", "10"); code != 0 {
		t.Fatalf("wait: exit %d", code)
	}
	if out, _, code = run("stop", "--name", "w"); code != 0 || !strings.Contains(out, `"unread_reply": "never read"`) {
		t.Fatalf("stop with an unread reply: exit %d, stdout %q", code, out)
	}
}
