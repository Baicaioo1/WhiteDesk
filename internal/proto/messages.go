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
	Name      string `json:"name"`
	DeviceID  string `json:"id,omitempty"`
	Elevated  bool   `json:"elevated"`
	Inbox     string `json:"inbox"`
	OS        string `json:"os,omitempty"`
	FileProto int    `json:"fileProto,omitempty"` // 2 = chunked resumable with CRC32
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
	Purpose      string `json:"purpose,omitempty"` // "drop" or "clip"
	ID           string `json:"id,omitempty"`
	TransferID   string `json:"transferId,omitempty"`
	Count        int    `json:"count"`
	Total        int64  `json:"total"`
	DropX        int    `json:"dropX,omitempty"`
	DropY        int    `json:"dropY,omitempty"`
	HasDropPos   bool   `json:"hasDropPos,omitempty"`
	ChunkSize    int    `json:"chunkSize,omitempty"`
	ResumeIndex  int    `json:"resumeIndex,omitempty"`
	ResumeOffset int64  `json:"resumeOffset,omitempty"`
	ResumePath   string `json:"resumePath,omitempty"`
	Error        string `json:"error,omitempty"`
}

// FileResume replies to MsgFilePutV2 with the receiver's resume cursor.
type FileResume struct {
	OK           bool   `json:"ok"`
	Error        string `json:"error,omitempty"`
	Permanent    bool   `json:"permanent,omitempty"`
	DestDir      string `json:"destDir,omitempty"`
	ChunkSize    int    `json:"chunkSize,omitempty"`
	ResumeIndex  int    `json:"resumeIndex,omitempty"`
	ResumeOffset int64  `json:"resumeOffset,omitempty"`
	ResumePath   string `json:"resumePath,omitempty"`
}

// Entry is one file or directory inside a transfer.
type Entry struct {
	Index int    `json:"idx,omitempty"`
	Path  string `json:"path"` // slash separated, relative
	Size  int64  `json:"size"`
	Dir   bool   `json:"dir,omitempty"`
	Mtime int64  `json:"mtime,omitempty"` // unix nanoseconds
	Src   string `json:"-"`               // local source path (sender only)
}

// FileResult finishes a PUT or GET.
type FileResult struct {
	OK        bool     `json:"ok"`
	Error     string   `json:"error,omitempty"`
	Permanent bool     `json:"permanent,omitempty"`
	Paths     []string `json:"paths,omitempty"`
	DestDir   string   `json:"destDir,omitempty"`
}

// ---- compact binary file chunk headers ----

// EncFileChunkHeader encodes (entryIdx, offset, crc32) into a 16-byte header.
func EncFileChunkHeader(entryIdx uint32, offset int64, crc uint32) [16]byte {
	var b [16]byte
	binary.LittleEndian.PutUint32(b[0:4], entryIdx)
	binary.LittleEndian.PutUint64(b[4:12], uint64(offset))
	binary.LittleEndian.PutUint32(b[12:16], crc)
	return b
}

// DecFileChunkHeader decodes a MsgFileChunk payload into header fields and raw data.
func DecFileChunkHeader(b []byte) (entryIdx uint32, offset int64, crc uint32, data []byte, err error) {
	if len(b) < 16 {
		return 0, 0, 0, nil, errShort
	}
	entryIdx = binary.LittleEndian.Uint32(b[0:4])
	offset = int64(binary.LittleEndian.Uint64(b[4:12]))
	crc = binary.LittleEndian.Uint32(b[12:16])
	return entryIdx, offset, crc, b[16:], nil
}

// EncFileChunkAck encodes (entryIdx, offset) into a 12-byte ACK payload.
func EncFileChunkAck(entryIdx uint32, offset int64) [12]byte {
	var b [12]byte
	binary.LittleEndian.PutUint32(b[0:4], entryIdx)
	binary.LittleEndian.PutUint64(b[4:12], uint64(offset))
	return b
}

// DecFileChunkAck decodes a MsgFileChunkAck payload.
func DecFileChunkAck(b []byte) (entryIdx uint32, offset int64, err error) {
	if len(b) != 12 {
		return 0, 0, errShort
	}
	return binary.LittleEndian.Uint32(b[0:4]), int64(binary.LittleEndian.Uint64(b[4:12])), nil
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
