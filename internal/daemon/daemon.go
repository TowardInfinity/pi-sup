// Package daemon owns one pi process in RPC mode and serves a small control protocol so a
// supervising agent can drive it with one-shot CLI calls.
//
// Why a daemon: pi's stdin is a pipe. A one-shot wrapper could only talk to pi for the
// lifetime of that wrapper, so the protocol requests, the permission dialogs and the event
// stream would all be lost between calls. The daemon holds the pipe; the CLI connects.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/policy"
	"github.com/TowardInfinity/pi-sup/internal/rpc"
)

const (
	// maxEvents bounds the summarised event ring `log` reads from.
	maxEvents = 500
	// maxLastText bounds the reply `last` returns.
	maxLastText = 1 << 20
)

func boundText(s string) string {
	if len(s) <= maxLastText {
		return s
	}
	return s[:maxLastText] + "\n[truncated by pi-sup]"
}

// Config is everything the daemon needs; it is also what `start` serialises into the state file.
type Config struct {
	Name       string   `json:"name"`
	Bin        string   `json:"bin"`
	Args       []string `json:"args,omitempty"`
	Dir        string   `json:"dir"`
	StateDir   string   `json:"state_dir"`
	IdleMin    int      `json:"idle_min,omitempty"`
	Nudge      string   `json:"nudge,omitempty"`
	NoAutoDeny bool     `json:"no_auto_deny,omitempty"`
}

// Dialog is one pending (or answered) permission request from pi.
type Dialog struct {
	ID       string    `json:"id"`
	Method   string    `json:"method"` // select | confirm | input | editor
	Title    string    `json:"title,omitempty"`
	Message  string    `json:"message,omitempty"`
	Options  []string  `json:"options,omitempty"`
	OpenedAt time.Time `json:"opened_at"`
	Denied   string    `json:"denylist_match,omitempty"`
	Status   string    `json:"status"` // pending | answered | auto-denied
	Answer   string    `json:"answer,omitempty"`
}

// Status is the snapshot the CLI prints.
type Status struct {
	Name          string    `json:"name"`
	PID           int       `json:"pid"`
	Model         string    `json:"model,omitempty"`
	SessionID     string    `json:"session_id,omitempty"`
	Ready         bool      `json:"ready"`
	RunPending    bool      `json:"run_pending"`
	TimedOut      bool      `json:"timed_out,omitempty"`
	Streaming     bool      `json:"streaming"`
	Queued        int       `json:"queued"`
	LastEvent     string    `json:"last_event,omitempty"`
	LastEventAt   time.Time `json:"last_event_at,omitempty"`
	IdleSeconds   float64   `json:"idle_seconds"`
	State         string    `json:"state"` // working | idle | waiting-on-dialog | exited
	Prompts       int       `json:"prompts_sent"`
	Nudges        int       `json:"nudges_sent"`
	Pending       []Dialog  `json:"pending_dialogs"`
	AnsweredCount int       `json:"answered_dialogs"`
}

// Daemon holds the child process and the state built from its event stream.
type Daemon struct {
	cfg    Config
	client *rpc.Client

	mu       sync.Mutex
	model    string
	session  string
	stream   bool
	queued   int
	lastEvt  string
	lastAt   time.Time
	lastAct  time.Time
	prompts  int
	nudges   int
	events   []rpc.Record
	lastText string // the newest assistant reply, kept outside the ring so eviction cannot lose it
	dialogs  map[string]*Dialog
	answered int
	ready    bool
	// runPending is true from an accepted prompt until agent_settled: pi's "started" reply
	// arrives before agent_start, so without it a wait right after prompt would see idle.
	runPending bool

	waiters map[chan struct{}]struct{}

	lock      *os.File // held for the daemon's lifetime: one daemon per name
	ln        net.Listener
	token     string
	statePath string
	logPath   string
	done      chan struct{}
	stopOnce  sync.Once
	doneOnce  sync.Once
	err       error
}

// New prepares a daemon; nothing runs until Start.
func New(cfg Config) *Daemon {
	if cfg.Name == "" {
		cfg.Name = "pi"
	}
	if cfg.Bin == "" {
		cfg.Bin = "pi"
	}
	if cfg.StateDir == "" {
		cfg.StateDir = DefaultStateDir()
	}
	return &Daemon{
		cfg:       cfg,
		dialogs:   make(map[string]*Dialog),
		waiters:   make(map[chan struct{}]struct{}),
		done:      make(chan struct{}),
		statePath: StatePath(cfg.StateDir, cfg.Name),
		logPath:   filepath.Join(cfg.StateDir, cfg.Name+".log"),
	}
}

