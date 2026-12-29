package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"gomonitor/internal/app"
	"gomonitor/internal/model"
	"gomonitor/internal/monitor"
	"gomonitor/internal/notify"
	"gomonitor/internal/store"
)

//go:embed static/*
var assets embed.FS

type Server struct {
	store           *store.Store
	engine          *monitor.Engine
	dispatcher      *notify.Dispatcher
	user            string
	password        string
	authMu          sync.RWMutex
	sessionKey      []byte
	sessions        map[string]bool
	sessionsPath    string
	credentialsPath string
	passwordFromEnv bool
}

func New(s *store.Store, e *monitor.Engine, d *notify.Dispatcher, dataDir string) (*Server, error) {
	u, p, generated, err := loadCredentials(dataDir)
	if err != nil {
		return nil, err
	}
	if generated {
		log.Printf("[auth] 首次启动管理员账号：%s，初始密码：123456；请登录后尽快修改。凭据文件：%s", u, filepath.Join(dataDir, "admin-credentials.txt"))
	}
	key, err := loadSessionKey(dataDir)
	if err != nil {
		return nil, fmt.Errorf("初始化登录密钥失败：%w", err)
	}
	sessionsPath := filepath.Join(dataDir, "sessions.json")
	sessions, err := loadSessions(sessionsPath)
	if err != nil {
		return nil, fmt.Errorf("读取持久登录会话失败：%w", err)
	}
	return &Server{
		store: s, engine: e, dispatcher: d, user: u, password: p,
		sessionKey: key, sessions: sessions, sessionsPath: sessionsPath,
		credentialsPath: filepath.Join(dataDir, "admin-credentials.txt"),
		passwordFromEnv: os.Getenv("ADMIN_PASSWORD") != "",
	}, nil
}

func loadCredentials(dataDir string) (string, string, bool, error) {
	user := strings.TrimSpace(os.Getenv("ADMIN_USER"))
	pass := os.Getenv("ADMIN_PASSWORD")
	if user != "" && pass != "" {
		return user, pass, false, nil
	}
	path := filepath.Join(dataDir, "admin-credentials.txt")
	if b, err := os.ReadFile(path); err == nil {
		parts := strings.SplitN(strings.TrimSpace(string(b)), "\n", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			return parts[0], parts[1], false, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", false, err
	}
	if user == "" {
		user = "admin"
	}
	if pass == "" {
		pass = "123456"
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return "", "", false, err
	}
	if err := os.WriteFile(path, []byte(user+"\n"+pass+"\n"), 0600); err != nil {
		return "", "", false, err
	}
	return user, pass, true, nil
}

func loadSessionKey(dataDir string) ([]byte, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "session.key")
	if b, err := os.ReadFile(path); err == nil {
		if len(b) < 32 {
			return nil, fmt.Errorf("%s 长度不足 32 字节", path)
		}
		return b, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, key, 0600); err != nil {
		return nil, err
	}
	return key, nil
}

