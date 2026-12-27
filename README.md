# gomirror

基于 Go 的 Android 浏览器投屏与远程控制服务。服务端使用 ADB 管理设备，手机端使用官方 scrcpy-server / Android MediaCodec 编码 H.264，Go 只做视频、音频和控制数据转发，浏览器优先通过 WebCodecs 低延迟解码；不支持 WebCodecs 或通过普通 HTTP 访问时，自动切换到内置 MSE/fMP4 播放器，使用浏览器原生 H.264 解码。

## 设计目标

- **多浏览器播放**：支持 WebCodecs 时使用低延迟解码；不支持 WebCodecs 或处于普通 HTTP 页面时，自动使用 MSE 原生 H.264 播放。服务端不进行视频转码。
- **修复 ADB forward 端口冲突与视频头 EOF**：使用 `adb forward tcp:0` 让 ADB 自己分配空闲端口；启动 Android scrcpy-server 时明确启用 `tunnel_forward=true`，并轮询 `/proc/net/unix` 确认 `scrcpy_<会话ID>` 监听 socket 已就绪，再建立视频和控制连接；关闭会话时精确删除本次转发。
- **scrcpy-server 管理**：内置 scrcpy-server v5.0.1；管理面板可检查官方 Release、下载同协议版本并校验 GitHub SHA-256、上传同版本自定义构建、回滚上一版或恢复内置版。不同协议版本必须先升级 GoMirror 客户端，禁止单独替换不兼容的 Server。
- **单个 Go 服务**：前后端静态资源嵌入 Go 程序；不需要 Node.js、FFmpeg、Docker 或独立视频服务。
- **多设备**：自动发现 ADB USB/无线设备，设备卡片显示 IP、型号、Android 版本、分辨率和电量。
- **常用控制**：触摸/拖动/滚轮、浏览器物理键盘事件注入、返回/主页/最近任务、电源、音量、通知栏、快捷设置、剪贴板、截图。
- **手机声音回传**：scrcpy 音频通道使用 Opus 编码；电脑端安装 FFmpeg 后由服务端解码为 PCM，兼容 HTTP 局域网 Chrome，点击“♫”启用播放；没有 FFmpeg 时才回退到 WebCodecs。Android 11+ 支持系统音频采集，Android 10 及更早版本会自动退化为纯视频；Android 11 首次启动音频时需保持手机屏幕解锁。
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
│   ├── scrcpy/               # scrcpy-server 管理、校验、部署、ADB 转发、音视频/控制协议
│   ├── stream/               # scrcpy H.264 流协议解析与帧转发
│   └── opslog/               # 运行日志、文件轮转与操作记录
├── scripts/                  # 运行包和源码包构建脚本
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

- Git 仓库：`make` 自动按 `VERSION_PREFIX.提交总数` 生成版本号，直接随 Git commit 次数递增。
- 源码 ZIP 不包含 `.git`：从打包时写入的 `SOURCE_VERSION` 读取版本回退值。
- 可以通过 `make VERSION_PREFIX=0.2` 调整版本前缀；正常构建不需要手动改版本号。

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

忘记令牌时，建议先停止 gomirror，使用同一个绝对数据目录执行 `./gomirror -data /绝对路径/data -reset-token`。程序会生成并显示一个新的随机令牌，同时覆盖该目录的 `auth.json`。登录成功后，务必移除 `-reset-token` 再正常启动；如果保留该参数，每次启动都会重置令牌。不要把 `data/auth.json` 暴露到 Web 根目录。

## 版本不一致 / 替换旧服务

页面底部版本由当前服务的 `/api/version` 返回，不是单纯的浏览器缓存标签。如果页面显示的版本和刚编译的版本不同，通常是旧进程仍占用了监听端口，或 systemd/启动脚本仍指向旧二进制。

Linux 查看 17890 端口对应进程：

```bash
sudo ss -lntp 'sport = :17890'
# 记下输出中的 pid，然后查看实际执行文件
sudo readlink -f /proc/<PID>/exe
ps -fp <PID>
# 查询当前正在服务的后端版本（该接口不需要登录）
curl -fsS http://127.0.0.1:17890/api/version
```

停止旧进程或更新对应 systemd 服务的 `ExecStart` 路径，再启动新二进制。不要只把新程序解压到另一个目录后继续重启旧服务。更新时保留原来的 `data/` 目录，以保留令牌和日志。

