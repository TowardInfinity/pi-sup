# pi-sup

Supervise a [pi](https://github.com/earendil-works/pi) coding agent over pi's own RPC protocol — no
tmux, no screen scraping, no keystrokes, and no "Enter means allow".

A supervising agent (Claude, Codex, opencode, or a shell script) sees pi's status, hands it work,
and answers its permission prompts as structured data. One static binary, Linux/macOS/Windows.

## Install

```sh
# Linux / macOS — verifies the release's SHA256SUMS before installing
curl -fsSL https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/scripts/install.sh | bash

# Windows (PowerShell 5.1+)
irm https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/scripts/install.ps1 | iex
```

Or take a binary from [Releases](https://github.com/TowardInfinity/pi-sup/releases) (`linux`,
`darwin`, `windows` × `amd64`, `arm64`) and check it against `SHA256SUMS`. Or build it:

```sh
git clone https://github.com/TowardInfinity/pi-sup && cd pi-sup && make build   # Go 1.27+
```

Installers accept `PI_SUP_VERSION=v0.1.1`, `PI_SUP_BIN_DIR=/usr/local/bin`, `PI_SUP_REPO=owner/repo`.

**pi itself is not bundled** — pi-sup spawns it:

```sh
npm install -g --ignore-scripts @earendil-works/pi-coding-agent   # Node 22.19+
pi --version
```

pi also needs a model provider configured before `start` can do anything.

## Use

```
pi-sup start   --dir ~/code/app [--idle-min 5] -- --no-session
pi-sup status
pi-sup dialogs
pi-sup answer  <dialog-id> once|session|deny|stop|#INDEX|"exact option"
pi-sup answer  <dialog-id> --value "some text"     # input / editor dialogs
pi-sup answer  <dialog-id> --cancel                # dismiss anything, always allowed
pi-sup prompt  --behavior followUp "read docs/ROADMAP.md and do task 3"
pi-sup steer   "skip the migration, do the lint fix first"
pi-sup abort
pi-sup wait    --until settled|idle|dialog --timeout 300   # settled also ends on a dialog
pi-sup log     -n 20
pi-sup last                                        # the whole final reply
pi-sup stop
pi-sup version
```

Flags may appear before or after the message. Every command prints JSON.

Exit codes: `0` ok, `1` usage, `2` nothing pending / refused while a prompt is up, `3` no daemon,
`4` refused by policy or token, `5` pi died mid-request.

**Several agents at once:** one daemon per `--name`, each with its own pi process, port, state file,
log and dialogs.

```sh
pi-sup start --name a --dir wt-a
pi-sup start --name b --dir wt-b
pi-sup answer --name a <id-a> deny
```

A dialog id belonging to another instance is rejected (`exit 2`). Give each agent its own git
worktree if they edit the same repository — pi-sup isolates the supervisors, not the files.

## Integrations

The supervisor is an ordinary CLI — JSON out, honest exit codes — so an agent drives it with shell
commands. Wiring for the common ones ships here:

- **Claude Code** — a `pi-supervisor` skill plus a `/pi` command:
  ```sh
  ./integrations/claude-code/install.sh     # copies into ${CLAUDE_CONFIG_DIR:-$HOME/.claude}
  ```
  Then `/pi` in Claude Code reports on the worker, answers a pending dialog by policy, and re-arms
  the watcher.
- **Codex and opencode** — append [`integrations/AGENTS.md`](integrations/AGENTS.md) to the
  supervised repo's `AGENTS.md` (or Codex's `~/.codex/AGENTS.md`).
- **Anything else** — `pi-sup status` / `dialogs` / `answer` is the whole contract; see
  [`integrations/README.md`](integrations/README.md) for the policy the shipped ones encode.

## Why RPC instead of tmux

The first version of this tool lived in tmux: capture the pane, grep for the prompt, send `y`.
That inherits a fatal property of every TUI: **Enter on pi's permission prompt means allow**, so
any stray keystroke is an approval, and every safety check is a regex over rendered text.

pi exposes `--mode rpc`: JSONL on stdin/stdout. Its permission gate (`@aliou/pi-guardrails`) has an
explicit RPC path — when `ctx.ui.custom()` is unavailable it calls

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

