package daemon

import (
	"fmt"
	"strings"

	"github.com/TowardInfinity/pi-sup/internal/rpc"
)

// summarize keeps what a supervisor needs to see (what happened, what was asked, what broke)
// and drops the parts that are only meaningful to a UI: full system prompts, tool schemas,
// streamed deltas.
func summarize(rec rpc.Record) rpc.Record {
	out := rpc.Record{"type": rec.Str("type")}
	typ := rec.Str("type")

	switch typ {
	case "response":
		out["command"] = rec.Str("command")
		out["success"] = rec.Bool("success")
		if e := rec.Str("error"); e != "" {
			out["error"] = e
		}
		if data := rec.Obj("data"); data != nil {
			if d, ok := data["disposition"].(string); ok {
				out["disposition"] = d
			}
		}
	case "message_start", "message_end", "message_update":
		if msg := rec.Obj("message"); msg != nil {
			role := msg.Str("role")
			out["role"] = role
			if role == "assistant" || role == "user" {
				out["text"] = preview(textOf(msg), 160)
			}
			if e := msg.Str("errorMessage"); e != "" {
				out["error"] = e
			}
			if sr := msg.Str("stopReason"); sr != "" {
				out["stop_reason"] = sr
			}
		}
		if upd := rec.Obj("assistantMessageEvent"); upd != nil {
			out["delta"] = preview(upd.Str("delta"), 80)
		}
	case "tool_execution_start", "tool_execution_end", "tool_call", "tool_result":
		out["tool"] = firstNonEmpty(rec.Str("toolName"), rec.Str("name"))
		if in := rec.Obj("input"); in != nil {
			out["command"] = preview(firstNonEmpty(in.Str("command"), in.Str("path"), in.Str("query")), 200)
		}
		out["is_error"] = rec.Bool("isError")
	case "extension_ui_request":
		out["method"] = rec.Str("method")
		out["id"] = rec.Str("id")
		if t := rec.Str("title"); t != "" {
			out["title"] = preview(t, 300)
		}
		if opts := rec.Strs("options"); len(opts) > 0 {
			out["options"] = opts
		}
		if msg := rec.Str("message"); msg != "" {
			out["message"] = preview(msg, 300)
		}
	case "agent_end":
		out["will_retry"] = rec.Bool("willRetry")
	case "agent_settled":
		out["aborted"] = rec.Bool("aborted")
	case "session_error", "error":
		out["error"] = preview(firstNonEmpty(rec.Str("message"), rec.Str("error")), 300)
	}
	// full_text is for `last`, not for readers of `log`: bounded, and only on the final message.
	if typ == "message_end" {
		if t, ok := keepFull(rec); ok {
			out["full_text"] = t
		}
	}
	return out
}

// keepFull returns the assistant reply body for storage.
func keepFull(rec rpc.Record) (string, bool) {
	msg := rec.Obj("message")
	if msg == nil || msg.Str("role") != "assistant" {
		return "", false
	}
	full := textOf(msg)
	if len(full) == 0 || len(full) > 64<<10 {
		return "", false
	}
	return full, true
}

func textOf(msg rpc.Record) string {
	switch v := msg["content"].(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if s, ok := m["text"].(string); ok {
					b.WriteString(s)
					b.WriteString(" ")
				}
			}
		}
		return b.String()
	}
	return ""
}

func preview(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

var _ = fmt.Sprintf
