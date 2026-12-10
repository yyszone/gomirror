package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gomirror/internal/opslog"
)

func newRecordingTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	logger, err := opslog.New(filepath.Join(dir, "logs", "test.log"))
	if err != nil {
		t.Fatal(err)
	}
	return &Server{cfg: Config{DataDir: dir}, logs: logger, recordingTokens: map[string]*recordingUploadToken{}, recordingFiles: map[string]recordingFile{}}
}

func TestRecordingUploadValidatesMP4AndConsumesToken(t *testing.T) {
	s := newRecordingTestServer(t)
	s.recordingTokens["secret"] = &recordingUploadToken{ID: "record-1", Serial: "device-1", ExpiresAt: time.Now().Add(time.Minute)}
	body := append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, bytes.Repeat([]byte{7}, 1200)...)
	req := httptest.NewRequest(http.MethodPost, "/api/recording/upload", bytes.NewReader(body))
	req.Header.Set("X-GoMirror-Upload-Token", "secret")
	rr := httptest.NewRecorder()
	s.handleRecordingUpload(rr, req)
	if rr.Code != 200 {
		t.Fatalf("upload status=%d body=%s", rr.Code, rr.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["deleteLocal"] != true {
		t.Fatalf("server did not authorize local cleanup: %#v", result)
	}
	if _, ok := s.recordingFiles["record-1"]; !ok {
		t.Fatal("recording file not indexed")
	}
	status := httptest.NewRecorder()
	s.handleRecordingStatus(status, httptest.NewRequest(http.MethodGet, "/api/recording/status?id=record-1", nil))
	if status.Code != 200 {
		t.Fatalf("status=%d", status.Code)
	}
	if entry := s.recordingTokens["secret"]; entry == nil || !entry.Completed {
		t.Fatal("upload token was not marked completed for idempotent retry")
	}
	// If the phone lost the HTTP response, retrying the same upload token must
	// return success so the phone can safely delete its local copy.
	retry := httptest.NewRequest(http.MethodPost, "/api/recording/upload", bytes.NewReader(body))
	retry.Header.Set("X-GoMirror-Upload-Token", "secret")
	retryRR := httptest.NewRecorder()
	s.handleRecordingUpload(retryRR, retry)
	if retryRR.Code != 200 {
		t.Fatalf("idempotent retry status=%d body=%s", retryRR.Code, retryRR.Body.String())
	}
}

func TestRecordingUploadRejectsInvalidMP4AndExpiredToken(t *testing.T) {
	s := newRecordingTestServer(t)
	s.recordingTokens["bad"] = &recordingUploadToken{ID: "record-bad", Serial: "device-1", ExpiresAt: time.Now().Add(time.Minute)}
	req := httptest.NewRequest(http.MethodPost, "/api/recording/upload", bytes.NewReader(bytes.Repeat([]byte{1}, 1200)))
	req.Header.Set("X-GoMirror-Upload-Token", "bad")
	rr := httptest.NewRecorder()
	s.handleRecordingUpload(rr, req)
	if rr.Code != 400 {
		t.Fatalf("invalid MP4 status=%d", rr.Code)
	}
	if len(s.recordingFiles) != 0 {
		t.Fatal("invalid MP4 was indexed")
	}
	s.recordingTokens["expired"] = &recordingUploadToken{ID: "record-expired", Serial: "device-1", ExpiresAt: time.Now().Add(-time.Minute)}
	req = httptest.NewRequest(http.MethodPost, "/api/recording/upload", bytes.NewReader([]byte("data")))
	req.Header.Set("X-GoMirror-Upload-Token", "expired")
	rr = httptest.NewRecorder()
	s.handleRecordingUpload(rr, req)
	if rr.Code != 401 {
		t.Fatalf("expired token status=%d", rr.Code)
	}
}

func TestRecordingIndexReload(t *testing.T) {
	s := newRecordingTestServer(t)
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, "capture.mp4")
	if err := os.WriteFile(video, []byte("file"), 0644); err != nil {
		t.Fatal(err)
	}
	meta := recordingFile{ID: "persisted", Serial: "serial", Name: "capture.mp4", Size: 4, SHA256: "abc", CreatedAt: time.Now()}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "persisted.json"), b, 0644); err != nil {
		t.Fatal(err)
	}
	s2 := &Server{cfg: s.cfg, recordingFiles: map[string]recordingFile{}}
	if err := s2.loadRecordingIndex(); err != nil {
		t.Fatal(err)
	}
	got, ok := s2.recordingFiles["persisted"]
	if !ok || got.Path != video {
		t.Fatalf("index not restored: %#v", got)
	}
}

func TestRecordingUploadTokenPersistsAcrossRestart(t *testing.T) {
	s := newRecordingTestServer(t)
	entry := &recordingUploadToken{ID: "resume-id", Serial: "serial", ExpiresAt: time.Now().Add(time.Hour), Completed: true}
	if err := s.persistRecordingToken("resume-secret", entry); err != nil {
		t.Fatal(err)
	}
	s2 := &Server{cfg: s.cfg, recordingTokens: map[string]*recordingUploadToken{}}
	if err := s2.loadRecordingTokens(); err != nil {
		t.Fatal(err)
	}
	got := s2.recordingTokens["resume-secret"]
	if got == nil || !got.Completed || got.ID != entry.ID {
		t.Fatalf("token not restored: %#v", got)
	}
}

func TestRecordingFailureReportUpdatesStatus(t *testing.T) {
	s := newRecordingTestServer(t)
	s.recordingTokens["failure-secret"] = &recordingUploadToken{ID: "failure-id", Serial: "device", ExpiresAt: time.Now().Add(time.Hour)}
	req := httptest.NewRequest(http.MethodPost, "/api/recording/fail", bytes.NewBufferString(`{"error":"系统音频不可用"}`))
	req.Header.Set("X-GoMirror-Upload-Token", "failure-secret")
	rr := httptest.NewRecorder()
	s.handleRecordingFail(rr, req)
	if rr.Code != 200 {
		t.Fatalf("fail report status=%d body=%s", rr.Code, rr.Body.String())
	}
	status := httptest.NewRecorder()
	s.handleRecordingStatus(status, httptest.NewRequest(http.MethodGet, "/api/recording/status?id=failure-id", nil))
	if !bytes.Contains(status.Body.Bytes(), []byte(`"state":"failed"`)) {
		t.Fatalf("failure state missing: %s", status.Body.String())
	}
}