在带 `.git` 的仓库内，直接执行 `make` 就会自动读取 `git rev-list --count HEAD`，按 `VERSION_PREFIX.提交总数` 生成版本号；正常开发和发布不需要手动修改版本，也不要设置 `RELEASE_VERSION`。只有不带 `.git` 的源码 ZIP 才使用打包时写入的 `SOURCE_VERSION` 作为回退值。`RELEASE_VERSION=...` 仅保留给需要重现某个历史构建的特殊场景。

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

## scrcpy-server 管理

项目内置 `scrcpy-server-v5.0.1`，首次投屏从内置资源释放到 `data/scrcpy/`，不要求运行服务器的主机首次联网。网页右侧 Server 面板提供：

1. 查询 GitHub 官方最新 Release 与当前 GoMirror 客户端协议版本。
2. 在线下载当前客户端兼容版本的官方 Server，并校验 GitHub Release API 提供的 SHA-256 digest。
3. 上传自定义 `scrcpy-server-v当前协议版本` JAR；上传文件会检查 ZIP/JAR 结构与大小。
4. 保留上一版自定义文件，可回滚；也可恢复内置 Server。

**协议版本保护：** scrcpy 的客户端/服务端协议并非跨版本保证兼容。管理面板只允许启用与当前 GoMirror 客户端协议版本一致的 Server；若官方最新版本高于客户端版本，会提示先升级 GoMirror，不能单独替换手机端 JAR。已运行的投屏会话不热替换，新的会话才使用更新后的文件。

## 远程画质与带宽策略（0.1.15）

投屏页面顶部可选择自动、极限省流、流畅、均衡和画质优先；切换会重启当前 scrcpy 会话，设置保存在当前浏览器：

| 策略 | 普通 HTTP / IPv6（MSE） | HTTPS / localhost（WebCodecs） | 适用情况 |
|---|---:|---:|---|
| 极限省流 | 640 边长 / 20 FPS 上限 / 0.8 Mbps | 640 边长 / 20 FPS 上限 / 0.9 Mbps | 弱网、移动热点、极低带宽 |
| 流畅优先 | 800 边长 / 45 FPS 上限 / 1.8 Mbps | 960 边长 / 60 FPS 上限 / 2.5 Mbps | 公网、手机网络、优先降低延迟和流量 |
| 均衡 | 1024 边长 / 30 FPS 上限 / 3.5 Mbps | 1280 边长 / 60 FPS 上限 / 6 Mbps | 日常远程控制 |
| 画质优先 | 1600 边长 / 45 FPS 上限 / 7 Mbps | 1920 边长 / 60 FPS 上限 / 10 Mbps | 网络稳定、需要看清小字和细节 |

自动模式会根据网络位置选择初始档位，并在单个浏览器观看时依据服务端 WebSocket 写入耗时、队列等待和丢帧情况连续两轮下调画质；网络持续稳定后再逐级恢复。多浏览器同时观看时不自动下调共享编码参数，避免单个慢客户端影响其他观看者。手动选择档位后关闭自动调节。

以上数值是手机端编码上限，不代表设备一定达到目标帧率。实际帧率由 Android 屏幕刷新/画面变化、手机 MediaCodec 编码器、浏览器解码器及网络共同决定。低码率档位主要减少数据量和编码/传输压力，不会凭空提高手机屏幕刷新率。

**流量换算：** 500 KB/s 大约是 4 Mbps（不含少量协议开销），与此前 MSE“均衡”档 3.5 Mbps 的量级接近。切到“极限省流”后，目标码率上限约 0.9 Mbps；切到“流畅优先”后，目标码率上限约 1.8 Mbps，理论视频数据约 225 KB/s；“画质优先”约 7 Mbps，理论约 875 KB/s。实测流量会随画面复杂度和设备编码器变化。

服务器端默认上限为 1920 / 60 FPS / 10 Mbps，也可用命令行进一步限制，例如：

```bash
# 限制所有档位最高不超过 1280 / 30 FPS / 2.5 Mbps
./gomirror -max-size 1280 -max-fps 30 -bit-rate 2500000
```

