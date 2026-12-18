// Package proto implements LanDesk's wire protocol: length-prefixed messages
// over a TLS connection that has been authenticated with a shared password.
package proto

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// MaxMessage is the largest single message payload accepted.
const MaxMessage = 64 << 20

// Channel types: each TCP connection carries exactly one kind of traffic so
// that a big file transfer never delays mouse input or video frames.
const (
	ChanControl byte = 1 // input events, clipboard, notices
	ChanVideo   byte = 2 // screen frames
	ChanFile    byte = 3 // one file transfer per connection
)

// Message types.
const (
	// control channel
	MsgMouseMove   byte = 1  // int32 x, int32 y (virtual-desktop pixels)
	MsgMouseButton byte = 2  // byte button, byte down
	MsgWheel       byte = 3  // int16 delta, byte horizontal
	MsgKey         byte = 4  // uint16 vk, uint16 scan, byte flags
	MsgClip        byte = 10 // JSON ClipData
	MsgClipFiles   byte = 11 // JSON ClipFilesOffer (host -> viewer)
	MsgNotice      byte = 12 // JSON Notice
	MsgPing        byte = 13
	MsgHostInfo    byte = 14 // JSON HostInfo
	MsgClientInfo  byte = 15 // JSON ClientInfo (viewer -> host)
	MsgPowerCmd    byte = 16 // JSON PowerCmd (viewer -> host)
	MsgPowerAck    byte = 17 // JSON FileResult (host -> viewer)
	MsgHostExit    byte = 18 // host -> viewer: controlled device stopped remote control

	// video channel
	MsgVideoStart    byte = 20 // JSON VideoSettings
	MsgVideoSettings byte = 21 // JSON VideoSettings
	MsgScreenInfo    byte = 22 // JSON ScreenInfo
	MsgFrame         byte = 23 // codec payload
	MsgFrameAck      byte = 24
	MsgCursor        byte = 25 // 1 byte cursor id (host -> viewer)
	MsgStats         byte = 26 // JSON Stats (host -> viewer, once per second)
	MsgH264Frame     byte = 27 // byte flags (bit0=keyframe) + Annex-B H.264 AU
	MsgRequestIDR    byte = 28 // viewer -> host: request immediate keyframe

	// file channel
	MsgFilePut      byte = 30 // JSON FileHeader, followed by entries
	MsgFileGet      byte = 31 // JSON FileHeader (ID set)
	MsgFileHeader   byte = 32 // JSON FileHeader reply to a GET
	MsgEntry        byte = 33 // JSON Entry, followed by Size raw bytes
	MsgEnd          byte = 34
	MsgResult       byte = 35 // JSON FileResult
	MsgFilePutV2    byte = 36 // JSON FileHeader (chunked resumable PUT)
	MsgFileGetV2    byte = 37 // JSON FileHeader (chunked resumable GET)
	MsgFileResume   byte = 38 // JSON FileResume (host -> viewer for PUT v2)
	MsgFileChunk    byte = 39 // uint32 idx, int64 offset, uint32 crc32, raw bytes
	MsgFileChunkAck byte = 40 // uint32 idx, int64 offset
)

// Key flags.
const (
	KeyExtended byte = 1
	KeyUp       byte = 2
)

// Mouse buttons.
const (
	BtnLeft   byte = 0
	BtnRight  byte = 1
	BtnMiddle byte = 2
	BtnX1     byte = 3
	BtnX2     byte = 4
)

// Conn is a message-oriented connection. Writes are goroutine-safe; reads
// must happen from a single goroutine.
type Conn struct {
	nc  net.Conn
	r   *bufio.Reader
	wmu sync.Mutex
	w   *bufio.Writer
}

// NewConn wraps a net.Conn with default control/video buffer sizes.
func NewConn(nc net.Conn) *Conn {
	return NewConnForChannel(nc, ChanControl)
}

// NewConnForChannel wraps a net.Conn with buffer sizes tuned for the channel.
func NewConnForChannel(nc net.Conn, ch byte) *Conn {
	bufSz := 64 << 10
	if ch == ChanFile {
		bufSz = 256 << 10
	}
	return &Conn{nc: nc, r: bufio.NewReaderSize(nc, bufSz), w: bufio.NewWriterSize(nc, bufSz)}
}

// WriteMsg writes one message whose payload is the concatenation of parts.
func (c *Conn) WriteMsg(t byte, parts ...[]byte) error {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	if n > MaxMessage {
		return fmt.Errorf("message too large: %d", n)
	}
	var hdr [5]byte
	hdr[0] = t
	binary.LittleEndian.PutUint32(hdr[1:], uint32(n))
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if _, err := c.w.Write(hdr[:]); err != nil {
		return err
	}
	for _, p := range parts {
		if _, err := c.w.Write(p); err != nil {
			return err
		}
	}
	return c.w.Flush()
}

// WriteJSON marshals v and sends it as message t.
func (c *Conn) WriteJSON(t byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteMsg(t, b)
}

// ReadMsg reads the next message.
func (c *Conn) ReadMsg() (byte, []byte, error) {
	return c.ReadMsgInto(nil)
}

// ReadMsgInto reads the next message, reusing buf when its capacity is large enough.
func (c *Conn) ReadMsgInto(buf []byte) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(c.r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.LittleEndian.Uint32(hdr[1:])
	if n > MaxMessage {
		return 0, nil, fmt.Errorf("message too large: %d", n)
	}
	if int(n) <= cap(buf) {
		buf = buf[:n]
	} else {
		buf = make([]byte, n)
	}
	if _, err := io.ReadFull(c.r, buf); err != nil {
		return 0, nil, err
	}
	return hdr[0], buf, nil
}

// ReadExpect reads a message and checks its type.
func (c *Conn) ReadExpect(t byte) ([]byte, error) {
	got, b, err := c.ReadMsg()
	if err != nil {
		return nil, err
	}
	if got != t {
		return nil, fmt.Errorf("unexpected message %d (want %d)", got, t)
	}
	return b, nil
}

// ReadJSON reads a message of type t and unmarshals it into v.
func (c *Conn) ReadJSON(t byte, v any) error {
	b, err := c.ReadExpect(t)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// RawReader gives access to the buffered reader for raw streams that follow
// a header message (file contents).
func (c *Conn) RawReader() io.Reader { return c.r }

// WriteRaw writes raw bytes (file contents). The caller must not interleave
// this with concurrent WriteMsg calls on the same connection.
func (c *Conn) WriteRaw(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.w.Write(p)
}

// Flush flushes raw writes.
func (c *Conn) Flush() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.w.Flush()
}

// SetReadDeadline sets the read deadline on the underlying connection.
func (c *Conn) SetReadDeadline(t time.Time) { _ = c.nc.SetReadDeadline(t) }

// SetWriteDeadline sets the write deadline on the underlying connection.
func (c *Conn) SetWriteDeadline(t time.Time) { _ = c.nc.SetWriteDeadline(t) }

// Close closes the underlying connection.
func (c *Conn) Close() error { return c.nc.Close() }

// RemoteAddr returns the peer address.
func (c *Conn) RemoteAddr() net.Addr { return c.nc.RemoteAddr() }

// ErrBadPassword is returned when authentication fails.
var ErrBadPassword = errors.New("密码错误")

// ErrHostExited is returned when the controlled host intentionally stops remote control.
var ErrHostExited = errors.New("该设备已退出远程")
