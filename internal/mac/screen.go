//go:build darwin && cgo

package mac

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -mmacosx-version-min=12.3
#cgo LDFLAGS: -mmacosx-version-min=12.3 -framework Cocoa -framework QuartzCore -framework VideoToolbox -framework CoreMedia -framework CoreVideo -framework ScreenCaptureKit -framework ApplicationServices -framework IOSurface -framework IOKit
#include <stdlib.h>
#include "video_bridge.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"landesk/internal/platform"
	"landesk/internal/proto"
)

type displayMeta struct {
	displayID              uint32
	ptX, ptY, ptW, ptH     int
	monX, monY, monW, monH int
}

var (
	dispMu    sync.RWMutex
	dispCache []displayMeta
)

// HasScreenPermission reports whether macOS Screen Recording TCC permission is granted.
func HasScreenPermission() bool {
	return C.wd_mac_has_screen_permission() != 0
}

// ProbeScreenPermission checks live ScreenCaptureKit shareable content access
// after the user returns from System Settings without requiring an app restart.
func ProbeScreenPermission() bool {
	return C.wd_mac_probe_screen_permission() != 0
}

// RequestScreenPermission triggers macOS ScreenCaptureKit TCC registration & prompt.
// fastDenied is true if TCC rejected immediately without showing a prompt (e.g. stale hash).
func RequestScreenPermission() (granted bool, fastDenied bool) {
	var fd C.int
	ok := C.wd_mac_request_screen_permission(&fd) != 0
	return ok, fd != 0
}

// OpenScreenSettings opens System Settings -> Privacy & Security -> Screen Recording.
func OpenScreenSettings() {
	C.wd_mac_open_screen_settings()
}

// Screen implements platform.Screen, platform.H264Provider, and platform.CursorSource.
type Screen struct{}

func (Screen) CursorID() byte {
	// Zero-latency local hardware cursor matching the remote Mac's active cursor
	// (Arrow, IBeam, PointingHand, Crosshair, Resize), avoiding lagging video-baked cursor trails.
	id := int(C.wd_mac_current_cursor_id())
	if id <= 0 || id > 255 {
		return proto.CursorArrow
	}
	return byte(id)
}

func (Screen) Monitors() ([]proto.Monitor, error) {
	var raw [16]C.wd_mac_display_t
	n := int(C.wd_mac_list_displays(&raw[0], 16))
	if n <= 0 {
		return nil, errors.New("no active macOS displays")
	}
	mons := make([]proto.Monitor, n)
	metas := make([]displayMeta, n)
	vx := 0
	for i := 0; i < n; i++ {
		d := raw[i]
		w, h := int(d.cap_w), int(d.cap_h)
		mons[i] = proto.Monitor{
			X:       vx,
			Y:       0,
			W:       w,
			H:       h,
			Primary: d.primary != 0,
			Name:    fmt.Sprintf("Display-%d", i+1),
		}
		metas[i] = displayMeta{
			displayID: uint32(d.display_id),
			ptX:       int(d.pt_x),
			ptY:       int(d.pt_y),
			ptW:       int(d.pt_w),
			ptH:       int(d.pt_h),
			monX:      vx,
			monY:      0,
			monW:      w,
			monH:      h,
		}
		vx += w + 64
	}
	dispMu.Lock()
	dispCache = metas
	dispMu.Unlock()
	return mons, nil
}

func resolveDisplay(m proto.Monitor) (uint32, error) {
	dispMu.RLock()
	if len(dispCache) == 0 {
		dispMu.RUnlock()
		if _, err := (Screen{}).Monitors(); err != nil {
			return 0, err
		}
		dispMu.RLock()
	}
	defer dispMu.RUnlock()
	for _, dm := range dispCache {
		if dm.monX == m.X && dm.monW == m.W && dm.monH == m.H {
			return dm.displayID, nil
		}
	}
	if len(dispCache) > 0 {
		return dispCache[0].displayID, nil
	}
	return 0, errors.New("display not found")
}

func mapVirtualToQuartzPoint(vx, vy int) (float64, float64, bool) {
	dispMu.RLock()
	if len(dispCache) == 0 {
		dispMu.RUnlock()
		_, _ = (Screen{}).Monitors()
		dispMu.RLock()
	}
	defer dispMu.RUnlock()
	if len(dispCache) == 0 {
		return 0, 0, false
	}
	pick := dispCache[0]
	for _, dm := range dispCache {
		if vx >= dm.monX && vx < dm.monX+dm.monW {
			pick = dm
			break
		}
	}
	rx := max(0, min(pick.monW-1, vx-pick.monX))
	ry := max(0, min(pick.monH-1, vy-pick.monY))
	gx := float64(pick.ptX) + (float64(rx)/float64(max(1, pick.monW)))*float64(pick.ptW)
	gy := float64(pick.ptY) + (float64(ry)/float64(max(1, pick.monH)))*float64(pick.ptH)
	return gx, gy, true
}

type macH264Cap struct {
	h      unsafe.Pointer
	w, hPx int
}

