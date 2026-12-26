package codec

import (
	"encoding/binary"
	"testing"
)

func TestDecodeRejectsInvalidDimsAndPixelBomb(t *testing.T) {
	if _, err := Decode([]byte{0, 0}, 0, 100); err == nil {
		t.Fatal("expected error for zero fbW")
	}
	// Craft 4 overlapping 100x100 rects => 40,000 pixels > 2 * 100 * 100 = 20,000 limit
	buf := make([]byte, 2+4*13)
	binary.LittleEndian.PutUint16(buf[0:], 4)
	off := 2
	for i := 0; i < 4; i++ {
		binary.LittleEndian.PutUint16(buf[off:], 0)
		binary.LittleEndian.PutUint16(buf[off+2:], 0)
		binary.LittleEndian.PutUint16(buf[off+4:], 100)
		binary.LittleEndian.PutUint16(buf[off+6:], 100)
		buf[off+8] = EncLossless
		binary.LittleEndian.PutUint32(buf[off+9:], 0)
		off += 13
	}
	if _, err := Decode(buf, 100, 100); err == nil {
		t.Fatal("expected aggregate pixel limit error")
	}
}

func FuzzCodecDecode(f *testing.F) {
	f.Add([]byte{0, 0}, 64, 64)
	f.Add([]byte{1, 0, 0, 0, 0, 0, 10, 0, 10, 0, 1, 0, 0, 0, 0}, 64, 64)
	f.Fuzz(func(t *testing.T, data []byte, fbW, fbH int) {
		if fbW > 2048 || fbH > 2048 {
			return
		}
		_, _ = Decode(data, fbW, fbH)
	})
}
