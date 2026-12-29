package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"gomonitor/internal/app"
	"gomonitor/internal/monitor"
	"gomonitor/internal/notify"
	"gomonitor/internal/store"
	"gomonitor/internal/web"
)

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "3001"
	}
	addr := os.Getenv("BIND_ADDR")
	if addr == "" {
		addr = "0.0.0.0"
	}
	dataDir := os.Getenv("DATA_DIR")
	if dataDir == "" {
		dataDir = "data"
	}
	if !filepath.IsAbs(dataDir) {
		if abs, err := filepath.Abs(dataDir); err == nil {
			dataDir = abs
		}
	}

	st, err := store.Open(filepath.Join(dataDir, "state.json"))
	if err != nil {
		log.Fatalf("打开数据文件失败：%v", err)
	}
	dispatcher := &notify.Dispatcher{Store: st}
	engine := monitor.NewEngine(st, dispatcher)
	serverApp, err := web.New(st, engine, dispatcher, dataDir)
	if err != nil {
		log.Fatalf("初始化 Web 服务失败：%v", err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	engineDone := make(chan struct{})
	go func() {
		defer close(engineDone)
		engine.Start(ctx)
	}()

	srv := &http.Server{Addr: addr + ":" + port, Handler: serverApp.Handler(), ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 20}
	go func() {
		<-ctx.Done()
		shutdownCtx, c := context.WithTimeout(context.Background(), 8*time.Second)
		defer c()
		_ = srv.Shutdown(shutdownCtx)
	}()
	info := app.Info()
	log.Printf("GoMonitor %s (commit %s, %s) starting on http://%s:%s", info.Version, info.CommitCount, info.GitHash, addr, port)
	log.Printf("data directory: %s", dataDir)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		cancel()
		<-engineDone
		log.Fatalf("HTTP 服务启动失败：%v", err)
	}
	cancel()
	<-engineDone
	log.Printf("GoMonitor stopped")
}
