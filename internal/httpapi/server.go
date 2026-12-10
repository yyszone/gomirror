package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"gomirror/internal/adb"
	"gomirror/internal/app"
	"gomirror/internal/opslog"
	"gomirror/internal/scrcpy"
)

//go:embed web/*
var webFS embed.FS

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

type Config struct {
	Listen     string
	ADBPath    string
	DataDir    string
	Token      string
	MaxSize    int
	MaxFPS     int
	BitRate    int
	ResetToken bool
}

type Server struct {
	cfg               Config
	adb               adb.Client
	tokenSalt         []byte
	tokenHash         []byte
	logs              *opslog.Logger
	mu                sync.Mutex
	sessions          map[string]*deviceStream
	authMu            sync.Mutex
	authSessions      map[string]time.Time
	detailsMu         sync.Mutex
	detailsCache      map[string]deviceCacheEntry
	recordingMu       sync.Mutex
	recordingTokens   map[string]*recordingUploadToken
	recordingFiles    map[string]recordingFile
	recordingSessions map[string]*deviceScreenRecording
}

type deviceCacheEntry struct {
	device    adb.Device
	updatedAt time.Time
}

func New(cfg Config) (*Server, string, error) {
	if cfg.Listen == "" {
		cfg.Listen = ":17890"
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "data"
	}
	if cfg.MaxSize <= 0 {
		cfg.MaxSize = 1920
	}
	if cfg.MaxFPS <= 0 {
		cfg.MaxFPS = 60
	}
	if cfg.BitRate <= 0 {
		cfg.BitRate = 10_000_000
	}
	if err := os.MkdirAll(cfg.DataDir, 0755); err != nil {
		return nil, "", err
	}
	if abs, absErr := filepath.Abs(cfg.DataDir); absErr == nil {
		cfg.DataDir = abs
	}
	salt, tokenHash, initialToken, err := loadOrCreateAuth(cfg.DataDir, strings.TrimSpace(cfg.Token), cfg.ResetToken)
	if err != nil {
		return nil, "", err
	}
	sessionPath := filepath.Join(cfg.DataDir, "sessions.json")
	authSessions := map[string]time.Time{}
	if cfg.ResetToken {
		// Resetting the access token revokes all previously issued browser sessions.
		if err := writeAuthSessions(sessionPath, authSessions); err != nil {
			return nil, "", fmt.Errorf("清理旧登录会话失败：%w", err)
		}
	} else {
		authSessions, err = loadAuthSessions(sessionPath)
		if err != nil {
			return nil, "", err
		}
	}
	logs, err := opslog.New(filepath.Join(cfg.DataDir, "logs", "gomirror.log"))
	if err != nil {
		return nil, "", fmt.Errorf("初始化运行日志失败：%w", err)
	}
	s := &Server{cfg: cfg, adb: adb.Client{Path: adb.FindADB(cfg.ADBPath)}, tokenSalt: salt, tokenHash: tokenHash, logs: logs,
		sessions: map[string]*deviceStream{}, authSessions: authSessions, detailsCache: map[string]deviceCacheEntry{},
		recordingTokens:   map[string]*recordingUploadToken{},
		recordingFiles:    map[string]recordingFile{},
		recordingSessions: map[string]*deviceScreenRecording{},
	}
	if err := s.loadRecordingIndex(); err != nil {
		return nil, "", fmt.Errorf("加载录屏索引失败：%w", err)
	}
	if err := s.loadRecordingTokens(); err != nil {
		return nil, "", fmt.Errorf("加载录屏上传凭据失败：%w", err)
	}
	s.logs.Log("info", "system", "gomirror %s 初始化；ADB 路径：%s", app.Info().Version, s.adb.Path)
	return s, initialToken, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/login", s.handleLogin)
	mux.HandleFunc("/api/logout", s.handleLogout)
	mux.HandleFunc("/api/auth", s.handleAuth)
	mux.HandleFunc("/api/version", s.handleVersion)
	mux.Handle("/api/", s.auth(s.logAPIRequests(s.apiRouter())))
	mux.HandleFunc("/ws/stream", s.handleWS)
	mux.HandleFunc("/", s.serveWeb)
	return securityHeaders(mux)
}

type apiStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *apiStatusWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *apiStatusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (s *Server) logAPIRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &apiStatusWriter{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		// Ignore high-frequency dashboard polling and the log viewer itself.
		if r.URL.Path == "/api/devices" || r.URL.Path == "/api/adb/status" || r.URL.Path == "/api/logs" {
			return
		}
		level := "info"
		if status >= 500 {
			level = "error"
		} else if status >= 400 {
			level = "warn"
		}
		serial := r.URL.Query().Get("serial")
		detail := ""
		if serial != "" {
			detail = "，设备=" + serial
		}
		s.logs.Log(level, "http", "%s %s -> %d，耗时 %s%s", r.Method, r.URL.Path, status, time.Since(start).Round(time.Millisecond), detail)
	})
}

func (s *Server) Log(level, category, format string, args ...any) {
	if s != nil && s.logs != nil {
		s.logs.Log(level, category, format, args...)
	}
}

func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	streams := make([]*deviceStream, 0, len(s.sessions))
	for _, ds := range s.sessions {
		streams = append(streams, ds)
	}
	s.sessions = make(map[string]*deviceStream)
	s.mu.Unlock()
	for _, ds := range streams {
		ds.shutdown("服务正在关闭")
	}
	if s.logs != nil {
		return s.logs.Close()
	}
	return nil
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// deviceRouteIP accepts one IP address as a bookmark path segment, for example
// /192.168.31.182 or /2409%3A8a44%3A%3A1. The path never grants device access;
// authentication and ADB authorization are still checked independently.
func deviceRouteIP(path string) (string, bool) {
	segment := strings.TrimPrefix(path, "/")
	if segment == "" || strings.Contains(segment, "/") {
		return "", false
	}
	decoded, err := url.PathUnescape(segment)
	if err != nil {
		return "", false
	}
	decoded = strings.TrimSpace(decoded)
	decoded = strings.TrimPrefix(strings.TrimSuffix(decoded, "]"), "[")
	if addr, parseErr := netip.ParseAddr(decoded); parseErr == nil {
		return addr.String(), true
	}
	if ip := net.ParseIP(decoded); ip != nil {
		return ip.String(), true
	}
	if host, _, splitErr := net.SplitHostPort(decoded); splitErr == nil {
		host = strings.Trim(host, "[]")
		if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
			return addr.String(), true
		}
		if ip := net.ParseIP(host); ip != nil {
			return ip.String(), true
		}
	}
	return "", false
}

