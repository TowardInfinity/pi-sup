// Command fakepi is a stand-in for `pi --mode rpc` used by pi-sup's tests.
//
// It speaks enough of the protocol to exercise the daemon end to end: get_state, prompt (which
// opens a dialog shaped like pi-sup's own gate and reports the choice), steer, abort, and orderly
// shutdown on stdin EOF. It is deliberately dumb: no model, no network, no clock beyond what the
// tests ask for.
//
// Prompts that begin with "slow:" make it stay streaming for a moment so the tests can catch it
// mid-run. Prompts that begin with "danger:" open a dialog whose title contains the rest of the
// text, which is how the floor tests get a dangerous command into a dialog title. Prompts that
// begin with "fast:" start and settle the run right behind the reply. Prompts that begin with
// "say:" reply with the rest as pi's final message and open no dialog; every other run that opens
// a dialog ends with the message "SELECTION=<answer>".
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/gate"
)

type rec = map[string]any

func main() {
	out := json.NewEncoder(os.Stdout)
	var mu sync.Mutex
	send := func(r rec) {
		mu.Lock()
		defer mu.Unlock()
		_ = out.Encode(r)
	}

	in := bufio.NewReaderSize(os.Stdin, 1<<16)
	replies := map[string]chan string{}
	var repliesMu sync.Mutex

	fmt.Fprintln(os.Stderr, "fakepi: ready")

	// What the control commands change. "shared" exists under two providers so the tests can
	// see an ambiguous bare id refused.
	model := rec{"provider": "fake", "id": "model", "reasoning": true}
	models := []any{
		model,
		rec{"provider": "fake", "id": "shared", "reasoning": false},
		rec{"provider": "other", "id": "shared", "reasoning": false},
		rec{"provider": "router", "id": "vendor/slashed", "reasoning": true},
	}
	thinking := "medium"
	session := 1

	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return
		}
		var r rec
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		typ, _ := r["type"].(string)
		id, _ := r["id"].(string)

		switch typ {
		case "get_state":
			send(rec{"id": id, "type": "response", "command": "get_state", "success": true,
				"data": rec{"model": model, "thinkingLevel": thinking, "isStreaming": false,
					"sessionId": fmt.Sprintf("fake-session-%d", session)}})
		case "get_available_models":
			send(rec{"id": id, "type": "response", "command": typ, "success": true, "data": rec{"models": models}})
		case "set_model":
			ok := false
			for _, m := range models {
				if m := m.(rec); m["provider"] == r["provider"] && m["id"] == r["modelId"] {
					model, ok = m, true
				}
			}
			if !ok {
				send(rec{"id": id, "type": "response", "command": typ, "success": false, "error": "Model not found"})
				continue
			}
			if model["reasoning"] == false {
				thinking = "off"
			}
			send(rec{"id": id, "type": "response", "command": typ, "success": true, "data": model})
		case "get_available_thinking_levels":
			levels := []string{"off"}
			if model["reasoning"] == true {
				levels = []string{"off", "minimal", "low", "medium", "high"}
			}
			send(rec{"id": id, "type": "response", "command": typ, "success": true, "data": rec{"levels": levels}})
		case "set_thinking_level":
			thinking, _ = r["level"].(string)
			send(rec{"id": id, "type": "response", "command": typ, "success": true})
		case "new_session":
			session++
			send(rec{"id": id, "type": "response", "command": typ, "success": true, "data": rec{"cancelled": false}})
		case "compact":
			send(rec{"id": id, "type": "response", "command": typ, "success": true,
				"data": rec{"summary": "long text", "tokensBefore": 1000, "estimatedTokensAfter": 100}})
		case "get_session_stats":
			send(rec{"id": id, "type": "response", "command": typ, "success": true,
				"data": rec{"sessionId": fmt.Sprintf("fake-session-%d", session), "cost": 0.01}})
		case "extension_ui_response":
			rid, _ := r["id"].(string)
			val, _ := r["value"].(string)
			if v, ok := r["confirmed"].(bool); ok {
				val = fmt.Sprint(v)
			}
			if v, ok := r["cancelled"].(bool); ok && v {
				val = "<cancelled>"
			}
			repliesMu.Lock()
			ch := replies[rid]
			delete(replies, rid)
			repliesMu.Unlock()
			if ch != nil {
				ch <- val
			}
		case "delay":
			// a reply that arrives after the caller has given up
			ms, _ := r["ms"].(float64)
			go func(id string, ms float64) {
				time.Sleep(time.Duration(ms) * time.Millisecond)
				send(rec{"id": id, "type": "response", "command": "delay", "success": true, "data": rec{}})
			}(id, ms)
		case "prompt", "steer":
			msg, _ := r["message"].(string)
			if strings.HasPrefix(msg, "exit:") {
				// die without ever answering the prompt
				os.Exit(3)
			}
			send(rec{"id": id, "type": "response", "command": typ, "success": true,
				"data": rec{"disposition": "started"}})
			if strings.HasPrefix(msg, "fast:") {
				// a run that ends at once, as when the provider rejects the request: the
				// whole run is on the wire right behind the reply
				send(rec{"type": "agent_start"})
				send(rec{"type": "agent_end"})
				send(rec{"type": "agent_settled"})
				continue
			}
			go handle(msg, send, replies, &repliesMu)
		case "abort":
			send(rec{"id": id, "type": "response", "command": "abort", "success": true, "data": rec{}})
			send(rec{"type": "agent_settled"})
		default:
			send(rec{"id": id, "type": "response", "command": typ, "success": true, "data": rec{}})
		}
	}
}

