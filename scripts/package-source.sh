#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${1:-$(cat "$ROOT/SOURCE_VERSION" 2>/dev/null || echo 0.1.14)}"
DIST="$ROOT/dist"
OUT="$DIST/gomirror-v$VERSION-source.zip"
mkdir -p "$DIST"
rm -f "$OUT"

cd "$ROOT"
# Include source, tests, docs and build scripts only. Never include .git,
# generated binaries, data/auth.json, cached scrcpy-server or dist recursively.
FILES=(
  .gitignore Makefile README.md LICENSE THIRD_PARTY_NOTICES.md
  go.mod SOURCE_VERSION config.example.env
  cmd internal scripts tests assets packaging
)
# This project currently has no external Go modules, so go.sum may not exist.
# Include it only when the repository actually has one.
if [[ -f go.sum ]]; then FILES+=(go.sum); fi

zip -qr "$OUT" "${FILES[@]}" \
  -x '*/.DS_Store' '*/.git/*' '*/data/*' '*/dist/*' '*/build/*' '*/node_modules/*' \
     '*/gomirror.log*' '*/scrcpy-server*' '*.exe' '*.dll' '*.so' '*.dylib'

if unzip -l "$OUT" | grep -Eq '(^|/)(gomirror-windows-amd64\.exe|scrcpy-server-v[0-9].*)$'; then
  echo "源码 ZIP 意外包含运行二进制或 scrcpy-server" >&2
  exit 1
fi

echo "Created source package: $OUT"
