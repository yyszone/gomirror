package httpapi

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"sync"
)

// liveOpusDecoder converts the scrcpy Opus stream to PCM on the server. This
// keeps browser playback working on plain HTTP LAN pages where WebCodecs is
// intentionally unavailable (it is a secure-context API).
type liveOpusDecoder struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	ogg     *oggOpusWriter
	closed  bool
	cancel  context.CancelFunc
	onPCM   func([]byte)
	readErr chan error
}

func newLiveOpusDecoder(ffmpeg string, opusHead []byte, onPCM func([]byte)) (*liveOpusDecoder, error) {
	if ffmpeg == "" {
		return nil, errors.New("FFmpeg 未安装，无法提供 HTTP 兼容音频播放")
	}
	if len(opusHead) < 19 || string(opusHead[:8]) != "OpusHead" {
		return nil, errors.New("scrcpy OpusHead 无效")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, ffmpeg,
		"-hide_banner", "-loglevel", "error", "-fflags", "+nobuffer",
		"-f", "ogg", "-i", "pipe:0", "-vn", "-ac", "2", "-ar", "48000",
		"-c:a", "pcm_s16le", "-f", "s16le", "pipe:1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	d := &liveOpusDecoder{cmd: cmd, stdin: stdin, cancel: cancel, onPCM: onPCM, readErr: make(chan error, 1)}
	d.ogg = newOggOpusWriter(stdin, opusHead)
	go func() {
		// 20 ms of stereo 48 kHz signed 16-bit PCM per WebSocket packet.
		const chunk = 960 * 2 * 2
		buf := make([]byte, chunk)
		for {
			n, readErr := io.ReadFull(stdout, buf)
			if n > 0 {
				pcm := append([]byte(nil), buf[:n-n%4]...)
				if len(pcm) > 0 && d.onPCM != nil {
					d.onPCM(pcm)
				}
			}
			if readErr != nil {
				d.readErr <- readErr
				return
			}
		}
	}()
	go func() {
		// Drain stderr so FFmpeg cannot block on a full pipe.
		_, _ = io.Copy(io.Discard, stderr)
	}()
	go func() { _ = cmd.Wait() }()
	return d, nil
}

func (d *liveOpusDecoder) WritePacket(packet []byte, ptsUS int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.ogg == nil {
		return errors.New("实时音频解码器已关闭")
	}
	return d.ogg.WritePacket(packet, ptsUS)
}

func (d *liveOpusDecoder) Close() {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	if d.ogg != nil {
		_ = d.ogg.Close()
		d.ogg = nil
	}
	_ = d.stdin.Close()
	d.mu.Unlock()
	d.cancel()
}
