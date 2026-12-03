package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/daemon"
	"github.com/TowardInfinity/pi-sup/internal/gate"
)

// watchEvent is one line of `watch --all`: something a supervisor has to act on.
type watchEvent struct {
	Name    string         `json:"name"`
	Event   string         `json:"event"` // dialog | auto | stale | idle | exited | started | unresponsive | responsive | gone
	Dialog  *daemon.Dialog `json:"dialog,omitempty"`
	Repeats *commit        `json:"repeats_commit,omitempty"`
	// RepeatsUnknown: git was too slow to tell whether the dialog's commit repeats one.
	RepeatsUnknown bool   `json:"repeats_unknown,omitempty"`
	Reason         string `json:"reason,omitempty"` // why a gone daemon shut down, from its log
}

// pollResult is what one status call found.
type pollResult int

const (
	pollUp   pollResult = iota
	pollGone            // no state file, or nothing listening: the daemon has stopped
	pollHung            // something listens but did not answer in time
)

// sessionSnap is one poll of one session.
type sessionSnap struct {
	Name   string
	Result pollResult
	Status daemon.Status // only when Result is pollUp
	// Found by the poller, so git and log reads never hold up another session's lines.
	Repeats map[string]repeatCheck // pending dialog id -> the branch commit it would commit again
	Reason  string                 // when Result is pollGone: the session log's shutdown reason
}

// fleet remembers what `watch --all` has reported, so each dialog prints once and each state
// change prints once, however many polls see it. Only the main loop touches it.
type fleet struct {
	seen       map[string]bool   // name + "/" + dialog id
	stale      map[string]bool   // the dialogs already reported as stale
	state      map[string]string // last state per name; also "gone" and "unresponsive"
	beforeHang map[string]string // the state a session had when its daemon stopped answering
	after      time.Duration     // a dialog pending this long is reported again as stale; 0: never
}

func newFleet(staleAfter time.Duration) *fleet {
	return &fleet{seen: map[string]bool{}, stale: map[string]bool{}, state: map[string]string{}, beforeHang: map[string]string{}, after: staleAfter}
}

// live lists the sessions seen that have not been reported gone. A daemon deletes its state
// file when it shuts down, and it shuts down when pi dies, so polling only the state dir would
// lose a crashed worker without a word.
func (fl *fleet) live() []string {
	var out []string
	for n, st := range fl.state {
		if st != "gone" {
			out = append(out, n)
		}
	}
	return out
}

// step turns one poll of one session into events. What already needs the supervisor at the
// first poll is reported: pending dialogs, and a worker idle or exited. After that, states are
// reported only as changes.
func (fl *fleet) step(s sessionSnap, now time.Time) []watchEvent {
	var out []watchEvent
	prev, known := fl.state[s.Name]
	switch s.Result {
	case pollGone:
		if known && prev != "gone" {
			out = append(out, watchEvent{Name: s.Name, Event: "gone", Reason: s.Reason})
			fl.state[s.Name] = "gone"
		}
		// Its dialogs cannot come back: a restarted daemon numbers new ones.
		for key := range fl.seen {
			if strings.HasPrefix(key, s.Name+"/") {
				delete(fl.seen, key)
				delete(fl.stale, key)
			}
		}
		return out
	case pollHung:
		if prev != "unresponsive" {
			out = append(out, watchEvent{Name: s.Name, Event: "unresponsive"})
			fl.beforeHang[s.Name] = prev
		}
		fl.state[s.Name] = "unresponsive"
		return out
	}
	if prev == "unresponsive" {
		// Said once, so a worker that comes back still working is not left looking hung. Its
		// state is then compared with the one before the hang: idle before and after is not a
		// second idle.
		out = append(out, watchEvent{Name: s.Name, Event: "responsive"})
		prev = fl.beforeHang[s.Name]
		delete(fl.beforeHang, s.Name)
	}
	if prev == "gone" {
		out = append(out, watchEvent{Name: s.Name, Event: "started"})
	}
	// Commands the denylist let run without a dialog, once each. Those from before a session was
	// first seen are history, not news: a restarted watch would replay up to fifty of them.
	for _, dg := range s.Status.AutoAllowed {
		key := s.Name + "/" + dg.ID
		if !fl.seen[key] {
			fl.seen[key] = true
			if known {
				out = append(out, watchEvent{Name: s.Name, Event: "auto", Dialog: &dg})
			}
		}
	}
	for _, dg := range s.Status.Pending {
		key := s.Name + "/" + dg.ID
		if !fl.seen[key] {
			fl.seen[key] = true
			out = append(out, watchEvent{Name: s.Name, Event: "dialog", Dialog: &dg, Repeats: s.Repeats[dg.ID].commit, RepeatsUnknown: s.Repeats[dg.ID].unknown})
		}
		// A dialog nobody answered is a worker blocked on a supervisor who is away, so it is
		// reported once more: the line an --exec hook turns into a push to the owner.
		if fl.after > 0 && !fl.stale[key] && !dg.OpenedAt.IsZero() && now.Sub(dg.OpenedAt) >= fl.after {
			fl.stale[key] = true
			out = append(out, watchEvent{Name: s.Name, Event: "stale", Dialog: &dg})
		}
	}
	cur := s.Status.State
	// A worker first seen idle or exited is reported too: a supervisor that starts watching
	// (or restarts) learns at once which worker needs a task, not only which one asks.
	if prev != "gone" && cur != prev && (cur == "idle" || cur == "exited") {
		out = append(out, watchEvent{Name: s.Name, Event: cur})
	}
	fl.state[s.Name] = cur
	return out
}

