# Contributing

Small tool, small process.

- **Bugs:** open an issue with `pi-sup version`, the OS/arch, and the shortest sequence that
  reproduces it (`start` → … → the command that misbehaved). Log excerpts from
  `<state dir>/<name>.log` and `<name>.daemon.log` help; strip secrets and absolute home paths first.
- **Security:** do not open a public issue; see [SECURITY.md](SECURITY.md).
- **Pull requests:** `make ci` must pass and `make race` must stay clean. CI runs the tests on Linux
  and Windows for every push to `main` and every pull request, and the macOS tests weekly and on
  demand (on the free plan, macOS runners queue long enough to be cancelled). Add a test that fails
  before your change; the fake pi under `testdata/fakepi` is the intended place to simulate
  protocol behavior rather than mocking the daemon.
- **Scope:** the project is one daemon plus a thin CLI, no third-party Go dependencies
  (`CGO_ENABLED=0`, static binaries). Changes that add a dependency, a config file, or a daemon-side
  plugin system are unlikely to be accepted; justify them in an issue first.
- **Answer-path changes get extra scrutiny.** A change to `buildAnswer`, `resolveOption`, the floor
  (`internal/policy`) or the gate labels (`internal/gate`) can turn a refusal into an approval.
  Explain the failure mode it prevents and cover it with a case in
  `internal/daemon/answer_test.go`.

Commit messages: imperative subject, a blank line, then why the change exists. Keep the diff to
one concern.
