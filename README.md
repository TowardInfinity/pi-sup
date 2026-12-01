# pi-sup

Supervise a **pi** coding agent over pi's own RPC protocol — no tmux, no screen scraping, no
keystrokes, and no "Enter means allow".

```
pi-sup start   --dir ~/code/app [--idle-min 5] -- --no-session
pi-sup status
pi-sup dialogs
pi-sup answer  <dialog-id> once|session|deny|stop|#INDEX|"exact option"
pi-sup answer  <dialog-id> --value "some text"     # input / editor dialogs
pi-sup answer  <dialog-id> --cancel                # dismiss anything, always allowed
pi-sup prompt  --behavior followUp "read docs/ROADMAP.md and do task 3"
pi-sup wait    --until settled --timeout 300        # ends on a dialog too
pi-sup log     -n 20
pi-sup last                                        # the whole final reply
pi-sup stop
```

Flags may appear before or after the message. Every command prints JSON. Exit codes: `0` ok, `1`
usage, `2` refused/nothing to do, `3` no daemon, `4` refused by policy, `5` pi died mid-request.

## Why RPC instead of tmux

The first version of this tool lived in tmux: capture the pane, grep for the prompt, send `y`.
That inherits a fatal property of every TUI: **Enter on pi's permission prompt means allow**, so
any stray keystroke is an approval, and every safety check is a regex over rendered text.

pi exposes `--mode rpc`: JSONL on stdin/stdout. Its permission gate (`@aliou/pi-guardrails`) has
an explicit RPC path — when `ctx.ui.custom()` is unavailable it calls

```ts
ctx.ui.select(`Dangerous command: ${reason}\n\n${command}`,
              ["Allow once", "Allow for session", "Deny", "Decline and stop"])
```

and **denies by default** if the client never answers. In RPC that arrives as:

```json
{"type":"extension_ui_request","id":"…","method":"select",
 "title":"Dangerous command: destructive file removal\n\n    sudo rm -rf /",
 "options":["Allow once","Allow for session","Deny","Decline and stop"]}
```

So the supervisor gets the reason, the exact command and four explicit choices as data, and
answers with `{"type":"extension_ui_response","id":"…","value":"Deny"}`. Structured in, structured
out, identical on Linux, macOS and Windows, and it costs one process plus two pipes.

## Design

- **Daemon + client.** `pi-sup start` spawns a detached `pi-sup serve`, which owns the pi child
  process (its stdin is a pipe, so something has to hold it). The state file
  (`$XDG_STATE_HOME/pi-sup/<name>.state.json`, or `%LOCALAPPDATA%\pi-sup` on Windows) carries the
  loopback port and a random token; every CLI call is one authenticated JSON request.
- **Two honesty layers.**
  - `policy`: a denylist of catastrophic spellings (sudo/su, `curl|sh`, `rm -rf /|~|..`,
    `.env`/`.ssh`/keys, force-push, `reset --hard`, publishes, plus the Windows set:
    `iwr|iex`, `certutil -urlcache`, recursive deletes at a drive root, `Set-ExecutionPolicy`,
    `reg … HKLM`, `netsh advfirewall`, `schtasks /create`, `vssadmin`, `new-localuser`,
    writes into `C:\Windows`). Matched case-insensitively against both the newline-flattened and
    newline-stripped dialog text, so a wrapped command still matches.
  - **Deny by default.** When a dialog matches the denylist — or carries no readable text at all —
    only deny-shaped answers (or `--cancel`) are accepted; there is no wording of an allow that
    gets through. Earlier this checked "does the chosen option contain the word allow", which an
    option worded "Yes" or "Run" would have defeated.
  - The **agent's judgment**, which the denylist does not replace. A denylisted dialog is
    auto-denied without asking (`--no-auto-deny` turns that off), and `answer … once|session` also
    refuses if the dialog matches, so a rushed supervisor cannot wave one through.
- **State from events, not from pixels.** `agent_start`/`agent_end`/`agent_settled` drive
  `working`/`idle`; `get_state` supplies model and session id; dialogs are tracked by id until
  answered. `status` is a snapshot, `wait --until settled|idle|dialog` blocks on the same data.
- **Bounded event log.** `log` returns *summaries* (type, role, text preview, tool command, error,
  dialog title), not raw records: a system-prompt message carries the full tool schema and would
  swamp everything. stderr goes to `<name>.log`.
- **Idle nudge** (`--idle-min N`): after N idle minutes with no pending dialog, sends the nudge
  text (`--nudge`, else `<dir>/.pi-nudge`, else a generic "continue your plan" line). It is a
  normal prompt, not a keystroke, so it can never answer anything.

## Build

