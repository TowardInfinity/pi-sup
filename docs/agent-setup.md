# Setting up pi-sup: a guide for the agent doing it

You are an AI agent setting up pi-sup on a machine, so that you (or another agent) can supervise
a pi coding agent there. Do the steps in order and report each result to the owner. Stop and ask
the owner when a step fails; do not work around it.

The same text is in the binary: `pi-sup guide` prints it, so after step 2 you can read it offline.
The latest copy is at
<https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/docs/agent-setup.md>.

## 1. Check pi

```
pi --version
pi --list-models
```

pi must be installed and have at least one model that works. If it is missing, tell the owner:
pi-sup does not install pi (`npm install -g --ignore-scripts @earendil-works/pi-coding-agent`, then
the owner signs in to a provider). Do not enter credentials yourself.

## 2. Install pi-sup

Windows (PowerShell):

```
irm https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/scripts/install.ps1 | iex
```

macOS or Linux:

```
curl -fsSL https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/scripts/install.sh | bash
```

Both install the newest release; set `PI_SUP_VERSION=vX.Y.Z` for a specific one. Then check:

```
pi-sup version
pi-sup guide | Select-Object -First 3     # Windows; `| head -3` elsewhere
```

If `pi-sup guide` is an unknown command, the release is older than this guide. Tell the owner, and
build from source instead if Go is installed: `go install github.com/TowardInfinity/pi-sup/cmd/pi-sup@main`.

## 3. Install the supervisor instructions

Claude Code:

```
pi-sup skill install          # into $CLAUDE_CONFIG_DIR, else ~/.claude
```

This adds the `pi-supervisor` skill and the `/pi` command. It refuses to overwrite a file that
differs from its own copy, and it never writes through a symlink; read its message before you
pass `--force`, which replaces the file or link (never a link's target).

Other agents: `pi-sup skill print` prints the same instructions. Put them in the supervising
agent's own global instructions, never in the repo pi works in (pi reads that repo's `AGENTS.md`,
and a worker must not read the rules for answering its own dialogs).

## 4. Take an inventory

pi-sup's gate always loads. Your pi config may load more extensions, and the choice between the
two starts below depends on what they are. Find out first:

```
pi --list-models
pi --no-extensions --list-models
pi list                                  # installed pi packages, if any
```

Report to the owner:

- which models exist only **with** extensions (a provider extension supplies them),
- whether `pi-subagents` or another sub-agent package is installed,
- whether another permission extension (for example `@aliou/pi-guardrails`) is installed.

## 5. Start pi under pi-sup

Fully gated (recommended for unattended work):

```
pi-sup start --dir <repo> --idle-min 5 -- --no-extensions --model <provider/id> --thinking medium
```

With your full pi config, only when the owner wants sub-agents or a provider extension:

```
pi-sup start --dir <repo> -- --model <provider/id>
```

In that case **sub-agents are not gated**: they run inside pi without pi-sup's gate, so their
shell commands run without asking. A second permission extension adds its own dialogs too: with
`@aliou/pi-guardrails`, set `features.permissionGate` to `false` in its config, so each command asks
once and its file policies still apply. Say this to the owner before you use this start.

Add `--no-session` to either start when pi's session should not be saved.

## 6. Check it works

```
pi-sup status                 # state "idle", the model and thinking level you chose
pi-sup model                  # the models pi can switch to
pi-sup thinking               # the levels this model supports
pi-sup ask "Use your shell tool to run exactly: echo pi-sup-ok"   # runs with no dialog; the reply mentions pi-sup-ok
pi-sup ask "Use your shell tool to run exactly: printenv HOME"     # exits 6 with a dialog line [asks: reads a secret: …]
pi-sup answer <id> once
pi-sup ask --resume           # the reply names the home directory
```

If the second `ask` prints a reply instead of a dialog, pi ran the command without asking: stop
with `pi-sup stop` and report it.

On Windows, also run `docs/windows-checklist.md` from the repo once per machine.

## 7. Day to day

The `pi-supervisor` skill holds the rules for answering dialogs and handing pi work. The controls:

| Command | Does |
|---|---|
| `pi-sup model [provider/id]` | list models, or switch |
| `pi-sup thinking [level]` | show levels, or set one |
| `pi-sup compact [instructions]` | summarise pi's context to free it |
| `pi-sup new` | fresh pi session (only while idle); session allows end with it |
| `pi-sup stats` | tokens, cost, context use |
| `pi-sup ask "TASK"` | hand pi a task, wait, print its reply |
| `pi-sup watch` | one line per dialog, auto-run command or idle worker, for every worker |
| `pi-sup stop` | end pi |
