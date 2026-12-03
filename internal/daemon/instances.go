package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"
)

// Names lists the instances that have a state file in stateDir, sorted. A daemon that crashed
// leaves its file behind, so a name here does not prove the daemon runs: Call says.
func Names(stateDir string) ([]string, error) {
	entries, err := os.ReadDir(stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".state.json"); ok && ValidName(n) == nil {
			names = append(names, n)
		}
	}
	return names, nil
}

// ErrNothingToWaitFor means no named instance is working or waiting on a dialog.
var ErrNothingToWaitFor = errors.New("no session is working or waiting on a dialog")

// WaitAny waits on every named instance that is busy now and returns the wait of the first one
// that ends, so one supervisor watch covers many sessions. Idle and exited instances are left
// out: their wait would end at once, every time.
func WaitAny(stateDir string, names []string, until string, timeout time.Duration) (Response, error) {
	type result struct {
		name string
		resp Response
		err  error
	}
	results := make(chan result, len(names))
	busy := 0
	for _, name := range names {
		st, err := Call(stateDir, name, Request{Cmd: "status"}, 10*time.Second)
		if err != nil || !st.OK {
			continue
		}
		data, _ := st.Data.(map[string]any)
		if s, _ := data["state"].(string); s == "idle" || s == "exited" {
			continue
		}
		busy++
		go func() {
			resp, err := Call(stateDir, name, Request{Cmd: "wait", Until: until, TimeoutMS: int(timeout.Milliseconds())}, timeout+30*time.Second)
			results <- result{name, resp, err}
		}()
	}
	if busy == 0 {
		return Response{}, ErrNothingToWaitFor
	}
	// The other waits are left to run out: the process that asked exits, which closes them.
	r := <-results
	if r.err != nil {
		return r.resp, fmt.Errorf("%s: %w", r.name, r.err)
	}
	return r.resp, nil
}

// Session is what a daemon's state file says about it, read without calling the daemon: fast,
// and safe when the daemon hangs. PID is pi's process, not the daemon's.
type Session struct {
	Name      string
	Dir       string
	PID       int
	StartedAt time.Time
}

// Sessions reads every state file in stateDir. A file left by a crash is included: the caller
// checks PID to tell a live session from a leftover.
func Sessions(stateDir string) ([]Session, error) {
	names, err := Names(stateDir)
	if err != nil {
		return nil, err
	}
	var out []Session
	for _, n := range names {
		sf, err := readState(StatePath(stateDir, n))
		if err != nil {
			continue
		}
		out = append(out, Session{Name: n, Dir: sf.Dir, PID: sf.PID, StartedAt: sf.StartedAt})
	}
	return out, nil
}
