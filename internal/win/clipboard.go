//go:build windows

package win

import (
	"encoding/binary"
	"errors"
	"log"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"landesk/internal/platform"
)

const (
	wmClipInvoke    = WM_APP + 1
	clipTimerID     = 1 // fast debounce for WM_CLIPBOARDUPDATE
	clipPollTimerID = 2 // 250ms sequence-number + console-user token check
	maxClipBytes    = 64 << 20
)

var (
	pGetClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")
	pImpersonateLoggedOnUser    = advapi32.NewProc("ImpersonateLoggedOnUser")
	pRevertToSelf               = advapi32.NewProc("RevertToSelf")

	clipClassOnce sync.Once
	clipMu        sync.Mutex
	clipWindows   = map[uintptr]*Clipboard{}
	clipProc            = syscall.NewCallback(clipWndProc)
	cfDropEffect        uintptr
	cfExcludeMonitor    uintptr
	cfCanIncludeHistory uintptr
	cfViewerIgnore      uintptr
)

// Clipboard implements platform.Clipboard. All clipboard access runs on one
// dedicated OS-locked thread that owns a message-only window. When running in
// the background SYSTEM agent, this dedicated thread impersonates the active
// logged-in console user's token so it reads and writes the interactive user's
// Windows 10/11 clipboard compartment rather than SYSTEM's isolated clipboard.
type Clipboard struct {
	hwnd          atomic.Uintptr
	updates       chan platform.ClipContent
	calls         chan func()
	closed        chan struct{}
	lastSeq       uint32
	pollTicks     uint32
	impersonating bool
	boundSess     uint32
	boundHasUser  bool
}

// NewClipboard starts watching the clipboard.
func NewClipboard() (*Clipboard, error) {
	c := &Clipboard{
		updates:   make(chan platform.ClipContent, 8),
		calls:     make(chan func(), 32),
		closed:    make(chan struct{}),
		boundSess: 0xFFFFFFFF,
	}
	ready := make(chan error, 1)
	go c.run(ready)
	select {
	case err := <-ready:
		if err != nil {
			return nil, err
		}
	case <-time.After(2 * time.Second):
		return nil, errors.New("clipboard init timeout")
	}
	return c, nil
}

func getClipSeq() uint32 {
	if pGetClipboardSequenceNumber.Find() != nil {
		return 0
	}
	r, _, _ := pGetClipboardSequenceNumber.Call()
	return uint32(r)
}

func queryConsoleUserToken() (uint32, syscall.Handle, bool) {
	sid := ActiveConsoleSessionID()
	if sid == 0xFFFFFFFF || pWTSQueryUserToken.Find() != nil {
		return sid, 0, false
	}
	var tok syscall.Handle
	r, _, _ := pWTSQueryUserToken.Call(uintptr(sid), uintptr(unsafe.Pointer(&tok)))
	if r == 0 || tok == 0 {
		return sid, 0, false
	}
	return sid, tok, true
}

func (c *Clipboard) revertImpersonation() {
	if c.impersonating {
		pRevertToSelf.Call()
		c.impersonating = false
	}
}

// bindUserAndWindow attaches this dedicated OS thread to the active input
// desktop, impersonates the logged-in console user when running as SYSTEM, and
// (re)creates the message-only clipboard window under that user's token.
func (c *Clipboard) bindUserAndWindow() error {
	if old := c.hwnd.Load(); old != 0 {
		KillTimer(old, clipTimerID)
		KillTimer(old, clipPollTimerID)
		pRemoveClipboardFormatListener.Call(old)
		DestroyWindow(old)
		clipMu.Lock()
		delete(clipWindows, old)
		clipMu.Unlock()
		c.hwnd.Store(0)
	}

	c.revertImpersonation()
	SwitchToInputDesktop()

	isSys := IsSystem()
	var sid uint32 = 0xFFFFFFFF
	hasUser := false
	if isSys && pImpersonateLoggedOnUser.Find() == nil {
		var tok syscall.Handle
		sid, tok, hasUser = queryConsoleUserToken()
		if hasUser {
			r, _, _ := pImpersonateLoggedOnUser.Call(uintptr(tok))
			syscall.CloseHandle(tok)
			if r != 0 {
				c.impersonating = true
			} else {
				hasUser = false
			}
		}
	}
	c.boundSess = sid
	c.boundHasUser = hasUser

	hwnd := CreateWindow(0, "WhiteDeskClipboard", "", 0, 0, 0, 0, 0, HWND_MESSAGE, 0)
	if hwnd == 0 && c.impersonating {
		// Fallback: create HWND as SYSTEM if desktop DACL restricted user HWND creation.
		c.revertImpersonation()
		hwnd = CreateWindow(0, "WhiteDeskClipboard", "", 0, 0, 0, 0, 0, HWND_MESSAGE, 0)
	}
	if hwnd == 0 {
		return errors.New("创建剪贴板窗口失败")
	}

	c.hwnd.Store(hwnd)
	clipMu.Lock()
	clipWindows[hwnd] = c
	clipMu.Unlock()
	pAddClipboardFormatListener.Call(hwnd)
	c.lastSeq = getClipSeq()
	SetTimer(hwnd, clipPollTimerID, 250)
	return nil
}