func (s *Server) serveWeb(w http.ResponseWriter, r *http.Request) {
	// Browser-side player code changes together with the Go protocol. Do not let
	// reverse proxies/mobile browsers keep an older embedded player or index.
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	if r.URL.Path != "/" && r.URL.Path != "/favicon.svg" && !strings.HasPrefix(r.URL.Path, "/assets/") {
		if _, ok := deviceRouteIP(r.URL.EscapedPath()); !ok {
			http.NotFound(w, r)
			return
		}
	}
	name := "web/index.html"
	if r.URL.Path == "/favicon.svg" {
		name = "web/favicon.svg"
	}
	if r.URL.Path == "/assets/app.js" {
		name = "web/app.js"
	}
	if r.URL.Path == "/assets/mse-player.js" {
		name = "web/mse-player.js"
	}
	if r.URL.Path == "/assets/privacy-screen.js" {
		name = "web/privacy-screen.js"
	}
	if r.URL.Path == "/assets/style.css" {
		name = "web/style.css"
	}
	data, err := webFS.ReadFile(name)
	if err != nil {
		http.Error(w, "web resources unavailable", 500)
		return
	}
	if name == "web/app.js" || name == "web/index.html" {
		// Inject one build version into both HTML cache keys and JS runtime checks.
		data = bytes.ReplaceAll(data, []byte("__GOMIRROR_VERSION__"), []byte(app.Info().Version))
	}
	if strings.HasSuffix(name, ".js") {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	} else if strings.HasSuffix(name, ".css") {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	} else if strings.HasSuffix(name, ".svg") {
		w.Header().Set("Content-Type", "image/svg+xml")
	} else {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	_, _ = w.Write(data)
}

func (s *Server) apiRouter() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("/api/adb/status", s.handleADBStatus)
	m.HandleFunc("/api/adb/start", s.handleADBStart)
	m.HandleFunc("/api/devices", s.handleDevices)
	m.HandleFunc("/api/connect", s.handleConnect)
	m.HandleFunc("/api/pair", s.handlePair)
	m.HandleFunc("/api/device", s.handleDevice)
	m.HandleFunc("/api/control", s.handleControl)
	m.HandleFunc("/api/screenshot", s.handleScreenshot)
	m.HandleFunc("/api/files", s.handleFiles)
	m.HandleFunc("/api/file/upload", s.handleUpload)
	m.HandleFunc("/api/apk/install", s.handleInstallAPK)
	m.HandleFunc("/api/file/download", s.handleDownload)
	m.HandleFunc("/api/apps", s.handleApps)
	m.HandleFunc("/api/app/launch", s.handleLaunchApp)
	m.HandleFunc("/api/shell", s.handleShell)
	m.HandleFunc("/api/logs", s.handleLogs)
	m.HandleFunc("/api/logs/clear", s.handleLogsClear)
	m.HandleFunc("/api/auth/change-token", s.handleChangeToken)
	m.HandleFunc("/api/recording/start", s.handleRecordingStart)
	m.HandleFunc("/api/recording/stop", s.handleRecordingStop)
	m.HandleFunc("/api/recording/status", s.handleRecordingStatus)
	m.HandleFunc("/api/recording/list", s.handleRecordingList)
	m.HandleFunc("/api/recording/download", s.handleRecordingDownload)
	m.HandleFunc("/api/recording/delete", s.handleRecordingDelete)
	m.HandleFunc("/api/scrcpy-server/info", s.handleScrcpyServerInfo)
	m.HandleFunc("/api/scrcpy-server/check", s.handleScrcpyServerCheck)
	m.HandleFunc("/api/scrcpy-server/update", s.handleScrcpyServerUpdate)
	m.HandleFunc("/api/scrcpy-server/upload", s.handleScrcpyServerUpload)
	m.HandleFunc("/api/scrcpy-server/rollback", s.handleScrcpyServerRollback)
	m.HandleFunc("/api/scrcpy-server/reset", s.handleScrcpyServerReset)
	return m
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeJSON(w, 401, map[string]any{"error": "未登录或登录已过期"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authorized(r *http.Request) bool {
	c, err := r.Cookie("gomirror_session")
	if err != nil {
		return false
	}
	s.authMu.Lock()
	defer s.authMu.Unlock()
	expires, ok := s.authSessions[c.Value]
	if !ok {
		return false
	}
	if time.Now().After(expires) {
		delete(s.authSessions, c.Value)
		if err := writeAuthSessions(filepath.Join(s.cfg.DataDir, "sessions.json"), s.authSessions); err != nil {
			s.logs.Log("warn", "auth", "清理过期登录会话失败：%v", err)
		}
		return false
	}
	return true
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		writeJSON(w, 400, map[string]any{"error": "请求格式错误"})
		return
	}
	// Clipboard/password managers occasionally append a newline or surrounding
	// spaces. The token itself is generated as hex or entered as plain text, so
	// trimming outer whitespace is safe and avoids confusing login failures.
	in.Token = strings.TrimSpace(in.Token)
	s.authMu.Lock()
	valid := verifyAuthToken(in.Token, s.tokenSalt, s.tokenHash)
	s.authMu.Unlock()
	if !valid {
		s.logs.Log("warn", "auth", "登录失败：访问令牌不匹配，来源 %s", clientAddress(r))
		writeJSON(w, 401, map[string]any{"error": "访问令牌不正确。请确认使用的是当前实例对应的令牌；如果刚替换程序、切换工作目录或忘记令牌，请使用同一个 -data 数据目录，并通过 -reset-token 重置。"})
		return
	}
	sid, err := s.createSession()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "无法创建登录会话"})
		return
	}
	s.setSessionCookie(w, r, sid)
	s.logs.Log("info", "auth", "登录成功，来源 %s", clientAddress(r))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, e := r.Cookie("gomirror_session"); e == nil {
		s.authMu.Lock()
		delete(s.authSessions, c.Value)
		err := writeAuthSessions(filepath.Join(s.cfg.DataDir, "sessions.json"), s.authSessions)
		s.authMu.Unlock()
		if err != nil {
			s.logs.Log("error", "auth", "退出登录后持久化会话撤销失败：%v", err)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: "gomirror_session", Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1, Expires: time.Unix(1, 0)})
	s.logs.Log("info", "auth", "用户退出登录，来源 %s", clientAddress(r))
	writeJSON(w, 200, map[string]any{"ok": true})
}
func (s *Server) handleAuth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"authenticated": s.authorized(r)})
}

