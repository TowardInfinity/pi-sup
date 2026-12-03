package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/daemon"
	"github.com/TowardInfinity/pi-sup/internal/rpc"
)

// cmdWatch follows every session by default: one line per dialog, idle, exit or lost daemon.
// --name, -n or --deltas follow one session's event log instead, record by record. --all is the
// v0.3 spelling of the default and still accepted.
func cmdWatch(args []string) error {
	pos, f, err := parseArgs(args, []string{"n", "name", "interval", "stale", "exec"}, []string{"json", "deltas", "all"})
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	_, hasName := f.vals["name"]
	_, hasN := f.vals["n"]
	oneLog := hasName || hasN || f.flag("deltas")
	if !oneLog {
		return watchAll(pos, f)
	}
	if f.flag("all") {
		return fail(exitUsage, "watch follows every session by default; --name, -n and --deltas follow one log, so they do not go with --all")
	}
	for _, all := range []string{"interval", "stale", "exec"} {
		if _, ok := f.vals[all]; ok {
			return fail(exitUsage, "--%s is for watching every session, not one log (--name, -n, --deltas)", all)
		}
	}
	if len(pos) > 0 {
		return fail(exitUsage, "usage: pi-sup watch [NAME...], or watch --name NAME [-n N] [--json] [--deltas] for one log")
	}
	n, err := f.num("n", 20)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	name := f.str("name", "pi")
	out := json.NewEncoder(os.Stdout)

	var since uint64
	failures := 0
	for first := true; ; first = false {
		req := daemon.Request{Cmd: "events", Since: since, TimeoutMS: 25000}
		if first {
			req.N = n
		}
		resp, err := daemon.Call(stateDir(), name, req, time.Minute)
		switch {
		case errors.Is(err, daemon.ErrNotRunning) && !first:
			fmt.Fprintln(os.Stderr, "pi-sup: the daemon stopped")
			return nil
		case err != nil:
			// A stopping daemon can drop the long poll; the next call tells us which it was.
			if failures++; failures > 3 || first {
				return callFail(err)
			}
			time.Sleep(200 * time.Millisecond)
			continue
		case !resp.OK:
			return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
		}
		failures = 0

		var page daemon.Events
		raw, _ := json.Marshal(resp.Data)
		if err := json.Unmarshal(raw, &page); err != nil {
			return fail(exitUsage, "bad events reply: %v", err)
		}
		if page.Dropped {
			fmt.Fprintln(os.Stderr, "pi-sup: some events left the log before they could be shown")
		}
		for _, rec := range page.Events {
			if rec.Str("type") == "message_update" && !f.bools["deltas"] {
				continue
			}
			if f.bools["json"] {
				_ = out.Encode(rec)
			} else {
				fmt.Println(watchLine(rec))
			}
		}
		since = page.Next
	}
}

// watchLine renders a summarized record as "seq type key=value ...", keys sorted.
func watchLine(rec rpc.Record) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%5v %-22s", rec["seq"], rec.Str("type"))
	keys := make([]string, 0, len(rec))
	for k := range rec {
		if k != "seq" && k != "type" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := fmt.Sprint(rec[k])
		if s, ok := rec[k].(string); ok {
			v = s
		} else if raw, err := json.Marshal(rec[k]); err == nil {
			v = string(raw)
		}
		v = strings.ReplaceAll(v, "\n", " ⏎ ")
		if r := []rune(v); len(r) > 160 {
			v = string(r[:159]) + "…"
		}
		if strings.ContainsAny(v, " \t") {
			v = fmt.Sprintf("%q", v)
		}
		fmt.Fprintf(&b, " %s=%s", k, v)
	}
	return strings.TrimRight(b.String(), " ")
}
