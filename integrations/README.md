# Agent integrations

pi-sup is a CLI with JSON output and honest exit codes, so any agent that can run a shell command
can drive it. This directory carries the wiring for the common ones — the policy is the same
everywhere, only the packaging differs.

| Agent | What to install | Where |
|---|---|---|
| Claude Code | skill `pi-supervisor` + the `/pi` command | `integrations/claude-code/install.sh` copies into `${CLAUDE_CONFIG_DIR:-$HOME/.claude}` |
| Codex | the `AGENTS.md` block | append `integrations/AGENTS.md` to the repo's `AGENTS.md`, or to `~/.codex/AGENTS.md` for all repos |
| opencode | the same `AGENTS.md` block | append to `AGENTS.md` in the repo pi-sup supervises |
| plain shell | nothing | call `pi-sup` directly; everything is JSON |

```sh
# Claude Code
./integrations/claude-code/install.sh
# then, inside Claude Code:  /pi

# Codex / opencode
cat integrations/AGENTS.md >> ~/code/your-project/AGENTS.md
```

The agent that supervises needs only three things: read `status`, read `dialogs`, answer by id.
Everything else in the CLI is convenience.

## The policy both integrations encode

- **Deny by default.** Allow only builds, tests, linters, the project's own installs, downloads into
  pi's own directories, deletes of pi's own scratch dirs, and what `AGENTS.md` permits.
- **Never** allow system/security settings, `sudo`/`su`, ssh to servers it was told not to touch,
  keys or `.env` files, force-push or history rewrites, deletes outside its dirs, publishing,
  global installs without a stated reason.
- **Unsure → deny and ask the owner.** A blocked worker is cheaper than a wrong approve.
- **Review commits, not summaries.** pi's own report ends with a "NOT verified" list; those items
  are the supervisor's to check.
- **`pi-sup` enforces the floor**, not the supervisor: it refuses an allow on a denylisted or
  unreadable dialog (exit `4`). An agent must not try to route around that.

## Verified

The Claude Code integration was installed into a scratch `CLAUDE_CONFIG_DIR` and driven end to end
against a fake pi: `status` → `dialogs` → `answer <id> deny` → `wait` → `stop`. The Codex block was
driven the same way by `codex exec` (see the changelog). Neither agent was asked to allow a
denylisted command in those runs; the refusal path is covered by the test suite instead.
