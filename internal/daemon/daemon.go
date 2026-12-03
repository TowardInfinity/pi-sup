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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/gate"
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
	NoGate     bool     `json:"no_gate,omitempty"` // do not load pi-sup's own gate extension into pi
	Version    string   `json:"version,omitempty"` // the pi-sup build serving this session
	// Gate is gate.ModeDenylist (the default, also "") or gate.ModeAskAll.
	Gate string   `json:"gate,omitempty"`
	Deny []string `json:"deny,omitempty"` // --deny patterns, on top of the built-in list and .pi-sup/deny
}

// Dialog is one pending (or answered) permission request from pi.
type Dialog struct {
	ID       string    `json:"id"`
	Method   string    `json:"method"` // select | confirm | input | editor
	Title    string    `json:"title,omitempty"`
	Message  string    `json:"message,omitempty"`
	Options  []string  `json:"options,omitempty"`
	OpenedAt time.Time `json:"opened_at"`
	Denied   string    `json:"floor_rule,omitempty"` // the floor rule that auto-denied it
	Asks     string    `json:"deny_rule,omitempty"`  // the denylist entry that made a gate dialog ask
	Status   string    `json:"status"`               // pending | answered | auto-denied | auto-allowed
	Answer   string    `json:"answer,omitempty"`
}

// Status is the snapshot the CLI prints.
type Status struct {
	Name        string    `json:"name"`
	Version     string    `json:"version,omitempty"` // the daemon's pi-sup build: restart a worker on an old one
	Dir         string    `json:"dir"`
	PID         int       `json:"pid"`
	Model       string    `json:"model,omitempty"`
	Thinking    string    `json:"thinking,omitempty"`
	SessionID   string    `json:"session_id,omitempty"`
	Ready       bool      `json:"ready"`
	RunPending  bool      `json:"run_pending"`
	TimedOut    bool      `json:"timed_out,omitempty"`
	Streaming   bool      `json:"streaming"`
	Queued      int       `json:"queued"`
	LastEvent   string    `json:"last_event,omitempty"`
	LastEventAt time.Time `json:"last_event_at,omitempty"`
	IdleSeconds float64   `json:"idle_seconds"`
	State       string    `json:"state"` // working | idle | waiting-on-dialog | exited
	Prompts     int       `json:"prompts_sent"`
	Nudges      int       `json:"nudges_sent"`
	Pending     []Dialog  `json:"pending_dialogs"`
	// AutoAllowed is the newest gate commands the denylist let run without a dialog, oldest
	// first, so `watch` can show each one.
	AutoAllowed   []Dialog `json:"auto_allowed,omitempty"`
	AnsweredCount int      `json:"answered_dialogs"`
}

