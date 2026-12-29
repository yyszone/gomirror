# GoMonitor

GoMonitor 是一个使用 Go 标准库实现的轻量级网站与家庭局域网监控程序，采用单进程运行方式，不依赖 Docker、Node.js、MySQL 或 Redis 服务端。默认监听 `0.0.0.0:3001`，适合 Linux 小主机、Armbian 电视盒子、NAS 和 Windows 电脑。

## 功能

- **监控类型**：HTTP/HTTPS、关键词、TCP 端口、Ping、DNS、Redis PING、MySQL 初始握手。
- **检测策略**：每项监控独立设置检测间隔、超时、失败重试、重试间隔、请求方法、请求头、请求体、状态码和 Basic Auth。
- **心跳记录**：每项保留最近 1000 条心跳；管理列表展示最近 36 次，公开状态页展示最近 40 次。
- **公开 / 私密**：新建项目默认公开；在监控列表点击“设为私密”后，该项目不会出现在公开状态页或博客 JSON API 中。私密项目仍在后台正常监控。
- **故障提示**：侧边栏显示连接失败数量；全部正常时显示绿色光点。
- **通知**：SMTP 邮件、通用 HTTP Webhook、钉钉机器人、Server 酱；支持测试通知和故障/恢复通知。
- **Uptime Kuma 备份**：导入、导出包含 `version`、`monitorList`、`notificationList` 的兼容 JSON。通知渠道配置也会一起导出。
- **博客 API**：兼容博客页面使用的 `publicGroupList`、`monitorList`、`heartbeatList`、`time`、`ping`、`status`、`msg` 字段。
- **数据存储**：本地 JSON 文件原子保存，无需配置数据库。
- **登录**：首次启动默认 `admin / 123456`；登录页可用当前密码修改密码。持久签名 Cookie 设置为远期 Expires（9999 年），服务端不设置会话过期时间，重启后仍可继续使用；修改密码会使旧 Cookie 失效。浏览器自身可能限制 Cookie 最长保存期限。
- **构建**：Git 提交次数版本号，支持 Linux amd64、Linux ARMv7、Linux ARM64、Windows amd64。

## 项目结构

```text
cmd/gomonitor/             程序入口
internal/app/              版本与构建信息
internal/model/            监控、心跳、通知与状态模型
internal/store/             JSON 持久化
internal/monitor/           调度器与检测器
internal/notify/            邮件与 API 通知
internal/web/               HTTP 路由、认证和兼容 API
internal/web/static/        管理后台、登录页、公开状态页和样式
deploy/                     systemd 服务文件和安装脚本
docs/gomonitor.md           项目介绍文章
Makefile                    多平台编译
```

## 编译

需要 Go 1.23 或更新版本。

```bash
# 测试、静态检查，并编译四个平台
make

# 只编译当前主机平台
make build

# 单独编译目标平台
make linux
make linux-arm64
make linux-arm32
make windows

# 仅编译 Armbian ARM32 + ARM64
make armbian

# 本地开发运行
make dev
```

生成文件位于 `dist/`：

```text
gomonitor-linux-amd64
gomonitor-linux-arm64
gomonitor-linux-armv7
gomonitor-windows-amd64.exe
```

有 `.git` 时，版本号按 `VERSION_PREFIX.COMMIT_COUNT` 生成；源码目录没有 Git 元数据时使用 `SOURCE_VERSION`。可通过 `VERSION_PREFIX=0.5 make` 指定版本前缀。

## Armbian / 魔百盒部署

以下假设项目目录为 `/root/gomonitor`，设备为 64 位 ARM Armbian。

```bash
cd /root/gomonitor
make linux-arm64
chmod +x dist/gomonitor-linux-arm64

# 安装并启用 systemd 开机启动（脚本自动识别 dist 下的 ARM64 文件）
./deploy/install-systemd.sh

# 查看服务
systemctl status gomonitor

# 查看实时日志
journalctl -u gomonitor -f

# 重启 / 停止
systemctl restart gomonitor
systemctl stop gomonitor
```

安装脚本创建 `/etc/systemd/system/gomonitor.service`，以 root 身份运行，固定使用 `3001` 端口，数据目录为项目下的 `data/`。脚本会按候选文件顺序自动寻找 `gomonitor-linux-arm64` 或 `gomonitor-linux-armv7`；32 位系统请先执行 `make linux-arm32`。

也可以直接运行：

```bash
PORT=3001 BIND_ADDR=0.0.0.0 DATA_DIR=./data ./dist/gomonitor-linux-arm64
```

### 远程一键更新（推荐）

日常开发不需要再手动停止魔百盒服务、复制整个项目目录。可以在电脑上的 GoMonitor 源码目录运行：

```bash
# 第一次建议配置 SSH 公钥，之后不必反复输入密码
ssh-copy-id root@192.168.31.XXX
ssh root@192.168.31.XXX 'systemctl status gomonitor'

# 本地自动交叉编译 ARM64，只上传单个可执行文件
make deploy DEPLOY_HOST=root@192.168.31.XXX
```

部署脚本默认参数：