服务端不对 H.264 解码或转码，直接转发 scrcpy 的 H.264 帧包。普通 HTTP 和部分手机浏览器自动使用 MSE；HTTPS / localhost 且浏览器支持时使用 WebCodecs。MSE 需要额外封装 fMP4 并交给浏览器媒体管线，因此在相同手机和网络下，WebCodecs 通常更容易获得较低延迟。公网长期使用建议配置 HTTPS 反向代理。

### 0.1.13 性能与手机布局优化（历史版本）

- 历史默认投屏边长/帧率/码率曾调整为 1280 / 45 FPS / 4 Mbps。0.1.14 已改为按浏览器解码能力自动选择编码配置。
- MSE 兼容模式默认两帧批量、60ms 刷新、10 个分片的有界队列；缓冲落后时追到较新的直播位置，并在浏览器暂停后自动尝试恢复。
- 触控移动事件按 `requestAnimationFrame` 合并，并在 WebSocket 待发送数据超过 64KiB 时跳过过期 move；down/up 不丢弃，避免拖动事件积压造成点击延迟。
- scrcpy 控制 socket 写入超时缩短为 1.2 秒，日志会统计触控写入耗时，以及每帧 WebSocket 写入均值/峰值。
- 手机竖屏界面隐藏占宽的侧栏，将登出、日志和令牌入口移到紧凑顶栏；控制工具栏分组换行，投屏区按实际屏幕比例自适应。
- 解码队列积压阈值从 6 帧收紧到 3 帧，避免网络/解码落后时画面越播越延迟；恢复时等待关键帧，避免破坏 H.264 参考帧链。
- `assets/icons/` 提供 SVG、PNG、ICO 图标。Windows 在项目目录运行 `make windows` 后，执行 `powershell -ExecutionPolicy Bypass -File .\packaging\windows\create-shortcut.ps1`，即可创建带 GoMirror 图标的桌面快捷方式（图标使用 `assets/icons/gomirror.ico`）；Linux 桌面入口模板位于 `packaging/linux/gomirror.desktop`。

以上优化主要降低浏览器端转换开销和排队延迟，不会改变手机端编码器能力。真实 FPS 仍取决于设备、网络和浏览器。

## 浏览器与远程访问

- **自动选择解码方式**：在 HTTPS 或 localhost 环境且浏览器支持 WebCodecs 时，使用低延迟 WebCodecs；缺少 WebCodecs、通过普通 HTTP 访问时，自动使用内置 `mse-player.js` 将 H.264 Annex-B 帧封装为 fMP4 分片，再交给浏览器原生 Media Source Extensions（MSE）播放。
- **移动浏览器**：MSE 路径使用 `<video playsinline>`，并针对 iOS 优先检测 `ManagedMediaSource`；视频元素只负责解码显示，独立透明触控层接收 Pointer Events / Touch Events，避免部分手机浏览器的原生视频层吞掉点击和滑动。触控通过 scrcpy 原生控制通道发送，并按视频实际显示矩形换算坐标。若浏览器阻止自动播放，首次触摸会尝试启动播放。
- **音频兼容**：优先使用电脑端 FFmpeg 解码 Opus 并向浏览器传输 PCM，绕过 WebCodecs 安全上下文限制；用户点击音符按钮启动 Web Audio，绕过浏览器自动播放限制。未安装 FFmpeg 时才尝试 WebCodecs，因此 HTTP 局域网建议安装 FFmpeg。
- **浏览器范围**：建议使用仍在维护的 Chrome、Edge、Firefox、Safari 或基于 Chromium 的手机浏览器，并且系统需提供 H.264 解码。极旧浏览器、禁用了 MSE/H.264 的浏览器或精简 WebView 仍可能不支持，不能保证所有浏览器都能播放。
- 本机访问 `http://127.0.0.1:17890` 可使用 WebCodecs 的 localhost 安全上下文例外；普通 HTTP 的 IPv4/IPv6 局域网或公网访问将自动尝试 MSE 兼容播放。兼容播放器会在两帧快速到达时批量提交；只有一帧时最多等待约 22ms 后提交，避免 scrcpy 屏幕变化驱动编码时静止画面更新被滞留在缓冲队列。
- **WebSocket 保活与自动恢复**：服务端每 20 秒发送 WebSocket Ping，浏览器网络栈自动回 Pong；读取超时放宽至 75 秒，不再仅依赖可能被手机系统降频的 JavaScript 定时器。网络异常关闭（1001/1006/1011）时，网页最多自动重连 5 次；重连期间清除旧帧，避免静态截图被误认为实时画面。
- **触控协议**：scrcpy 保留 `-1` 给鼠标指针、`-2` 给通用手指。GoMirror 的触屏 down/move/up/cancel 使用 64 位无符号值 `0xfffffffffffffffe`（即 -2），不能与鼠标指针 ID 混用。
- MSE 兼容模式允许最多暂存 48 个访问单元，容忍短暂网络抖动，降低频繁丢弃参考帧后长时间等待下一个 IDR 的概率。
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
- 已实现单指触控、拖动、滚动、浏览器物理键盘事件转 Android 按键、文本、快捷按键、剪贴板、文件、APK、应用和 Shell。
- 剪贴板支持手动双向操作；开启“双向自动同步”后，会在浏览器权限允许时轮询电脑剪贴板并同步手机剪贴板。Ctrl+V 可直接读取电脑剪贴板并粘贴到手机。该能力要求 HTTPS/localhost 和浏览器 Clipboard API 授权。
- 浏览器键盘输入支持常见功能键和输入法组合文本；这属于 Android 按键/文本注入，不等同于 USB UHID 键盘设备模拟。
- 带声音录屏直接复用当前 ADB + scrcpy H.264/Opus 音视频流，在电脑端通过 FFmpeg 合成 MP4；手机不安装任何 App，也不调用 `screenrecord`。
- 当前仍未实现摄像头投屏、真正的 USB UHID 键鼠模拟、多指手势编辑器和多机群控。
- 同一台手机使用一个共享 scrcpy 上游会话，允许多个浏览器同时订阅视频并共享控制通道；各浏览器有独立的有界发送队列，慢客户端不会拖慢其他窗口。

