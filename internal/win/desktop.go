//go:build windows

package win

import (
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	wtsapi32 = syscall.NewLazyDLL("wtsapi32.dll")
	userenv  = syscall.NewLazyDLL("userenv.dll")

	pOpenInputDesktop           = user32.NewProc("OpenInputDesktop")
	pGetThreadDesktop           = user32.NewProc("GetThreadDesktop")
	pSetThreadDesktop           = user32.NewProc("SetThreadDesktop")
	pCloseDesktop               = user32.NewProc("CloseDesktop")
	pGetUserObjectInformationW  = user32.NewProc("GetUserObjectInformationW")
	pGetCurrentThreadId         = kernel32.NewProc("GetCurrentThreadId")
	pGetCurrentProcess          = kernel32.NewProc("GetCurrentProcess")
	pWTSGetActiveConsoleSession = kernel32.NewProc("WTSGetActiveConsoleSessionId")
	pCreateWellKnownSid         = advapi32.NewProc("CreateWellKnownSid")
	pCheckTokenMembership       = advapi32.NewProc("CheckTokenMembership")
	pWTSQueryUserToken          = wtsapi32.NewProc("WTSQueryUserToken")
	pGetUserProfileDirectoryW   = userenv.NewProc("GetUserProfileDirectoryW")
)

const (
	desktopAllAccess  = 0x01FF
	uoiName           = 2
	winLocalSystemSid = 22
)

var (
	deskMu      sync.Mutex
	heldDesks   = map[uint32]uintptr{} // tid -> previously set input desktop handle
	sysOnce     sync.Once
	isSysCached bool
)

func desktopName(hDesk uintptr) string {
	if hDesk == 0 {
		return ""
	}
	var buf [128]uint16
	var needed uint32
	r, _, _ := pGetUserObjectInformationW.Call(hDesk, uoiName, uintptr(unsafe.Pointer(&buf[0])), unsafe.Sizeof(buf), uintptr(unsafe.Pointer(&needed)))
	runtime.KeepAlive(buf)
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}

// SwitchToInputDesktop attaches the calling OS-locked thread to the currently
// active input desktop (e.g. WinSta0\Default or WinSta0\Winlogon for UAC,
// Lock Screen, Login Screen, and post-Windows-Update sign-in).
// Returns true if the thread switched to a different desktop.
func SwitchToInputDesktop() bool {
	return switchInputDesktop(false)
}

// ForceSwitchToInputDesktop unconditionally re-opens and binds the active input
// desktop on the calling windowless thread (recovers when Windows recreates the
// Default desktop object during boot -> logon transition or when SendInput returns 0).
func ForceSwitchToInputDesktop() bool {
	return switchInputDesktop(true)
}

func switchInputDesktop(force bool) bool {
	if pOpenInputDesktop.Find() != nil {
		return false
	}
	inp, _, _ := pOpenInputDesktop.Call(0, 0, 0x10000000 /*GENERIC_ALL*/)
	if inp == 0 {
		inp, _, _ = pOpenInputDesktop.Call(0, 0, desktopAllAccess)
	}
	if inp == 0 {
		return false
	}
	tidR, _, _ := pGetCurrentThreadId.Call()
	tid := uint32(tidR)
	if !force {
		cur, _, _ := pGetThreadDesktop.Call(uintptr(tid))
		curName := desktopName(cur)
		inpName := desktopName(inp)
		if inpName == "" || strings.EqualFold(curName, inpName) {
			pCloseDesktop.Call(inp)
			return false
		}
	}
	ok, _, _ := pSetThreadDesktop.Call(inp)
	if ok == 0 {
		pCloseDesktop.Call(inp)
		return false
	}
	deskMu.Lock()
	if prev := heldDesks[tid]; prev != 0 && prev != inp {
		pCloseDesktop.Call(prev)
	}
	heldDesks[tid] = inp
	deskMu.Unlock()
	return true
}

// IsSystem reports whether the current process runs as NT AUTHORITY\SYSTEM.
func IsSystem() bool {
	sysOnce.Do(func() {
		if pCreateWellKnownSid.Find() != nil || pCheckTokenMembership.Find() != nil {
			return
		}
		var sid [68]byte
		sz := uint32(len(sid))
		r, _, _ := pCreateWellKnownSid.Call(winLocalSystemSid, 0, uintptr(unsafe.Pointer(&sid[0])), uintptr(unsafe.Pointer(&sz)))
		if r == 0 {
			return
		}
		var member int32
		r2, _, _ := pCheckTokenMembership.Call(0, uintptr(unsafe.Pointer(&sid[0])), uintptr(unsafe.Pointer(&member)))
		runtime.KeepAlive(sid)
		isSysCached = r2 != 0 && member != 0
	})
	return isSysCached
}

// ActiveConsoleSessionID returns the active physical console session ID, or
// 0xFFFFFFFF if none is attached yet.
func ActiveConsoleSessionID() uint32 {
	if pWTSGetActiveConsoleSession.Find() != nil {
		return 0xFFFFFFFF
	}
	r, _, _ := pWTSGetActiveConsoleSession.Call()
	return uint32(r)
}

// ActiveConsoleUserHomeDir resolves the real interactive user's profile folder
// (e.g. C:\Users\Alice) when the host agent runs as NT AUTHORITY\SYSTEM.
func ActiveConsoleUserHomeDir() string {
	sid := ActiveConsoleSessionID()
	if sid == 0xFFFFFFFF || pWTSQueryUserToken.Find() != nil || pGetUserProfileDirectoryW.Find() != nil {
		return ""
	}
	var tok syscall.Handle
	r, _, _ := pWTSQueryUserToken.Call(uintptr(sid), uintptr(unsafe.Pointer(&tok)))
	if r == 0 || tok == 0 {
		return ""
	}
	defer syscall.CloseHandle(tok)

	var buf [260]uint16
	sz := uint32(len(buf))
	r2, _, _ := pGetUserProfileDirectoryW.Call(uintptr(tok), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&sz)))
	runtime.KeepAlive(buf)
	if r2 == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}
