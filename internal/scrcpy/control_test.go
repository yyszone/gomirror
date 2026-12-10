package scrcpy

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"unicode/utf8"
)

func capture(t *testing.T, send func(*Controller) error) []byte {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	got := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(io.LimitReader(server, 1<<20)); got <- b }()
	if err := send(&Controller{Conn: client}); err != nil {
		t.Fatal(err)
	}
	_ = client.Close()
	return <-got
}

func TestTouchMessage(t *testing.T) {
	b := capture(t, func(c *Controller) error { return c.Touch(0, 120, 640, 1080, 2400) })
	if len(b) != 32 || b[0] != 2 || b[1] != 0 {
		t.Fatalf("bad touch message: %v", b)
	}
	if binary.BigEndian.Uint64(b[2:10]) != ^uint64(1) {
		t.Fatalf("bad generic-finger pointer id: got %#x want %#x", binary.BigEndian.Uint64(b[2:10]), ^uint64(1))
	}
	if binary.BigEndian.Uint32(b[10:14]) != 120 || binary.BigEndian.Uint32(b[14:18]) != 640 {
		t.Fatalf("bad coordinates: %v", b[10:18])
	}
	if binary.BigEndian.Uint16(b[18:20]) != 1080 || binary.BigEndian.Uint16(b[20:22]) != 2400 {
		t.Fatalf("bad dimensions: %v", b[18:22])
	}
}

func TestPointerIDConstants(t *testing.T) {
	// scrcpy reserves -1 for a mouse pointer and -2 for a generic finger.
	if pointerMouse != ^uint64(0) {
		t.Fatalf("mouse pointer ID = %#x, want -1", pointerMouse)
	}
	if pointerGenericFinger != ^uint64(1) {
		t.Fatalf("generic finger pointer ID = %#x, want -2", pointerGenericFinger)
	}
}

func TestKeyMessage(t *testing.T) {
	b := capture(t, func(c *Controller) error { return c.Key(0, 29, 1) })
	if len(b) != 14 || b[0] != 0 || b[1] != 0 || binary.BigEndian.Uint32(b[2:6]) != 29 || binary.BigEndian.Uint32(b[10:14]) != 1 {
		t.Fatalf("bad key packet: %v", b)
	}
}

func TestKeyRepeatMessage(t *testing.T) {
	b := capture(t, func(c *Controller) error { return c.KeyRepeat(0, 29, 3, 1) })
	if len(b) != 14 || binary.BigEndian.Uint32(b[6:10]) != 3 || binary.BigEndian.Uint32(b[10:14]) != 1 {
		t.Fatalf("bad repeated key packet: %v", b)
	}
}

func TestTextUTF8Truncation(t *testing.T) {
	input := strings.Repeat("中", 200)
	b := capture(t, func(c *Controller) error { return c.Text(input) })
	if binary.BigEndian.Uint32(b[1:5]) != 300 || !utf8.Valid(b[5:]) || len(b[5:]) != 300 {
		t.Fatalf("bad UTF-8 payload len=%d", len(b))
	}
}

func TestClipboardSet(t *testing.T) {
	b := capture(t, func(c *Controller) error { return c.SetClipboard(3, "hello", true) })
	if len(b) != 19 || b[0] != 9 || b[9] != 1 || binary.BigEndian.Uint32(b[10:14]) != 5 || !bytes.Equal(b[14:], []byte("hello")) {
		t.Fatalf("bad clipboard message: %v", b)
	}
}
