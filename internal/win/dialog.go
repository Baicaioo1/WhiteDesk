//go:build windows

package win

import (
	"context"
	"strings"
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

var (
	progDlgOnce sync.Once
	progDlgCur  *progState
)

type progState struct {
	hwnd       uintptr
	lbl        uintptr
	btnCancel  uintptr
	barRect    RECT
	trackBr    uintptr
	fillBr     uintptr
	mu         sync.Mutex
	msg        string
	pct        int
	animTick   int
	cancelling bool
	done       bool
	cancelFn   context.CancelFunc
	workErr    error
}

var progWndProc = syscall.NewCallback(func(hwnd, msg, w, l uintptr) uintptr {
	st := progDlgCur
	switch uint32(msg) {
	case WM_PAINT:
		if st != nil {
			var ps PAINTSTRUCT
			hdc := BeginPaint(hwnd, &ps)
			st.mu.Lock()
			pct := st.pct
			tick := st.animTick
			st.mu.Unlock()
			rc := st.barRect
			pFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), st.trackBr)
			bw := int(rc.Right - rc.Left)
			if bw > 0 {
				var fill RECT
				if pct < 0 {
					seg := max(16, bw*3/10)
					travel := max(1, bw-seg)
					pos := (tick * max(4, bw/40)) % (travel * 2)
					if pos > travel {
						pos = travel*2 - pos
					}
					fill = RECT{Left: rc.Left + int32(pos), Top: rc.Top, Right: rc.Left + int32(pos+seg), Bottom: rc.Bottom}
				} else {
					clamped := max(0, min(100, pct))
					fw := bw * clamped / 100
					fill = RECT{Left: rc.Left, Top: rc.Top, Right: rc.Left + int32(fw), Bottom: rc.Bottom}
				}
				if fill.Right > fill.Left {
					pFillRect.Call(hdc, uintptr(unsafe.Pointer(&fill)), st.fillBr)
				}
			}
			EndPaint(hwnd, &ps)
			return 0
		}
	case WM_TIMER:
		if st != nil && w == 1 {
			st.mu.Lock()
			indet := st.pct < 0
			if indet {
				st.animTick++
			}
			st.mu.Unlock()
			if indet {
				r := st.barRect
				pInvalidateRect.Call(hwnd, uintptr(unsafe.Pointer(&r)), 0)
			}
			return 0
		}
	case WM_APP + 1:
		if st != nil {
			st.mu.Lock()
			m := st.msg
			st.mu.Unlock()
			SetWindowText(st.lbl, m)
			r := st.barRect
			pInvalidateRect.Call(hwnd, uintptr(unsafe.Pointer(&r)), 0)
			return 0
		}
	case WM_APP + 2:
		if st != nil {
			st.done = true
			return 0
		}
	case WM_COMMAND:
		if int(LoWord(w)) == 2 && st != nil {
			if !st.cancelling {
				st.cancelling = true
				EnableWindow(st.btnCancel, false)
				SetWindowText(st.lbl, "正在取消更新…")
				st.cancelFn()
			}
			return 0
		}
	case WM_CLOSE:
		if st != nil && !st.cancelling {
			st.cancelling = true
			EnableWindow(st.btnCancel, false)
			SetWindowText(st.lbl, "正在取消更新…")
			st.cancelFn()
		}
		return 0
	}
	return DefWindowProc(hwnd, uint32(msg), w, l)
})

