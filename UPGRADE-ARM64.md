# GoMonitor ARM64 稳定性优化版升级

本版本针对长期运行和 Armbian ARM64 做了状态文件保护、检测并发限制、HTTP 连接复用和服务重启保护。

## 升级前注意

**不要删除或覆盖 `/root/gomonitor/data/`。** 这里保存监控配置、心跳和通知配置。

先备份：

```bash
systemctl stop gomonitor
cd /root
tar -czf gomonitor-data-backup-$(date +%Y%m%d-%H%M%S).tar.gz gomonitor/data
```

## 部署 ARM64 二进制

将 `dist/gomonitor-linux-arm64` 上传到设备 `/root/gomonitor/gomonitor-linux-arm64.new`，然后执行：

```bash
cd /root/gomonitor
file gomonitor-linux-arm64.new
chmod 755 gomonitor-linux-arm64.new
mv gomonitor-linux-arm64 gomonitor-linux-arm64.bak.$(date +%Y%m%d-%H%M%S)
mv gomonitor-linux-arm64.new gomonitor-linux-arm64
```

确认 `file` 输出包含 `ARM aarch64`。如果要更新 systemd 的失败重启限制，再将压缩包中的 `deploy/gomonitor.service` 复制到 `/etc/systemd/system/gomonitor.service`。该 unit 使用默认端口 3001、数据目录 `/root/gomonitor/data`。

```bash
systemctl daemon-reload
systemctl reset-failed gomonitor
systemctl start gomonitor
systemctl status gomonitor --no-pager
journalctl -u gomonitor -n 80 --no-pager
```

## 状态文件恢复说明

启动时会依次尝试：

1. 正常读取 `data/state.json`。
2. 如果 JSON 主体完整、只有尾部存在垃圾字节，则保留原文件为 `state.json.corrupt.<时间>`，恢复有效 JSON 主体并原子保存。
3. 如果主体无法解析，则尝试 `state.json.tmp` 和 `state.json.bak`。
4. 如果均无法恢复，程序会报错并保留原文件，不会擅自清空监控数据。

## 本版本改动

- JSON 改为紧凑编码，降低序列化和闪存写入量。
- 状态文件使用临时文件、文件 `Sync`、原子替换和目录 `Sync`。
- 每次成功提交前保留上一份状态文件硬链接备份。
- 心跳、运行状态和证书剩余天数合并为一次提交，避免每次检测写盘两次。
- 每个监控最多保留最近 1000 条心跳。
- HTTP 检测共享连接池，复用 TCP/TLS 连接。
- 检测任务并发限制为 16，避免监控数量增加时无限创建 goroutine。
- 单个监控任务 panic 会记录堆栈，不会直接带崩整个进程。
- 退出时取消检测上下文并等待任务结束。
- ServerChan 通知增加 12 秒超时。
- systemd 改为失败后 5 秒重启，5 分钟内最多尝试 10 次，避免损坏状态时每 3 秒无限重启。

## 验证

源码目录执行：

```bash
go test ./...
go test -race ./...
go vet ./...
```
