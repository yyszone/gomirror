package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"gomonitor/internal/model"
	"gomonitor/internal/monitor"
	"gomonitor/internal/notify"
	"gomonitor/internal/store"
)

func newTestWebServer(t *testing.T, dataDir string) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(dataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := &notify.Dispatcher{Store: st}
	e := monitor.NewEngine(st, d)
	app, err := New(st, e, d, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return app, st
}

func TestPublicStatusAPIShapeAndPrivateFiltering(t *testing.T) {
	t.Setenv("ADMIN_USER", "")
	t.Setenv("ADMIN_PASSWORD", "")
	dataDir := t.TempDir()
	app, st := newTestWebServer(t, dataDir)
	if err := st.ReplaceBackup("1.23.16", []model.Monitor{
		{ID: 41, Name: "public-site", Type: "http", URL: "https://example.com", Active: true},
		{ID: 42, Name: "private-nas", Type: "http", URL: "http://192.168.1.2", Active: true, Private: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	ping := int64(35)
	if err := st.SaveHeartbeat(41, model.Heartbeat{Time: "2026-11-25 12:00:00", Ping: &ping, Status: 1}, model.Runtime{MonitorID: 41, Status: 1}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveHeartbeat(42, model.Heartbeat{Time: "2026-11-25 12:00:00", Ping: &ping, Status: 1}, model.Runtime{MonitorID: 42, Status: 1}); err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest("GET", "/api/status-page/yyszone", nil)
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("status code=%d body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	groups, ok := got["publicGroupList"].([]any)
	if !ok || len(groups) != 1 {
		t.Fatalf("unexpected public groups: %#v", got)
	}
	group := groups[0].(map[string]any)
	monitors := group["monitorList"].([]any)
	if len(monitors) != 1 || monitors[0].(map[string]any)["name"] != "public-site" {
		t.Fatalf("private monitor leaked or public monitor missing: %#v", monitors)
	}

	r = httptest.NewRequest("GET", "/api/status-page/heartbeat/yyszone", nil)
	w = httptest.NewRecorder()
	app.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("heartbeat status code=%d", w.Code)
	}
	got = map[string]any{}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	list := got["heartbeatList"].(map[string]any)
	if _, ok := list["41"]; !ok {
		t.Fatalf("public heartbeat missing: %#v", list)
	}
	if _, ok := list["42"]; ok {
		t.Fatalf("private heartbeat leaked: %#v", list)
	}
}

func TestDefaultLoginPersistentCookieAndPasswordChange(t *testing.T) {
	t.Setenv("ADMIN_USER", "")
	t.Setenv("ADMIN_PASSWORD", "")
	dataDir := t.TempDir()
	app, _ := newTestWebServer(t, dataDir)
	if app.user != "admin" || app.password != "123456" {
		t.Fatalf("unexpected initial credentials: %q", app.user)
	}

	loginReq := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"admin","password":"123456"}`))
	loginRes := httptest.NewRecorder()
	app.Handler().ServeHTTP(loginRes, loginReq)
	if loginRes.Code != 200 {
		t.Fatalf("login failed: %d %s", loginRes.Code, loginRes.Body.String())
	}
	cookies := loginRes.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != "gomonitor_session" || cookies[0].MaxAge != 0 || cookies[0].Expires.Year() < 9999 {
		t.Fatalf("expected persistent non-expiring cookie, got: %#v", cookies)
	}
	oldToken := cookies[0].Value
	if !app.validSession(oldToken) {
		t.Fatal("issued cookie should be valid")
	}

	// Cookie and server-side session record both survive a process restart.
	restarted, _ := newTestWebServer(t, dataDir)
	if !restarted.validSession(oldToken) {
		t.Fatal("persistent cookie should remain valid after restart")
	}

	changeReq := httptest.NewRequest("POST", "/api/change-password", strings.NewReader(`{"username":"admin","currentPassword":"123456","newPassword":"new-pass-2026"}`))
	changeRes := httptest.NewRecorder()
	restarted.Handler().ServeHTTP(changeRes, changeReq)
	if changeRes.Code != 200 {
		t.Fatalf("password change failed: %d %s", changeRes.Code, changeRes.Body.String())
	}
	if restarted.validSession(oldToken) {
		t.Fatal("old cookie must be invalid after password change")
	}

	// Restart with the same data directory: the new credentials persist.
	restartedAgain, _ := newTestWebServer(t, dataDir)
	if restartedAgain.password != "new-pass-2026" {
		t.Fatalf("password was not persisted: %q", restartedAgain.password)
	}
	loginReq = httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"admin","password":"new-pass-2026"}`))
	loginRes = httptest.NewRecorder()
	restartedAgain.Handler().ServeHTTP(loginRes, loginReq)
	if loginRes.Code != 200 {
		t.Fatalf("login with updated password failed: %d", loginRes.Code)
	}
}

func TestExportBackupIncludesNotificationsAndCanBeCalledWithCookie(t *testing.T) {
	t.Setenv("ADMIN_USER", "")
	t.Setenv("ADMIN_PASSWORD", "")
	dataDir := t.TempDir()
	app, st := newTestWebServer(t, dataDir)
	if err := st.ReplaceBackup("1.23.16", []model.Monitor{{ID: 7, Name: "site", URL: "https://example.com", Active: true}}, []model.Notification{{ID: 9, Name: "mail", Active: true, Config: `{"type":"smtp","smtpHost":"smtp.example.com"}`}}); err != nil {
		t.Fatal(err)
	}
	token, err := app.createSession()
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: "gomonitor_session", Value: token}
	req := httptest.NewRequest("GET", "/api/admin/export", nil)
	req.AddCookie(cookie)
	res := httptest.NewRecorder()
	app.Handler().ServeHTTP(res, req)
	if res.Code != 200 {
		t.Fatalf("export failed: %d %s", res.Code, res.Body.String())
	}
	var backup map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &backup); err != nil {
		t.Fatal(err)
	}
	if len(backup["monitorList"].([]any)) != 1 || len(backup["notificationList"].([]any)) != 1 {
		t.Fatalf("backup must include monitors and notification channels: %#v", backup)
	}
}

func TestLogoutRevokesPersistentSession(t *testing.T) {
	t.Setenv("ADMIN_USER", "")
	t.Setenv("ADMIN_PASSWORD", "")
	dataDir := t.TempDir()
	app, _ := newTestWebServer(t, dataDir)
	token, err := app.createSession()
	if err != nil {
		t.Fatal(err)
	}
	if !app.validSession(token) {
		t.Fatal("session should initially be valid")
	}
	req := httptest.NewRequest("POST", "/api/logout", nil)
	req.AddCookie(&http.Cookie{Name: "gomonitor_session", Value: token})
	res := httptest.NewRecorder()
	app.Handler().ServeHTTP(res, req)
	if res.Code != 200 {
		t.Fatalf("logout failed: %d %s", res.Code, res.Body.String())
	}
	restarted, _ := newTestWebServer(t, dataDir)
	if restarted.validSession(token) {
		t.Fatal("logged-out session must stay revoked after restart")
	}
}
