package monitor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gomonitor/internal/model"
)

func TestCheckHTTPAndKeyword(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello monitor"))
	}))
	defer srv.Close()
	kw := "hello"
	m := model.Monitor{Type: "http", URL: srv.URL, Method: "GET", Timeout: 3, MaxRedirects: 3, AcceptedStatus: []string{"200-299"}, Keyword: &kw}
	if got := Check(context.Background(), m); !got.Up {
		t.Fatalf("expected healthy check, got: %+v", got)
	}
	bad := "missing"
	m.Keyword = &bad
	if got := Check(context.Background(), m); got.Up {
		t.Fatalf("expected keyword failure, got: %+v", got)
	}
}

func TestCheckHTTPParsesKumaStringHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Kuma-Header") != "preserved" {
			t.Errorf("expected imported header, got %q", r.Header.Get("X-Kuma-Header"))
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	encoded, _ := json.Marshal("{\"X-Kuma-Header\":\"preserved\"}")
	m := model.Monitor{Type: "http", URL: server.URL, Method: "GET", Timeout: 3, Headers: encoded, MaxRedirects: 10}
	if got := Check(context.Background(), m); !got.Up {
		t.Fatalf("expected successful request with imported string headers, got: %+v", got)
	}
}
