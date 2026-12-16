package ui

import "math"

// Color is a non-premultiplied sRGB color.
type Color struct {
	R, G, B, A uint8
}

func RGB(r, g, b uint8) Color      { return Color{r, g, b, 255} }
func RGBA(r, g, b, a uint8) Color  { return Color{r, g, b, a} }
func Hex(v uint32) Color           { return Color{uint8(v >> 16), uint8(v >> 8), uint8(v), 255} }
func HexA(v uint32, a uint8) Color { return Color{uint8(v >> 16), uint8(v >> 8), uint8(v), a} }

// Apple Human Interface Guidelines (SwiftUI Light) palette.
var (
	ColCanvas      = Hex(0xF2F2F7)
	ColCard        = Hex(0xFFFFFF)
	ColCardBorder  = HexA(0x000000, 30)
	ColSeparator   = Hex(0xDFDFE6)
	ColInputFill   = Hex(0xEEEEF3)
	ColInputBorder = Hex(0xCFCFD8)
	ColBlue        = Hex(0x007AFF)
	ColBlueHover   = Hex(0x0066D6)
	ColBluePress   = Hex(0x004FA8)
	ColBlueSoft    = Hex(0xE8F2FF)
	ColGreen       = Hex(0x34C759)
	ColGreenSoft   = Hex(0xE6F8EB)
	ColOrange      = Hex(0xFF9500)
	ColOrangeSoft  = Hex(0xFFF3E0)
	ColGrayToggle  = Hex(0xE5E5EA)
	ColGrayHover   = Hex(0xE8E8ED)
	ColRowHover    = Hex(0xF5F8FF)
	ColRowSelect   = Hex(0xE8F2FF)
	ColTextPrimary = Hex(0x1D1D1F)
	ColTextSecond  = Hex(0x86868B)
	ColTextMuted   = Hex(0xAEAEB2)
)

// Canvas is a 32-bit BGRA top-down pixel buffer backed by a Win32 DIBSection
// so SDF vector primitives and GDI ClearType text share the exact same surface.
type Canvas struct {
	W, H int
	Pix  []byte // BGRA, stride W*4
}

func (c *Canvas) Clear(col Color) {
	b, g, r := col.B, col.G, col.R
	pix := c.Pix
	for i := 0; i+3 < len(pix); i += 4 {
		pix[i] = b
		pix[i+1] = g
		pix[i+2] = r
		pix[i+3] = 255
	}
}

func (c *Canvas) blend(x, y int, col Color, cov float64) {
	if cov <= 0 || col.A == 0 {
		return
	}
	a := float64(col.A) * cov * (1.0 / 255.0)
	if a >= 0.999 {
		o := (y*c.W + x) * 4
		c.Pix[o] = col.B
		c.Pix[o+1] = col.G
		c.Pix[o+2] = col.R
		c.Pix[o+3] = 255
		return
	}
	ia := uint32(a * 256)
	inv := 256 - ia
	o := (y*c.W + x) * 4
	c.Pix[o] = uint8((uint32(col.B)*ia + uint32(c.Pix[o])*inv) >> 8)
	c.Pix[o+1] = uint8((uint32(col.G)*ia + uint32(c.Pix[o+1])*inv) >> 8)
	c.Pix[o+2] = uint8((uint32(col.R)*ia + uint32(c.Pix[o+2])*inv) >> 8)
	c.Pix[o+3] = 255
}

// sdRoundRect returns the signed distance from (px, py) to a rounded rect
// centered at (cx, cy) with half-extents (hx, hy) and corner radius r.
func sdRoundRect(px, py, cx, cy, hx, hy, r float64) float64 {
	dx := math.Abs(px-cx) - (hx - r)
	dy := math.Abs(py-cy) - (hy - r)
	if dx > 0 && dy > 0 {
		return math.Hypot(dx, dy) - r
	}
	if dx > dy {
		return dx - r
	}
	return dy - r
}

func clamp01(v float64) float64 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

