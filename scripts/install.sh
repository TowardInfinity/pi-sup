#!/usr/bin/env bash
# Install pi-sup from its GitHub release, verifying the SHA256 first.
#   curl -fsSL https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/scripts/install.sh | bash
# Optional: PI_SUP_VERSION=v0.1.1, PI_SUP_BIN_DIR=/usr/local/bin, PI_SUP_REPO=owner/repo
set -euo pipefail

REPO="${PI_SUP_REPO:-TowardInfinity/pi-sup}"
DEST="${PI_SUP_BIN_DIR:-$HOME/.local/bin}"

need() { command -v "$1" >/dev/null 2>&1 || { echo "pi-sup install: $1 is required" >&2; exit 1; }; }
need curl
need uname
need sha256sum

case "$(uname -s)" in
  Linux)  os=linux ;;
  Darwin) os=darwin ;;
  *) echo "pi-sup install: unsupported OS $(uname -s) - use the Windows installer" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64)  arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "pi-sup install: unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac

tag="${PI_SUP_VERSION:-}"
if [ -z "$tag" ]; then
  tag=$(curl -fsSL "https://api.github.com/repos/$REPO/releases?per_page=30" \
        | grep -o '"tag_name": *"v[^"]*"' | head -1 | sed -E 's/.*"(v[^"]*)"/\1/')
  [ -n "$tag" ] || { echo "pi-sup install: no pi-sup release found in $REPO" >&2; exit 1; }
fi

asset="pi-sup-$tag-$os-$arch"
base="https://github.com/$REPO/releases/download/$tag"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "downloading $asset ($tag)"
curl -fsSL -o "$tmp/$asset" "$base/$asset"
curl -fsSL -o "$tmp/SHA256SUMS" "$base/SHA256SUMS"

( cd "$tmp" && grep " $asset\$" SHA256SUMS > sum.txt && sha256sum -c sum.txt ) || {
  echo "pi-sup install: checksum verification FAILED - not installing" >&2; exit 1; }
echo "checksum ok"

mkdir -p "$DEST"
install -m 0755 "$tmp/$asset" "$DEST/pi-sup"
"$DEST/pi-sup" version
echo "installed $DEST/pi-sup"
case ":$PATH:" in
  *":$DEST:"*) ;;
  *) echo "note: $DEST is not on PATH - add it to your shell profile" ;;
esac
echo "pi-sup still needs pi itself: npm install -g --ignore-scripts @earendil-works/pi-coding-agent"
