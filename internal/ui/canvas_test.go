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
