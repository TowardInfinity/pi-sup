package daemon

import (
	"context"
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
	d := New(Config{Name: "t", Bin: buildFakePi(t), Dir: t.TempDir(), StateDir: t.TempDir()})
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
	d := New(Config{Name: "t4", Bin: bin, Dir: t.TempDir(), StateDir: stateDir})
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
	d := New(Config{Name: "t", Bin: "pi", Dir: t.TempDir(), StateDir: t.TempDir()})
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