## 第三方组件与许可

gomirror 使用 Go 标准库和独立的官方 scrcpy Android 服务端二进制。scrcpy 遵循 Apache License 2.0；gomirror 本项目代码遵循仓库 `LICENSE`。scrcpy 项目和版本信息见 <https://github.com/Genymobile/scrcpy>，第三方说明见 `THIRD_PARTY_NOTICES.md`。


## 0.1.13 手机浏览器兼容播放与屏幕比例（历史版本）

- MSE 兼容播放将约 3 个 H.264 access unit 合并为一个 fMP4 media fragment，避免移动浏览器逐帧 append 导致频繁 `waiting/playing` 和缓冲边缘饥饿；低帧率时 140ms 定时器会提前提交已有帧。
- MSE 缓冲保留窗口扩大到约 8 秒，并限制直播落后时的追帧跳转频率。
- 手机端投屏容器从 scrcpy 会话实际视频宽高计算宽高比，竖屏/横屏自动适配屏幕可视高度，保持完整画面不裁切。
- 前端与后端版本不一致时阻止启动投屏，避免新页面连接旧协议服务。请整包替换运行程序，不要单独复制 `web/` 静态资源。
- `/`、`/assets/*` 和 favicon 返回 `Cache-Control: no-store`，同时脚本 URL 带版本查询参数，减少手机浏览器/反向代理缓存旧播放器。

Git 仓库中的版本始终按实际提交总数自动递增；只有源码 ZIP 解压后因为没有 `.git`，才会使用 `SOURCE_VERSION` 回退值。


## 0.1.14 实时播放恢复与令牌恢复