// DropShadow draws a smooth Apple-style diffused shadow under a rounded rect.
func (c *Canvas) DropShadow(x, y, w, h, radius, offsetY, blur float64, alpha uint8) {
	if blur <= 0 || alpha == 0 {
		return
	}
	cx := x + w*0.5
	cy := y + offsetY + h*0.5
	hx, hy := w*0.5, h*0.5
	r := math.Min(radius, math.Min(hx, hy))

	x0 := max(0, int(math.Floor(x-blur-2)))
	y0 := max(0, int(math.Floor(y+offsetY-blur-2)))
	x1 := min(c.W, int(math.Ceil(x+w+blur+2)))
	y1 := min(c.H, int(math.Ceil(y+offsetY+h+blur+2)))

	invBlur := 1.0 / blur
	col := Color{0, 0, 0, alpha}
	for py := y0; py < y1; py++ {
		fy := float64(py) + 0.5
		for px := x0; px < x1; px++ {
			d := sdRoundRect(float64(px)+0.5, fy, cx, cy, hx, hy, r)
			if d >= blur {
				continue
			}
			// Smooth cubic falloff outside the box.
			t := clamp01(1.0 - max(0.0, d)*invBlur)
			c.blend(px, py, col, t*t*(3-2*t))
		}
	}
}

// FillRoundRect draws an anti-aliased filled rounded rectangle.
func (c *Canvas) FillRoundRect(x, y, w, h, radius float64, fill Color) {
	if w <= 0 || h <= 0 || fill.A == 0 {
		return
	}
	cx, cy := x+w*0.5, y+h*0.5
	hx, hy := w*0.5, h*0.5
	r := math.Min(radius, math.Min(hx, hy))

	x0 := max(0, int(math.Floor(x-1)))
	y0 := max(0, int(math.Floor(y-1)))
	x1 := min(c.W, int(math.Ceil(x+w+1)))
	y1 := min(c.H, int(math.Ceil(y+h+1)))

	// Fast interior rectangle that requires zero distance math.
	ix0 := max(x0, int(math.Ceil(x+r+1)))
	iy0 := max(y0, int(math.Ceil(y+r+1)))
	ix1 := min(x1, int(math.Floor(x+w-r-1)))
	iy1 := min(y1, int(math.Floor(y+h-r-1)))

	for py := y0; py < y1; py++ {
		fy := float64(py) + 0.5
		inY := py >= iy0 && py < iy1
		if inY && fill.A == 255 && ix1 > ix0 {
			// Left border strip
			for px := x0; px < ix0; px++ {
				d := sdRoundRect(float64(px)+0.5, fy, cx, cy, hx, hy, r)
				c.blend(px, py, fill, clamp01(0.5-d))
			}
			// Solid interior span
			row := c.Pix[(py*c.W+ix0)*4 : (py*c.W+ix1)*4]
			for i := 0; i < len(row); i += 4 {
				row[i], row[i+1], row[i+2], row[i+3] = fill.B, fill.G, fill.R, 255
			}
			// Right border strip
			for px := ix1; px < x1; px++ {
				d := sdRoundRect(float64(px)+0.5, fy, cx, cy, hx, hy, r)
				c.blend(px, py, fill, clamp01(0.5-d))
			}
			continue
		}
		for px := x0; px < x1; px++ {
			d := sdRoundRect(float64(px)+0.5, fy, cx, cy, hx, hy, r)
			if d < 0.5 {
				c.blend(px, py, fill, clamp01(0.5-d))
			}
		}
	}
}

// StrokeRoundRect draws an anti-aliased border inside/around a rounded rect.
func (c *Canvas) StrokeRoundRect(x, y, w, h, radius, strokeW float64, col Color) {
	if w <= 0 || h <= 0 || strokeW <= 0 || col.A == 0 {
		return
	}
	cx, cy := x+w*0.5, y+h*0.5
	hx, hy := w*0.5, h*0.5
	r := math.Min(radius, math.Min(hx, hy))
	halfS := strokeW * 0.5

	x0 := max(0, int(math.Floor(x-halfS-2)))
	y0 := max(0, int(math.Floor(y-halfS-2)))
	x1 := min(c.W, int(math.Ceil(x+w+halfS+2)))
	y1 := min(c.H, int(math.Ceil(y+h+halfS+2)))

	ix0 := int(math.Ceil(x + r + halfS + 1))
	iy0 := int(math.Ceil(y + r + halfS + 1))
	ix1 := int(math.Floor(x + w - r - halfS - 1))
	iy1 := int(math.Floor(y + h - r - halfS - 1))

	for py := y0; py < y1; py++ {
		fy := float64(py) + 0.5
		skipMid := py >= iy0 && py < iy1 && ix1 > ix0
		for px := x0; px < x1; px++ {
			if skipMid && px == ix0 {
				px = ix1
			}
			d := sdRoundRect(float64(px)+0.5, fy, cx, cy, hx, hy, r)
			cov := clamp01(halfS + 0.5 - math.Abs(d))
			if cov > 0 {
				c.blend(px, py, col, cov)
			}
		}
	}
}