// DefaultStateDir is where the state file and log live.
func DefaultStateDir() string {
	if v := os.Getenv("PI_SUP_STATE"); v != "" {
		return v
	}
	if v := os.Getenv("XDG_STATE_HOME"); v != "" {
		return filepath.Join(v, "pi-sup")
	}
	if v := os.Getenv("LOCALAPPDATA"); v != "" {
		return filepath.Join(v, "pi-sup")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "pi-sup")
}

// StatePath is the per-instance state file.
func StatePath(dir, name string) string { return filepath.Join(dir, name+".state.json") }

// ErrAlreadyRunning means another daemon holds this name's lock.
var ErrAlreadyRunning = errors.New("a pi-sup daemon with this name is already running")

// ErrBadName rejects a name that would not stay a plain file name inside the state directory.
var ErrBadName = errors.New("name must be 1-64 characters from A-Z a-z 0-9 . _ - and not start with a dot")

// ValidName reports whether name is safe to use in the state directory's file names.
func ValidName(name string) error {
	if name == "" || len(name) > 64 || name[0] == '.' {
		return ErrBadName
	}
	for _, r := range name {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
		if !ok {
			return ErrBadName
		}
	}
	return nil
}

// Start launches pi and the control listener.
func (d *Daemon) Start(ctx context.Context) error {
	if err := ValidName(d.cfg.Name); err != nil {
		return err
	}
	// 0700: the state file holds the control token and the logs hold commands.
	if err := os.MkdirAll(d.cfg.StateDir, 0o700); err != nil {
		return err
	}
	// The lock comes before pi: two `start`s racing for one name both passed the CLI's
	// is-it-running check, and the loser's pi ran on with its state file overwritten.
	lock, err := lockFile(filepath.Join(d.cfg.StateDir, d.cfg.Name+".lock"))
	if err != nil {
		return err
	}
	d.lock = lock
	started := false
	defer func() {
		if !started {
			d.releaseLock()
		}
	}()

	client, err := rpc.New(rpc.Options{Bin: d.cfg.Bin, Args: d.cfg.Args, Dir: d.cfg.Dir})
	if err != nil {
		return err
	}
	// Publish the client before the reader goroutine can call back into us.
	d.mu.Lock()
	d.client = client
	d.mu.Unlock()
	if err := client.Start(d.handle); err != nil {
		return err
	}
	// From here pi runs: every early return below must stop it.

	go d.drainStderr()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = client.Close(2 * time.Second)
		client.KillProcessGroup()
		return err
	}
	d.ln = ln
	d.token = randomToken()

	port := ln.Addr().(*net.TCPAddr).Port
	sf := stateFile{Port: port, Token: d.token, PID: client.PID(), Name: d.cfg.Name, Dir: d.cfg.Dir, StartedAt: time.Now()}
	if err := writeState(d.statePath, sf); err != nil {
		// pi is already running: leaving it would orphan it (darwin has no Pdeathsig).
		_ = ln.Close()
		_ = client.Close(2 * time.Second)
		client.KillProcessGroup()
		return err
	}
	started = true

	// Ask who we are talking to. A big extension set can take a long time to load, so retry with
	// backoff instead of giving up and leaving ready=false forever even though pi is fine.
	go func() {
		backoff := time.Second
		for {
			select {
			case <-d.done:
				return
			case <-client.Done():
				return
			default:
			}
			resp, err := client.Call(ctx, rpc.Record{"type": "get_state"}, 15*time.Second)
			if err == nil {
				if data := resp.Obj("data"); data != nil {
					d.mu.Lock()
					if m := data.Obj("model"); m != nil {
						d.model = m.Str("id")
					}
					d.session = data.Str("sessionId")
					d.ready = true
					d.mu.Unlock()
					d.broadcast()
					return
				}
			}
			d.logf("get_state retry in %s: %v", backoff, err)
			select {
			case <-d.done:
				return
			case <-time.After(backoff):
			}
			if backoff < 15*time.Second {
				backoff *= 2
			}
		}
	}()

	go d.serve()
	if d.cfg.IdleMin > 0 {
		go d.nudgeLoop()
	}
	go func() {
		<-client.Done()
		// pi's own exit status is the single most useful line in the log when a run stops
		// for no visible reason; before this it was collected and thrown away.
		if err := client.Err(); err != nil {
			d.shutdown("pi exited: " + err.Error())
			return
		}
		d.shutdown("pi exited")
	}()
	return nil
}

// Done is closed when the daemon has stopped.
func (d *Daemon) Done() <-chan struct{} { return d.done }

