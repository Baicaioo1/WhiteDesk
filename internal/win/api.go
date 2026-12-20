//go:build windows

// Package win contains raw Win32 bindings and the Windows implementations of
// screen capture, input injection and clipboard access. Only the standard
// library's syscall package is used, so it cross-compiles without cgo.
package win

import (
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	comctl32 = syscall.NewLazyDLL("comctl32.dll")

	pRegisterClassExW              = user32.NewProc("RegisterClassExW")
	pCreateWindowExW               = user32.NewProc("CreateWindowExW")
	pDefWindowProcW                = user32.NewProc("DefWindowProcW")
	pDestroyWindow                 = user32.NewProc("DestroyWindow")
	pGetMessageW                   = user32.NewProc("GetMessageW")
	pTranslateMessage              = user32.NewProc("TranslateMessage")
	pDispatchMessageW              = user32.NewProc("DispatchMessageW")
	pIsDialogMessageW              = user32.NewProc("IsDialogMessageW")
	pPostMessageW                  = user32.NewProc("PostMessageW")
	pSendMessageW                  = user32.NewProc("SendMessageW")
	pPostQuitMessage               = user32.NewProc("PostQuitMessage")
	pShowWindow                    = user32.NewProc("ShowWindow")
	pUpdateWindow                  = user32.NewProc("UpdateWindow")
	pInvalidateRect                = user32.NewProc("InvalidateRect")
	pBeginPaint                    = user32.NewProc("BeginPaint")
	pEndPaint                      = user32.NewProc("EndPaint")
	pGetClientRect                 = user32.NewProc("GetClientRect")
	pGetWindowRect                 = user32.NewProc("GetWindowRect")
	pSetWindowTextW                = user32.NewProc("SetWindowTextW")
	pGetWindowTextW                = user32.NewProc("GetWindowTextW")
	pGetWindowTextLengthW          = user32.NewProc("GetWindowTextLengthW")
	pLoadCursorW                   = user32.NewProc("LoadCursorW")
	pLoadIconW                     = user32.NewProc("LoadIconW")
	pLoadImageW                    = user32.NewProc("LoadImageW")
	pSetCursor                     = user32.NewProc("SetCursor")
	pSetCursorPos                  = user32.NewProc("SetCursorPos")
	pShowCursor                    = user32.NewProc("ShowCursor")
	pSystemParametersInfoW         = user32.NewProc("SystemParametersInfoW")
	pEnableMouseInPointer          = user32.NewProc("EnableMouseInPointer")
	pCreateCursor                  = user32.NewProc("CreateCursor")
	pSetCapture                    = user32.NewProc("SetCapture")
	pReleaseCapture                = user32.NewProc("ReleaseCapture")
	pGetForegroundWindow           = user32.NewProc("GetForegroundWindow")
	pSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	pSetWindowsHookExW             = user32.NewProc("SetWindowsHookExW")
	pUnhookWindowsHookEx           = user32.NewProc("UnhookWindowsHookEx")
	pCallNextHookEx                = user32.NewProc("CallNextHookEx")
	pGetDC                         = user32.NewProc("GetDC")
	pReleaseDC                     = user32.NewProc("ReleaseDC")
	pGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	pEnumDisplayMonitors           = user32.NewProc("EnumDisplayMonitors")
	pGetMonitorInfoW               = user32.NewProc("GetMonitorInfoW")
	pMonitorFromWindow             = user32.NewProc("MonitorFromWindow")
	pSendInput                     = user32.NewProc("SendInput")
	pOpenClipboard                 = user32.NewProc("OpenClipboard")
	pCloseClipboard                = user32.NewProc("CloseClipboard")
	pEmptyClipboard                = user32.NewProc("EmptyClipboard")
	pGetClipboardData              = user32.NewProc("GetClipboardData")
	pSetClipboardData              = user32.NewProc("SetClipboardData")
	pIsClipboardFormatAvailable    = user32.NewProc("IsClipboardFormatAvailable")
	pAddClipboardFormatListener    = user32.NewProc("AddClipboardFormatListener")
	pRemoveClipboardFormatListener = user32.NewProc("RemoveClipboardFormatListener")
	pRegisterClipboardFormatW      = user32.NewProc("RegisterClipboardFormatW")
	pGetCursorInfo                 = user32.NewProc("GetCursorInfo")
	pGetIconInfo                   = user32.NewProc("GetIconInfo")
	pDrawIconEx                    = user32.NewProc("DrawIconEx")
	pSetWindowLongPtrW             = user32.NewProc("SetWindowLongPtrW")
	pGetWindowLongPtrW             = user32.NewProc("GetWindowLongPtrW")
	pSetWindowPos                  = user32.NewProc("SetWindowPos")
	pGetWindowPlacement            = user32.NewProc("GetWindowPlacement")
	pSetWindowPlacement            = user32.NewProc("SetWindowPlacement")
	pGetSystemMenu                 = user32.NewProc("GetSystemMenu")
	pAppendMenuW                   = user32.NewProc("AppendMenuW")
	pDeleteMenu                    = user32.NewProc("DeleteMenu")
	pCheckMenuItem                 = user32.NewProc("CheckMenuItem")
	pMessageBoxW                   = user32.NewProc("MessageBoxW")
	pSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	pSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	pEnableWindow                  = user32.NewProc("EnableWindow")
	pMoveWindow                    = user32.NewProc("MoveWindow")
	pSetTimer                      = user32.NewProc("SetTimer")
	pKillTimer                     = user32.NewProc("KillTimer")
	pFillRect                      = user32.NewProc("FillRect")
	pGetDpiForWindow               = user32.NewProc("GetDpiForWindow")
	pIsIconic                      = user32.NewProc("IsIconic")
	pIsZoomed                      = user32.NewProc("IsZoomed")
	pClientToScreen                = user32.NewProc("ClientToScreen")
	pAdjustWindowRectEx            = user32.NewProc("AdjustWindowRectEx")

	pCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	pCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	pSelectObject       = gdi32.NewProc("SelectObject")
	pDeleteObject       = gdi32.NewProc("DeleteObject")
	pDeleteDC           = gdi32.NewProc("DeleteDC")
	pBitBlt             = gdi32.NewProc("BitBlt")
	pStretchDIBits      = gdi32.NewProc("StretchDIBits")
	pSetStretchBltMode  = gdi32.NewProc("SetStretchBltMode")
	pSetBrushOrgEx      = gdi32.NewProc("SetBrushOrgEx")
	pGetStockObject     = gdi32.NewProc("GetStockObject")
	pCreateFontW        = gdi32.NewProc("CreateFontW")
	pCreateSolidBrush   = gdi32.NewProc("CreateSolidBrush")
	pGdiFlush           = gdi32.NewProc("GdiFlush")

	pGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
	pGlobalAlloc      = kernel32.NewProc("GlobalAlloc")
	pGlobalFree       = kernel32.NewProc("GlobalFree")
	pGlobalLock       = kernel32.NewProc("GlobalLock")
	pGlobalUnlock     = kernel32.NewProc("GlobalUnlock")
	pGlobalSize       = kernel32.NewProc("GlobalSize")
	pCreateActCtxW    = kernel32.NewProc("CreateActCtxW")
	pActivateActCtx   = kernel32.NewProc("ActivateActCtx")

	pDragAcceptFiles = shell32.NewProc("DragAcceptFiles")
	pDragQueryFileW  = shell32.NewProc("DragQueryFileW")
	pDragFinish      = shell32.NewProc("DragFinish")
	pShellExecuteW   = shell32.NewProc("ShellExecuteW")
	pIsUserAnAdmin   = shell32.NewProc("IsUserAnAdmin")

	pInitCommonControlsEx = comctl32.NewProc("InitCommonControlsEx")
)

