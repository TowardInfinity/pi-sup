#!/usr/bin/env bash
# Install the pi-sup supervision skill (and the /pi command) into Claude Code.
#
#   ./integrations/claude-code/install.sh              # into ${CLAUDE_CONFIG_DIR:-$HOME/.claude}
#   CLAUDE_CONFIG_DIR=/tmp/cc ./install.sh             # somewhere else
#
# Copies; it does not symlink, so a later checkout does not silently change what Claude loads.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=${CLAUDE_CONFIG_DIR:-$HOME/.claude}

command -v pi-sup >/dev/null 2>&1 || {
  echo "warning: pi-sup is not on PATH - install it first:" >&2
  echo "  curl -fsSL https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/scripts/install.sh | bash" >&2
}

mkdir -p "$root/skills/pi-supervisor" "$root/commands"
cp "$here/pi-supervisor/SKILL.md" "$root/skills/pi-supervisor/SKILL.md"
cp "$here/commands/pi.md" "$root/commands/pi.md"

echo "installed skill   $root/skills/pi-supervisor/SKILL.md"
echo "installed command $root/commands/pi.md"
echo
echo "next: start a worker, e.g."
echo "  pi-sup start --dir ~/code/app --idle-min 5"
echo "then in Claude Code: /pi"
