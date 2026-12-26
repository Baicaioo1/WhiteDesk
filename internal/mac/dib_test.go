package mac

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestPNGAndDIBRoundTrip(t *testing.T) {
	orig := image.NewNRGBA(image.Rect(0, 0, 7, 5))
	for y := 0; y < 5; y++ {
		for x := 0; x < 7; x++ {
			orig.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 30), G: uint8(y * 45), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, orig); err != nil {
		t.Fatal(err)
	}
	dib, err := PNGToDIB(buf.Bytes())
	if err != nil {
		t.Fatalf("PNGToDIB: %v", err)
	}
	png2, err := DIBToPNG(dib)
	if err != nil {
		t.Fatalf("DIBToPNG: %v", err)
	}
	got, err := png.Decode(bytes.NewReader(png2))
	if err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 5; y++ {
		for x := 0; x < 7; x++ {
			c1 := color.NRGBAModel.Convert(orig.At(x, y)).(color.NRGBA)
			c2 := color.NRGBAModel.Convert(got.At(x, y)).(color.NRGBA)
			if c1 != c2 {
				t.Fatalf("pixel (%d,%d) mismatch: got %+v want %+v", x, y, c2, c1)
			}
		}
	}
}

func TestPNGToDIBRejectsOversizedPayload(t *testing.T) {
	big := make([]byte, 16*1024*1024+1)
	if _, err := PNGToDIB(big); err == nil {
		t.Fatal("expected error for PNG > 16 MiB")
	}
	if _, err := PNGToDIB([]byte("not-a-png")); err == nil {
		t.Fatal("expected error for invalid PNG bytes")
	}
}