// Window messages and constants.
const (
	WM_CREATE          = 0x0001
	WM_DESTROY         = 0x0002
	WM_SIZE            = 0x0005
	WM_ACTIVATE        = 0x0006
	WM_SETFOCUS        = 0x0007
	WM_KILLFOCUS       = 0x0008
	WM_PAINT           = 0x000F
	WM_CLOSE           = 0x0010
	WM_ERASEBKGND      = 0x0014
	WM_SETCURSOR       = 0x0020
	WM_SETFONT         = 0x0030
	WM_SETICON         = 0x0080
	WM_GETMINMAXINFO   = 0x0024
	WM_KEYDOWN         = 0x0100
	WM_KEYUP           = 0x0101
	WM_SYSKEYDOWN      = 0x0104
	WM_SYSKEYUP        = 0x0105
	WM_COMMAND         = 0x0111
	WM_SYSCOMMAND      = 0x0112
	WM_TIMER           = 0x0113
	WM_CTLCOLORSTATIC  = 0x0138
	WM_MOUSEMOVE       = 0x0200
	WM_LBUTTONDOWN     = 0x0201
	WM_LBUTTONUP       = 0x0202
	WM_LBUTTONDBLCLK   = 0x0203
	WM_RBUTTONDOWN     = 0x0204
	WM_RBUTTONUP       = 0x0205
	WM_RBUTTONDBLCLK   = 0x0206
	WM_MBUTTONDOWN     = 0x0207
	WM_MBUTTONUP       = 0x0208
	WM_MBUTTONDBLCLK   = 0x0209
	WM_MOUSEWHEEL      = 0x020A
	WM_XBUTTONDOWN     = 0x020B
	WM_XBUTTONUP       = 0x020C
	WM_XBUTTONDBLCLK   = 0x020D
	WM_MOUSEHWHEEL     = 0x020E
	WM_CAPTURECHANGED  = 0x0215
	WM_EXITSIZEMOVE    = 0x0232
	WM_DROPFILES       = 0x0233
	WM_DPICHANGED      = 0x02E0
	WM_CLIPBOARDUPDATE = 0x031D
	WM_APP             = 0x8000

	SIZE_RESTORED  = 0
	SIZE_MAXIMIZED = 2

	WS_OVERLAPPED       = 0x00000000
	WS_POPUP            = 0x80000000
	WS_CHILD            = 0x40000000
	WS_VISIBLE          = 0x10000000
	WS_DISABLED         = 0x08000000
	WS_CLIPCHILDREN     = 0x02000000
	WS_CAPTION          = 0x00C00000
	WS_BORDER           = 0x00800000
	WS_VSCROLL          = 0x00200000
	WS_SYSMENU          = 0x00080000
	WS_THICKFRAME       = 0x00040000
	WS_GROUP            = 0x00020000
	WS_TABSTOP          = 0x00010000
	WS_MINIMIZEBOX      = 0x00020000
	WS_MAXIMIZEBOX      = 0x00010000
	WS_OVERLAPPEDWINDOW = WS_OVERLAPPED | WS_CAPTION | WS_SYSMENU | WS_THICKFRAME | WS_MINIMIZEBOX | WS_MAXIMIZEBOX
	WS_EX_ACCEPTFILES   = 0x00000010
	WS_EX_CLIENTEDGE    = 0x00000200
	WS_EX_CONTROLPARENT = 0x00010000

	CW_USEDEFAULT = ^uintptr(0x7fffffff) // 0x80000000 as int32
	HWND_MESSAGE  = ^uintptr(2)          // (HWND)-3
	HWND_TOP      = 0

	SW_HIDE            = 0
	SW_SHOWNORMAL      = 1
	SW_SHOWMINIMIZED   = 2
	SW_MAXIMIZE        = 3
	SW_SHOW            = 5
	SW_MINIMIZE        = 6
	SW_SHOWMINNOACTIVE = 7
	SW_RESTORE         = 9

	SWP_NOSIZE               = 0x0001
	SWP_NOMOVE               = 0x0002
	SWP_NOZORDER             = 0x0004
	SWP_NOOWNERZORDER        = 0x0200
	SWP_FRAMECHANGED         = 0x0020
	GWL_STYLE                = -16
	IDC_ARROW                = 32512
	IDI_APPLICATION          = 32512
	COLOR_WINDOW             = 5
	COLOR_BTNFACE            = 15
	HTCLIENT                 = 1
	WA_INACTIVE              = 0
	MONITOR_DEFAULTTONEAREST = 2

	MF_STRING    = 0x0000
	MF_POPUP     = 0x0010
	MF_SEPARATOR = 0x0800
	MF_CHECKED   = 0x0008
	MF_UNCHECKED = 0x0000
	MF_BYCOMMAND = 0x0000
	MF_GRAYED    = 0x0001

	MB_OK            = 0x0
	MB_YESNO         = 0x4
	MB_ICONERROR     = 0x10
	MB_ICONWARNING   = 0x30
	MB_ICONINFO      = 0x40
	MB_TOPMOST       = 0x40000
	MB_SETFOREGROUND = 0x10000
	IDYES            = 6

	WH_KEYBOARD_LL = 13
	HC_ACTION      = 0
	LLKHF_EXTENDED = 0x01
	LLKHF_INJECTED = 0x10
	LLKHF_UP       = 0x80

	SRCCOPY          = 0x00CC0020
	DIB_RGB_COLORS   = 0
	BI_RGB           = 0
	HALFTONE         = 4
	COLORONCOLOR     = 3
	DI_NORMAL        = 3
	CURSOR_SHOWING   = 1
	BLACK_BRUSH      = 4
	DEFAULT_GUI_FONT = 17

	CF_UNICODETEXT = 13
	CF_DIB         = 8
	CF_HDROP       = 15
	GMEM_MOVEABLE  = 0x0002

	SM_XVIRTUALSCREEN    = 76
	SM_YVIRTUALSCREEN    = 77
	SM_CXVIRTUALSCREEN   = 78
	SM_CYVIRTUALSCREEN   = 79
	SM_CXICON            = 11
	SM_CYICON            = 12
	SM_CXSMICON          = 49
	SM_CYSMICON          = 50
	IMAGE_ICON           = 1
	LR_SHARED            = 0x8000
	ICON_SMALL           = 0
	ICON_BIG             = 1
	MONITORINFOF_PRIMARY = 1
)

