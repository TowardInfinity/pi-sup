#!/usr/bin/env bash
# Install the pi-sup supervision skill (and the /pi command) into Claude Code.
#
#   ./integrations/claude-code/install.sh              # into ${CLAUDE_CONFIG_DIR:-$HOME/.claude}
#   CLAUDE_CONFIG_DIR=/tmp/cc ./install.sh             # somewhere else
#   ./install.sh --force                               # replace what is already there
#
# Copies rather than symlinks, so a later checkout does not silently change what Claude loads, and
# refuses to overwrite anything it did not put there: a symlink into a dotfiles repo, or a skill of
# the same name from an earlier version, is the owner's to move.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=${CLAUDE_CONFIG_DIR:-$HOME/.claude}
force=0
for arg in "$@"; do
  case "$arg" in
    --force) force=1 ;;
    -h|--help) sed -n '2,10p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $arg" >&2; exit 2 ;;
  esac
done

command -v pi-sup >/dev/null 2>&1 || {
  echo "warning: pi-sup is not on PATH - install it first:" >&2
  echo "  curl -fsSL https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/scripts/install.sh | bash" >&2
}

check() { # check PATH KIND
  local path=$1 what=$2
  if [ -L "$path" ]; then
    echo "refusing to write through a symlink: $path -> $(readlink "$path")" >&2
    echo "  move it aside (it belongs to another checkout), or pass --force" >&2
    [ "$force" = 1 ] || exit 1
  elif [ -e "$path" ] && [ "$force" != 1 ] && ! cmp -s "$path" "$3"; then
    echo "refusing to overwrite existing $what: $path" >&2
    echo "  it differs from this installer's copy; move it aside or pass --force" >&2
    exit 1
  fi
}

mkdir -p "$root/skills/pi-supervisor" "$root/commands"
check "$root/skills/pi-supervisor/SKILL.md" "skill" "$here/pi-supervisor/SKILL.md"
check "$root/commands/pi.md" "command" "$here/commands/pi.md"

cp "$here/pi-supervisor/SKILL.md" "$root/skills/pi-supervisor/SKILL.md"
cp "$here/commands/pi.md" "$root/commands/pi.md"

echo "installed skill   $root/skills/pi-supervisor/SKILL.md"
echo "installed command $root/commands/pi.md"
echo
echo "next: start a worker, e.g."
echo "  pi-sup start --dir ~/code/app --idle-min 5"
echo "then in Claude Code: /pi"