// watchAll prints one line per new dialog, per dialog left unanswered too long, per worker that
// goes idle, exits or starts again, and per daemon that hangs or stops. It does not exit on its
// own, so one watch covers every worker for the whole supervising session.
//
// Each session has its own poller, so a hung daemon delays only its own lines. The pollers only
// report; the main loop owns the fleet and does all the printing.
func watchAll(names []string, f flags) error {
	for _, n := range names {
		if err := daemon.ValidName(n); err != nil {
			return fail(exitUsage, "%q: %v", n, err)
		}
	}
	every, err := f.num("interval", 2)
	if err != nil || every < 1 {
		return fail(exitUsage, "--interval must be a whole number of seconds, at least 1")
	}
	interval := time.Duration(every) * time.Second
	staleAfter, err := parseMinutes(f.str("stale", "15"))
	if err != nil {
		return fail(exitUsage, "--stale: %v", err)
	}
	hooks := startHooks(f.str("exec", ""))

	enc := json.NewEncoder(os.Stdout)
	fl := newFleet(staleAfter)
	results := make(chan sessionSnap)
	polling := map[string]bool{}
	scan := func() error {
		list := names
		if len(list) == 0 {
			// Read the state dir every round, so a worker started after the watch is covered.
			var err error
			if list, err = daemon.Names(stateDir()); err != nil {
				return err
			}
			list = append(list, fl.live()...)
		}
		for _, n := range list {
			if !polling[n] {
				polling[n] = true
				go pollLoop(n, interval, results)
			}
		}
		return nil
	}
	if err := scan(); err != nil {
		return fail(exitUsage, "%v", err)
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if err := scan(); err != nil {
				fmt.Fprintf(os.Stderr, "pi-sup: %v\n", err)
			}
		case s := <-results:
			if s.Result == pollGone {
				delete(polling, s.Name) // its poller has returned
			}
			for _, ev := range fl.step(s, time.Now()) {
				if f.flag("json") {
					_ = enc.Encode(ev)
				} else {
					fmt.Println(watchEventLine(ev, time.Now()))
				}
				hooks(ev)
			}
		}
	}
}

// pollLoop polls one session until its daemon is gone, then returns; the main loop starts a new
// one if the name comes back.
func pollLoop(name string, interval time.Duration, results chan<- sessionSnap) {
	checked := map[string]repeatCheck{} // dialog id -> repeats, so git runs once per dialog
	for {
		s := pollSession(name)
		switch s.Result {
		case pollGone:
			s.Reason = shutdownReason(name)
		case pollUp:
			s.Repeats = map[string]repeatCheck{}
			for _, dg := range s.Status.Pending {
				c, ok := checked[dg.ID]
				if !ok {
					c = dialogRepeats(s.Status.Dir, dg)
					checked[dg.ID] = c
				}
				s.Repeats[dg.ID] = c
			}
		}
		results <- s
		if s.Result == pollGone {
			return
		}
		time.Sleep(interval)
	}
}

func pollSession(name string) sessionSnap {
	resp, err := daemon.Call(stateDir(), name, daemon.Request{Cmd: "status"}, 5*time.Second)
	switch {
	case errors.Is(err, daemon.ErrNotRunning):
		return sessionSnap{Name: name, Result: pollGone}
	case err != nil || !resp.OK:
		return sessionSnap{Name: name, Result: pollHung}
	}
	st, err := decodeStatus(resp.Data)
	if err != nil {
		return sessionSnap{Name: name, Result: pollHung}
	}
	return sessionSnap{Name: name, Result: pollUp, Status: st}
}

// parseMinutes reads a plain number as minutes ("15") or a Go duration ("90s", "1h"). 0 is off.
func parseMinutes(v string) (time.Duration, error) {
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return time.Duration(n) * time.Minute, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("want minutes or a duration like 90s, got %q", v)
	}
	return d, nil
}