func (c *Clipboard) run(ready chan error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer c.revertImpersonation()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("clipboard thread panic: %v\n%s", r, debug.Stack())
		}
	}()

	clipClassOnce.Do(func() {
		RegisterClass("WhiteDeskClipboard", clipProc, 0, 0)
		regFmt := func(name string) uintptr {
			p := UTF16(name)
			r, _, _ := pRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(p)))
			runtime.KeepAlive(p)
			return r
		}
		cfDropEffect = regFmt("Preferred DropEffect")
		cfExcludeMonitor = regFmt("ExcludeClipboardContentFromMonitorProcessing")
		cfCanIncludeHistory = regFmt("CanIncludeInClipboardHistory")
		cfViewerIgnore = regFmt("Clipboard Viewer Ignore")
	})

	if err := c.bindUserAndWindow(); err != nil {
		ready <- err
		return
	}
	ready <- nil
	MessageLoop(nil)
	if old := c.hwnd.Load(); old != 0 {
		clipMu.Lock()
		delete(clipWindows, old)
		clipMu.Unlock()
		c.hwnd.Store(0)
	}
	close(c.closed)
}

func (c *Clipboard) emitCurrent() {
	if cc, ok := c.read(); ok {
		select {
		case c.updates <- cc:
		default:
			select {
			case <-c.updates:
			default:
			}
			c.updates <- cc
		}
	}
}

func clipWndProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	clipMu.Lock()
	c := clipWindows[hwnd]
	clipMu.Unlock()
	if c == nil {
		return DefWindowProc(hwnd, uint32(msg), wparam, lparam)
	}
	switch uint32(msg) {
	case WM_CLIPBOARDUPDATE:
		// Short 35ms debounce coalesces multi-format writes while staying instant for Ctrl+V.
		SetTimer(hwnd, clipTimerID, 35)
		return 0
	case WM_TIMER:
		switch wparam {
		case clipTimerID:
			KillTimer(hwnd, clipTimerID)
			c.lastSeq = getClipSeq()
			c.emitCurrent()
		case clipPollTimerID:
			c.pollTicks++
			// Every ~1s under SYSTEM, check whether a console user just logged in or
			// switched sessions so we re-bind our HWND to that user's clipboard token!
			if IsSystem() && c.pollTicks%4 == 0 {
				sid, tok, hasUser := queryConsoleUserToken()
				if tok != 0 {
					syscall.CloseHandle(tok)
				}
				if sid != c.boundSess || hasUser != c.boundHasUser {
					_ = c.bindUserAndWindow()
					return 0
				}
			}
			if seq := getClipSeq(); seq != 0 && seq != c.lastSeq {
				c.lastSeq = seq
				c.emitCurrent()
			}
		}
		return 0
	case wmClipInvoke:
		for {
			select {
			case f := <-c.calls:
				f()
			default:
				return 0
			}
		}
	case WM_CLOSE:
		KillTimer(hwnd, clipTimerID)
		KillTimer(hwnd, clipPollTimerID)
		pRemoveClipboardFormatListener.Call(hwnd)
		DestroyWindow(hwnd)
		return 0
	case WM_DESTROY:
		// Only quit the message loop on final Close(), not during user-token rebind.
		if c.hwnd.Load() == hwnd {
			PostQuitMessage(0)
		}
		return 0
	}
	return DefWindowProc(hwnd, uint32(msg), wparam, lparam)
}

// Updates delivers clipboard changes.
func (c *Clipboard) Updates() <-chan platform.ClipContent { return c.updates }

// Close stops watching.
func (c *Clipboard) Close() {
	if c == nil {
		return
	}
	h := c.hwnd.Load()
	if h == 0 {
		return
	}
	PostMessage(h, WM_CLOSE, 0, 0)
}