func loadSessions(path string) (map[string]bool, error) {
	sessions := map[string]bool{}
	b, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(b, &sessions); err != nil {
			return nil, err
		}
		if sessions == nil {
			sessions = map[string]bool{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return sessions, nil
}

func (s *Server) saveSessionsLocked() error {
	b, err := json.Marshal(s.sessions)
	if err != nil {
		return err
	}
	return os.WriteFile(s.sessionsPath, b, 0600)
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.requireAuth(s.dashboard))
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("GET /assets/{name}", s.asset)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/change-password", s.changePassword)
	mux.HandleFunc("POST /api/logout", s.requireAuth(s.logout))
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /status/{slug}", s.publicPage)
	mux.HandleFunc("GET /status/{slug}/", s.publicPage)
	mux.HandleFunc("GET /api/status-page/heartbeat/{slug}", s.publicHeartbeats)
	mux.HandleFunc("GET /api/status-page/heartbeat/{slug}/", s.publicHeartbeats)
	mux.HandleFunc("GET /api/status-page/{slug}", s.publicStatus)
	mux.HandleFunc("GET /api/status-page/{slug}/", s.publicStatus)
	mux.HandleFunc("GET /api/admin/state", s.requireAuth(s.adminState))
	mux.HandleFunc("POST /api/admin/monitors", s.requireAuth(s.createMonitor))
	mux.HandleFunc("PUT /api/admin/monitors/{id}", s.requireAuth(s.updateMonitor))
	mux.HandleFunc("DELETE /api/admin/monitors/{id}", s.requireAuth(s.deleteMonitor))
	mux.HandleFunc("POST /api/admin/check/{id}", s.requireAuth(s.checkNow))
	mux.HandleFunc("POST /api/admin/notifications", s.requireAuth(s.createNotification))
	mux.HandleFunc("PUT /api/admin/notifications/{id}", s.requireAuth(s.updateNotification))
	mux.HandleFunc("DELETE /api/admin/notifications/{id}", s.requireAuth(s.deleteNotification))
	mux.HandleFunc("POST /api/admin/notifications/test/{id}", s.requireAuth(s.testNotification))
	mux.HandleFunc("POST /api/admin/settings", s.requireAuth(s.updateSettings))
	mux.HandleFunc("POST /api/admin/import", s.requireAuth(s.importBackup))
	mux.HandleFunc("GET /api/admin/export", s.requireAuth(s.exportBackup))
	mux.HandleFunc("GET /api/export", s.requireAuth(s.exportBackup))
	mux.HandleFunc("GET /api/admin/export/full", s.requireAuth(s.exportFullBackup))
	mux.HandleFunc("GET /favicon.svg", s.favicon)
	return securityHeaders(mux)
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("gomonitor_session")
		if err == nil && s.validSession(c.Value) {
			next(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "未登录或登录已过期"})
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}
}

func (s *Server) createSession() (string, error) {
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	plain := hex.EncodeToString(nonce)
	mac := hmac.New(sha256.New, s.sessionKey)
	_, _ = mac.Write([]byte(plain))
	token := plain + "." + hex.EncodeToString(mac.Sum(nil))
	s.authMu.Lock()
	s.sessions[token] = true
	err := s.saveSessionsLocked()
	s.authMu.Unlock()
	if err != nil {
		return "", err
	}
	return token, nil
}

func (s *Server) validSession(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	mac := hmac.New(sha256.New, s.sessionKey)
	_, _ = mac.Write([]byte(parts[0]))
	want := hex.EncodeToString(mac.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(parts[1]), []byte(want)) != 1 {
		return false
	}
	s.authMu.RLock()
	valid := s.sessions[token]
	s.authMu.RUnlock()
	return valid
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.serveAsset(w, "static/login.html", "text/html; charset=utf-8")
}
func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	s.serveAsset(w, "static/index.html", "text/html; charset=utf-8")
}
func (s *Server) favicon(w http.ResponseWriter, r *http.Request) {
	s.serveAsset(w, "static/favicon.svg", "image/svg+xml")
}
func (s *Server) asset(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(r.PathValue("name"))
	ct := "application/octet-stream"
	if strings.HasSuffix(name, ".css") {
		ct = "text/css; charset=utf-8"
	}
	if strings.HasSuffix(name, ".js") {
		ct = "application/javascript; charset=utf-8"
	}
	if strings.HasSuffix(name, ".svg") {
		ct = "image/svg+xml"
	}
	s.serveAsset(w, "static/"+name, ct)
}
func (s *Server) serveAsset(w http.ResponseWriter, name, contentType string) {
	b, err := assets.ReadFile(name)
	if err != nil {
		http.Error(w, "asset not found", 404)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		writeJSON(w, 400, map[string]any{"error": "请求格式错误"})
		return
	}
	s.authMu.RLock()
	ok := subtle.ConstantTimeCompare([]byte(in.Username), []byte(s.user)) == 1 && subtle.ConstantTimeCompare([]byte(in.Password), []byte(s.password)) == 1
	s.authMu.RUnlock()
	if !ok {
		writeJSON(w, 401, map[string]any{"error": "账号或密码错误"})
		return
	}
	token, err := s.createSession()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "无法保存登录会话：" + err.Error()})
		return
	}
	// 持久 Cookie 使用远期 Expires；服务端会话不设置过期时间，并保存到 data/sessions.json。
	// 浏览器可能自行限制 Cookie 的最长保存期限。
	expires := time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC)
	forwardedProto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	secureCookie := r.TLS != nil || strings.EqualFold(forwardedProto, "https")
	http.SetCookie(w, &http.Cookie{Name: "gomonitor_session", Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: secureCookie, Expires: expires})
	writeJSON(w, 200, map[string]any{"ok": true, "persistent": true})
}
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("gomonitor_session"); err == nil {
		s.authMu.Lock()
		delete(s.sessions, c.Value)
		_ = s.saveSessionsLocked()
		s.authMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "gomonitor_session", Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	writeJSON(w, 200, map[string]any{"ok": true})
}
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username        string `json:"username"`
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	if len(in.NewPassword) < 6 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "新密码至少需要 6 个字符"})
		return
	}
	if s.passwordFromEnv {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "当前使用 ADMIN_PASSWORD 环境变量管理密码，请修改服务环境变量后重启"})
		return
	}
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if subtle.ConstantTimeCompare([]byte(in.Username), []byte(s.user)) != 1 || subtle.ConstantTimeCompare([]byte(in.CurrentPassword), []byte(s.password)) != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "管理员账号或当前密码错误"})
		return
	}
	content := s.user + "\n" + in.NewPassword + "\n"
	if err := os.WriteFile(s.credentialsPath, []byte(content), 0600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "更新密码文件失败：" + err.Error()})
		return
	}
	_ = os.Chmod(s.credentialsPath, 0600)
	s.password = in.NewPassword
	s.sessions = map[string]bool{}
	if err := s.saveSessionsLocked(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "密码已更新，但清理旧会话失败：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "密码已修改，请使用新密码重新登录"})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"ok": true, "version": app.Info().Version})
}