// shutdownReason is the reason in the session log's last "shutdown: REASON" line, such as
// "pi exited: exit status 3" or "stop requested", when it comes after the last start: an earlier
// run's shutdown says nothing about this one. A daemon killed outright writes none: "" then.
func shutdownReason(name string) string {
	f, err := os.Open(filepath.Join(stateDir(), name+".log"))
	if err != nil {
		return ""
	}
	defer f.Close()
	const tail = 256 << 10
	if fi, err := f.Stat(); err == nil && fi.Size() > tail {
		_, _ = f.Seek(-tail, io.SeekEnd)
	}
	data, _ := io.ReadAll(f)
	stop := bytes.LastIndex(data, []byte("] shutdown: "))
	if stop < 0 || stop < bytes.LastIndex(data, []byte("] started: ")) {
		return ""
	}
	line, _, _ := strings.Cut(string(data[stop+len("] shutdown: "):]), "\n")
	return strings.TrimSpace(line)
}

// repeatCheck is what dialogRepeats found: the commit a dialog would repeat, or that git was
// too slow to tell.
type repeatCheck struct {
	commit  *commit
	unknown bool
}

// dialogRepeats runs git only for a dialog that commits, so polling stays cheap.
func dialogRepeats(dir string, dg daemon.Dialog) repeatCheck {
	command := dg.Title + "\n" + dg.Message
	if _, ok := commitSubject(command); !ok {
		return repeatCheck{}
	}
	cs, known := branchCommits(dir)
	if !known {
		return repeatCheck{unknown: true}
	}
	if c, ok := repeatsCommit(command, cs); ok {
		return repeatCheck{commit: &c}
	}
	return repeatCheck{}
}

// watchEventLine renders an event as one line: "NAME EVENT [details]".
func watchEventLine(ev watchEvent, now time.Time) string {
	if ev.Dialog == nil {
		if ev.Reason != "" {
			return ev.Name + " " + ev.Event + ": " + ev.Reason
		}
		return ev.Name + " " + ev.Event
	}
	if ev.Event == "auto" {
		_, command := gate.CommandOf(ev.Dialog.Title, ev.Dialog.Options)
		return fmt.Sprintf("%s auto %s %s", ev.Name, ev.Dialog.ID, oneLineCut(command))
	}
	text := strings.TrimPrefix(ev.Dialog.Title, "pi-sup gate: ")
	if ev.Dialog.Message != "" {
		text += "\n" + ev.Dialog.Message
	}
	text = oneLineCut(text)
	if ev.Event == "stale" {
		return fmt.Sprintf("%s stale %s waiting %s: %s", ev.Name, ev.Dialog.ID, now.Sub(ev.Dialog.OpenedAt).Round(time.Second), text)
	}
	line := fmt.Sprintf("%s dialog %s %s", ev.Name, ev.Dialog.ID, text)
	if ev.Dialog.Asks != "" {
		line += " [asks: " + ev.Dialog.Asks + "]"
	}
	if ev.Repeats != nil {
		line += fmt.Sprintf(" [repeats commit %s %q]", ev.Repeats.Hash, ev.Repeats.Subject)
	}
	if ev.RepeatsUnknown {
		line += " [repeats: unknown, git too slow]"
	}
	return line
}

// oneLineCut puts text on one line, newlines shown as ⏎, at most 300 characters.
func oneLineCut(text string) string {
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "\n", " ⏎ ")), " ")
	if r := []rune(text); len(r) > 300 {
		text = string(r[:299]) + "…"
	}
	return text
}

// startHooks returns the function that hands each event to the --exec command. One worker runs
// them in order, so a slow hook never reorders or piles up behind the watch; when 64 are already
// waiting, the event is dropped with a note on stderr rather than stalling the watch.
func startHooks(command string) func(watchEvent) {
	if command == "" {
		return func(watchEvent) {}
	}
	queue := make(chan watchEvent, 64)
	go func() {
		for ev := range queue {
			runHook(command, ev)
		}
	}()
	return func(ev watchEvent) {
		select {
		case queue <- ev:
		default:
			fmt.Fprintf(os.Stderr, "pi-sup: --exec is behind; dropped %s %s\n", ev.Name, ev.Event)
		}
	}
}

// runHook runs the --exec command for one event, with the event's JSON on stdin and its name and
// session in PI_SUP_EVENT and PI_SUP_NAME, so a script can push it to the owner (ntfy, a chat
// gateway, a desktop notification). A hook that fails or runs past 30 seconds is reported and
// killed with its children; it never stops the watch.
func runHook(command string, ev watchEvent) { runHookWithin(30*time.Second, command, ev) }

func runHookWithin(limit time.Duration, command string, ev watchEvent) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := shellCommand(ctx, command)
	// A child the hook left behind can hold its output pipe open past the kill; stop waiting.
	cmd.WaitDelay = 2 * time.Second
	payload, _ := json.Marshal(ev)
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Env = append(os.Environ(), "PI_SUP_EVENT="+ev.Event, "PI_SUP_NAME="+ev.Name)
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "pi-sup: --exec for %s %s: %v %s\n", ev.Name, ev.Event, err, strings.TrimSpace(string(out)))
	}
}

func decodeStatus(data any) (daemon.Status, error) {
	var st daemon.Status
	raw, err := json.Marshal(data)
	if err == nil {
		err = json.Unmarshal(raw, &st)
	}
	return st, err
}
