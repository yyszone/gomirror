
#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${1:?用法: package-components.sh <version>}"

DIST="$ROOT/dist"
OUT="$DIST/components"

mkdir -p "$OUT"

package_one() {
    local platform="$1"
    local binary="$2"
    local stage
    local archive

    if [[ ! -f "$DIST/$binary" ]]; then
        echo "[GoMirror] 缺少构建产物: $DIST/$binary" >&2
        return 1
    fi

    stage="$(mktemp -d)"
    archive="$OUT/gomirror-$platform.tar.gz"

    if ! install -m 0755 "$DIST/$binary" "$stage/gomirror"; then
        rm -rf "$stage"
        return 1
    fi

    cat > "$stage/README.txt" <<EOF
GoMirror $VERSION
Platform: $platform

Install directory: /root/gomirror

Start manually:
  cd /root/gomirror
  ./gomirror -listen :17890

Persistent data is stored in ./data/.
Do not delete the data directory when upgrading.
EOF

    cat > "$stage/start.sh" <<'EOF'
#!/usr/bin/env bash
set -e
cd "$(dirname "$0")"
exec ./gomirror -listen :17890
EOF

    chmod 0755 "$stage/start.sh"

    if ! tar -czf "$archive" -C "$stage" .; then
        rm -rf "$stage"
        return 1
    fi

    rm -rf "$stage"

    echo "[GoMirror] 已生成: $archive"
}

package_one linux-amd64 gomirror-linux-amd64
package_one linux-arm64 gomirror-linux-arm64
package_one linux-arm gomirror-linux-armv7

echo "[GoMirror] 组件包生成完成，版本: $VERSION"