// Shutdown stops pi, then the daemon.
func (d *Daemon) Shutdown() { d.Stop("stopped") }

// Stop closes the control port first (so no new caller sees a half-dead daemon), then winds pi
// down, and only then signals done — the process must not exit while pi is still alive, or pi
// is left running with nothing supervising it.
func (d *Daemon) Stop(reason string) {
	d.closePort(reason)
	if c := d.rpcClient(); c != nil {
		_ = c.Close(15 * time.Second)
		// pi is gone, but the processes it started are in its process group and would
		// otherwise outlive it, unsupervised.
		c.KillProcessGroup()
	}
	d.finish()
}

// closePort stops accepting connections and removes the state file; idempotent.
func (d *Daemon) closePort(reason string) {
	d.stopOnce.Do(func() {
		d.logf("shutdown: %s", reason)
		if d.ln != nil {
			_ = d.ln.Close()
		}
		_ = os.Remove(d.statePath)
	})
}

// finish signals completion; separate from closePort so the exit happens after pi is gone.
func (d *Daemon) finish() {
	d.doneOnce.Do(func() {
		d.releaseLock()
		close(d.done)
	})
}

func (d *Daemon) releaseLock() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lock != nil {
		_ = d.lock.Close()
		d.lock = nil
	}
}

// shutdown is the path taken when pi dies on its own: nothing left to close.
func (d *Daemon) shutdown(reason string) {
	d.closePort(reason)
	d.finish()
}

func (d *Daemon) rpcClient() *rpc.Client {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.client
}

func (d *Daemon) logf(format string, args ...any) {
	f, err := os.OpenFile(d.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s [%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), d.cfg.Name, fmt.Sprintf(format, args...))
}

func (d *Daemon) drainStderr() {
	c := d.rpcClient()
	if c == nil {
		return
	}
	buf := make([]byte, 4096)
	for {
		n, err := c.Stderr().Read(buf)
		if n > 0 {
			line := strings.TrimSpace(string(buf[:n]))
			if line != "" {
				d.logf("pi stderr: %s", line)
			}
		}
		if err != nil {
			return
		}
	}
}

// handle is called on the reader goroutine for every record; it must not block.
func (d *Daemon) handle(rec rpc.Record) {
	typ := rec.Str("type")

	d.mu.Lock()
	d.lastEvt = typ
	d.lastAt = time.Now()
	d.lastAct = time.Now()
	// Store a summary, not the record: a system-prompt message carries the whole tool schema
	// and would make `log` useless and the ring buffer expensive.
	sum := summarize(rec)
	if typ == "message_update" && len(d.events) > 0 && d.events[len(d.events)-1].Str("type") == "message_update" {
		// One record per streamed delta would push everything else out of the ring within
		// one long reply; the newest partial says all the older ones did.
		d.events[len(d.events)-1] = sum
	} else {
		d.events = append(d.events, sum)
	}
	if typ == "message_end" {
		if msg := rec.Obj("message"); msg != nil && msg.Str("role") == "assistant" {
			if t := textOf(msg); strings.TrimSpace(t) != "" {
				d.lastText = boundText(t)
			}
		}
	}
	if len(d.events) > maxEvents {
		d.events = d.events[len(d.events)-maxEvents:]
	}
	switch typ {
	case "agent_start", "turn_start":
		d.stream = true
		d.runPending = true
	case "agent_end":
		d.stream = false
		// A retrying run is not idle yet: only agent_settled ends supervision of the run.
		if !rec.Bool("willRetry") {
			d.runPending = false
		}
	case "agent_settled":
		d.stream = false
		d.queued = 0
		d.runPending = false
		d.expireDialogsLocked("expired: agent settled")
	case "queue_update", "queue":
		d.queued = len(rec.Strs("queue"))
	}
	if typ == "extension_ui_request" {
		d.openDialogLocked(rec)
	}
	d.mu.Unlock()

	if typ == "extension_ui_request" || typ == "agent_settled" || typ == "agent_end" {
		d.broadcast()
	}
}

