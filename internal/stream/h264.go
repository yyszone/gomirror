// Package stream parses scrcpy's framed H.264 stream. The payload remains
// encoded end-to-end: Android MediaCodec encodes, browsers WebCodecs decode.
package stream

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
)

// Sink receives stream metadata, codec configuration and encoded access units.
// Config and Frame must consume or copy data before returning; the parser reuses
// its packet buffer to reduce per-frame allocations.
type Sink interface {
	Session(width, height int) error
	Config(data []byte) error
	Frame(data []byte, keyFrame bool, timestampUS int64) error
}

// PumpScrcpy reads the official scrcpy-server video channel. It validates the
// H.264 codec header, consumes session/frame metadata and streams one packet at
// a time to the sink. Memory usage is bounded by the largest single video AU.
func PumpScrcpy(ctx context.Context, r io.Reader, sink Sink) error {
	var codec [4]byte
	if n, err := io.ReadFull(r, codec[:]); err != nil {
		return fmt.Errorf("读取 scrcpy 视频编码头失败：只收到 %d/4 字节；Android scrcpy-server 可能已退出、ADB forward 方向不匹配，或手机 socket 尚未就绪：%w", n, err)
	}
	if string(codec[:]) != "h264" {
		return fmt.Errorf("手机返回不支持的视频编码：%q（当前只启用 H.264）", string(codec[:]))
	}
	// Reuse one access-unit buffer for the whole session. The sink is called
	// synchronously and must consume payload before returning, so this avoids
	// allocating a fresh multi-megabyte slice for every video frame.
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
			return fmt.Errorf("读取 scrcpy 视频帧头失败：%w", err)
		}

		first := binary.BigEndian.Uint32(header[:4])
		if first&0x80000000 != 0 { // PACKET_FLAG_SESSION
			width := int(binary.BigEndian.Uint32(header[4:8]))
			height := int(binary.BigEndian.Uint32(header[8:12]))
			if width <= 0 || height <= 0 || width > 16384 || height > 16384 {
				return fmt.Errorf("scrcpy 返回了无效的视频尺寸：%dx%d", width, height)
			}
			if err := sink.Session(width, height); err != nil {
				return err
			}
			continue
		}

		ptsAndFlags := binary.BigEndian.Uint64(header[:8])
		size := binary.BigEndian.Uint32(header[8:12])
		if size == 0 || size > 32<<20 {
			return fmt.Errorf("scrcpy 视频包长度异常：%d bytes", size)
		}
		if cap(payloadBuf) < int(size) {
			payloadBuf = make([]byte, int(size))
		}
		payload := payloadBuf[:int(size)]
		if _, err := io.ReadFull(r, payload); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("读取 scrcpy H.264 数据失败：%w", err)
		}
		if ptsAndFlags&(uint64(1)<<62) != 0 { // PACKET_FLAG_CONFIG
			if err := sink.Config(payload); err != nil {
				return err
			}
			continue
		}
		key := ptsAndFlags&(uint64(1)<<61) != 0 // PACKET_FLAG_KEY_FRAME
		pts := int64(ptsAndFlags & ((uint64(1) << 61) - 1))
		if err := sink.Frame(payload, key, pts); err != nil {
			return err
		}
	}
}
