package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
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
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gomirror/internal/adb"
	"gomirror/internal/app"
	"gomirror/internal/scrcpy"
	h264stream "gomirror/internal/stream"
)

//go:embed web/*
var webFS embed.FS

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

type Config struct {
	Listen  string
	ADBPath string
	DataDir string
	Token   string
	MaxSize int
	MaxFPS  int
	BitRate int
}

type Server struct {
	cfg          Config
	adb          adb.Client
	token        string
	mu           sync.Mutex
	sessions     map[string]bool
	authMu       sync.Mutex
	authSessions map[string]time.Time
	detailsMu    sync.Mutex
	detailsCache map[string]deviceCacheEntry
}

type deviceCacheEntry struct {
	device    adb.Device
	updatedAt time.Time
}

func New(cfg Config) (*Server, string, error) {
	if cfg.Listen == "" {
		cfg.Listen = "0.0.0.0:17890"
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "data"
	}
	if cfg.MaxSize <= 0 {
		cfg.MaxSize = 1280
	}
	if cfg.MaxFPS <= 0 {
		cfg.MaxFPS = 30
	}
	if cfg.BitRate <= 0 {
		cfg.BitRate = 4_000_000
	}
	if err := os.MkdirAll(cfg.DataDir, 0755); err != nil {
		return nil, "", err
	}
	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return nil, "", err
		}
		token = hex.EncodeToString(b)
	}
	s := &Server{cfg: cfg, adb: adb.Client{Path: adb.FindADB(cfg.ADBPath)}, token: token, sessions: map[string]bool{}, authSessions: map[string]time.Time{}, detailsCache: map[string]deviceCacheEntry{}}
	return s, token, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/login", s.handleLogin)
	mux.HandleFunc("/api/logout", s.handleLogout)
	mux.HandleFunc("/api/auth", s.handleAuth)
	mux.HandleFunc("/api/version", s.handleVersion)
	mux.Handle("/api/", s.auth(s.apiRouter()))
	mux.HandleFunc("/ws/stream", s.handleWS)
	mux.HandleFunc("/", s.serveWeb)
	return securityHeaders(mux)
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

func (s *Server) serveWeb(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && !strings.HasPrefix(r.URL.Path, "/assets/") {
		http.NotFound(w, r)
		return
	}
	name := "web/index.html"
	if r.URL.Path == "/assets/app.js" {
		name = "web/app.js"
	}
	if r.URL.Path == "/assets/style.css" {
		name = "web/style.css"
	}
	data, err := webFS.ReadFile(name)
	if err != nil {
		http.Error(w, "web resources unavailable", 500)
		return
	}
	if strings.HasSuffix(name, ".js") {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	} else if strings.HasSuffix(name, ".css") {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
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
	if len(in.Token) != len(s.token) || subtle.ConstantTimeCompare([]byte(in.Token), []byte(s.token)) != 1 {
		writeJSON(w, 401, map[string]any{"error": "访问令牌不正确"})
		return
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		writeJSON(w, 500, map[string]any{"error": "无法创建登录会话"})
		return
	}
	sid := hex.EncodeToString(b)
	s.authMu.Lock()
	s.authSessions[sid] = time.Now().Add(24 * time.Hour)
	s.authMu.Unlock()
	secureCookie := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{Name: "gomirror_session", Value: sid, Path: "/", HttpOnly: true, Secure: secureCookie, SameSite: http.SameSiteStrictMode, MaxAge: 86400})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, e := r.Cookie("gomirror_session"); e == nil {
		s.authMu.Lock()
		delete(s.authSessions, c.Value)
		s.authMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "gomirror_session", Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	writeJSON(w, 200, map[string]any{"ok": true})
}
func (s *Server) handleAuth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"authenticated": s.authorized(r)})
}
func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, app.Info()) }

func (s *Server) handleADBStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	version, err := s.adb.Version()
	if err != nil {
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
		writeJSON(w, 500, map[string]any{"error": "启动 ADB 服务失败：" + err.Error()})
		return
	}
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
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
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
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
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
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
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
	out, err := s.adb.Shell(in.Serial, in.Command, 30*time.Second)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error(), "output": string(out)})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "output": string(out)})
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
	serial := r.URL.Query().Get("serial")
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
		_ = tcp.SetWriteBuffer(128 << 10)
	}
	accept := sha1.Sum([]byte(key + wsGUID))
	fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(accept[:]))
	if err = rw.Flush(); err != nil {
		return
	}
	if err = s.streamToWebSocket(r.Context(), conn, serial); err != nil {
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_ = writeWSClose(conn, 1011, err.Error())
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_ = writeWSClose(conn, 1000, "closed")
}

