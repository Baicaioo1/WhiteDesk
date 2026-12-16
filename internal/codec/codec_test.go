package codec

import (
	"math/rand"
	"testing"

	"landesk/internal/proto"
)

func TestRoundTripModes(t *testing.T) {
	w, h := 333, 211 // not tile aligned
	src := make([]byte, w*h*4)
	rand.Read(src)
	for _, mode := range []int{proto.ModeAuto, proto.ModeLossless, proto.ModeBalanced} {
		enc := NewEncoder(w, h, mode)
		fb := make([]byte, w*h*4)
		for i := 0; i < refineFrames+2; i++ {
			p, err := enc.Encode(src, false)
			if err != nil {
				t.Fatal(err)
			}
			if p == nil {
				continue
			}
			patches, err := Decode(p, w, h)
			if err != nil {
				t.Fatal(err)
			}
			Blit(fb, w, patches)
		}
		if mode == proto.ModeBalanced {
			continue // lossy only
		}
		for i := 0; i < len(src); i += 4 {
			if src[i] != fb[i] || src[i+1] != fb[i+1] || src[i+2] != fb[i+2] {
				t.Fatalf("mode %d: pixel %d differs", mode, i/4)
			}
		}
		if p, _ := enc.Encode(src, false); p != nil {
			t.Fatalf("mode %d: static screen should produce no frame", mode)
		}
	}
}

func TestDecodeRejectsOutOfBounds(t *testing.T) {
	enc := NewEncoder(128, 128, proto.ModeLossless)
	p, _ := enc.Encode(make([]byte, 128*128*4), false)
	if _, err := Decode(p, 64, 64); err == nil {
		t.Fatal("expected bounds error")
	}
	if _, err := Decode([]byte{5, 0, 1}, 64, 64); err == nil {
		t.Fatal("expected truncation error")
	}
}

func BenchmarkDecode1080pJPEG(b *testing.B) {
	w, h := 1920, 1080
	pix := make([]byte, w*h*4)
	for i := range pix {
		if (i/4)%37 < 3 {
			pix[i] = byte(rand.Intn(256))
		} else {
			pix[i] = 200
		}
	}
	p, _ := NewEncoder(w, h, proto.ModeBalanced).Encode(pix, false)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Decode(p, w, h); err != nil {
			b.Fatal(err)
		}
	}
}
