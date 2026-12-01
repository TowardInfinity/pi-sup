# Security policy

## Scope

pi-sup is a local control plane for one `pi` process. It is **a guardrail, not a sandbox**. The
model still runs commands on your machine with your privileges; the denylist and the deny-by-default
answer path exist to stop a supervisor (human or agent) from rubber-stamping a catastrophic command,
not to contain a hostile model.

What this project treats as a security issue:

- an answer path that can be talked into allowing a denylisted command, or an alias that selects a
  broader grant than it names;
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
  read the state file and answer its own dialogs. The denylist matches `pi-sup` in a dialog's
  command so the obvious attempt is refused, but that is a guard, not a boundary.
- **`--value` text is typed into the dialog.** pi-sup never executes it, but whatever you type
  reaches the model and can steer what it does next. `--value` is refused on a denylisted dialog.
- **The denylist is finite.** It matches the spellings it knows. A command that is dangerous in a
  way the list does not model will not be caught. Keep a human in the loop for anything
  destructive.
- **Unsigned binaries.** Releases are static binaries plus `SHA256SUMS`; the installers verify the
  hash against the published file. If the GitHub account is compromised, both can be replaced, so
  build from source (`make build`) when that matters.
- **Secrets.** pi inherits the daemon's environment and reads its own config. Point it at a
  provider key you are willing to expose to the model's tool calls; do not run it with credentials
  for production systems in the environment.
