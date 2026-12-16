// Package codec encodes screen updates as a list of changed rectangles.
//
// The screen is split into 64x64 tiles. Each frame only tiles whose pixels
// changed are sent. In auto mode changed tiles are sent as JPEG (fast, small)
// and once a tile has been static for a few frames it is re-sent losslessly
// so text ends up pixel-perfect.
package codec

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"runtime"
	"sync"

	"landesk/internal/proto"
)

const (
	Tile         = 64
	maxRunTiles  = 8   // merge at most this many adjacent tiles into one rect
	refineFrames = 2   // frames a tile must be static before lossless refine
	maxRefine    = 400 // lossless tiles per frame, so trails refine almost immediately

	EncJPEG     byte = 0
	EncLossless byte = 1
)

type tileState struct {
	lossy  bool // last version sent was lossy
	static int  // frames since last change
}

// Encoder holds the previous frame for diffing.
type Encoder struct {
	W, H   int
	tw, th int
	prev   []byte
	tiles  []tileState
	mode   int
	full   bool
}

// NewEncoder creates an encoder for frames of w x h BGRA pixels.
func NewEncoder(w, h, mode int) *Encoder {
	tw, th := (w+Tile-1)/Tile, (h+Tile-1)/Tile
	return &Encoder{W: w, H: h, tw: tw, th: th, prev: make([]byte, w*h*4), tiles: make([]tileState, tw*th), mode: mode, full: true}
}

// SetMode changes the quality mode and forces a full refresh.
func (e *Encoder) SetMode(m int) {
	e.mode = m
	e.full = true
}

// ForceFull makes the next Encode send the whole screen.
func (e *Encoder) ForceFull() { e.full = true }

func (e *Encoder) quality() int {
	switch e.mode {
	case proto.ModeSmooth:
		return 60
	case proto.ModeSharp:
		return 92
	case proto.ModeBalanced:
		return 80
	default:
		return 85 // auto: crisp motion JPEG refined losslessly within 2 frames
	}
}

type rect struct {
	x, y, w, h int
	enc        byte
}

// Encode diffs cur (BGRA, stride W*4) against the previous frame and returns
// the frame payload, or nil if nothing needs to be sent. If unchanged is
// true the caller guarantees cur equals the previous frame, so diffing is
// skipped (only pending lossless refinement is sent).
func (e *Encoder) Encode(cur []byte, unchanged bool) ([]byte, error) {
	if len(cur) < e.W*e.H*4 {
		return nil, errors.New("frame buffer too small")
	}
	stride := e.W * 4
	kinds := make([]int8, e.tw*e.th) // -1 none, else encoding
	refines := 0
	for ty := 0; ty < e.th; ty++ {
		y0 := ty * Tile
		y1 := min(y0+Tile, e.H)
		for tx := 0; tx < e.tw; tx++ {
			x0 := tx * Tile * 4
			x1 := min((tx+1)*Tile, e.W) * 4
			changed := e.full
			if !changed && !unchanged {
				for y := y0; y < y1; y++ {
					o := y * stride
					if !bytes.Equal(cur[o+x0:o+x1], e.prev[o+x0:o+x1]) {
						changed = true
						break
					}
				}
			}
			idx := ty*e.tw + tx
			st := &e.tiles[idx]
			kinds[idx] = -1
			if changed {
				for y := y0; y < y1; y++ {
					o := y * stride
					copy(e.prev[o+x0:o+x1], cur[o+x0:o+x1])
				}
				st.static = 0
				switch e.mode {
				case proto.ModeLossless:
					kinds[idx] = int8(EncLossless)
					st.lossy = false
				default:
					kinds[idx] = int8(EncJPEG)
					st.lossy = true
				}
			} else if st.lossy && e.mode == proto.ModeAuto {
				st.static++
				if st.static >= refineFrames && refines < maxRefine {
					refines++
					kinds[idx] = int8(EncLossless)
					st.lossy = false
				}
			}
		}
	}
	e.full = false

	var rects []rect
	for ty := 0; ty < e.th; ty++ {
		for tx := 0; tx < e.tw; {
			k := kinds[ty*e.tw+tx]
			if k < 0 {
				tx++
				continue
			}
			run := 1
			for tx+run < e.tw && run < maxRunTiles && kinds[ty*e.tw+tx+run] == k {
				run++
			}
			x := tx * Tile
			y := ty * Tile
			rects = append(rects, rect{x: x, y: y, w: min(run*Tile, e.W-x), h: min(Tile, e.H-y), enc: byte(k)})
			tx += run
		}
	}
	if len(rects) == 0 {
		return nil, nil
	}

	out := make([][]byte, len(rects))
	errs := make([]error, len(rects))
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.NumCPU())
	q := e.quality()
	for i, r := range rects {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, r rect) {
			defer wg.Done()
			defer func() { <-sem }()
			if r.enc == EncJPEG {
				out[i], errs[i] = encodeJPEG(e.prev, stride, r, q)
			} else {
				out[i], errs[i] = encodeLossless(e.prev, stride, r)
			}
		}(i, r)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}

	size := 2
	for _, b := range out {
		size += 13 + len(b)
	}
	buf := make([]byte, 0, size)
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(rects)))
	for i, r := range rects {
		buf = binary.LittleEndian.AppendUint16(buf, uint16(r.x))
		buf = binary.LittleEndian.AppendUint16(buf, uint16(r.y))
		buf = binary.LittleEndian.AppendUint16(buf, uint16(r.w))
		buf = binary.LittleEndian.AppendUint16(buf, uint16(r.h))
		buf = append(buf, r.enc)
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(out[i])))
		buf = append(buf, out[i]...)
	}
	return buf, nil
}

func encodeJPEG(src []byte, stride int, r rect, q int) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, r.w, r.h))
	for y := 0; y < r.h; y++ {
		s := src[(r.y+y)*stride+r.x*4:]
		d := img.Pix[y*img.Stride:]
		for x := 0; x < r.w*4; x += 4 {
			d[x] = s[x+2]
			d[x+1] = s[x+1]
			d[x+2] = s[x]
			d[x+3] = 255
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: q}); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

var flatePool = sync.Pool{New: func() any {
	w, _ := flate.NewWriter(nil, flate.BestSpeed)
	return w
}}

// encodeLossless stores BGR with a horizontal delta filter, deflated.
func encodeLossless(src []byte, stride int, r rect) ([]byte, error) {
	raw := make([]byte, r.w*r.h*3)
	i := 0
	for y := 0; y < r.h; y++ {
		s := src[(r.y+y)*stride+r.x*4:]
		var pb, pg, pr byte
		for x := 0; x < r.w*4; x += 4 {
			b, g, rr := s[x], s[x+1], s[x+2]
			raw[i] = b - pb
			raw[i+1] = g - pg
			raw[i+2] = rr - pr
			pb, pg, pr = b, g, rr
			i += 3
		}
	}
	var out bytes.Buffer
	w := flatePool.Get().(*flate.Writer)
	w.Reset(&out)
	if _, err := w.Write(raw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	flatePool.Put(w)
	return out.Bytes(), nil
}