// Card draws a SwiftUI-style white card with subtle shadow and 1px hairline border.
func (c *Canvas) Card(x, y, w, h, radius, scale float64) {
	c.DropShadow(x, y, w, h, radius, 2*scale, 8*scale, 12)
	c.FillRoundRect(x, y, w, h, radius, ColCard)
	c.StrokeRoundRect(x, y, w, h, radius, max(1.0, 0.8*scale), ColCardBorder)
}

// HLine draws a 1px horizontal separator line.
func (c *Canvas) HLine(x0, x1, y int, col Color) {
	if y < 0 || y >= c.H {
		return
	}
	x0 = max(0, x0)
	x1 = min(c.W, x1)
	for x := x0; x < x1; x++ {
		c.blend(x, y, col, 1)
	}
}

// FillCircle draws an anti-aliased filled circle centered at (cx, cy).
func (c *Canvas) FillCircle(cx, cy, r float64, col Color) {
	x0 := max(0, int(math.Floor(cx-r-1)))
	y0 := max(0, int(math.Floor(cy-r-1)))
	x1 := min(c.W, int(math.Ceil(cx+r+1)))
	y1 := min(c.H, int(math.Ceil(cy+r+1)))
	for py := y0; py < y1; py++ {
		fy := float64(py) + 0.5 - cy
		for px := x0; px < x1; px++ {
			fx := float64(px) + 0.5 - cx
			d := math.Hypot(fx, fy) - r
			if d < 0.5 {
				c.blend(px, py, col, clamp01(0.5-d))
			}
		}
	}
}

// Toggle draws an iOS/macOS SwiftUI capsule toggle switch.
func (c *Canvas) Toggle(x, y, w, h float64, on, hover bool, scale float64) {
	track := ColGrayToggle
	if on {
		track = ColGreen
	} else if hover {
		track = ColGrayHover
	}
	r := h * 0.5
	c.FillRoundRect(x, y, w, h, r, track)

	pad := 2.2 * scale
	knobR := r - pad
	kx := x + pad + knobR
	if on {
		kx = x + w - pad - knobR
	}
	ky := y + r
	c.DropShadow(kx-knobR, ky-knobR, knobR*2, knobR*2, knobR, 1.0*scale, 2.5*scale, 38)
	c.FillCircle(kx, ky, knobR, ColCard)
}