func handle(msg string, send func(rec), replies map[string]chan string, mu *sync.Mutex) {
	// Failure modes the rpc tests drive.
	switch {
	case strings.HasPrefix(msg, "garbage:"):
		fmt.Println("this is not json")
		fmt.Println("{also not json")
	case strings.HasPrefix(msg, "oversized:"):
		// A valid record far larger than any reader buffer: a permission dialog carrying a
		// long command looks like this, and it must not be dropped.
		fmt.Printf("{\"type\":\"note\",\"pad\":\"%s\"}\n", strings.Repeat("x", 200000))
	case strings.HasPrefix(msg, "args:"):
		// report the command line, so a test can see what the daemon passed to pi
		send(rec{"type": "extension_ui_request", "id": "args", "method": "notify",
			"message": "ARGS=" + strings.Join(os.Args[1:], " ")})
		return
	case strings.HasPrefix(msg, "final:"):
		// answer, then exit immediately: the client must still see the last records
		defer os.Exit(0)
		send(rec{"type": "agent_settled"})
		fmt.Fprintln(os.Stdout, `{"type":"note","value":"the last record"}`)
		return
	}

	send(rec{"type": "agent_start"})
	reply := func(text string) {
		send(rec{"type": "message_end", "message": rec{"role": "assistant",
			"content": []rec{{"type": "text", "text": text}}}})
	}
	if text, ok := strings.CutPrefix(msg, "say:"); ok {
		reply(text)
		send(rec{"type": "agent_end"})
		send(rec{"type": "agent_settled"})
		return
	}

	slow := strings.HasPrefix(msg, "slow:")
	title := msg
	if danger := strings.HasPrefix(msg, "danger:"); danger {
		title = "danger: " + msg
	}
	if slow {
		time.Sleep(1500 * time.Millisecond)
	}

	tool := "bash"
	if rest, ok := strings.CutPrefix(title, "ps:"); ok { // ps:CMD asks as the powershell tool
		tool, title = "powershell", rest
	}
	dialogID := fmt.Sprintf("dlg-%d", time.Now().UnixNano())
	ch := make(chan string, 1)
	mu.Lock()
	replies[dialogID] = ch
	mu.Unlock()

	send(rec{
		"type":    "extension_ui_request",
		"id":      dialogID,
		"method":  "select",
		"title":   gate.TitlePrefix + tool + "\n\n" + title,
		"options": gate.Options,
	})

	var answer string
	select {
	case answer = <-ch:
	case <-time.After(20 * time.Second):
		answer = "<timeout>"
	}
	send(rec{"type": "extension_ui_request", "id": "n-" + dialogID, "method": "notify",
		"message": "SELECTION=" + answer, "notifyType": "info"})
	reply("SELECTION=" + answer)

	send(rec{"type": "agent_end"})
	send(rec{"type": "agent_settled"})
}
