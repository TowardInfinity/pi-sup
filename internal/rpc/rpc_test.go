package rpc

import (
	"bufio"
	"bytes"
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

func start(t *testing.T, bin string, onRecord func(Record)) *Client {
	t.Helper()
	c, err := New(Options{Bin: bin, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := c.Start(onRecord); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(2 * time.Second) })
	return c
}

func TestCallRoundTrip(t *testing.T) {
	c := start(t, buildFakePi(t), nil)
	resp, err := c.Call(context.Background(), Record{"type": "get_state"}, 10*time.Second)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if data := resp.Obj("data"); data.Str("sessionId") != "fake-session-1" {
		t.Fatalf("unexpected data: %v", data)
	}
}

// pi dying without answering must fail the call, not hang until the timeout.
func TestChildExitMidCall(t *testing.T) {
	c := start(t, buildFakePi(t), nil)
	started := time.Now()
	_, err := c.Call(context.Background(), Record{"type": "prompt", "message": "exit:now"}, 30*time.Second)
	if err == nil {
		t.Fatal("expected an error when pi exits mid-call")
	}
	if time.Since(started) > 10*time.Second {
		t.Fatalf("waited %s for a dead child", time.Since(started))
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done not closed after the child exited")
	}
}

// The records written immediately before exit must not be lost (the pipe is ours, not
// os/exec's, which Wait would close).
func TestFinalRecordsSurviveExit(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	c := start(t, buildFakePi(t), func(r Record) {
		mu.Lock()
		seen = append(seen, r.Str("type")+"|"+r.Str("value"))
		mu.Unlock()
	})
	if _, err := c.Call(context.Background(), Record{"type": "prompt", "message": "final:now"}, 10*time.Second); err != nil {
		t.Fatalf("call: %v", err)
	}
	<-c.Done()
	time.Sleep(100 * time.Millisecond) // let the reader drain

	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, s := range seen {
		if s == "note|the last record" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the record written just before exit was lost: %v", seen)
	}
}

// Garbage lines are counted and skipped, and the stream keeps working.
func TestMalformedLines(t *testing.T) {
	c := start(t, buildFakePi(t), nil)
	for _, msg := range []string{"garbage:1"} {
		if _, err := c.Call(context.Background(), Record{"type": "prompt", "message": msg}, 10*time.Second); err != nil {
			t.Fatalf("%s: %v", msg, err)
		}
	}
	// The dropped counter is updated by the reader goroutine, which runs after the reply.
	deadline := time.Now().Add(3 * time.Second)
	for c.Dropped() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if c.Dropped() < 2 {
		t.Fatalf("dropped = %d, want at least 2 (the garbage command's two lines)", c.Dropped())
	}
	if _, err := c.Call(context.Background(), Record{"type": "get_state"}, 10*time.Second); err != nil {
		t.Fatalf("stream unusable after bad lines: %v", err)
	}
}

// A reply that arrives after the timeout is dropped, not delivered to a later call.
func TestLateReplyIsDropped(t *testing.T) {
	c := start(t, buildFakePi(t), nil)
	if _, err := c.Call(context.Background(), Record{"type": "delay", "ms": 500}, 50*time.Millisecond); err == nil {
		t.Fatal("expected a timeout")
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := c.Call(context.Background(), Record{"type": "get_state"}, 10*time.Second); err != nil {
		t.Fatalf("later call broke: %v", err)
	}
}

// A record larger than the reader's buffer must still arrive: a long command in a permission
// dialog used to vanish here, leaving a dialog nobody could answer.
func TestLongRecordIsDelivered(t *testing.T) {
	c := start(t, buildFakePi(t), nil)
	if _, err := c.Call(context.Background(), Record{"type": "prompt", "message": "oversized:1"}, 10*time.Second); err != nil {
		t.Fatalf("oversized: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for c.Longest() < 200000 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if c.Longest() < 200000 {
		t.Fatalf("longest record seen = %d bytes, want the 200000-byte line delivered", c.Longest())
	}
	if c.Dropped() != 0 {
		t.Fatalf("dropped = %d, want 0", c.Dropped())
	}
}

// Over maxRecord the record is dropped whole, and the next one still parses.
func TestReadLineResynchronises(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString(strings.Repeat("x", maxRecord+1024))
	buf.WriteString("\n")
	buf.WriteString(`{"type":"note"}` + "\n")
	br := bufio.NewReader(&buf)

	line, tooLong, err := readLine(br)
	if err != nil || !tooLong || len(line) != 0 {
		t.Fatalf("first read = (%d bytes, tooLong=%v, %v), want a dropped oversized line", len(line), tooLong, err)
	}
	line, tooLong, err = readLine(br)
	if err != nil || tooLong {
		t.Fatalf("second read: tooLong=%v err=%v", tooLong, err)
	}
	if string(trimLF(line)) != `{"type":"note"}` {
		t.Fatalf("resync read %q", line)
	}
}
