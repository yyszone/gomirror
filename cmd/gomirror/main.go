package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"gomirror/internal/adb"
	"gomirror/internal/app"
	"gomirror/internal/httpapi"
)

func main() {
	listen := flag.String("listen", env("GOMIRROR_LISTEN", ":17890"), "HTTP 监听地址")
	adbPath := flag.String("adb", os.Getenv("ADB"), "adb 可执行文件路径")
	data := flag.String("data", env("GOMIRROR_DATA", "data"), "运行数据目录")
	token := flag.String("token", os.Getenv("GOMIRROR_TOKEN"), "Web 登录令牌；首次运行留空时自动生成并持久化")
	maxSize := flag.Int("max-size", 1920, "投屏最大边长，默认 1920；实际受网页画质策略限制")
	maxFPS := flag.Int("max-fps", 60, "投屏最大帧率，默认 60")
	bitrate := flag.Int("bit-rate", 10_000_000, "视频码率上限，单位 bit/s，默认 10 Mbps")
	resetToken := flag.Bool("reset-token", false, "重置登录令牌；启动时生成/使用 -token 并显示一次，随后请移除此参数")
	version := flag.Bool("version", false, "显示版本")
	flag.Parse()
	if *version {
		fmt.Printf("gomirror %s (%s, %s)\n", app.Info().Version, app.Info().GitHash, app.Info().BuildDate)
		return
	}
	dataDir, err := filepath.Abs(*data)
	if err != nil {
		log.Fatalf("解析数据目录失败：%v", err)
	}
	cfg := httpapi.Config{Listen: *listen, ADBPath: *adbPath, DataDir: dataDir, Token: *token, MaxSize: *maxSize, MaxFPS: *maxFPS, BitRate: *bitrate, ResetToken: *resetToken}
	srv, accessToken, err := httpapi.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer srv.Close()
	adbExe := adb.FindADB(*adbPath)
	if listensOnAllInterfaces(*listen) {
		log.Printf("警告：服务监听所有网卡。请仅在可信 LAN 或 VPN 内使用，公网访问请配置 HTTPS 反向代理。")
	}
	log.Printf("gomirror %s 启动中", app.Info().Version)
	log.Printf("监听地址：%s", displayListen(*listen))
	log.Printf("ADB：%s", adbExe)
	log.Printf("数据目录：%s", cfg.DataDir)
	if accessToken != "" {
		if *resetToken {
			log.Printf("已重置登录令牌（仅本次显示）：%s", accessToken)
			srv.Log("warn", "auth", "管理员通过 -reset-token 重置登录令牌；明文仅显示在启动控制台")
		} else {
			log.Printf("首次登录令牌：%s", accessToken)
			srv.Log("info", "auth", "首次运行已生成登录令牌；令牌仅显示在本次启动控制台，摘要保存于 %s/auth.json", cfg.DataDir)
		}
	} else {
		if *token != "" {
			log.Printf("注意：检测到 -token/GOMIRROR_TOKEN，但 %s/auth.json 已存在；为避免意外覆盖，当前仍使用 auth.json 中已保存的令牌。需要重置时添加 -reset-token。", cfg.DataDir)
		}
		log.Printf("登录令牌：从 %s/auth.json 读取（出于安全不会重复显示；可在网页右上角修改）。", cfg.DataDir)
	}
	log.Printf("视频采集：官方 scrcpy-server v5.0.1（首次投屏自动下载并校验）；ADB forward 使用 tcp:0，并启用 tunnel_forward=true；I 帧间隔 1 秒以便兼容播放器快速恢复。")
	srv.Log("info", "system", "HTTP 服务监听 %s；ADB=%s；scrcpy-server=%s；视频参数 ceilingMaxSize=%d ceilingMaxFPS=%d ceilingBitRate=%d（网页可切换远程画质策略）", *listen, adbExe, "v5.0.1 auto-download", *maxSize, *maxFPS, *bitrate)
	httpServer := &http.Server{Addr: *listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 20}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
		srv.Log("info", "system", "gomirror 收到关闭信号，HTTP 服务正在退出")
	}()
	log.Printf("启动完成：浏览器访问 http://127.0.0.1:%s", portFromAddr(*listen))
	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
func portFromAddr(addr string) string {
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		return addr[i+1:]
	}
	return addr
}

func listensOnAllInterfaces(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return strings.HasPrefix(addr, ":") || strings.Contains(addr, "0.0.0.0") || strings.Contains(addr, "[::]")
	}
	return host == "" || host == "0.0.0.0" || host == "::"
}

func displayListen(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err == nil && host == "" {
		return "http://[::]:" + port + "（IPv4/IPv6 通配监听）"
	}
	return "http://" + addr
}
