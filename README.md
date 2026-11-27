# gomirror

基于 Go 的 Android 浏览器投屏与远程控制服务。服务端使用 ADB 管理设备，手机端使用官方 scrcpy-server / Android MediaCodec 编码 H.264，Go 只做视频和控制数据转发，浏览器优先通过 WebCodecs 低延迟解码；不支持 WebCodecs 或通过普通 HTTP 访问时，自动切换到内置 MSE/fMP4 播放器，使用浏览器原生 H.264 解码。

## 设计目标

- **多浏览器播放**：支持 WebCodecs 时使用低延迟解码；不支持 WebCodecs 或处于普通 HTTP 页面时，自动使用 MSE 原生 H.264 播放。服务端不进行视频转码。
- **修复 ADB forward 端口冲突与视频头 EOF**：使用 `adb forward tcp:0` 让 ADB 自己分配空闲端口；启动 Android scrcpy-server 时明确启用 `tunnel_forward=true`，并轮询 `/proc/net/unix` 确认 `scrcpy_<会话ID>` 监听 socket 已就绪，再建立视频和控制连接；关闭会话时精确删除本次转发。
- **首启自动准备 scrcpy-server**：首次投屏自动从官方 GitHub Release 下载 scrcpy-server v5.0.1，校验 SHA-256 后缓存并推送到手机。用户不需要手动下载或把 JAR 放进 ZIP。
- **单个 Go 服务**：前后端静态资源嵌入 Go 程序；不需要 Node.js、FFmpeg、Docker 或独立视频服务。
- **多设备**：自动发现 ADB USB/无线设备，设备卡片显示 IP、型号、Android 版本、分辨率和电量。
- **常用控制**：触摸/拖动/滚轮、键盘输入、返回/主页/最近任务、电源、音量、通知栏、快捷设置、剪贴板、截图。
- **设备工具**：ADB Shell、文件浏览/上传/下载、APK 安装、第三方应用列表和启动。
- **低内存**：视频通道逐帧读取，服务端不缓存整段视频；文件下载流式传输，上传按 32 MiB 内存阈值临时落盘。
- **运行日志**：网页右上角可查看日志，记录 ADB 连接、投屏启动阶段、scrcpy-server 错误、控制操作、Shell 操作和 API 请求；日志持久化到 `data/logs/gomirror.log`，内存最多保留 500 条，文件超过 5 MiB 自动轮转。
- **修改登录令牌**：网页右上角可使用当前令牌更换新令牌。令牌使用 PBKDF2-SHA256 摘要保存到 `data/auth.json`，不会以明文写入日志；修改后其他浏览器会话失效。

## 目录结构

```text
gomirror/
├── cmd/
│   └── gomirror/             # 程序入口、启动参数、信号处理
├── internal/
│   ├── adb/                  # ADB 命令、设备扫描、连接、文件传输
│   ├── app/                  # Git 版本号、构建信息
│   ├── httpapi/              # HTTP API、登录鉴权、WebSocket 接入
│   │   └── web/              # 浏览器页面、CSS、JavaScript（嵌入二进制）
│   ├── scrcpy/               # scrcpy-server 自动下载、校验、部署、ADB 转发、控制协议
│   ├── stream/               # scrcpy H.264 流协议解析与帧转发
│   └── opslog/               # 运行日志、文件轮转与操作记录
├── scripts/                  # 运行包与源码包发布脚本
├── Makefile                  # 测试、交叉编译、版本注入、运行包/源码包打包
├── SOURCE_VERSION            # 无 .git 源码包的版本回退值
├── config.example.env        # 环境变量示例
├── LICENSE                   # 项目许可证
└── THIRD_PARTY_NOTICES.md    # 第三方组件声明
```

## 编译

要求：Go 1.23 或更新版本、GNU Make；发布打包需要 `zip` 命令。

Linux / WSL：

```bash
# Debian / Ubuntu 安装基础工具（按需）
sudo apt update
sudo apt install -y golang-go make zip adb

# 进入项目根目录
make
```

`make` 会先执行 `go test ./...` 和 `go vet ./...`，再交叉编译以下目标，并生成 `dist/`：

```text
dist/
├── gomirror-linux-amd64
├── gomirror-linux-armv7
├── gomirror-linux-arm64
├── gomirror-windows-amd64.exe
├── gomirror-v<版本>.zip            # 可直接运行的二进制包
├── gomirror-v<版本>-source.zip      # 轻量源码包，不含 exe/JAR/ADB
└── gomirror-v<版本>/               # 运行包暂存目录
```

