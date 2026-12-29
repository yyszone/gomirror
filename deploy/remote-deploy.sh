
#!/usr/bin/env bash
# GoMonitor 安全远程部署
# 功能：本地构建、SSH 单次认证、上传单个二进制、原子替换、
#       systemd 重启、HTTP 健康检查、失败自动回滚。
# 不上传、不覆盖远端 data/ 和 config。

set -Eeuo pipefail

# ============================================================
# 1. 部署参数
# ============================================================

HOST="${1:-${DEPLOY_HOST:-}}"
REMOTE_DIR="${DEPLOY_DIR:-/root/gomonitor}"
SERVICE="${DEPLOY_SERVICE:-gomonitor.service}"
PORT="${DEPLOY_PORT:-3001}"
ARCH="${DEPLOY_ARCH:-arm64}"

if [[ -z "$HOST" ]]; then
    echo "用法：$0 root@魔百盒IP" >&2
    echo "也可使用：make deploy DEPLOY_HOST=root@192.168.31.22" >&2
    exit 2
fi

# ============================================================
# 2. 参数安全检查
# ============================================================

if [[ ! "$HOST" =~ ^[A-Za-z0-9_.@:-]+$ ]]; then
    echo "无效 SSH 主机：$HOST" >&2
    exit 2
fi

if [[ ! "$REMOTE_DIR" =~ ^/[A-Za-z0-9_./-]+$ ]]; then
    echo "部署目录必须是安全的绝对路径：$REMOTE_DIR" >&2
    exit 2
fi

if [[ "$REMOTE_DIR" == *"/../"* || "$REMOTE_DIR" == */.. ]]; then
    echo "部署目录不能包含 .. 路径：$REMOTE_DIR" >&2
    exit 2
fi

if [[ ! "$SERVICE" =~ ^[A-Za-z0-9_.@:-]+$ ]]; then
    echo "无效 systemd 服务名：$SERVICE" >&2
    exit 2
fi

if [[ ! "$PORT" =~ ^[0-9]{1,5}$ ]] || (( PORT < 1 || PORT > 65535 )); then
    echo "无效端口：$PORT" >&2
    exit 2
fi

case "$ARCH" in
    arm64)
        MAKE_TARGET="linux-arm64"
        BINARY_NAME="gomonitor-linux-arm64"
        ;;
    armv7|arm32)
        MAKE_TARGET="linux-arm32"
        BINARY_NAME="gomonitor-linux-armv7"
        ;;
    *)
        echo "不支持的 DEPLOY_ARCH=$ARCH（可选 arm64、armv7）" >&2
        exit 2
        ;;
esac

# ============================================================
# 3. 本地环境检查
# ============================================================

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$PROJECT_DIR"

for tool in make ssh scp; do
    if ! command -v "$tool" >/dev/null 2>&1; then
        echo "缺少本机命令：$tool" >&2
        exit 1
    fi
done

# ============================================================
# 4. 建立 SSH 主连接
# ============================================================

CONTROL_DIR="$(mktemp -d "${TMPDIR:-/tmp}/gomirror-ssh.XXXXXX")"
chmod 700 "$CONTROL_DIR"

CONTROL_SOCKET="$CONTROL_DIR/control"
MASTER_STARTED=0

cleanup() {
    local exit_code=$?

    trap - EXIT

    if (( MASTER_STARTED )); then
        ssh -S "$CONTROL_SOCKET" -O exit "$HOST" \
            >/dev/null 2>&1 || true
    fi

    rm -rf "$CONTROL_DIR"

    exit "$exit_code"
}

trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# 后续所有 SSH 命令必须使用相同 ControlPath。
SSH_OPTS=(
    -o ControlPath="$CONTROL_SOCKET"
    -o ControlMaster=no
    -o ServerAliveInterval=30
    -o ServerAliveCountMax=3
    -o ConnectTimeout=10
)

ssh_shared() {
    ssh "${SSH_OPTS[@]}" "$HOST" "$@"
}

scp_shared() {
    scp -o ControlPath="$CONTROL_SOCKET" \
        -o ControlMaster=no \
        "$@"
}

echo
echo "部署目标：$HOST:$REMOTE_DIR"
echo "架构：$ARCH"
echo "服务：$SERVICE"
echo "端口：$PORT"
echo

echo "正在建立 SSH 主连接（本次部署只需输入一次密码）..."

ssh \
    -M \
    -S "$CONTROL_SOCKET" \
    -o ControlPersist=300 \
    -o ServerAliveInterval=30 \
    -o ServerAliveCountMax=3 \
    -o ConnectTimeout=10 \
    -Nf "$HOST"

MASTER_STARTED=1

if ! ssh -S "$CONTROL_SOCKET" -O check "$HOST" >/dev/null 2>&1; then
    echo "SSH 主连接检查失败。" >&2
    exit 1
fi

echo "SSH 主连接建立成功，后续 SSH/SCP 共用该连接。"