func (s *Server) streamToWebSocket(parent context.Context, ws net.Conn, serial string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	s.mu.Lock()
	if s.sessions[serial] {
		s.mu.Unlock()
		return errors.New("该设备已经在另一个浏览器窗口投屏，请先关闭已有投屏")
	}
	s.sessions[serial] = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.sessions, serial); s.mu.Unlock() }()

	width, height, _, _ := s.screenDimensions(serial)
	session, err := scrcpy.Start(ctx, scrcpy.Config{
		ADBPath: s.adb.Path, Serial: serial, DataDir: s.cfg.DataDir,
		MaxSize: s.cfg.MaxSize, MaxFPS: s.cfg.MaxFPS, BitRate: s.cfg.BitRate,
	})
	if err != nil {
		return err
	}
	defer session.Close()
	// Canceling the browser's WebSocket read loop must also interrupt a blocked
	// video read immediately, even on a static screen or slow encoder.
	go func() {
		<-ctx.Done()
		if session.Video != nil {
			_ = session.Video.Close()
		}
		if session.Control != nil {
			_ = session.Control.Close()
		}
	}()

	st := &stream{adb: s.adb, serial: serial, width: width, height: height, session: session,
		controller: &scrcpy.Controller{Conn: session.Control}}
	out := &wsOutput{conn: ws}
	go func() { readWSMessages(ctx, ws, st, out); cancel() }()
	go func() {
		_ = session.ReadDeviceMessages(ctx,
			func(value string) {
				p, _ := json.Marshal(map[string]string{"type": "clipboard", "text": value})
				_ = out.send(1, p)
			},
			func(seq uint64) {
				p, _ := json.Marshal(map[string]any{"type": "clipboard-ack", "sequence": seq})
				_ = out.send(1, p)
			},
		)
	}()
	return h264stream.PumpScrcpy(ctx, session.Video, h264SocketSink{out: out})
}

type stream struct {
	adb        adb.Client
	serial     string
	width      int
	height     int
	session    *scrcpy.Session
	controller *scrcpy.Controller
}

func (st *stream) run(args ...string) error {
	_, err := st.adb.RunTimeout(st.serial, 8*time.Second, args...)
	return err
}

func (s *Server) screenDimensions(serial string) (screenW, screenH, videoW, videoH int) {
	out, err := s.adb.RunTimeout(serial, 5*time.Second, "shell", "wm", "size")
	if err != nil {
		return 0, 0, 0, 0
	}
	re := regexp.MustCompile(`(?i)(?:Physical|Override) size:\s*(\d+)x(\d+)`)
	matches := re.FindAllStringSubmatch(string(out), -1)
	if len(matches) == 0 {
		return 0, 0, 0, 0
	}
	last := matches[len(matches)-1]
	screenW, _ = strconv.Atoi(last[1])
	screenH, _ = strconv.Atoi(last[2])
	videoW, videoH = screenW, screenH
	if s.cfg.MaxSize > 0 && max(videoW, videoH) > s.cfg.MaxSize {
		scale := float64(s.cfg.MaxSize) / float64(max(videoW, videoH))
		videoW = max(2, int(float64(videoW)*scale)&^1)
		videoH = max(2, int(float64(videoH)*scale)&^1)
	}
	return
}

type h264SocketSink struct{ out *wsOutput }

func (s h264SocketSink) Session(width, height int) error {
	var meta [8]byte
	binary.BigEndian.PutUint32(meta[0:4], uint32(width))
	binary.BigEndian.PutUint32(meta[4:8], uint32(height))
	return s.out.sendVideo(4, 0, meta[:])
}

func (s h264SocketSink) Config(payload []byte) error {
	return s.out.sendVideo(1, 0, payload)
}
func (s h264SocketSink) Frame(payload []byte, key bool, pts int64) error {
	flags := byte(0)
	if key {
		flags = 2
	}
	return s.out.sendVideo(flags, uint64(pts), payload)
}

