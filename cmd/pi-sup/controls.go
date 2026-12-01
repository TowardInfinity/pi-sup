package main

import (
	"time"

	"github.com/TowardInfinity/pi-sup/internal/daemon"
)

// control is one of the named pi controls: model, thinking, compact, new, stats. Each takes at
// most one optional argument; none of them is a way to send pi a raw RPC command.
type control struct {
	usage   string
	takes   bool // takes an optional argument
	timeout time.Duration
}

var controls = map[string]control{
	"model":    {"pi-sup model [provider/id]   (no argument: list models)", true, 60 * time.Second},
	"thinking": {"pi-sup thinking [level]       (no argument: show the levels this model supports)", true, 60 * time.Second},
	"compact":  {"pi-sup compact [instructions]", true, 11 * time.Minute},
	"new":      {"pi-sup new                    (fresh session; refused while pi is busy)", false, 60 * time.Second},
	"stats":    {"pi-sup stats", false, 30 * time.Second},
}

func cmdControl(name string, args []string) error {
	c := controls[name]
	pos, f, err := parseArgs(args, []string{"name"}, nil)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) > 1 || (len(pos) == 1 && !c.takes) {
		return fail(exitUsage, "usage: %s", c.usage)
	}
	req := daemon.Request{Cmd: name}
	if len(pos) == 1 {
		req.Message = pos[0]
	}
	resp, err := daemon.Call(stateDir(), f.str("name", "pi"), req, c.timeout)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	return printJSON(resp.Data)
}