# ============================================================
# 5. 本地构建
# ============================================================

echo
echo "[1/4] 本机构建 $ARCH：make $MAKE_TARGET"

make "$MAKE_TARGET"

LOCAL_BIN="$PROJECT_DIR/dist/$BINARY_NAME"

if [[ ! -s "$LOCAL_BIN" ]]; then
    echo "编译产物不存在或为空：$LOCAL_BIN" >&2
    exit 1
fi

echo "本地二进制：$LOCAL_BIN"
echo "文件大小：$(du -h "$LOCAL_BIN" | awk '{print $1}')"

# ============================================================
# 6. 检查远程架构并准备目录
# ============================================================

echo
echo "[2/4] 检查远程架构并准备目录：$HOST:$REMOTE_DIR"

ssh_shared bash -s -- "$ARCH" "$REMOTE_DIR" <<'REMOTE_CHECK'
set -Eeuo pipefail

WANT="$1"
APP_DIR="$2"

if [[ "$(id -u)" -ne 0 ]]; then
    echo "远程必须使用 root SSH 登录。" >&2
    exit 1
fi

MACHINE="$(uname -m)"
BITS="$(getconf LONG_BIT 2>/dev/null || echo unknown)"

case "$WANT:$MACHINE:$BITS" in
    arm64:aarch64:64|arm64:arm64:64)
        ;;
    armv7:armv7l:32|armv7:armv8l:32|armv7:aarch64:32|armv7:armhf:32)
        ;;
    *)
        echo "远程架构不匹配：" >&2
        echo "当前：$MACHINE / $BITS bit" >&2
        echo "要求：$WANT" >&2
        exit 1
        ;;
esac

mkdir -p "$APP_DIR"

echo "远程架构检查通过：$MACHINE / $BITS bit"
echo "远程目录准备完成：$APP_DIR"
REMOTE_CHECK

# ============================================================
# 7. 上传二进制
# ============================================================

REMOTE_TMP="$REMOTE_DIR/.gomonitor-upload-$(date +%Y%m%d%H%M%S)-$$"

echo
echo "[3/4] 上传单个二进制文件（不会上传或覆盖 data/）"

scp_shared -p "$LOCAL_BIN" "$HOST:$REMOTE_TMP"

echo "上传完成：$REMOTE_TMP"

# ============================================================
# 8. 原子替换、重启和健康检查
# ============================================================

echo
echo "[4/4] 原子替换、重启并检查服务"

ssh_shared bash -s -- \
    "$REMOTE_DIR" \
    "$SERVICE" \
    "$PORT" \
    "$REMOTE_TMP" \
    "$ARCH" \
    "$BINARY_NAME" <<'REMOTE_SCRIPT'

set -Eeuo pipefail

REMOTE_DIR="$1"
SERVICE="$2"
PORT="$3"
UPLOAD="$4"
ARCH="$5"
BINARY_NAME="$6"

# ------------------------------------------------------------
# 远程临时文件清理
# ------------------------------------------------------------

cleanup_upload() {
    rm -f "$UPLOAD"
}

trap cleanup_upload EXIT

# ------------------------------------------------------------
# 基础环境检查
# ------------------------------------------------------------

if [[ "$(id -u)" -ne 0 ]]; then
    echo "远端必须使用 root SSH 登录。" >&2
    exit 1
fi

if ! systemctl cat "$SERVICE" >/dev/null 2>&1; then
    echo "找不到 systemd 服务：$SERVICE" >&2
    echo "请先执行 deploy/install-systemd.sh。" >&2
    exit 1
fi

if [[ ! -s "$UPLOAD" ]]; then
    echo "远端上传文件不存在或为空：$UPLOAD" >&2
    exit 1
fi

# ------------------------------------------------------------
# 再次检查远程架构
# ------------------------------------------------------------

MACHINE="$(uname -m)"
BITS="$(getconf LONG_BIT 2>/dev/null || echo unknown)"

case "$ARCH:$MACHINE:$BITS" in
    arm64:aarch64:64|arm64:arm64:64)
        ;;
    armv7:armv7l:32|armv7:armv8l:32|armv7:aarch64:32|armv7:armhf:32)
        ;;
    *)
        echo "远程架构发生变化，拒绝部署。" >&2
        exit 1
        ;;
esac

# ------------------------------------------------------------
# 自动识别 systemd ExecStart
# ------------------------------------------------------------

EXEC_SPEC="$(systemctl show "$SERVICE" \
    --property=ExecStart --value 2>/dev/null || true)"

TARGET=""

if [[ "$EXEC_SPEC" =~ path=([^[:space:]\;\}]+) ]]; then
    TARGET="${BASH_REMATCH[1]}"
elif [[ "$EXEC_SPEC" =~ ^([^[:space:]]+) ]]; then
    TARGET="${BASH_REMATCH[1]}"
fi

