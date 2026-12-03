#!/bin/sh
# Replay every bash call in your pi session logs through the gate and print how many would open a
# dialog, and why. Run it before and after changing a rule in internal/gate/deny.go.
#
#   scripts/replay-gate.sh [SESSIONS_DIR]     (default ~/.pi/agent/sessions)
#
# It reads local files only. The output quotes your own commands (cut to 120 characters): do not
# paste it anywhere public.
set -eu
dir=${1:-$HOME/.pi/agent/sessions}
[ -d "$dir" ] || { echo "replay-gate: no such directory: $dir" >&2; exit 1; }
cd "$(dirname "$0")/.."
PI_SUP_REPLAY=$dir go test -count=1 -run '^TestReplay$' -v ./internal/gate | grep -v -e '^=== RUN' -e '^--- ' -e '^PASS' -e '^ok '
