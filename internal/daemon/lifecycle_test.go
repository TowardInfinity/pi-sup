package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// pi answers "prompt accepted" before agent_start, so a wait straight after prompt must not see
// idle and return at once.
func TestWaitAfterPromptDoesNotReturnIdle(t *testing.T) {
	d, _ := startDaemon(t, buildFakePi(t))
	if _, err := d.Prompt(context.Background(), "run npm test", ""); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	st, err := d.Wait(context.Background(), "settled", 10*time.Second)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if st.State == "idle" {
		t.Fatalf("wait returned idle before the run started (run_pending=%v)", st.RunPending)
	}
	if len(st.Pending) == 0 {
		t.Fatalf("wait should have ended on the permission dialog, state=%q", st.State)
	}
}

// A permission dialog ends a "settled" wait: otherwise prompt → wait → answer leaves the
// supervisor waiting out the full timeout.
func TestSettledReturnsOnDialog(t *testing.T) {
	d, _ := startDaemon(t, buildFakePi(t))
	if _, err := d.Prompt(context.Background(), "run npm test", ""); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	done := make(chan Status, 1)
	go func() {
		st, _ := d.Wait(context.Background(), "settled", 15*time.Second)
		done <- st
	}()
	select {
	case st := <-done:
		if st.State != "waiting-on-dialog" {
			t.Fatalf("state = %q, want waiting-on-dialog", st.State)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("wait did not return when the dialog opened")
	}
}

// Once pi settles, a dialog nobody answered can never be answered: it must not stay pending and
// wedge status and the nudger forever.
func TestDialogsExpireOnSettle(t *testing.T) {
	d := New(Config{Gate: "ask-all", Name: "t", Bin: buildFakePi(t), Dir: t.TempDir(), StateDir: t.TempDir()})
	d.handle(rpcRecord("extension_ui_request", map[string]any{
		"id": "dlg-1", "method": "select", "title": "Permission required", "options": []any{"Allow", "Deny"},
	}))
	if len(d.Status().Pending) != 1 {
		t.Fatalf("dialog not recorded: %+v", d.Status().Pending)
	}
	d.handle(rpcRecord("agent_settled", nil))
	if n := len(d.Status().Pending); n != 0 {
		t.Fatalf("%d dialogs still pending after settle", n)
	}
	all := d.Dialogs()
	if len(all) != 1 || all[0].Status != "expired" {
		t.Fatalf("dialog status = %+v, want expired", all)
	}
	if _, err := d.Answer("dlg-1", "deny"); err == nil {
		t.Fatal("an expired dialog must not be answerable")
	}
}

// Stop must bring pi down before the daemon reports done, and remove the state file.
func TestStopClosesPiFirst(t *testing.T) {
	bin := buildFakePi(t)
	stateDir := t.TempDir()
	d := New(Config{Gate: "ask-all", Name: "t4", Bin: bin, Dir: t.TempDir(), StateDir: stateDir})
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	d.Stop("test")
	select {
	case <-d.Done():
	default:
		t.Fatal("Done not closed after Stop")
	}
	select {
	case <-d.rpcClient().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("pi was still running after Stop returned")
	}
	if _, err := readState(StatePath(stateDir, "t4")); err == nil {
		t.Fatal("state file left behind")
	}
}

// `last` must return the whole reply, not the 160-character preview `log` shows.
func TestLastAssistantText(t *testing.T) {
	d := New(Config{Gate: "ask-all", Name: "t", Bin: "pi", Dir: t.TempDir(), StateDir: t.TempDir()})
	long := strings.Repeat("detail ", 100)
	d.handle(rpcRecord("message_end", map[string]any{
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": long}}},
	}))
	got := d.LastAssistantText()
	if strings.TrimSpace(got) != strings.TrimSpace(long) {
		t.Fatalf("last assistant text = %q (len %d), want len %d", got, len(got), len(long))
	}
}

func rpcRecord(typ string, fields map[string]any) map[string]any {
	r := map[string]any{"type": typ}
	for k, v := range fields {
		r[k] = v
	}
	return r
}

// One name, one daemon: the second Start must fail before it spawns a pi, and the name must
// be free again once the first daemon is gone.
func TestSecondDaemonForANameIsRefused(t *testing.T) {
	bin := buildFakePi(t)
	stateDir := t.TempDir()
	cfg := Config{Gate: "ask-all", Name: "dup", Bin: bin, Dir: t.TempDir(), StateDir: stateDir}

	first := New(cfg)
	if err := first.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	second := New(cfg)
	if err := second.Start(context.Background()); !errors.Is(err, ErrAlreadyRunning) {
		second.Shutdown()
		t.Fatalf("second Start = %v, want ErrAlreadyRunning", err)
	}
	if second.rpcClient() != nil {
		t.Fatal("the refused daemon spawned a pi anyway")
	}
	first.Shutdown()

	third := New(cfg)
	if err := third.Start(context.Background()); err != nil {
		t.Fatalf("start after the first stopped: %v", err)
	}
	third.Shutdown()
}

func TestValidName(t *testing.T) {
	for _, ok := range []string{"pi", "agent-a", "wt_2", "v1.2"} {
		if ValidName(ok) != nil {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "../x", "a/b", `a\b`, ".hidden", "sp ace", strings.Repeat("x", 65)} {
		if ValidName(bad) == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

// A long streamed reply is one message_update per delta. They must not push the last finished
// reply, or the tool calls before it, out of the event ring.
func TestStreamingDeltasDoNotFloodTheLog(t *testing.T) {
	d := New(Config{Gate: "ask-all", Name: "t", Bin: "pi", Dir: t.TempDir(), StateDir: t.TempDir()})
	d.handle(rpcRecord("tool_execution_start", map[string]any{"toolName": "bash"}))
	d.handle(rpcRecord("message_end", map[string]any{
		"message": map[string]any{"role": "assistant", "content": "first reply"},
	}))
	for i := 0; i < 2*maxEvents; i++ {
		d.handle(rpcRecord("message_update", map[string]any{
			"message": map[string]any{"role": "assistant", "content": "partial"},
		}))
	}
	if got := d.LastAssistantText(); got != "first reply" {
		t.Fatalf("last = %q, want the finished reply", got)
	}
	if got := d.Log(0); len(got) != 3 || got[0].Str("type") != "tool_execution_start" {
		t.Fatalf("log has %d records, first %q; want the tool call kept and deltas coalesced", len(got), got[0].Str("type"))
	}
}

// A reply over the ring's per-record bound must still be what `last` returns, not the one before.
func TestLastIsTheNewestReplyEvenWhenLong(t *testing.T) {
	d := New(Config{Gate: "ask-all", Name: "t", Bin: "pi", Dir: t.TempDir(), StateDir: t.TempDir()})
	d.handle(rpcRecord("message_end", map[string]any{"message": map[string]any{"role": "assistant", "content": "old"}}))
	long := strings.Repeat("x", 100<<10)
	d.handle(rpcRecord("message_end", map[string]any{"message": map[string]any{"role": "assistant", "content": long}}))
	if got := d.LastAssistantText(); got != long {
		t.Fatalf("last returned %d bytes, want the %d-byte newest reply", len(got), len(long))
	}
}

// watch follows the log by seq: it gets each record once, waits for the next one, and learns
// when records it never saw fell out of the ring.
func TestEventsSince(t *testing.T) {
	d := New(Config{Gate: "ask-all", Name: "t", Bin: "pi", Dir: t.TempDir(), StateDir: t.TempDir()})
	if page := d.EventsSince(context.Background(), 0, 0, 10*time.Millisecond); len(page.Events) != 0 || page.Next != 0 {
		t.Fatalf("empty log: %+v", page)
	}
	d.handle(rpcRecord("agent_start", nil))
	d.handle(rpcRecord("message_update", nil))
	d.handle(rpcRecord("message_update", nil)) // merged into the one before
	d.handle(rpcRecord("agent_end", nil))
	page := d.EventsSince(context.Background(), 0, 0, time.Second)
	if len(page.Events) != 3 || page.Next != 3 || page.Dropped {
		t.Fatalf("first page: %+v", page)
	}
	if page.Events[2].Str("type") != "agent_end" {
		t.Fatalf("order: %+v", page.Events)
	}

	got := make(chan Events, 1)
	go func() { got <- d.EventsSince(context.Background(), page.Next, 0, 5*time.Second) }()
	time.Sleep(50 * time.Millisecond)
	d.handle(rpcRecord("agent_settled", nil))
	select {
	case p := <-got:
		if len(p.Events) != 1 || p.Events[0].Str("type") != "agent_settled" || p.Next != 4 {
			t.Fatalf("long poll: %+v", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the long poll did not wake on a new record")
	}

	for i := 0; i < maxEvents+10; i++ {
		d.handle(rpcRecord("tool_execution_start", nil))
	}
	p := d.EventsSince(context.Background(), 4, 0, time.Second)
	if !p.Dropped || len(p.Events) != maxEvents {
		t.Fatalf("after overflow: dropped=%v n=%d", p.Dropped, len(p.Events))
	}
	if tail := d.EventsSince(context.Background(), 0, 5, time.Second); len(tail.Events) != 5 {
		t.Fatalf("n=5 gave %d", len(tail.Events))
	}
}
