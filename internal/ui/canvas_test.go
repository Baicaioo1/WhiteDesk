package ui

import "testing"

func TestSwiftUICanvasPrimitives(t *testing.T) {
	w, h := 600, 656
	cv := Canvas{W: w, H: h, Pix: make([]byte, w*h*4)}
	cv.Clear(ColCanvas)
	cv.AppLogo(20, 14, 40)
	cv.Card(20, 88, 560, 198, 14, 1.0)
	cv.Toggle(514, 102, 46, 26, true, false, 1.0)
	cv.Toggle(514, 199, 46, 26, false, true, 1.0)
	cv.FillRoundRect(436, 472, 130, 36, 10, ColBlue)
	// Edge clipping safety check
	cv.Card(-20, -20, 80, 80, 16, 1.5)
	cv.Card(560, 610, 80, 80, 16, 1.5)

	// Center of blue button must be exact Apple System Blue (#007AFF).
	o := (490*w + 500) * 4
	if cv.Pix[o] != 0xFF || cv.Pix[o+1] != 0x7A || cv.Pix[o+2] != 0x00 {
		t.Fatalf("unexpected button color BGR=(%d,%d,%d)", cv.Pix[o], cv.Pix[o+1], cv.Pix[o+2])
	}
}

func TestRenderAppIconStandardMargin(t *testing.T) {
	const sz = 256
	bgra := RenderAppIconBGRA(sz)
	if len(bgra) != sz*sz*4 {
		t.Fatalf("unexpected pixel buffer len %d", len(bgra))
	}
	if bgra[3] != 0 || bgra[(sz*sz-1)*4+3] != 0 {
		t.Fatalf("outer corners must be transparent, got alpha (%d, %d)", bgra[3], bgra[(sz*sz-1)*4+3])
	}
	minX, minY, maxX, maxY := sz, sz, -1, -1
	for y := 0; y < sz; y++ {
		for x := 0; x < sz; x++ {
			if bgra[(y*sz+x)*4+3] >= 128 {
				minX, maxX = min(minX, x), max(maxX, x)
				minY, maxY = min(minY, y), max(maxY, y)
			}
		}
	}
	bw := maxX - minX + 1
	bh := maxY - minY + 1
	if bw < 211 || bw > 216 || bh < 211 || bh > 216 {
		t.Fatalf("unexpected visible icon bbox %dx%d (want 82.5%%-84.5%% = 211..216px)", bw, bh)
	}
	if minX < 20 || minX > 22 || minY < 20 || minY > 22 {
		t.Fatalf("unexpected outer margins (left=%d, top=%d), want ~21px", minX, minY)
	}
}
