package httpapi

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gomirror/internal/app"
)

func TestSharedStreamViewerQueueIsBoundedAndTimestamped(t *testing.T) {
	if streamViewerQueueSize != 12 {
		t.Fatalf("viewer queue size=%d, want 12 for bounded low latency", streamViewerQueueSize)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ds := &deviceStream{ctx: ctx, profile: "smooth", viewers: make(map[*streamViewer]struct{})}
	v := &streamViewer{queue: make(chan streamPacket, streamViewerQueueSize)}
	if _, _, err := ds.addViewer(v); err != nil {
		t.Fatal(err)
	}
	ds.broadcast(streamPacket{opcode: 2, flags: 2, data: []byte{1, 2, 3}})
	select {
	case p := <-v.queue:
		if p.enqueuedAt.IsZero() {
			t.Fatal("video packet enqueue timestamp was not set")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for queued frame")
	}
}

func TestSharedDeviceStreamFansOutVideoToMultipleBrowsers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ds := &deviceStream{ctx: ctx, profile: "quality", viewers: make(map[*streamViewer]struct{})}
	v1 := &streamViewer{queue: make(chan streamPacket, 8)}
	v2 := &streamViewer{queue: make(chan streamPacket, 8)}
	if _, _, err := ds.addViewer(v1); err != nil {
		t.Fatal(err)
	}
	if count, _, err := ds.addViewer(v2); err != nil || count != 2 {
		t.Fatalf("add second viewer: count=%d err=%v", count, err)
	}

	packet := streamPacket{opcode: 2, flags: 2, pts: 1234, data: []byte{0, 0, 0, 1, 0x65}}
	ds.broadcast(packet)
	for i, viewer := range []*streamViewer{v1, v2} {
		select {
		case got := <-viewer.queue:
			if got.opcode != 2 || got.flags != 2 || got.pts != 1234 || string(got.data) != string(packet.data) {
				t.Fatalf("viewer %d received unexpected packet: %+v", i+1, got)
			}
		default:
			t.Fatalf("viewer %d did not receive shared frame", i+1)
		}
	}
}

func TestLateViewerReceivesMetadataConfigAndLatestKeyFrame(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ds := &deviceStream{ctx: ctx, profile: "quality", viewers: make(map[*streamViewer]struct{})}
	ds.broadcast(streamPacket{opcode: 2, flags: 4, data: []byte{0, 0, 4, 56, 0, 0, 6, 64}})
	ds.broadcast(streamPacket{opcode: 2, flags: 1, data: []byte{1, 100, 0, 31}})
	ds.broadcast(streamPacket{opcode: 2, flags: 2, pts: 9, data: []byte{0, 0, 0, 1, 0x65}})
	viewer := &streamViewer{queue: make(chan streamPacket, 8)}
	if count, _, err := ds.addViewer(viewer); err != nil || count != 1 {
		t.Fatalf("add late viewer: count=%d err=%v", count, err)
	}
	wantFlags := []byte{4, 1, 2}
	for i, want := range wantFlags {
		got := <-viewer.queue
		if got.flags != want {
			t.Fatalf("snapshot packet %d flags=%d, want %d", i, got.flags, want)
		}
	}
}

func TestSharedDeviceStreamTouchLease(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ds := &deviceStream{ctx: ctx, viewers: make(map[*streamViewer]struct{})}
	v1 := &streamViewer{}
	v2 := &streamViewer{}
	if err := ds.acquireTouch(v1); err != nil {
		t.Fatal(err)
	}
	if err := ds.acquireTouch(v2); err == nil {
		t.Fatal("second browser should not steal an active finger gesture")
	}
	if !ds.ownsTouch(v1) || ds.ownsTouch(v2) {
		t.Fatal("touch lease owner is incorrect")
	}
	ds.releaseTouch(v1)
	if err := ds.acquireTouch(v2); err != nil {
		t.Fatalf("second browser could not acquire released touch lease: %v", err)
	}
}

func TestAutomaticProfilePrefersQualityOnLANAndSmoothRemotely(t *testing.T) {
	if got := resolveRequestedStreamProfile("auto", true); got != "quality" {
		t.Fatalf("LAN auto profile=%q, want quality", got)
	}
	if got := resolveRequestedStreamProfile("auto", false); got != "smooth" {
		t.Fatalf("remote auto profile=%q, want smooth", got)
	}
	if got := resolveRequestedStreamProfile("balanced", true); got != "balanced" {
		t.Fatalf("manual profile unexpectedly changed: %q", got)
	}
}

func TestLANAutoViewerPromotesOnlyAutomaticallyManagedSharedStream(t *testing.T) {
	if !shouldPromoteAutoLANProfile("smooth", true, true, true) {
		t.Fatal("LAN auto viewer should promote an auto-managed smooth stream to quality")
	}
	if shouldPromoteAutoLANProfile("balanced", false, true, true) {
		t.Fatal("LAN auto viewer must not override a manual device-wide choice")
	}
	if shouldPromoteAutoLANProfile("quality", true, true, true) {
		t.Fatal("quality stream must not be restarted")
	}
	if shouldPromoteAutoLANProfile("smooth", true, true, false) {
		t.Fatal("WAN viewer must not upgrade/downgrade the shared profile")
	}
}

func TestIsLANRequest(t *testing.T) {
	lan := httptest.NewRequest("GET", "http://gomirror.local/ws/stream", nil)
	lan.RemoteAddr = "192.168.31.88:51000"
	if !isLANRequest(lan) {
		t.Fatal("private LAN IPv4 client should be classified as LAN")
	}
	ula := httptest.NewRequest("GET", "http://gomirror.local/ws/stream", nil)
	ula.RemoteAddr = "[fd12:3456:789a::88]:51000"
	if !isLANRequest(ula) {
		t.Fatal("IPv6 ULA client should be classified as LAN")
	}
	wan := httptest.NewRequest("GET", "http://gomirror.local/ws/stream", nil)
	wan.RemoteAddr = "8.8.8.8:51000"
	if isLANRequest(wan) {
		t.Fatal("public IPv4 client should not be classified as LAN")
	}
}

func TestServeWebInjectsBuildVersionIntoFrontend(t *testing.T) {
	s := &Server{}
	r := httptest.NewRequest("GET", "http://gomirror.local/assets/app.js", nil)
	w := httptest.NewRecorder()
	s.serveWeb(w, r)
	if w.Code != 200 {
		t.Fatalf("serve app.js status=%d", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, "__GOMIRROR_VERSION__") {
		t.Fatal("frontend still contains unexpanded build version marker")
	}
	if !strings.Contains(body, "const CLIENT_BUILD_VERSION = '"+app.Info().Version+"'") {
		t.Fatal("frontend does not contain the backend build version")
	}
}

func appVersionForTest() string {
	return app.Info().Version
}

func TestSlowViewerQueueDropsDeltasUntilNextKeyframe(t *testing.T) {
	d := &deviceStream{}
	v := &streamViewer{queue: make(chan streamPacket, 4)}
	d.latestMeta = &streamPacket{opcode: 2, flags: 4, data: []byte("meta")}
	d.latestConfig = &streamPacket{opcode: 2, flags: 1, data: []byte("config")}

	for i := 0; i < cap(v.queue); i++ {
		v.queue <- streamPacket{opcode: 2, data: []byte("stale-delta")}
	}
	d.enqueueViewerLocked(v, streamPacket{opcode: 2, data: []byte("new-delta")})
	if !v.waitingKey {
		t.Fatal("viewer should wait for a keyframe after queue overflow")
	}
	if got := len(v.queue); got != 3 {
		t.Fatalf("queue should contain gap signal, metadata and config, got %d packets", got)
	}
	if first := <-v.queue; first.opcode != 1 || string(first.data) != `{"type":"stream-gap"}` {
		t.Fatalf("first recovery packet should signal stream gap, got %+v", first)
	}
	d.enqueueViewerLocked(v, streamPacket{opcode: 2, data: []byte("another-delta")})
	if got := len(v.queue); got != 2 {
		t.Fatalf("delta frame should be skipped while waiting for IDR, queue=%d", got)
	}
	d.enqueueViewerLocked(v, streamPacket{opcode: 2, flags: 2, data: []byte("idr")})
	if v.waitingKey {
		t.Fatal("viewer should leave keyframe wait after receiving IDR")
	}
	if got := len(v.queue); got != 3 {
		t.Fatalf("expected metadata, config and IDR, got %d packets", got)
	}
}

func TestSlowViewerQueueKeepsCurrentKeyframeOnOverflow(t *testing.T) {
	d := &deviceStream{}
	v := &streamViewer{queue: make(chan streamPacket, 4)}
	d.latestMeta = &streamPacket{opcode: 2, flags: 4, data: []byte("meta")}
	d.latestConfig = &streamPacket{opcode: 2, flags: 1, data: []byte("config")}
	for i := 0; i < cap(v.queue); i++ {
		v.queue <- streamPacket{opcode: 2, data: []byte("stale-delta")}
	}
	d.enqueueViewerLocked(v, streamPacket{opcode: 2, flags: 2, data: []byte("idr")})
	if v.waitingKey {
		t.Fatal("current IDR should immediately restore decoding")
	}
	if got := len(v.queue); got != 4 {
		t.Fatalf("expected gap signal, metadata, config and current IDR, got %d packets", got)
	}
}
