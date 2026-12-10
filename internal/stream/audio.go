// Package stream parses the framed scrcpy audio stream.
package stream

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

var ErrAudioDisabled = errors.New("scrcpy audio stream disabled by Android")

// AudioSink receives codec initialization data and encoded packets.
// Payload slices are valid only until the callback returns.
type AudioSink interface {
	AudioConfig(codec string, data []byte) error
	AudioPacket(codec string, data []byte, timestampUS int64) error
}

// PumpScrcpyAudio reads the scrcpy audio socket. v5.x uses the same 12-byte
// frame envelope as video; unlike video, audio has no session-size packets.
func PumpScrcpyAudio(ctx context.Context, r io.Reader, sink AudioSink) error {
	var codecID [4]byte
	if n, err := io.ReadFull(r, codecID[:]); err != nil {
		return fmt.Errorf("读取 scrcpy 音频编码头失败：收到 %d/4 字节：%w", n, err)
	}
	if binary.BigEndian.Uint32(codecID[:]) == 0 {
		return ErrAudioDisabled
	}
	codec := string(codecID[:])
	if codec != "opus" {
		return fmt.Errorf("暂不支持 scrcpy 音频编码 %q（当前启用 Opus）", codec)
	}
	var payloadBuf []byte
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		var header [12]byte
		if _, err := io.ReadFull(r, header[:]); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("读取 scrcpy 音频帧头失败：%w", err)
		}
		ptsAndFlags := binary.BigEndian.Uint64(header[:8])
		size := binary.BigEndian.Uint32(header[8:12])
		if size == 0 || size > 1<<20 {
			return fmt.Errorf("scrcpy 音频包长度异常：%d bytes", size)
		}
		if cap(payloadBuf) < int(size) {
			payloadBuf = make([]byte, int(size))
		}
		payload := payloadBuf[:int(size)]
		if _, err := io.ReadFull(r, payload); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("读取 scrcpy Opus 数据失败：%w", err)
		}
		if ptsAndFlags&(uint64(1)<<62) != 0 {
			if err := sink.AudioConfig(codec, payload); err != nil {
				return err
			}
			continue
		}
		pts := int64(ptsAndFlags & ((uint64(1) << 61) - 1))
		if err := sink.AudioPacket(codec, payload, pts); err != nil {
			return err
		}
	}
}