// RunWithProgress displays a modal Win32 progress window while executing work in
// a background goroutine, returning whether the user cancelled and any error.
func RunWithProgress(owner uintptr, title, initialMsg string, work func(ctx context.Context, report func(msg string, pct int)) error) (cancelled bool, err error) {
	const cls = "WhiteDeskProgressDlg"
	progDlgOnce.Do(func() {
		RegisterClass(cls, progWndProc, LoadCursor(IDC_ARROW), COLOR_BTNFACE+1)
	})

	dpi := 96
	if owner != 0 {
		dpi = DpiForWindow(owner)
	}
	s := func(v int) int { return v * dpi / 96 }

	style := uintptr(WS_CAPTION | WS_SYSMENU | WS_POPUP)
	rc := RECT{Right: int32(s(392)), Bottom: int32(s(128))}
	AdjustWindowRect(&rc, style)
	w, h := int(rc.Right-rc.Left), int(rc.Bottom-rc.Top)

	var x, y int
	if owner != 0 {
		or := WindowRect(owner)
		x = int(or.Left) + (int(or.Right-or.Left)-w)/2
		y = int(or.Top) + (int(or.Bottom-or.Top)-h)/2
	} else {
		_, workRc := MonitorRectForWindow(0)
		x = int(workRc.Left) + (int(workRc.Right-workRc.Left)-w)/2
		y = int(workRc.Top) + (int(workRc.Bottom-workRc.Top)-h)/2
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st := &progState{
		msg:      initialMsg,
		pct:      -1,
		barRect:  RECT{Left: int32(s(18)), Top: int32(s(48)), Right: int32(s(374)), Bottom: int32(s(62))},
		cancelFn: cancel,
	}
	progDlgCur = st
	defer func() { progDlgCur = nil }()

	if title == "" {
		title = "正在更新 WhiteDesk"
	}
	dlg := CreateWindow(WS_EX_CONTROLPARENT, cls, title, style, x, y, w, h, owner, 0)
	if dlg == 0 {
		err = work(ctx, func(string, int) {})
		return st.cancelling, err
	}
	st.hwnd = dlg
	st.trackBr = CreateSolidBrush(229, 229, 234)
	st.fillBr = CreateSolidBrush(0, 122, 255)
	defer func() {
		if st.trackBr != 0 {
			pDeleteObject.Call(st.trackBr)
		}
		if st.fillBr != 0 {
			pDeleteObject.Call(st.fillBr)
		}
	}()
	ApplyAppIcon(dlg)
	StyleModernWindow(dlg)

	fBody := CreateUIFont("Microsoft YaHei UI", 9, false, dpi)
	defer pDeleteObject.Call(fBody)

	st.lbl = CreateWindow(0, "STATIC", initialMsg, WS_CHILD|WS_VISIBLE, s(18), s(16), s(356), s(22), dlg, 0)
	SendMessage(st.lbl, WM_SETFONT, fBody, 1)

	st.btnCancel = CreateWindow(0, "BUTTON", "取消", WS_CHILD|WS_VISIBLE|WS_TABSTOP, s(290), s(82), s(84), s(30), dlg, 2)
	SendMessage(st.btnCancel, WM_SETFONT, fBody, 1)

	if owner != 0 {
		EnableWindow(owner, false)
	}
	ShowWindow(dlg, SW_SHOWNORMAL)
	UpdateWindow(dlg)
	SetForegroundWindow(dlg)
	SetTimer(dlg, 1, 60)

	go func() {
		report := func(m string, pct int) {
			st.mu.Lock()
			if m != "" {
				st.msg = m
			}
			st.pct = pct
			st.mu.Unlock()
			PostMessage(dlg, WM_APP+1, 0, 0)
		}
		wErr := work(ctx, report)
		st.mu.Lock()
		st.workErr = wErr
		st.mu.Unlock()
		PostMessage(dlg, WM_APP+2, 0, 0)
	}()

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

	KillTimer(dlg, 1)
	if owner != 0 {
		EnableWindow(owner, true)
		SetForegroundWindow(owner)
	}
	DestroyWindow(dlg)
	return st.cancelling, st.workErr
}

// UpdateDialogOptions configures the Windows update changelog modal dialog.
type UpdateDialogOptions struct {
	Title          string
	Heading        string
	Subtitle       string
	Notes          string
	PrimaryBtn     string
	SecondaryBtn   string
	AutoCheck      bool
	SuppressPrompt bool
}

// UpdateDialogResult reports the user's button action and checkbox selections.
type UpdateDialogResult struct {
	PrimaryClicked bool
	AutoCheck      bool
	SuppressPrompt bool
}

var (
	updDlgOnce sync.Once
	updDlgCur  *updState
)

type updState struct {
	hwnd    uintptr
	notes   uintptr
	chkAuto uintptr
	chkSupp uintptr
	whiteBr uintptr
	done    bool
	hasPrim bool
	res     UpdateDialogResult
}

var updWndProc = syscall.NewCallback(func(hwnd, msg, w, l uintptr) uintptr {
	st := updDlgCur
	switch uint32(msg) {
	case WM_CTLCOLORSTATIC:
		if st != nil && l == st.notes && st.whiteBr != 0 {
			SetEditColors(w, 29, 29, 31, 255, 255, 255)
			return st.whiteBr
		}
	case WM_COMMAND:
		id := int(LoWord(w))
		if (id == 1 || id == 2) && st != nil {
			st.res.AutoCheck = SendMessage(st.chkAuto, 0x00F0 /*BM_GETCHECK*/, 0, 0) == 1
			st.res.SuppressPrompt = SendMessage(st.chkSupp, 0x00F0 /*BM_GETCHECK*/, 0, 0) == 1
			st.res.PrimaryClicked = id == 1 && st.hasPrim
			st.done = true
			return 0
		}
	case WM_CLOSE:
		if st != nil {
			st.res.AutoCheck = SendMessage(st.chkAuto, 0x00F0 /*BM_GETCHECK*/, 0, 0) == 1
			st.res.SuppressPrompt = SendMessage(st.chkSupp, 0x00F0 /*BM_GETCHECK*/, 0, 0) == 1
			st.res.PrimaryClicked = false
			st.done = true
		}
		return 0
	}
	return DefWindowProc(hwnd, uint32(msg), w, l)
})

// ShowUpdateDialog displays a modal scrollable changelog dialog with options to
// toggle automatic update checks and silence update notifications.
func ShowUpdateDialog(owner uintptr, opts UpdateDialogOptions) UpdateDialogResult {
	const cls = "WhiteDeskUpdateDlg"
	updDlgOnce.Do(func() {
		RegisterClass(cls, updWndProc, LoadCursor(IDC_ARROW), COLOR_BTNFACE+1)
	})

	dpi := 96
	if owner != 0 {
		dpi = DpiForWindow(owner)
	}
	s := func(v int) int { return v * dpi / 96 }

	style := uintptr(WS_CAPTION | WS_SYSMENU | WS_POPUP)
	rc := RECT{Right: int32(s(460)), Bottom: int32(s(388))}
	AdjustWindowRect(&rc, style)
	w, h := int(rc.Right-rc.Left), int(rc.Bottom-rc.Top)

	var x, y int
	if owner != 0 {
		or := WindowRect(owner)
		x = int(or.Left) + (int(or.Right-or.Left)-w)/2
		y = int(or.Top) + (int(or.Bottom-or.Top)-h)/2
	} else {
		_, work := MonitorRectForWindow(0)
		x = int(work.Left) + (int(work.Right-work.Left)-w)/2
		y = int(work.Top) + (int(work.Bottom-work.Top)-h)/2
	}

	st := &updState{
		hasPrim: opts.PrimaryBtn != "",
		res: UpdateDialogResult{
			AutoCheck:      opts.AutoCheck,
			SuppressPrompt: opts.SuppressPrompt,
		},
	}
	updDlgCur = st
	defer func() { updDlgCur = nil }()

	title := opts.Title
	if title == "" {
		title = "WhiteDesk — 检查更新"
	}
	dlg := CreateWindow(WS_EX_CONTROLPARENT, cls, title, style, x, y, w, h, owner, 0)
	if dlg == 0 {
		return st.res
	}
	st.hwnd = dlg
	st.whiteBr = CreateSolidBrush(255, 255, 255)
	defer func() {
		if st.whiteBr != 0 {
			pDeleteObject.Call(st.whiteBr)
		}
	}()
	ApplyAppIcon(dlg)
	StyleModernWindow(dlg)

	fHead := CreateUIFont("Microsoft YaHei UI", 11, true, dpi)
	fBold := CreateUIFont("Microsoft YaHei UI", 9, true, dpi)
	fBody := CreateUIFont("Microsoft YaHei UI", 9, false, dpi)
	defer pDeleteObject.Call(fHead)
	defer pDeleteObject.Call(fBold)
	defer pDeleteObject.Call(fBody)

	hCtrl := CreateWindow(0, "STATIC", opts.Heading, WS_CHILD|WS_VISIBLE, s(18), s(14), s(424), s(24), dlg, 0)
	SendMessage(hCtrl, WM_SETFONT, fHead, 1)

	subCtrl := CreateWindow(0, "STATIC", opts.Subtitle, WS_CHILD|WS_VISIBLE, s(18), s(42), s(424), s(20), dlg, 0)
	SendMessage(subCtrl, WM_SETFONT, fBody, 1)

	lblCtrl := CreateWindow(0, "STATIC", "本次更新内容：", WS_CHILD|WS_VISIBLE, s(18), s(70), s(240), s(18), dlg, 0)
	SendMessage(lblCtrl, WM_SETFONT, fBold, 1)

	notesRN := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(opts.Notes, "\r\n", "\n"), "\r", "\n"), "\n", "\r\n")
	st.notes = CreateWindow(WS_EX_CLIENTEDGE, "EDIT", notesRN,
		WS_CHILD|WS_VISIBLE|WS_TABSTOP|WS_VSCROLL|0x0004 /*ES_MULTILINE*/ |0x0040 /*ES_AUTOVSCROLL*/ |0x0800, /*ES_READONLY*/
		s(18), s(94), s(424), s(198), dlg, 101)
	SendMessage(st.notes, WM_SETFONT, fBody, 1)

	st.chkAuto = CreateWindow(0, "BUTTON", "启动时自动检查更新",
		WS_CHILD|WS_VISIBLE|WS_TABSTOP|0x0003, /*BS_AUTOCHECKBOX*/
		s(18), s(304), s(190), s(22), dlg, 102)
	SendMessage(st.chkAuto, WM_SETFONT, fBody, 1)
	if opts.AutoCheck {
		SendMessage(st.chkAuto, 0x00F1 /*BM_SETCHECK*/, 1, 0)
	}

	st.chkSupp = CreateWindow(0, "BUTTON", "不提示更新",
		WS_CHILD|WS_VISIBLE|WS_TABSTOP|0x0003, /*BS_AUTOCHECKBOX*/
		s(216), s(304), s(140), s(22), dlg, 103)
	SendMessage(st.chkSupp, WM_SETFONT, fBody, 1)
	if opts.SuppressPrompt {
		SendMessage(st.chkSupp, 0x00F1 /*BM_SETCHECK*/, 1, 0)
	}

	secText := opts.SecondaryBtn
	if secText == "" {
		secText = "关闭"
	}
	var defBtn uintptr
	if st.hasPrim {
		btnPrim := CreateWindow(0, "BUTTON", opts.PrimaryBtn, WS_CHILD|WS_VISIBLE|WS_TABSTOP|0x0001, /*BS_DEFPUSHBUTTON*/
			s(214), s(338), s(118), s(32), dlg, 1)
		SendMessage(btnPrim, WM_SETFONT, fBody, 1)
		btnSec := CreateWindow(0, "BUTTON", secText, WS_CHILD|WS_VISIBLE|WS_TABSTOP,
			s(340), s(338), s(102), s(32), dlg, 2)
		SendMessage(btnSec, WM_SETFONT, fBody, 1)
		defBtn = btnPrim
	} else {
		btnSec := CreateWindow(0, "BUTTON", secText, WS_CHILD|WS_VISIBLE|WS_TABSTOP|0x0001, /*BS_DEFPUSHBUTTON*/
			s(340), s(338), s(102), s(32), dlg, 2)
		SendMessage(btnSec, WM_SETFONT, fBody, 1)
		defBtn = btnSec
	}

	if owner != 0 {
		EnableWindow(owner, false)
	}
	ShowWindow(dlg, SW_SHOWNORMAL)
	UpdateWindow(dlg)
	SetForegroundWindow(dlg)
	if defBtn != 0 {
		pSetFocus.Call(defBtn)
	}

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
	return st.res
}
