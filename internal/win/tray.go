//go:build windows

package win

import (
	"runtime"
	"syscall"
	"unsafe"
)

var (
	pShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	pCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	pTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	pDestroyMenu            = user32.NewProc("DestroyMenu")
	pGetCursorPos           = user32.NewProc("GetCursorPos")
	pRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
)

const (
	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifInfo = 0x00000001

	tpmRightButton = 0x0002
	tpmNonotify    = 0x0080
	tpmReturnCmd   = 0x0100
)

// notifyIconDataW matches the exact x64 Windows NOTIFYICONDATAW (976 bytes).
type notifyIconDataW struct {
	CbSize           uint32
	_                uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	_                uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UTimeoutVersion  uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         guid
	HBalloonIcon     uintptr
}

// TrayIcon manages a Windows notification-area (system tray / status bar) icon.
type TrayIcon struct {
	hwnd  uintptr
	id    uint32
	msgID uint32
	added bool
}

func copyUTF16Fixed(dst []uint16, s string) {
	u, _ := syscall.UTF16FromString(s)
	if len(u) >= len(dst) {
		copy(dst, u[:len(dst)-1])
		dst[len(dst)-1] = 0
		return
	}
	copy(dst, u)
}

// NewTrayIcon registers a system tray icon bound to hwnd delivering msgID.
func NewTrayIcon(hwnd uintptr, msgID uint32, tip string) *TrayIcon {
	t := &TrayIcon{hwnd: hwnd, id: 1, msgID: msgID}
	t.UpdateTip(tip)
	return t
}

// UpdateTip adds or updates the tray icon and tooltip text.
func (t *TrayIcon) UpdateTip(tip string) {
	if t == nil || t.hwnd == 0 {
		return
	}
	_, iconSm := loadAppIcons()
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = t.hwnd
	nid.UID = t.id
	nid.UFlags = nifMessage | nifIcon | nifTip
	nid.UCallbackMessage = t.msgID
	nid.HIcon = iconSm
	copyUTF16Fixed(nid.SzTip[:], tip)

	op := uintptr(nimModify)
	if !t.added {
		op = nimAdd
	}
	r, _, _ := pShellNotifyIconW.Call(op, uintptr(unsafe.Pointer(&nid)))
	runtime.KeepAlive(nid)
	if r != 0 {
		t.added = true
	} else if op == nimModify {
		// Explorer may have restarted (TaskbarCreated); re-add the tray icon!
		r2, _, _ := pShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		runtime.KeepAlive(nid)
		if r2 != 0 {
			t.added = true
		}
	}
}

// ForceReAdd re-registers the tray icon after Explorer restarts (TaskbarCreated).
func (t *TrayIcon) ForceReAdd(tip string) {
	if t == nil {
		return
	}
	t.added = false
	t.UpdateTip(tip)
}

// RegisterTaskbarCreatedMsg returns the broadcast message ID sent when Explorer
// recreates the taskbar (e.g. after explorer.exe restart or Windows Update).
func RegisterTaskbarCreatedMsg() uint32 {
	if pRegisterWindowMessageW.Find() != nil {
		return 0
	}
	nm := UTF16("TaskbarCreated")
	r, _, _ := pRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(nm)))
	runtime.KeepAlive(nm)
	return uint32(r)
}

// ShowBalloon displays a non-intrusive tray notification bubble.
func (t *TrayIcon) ShowBalloon(title, text string) {
	if t == nil || !t.added {
		return
	}
	_, iconSm := loadAppIcons()
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = t.hwnd
	nid.UID = t.id
	nid.UFlags = nifInfo | nifIcon
	nid.HIcon = iconSm
	nid.DwInfoFlags = niifInfo
	copyUTF16Fixed(nid.SzInfoTitle[:], title)
	copyUTF16Fixed(nid.SzInfo[:], text)
	pShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
	runtime.KeepAlive(nid)
}

// Close removes the tray icon from the Windows notification area.
func (t *TrayIcon) Close() {
	if t == nil || !t.added {
		return
	}
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = t.hwnd
	nid.UID = t.id
	pShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	runtime.KeepAlive(nid)
	t.added = false
}

// TrayMenuItem describes one item in the tray right-click menu.
type TrayMenuItem struct {
	ID        uintptr
	Text      string
	Checked   bool
	Disabled  bool
	Separator bool
}

// ShowTrayMenu displays a popup menu at the cursor position and returns the
// selected item ID (or 0 if dismissed).
func ShowTrayMenu(hwnd uintptr, items []TrayMenuItem) uintptr {
	menu, _, _ := pCreatePopupMenu.Call()
	if menu == 0 {
		return 0
	}
	defer pDestroyMenu.Call(menu)

	for _, it := range items {
		if it.Separator {
			AppendMenu(menu, MF_SEPARATOR, 0, "")
			continue
		}
		flags := uint32(MF_STRING)
		if it.Checked {
			flags |= MF_CHECKED
		}
		if it.Disabled {
			flags |= MF_GRAYED
		}
		AppendMenu(menu, flags, it.ID, it.Text)
	}

	var pt POINT
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	SetForegroundWindow(hwnd)
	cmd, _, _ := pTrackPopupMenu.Call(
		menu,
		tpmRightButton|tpmNonotify|tpmReturnCmd,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		hwnd,
		0,
	)
	PostMessage(hwnd, 0 /*WM_NULL*/, 0, 0)
	return cmd
}

// PopupMenuItem describes one item (optionally with nested submenu items).
type PopupMenuItem struct {
	ID        uintptr
	Text      string
	Checked   bool
	Disabled  bool
	Separator bool
	SubItems  []PopupMenuItem
}

func appendPopupItems(menu uintptr, items []PopupMenuItem) {
	for _, it := range items {
		if it.Separator {
			AppendMenu(menu, MF_SEPARATOR, 0, "")
			continue
		}
		if len(it.SubItems) > 0 {
			sub, _, _ := pCreatePopupMenu.Call()
			if sub != 0 {
				appendPopupItems(sub, it.SubItems)
				AppendMenu(menu, MF_STRING|MF_POPUP, sub, it.Text)
			}
			continue
		}
		flags := uint32(MF_STRING)
		if it.Checked {
			flags |= MF_CHECKED
		}
		if it.Disabled {
			flags |= MF_GRAYED
		}
		AppendMenu(menu, flags, it.ID, it.Text)
	}
}

// ShowPopupMenuAt displays a cascading popup menu anchored at screen coordinates (sx, sy).
func ShowPopupMenuAt(hwnd uintptr, sx, sy int, rightAlign bool, items []PopupMenuItem) uintptr {
	menu, _, _ := pCreatePopupMenu.Call()
	if menu == 0 {
		return 0
	}
	defer pDestroyMenu.Call(menu)
	appendPopupItems(menu, items)
	flags := uint32(tpmNonotify | tpmReturnCmd)
	if rightAlign {
		flags |= 0x0008 // TPM_RIGHTALIGN
	}
	SetForegroundWindow(hwnd)
	cmd, _, _ := pTrackPopupMenu.Call(
		menu,
		uintptr(flags),
		uintptr(sx),
		uintptr(sy),
		0,
		hwnd,
		0,
	)
	PostMessage(hwnd, 0 /*WM_NULL*/, 0, 0)
	return cmd
}
