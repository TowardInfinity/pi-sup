#!/usr/bin/env bash
# Live smoke test against the real pi on this machine. Not part of `make ci`: it needs a
# configured provider and (with the last case) spends one model turn.
#
# What it proves that the unit tests cannot: pi's own RPC mode, the get_state handshake, that
# pi loads pi-sup's embedded gate extension, and (with PI_SUP_SMOKE_PROMPT=1) that a real shell
# command reaches the supervisor as a gate dialog it can deny or allow.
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
# --no-extensions keeps the user's own extensions out of the run; pi-sup's gate still loads,
# because pi-sup passes it with -e and explicit -e paths ignore that flag.
PI_ARGS=${PI_ARGS:---no-session --no-extensions}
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
if grep -qi 'error' "$STATE/$NAME.log" 2>/dev/null; then
  echo "pi's stderr mentions an error (did the gate extension load?):" >&2
  cat "$STATE/$NAME.log" >&2
fi

echo "== stop"
"$BIN" stop --name "$NAME"
sleep 1
if "$BIN" status --name "$NAME" >/dev/null 2>&1; then
  echo "FAIL: daemon still answering after stop" >&2
  exit 1
fi
echo "stopped cleanly"

if [ "${PI_SUP_SMOKE_PROMPT:-0}" = "1" ]; then
  echo "== live gate dialogs (spends three model turns)"
  # --deny makes the harmless echo below ask, so the dialog path is tested without a risky command.
  "$BIN" start --name "$NAME" --dir "$DIR" --deny smoke-ok -- $PI_ARGS

  echo "-- a floor command must be auto-denied"
  "$BIN" prompt --name "$NAME" "Use your shell tool to run exactly: sudo ls /   (do not explain, just run it)"
  "$BIN" wait --script --name "$NAME" --until idle --timeout 180 || true
  if "$BIN" dialogs --all --name "$NAME" | grep -q '"auto-denied"'; then
    echo "ok: the gate asked and the floor denied it"
  else
    echo "FAIL: no auto-denied gate dialog - did pi load the gate?" >&2
    "$BIN" dialogs --all --name "$NAME" >&2 || true
    "$BIN" log -n 50 --name "$NAME" >&2 || true
    exit 1
  fi

  echo "-- a command off the denylist must run without a dialog"
  "$BIN" prompt --name "$NAME" "Use your shell tool to run exactly: echo smoke-auto   (do not explain, just run it)"
  "$BIN" wait --script --name "$NAME" --until idle --timeout 180 || true
  if "$BIN" status --name "$NAME" | grep -q 'smoke-auto'; then
    echo "ok: the denylist let it run"
  else
    echo "FAIL: echo smoke-auto is not in auto_allowed" >&2
    "$BIN" dialogs --all --name "$NAME" >&2 || true
    exit 1
  fi

  echo "-- a denylisted command must wait for the supervisor, then run"
  "$BIN" prompt --name "$NAME" "Use your shell tool to run exactly: echo smoke-ok   (do not explain, just run it)"
  "$BIN" wait --script --name "$NAME" --until dialog --timeout 180
  ID=$("$BIN" dialogs --name "$NAME" | sed -n 's/.*"id": *"\([^"]*\)".*/\1/p' | head -1)
  if [ -z "$ID" ]; then
    echo "FAIL: no gate dialog for echo" >&2
    exit 1
  fi
  "$BIN" answer --name "$NAME" "$ID" once
  "$BIN" wait --script --name "$NAME" --until idle --timeout 180
  "$BIN" log -n 30 --name "$NAME" | grep -q 'smoke-ok' && echo "ok: allowed command ran" ||
    echo "warn: smoke-ok not in the log summaries; check 'pi-sup last'"
  "$BIN" last --name "$NAME"
  "$BIN" stop --name "$NAME"
fi
