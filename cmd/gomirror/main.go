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
	maxSize := flag.Int("max-size", 1600, "投屏最大边长，默认 1600")
	maxFPS := flag.Int("max-fps", 60, "投屏最大帧率，默认 60")
	bitrate := flag.Int("bit-rate", 8_000_000, "视频码率，单位 bit/s，默认 8 Mbps")
	version := flag.Bool("version", false, "显示版本")
	flag.Parse()
	if *version {
		fmt.Printf("gomirror %s (%s, %s)\n", app.Info().Version, app.Info().GitHash, app.Info().BuildDate)
		return
	}
	cfg := httpapi.Config{Listen: *listen, ADBPath: *adbPath, DataDir: *data, Token: *token, MaxSize: *maxSize, MaxFPS: *maxFPS, BitRate: *bitrate}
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
	if accessToken != "" {
		log.Printf("首次登录令牌：%s", accessToken)
		srv.Log("info", "auth", "首次运行已生成登录令牌；令牌仅显示在本次启动控制台，摘要保存于 data/auth.json")
	} else {
		log.Printf("登录令牌：从 data/auth.json 读取（出于安全不会重复显示；可在网页右上角修改）。")
	}
	log.Printf("视频采集：官方 scrcpy-server v5.0.1（首次投屏自动下载并校验）；ADB forward 使用 tcp:0，并启用 tunnel_forward=true。")
	srv.Log("info", "system", "HTTP 服务监听 %s；ADB=%s；scrcpy-server=%s；视频参数 maxSize=%d maxFPS=%d bitRate=%d", *listen, adbExe, "v5.0.1 auto-download", *maxSize, *maxFPS, *bitrate)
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
