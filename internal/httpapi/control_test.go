package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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

	loginResp, err := http.Post(server.URL+"/api/login", "application/json", strings.NewReader(`{"token":"test-token"}`))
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
}
