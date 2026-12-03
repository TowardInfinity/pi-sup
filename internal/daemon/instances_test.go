package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func startNamed(t *testing.T, bin, stateDir, name string) *Daemon {
	t.Helper()
	d := New(Config{Gate: "ask-all", Name: name, Bin: bin, Dir: t.TempDir(), StateDir: stateDir})
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	t.Cleanup(d.Shutdown)
	waitFor(t, name+" ready", func() bool { return d.Status().Ready })
	return d
}

func TestNamesAndWaitAny(t *testing.T) {
	bin := buildFakePi(t)
	stateDir := t.TempDir()
	startNamed(t, bin, stateDir, "a")
	b := startNamed(t, bin, stateDir, "b")
	// a crashed daemon's leftover and a file that is not a state file
	for _, f := range []string{"ghost.state.json", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(stateDir, f), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	names, err := Names(stateDir)
	if err != nil || !slices.Equal(names, []string{"a", "b", "ghost"}) {
		t.Fatalf("names = %v, %v", names, err)
	}
	if _, err := WaitAny(stateDir, names, "settled", 5*time.Second); !errors.Is(err, ErrNothingToWaitFor) {
		t.Fatalf("all idle: got %v, want ErrNothingToWaitFor", err)
	}

	// b works for a while, then asks: the wait must skip idle a and end on b's dialog
	if _, err := b.Prompt(context.Background(), "slow: build it", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "b working", func() bool { return b.Status().State == "working" })
	resp, err := WaitAny(stateDir, names, "settled", 10*time.Second)
	if err != nil || !resp.OK {
		t.Fatalf("wait any: %+v, %v", resp, err)
	}
	data, _ := resp.Data.(map[string]any)
	if data["name"] != "b" || data["state"] != "waiting-on-dialog" {
		t.Fatalf("wait any ended on %v in state %v, want b waiting-on-dialog", data["name"], data["state"])
	}

	if n, err := Names(filepath.Join(stateDir, "missing")); err != nil || n != nil {
		t.Fatalf("missing state dir: %v, %v", n, err)
	}
}