func (s *Server) handleChangeToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		CurrentToken string `json:"currentToken"`
		NewToken     string `json:"newToken"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	in.CurrentToken = strings.TrimSpace(in.CurrentToken)
	in.NewToken = strings.TrimSpace(in.NewToken)
	if len(in.NewToken) < 6 || len(in.NewToken) > 256 {
		writeJSON(w, 400, map[string]any{"error": "新令牌长度必须为 6～256 个字符"})
		return
	}
	if in.CurrentToken == in.NewToken {
		writeJSON(w, 400, map[string]any{"error": "新令牌不能与当前令牌相同"})
		return
	}
	sid, err := newSessionID()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "生成新登录会话失败"})
		return
	}
	state, salt, hash, err := makeAuthState(in.NewToken)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "生成新令牌摘要失败"})
		return
	}
	s.authMu.Lock()
	if !verifyAuthToken(in.CurrentToken, s.tokenSalt, s.tokenHash) {
		s.authMu.Unlock()
		s.logs.Log("warn", "auth", "修改登录令牌失败：当前令牌验证不通过，来源 %s", clientAddress(r))
		writeJSON(w, 403, map[string]any{"error": "当前登录令牌不正确"})
		return
	}
	oldAuth := authFile{Version: 1, Algorithm: "pbkdf2-sha256", Iterations: tokenIterations, Salt: hex.EncodeToString(s.tokenSalt), Hash: hex.EncodeToString(s.tokenHash)}
	newSessions := map[string]time.Time{sid: time.Now().Add(authSessionLifetime)}
	if err = writeAuthFile(filepath.Join(s.cfg.DataDir, "auth.json"), state); err != nil {
		s.authMu.Unlock()
		s.logs.Log("error", "auth", "持久化新登录令牌失败：%v", err)
		writeJSON(w, 500, map[string]any{"error": "保存新令牌失败：" + err.Error()})
		return
	}
	if err = writeAuthSessions(filepath.Join(s.cfg.DataDir, "sessions.json"), newSessions); err != nil {
		_ = writeAuthFile(filepath.Join(s.cfg.DataDir, "auth.json"), oldAuth)
		s.authMu.Unlock()
		s.logs.Log("error", "auth", "持久化新登录会话失败：%v", err)
		writeJSON(w, 500, map[string]any{"error": "保存长期登录会话失败，令牌修改已回滚：" + err.Error()})
		return
	}
	s.tokenSalt, s.tokenHash = salt, hash
	s.authSessions = newSessions
	s.authMu.Unlock()
	s.setSessionCookie(w, r, sid)
	s.logs.Log("warn", "auth", "登录令牌已修改；其他浏览器会话已全部注销，来源 %s", clientAddress(r))
	writeJSON(w, 200, map[string]any{"ok": true, "message": "登录令牌修改成功，当前浏览器保持登录；其他浏览器需要使用新令牌重新登录"})
}

func (s *Server) createSession() (string, error) {
	sid, err := newSessionID()
	if err != nil {
		return "", err
	}
	s.authMu.Lock()
	s.authSessions[sid] = time.Now().Add(authSessionLifetime)
	if err := writeAuthSessions(filepath.Join(s.cfg.DataDir, "sessions.json"), s.authSessions); err != nil {
		delete(s.authSessions, sid)
		s.authMu.Unlock()
		return "", fmt.Errorf("保存长期登录会话失败：%w", err)
	}
	s.authMu.Unlock()
	return sid, nil
}

func newSessionID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, sid string) {
	secureCookie := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	expires := time.Now().Add(authSessionLifetime)
	http.SetCookie(w, &http.Cookie{
		Name: "gomirror_session", Value: sid, Path: "/", HttpOnly: true,
		Secure: secureCookie, SameSite: http.SameSiteLaxMode,
		MaxAge: int(authSessionLifetime.Seconds()), Expires: expires,
	})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	info := app.Info()

	// 获取当前实际选中的内嵌 scrcpy-server
	serverInfo, err := scrcpy.GetServerInfo(s.cfg.DataDir)

	scrcpyVersion := ""
	scrcpyPath := ""

	if err == nil && serverInfo != nil {
		scrcpyVersion = serverInfo.Version
		scrcpyPath = serverInfo.Path
	}

	// 保留原有构建信息，并增加 scrcpy-server 信息
	response := struct {
		app.BuildInfo
		ScrcpyVersion string `json:"scrcpyVersion"`
		ScrcpyPath    string `json:"scrcpyPath"`
	}{
		BuildInfo:     info,
		ScrcpyVersion: scrcpyVersion,
		ScrcpyPath:    scrcpyPath,
	}

	writeJSON(w, 200, response)
}

func (s *Server) handleADBStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	version, err := s.adb.Version()
	if err != nil {
		s.logs.Log("warn", "adb", "ADB 不可用（路径 %s）：%v", s.adb.Path, err)
		writeJSON(w, 200, map[string]any{"available": false, "adb": filepath.Base(s.adb.Path), "path": s.adb.Path,
			"error": err.Error(), "hint": "未找到可运行的 ADB。请安装 Android Platform Tools，将 adb 加入 PATH，或通过 -adb / ADB 环境变量指定 adb 可执行文件。"})
		return
	}
	writeJSON(w, 200, map[string]any{"available": true, "adb": filepath.Base(s.adb.Path), "path": s.adb.Path, "version": version})
}

func (s *Server) handleADBStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if err := s.adb.StartServer(); err != nil {
		s.logs.Log("error", "adb", "启动 ADB 服务失败：%v", err)
		writeJSON(w, 500, map[string]any{"error": "启动 ADB 服务失败：" + err.Error()})
		return
	}
	s.logs.Log("info", "adb", "ADB 服务已启动")
	writeJSON(w, 200, map[string]any{"ok": true, "message": "ADB 服务已启动，请重新扫描设备"})
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	ctx, cancel := contextWithTimeout(r, 8*time.Second)
	defer cancel()
	list, err := s.adb.Devices(ctx)
	if err != nil {
		s.logs.Log("error", "adb", "扫描设备失败：%v", err)
		writeJSON(w, 500, map[string]any{"error": err.Error(), "devices": []adb.Device{}})
		return
	}
	// Device metadata is cached for 20 seconds. Refresh cache misses with a
	// small worker pool so a dashboard with many phones stays responsive.
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i := range list {
		if list[i].State != "device" {
			continue
		}
		s.detailsMu.Lock()
		cached, ok := s.detailsCache[list[i].Serial]
		if ok && time.Since(cached.updatedAt) < 20*time.Second {
			list[i] = cached.device
			s.detailsMu.Unlock()
			continue
		}
		s.detailsMu.Unlock()
		i := i
		device := list[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			enriched := s.adb.Enrich(device)
			<-sem
			s.detailsMu.Lock()
			s.detailsCache[device.Serial] = deviceCacheEntry{device: enriched, updatedAt: time.Now()}
			s.detailsMu.Unlock()
			list[i] = enriched
		}()
	}
	wg.Wait()
	writeJSON(w, 200, map[string]any{"devices": list, "adb": filepath.Base(s.adb.Path)})
}
func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var in struct {
		Serial string `json:"serial"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if err := s.adb.Connect(in.Serial); err != nil {
		s.logs.Log("error", "adb", "连接设备 %s 失败：%v", in.Serial, err)
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	s.logs.Log("info", "adb", "已发起设备连接：%s", in.Serial)
	writeJSON(w, 200, map[string]any{"ok": true})
}
func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var in struct {
		Address string `json:"address"`
		Code    string `json:"code"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Address) == "" || strings.TrimSpace(in.Code) == "" {
		writeJSON(w, 400, map[string]any{"error": "请输入无线调试配对 IP:端口和配对码"})
		return
	}
	out, err := s.adb.Pair(strings.TrimSpace(in.Address), strings.TrimSpace(in.Code))
	if err != nil {
		s.logs.Log("error", "adb", "无线调试配对失败：%s：%v", in.Address, err)
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	s.logs.Log("info", "adb", "无线调试配对成功：%s", in.Address)
	writeJSON(w, 200, map[string]any{"ok": true, "output": strings.TrimSpace(string(out)), "message": "配对成功。请在手机无线调试页面查看“IP 地址和端口”（不是配对端口），然后回到上方输入该 IP:端口执行连接。"})
}

func (s *Server) handleDevice(w http.ResponseWriter, r *http.Request) {
	serial := r.URL.Query().Get("serial")
	if serial == "" {
		writeJSON(w, 400, map[string]any{"error": "缺少 serial"})
		return
	}
	list, err := s.adb.Devices(r.Context())
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	for _, d := range list {
		if d.Serial == serial {
			writeJSON(w, 200, s.adb.Enrich(d))
			return
		}
	}
	writeJSON(w, 404, map[string]any{"error": "设备未连接"})
}

func (s *Server) handleControl(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var in struct {
		Serial   string `json:"serial"`
		Action   string `json:"action"`
		X        int    `json:"x"`
		Y        int    `json:"y"`
		X2       int    `json:"x2"`
		Y2       int    `json:"y2"`
		Duration int    `json:"duration"`
		Text     string `json:"text"`
		Rotation int    `json:"rotation"`
		Enabled  bool   `json:"enabled"`
		Key      string `json:"key"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Serial == "" {
		writeJSON(w, 400, map[string]any{"error": "缺少设备序列号"})
		return
	}
	s.logs.Log("info", "control", "设备 %s 控制操作：%s", in.Serial, in.Action)
	var args []string
	switch in.Action {
	case "tap":
		args = []string{"shell", "input", "tap", strconv.Itoa(clamp(in.X, 0, 20000)), strconv.Itoa(clamp(in.Y, 0, 20000))}
	case "swipe":
		d := clamp(in.Duration, 80, 2000)
		args = []string{"shell", "input", "swipe", strconv.Itoa(clamp(in.X, 0, 20000)), strconv.Itoa(clamp(in.Y, 0, 20000)), strconv.Itoa(clamp(in.X2, 0, 20000)), strconv.Itoa(clamp(in.Y2, 0, 20000)), strconv.Itoa(d)}
	case "key":
		code, ok := keyCode(in.Key)
		if !ok {
			writeJSON(w, 400, map[string]any{"error": "不支持的按键"})
			return
		}
		args = []string{"shell", "input", "keyevent", code}
	case "text":
		if len(in.Text) > 2048 {
			writeJSON(w, 400, map[string]any{"error": "文本不能超过 2048 字节"})
			return
		}
		// input text accepts URL-style %xx escapes and %s for spaces.
		args = []string{"shell", "input", "text", encodeADBText(in.Text)}
	case "home":
		args = []string{"shell", "input", "keyevent", "KEYCODE_HOME"}
	case "back":
		args = []string{"shell", "input", "keyevent", "KEYCODE_BACK"}
	case "recent":
		args = []string{"shell", "input", "keyevent", "KEYCODE_APP_SWITCH"}
	case "power":
		args = []string{"shell", "input", "keyevent", "KEYCODE_POWER"}
	case "volume_up":
		args = []string{"shell", "input", "keyevent", "KEYCODE_VOLUME_UP"}
	case "volume_down":
		args = []string{"shell", "input", "keyevent", "KEYCODE_VOLUME_DOWN"}
	case "wake":
		args = []string{"shell", "input", "keyevent", "KEYCODE_WAKEUP"}
	case "sleep":
		args = []string{"shell", "input", "keyevent", "KEYCODE_SLEEP"}
	case "rotate":
		rot := ((in.Rotation % 4) + 4) % 4
		ctx, cancel := contextWithTimeout(r, 8*time.Second)
		defer cancel()
		_, e := s.adb.Run(ctx, in.Serial, "shell", "settings", "put", "system", "accelerometer_rotation", "0")
		if e == nil {
			_, e = s.adb.Run(ctx, in.Serial, "shell", "settings", "put", "system", "user_rotation", strconv.Itoa(rot))
		}
		if e != nil {
			writeJSON(w, 400, map[string]any{"error": e.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	case "show_touches":
		v := "0"
		if in.Enabled {
			v = "1"
		}
		args = []string{"shell", "settings", "put", "system", "show_touches", v}
	case "stay_awake":
		v := "false"
		if in.Enabled {
			v = "true"
		}
		args = []string{"shell", "svc", "power", "stayon", v}
	case "media_mute":
		args = []string{
			"shell", "cmd", "media_session",
			"volume", "--stream", "3", "--set", "0",
		}
	case "media_volume":
		args = []string{
			"shell", "cmd", "media_session",
			"volume", "--stream", "3", "--set", "10",
		}
	default:
		writeJSON(w, 400, map[string]any{"error": "未知操作"})
		return
	}
	ctx, cancel := contextWithTimeout(r, 12*time.Second)
	defer cancel()
	out, err := s.adb.Run(ctx, in.Serial, args...)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "output": strings.TrimSpace(string(out))})
}

func (s *Server) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	serial := r.URL.Query().Get("serial")
	if serial == "" {
		http.Error(w, "missing serial", 400)
		return
	}
	ctx, cancel := contextWithTimeout(r, 15*time.Second)
	defer cancel()
	cmd := s.adb.Command(ctx, serial, "exec-out", "screencap", "-p")
	out, err := cmd.Output()
	if err != nil {
		http.Error(w, "截图失败："+err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"screenshot-%s.png\"", safeFilename(serial)))
	_, _ = w.Write(out)
}

