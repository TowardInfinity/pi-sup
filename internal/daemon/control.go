package daemon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/rpc"
)

// Request is one control-protocol call. The zero value of every field is fine; which fields
// matter depends on Cmd.
type Request struct {
	Token     string `json:"token"`
	Cmd       string `json:"cmd"`
	Message   string `json:"message,omitempty"`
	Behavior  string `json:"behavior,omitempty"`
	ID        string `json:"id,omitempty"`
	Choice    string `json:"choice,omitempty"`
	Value     string `json:"value,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Cancel    bool   `json:"cancel,omitempty"`
	Until     string `json:"until,omitempty"`
	N         int    `json:"n,omitempty"`
	Since     uint64 `json:"since,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

// Response is the reply. Code mirrors the exit codes the CLI uses: 0 ok, 2 nothing to do,
// 4 refused by policy, 5 pi is gone.
type Response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Code  int    `json:"code,omitempty"`
	Data  any    `json:"data,omitempty"`
}

type stateFile struct {
	Port      int       `json:"port"`
	Token     string    `json:"token"`
	PID       int       `json:"pid"`
	Name      string    `json:"name"`
	Dir       string    `json:"dir"`
	Version   string    `json:"version,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

func randomToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func writeState(path string, sf stateFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return err
	}
	// A predictable name lets another user pre-create the file in a shared directory and read
	// the token; os.CreateTemp picks an unpredictable one and creates it 0600.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(name)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

// readState loads a daemon's state file.
func readState(path string) (stateFile, error) {
	var sf stateFile
	b, err := os.ReadFile(path)
	if err != nil {
		return sf, err
	}
	err = json.Unmarshal(b, &sf)
	return sf, err
}

// maxRequest bounds one control request. Nothing legitimate is close to this.
const maxRequest = 1 << 20 // 1 MiB

// maxConns caps simultaneous control connections: without it any local process can open
// thousands before ever presenting a token.
const maxConns = 64

// serve accepts control connections until the daemon stops.
func (d *Daemon) serve() {
	slots := make(chan struct{}, maxConns)
	for {
		conn, err := d.ln.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				d.handleConn(conn)
			}()
		default:
			_ = conn.Close() // over capacity: drop rather than queue
		}
	}
}

func (d *Daemon) handleConn(conn net.Conn) {
	defer conn.Close()

	// The request must arrive quickly and be small: a stranger must not be able to hold a
	// connection (or the daemon's memory) open by dribbling bytes.
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))

	var req Request
	dec := json.NewDecoder(io.LimitReader(conn, maxRequest))
	if err := dec.Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(Response{Error: "bad request: " + err.Error(), Code: 1})
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(d.token)) != 1 {
		_ = json.NewEncoder(conn).Encode(Response{Error: "bad token", Code: 4})
		return
	}

	// The request is authenticated, so a long wait gets the longer deadline it needs.
	switch req.Cmd {
	case "model", "thinking", "new", "stats":
		// several pi calls in a row, each with its own timeout
		_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))
	}
	if req.Cmd == "wait" || req.Cmd == "events" || req.Cmd == "compact" {
		wait := time.Duration(req.TimeoutMS) * time.Millisecond
		if req.Cmd == "compact" {
			wait = compactTimeout
		}
		if wait <= 0 {
			wait = 5 * time.Minute
		}
		_ = conn.SetDeadline(time.Now().Add(wait + 30*time.Second))
	}
	_ = json.NewEncoder(conn).Encode(d.dispatch(req))
}

// failureCode maps an error onto the exit code the CLI reports: pi dying mid-request is its own
// code because the fix is a restart, not a retry.
func failureCode(err error) int {
	if errors.Is(err, rpc.ErrPiExited) {
		return 5
	}
	return 2
}

// controlResult maps a control's outcome: a bad argument is a usage error, a busy pi is
// "nothing done", and anything else is what pi said.
func controlResult(data any, err error) Response {
	switch {
	case err == nil:
		return Response{OK: true, Data: data}
	case errors.Is(err, ErrBadArg):
		return Response{Error: err.Error(), Code: 1}
	case errors.Is(err, ErrBusy):
		return Response{Error: err.Error(), Code: 2}
	}
	return Response{Error: err.Error(), Code: failureCode(err)}
}

func (d *Daemon) dispatch(req Request) Response {
	switch req.Cmd {
	case "status", "health":
		return Response{OK: true, Data: d.Status()}
	case "dialogs":
		return Response{OK: true, Data: d.Dialogs()}
	case "log":
		return Response{OK: true, Data: d.Log(req.N)}
	case "prompt":
		if req.Message == "" {
			return Response{Error: "empty message", Code: 1}
		}
		resp, err := d.Prompt(context.Background(), req.Message, req.Behavior)
		if err != nil {
			return Response{Error: err.Error(), Code: failureCode(err)}
		}
		return Response{OK: true, Data: accepted(resp)}
	case "steer":
		if req.Message == "" {
			return Response{Error: "empty message", Code: 1}
		}
		resp, err := d.Steer(context.Background(), req.Message)
		if err != nil {
			return Response{Error: err.Error(), Code: failureCode(err)}
		}
		return Response{OK: true, Data: accepted(resp)}
	case "abort":
		resp, err := d.Abort(context.Background())
		if err != nil {
			return Response{Error: err.Error(), Code: 2}
		}
		return Response{OK: true, Data: resp.Obj("data")}
	case "answer":
		dg, err := d.AnswerWith(req.ID, AnswerOpts{Choice: req.Choice, Value: req.Value, Cancel: req.Cancel, Reason: req.Reason})
		switch {
		case errors.Is(err, ErrNoDialog):
			return Response{Error: "no pending dialog with that id", Code: 2}
		case errors.Is(err, ErrPolicy):
			return Response{Error: err.Error(), Code: 4}
		case errors.Is(err, ErrUsage):
			return Response{Error: err.Error(), Code: 1}
		case err != nil:
			return Response{Error: err.Error(), Code: 5}
		}
		return Response{OK: true, Data: dg}
	case "last":
		text, current := d.LastReply()
		return Response{OK: true, Data: map[string]any{"text": text, "current": current}}
	case "wait":
		timeout := time.Duration(req.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = 5 * time.Minute
		}
		st, err := d.Wait(context.Background(), req.Until, timeout)
		if err != nil {
			return Response{Error: err.Error(), Code: failureCode(err)}
		}
		return Response{OK: true, Data: st}
	case "events":
		timeout := time.Duration(req.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = 25 * time.Second
		}
		return Response{OK: true, Data: d.EventsSince(context.Background(), req.Since, req.N, timeout)}
	case "model":
		if req.Message == "" {
			cur, models, err := d.Models(context.Background())
			return controlResult(map[string]any{"current": cur, "models": models}, err)
		}
		m, err := d.SetModel(context.Background(), req.Message)
		return controlResult(m, err)
	case "thinking":
		if req.Message == "" {
			t, err := d.Thinking(context.Background())
			return controlResult(t, err)
		}
		t, err := d.SetThinking(context.Background(), req.Message)
		return controlResult(t, err)
	case "compact":
		data, err := d.Compact(context.Background(), req.Message)
		return controlResult(data, err)
	case "new":
		data, err := d.NewSession(context.Background())
		return controlResult(data, err)
	case "stats":
		data, err := d.Stats(context.Background())
		return controlResult(data, err)
	case "stop":
		unread := d.UnreadReply()
		go d.Stop("stop requested")
		if unread != "" {
			return Response{OK: true, Data: map[string]any{"unread_reply": unread}}
		}
		return Response{OK: true, Data: "stopping"}
	default:
		return Response{Error: "unknown cmd: " + req.Cmd, Code: 1}
	}
}

// Call connects to a running daemon by its state file. ErrNotRunning means the state file is
// missing or nothing is listening.
var ErrNotRunning = errors.New("no pi-sup daemon is running for this name")

func Call(stateDir, name string, req Request, timeout time.Duration) (Response, error) {
	if err := ValidName(name); err != nil {
		return Response{}, err
	}
	sf, err := readState(StatePath(stateDir, name))
	if err != nil {
		return Response{}, ErrNotRunning
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", sf.Port), 5*time.Second)
	if err != nil {
		return Response{}, ErrNotRunning
	}
	defer conn.Close()
	if timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Minute))
	}
	req.Token = sf.Token
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Response{}, err
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return Response{}, fmt.Errorf("daemon did not answer: %w", err)
	}
	return resp, nil
}

// accepted is pi's answer to a prompt or steer with "accepted": true added. pi may answer with
// no data at all, and a bare null reads as if nothing happened.
func accepted(resp rpc.Record) rpc.Record {
	out := rpc.Record{"accepted": true}
	for k, v := range resp.Obj("data") {
		out[k] = v
	}
	return out
}