// AppLogo draws a crisp macOS-style gradient squircle icon with overlapping displays.
func (c *Canvas) AppLogo(x, y, size float64) {
	r := size * 0.2237
	cx, cy := x+size*0.5, y+size*0.5
	hx, hy := size*0.5, size*0.5
	x0 := max(0, int(math.Floor(x-1)))
	y0 := max(0, int(math.Floor(y-1)))
	x1 := min(c.W, int(math.Ceil(x+size+1)))
	y1 := min(c.H, int(math.Ceil(y+size+1)))

	for py := y0; py < y1; py++ {
		fy := float64(py) + 0.5
		t := clamp01((fy - y) / size)
		// Apple gradient: #0A84FF -> #5E5CE6
		col := Color{
			R: uint8(10 + t*84),
			G: uint8(132 - t*40),
			B: uint8(255 - t*25),
			A: 255,
		}
		for px := x0; px < x1; px++ {
			d := sdRoundRect(float64(px)+0.5, fy, cx, cy, hx, hy, r)
			if d < 0.5 {
				c.blend(px, py, col, clamp01(0.5-d))
			}
		}
	}
	// Back display outline & front display fill inside the icon.
	s := size / 38.0
	c.StrokeRoundRect(x+7*s, y+8*s, 17*s, 12*s, 2.5*s, 1.6*s, RGBA(255, 255, 255, 190))
	c.DropShadow(x+14*s, y+15*s, 17*s, 13*s, 2.5*s, 1.0*s, 2.5*s, 55)
	c.FillRoundRect(x+14*s, y+15*s, 17*s, 13*s, 2.5*s, ColCard)
	c.FillRoundRect(x+19*s, y+29.5*s, 7*s, 1.8*s, 0.9*s, RGBA(255, 255, 255, 220))

	// Crisp blue cursor arrow inside the front display (matches embedded app.ico).
	ax0, ay0 := x+19.5*s, y+18.2*s
	pts := [][2]float64{
		{ax0, ay0},
		{ax0 + 5.8*s, ay0 + 2.4*s},
		{ax0 + 3.2*s, ay0 + 3.4*s},
		{ax0 + 4.8*s, ay0 + 5.7*s},
		{ax0 + 3.5*s, ay0 + 6.5*s},
		{ax0 + 1.9*s, ay0 + 4.2*s},
		{ax0 + 0.8*s, ay0 + 6.4*s},
	}
	px0 := max(0, int(math.Floor(ax0-2)))
	py0 := max(0, int(math.Floor(ay0-2)))
	px1 := min(c.W, int(math.Ceil(ax0+7*s+2)))
	py1 := min(c.H, int(math.Ceil(ay0+8*s+2)))
	for py := py0; py < py1; py++ {
		fy := float64(py) + 0.5
		for px := px0; px < px1; px++ {
			d := sdPoly(float64(px)+0.5, fy, pts) - 0.25*s
			if d < 0.5 {
				c.blend(px, py, ColBlue, clamp01(0.5-d))
			}
		}
	}
}

// RenderAppIconBGRA renders the WhiteDesk squircle logo with exact alpha-channel
// anti-aliasing (unpremultiplied BGRA) for macOS menu bar and runtime icons.
func RenderAppIconBGRA(size int) []byte {
	pix := make([]byte, size*size*4)
	cv := Canvas{W: size, H: size, Pix: pix}
	pad := float64(size) * 0.083
	box := float64(size) - 2*pad
	cv.AppLogo(pad, pad, box)

	r := box * 0.2237
	cx, cy := float64(size)*0.5, float64(size)*0.5
	hx, hy := box*0.5, box*0.5
	for py := 0; py < size; py++ {
		fy := float64(py) + 0.5
		for px := 0; px < size; px++ {
			d := sdRoundRect(float64(px)+0.5, fy, cx, cy, hx, hy, r)
			cov := clamp01(0.5 - d)
			o := (py*size + px) * 4
			if cov <= 0 {
				pix[o], pix[o+1], pix[o+2], pix[o+3] = 0, 0, 0, 0
			} else if cov < 1.0 {
				// Recover unpremultiplied color from blend-over-black and store true alpha.
				pix[o] = uint8(min(255.0, float64(pix[o])/cov+0.5))
				pix[o+1] = uint8(min(255.0, float64(pix[o+1])/cov+0.5))
				pix[o+2] = uint8(min(255.0, float64(pix[o+2])/cov+0.5))
				pix[o+3] = uint8(cov*255.0 + 0.5)
			} else {
				pix[o+3] = 255
			}
		}
	}
	return pix
}

func sdPoly(px, py float64, pts [][2]float64) float64 {
	n := len(pts)
	vx0, vy0 := px-pts[0][0], py-pts[0][1]
	d := vx0*vx0 + vy0*vy0
	sgn := 1.0
	j := n - 1
	for i := 0; i < n; i++ {
		xi, yi := pts[i][0], pts[i][1]
		xj, yj := pts[j][0], pts[j][1]
		ex, ey := xj-xi, yj-yi
		wx, wy := px-xi, py-yi
		ee := ex*ex + ey*ey
		t := 0.0
		if ee > 0 {
			t = clamp01((wx*ex + wy*ey) / ee)
		}
		bx, by := wx-ex*t, wy-ey*t
		if bb := bx*bx + by*by; bb < d {
			d = bb
		}
		c1, c2, c3 := py >= yi, py < yj, ex*wy > ey*wx
		if (c1 && c2 && c3) || (!c1 && !c2 && !c3) {
			sgn = -sgn
		}
		j = i
	}
	return sgn * math.Sqrt(d)
}