# 兼容旧版 systemd
if [[ -z "$TARGET" ]]; then
    for candidate in \
        "$REMOTE_DIR/$BINARY_NAME" \
        "$REMOTE_DIR/dist/$BINARY_NAME" \
        "$REMOTE_DIR/gohome-linux-$ARCH" \
        "$REMOTE_DIR/dist/gohome-linux-$ARCH"; do

        if [[ -e "$candidate" ]]; then
            TARGET="$candidate"
            break
        fi
    done
fi

if [[ -z "$TARGET" ]]; then
    TARGET="$REMOTE_DIR/$BINARY_NAME"
fi

echo "systemd 程序路径：$TARGET"

mkdir -p "$(dirname "$TARGET")"

# ------------------------------------------------------------
# 备份旧版本
# ------------------------------------------------------------

STAMP="$(date +%Y%m%d-%H%M%S)"
BACKUP="$TARGET.bak.$STAMP"
NEW="$TARGET.new.$$"

if [[ -f "$TARGET" ]]; then
    cp -p "$TARGET" "$BACKUP"
    echo "旧版本备份：$BACKUP"
else
    echo "首次部署，没有旧版本。"
fi

# ------------------------------------------------------------
# 原子替换
# ------------------------------------------------------------

cp "$UPLOAD" "$NEW"
chmod 755 "$NEW"
mv -f "$NEW" "$TARGET"

rm -f "$UPLOAD"
trap - EXIT

# ------------------------------------------------------------
# 失败回滚
# ------------------------------------------------------------

rollback() {
    echo "部署失败，正在回滚旧版本……" >&2

    if [[ -f "$BACKUP" ]]; then
        cp -p "$BACKUP" "$NEW.rollback"
        chmod 755 "$NEW.rollback"
        mv -f "$NEW.rollback" "$TARGET"

        systemctl restart "$SERVICE" || true

        echo "已恢复旧版本：$BACKUP" >&2
    else
        echo "首次部署没有旧版本，停止服务。" >&2

        rm -f "$TARGET"
        systemctl stop "$SERVICE" || true
    fi

    journalctl -u "$SERVICE" -n 35 --no-pager 2>/dev/null || true

    exit 1
}

# ------------------------------------------------------------
# 重启 systemd
# ------------------------------------------------------------

if ! systemctl restart "$SERVICE"; then
    rollback
fi

if ! systemctl is-active --quiet "$SERVICE"; then
    rollback
fi

# ------------------------------------------------------------
# HTTP 健康检查
# ------------------------------------------------------------

health_ok=0

for ((i = 1; i <= 35; i++)); do

    if command -v curl >/dev/null 2>&1; then
        if curl -fsS --max-time 3 \
            "http://127.0.0.1:$PORT/api/health" >/dev/null 2>&1; then
            health_ok=1
            break
        fi

    elif command -v wget >/dev/null 2>&1; then
        if wget -q -T 3 -O /dev/null \
            "http://127.0.0.1:$PORT/api/health" >/dev/null 2>&1; then
            health_ok=1
            break
        fi

    else
        echo "远端未安装 curl 或 wget，无法健康检查。" >&2
        rollback
    fi

    sleep 1
done

if [[ "$health_ok" -ne 1 ]]; then
    echo "HTTP 健康检查超时。" >&2
    rollback
fi

# ------------------------------------------------------------
# 保留最近 5 份备份
# ------------------------------------------------------------

mapfile -t backups < <(
    find "$(dirname "$TARGET")" \
        -maxdepth 1 \
        -type f \
        -name "$(basename "$TARGET").bak.*" \
        -printf '%f\n' |
    sort -r
)

if (( ${#backups[@]} > 5 )); then
    for old in "${backups[@]:5}"; do
        rm -f "$(dirname "$TARGET")/$old"
    done
fi

# ------------------------------------------------------------
# 输出部署结果
# ------------------------------------------------------------

VERSION=""

if command -v curl >/dev/null 2>&1; then
    VERSION="$(curl -fsS --max-time 3 \
        "http://127.0.0.1:$PORT/api/health" 2>/dev/null || true)"
elif command -v wget >/dev/null 2>&1; then
    VERSION="$(wget -q -T 3 -O - \
        "http://127.0.0.1:$PORT/api/health" 2>/dev/null || true)"
fi

echo
echo "======================================"
echo "GoMonitor 部署成功"
echo "======================================"
echo "服务：$SERVICE"
echo "程序：$TARGET"
echo "架构：$ARCH"
echo "端口：$PORT"
echo "状态：$VERSION"
echo "备份：最多保留最近 5 份"
echo "======================================"
echo "查看日志：journalctl -u $SERVICE -f"

REMOTE_SCRIPT

echo
echo "======================================"
echo "远程部署完成"
echo "======================================"
echo "主机：$HOST"
echo "目录：$REMOTE_DIR"
echo "架构：$ARCH"
echo "端口：$PORT"
echo "SSH：本次部署共用一条主连接"
echo "data/：未修改"
echo "======================================"