func (d *Daemon) openDialogLocked(rec rpc.Record) {
	method := rec.Str("method")
	switch method {
	case "select", "confirm", "input", "editor":
	default:
		return // notify / setStatus / setWidget … are fire-and-forget
	}
	id := rec.Str("id")
	if id == "" {
		d.logf("dropping a %s dialog with no id", method)
		return
	}
	if _, dup := d.dialogs[id]; dup {
		d.logf("dropping a duplicate dialog id %s", id)
		return
	}
	dg := &Dialog{
		ID:       id,
		Method:   method,
		Title:    rec.Str("title"),
		Message:  rec.Str("message"),
		Options:  rec.Strs("options"),
		OpenedAt: time.Now(),
		Status:   "pending",
	}
	d.dialogs[dg.ID] = dg
	d.pruneDialogsLocked()

	if d.cfg.NoAutoDeny {
		return
	}
	// The same text buildAnswer checks, options included, so a command cannot reach the
	// supervisor through a field auto-deny never read.
	if m := policy.Match(dialogText(*dg)); m != "" {
		dg.Denied = m
		dg.Status = "auto-denied"
		dg.Answer = "denied"
		payload := denyValue(dg)
		go d.respond(dg.ID, payload)
		d.logf("auto-denied dialog %s (denylist): %s", dg.ID, oneLine(dg.Title))
	}
}

func denyValue(dg *Dialog) map[string]any {
	switch dg.Method {
	case "confirm":
		return map[string]any{"type": "extension_ui_response", "id": dg.ID, "confirmed": false}
	case "select":
		// The same classifier the deny alias uses: a substring test for "deny" once picked
		// "Allow, never deny again".
		if o, err := pickRefusal(dg.Options); err == nil {
			return map[string]any{"type": "extension_ui_response", "id": dg.ID, "value": o}
		}
	}
	return map[string]any{"type": "extension_ui_response", "id": dg.ID, "cancelled": true}
}

func (d *Daemon) respond(id string, payload map[string]any) {
	c := d.rpcClient()
	if c == nil {
		return
	}
	if err := c.Write(rpc.Record(payload)); err != nil {
		d.logf("answer %s failed: %v", id, err)
	}
	d.broadcast()
}

// expireDialogsLocked marks every open dialog expired: pi settled, aborted, or restarted, so
// nothing will ever answer them and leaving them pending would wedge status and the nudger.
func (d *Daemon) expireDialogsLocked(reason string) {
	for _, dg := range d.dialogs {
		if dg.Status == "pending" {
			dg.Status = "expired"
			dg.Answer = reason
			d.logf("dialog %s expired: %s", dg.ID, reason)
		}
	}
}

// pruneDialogsLocked keeps the dialog map bounded, dropping the oldest finished ones first.
func (d *Daemon) pruneDialogsLocked() {
	const keep = 200
	if len(d.dialogs) <= keep {
		return
	}
	finished := make([]*Dialog, 0, len(d.dialogs))
	for _, dg := range d.dialogs {
		if dg.Status != "pending" {
			finished = append(finished, dg)
		}
	}
	sortDialogsByAge(finished)
	for _, dg := range finished {
		if len(d.dialogs) <= keep {
			return
		}
		delete(d.dialogs, dg.ID)
	}
}

func sortDialogsByAge(list []*Dialog) {
	sort.Slice(list, func(i, j int) bool { return list[i].OpenedAt.Before(list[j].OpenedAt) })
}

func (d *Daemon) broadcast() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for ch := range d.waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// ---------------------------------------------------------------------------------------------
// operations
// ---------------------------------------------------------------------------------------------

// Status snapshots the current state.
func (d *Daemon) Status() Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.statusLocked()
}

func (d *Daemon) statusLocked() Status {
	st := Status{
		Name:          d.cfg.Name,
		Model:         d.model,
		SessionID:     d.session,
		Streaming:     d.stream,
		Queued:        d.queued,
		LastEvent:     d.lastEvt,
		LastEventAt:   d.lastAt,
		Prompts:       d.prompts,
		Nudges:        d.nudges,
		Ready:         d.ready,
		RunPending:    d.runPending,
		AnsweredCount: d.answered,
	}
	if c := d.client; c != nil {
		st.PID = c.PID()
	}
	if !d.lastAct.IsZero() {
		st.IdleSeconds = time.Since(d.lastAct).Seconds()
	}
	select {
	case <-d.done:
		st.State = "exited"
	default:
		switch {
		case len(d.pendingLocked()) > 0:
			st.State = "waiting-on-dialog"
		case d.stream || d.runPending:
			st.State = "working"
		default:
			st.State = "idle"
		}
	}
	st.Pending = d.pendingLocked()
	return st
}

func (d *Daemon) pendingLocked() []Dialog {
	out := make([]Dialog, 0, len(d.dialogs))
	for _, dg := range d.dialogs {
		if dg.Status == "pending" {
			out = append(out, *dg)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OpenedAt.Before(out[j].OpenedAt) })
	return out
}

// Dialogs lists every dialog the daemon has seen, newest last.
func (d *Daemon) Dialogs() []Dialog {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]Dialog, 0, len(d.dialogs))
	for _, dg := range d.dialogs {
		out = append(out, *dg)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OpenedAt.Before(out[j].OpenedAt) })
	return out
}