- 远端目录：`/root/gomonitor`（可用 `DEPLOY_DIR` 覆盖）
- systemd 服务：`gomonitor.service`（可用 `DEPLOY_SERVICE` 覆盖）
- 健康检查端口：`3001`（可用 `DEPLOY_PORT` 覆盖）
- 架构：`arm64`（32 位设备可使用 `DEPLOY_ARCH=armv7`）

例如：

```bash
make deploy DEPLOY_HOST=root@192.168.31.XXX DEPLOY_DIR=/root/gomonitor DEPLOY_ARCH=arm64
```

`deploy/remote-deploy.sh` 会在本机执行交叉编译，只通过 SCP 上传新二进制到远端临时文件；接着读取 systemd 当前的 `ExecStart` 路径，备份旧二进制、在同一文件系统内原子替换、重启服务，并轮询 `/api/health`。健康检查失败时自动恢复上一版并打印服务日志，最多保留 5 份二进制回滚备份。整个过程不会上传、覆盖或删除 `data/`，也不需要提前手工 stop 服务。

说明：单实例监听同一个 3001 端口，`systemctl restart` 仍会有短暂重启间隙；这是安全替换和自动回滚方案，不是零停机蓝绿部署。魔百盒需允许 root SSH，建议使用 SSH 公钥认证。

## 首次登录与数据文件

首次启动且 `data/admin-credentials.txt` 不存在时，默认管理员账号为：

```text
账号：admin
密码：123456
```

登录地址：`http://设备IP:3001/login`。首次登录后建议在登录页展开“修改管理员密码”，使用当前密码修改。新密码至少 6 位。

数据目录：

```text
data/
├── state.json                 监控、通知、心跳和设置
├── admin-credentials.txt     管理员账号与密码
├── session.key                持久 Cookie 签名密钥
└── sessions.json              持久登录会话列表
```

请备份整个 `data/` 目录。不要删除 `session.key`，否则已经登录的浏览器 Cookie 会失效。若通过 `ADMIN_PASSWORD` 环境变量管理密码，网页修改密码会被禁用，需要修改环境变量并重启。

Cookie 使用远期 Expires（9999 年），不设置 Max-Age；服务端不主动设置会话过期时间，并将会话记录保存在 `sessions.json`，程序重启后仍可继续登录。手动退出会撤销当前会话；修改密码会撤销所有会话；清除浏览器 Cookie 或删除 `session.key` / `sessions.json` 也会使原登录状态失效。浏览器自身可能对 Cookie 最长保存时间设置上限。

## Uptime Kuma 备份迁移

后台进入“系统设置 → 备份与迁移”：

- **导入**：选择 Uptime Kuma 导出的 JSON，导入会替换当前监控项目和通知渠道，并清空 GoMonitor 的心跳历史。
- **导出**：只保留一个“备份全部配置”按钮，JSON 同时包含所有监控项目和通知渠道，可用于 Uptime Kuma 结构迁移。

也可以通过已登录的管理会话调用：

```http
GET /api/admin/export
```

等价别名：

```http
GET /api/export
```

该接口需要管理员 Cookie。下载的 JSON 包含 `version`、`monitorList`、`notificationList`，通知配置中的 SMTP 密码和 Webhook Token 也可能包含在内，请当作敏感文件保存。

## 博客状态 API

默认公开状态标识为 `yyszone`：

```text
状态页面：  /status/yyszone
状态 API：  /api/status-page/yyszone
心跳 API：  /api/status-page/heartbeat/yyszone
```

状态 API 示例：

```json
{
  "publicGroupList": [
    {
      "name": "默认监控",
      "monitorList": [
        { "id": 12, "name": "yys.zone" }
      ]
    }
  ]
}
```

心跳 API 示例：

```json
{
  "heartbeatList": {
    "12": [
      { "time": "2026-11-25 12:00:00", "ping": 35, "status": 1, "msg": "HTTP 200" }
    ]
  }
}
```

将博客后台的 `uptime_kuma_url` 设置为状态页面 URL 或 `/api/status-page/yyszone` 均可沿用原有 `resolveApiUrls()` 逻辑。私密监控不会出现在上述两个公开 API 的项目列表或心跳映射中。

## 功能范围说明

GoMonitor 不是 Uptime Kuma 所有插件的逐项重写。当前执行引擎实现 HTTP/HTTPS、关键词、TCP、系统 Ping、DNS、Redis PING 和 MySQL 初始握手；浏览器引擎、gRPC、Steam/GameDig、MQTT、Kafka、Radius、Docker 容器和数据库 SQL 查询等专有检测暂未实现。导入时尽可能保留未知配置字段，保留配置不等于对应插件已能执行。

MySQL 检测目前只检查服务端握手是否可用，不执行账号登录或 SQL；Redis 检测目前执行 PING。Uptime Kuma 的 Jinja 高级通知模板不能保证完全兼容，Webhook 支持文档中列出的常用占位符。

## 安全建议

- 默认密码 `123456` 仅用于首次登录。部署到局域网或公网前请立即修改。
- 不建议将管理后台的 3001 端口直接暴露在公网；应使用 HTTPS 反向代理，并限制管理入口。
- `data/admin-credentials.txt`、`data/session.key` 和备份 JSON 都应妥善保管。
- Uptime Kuma 备份中通常含通知凭据，导入后本程序会在本地保存这些配置。
