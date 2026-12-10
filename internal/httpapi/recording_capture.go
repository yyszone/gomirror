package httpapi

import (
	"encoding/binary"
	"errors"
	"io"
	"time"
)

// Ogg pages are emitted per Opus packet.
// This writer is used by live_audio.go for real-time audio decoding.
// It is not used for screen recording.
type oggOpusWriter struct {
	w       io.Writer
	serial  uint32
	seq     uint32
	preSkip uint64
	closed  bool
}

func newOggOpusWriter(w io.Writer, head []byte) *oggOpusWriter {
	o := &oggOpusWriter{
		w:       w,
		serial:  uint32(time.Now().UnixNano()),
		preSkip: uint64(binary.LittleEndian.Uint16(head[10:12])),
	}

	o.page(head, 0, 2)

	vendor := []byte("GoMirror")
	tags := make([]byte, 8+4+len(vendor)+4)
	copy(tags, "OpusTags")
	binary.LittleEndian.PutUint32(tags[8:12], uint32(len(vendor)))
	copy(tags[12:], vendor)

	o.page(tags, 0, 0)
	return o
}

func (o *oggOpusWriter) page(packet []byte, granule uint64, flags byte) error {
	segments := make([]byte, 0, 2)
	left := len(packet)

	for left >= 255 {
		segments = append(segments, 255)
		left -= 255
	}
	segments = append(segments, byte(left))

	if len(segments) > 255 {
		return errors.New("Opus packet exceeds Ogg page limit")
	}

	page := make([]byte, 27+len(segments)+len(packet))
	copy(page, "OggS")
	page[4] = 0
	page[5] = flags

	binary.LittleEndian.PutUint64(page[6:14], granule)
	binary.LittleEndian.PutUint32(page[14:18], o.serial)
	binary.LittleEndian.PutUint32(page[18:22], o.seq)
	o.seq++

	page[26] = byte(len(segments))
	copy(page[27:], segments)
	copy(page[27+len(segments):], packet)

	binary.LittleEndian.PutUint32(page[22:26], oggCRC(page))

	_, err := o.w.Write(page)
	return err
}

func (o *oggOpusWriter) WritePacket(packet []byte, ptsUS int64) error {
	if o.closed {
		return errors.New("Ogg writer already closed")
	}
	if len(packet) == 0 {
		return nil
	}

	duration := opusPacketSamples(packet)
	granule := uint64(0)

	if ptsUS > 0 {
		granule = uint64(ptsUS) * 48 / 1000
	}

	granule += uint64(duration)

	if granule < o.preSkip {
		granule = o.preSkip
	}

	return o.page(packet, granule, 0)
}

func (o *oggOpusWriter) Close() error {
	if o.closed {
		return nil
	}

	o.closed = true
	return o.page([]byte{}, ^uint64(0), 4)
}

func opusPacketSamples(p []byte) int {
	if len(p) == 0 {
		return 960
	}

	c := int(p[0] >> 3)
	var frame int

	switch {
	case c < 12:
		frame = []int{480, 960, 1920, 2880}[c&3]
	case c < 16:
		frame = []int{480, 960}[c&1]
	default:
		frame = []int{120, 240, 480, 960}[c&3]
	}

	count := 1

	switch p[0] & 3 {
	case 1, 2:
		count = 2
	case 3:
		if len(p) > 1 {
			count = int(p[1] & 0x3f)
		}
	}

	if count < 1 {
		count = 1
	}
	if count > 48 {
		count = 48
	}

	return frame * count
}

func oggCRC(p []byte) uint32 {
	var crc uint32

	for _, b := range p {
		crc ^= uint32(b) << 24

		for i := 0; i < 8; i++ {
			if crc&0x80000000 != 0 {
				crc = (crc << 1) ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}

	return crc
}
