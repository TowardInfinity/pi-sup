---
description: Report on the pi worker, answer its pending permission dialog by policy, and re-arm the watcher
allowed-tools: Bash(pi-sup:*), Read, Grep, Glob
argument-hint: "[name]"
---

The pi worker is being supervised through `pi-sup`. Instance name: `$ARGUMENTS` (default `pi`).

1. Run `pi-sup status` and `pi-sup dialogs` for that name. If `pi-sup` exits 3, report that pi is
   not running and stop — offer `pi-sup start --dir <repo>` rather than starting it yourself.
2. If a dialog is pending: read the full `title` (reason and command), judge it by the policy in the
   `pi-supervisor` skill, and answer it by id — `deny` unless the command is clearly one of the allow
   cases; on a denylist refusal (exit 4) deny and report it. Never answer `session` without saying
   why.
3. If pi is idle with work queued, hand it the next task from the queue file instead of nudging.
4. Arm `pi-sup wait --until settled --timeout 900` in the background so its exit wakes the session.

Report, in one short block: state, what you answered and why, what you verified yourself, and what
is still only pi's word. Do not claim work is done on the strength of pi's summary.
