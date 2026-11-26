package stream

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"testing"
)

type testSink struct {
	w, h   int
	config []byte
	frames [][]byte
	keys   []bool
	pts    []int64
}

func (s *testSink) Session(w, h int) error { s.w, s.h = w, h; return nil }
func (s *testSink) Config(b []byte) error  { s.config = append([]byte(nil), b...); return nil }
func (s *testSink) Frame(b []byte, key bool, pts int64) error {
	s.frames = append(s.frames, append([]byte(nil), b...))
	s.keys = append(s.keys, key)
	s.pts = append(s.pts, pts)
	return nil
}

func TestPumpScrcpyPacketMetadata(t *testing.T) {
	var data bytes.Buffer
	data.WriteString("h264")
	var header [12]byte
	binary.BigEndian.PutUint32(header[0:4], 0x80000000)
	binary.BigEndian.PutUint32(header[4:8], 1080)
	binary.BigEndian.PutUint32(header[8:12], 2400)
	data.Write(header[:])
	config := []byte{0, 0, 0, 1, 0x67, 0x64, 0, 0x1f, 0, 0, 0, 1, 0x68, 0xee, 0x3c, 0x80}
	binary.BigEndian.PutUint64(header[0:8], uint64(1)<<62)
	binary.BigEndian.PutUint32(header[8:12], uint32(len(config)))
	data.Write(header[:])
	data.Write(config)
	frame := []byte{0, 0, 0, 1, 0x65, 0x88, 0x84}
	binary.BigEndian.PutUint64(header[0:8], (uint64(1)<<61)|123456)
	binary.BigEndian.PutUint32(header[8:12], uint32(len(frame)))
	data.Write(header[:])
	data.Write(frame)

	sink := &testSink{}
	if err := PumpScrcpy(context.Background(), bytes.NewReader(data.Bytes()), sink); err == nil {
		t.Fatal("expected EOF after packets")
	}
	if sink.w != 1080 || sink.h != 2400 {
		t.Fatalf("session dimensions %dx%d", sink.w, sink.h)
	}
	if !bytes.Equal(sink.config, config) {
		t.Fatalf("config mismatch: %x", sink.config)
	}
	if len(sink.frames) != 1 || !sink.keys[0] || sink.pts[0] != 123456 || !bytes.Equal(sink.frames[0], frame) {
		t.Fatalf("frame packet not parsed: %#v", sink)
	}
}

func TestPumpScrcpyRejectsNonH264(t *testing.T) {
	if err := PumpScrcpy(context.Background(), bytes.NewReader([]byte("h265")), &testSink{}); err == nil {
		t.Fatal("expected codec error")
	}
}

func TestPumpScrcpyExplainsEOFBeforeCodecHeader(t *testing.T) {
	err := PumpScrcpy(context.Background(), bytes.NewReader(nil), &testSink{})
	if err == nil || !strings.Contains(err.Error(), "只收到 0/4 字节") {
		t.Fatalf("expected detailed EOF diagnostic, got %v", err)
	}
}