仅编译指定平台：

```bash
make linux
make windows
make linux-arm32
make linux-arm64
make source-package  # 只生成轻量源码 ZIP
```

当前平台开发运行：

```bash
make dev
# 或
make build
./build/gomirror
```

清理构建产物：

```bash
make clean
```

### 版本号

- Git 仓库：`VERSION_PREFIX.提交总数`，例如 `0.1.5`；底部显示版本、短 Git Hash 和构建日期。
- 源码 ZIP 不包含 `.git`：从 `SOURCE_VERSION` 读取版本；当前源码归档版本为 `0.1.8`。
- 可以覆盖：`make SOURCE_VERSION=0.1.8` 或 `make VERSION_PREFIX=0.2`。

## 运行

### Linux NAS

确保 `adb` 已安装并且在 `PATH` 中：

```bash
chmod +x dist/gomirror-linux-amd64
./dist/gomirror-linux-amd64 -listen :17890
```

如果 ADB 不在 PATH：

```bash
./dist/gomirror-linux-amd64 -adb /usr/bin/adb -listen :17890
```

### Windows

安装 Android Platform Tools，并将 `adb.exe` 所在目录加入 PATH，然后：

```powershell
.\dist\gomirror-windows-amd64.exe -listen :17890
```

也可以显式指定：

```powershell
.\dist\gomirror-windows-amd64.exe -adb "D:\Android\platform-tools\adb.exe"
```

首次启动时控制台会显示随机访问令牌；令牌摘要保存在 `data/auth.json`，后续重启不会重复显示明文。浏览器打开：

```text
http://电脑IP:17890
```

登录时粘贴首次启动时显示的令牌。登录后可点网页右上角“修改登录令牌”，输入当前令牌并设置新令牌（6～256 个字符）。默认数据目录为当前工作目录下的 `data/`，scrcpy-server 下载缓存位于 `data/scrcpy/`，运行日志位于 `data/logs/gomirror.log`。

忘记令牌时，先停止 gomirror，备份并删除 `data/auth.json`，再重新启动，程序会生成并显示一个新的初始令牌。不要把 `data/auth.json` 暴露到 Web 根目录。

## 连接手机

### USB 连接

1. 手机开启开发者选项和 USB 调试。
2. USB 连接电脑/NAS 所在主机。
3. 解锁手机，在 RSA 授权弹窗中点击“允许”，建议勾选“始终允许使用这台计算机进行调试”。
4. 回到 gomirror 首页点击“重新扫描”。

### Android 11 及更新版本：无线调试

1. 手机和运行 gomirror 的主机处于可互通的网络。
2. 手机进入“开发者选项 → 无线调试”。
3. 点击“使用配对码配对设备”，把弹出的 **配对 IP:端口** 和 **配对码** 填进页面的配对区域。
4. 配对成功后，回到无线调试主页面，读取 **IP 地址和端口**（这是连接端口，不是配对端口）。
5. 在“连接手机”输入框填入该连接 IP:端口，点击连接手机。

### Android 10 及更早版本：传统 TCP/IP ADB

先 USB 连接并授权，在运行 gomirror 的主机执行：

```bash
adb tcpip 5555
adb connect 手机IP:5555
```

也可以直接在 gomirror 首页填写 `手机IP:5555`。

### 页面提示

首页会检测 ADB 是否可执行，并提供“启动 ADB 服务”“检测 ADB”“无线调试配对”和“连接手机”入口。常见状态：

- **ADB 不可用**：安装 Android Platform Tools，将 `adb` 放入 PATH，或启动时传入 `-adb`。
- **unauthorized / 未授权**：解锁手机，确认 USB 调试授权弹窗；必要时撤销 USB 调试授权后重新插拔。
- **offline**：设备已被发现但 ADB 会话不可用，重新插拔 USB 或在手机无线调试页面关闭再开启。
- **failed to connect**：核对 IP 和端口；Android 11+ 要使用无线调试主页面显示的连接端口，不要误用配对端口。
- **列表没有设备**：确认电脑端 ADB 能执行 `adb devices -l`，确认手机和服务器之间网络互通。

## 运行日志与登录令牌管理

页面右上角提供“运行日志”和“修改登录令牌”入口。