- MSE 缓冲回收现在限制在旧历史区间，始终保留最新至少约 2.5 秒的媒体数据；修复 `currentTime` 超过 `buffered.end()` 时可能把整个 SourceBuffer 清空的问题。
- 当播放头不在任何 buffered range 内时，播放器会有限频地跳到最新可播放区间；缓冲区被浏览器整体回收后，新分片会把 `tfdt` 时间线重新对齐到当前播放位置，避免继续追加到数十秒后的不可达时间戳。
- MSE 增加 500ms 恢复看门狗，并在日志中报告 MediaSource 状态、缓冲区、时间线位置、最后收到帧/追加分片的时间。
- 页面通过 WebSocket 握手告知服务端使用 WebCodecs 还是 MSE，并传递 0.1.15 的远程画质策略；服务端将策略转换为手机端 MediaCodec 分辨率、帧率、码率和 I 帧间隔。
- scrcpy MediaCodec I 帧间隔设为 1 秒，缩短兼容播放器丢失参考帧后的恢复等待时间。该参数使用 Android `MediaFormat` 的标准 `i-frame-interval` 编码选项。
- 登录时自动去除令牌首尾空白，避免复制令牌时附带空格/换行导致失败。启动日志明确打印数据目录绝对路径，方便确认程序实际读取的 `auth.json`。
- 新增 `-reset-token`：停止旧服务后，在相同 `-data` 目录启动一次 `./gomirror -data /绝对路径/data -reset-token`，程序会生成新令牌并在控制台显示一次；登录成功后务必移除 `-reset-token` 再正常启动，否则每次重启都会重置令牌。
- 如果使用 `-token` / `GOMIRROR_TOKEN`，但 `auth.json` 已存在，默认不会覆盖现有令牌；只有明确指定 `-reset-token` 才会重置。

**性能边界：** MSE 兼容模式需要浏览器封装/追加 fMP4 并经过原生媒体管线，无法保证超过桌面版 scrcpy 或 WebCodecs。低延迟优先使用 HTTPS/localhost + WebCodecs；普通 HTTP IPv6 使用 MSE 自动降载。最终 FPS 仍取决于 Android SurfaceFlinger/MediaCodec 输出、手机负载和浏览器解码能力。


## 多浏览器共享投屏与自动画质

- 同一台 Android 设备只启动一个 scrcpy 上游会话；多个浏览器窗口/设备可订阅同一 H.264 视频流，并共享同一条控制通道。
- 新浏览器加入时，服务端先发送当前分辨率、H.264 配置和最近关键帧，无需重新启动手机编码器。
- 每个浏览器使用独立有界发送队列。某个客户端网络过慢时，只断开该客户端，不阻塞其他观看窗口。
- 为避免不同浏览器同时按住屏幕造成触控手势交叉，触控使用短时占用锁；当前窗口完成抬起或取消后，其他窗口即可控制。窗口异常断开时服务端自动释放残留按压。
- 画质是设备级共享设置。任一窗口调整画质会重启该设备的共享 scrcpy 会话，并通知所有窗口同步切换。
- 画质选“自动”时，服务端尽可能根据客户端地址判断是否在本机 LAN：局域网自动采用画质优先，公网自动采用流畅优先；也可以手动覆盖。通过反向代理访问时，只有来自本地代理的连接才信任 `X-Forwarded-For`。

### Git 版本号

在包含 `.git` 的仓库中，`make` 自动使用 `VERSION_PREFIX.提交总数` 作为版本号，例如 `0.1.42`，无需手动改版本常量。底部版本悬浮提示会展示当前短 Git Hash、提交次数和完整提交说明。无 `.git` 的轻量源码 ZIP 使用包内 `SOURCE_VERSION` 作为回退值；打包脚本会把本次生成的自动版本写入源码 ZIP，保证从源码 ZIP 编译时前后端版本一致。


## 0.1.17：低延迟队列、资源占用与安全画面提示

- 每个浏览器的视频发送队列上限从 48 缩小到 12 个包；慢浏览器只会被单独断开，避免长队列造成高延迟和额外内存占用。
- 视频 WebSocket 单帧写入超时为 4 秒；控制消息仍使用 8 秒默认超时。
- WebCodecs 解码队列容忍阈值从 3 提高到 8，减少手机浏览器短时解码抖动引起的过早丢帧/等待关键帧。
- 下行日志增加队列等待均值/峰值，区分网络写入慢与服务端排队延迟。
- 前端以 20×32 低分辨率、1 秒一次采样检测持续近乎纯黑帧，显示“疑似安全显示/黑屏”说明卡片。它只显示说明，不读取 Android 控件树、登录字段、验证码或受保护文字；纯黑内容、息屏也可能触发，因此使用“可能”提示而非断言 FLAG_SECURE。

### 运行时资源占用测量

在 Linux 上先编译并启动，再用 `scripts/measure-runtime.sh <PID>` 查看该进程的 RSS/PSS 和 1 秒 CPU 使用率。空闲服务、每个活动设备的上游 scrcpy 会话、每个浏览器的队列和浏览器解码内存是不同部分；实际投屏 CPU/RAM 会随分辨率、码率、设备编码器、观看窗口数和浏览器而变。