// Structs.
type POINT struct{ X, Y int32 }
type RECT struct{ Left, Top, Right, Bottom int32 }

type MSG struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      POINT
	Private uint32
}

type WNDCLASSEXW struct {
	CbSize     uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type PAINTSTRUCT struct {
	Hdc         uintptr
	Erase       int32
	RcPaint     RECT
	Restore     int32
	IncUpdate   int32
	RgbReserved [32]byte
}

type BITMAPINFOHEADER struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type BITMAPINFO struct {
	Header BITMAPINFOHEADER
	Colors [1]uint32
}

type MONITORINFOEXW struct {
	CbSize    uint32
	RcMonitor RECT
	RcWork    RECT
	DwFlags   uint32
	SzDevice  [32]uint16
}

type CURSORINFO struct {
	CbSize      uint32
	Flags       uint32
	HCursor     uintptr
	PtScreenPos POINT
}

type ICONINFO struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

type KBDLLHOOKSTRUCT struct {
	VkCode    uint32
	ScanCode  uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type WINDOWPLACEMENT struct {
	Length           uint32
	Flags            uint32
	ShowCmd          uint32
	PtMinPosition    POINT
	PtMaxPosition    POINT
	RcNormalPosition RECT
	RcDevice         RECT
}

// ---- thin wrappers ----

func UTF16(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func UTF16Ptr(s string) uintptr { return uintptr(unsafe.Pointer(UTF16(s))) }

func ModuleHandle() uintptr {
	h, _, _ := pGetModuleHandleW.Call(0)
	return h
}

func loadAppIcons() (big, small uintptr) {
	hInst := ModuleHandle()
	cxBig, cyBig := GetSystemMetrics(SM_CXICON), GetSystemMetrics(SM_CYICON)
	cxSm, cySm := GetSystemMetrics(SM_CXSMICON), GetSystemMetrics(SM_CYSMICON)
	big, _, _ = pLoadImageW.Call(hInst, 1, IMAGE_ICON, uintptr(cxBig), uintptr(cyBig), LR_SHARED)
	small, _, _ = pLoadImageW.Call(hInst, 1, IMAGE_ICON, uintptr(cxSm), uintptr(cySm), LR_SHARED)
	if big == 0 {
		big, _, _ = pLoadIconW.Call(0, IDI_APPLICATION)
	}
	if small == 0 {
		small = big
	}
	return big, small
}

// ApplyAppIcon assigns the embedded multi-resolution application icon to a window's
// title bar (ICON_SMALL) and taskbar / Alt-Tab switcher (ICON_BIG).
func ApplyAppIcon(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	big, small := loadAppIcons()
	if big != 0 {
		pSendMessageW.Call(hwnd, WM_SETICON, ICON_BIG, big)
	}
	if small != 0 {
		pSendMessageW.Call(hwnd, WM_SETICON, ICON_SMALL, small)
	}
}

func RegisterClass(name string, wndproc uintptr, cursor, bg uintptr) error {
	iconBig, iconSm := loadAppIcons()
	cls := UTF16(name)
	wc := WNDCLASSEXW{
		WndProc:    wndproc,
		Instance:   ModuleHandle(),
		Icon:       iconBig,
		IconSm:     iconSm,
		Cursor:     cursor,
		Background: bg,
		ClassName:  cls,
		Style:      0x0003, // CS_HREDRAW|CS_VREDRAW
	}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	runtime.KeepAlive(wc)
	runtime.KeepAlive(cls)
	if r == 0 {
		return err
	}
	return nil
}

func CreateWindow(exStyle uintptr, class, title string, style uintptr, x, y, w, h int, parent, id uintptr) uintptr {
	cls := UTF16(class)
	ttl := UTF16(title)
	hwnd, _, _ := pCreateWindowExW.Call(exStyle, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(ttl)), style,
		uintptr(x), uintptr(y), uintptr(w), uintptr(h), parent, id, ModuleHandle(), 0)
	runtime.KeepAlive(cls)
	runtime.KeepAlive(ttl)
	return hwnd
}

func DefWindowProc(hwnd uintptr, msg uint32, w, l uintptr) uintptr {
	r, _, _ := pDefWindowProcW.Call(hwnd, uintptr(msg), w, l)
	return r
}

func DestroyWindow(h uintptr)                         { pDestroyWindow.Call(h) }
func ShowWindow(h uintptr, cmd int)                   { pShowWindow.Call(h, uintptr(cmd)) }
func UpdateWindow(h uintptr)                          { pUpdateWindow.Call(h) }
func PostQuitMessage(code int)                        { pPostQuitMessage.Call(uintptr(code)) }
func PostMessage(h uintptr, msg uint32, w, l uintptr) { pPostMessageW.Call(h, uintptr(msg), w, l) }
func SendMessage(h uintptr, msg uint32, w, l uintptr) uintptr {
	r, _, _ := pSendMessageW.Call(h, uintptr(msg), w, l)
	return r
}
func SetForegroundWindow(h uintptr) { pSetForegroundWindow.Call(h) }
func GetForegroundWindow() uintptr {
	r, _, _ := pGetForegroundWindow.Call()
	return r
}
func EnableWindow(h uintptr, on bool) {
	v := uintptr(0)
	if on {
		v = 1
	}
	pEnableWindow.Call(h, v)
}
func MoveWindow(h uintptr, x, y, w, hh int) {
	pMoveWindow.Call(h, uintptr(x), uintptr(y), uintptr(w), uintptr(hh), 1)
}
func IsIconic(h uintptr) bool {
	r, _, _ := pIsIconic.Call(h)
	return r != 0
}

// InvalidateRect is safe to call from any thread.
func InvalidateRect(h uintptr, r *RECT) { pInvalidateRect.Call(h, uintptr(unsafe.Pointer(r)), 0) }

func ClientRect(h uintptr) RECT {
	var r RECT
	pGetClientRect.Call(h, uintptr(unsafe.Pointer(&r)))
	return r
}

func WindowRect(h uintptr) RECT {
	var r RECT
	pGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
	return r
}

func SetWindowText(h uintptr, s string) {
	p := UTF16(s)
	pSetWindowTextW.Call(h, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
}

func GetWindowText(h uintptr) string {
	n, _, _ := pGetWindowTextLengthW.Call(h)
	buf := make([]uint16, n+1)
	pGetWindowTextW.Call(h, uintptr(unsafe.Pointer(&buf[0])), n+1)
	return syscall.UTF16ToString(buf)
}

func LoadCursor(id uintptr) uintptr {
	r, _, _ := pLoadCursorW.Call(0, id)
	return r
}
func SetCursor(c uintptr)  { pSetCursor.Call(c) }
func SetCapture(h uintptr) { pSetCapture.Call(h) }
func ReleaseCapture()      { pReleaseCapture.Call() }

func GetSystemMetrics(i int) int {
	r, _, _ := pGetSystemMetrics.Call(uintptr(i))
	return int(int32(r))
}

func MessageBox(owner uintptr, text, title string, flags uint32) int {
	tx := UTF16(text)
	tt := UTF16(title)
	r, _, _ := pMessageBoxW.Call(owner, uintptr(unsafe.Pointer(tx)), uintptr(unsafe.Pointer(tt)), uintptr(flags))
	runtime.KeepAlive(tx)
	runtime.KeepAlive(tt)
	return int(r)
}

func SetTimer(h uintptr, id uintptr, ms uint32) { pSetTimer.Call(h, id, uintptr(ms), 0) }
func KillTimer(h uintptr, id uintptr)           { pKillTimer.Call(h, id) }

func GetStockObject(i int) uintptr {
	r, _, _ := pGetStockObject.Call(uintptr(i))
	return r
}

// CreateUIFont creates a font of the given point size scaled for dpi.
func CreateUIFont(name string, pt int, bold bool, dpi int) uintptr {
	h := -(pt * dpi / 72)
	weight := 400
	if bold {
		weight = 700
	}
	nm := UTF16(name)
	r, _, _ := pCreateFontW.Call(uintptr(int32(h)), 0, 0, 0, uintptr(weight), 0, 0, 0, 1 /*DEFAULT_CHARSET*/, 0, 0, 5 /*CLEARTYPE*/, 0, uintptr(unsafe.Pointer(nm)))
	runtime.KeepAlive(nm)
	return r
}

func DpiForWindow(h uintptr) int {
	if pGetDpiForWindow.Find() != nil {
		return 96
	}
	r, _, _ := pGetDpiForWindow.Call(h)
	if r == 0 {
		return 96
	}
	return int(r)
}

func SetWindowLongPtr(h uintptr, idx int, v uintptr) uintptr {
	r, _, _ := pSetWindowLongPtrW.Call(h, uintptr(idx), v)
	return r
}
func GetWindowLongPtr(h uintptr, idx int) uintptr {
	r, _, _ := pGetWindowLongPtrW.Call(h, uintptr(idx))
	return r
}
func SetWindowPos(h, after uintptr, x, y, w, hh int, flags uint32) {
	pSetWindowPos.Call(h, after, uintptr(x), uintptr(y), uintptr(w), uintptr(hh), uintptr(flags))
}
func GetWindowPlacement(h uintptr) WINDOWPLACEMENT {
	var wp WINDOWPLACEMENT
	wp.Length = uint32(unsafe.Sizeof(wp))
	pGetWindowPlacement.Call(h, uintptr(unsafe.Pointer(&wp)))
	return wp
}
func SetWindowPlacement(h uintptr, wp *WINDOWPLACEMENT) {
	pSetWindowPlacement.Call(h, uintptr(unsafe.Pointer(wp)))
}

func MonitorRectForWindow(h uintptr) (mon, work RECT) {
	hm, _, _ := pMonitorFromWindow.Call(h, MONITOR_DEFAULTTONEAREST)
	var mi MONITORINFOEXW
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	pGetMonitorInfoW.Call(hm, uintptr(unsafe.Pointer(&mi)))
	return mi.RcMonitor, mi.RcWork
}

func IsZoomed(h uintptr) bool {
	r, _, _ := pIsZoomed.Call(h)
	return r != 0
}

func ClientToScreen(h uintptr, x, y int) (int, int) {
	pt := POINT{X: int32(x), Y: int32(y)}
	pClientToScreen.Call(h, uintptr(unsafe.Pointer(&pt)))
	return int(pt.X), int(pt.Y)
}

var (
	enumWorkMu    sync.Mutex
	enumWorkRects []RECT
	enumWorkCB    = syscall.NewCallback(func(hm, _, _, _ uintptr) uintptr {
		var mi MONITORINFOEXW
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		if r, _, _ := pGetMonitorInfoW.Call(hm, uintptr(unsafe.Pointer(&mi))); r != 0 {
			enumWorkRects = append(enumWorkRects, mi.RcWork)
		}
		return 1
	})
)

// AllMonitorWorkRects returns the usable work area of every active display.
func AllMonitorWorkRects() []RECT {
	enumWorkMu.Lock()
	defer enumWorkMu.Unlock()
	enumWorkRects = nil
	pEnumDisplayMonitors.Call(0, 0, enumWorkCB, 0)
	out := make([]RECT, len(enumWorkRects))
	copy(out, enumWorkRects)
	return out
}

// DeleteObject releases a GDI object handle (font, bitmap, brush).
func DeleteObject(h uintptr) {
	if h != 0 {
		pDeleteObject.Call(h)
	}
}

func AdjustWindowRect(r *RECT, style uintptr) {
	pAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(r)), style, 0, 0)
}

// Menu helpers.
func SystemMenu(h uintptr) uintptr {
	r, _, _ := pGetSystemMenu.Call(h, 0)
	return r
}
func AppendMenu(menu uintptr, flags uint32, id uintptr, text string) {
	var ptr *uint16
	var p uintptr
	if text != "" {
		ptr = UTF16(text)
		p = uintptr(unsafe.Pointer(ptr))
	}
	pAppendMenuW.Call(menu, uintptr(flags), id, p)
	runtime.KeepAlive(ptr)
}
func DeleteMenu(menu uintptr, id uintptr) { pDeleteMenu.Call(menu, id, MF_BYCOMMAND) }
func CheckMenuItem(menu uintptr, id uintptr, checked bool) {
	f := uintptr(MF_BYCOMMAND | MF_UNCHECKED)
	if checked {
		f = MF_BYCOMMAND | MF_CHECKED
	}
	pCheckMenuItem.Call(menu, id, f)
}

// SetDPIAware makes the process per-monitor DPI aware so that all
// coordinates are physical pixels.
func SetDPIAware() {
	if pSetProcessDpiAwarenessContext.Find() == nil {
		if r, _, _ := pSetProcessDpiAwarenessContext.Call(^uintptr(3)); r != 0 { // -4: PER_MONITOR_AWARE_V2
			return
		}
	}
	pSetProcessDPIAware.Call()
}

// IsAdmin reports whether the process is elevated.
func IsAdmin() bool {
	r, _, _ := pIsUserAnAdmin.Call()
	return r != 0
}

// ShellExecute runs verb ("open", "runas") on file.
func ShellExecute(hwnd uintptr, verb, file, args string, show int) error {
	vb := UTF16(verb)
	fl := UTF16(file)
	var ar *uint16
	var a uintptr
	if args != "" {
		ar = UTF16(args)
		a = uintptr(unsafe.Pointer(ar))
	}
	r, _, err := pShellExecuteW.Call(hwnd, uintptr(unsafe.Pointer(vb)), uintptr(unsafe.Pointer(fl)), a, 0, uintptr(show))
	runtime.KeepAlive(vb)
	runtime.KeepAlive(fl)
	runtime.KeepAlive(ar)
	if r <= 32 {
		return err
	}
	return nil
}

// MessageLoop runs a standard message loop until WM_QUIT. Dialog-style
// navigation (Tab between controls) is enabled for dlgHwnd if non-zero.
func MessageLoop(dlg func() []uintptr) {
	var m MSG
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		handled := false
		if dlg != nil {
			for _, h := range dlg() {
				if h != 0 {
					if r, _, _ := pIsDialogMessageW.Call(h, uintptr(unsafe.Pointer(&m))); r != 0 {
						handled = true
						break
					}
				}
			}
		}
		if !handled {
			pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}
}

// DropFiles returns the paths from a WM_DROPFILES HDROP.
func DropFiles(hdrop uintptr) []string {
	n, _, _ := pDragQueryFileW.Call(hdrop, 0xFFFFFFFF, 0, 0)
	var out []string
	for i := uintptr(0); i < n; i++ {
		l, _, _ := pDragQueryFileW.Call(hdrop, i, 0, 0)
		buf := make([]uint16, l+1)
		pDragQueryFileW.Call(hdrop, i, uintptr(unsafe.Pointer(&buf[0])), l+1)
		out = append(out, syscall.UTF16ToString(buf))
	}
	return out
}

func DragFinish(hdrop uintptr) { pDragFinish.Call(hdrop) }
func DragAcceptFiles(h uintptr, on bool) {
	v := uintptr(0)
	if on {
		v = 1
	}
	pDragAcceptFiles.Call(h, v)
}

// LOWORD / HIWORD helpers for message parameters.
func LoWord(v uintptr) uint16  { return uint16(v & 0xffff) }
func HiWord(v uintptr) uint16  { return uint16((v >> 16) & 0xffff) }
func GetXLParam(l uintptr) int { return int(int16(LoWord(l))) }
func GetYLParam(l uintptr) int { return int(int16(HiWord(l))) }

var (
	pGetFocus                    = user32.NewProc("GetFocus")
	pChangeWindowMessageFilterEx = user32.NewProc("ChangeWindowMessageFilterEx")
	winmm                        = syscall.NewLazyDLL("winmm.dll")
	pTimeBeginPeriod             = winmm.NewProc("timeBeginPeriod")
)

// EnableHighResTimer sets the Windows system timer resolution to 1 ms so
// frame pacing and sleeps are accurate instead of quantized to 15.625 ms.
func EnableHighResTimer() {
	if pTimeBeginPeriod.Find() == nil {
		pTimeBeginPeriod.Call(1)
	}
}

// GetFocus returns the window with keyboard focus on this thread.
func GetFocus() uintptr {
	r, _, _ := pGetFocus.Call()
	return r
}

// AllowDropFromNonElevated lets Explorer (medium integrity) drop files onto
// our window even when this process runs as administrator.
func AllowDropFromNonElevated(hwnd uintptr) {
	if pChangeWindowMessageFilterEx.Find() != nil {
		return
	}
	for _, m := range []uintptr{WM_DROPFILES, 0x004A /*WM_COPYDATA*/, 0x0049 /*WM_COPYGLOBALDATA*/} {
		pChangeWindowMessageFilterEx.Call(hwnd, m, 1 /*MSGFLT_ALLOW*/, 0)
	}
}

const (
	IDC_HAND        = 32649
	WM_CTLCOLOREDIT = 0x0133
	WM_MOUSELEAVE   = 0x02A3

	DT_LEFT         = 0x0000
	DT_CENTER       = 0x0001
	DT_RIGHT        = 0x0002
	DT_VCENTER      = 0x0004
	DT_SINGLELINE   = 0x0020
	DT_NOPREFIX     = 0x0800
	DT_END_ELLIPSIS = 0x8000
)

var (
	dwmapi                 = syscall.NewLazyDLL("dwmapi.dll")
	pDwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")
	pDrawTextW             = user32.NewProc("DrawTextW")
	pTrackMouseEvent       = user32.NewProc("TrackMouseEvent")
	pSetBkMode             = gdi32.NewProc("SetBkMode")
	pSetBkColor            = gdi32.NewProc("SetBkColor")
	pSetTextColor          = gdi32.NewProc("SetTextColor")
)

type trackMouseEvent struct {
	CbSize    uint32
	DwFlags   uint32
	HwndTrack uintptr
	HoverTime uint32
}

// TrackMouseLeave requests a WM_MOUSELEAVE notification when the cursor exits hwnd.
func TrackMouseLeave(hwnd uintptr) {
	tme := trackMouseEvent{DwFlags: 2 /*TME_LEAVE*/, HwndTrack: hwnd}
	tme.CbSize = uint32(unsafe.Sizeof(tme))
	pTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
}

// StyleModernWindow applies Windows 11 rounded corners and seamless #F5F5F7
// Apple-light title bar styling (ignored gracefully on Windows 10).
func StyleModernWindow(hwnd uintptr) {
	if pDwmSetWindowAttribute.Find() != nil {
		return
	}
	round := uint32(2) // DWMWCP_ROUND
	pDwmSetWindowAttribute.Call(hwnd, 33 /*DWMWA_WINDOW_CORNER_PREFERENCE*/, uintptr(unsafe.Pointer(&round)), 4)
	captionCol := uint32(0x00F7F2F2) // COLORREF BGR for #F2F2F7
	pDwmSetWindowAttribute.Call(hwnd, 35 /*DWMWA_CAPTION_COLOR*/, uintptr(unsafe.Pointer(&captionCol)), 4)
	textCol := uint32(0x001F1D1D) // COLORREF BGR for #1D1D1F
	pDwmSetWindowAttribute.Call(hwnd, 36 /*DWMWA_TEXT_COLOR*/, uintptr(unsafe.Pointer(&textCol)), 4)
}

func CreateSolidBrush(r, g, b uint8) uintptr {
	col := uintptr(r) | (uintptr(g) << 8) | (uintptr(b) << 16)
	br, _, _ := pCreateSolidBrush.Call(col)
	return br
}

func SetEditColors(hdc uintptr, textR, textG, textB, bgR, bgG, bgB uint8) {
	pSetTextColor.Call(hdc, uintptr(textR)|(uintptr(textG)<<8)|(uintptr(textB)<<16))
	pSetBkColor.Call(hdc, uintptr(bgR)|(uintptr(bgG)<<8)|(uintptr(bgB)<<16))
}

func BeginPaint(hwnd uintptr, ps *PAINTSTRUCT) uintptr {
	hdc, _, _ := pBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(ps)))
	return hdc
}

