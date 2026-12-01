package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/rpc"
)

// The controls below are the only pi RPC commands pi-sup forwards besides prompt, steer and
// abort. Each one is named on purpose: pi's RPC protocol also has a `bash` command that runs a
// shell command without passing the gate, so a raw pass-through would be a hole in it.

// compactTimeout bounds `compact`: pi summarises the whole conversation with the model.
const compactTimeout = 10 * time.Minute

// Model is one model pi can use, reduced to what a supervisor picks by.
type Model struct {
	Provider  string `json:"provider"`
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Reasoning bool   `json:"reasoning"`
}

// Ref is the provider/id form `pi-sup model` accepts and prints.
func (m Model) Ref() string {
	if m.Provider == "" {
		return m.ID
	}
	return m.Provider + "/" + m.ID
}

func modelOf(r rpc.Record) Model {
	return Model{Provider: r.Str("provider"), ID: r.Str("id"), Name: r.Str("name"), Reasoning: r.Bool("reasoning")}
}

// call sends one control command to pi.
func (d *Daemon) call(ctx context.Context, cmd rpc.Record, timeout time.Duration) (rpc.Record, error) {
	c := d.rpcClient()
	if c == nil {
		return nil, errors.New("pi is not running")
	}
	return c.Call(ctx, cmd, timeout)
}

// refreshState reads model, thinking level and session from pi, so status never shows what
// was true before a control changed it.
func (d *Daemon) refreshState(ctx context.Context) error {
	resp, err := d.call(ctx, rpc.Record{"type": "get_state"}, 15*time.Second)
	if err != nil {
		return err
	}
	data := resp.Obj("data")
	if data == nil {
		return errors.New("get_state returned no data")
	}
	d.mu.Lock()
	if m := data.Obj("model"); m != nil {
		d.model = modelOf(m).Ref()
	}
	d.thinking = data.Str("thinkingLevel")
	d.session = data.Str("sessionId")
	d.ready = true
	d.mu.Unlock()
	d.broadcast()
	return nil
}

// Models lists the models pi has configured, with the current one.
func (d *Daemon) Models(ctx context.Context) (current string, models []Model, err error) {
	resp, err := d.call(ctx, rpc.Record{"type": "get_available_models"}, 30*time.Second)
	if err != nil {
		return "", nil, err
	}
	if data := resp.Obj("data"); data != nil {
		for _, m := range data.Objs("models") {
			models = append(models, modelOf(m))
		}
	}
	d.mu.Lock()
	current = d.model
	d.mu.Unlock()
	return current, models, nil
}

// resolveModel finds the one model a spec names: an exact provider/id first, then a bare id.
// Model ids can contain a slash themselves (openrouter's are vendor/model), which is why the
// full ref is tried before the spec is read as an id.
func resolveModel(spec string, models []Model) (Model, error) {
	for _, m := range models {
		if strings.EqualFold(m.Ref(), spec) {
			return m, nil
		}
	}
	var hits []Model
	for _, m := range models {
		if strings.EqualFold(m.ID, spec) {
			hits = append(hits, m)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return Model{}, fmt.Errorf("%w: no model %q; `pi-sup model` lists them", ErrBadArg, spec)
	}
	refs := make([]string, len(hits))
	for i, m := range hits {
		refs[i] = m.Ref()
	}
	return Model{}, fmt.Errorf("%w: %q matches %s; give provider/id", ErrBadArg, spec, strings.Join(refs, ", "))
}

// SetModel switches pi to the model spec names.
func (d *Daemon) SetModel(ctx context.Context, spec string) (Model, error) {
	_, models, err := d.Models(ctx)
	if err != nil {
		return Model{}, err
	}
	m, err := resolveModel(spec, models)
	if err != nil {
		return Model{}, err
	}
	if _, err := d.call(ctx, rpc.Record{"type": "set_model", "provider": m.Provider, "modelId": m.ID}, 30*time.Second); err != nil {
		return Model{}, err
	}
	return m, d.refreshState(ctx)
}

// Thinking is the current thinking level and the levels the current model supports.
type Thinking struct {
	Level  string   `json:"level"`
	Levels []string `json:"levels"`
}

func (d *Daemon) Thinking(ctx context.Context) (Thinking, error) {
	if err := d.refreshState(ctx); err != nil {
		return Thinking{}, err
	}
	resp, err := d.call(ctx, rpc.Record{"type": "get_available_thinking_levels"}, 15*time.Second)
	if err != nil {
		return Thinking{}, err
	}
	t := Thinking{Levels: resp.Obj("data").Strs("levels")}
	d.mu.Lock()
	t.Level = d.thinking
	d.mu.Unlock()
	return t, nil
}

// SetThinking sets a level the current model supports. pi clamps an unsupported level without
// saying so, so the level is checked here first.
func (d *Daemon) SetThinking(ctx context.Context, level string) (Thinking, error) {
	t, err := d.Thinking(ctx)
	if err != nil {
		return t, err
	}
	level = strings.ToLower(level)
	if !slices.Contains(t.Levels, level) {
		return t, fmt.Errorf("%w: this model supports thinking levels %s", ErrBadArg, strings.Join(t.Levels, ", "))
	}
	if _, err := d.call(ctx, rpc.Record{"type": "set_thinking_level", "level": level}, 15*time.Second); err != nil {
		return t, err
	}
	return d.Thinking(ctx)
}

// Compact asks pi to summarise its conversation to free context.
func (d *Daemon) Compact(ctx context.Context, instructions string) (rpc.Record, error) {
	cmd := rpc.Record{"type": "compact"}
	if instructions != "" {
		cmd["customInstructions"] = instructions
	}
	resp, err := d.call(ctx, cmd, compactTimeout)
	if err != nil {
		return nil, err
	}
	// A copy: the reader goroutine still holds pi's record and summarises it for the log.
	data := maps.Clone(resp.Obj("data"))
	delete(data, "summary") // the whole summary is noise on a terminal; `pi-sup last` is for text
	return data, nil
}

// ErrBadArg is a control argument pi cannot take: an unknown or ambiguous model, a thinking
// level the model does not support.
var ErrBadArg = errors.New("bad argument")

// ErrBusy refuses a control that would cut a run or a dialog short.
var ErrBusy = errors.New("pi is busy")

// NewSession starts a fresh pi session. It refuses while pi is working or waiting on a dialog,
// so no dialog of the old session is left pending against the new one.
func (d *Daemon) NewSession(ctx context.Context) (rpc.Record, error) {
	d.mu.Lock()
	busy := d.stream || d.runPending || len(d.pendingLocked()) > 0
	d.mu.Unlock()
	if busy {
		return nil, fmt.Errorf("%w: wait for idle, or abort first", ErrBusy)
	}
	resp, err := d.call(ctx, rpc.Record{"type": "new_session"}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if err := d.refreshState(ctx); err != nil {
		return nil, err
	}
	data := maps.Clone(resp.Obj("data")) // see Compact: the reader still holds the original
	if data == nil {
		data = rpc.Record{}
	}
	d.mu.Lock()
	data["session_id"] = d.session
	d.lastText = ""
	d.mu.Unlock()
	return data, nil
}

// Stats is pi's token, cost and context-window use for this session.
func (d *Daemon) Stats(ctx context.Context) (rpc.Record, error) {
	resp, err := d.call(ctx, rpc.Record{"type": "get_session_stats"}, 15*time.Second)
	if err != nil {
		return nil, err
	}
	return maps.Clone(resp.Obj("data")), nil
}
