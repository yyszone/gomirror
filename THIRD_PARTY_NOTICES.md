# 第三方组件与协议说明

gomirror 的 Go 服务端与 Web 前端使用 Go 标准库和原生浏览器 API，不依赖 Node.js、FFmpeg 或第三方 Go 模块。

投屏时使用 Android 官方 scrcpy-server：

- 项目：https://github.com/Genymobile/scrcpy
- 版本：v5.0.1
- License：Apache License 2.0
- 官方服务端资产：https://github.com/Genymobile/scrcpy/releases/download/v5.0.1/scrcpy-server-v5.0.1
- 预期 SHA-256：`764eb6f79811d5211fe9df341120882ba9994c7a61b897d7bf3fb662e53bc536`

gomirror 不修改或重新分发 scrcpy-server。首次投屏时从上述官方地址下载至 `data/scrcpy/` 并校验 SHA-256；离线部署时，用户可自行下载后放入该目录，文件名必须为 `scrcpy-server-v5.0.1`。

scrcpy-server 以独立进程运行在 Android 设备上。gomirror 通过 ADB forward 连接其 H.264 视频通道和控制通道，浏览器通过 WebCodecs 解码。请阅读 scrcpy 项目自己的 LICENSE 与使用说明：
https://github.com/Genymobile/scrcpy/blob/v5.0.1/LICENSE
