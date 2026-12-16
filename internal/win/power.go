//go:build windows

package win

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	pSetThreadExecutionState  = kernel32.NewProc("SetThreadExecutionState")
	pLookupPrivilegeValueW    = advapi32.NewProc("LookupPrivilegeValueW")
	pAdjustTokenPrivileges    = advapi32.NewProc("AdjustTokenPrivileges")
	pInitiateSystemShutdownEx = advapi32.NewProc("InitiateSystemShutdownExW")
	pExitWindowsEx            = user32.NewProc("ExitWindowsEx")
)

const (
	esSystemRequired   = 0x00000001
	esDisplayRequired  = 0x00000002
	esAwayModeRequired = 0x00000040
	esContinuous       = 0x80000000

	hwndBroadcast  = 0xFFFF
	scMonitorPower = 0xF170
)

// KeepSystemAwake prevents Windows from putting the CPU/NIC to sleep while the
// PC is powered on, and optionally keeps the display scanout active.
func KeepSystemAwake(keepDisplayOn bool) {
	if pSetThreadExecutionState.Find() != nil {
		return
	}
	flags := uintptr(esContinuous | esSystemRequired | esAwayModeRequired)
	if keepDisplayOn {
		flags |= esDisplayRequired
	}
	r, _, _ := pSetThreadExecutionState.Call(flags)
	if r == 0 {
		// Fallback on systems that reject ES_AWAYMODE_REQUIRED.
		flags &^= esAwayModeRequired
		pSetThreadExecutionState.Call(flags)
	}
}

// AllowSleep clears the continuous execution-state override when host stops.
func AllowSleep() {
	if pSetThreadExecutionState.Find() == nil {
		pSetThreadExecutionState.Call(esContinuous)
	}
}

// WakeDisplay powers on a blanked/sleeping monitor AND activates the Windows
// mouse pointer subsystem immediately so remote control works on a freshly
// booted PC without needing to touch the physical mouse first.
func WakeDisplay() {
	KeepSystemAwake(true)
	if pSetThreadExecutionState.Find() == nil {
		pSetThreadExecutionState.Call(esSystemRequired | esDisplayRequired)
	}
	// Non-blocking broadcast to wake display power state (-1 = power on).
	pPostMessageW.Call(hwndBroadcast, WM_SYSCOMMAND, scMonitorPower, ^uintptr(0))

	// Activate mouse cursor & wake DPMS via the dedicated windowless input thread.
	ActivateMouseCursor()
}

type luid struct {
	LowPart  uint32
	HighPart int32
}

type tokenPrivileges struct {
	PrivilegeCount uint32
	Luid           luid
	Attributes     uint32
}

// SystemPowerAction performs an authenticated OS "reboot" or "shutdown".
func SystemPowerAction(action string) error {
	if action != "reboot" && action != "shutdown" {
		return errors.New("unsupported power action")
	}
	const (
		tokenAdjustPrivileges = 0x0020
		tokenQuery            = 0x0008
		sePrivilegeEnabled    = 0x00000002
	)
	proc, _, _ := pGetCurrentProcess.Call()
	var tok syscall.Handle
	if r, _, _ := pOpenProcessToken.Call(proc, tokenAdjustPrivileges|tokenQuery, uintptr(unsafe.Pointer(&tok))); r != 0 && tok != 0 {
		defer syscall.CloseHandle(tok)
		var id luid
		privName := UTF16("SeShutdownPrivilege")
		if r2, _, _ := pLookupPrivilegeValueW.Call(0, uintptr(unsafe.Pointer(privName)), uintptr(unsafe.Pointer(&id))); r2 != 0 {
			tp := tokenPrivileges{PrivilegeCount: 1, Luid: id, Attributes: sePrivilegeEnabled}
			pAdjustTokenPrivileges.Call(uintptr(tok), 0, uintptr(unsafe.Pointer(&tp)), 0, 0, 0)
			runtime.KeepAlive(tp)
		}
		runtime.KeepAlive(privName)
	}

	reboot := uintptr(0)
	ewxFlags := uintptr(0x00000008 | 0x00000004) // EWX_POWEROFF | EWX_FORCE
	if action == "reboot" {
		reboot = 1
		ewxFlags = 0x00000002 | 0x00000004 // EWX_REBOOT | EWX_FORCE
	}
	if pInitiateSystemShutdownEx.Find() == nil {
		if r, _, _ := pInitiateSystemShutdownEx.Call(0, 0, 0, 1, reboot, 0x00040000); r != 0 {
			return nil
		}
	}
	if r, _, err := pExitWindowsEx.Call(ewxFlags, 0); r != 0 {
		return nil
	} else {
		return fmt.Errorf("power action failed: %v", err)
	}
}
