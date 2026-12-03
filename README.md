# pi-sup

Supervise a [pi](https://github.com/earendil-works/pi) coding agent over pi's own RPC protocol: no
tmux, no screen scraping, no keystrokes, and no "Enter means allow".

[![ci](https://github.com/TowardInfinity/pi-sup/actions/workflows/ci.yml/badge.svg)](https://github.com/TowardInfinity/pi-sup/actions/workflows/ci.yml)

A supervising agent (Claude, Codex, opencode, or a shell script) sees pi's status, hands it work,
and answers its permission prompts as structured data. One static binary, Linux/macOS/Windows.

## Install

```sh
# Linux / macOS: verifies the release's SHA256SUMS before installing
curl -fsSL https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/scripts/install.sh | bash

# Windows (PowerShell 5.1+)
irm https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/scripts/install.ps1 | iex
```

Or take a binary from [Releases](https://github.com/TowardInfinity/pi-sup/releases) (`linux`,
`darwin`, `windows` × `amd64`, `arm64`) and check it against `SHA256SUMS`. Or build it:

```sh
git clone https://github.com/TowardInfinity/pi-sup && cd pi-sup && make build   # Go 1.27+
```

Installers accept `PI_SUP_VERSION=v0.3.2`, `PI_SUP_BIN_DIR=/usr/local/bin`, `PI_SUP_REPO=owner/repo`.

**Setting it up with an agent:** point the agent at
[`docs/agent-setup.md`](docs/agent-setup.md). It installs pi-sup, installs the supervisor skill,
takes an inventory of pi's models and extensions, and checks the gate. After install,
`pi-sup guide` prints the same guide from the binary.

**pi itself is not bundled.** pi-sup spawns it:

```sh
npm install -g --ignore-scripts @earendil-works/pi-coding-agent   # Node 22.19+
pi --version
```

pi also needs a model provider configured before `start` can do anything.

**The permission gate is built in.** pi itself asks nothing before it runs a command, so
pi-sup carries its own small pi extension, [`internal/gate/pi-sup-gate.ts`](internal/gate/pi-sup-gate.ts),
compiled into the binary. `start` writes it to the state directory and passes it to pi with `-e`.
Every `bash` and `powershell` tool call then opens a dialog. No other extension is needed.
`--no-gate` turns it off, for when you bring your own permission extension.

**The denylist decides which commands reach the supervisor.** By default (`--gate=denylist`) the
daemon answers a gate dialog with "Allow once" by itself unless some part of the command is on
the denylist. It splits the command on `&&`, `||`, `;`, `|`, `&`, parentheses and newlines (not
inside quotes, comments or heredoc bodies), looks through wrappers (`env`, `nice`, `timeout`,
`xargs`, `if`, `do`, `{`, …), and checks each part on its own. The list is short on purpose: only
what cannot be undone from the repo, leaves the machine, or changes it outside the repo.
It reads POSIX shell only, so a `powershell` command always opens a dialog (`deny_rule`:
`hard to judge: powershell commands are not checked`); on Windows, have pi use its bash tool.

| Category | Asks for |
|---|---|
| destroys work | rm -r of the repo, its .git, or outside it |
| destroys work | git push --force |
| destroys work | git reset --hard |
| destroys work | git clean |
| destroys work | git filter-branch, filter-repo |
| leaves the machine | git push to the default branch |
| leaves the machine | gh pr merge, gh release, gh repo delete or transfer, gh api DELETE |
| leaves the machine | npm publish, docker push |
| changes the system | sudo, su, doas, pkexec |
| changes the system | launchctl, systemctl, crontab, security, osascript |
| changes the system | defaults write |
| changes the system | chmod or chown outside the repo |
| installs software | anything piped into a shell or interpreter |
| installs software | brew install |
| installs software | npm, pnpm or yarn global install |
| installs software | pipx install, uv tool install |
| installs software | cargo install, go install |
| reads a secret | printenv, gh auth token, git credential |
| writes outside the repo | tee, cp, mv, ln, sed -i, curl -o outside the repo |

Three checks apply to every part as well. **Writes outside the repo:** a `>`, `>>` or `&>` target
outside `--dir` (the system temp dir and `/dev/null`, `/dev/stdout`, `/dev/stderr`, `/dev/tty` are
fine); `cd` itself never asks, but it moves where later relative paths land. **Reads a secret:** a
word naming `.env*` (not `.env.example`), `~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.kube`, `.netrc`,
`.git-credentials`, `.npmrc`, `.pypirc`, `~/.config/gh/hosts.yml`, `~/.docker/config.json`, `*.pem`
or a keychain file, or a glob that would match one (`~/.s?h`); bare `env` too. A key handed to
ssh to log in with (`ssh -i ~/.ssh/key`, `-F`, `-o IdentityFile=`) is used, not read, so it runs. **Hard to judge:** a
command or subcommand name only the shell can expand (`$g push`, `git${IFS}push`, `g?t`),
`eval`/`sh -c` of computed text, a shell reading code from `<(…)` or `/dev/stdin`, an unknown `git`
global option (`git -c alias.p=push p`), and shell syntax pi-sup does not model: `$'…'` quoting,
brace expansion (`{git,push}`), arithmetic `(( ))`, a variable holding command text, and a `case`,
comment or unfinished heredoc inside `$(…)`. `crontab -l` and `[ -f x ]` are fine. The commands inside `$(…)`, backticks, `eval`, `sh -c`, `find -exec` and a
heredoc fed to a shell are checked like any other.

Left off on purpose: `git rebase`, `git branch -D` and `rm -r` inside the repo (undoable or
local); `python -c`, `node -e` (no worse than a script pi writes and runs); and routine remote
work: ssh, scp, rsync, `git push` to a branch that is not the default one, `gh pr create`,
comments and reviews, and curl or wget sending data. pi-sup is a bridge, not a guardrail: these
run and show in `watch` as `auto`, and the supervisor reviews the result. `git push` reads the
branch from the repo's own files; `main`, `master` and origin's default branch ask, and so does a
push whose branch it cannot tell (detached HEAD, or no repo).

The table is `Rules` in [`internal/gate/deny.go`](internal/gate/deny.go); a test fails when this
table and the code disagree. `scripts/replay-gate.sh` replays every bash call in your local pi
sessions through the gate and prints how many would open a dialog, and why; run it before and
after changing a rule. `--deny REGEX` (repeatable) and a `.pi-sup/deny` file in `--dir` (one
regular expression per line, `#` comments) add patterns, matched against each part. A dialog that
asks names its reason in `deny_rule`, such as `leaves the machine: git push`. Every command that ran
without a dialog shows in `pi-sup watch` as `NAME auto ID COMMAND`. `--gate=ask-all` brings back a
dialog for every command. "Allow for session" works in both modes.

What it is for: catching the risky command a careless model runs, not one trying to hide a command.
A model set on hiding one can write a script with its `write` tool and run it as `./x.sh`, which
looks harmless; no list catches that. For that threat, run pi under pi-sandbox or use
`--gate=ask-all`. `start` prints a warning when pi does not appear to run under pi-sandbox.

Another pi runner can load the same gate: `pi --mode rpc -e "$(pi-sup gate)"`. `pi-sup gate` writes
the file to the state directory and prints its path. If `@aliou/pi-guardrails` is installed too, set
its `features.permissionGate` to `false`: its file policies keep working, and each command asks once.

## Use

The short path is one call per task, the way you would type to pi yourself:

```
pi-sup ask "fix the failing test in parser_test.go and commit"   # prints pi's final reply
```

`ask` starts a worker for the current directory if none runs (`--dir`, `--name` pick another),
sends the task, waits for pi to settle (`--timeout`, default 540 seconds, under Claude Code's
10-minute cap on one Bash call), and prints pi's last message as plain text. The next `ask` goes to
the same pi session, so it remembers the task before. When a command needs you, `ask` prints the
dialog line and the two commands that answer it and go on, and exits 6:

```
pi dialog 3f2a… bash ⏎ ⏎ git push origin main [asks: leaves the machine: git push to the default branch]
answer with pi-sup answer 3f2a… once|deny, then pi-sup ask --resume
```

A wait that runs out exits 2 and leaves pi working; `pi-sup ask --resume` waits again. The rest of
the commands are for watching several workers, steering mid-task, and scripts:

```
pi-sup ask     "task" [--name NAME] [--dir DIR] [--timeout SECONDS]
pi-sup ask     --resume [--name NAME]                # keep waiting for the task already sent
pi-sup start   --dir ~/code/app [--idle-min 5] -- --no-session --no-extensions
pi-sup status                                      # pending_dialogs is what pi is waiting on
pi-sup dialogs                                     # the dialogs this daemon tracks, each with a status
pi-sup answer  <dialog-id> once|session|deny|stop|#INDEX|"exact option"
pi-sup answer  <dialog-id> --value "some text"     # input / editor dialogs
pi-sup answer  <dialog-id> --cancel                # dismiss anything, always allowed
pi-sup prompt  --behavior followUp "read docs/ROADMAP.md and do task 3"
pi-sup steer   "skip the migration, do the lint fix first"
pi-sup abort
pi-sup wait    --script --until settled|idle|dialog --timeout 300   # for scripts; settled also ends on a dialog
pi-sup log     -n 20
pi-sup watch                                       # every session: one line per dialog, idle, exit
pi-sup watch   --name pi -n 20                     # one session's event log, live, until it stops
pi-sup last                                        # the whole final reply
pi-sup stop
pi-sup version

pi-sup model    [provider/id]                      # list models, or switch
pi-sup thinking [level]                            # show levels, or set one
pi-sup compact  [instructions]                     # summarise pi's context to free it
pi-sup new                                         # fresh pi session, only while idle
pi-sup stats                                       # tokens, cost, context use

pi-sup skill install [--dir CLAUDE_DIR] [--force]  # the supervisor skill and /pi for Claude Code
pi-sup skill print                                 # the same instructions, for other agents
pi-sup guide                                       # the setup guide
pi-sup gate                                        # write the gate file, print its path (pi -e "$(pi-sup gate)")
```

**Controls.** `model`, `thinking`, `compact`, `new` and `stats` are the only pi commands pi-sup
forwards besides `prompt`, `steer` and `abort`. There is no raw pass-through: pi's RPC protocol
also has a `bash` command that would run a shell command without the gate.

- `model` takes `provider/id` or a bare id; a bare id that two providers share is refused with
  both names.
- `thinking` checks the level against the levels the current model supports.
- `new` is refused while pi works or waits on a dialog, and it ends every "Allow for session".
- To pick them at start instead: `pi-sup start -- --model provider/id --thinking high`.

Flags may appear before or after the message, except on `start`, which takes its own flags first
(`pi-sup start ~/app --idle-min 5` would pass both words to pi). Every command prints JSON except
`version`, which prints the version, and `ask`, which prints pi's reply or the dialog line.

Exit codes: `0` ok (a `wait` that timed out is still ok, and says `"timed_out": true`), `1` usage
(also: a bad `--name`, `steer` without exactly one message, `wait` without `--script`, `wait --timeout 0`), `2` nothing pending
or the request failed (also: a daemon already running for that name), `3` no daemon, `4` refused by
policy or token, `5` pi died mid-request, `6` `ask` stopped on a dialog (also `2`: `ask` ran out of
time, or pi is still on another task).

`--name` is a plain file name: letters, digits, `.`, `_` and `-`, up to 64 characters.

**Answers.** A gate dialog has four fixed options, and each alias maps to exactly one of them:

| Answer | Option |
|---|---|
| `once`, `allow`, `yes` | Allow once |
| `session`, `always` | Allow for session (this exact command, for this pi session) |
| `deny`, `no` | Deny (the model is told and goes on) |
| `stop` | Deny and stop (the run is aborted) |

A dialog from any other extension is answered by `#INDEX` or its exact option text only: pi-sup does
not guess what someone else's labels mean. A `confirm` takes `yes`/`no`; `input` and `editor` take
`--value TEXT`. `--cancel` dismisses any dialog.

**`watch`** follows every session and prints a line when one needs the supervisor (see *Several
agents*). **`watch --name NAME`** follows one session's event log instead, one line per event
(`-n` sets how much history to show first, `--json` prints JSONL, `--deltas` includes the streamed
partial messages), and exits 0 when that daemon stops.

An illustrative session, run against the fake pi in `testdata/fakepi` (ids shortened, `status`
fields trimmed):

```
$ pi-sup prompt "run the tests"
{"disposition": "started"}
$ pi-sup wait --script --until settled --timeout 300
{"state": "waiting-on-dialog", "run_pending": true, "pending_dialogs": [{"id": "dlg-17961…",
  "method": "select", "title": "pi-sup gate: bash\n\nrun the tests",
  "options": ["Allow once", "Allow for session", "Deny", "Deny and stop"], "status": "pending"}], …}
$ pi-sup answer dlg-17961… deny
{"id": "dlg-17961…", "answer": "Deny", "status": "answered", …}
$ pi-sup answer dlg-17961… deny
pi-sup: no pending dialog with that id          # exit 2
```

**Several agents at once:** one daemon per `--name`, each with its own pi process, port, state file,
log and dialogs.

```sh
pi-sup start --name a --dir wt-a
pi-sup start --name b --dir wt-b
pi-sup answer --name a <id-a> deny
pi-sup list                    # every session with its status; a crash leftover shows "not-running"
pi-sup wait --script --any     # the first busy session to settle or ask; prints its status
pi-sup watch                   # one line per dialog, idle, exit, stale dialog or lost daemon; never exits
```

`watch` is the long-running form: one watch for a whole supervising session, with no re-arming.
It polls every session's status (`--interval`, default 2 seconds), finds sessions started after
it, and prints each dialog once. On start it reports what already waits: pending dialogs and idle
workers. `watch a b` limits it to those names; `--all` is the v0.3 spelling and still works.

| Line | Means |
|---|---|
| `NAME dialog ID COMMAND` | a new dialog; `[asks: RULE]` names the denylist entry that sent it to you; `[repeats commit HASH "SUBJECT"]` when it would commit a topic the branch already has |
| `NAME auto ID COMMAND` | a command that ran without a dialog because no part of it is on the denylist (only those after the watch first saw the session) |
| `NAME stale ID waiting 15m0s: COMMAND` | a dialog still unanswered after `--stale` minutes (default 15, `0` off) |
| `NAME idle`, `NAME exited` | the worker settled, or its pi process ended |
| `NAME unresponsive` | the daemon is there but did not answer for 5 seconds (hung or overloaded); `NAME responsive` when it answers again |
| `NAME gone: REASON` | the daemon stopped; the reason comes from its log (`pi exited: exit status 3`, `stop requested`), and is missing when the daemon was killed outright |
| `NAME started` | a session reported gone came back under the same name |

`--exec CMD` runs `CMD` through the shell once per event, in order, with the event's JSON on stdin
and `PI_SUP_EVENT` and `PI_SUP_NAME` set. Use it to push events to a phone or a chat:

```sh
pi-sup watch --exec '[ "$PI_SUP_EVENT" != stale ] || curl -s -d "$PI_SUP_NAME is waiting on you" https://ntfy.example/pi'
```

The JSON carries the full command text, so send it only to a server you control.

A deny can carry a reason, which pi reads with the refused call instead of guessing why:

```sh
pi-sup answer --name a <id> deny --reason "already committed as 3f2a1c0; move on to 3f"
```

`wait --script --any` waits only on sessions that are working or waiting on a dialog when it starts: an idle
one would end the wait at once, every time. With no busy session it exits `2`. `wait --any a b`
limits it to those names.

A dialog id belonging to another instance is rejected (`exit 2`). Give each agent its own git
worktree if they edit the same repository: pi-sup isolates the supervisors, not the files.

## Integrations

The supervisor is an ordinary CLI with JSON output and exit codes, so an agent drives it with shell
commands. Wiring for the common ones ships here:

- **Claude Code:** a `pi-supervisor` skill plus a `/pi` command, both carried in the binary:
  ```sh
  pi-sup skill install     # into $CLAUDE_CONFIG_DIR, else ~/.claude; never through a link below it
  ```
  Then `/pi` in Claude Code reports on the worker, answers a pending dialog by policy, and makes
  sure one `watch` is running. A restarted or compacted supervisor forgets its watch; a
  SessionStart hook reminds it when workers run under the session's folder:
  ```json
  "SessionStart": [{"hooks": [{"type": "command", "timeout": 15,
    "command": "command -v pi-sup >/dev/null && pi-sup hook session-start || true"}]}]
  ```
  On Windows the command is
  `powershell -NoProfile -Command \"if (Get-Command pi-sup -ErrorAction SilentlyContinue) { pi-sup hook session-start }\"`,
  and `skill install` prints that form there. Merge the entry into an existing `SessionStart`
  list rather than replacing it.
  `pi-sup hook session-start` reads only the state files, never a daemon, and prints nothing
  when no live worker's folder contains, or sits inside, the session's folder.
- **Codex and opencode:** [`integrations/supervisor-rules.md`](integrations/supervisor-rules.md),
  added to the *supervisor's* own instruction file (`~/.codex/AGENTS.md`,
  `~/.config/opencode/AGENTS.md`). Not to the supervised repo's `AGENTS.md`: pi reads that one.
- **Anything else:** `pi-sup status` / `dialogs` / `answer` is the whole contract; see
  [`integrations/README.md`](integrations/README.md) for the policy the shipped ones encode.

## Why RPC instead of tmux

The first version of this tool lived in tmux: capture the pane, grep for the prompt, send `y`.
That inherits a fatal property of every TUI: **Enter on pi's permission prompt means allow**, so
any stray keystroke is an approval, and every safety check is a regex over rendered text.

pi exposes `--mode rpc`: JSONL on stdin/stdout. An extension that calls `ctx.ui.select` in RPC mode
sends the question to the client as a record, and pi-sup's gate does exactly that before each shell
command:

```json
{"type":"extension_ui_request","id":"…","method":"select",
 "title":"pi-sup gate: bash\n\ngit push origin main",
 "options":["Allow once","Allow for session","Deny","Deny and stop"]}
```

The supervisor answers with `{"type":"extension_ui_response","id":"…","value":"Deny"}`. Structured
in, structured out, identical on Linux, macOS and Windows, and it costs one process plus two pipes.
To see what pi is doing, as tmux used to show, run `pi-sup watch --name NAME`.

## Design

- **Daemon + client.** `pi-sup start` spawns a detached `pi-sup serve`, which owns the pi child
  process (pi's stdin is a pipe, so something has to hold it). The state directory is `$PI_SUP_STATE`,
  else `$XDG_STATE_HOME/pi-sup`, else `%LOCALAPPDATA%\pi-sup`, else `~/.local/state/pi-sup`. It is
  created `0700` and holds, per name, `<name>.state.json` (the loopback port and a random 192-bit
  token), `<name>.log` (pi's stderr) and `<name>.daemon.log` (the daemon's own output), all `0600`.
  Every CLI call is one authenticated JSON request.
- **The gate asks; the supervisor decides.** A command on the denylist reaches the supervising
  agent, which already knows the task and judges the command in that context. The rest run at
  once and are logged, so the supervisor reviews what matters instead of every `ls`.
- **The floor.** Six rules cover commands that no supervisor should approve unattended: privilege
  escalation (`sudo`, `su`, `doas`, `runas`), running downloaded code (`curl … | sh`,
  `sh -c "$(curl …)"`, `irm … | iex`), recursive deletes of `/`, `~` or a drive root, force
  pushes, package publishes, and `pi-sup` itself (so the worker cannot answer its own dialogs).
  A dialog that matches, or has no readable text, takes only a refusal: `deny`, `stop`, `no` or
  `--cancel`. By default pi-sup denies it at once without asking (`--no-auto-deny` leaves it
  pending for a human). The floor is a backstop for a supervisor's mistake, not a sandbox.
- **State from events, not from pixels.** `agent_start`/`agent_end`/`agent_settled` drive
  `working`/`idle`; `get_state` supplies model and session id; dialogs are tracked by id until
  answered or expired. `status` is a snapshot; `wait --until settled|idle|dialog` blocks on the same
  data.
- **Bounded event log.** `log` returns *summaries* (type, role, text preview, tool command, error,
  dialog title), not raw records: a system-prompt message carries the full tool schema and would
  swamp everything. `last` returns the whole final assistant message.
- **Idle nudge** (`--idle-min N`): after N idle minutes with no pending dialog, sends the nudge text
  (`--nudge`, else `<dir>/.pi-nudge`, else a generic "continue your plan" line). It is a normal
  prompt, not a keystroke, so it can never answer a dialog.

## Configuration

| Flag | Meaning |
|---|---|
| `--name` | instance name; state file and logs are per name (default `pi`) |
| `--dir` | working directory pi is started in (made absolute) |
| `--bin` | pi binary (default `$PI_SUP_BIN` or `pi`) |
| `--idle-min` | idle minutes before a nudge (0 = off) |
| `--nudge` | nudge text override |
| `--no-auto-deny` | leave dialogs that break the floor pending for a human instead of auto-denying |
| `--no-gate` | do not load the built-in gate (use only with your own permission extension) |
| `--gate` | `denylist` (default): commands off the denylist run without a dialog; `ask-all`: a dialog for every command |
| `--deny` | a regular expression added to the denylist, matched against each part of a command (repeatable); also read from `.pi-sup/deny` |
| `-- <args>` | everything after `--` is passed to pi (`--no-session`, `--no-extensions`, `--model …`, `--thinking …`) |

Environment: `PI_SUP_STATE` (state dir), `PI_SUP_BIN` (pi binary).

## Build and test

```sh
make ci      # gofmt check, vet, tests, build, cross-builds for linux/arm64, windows/amd64, darwin/arm64
make race    # the test suite under -race
make smoke   # live: real pi, start → status → log → stop
PI_SUP_SMOKE_PROMPT=1 make smoke   # + one real model turn whose sudo command must be auto-denied by the gate
make release VERSION=vX.Y.Z        # six static binaries + SHA256SUMS in dist/
```

Requires Go 1.27+ (and pi on `PATH` for `make smoke`). There are no dependencies outside the
standard library, and the binary is `CGO_ENABLED=0` and static, so the Windows build is a single
`.exe` with nothing to install alongside it.

The test suite drives a **fake pi**, a real subprocess speaking the same protocol, through the
daemon: prompt → dialog → answer → settled, auto-deny, refused allows, unknown dialog ids, dialog
expiry, shutdown ordering, malformed and oversized records, and pi exiting mid-call. A contract test
checks that the gate extension and the Go code use the same labels. On Windows, CI also checks that
the job object reaches a grandchild. [`docs/windows-checklist.md`](docs/windows-checklist.md) is the
manual check for a real Windows machine.

## Security

Read [SECURITY.md](SECURITY.md). Short version: the gate makes every denylisted shell command wait
for the supervisor (every command with `--gate=ask-all`), and the floor stops a supervisor from
approving the worst of them. Neither is a sandbox.
pi's other tools (`write`, `edit`) are not gated, and the model still runs with your privileges.

## Status

Unproven end to end: the built-in gate has not yet been run inside a real pi. The dialog path is
covered by the fake-pi tests and by a test that the extension and the Go code agree on the labels.
`PI_SUP_SMOKE_PROMPT=1 make smoke` is the check that would close that gap, on a machine with pi and
a working model.

## Choosing pi's extensions

The gate always loads, because pi keeps `-e` extensions even with `--no-extensions`. What else pi
loads is your choice, and it is a trade-off:

| Start | You get | You give up |
|---|---|---|
| `-- --no-extensions` | Every shell command is gated. Less memory. No second permission extension asking about the same command. Fewer startup crashes in RPC mode. | Extensions from your pi config: sub-agents (pi-subagents), provider extensions (some models disappear), pstack's extension (its skills still load). |
| no flag | Your normal pi, sub-agents and pstack included. | **Sub-agents are not gated.** pi-subagents runs a child inside the parent pi process (or in a detached runner), and the child does not load `-e` extensions, so its shell commands run without asking pi-sup. If `@aliou/pi-guardrails` is also installed, it adds its own dialogs, which pi-sup answers only by `#INDEX` or exact text. |

Use `--no-extensions` for unattended work, and use the full set only when you need sub-agents
and accept that their commands are not gated.

## License

MIT, see [LICENSE](LICENSE). Changelog: [CHANGELOG.md](CHANGELOG.md).
