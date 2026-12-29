package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMonitorRetainsUnknownUptimeFields(t *testing.T) {
	input := `{"id":12,"name":"yys.zone","type":"http","url":"https://yys.zone/","active":true,"interval":60,"unknownPluginOption":{"x":1},"notificationIDList":{"5":true}}`
	var m Monitor
	if err := json.Unmarshal([]byte(input), &m); err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"unknownPluginOption":{"x":1}`) {
		t.Fatalf("unknown Uptime field was lost: %s", got)
	}
	var round map[string]any
	if err := json.Unmarshal(got, &round); err != nil {
		t.Fatal(err)
	}
	if round["id"].(float64) != 12 {
		t.Fatalf("unexpected id: %v", round["id"])
	}
}

func TestMonitorPrivateFlagRoundTrip(t *testing.T) {
	var public Monitor
	if err := json.Unmarshal([]byte(`{"id":1,"name":"public","active":true}`), &public); err != nil {
		t.Fatal(err)
	}
	if public.Private {
		t.Fatal("missing private field should default to public")
	}
	private := Monitor{ID: 2, Name: "private", Private: true}
	b, err := json.Marshal(private)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"private":true`) {
		t.Fatalf("private flag did not survive JSON serialization: %s", b)
	}
}
