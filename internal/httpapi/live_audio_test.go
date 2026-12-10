package httpapi

import (
	"os/exec"
	"testing"
	"time"
)

func TestLiveOpusDecoderProducesPCM(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	head := []byte{'O', 'p', 'u', 's', 'H', 'e', 'a', 'd', 1, 2, 0x38, 0x01, 0x80, 0xbb, 0, 0, 0, 0, 0}
	pcm := make(chan []byte, 8)
	decoder, err := newLiveOpusDecoder(ffmpeg, head, func(b []byte) {
		select {
		case pcm <- b:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if err := decoder.WritePacket([]byte{0xf8, 0xff, 0xfe}, int64(i)*20_000); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.After(5 * time.Second)
	select {
	case b := <-pcm:
		if len(b) == 0 {
			t.Fatal("empty PCM")
		}
	case <-deadline:
		decoder.Close()
		t.Fatal("FFmpeg did not emit PCM from live Ogg Opus input")
	}
	decoder.Close()
}
