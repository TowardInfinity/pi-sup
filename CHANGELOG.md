# Changelog

## v0.5.1 — 2026-12-03

Fixes from a run on a slow Windows 10 workstation.

- **The test suite builds the fake pi once per package**, without VCS stamping. It was built once
  per test, about 15 seconds each on that machine, so `go test ./...` hit its 10-minute timeout.
- **`.gitattributes` checks out LF everywhere.** With `core.autocrlf=true`, `gofmt -l .` listed
  every file. CI now runs the gofmt check on Windows too.
- **`skill install` prints a SessionStart hook that works on Windows** (through
  `powershell -NoProfile -Command`), and says to merge it into an existing list.
- **A slow git no longer turns the repeated-commit check off without a word.** Each git call gets
  10 s instead of 3 s for both, and when git still runs out of time `status` adds a warning and
  `watch` marks the dialog `[repeats: unknown, git too slow]`. Before, it looked like a branch with
  no commits.
- **The printed hook's timeout is 15 s**, up from 5: on that machine each process start took about
  2.5 s and the hook as a whole took over 6 s.
- **`start` notes on Windows** that every `powershell` command opens a dialog, and that pi's bash
  tool avoids that.

## v0.5.0 — 2026-12-03

The gate opened a supervisor dialog for every shell command, so supervisors spent their time on
`ls` and `go test` (#4). Now only commands on a denylist reach them.

### Breaking

- **Bash commands off the denylist run without a dialog.** `--gate=ask-all` brings back a dialog
  for every command. Every `powershell` command still asks.
- **`wait` needs `--script`.**

### Changes

- **Denylist gate, the new default.** The daemon splits each gated command into parts (on `&&`,
  `||`, `;`, `|`, `&`, parentheses and newlines, not inside quotes, comments or heredoc bodies),
  looks through wrappers such as `env`, `nice`, `xargs`, `if` and `{`, and answers "Allow once"
  itself unless a part destroys work, leaves the machine, changes the system, installs software,
  reads a secret, writes outside `--dir`, or names a command only the shell can expand. Commands
  inside `$(…)`, `eval`, `sh -c`, `find -exec` and heredocs fed to a shell are checked too. The
  list is the `Rules` table in `internal/gate/deny.go`, mirrored in the README by a test. A dialog
  that asks names its reason in `deny_rule`.
- **`pi-sup ask "TASK"`**: delegation in one call. It starts a worker if none runs, sends the
  task, waits, and prints pi's final reply as plain text; the next `ask` continues the same pi
  session. A dialog prints its line and the commands that answer it, and exits 6; `ask --resume`
  waits again. The default `--timeout` of 540 seconds stays under Claude Code's cap on one Bash call.
  A run that ends with no reply (an error, an abort, a stop) exits 2 instead of printing the reply
  to the task before: `last` now says whether its text is `current`.
- **The supervisor skill is the `ask` loop** (1,848 words to 571); watching several workers,
  steering, models and the full dialog policy moved to `reference.md`, which `skill install` now
  copies too. `supervisor-rules.md` got the same cut, and the setup guide's smoke test, which still
  used a bare `wait`, now uses `ask`.
- `skill install --force` over a linked skill dir failed once the dir held two files.
- **Nothing pi said is lost on `stop`.** When pi's newest reply was never fetched with `last` (or
  printed by `ask`), `stop` prints it as `unread_reply`.
- **`prompt` and `steer` print `"accepted": true`**, so a prompt pi took with no data no longer
  reads as nothing happening.
- **`ask` prints the whole command** under the dialog line when that line cuts it (300
  characters, one line).
