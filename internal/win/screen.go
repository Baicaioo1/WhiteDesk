//go:build windows

package win

import (
	"errors"
	"log"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"landesk/internal/platform"
	"landesk/internal/proto"
)

// ---- monitors ----

var (
	monMu       sync.Mutex
	monResult   []proto.Monitor
	monCallback = syscall.NewCallback(func(hmon, hdc, rect, data uintptr) uintptr {
		var mi MONITORINFOEXW
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		if r, _, _ := pGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi))); r != 0 {
			rc := mi.RcMonitor
			monResult = append(monResult, proto.Monitor{
				X: int(rc.Left), Y: int(rc.Top), W: int(rc.Right - rc.Left), H: int(rc.Bottom - rc.Top),
				Primary: mi.DwFlags&MONITORINFOF_PRIMARY != 0,
				Name:    syscall.UTF16ToString(mi.SzDevice[:]),
			})
		}
		return 1
	})
)

// Screen implements platform.Screen (DXGI with GDI fallback).
type Screen struct{}

// Monitors lists displays in virtual-desktop coordinates.
func (Screen) Monitors() ([]proto.Monitor, error) {
	monMu.Lock()
	defer monMu.Unlock()
	monResult = nil
	pEnumDisplayMonitors.Call(0, 0, monCallback, 0)
	if len(monResult) == 0 {
		return nil, errors.New("no monitors")
	}
	out := append([]proto.Monitor(nil), monResult...)
	return out, nil
}

// Open creates a capturer for one monitor: DXGI Desktop Duplication when
// possible, GDI otherwise (e.g. on the UAC secure desktop or old drivers).
func (Screen) Open(m proto.Monitor) (platform.Capturer, error) {
	if c, err := openDXGI(m); err == nil {
		return c, nil
	} else {
		logOnce("DXGI capture unavailable, using GDI: " + err.Error())
	}
	return openGDI(m)
}

var (
	logged   = map[string]bool{}
	loggedMu sync.Mutex
	// Logf receives diagnostic messages (set by the UI).
	Logf = func(string) {}
)

func logOnce(s string) {
	loggedMu.Lock()
	defer loggedMu.Unlock()
	if !logged[s] {
		logged[s] = true
		Logf(s)
	}
}

// ---- cursor ----

// Standard cursor shapes, in protocol order (id = index + 1). The viewer
// shows the same shape locally, so pointer movement has no network latency.
var standardCursorIDs = []uintptr{32512, 32513, 32514, 32515, 32516, 32642, 32643, 32644, 32645, 32646, 32648, 32649, 32650, 32651}

var (
	stdCursorOnce sync.Once
	stdCursors    map[uintptr]byte
)

type cursorState struct {
	h       uintptr
	x, y    int
	showing bool
	id      byte
}

func currentCursor() cursorState {
	stdCursorOnce.Do(func() {
		stdCursors = map[uintptr]byte{}
		for i, id := range standardCursorIDs {
			if h := LoadCursor(id); h != 0 {
				stdCursors[h] = byte(i + 1)
			}
		}
	})
	var ci CURSORINFO
	ci.CbSize = uint32(unsafe.Sizeof(ci))
	if r, _, _ := pGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 || ci.Flags&CURSOR_SHOWING == 0 || ci.HCursor == 0 {
		// On a freshly booted Windows PC before any physical mouse packet arrives
		// (or on a headless PC without a physical mouse), Windows sets ci.Flags to
		// 0 or CURSOR_SUPPRESSED (0x02). Never hide the remote viewer's cursor in
		// that state — fall back to standard Arrow so the user can always see and
		// control the pointer!
		return cursorState{id: proto.CursorArrow}
	}
	id, ok := stdCursors[ci.HCursor]
	if !ok {
		id = proto.CursorCustom
	}
	return cursorState{h: ci.HCursor, x: int(ci.PtScreenPos.X), y: int(ci.PtScreenPos.Y), showing: true, id: id}
}

// CursorID implements platform.CursorSource.
func (Screen) CursorID() byte { return currentCursor().id }

var (
	hotMu sync.Mutex
	hot   = map[uintptr][2]int{}
)

