# Security policy

## Scope

pi-sup is a local control plane for one `pi` process. It is **a guardrail, not a sandbox**. The
model still runs commands on your machine with your privileges. The built-in gate makes every shell
command on its denylist (every command with `--gate=ask-all`) wait for the supervisor, and the floor stops a supervisor (human or agent) from approving
the worst commands. Neither contains a hostile model.

What this project treats as a security issue:

- an answer path that can be talked into allowing a command that breaks the floor, or an alias
  that selects a broader grant than it names;
- a `bash` or `powershell` call that runs without a gate dialog while the gate is loaded in
  `ask-all` mode, a `powershell` call that runs without one in any mode, or, in the default denylist mode, a plain spelling of a listed command that the
  denylist misses (one a careless model might write, not one built to hide);
- a control request that is accepted without the token, or from off-host;
- the state directory, state file or logs readable by other local users (the state file carries
  the control token, and the logs carry commands);
- a shutdown path that leaves `pi` running unsupervised;
- a release asset that does not match the published `SHA256SUMS`.

## Reporting

Open a [private security advisory](https://github.com/TowardInfinity/pi-sup/security/advisories/new)
rather than a public issue. Include the version (`pi-sup version`), the platform, and the smallest
dialog or command sequence that reproduces it.

Expect an acknowledgement within a week. There is no bug bounty.

## Trust model

- **Local only.** The control listener binds `127.0.0.1` and requires a random 192-bit token kept
  in `<state dir>/<name>.state.json`. The state dir is `$PI_SUP_STATE`, else
  `$XDG_STATE_HOME/pi-sup`, else `%LOCALAPPDATA%\pi-sup`, else `~/.local/state/pi-sup`; it is
  created `0700` and the state file and logs are `0600`. The token defends against other users and
  against blind localhost scanners, not against anything already running as you.
- **pi is one of the things running as you.** pi runs as the same user as the daemon, so it can
  read the state file and answer its own dialogs. The floor matches `pi-sup` in a dialog's command
  so the obvious attempt is refused, but that is a guard, not a boundary. The same holds for the
  gate file in the state directory: pi could edit it, and the change would apply at the next start.
- **`--value` text is typed into the dialog.** pi-sup never executes it, but whatever you type
  reaches the model and can steer what it does next. `--value` is refused on a dialog that breaks the floor.
- **Only shell commands are gated.** pi's `write` and `edit` tools change files without a dialog,
  and a command the supervisor allowed can start anything. Review the diff, not only the commands.
- **The floor is six rules.** It matches the spellings it knows (privilege escalation, running
  downloaded code, recursive deletes of `/`, `~` or a drive root, force pushes, package publishes,
  `pi-sup`). Everything else is the supervisor's judgment. Keep a human in the loop for anything
  destructive.
- **The denylist is a list.** In the default mode a command runs unasked unless a part of it
  matches. It is meant to catch a careless model, not one trying to hide a command: it cannot
  see what a script does (pi can write `x.sh` and run `./x.sh`), and syntax it does not model
  asks as "hard to judge" rather than being parsed. Every such
  command is logged and shows in `pi-sup watch` as `auto`. Run pi under pi-sandbox, or use
  `--gate=ask-all`, when that is not enough.
- **`--no-gate` removes the gate.** Without it, or another permission extension, pi runs every
  command without asking, and pi-sup has nothing to answer.
- **Unsigned binaries.** Releases are static binaries plus `SHA256SUMS`; the installers verify the
  hash against the published file. If the GitHub account is compromised, both can be replaced, so
  build from source (`make build`) when that matters.
- **Secrets.** pi inherits the daemon's environment and reads its own config. Point it at a
  provider key you are willing to expose to the model's tool calls; do not run it with credentials
  for production systems in the environment.
