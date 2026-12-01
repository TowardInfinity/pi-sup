# Supervising a pi worker with pi-sup

You may be running as the lead for a **pi** worker on a cheap model. pi does the bulk coding and
commits; you plan, hand over tasks, review commits, and answer pi's permission dialogs.

All control goes through `pi-sup`. Do not use tmux keystrokes: in a TUI, Enter on pi's permission
prompt means **allow**, so a stray keystroke is an approval.

If `pi-sup` is not on `PATH`, say so and stop.

## The loop

```
pi-sup status        # state, model, session id, pending dialogs, pid
pi-sup dialogs       # pending dialogs with id, title (reason + command) and options
pi-sup wait --until settled --timeout 900     # background; returns on idle OR on a dialog
```

Re-arm the wait after every event. `--until dialog` returns only for a dialog.

## Answering a dialog

```
pi-sup answer <id> deny            # default
pi-sup answer <id> once            # allow once - only clearly-safe cases
pi-sup answer <id> session         # allow for session - say why, it is broad
pi-sup answer <id> --cancel        # dismiss, always safe
```

Read the whole command from the dialog title first; the reason line beside it is pi's own words.
`pi-sup` refuses an allow on a denylisted or unreadable dialog (exit `4`) — deny and report, do not
work around it.

**Allow** builds, tests, linters, the project's own dependency installs, downloads into pi's
working dirs, deleting pi's own scratch dirs, reading project files, what `AGENTS.md` permits.

**Deny** system or security settings, `sudo`/`su`, ssh to servers it was told not to touch, keys and
`.env` files, force-push or history rewrites, deletes outside its dirs, publishing, global installs
without a stated reason, touching other apps.

**Unsure → deny and ask the owner.** A waiting worker costs less than a bad allow.

## Handing over and reviewing

- Put the task in a file in pi's repo and send one line: `pi-sup prompt "read TASK-3.md and do it"`.
  Use `--behavior followUp` when pi is streaming; a bare prompt while streaming is refused.
- Review `git show --stat` and the diff, never pi's summary. pi's reports end with a "NOT verified"
  list — those items are yours. Build its **commits** in a separate worktree.
- `pi-sup last` is pi's whole final message; `pi-sup log -n 40` is the event summaries.
- `pi-sup stop` shuts down in order: port, then pi, then the daemon.

## Several workers

Every instance is `--name`-scoped: its own pi process, port, state file, log, dialogs. Give each its
own git worktree.

## Exit codes

`0` ok · `1` usage · `2` nothing pending / refused while a dialog is up · `3` no daemon · `4`
refused by policy or token · `5` pi died mid-request.
