package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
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
	Until     string `json:"until,omitempty"`
	N         int    `json:"n,omitempty"`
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
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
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

// serve accepts control connections until the daemon stops.
func (d *Daemon) serve() {
	for {
		conn, err := d.ln.Accept()
		if err != nil {
			return
		}
		go d.handleConn(conn)
	}
}

func (d *Daemon) handleConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Minute))

	var req Request
	dec := json.NewDecoder(conn)
	if err := dec.Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(Response{Error: "bad request: " + err.Error(), Code: 1})
		return
	}
	if req.Token != d.token {
		_ = json.NewEncoder(conn).Encode(Response{Error: "bad token", Code: 1})
		return
	}
	_ = json.NewEncoder(conn).Encode(d.dispatch(req))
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
			return Response{Error: err.Error(), Code: 2}
		}
		return Response{OK: true, Data: resp.Obj("data")}
	case "steer":
		resp, err := d.Steer(context.Background(), req.Message)
		if err != nil {
			return Response{Error: err.Error(), Code: 2}
		}
		return Response{OK: true, Data: resp.Obj("data")}
	case "abort":
		resp, err := d.Abort(context.Background())
		if err != nil {
			return Response{Error: err.Error(), Code: 2}
		}
		return Response{OK: true, Data: resp.Obj("data")}
	case "answer":
		dg, err := d.Answer(req.ID, req.Choice)
		switch {
		case errors.Is(err, ErrNoDialog):
			return Response{Error: "no pending dialog with that id", Code: 2}
		case errors.Is(err, ErrPolicy):
			return Response{Error: err.Error(), Code: 4}
		case err != nil:
			return Response{Error: err.Error(), Code: 4}
		}
		return Response{OK: true, Data: dg}
	case "wait":
		timeout := time.Duration(req.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = 5 * time.Minute
		}
		st, err := d.Wait(context.Background(), req.Until, timeout)
		if err != nil {
			return Response{Error: err.Error(), Code: 2}
		}
		return Response{OK: true, Data: st}
	case "stop":
		go d.Stop("stop requested")
		return Response{OK: true, Data: "stopping"}
	default:
		return Response{Error: "unknown cmd: " + req.Cmd, Code: 1}
	}
}

// Call connects to a running daemon by its state file. ErrNotRunning means the state file is
// missing or nothing is listening.
var ErrNotRunning = errors.New("no pi-sup daemon is running for this name")

func Call(stateDir, name string, req Request, timeout time.Duration) (Response, error) {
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
