package notify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gomonitor/internal/model"
)

func TestWebhookTestSendsStructuredJSON(t *testing.T) {
	var received map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if r.Method != "POST" {
			t.Errorf("method=%s", r.Method)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	d := &Dispatcher{}
	n := model.Notification{Name: "test", Active: true, Config: `{"type":"webhook","webhookURL":"` + srv.URL + `"}`}
	if err := d.Test(n); err != nil {
		t.Fatal(err)
	}
	if received["title"] == nil || received["heartbeat"] == nil {
		t.Fatalf("unexpected webhook payload: %#v", received)
	}
}
