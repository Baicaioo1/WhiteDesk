// Package platform defines the OS services the host and viewer need, so the
// network logic can be tested without Windows.
package platform

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"landesk/internal/proto"
)

// Frame is a captured screen: BGRA, top-down, stride W*4.
type Frame struct {
	W, H int
	Pix  []byte
	// Unchanged is set by capturers that know nothing changed since the
	// previous frame (DXGI), so the encoder can skip diffing.
	Unchanged bool
}

// CursorSource is optionally implemented by Screen: it reports the shape
// of the host cursor (proto.Cursor*) so the viewer can draw it locally.
type CursorSource interface {
	CursorID() byte
}

// MethodNamer is optionally implemented by capturers ("DXGI", "GDI").
type MethodNamer interface {
	Method() string
}

// Screen enumerates monitors and opens capturers.
type Screen interface {
	Monitors() ([]proto.Monitor, error)
	Open(m proto.Monitor) (Capturer, error)
}

// Capturer grabs frames of one monitor. The returned frame is only valid
// until the next Capture call.
type Capturer interface {
	Capture() (*Frame, error)
	Close()
}

// H264Provider is optionally implemented by Screen to provide zero-copy GPU
// capture + hardware H.264 encoding.
type H264Provider interface {
	OpenH264(m proto.Monitor, fps, bitrate int) (H264Capturer, error)
}

// H264Capturer captures the desktop on VSync and encodes H.264 access units
// directly on the GPU.
type H264Capturer interface {
	NextPacket(waitMs int, forceIDR bool) (au []byte, keyframe bool, capMs, encMs float64, err error)
	SetRate(fps, bitrate int)
	Method() string
	Size() (w, h int)
	Close()
}

// H264Sink decodes and renders H.264 access units on the viewer side.
type H264Sink interface {
	Configure(w, h int) error
	DecodeAndPresent(au []byte, keyframe bool) (decMs, paintMs float64, err error)
	Close()
}

// Injector synthesizes input on the host.
type Injector interface {
	MouseMove(x, y int) // virtual-desktop pixels
	MouseButton(btn byte, down bool)
	Wheel(delta int, horiz bool)
	Key(vk, scan uint16, extended, up bool)
}

// ClipContent is a snapshot of the clipboard.
type ClipContent struct {
	Text    string
	HasText bool
	DIB     []byte
	Files   []string
}

// Hash identifies clipboard content, for loop suppression.
func (c ClipContent) Hash() string {
	h := sha256.New()
	if len(c.Files) > 0 {
		h.Write([]byte("F" + strings.ToLower(strings.Join(c.Files, "\x00"))))
	} else {
		if c.HasText {
			h.Write([]byte("T" + c.Text))
		}
		h.Write([]byte{0})
		h.Write(c.DIB)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Empty reports whether there is nothing worth syncing.
func (c ClipContent) Empty() bool {
	return len(c.Files) == 0 && !c.HasText && len(c.DIB) == 0
}

// Clipboard watches, reads, and sets the system clipboard.
type Clipboard interface {
	Updates() <-chan ClipContent
	Read() (ClipContent, error)
	Set(c ClipContent) error
	Close()
}
