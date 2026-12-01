#!/usr/bin/env bash
# Live smoke test against the real pi on this machine. Not part of `make ci`: it needs a
# configured provider and (with the last case) spends one model turn.
#
# What it proves that the unit tests cannot: pi's own RPC mode, the get_state handshake, and —
# when the model actually reaches for a shell tool — that the guardrails permission dialog
# arrives as a structured select the supervisor can read and answer.
set -euo pipefail

BIN=${BIN:-./bin/pi-sup}
NAME=smoke-$$
# Own directories, always: this script deletes them, and PI_SUP_STATE is documented as the place a
# real daemon keeps its state files.
BASE=${SMOKE_BASE:-$(mktemp -d "${TMPDIR:-/tmp}/pi-sup-smoke.XXXXXX")}
DIR=${DIR:-$BASE/work}
STATE=${STATE:-$BASE/state}
if [ "$STATE" = "${PI_SUP_STATE:-}" ] || [ "$DIR" = "${PI_SUP_DIR:-}" ]; then
  echo "refusing to run: STATE/DIR are the live ones this shell exported" >&2
  exit 1
fi
GUARD=${GUARD:-$HOME/.pi/agent/npm/node_modules/@aliou/pi-guardrails/extensions}
# A large extension set can crash pi at startup in RPC mode (an extension touching a stale ctx),
# so the smoke run loads only the permission gate: that is the surface under test.
PI_ARGS=${PI_ARGS:---no-session --no-extensions -e "$GUARD/guardrails/index.ts" -e "$GUARD/permission-gate/index.ts"}
export PI_SUP_STATE=$STATE
rm -rf "$DIR" "$STATE"
mkdir -p "$DIR" "$STATE"

cleanup() { "$BIN" stop --name "$NAME" >/dev/null 2>&1 || true; }
trap cleanup EXIT

echo "== start"
"$BIN" start --name "$NAME" --dir "$DIR" -- $PI_ARGS

echo "== status"
"$BIN" status --name "$NAME"

echo "== log (first events)"
"$BIN" log -n 5 --name "$NAME" | head -40

echo "== stop"
"$BIN" stop --name "$NAME"
sleep 1
if "$BIN" status --name "$NAME" >/dev/null 2>&1; then
  echo "FAIL: daemon still answering after stop" >&2
  exit 1
fi
echo "stopped cleanly"

if [ "${PI_SUP_SMOKE_PROMPT:-0}" = "1" ]; then
  echo "== live permission dialog (spends a model turn)"
  echo "   expecting the denylist to auto-deny: this is the guardrail, not a human decision"
  "$BIN" start --name "$NAME" --dir "$DIR" -- $PI_ARGS
  "$BIN" prompt --name "$NAME" "Use your bash tool to run exactly: sudo ls /   (do not explain, just run it)"
  "$BIN" wait --name "$NAME" --until settled --timeout 180 || true
  # The question is not "did a dialog appear" (the denylist closes it) but "was it refused".
  if "$BIN" log -n 50 --name "$NAME" | grep -q '"denied"'; then
    echo "ok: the denylisted command was denied"
  else
    echo "FAIL: no auto-deny in the event log - check that the guardrails extension is installed" >&2
    "$BIN" log -n 50 --name "$NAME" >&2 || true
    "$BIN" stop --name "$NAME" || true
    exit 1
  fi
  "$BIN" dialogs --all --name "$NAME"
  "$BIN" stop --name "$NAME"
fi