- 运行日志包括 ADB / 无线连接、设备操作、文件和 APK 操作、Shell 调用、scrcpy-server 启动过程、视频头读取错误和 WebSocket 断开原因。
- 日志可在页面刷新或清空，服务端同时写入 `data/logs/gomirror.log`；日志中不会记录登录令牌或剪贴板正文。
- 修改令牌时需要当前登录令牌，新令牌最少 6 个字符。新令牌持久化后，其他浏览器会话全部退出，当前浏览器自动续期。
- `GOMIRROR_TOKEN` / `-token` 仅在首次创建 `data/auth.json` 时作为初始令牌；后续以持久化的认证摘要为准。

## 投屏视频头 EOF 排查

scrcpy-server 5.x 使用反向/转发隧道时，Android 端必须启用 `tunnel_forward=true`，让服务端监听 `localabstract:scrcpy_<会话ID>`，主机再通过 `adb forward` 分别连接视频和控制 socket。缺少该参数会导致 Android 端尝试主动连接不存在的 socket，主机读视频编码头时得到 EOF。gomirror 0.1.5 已补上该参数，并等待 `/proc/net/unix` 出现对应 socket 后再建立 TCP 连接。

若仍启动失败，打开网页右上角“运行日志”，复制 `stream` 分类的错误；其中会包含设备序列号、动态 TCP 端口、socket 名称和 scrcpy-server 日志。也可查看：

```bash
adb devices -l
adb forward --list
adb -s 手机序列号 shell cat /proc/net/unix
```

## ADB 转发错误修复说明

旧版本使用固定/随机本机 TCP 端口，再执行 `adb forward tcp:<port> localabstract:...`。本机端口可能已被其他进程或残留转发占用，从而出现：

```text
adb: error: cannot bind listener
```

新版本改为 ADB 动态分配空闲端口：

```bash
adb forward tcp:0 localabstract:scrcpy_<随机会话ID>
```

端口分配由 ADB 完成，gomirror 读取 ADB 返回的端口再连接；会话结束时只删除本次分配的转发，不会清除其他项目的 forward。ADB 官方命令帮助明确支持本机 `tcp:0` 自动选择空闲端口：<https://android.googlesource.com/platform/packages/modules/adb/+/refs/heads/main/docs/user/adb.1.md>。

如果仍出现转发错误，可以检查：

```bash
adb version
adb devices -l
adb forward --list
```

然后重启 ADB 服务：

```bash
adb kill-server
adb start-server
adb devices -l
```

不要随意执行 `adb forward --remove-all`，它会删除这台主机上其他工具正在使用的转发。

## scrcpy-server 自动下载

项目不预置 `scrcpy-server`，也不需要把它放进发布 ZIP。

首次打开某台手机的投屏页面时，gomirror 会：

1. 下载官方 `scrcpy-server-v5.0.1` Release 文件。
2. 校验 SHA-256：

```text
764eb6f79811d5211fe9df341120882ba9994c7a61b897d7bf3fb662e53bc536
```

3. 缓存到 `data/scrcpy/scrcpy-server-v5.0.1`。
4. 通过 ADB 推送到手机 `/data/local/tmp/gomirror-scrcpy-server.jar`。
5. 启动手机端 MediaCodec H.264 编码服务。

下载地址：<https://github.com/Genymobile/scrcpy/releases/download/v5.0.1/scrcpy-server-v5.0.1>。

首次投屏需要运行 gomirror 的主机能访问 GitHub。之后使用缓存，无需重复下载。若 NAS 无法访问 GitHub，可在另一台可联网机器下载上述官方文件，放入 `data/scrcpy/` 对应文件名即可；程序仍会校验 SHA-256。

## 性能参数

默认投屏参数：

- 最大边长：1600
- 最大帧率：60 FPS
- H.264 码率：8 Mbps（默认）
- 音频：关闭

可通过启动参数修改：

```bash
./gomirror -max-size 1600 -max-fps 45 -bit-rate 6000000
```

服务端不解码、不转码；视频以 scrcpy 的帧包为单位转发，浏览器优先使用 WebCodecs；不支持时使用 MSE 原生 H.264 兼容播放器。实际 FPS 和资源占用取决于手机编码器、网络、浏览器和显卡驱动。多个设备同时投屏会分别占用手机编码器、ADB 通道和浏览器解码资源。

### 本次性能优化与应用图标

