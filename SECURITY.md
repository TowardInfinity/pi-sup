# Security policy

## Scope

pi-sup is a local control plane for one `pi` process. It is **a guardrail, not a sandbox**. The
model still runs commands on your machine with your privileges; the denylist and the deny-by-default
answer path exist to stop a supervisor (human or agent) from rubber-stamping a catastrophic command,
not to contain a hostile model.

What this project treats as a security issue:

- an answer path that can be talked into allowing a denylisted command;
- a control request that is accepted without the token, or from off-host;
- state, logs or the state file readable by other local users (they carry the control token);
- a shutdown path that leaves `pi` running unsupervised;
- a release asset that does not match the published `SHA256SUMS`.

## Reporting

Open a [private security advisory](https://github.com/TowardInfinity/pi-sup/security/advisories/new)
rather than a public issue. Include the version (`pi-sup version`), the platform, and the smallest
dialog or command sequence that reproduces it.

Expect an acknowledgement within a week. There is no bug bounty.

## Trust model, plainly

- **Local only.** The control listener binds `127.0.0.1` with a random 128-bit token in
  `$XDG_STATE_HOME/pi-sup/<name>.state.json` (0600). Any process running as your user can read that
  file — the token defends against other users and against blind localhost scanners, not against
  malware already running as you.
- **Unsigned binaries.** Releases are static binaries plus `SHA256SUMS`; the installers verify the
  hash against the published file. If the GitHub account is compromised, both can be replaced, so
  build from source (`make build`) when that matters.
- **The denylist is finite** and matches spellings it knows. A command that is dangerous in a way the
  list does not model will not be caught. Keep a human in the loop for anything destructive.
- **Secrets.** pi's own environment and config are inherited by the child process. Point it at a
  provider key you are willing to expose to the model's tool calls; do not run it with credentials
  for production systems in the environment.
