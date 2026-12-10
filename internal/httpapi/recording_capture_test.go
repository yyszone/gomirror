package httpapi

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestOggOpusWriterProducesReadableContainer(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "audio.ogg")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	head := []byte{'O', 'p', 'u', 's', 'H', 'e', 'a', 'd', 1, 2, 0x38, 0x01, 0x80, 0xbb, 0, 0, 0, 0, 0}
	w := newOggOpusWriter(f, head)
	// A compact valid Opus silence packet (20 ms).
	if err := w.WritePacket([]byte{0xf8, 0xff, 0xfe}, 0); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffprobe", "-v", "error", "-select_streams", "a:0", "-show_entries", "stream=codec_name,sample_rate,channels", "-of", "default=noprint_wrappers=1", path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe cannot read generated Ogg Opus: %v: %s", err, out)
	}
	if len(out) == 0 {
		t.Fatal("ffprobe returned no audio stream metadata")
	}
}

func TestFFmpegMuxesH264AndOggOpusToMP4(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	dir := t.TempDir()
	video := filepath.Join(dir, "test.h264")
	cmd := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "color=c=black:s=320x240:r=30:d=1", "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-f", "h264", video)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate test H264: %v: %s", err, out)
	}
	audio := filepath.Join(dir, "test.ogg")
	f, err := os.Create(audio)
	if err != nil {
		t.Fatal(err)
	}
	head := []byte{'O', 'p', 'u', 's', 'H', 'e', 'a', 'd', 1, 2, 0x38, 0x01, 0x80, 0xbb, 0, 0, 0, 0, 0}
	w := newOggOpusWriter(f, head)
	for i := 0; i < 50; i++ {
		if err := w.WritePacket([]byte{0xf8, 0xff, 0xfe}, int64(i)*20_000); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "out.mp4")
	cmd = exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y", "-fflags", "+genpts", "-f", "h264", "-framerate", "30", "-i", video, "-i", audio, "-map", "0:v:0", "-map", "1:a:0", "-c:v", "copy", "-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart", outPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mux H264 + Opus: %v: %s", err, out)
	}
	cmd = exec.Command(ffprobe, "-v", "error", "-show_entries", "stream=codec_type,codec_name", "-of", "csv=p=0", outPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe MP4: %v: %s", err, out)
	}
	if !bytes.Contains(out, []byte("video")) || !bytes.Contains(out, []byte("audio")) {
		t.Fatalf("MP4 does not contain both tracks: %s", out)
	}
}
