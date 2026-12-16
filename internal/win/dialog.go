//go:build windows

package win

import (
	"sync"
	"syscall"
	"unsafe"
)

var (
	promptOnce sync.Once
	promptCur  *promptState
	pSetFocus  = user32.NewProc("SetFocus")
)

type promptState struct {
	hwnd   uintptr
	edit   uintptr
	done   bool
	ok     bool
	result string
}

var promptWndProc = syscall.NewCallback(func(hwnd, msg, w, l uintptr) uintptr {
	st := promptCur
	switch uint32(msg) {
	case WM_COMMAND:
		id := int(LoWord(w))
		if id == 1 && st != nil { // IDOK
			st.result = GetWindowText(st.edit)
			st.ok = true
			st.done = true
			return 0
		}
		if id == 2 && st != nil { // IDCANCEL
			st.ok = false
			st.done = true
			return 0
		}
	case WM_CLOSE:
		if st != nil {
			st.ok = false
			st.done = true
		}
		return 0
	}
	return DefWindowProc(hwnd, uint32(msg), w, l)
})

// PromptText displays a clean modal text-input dialog centered over owner.
func PromptText(owner uintptr, title, label, initial string) (string, bool) {
	const cls = "WhiteDeskPromptDlg"
	promptOnce.Do(func() {
		RegisterClass(cls, promptWndProc, LoadCursor(IDC_ARROW), COLOR_BTNFACE+1)
	})

	dpi := 96
	if owner != 0 {
		dpi = DpiForWindow(owner)
	}
	s := func(v int) int { return v * dpi / 96 }

	style := uintptr(WS_CAPTION | WS_SYSMENU | 0x80000000 /*WS_POPUP*/)
	rc := RECT{Right: int32(s(360)), Bottom: int32(s(138))}
	AdjustWindowRect(&rc, style)
	w, h := int(rc.Right-rc.Left), int(rc.Bottom-rc.Top)

	x, y := 200, 200
	if owner != 0 {
		or := WindowRect(owner)
		x = int(or.Left) + (int(or.Right-or.Left)-w)/2
		y = int(or.Top) + (int(or.Bottom-or.Top)-h)/2
	}

	st := &promptState{}
	promptCur = st
	defer func() { promptCur = nil }()

	dlg := CreateWindow(WS_EX_CONTROLPARENT, cls, title, style, x, y, w, h, owner, 0)
	if dlg == 0 {
		return "", false
	}
	st.hwnd = dlg
	ApplyAppIcon(dlg)
	StyleModernWindow(dlg)

	font := CreateUIFont("Microsoft YaHei UI", 9, false, dpi)
	defer pDeleteObject.Call(font)

	lbl := CreateWindow(0, "STATIC", label, WS_CHILD|WS_VISIBLE, s(18), s(16), s(324), s(20), dlg, 0)
	SendMessage(lbl, WM_SETFONT, font, 1)

	st.edit = CreateWindow(0x00000200 /*WS_EX_CLIENTEDGE*/, "EDIT", initial,
		WS_CHILD|WS_VISIBLE|WS_TABSTOP|0x0080, /*ES_AUTOHSCROLL*/
		s(18), s(44), s(324), s(28), dlg, 100)
	SendMessage(st.edit, WM_SETFONT, font, 1)
	SendMessage(st.edit, 0x00C5 /*EM_SETLIMITTEXT*/, 64, 0)
	SendMessage(st.edit, 0x00B1 /*EM_SETSEL*/, 0, ^uintptr(0))

	btnOK := CreateWindow(0, "BUTTON", "保存", WS_CHILD|WS_VISIBLE|WS_TABSTOP|0x0001, /*BS_DEFPUSHBUTTON*/
		s(166), s(90), s(84), s(30), dlg, 1)
	SendMessage(btnOK, WM_SETFONT, font, 1)

	btnCancel := CreateWindow(0, "BUTTON", "取消", WS_CHILD|WS_VISIBLE|WS_TABSTOP,
		s(258), s(90), s(84), s(30), dlg, 2)
	SendMessage(btnCancel, WM_SETFONT, font, 1)

	if owner != 0 {
		EnableWindow(owner, false)
	}
	ShowWindow(dlg, SW_SHOWNORMAL)
	UpdateWindow(dlg)
	pSetFocus.Call(st.edit)

	var m MSG
	for !st.done {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			PostQuitMessage(0)
			break
		}
		if r2, _, _ := pIsDialogMessageW.Call(dlg, uintptr(unsafe.Pointer(&m))); r2 == 0 {
			pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}

	if owner != 0 {
		EnableWindow(owner, true)
		SetForegroundWindow(owner)
	}
	DestroyWindow(dlg)
	return st.result, st.ok
}
