#!/usr/bin/env bash
set -euo pipefail

if [[ "${EUID}" -ne 0 ]]; then
  echo "请使用 root 执行：sudo ./deploy/install-systemd.sh" >&2
  exit 1
fi

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN=""
for candidate in \
  "$PROJECT_DIR/dist/gomonitor-linux-arm64" \
  "$PROJECT_DIR/gomonitor-linux-arm64" \
  "$PROJECT_DIR/dist/gomonitor-linux-armv7" \
  "$PROJECT_DIR/gomonitor-linux-armv7" \
  "$PROJECT_DIR/dist/gohome-linux-arm64" \
  "$PROJECT_DIR/gohome-linux-arm64" \
  "$PROJECT_DIR/dist/gohome-linux-armv7" \
  "$PROJECT_DIR/gohome-linux-armv7"; do
  if [[ -f "$candidate" && -x "$candidate" ]]; then
    BIN="$candidate"
    break
  fi
done

if [[ -z "$BIN" ]]; then
  echo "没有找到 GoMonitor ARM64/ARMv7 可执行文件。" >&2
  echo "请先执行 make linux-arm64 或 make linux-arm32，并确认文件位于 dist/。" >&2
  exit 1
fi

DATA_DIR="$PROJECT_DIR/data"
mkdir -p "$DATA_DIR"
chmod 700 "$DATA_DIR"

cat > /etc/systemd/system/gomonitor.service <<UNIT
[Unit]
Description=GoMonitor lightweight service monitoring
Wants=network-online.target
After=network-online.target
StartLimitIntervalSec=300
StartLimitBurst=10

[Service]
Type=simple
User=root
Group=root
WorkingDirectory=$PROJECT_DIR
Environment=PORT=3001
Environment=BIND_ADDR=0.0.0.0
Environment=DATA_DIR=$DATA_DIR
ExecStart=$BIN
Restart=on-failure
RestartSec=5
LimitNOFILE=65535
PrivateTmp=true
ProtectSystem=full
ReadWritePaths=$DATA_DIR

[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
systemctl enable gomonitor.service
systemctl restart gomonitor.service || systemctl start gomonitor.service

echo
echo "GoMonitor systemd 服务已安装并启动。"
echo "可执行文件：$BIN"
echo "数据目录：$DATA_DIR"
echo "监听地址：http://0.0.0.0:3001"
echo
echo "查看状态：systemctl status gomonitor"
echo "跟踪日志：journalctl -u gomonitor -f"
