package httpapi

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"testing"

	"gomirror/internal/scrcpy"
)

func TestWriteWSFrameParts(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	done := make(chan error, 1)
	go func() {
		done <- writeWSFrameParts(server, 2, []byte("frame-header"), []byte("h264-payload"))
	}()

	var header [2]byte
	if _, err := io.ReadFull(client, header[:]); err != nil {
		t.Fatal(err)
	}
	if header[0] != 0x82 || header[1] != 24 {
		t.Fatalf("unexpected websocket header: %v", header)
	}
	payload := make([]byte, 24)
	if _, err := io.ReadFull(client, payload); err != nil {
		t.Fatal(err)
	}
	if string(payload) != "frame-headerh264-payload" {
		t.Fatalf("unexpected payload: %q", payload)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestReadWSMessagesRepliesToPing(t *testing.T) {
	client, server := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer client.Close()
	defer server.Close()

	done := make(chan error, 1)
	go func() {
		done <- readWSMessages(ctx, server, &stream{}, &wsOutput{conn: server})
	}()

	payload := []byte("probe")
	mask := [4]byte{0x12, 0x34, 0x56, 0x78}
	frame := []byte{0x89, 0x80 | byte(len(payload)), mask[0], mask[1], mask[2], mask[3]}
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	writeDone := make(chan error, 1)
	go func() {
		_, err := client.Write(frame)
		writeDone <- err
	}()

	var header [2]byte
	if _, err := io.ReadFull(client, header[:]); err != nil {
		t.Fatalf("read pong header: %v", err)
	}
	if header[0] != 0x8a || header[1] != byte(len(payload)) {
		t.Fatalf("unexpected pong frame header: %v", header)
	}
	pong := make([]byte, len(payload))
	if _, err := io.ReadFull(client, pong); err != nil {
		t.Fatalf("read pong payload: %v", err)
	}
	if string(pong) != string(payload) {
		t.Fatalf("pong payload = %q, want %q", pong, payload)
	}
	if err := <-writeDone; err != nil {
		t.Fatalf("write ping: %v", err)
	}
	cancel()
	_ = client.Close()
	if err := <-done; err != nil {
		t.Fatalf("read loop after cancel: %v", err)
	}
}

func TestReadWSMessagesForwardsTouchToScrcpyAndAcknowledges(t *testing.T) {
	browser, server := net.Pipe()
	ctrlRead, ctrlWrite := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer browser.Close()
	defer server.Close()
	defer ctrlRead.Close()
	defer ctrlWrite.Close()

	st := &stream{
		serial:     "test-device",
		width:      1080,
		height:     2400,
		controller: &scrcpy.Controller{Conn: ctrlWrite},
	}
	done := make(chan error, 1)
	go func() { done <- readWSMessages(ctx, server, st, &wsOutput{conn: server}) }()

	command := []byte(`{"type":"touch","action":"down","seq":77,"x":369,"y":800,"width":738,"height":1600}`)
	mask := [4]byte{0x12, 0x34, 0x56, 0x78}
	frame := []byte{0x81, 0x80 | byte(len(command)), mask[0], mask[1], mask[2], mask[3]}
	for i, b := range command {
		frame = append(frame, b^mask[i%4])
	}
	writeDone := make(chan error, 1)
	go func() { _, err := browser.Write(frame); writeDone <- err }()

	// The 32-byte native scrcpy touch packet must use the generic finger ID -2.
	native := make([]byte, 32)
	if _, err := io.ReadFull(ctrlRead, native); err != nil {
		t.Fatalf("read native touch packet: %v", err)
	}
	if native[0] != 2 || native[1] != 0 {
		t.Fatalf("unexpected native touch header: %v", native[:2])
	}
	if got := binary.BigEndian.Uint64(native[2:10]); got != ^uint64(1) {
		t.Fatalf("scrcpy pointer ID = %#x, want generic finger -2", got)
	}
	if got := binary.BigEndian.Uint32(native[10:14]); got != 540 {
		t.Fatalf("mapped x = %d, want 540", got)
	}
	if got := binary.BigEndian.Uint32(native[14:18]); got != 1200 {
		t.Fatalf("mapped y = %d, want 1200", got)
	}
	if got := binary.BigEndian.Uint16(native[18:20]); got != 1080 {
		t.Fatalf("screen width = %d, want 1080", got)
	}
	if got := binary.BigEndian.Uint16(native[20:22]); got != 2400 {
		t.Fatalf("screen height = %d, want 2400", got)
	}

	// The browser must receive an ACK after the native packet was written.
	var wsHeader [2]byte
	if _, err := io.ReadFull(browser, wsHeader[:]); err != nil {
		t.Fatalf("read control acknowledgement header: %v", err)
	}
	if wsHeader[0] != 0x81 {
		t.Fatalf("unexpected acknowledgement opcode: %#x", wsHeader[0])
	}
	length := int(wsHeader[1] & 0x7f)
	if wsHeader[1]&0x80 != 0 || length >= 126 {
		t.Fatalf("unexpected acknowledgement frame length: %v", wsHeader)
	}
	ack := make([]byte, length)
	if _, err := io.ReadFull(browser, ack); err != nil {
		t.Fatalf("read control acknowledgement: %v", err)
	}
	var response struct {
		Type        string `json:"type"`
		Seq         uint32 `json:"seq"`
		CommandType string `json:"commandType"`
		Action      string `json:"action"`
	}
	if err := json.Unmarshal(ack, &response); err != nil {
		t.Fatalf("decode control acknowledgement: %v", err)
	}
	if response.Type != "control-ack" || response.Seq != 77 || response.CommandType != "touch" || response.Action != "down" {
		t.Fatalf("unexpected control acknowledgement: %#v", response)
	}
	if err := <-writeDone; err != nil {
		t.Fatalf("write browser command: %v", err)
	}
	cancel()
	_ = browser.Close()
	if err := <-done; err != nil {
		t.Fatalf("read loop after cancellation: %v", err)
	}
}