func (s *Server) adminState(w http.ResponseWriter, r *http.Request) {
	st := s.store.Snapshot()
	monitors := make([]map[string]any, 0, len(st.Monitors))
	up, down, disabled, unknown, connFail := 0, 0, 0, 0, 0
	for _, m := range st.Monitors {
		rt, has := st.Runtime[m.ID]
		status := "unknown"
		if !m.Active || m.ForceInactive {
			status = "paused"
			disabled++
		} else if has {
			if rt.Status == 1 {
				status = "up"
				up++
			} else {
				status = "down"
				down++
			}
			if rt.Status != 1 {
				connFail++
			}
		} else {
			unknown++
		}
		var latest any
		beats := st.Heartbeats[strconv.Itoa(m.ID)]
		var uptimePercent *float64
		if len(beats) > 0 {
			latest = beats[len(beats)-1]
			upCount := 0
			for _, beat := range beats {
				if beat.Status == 1 {
					upCount++
				}
			}
			percent := float64(upCount) * 100 / float64(len(beats))
			percent = float64(int(percent*100+0.5)) / 100
			uptimePercent = &percent
		}
		b, _ := json.Marshal(m)
		var row map[string]any
		_ = json.Unmarshal(b, &row)
		row["currentStatus"] = status
		row["runtime"] = rt
		row["latestHeartbeat"] = latest
		row["heartbeatCount"] = len(beats)
		if len(beats) > 40 {
			row["heartbeats"] = beats[len(beats)-40:]
		} else {
			row["heartbeats"] = beats
		}
		row["uptimePercent"] = uptimePercent
		monitors = append(monitors, row)
	}
	result := map[string]any{"settings": st.Settings, "monitors": monitors, "notifications": st.Notifications, "stats": map[string]int{"total": len(st.Monitors), "up": up, "down": down, "paused": disabled, "unknown": unknown, "connectionFailed": connFail}, "build": app.Info()}
	writeJSON(w, 200, result)
}

func decodeMonitor(w http.ResponseWriter, r *http.Request) (model.Monitor, bool) {
	var m model.Monitor
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&m); err != nil {
		writeJSON(w, 400, map[string]any{"error": "监控配置 JSON 无效：" + err.Error()})
		return m, false
	}
	m.Normalize()
	if strings.TrimSpace(m.Name) == "" {
		writeJSON(w, 400, map[string]any{"error": "监控名称不能为空"})
		return m, false
	}
	return m, true
}
func (s *Server) createMonitor(w http.ResponseWriter, r *http.Request) {
	m, ok := decodeMonitor(w, r)
	if !ok {
		return
	}
	m.ID = 0
	saved, err := s.store.SaveMonitor(m)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 201, saved)
}
func (s *Server) updateMonitor(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "ID 无效"})
		return
	}
	m, ok := decodeMonitor(w, r)
	if !ok {
		return
	}
	m.ID = id
	if _, exists := findMonitor(s.store.Monitors(), id); !exists {
		writeJSON(w, 404, map[string]any{"error": "监控不存在"})
		return
	}
	saved, e := s.store.SaveMonitor(m)
	if e != nil {
		writeJSON(w, 500, map[string]any{"error": e.Error()})
		return
	}
	writeJSON(w, 200, saved)
}
func (s *Server) deleteMonitor(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "ID 无效"})
		return
	}
	if err := s.store.DeleteMonitor(id); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
