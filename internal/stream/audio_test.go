package stream

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"
)

type audioCapture struct {
	codec   string
	config  []byte
	packets [][]byte
	pts     []int64
}

func (a *audioCapture) AudioConfig(codec string, p []byte) error {
	a.codec = codec
	a.config = append([]byte(nil), p...)
	return nil
}
func (a *audioCapture) AudioPacket(codec string, p []byte, pts int64) error {
	a.codec = codec
	a.packets = append(a.packets, append([]byte(nil), p...))
	a.pts = append(a.pts, pts)
	return nil
}
func appendAudioFrame(b *bytes.Buffer, pts uint64, payload []byte) {
	var h [12]byte
	binary.BigEndian.PutUint64(h[:8], pts)
	binary.BigEndian.PutUint32(h[8:], uint32(len(payload)))
	b.Write(h[:])
	b.Write(payload)
}
func TestPumpScrcpyAudioOpus(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("opus")
	appendAudioFrame(&b, uint64(1)<<62, []byte("OpusHead"))
	appendAudioFrame(&b, 96000, []byte{1, 2, 3})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := &audioCapture{}
	// EOF after the valid packets is expected; the sink must have received both.
	err := PumpScrcpyAudio(ctx, &b, sink)
	if err == nil {
		t.Fatal("expected EOF")
	}
	if sink.codec != "opus" || string(sink.config) != "OpusHead" {
		t.Fatalf("unexpected config: %#v", sink)
	}
	if len(sink.packets) != 1 || sink.pts[0] != 96000 || !bytes.Equal(sink.packets[0], []byte{1, 2, 3}) {
		t.Fatalf("unexpected packets: %#v", sink)
	}
}
func TestPumpScrcpyAudioDisabled(t *testing.T) {
	var b bytes.Buffer
	b.Write([]byte{0, 0, 0, 0})
	err := PumpScrcpyAudio(context.Background(), &b, &audioCapture{})
	if !errors.Is(err, ErrAudioDisabled) {
		t.Fatalf("got %v", err)
	}
}
