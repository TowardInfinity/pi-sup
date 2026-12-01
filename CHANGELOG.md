# Changelog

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