func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request) {
	serial := r.URL.Query().Get("serial")
	path := r.URL.Query().Get("path")
	if path == "" {
		path = "/sdcard"
	}
	if !validRemotePath(path) {
		writeJSON(w, 400, map[string]any{"error": "非法路径"})
		return
	}
	ctx, cancel := contextWithTimeout(r, 15*time.Second)
	defer cancel()
	out, err := s.adb.Run(ctx, serial, "shell", "ls", "-1A", path)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	entries := make([]map[string]any, 0)
	for _, name := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		name = strings.TrimSpace(name)
		if name == "" || name == "." || name == ".." {
			continue
		}
		full := strings.TrimRight(path, "/") + "/" + name
		typ := "file"
		if b, e := s.adb.Run(ctx, serial, "shell", "sh", "-c", "test -d "+shellQuote(full)+" && echo dir || echo file"); e == nil && strings.Contains(string(b), "dir") {
			typ = "dir"
		}
		entries = append(entries, map[string]any{"name": name, "type": typ, "path": full})
	}
	writeJSON(w, 200, map[string]any{"path": path, "parent": filepath.ToSlash(filepath.Dir(path)), "entries": entries})
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 512<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, 400, map[string]any{"error": "上传文件过大或格式错误：" + err.Error()})
		return
	}
	serial := r.FormValue("serial")
	remote := r.FormValue("path")
	if serial == "" {
		writeJSON(w, 400, map[string]any{"error": "缺少设备"})
		return
	}
	if remote == "" {
		remote = "/sdcard/Download"
	}
	if !validRemotePath(remote) {
		writeJSON(w, 400, map[string]any{"error": "非法目标路径"})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "未找到上传文件"})
		return
	}
	defer file.Close()
	name := filepath.Base(header.Filename)
	if name == "." || name == "/" || name == "" {
		writeJSON(w, 400, map[string]any{"error": "文件名非法"})
		return
	}
	local, cleanup, err := adb.CopyToTemp(file, filepath.Ext(name))
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	defer cleanup()
	dest := strings.TrimRight(remote, "/") + "/" + name
	if err = s.adb.Push(serial, local, dest); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "path": dest})
}

func (s *Server) handleInstallAPK(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 512<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, 400, map[string]any{"error": "APK 上传失败：" + err.Error()})
		return
	}
	serial := r.FormValue("serial")
	if serial == "" {
		writeJSON(w, 400, map[string]any{"error": "缺少设备序列号"})
		return
	}
	f, h, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "请选择 APK 文件"})
		return
	}
	defer f.Close()
	if !strings.EqualFold(filepath.Ext(h.Filename), ".apk") {
		writeJSON(w, 400, map[string]any{"error": "只支持 .apk 文件"})
		return
	}
	local, cleanup, err := adb.CopyToTemp(f, ".apk")
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	defer cleanup()
	if err = s.adb.Install(serial, local); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "APK 安装成功"})
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	serial := r.URL.Query().Get("serial")
	path := r.URL.Query().Get("path")
	if serial == "" || !validRemotePath(path) {
		http.Error(w, "invalid serial/path", 400)
		return
	}
	ctx, cancel := contextWithTimeout(r, 30*time.Minute)
	defer cancel()
	cmd := s.adb.Command(ctx, serial, "exec-out", "cat", path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, "无法启动文件下载："+err.Error(), 500)
		return
	}
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		http.Error(w, "无法启动文件下载："+err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", urlEscape(filepath.Base(path))))
	_, copyErr := io.Copy(w, stdout) // Stream to the browser; never buffer the whole file in RAM.
	if copyErr != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if waitErr := cmd.Wait(); waitErr != nil {
		log.Printf("文件下载失败 [%s:%s]: %v (copy=%v)", serial, path, waitErr, copyErr)
	} else if copyErr != nil {
		log.Printf("文件下载中断 [%s:%s]: %v", serial, path, copyErr)
	}
}

