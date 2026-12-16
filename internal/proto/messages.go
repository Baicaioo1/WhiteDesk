package proto

import (
	"encoding/binary"
	"errors"
)

// Monitor describes one display of the host, in virtual-desktop pixels.
type Monitor struct {
	X, Y, W, H int
	Primary    bool
	Name       string
}

// Video quality modes.
const (
	ModeAuto     = 0 // JPEG while changing, lossless refinement once static
	ModeSmooth   = 1 // JPEG q=60
	ModeBalanced = 2 // JPEG q=80
	ModeSharp    = 3 // JPEG q=92
	ModeLossless = 4 // always lossless
)

// VideoSettings is sent by the viewer to start / reconfigure the stream.
type VideoSettings struct {
	Monitor int `json:"monitor"`
	Mode    int `json:"mode"`
	FPS     int `json:"fps"`
}

// ScreenInfo is sent by the host whenever the streamed geometry changes.
type ScreenInfo struct {
	Monitors []Monitor `json:"monitors"`
	Current  int       `json:"current"`
	W        int       `json:"w"`
	H        int       `json:"h"`
}

// Cursor ids: 1..14 are the standard Windows cursors in this order:
// arrow, ibeam, wait, cross, uparrow, sizenwse, sizenesw, sizewe, sizens,
// sizeall, no, hand, appstarting, help.
const (
	CursorHidden byte = 0
	CursorArrow  byte = 1
	CursorCustom byte = 255 // drawn into the picture by the host
)

// Stats are host-side performance counters, sent once per second.
type Stats struct {
	Method string  `json:"method"`
	CapMs  float64 `json:"capMs"`
	EncMs  float64 `json:"encMs"`
	FPS    int     `json:"fps"`
	Kbps   int     `json:"kbps"`
}

// HostInfo is sent on the control channel when it opens.
type HostInfo struct {
	Name     string `json:"name"`
	DeviceID string `json:"id,omitempty"`
	Elevated bool   `json:"elevated"`
	Inbox    string `json:"inbox"`
	OS       string `json:"os,omitempty"`
}

// ClientInfo identifies the controlling computer to the controlled host.
type ClientInfo struct {
	Name     string `json:"name"`
	DeviceID string `json:"id,omitempty"`
	OS       string `json:"os,omitempty"`
}

// PowerCmd requests an authenticated remote reboot or shutdown on ChanControl.
type PowerCmd struct {
	Action string `json:"action"` // "reboot" or "shutdown"
	By     string `json:"by,omitempty"`
}

// ClipData carries text and/or a DIB image clipboard.
type ClipData struct {
	Text    string `json:"text,omitempty"`
	HasText bool   `json:"hasText,omitempty"`
	DIB     []byte `json:"dib,omitempty"`
}

// ClipFilesOffer announces that files were copied on the host.
type ClipFilesOffer struct {
	ID    string   `json:"id"`
	Names []string `json:"names"`
	Count int      `json:"count"`
	Total int64    `json:"total"`
}

// Notice is a human readable status message.
type Notice struct {
	Text string `json:"text"`
}

// FileHeader starts a transfer.
type FileHeader struct {
	Purpose    string `json:"purpose,omitempty"` // "drop" or "clip"
	ID         string `json:"id,omitempty"`
	Count      int    `json:"count"`
	Total      int64  `json:"total"`
	DropX      int    `json:"dropX,omitempty"`
	DropY      int    `json:"dropY,omitempty"`
	HasDropPos bool   `json:"hasDropPos,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Entry is one file or directory inside a transfer.
type Entry struct {
	Path  string `json:"path"` // slash separated, relative
	Size  int64  `json:"size"`
	Dir   bool   `json:"dir,omitempty"`
	Mtime int64  `json:"mtime,omitempty"` // unix nanoseconds
	Src   string `json:"-"`               // local source path (sender only)
}

// FileResult finishes a PUT.
type FileResult struct {
	OK      bool     `json:"ok"`
	Error   string   `json:"error,omitempty"`
	Paths   []string `json:"paths,omitempty"`
	DestDir string   `json:"destDir,omitempty"`
}

// ---- compact binary input events ----

func EncMouseMove(x, y int) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint32(b, uint32(int32(x)))
	binary.LittleEndian.PutUint32(b[4:], uint32(int32(y)))
	return b
}

func DecMouseMove(b []byte) (x, y int, err error) {
	if len(b) != 8 {
		return 0, 0, errShort
	}
	return int(int32(binary.LittleEndian.Uint32(b))), int(int32(binary.LittleEndian.Uint32(b[4:]))), nil
}

func EncMouseButton(btn byte, down bool) []byte {
	return []byte{btn, b2u(down)}
}

func DecMouseButton(b []byte) (btn byte, down bool, err error) {
	if len(b) != 2 {
		return 0, false, errShort
	}
	return b[0], b[1] != 0, nil
}

func EncWheel(delta int, horiz bool) []byte {
	b := make([]byte, 3)
	binary.LittleEndian.PutUint16(b, uint16(int16(delta)))
	b[2] = b2u(horiz)
	return b
}

func DecWheel(b []byte) (delta int, horiz bool, err error) {
	if len(b) != 3 {
		return 0, false, errShort
	}
	return int(int16(binary.LittleEndian.Uint16(b))), b[2] != 0, nil
}

func EncKey(vk, scan uint16, flags byte) []byte {
	b := make([]byte, 5)
	binary.LittleEndian.PutUint16(b, vk)
	binary.LittleEndian.PutUint16(b[2:], scan)
	b[4] = flags
	return b
}

func DecKey(b []byte) (vk, scan uint16, flags byte, err error) {
	if len(b) != 5 {
		return 0, 0, 0, errShort
	}
	return binary.LittleEndian.Uint16(b), binary.LittleEndian.Uint16(b[2:]), b[4], nil
}

var errShort = errors.New("bad message length")

func b2u(v bool) byte {
	if v {
		return 1
	}
	return 0
}
