// Package rpc is a small client for pi's RPC mode: strict JSONL on the child's stdin and
// stdout, one JSON object per record, LF terminated.
//
// It deliberately does not use bufio.Scanner: a record can be a whole message with a large
// tool result in it, and the default scanner token limit would truncate or fail on it.
package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

// Record is one protocol record. The plan is to log and forward records wholesale rather
// than model every event type pi can emit, so unknown fields survive.
type Record map[string]any

// Str returns a string field, or "".
func (r Record) Str(key string) string {
	if v, ok := r[key].(string); ok {
		return v
	}
	return ""
}

// Bool returns a bool field, or false.
func (r Record) Bool(key string) bool {
	if v, ok := r[key].(bool); ok {
		return v
	}
	return false
}

// Obj returns a nested object, or nil.
func (r Record) Obj(key string) Record {
	if v, ok := r[key].(map[string]any); ok {
		return Record(v)
	}
	return nil
}

// Strs returns a []string field, or nil.
func (r Record) Strs(key string) []string {
	raw, ok := r[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Client runs one pi process in RPC mode.
type Client struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr io.ReadCloser

	writeMu sync.Mutex
	seq     atomic.Int64
	pendMu  sync.Mutex
	pending map[string]chan Record

	done     chan struct{}
	doneOnce sync.Once
	errMu    sync.Mutex
	waitErr  error
}

// Start launches bin in RPC mode with args appended and starts reading records.
// onRecord is called from the reader goroutine for every record; it must not block,
// because a stalled reader stalls pi's stdout (pi honours backpressure).
func Start(ctx context.Context, bin string, args []string, onRecord func(Record)) (*Client, error) {
	cmd := exec.Command(bin, append([]string{"--mode", "rpc"}, args...)...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", bin, err)
	}

	c := &Client{
		cmd:     cmd,
		stdin:   stdin,
		stderr:  stderr,
		pending: make(map[string]chan Record),
		done:    make(chan struct{}),
	}

	go c.read(stdout, onRecord)
	go func() {
		err := cmd.Wait()
		c.errMu.Lock()
		c.waitErr = err
		c.errMu.Unlock()
		c.doneOnce.Do(func() { close(c.done) })
	}()
	return c, nil
}

// Stderr is the child's stderr; diagnostics go there, never to stdout.
func (c *Client) Stderr() io.Reader { return c.stderr }

// PID is the child's process id.
func (c *Client) PID() int {
	if c.cmd.Process == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

// Done is closed when the child exits.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err reports why the child exited, if it has.
func (c *Client) Err() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.waitErr
}

func (c *Client) read(r io.Reader, onRecord func(Record)) {
	defer func() {
		// Wake every waiter: a dead child will never answer.
		c.pendMu.Lock()
		for id, ch := range c.pending {
			close(ch)
			delete(c.pending, id)
		}
		c.pendMu.Unlock()
	}()

	br := bufio.NewReaderSize(r, 1<<16)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			line = trimLF(line)
			if len(line) > 0 {
				var rec Record
				if json.Unmarshal(line, &rec) == nil {
					if id := rec.Str("id"); id != "" && rec.Str("type") == "response" {
						c.pendMu.Lock()
						if ch, ok := c.pending[id]; ok {
							delete(c.pending, id)
							ch <- rec
							close(ch)
						}
						c.pendMu.Unlock()
					}
					if onRecord != nil {
						onRecord(rec)
					}
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func trimLF(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

// Write sends one record with no id and waits for nothing (extension_ui_response,
// and any command whose response nobody correlates with).
func (c *Client) Write(rec Record) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.stdin.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("write to pi: %w", err)
	}
	return nil
}

// Call sends a command, adds an id, and waits for the matching response.
func (c *Client) Call(ctx context.Context, rec Record, timeout time.Duration) (Record, error) {
	id := fmt.Sprintf("req-%d", c.seq.Add(1))
	rec["id"] = id
	b, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}

	ch := make(chan Record, 1)
	c.pendMu.Lock()
	c.pending[id] = ch
	c.pendMu.Unlock()

	c.writeMu.Lock()
	_, err = c.stdin.Write(append(b, '\n'))
	c.writeMu.Unlock()
	if err != nil {
		c.forget(id)
		return nil, fmt.Errorf("write to pi: %w", err)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, errors.New("pi exited before answering")
		}
		if !resp.Bool("success") {
			msg := resp.Str("error")
			if msg == "" {
				msg = "command failed"
			}
			return resp, errors.New(msg)
		}
		return resp, nil
	case <-timer.C:
		c.forget(id)
		return nil, fmt.Errorf("no response from pi within %s", timeout)
	case <-ctx.Done():
		c.forget(id)
		return nil, ctx.Err()
	case <-c.done:
		return nil, errors.New("pi exited before answering")
	}
}

func (c *Client) forget(id string) {
	c.pendMu.Lock()
	delete(c.pending, id)
	c.pendMu.Unlock()
}

// Close shuts pi down the orderly way: close stdin, then give it time, then kill.
func (c *Client) Close(grace time.Duration) error {
	_ = c.stdin.Close()
	select {
	case <-c.done:
		return nil
	case <-time.After(grace):
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		<-c.done
		return fmt.Errorf("pi did not exit within %s; killed", grace)
	}
}