// Prompt sends a user prompt. During a run the caller must say how to queue it.
func (d *Daemon) Prompt(ctx context.Context, message, behavior string) (rpc.Record, error) {
	c := d.rpcClient()
	if c == nil {
		return nil, errors.New("pi is not running")
	}

	// runPending goes up before the prompt is written, not after the reply: pi can send the
	// reply and the whole run, agent_settled included, before this goroutine runs again, and a
	// flag raised after that is never lowered.
	d.mu.Lock()
	streaming := d.stream
	if streaming && behavior == "" {
		d.mu.Unlock()
		return nil, fmt.Errorf("pi is streaming; pass behavior=steer or behavior=followUp")
	}
	wasPending := d.runPending
	d.runPending = true
	d.mu.Unlock()

	cmd := rpc.Record{"type": "prompt", "message": message}
	if streaming {
		cmd["streamingBehavior"] = behavior
	}
	resp, err := c.Call(ctx, cmd, 60*time.Second)
	if err != nil {
		d.mu.Lock()
		d.runPending = wasPending
		d.mu.Unlock()
		return nil, err
	}
	d.mu.Lock()
	d.prompts++
	d.lastAct = time.Now()
	d.mu.Unlock()
	d.broadcast()
	return resp, nil
}

// Steer queues a steering message during a run.
func (d *Daemon) Steer(ctx context.Context, message string) (rpc.Record, error) {
	c := d.rpcClient()
	if c == nil {
		return nil, errors.New("pi is not running")
	}
	resp, err := c.Call(ctx, rpc.Record{"type": "steer", "message": message}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.lastAct = time.Now()
	d.mu.Unlock()
	return resp, nil
}

// Abort cancels the current run.
func (d *Daemon) Abort(ctx context.Context) (rpc.Record, error) {
	c := d.rpcClient()
	if c == nil {
		return nil, errors.New("pi is not running")
	}
	return c.Call(ctx, rpc.Record{"type": "abort"}, 30*time.Second)
}

// ErrNoDialog and ErrPolicy are the refusals the CLI maps to exit codes.
var (
	ErrNoDialog = fmt.Errorf("no such dialog pending")
	ErrPolicy   = fmt.Errorf("refused by policy")
	ErrUsage    = fmt.Errorf("bad answer")
)

// AnswerOpts is one answer to one dialog.
type AnswerOpts struct {
	Choice string // index, exact option, or alias (once, session, allow, deny, stop, yes, no)
	Value  string // for input/editor dialogs
	Cancel bool   // dismiss the dialog: always allowed, always safe
}

// Answer answers one dialog with a choice.
func (d *Daemon) Answer(id, choice string) (Dialog, error) {
	return d.AnswerWith(id, AnswerOpts{Choice: choice})
}

// AnswerWith answers one dialog.
//
// The safety rule is deny-by-default: when the dialog matches the denylist, or carries no text at
// all, the only answers accepted are deny-shaped ones (or a cancel). Checking "does the chosen
// option contain the word allow" was the wrong way round — an option worded "Yes", "Run" or
// "Approve" would have slipped through.
//
// The claim is atomic: the dialog is marked "answering" under the same lock that finds it
// pending, so two concurrent answers cannot both reach pi, and a failed write puts it back.
func (d *Daemon) AnswerWith(id string, opts AnswerOpts) (Dialog, error) {
	d.mu.Lock()
	dg, ok := d.dialogs[id]
	if !ok || dg.Status != "pending" {
		d.mu.Unlock()
		return Dialog{}, ErrNoDialog
	}
	dg.Status = "answering" // claim it before unlocking
	snapshot := *dg
	d.mu.Unlock()

	release := func(err error) (Dialog, error) {
		d.mu.Lock()
		if cur, ok := d.dialogs[id]; ok && cur.Status == "answering" {
			cur.Status = "pending"
		}
		d.mu.Unlock()
		return snapshot, err
	}

	payload, answered, err := buildAnswer(snapshot, opts)
	if err != nil {
		return release(err)
	}

	c := d.rpcClient()
	if c == nil {
		return release(errors.New("pi is not running"))
	}
	if err := c.Write(rpc.Record(payload)); err != nil {
		return release(err)
	}

	d.mu.Lock()
	if cur, ok := d.dialogs[id]; ok {
		cur.Status = "answered"
		cur.Answer = answered
	}
	d.answered++
	d.lastAct = time.Now()
	d.mu.Unlock()

	d.logf("answered %s: %s", id, answered)
	d.broadcast()
	out := snapshot
	out.Status = "answered"
	out.Answer = answered
	return out, nil
}

// dialogText is every piece of text a dialog carries, so a command cannot hide from the denylist
// in a field the check never looked at.
func dialogText(dg Dialog) string {
	parts := []string{dg.Title, dg.Message}
	parts = append(parts, dg.Options...)
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// wordSet splits an option into lowercase words. Substring matching is what made "Allow now"
// look like a refusal because the letters "no" appear inside it; words cannot be fooled that way.
func wordSet(s string) map[string]bool {
	set := make(map[string]bool, 8)
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) {
		set[w] = true
	}
	return set
}

// refusalWords are the words an option may use to say no. They match whole words only.
var refusalWords = []string{"deny", "denied", "decline", "reject", "refuse", "refused", "block",
	"cancel", "stop", "no", "never", "abort", "quit", "skip", "nope", "dismiss"}

// refusalRank orders refusals strongest first when an answer has to pick one of several.
var refusalRank = []string{"deny", "denied", "decline", "reject", "refuse", "block", "stop",
	"cancel", "no", "never", "abort", "quit", "skip", "nope", "dismiss"}

// elevatedHints mark an option that grants more, or grants it knowingly. A bare "once" or
// "session" alias will not pick one of these: they need the exact text or an index.
var elevatedHints = []string{"anyway", "not recommended", "i understand", "i know", "risk",
	"unblock", "bypass", "disable", "ignore", "force", "dangerous", "unsafe"}

// allowWords mark an option that grants something. An option carrying one is never a refusal,
// whatever else it says: "Allow (no sandbox)" and "Yes, never ask again" contain refusal words
// but grant the action. Wording that mixes both fails safe: it cannot pass as a deny, and
// --cancel always can.
var allowWords = []string{"allow", "allowed", "yes", "approve", "approved", "accept", "proceed",
	"permit", "grant", "trust", "always", "ok", "okay", "continue", "run", "execute", "confirm"}

// refusalShaped reports whether an option reads as a refusal.
func refusalShaped(opt string) bool {
	w := wordSet(opt)
	for _, aw := range allowWords {
		if w[aw] {
			return false
		}
	}
	for _, rw := range refusalWords {
		if w[rw] {
			return true
		}
	}
	lo := " " + strings.ToLower(strings.Join(strings.Fields(opt), " ")) + " "
	for _, ph := range []string{"not now", "no thanks"} {
		if strings.Contains(lo, ph) {
			return true
		}
	}
	return false
}

// sessionScoped reports whether an allow option grants more than one action.
func sessionScoped(opt string) bool {
	w := wordSet(opt)
	lo := strings.ToLower(opt)
	return w["session"] || w["always"] || w["again"] || w["rest"] ||
		strings.Contains(lo, "for session") || strings.Contains(lo, "from now on")
}

// elevated reports whether an allow option needs an explicit choice.
func elevated(opt string) bool {
	lo := strings.ToLower(opt)
	for _, h := range elevatedHints {
		if strings.Contains(lo, h) {
			return true
		}
	}
	return false
}

// buildAnswer turns a dialog plus an answer into the protocol payload, enforcing the policy.
func buildAnswer(dg Dialog, opts AnswerOpts) (map[string]any, string, error) {
	text := dialogText(dg)
	matched := policy.Match(text)
	unreadable := strings.TrimSpace(dg.Title) == "" && strings.TrimSpace(dg.Message) == ""

	if opts.Cancel {
		return map[string]any{"type": "extension_ui_response", "id": dg.ID, "cancelled": true}, "cancelled", nil
	}

	if dg.Method == "input" || dg.Method == "editor" {
		if opts.Value == "" {
			return nil, "", fmt.Errorf("%w: %s dialogs need --value TEXT (or --cancel)", ErrUsage, dg.Method)
		}
		if matched != "" || unreadable {
			reason := "it has no readable text"
			if matched != "" {
				reason = "it matches the denylist"
			}
			return nil, "", fmt.Errorf("%w: refusing to type into a dialog because %s; use --cancel", ErrPolicy, reason)
		}
		return map[string]any{"type": "extension_ui_response", "id": dg.ID, "value": opts.Value}, opts.Value, nil
	}

	if dg.Method == "confirm" {
		v, err := resolveYesNo(opts.Choice)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %s", ErrUsage, err)
		}
		if v && (matched != "" || unreadable) {
			reason := "the dialog has no readable text"
			if matched != "" {
				reason = "the dialog matches the denylist (" + matched + ")"
			}
			return nil, "", fmt.Errorf("%w: refusing to confirm because %s; answer no, or --cancel", ErrPolicy, reason)
		}
		return map[string]any{"type": "extension_ui_response", "id": dg.ID, "confirmed": v}, fmt.Sprint(v), nil
	}

	// select
	opt, err := resolveOption(dg.Options, opts.Choice)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s", ErrUsage, err)
	}
	if matched != "" || unreadable {
		if !refusalShaped(opt) {
			reason := "the dialog has no readable text"
			if matched != "" {
				reason = "the dialog matches the denylist (" + matched + ")"
			}
			return nil, "", fmt.Errorf("%w: only a deny answer is allowed because %s; got %q — use deny or --cancel", ErrPolicy, reason, opt)
		}
	}
	return map[string]any{"type": "extension_ui_response", "id": dg.ID, "value": opt}, opt, nil
}

