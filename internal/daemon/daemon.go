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

	waiters map[chan struct{}]struct{}

	ln        net.Listener
	token     string
	statePath string
	logPath   string
	done      chan struct{}
	stopOnce  sync.Once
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
	if err := os.MkdirAll(d.cfg.StateDir, 0o755); err != nil {
		return err
	}

	client, err := rpc.Start(ctx, d.cfg.Bin, d.cfg.Args, d.handle)
	if err != nil {
		return err
	}
	d.client = client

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

	// Ask who we are talking to; failure here is not fatal, the daemon still works.
	go func() {
		resp, err := client.Call(ctx, rpc.Record{"type": "get_state"}, 20*time.Second)
		if err != nil {
			d.logf("get_state failed: %v", err)
			return
		}
		if data := resp.Obj("data"); data != nil {
			d.mu.Lock()
			if m := data.Obj("model"); m != nil {
				d.model = m.Str("id")
			}
			d.session = data.Str("sessionId")
			d.ready = true
			d.mu.Unlock()
			d.broadcast()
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

// Shutdown stops the child and the listener.
func (d *Daemon) Shutdown() {
	if d.client != nil {
		_ = d.client.Close(15 * time.Second)
	}
	d.shutdown("stopped")
}

// Stop closes the control port first, so a caller that asks for a shutdown never sees a
// half-dead daemon still answering, then winds pi down.
func (d *Daemon) Stop(reason string) {
	d.shutdown(reason)
	if d.client != nil {
		_ = d.client.Close(15 * time.Second)
	}
}

func (d *Daemon) shutdown(reason string) {
	d.stopOnce.Do(func() {
		d.logf("shutdown: %s", reason)
		if d.ln != nil {
			_ = d.ln.Close()
		}
		_ = os.Remove(d.statePath)
		close(d.done)
	})
}

func (d *Daemon) logf(format string, args ...any) {
	f, err := os.OpenFile(d.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s [%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), d.cfg.Name, fmt.Sprintf(format, args...))
}

func (d *Daemon) drainStderr() {
	if d.client == nil {
		return
	}
	buf := make([]byte, 4096)
	for {
		n, err := d.client.Stderr().Read(buf)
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
	case "agent_end":
		d.stream = false
	case "agent_settled":
		d.stream = false
		d.queued = 0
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
	dg := &Dialog{
		ID:       rec.Str("id"),
		Method:   method,
		Title:    rec.Str("title"),
		Message:  rec.Str("message"),
		Options:  rec.Strs("options"),
		OpenedAt: time.Now(),
		Status:   "pending",
	}
	d.dialogs[dg.ID] = dg

	if d.cfg.NoAutoDeny {
		return
	}
	if m := policy.Match(dg.Title + "\n" + dg.Message); m != "" {
		dg.Denied = m
		dg.Status = "auto-denied"
		dg.Answer = "denied"
		go d.respond(dg.ID, denyValue(dg))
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
	if err := d.client.Write(rpc.Record(payload)); err != nil {
		d.logf("answer %s failed: %v", id, err)
	}
	d.broadcast()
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
		AnsweredCount: d.answered,
	}
	if d.client != nil {
		st.PID = d.client.PID()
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
		case d.stream:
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

	cmd := rpc.Record{"type": "prompt", "message": message}
	if streaming {
		if behavior == "" {
			return nil, fmt.Errorf("pi is streaming; pass behavior=steer or behavior=followUp")
		}
		cmd["streamingBehavior"] = behavior
	}
	resp, err := d.client.Call(ctx, cmd, 60*time.Second)
	if err != nil {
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
	resp, err := d.client.Call(ctx, rpc.Record{"type": "steer", "message": message}, 30*time.Second)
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
	return d.client.Call(ctx, rpc.Record{"type": "abort"}, 30*time.Second)
}

// ErrNoDialog and ErrPolicy are the refusals the CLI maps to exit codes.
var (
	ErrNoDialog = fmt.Errorf("no such dialog pending")
	ErrPolicy   = fmt.Errorf("refused by policy")
)

// Answer answers one dialog. choice is an option index, an exact option, or an alias
// (once, session, allow, deny, stop, yes, no).
func (d *Daemon) Answer(id, choice string) (Dialog, error) {
	d.mu.Lock()
	dg, ok := d.dialogs[id]
	if !ok || dg.Status != "pending" {
		d.mu.Unlock()
		return Dialog{}, ErrNoDialog
	}
	snapshot := *dg
	d.mu.Unlock()

	var payload map[string]any
	switch snapshot.Method {
	case "confirm":
		v, err := resolveYesNo(choice)
		if err != nil {
			return snapshot, err
		}
		payload = map[string]any{"type": "extension_ui_response", "id": id, "confirmed": v}
		if v && policy.Dangerous(snapshot.Title+"\n"+snapshot.Message) {
			return snapshot, fmt.Errorf("%w: the dialog matches the denylist (%s)", ErrPolicy, policy.Match(snapshot.Title+"\n"+snapshot.Message))
		}
	default:
		opt, err := resolveOption(snapshot.Options, choice)
		if err != nil {
			return snapshot, err
		}
		low := strings.ToLower(opt)
		allowing := strings.Contains(low, "allow")
		if allowing {
			if m := policy.Match(snapshot.Title + "\n" + snapshot.Message); m != "" {
				return snapshot, fmt.Errorf("%w: the dialog matches the denylist (%s); answer with deny, or leave it for the owner", ErrPolicy, m)
			}
		}
		payload = map[string]any{"type": "extension_ui_response", "id": id, "value": opt}
	}

	answered := ""
	if v, ok := payload["value"].(string); ok {
		answered = v
	} else if v, ok := payload["confirmed"].(bool); ok {
		answered = fmt.Sprint(v)
	}

	d.mu.Lock()
	dg.Status = "answered"
	dg.Answer = answered
	d.answered++
	d.lastAct = time.Now()
	d.mu.Unlock()

	if err := d.client.Write(rpc.Record(payload)); err != nil {
		return snapshot, err
	}
	d.logf("answered %s: %s", id, dg.Answer)
	d.broadcast()
	return *dg, nil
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

func resolveOption(options []string, choice string) (string, error) {
	c := strings.TrimSpace(choice)
	if c == "" {
		return "", fmt.Errorf("empty answer")
	}
	if n, err := strconv.Atoi(c); err == nil {
		if n < 0 || n >= len(options) {
			return "", fmt.Errorf("option index %d out of range (0..%d)", n, len(options)-1)
		}
		return options[n], nil
	}
	low := strings.ToLower(c)
	for _, o := range options {
		if strings.ToLower(o) == low {
			return o, nil
		}
	}
	alias := func(sub ...string) (string, bool) {
		for _, o := range options {
			lo := strings.ToLower(o)
			for _, s := range sub {
				if strings.Contains(lo, s) {
					return o, true
				}
			}
		}
		return "", false
	}
	switch low {
	case "once", "allow", "y", "yes":
		if o, ok := alias("allow once", "once", "allow"); ok {
			return o, nil
		}
	case "session", "a":
		if o, ok := alias("session"); ok {
			return o, nil
		}
	case "deny", "n", "no":
		if o, ok := alias("deny"); ok {
			return o, nil
		}
	case "stop", "s":
		if o, ok := alias("stop"); ok {
			return o, nil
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
		default: // settled
			return st.State == "idle" || st.State == "exited"
		}
	}
	for {
		if st := d.Status(); satisfied(st) {
			return st, nil
		}
		select {
		case <-ch:
		case <-deadline:
			return d.Status(), nil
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
	if len(s) > 160 {
		return s[:160] + "…"
	}
	return s
}

// MarshalStatus is the JSON the CLI prints.
func MarshalStatus(st Status) json.RawMessage {
	b, _ := json.Marshal(st)
	return b
}
