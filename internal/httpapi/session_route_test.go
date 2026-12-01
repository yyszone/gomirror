package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeviceRouteIPAcceptsIPv4AndIPv6(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{"/192.168.31.182", "192.168.31.182"},
		{"/192.168.31.182%3A5555", "192.168.31.182"},
		{"/2409%3A8a44%3A%3A1234", "2409:8a44::1234"},
		{"/%5B2409%3A8a44%3A%3A1234%5D", "2409:8a44::1234"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			got, ok := deviceRouteIP(tt.path)
			if !ok || got != tt.want {
				t.Fatalf("deviceRouteIP(%q) = %q, %v; want %q, true", tt.path, got, ok, tt.want)
			}
		})
	}
}

func TestDeviceRouteIPRejectsNonIPAndNestedPaths(t *testing.T) {
	for _, path := range []string{"/", "/api/login", "/192.168.1.1/extra", "/not-an-ip", "/..", "/%2fetc"} {
		if got, ok := deviceRouteIP(path); ok {
			t.Errorf("deviceRouteIP(%q) unexpectedly accepted as %q", path, got)
		}
	}
}

func TestServeWebSupportsDeviceBookmarkPathAndBuildVersion(t *testing.T) {
	s := &Server{}
	for _, target := range []string{
		"http://gomirror.local/192.168.31.182",
		"http://gomirror.local/%5B2409%3A8a44%3A%3A1234%5D",
	} {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		w := httptest.NewRecorder()
		s.serveWeb(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("serveWeb(%s) status=%d body=%s", target, w.Code, w.Body.String())
		}
		body := w.Body.String()
		if !strings.Contains(body, "gomirror") || strings.Contains(body, "__GOMIRROR_VERSION__") {
			t.Fatalf("device route did not serve versioned application HTML for %s", target)
		}
	}
}

func TestPersistentSessionSurvivesServerRestartAndLogoutRevokesIt(t *testing.T) {
	dataDir := t.TempDir()
	adbPath := filepath.Join(t.TempDir(), "adb-not-installed")
	s1, _, err := New(Config{DataDir: dataDir, Token: "persistent-test-token", ADBPath: adbPath})
	if err != nil {
		t.Fatal(err)
	}

	loginReq := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"token":"persistent-test-token"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginW := httptest.NewRecorder()
	s1.Handler().ServeHTTP(loginW, loginReq)
	if loginW.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", loginW.Code, loginW.Body.String())
	}
	cookies := loginW.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected one session cookie, got %d", len(cookies))
	}
	cookie := cookies[0]
	if cookie.MaxAge < int((9*365*24*time.Hour).Seconds()) || cookie.Expires.Before(time.Now().Add(9*365*24*time.Hour)) {
		t.Fatalf("cookie is not long-lived: maxAge=%d expires=%s", cookie.MaxAge, cookie.Expires)
	}
	if !cookie.HttpOnly || cookie.Path != "/" || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected cookie settings: %+v", cookie)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "sessions.json")); err != nil {
		t.Fatalf("sessions.json was not persisted: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate a process restart using the same data directory.
	s2, _, err := New(Config{DataDir: dataDir, Token: "ignored-config-token", ADBPath: adbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	authReq := httptest.NewRequest(http.MethodGet, "/api/auth", nil)
	authReq.AddCookie(cookie)
	var authW = httptest.NewRecorder()
	s2.Handler().ServeHTTP(authW, authReq)
	var authState struct {
		Authenticated bool `json:"authenticated"`
	}
	if err := json.Unmarshal(authW.Body.Bytes(), &authState); err != nil {
		t.Fatal(err)
	}
	if !authState.Authenticated {
		t.Fatalf("persisted session not accepted after restart: %s", authW.Body.String())
	}

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/logout", nil)
	logoutReq.AddCookie(cookie)
	logoutW := httptest.NewRecorder()
	s2.Handler().ServeHTTP(logoutW, logoutReq)
	if logoutW.Code != http.StatusOK {
		t.Fatalf("logout status=%d body=%s", logoutW.Code, logoutW.Body.String())
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}

	s3, _, err := New(Config{DataDir: dataDir, Token: "ignored-config-token", ADBPath: adbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Close()
	authReq2 := httptest.NewRequest(http.MethodGet, "/api/auth", nil)
	authReq2.AddCookie(cookie)
	authW2 := httptest.NewRecorder()
	s3.Handler().ServeHTTP(authW2, authReq2)
	if err := json.Unmarshal(authW2.Body.Bytes(), &authState); err != nil {
		t.Fatal(err)
	}
	if authState.Authenticated {
		t.Fatal("logged-out session was restored after another restart")
	}

	info, err := os.Stat(filepath.Join(dataDir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("sessions file permissions too open: %o", info.Mode().Perm())
	}
}

func TestResetTokenRevokesPersistedSessions(t *testing.T) {
	dataDir := t.TempDir()
	adbPath := filepath.Join(t.TempDir(), "adb-not-installed")
	s1, _, err := New(Config{DataDir: dataDir, Token: "token-before-reset", ADBPath: adbPath})
	if err != nil {
		t.Fatal(err)
	}
	sid, err := s1.createSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	s2, _, err := New(Config{DataDir: dataDir, Token: "token-after-reset", ResetToken: true, ADBPath: adbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	req := httptest.NewRequest(http.MethodGet, "/api/auth", nil)
	req.AddCookie(&http.Cookie{Name: "gomirror_session", Value: sid})
	var w = httptest.NewRecorder()
	s2.Handler().ServeHTTP(w, req)
	var result struct {
		Authenticated bool `json:"authenticated"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Authenticated {
		t.Fatal("reset-token did not revoke previous persistent sessions")
	}
}

func TestFrontendIPPathHelpersAreIncluded(t *testing.T) {
	data, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"deviceIPFromPath", "applyDeviceRoute", "syncDeviceURL", "popstate"} {
		if !strings.Contains(string(data), marker) {
			t.Errorf("frontend route helper %q missing", marker)
		}
	}
}