Go 服务端只转发已编码 H.264，不在服务器上进行视频解码/转码。每个浏览器最多排队 12 个共享 H.264 包，视频负载缓冲内存近似为“该浏览器队列中各包大小之和”；多个窗口共享同一帧的底层字节切片，不会为每个窗口重复复制整帧。

## 0.1.18：以 0.1.17 为性能基线，增加设备 IP 直达与持久登录

本版本从 0.1.17 源码重新出发，保留其低延迟视频队列、WebCodecs/MSE 播放、共享 scrcpy 上游和控件操作实现；没有合入后续版本的 UIAutomator/XML 元素抓取或其他投屏管线改动。

- **设备 IP 直达路径**：打开设备时地址栏自动变为 `/<设备IP>`，例如 `http://nas:17890/192.168.31.182`；刷新、复制链接、收藏夹和浏览器前进/后退都能定位该设备。IPv6 地址使用 URL 编码，例如 `/2409%3A8a44%3A%3A1234`。该路径只是书签入口，不绕过登录和 ADB 授权。
- **设备重新上线检查**：直接打开设备路径后，前端先完成登录，再扫描 ADB；只有设备在线且已授权时才进入投屏。设备不在线会留在设备总览并提示检查连接。
- **长期 Cookie**：登录 Cookie 有效期设为 10 年，使用 `HttpOnly`、`SameSite=Lax`、`Path=/`；HTTPS/反向代理 HTTPS 请求自动设置 `Secure`。浏览器关闭、服务器重启后仍可使用。
- **服务端会话持久化**：会话 ID 及到期时间保存在 `data/sessions.json`，原子写入并限制为 `0600` 权限；`data/auth.json` 仍只存 PBKDF2-SHA256 盐和摘要，不保存明文令牌。
- **撤销机制**：主动退出会从 `sessions.json` 删除当前会话；修改令牌会撤销其他浏览器会话并为当前浏览器签发新会话；`-reset-token` 会清空全部旧会话。首次升级后需要重新登录一次，之后才会获得长期 Cookie。
- **版本号与缓存**：Git 仓库内 `make` 仍按 `VERSION_PREFIX.提交总数` 自动生成版本；HTML、CSS、JS 的缓存参数由同一构建版本注入，避免设备直达路径加载旧前端。

### 设备 URL 示例

```text
http://192.168.31.63:17890/192.168.31.182
http://nas.example.com:17890/192.168.31.182
http://nas.example.com:17890/2409%3A8a44%3A%3A1234
```

说明：持久登录会话有效期为 10 年，并非无限期；浏览器自身策略可能清理 Cookie。公网访问建议使用 HTTPS 或 VPN，不能把长期有效的 HTTP Cookie 暴露在不可信网络中。



## 外网投屏与弱网恢复

GoMirror 使用原生 WebSocket 传输 H.264 视频，控制命令继续复用同一连接。画质菜单选择“自动”时，服务端按连接来源区分网络：局域网使用画质优先，外网默认使用流畅优先。外网流畅档默认限制到约 800～960 像素长边、30 FPS 和约 1.4～1.8 Mbps，降低持续带宽占用。

每个浏览器拥有独立的有界视频队列。网络短时变慢导致队列积压时，服务端丢弃过期视频帧、重新发送视频尺寸与 H.264 配置，并等待下一关键帧恢复，不再仅因队列短时满载就主动断开该浏览器。若 TCP 连接本身长时间无法写入，仍会关闭失效连接并由浏览器自动重连。

浏览器端同样限制解码队列；恢复网络后会从下一关键帧继续解码。WebSocket 自动重连采用带随机抖动的指数退避，最长间隔 30 秒。需要更清晰画面时可手动选择“均衡”或“画质优先”；该设置是设备级共享设置，会影响同一设备的其他观看窗口。


## ADB + scrcpy 带声音录屏

GoMirror 录屏直接复用当前投屏的 scrcpy 音视频通道，不在手机上安装录屏 App，也不使用 `adb shell screenrecord`。视频使用 scrcpy 原始 H.264 帧，系统声音使用 scrcpy 原始 Opus 包；电脑端将两路数据临时写入本地，再调用 FFmpeg 合成为 MP4。录屏不会经过浏览器画面采集，避免浏览器标签切换、窗口遮挡和网络抖动影响录制画质。