// Daemon holds the child process and the state built from its event stream.
type Daemon struct {
	cfg    Config
	client *rpc.Client

	mu       sync.Mutex
	model    string
	thinking string
	session  string
	stream   bool
	queued   int
	lastEvt  string
	lastAt   time.Time
	lastAct  time.Time
	prompts  int
	nudges   int
	events   []rpc.Record
	seq      uint64 // seq of the newest record in events; each stored record carries its own
	lastText string // the newest assistant reply, kept outside the ring so eviction cannot lose it
	// promptSeq counts prompts as they are written; lastTextSeq is its value when lastText was
	// set. A run that ends with no reply (an error, a stop) leaves them apart, so the reply is
	// not mistaken for this prompt's.
	promptSeq, lastTextSeq uint64
	lastRead               bool // lastText was handed out by last since it was set
	dialogs                map[string]*Dialog
	deny                   *gate.Denylist // nil in ask-all mode: every gate dialog goes to the supervisor
	answered               int
	ready                  bool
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

	dl, err := Denylist(d.cfg)
	if err != nil {
		return err
	}
	d.deny = dl
	args := d.cfg.Args
	if !d.cfg.NoGate {
		ext, err := gate.Install(d.cfg.StateDir)
		if err != nil {
			return err
		}
		args = append([]string{"-e", ext}, args...)
	}
	client, err := rpc.New(rpc.Options{Bin: d.cfg.Bin, Args: args, Dir: d.cfg.Dir})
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
	sf := stateFile{Port: port, Token: d.token, PID: client.PID(), Name: d.cfg.Name, Dir: d.cfg.Dir, Version: d.cfg.Version, StartedAt: time.Now()}
	if err := writeState(d.statePath, sf); err != nil {
		// pi is already running: leaving it would orphan it (darwin has no Pdeathsig).
		_ = ln.Close()
		_ = client.Close(2 * time.Second)
		client.KillProcessGroup()
		return err
	}
	started = true
	// The marker a log reader needs to tell this run's shutdown from an earlier one's.
	d.logf("started: pi %d in %s", client.PID(), d.cfg.Dir)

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
			err := d.refreshState(ctx)
			if err == nil {
				return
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
		// one long reply; the newest partial says all the older ones did. It keeps the seq of
		// the record it replaces, so seqs in the ring stay contiguous.
		sum["seq"] = d.seq
		d.events[len(d.events)-1] = sum
	} else {
		d.seq++
		sum["seq"] = d.seq
		d.events = append(d.events, sum)
	}
	if typ == "message_end" {
		if msg := rec.Obj("message"); msg != nil && msg.Str("role") == "assistant" {
			if t := textOf(msg); strings.TrimSpace(t) != "" {
				d.lastText = boundText(t)
				d.lastTextSeq = d.promptSeq
				d.lastRead = false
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
	d.broadcast() // every record: `watch` follows the log live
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

	// The same text buildAnswer checks, options included, so a command cannot reach the
	// supervisor through a field auto-deny never read.
	floor := policy.Match(dialogText(*dg))
	if floor != "" {
		if d.cfg.NoAutoDeny {
			return
		}
		dg.Denied = floor
		dg.Status = "auto-denied"
		dg.Answer = "denied"
		payload := denyValue(dg)
		go d.respond(dg.ID, payload)
		d.logf("auto-denied dialog %s (floor rule %q): %s", dg.ID, floor, oneLine(dg.Title))
		return
	}
	tool, command := gate.CommandOf(dg.Title, dg.Options)
	if d.deny == nil || command == "" {
		return
	}
	if tool != "bash" {
		// The denylist parses POSIX shell. PowerShell escapes with ` and keeps \ in paths, so
		// its commands are not judged at all: they wait for the supervisor.
		dg.Asks = "hard to judge: " + tool + " commands are not checked"
		return
	}
	if why := d.deny.Check(command); why != "" {
		dg.Asks = why
		return
	}
	dg.Status = "auto-allowed"
	dg.Answer = gate.AllowOnce
	go d.respond(dg.ID, map[string]any{"type": "extension_ui_response", "id": dg.ID, "value": gate.AllowOnce})
	d.logf("auto-allowed dialog %s: %s", dg.ID, oneLine(command))
}

// Denylist builds the gate's denylist for a config: the built-in rules, --deny and the worker
// dir's .pi-sup/deny. It returns nil in ask-all mode.
func Denylist(cfg Config) (*gate.Denylist, error) {
	switch cfg.Gate {
	case gate.ModeAskAll:
		return nil, nil
	case "", gate.ModeDenylist:
	default:
		return nil, fmt.Errorf("--gate %q: use %s or %s", cfg.Gate, gate.ModeDenylist, gate.ModeAskAll)
	}
	dl := &gate.Denylist{Dir: cfg.Dir}
	for _, p := range cfg.Deny {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("--deny %q: %v", p, err)
		}
		dl.Extra = append(dl.Extra, re)
	}
	file, err := gate.LoadDenyFile(cfg.Dir)
	if err != nil {
		return nil, err
	}
	dl.Extra = append(dl.Extra, file...)
	return dl, nil
}

// denyValue is the automatic answer to a dialog that breaks the floor.
func denyValue(dg *Dialog) map[string]any {
	out := map[string]any{"type": "extension_ui_response", "id": dg.ID}
	switch {
	case dg.Method == "confirm":
		out["confirmed"] = false
	case dg.Method == "select" && gate.Owns(dg.Title, dg.Options):
		out["value"] = gate.Deny
	default:
		out["cancelled"] = true
	}
	return out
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
		Version:       d.cfg.Version,
		Dir:           d.cfg.Dir,
		Model:         d.model,
		Thinking:      d.thinking,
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
	st.AutoAllowed = d.autoAllowedLocked(50)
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

// autoAllowedLocked returns the newest n auto-allowed dialogs, oldest first.
func (d *Daemon) autoAllowedLocked(n int) []Dialog {
	var out []Dialog
	for _, dg := range d.dialogs {
		if dg.Status == "auto-allowed" {
			out = append(out, *dg)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OpenedAt.Before(out[j].OpenedAt) })
	if len(out) > n {
		out = out[len(out)-n:]
	}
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
	d.promptSeq++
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
	Reason string // why a gate dialog is denied; pi reads it with the refused call
}

// Answer answers one dialog with a choice.
func (d *Daemon) Answer(id, choice string) (Dialog, error) {
	return d.AnswerWith(id, AnswerOpts{Choice: choice})
}

// AnswerWith answers one dialog.
//
// buildAnswer holds the rules: when the dialog breaks the floor or carries no text at all, only a
// refusal or a cancel is accepted.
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

// dialogText is every piece of text a dialog carries, so a command cannot hide from the floor in
// a field the check never looked at.
func dialogText(dg Dialog) string {
	title := dg.Title
	if gate.Owns(title, dg.Options) {
		title = strings.TrimPrefix(title, gate.TitlePrefix) // the gate's own name is not the command
	}
	parts := []string{title, dg.Message}
	parts = append(parts, dg.Options...)
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// floorReason says why only a refusal may answer this dialog, or returns "" when any answer may.
func floorReason(dg Dialog) string {
	if m := policy.Match(dialogText(dg)); m != "" {
		return "it breaks the floor rule \"" + m + "\""
	}
	if strings.TrimSpace(dg.Title) == "" && strings.TrimSpace(dg.Message) == "" {
		return "it has no readable text"
	}
	return ""
}

// buildAnswer turns a dialog plus an answer into the protocol payload, enforcing the floor.
//
// A gate dialog has fixed labels, so the aliases map onto them exactly. A dialog from any other
// extension is answered by #INDEX or its exact option text: pi-sup does not guess what someone
// else's wording means. When the dialog breaks the floor or has no text, the only answers
// accepted are refusals: Deny or Deny and stop on a gate dialog, no on a confirm, and --cancel.
func buildAnswer(dg Dialog, opts AnswerOpts) (map[string]any, string, error) {
	reply := func(key string, v any) map[string]any {
		return map[string]any{"type": "extension_ui_response", "id": dg.ID, key: v}
	}
	if opts.Cancel {
		return reply("cancelled", true), "cancelled", nil
	}
	blocked := floorReason(dg)

	switch dg.Method {
	case "input", "editor":
		if opts.Value == "" {
			return nil, "", fmt.Errorf("%w: %s dialogs need --value TEXT (or --cancel)", ErrUsage, dg.Method)
		}
		if blocked != "" {
			return nil, "", fmt.Errorf("%w: refusing to type into a dialog because %s; use --cancel", ErrPolicy, blocked)
		}
		return reply("value", opts.Value), opts.Value, nil
	case "confirm":
		v, err := resolveYesNo(opts.Choice)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %s", ErrUsage, err)
		}
		if v && blocked != "" {
			return nil, "", fmt.Errorf("%w: refusing to confirm because %s; answer no, or --cancel", ErrPolicy, blocked)
		}
		return reply("confirmed", v), fmt.Sprint(v), nil
	}

	opt, err := resolveOption(dg, opts.Choice)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s", ErrUsage, err)
	}
	isDeny := gate.Owns(dg.Title, dg.Options) && (opt == gate.Deny || opt == gate.DenyStop)
	if blocked != "" && !isDeny {
		return nil, "", fmt.Errorf("%w: only deny, stop or --cancel may answer because %s; got %q", ErrPolicy, blocked, opt)
	}
	if reason := strings.TrimSpace(opts.Reason); reason != "" {
		if !isDeny {
			return nil, "", fmt.Errorf("%w: --reason goes with deny or stop on a pi-sup gate dialog, not %q", ErrUsage, opt)
		}
		return reply("value", opt+gate.ReasonSep+reason), opt + ": " + reason, nil
	}
	return reply("value", opt), opt, nil
}

func resolveYesNo(choice string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(choice)) {
	case "yes", "y", "true", "allow", "once", "confirm":
		return true, nil
	case "no", "n", "false", "deny", "cancel":
		return false, nil
	}
	return false, fmt.Errorf("not a yes/no answer: %q", choice)
}

// gateAliases maps the CLI's answer words onto the gate's fixed labels.
var gateAliases = map[string]string{
	"once": gate.AllowOnce, "allow": gate.AllowOnce, "yes": gate.AllowOnce, "y": gate.AllowOnce,
	"session": gate.AllowSession, "always": gate.AllowSession,
	"deny": gate.Deny, "no": gate.Deny, "n": gate.Deny,
	"stop": gate.DenyStop,
}

// resolveOption maps a choice onto one of the dialog's options: #INDEX, the exact text (case
// ignored), or, on a gate dialog only, one of the aliases.
func resolveOption(dg Dialog, choice string) (string, error) {
	c := strings.TrimSpace(choice)
	if c == "" {
		return "", errors.New("empty answer")
	}
	if rest, ok := strings.CutPrefix(c, "#"); ok {
		n, err := strconv.Atoi(rest)
		if err != nil || n < 0 || n >= len(dg.Options) {
			return "", fmt.Errorf("option %s is not one of #0..#%d", c, len(dg.Options)-1)
		}
		return dg.Options[n], nil
	}
	for _, o := range dg.Options {
		if strings.EqualFold(strings.TrimSpace(o), c) {
			return o, nil
		}
	}
	if gate.Owns(dg.Title, dg.Options) {
		if opt, ok := gateAliases[strings.ToLower(c)]; ok {
			return opt, nil
		}
		return "", fmt.Errorf("%q is not an answer; use once, session, deny or stop", choice)
	}
	return "", fmt.Errorf("no option is %q (options: %s); this dialog is not from pi-sup's gate, so pass #INDEX or the exact text",
		choice, strings.Join(dg.Options, " | "))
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

// Events is one page of the live log for `watch`.
type Events struct {
	Next    uint64       `json:"next"`    // pass back as since to get what follows
	Events  []rpc.Record `json:"events"`  // oldest first
	Dropped bool         `json:"dropped"` // records after since left the ring before this call
}

// EventsSince returns the records newer than since, at most the last n of them when n > 0. When
// there are none yet it waits for one, up to timeout, so a watcher can long-poll.
func (d *Daemon) EventsSince(ctx context.Context, since uint64, n int, timeout time.Duration) Events {
	ch := make(chan struct{}, 1)
	d.mu.Lock()
	d.waiters[ch] = struct{}{}
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.waiters, ch)
		d.mu.Unlock()
	}()
	deadline := time.After(timeout)
	for {
		d.mu.Lock()
		page := Events{Next: d.seq}
		if since > d.seq { // a restarted daemon: the watcher's position means nothing here
			since = 0
		}
		first := d.seq - uint64(len(d.events)) + 1 // seq of events[0]
		if since+1 < first {
			page.Dropped = since != 0
			since = first - 1
		}
		page.Events = append([]rpc.Record(nil), d.events[since+1-first:]...)
		d.mu.Unlock()
		if n > 0 && len(page.Events) > n {
			page.Events = page.Events[len(page.Events)-n:]
		}
		if len(page.Events) > 0 {
			return page
		}
		select {
		case <-ch:
		case <-deadline:
			return page
		case <-ctx.Done():
			return page
		case <-d.done:
			return page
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

// UnreadReply returns pi's newest reply when last has not handed it out yet, else "".
func (d *Daemon) UnreadReply() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastRead {
		return ""
	}
	return strings.TrimSpace(d.lastText)
}

// LastReply is LastAssistantText and whether pi wrote it after the newest prompt. It marks the
// reply read.
func (d *Daemon) LastReply() (text string, current bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lastRead = true
	return d.lastText, d.lastText != "" && d.lastTextSeq == d.promptSeq
}