func (c *Clipboard) invoke(f func() error) error {
	if c == nil {
		return errors.New("clipboard nil")
	}
	done := make(chan error, 1)
	select {
	case c.calls <- func() { done <- f() }:
	case <-c.closed:
		return errors.New("clipboard closed")
	default:
		return errors.New("clipboard busy")
	}
	if h := c.hwnd.Load(); h != 0 {
		PostMessage(h, wmClipInvoke, 0, 0)
	}
	select {
	case err := <-done:
		return err
	case <-time.After(1500 * time.Millisecond):
		return errors.New("clipboard timeout")
	case <-c.closed:
		return errors.New("clipboard closed")
	}
}

func (c *Clipboard) ensureTokenFresh() {
	if !IsSystem() {
		return
	}
	sid, tok, hasUser := queryConsoleUserToken()
	if tok != 0 {
		syscall.CloseHandle(tok)
	}
	if sid != c.boundSess || hasUser != c.boundHasUser {
		_ = c.bindUserAndWindow()
	}
}

func (c *Clipboard) open(forWrite bool) bool {
	c.ensureTokenFresh()
	for i := 0; i < 16; i++ {
		if h := c.hwnd.Load(); h != 0 {
			if r, _, _ := pOpenClipboard.Call(h); r != 0 {
				return true
			}
		}
		if !forWrite {
			if r, _, _ := pOpenClipboard.Call(0); r != 0 {
				return true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func globalBytes(h uintptr) []byte {
	if h == 0 {
		return nil
	}
	size, _, _ := pGlobalSize.Call(h)
	if size == 0 || size > maxClipBytes {
		return nil
	}
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 {
		return nil
	}
	defer pGlobalUnlock.Call(h)
	return append([]byte(nil), unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&p))), size)...)
}

func available(f uintptr) bool {
	r, _, _ := pIsClipboardFormatAvailable.Call(f)
	return r != 0
}

func isSensitiveClipboard() bool {
	if cfExcludeMonitor != 0 && available(cfExcludeMonitor) {
		return true
	}
	if cfViewerIgnore != 0 && available(cfViewerIgnore) {
		return true
	}
	if cfCanIncludeHistory != 0 && available(cfCanIncludeHistory) {
		h, _, _ := pGetClipboardData.Call(cfCanIncludeHistory)
		if b := globalBytes(h); len(b) >= 4 && binary.LittleEndian.Uint32(b[:4]) == 0 {
			return true
		}
	}
	return false
}

func (c *Clipboard) read() (platform.ClipContent, bool) {
	var cc platform.ClipContent
	if !c.open(false) {
		return cc, false
	}
	defer pCloseClipboard.Call()
	if isSensitiveClipboard() {
		return cc, false
	}
	if available(CF_HDROP) {
		h, _, _ := pGetClipboardData.Call(CF_HDROP)
		if h != 0 {
			cc.Files = DropFiles(h)
		}
		return cc, len(cc.Files) > 0
	}
	if available(CF_UNICODETEXT) {
		h, _, _ := pGetClipboardData.Call(CF_UNICODETEXT)
		if b := globalBytes(h); len(b) >= 2 {
			u := unsafe.Slice((*uint16)(unsafe.Pointer(&b[0])), len(b)/2)
			n := 0
			for n < len(u) && u[n] != 0 {
				n++
			}
			cc.Text = string(utf16.Decode(u[:n]))
			cc.HasText = true
			runtime.KeepAlive(b)
		}
		// text wins: rich apps (Office) also offer lazily rendered bitmaps
		return cc, cc.HasText
	}
	if available(CF_DIB) {
		h, _, _ := pGetClipboardData.Call(CF_DIB)
		cc.DIB = trimDIB(globalBytes(h))
	}
	return cc, !cc.Empty()
}

// Read returns a snapshot of the current system clipboard.
func (c *Clipboard) Read() (platform.ClipContent, error) {
	var out platform.ClipContent
	err := c.invoke(func() error {
		cc, _ := c.read()
		out = cc
		return nil
	})
	return out, err
}