func hotspot(h uintptr) (int, int) {
	hotMu.Lock()
	defer hotMu.Unlock()
	if v, ok := hot[h]; ok {
		return v[0], v[1]
	}
	var ii ICONINFO
	v := [2]int{}
	if r, _, _ := pGetIconInfo.Call(h, uintptr(unsafe.Pointer(&ii))); r != 0 {
		v = [2]int{int(ii.XHotspot), int(ii.YHotspot)}
		if ii.HbmMask != 0 {
			pDeleteObject.Call(ii.HbmMask)
		}
		if ii.HbmColor != 0 {
			pDeleteObject.Call(ii.HbmColor)
		}
	}
	if len(hot) > 256 {
		hot = map[uintptr][2]int{}
	}
	hot[h] = v
	return v[0], v[1]
}

// dibTarget is a GDI DIB section whose pixels are the frame buffer, so GDI
// can draw custom cursors into it.
type dibTarget struct {
	memDC, bmp, old uintptr
	frame           platform.Frame
}

func newDIBTarget(w, h int) (*dibTarget, error) {
	t := &dibTarget{}
	screenDC, _, _ := pGetDC.Call(0)
	defer pReleaseDC.Call(0, screenDC)
	t.memDC, _, _ = pCreateCompatibleDC.Call(screenDC)
	bmi := BITMAPINFO{Header: BITMAPINFOHEADER{BiWidth: int32(w), BiHeight: -int32(h), BiPlanes: 1, BiBitCount: 32, BiCompression: BI_RGB}}
	bmi.Header.BiSize = uint32(unsafe.Sizeof(bmi.Header))
	var bits unsafe.Pointer
	t.bmp, _, _ = pCreateDIBSection.Call(screenDC, uintptr(unsafe.Pointer(&bmi)), DIB_RGB_COLORS, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if t.bmp == 0 || bits == nil {
		t.close()
		return nil, errors.New("CreateDIBSection failed")
	}
	t.old, _, _ = pSelectObject.Call(t.memDC, t.bmp)
	t.frame = platform.Frame{W: w, H: h, Pix: unsafe.Slice((*byte)(bits), w*h*4)}
	return t, nil
}

func (t *dibTarget) close() {
	if t.memDC != 0 {
		if t.old != 0 {
			pSelectObject.Call(t.memDC, t.old)
		}
		pDeleteDC.Call(t.memDC)
		t.memDC = 0
	}
	if t.bmp != 0 {
		pDeleteObject.Call(t.bmp)
		t.bmp = 0
	}
}

// cursorBackup remembers the pixels under a drawn cursor.
type cursorBackup struct {
	x, y, w, h int
	pix        []byte
}

func (b *cursorBackup) active() bool { return b.pix != nil }

func (b *cursorBackup) restore(t *dibTarget) {
	if b.pix == nil {
		return
	}
	stride := t.frame.W * 4
	for y := 0; y < b.h; y++ {
		copy(t.frame.Pix[(b.y+y)*stride+b.x*4:], b.pix[y*b.w*4:(y+1)*b.w*4])
	}
	b.pix = nil
}

// drawCustomCursor draws the current cursor into the frame if it is not a
// standard shape (standard shapes are rendered by the viewer). It saves the
// pixels underneath into b. Returns true if something was drawn.
func (t *dibTarget) drawCustomCursor(m proto.Monitor, b *cursorBackup) bool {
	cs := currentCursor()
	if !cs.showing || cs.id != proto.CursorCustom {
		return false
	}
	hx, hy := hotspot(cs.h)
	x := cs.x - hx - m.X
	y := cs.y - hy - m.Y
	const sz = 128 // generous: large / high-DPI cursors
	x0, y0 := max(0, x), max(0, y)
	x1, y1 := min(m.W, x+sz), min(m.H, y+sz)
	if x1 <= x0 || y1 <= y0 {
		return false
	}
	pGdiFlush.Call()
	b.x, b.y, b.w, b.h = x0, y0, x1-x0, y1-y0
	b.pix = make([]byte, b.w*b.h*4)
	stride := m.W * 4
	for yy := 0; yy < b.h; yy++ {
		copy(b.pix[yy*b.w*4:(yy+1)*b.w*4], t.frame.Pix[(y0+yy)*stride+x0*4:])
	}
	pDrawIconEx.Call(t.memDC, uintptr(x), uintptr(y), cs.h, 0, 0, 0, 0, DI_NORMAL)
	pGdiFlush.Call()
	return true
}

// ---- GDI capturer (fallback) ----

type gdiCapturer struct {
	mon      proto.Monitor
	screenDC uintptr
	out      *dibTarget
	saved    cursorBackup
}

func openGDI(m proto.Monitor) (platform.Capturer, error) {
	c := &gdiCapturer{mon: m}
	c.screenDC, _, _ = pGetDC.Call(0)
	if c.screenDC == 0 {
		return nil, errors.New("GetDC failed")
	}
	var err error
	if c.out, err = newDIBTarget(m.W, m.H); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *gdiCapturer) Method() string { return "GDI" }

func (c *gdiCapturer) Capture() (*platform.Frame, error) {
	r, _, err := pBitBlt.Call(c.out.memDC, 0, 0, uintptr(c.mon.W), uintptr(c.mon.H), c.screenDC, uintptr(c.mon.X), uintptr(c.mon.Y), SRCCOPY)
	if r == 0 {
		return nil, err
	}
	c.saved = cursorBackup{}
	c.out.drawCustomCursor(c.mon, &c.saved)
	pGdiFlush.Call()
	f := c.out.frame
	return &f, nil
}

func (c *gdiCapturer) Close() {
	if c.out != nil {
		c.out.close()
		c.out = nil
	}
	if c.screenDC != 0 {
		pReleaseDC.Call(0, c.screenDC)
		c.screenDC = 0
	}
}

// ---- input injection ----

const (
	inputMouseType    = 0
	inputKeyboardType = 1

	mouseeventfMove        = 0x0001
	mouseeventfLeftDown    = 0x0002
	mouseeventfLeftUp      = 0x0004
	mouseeventfRightDown   = 0x0008
	mouseeventfRightUp     = 0x0010
	mouseeventfMiddleDown  = 0x0020
	mouseeventfMiddleUp    = 0x0040
	mouseeventfXDown       = 0x0080
	mouseeventfXUp         = 0x0100
	mouseeventfWheel       = 0x0800
	mouseeventfHWheel      = 0x1000
	mouseeventfVirtualDesk = 0x4000
	mouseeventfAbsolute    = 0x8000

	keyeventfExtended = 0x0001
	keyeventfKeyUp    = 0x0002
	keyeventfScanCode = 0x0008
)

type mouseInput struct {
	Dx, Dy    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type keybdInput struct {
	Vk, Scan  uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// Layouts match the C INPUT union on both 32 and 64 bit.
type inputMouse struct {
	Type uint32
	Mi   mouseInput
}

type inputKbd struct {
	Type uint32
	Ki   keybdInput
	_    [8]byte
}

// Injector implements platform.Injector on a dedicated windowless OS thread so
// SetThreadDesktop onto WinSta0\Winlogon (boot Lock Screen / UAC) and
// WinSta0\Default NEVER fails with ERROR_BUSY due to reused GUI threads!
type Injector struct {
	OnBlocked func() // called when Windows UIPI blocks input to an elevated window (e.g. Task Manager)
}

var (
	inputOnce    sync.Once
	inputCh      chan func()
	inputMoveSig chan struct{}
	inputMoveMu  sync.Mutex
	inputMoveX   int
	inputMoveY   int
	inputMoveHas bool
	inputMoveInj Injector
	lastAutoWake time.Time
)

func flushPendingMoveOnThread() {
	inputMoveMu.Lock()
	ok, x, y, inj := inputMoveHas, inputMoveX, inputMoveY, inputMoveInj
	inputMoveHas = false
	inputMoveMu.Unlock()
	if ok {
		SwitchToInputDesktop()
		inj.execMouseMoveOnThread(x, y)
	}
}

func ensureInputWorker() {
	inputOnce.Do(func() {
		inputCh = make(chan func(), 1024)
		inputMoveSig = make(chan struct{}, 1)
		ready := make(chan struct{})
		go func() {
			// Lock a fresh OS thread from birth that NEVER creates any HWND or hook,
			// guaranteeing SetThreadDesktop always succeeds across boot/logon/UAC!
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			ForceSwitchToInputDesktop()
			close(ready)
			for {
				select {
				case fn := <-inputCh:
					flushPendingMoveOnThread()
					SwitchToInputDesktop()
					fn()
					continue
				default:
				}
				select {
				case fn := <-inputCh:
					flushPendingMoveOnThread()
					SwitchToInputDesktop()
					fn()
				case <-inputMoveSig:
					flushPendingMoveOnThread()
				}
			}
		}()
		<-ready
	})
}

func runOnInputThread(fn func()) {
	ensureInputWorker()
	select {
	case inputCh <- fn:
	default:
	}
}

// ActivateMouseCursor wakes the Windows kernel mouse subsystem on fresh boot
// (clearing CURSOR_SUPPRESSED and initializing pointer coordinates) without
// requiring physical mouse movement on the controlled PC.
func ActivateMouseCursor() {
	runOnInputThread(func() {
		ForceSwitchToInputDesktop()
		if pEnableMouseInPointer.Find() == nil {
			pEnableMouseInPointer.Call(1)
		}
		if pSystemParametersInfoW.Find() == nil {
			pSystemParametersInfoW.Call(0x0057 /*SPI_SETCURSORS*/, 0, 0, 0)
		}
		pShowCursor.Call(1)

		// If cursor is stuck at (0,0) on fresh boot, place it near primary center.
		var pt POINT
		pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
		if pt.X == 0 && pt.Y == 0 {
			cx, cy := GetSystemMetrics(0 /*SM_CXSCREEN*/)/2, GetSystemMetrics(1 /*SM_CYSCREEN*/)/2
			if cx > 0 && cy > 0 {
				pSetCursorPos.Call(uintptr(cx), uintptr(cy))
			}
		}

		// Inject a tiny relative (+2,+2) / (-2,-2) hardware motion pair:
		// Windows win32kbase requires relative MOUSEEVENTF_MOVE (without ABSOLUTE)
		// to exit fresh-boot CURSOR_SUPPRESSED state when no physical mouse moved!
		jiggle := [2]inputMouse{
			{Type: inputMouseType, Mi: mouseInput{Dx: 2, Dy: 2, Flags: mouseeventfMove}},
			{Type: inputMouseType, Mi: mouseInput{Dx: -2, Dy: -2, Flags: mouseeventfMove}},
		}
		r, _, _ := pSendInput.Call(2, uintptr(unsafe.Pointer(&jiggle[0])), unsafe.Sizeof(jiggle[0]))
		runtime.KeepAlive(jiggle)
		if r == 0 {
			ForceSwitchToInputDesktop()
			pSendInput.Call(2, uintptr(unsafe.Pointer(&jiggle[0])), unsafe.Sizeof(jiggle[0]))
			runtime.KeepAlive(jiggle)
		}
	})
}

func (inj Injector) checkBlocked(sent uintptr, err error) {
	if sent == 0 {
		if inj.OnBlocked != nil && !IsAdmin() && !IsSystem() {
			inj.OnBlocked()
		} else {
			log.Printf("SendInput returned 0 (isSystem=%v isAdmin=%v err=%v)", IsSystem(), IsAdmin(), err)
		}
	}
}

func (inj Injector) sendMouseOnThread(mi mouseInput) {
	in := inputMouse{Type: inputMouseType, Mi: mi}
	r, _, err := pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	runtime.KeepAlive(in)
	if r == 0 {
		// Desktop may have just transitioned (e.g. boot Winlogon -> Default);
		// force re-attach thread desktop and retry immediately!
		ForceSwitchToInputDesktop()
		r, _, err = pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
		runtime.KeepAlive(in)
	}
	inj.checkBlocked(r, err)
}

// MouseMove moves to absolute virtual-desktop pixel coordinates, coalescing
// rapid updates so dragged windows never accumulate stale cursor backlog.
func (inj Injector) MouseMove(x, y int) {
	ensureInputWorker()
	inputMoveMu.Lock()
	inputMoveX, inputMoveY, inputMoveInj, inputMoveHas = x, y, inj, true
	inputMoveMu.Unlock()
	select {
	case inputMoveSig <- struct{}{}:
	default:
	}
}

func (inj Injector) execMouseMoveOnThread(x, y int) {
	// Self-healing cursor wake: if Windows re-suppressed the cursor (e.g. after
	// boot LogonUI init or touch/lock transition), fire a 1px relative motion
	// pulse to wake win32kbase cursor visibility immediately!
	if time.Since(lastAutoWake) > 500*time.Millisecond {
		var ci CURSORINFO
		ci.CbSize = uint32(unsafe.Sizeof(ci))
		if r, _, _ := pGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 || ci.Flags&CURSOR_SHOWING == 0 {
			lastAutoWake = time.Now()
			pShowCursor.Call(1)
			wake := [2]inputMouse{
				{Type: inputMouseType, Mi: mouseInput{Dx: 1, Dy: 1, Flags: mouseeventfMove}},
				{Type: inputMouseType, Mi: mouseInput{Dx: -1, Dy: -1, Flags: mouseeventfMove}},
			}
			pSendInput.Call(2, uintptr(unsafe.Pointer(&wake[0])), unsafe.Sizeof(wake[0]))
			runtime.KeepAlive(wake)
		}
	}

	// Always call SetCursorPos first so kernel pointer position updates even
	// before virtual-desktop metrics settle during early boot!
	pSetCursorPos.Call(uintptr(int32(x)), uintptr(int32(y)))

	vx, vy := GetSystemMetrics(SM_XVIRTUALSCREEN), GetSystemMetrics(SM_YVIRTUALSCREEN)
	vw, vh := GetSystemMetrics(SM_CXVIRTUALSCREEN), GetSystemMetrics(SM_CYVIRTUALSCREEN)
	flags := uint32(mouseeventfMove | mouseeventfAbsolute | mouseeventfVirtualDesk)
	if vw < 2 || vh < 2 {
		vx, vy = 0, 0
		vw, vh = GetSystemMetrics(0 /*SM_CXSCREEN*/), GetSystemMetrics(1 /*SM_CYSCREEN*/)
		flags = mouseeventfMove | mouseeventfAbsolute
	}
	if vw < 2 || vh < 2 {
		return
	}
	dx := ((x - vx) * 65535) / (vw - 1)
	dy := ((y - vy) * 65535) / (vh - 1)
	inj.sendMouseOnThread(mouseInput{Dx: int32(dx), Dy: int32(dy), Flags: flags})
}

// MouseButton presses / releases a button.
func (inj Injector) MouseButton(btn byte, down bool) {
	var f, data uint32
	switch btn {
	case proto.BtnLeft:
		f = pick(down, mouseeventfLeftDown, mouseeventfLeftUp)
	case proto.BtnRight:
		f = pick(down, mouseeventfRightDown, mouseeventfRightUp)
	case proto.BtnMiddle:
		f = pick(down, mouseeventfMiddleDown, mouseeventfMiddleUp)
	case proto.BtnX1, proto.BtnX2:
		f = pick(down, mouseeventfXDown, mouseeventfXUp)
		data = 1
		if btn == proto.BtnX2 {
			data = 2
		}
	default:
		return
	}
	runOnInputThread(func() {
		inj.sendMouseOnThread(mouseInput{Flags: f, MouseData: data})
	})
}

// Wheel scrolls vertically or horizontally.
func (inj Injector) Wheel(delta int, horiz bool) {
	f := uint32(mouseeventfWheel)
	if horiz {
		f = mouseeventfHWheel
	}
	runOnInputThread(func() {
		inj.sendMouseOnThread(mouseInput{Flags: f, MouseData: uint32(int32(delta))})
	})
}

// Key sends a key event, by scan code when available.
func (inj Injector) Key(vk, scan uint16, extended, up bool) {
	var f uint32
	// Scan codes are layout independent and work in games, but a few keys
	// (Pause, NumLock, PrintScreen, media/browser keys) are only reliable by VK.
	byVK := vk == 0x13 || vk == 0x90 || vk == 0x2C || (vk >= 0xA6 && vk <= 0xB7)
	if scan != 0 && !byVK {
		f |= keyeventfScanCode
	}
	if extended {
		f |= keyeventfExtended
	}
	if up {
		f |= keyeventfKeyUp
	}
	runOnInputThread(func() {
		in := inputKbd{Type: inputKeyboardType, Ki: keybdInput{Vk: vk, Scan: scan, Flags: f}}
		r, _, err := pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
		runtime.KeepAlive(in)
		if r == 0 {
			ForceSwitchToInputDesktop()
			r, _, err = pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
			runtime.KeepAlive(in)
		}
		inj.checkBlocked(r, err)
	})
}

func pick(c bool, a, b uint32) uint32 {
	if c {
		return a
	}
	return b
}