func EndPaint(hwnd uintptr, ps *PAINTSTRUCT) {
	pEndPaint.Call(hwnd, uintptr(unsafe.Pointer(ps)))
}

// MemSurface is a 32-bit top-down DIBSection for flicker-free double-buffered UI rendering.
type MemSurface struct {
	W, H  int
	MemDC uintptr
	bmp   uintptr
	old   uintptr
	Pix   []byte
}

func NewMemSurface(w, h int) *MemSurface {
	w, h = max(1, w), max(1, h)
	screenDC, _, _ := pGetDC.Call(0)
	defer pReleaseDC.Call(0, screenDC)
	memDC, _, _ := pCreateCompatibleDC.Call(screenDC)
	bmi := BITMAPINFO{Header: BITMAPINFOHEADER{
		BiWidth: int32(w), BiHeight: -int32(h), BiPlanes: 1, BiBitCount: 32, BiCompression: BI_RGB,
	}}
	bmi.Header.BiSize = uint32(unsafe.Sizeof(bmi.Header))
	var bits unsafe.Pointer
	bmp, _, _ := pCreateDIBSection.Call(screenDC, uintptr(unsafe.Pointer(&bmi)), DIB_RGB_COLORS, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		if memDC != 0 {
			pDeleteDC.Call(memDC)
		}
		return nil
	}
	old, _, _ := pSelectObject.Call(memDC, bmp)
	pSetBkMode.Call(memDC, 1 /*TRANSPARENT*/)
	return &MemSurface{W: w, H: h, MemDC: memDC, bmp: bmp, old: old, Pix: unsafe.Slice((*byte)(bits), w*h*4)}
}

