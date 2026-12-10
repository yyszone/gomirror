package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoginAndVersionEndpoints(t *testing.T) {
	s, _, err := New(Config{Listen: "127.0.0.1:0", DataDir: t.TempDir(), Token: "test-token", ADBPath: filepath.Join(t.TempDir(), "adb-not-installed")})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.Handler())
	defer server.Close()

	versionResp, err := http.Get(server.URL + "/api/version")
	if err != nil {
		t.Fatal(err)
	}
	defer versionResp.Body.Close()
	if versionResp.StatusCode != http.StatusOK {
		t.Fatalf("version status = %d", versionResp.StatusCode)
	}
	var info map[string]any
	if err := json.NewDecoder(versionResp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info["name"] != "gomirror" {
		t.Fatalf("unexpected app info: %#v", info)
	}

	loginResp, err := http.Post(server.URL+"/api/login", "application/json", strings.NewReader(`{"token":"  test-token\n"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d", loginResp.StatusCode)
	}
	cookies := loginResp.Cookies()
	if len(cookies) == 0 {
		t.Fatal("login did not set a session cookie")
	}
	request, _ := http.NewRequest(http.MethodGet, server.URL+"/api/auth", nil)
	request.AddCookie(cookies[0])
	authResp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer authResp.Body.Close()
	var auth struct {
		Authenticated bool `json:"authenticated"`
	}
	if err := json.NewDecoder(authResp.Body).Decode(&auth); err != nil {
		t.Fatal(err)
	}
	if !auth.Authenticated {
		t.Fatal("session cookie was not authenticated")
	}

	adbReq, _ := http.NewRequest(http.MethodGet, server.URL+"/api/adb/status", nil)
	adbReq.AddCookie(cookies[0])
	adbResp, err := http.DefaultClient.Do(adbReq)
	if err != nil {
		t.Fatal(err)
	}
	defer adbResp.Body.Close()
	var adbStatus struct {
		Available bool   `json:"available"`
		Hint      string `json:"hint"`
	}
	if err := json.NewDecoder(adbResp.Body).Decode(&adbStatus); err != nil {
		t.Fatal(err)
	}
	if adbStatus.Available || adbStatus.Hint == "" {
		t.Fatalf("missing-ADB status should include connection guidance: %#v", adbStatus)
	}

	pageResp, err := http.Get(server.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer pageResp.Body.Close()
	page, err := io.ReadAll(pageResp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), "连接手机") || !strings.Contains(string(page), "无线调试") {
		t.Fatal("device page is missing ADB connection help")
	}
	if !strings.Contains(string(page), "运行日志") || !strings.Contains(string(page), "修改登录令牌") {
		t.Fatal("page is missing operation log or token settings")
	}
	faviconResp, err := http.Get(server.URL + "/favicon.svg")
	if err != nil {
		t.Fatal(err)
	}
	defer faviconResp.Body.Close()
	if faviconResp.StatusCode != http.StatusOK || !strings.Contains(faviconResp.Header.Get("Content-Type"), "image/svg+xml") {
		t.Fatalf("favicon response invalid: status=%d content-type=%q", faviconResp.StatusCode, faviconResp.Header.Get("Content-Type"))
	}
	mseResp, err := http.Get(server.URL + "/assets/mse-player.js")
	if err != nil {
		t.Fatal(err)
	}
	defer mseResp.Body.Close()
	mseJS, err := io.ReadAll(mseResp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if mseResp.StatusCode != http.StatusOK || !strings.Contains(mseResp.Header.Get("Content-Type"), "javascript") || !strings.Contains(string(mseJS), "H264MSEPlayer") {
		t.Fatalf("MSE fallback asset response invalid: status=%d content-type=%q", mseResp.StatusCode, mseResp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(page), "/assets/mse-player.js") || !strings.Contains(string(page), "screen-video") {
		t.Fatal("device page does not load the MSE compatibility player")
	}
}

func TestChangeLoginTokenPersistsAndRevokesOtherSessions(t *testing.T) {
	dataDir := t.TempDir()
	adbPath := filepath.Join(t.TempDir(), "adb-not-installed")
	s, _, err := New(Config{Listen: "127.0.0.1:0", DataDir: dataDir, Token: "initial-token-for-tests", ADBPath: adbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	server := httptest.NewServer(s.Handler())
	defer server.Close()

	login := func(token string) (*http.Response, error) {
		return http.Post(server.URL+"/api/login", "application/json", strings.NewReader(`{"token":"`+token+`"}`))
	}
	first, err := login("initial-token-for-tests")
	if err != nil {
		t.Fatal(err)
	}
	if first.StatusCode != http.StatusOK {
		t.Fatalf("initial login status=%d", first.StatusCode)
	}
	cookie := first.Cookies()[0]
	first.Body.Close()

	body := `{"currentToken":"initial-token-for-tests","newToken":"abc123"}`
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/api/auth/change-token", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	changed, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if changed.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(changed.Body)
		changed.Body.Close()
		t.Fatalf("change status=%d body=%s", changed.StatusCode, b)
	}
	newCookies := changed.Cookies()
	changed.Body.Close()
	if len(newCookies) == 0 {
		t.Fatal("changing token must refresh the current browser session cookie")
	}
	oldSessionReq, _ := http.NewRequest(http.MethodGet, server.URL+"/api/auth", nil)
	oldSessionReq.AddCookie(cookie)
	oldSessionResp, err := http.DefaultClient.Do(oldSessionReq)
	if err != nil {
		t.Fatal(err)
	}
	var oldSessionState struct {
		Authenticated bool `json:"authenticated"`
	}
	if err := json.NewDecoder(oldSessionResp.Body).Decode(&oldSessionState); err != nil {
		t.Fatal(err)
	}
	oldSessionResp.Body.Close()
	if oldSessionState.Authenticated {
		t.Fatal("old browser session must be revoked after token change")
	}
	newSessionReq, _ := http.NewRequest(http.MethodGet, server.URL+"/api/auth", nil)
	newSessionReq.AddCookie(newCookies[0])
	newSessionResp, err := http.DefaultClient.Do(newSessionReq)
	if err != nil {
		t.Fatal(err)
	}
	var newSessionState struct {
		Authenticated bool `json:"authenticated"`
	}
	if err := json.NewDecoder(newSessionResp.Body).Decode(&newSessionState); err != nil {
		t.Fatal(err)
	}
	newSessionResp.Body.Close()
	if !newSessionState.Authenticated {
		t.Fatal("current browser session should remain authenticated")
	}

	oldLogin, err := login("initial-token-for-tests")
	if err != nil {
		t.Fatal(err)
	}
	if oldLogin.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old token should be rejected, got %d", oldLogin.StatusCode)
	}
	oldLogin.Body.Close()
	newLogin, err := login("abc123")
	if err != nil {
		t.Fatal(err)
	}
	if newLogin.StatusCode != http.StatusOK {
		t.Fatalf("new token should login, got %d", newLogin.StatusCode)
	}
	newLogin.Body.Close()

	// A new process loading the same data directory must accept the changed token.
	s2, initial, err := New(Config{Listen: "127.0.0.1:0", DataDir: dataDir, Token: "ignored-config-token", ADBPath: adbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if initial != "" {
		t.Fatalf("existing token must not be re-exposed at startup: %q", initial)
	}
	server2 := httptest.NewServer(s2.Handler())
	defer server2.Close()
	persisted, err := http.Post(server2.URL+"/api/login", "application/json", strings.NewReader(`{"token":"abc123"}`))
	if err != nil {
		t.Fatal(err)
	}
	if persisted.StatusCode != http.StatusOK {
		t.Fatalf("persisted new token should login after restart, got %d", persisted.StatusCode)
	}
	persisted.Body.Close()

	authFile, err := os.ReadFile(filepath.Join(dataDir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(authFile), "abc123") || strings.Contains(string(authFile), "initial-token-for-tests") {
		t.Fatal("auth.json must store only a salted password hash, never a plaintext token")
	}
}

func TestResetTokenConfigReplacesPersistedToken(t *testing.T) {
	dataDir := t.TempDir()
	adbPath := filepath.Join(t.TempDir(), "adb-not-installed")
	first, _, err := New(Config{DataDir: dataDir, Token: "old-token-123", ADBPath: adbPath})
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close()

	serverApp, displayedToken, err := New(Config{DataDir: dataDir, Token: "new-token-456", ResetToken: true, ADBPath: adbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer serverApp.Close()
	if displayedToken != "new-token-456" {
		t.Fatalf("reset token displayed = %q, want configured token", displayedToken)
	}
	server := httptest.NewServer(serverApp.Handler())
	defer server.Close()

	login := func(token string) int {
		resp, err := http.Post(server.URL+"/api/login", "application/json", strings.NewReader(`{"token":"`+token+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if got := login("old-token-123"); got != http.StatusUnauthorized {
		t.Fatalf("old token login status = %d, want 401", got)
	}
	if got := login("new-token-456"); got != http.StatusOK {
		t.Fatalf("new token login status = %d, want 200", got)
	}
}

func TestAuthenticatedLogsEndpoint(t *testing.T) {
	s, _, err := New(Config{DataDir: t.TempDir(), Token: "test-token-for-log-api", ADBPath: filepath.Join(t.TempDir(), "missing-adb")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	login, err := http.Post(server.URL+"/api/login", "application/json", strings.NewReader(`{"token":"test-token-for-log-api"}`))
	if err != nil {
		t.Fatal(err)
	}
	cookies := login.Cookies()
	login.Body.Close()
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/api/logs?limit=10", nil)
	req.AddCookie(cookies[0])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logs status=%d", resp.StatusCode)
	}
	var result struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) == 0 {
		t.Fatal("server startup log should be visible")
	}
}

func TestAndroidKeyboardKeyMapping(t *testing.T) {
	tests := map[string]uint32{
		"a": 29, "Z": 54, "0": 7, "9": 16,
		"Enter": 66, "Backspace": 67, "Meta": 117, "CapsLock": 115,
		"F1": 131, "F12": 142, "!": 8, "?": 76, "{": 71,
	}
	for key, want := range tests {
		got, ok := androidKeyCode(key)
		if !ok || got != want {
			t.Errorf("androidKeyCode(%q) = (%d, %t), want (%d, true)", key, got, ok, want)
		}
	}
	if _, ok := androidKeyCode("F13"); ok {
		t.Fatal("F13 must not be mapped")
	}
}