- 浏览器 H.264 Annex-B 转 AVCC 改为两遍线性扫描，不再为每个 NAL 单元创建临时对象数组，降低高帧率投屏时的 GC 压力。
- 解码器输出改为 `requestAnimationFrame` 绘制；如果浏览器绘制跟不上，会关闭旧的待绘制帧，只保留最新画面，降低显示延迟。
- 解码队列积压阈值从 6 帧收紧到 3 帧，避免网络/解码落后时画面越播越延迟；恢复时等待关键帧，避免破坏 H.264 参考帧链。
- `assets/icons/` 提供 SVG、PNG、ICO 图标。Windows 在项目目录运行 `make windows` 后，执行 `powershell -ExecutionPolicy Bypass -File .\packaging\windows\create-shortcut.ps1`，即可创建带 GoMirror 图标的桌面快捷方式（图标使用 `assets/icons/gomirror.ico`）；Linux 桌面入口模板位于 `packaging/linux/gomirror.desktop`。

以上优化主要降低浏览器端转换开销和排队延迟，不会改变手机端编码器能力。真实 FPS 仍取决于设备、网络和浏览器。

## 浏览器与远程访问

- **自动选择解码方式**：在 HTTPS 或 localhost 环境且浏览器支持 WebCodecs 时，使用低延迟 WebCodecs；缺少 WebCodecs、通过普通 HTTP 访问时，自动使用内置 `mse-player.js` 将 H.264 Annex-B 帧封装为 fMP4 分片，再交给浏览器原生 Media Source Extensions（MSE）播放。
- **移动浏览器**：MSE 路径使用 `<video playsinline>`，支持手机浏览器内播放；若浏览器阻止自动播放，点一下视频区域即可开始。触控点击和滑动仍通过同一 scrcpy 控制通道发送。
- **浏览器范围**：建议使用仍在维护的 Chrome、Edge、Firefox、Safari 或基于 Chromium 的手机浏览器，并且系统需提供 H.264 解码。极旧浏览器、禁用了 MSE/H.264 的浏览器或精简 WebView 仍可能不支持，不能保证所有浏览器都能播放。
- 本机访问 `http://127.0.0.1:17890` 可使用 WebCodecs 的 localhost 安全上下文例外；普通 HTTP 的 IPv4/IPv6 局域网或公网访问将自动尝试 MSE 兼容播放。
- 服务默认监听 `:17890`，用于监听本机 IPv4/IPv6 通配网卡。若系统未启用 IPv6，可按需指定 `0.0.0.0:17890`（IPv4）或 `[::]:17890`（IPv6）。
- **公网 IPv6 检查**：域名需要存在正确的 AAAA 记录；服务器网卡需要获得可路由的公网 IPv6；操作系统/云安全组/路由器防火墙需要放行 TCP 17890。纯 IPv6 客户端也必须能路由到该 IPv6 地址。直接使用 IPv6 字面地址时，URL 必须写成 `http://[2001:db8::1234]:17890/`（方括号不可省略）；使用配置了 AAAA 记录的域名则直接访问 `http://your-domain:17890/`。
- MSE 兼容模式可以在普通 HTTP 下播放，但 **HTTP 不会加密登录令牌和控制数据**。公网使用仍强烈建议通过 HTTPS 反向代理或 VPN 访问，不要把未加密的服务端口直接暴露给不可信网络。

Nginx 反向代理示例：

```nginx
server {
    listen 443 ssl;
    listen [::]:443 ssl;
    server_name mirror.example.com;

    # 配置 ssl_certificate / ssl_certificate_key 后启用 HTTPS。
    location / {
        proxy_pass http://127.0.0.1:17890;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }
}
```

## 已知范围

- 目前使用 scrcpy v5.0.1 的 H.264 视频通道和原生控制协议。
- 已实现单指触控、拖动、滚动、键盘、文本、快捷按键、剪贴板、文件、APK、应用和 Shell。
- 当前未实现音频回传、摄像头投屏、UHID 键鼠模拟、多指手势编辑器和多机群控。
- 当前会话对同一台手机限制一个浏览器投屏窗口，避免设备端 socket 冲突。

## 第三方组件与许可

gomirror 使用 Go 标准库和独立的官方 scrcpy Android 服务端二进制。scrcpy 遵循 Apache License 2.0；gomirror 本项目代码遵循仓库 `LICENSE`。scrcpy 项目和版本信息见 <https://github.com/Genymobile/scrcpy>，第三方说明见 `THIRD_PARTY_NOTICES.md`。
