# Changelog

## Unreleased

- **Agent integrations**, because the tool had none: a Claude Code skill (`pi-supervisor`) with a
  `/pi` command and an installer, and an `AGENTS.md` block for Codex/opencode. Both encode the same
  policy — deny by default, allow only the project-local cases, unsure means deny and ask.
- `LICENSE` (MIT), `SECURITY.md`, `CONTRIBUTING.md`, a CI workflow (ubuntu/macos/windows, `-race`,
  six release targets), and a README with an install section and the pi prerequisite.
- `install.ps1` works for every target: it appended `.exe` unconditionally (a `linux-arm64` install
  fetched a 404 page), always named the destination `pi-sup.exe`, left the file non-executable, and
  ignored `PI_SUP_VERSION` / `PI_SUP_BIN_DIR`.
- Tests build the fake pi with `.exe` on Windows, which the new CI caught.

## v0.1.1

Fixes the findings of an independent review of v0.1.0, one of which was a blocker.

### Fixed

- **Answers are deny-by-default.** The denylist previously applied only when the chosen option
  contained the word "allow", so a dialog offering `Yes` or `Run` could approve a denylisted
  command. Now a denylisted — or unreadable — dialog accepts only refusal-shaped answers
  (`deny`, `decline`, `reject`, `refuse`, `block`, `no`, `stop`) or `--cancel`.
- **Option resolution is most-specific-first.** Exact match, then the longest matching phrase, then
  `#N`; two options matching the same phrase is an error. `once` can no longer select
  "Allow for session".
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
  connections, constant-time token comparison; 0700 state dir, 0600 logs and state file,
  `os.CreateTemp` for the atomic rename.
- **Protocol:** 32 MiB record cap; oversized and malformed lines are counted (`dropped`) rather
  than silently skipped; `serve --dir` is honoured.
- **Windows:** pi no longer opens a console of its own (`HideWindow | CREATE_NO_WINDOW`) and a
  timeout kills the process tree (`taskkill /T`; process group on Unix, `Pdeathsig` on Linux).
- **CLI:** flags are accepted before or after the message, unknown flags are errors, `pi-sup last`
  returns the whole final reply, and exit code 5 reports "pi died mid-request".
- **Tests:** `make race` added. New suites cover the answer path, option resolution, dialog expiry,
  shutdown ordering, wait semantics, `last`, argument parsing and the RPC client (child exiting
  mid-call, records written just before exit, malformed and oversized lines, late replies).
- Added `LICENSE`, `SECURITY.md` and a CI workflow.

## v0.1.0

First release.

- Daemon + CLI over pi's `--mode rpc` JSONL protocol: `start`, `status`, `dialogs`, `answer`,
  `prompt`, `steer`, `abort`, `wait`, `log`, `stop`.
- Structured permission dialogs (`extension_ui_request`) answered by id — no keystrokes, so no
  "Enter means allow".
- Denylist with auto-deny, idle nudger, bounded event log.
- Static binaries for linux, macOS and Windows on amd64 and arm64, with `install.sh` /
  `install.ps1` that verify the published `SHA256SUMS`.
