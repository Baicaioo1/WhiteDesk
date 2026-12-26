package codec

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"runtime"
	"sync"
)

// Patch is a decoded rectangle of BGRA pixels (stride W*4).
type Patch struct {
	X, Y, W, H int
	Pix        []byte
}

// Decode parses a frame payload into patches. fbW/fbH bound the rectangles.
func Decode(payload []byte, fbW, fbH int) ([]Patch, error) {
	if fbW <= 0 || fbH <= 0 {
		return nil, errors.New("invalid framebuffer dimensions")
	}
	if len(payload) < 2 {
		return nil, errors.New("short frame")
	}
	n := int(binary.LittleEndian.Uint16(payload))
	p := payload[2:]
	type item struct {
		x, y, w, h int
		enc        byte
		data       []byte
	}
	maxTotalPixels := int64(fbW) * int64(fbH) * 2
	var totalPixels int64
	items := make([]item, 0, n)
	for i := 0; i < n; i++ {
		if len(p) < 13 {
			return nil, errors.New("truncated frame")
		}
		it := item{
			x:   int(binary.LittleEndian.Uint16(p)),
			y:   int(binary.LittleEndian.Uint16(p[2:])),
			w:   int(binary.LittleEndian.Uint16(p[4:])),
			h:   int(binary.LittleEndian.Uint16(p[6:])),
			enc: p[8],
		}
		l := int(binary.LittleEndian.Uint32(p[9:]))
		p = p[13:]
		if l < 0 || l > len(p) {
			return nil, errors.New("truncated rect")
		}
		it.data = p[:l]
		p = p[l:]
		if it.w <= 0 || it.h <= 0 || it.x+it.w > fbW || it.y+it.h > fbH {
			return nil, fmt.Errorf("rect out of bounds %dx%d+%d+%d", it.w, it.h, it.x, it.y)
		}
		totalPixels += int64(it.w) * int64(it.h)
		if totalPixels > maxTotalPixels {
			return nil, errors.New("frame aggregate pixel limit exceeded")
		}
		items = append(items, it)
	}
	patches := make([]Patch, len(items))
	errs := make([]error, len(items))
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.NumCPU())
	for i, it := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, it item) {
			defer wg.Done()
			defer func() { <-sem }()
			var pix []byte
			var err error
			switch it.enc {
			case EncJPEG:
				pix, err = decodeJPEG(it.data, it.w, it.h)
			case EncLossless:
				pix, err = decodeLossless(it.data, it.w, it.h)
			default:
				err = fmt.Errorf("unknown encoding %d", it.enc)
			}
			patches[i] = Patch{X: it.x, Y: it.y, W: it.w, H: it.h, Pix: pix}
			errs[i] = err
		}(i, it)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return patches, nil
}

// Blit copies patches into a BGRA framebuffer of width fbW.
func Blit(fb []byte, fbW int, patches []Patch) {
	stride := fbW * 4
	for _, p := range patches {
		for y := 0; y < p.H; y++ {
			copy(fb[(p.Y+y)*stride+p.X*4:], p.Pix[y*p.W*4:(y+1)*p.W*4])
		}
	}
}

func clamp(v int32) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}

func decodeJPEG(data []byte, w, h int) ([]byte, error) {
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	if b.Dx() != w || b.Dy() != h {
		return nil, errors.New("jpeg size mismatch")
	}
	out := make([]byte, w*h*4)
	switch m := img.(type) {
	case *image.YCbCr:
		if m.SubsampleRatio == image.YCbCrSubsampleRatio420 {
			ycbcr420ToBGRA(m, out, w, h)
			break
		}
		for y := 0; y < h; y++ {
			o := y * w * 4
			for x := 0; x < w; x++ {
				yy := int32(m.Y[m.YOffset(x, y)]) * 0x10101
				ci := m.COffset(x, y)
				cb := int32(m.Cb[ci]) - 128
				cr := int32(m.Cr[ci]) - 128
				out[o] = clamp((yy + 116130*cb) >> 16)
				out[o+1] = clamp((yy - 22554*cb - 46802*cr) >> 16)
				out[o+2] = clamp((yy + 91881*cr) >> 16)
				out[o+3] = 255
				o += 4
			}
		}
	case *image.Gray:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				v := m.Pix[y*m.Stride+x]
				o := (y*w + x) * 4
				out[o], out[o+1], out[o+2], out[o+3] = v, v, v, 255
			}
		}
	default:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				r, g, bb, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				o := (y*w + x) * 4
				out[o], out[o+1], out[o+2], out[o+3] = byte(bb>>8), byte(g>>8), byte(r>>8), 255
			}
		}
	}
	return out, nil
}

func decodeLossless(data []byte, w, h int) ([]byte, error) {
	raw := make([]byte, w*h*3)
	fr := flate.NewReader(bytes.NewReader(data))
	if _, err := io.ReadFull(fr, raw); err != nil {
		return nil, err
	}
	out := make([]byte, w*h*4)
	i, o := 0, 0
	for y := 0; y < h; y++ {
		var pb, pg, pr byte
		for x := 0; x < w; x++ {
			pb += raw[i]
			pg += raw[i+1]
			pr += raw[i+2]
			out[o], out[o+1], out[o+2], out[o+3] = pb, pg, pr, 255
			i += 3
			o += 4
		}
	}
	return out, nil
}

// ycbcr420ToBGRA is the hot path: direct indexing instead of per-pixel
// method calls (Go's JPEG encoder always produces 4:2:0).
func ycbcr420ToBGRA(m *image.YCbCr, out []byte, w, h int) {
	for y := 0; y < h; y++ {
		yrow := m.Y[y*m.YStride:]
		crow := (y / 2) * m.CStride
		cbRow := m.Cb[crow:]
		crRow := m.Cr[crow:]
		o := out[y*w*4 : (y+1)*w*4]
		for x := 0; x < w; x++ {
			yy := int32(yrow[x]) * 0x10101
			cb := int32(cbRow[x>>1]) - 128
			cr := int32(crRow[x>>1]) - 128
			i := x * 4
			o[i] = clamp((yy + 116130*cb) >> 16)
			o[i+1] = clamp((yy - 22554*cb - 46802*cr) >> 16)
			o[i+2] = clamp((yy + 91881*cr) >> 16)
			o[i+3] = 255
		}
	}
}
