package rpc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func buildFakePi(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fakepi")
	if runtime.GOOS == "windows" {
		bin += ".exe" // Windows will not exec a file without the extension
	}
	cmd := exec.Command("go", "build", "-o", bin, "../../testdata/fakepi")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fakepi: %v\n%s", err, out)
	}
	return bin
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
	if data := resp.Obj("data"); data.Str("sessionId") != "fake-session" {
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

// Garbage and oversized lines are counted and skipped, and the stream keeps working.
func TestMalformedLines(t *testing.T) {
	c := start(t, buildFakePi(t), nil)
	for _, msg := range []string{"garbage:1", "oversized:1"} {
		if _, err := c.Call(context.Background(), Record{"type": "prompt", "message": msg}, 10*time.Second); err != nil {
			t.Fatalf("%s: %v", msg, err)
		}
	}
	// The dropped counter is updated by the reader goroutine, which runs after the reply.
	deadline := time.Now().Add(3 * time.Second)
	for c.Dropped() < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if c.Dropped() < 3 {
		t.Fatalf("dropped = %d, want at least 3 (2 garbage + 1 oversized)", c.Dropped())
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