func (s *Server) handleApps(w http.ResponseWriter, r *http.Request) {
	serial := r.URL.Query().Get("serial")
	ctx, cancel := contextWithTimeout(r, 15*time.Second)
	defer cancel()
	out, err := s.adb.Run(ctx, serial, "shell", "pm", "list", "packages", "-3")
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	apps := make([]string, 0)
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(strings.TrimPrefix(l, "package:"))
		if l != "" {
			apps = append(apps, l)
		}
	}
	writeJSON(w, 200, map[string]any{"apps": apps})
}
func (s *Server) handleLaunchApp(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Serial  string `json:"serial"`
		Package string `json:"package"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Serial == "" || in.Package == "" || strings.ContainsAny(in.Package, " \t\r\n;&|`$") {
		writeJSON(w, 400, map[string]any{"error": "设备或包名无效"})
		return
	}
	ctx, cancel := contextWithTimeout(r, 15*time.Second)
	defer cancel()
	out, err := s.adb.Run(ctx, in.Serial, "shell", "monkey", "-p", in.Package, "1")
	if err != nil {
		s.logs.Log("error", "apps", "设备 %s 启动应用 %s 失败：%v", in.Serial, in.Package, err)
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	s.logs.Log("info", "apps", "设备 %s 启动应用：%s", in.Serial, in.Package)
	writeJSON(w, 200, map[string]any{"ok": true, "output": strings.TrimSpace(string(out))})
}
func (s *Server) handleShell(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var in struct {
		Serial  string `json:"serial"`
		Command string `json:"command"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Serial == "" || strings.TrimSpace(in.Command) == "" {
		writeJSON(w, 400, map[string]any{"error": "设备和命令不能为空"})
		return
	}
	if len(in.Command) > 8192 {
		writeJSON(w, 400, map[string]any{"error": "命令不能超过 8192 字节"})
		return
	}
	s.logs.Log("info", "shell", "设备 %s 执行 ADB Shell 命令（%d 字符）", in.Serial, len(in.Command))
	out, err := s.adb.Shell(in.Serial, in.Command, 30*time.Second)
	if err != nil {
		s.logs.Log("error", "shell", "设备 %s Shell 执行失败：%v", in.Serial, err)
		writeJSON(w, 400, map[string]any{"error": err.Error(), "output": string(out)})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "output": string(out)})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	writeJSON(w, 200, map[string]any{"entries": s.logs.Entries(after, limit)})
}

func (s *Server) handleLogsClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.logs.Clear(); err != nil {
		writeJSON(w, 500, map[string]any{"error": "清空日志失败：" + err.Error()})
		return
	}
	s.logs.Log("info", "system", "用户清空了运行日志")
	writeJSON(w, 200, map[string]any{"ok": true})
}

func clientAddress(r *http.Request) string {
	if forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]); forwarded != "" {
		return forwarded
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		if u, e := url.Parse(origin); e != nil || !strings.EqualFold(u.Host, r.Host) {
			http.Error(w, "origin not allowed", 403)
			return
		}
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || !strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		http.Error(w, "websocket upgrade required", 400)
		return
	}
	serial := strings.TrimSpace(r.URL.Query().Get("serial"))
	if serial == "" {
		http.Error(w, "missing serial", 400)
		return
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		http.Error(w, "missing websocket key", 400)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", 500)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
		_ = tcp.SetKeepAlive(true)
		_ = tcp.SetKeepAlivePeriod(30 * time.Second)
		_ = tcp.SetReadBuffer(256 << 10)
		_ = tcp.SetWriteBuffer(1 << 20)
	}
	accept := sha1.Sum([]byte(key + wsGUID))
	fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(accept[:]))
	if err = rw.Flush(); err != nil {
		return
	}

	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode != "webcodecs" && mode != "mse" {
		mode = "mse"
	}
	requestedProfile := normalizeStreamProfile(r.URL.Query().Get("profile"))
	localNetwork := isLANRequest(r)
	profile := resolveRequestedStreamProfile(requestedProfile, localNetwork)
	s.logs.Log("info", "stream", "收到设备 %s 的浏览器连接：来源=%s LAN=%t 解码=%s 请求画质=%s 实际画质=%s", serial, clientAddress(r), localNetwork, mode, requestedProfile, profile)
	if err = s.streamToWebSocket(r.Context(), conn, serial, mode, profile, requestedProfile, localNetwork); err != nil {
		s.logs.Log("error", "stream", "设备 %s 浏览器会话结束：%v", serial, err)
		msg, _ := json.Marshal(map[string]string{"type": "error", "error": err.Error()})
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_ = writeWSFrame(conn, 1, msg)
		_ = writeWSClose(conn, 1011, "stream failed; check gomirror logs")
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_ = writeWSClose(conn, 1000, "closed")
}

func (s *Server) streamToWebSocket(parent context.Context, ws net.Conn, serial, mode, profile, requestedProfile string, localNetwork bool) error {
	ds, created, err := s.getOrCreateDeviceStream(serial, mode, profile)
	if err != nil {
		return err
	}
	if created {
		if err := ds.startInitial(mode, profile, requestedProfile == "auto"); err != nil {
			ds.markReady(err)
			s.removeDeviceStream(ds)
			return fmt.Errorf("设备 %s scrcpy 会话初始化失败：%w", serial, err)
		}
		ds.markReady(nil)
	}
	select {
	case <-ds.ready:
	case <-parent.Done():
		if created {
			s.removeDeviceStream(ds)
			ds.shutdown("首个浏览器在共享会话建立期间断开")
		}
		return nil
	}
	if ds.startErr != nil {
		return ds.startErr
	}

	// If an auto-managed remote session started in smooth mode, a later LAN
	// viewer may upgrade it to quality mode. Manual device-wide choices are
	// respected, and WAN viewers never downgrade an existing shared session.
	if !created && requestedProfile == "auto" && localNetwork {
		ds.mu.Lock()
		shouldUpgrade := shouldPromoteAutoLANProfile(ds.profile, ds.automaticProfile, requestedProfile == "auto", localNetwork)
		ds.mu.Unlock()
		if shouldUpgrade {
			if err := ds.reconfigure("quality", true); err != nil {
				return fmt.Errorf("局域网自动提升画质失败：%w", err)
			}
		}
	}

	viewerCtx, viewerCancel := context.WithCancel(parent)
	viewer := &streamViewer{conn: ws, out: &wsOutput{conn: ws}, queue: make(chan streamPacket, streamViewerQueueSize), audioQueue: make(chan streamPacket, 64), ctx: viewerCtx, cancel: viewerCancel}
	viewerCount, activeProfile, err := ds.addViewer(viewer)
	if err != nil {
		viewerCancel()
		if created {
			s.removeDeviceStream(ds)
			ds.shutdown("首个浏览器无法加入共享视频队列")
		}
		return err
	}
	defer func() {
		ds.detachViewer(viewer)
		viewerCancel()
	}()

	if created {
		ds.server.logs.Log("info", "stream", "设备 %s 已启动共享 scrcpy 上游，会话画质=%s；首个浏览器已加入", serial, activeProfile)
	} else {
		ds.server.logs.Log("info", "stream", "设备 %s：新浏览器加入共享投屏，当前观看窗口=%d，当前画质=%s", serial, viewerCount, activeProfile)
	}
	info, _ := json.Marshal(map[string]any{
		"type": "session-info", "profile": activeProfile, "requestedProfile": requestedProfile,
		"viewers": viewerCount, "shared": !created, "automatic": requestedProfile == "auto",
	})
	_ = viewer.out.send(1, info)
	if !created && requestedProfile != "auto" && requestedProfile != activeProfile {
		active, _ := json.Marshal(map[string]any{"type": "profile-active", "profile": activeProfile, "message": "该设备正在被其他浏览器共享投屏，已沿用当前画质；切换画质会同步影响所有窗口。"})
		_ = viewer.out.send(1, active)
	}

	st := &stream{
		adb: s.adb, serial: serial, controller: ds.controller, logs: s.logs,
		shared: ds, viewer: viewer, localNetwork: localNetwork, dimensions: &ds.dimensions,
	}
	writeDone := make(chan error, 1)
	go func() { writeDone <- ds.writeViewer(viewer) }()
	readDone := make(chan error, 1)
	go func() { readDone <- readWSMessages(viewerCtx, ws, st, viewer.out) }()

	var result error
	select {
	case result = <-readDone:
	case result = <-writeDone:
	case <-parent.Done():
	case <-ds.ctx.Done():
		result = errors.New("设备共享投屏会话已结束")
	}
	viewerCancel()
	_ = ws.Close()
	select {
	case <-writeDone:
	case <-time.After(250 * time.Millisecond):
	}
	if parent.Err() != nil || (result != nil && (errors.Is(result, net.ErrClosed) || strings.Contains(strings.ToLower(result.Error()), "closed network connection"))) {
		return nil
	}
	return result
}

func (s *Server) getOrCreateDeviceStream(serial, mode, profile string) (*deviceStream, bool, error) {
	s.mu.Lock()
	if ds := s.sessions[serial]; ds != nil {
		s.mu.Unlock()
		select {
		case <-ds.ready:
			if ds.startErr != nil {
				return nil, false, ds.startErr
			}
			return ds, false, nil
		case <-ds.ctx.Done():
			return nil, false, errors.New("设备共享投屏正在关闭，请重新连接")
		case <-time.After(3 * time.Minute):
			return nil, false, errors.New("等待设备共享投屏启动超时")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	ds := &deviceStream{
		server: s, serial: serial, mode: mode, profile: profile,
		ctx: ctx, cancel: cancel, ready: make(chan struct{}), viewers: make(map[*streamViewer]struct{}),
	}
	s.sessions[serial] = ds
	s.mu.Unlock()
	return ds, true, nil
}

func (s *Server) removeDeviceStream(ds *deviceStream) {
	if ds == nil {
		return
	}
	s.mu.Lock()
	if s.sessions[ds.serial] == ds {
		delete(s.sessions, ds.serial)
	}
	s.mu.Unlock()
}

func isLANRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	peer := requestPeerIP(r)
	if peer == nil {
		return false
	}
	if peer.IsLoopback() || peer.IsPrivate() || peer.IsLinkLocalUnicast() {
		return true
	}
	// Compare against local interface prefixes as well. Some home networks use
	// globally routed IPv6 addresses, so IsPrivate() alone would misclassify LAN.
	interfaces, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range interfaces {
		_, network, err := net.ParseCIDR(addr.String())
		if err == nil && network.Contains(peer) {
			return true
		}
	}
	return false
}

func requestPeerIP(r *http.Request) net.IP {
	if r == nil {
		return nil
	}
	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = strings.Trim(r.RemoteAddr, "[]")
	}
	if host, _, ok := strings.Cut(remoteHost, "%"); ok {
		remoteHost = host
	}
	remoteIP := net.ParseIP(remoteHost)
	// Honor forwarded client addresses only when the immediate peer is a local
	// reverse proxy. A public peer cannot select its own LAN quality tier by
	// forging X-Forwarded-For.
	if remoteIP != nil && (remoteIP.IsLoopback() || remoteIP.IsPrivate() || remoteIP.IsLinkLocalUnicast()) {
		if forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]); forwarded != "" {
			forwarded = strings.Trim(forwarded, "[]")
			if host, _, ok := strings.Cut(forwarded, "%"); ok {
				forwarded = host
			}
			if ip := net.ParseIP(forwarded); ip != nil {
				return ip
			}
		}
	}
	return remoteIP
}

func minPositive(value, ceiling int) int {
	if value <= 0 || value > ceiling {
		return ceiling
	}
	return value
}

type streamProfile struct {
	name                                          string
	webCodecsSize, webCodecsFPS, webCodecsBitRate int
	mseSize, mseFPS, mseBitRate                   int
	iFrameInterval                                int
}

var streamProfiles = map[string]streamProfile{
	"low":      {name: "极限省流", webCodecsSize: 640, webCodecsFPS: 20, webCodecsBitRate: 900_000, mseSize: 640, mseFPS: 20, mseBitRate: 800_000, iFrameInterval: 1},
	"smooth":   {name: "流畅优先", webCodecsSize: 960, webCodecsFPS: 30, webCodecsBitRate: 1_800_000, mseSize: 800, mseFPS: 30, mseBitRate: 1_400_000, iFrameInterval: 1},
	"balanced": {name: "均衡", webCodecsSize: 1280, webCodecsFPS: 60, webCodecsBitRate: 6_000_000, mseSize: 1024, mseFPS: 30, mseBitRate: 3_500_000, iFrameInterval: 1},
	"quality":  {name: "画质优先", webCodecsSize: 1920, webCodecsFPS: 60, webCodecsBitRate: 10_000_000, mseSize: 1600, mseFPS: 45, mseBitRate: 7_000_000, iFrameInterval: 2},
}

func normalizeStreamProfile(profile string) string {
	profile = strings.ToLower(strings.TrimSpace(profile))
	if profile == "auto" {
		return "auto"
	}
	if _, ok := streamProfiles[profile]; !ok {
		return "balanced"
	}
	return profile
}

func resolveRequestedStreamProfile(requested string, localNetwork bool) string {
	requested = normalizeStreamProfile(requested)
	if requested != "auto" {
		return requested
	}
	if localNetwork {
		return "quality"
	}
	return "smooth"
}

// A LAN viewer may promote an automatically selected WAN stream to quality.
// Manual device-wide choices are respected, and WAN viewers never downgrade it.
func shouldPromoteAutoLANProfile(currentProfile string, currentAutomatic, requestedAutomatic, localNetwork bool) bool {
	return localNetwork && requestedAutomatic && currentAutomatic && currentProfile != "quality"
}

func applyStreamProfile(cfg scrcpy.Config, mode, profile string) scrcpy.Config {
	p := streamProfiles[normalizeStreamProfile(profile)]
	maxSize, maxFPS, bitRate := p.webCodecsSize, p.webCodecsFPS, p.webCodecsBitRate
	if mode == "mse" {
		maxSize, maxFPS, bitRate = p.mseSize, p.mseFPS, p.mseBitRate
	}
	cfg.MaxSize = minPositive(cfg.MaxSize, maxSize)
	cfg.MaxFPS = minPositive(cfg.MaxFPS, maxFPS)
	cfg.BitRate = minPositive(cfg.BitRate, bitRate)
	cfg.IFrameInterval = p.iFrameInterval
	return cfg
}

type stream struct {
	adb             adb.Client
	serial          string
	dimMu           sync.RWMutex
	width           int
	height          int
	dimensions      *streamDimensions
	controller      *scrcpy.Controller
	shared          *deviceStream
	viewer          *streamViewer
	localNetwork    bool
	logs            *opslog.Logger
	touchMoves      uint64 // owned by this browser WebSocket reader
	touchWrites     uint64
	touchSlowWrites uint64
	touchWriteTotal time.Duration
	touchWriteMax   time.Duration
	touchLastReport time.Time
}

func (st *stream) setScreenSize(width, height int) {
	if st.dimensions != nil {
		st.dimensions.Set(width, height)
		return
	}
	st.dimMu.Lock()
	st.width, st.height = width, height
	st.dimMu.Unlock()
}

func (st *stream) screenSize() (int, int) {
	if st.dimensions != nil {
		return st.dimensions.Get()
	}
	st.dimMu.RLock()
	defer st.dimMu.RUnlock()
	return st.width, st.height
}

func (st *stream) run(args ...string) error {
	_, err := st.adb.RunTimeout(st.serial, 8*time.Second, args...)
	return err
}

// Browser commands are translated into scrcpy's native binary control protocol.
type controlCommand struct {
	Type      string  `json:"type"`
	Action    string  `json:"action"`
	Seq       uint32  `json:"seq"`
	Key       string  `json:"key"`
	Text      string  `json:"text"`
	Level     string  `json:"level"`
	Profile   string  `json:"profile"`
	X         int     `json:"x"`
	Y         int     `json:"y"`
	Width     int     `json:"width"`
	Height    int     `json:"height"`
	HScroll   float64 `json:"hScroll"`
	VScroll   float64 `json:"vScroll"`
	On        bool    `json:"on"`
	MetaState int     `json:"metaState"`
	Repeat    uint32  `json:"repeat"`
	Paste     bool    `json:"paste"`
	Enabled   bool    `json:"enabled"`
}

type wsOutput struct {
	conn net.Conn
	mu   sync.Mutex
}

func (o *wsOutput) send(op byte, p []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return writeWSFrame(o.conn, op, p)
}

// sendVideo writes a WebSocket video envelope and the H.264 payload as two
// buffers. net.Buffers uses writev on TCP where available, avoiding a second
// full-frame allocation/copy in the hot video path.
func (o *wsOutput) sendAudio(pts uint64, payload []byte) error {
	var header [13]byte
	header[0] = 0x80 // binary envelope marker: audio packet
	binary.BigEndian.PutUint64(header[1:9], pts)
	binary.BigEndian.PutUint32(header[9:13], uint32(len(payload)))
	o.mu.Lock()
	defer o.mu.Unlock()
	return writeWSFramePartsTimeout(o.conn, 2, 2*time.Second, header[:], payload)
}

// sendAudioPCM sends server-decoded stereo 48 kHz signed 16-bit PCM.
func (o *wsOutput) sendAudioPCM(payload []byte) error {
	var header [13]byte
	header[0] = 0x81 // binary envelope marker: PCM audio packet
	binary.BigEndian.PutUint32(header[9:13], uint32(len(payload)))
	o.mu.Lock()
	defer o.mu.Unlock()
	return writeWSFramePartsTimeout(o.conn, 2, 2*time.Second, header[:], payload)
}

func (o *wsOutput) sendVideo(flags byte, pts uint64, payload []byte) error {
	var header [13]byte
	header[0] = flags
	binary.BigEndian.PutUint64(header[1:9], pts)
	binary.BigEndian.PutUint32(header[9:13], uint32(len(payload)))
	o.mu.Lock()
	defer o.mu.Unlock()
	return writeWSFramePartsTimeout(o.conn, 2, 4*time.Second, header[:], payload)
}

func readWSMessages(ctx context.Context, ws net.Conn, st *stream, out *wsOutput) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		// The server sends protocol Ping frames every 20 seconds. Keep a generous
		// timeout for suspended mobile tabs and slow IPv6 paths; a delayed page
		// timer must not tear down an otherwise healthy video session.
		_ = ws.SetReadDeadline(time.Now().Add(75 * time.Second))
		var h [2]byte
		if _, err := io.ReadFull(ws, h[:]); err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				return fmt.Errorf("75 秒内未收到浏览器 WebSocket 数据或 Pong，连接可能已休眠/中断：%w", err)
			}
			return fmt.Errorf("读取浏览器 WebSocket 帧失败：%w", err)
		}
		op := h[0] & 0x0f
		fin := h[0]&0x80 != 0
		masked := h[1]&0x80 != 0
		n := uint64(h[1] & 0x7f)
		if n == 126 {
			var x [2]byte
			if _, err := io.ReadFull(ws, x[:]); err != nil {
				return fmt.Errorf("读取 WebSocket 扩展长度失败：%w", err)
			}
			n = uint64(binary.BigEndian.Uint16(x[:]))
		} else if n == 127 {
			var x [8]byte
			if _, err := io.ReadFull(ws, x[:]); err != nil {
				return fmt.Errorf("读取 WebSocket 扩展长度失败：%w", err)
			}
			n = binary.BigEndian.Uint64(x[:])
		}
		if n > 1<<20 || !masked || !fin || h[0]&0x70 != 0 {
			return fmt.Errorf("收到不合法的 WebSocket 帧（opcode=%d，length=%d，masked=%t，fin=%t）", op, n, masked, fin)
		}
		if op >= 8 && n > 125 {
			return errors.New("WebSocket 控制帧长度超过 125 字节")
		}
		var mask [4]byte
		if _, err := io.ReadFull(ws, mask[:]); err != nil {
			return fmt.Errorf("读取 WebSocket mask 失败：%w", err)
		}
		p := make([]byte, int(n))
		if _, err := io.ReadFull(ws, p); err != nil {
			return fmt.Errorf("读取 WebSocket 消息体失败：%w", err)
		}
		for i := range p {
			p[i] ^= mask[i%4]
		}
		switch op {
		case 8: // close
			_ = out.send(8, p)
			return nil
		case 9: // ping
			if err := out.send(10, p); err != nil {
				return fmt.Errorf("回复 WebSocket Pong 失败：%w", err)
			}
			continue
		case 10: // pong
			continue
		case 1: // text
		default:
			continue
		}
		var cmd controlCommand
		if err := json.Unmarshal(p, &cmd); err != nil {
			if st.logs != nil {
				st.logs.Log("warn", "control", "忽略无法解析的浏览器 WebSocket 文本命令：%v（payload=%d bytes）", err, len(p))
			}
			continue
		}
		if cmd.Type == "ping" {
			continue
		}
		if cmd.Type == "audio-playback" {
			if st.shared != nil {
				st.shared.setViewerAudio(st.viewer, cmd.Enabled)
			}
			continue
		}
		if cmd.Type == "diag" {
			if st.logs != nil {
				level := strings.ToLower(cmd.Level)
				if level != "warn" && level != "error" {
					level = "info"
				}
				message := strings.TrimSpace(cmd.Text)
				if len(message) > 500 {
					message = message[:500]
				}
				if message != "" {
					st.logs.Log(level, "browser", "设备 %s：%s", st.serial, message)
				}
			}
			continue
		}
		if cmd.Type == "profile" {
			if st.shared == nil {
				continue
			}
			next := resolveRequestedStreamProfile(cmd.Profile, st.localNetwork)
			if err := st.shared.reconfigure(next, normalizeStreamProfile(cmd.Profile) == "auto"); err != nil {
				msg, _ := json.Marshal(map[string]any{"type": "error", "commandType": "profile", "error": err.Error()})
				_ = out.send(1, msg)
				continue
			}
			// reconfigure() broadcasts one profile-changed event to every
			// viewer after the shared upstream has restarted. Do not send a
			// duplicate event to all tabs here.
			continue
		}
		controlStarted := time.Now()
		if err := handleADBControl(ctx, st, &cmd); err != nil {
			if st.logs != nil {
				st.logs.Log("error", "control", "设备 %s 控制指令失败（%s/%s）：%v", st.serial, cmd.Type, cmd.Action, err)
			}
			msg, _ := json.Marshal(map[string]any{"type": "error", "seq": cmd.Seq, "commandType": cmd.Type, "action": cmd.Action, "error": err.Error()})
			if out.send(1, msg) != nil {
				return errors.New("向浏览器发送控制错误失败")
			}
			continue
		}
		controlDuration := time.Since(controlStarted)
		if cmd.Type == "touch" {
			st.touchWrites++
			st.touchWriteTotal += controlDuration
			if controlDuration > st.touchWriteMax {
				st.touchWriteMax = controlDuration
			}
			if controlDuration > 80*time.Millisecond {
				st.touchSlowWrites++
				if st.logs != nil {
					st.logs.Log("warn", "control", "设备 %s 触控写入偏慢：seq=%d action=%s 耗时=%s 坐标=(%d,%d)/%dx%d", st.serial, cmd.Seq, cmd.Action, controlDuration, cmd.X, cmd.Y, cmd.Width, cmd.Height)
				}
			}
		}
		// Acknowledgement means the command was parsed and written to the
		// scrcpy control socket. It cannot guarantee Android accepted the input,
		// but it cleanly separates browser/input-layer issues from device-side
		// injection failures.
		if cmd.Type == "touch" && cmd.Action == "move" {
			st.touchMoves++
			if st.touchLastReport.IsZero() || time.Since(st.touchLastReport) >= 5*time.Second {
				if st.logs != nil {
					avg := time.Duration(0)
					if st.touchWrites > 0 {
						avg = st.touchWriteTotal / time.Duration(st.touchWrites)
					}
					st.logs.Log("info", "control", "设备 %s 触控统计：总写入 %d 次、move %d 次、慢写入(>80ms) %d 次；平均写入 %s、最大 %s；最近 seq=%d", st.serial, st.touchWrites, st.touchMoves, st.touchSlowWrites, avg, st.touchWriteMax, cmd.Seq)
				}
				st.touchLastReport = time.Now()
				st.touchWrites, st.touchSlowWrites, st.touchWriteTotal, st.touchWriteMax = 0, 0, 0, 0
			}
		} else {
			msg, _ := json.Marshal(map[string]any{"type": "control-ack", "seq": cmd.Seq, "commandType": cmd.Type, "action": cmd.Action})
			if out.send(1, msg) != nil {
				return errors.New("向浏览器发送控制确认失败")
			}
		}
	}
}

// ADB control uses Android's public shell input interface. It is intentionally
// independent of video capture: no remote helper process is required.
func handleADBControl(ctx context.Context, st *stream, c *controlCommand) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if st.controller == nil {
		return errors.New("scrcpy 控制通道未就绪")
	}
	ctrl := st.controller
	adbRun := func(args ...string) error { _, err := st.adb.RunTimeout(st.serial, 6*time.Second, args...); return err }
	key := func(code uint32) error {
		if err := ctrl.Key(0, code, uint32(c.MetaState)); err != nil {
			return err
		}
		return ctrl.Key(1, code, uint32(c.MetaState))
	}
	switch c.Type {
	case "touch":
		if st.shared != nil && st.viewer != nil {
			switch c.Action {
			case "down":
				if err := st.shared.acquireTouch(st.viewer); err != nil {
					return err
				}
			case "move", "up", "cancel":
				if !st.shared.ownsTouch(st.viewer) {
					return errors.New("当前浏览器没有触控操作权；可能另一个浏览器正在操作手机")
				}
			}
		}
		screenW, screenH := st.screenSize()
		if screenW <= 0 || screenH <= 0 {
			if st.shared != nil && st.viewer != nil && c.Action == "down" {
				st.shared.releaseTouch(st.viewer)
			}
			return errors.New("手机视频尺寸尚未就绪，请等待画面出现后再操作")
		}
		vw, vh := c.Width, c.Height
		if vw <= 0 {
			vw = screenW
		}
		if vh <= 0 {
			vh = screenH
		}
		x := clamp(c.X*screenW/max(1, vw), 0, screenW-1)
		y := clamp(c.Y*screenH/max(1, vh), 0, screenH-1)
		action := byte(2)
		switch c.Action {
		case "down":
			action = 0
		case "up":
			action = 1
		case "move":
			action = 2
		case "cancel":
			action = 3
		default:
			return errors.New("未知触摸动作")
		}
		if err := ctrl.Touch(action, x, y, screenW, screenH); err != nil {
			if st.shared != nil && st.viewer != nil && action == 0 {
				st.shared.releaseTouch(st.viewer)
			}
			return err
		}
		if st.shared != nil && st.viewer != nil && (action == 1 || action == 3) {
			st.shared.finishTouch(st.viewer)
		}
		if st.logs != nil && action != 2 {
			st.logs.Log("info", "control", "触控消息已写入 scrcpy 控制通道：seq=%d action=%s，浏览器坐标=(%d,%d)/%dx%d，手机坐标=(%d,%d)/%dx%d，pointerId=-2（generic finger）", c.Seq, c.Action, c.X, c.Y, vw, vh, x, y, screenW, screenH)
		}
		return nil
	case "key":
		code, ok := androidKeyCode(c.Key)
		if !ok {
			return fmt.Errorf("不支持的按键：%s", c.Key)
		}
		action := byte(0)
		if c.Action == "up" {
			action = 1
		}
		return ctrl.KeyRepeat(action, code, c.Repeat, uint32(c.MetaState))
	case "text":
		if len(c.Text) > 2048 {
			return errors.New("文本不能超过 2048 字节")
		}
		return ctrl.Text(c.Text)
	case "button":
		code, ok := mapButtonCode(c.Action)
		if !ok {
			return fmt.Errorf("未知快捷操作：%s", c.Action)
		}
		return key(code)
	case "panel":
		switch c.Action {
		case "notification":
			return ctrl.Empty(5)
		case "settings":
			return ctrl.Empty(6)
		case "collapse":
			return ctrl.Empty(7)
		case "rotate":
			return ctrl.Empty(11)
		default:
			return errors.New("未知面板操作")
		}
	case "display-power":
		return ctrl.DisplayPower(c.On)
	case "clipboard-get":
		return ctrl.GetClipboard(0)
	case "clipboard-set":
		return ctrl.SetClipboard(uint64(time.Now().UnixNano()), c.Text, c.Paste)
	case "scroll":
		screenW, screenH := st.screenSize()
		if screenW <= 0 || screenH <= 0 {
			return errors.New("手机视频尺寸尚未就绪")
		}
		vw, vh := c.Width, c.Height
		if vw <= 0 {
			vw = screenW
		}
		if vh <= 0 {
			vh = screenH
		}
		x := clamp(c.X*screenW/max(1, vw), 0, screenW-1)
		y := clamp(c.Y*screenH/max(1, vh), 0, screenH-1)
		return ctrl.Scroll(x, y, screenW, screenH, c.HScroll, c.VScroll)
	case "show_touches":
		v := "0"
		if c.On {
			v = "1"
		}
		return adbRun("shell", "settings", "put", "system", "show_touches", v)
	case "stay_awake":
		v := "false"
		if c.On {
			v = "true"
		}
		return adbRun("shell", "svc", "power", "stayon", v)
	default:
		return fmt.Errorf("不支持的控制消息：%s", c.Type)
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func writeFull(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}

func putPosition(b []byte, x, y, w, h int) {
	binary.BigEndian.PutUint32(b[0:4], uint32(int32(x)))
	binary.BigEndian.PutUint32(b[4:8], uint32(int32(y)))
	binary.BigEndian.PutUint16(b[8:10], uint16(clamp(w, 1, 65535)))
	binary.BigEndian.PutUint16(b[10:12], uint16(clamp(h, 1, 65535)))
}
func clampFloat(v, min, max float64) float64 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}
func androidKeyCode(k string) (uint32, bool) {
	m := map[string]uint32{
		"Enter": 66, "Backspace": 67, "Escape": 4, "Tab": 61, " ": 62,
		"ArrowUp": 19, "ArrowDown": 20, "ArrowLeft": 21, "ArrowRight": 22,
		"Home": 3, "End": 123, "PageUp": 92, "PageDown": 93, "Delete": 112,
		"Shift": 59, "Control": 113, "Alt": 57, "Meta": 117, "CapsLock": 115, "Insert": 124, "ContextMenu": 82, "PrintScreen": 120, "Pause": 121, "NumLock": 143, "ScrollLock": 116, "Back": 4,
		"!": 8, "$": 11, "%": 12, "^": 13, "&": 14, "(": 16, ")": 7, "_": 69, "{": 71, "}": 72, "|": 73, ":": 74, "\"": 75, "<": 55, ">": 56, "?": 76, "~": 68,
		"Power": 26, "VolumeUp": 24, "VolumeDown": 25,
		",": 55, ".": 56, "-": 69, "=": 70, "[": 71, "]": 72,
		"\\": 73, ";": 74, "'": 75, "/": 76, "@": 77, "+": 81,
		"*": 17, "#": 18, "`": 68,
	}
	if len(k) >= 2 && k[0] == 'F' {
		if n, err := strconv.Atoi(k[1:]); err == nil && n >= 1 && n <= 12 {
			return uint32(130 + n), true
		}
	}
	if v, ok := m[k]; ok {
		return v, true
	}
	if len(k) == 1 {
		ch := k[0]
		if ch >= 'a' && ch <= 'z' {
			return uint32(ch-'a') + 29, true
		}
		if ch >= 'A' && ch <= 'Z' {
			return uint32(ch-'A') + 29, true
		}
		if ch >= '0' && ch <= '9' {
			return uint32(ch-'0') + 7, true
		}
	}
	return 0, false
}
func mapButtonCode(action string) (uint32, bool) {
	m := map[string]uint32{"home": 3, "back": 4, "recent": 187, "power": 26, "volume_up": 24, "volume_down": 25, "wake": 224, "sleep": 223}
	v, ok := m[action]
	return v, ok
}

