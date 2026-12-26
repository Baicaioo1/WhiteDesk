package mac

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
)

// DIBToPNG converts a Windows CF_DIB (BITMAPINFOHEADER + 24/32-bit BGR/BGRA
// pixels) into PNG bytes for macOS NSPasteboard.
func DIBToPNG(dib []byte) ([]byte, error) {
	if len(dib) < 40 {
		return nil, errors.New("dib header too short")
	}
	hdrSize := int(binary.LittleEndian.Uint32(dib[0:4]))
	if hdrSize < 40 || len(dib) < hdrSize {
		return nil, errors.New("invalid dib header size")
	}
	w := int(int32(binary.LittleEndian.Uint32(dib[4:8])))
	rawH := int(int32(binary.LittleEndian.Uint32(dib[8:12])))
	bpp := int(binary.LittleEndian.Uint16(dib[14:16]))
	comp := binary.LittleEndian.Uint32(dib[16:20])
	clrUsed := int(binary.LittleEndian.Uint32(dib[32:36]))

	topDown := rawH < 0
	h := rawH
	if h < 0 {
		h = -h
	}
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return nil, errors.New("invalid dib dimensions")
	}
	if bpp != 24 && bpp != 32 {
		return nil, errors.New("unsupported dib bit depth")
	}
	if comp != 0 && comp != 3 { // BI_RGB or BI_BITFIELDS
		return nil, errors.New("unsupported dib compression")
	}

	off := hdrSize + clrUsed*4
	if comp == 3 && hdrSize == 40 {
		off += 12
	}
	rowStride := ((w*bpp + 31) / 32) * 4
	if off+rowStride*h > len(dib) {
		return nil, errors.New("dib pixel data truncated")
	}

	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	bytesPerPx := bpp / 8
	// Check if 32-bit DIB has all-zero alpha channel (common in GDI bitmaps).
	hasAlpha := false
	if bpp == 32 {
		for y := 0; y < h && !hasAlpha; y++ {
			row := dib[off+y*rowStride:]
			for x := 0; x < w; x++ {
				if row[x*4+3] != 0 {
					hasAlpha = true
					break
				}
			}
		}
	}

	for y := 0; y < h; y++ {
		srcY := h - 1 - y
		if topDown {
			srcY = y
		}
		src := dib[off+srcY*rowStride:]
		dst := img.Pix[y*img.Stride:]
		for x := 0; x < w; x++ {
			s := x * bytesPerPx
			d := x * 4
			dst[d+0] = src[s+2] // R
			dst[d+1] = src[s+1] // G
			dst[d+2] = src[s+0] // B
			if bpp == 32 && hasAlpha {
				dst[d+3] = src[s+3]
			} else {
				dst[d+3] = 255
			}
		}
	}

	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// PNGToDIB converts PNG image bytes from macOS into a standard 32-bit bottom-up
// Windows CF_DIB (40-byte BITMAPINFOHEADER + BGRA pixels).
func PNGToDIB(pngBytes []byte) ([]byte, error) {
	if len(pngBytes) > 16*1024*1024 {
		return nil, errors.New("png exceeds 16 MiB limit")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8192 || cfg.Height > 8192 || int64(cfg.Width)*int64(cfg.Height) > 16_777_216 {
		return nil, errors.New("png dimensions exceed safety cap")
	}
	src, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, errors.New("empty png")
	}

	pixSize := w * h * 4
	dib := make([]byte, 40+pixSize)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], uint32(int32(w)))
	binary.LittleEndian.PutUint32(dib[8:12], uint32(int32(h))) // bottom-up
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 32)
	binary.LittleEndian.PutUint32(dib[16:20], 0) // BI_RGB
	binary.LittleEndian.PutUint32(dib[20:24], uint32(pixSize))

	for y := 0; y < h; y++ {
		dstRow := dib[40+(h-1-y)*w*4:]
		for x := 0; x < w; x++ {
			c := color.NRGBAModel.Convert(src.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
			d := x * 4
			dstRow[d+0] = c.B
			dstRow[d+1] = c.G
			dstRow[d+2] = c.R
			dstRow[d+3] = c.A
		}
	}
	return dib, nil
}
