---
description: Report on the pi worker, answer its pending permission dialog by policy, and make sure one watcher is running
allowed-tools: Bash(pi-sup:*), Read, Grep, Glob
argument-hint: "[name]"
---

The pi worker is supervised through `pi-sup`. Instance name: `$ARGUMENTS` (default `pi`); pass it as
`--name` on every command when one is given. With no name, run `pi-sup list` first: if it shows more
than one running session, do the steps below for each.

1. Run `pi-sup status` for that name; its `pending_dialogs` are the dialogs pi is waiting on. If
   `pi-sup` exits 3, pi is not running: report it and offer `pi-sup start --dir <repo>`, do not start it yourself unless asked.
2. If a dialog is pending: read the whole command in its `title` (`pi-sup gate: bash` then the
   command), and the `warnings` (a commit that repeats one already on the branch), judge it by the policy in the `pi-supervisor` skill, and answer it by id: `once` for a
   clearly safe command, `deny` otherwise, `stop` when pi is off track. On a policy refusal (exit 4)
   deny and report it. Never answer `session` without saying why, and never pick an option by
   index to get past a refusal.
3. If pi is idle and `TASKS.md` in its work dir has an unticked item, hand over the next one
   (`pi-sup prompt "read TASKS.md and do the next open item"`), with `--behavior followUp` if it is
   streaming. Do not nudge when real work is queued.
4. If a `pi-sup watch --all` stream is already running in this session, arm nothing: it never
   exits and covers every worker. Otherwise start one and stream its lines (the Monitor tool),
   so each new dialog, idle or exit wakes the session. Do not re-arm a `wait` per answer.

Report, in one short block: state, what you answered and why, what you verified yourself, and what
is still only pi's word. Do not claim work is done on the strength of pi's summary.
