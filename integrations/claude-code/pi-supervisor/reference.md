# pi-sup reference for a supervising agent

The skill covers the everyday loop (`pi-sup ask`). This file covers the rest.

## Starting pi with options

`ask` starts a worker with pi's full config. Use `start` when the owner wants something else:

```
pi-sup start --dir <repo> --idle-min 5 -- --no-extensions   # every shell command goes through the gate
pi-sup start --dir <repo> --gate=ask-all                    # a dialog for every command
pi-sup start --dir <repo> --deny 'terraform apply'          # ask for more (also: .pi-sup/deny in the repo)
```

With the full config, pi's sub-agents (pi-subagents) run without pi-sup's gate, and a second
permission extension adds dialogs of its own.

## What asks, and what runs

The daemon answers "Allow once" itself unless some part of a command:
- destroys work;
- leaves the machine in a way that is public or hard to undo (a push to the default branch,
  `gh pr merge`, a release, `npm publish`);
- changes the system;
- installs software;
- reads a secret;
- writes outside the repo;
- or is too tangled to read.

That is for `bash` commands. Every `powershell` command opens a dialog (`hard to judge: powershell
commands are not checked`): PowerShell escapes with a backtick and keeps `\` in paths, which a
POSIX parser misreads. On Windows, brief pi to use its bash tool (Git Bash) with `rg` and
`git grep`.

The README has the full table. Each command that ran without a dialog shows in `watch` as
`NAME auto ID COMMAND`. Skim those when you review.

pi-sup refuses an allow on a dialog that breaks the floor, and exits `4`. The floor is six rules:
- privilege escalation (`sudo`, `su`, `doas`, `runas`);
- running downloaded code;
- a recursive delete of `/`, `~` or a drive root;
- a force push;
- a package publish;
- `pi-sup` itself.

By default those are denied before you see them. Do not work around a refusal.

## Answering a dialog

```
pi-sup answer <id> once                     # allow this command once
pi-sup answer <id> session                  # allow this exact command for the session: say why
pi-sup answer <id> deny --reason "TEXT"     # block it and tell pi what to do instead
pi-sup answer <id> stop                     # block it and end pi's run
pi-sup answer <id> --cancel                 # dismiss; the gate treats it as deny
```

The aliases work only on gate dialogs (title `pi-sup gate: bash`, a blank line, then the command).
A dialog from another pi extension takes `#INDEX` or its exact option text.

**Allow:** what the task needs:
- builds, tests and linters;
- the project's own dependencies;
- pushes and PR work the owner asked for;
- anything the project's `AGENTS.md` permits.

Do not approve a command that edits `AGENTS.md`: its rules hold only while the model cannot
change them.

**Deny:**
- system or security settings;
- reading keys or `.env`;
- history rewrites;
- deleting outside the repo;
- global installs with no stated reason;
- publishing that was not asked for.

**When unsure:** deny and ask the owner. A waiting pi costs less than a bad allow.

pi runs as the same OS user as the daemon, so the floor's `pi-sup` rule is a guard, not a
boundary. A worker that tries to get around its supervisor is a worker to stop.

## Several workers: one `pi-sup watch`

With one worker, `ask` is all you need. With several running at once, start one `pi-sup watch`
and stream it (in Claude Code, with the Monitor tool), then hand out work with
`pi-sup prompt --name N "TASK"`. One watch covers every session, including ones started later,
and never exits, though Claude Code's Monitor stops it after 30 minutes at most: set the longest
timeout and start it again when it expires. A restarted watch first reports what is already
pending or idle. It prints one line per event:
- `NAME dialog ID COMMAND [asks: …]`;
- `NAME auto ID COMMAND`;
- `NAME idle`;
- `NAME exited`;
- `NAME stale ID …`, for a dialog unanswered for 15 minutes;
- `NAME gone: REASON`.

Read pi's reply with `pi-sup last --name N`. Do not loop `pi-sup wait`: it is for scripts and
needs `--script`.

```
pi-sup list                    # every session and its state
pi-sup status --name N         # state, pending_dialogs, recent_commits, warnings
pi-sup steer --name N "TEXT"   # change course mid-task; queued behind a pending dialog
pi-sup abort --name N
pi-sup log -n 40 --name N      # tool commands, errors, dialog titles
```

To narrow a worker that is waiting on a dialog, answer that dialog with `deny --reason "TEXT"`:
pi reads the reason at once, while a `steer` waits until the dialog is answered.

When git is too slow to list the branch's commits, `status` says so in `warnings` and `watch`
marks the dialog `[repeats: unknown, git too slow]`: check the branch log yourself.

`status` warns when a pending commit repeats a topic the branch already has. This is how a worker
that lost track after a context turn redoes finished work. Unless the redo was asked for, deny it
and point pi at the earlier commit.

## Models and context

```
pi-sup model [provider/id]      # list models, or switch (only while idle)
pi-sup thinking [level]         # show or set the thinking level
pi-sup stats                    # tokens, cost, context_usage.percent
pi-sup compact [instructions]   # free context; takes minutes
pi-sup new                      # fresh session; ends every "session" allow
```

Past about 70% context, `compact` with a line on what to keep, or have pi write a handover note
and run `new`.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | ok |
| `1` | usage error, or a protocol error |
| `2` | nothing pending, the request failed, `ask` ran out of time, or pi is still on another task |
| `3` | no daemon |
| `4` | refused by policy or token |
| `5` | pi died mid-request |
| `6` | `ask` stopped on a dialog |

## Reporting to the owner

Write one line per task:
- what pi did;
- what you allowed or denied, and why;
- what you verified yourself, and what is only pi's word.
