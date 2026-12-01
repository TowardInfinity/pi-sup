// Package rpc is a small client for pi's RPC mode: strict JSONL on the child's stdin and
// stdout, one JSON object per record, LF terminated.
//
// Two details matter more than they look:
//
//   - The pipes are created by hand rather than with cmd.StdoutPipe, because os/exec closes its
//     own pipes when the process exits and the last records — the final reply,
//     agent_settled, the crash on stderr — can go with them.
//   - Records are read with a byte reader, not bufio.Scanner: one record can be a whole message,
//     and the scanner's token limit would truncate it.
package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

// maxRecord bounds one protocol line. pi's records are well under this; anything larger is a
// broken stream, and decoding it into a generic map costs memory for nothing.
const maxRecord = 32 << 20 // 32 MiB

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

// Objs returns the objects in an array field, skipping anything else.
func (r Record) Objs(key string) []Record {
	raw, _ := r[key].([]any)
	var out []Record
	for _, v := range raw {
		if m, ok := v.(map[string]any); ok {
			out = append(out, Record(m))
		}
	}
	return out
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

// Options configure one pi process.
type Options struct {
	Bin  string
	Args []string
	Dir  string // working directory for pi
}

// Client runs one pi process in RPC mode.
type Client struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser

	outR, outW *os.File
	errR, errW *os.File

	writeMu sync.Mutex
	seq     atomic.Int64
	pendMu  sync.Mutex
	pending map[string]chan Record

	done     chan struct{}
	doneOnce sync.Once
	errMu    sync.Mutex
	waitErr  error
	dropped  atomic.Int64
	longest  atomic.Int64

	tree procTree // pi and its descendants: a process group on unix, a job object on Windows
}

// New prepares the process and its pipes without starting anything. Start does that: the split
// lets the owner publish the client before the reader goroutine can call back into it.
func New(opts Options) (*Client, error) {
	if opts.Bin == "" {
		opts.Bin = "pi"
	}
	cmd := exec.Command(opts.Bin, append([]string{"--mode", "rpc"}, opts.Args...)...)
	cmd.Dir = opts.Dir
	cmd.SysProcAttr = procAttr()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return nil, err
	}
	cmd.Stdout = outW
	cmd.Stderr = errW

	return &Client{
		cmd:     cmd,
		stdin:   stdin,
		outR:    outR,
		outW:    outW,
		errR:    errR,
		errW:    errW,
		pending: make(map[string]chan Record),
		done:    make(chan struct{}),
	}, nil
}

// Start launches pi and begins reading records. onRecord runs on the reader goroutine for every
// record and must not block: a stalled reader stalls pi's stdout.
func (c *Client) Start(onRecord func(Record)) error {
	if err := c.cmd.Start(); err != nil {
		c.closePipes()
		return fmt.Errorf("start %s: %w", c.cmd.Path, err)
	}
	c.tree.attach(c.cmd)
	// The child owns the write ends now; drop the parent's copies or the reader never sees EOF.
	_ = c.outW.Close()
	_ = c.errW.Close()

	go c.read(c.outR, onRecord)
	go func() {
		err := c.cmd.Wait()
		c.errMu.Lock()
		c.waitErr = err
		c.errMu.Unlock()
		c.doneOnce.Do(func() { close(c.done) })
	}()
	return nil
}

func (c *Client) closePipes() {
	for _, f := range []*os.File{c.outR, c.errR, c.outW, c.errW} {
		if f != nil {
			_ = f.Close()
		}
	}
}

// Stderr is the child's stderr; diagnostics go there, never to stdout.
func (c *Client) Stderr() io.Reader { return c.errR }

// PID is the child's process id.
func (c *Client) PID() int {
	if c.cmd.Process == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

// Done is closed when the child exits.
func (c *Client) Done() <-chan struct{} { return c.done }

// Dropped counts protocol lines that were not valid JSON or were too large.
func (c *Client) Dropped() int64 { return c.dropped.Load() }

// ErrPiExited is returned when pi went away before it answered. It is a distinct error because
// the caller can retry a usage mistake, but a dead pi needs a restart.
var ErrPiExited = errors.New("pi exited before answering")

// Longest reports the size of the largest record parsed, in bytes.
func (c *Client) Longest() int64 { return c.longest.Load() }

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

	br := bufio.NewReader(r)
	for {
		line, tooLong, err := readLine(br)
		switch {
		case tooLong:
			// A record over maxRecord is dropped whole rather than truncated: half a JSON
			// object is worse than none, and the stream is re-synchronised at the newline.
			c.dropped.Add(1)
		case len(line) > 0:
			b := trimLF(line)
			if len(b) > 0 {
				var rec Record
				if json.Unmarshal(b, &rec) == nil {
					if n := int64(len(b)); n > c.longest.Load() {
						c.longest.Store(n)
					}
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
				} else {
					c.dropped.Add(1)
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// readLine returns the next newline-terminated record, however long it is: the reader's buffer
// is a buffer, not a limit. tooLong reports a record over maxRecord, whose tail is consumed and
// discarded so the next record still lines up.
func readLine(br *bufio.Reader) (line []byte, tooLong bool, err error) {
	for {
		chunk, rerr := br.ReadSlice('\n')
		if !tooLong {
			line = append(line, chunk...)
			if len(line) > maxRecord {
				tooLong = true
				line = nil
			}
		}
		if rerr == nil {
			return line, tooLong, nil
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		return line, tooLong, rerr
	}
}

func trimLF(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

// Write sends one record with no id and waits for nothing (extension_ui_response, and any
// command whose response nobody correlates with).
func (c *Client) Write(rec Record) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return c.writeLine(b)
}

func (c *Client) writeLine(b []byte) error {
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
	payload := make(Record, len(rec)+1)
	for k, v := range rec {
		payload[k] = v
	}
	payload["id"] = id
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	ch := make(chan Record, 1)
	c.pendMu.Lock()
	c.pending[id] = ch
	c.pendMu.Unlock()

	if err := c.writeLine(b); err != nil {
		c.forget(id)
		return nil, err
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, ErrPiExited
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
	}
}

func (c *Client) forget(id string) {
	c.pendMu.Lock()
	delete(c.pending, id)
	c.pendMu.Unlock()
}

// Close shuts pi down the orderly way: close stdin, then give it time, then kill the whole
// process tree (a wrapper like pi.cmd can otherwise leave node and its shells running).
// KillProcessGroup kills whatever is left in pi's process group. Called after pi has exited on
// its own: its children (a test runner, a build) are in the group and would otherwise keep
// running with nothing supervising them.
func (c *Client) KillProcessGroup() {
	if c.cmd.Process == nil {
		return
	}
	// Only if something is still in the group: killing a group id that has been reused for a
	// stranger's process would be the worst kind of cleanup.
	if !c.tree.alive(c.cmd) {
		return
	}
	c.tree.kill(c.cmd)
}

func (c *Client) Close(grace time.Duration) error {
	_ = c.stdin.Close()
	select {
	case <-c.done:
		return nil
	case <-time.After(grace):
		c.tree.kill(c.cmd)
		<-c.done
		return fmt.Errorf("pi did not exit within %s; killed", grace)
	}
}
