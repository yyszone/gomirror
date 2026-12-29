package store

import (
	"gomonitor/internal/model"
	"os"
	"testing"
)

func TestStorePersistsHeartbeats(t *testing.T) {
	s, err := Open(t.TempDir() + "/data/state.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.SaveMonitor(model.Monitor{Name: "unit", Type: "http", URL: "http://127.0.0.1", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if m.ID == 0 {
		t.Fatal("monitor id was not generated")
	}
	ping := int64(7)
	if err := s.SaveHeartbeat(m.ID, model.Heartbeat{Time: "2026-11-25 12:00:00", Ping: &ping, Status: 1, Msg: "HTTP 200"}, model.Runtime{MonitorID: m.ID, Status: 1}); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	got := s2.Snapshot().Heartbeats["1"]
	if len(got) != 1 || got[0].Status != 1 || got[0].Ping == nil || *got[0].Ping != 7 {
		t.Fatalf("heartbeat was not restored: %+v", got)
	}
}

func TestOpenRecoversTrailingGarbage(t *testing.T) {
	path := t.TempDir() + "/state.json"
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.SaveMonitor(model.Monitor{Name: "recover-me", Type: "http", URL: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(good, []byte("\x00\x00broken")...), 0600); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(path)
	if err != nil {
		t.Fatalf("expected recovery, got %v", err)
	}
	if got := recovered.Monitors(); len(got) != 1 || got[0].Name != "recover-me" {
		t.Fatalf("recovered state mismatch: %+v", got)
	}
}

func TestOpenFallsBackToBackup(t *testing.T) {
	path := t.TempDir() + "/state.json"
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.SaveMonitor(model.Monitor{Name: "first", Type: "http", URL: "https://first.example"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.SaveMonitor(model.Monitor{Name: "second", Type: "http", URL: "https://second.example"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"broken":`), 0600); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(path)
	if err != nil {
		t.Fatalf("expected backup recovery, got %v", err)
	}
	got := recovered.Monitors()
	if len(got) != 1 || got[0].Name != "first" {
		t.Fatalf("expected previous committed snapshot, got %+v", got)
	}
}