// trimDIB cuts the allocation padding GlobalSize may report, so the same
// image always hashes the same (prevents clipboard ping-pong).
func trimDIB(b []byte) []byte {
	if len(b) < 40 {
		return b
	}
	le := func(o int) uint32 { return uint32(b[o]) | uint32(b[o+1])<<8 | uint32(b[o+2])<<16 | uint32(b[o+3])<<24 }
	hdr := int(le(0))
	w := int(int32(le(4)))
	h := int(int32(le(8)))
	bpp := int(uint16(b[14]) | uint16(b[15])<<8)
	comp := le(16)
	sizeImage := int(le(20))
	clrUsed := int(le(32))
	if h < 0 {
		h = -h
	}
	pal := 0
	if bpp <= 8 {
		if clrUsed == 0 {
			clrUsed = 1 << bpp
		}
		pal = clrUsed * 4
	} else if clrUsed > 0 {
		pal = clrUsed * 4
	}
	if comp == 3 && hdr == 40 { // BI_BITFIELDS masks
		pal += 12
	}
	img := sizeImage
	if img == 0 || comp == 0 || comp == 3 {
		img = ((w*bpp + 31) / 32) * 4 * h
	}
	total := hdr + pal + img
	if total > 0 && total < len(b) {
		return b[:total]
	}
	return b
}

func setGlobal(format uintptr, data []byte) error {
	h, _, err := pGlobalAlloc.Call(GMEM_MOVEABLE, uintptr(max(1, len(data))))
	if h == 0 {
		return err
	}
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 {
		pGlobalFree.Call(h)
		return errors.New("GlobalLock failed")
	}
	if len(data) > 0 {
		copy(unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&p))), len(data)), data)
	}
	runtime.KeepAlive(data)
	pGlobalUnlock.Call(h)
	if r, _, err := pSetClipboardData.Call(format, h); r == 0 {
		pGlobalFree.Call(h)
		return err
	}
	return nil
}

func utf16Bytes(s string) []byte {
	u := append(utf16.Encode([]rune(s)), 0)
	b := make([]byte, len(u)*2)
	for i, v := range u {
		binary.LittleEndian.PutUint16(b[i*2:], v)
	}
	return b
}

// Set replaces the clipboard content.
func (c *Clipboard) Set(cc platform.ClipContent) error {
	return c.invoke(func() error {
		if !c.open(true) {
			log.Printf("Clipboard.Set: OpenClipboard failed (impersonating=%v sess=%d)", c.impersonating, c.boundSess)
			return errors.New("无法打开剪贴板")
		}
		defer func() {
			pCloseClipboard.Call()
			c.lastSeq = getClipSeq()
		}()
		pEmptyClipboard.Call()
		if len(cc.Files) > 0 {
			var buf []byte
			hdr := make([]byte, 20)
			hdr[0] = 20 // pFiles
			hdr[16] = 1 // fWide
			buf = append(buf, hdr...)
			for _, f := range cc.Files {
				b := utf16Bytes(f)
				buf = append(buf, b...)
			}
			buf = append(buf, 0, 0)
			if err := setGlobal(CF_HDROP, buf); err != nil {
				return err
			}
			if cfDropEffect != 0 {
				setGlobal(cfDropEffect, []byte{1, 0, 0, 0}) // DROPEFFECT_COPY
			}
			return nil
		}
		if cc.HasText {
			if err := setGlobal(CF_UNICODETEXT, utf16Bytes(cc.Text)); err != nil {
				log.Printf("Clipboard.Set CF_UNICODETEXT failed: %v", err)
				return err
			}
		}
		if len(cc.DIB) > 0 {
			if err := setGlobal(CF_DIB, cc.DIB); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---- visual styles ----

type actCtx struct {
	CbSize                 uint32
	DwFlags                uint32
	LpSource               *uint16
	WProcessorArchitecture uint16
	WLangId                uint16
	LpAssemblyDirectory    *uint16
	LpResourceName         *uint16
	LpApplicationName      *uint16
	HModule                uintptr
}

const commonControlsManifest = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
</assembly>`

// EnableVisualStyles activates Common Controls v6 for the calling thread
// (modern-looking buttons and edits) without an embedded manifest.
func EnableVisualStyles(manifestPath string, write func(path, content string) error) {
	if write(manifestPath, commonControlsManifest) != nil {
		return
	}
	src := UTF16(manifestPath)
	ac := actCtx{LpSource: src}
	ac.CbSize = uint32(unsafe.Sizeof(ac))
	h, _, _ := pCreateActCtxW.Call(uintptr(unsafe.Pointer(&ac)))
	runtime.KeepAlive(ac)
	runtime.KeepAlive(src)
	if h == 0 || h == ^uintptr(0) {
		return
	}
	var cookie uintptr
	pActivateActCtx.Call(h, uintptr(unsafe.Pointer(&cookie)))
	icc := struct{ Size, ICC uint32 }{8, 0x0000FFFF}
	pInitCommonControlsEx.Call(uintptr(unsafe.Pointer(&icc)))
	runtime.KeepAlive(icc)
}