func (s *Server) checkNow(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "ID 无效"})
		return
	}
	if err := s.engine.CheckNow(id); err != nil {
		writeJSON(w, 409, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 202, map[string]any{"ok": true, "message": "已加入立即检测队列"})
}

func (s *Server) createNotification(w http.ResponseWriter, r *http.Request) {
	s.saveNotification(w, r, 0)
}
func (s *Server) updateNotification(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "ID 无效"})
		return
	}
	s.saveNotification(w, r, id)
}
func (s *Server) saveNotification(w http.ResponseWriter, r *http.Request, id int) {
	var in struct {
		Name      string          `json:"name"`
		Active    bool            `json:"active"`
		Config    json.RawMessage `json:"config"`
		IsDefault bool            `json:"isDefault"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&in); err != nil {
		writeJSON(w, 400, map[string]any{"error": "通知配置无效"})
		return
	}
	if in.Name == "" || !json.Valid(in.Config) {
		writeJSON(w, 400, map[string]any{"error": "通知名称或配置无效"})
		return
	}
	var cfg map[string]any
	if err := json.Unmarshal(in.Config, &cfg); err != nil {
		writeJSON(w, 400, map[string]any{"error": "通知 config 必须是 JSON 对象"})
		return
	}
	if _, ok := cfg["type"]; !ok {
		writeJSON(w, 400, map[string]any{"error": "通知类型不能为空"})
		return
	}
	b, _ := json.Marshal(cfg)
	n := model.Notification{ID: id, Name: in.Name, Active: in.Active, IsDefault: in.IsDefault, UserID: 1, Config: string(b)}
	if id > 0 {
		found := false
		for _, old := range s.store.Snapshot().Notifications {
			if old.ID == id {
				n.UserID = old.UserID
				found = true
				break
			}
		}
		if !found {
			writeJSON(w, 404, map[string]any{"error": "通知配置不存在"})
			return
		}
	}
	saved, err := s.store.SaveNotification(n)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, saved)
}
func (s *Server) deleteNotification(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "ID 无效"})
		return
	}
	if err := s.store.DeleteNotification(id); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
func (s *Server) testNotification(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "ID 无效"})
		return
	}
	var n *model.Notification
	for _, v := range s.store.Snapshot().Notifications {
		if v.ID == id {
			cp := v
			n = &cp
			break
		}
	}
	if n == nil {
		writeJSON(w, 404, map[string]any{"error": "通知不存在"})
		return
	}
	if err := s.dispatcher.Test(*n); err != nil {
		writeJSON(w, 502, map[string]any{"error": "发送失败：" + err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "测试通知发送成功"})
}

func (s *Server) updateSettings(w http.ResponseWriter, r *http.Request) {
	var v model.Settings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&v); err != nil {
		writeJSON(w, 400, map[string]any{"error": "设置格式错误"})
		return
	}
	v.PublicSlug = strings.Trim(strings.TrimSpace(v.PublicSlug), "/")
	if v.PublicSlug == "" {
		v.PublicSlug = "yyszone"
	}
	if strings.Contains(v.PublicSlug, "/") {
		writeJSON(w, 400, map[string]any{"error": "公开状态页标识不能包含斜杠"})
		return
	}
	if err := s.store.UpdateSettings(v); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "settings": v})
}

type kumaBackup struct {
	Version       string               `json:"version"`
	Notifications []model.Notification `json:"notificationList"`
	Monitors      []model.Monitor      `json:"monitorList"`
}

func (s *Server) importBackup(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 12<<20))
	if err != nil {
		writeJSON(w, 413, map[string]any{"error": "备份超过 12MB 或读取失败"})
		return
	}
	var in kumaBackup
	if err := json.Unmarshal(b, &in); err != nil {
		writeJSON(w, 400, map[string]any{"error": "无法解析备份 JSON：" + err.Error()})
		return
	}
	if len(in.Monitors) == 0 && len(in.Notifications) == 0 {
		writeJSON(w, 400, map[string]any{"error": "备份中未发现 monitorList 或 notificationList"})
		return
	}
	ids := map[int]bool{}
	for i := range in.Monitors {
		in.Monitors[i].Normalize()
		if in.Monitors[i].ID <= 0 || ids[in.Monitors[i].ID] {
			writeJSON(w, 400, map[string]any{"error": "监控 ID 缺失或重复"})
			return
		}
		ids[in.Monitors[i].ID] = true
	}
	if err := s.store.ReplaceBackup(in.Version, in.Monitors, in.Notifications); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "monitors": len(in.Monitors), "notifications": len(in.Notifications), "version": in.Version})
}
func (s *Server) exportBackup(w http.ResponseWriter, r *http.Request) {
	st := s.store.Snapshot()
	v := st.BackupVersion
	if v == "" {
		v = "1.23.16"
	}
	writeJSONDownload(w, "gomonitor-uptime-kuma-backup.json", kumaBackup{Version: v, Notifications: st.Notifications, Monitors: st.Monitors})
}
func (s *Server) exportFullBackup(w http.ResponseWriter, r *http.Request) {
	st := s.store.Snapshot()
	writeJSONDownload(w, "gomonitor-full-backup.json", st)
}

func (s *Server) publicStatus(w http.ResponseWriter, r *http.Request) {
	st := s.store.Snapshot()
	if r.PathValue("slug") != st.Settings.PublicSlug {
		http.NotFound(w, r)
		return
	}
	type publicMonitor struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
		Cert *int   `json:"certExpiryDaysRemaining,omitempty"`
	}
	type publicGroup struct {
		Name        string          `json:"name"`
		MonitorList []publicMonitor `json:"monitorList"`
	}
	groups := map[string][]publicMonitor{}
	order := []string{}
	for _, m := range st.Monitors {
		if m.Private {
			continue
		}
		g := m.Group
		if g == "" {
			g = "默认监控"
		}
		if _, ok := groups[g]; !ok {
			order = append(order, g)
		}
		groups[g] = append(groups[g], publicMonitor{m.ID, m.Name, m.CertDaysRemaining})
	}
	out := make([]publicGroup, 0, len(order))
	for _, name := range order {
		out = append(out, publicGroup{Name: name, MonitorList: groups[name]})
	}
	writeJSON(w, 200, map[string]any{"publicGroupList": out, "siteName": st.Settings.SiteName, "note": st.Settings.PublicNote})
}
func (s *Server) publicHeartbeats(w http.ResponseWriter, r *http.Request) {
	st := s.store.Snapshot()
	if r.PathValue("slug") != st.Settings.PublicSlug {
		http.NotFound(w, r)
		return
	}
	list := map[string][]model.Heartbeat{}
	for _, m := range st.Monitors {
		if m.Private {
			continue
		}
		b := st.Heartbeats[strconv.Itoa(m.ID)]
		if len(b) > 1000 {
			b = b[len(b)-1000:]
		}
		list[strconv.Itoa(m.ID)] = b
	}
	writeJSON(w, 200, map[string]any{"heartbeatList": list})
}
func (s *Server) publicPage(w http.ResponseWriter, r *http.Request) {
	st := s.store.Snapshot()
	if r.PathValue("slug") != st.Settings.PublicSlug {
		http.NotFound(w, r)
		return
	}
	s.serveAsset(w, "static/status.html", "text/html; charset=utf-8")
}

func findMonitor(list []model.Monitor, id int) (model.Monitor, bool) {
	for _, m := range list {
		if m.ID == id {
			return m, true
		}
	}
	return model.Monitor{}, false
}
func pathID(r *http.Request) (int, error) { return strconv.Atoi(r.PathValue("id")) }
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeJSONDownload(w http.ResponseWriter, name string, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	_ = json.NewEncoder(w).Encode(v)
}
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

var _ = errors.Is
var _ = fmt.Sprintf
