package scrcpy

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	controlKeycode      = 0
	controlText         = 1
	controlTouch        = 2
	controlScroll       = 3
	controlBackOrScreen = 4
	controlNotify       = 5
	controlSettings     = 6
	controlCollapse     = 7
	controlGetClipboard = 8
	controlSetClipboard = 9
	controlDisplayPower = 10
	controlRotate       = 11
	// These IDs are part of scrcpy's public control protocol:
	// -1 is reserved for a mouse pointer, -2 for a generic finger, and -3
	// for an additional virtual finger. A touch-screen gesture MUST use -2.
	// Using -1 makes scrcpy treat the event as a mouse event and can result in
	// taps/swipes being ignored on Android devices.
	pointerMouse         = ^uint64(0) // -1
	pointerGenericFinger = ^uint64(1) // -2
)

// Controller serializes messages sent through scrcpy's native control socket.
// A mutex is required because browser pointer and keyboard events can arrive
// from independent callbacks.
type Controller struct {
	Conn net.Conn
	mu   sync.Mutex
}

// ReplaceConn swaps the underlying control socket without changing the shared
// Controller pointer held by connected browser viewers. It waits for any
// in-flight control packet before installing the new socket.
func (c *Controller) ReplaceConn(conn net.Conn) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.Conn = conn
	c.mu.Unlock()
}

func (c *Controller) send(p []byte) error {
	if c == nil {
		return errors.New("scrcpy 控制通道未连接")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Conn == nil {
		return errors.New("scrcpy 控制通道未连接")
	}
	// The scrcpy control socket is a local ADB-forwarded TCP connection. A
	// stalled write should not freeze pointer handling for several seconds.
	// Always clear the deadline afterwards because net.Conn deadlines persist.
	_ = c.Conn.SetWriteDeadline(time.Now().Add(1200 * time.Millisecond))
	defer c.Conn.SetWriteDeadline(time.Time{})
	return writeAll(c.Conn, p)
}

func (c *Controller) Key(action byte, keyCode uint32, metaState uint32) error {
	return c.KeyRepeat(action, keyCode, 0, metaState)
}

func (c *Controller) KeyRepeat(action byte, keyCode uint32, repeat uint32, metaState uint32) error {
	p := make([]byte, 14)
	p[0], p[1] = controlKeycode, action
	binary.BigEndian.PutUint32(p[2:6], keyCode)
	binary.BigEndian.PutUint32(p[6:10], repeat)
	binary.BigEndian.PutUint32(p[10:14], metaState)
	return c.send(p)
}

func (c *Controller) Text(text string) error {
	if len(text) > 300 {
		text = truncateUTF8(text, 300)
	}
	p := make([]byte, 5+len(text))
	p[0] = controlText
	binary.BigEndian.PutUint32(p[1:5], uint32(len(text)))
	copy(p[5:], text)
	return c.send(p)
}

func (c *Controller) Touch(action byte, x, y, screenW, screenH int) error {
	if screenW < 1 || screenH < 1 {
		return errors.New("手机屏幕尺寸无效")
	}
	p := make([]byte, 32)
	p[0], p[1] = controlTouch, action
	binary.BigEndian.PutUint64(p[2:10], pointerGenericFinger)
	binary.BigEndian.PutUint32(p[10:14], uint32(int32(x)))
	binary.BigEndian.PutUint32(p[14:18], uint32(int32(y)))
	binary.BigEndian.PutUint16(p[18:20], uint16(clamp16(screenW)))
	binary.BigEndian.PutUint16(p[20:22], uint16(clamp16(screenH)))
	pressure := uint16(0)
	if action == 0 || action == 2 {
		pressure = 0xffff
	}
	binary.BigEndian.PutUint16(p[22:24], pressure)
	// actionButton and buttons remain zero for finger input.
	return c.send(p)
}

func (c *Controller) Scroll(x, y, screenW, screenH int, hScroll, vScroll float64) error {
	if screenW < 1 || screenH < 1 {
		return errors.New("手机屏幕尺寸无效")
	}
	p := make([]byte, 21)
	p[0] = controlScroll
	binary.BigEndian.PutUint32(p[1:5], uint32(int32(x)))
	binary.BigEndian.PutUint32(p[5:9], uint32(int32(y)))
	binary.BigEndian.PutUint16(p[9:11], uint16(clamp16(screenW)))
	binary.BigEndian.PutUint16(p[11:13], uint16(clamp16(screenH)))
	binary.BigEndian.PutUint16(p[13:15], uint16(int16(floatToI16(hScroll/16))))
	binary.BigEndian.PutUint16(p[15:17], uint16(int16(floatToI16(vScroll/16))))
	// buttons = 0
	return c.send(p)
}

func (c *Controller) Empty(kind byte) error  { return c.send([]byte{kind}) }
func (c *Controller) Back(action byte) error { return c.send([]byte{controlBackOrScreen, action}) }
func (c *Controller) DisplayPower(on bool) error {
	v := byte(0)
	if on {
		v = 1
	}
	return c.send([]byte{controlDisplayPower, v})
}
func (c *Controller) GetClipboard(copyKey byte) error {
	return c.send([]byte{controlGetClipboard, copyKey})
}
func (c *Controller) SetClipboard(sequence uint64, text string, paste bool) error {
	if len(text) > (256<<10)-14 {
		text = truncateUTF8(text, (256<<10)-14)
	}
	p := make([]byte, 14+len(text))
	p[0] = controlSetClipboard
	binary.BigEndian.PutUint64(p[1:9], sequence)
	if paste {
		p[9] = 1
	}
	binary.BigEndian.PutUint32(p[10:14], uint32(len(text)))
	copy(p[14:], text)
	return c.send(p)
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}
func clamp16(v int) int {
	if v < 1 {
		return 1
	}
	if v > 65535 {
		return 65535
	}
	return v
}
func floatToI16(v float64) int32 {
	if v < -1 {
		v = -1
	}
	if v > 1 {
		v = 1
	}
	return int32(math.Round(v * 32767))
}
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.ValidString(s[:max]) {
		max--
	}
	return s[:max]
}