func (m *MemSurface) DrawText(s string, font uintptr, r, g, b uint8, x, y, w, h int, flags uint32) {
	if m == nil || s == "" {
		return
	}
	pGdiFlush.Call()
	if font != 0 {
		pSelectObject.Call(m.MemDC, font)
	}
	pSetTextColor.Call(m.MemDC, uintptr(r)|(uintptr(g)<<8)|(uintptr(b)<<16))
	rc := RECT{Left: int32(x), Top: int32(y), Right: int32(x + w), Bottom: int32(y + h)}
	u16, _ := syscall.UTF16FromString(s)
	if len(u16) > 1 {
		pDrawTextW.Call(m.MemDC, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1), uintptr(unsafe.Pointer(&rc)), uintptr(flags|DT_NOPREFIX))
	}
}

func (m *MemSurface) BlitTo(hdc uintptr) {
	if m == nil {
		return
	}
	pGdiFlush.Call()
	pBitBlt.Call(hdc, 0, 0, uintptr(m.W), uintptr(m.H), m.MemDC, 0, 0, SRCCOPY)
}

func (m *MemSurface) Close() {
	if m == nil {
		return
	}
	if m.MemDC != 0 {
		if m.old != 0 {
			pSelectObject.Call(m.MemDC, m.old)
		}
		pDeleteDC.Call(m.MemDC)
		m.MemDC = 0
	}
	if m.bmp != 0 {
		pDeleteObject.Call(m.bmp)
		m.bmp = 0
	}
}

// CopyTextToClipboard copies plain Unicode text to the clipboard for quick IP/password copy.
func CopyTextToClipboard(hwnd uintptr, text string) bool {
	if r, _, _ := pOpenClipboard.Call(hwnd); r == 0 {
		return false
	}
	defer pCloseClipboard.Call()
	pEmptyClipboard.Call()
	return setGlobal(CF_UNICODETEXT, utf16Bytes(text)) == nil
}