- **A bridge, not a guardrail.** "Leaves the machine" asks only for what is public or hard to take
  back: `git push` to the default branch (read from the repo's files; an unknown branch counts),
  `gh pr merge`, `gh release`, `gh repo delete|archive|transfer|rename`, `gh api -X DELETE`,
  `npm publish`, `docker push`. ssh, scp, rsync, a push to a feature branch, `gh pr create` and
  curl sending data run and show as `auto`. A key handed to ssh (`-i`, `-F`, `IdentityFile=`) is
  not a secret read. Replaying 21,777 bash calls from real pi sessions, the share that opens a
  dialog went from 18.6% to 4.9%; 594 of the rest are one repo whose workflow pushes to main
  (2.2% without it).
- **PowerShell still asks.** The denylist parses POSIX shell, where `\` escapes and a backtick
  runs a command; in PowerShell a backtick escapes and `\` separates paths. So every `powershell`
  command opens a dialog, with `deny_rule` `hard to judge: powershell commands are not checked`.
  The replay figures above are bash calls only.
- **`--deny REGEX`** (repeatable) and a per-repo **`.pi-sup/deny`** file add patterns. A bad
  pattern fails `start`.
- **`--gate=ask-all`** keeps the old behaviour: a dialog for every command.
- **`watch` prints `NAME auto ID COMMAND`** for each command that ran without a dialog, and
  `[asks: RULE]` on a dialog. `status` carries the newest 50 as `auto_allowed`.
- **`start` warns** when pi does not seem to run under pi-sandbox, since a denylist cannot judge a
  script pi wrote and then runs.
- **`wait` needs `--script`.** Supervising agents kept looping `wait` and missed other workers'
  events between two waits. `wait` without `--script` is now a usage error that points to `watch`;
  scripts add the flag. The stderr tip after each wait is gone.

## v0.4.0 — 2026-12-03

A supervisor that restarted or compacted kept re-arming `pi-sup wait` per dialog, because only the
skill said otherwise and a resumed session does not reread it. This release puts the one-watch
flow in the tool itself.

### Breaking

- **Plain `pi-sup watch` follows every session** (what `watch --all` did). The single-session log
  is now `watch --name NAME`; `-n` or `--deltas` also select it. Only bare `watch` and
  `watch --json` change meaning. `--all` is still accepted.

### Added

- **`pi-sup hook session-start`**, for a Claude Code SessionStart hook. When live workers run
  under the session's folder (or the session runs inside a worker's), it names them and says to
  start one `pi-sup watch` unless one runs. It reads state files only, never calls a daemon, and
  prints nothing otherwise. `skill install` prints the settings entry when it is missing; it
  never edits `settings.json`.
- **`status` and `list` report the daemon's `version`**, so a worker on an old build is a fact
  rather than a guess.
- **`start` names the next step** in a `next` field, and **`wait`** prints the same tip on stderr.

### Changed

- **`watch` reports idle workers it finds on start**, as it already did pending dialogs, so a
  restarted supervisor learns from the first lines which worker needs a task.
- The skill states the watch flow once, in its first section, instead of in three places.

## v0.3.3 — 2026-12-03

### Added

- **`pi-sup watch --all [NAME...]`** follows every session in one long-running process, so a
  supervisor no longer re-arms a watcher per worker. One line per event: `dialog`, `stale` (a
  dialog unanswered for `--stale`, default 15 minutes, `0` off), `idle`, `exited`, `started`,
  `unresponsive` and `responsive` (a hung daemon), and `gone: REASON`, the reason read from the
  session log. A hung daemon does not delay the other sessions' lines.
- **`--exec CMD`** on `watch --all` runs a command per event, in order, with the event JSON on
  stdin and `PI_SUP_EVENT` and `PI_SUP_NAME` set. Pair it with `stale` for phone alerts.
- **`pi-sup answer ID deny --reason TEXT`** (also `stop`) hands the reason to pi with the refused
  call. A reason on any other answer is a usage error.
- **`pi-sup status`** adds the branch's recent commits, and warns when a pending dialog would
  commit a topic the branch already has.

### Fixed

- `pi-sup start` released the daemon's process handle while another goroutine still waited on
  it, a data race.

### Upgrading

Run `pi-sup skill install --force` for the updated skill and `/pi` command. Daemons started by
v0.3.2 report no working directory and write no `started:` log marker, so `status` shows no
commits for them and a `gone` reason may come from an earlier run until they restart. They also
drop a `--reason`: the answer goes through as a plain deny or stop.

## v0.3.2 — 2026-12-02

### Added

- **`pi-sup gate`** writes the gate extension to the state directory and prints its path, so a pi
  runner that is not pi-sup can load the same gate: `pi --mode rpc -e "$(pi-sup gate)"`.

## v0.3.1 — 2026-12-02

### Added

- **`pi-sup list`** prints every session in the state directory with its status. A state file
  whose daemon does not answer, a crash's leftover, is listed as `not-running`.
- **`pi-sup wait --any [NAME...]`** waits on every session that is working or waiting on a dialog,
  and prints the status of the first one that settles or asks. One background watch now covers
  several sessions. Idle sessions are skipped; with none busy it exits 2.

## v0.3.0 — 2026-12-02

### Changed (breaking)

- **pi-sup brings its own permission gate.** A small pi extension is compiled into the binary;
  `start` writes it to the state directory and loads it with `pi -e`. Every `bash` and
  `powershell` call becomes one dialog with fixed options: Allow once, Allow for session, Deny,
  Deny and stop. `@aliou/pi-guardrails` is no longer needed. `--no-gate` turns the gate off.
- **No more label guessing.** `once`, `session`, `deny` and `stop` map to exactly one gate option.
  A dialog from another extension takes `#INDEX` or its exact option text only. A bare number is
  no longer an index; use `#N`.
- **The denylist is now a six-rule floor:** privilege escalation, running downloaded code
  (including through `$(…)`, backticks and `irm … | iex`), recursive deletes of `/`, `~` or a drive
  root, force pushes, package publishes, and `pi-sup` itself. Everything else is the supervisor's
  call. A dialog that breaks the floor takes only `deny`, `stop`, `no` or `--cancel`, and is
  auto-denied unless `--no-auto-deny`.
- `dialogs` reports the matched rule as `floor_rule` (was `denylist_match`).
- **"Allow for session" now ends with the pi session**, so `pi-sup new` asks again.
- `integrations/claude-code/install.sh` is gone; use `pi-sup skill install`.

### Added

- **Controls:** `pi-sup model [provider/id]`, `thinking [level]`, `compact [instructions]`, `new`
  and `stats`. Each is a named command, never a raw pass-through: pi's RPC `bash` command would
  skip the gate. `model` refuses a bare id that two providers share; `thinking` checks the level
  against the model; `new` is refused while pi is busy. `status` shows the thinking level and
  `provider/id`, and follows every change.
- **`pi-sup skill install`** writes the `pi-supervisor` skill and the `/pi` command, carried in the
  binary, into `$CLAUDE_CONFIG_DIR` or `~/.claude`. It never writes through a symlink: `--force`
  replaces a link, never its target. `pi-sup skill print` prints the skill for other agents.
- **`pi-sup guide`** and `docs/agent-setup.md`: the setup steps for an agent installing pi-sup on a
  new machine, with an inventory of pi's models and extensions first.
- **`pi-sup watch`** follows the event log live, one line per event (`--json` for JSONL, `-n` for
  history, `--deltas` for streamed partials), and exits 0 when the daemon stops. Log records carry
  a `seq` number, and the control protocol has an `events` long-poll.
- **Windows: pi runs in a job object** with `KILL_ON_JOB_CLOSE`. pi and everything it starts end
  when the daemon exits, a crash or `Stop-Process -Force` included, and cleanup after pi exits
  reaches its leftover children without touching a reused PID.
- `docs/windows-checklist.md`: the manual check for a real Windows machine.
- `make smoke` uses the built-in gate. With `PI_SUP_SMOKE_PROMPT=1` it checks that a floor command
  is auto-denied and that an ordinary command waits for the answer, then runs.

### Security

- **The floor catches path-first PowerShell deletes:** `Remove-Item C:\ -Recurse` and
  `rd C:\ /s` were missed when the flag came after the path.
- **Auto-deny checks the options too**, not only the title and message, and on a gate dialog it
  answers Deny.
- **`--name` must be a plain file name** (`A-Z a-z 0-9 . _ -`, up to 64 characters). `../x` used to
  put the state file outside the state directory.
- **Windows: no `taskkill /T /F` on a PID that pi no longer owns.** The cleanup after pi exited
  could kill an unrelated process tree that reused the PID.

### Fixed

- **A run that settles at once no longer leaves the daemon "working" forever.** `prompt` raised
  `run_pending` after pi's reply, so when pi sent the whole run right behind the reply, the flag
  was never lowered and `wait` hung until its timeout.
- **One daemon per name.** Two `start`s for the same name both succeeded; the second overwrote the
  first one's state file, and its pi kept running with no way to reach or stop it. The daemon now
  holds a lock on `<name>.lock` before it starts pi.
- **`start` stops pi when it cannot write the state file**, instead of leaving it orphaned.
- **Streamed deltas no longer flush the event log.** Consecutive `message_update` records are
  merged, and `last` keeps the newest reply outside the ring, so it no longer returns an older
  reply when the newest one was over 64 KiB or had been pushed out.
- **`steer` takes one quoted message**; unquoted words used to send only the first one.
  `steer ""` is refused.
- **`wait --timeout 0` is a usage error.** The daemon read 0 as five minutes while the CLI gave up
  after 30 seconds.
- **Exit code 3 means no daemon, and nothing else.** A daemon that stops answering mid-call now
  exits 1 (protocol error), and a `start` that loses the race for a name exits 2, like the one
  that finds the daemon already up.

## v0.2.0 — 2026-12-01

### Security

- **Answer aliases cannot widen a grant.** `deny` only selects an option that reads as a refusal
  (`Allow now` no longer counts), `once` errors instead of falling back to a session-scoped option,
  and an option that knowingly grants more ("Run anyway (not recommended)") is reachable only by
  `#INDEX` or its exact text.
- **`pi-sup` is on the denylist**, so a dialog whose command runs `pi-sup` cannot be allowed: a
  worker cannot answer its own dialogs through the CLI. pi still runs as the same user; see
  `SECURITY.md`.
- **State is private from the first call.** `start` creates the state dir `0700` and the daemon log
  `0600`; before, it created them `0755` and `0644` ahead of the daemon.
- **Denylist gaps closed:** `rm -rf /*`, `curl … | /bin/sh`, `dd of=/dev/…`, `mkfs`, `find -delete`.
  `process.env.X` no longer matches the `.env` rule.
- **pi's process group is killed after pi exits**, so a child pi left in its group does not keep
  running unsupervised. A child that started its own group or session is not reached.

### Fixed

- **RPC records of any size up to 32 MiB arrive.** The reader stopped at 64 KiB, so a long tool
  result or message was dropped.
- **`dialogs` defaults to what is live.** It prints the dialogs pi is waiting on now; `--all` adds the
  answered history as well.
- **`stop` waits.** It returns once the daemon has actually exited, so an immediate `start` cannot
  race a half-dead one (`--timeout`, default 30 s).
- **`--dir` is made absolute** before the daemon both changes into it and passes it to pi; a relative
  path became `DIR/DIR`. A missing directory is a usage error.
- **Exit codes:** `4` for a bad token, `5` when pi dies mid-request (`prompt`, `steer`, `wait`).
- **`start`** notices a daemon that exits immediately and prints the tail of its log, and kills a
  daemon that is not ready after 90 s instead of leaving it running.

### Added

- **Agent integrations:** a Claude Code skill (`pi-supervisor`) with a `/pi` command and an
  installer, and `integrations/supervisor-rules.md` for Codex and opencode. Both encode the same
  policy: deny by default, allow only the project-local cases, unsure means deny and ask.
- `LICENSE` (MIT), `SECURITY.md`, `CONTRIBUTING.md`, and a CI workflow: tests on Linux and Windows
  for every push, macOS tests weekly and on demand, `-race`, and cross-builds of the six release
  targets.
- A README with an install section and the pi and guardrails prerequisites.
- `install.ps1` works for every target: it appended `.exe` unconditionally (a `linux-arm64` install
  fetched a 404 page), always named the destination `pi-sup.exe`, left the file non-executable, and
  ignored `PI_SUP_VERSION` / `PI_SUP_BIN_DIR`.
- Tests build the fake pi with `.exe` on Windows.

## v0.1.1

Fixes the findings of an independent review of v0.1.0, one of which was a blocker.

### Fixed

- **Answers are deny-by-default.** The denylist previously applied only when the chosen option
  contained the word "allow", so a dialog offering `Yes` or `Run` could approve a denylisted
  command. Now a denylisted (or unreadable) dialog accepts only refusal-shaped answers
  (`deny`, `decline`, `reject`, `refuse`, `block`, `no`, `stop`) or `--cancel`.
- **Option resolution is most-specific-first.** Exact match, then the longest matching phrase, then
  `#N`; two options matching the same phrase is an error.
- **Input and editor dialogs are answerable** (`--value TEXT`), and `--value` is refused on a
  denylisted dialog. `--cancel` dismisses any dialog and is always allowed.
- **Answers are claimed atomically**, and put back if the write to pi fails, so two callers cannot
  both answer one dialog.
- **Shutdown is ordered:** the control port closes, then pi, then the daemon reports done. SIGTERM
  and Ctrl+C run the same stop instead of being swallowed.
- **pi's last records are no longer lost.** The child's pipes are created by the daemon and read to
  EOF; os/exec would have closed its own pipes when the process exited.
- **`wait --until settled` ends on a permission dialog**, so `prompt → wait → answer` does not sit
  out the whole timeout. A `wait` issued right after `prompt` can no longer see `idle` before the
  run starts (`runPending` until `agent_settled`), and a retry is not treated as idle.
- **Timeouts are reported** (`"timed_out": true`) instead of looking like a normal settle.
- **Dialogs expire** on settle/abort and finished ones are pruned, so status cannot wedge at
  `waiting-on-dialog`.
- **Control port hardening:** 10 s request deadline, 1 MiB request cap, 64 simultaneous
  connections, constant-time token comparison; the state file and pi's log are `0600`, and the
  state file is written with `os.CreateTemp` and an atomic rename.
- **Protocol:** oversized and malformed lines are counted (`dropped`) rather than silently skipped;
  `serve --dir` is honoured.
- **Windows:** pi no longer opens a console of its own (`HideWindow | CREATE_NO_WINDOW`) and a
  timeout kills the process tree (`taskkill /T`; process group on Unix, `Pdeathsig` on Linux).
- **CLI:** flags are accepted before or after the message, unknown flags are errors, and
  `pi-sup last` returns the whole final reply.
- **Tests:** `make race` added. New suites cover the answer path, option resolution, dialog expiry,
  shutdown ordering, wait semantics, `last`, argument parsing and the RPC client (child exiting
  mid-call, records written just before exit, malformed and oversized lines, late replies).

## v0.1.0

First release.

- Daemon + CLI over pi's `--mode rpc` JSONL protocol: `start`, `status`, `dialogs`, `answer`,
  `prompt`, `steer`, `abort`, `wait`, `log`, `stop`.
- Structured permission dialogs (`extension_ui_request`) answered by id: no keystrokes, so no
  "Enter means allow".
- Denylist with auto-deny, idle nudger, bounded event log.
- Static binaries for linux, macOS and Windows on amd64 and arm64, with `install.sh` /
  `install.ps1` that verify the published `SHA256SUMS`.