```sh
make ci      # gofmt check, vet, tests, build, cross-builds (linux/arm64, windows/amd64, darwin/arm64)
make smoke   # live: real pi, start → status → log → stop
PI_SUP_SMOKE_PROMPT=1 make smoke   # + one real model turn that should raise a permission dialog
```

Requires Go 1.27+ and pi on `PATH` (override with `--bin` or `PI_SUP_BIN`). The binary is
`CGO_ENABLED=0` and static, so the Windows build is a single .exe with no runtime dependencies.

## Configuration

| Flag | Meaning |
|---|---|
| `--name` | instance name; state file and log are per name (default `pi`) |
| `--dir` | working directory pi is started in |
| `--bin` | pi binary (default `$PI_SUP_BIN` or `pi`) |
| `--idle-min` | idle minutes before a nudge (0 = off) |
| `--nudge` | nudge text override |
| `--no-auto-deny` | leave denylisted dialogs for a human instead of auto-denying |
| `-- <args>` | everything after `--` is passed to pi (`--no-session`, `--model …`, `-e …`) |

Environment: `PI_SUP_STATE` (state dir), `PI_SUP_BIN` (pi binary).

## Review and fixes (v0.1.1)

v0.1.0 was reviewed against the whole tree. It found one blocker and a list of majors; v0.1.1
fixes them (the review itself is not part of this repo).

| Finding | Fix |
|---|---|
| **Blocker:** the denylist only applied when the chosen option contained "allow", so "Yes"/"Run" skipped it | deny-by-default `buildAnswer`; only deny-shaped answers or `--cancel` on a denylisted or unreadable dialog |
| A dialog with no text could be allowed | unreadable dialog is never an allow |
| `once` could resolve to "Allow for session" | longest-phrase match, ambiguity is an error |
| `stop` closed "done" before pi was down; SIGTERM was swallowed | `Stop` closes the port, then pi, then done; signals call `Stop` |
| os/exec's pipes can drop pi's last records | pipes created with `os.Pipe`, read to EOF |
| `wait --until settled` blocked through a permission dialog | a dialog ends a settled wait |
| `wait` right after `prompt` could see idle | `runPending` until `agent_settled`; retries are not idle |
| dialogs never expired; the map grew | expire on settle; prune finished dialogs |
| two answers to one dialog could both reach pi | atomic `answering` claim, rollback on write failure |
| control port open to floods before the token check | 10 s request deadline, 1 MiB limit, 64 connections, constant-time token |
| 0755 dirs / 0644 logs / predictable temp file | 0700, 0600, `os.CreateTemp` |
| flags after a positional were dropped | flags parsed anywhere; unknown flags are errors |
| text/editor dialogs unanswerable | `--value TEXT`, `--cancel`, `--value` refused on denylisted dialogs |
| `log` truncated the reply to 160 chars | `pi-sup last` returns the whole final message |
| Windows: visible console for pi, `Kill` left children | `HideWindow|CREATE_NO_WINDOW`, `taskkill /T`; Unix kills the process group |
| `serve --dir` was ignored | `cmd.Dir` set |
| no race run | `make race` (`-race`, CGO_ENABLED=1) — clean |

## Verification status

- `make ci` green: gofmt, vet, unit tests, native build, and cross-builds for linux/arm64,
  windows/amd64, darwin/arm64. `make race` (`-race`) is clean.
- `internal/daemon` end-to-end tests drive a **fake pi** (a real subprocess speaking the RPC
  protocol) through the whole supervisor surface: prompt → dialog → answer → settled, the
  denylist auto-deny, a refused allow of a denylisted command, unknown dialog ids, the
  streaming-needs-a-behaviour rule, the control-protocol round trip, and pi exiting taking the
  daemon down and removing its state file.
- Live on toin: `start` → `get_state` (real model + session id) → `log` → `stop`, and pi's own
  error events surface correctly in the log (`OAuth … invalid_grant`, `429 FreeUsageLimitError`).
- **Not verified:** a real model turn reaching the guardrails dialog through this tool. No model
  on toin would run at test time (xai OAuth revoked, antigravity out of quota, OpenCode free tier
  exhausted, ollama stopped), so the last mile — real guardrails `select` → `pi-sup answer` — is
  covered only by (a) the fake-pi end-to-end tests and (b) a separate probe where the identical
  `ctx.ui.select` call was answered over RPC. Run `PI_SUP_SMOKE_PROMPT=1 make smoke` on a machine
  with a working model to close it.

## Known environment gotcha

On toin, pi crashes at startup in RPC mode when the full extension set is loaded: an extension
(`pi-extensions/session-recap`) touches a stale `ctx` after session replacement and the uncaught
exception kills the Node process. The smoke script therefore runs pi with `--no-extensions` plus
an explicit `-e` for the guardrails and permission-gate extensions only.
