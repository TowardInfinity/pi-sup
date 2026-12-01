// Package daemon owns one pi process in RPC mode and serves a small control protocol so a
// supervising agent can drive it with one-shot CLI calls.
//
// Why a daemon: pi's stdin is a pipe. A one-shot wrapper could only talk to pi for the
// lifetime of that wrapper, so the protocol requests, the permission dialogs and the event
// stream would all be lost between calls. The daemon holds the pipe; the CLI connects.
package daemon

import (
	"context"
	"encoding/json"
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
	// SettledAfter is how long after agent_settled the agent counts as idle.
	maxEvents = 500
)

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
	dialogs  map[string]*Dialog
	answered int
	ready    bool
	// runPending is true from an accepted prompt until agent_settled: pi's "started" reply
	// arrives before agent_start, so without it a wait right after prompt would see idle.
	runPending bool

	waiters map[chan struct{}]struct{}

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

// Start launches pi and the control listener.
func (d *Daemon) Start(ctx context.Context) error {
	// 0700: the state file holds the control token and the logs hold commands.
	if err := os.MkdirAll(d.cfg.StateDir, 0o700); err != nil {
		return err
	}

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

	go d.drainStderr()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = client.Close(2 * time.Second)
		return err
	}
	d.ln = ln
	d.token = randomToken()

	port := ln.Addr().(*net.TCPAddr).Port
	sf := stateFile{Port: port, Token: d.token, PID: client.PID(), Name: d.cfg.Name, Dir: d.cfg.Dir, StartedAt: time.Now()}
	if err := writeState(d.statePath, sf); err != nil {
		return err
	}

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
func (d *Daemon) finish() { d.doneOnce.Do(func() { close(d.done) }) }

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
	d.events = append(d.events, summarize(rec))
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
	if m := policy.Match(dg.Title + "\n" + dg.Message); m != "" {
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
		for _, o := range dg.Options {
			if strings.Contains(strings.ToLower(o), "deny") {
				return map[string]any{"type": "extension_ui_response", "id": dg.ID, "value": o}
			}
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
	d.mu.Lock()
	streaming := d.stream
	d.mu.Unlock()

	c := d.rpcClient()
	if c == nil {
		return nil, errors.New("pi is not running")
	}

	cmd := rpc.Record{"type": "prompt", "message": message}
	if streaming {
		if behavior == "" {
			return nil, fmt.Errorf("pi is streaming; pass behavior=steer or behavior=followUp")
		}
		cmd["streamingBehavior"] = behavior
	}
	resp, err := c.Call(ctx, cmd, 60*time.Second)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.prompts++
	d.lastAct = time.Now()
	d.runPending = true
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

// denyShaped reports whether an option reads as a refusal. Erring toward "yes, that is a denial"
// is the safe direction: it can only ever block an allow.
func denyShaped(opt string) bool {
	lo := strings.ToLower(strings.TrimSpace(opt))
	for _, w := range []string{"deny", "decline", "reject", "refuse", "cancel", "stop", "block", "no"} {
		if strings.Contains(lo, w) {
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
		if !denyShaped(opt) {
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
// Order matters: exact match first, then the longest matching phrase, and a tie is an error
// rather than a guess. Matching "once" loosely used to be able to select "Allow for session"
// when that option came first — a larger grant than the caller asked for.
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

	var phrases []string
	switch low {
	case "once", "allow", "y", "yes":
		phrases = []string{"allow once", "once", "allow"}
	case "session", "a":
		phrases = []string{"allow for session", "for session", "session"}
	case "deny", "n", "no":
		// any refusal-shaped option counts: options are not standardised
		phrases = []string{"deny", "decline", "reject", "refuse", "block", "no"}
	case "stop", "s":
		phrases = []string{"decline and stop", "stop"}
	default:
		phrases = []string{low}
	}
	for _, phrase := range phrases {
		var hits []string
		for _, o := range options {
			if strings.Contains(strings.ToLower(o), phrase) {
				hits = append(hits, o)
			}
		}
		if len(hits) == 1 {
			return hits[0], nil
		}
		if len(hits) > 1 {
			return "", fmt.Errorf("%q is ambiguous between %s — pass the index (#0, #1, …) or the exact option",
				choice, strings.Join(hits, " | "))
		}
	}
	return "", fmt.Errorf("no option matches %q (options: %s)", choice, strings.Join(options, " | "))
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

// LastAssistantText returns the most recent assistant text pi produced, untruncated.
func (d *Daemon) LastAssistantText() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := len(d.events) - 1; i >= 0; i-- {
		rec := d.events[i]
		if rec.Str("role") == "assistant" {
			if t, ok := rec["full_text"].(string); ok && t != "" {
				return t
			}
		}
	}
	return ""
}

// MarshalStatus is the JSON the CLI prints.
func MarshalStatus(st Status) json.RawMessage {
	b, _ := json.Marshal(st)
	return b
}
