#!/usr/bin/env bash
# Copy the built shell to the Hub's local Web Shell root.
set -euo pipefail
cd "$(dirname "$0")"
[ -f dist/index.html ] || { echo "dist/index.html missing: run npm run build first" >&2; exit 1; }
dest="${PERSONA_SHELL_DIR:-$HOME/.persona-core/shells/workspace}"
mkdir -p "$dest"
rm -rf "${dest:?}/"*
cp -R dist/. "$dest/"
echo "synced to $dest"