func writeWSFrame(c net.Conn, op byte, p []byte) error {
	return writeWSFrameParts(c, op, p)
}

func writeWSFrameParts(c net.Conn, op byte, parts ...[]byte) error {
	return writeWSFramePartsTimeout(c, op, 8*time.Second, parts...)
}

func writeWSFramePartsTimeout(c net.Conn, op byte, timeout time.Duration, parts ...[]byte) error {
	_ = c.SetWriteDeadline(time.Now().Add(timeout))
	var total uint64
	for _, part := range parts {
		total += uint64(len(part))
	}
	var h [10]byte
	h[0] = 0x80 | op
	n := 0
	if total < 126 {
		h[1] = byte(total)
		n = 2
	} else if total <= 65535 {
		h[1] = 126
		binary.BigEndian.PutUint16(h[2:4], uint16(total))
		n = 4
	} else {
		h[1] = 127
		binary.BigEndian.PutUint64(h[2:10], total)
		n = 10
	}
	buffers := make(net.Buffers, 0, len(parts)+1)
	buffers = append(buffers, h[:n])
	buffers = append(buffers, parts...)
	_, err := buffers.WriteTo(c)
	return err
}
func writeWSClose(c net.Conn, code uint16, reason string) error {
	p := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(p, code)
	copy(p[2:], reason)
	if len(p) > 125 {
		p = p[:125]
	}
	return writeWSFrame(c, 8, p)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	defer r.Body.Close()
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		writeJSON(w, 400, map[string]any{"error": "JSON 格式错误：" + err.Error()})
		return false
	}
	return true
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func contextWithTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return context.WithCancel(r.Context())
	}
	return context.WithTimeout(r.Context(), d)
}
func clamp(v, min, max int) int {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}
func validRemotePath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.ContainsRune(p, 0) && !strings.Contains(p, "\n") && !strings.Contains(p, "\r") && !strings.Contains(p, ";") && !strings.Contains(p, "&") && !strings.Contains(p, "|") && !strings.Contains(p, "`")
}
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func safeFilename(s string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", ":", "_")
	return r.Replace(s)
}
func urlEscape(s string) string { return url.PathEscape(s) }
func encodeADBText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == ' ' {
			b.WriteString("%s")
			continue
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("-_.@", r) {
			b.WriteRune(r)
			continue
		}
		for _, x := range []byte(string(r)) {
			fmt.Fprintf(&b, "%%%02X", x)
		}
	}
	return b.String()
}
func keyCode(k string) (string, bool) {
	m := map[string]string{"Enter": "KEYCODE_ENTER", "Backspace": "KEYCODE_DEL", "Escape": "KEYCODE_BACK", "Tab": "KEYCODE_TAB", " ": "KEYCODE_SPACE", "ArrowUp": "KEYCODE_DPAD_UP", "ArrowDown": "KEYCODE_DPAD_DOWN", "ArrowLeft": "KEYCODE_DPAD_LEFT", "ArrowRight": "KEYCODE_DPAD_RIGHT", "Home": "KEYCODE_HOME", "End": "KEYCODE_MOVE_END", "PageUp": "KEYCODE_PAGE_UP", "PageDown": "KEYCODE_PAGE_DOWN", "Delete": "KEYCODE_FORWARD_DEL"}
	if v, ok := m[k]; ok {
		return v, true
	}
	if len(k) == 1 {
		r := k[0]
		if r >= 'a' && r <= 'z' {
			return strconv.Itoa(int(r-'a') + 29), true
		}
		if r >= 'A' && r <= 'Z' {
			return strconv.Itoa(int(r-'A') + 29), true
		}
		if r >= '0' && r <= '9' {
			return strconv.Itoa(int(r-'0') + 7), true
		}
	}
	return "", false
}