func resolveYesNo(choice string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(choice)) {
	case "yes", "y", "true", "1", "allow", "once", "confirm":
		return true, nil
	case "no", "n", "false", "0", "deny", "cancel":
		return false, nil
	}
	return false, fmt.Errorf("not a yes/no answer: %q", choice)
}

// resolveOption maps a choice onto one option.
//
// The rules exist to make one promise true: a refusal alias can never select an allow, and an
// allow alias can never select a larger grant than the caller asked for.
//
//   - exact text and #index are taken as given (the caller named them);
//   - "deny" and friends may only pick an option that reads as a refusal, strongest first;
//   - "once" may only pick a single-use allow, and errors rather than fall through to a
//     session-scoped one;
//   - "session" prefers a session-scoped allow, and never picks a knowingly-risky one.
func resolveOption(options []string, choice string) (string, error) {
	c := strings.TrimSpace(choice)
	if c == "" {
		return "", errors.New("empty answer")
	}
	if strings.HasPrefix(c, "#") {
		c = strings.TrimPrefix(c, "#")
	}
	if n, err := strconv.Atoi(c); err == nil {
		if n < 0 || n >= len(options) {
			return "", fmt.Errorf("option index %d out of range (0..%d)", n, len(options)-1)
		}
		return options[n], nil
	}

	low := strings.ToLower(c)
	for _, o := range options {
		if strings.ToLower(strings.TrimSpace(o)) == low {
			return o, nil
		}
	}

	switch low {
	case "deny", "n", "no", "decline", "reject", "refuse", "block", "cancel", "abort", "quit":
		return pickRefusal(options)
	case "stop", "s":
		// Prefer an option that actually stops the agent; fall back to any refusal.
		if opt, ok := pickWord(options, "stop"); ok {
			return opt, nil
		}
		if opt, err := pickRefusal(options); err == nil {
			return opt, nil
		}
		return "", fmt.Errorf("no option reads as a stop or refusal (options: %s) — use --cancel",
			strings.Join(options, " | "))
	case "once", "allow", "y", "yes", "approve", "ok", "okay":
		return pickAllow(options, false, c)
	case "session", "always", "a":
		return pickAllow(options, true, c)
	}

	// Otherwise treat the choice as a fragment of one option's text: unique, or ambiguous.
	var hits []string
	for _, o := range options {
		if strings.Contains(strings.ToLower(o), low) {
			hits = append(hits, o)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", fmt.Errorf("no option matches %q (options: %s)", choice, strings.Join(options, " | "))
	default:
		return "", fmt.Errorf("%q is ambiguous between %s — pass the index (#0, #1, …) or the exact option",
			choice, strings.Join(hits, " | "))
	}
}

// pickWord returns the only refusal-shaped option that contains w, if there is exactly one.
func pickWord(options []string, w string) (string, bool) {
	var hits []string
	for _, o := range options {
		if refusalShaped(o) && wordSet(o)[w] {
			hits = append(hits, o)
		}
	}
	if len(hits) == 1 {
		return hits[0], true
	}
	return "", false
}

// pickRefusal returns an option that reads as a refusal. It never returns an allow.
func pickRefusal(options []string) (string, error) {
	var pool []string
	for _, o := range options {
		if refusalShaped(o) {
			pool = append(pool, o)
		}
	}
	if len(pool) == 0 {
		return "", fmt.Errorf("no option reads as a refusal (options: %s) — use --cancel to dismiss the dialog",
			strings.Join(options, " | "))
	}
	if len(pool) == 1 {
		return pool[0], nil
	}
	for _, rw := range refusalRank {
		var hits []string
		for _, o := range pool {
			if wordSet(o)[rw] {
				hits = append(hits, o)
			}
		}
		if len(hits) == 1 {
			return hits[0], nil
		}
	}
	return "", fmt.Errorf("several options read as a refusal (%s) — pass the index (#0, #1, …) or the exact option",
		strings.Join(pool, " | "))
}

// pickAllow returns an allow option. Without session, only a single-use option is acceptable:
// silently escalating "once" to "for session" is the mistake this function exists to prevent.
func pickAllow(options []string, session bool, choice string) (string, error) {
	var allow []string
	for _, o := range options {
		if refusalShaped(o) || elevated(o) {
			continue
		}
		allow = append(allow, o)
	}
	if len(allow) == 0 {
		return "", fmt.Errorf("no option reads as an allow (options: %s) — use --cancel",
			strings.Join(options, " | "))
	}

	if session {
		var scoped []string
		for _, o := range allow {
			if sessionScoped(o) {
				scoped = append(scoped, o)
			}
		}
		switch len(scoped) {
		case 1:
			return scoped[0], nil
		case 0:
			if len(allow) == 1 {
				return allow[0], nil
			}
			return "", fmt.Errorf("%q is ambiguous between %s — pass the index (#0, #1, …) or the exact option",
				choice, strings.Join(allow, " | "))
		default:
			return "", fmt.Errorf("%q is ambiguous between %s — pass the index (#0, #1, …) or the exact option",
				choice, strings.Join(scoped, " | "))
		}
	}

	var single []string
	for _, o := range allow {
		if !sessionScoped(o) {
			single = append(single, o)
		}
	}
	switch len(single) {
	case 1:
		return single[0], nil
	case 0:
		var scoped []string
		for _, o := range allow {
			if sessionScoped(o) {
				scoped = append(scoped, o)
			}
		}
		return "", fmt.Errorf("the only allow here is session-scoped (%s) — pass its index or exact text if you mean it, otherwise --cancel",
			strings.Join(scoped, " | "))
	default:
		return "", fmt.Errorf("%q is ambiguous between %s — pass the index (#0, #1, …) or the exact option",
			choice, strings.Join(single, " | "))
	}
}

// Wait blocks until the condition holds, a dialog opens, or the timeout expires.
func (d *Daemon) Wait(ctx context.Context, until string, timeout time.Duration) (Status, error) {
	if until == "" {
		until = "settled"
	}
	deadline := time.After(timeout)
	ch := make(chan struct{}, 1)
	d.mu.Lock()
	d.waiters[ch] = struct{}{}
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.waiters, ch)
		d.mu.Unlock()
	}()

	satisfied := func(st Status) bool {
		switch until {
		case "dialog":
			return len(st.Pending) > 0
		case "idle":
			return st.State == "idle"
		default: // settled: a permission dialog needs the supervisor too, so it ends the wait
			return st.State == "idle" || st.State == "waiting-on-dialog" || st.State == "exited"
		}
	}
	for {
		if st := d.Status(); satisfied(st) {
			return st, nil
		}
		select {
		case <-ch:
		case <-deadline:
			st := d.Status()
			st.TimedOut = true
			return st, nil
		case <-ctx.Done():
			return d.Status(), ctx.Err()
		case <-d.done:
			return d.Status(), nil
		}
	}
}

