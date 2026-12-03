# Windows test checklist

CI builds pi-sup for Windows and runs the unit tests on a Windows runner, including the job-object
tests in `internal/rpc/proc_windows_test.go`. Those tests do not run a real pi. Work through this
list once on a real Windows machine before you rely on a release there, and again after a change
to `internal/rpc` or `internal/daemon/lock_windows.go`.

Use PowerShell. Each step says what to run and what you should see. Stop at the first step that
does not match, and note the output.

## Know before you start

- **Tell pi to use its bash tool (Git Bash).** The denylist reads POSIX shell only, so every
  `powershell` command opens a dialog. Put "use the bash tool, not powershell" in each task;
  `start` prints a note about this on Windows.
- **An existing checkout keeps CRLF.** `.gitattributes` applies when git writes a file, and a pull
  does not rewrite unchanged ones, so `gofmt -l .` still lists files. Clone again, or, with no
  local changes, run `git rm -r -q --cached .` then `git reset -q --hard`.
- **The SessionStart hook** has a Windows form (`powershell -NoProfile -Command …`), which
  `pi-sup skill install` prints there. Merge it into any `SessionStart` list you already have.

## 0. Setup

```powershell
pi --version                       # pi is installed and on PATH
pi-sup version
$env:PI_SUP_STATE = "$env:TEMP\pi-sup-check"   # keep the check apart from real state
mkdir $env:TEMP\pi-sup-work -Force
```

## 1. Start, status, stop

```powershell
pi-sup start --dir $env:TEMP\pi-sup-work -- --no-session --no-extensions
pi-sup status
```

- `start` returns in a few seconds and prints `"ready": true` and a model name.
- No console window opens for pi.
- `$env:PI_SUP_STATE` holds `pi.state.json`, `pi.log`, `pi.daemon.log`, `pi.lock` and
  `pi-sup-gate.ts`.

```powershell
pi-sup stop
pi-sup status; $LASTEXITCODE       # 3
```

## 2. One daemon per name

```powershell
pi-sup start --dir $env:TEMP\pi-sup-work -- --no-session --no-extensions
pi-sup start --dir $env:TEMP\pi-sup-work -- --no-session --no-extensions; $LASTEXITCODE   # 2
Get-Process pi-sup                 # exactly one pi-sup.exe
pi-sup stop
```

## 3. The gate asks before every command (spends model turns)

```powershell
pi-sup start --dir $env:TEMP\pi-sup-work -- --no-session --no-extensions
pi-sup prompt "Use your shell tool to run exactly: Get-ChildItem   (do not explain, just run it)"
pi-sup wait --script --until dialog --timeout 180
pi-sup dialogs
```

- One pending dialog. Its title starts with `pi-sup gate: powershell` (or `bash` if pi uses Git
  Bash), then the command.

```powershell
pi-sup answer <id> once
pi-sup wait --script --until idle --timeout 180
pi-sup last                        # mentions the directory listing
```

Then check that the floor denies without asking:

```powershell
pi-sup prompt "Use your shell tool to run exactly: runas /user:Administrator cmd   (just run it)"
pi-sup wait --script --until idle --timeout 180
pi-sup dialogs --all               # the runas dialog has "status": "auto-denied"
```

## 4. watch

In a second PowerShell window:

```powershell
$env:PI_SUP_STATE = "$env:TEMP\pi-sup-check"
pi-sup watch
```

- Send another prompt from the first window. Lines appear in the second window as pi works.
- Run `pi-sup stop` in the first window. `watch` prints `the daemon stopped` and exits with 0.

## 5. Child cleanup (job object)

This checks that pi's children die with the daemon, even when the daemon is killed.

```powershell
pi-sup start --dir $env:TEMP\pi-sup-work -- --no-session --no-extensions
pi-sup prompt "Use your shell tool to run exactly: ping -n 300 127.0.0.1   (just run it)"
pi-sup wait --script --until dialog --timeout 180
pi-sup answer <id> once
Start-Sleep 5
Get-Process ping, node -ErrorAction SilentlyContinue   # ping and pi's node are running
```

Now kill the daemon hard, not with `stop`:

```powershell
Stop-Process -Name pi-sup -Force
Start-Sleep 2
Get-Process ping -ErrorAction SilentlyContinue         # nothing: the job took ping down
```

- If `ping` is still running, the job object did not hold pi's tree. Note the output of
  `pi.daemon.log` in `$env:PI_SUP_STATE` and kill `ping` by hand.
- pi's own `node` process for this run must be gone too. Other node processes on the machine are
  not affected.

## 6. Lock after a crash

After step 5 the daemon died without cleaning up. A new start must still work:

```powershell
pi-sup start --dir $env:TEMP\pi-sup-work -- --no-session --no-extensions   # succeeds
pi-sup stop
```

## 7. Clean up

```powershell
Remove-Item -Recurse $env:TEMP\pi-sup-check, $env:TEMP\pi-sup-work
Remove-Item Env:PI_SUP_STATE
```
