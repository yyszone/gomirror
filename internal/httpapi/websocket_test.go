package httpapi

import (
	"io"
	"net"
	"testing"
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
