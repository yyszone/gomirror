package main

import (
	"context"
	"flag"
	"fmt"
	"log"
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
	listen := flag.String("listen", env("GOMIRROR_LISTEN", "0.0.0.0:17890"), "HTTP 监听地址")
	adbPath := flag.String("adb", os.Getenv("ADB"), "adb 可执行文件路径")
	data := flag.String("data", env("GOMIRROR_DATA", "data"), "运行数据目录")
	token := flag.String("token", os.Getenv("GOMIRROR_TOKEN"), "Web 登录令牌；留空自动生成")
	maxSize := flag.Int("max-size", 1280, "投屏最大边长，默认 1280")
	maxFPS := flag.Int("max-fps", 30, "投屏最大帧率，默认 30")
	bitrate := flag.Int("bit-rate", 4_000_000, "视频码率，单位 bit/s")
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
	adbExe := adb.FindADB(*adbPath)
	if strings.Contains(*listen, "0.0.0.0") || strings.Contains(*listen, "::") {
		log.Printf("警告：服务监听所有网卡。请仅在可信 LAN 或 VPN 内使用，公网访问请配置 HTTPS 反向代理。")
	}
	log.Printf("gomirror %s 启动中", app.Info().Version)
	log.Printf("监听地址：http://%s", *listen)
	log.Printf("ADB：%s", adbExe)
	log.Printf("登录令牌：%s", accessToken)
	log.Printf("视频采集：scrcpy-server v5.0.1（首次投屏自动下载并校验），ADB 使用动态空闲端口转发。")
	httpServer := &http.Server{Addr: *listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 20}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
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