So the supervisor gets the reason, the exact command and four explicit choices as data, and answers
with `{"type":"extension_ui_response","id":"…","value":"Deny"}`. Structured in, structured out,
identical on Linux, macOS and Windows, and it costs one process plus two pipes.

## Design

- **Daemon + client.** `pi-sup start` spawns a detached `pi-sup serve`, which owns the pi child
  process (pi's stdin is a pipe, so something has to hold it). The state file
  (`$PI_SUP_STATE`, else `$XDG_STATE_HOME/pi-sup/<name>.state.json`, else
  `%LOCALAPPDATA%\pi-sup` on Windows) carries the loopback port and a random token; every CLI call
  is one authenticated JSON request.
- **Two honesty layers.**
  - `policy`: a denylist of catastrophic spellings (sudo/su, `curl|sh`, `rm -rf /|~|..`,
    `.env`/`.ssh`/keys, force-push, `reset --hard`, publishes, plus the Windows set: `iwr|iex`,
    `certutil -urlcache`, recursive deletes at a drive root, `Set-ExecutionPolicy`, `reg … HKLM`,
    `netsh advfirewall`, `schtasks /create`, `vssadmin`, `new-localuser`, writes into
    `C:\Windows`). Matched case-insensitively against both the newline-flattened and
    newline-stripped dialog text, so a wrapped command still matches.
  - **Deny by default.** When a dialog matches the denylist — or carries no readable text at all —
    only refusal-shaped answers (or `--cancel`) are accepted; no wording of an allow gets through.
  - The **agent's judgment**, which the denylist does not replace. A denylisted dialog is
    auto-denied without asking (`--no-auto-deny` turns that off), and `answer … once|session` also
    refuses if the dialog matches, so a rushed supervisor cannot wave one through.
- **State from events, not from pixels.** `agent_start`/`agent_end`/`agent_settled` drive
  `working`/`idle`; `get_state` supplies model and session id; dialogs are tracked by id until
  answered or expired. `status` is a snapshot; `wait --until settled|idle|dialog` blocks on the same
  data.
- **Bounded event log.** `log` returns *summaries* (type, role, text preview, tool command, error,
  dialog title), not raw records: a system-prompt message carries the full tool schema and would
  swamp everything. `last` returns the whole final assistant message. stderr goes to `<name>.log`.
- **Idle nudge** (`--idle-min N`): after N idle minutes with no pending dialog, sends the nudge text
  (`--nudge`, else `<dir>/.pi-nudge`, else a generic "continue your plan" line). It is a normal
  prompt, not a keystroke, so it can never answer a dialog.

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

## Build and test

```sh
make ci      # gofmt check, vet, tests, build, cross-builds (linux/arm64, windows/amd64, darwin/arm64)
make race    # the test suite under -race
make smoke   # live: real pi, start → status → log → stop
PI_SUP_SMOKE_PROMPT=1 make smoke   # + one real model turn that should raise a permission dialog
make release VERSION=vX.Y.Z        # six static binaries + SHA256SUMS in dist/
```

Requires Go 1.27+ (and pi on `PATH` for `make smoke`). There are no dependencies outside the
standard library, and the binary is `CGO_ENABLED=0` and static, so the Windows build is a single
`.exe` with nothing to install alongside it.

The test suite drives a **fake pi** — a real subprocess speaking the same protocol — through the
whole surface: prompt → dialog → answer → settled, auto-deny, refused allows, unknown dialog ids,
dialog expiry, shutdown ordering, malformed and oversized records, and pi exiting mid-call.

## Security

Read [SECURITY.md](SECURITY.md). Short version: the denylist and deny-by-default answer path guard
against a supervisor approving something catastrophic — they are not a sandbox, and the model still
runs commands with your privileges.

## Status

Working, tested against pi 1.7.0. The one gap: a real model turn has only been observed reaching
`get_state`/events, not raising a live guardrails dialog through this tool; the dialog path is
covered by the fake-pi end-to-end tests and by a direct RPC probe. `PI_SUP_SMOKE_PROMPT=1 make
smoke` closes it on a machine with a working model.

If pi crashes at startup in RPC mode with a large extension set, run it with `--no-extensions` plus
`-e` for the extensions you need; the smoke script does exactly that.

## License

MIT — see [LICENSE](LICENSE). Changelog: [CHANGELOG.md](CHANGELOG.md).