func (Screen) OpenH264(m proto.Monitor, fps, bitrate int) (platform.H264Capturer, error) {
	did, err := resolveDisplay(m)
	if err != nil {
		return nil, err
	}
	w, h := m.W&^1, m.H&^1
	var errBuf [256]C.char
	ptr := C.wd_h264cap_open(C.uint32_t(did), C.int(w), C.int(h), C.int(fps), C.int(bitrate), &errBuf[0], 256)
	if ptr == nil {
		msg := C.GoString(&errBuf[0])
		if msg == "" {
			msg = "VideoToolbox H.264 unavailable"
		}
		return nil, errors.New(msg)
	}
	return &macH264Cap{h: ptr, w: w, hPx: h}, nil
}

func (c *macH264Cap) Method() string   { return "VT-H264" }
func (c *macH264Cap) Size() (w, h int) { return c.w, c.hPx }
func (c *macH264Cap) SetRate(fps, br int) {
	if c.h != nil {
		C.wd_h264cap_set_rate(c.h, C.int(fps), C.int(br))
	}
}

func (c *macH264Cap) NextPacket(waitMs int, forceIDR bool) ([]byte, bool, float64, float64, error) {
	if c.h == nil {
		return nil, false, 0, 0, errors.New("closed")
	}
	var outPtr *C.uint8_t
	var outLen, outKey C.int
	var capMs, encMs C.double
	f := C.int(0)
	if forceIDR {
		f = 1
	}
	rc := C.wd_h264cap_next(c.h, C.int(waitMs), f, &outPtr, &outLen, &outKey, &capMs, &encMs)
	if rc < 0 {
		return nil, false, 0, 0, errors.New("ScreenCaptureKit H.264 capture failed")
	}
	if rc == 0 || outPtr == nil || outLen <= 0 {
		return nil, false, 0, 0, nil
	}
	au := C.GoBytes(unsafe.Pointer(outPtr), outLen)
	C.free(unsafe.Pointer(outPtr))
	return au, outKey != 0, float64(capMs), float64(encMs), nil
}

func (c *macH264Cap) Close() {
	if c.h != nil {
		C.wd_h264cap_close(c.h)
		c.h = nil
	}
}

type macBGRACap struct {
	h     unsafe.Pointer
	frame platform.Frame
}

func (Screen) Open(m proto.Monitor) (platform.Capturer, error) {
	did, err := resolveDisplay(m)
	if err != nil {
		return nil, err
	}
	w, h := m.W&^1, m.H&^1
	var errBuf [256]C.char
	ptr := C.wd_bgracap_open(C.uint32_t(did), C.int(w), C.int(h), &errBuf[0], 256)
	if ptr == nil {
		msg := C.GoString(&errBuf[0])
		if msg == "" {
			msg = "ScreenCaptureKit BGRA unavailable"
		}
		return nil, errors.New(msg)
	}
	return &macBGRACap{
		h:     ptr,
		frame: platform.Frame{W: w, H: h, Pix: make([]byte, w*h*4)},
	}, nil
}

func (c *macBGRACap) Method() string { return "SCK" }

func (c *macBGRACap) Capture() (*platform.Frame, error) {
	if c.h == nil {
		return nil, errors.New("closed")
	}
	var unch C.int
	rc := C.wd_bgracap_capture(c.h, (*C.uint8_t)(unsafe.Pointer(&c.frame.Pix[0])), C.int(len(c.frame.Pix)), &unch)
	if rc < 0 {
		return nil, errors.New("ScreenCaptureKit BGRA capture failed")
	}
	c.frame.Unchanged = unch != 0
	f := c.frame
	return &f, nil
}

func (c *macBGRACap) Close() {
	if c.h != nil {
		C.wd_bgracap_close(c.h)
		c.h = nil
	}
}

// H264Sink decodes incoming H.264 frames via Apple VideoToolbox and presents
// their IOSurface directly onto a CALayer with zero CPU copies.
type H264Sink struct {
	mu sync.Mutex
	h  unsafe.Pointer
}

// NewH264Sink binds a VideoToolbox H.264 decoder to a Cocoa CALayer pointer.
func NewH264Sink(caLayer unsafe.Pointer) *H264Sink {
	return &H264Sink{h: C.wd_h264sink_create(caLayer)}
}

func (s *H264Sink) Configure(w, h int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.h == nil {
		return errors.New("closed")
	}
	C.wd_h264sink_reset(s.h, C.int(w), C.int(h))
	return nil
}

func (s *H264Sink) DecodeAndPresent(au []byte, _ bool) (decMs, paintMs float64, err error) {
	if len(au) == 0 {
		return 0, 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.h == nil {
		return 0, 0, errors.New("closed")
	}
	var dm, pm C.double
	rc := C.wd_h264sink_decode(s.h, (*C.uint8_t)(unsafe.Pointer(&au[0])), C.int(len(au)), &dm, &pm)
	if rc < 0 {
		return 0, 0, errors.New("VideoToolbox H.264 decode failed")
	}
	return float64(dm), float64(pm), nil
}

func (s *H264Sink) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.h != nil {
		C.wd_h264sink_close(s.h)
		s.h = nil
	}
}

// SelfTestH264Color encodes a 6-bar sRGB reference frame with 1-13-1 VUI metadata
// and verifies decoded 32BGRA pixels remain within strict RGB tolerance.
func SelfTestH264Color() error {
	var errBuf [256]C.char
	if C.wd_mac_selftest_h264_color(&errBuf[0], 256) != 0 {
		msg := C.GoString(&errBuf[0])
		if msg == "" {
			msg = "macOS H.264 color mapping self-test failed"
		}
		return errors.New(msg)
	}
	return nil
}