使用要求：
1. 先连接手机并启动 GoMirror 投屏，等待视频和系统音频通道就绪。
2. 在电脑上安装 FFmpeg，并确保 `ffmpeg` 命令位于 PATH。
3. 点击“开始录屏”，录制期间可以继续操作手机；点击“停止并合成”后，GoMirror 在电脑端合成 MP4 并保存到 `data/recordings/`。
4. 录屏文件可在页面历史列表下载。失败原因会写入 GoMirror 运行日志（`data/logs/gomirror.log`），页面也会显示错误。

注意：scrcpy 系统音频支持 Android 11 及以上；Android 11 启动时需要保持手机屏幕解锁，Android 10 及以下不能捕获系统声音。某些应用可以禁止音频采集。录屏直接记录服务端收到的编码流，画面编码由手机完成，FFmpeg 只负责封装/音频转码。


### v0.1.22 音频与剪贴板兼容性修复

- 浏览器音频优先使用电脑端 FFmpeg 将 scrcpy Opus 解码为 PCM，再通过 Web Audio 播放；不再要求 Chrome 暴露 WebCodecs AudioDecoder，因此普通 HTTP 局域网访问也能播放系统声音。
- 电脑端需要安装 FFmpeg（Debian/Ubuntu：`sudo apt install ffmpeg`）。
- Ctrl+V 改为捕获 Chrome 原生 `paste` 事件，不再拦截后强制调用 `navigator.clipboard.readText()`；HTTP 局域网环境也可通过用户主动按键粘贴到手机。
- 双向自动剪贴板同步仍受 Chrome 安全上下文限制；请用 HTTPS 或 localhost。
- 录屏合成后额外检查音频电平；如果音轨存在但全程静音，网页会显示告警并写入服务端日志。Android 11 必须在手机屏幕解锁时启动 scrcpy。



## 通过 Gouia 发布组件更新包

GoMirror 支持通过 Gouia 组件更新系统发布 Linux 版本。组件更新包支持以下架构：

| 平台 | 架构 |
|---|---|
| `linux-amd64` | Linux x86_64 |
| `linux-arm64` | Linux ARM64 |
| `linux-arm` | Linux ARM32（ARMv7） |

### 1. 发布前准备

确保 GoMirror 和 Gouia 项目位于同级目录：

```text
~/gomirror/
~/gouia/
```

确保 Gouia 项目已经配置存储凭据：

```text
~/gouia/.env.storage
```

确保 Gouia 组件上传器已经编译：

```bash
cd ~/gouia
make uploader
```

### 2. 上传组件

在 GoMirror 项目目录执行：

```bash
cd ~/gomirror
make components-upload
```

该命令会自动完成：

1. 编译 Linux AMD64、ARM64、ARMv7 三个平台的 GoMirror。
2. 生成对应的 `.tar.gz` 组件更新包。
3. 调用 Gouia 的 `component-upload` 上传工具。
4. 上传三个平台的组件文件和 `manifest.json`。

组件版本使用 GoMirror 当前的 `VERSION`，例如 `0.1.17`。

### 3. 组件安装目录

Gouia 在 Linux 系统上将 GoMirror 安装到：

```text
/root/gomirror/
```

更新采用增量覆盖方式，只替换组件包中包含的文件，不清空整个目录。

GoMirror 的持久化数据保存在 `data/` 目录，包括：

- `data/auth.json`
- `data/sessions.json`
- `data/logs/`
- `data/scrcpy/`
- `data/recordings/`

组件更新包不包含 `data/`，更新时会保留这些数据。

### 4. 手动启动服务

组件更新只负责安装文件，不会自动启动、停止或重启 GoMirror。

需要使用新版本时，手动执行：

```bash
cd /root/gomirror
./gomirror -listen :17890
```

**注意：** 如果 GoMirror 已经在运行，更新可执行文件不会自动切换正在运行的进程。需要手动重启服务后，新版本才会生效。

### 5. 单独更新 GoMirror

在 Gouia Linux 设备上执行：

```bash
./gouia -component gomirror
```

该命令只检查和更新 GoMirror，不更新 Gouia 主程序、GouiaOCR 或 GoReport。


