# Agent integrations

pi-sup is a CLI with JSON output and exit codes you can branch on, so any agent that can run a
shell command can drive it. This directory carries the wiring for the common ones. The policy is
the same everywhere; only the packaging differs.

- **Claude Code:** a `pi-supervisor` skill plus a `/pi` command. `pi-sup skill install`
  writes both into `$CLAUDE_CONFIG_DIR`, else `~/.claude`, from the copy inside the binary.
- **Codex and opencode:** `integrations/supervisor-rules.md`, added to the *supervisor's* own
  instruction file: `~/.codex/AGENTS.md` or `~/.config/opencode/AGENTS.md`.
- **Anything else:** call `pi-sup` directly. The whole contract is `status` (its `pending_dialogs`)
  and `answer`.

```sh
# Claude Code
pi-sup skill install
# then, inside Claude Code:  /pi

# Codex / opencode: the supervisor's global file, never the worker's repo.
# The block sits between BEGIN/END markers; add it once, and to upgrade, replace that span.
grep -q 'BEGIN pi-sup supervisor rules' ~/.codex/AGENTS.md 2>/dev/null ||
  cat integrations/supervisor-rules.md >> ~/.codex/AGENTS.md
```

> **Not in the supervised repo.** `AGENTS.md` in pi's own repo is read by pi. Instructions that tell
> an agent when to answer permission dialogs must not sit where the worker whose dialogs they
> govern reads them.

## The policy the shipped integrations encode

- **Deny by default.** Allow only builds, tests, linters, the project's own installs, downloads into
  pi's own directories, deletes of pi's own scratch dirs, and what the repo's rules permit.
- **Never** allow system or security settings, `sudo`/`su`, ssh to servers it was told not to touch,
  keys or `.env` files, force-push or history rewrites, deletes outside its dirs, publishing, global
  installs without a stated reason, or an edit to `AGENTS.md`.
- **Unsure → deny and ask the owner.** A blocked worker is cheaper than a wrong approve.
- **Review commits, not summaries.** pi's own report ends with a "NOT verified" list; those items
  are the supervisor's to check.
- **Every shell command asks.** pi-sup's built-in gate turns each `bash` or `powershell` call
  into one dialog with four options: `once`, `session`, `deny`, `stop`. Prefer `once`; `session`
  allows that exact command again without asking for the rest of that pi session.
- **`pi-sup` enforces the floor**, not the supervisor: it refuses an allow on a dialog that breaks
  the floor or has no readable text (exit `4`), and its aliases cannot turn a deny into an allow. An
  agent must not try to route around that.
- **The gate is the human's.** pi runs as the same user, so a worker determined to bypass its
  supervisor can try; the floor catches `pi-sup` in a command, which is a guard, not a boundary.