// Log returns the last n raw records.
func (d *Daemon) Log(n int) []rpc.Record {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n <= 0 || n > len(d.events) {
		n = len(d.events)
	}
	out := make([]rpc.Record, n)
	copy(out, d.events[len(d.events)-n:])
	return out
}

func (d *Daemon) nudgeLoop() {
	interval := 30 * time.Second
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-d.done:
			return
		case <-tick.C:
		}
		d.mu.Lock()
		idle := time.Since(d.lastAct)
		busy := d.stream || len(d.pendingLocked()) > 0
		d.mu.Unlock()
		if busy || idle < time.Duration(d.cfg.IdleMin)*time.Minute {
			continue
		}
		msg := d.cfg.Nudge
		if msg == "" {
			msg = nudgeFromFile(d.cfg.Dir)
		}
		if msg == "" {
			msg = "Keep going: continue with the next unfinished step of your current plan (check the progress file and git log). If blocked, write the question down and move to the next unblocked step."
		}
		if _, err := d.Prompt(context.Background(), msg, ""); err != nil {
			d.logf("nudge failed: %v", err)
			continue
		}
		d.mu.Lock()
		d.nudges++
		d.mu.Unlock()
		d.logf("nudged after %v idle", idle.Round(time.Second))
	}
}

func nudgeFromFile(dir string) string {
	if dir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, ".pi-nudge"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	r := []rune(s)
	if len(r) > 160 {
		return string(r[:160]) + "…"
	}
	return s
}

// LastAssistantText returns the most recent assistant text pi produced.
func (d *Daemon) LastAssistantText() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastText
}