// Browser commands are translated into scrcpy's native binary control protocol.
type controlCommand struct {
	Type      string  `json:"type"`
	Action    string  `json:"action"`
	Key       string  `json:"key"`
	Text      string  `json:"text"`
	X         int     `json:"x"`
	Y         int     `json:"y"`
	Width     int     `json:"width"`
	Height    int     `json:"height"`
	HScroll   float64 `json:"hScroll"`
	VScroll   float64 `json:"vScroll"`
	On        bool    `json:"on"`
	MetaState int     `json:"metaState"`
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
func (o *wsOutput) sendVideo(flags byte, pts uint64, payload []byte) error {
	var header [13]byte
	header[0] = flags
	binary.BigEndian.PutUint64(header[1:9], pts)
	binary.BigEndian.PutUint32(header[9:13], uint32(len(payload)))
	o.mu.Lock()
	defer o.mu.Unlock()
	return writeWSFrameParts(o.conn, 2, header[:], payload)
}

func readWSMessages(ctx context.Context, ws net.Conn, st *stream, out *wsOutput) {
	for {
		_ = ws.SetReadDeadline(time.Now().Add(45 * time.Second))
		var h [2]byte
		if _, err := io.ReadFull(ws, h[:]); err != nil {
			return
		}
		op := h[0] & 0x0f
		fin := h[0]&0x80 != 0
		masked := h[1]&0x80 != 0
		n := uint64(h[1] & 0x7f)
		if n == 126 {
			var x [2]byte
			if _, err := io.ReadFull(ws, x[:]); err != nil {
				return
			}
			n = uint64(binary.BigEndian.Uint16(x[:]))
		} else if n == 127 {
			var x [8]byte
			if _, err := io.ReadFull(ws, x[:]); err != nil {
				return
			}
			n = binary.BigEndian.Uint64(x[:])
		}
		if n > 1<<20 || !masked || !fin {
			return
		}
		var mask [4]byte
		if _, err := io.ReadFull(ws, mask[:]); err != nil {
			return
		}
		p := make([]byte, int(n))
		if _, err := io.ReadFull(ws, p); err != nil {
			return
		}
		for i := range p {
			p[i] ^= mask[i%4]
		}
		if op == 8 {
			return
		}
		if op == 9 {
			_ = out.send(10, p)
			continue
		}
		if op != 1 {
			continue
		}
		var cmd controlCommand
		if json.Unmarshal(p, &cmd) != nil {
			continue
		}
		if cmd.Type == "ping" {
			continue
		}
		if err := handleADBControl(ctx, st, &cmd); err != nil {
			msg, _ := json.Marshal(map[string]string{"type": "error", "error": err.Error()})
			if out.send(1, msg) != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		default:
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
		if st.width <= 0 || st.height <= 0 {
			return errors.New("手机屏幕尺寸尚未就绪")
		}
		vw, vh := c.Width, c.Height
		if vw <= 0 {
			vw = st.width
		}
		if vh <= 0 {
			vh = st.height
		}
		x := clamp(c.X*st.width/max(1, vw), 0, st.width-1)
		y := clamp(c.Y*st.height/max(1, vh), 0, st.height-1)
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
		return ctrl.Touch(action, x, y, st.width, st.height)
	case "key":
		code, ok := androidKeyCode(c.Key)
		if !ok {
			return fmt.Errorf("不支持的按键：%s", c.Key)
		}
		action := byte(0)
		if c.Action == "up" {
			action = 1
		}
		return ctrl.Key(action, code, uint32(c.MetaState))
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
		return ctrl.SetClipboard(uint64(time.Now().UnixNano()), c.Text, true)
	case "scroll":
		if st.width <= 0 || st.height <= 0 {
			return errors.New("手机屏幕尺寸尚未就绪")
		}
		vw, vh := c.Width, c.Height
		if vw <= 0 {
			vw = st.width
		}
		if vh <= 0 {
			vh = st.height
		}
		x := clamp(c.X*st.width/max(1, vw), 0, st.width-1)
		y := clamp(c.Y*st.height/max(1, vh), 0, st.height-1)
		return ctrl.Scroll(x, y, st.width, st.height, c.HScroll, c.VScroll)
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
		"Shift": 59, "Control": 113, "Alt": 57, "Meta": 117, "Back": 4,
		"Power": 26, "VolumeUp": 24, "VolumeDown": 25,
		",": 55, ".": 56, "-": 69, "=": 70, "[": 71, "]": 72,
		"\\": 73, ";": 74, "'": 75, "/": 76, "@": 77, "+": 81,
		"*": 17, "#": 18, "`": 68,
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
	_ = c.SetWriteDeadline(time.Now().Add(8 * time.Second))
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
