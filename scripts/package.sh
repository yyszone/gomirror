#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${1:-$(cat "$ROOT/SOURCE_VERSION" 2>/dev/null || echo 0.1.0)}"
DIST="$ROOT/dist"
STAGE="$DIST/gomirror-v$VERSION"

rm -rf "$STAGE"
mkdir -p "$STAGE/windows-amd64" "$STAGE/linux-amd64"

cp "$DIST/gomirror-windows-amd64.exe" "$STAGE/windows-amd64/gomirror.exe"
cp "$DIST/gomirror-linux-amd64" "$STAGE/linux-amd64/gomirror"
chmod +x "$STAGE/linux-amd64/gomirror"
cp "$ROOT/README.md" "$ROOT/LICENSE" "$ROOT/THIRD_PARTY_NOTICES.md" "$ROOT/config.example.env" "$STAGE/"
cp "$ROOT/README.md" "$STAGE/windows-amd64/README.txt"
cp "$ROOT/README.md" "$STAGE/linux-amd64/README.txt"

cat > "$STAGE/windows-amd64/start.cmd" <<'BAT'
@echo off
cd /d "%~dp0"
gomirror.exe -listen :17890
pause
BAT
cat > "$STAGE/linux-amd64/start.sh" <<'SH'
#!/usr/bin/env bash
set -e
cd "$(dirname "$0")"
exec ./gomirror -listen :17890
SH
chmod +x "$STAGE/linux-amd64/start.sh"

for arch in linux-armv7 linux-arm64; do
  if [[ -f "$DIST/gomirror-$arch" ]]; then
    mkdir -p "$STAGE/$arch"
    cp "$DIST/gomirror-$arch" "$STAGE/$arch/gomirror"
    cp "$ROOT/README.md" "$STAGE/$arch/README.txt"
    chmod +x "$STAGE/$arch/gomirror"
    cat > "$STAGE/$arch/start.sh" <<'SH'
#!/usr/bin/env bash
set -e
cd "$(dirname "$0")"
exec ./gomirror -listen :17890
SH
    chmod +x "$STAGE/$arch/start.sh"
  fi
done

# 运行 ZIP 不打包 adb、platform-tools 或 scrcpy-server；后两者由用户安装/首次投屏自动下载。
cd "$DIST"
rm -f "gomirror-v$VERSION.zip"
zip -qr "gomirror-v$VERSION.zip" "gomirror-v$VERSION"
echo "Created: $DIST/gomirror-v$VERSION.zip"
