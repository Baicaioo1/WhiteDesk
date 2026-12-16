//go:build windows && amd64

package win

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	pDragQueryPoint         = shell32.NewProc("DragQueryPoint")
	pSHGetPathFromIDListW   = shell32.NewProc("SHGetPathFromIDListW")
	pSHGetSpecialFolderPath = shell32.NewProc("SHGetSpecialFolderPathW")

	pWindowFromPoint  = user32.NewProc("WindowFromPoint")
	pGetAncestor      = user32.NewProc("GetAncestor")
	pGetClassNameW    = user32.NewProc("GetClassNameW")
	pIsWindowVisible  = user32.NewProc("IsWindowVisible")
	pEnumChildWindows = user32.NewProc("EnumChildWindows")

	pCoUninitialize = mfuuidDLL.NewProc("CoUninitialize")

	clsidShellWindows   = guid{0x9ba05972, 0xf6a8, 0x11cf, [8]byte{0xa4, 0x42, 0x00, 0xa0, 0xc9, 0x0a, 0x8f, 0x39}}
	iidIShellWindows    = guid{0x85cb6900, 0x4d95, 0x11cf, [8]byte{0x96, 0x0c, 0x00, 0x80, 0xc7, 0xf4, 0xee, 0x85}}
	iidIServiceProvider = guid{0x6d5140c1, 0x7436, 0x11ce, [8]byte{0x80, 0x34, 0x00, 0xaa, 0x00, 0x60, 0x09, 0xfa}}
	sidSTopLevelBrowser = guid{0x4c96be40, 0x915c, 0x11cf, [8]byte{0x99, 0xd3, 0x00, 0xaa, 0x00, 0x4a, 0xe8, 0x37}}
	iidIShellBrowser    = guid{0x000214e2, 0x0000, 0x0000, [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIFolderView      = guid{0xcde725b0, 0xccc9, 0x4519, [8]byte{0x91, 0x7e, 0x32, 0x5d, 0x72, 0xfa, 0xb4, 0xce}}
	iidIPersistFolder2  = guid{0x1ac3d9f0, 0x175c, 0x11d1, [8]byte{0x95, 0xbe, 0x00, 0x60, 0x97, 0x97, 0xea, 0x4f}}
)

// DropFilesAndPoint extracts dropped file paths and the client-area drop coordinates.
func DropFilesAndPoint(hdrop uintptr) ([]string, int, int) {
	var pt POINT
	pDragQueryPoint.Call(hdrop, uintptr(unsafe.Pointer(&pt)))
	return DropFiles(hdrop), int(pt.X), int(pt.Y)
}

func className(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
	var buf [256]uint16
	n, _, _ := pGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func specialFolder(csidl int) string {
	var buf [260]uint16
	r, _, _ := pSHGetSpecialFolderPath.Call(0, uintptr(unsafe.Pointer(&buf[0])), uintptr(csidl), 0)
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}

func isDir(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// ResolveDropFolder inspects the window under virtual-screen coordinates (x, y)
// on the host PC:
//   - Desktop -> returns the user's Desktop folder
//   - File Explorer window (including Win11 active tab) -> returns that folder
//   - Any other window -> returns fallbackDir
func ResolveDropFolder(x, y int, fallbackDir string) string {
	// On x64 Windows ABI, POINT (8 bytes) is passed by value in a single 64-bit register.
	packedPt := uintptr(uint32(int32(x))) | (uintptr(uint32(int32(y))) << 32)
	hwnd, _, _ := pWindowFromPoint.Call(packedPt)
	if hwnd == 0 {
		return fallbackDir
	}
	root, _, _ := pGetAncestor.Call(hwnd, 2 /*GA_ROOT*/)
	if root == 0 {
		root = hwnd
	}

	rootCls := className(root)
	hitCls := className(hwnd)

	// 1. Dropped onto the Windows Desktop.
	if rootCls == "Progman" || rootCls == "WorkerW" || hitCls == "Progman" || hitCls == "WorkerW" {
		if IsSystem() {
			if uh := ActiveConsoleUserHomeDir(); uh != "" {
				if desk := filepath.Join(uh, "Desktop"); isDir(desk) {
					return desk
				}
			}
		}
		if desk := specialFolder(0x0010 /*CSIDL_DESKTOPDIRECTORY*/); isDir(desk) && !strings.Contains(strings.ToLower(desk), `\systemprofile`) {
			return desk
		}
		if home, err := os.UserHomeDir(); err == nil && !strings.Contains(strings.ToLower(home), `\systemprofile`) {
			if desk := filepath.Join(home, "Desktop"); isDir(desk) {
				return desk
			}
		}
	}

	// 2. Dropped onto an open File Explorer window.
	if rootCls == "CabinetWClass" || rootCls == "ExploreWClass" {
		if dir := queryExplorerFolderSTA(root); isDir(dir) {
			return dir
		}
		if dir := queryExplorerChildText(root); isDir(dir) {
			return dir
		}
	}

	return fallbackDir
}

// queryExplorerFolderSTA queries IShellWindows on an STA thread to resolve the
// active tab's folder path for rootHwnd.
func queryExplorerFolderSTA(rootHwnd uintptr) string {
	ch := make(chan string, 1)
	go func() {
		var out string
		defer func() {
			recover()
			ch <- out
		}()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		hr, _, _ := pCoInitializeEx.Call(0, 2 /*COINIT_APARTMENTTHREADED*/)
		if !failed(hr) {
			defer pCoUninitialize.Call()
		}
		out = queryShellWindows(rootHwnd)
	}()
	return <-ch
}

func queryShellWindows(rootHwnd uintptr) string {
	var sw unsafe.Pointer
	hr, _, _ := pCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellWindows)),
		0, 4|1, /*CLSCTX_LOCAL_SERVER | CLSCTX_INPROC_SERVER*/
		uintptr(unsafe.Pointer(&iidIShellWindows)),
		uintptr(unsafe.Pointer(&sw)),
	)
	if failed(hr) || sw == nil {
		return ""
	}
	defer release(&sw)

	var count int32
	if failed(comCall(sw, 7 /*get_Count*/, uintptr(unsafe.Pointer(&count)))) || count <= 0 {
		return ""
	}

	var fallbackMatch string
	for i := int32(0); i < count; i++ {
		idxVar := variant{Vt: 3 /*VT_I4*/, Val: uint64(uint32(i))}
		var disp unsafe.Pointer
		if failed(comCall(sw, 8 /*Item*/, uintptr(unsafe.Pointer(&idxVar)), uintptr(unsafe.Pointer(&disp)))) || disp == nil {
			continue
		}
		path, visible := inspectExplorerTab(disp, rootHwnd)
		release(&disp)
		if path != "" {
			if visible {
				return path // active visible tab in Win10/Win11 Explorer!
			}
			fallbackMatch = path
		}
	}
	return fallbackMatch
}

func inspectExplorerTab(disp unsafe.Pointer, rootHwnd uintptr) (string, bool) {
	sp := qi(disp, &iidIServiceProvider)
	if sp == nil {
		return "", false
	}
	defer release(&sp)

	var sb unsafe.Pointer
	if failed(comCall(sp, 3 /*QueryService*/, uintptr(unsafe.Pointer(&sidSTopLevelBrowser)), uintptr(unsafe.Pointer(&iidIShellBrowser)), uintptr(unsafe.Pointer(&sb)))) || sb == nil {
		return "", false
	}
	defer release(&sb)

	var tabHwnd uintptr
	if failed(comCall(sb, 3 /*IOleWindow::GetWindow*/, uintptr(unsafe.Pointer(&tabHwnd)))) || tabHwnd == 0 {
		return "", false
	}
	anc, _, _ := pGetAncestor.Call(tabHwnd, 2 /*GA_ROOT*/)
	if anc != rootHwnd && tabHwnd != rootHwnd {
		return "", false
	}
	vis, _, _ := pIsWindowVisible.Call(tabHwnd)

	var shv unsafe.Pointer
	if failed(comCall(sb, 15 /*QueryActiveShellView*/, uintptr(unsafe.Pointer(&shv)))) || shv == nil {
		return "", false
	}
	defer release(&shv)

	fv := qi(shv, &iidIFolderView)
	if fv == nil {
		return "", false
	}
	defer release(&fv)

	var pf2 unsafe.Pointer
	if failed(comCall(fv, 5 /*GetFolder*/, uintptr(unsafe.Pointer(&iidIPersistFolder2)), uintptr(unsafe.Pointer(&pf2)))) || pf2 == nil {
		return "", false
	}
	defer release(&pf2)

	var pidl uintptr
	if failed(comCall(pf2, 5 /*GetCurFolder*/, uintptr(unsafe.Pointer(&pidl)))) || pidl == 0 {
		return "", false
	}
	defer pCoTaskMemFree.Call(pidl)

	var buf [260]uint16
	r, _, _ := pSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&buf[0])))
	if r == 0 {
		return "", false
	}
	return syscall.UTF16ToString(buf[:]), vis != 0
}

// queryExplorerChildText is an elevation-proof fallback (works even when
// LanDesk runs elevated as Administrator and Explorer runs unelevated): it
// inspects child address-bar / breadcrumb controls and window title.
var (
	enumMu    sync.Mutex
	enumTexts []string
	enumCB    = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		if t := strings.TrimSpace(GetWindowText(hwnd)); t != "" {
			enumTexts = append(enumTexts, t)
		}
		return 1
	})
)

func queryExplorerChildText(rootHwnd uintptr) string {
	enumMu.Lock()
	enumTexts = nil
	pEnumChildWindows.Call(rootHwnd, enumCB, 0)
	texts := append([]string(nil), enumTexts...)
	enumMu.Unlock()

	for _, t := range texts {
		// Breadcrumb toolbar text: "地址: D:\Folder" or "Address: D:\Folder" or raw path
		for _, pfx := range []string{"地址: ", "地址:", "Address: ", "Address:"} {
			if strings.HasPrefix(t, pfx) {
				cand := strings.TrimSpace(strings.TrimPrefix(t, pfx))
				if isDir(cand) {
					return cand
				}
				if d := knownFolderByName(cand); isDir(d) {
					return d
				}
			}
		}
		if len(t) >= 3 && t[1] == ':' && (t[2] == '\\' || t[2] == '/') && isDir(t) {
			return t
		}
	}

	// Check Explorer window title (e.g. "下载 - 文件资源管理器" or "D:\Work - File Explorer").
	title := strings.TrimSpace(GetWindowText(rootHwnd))
	for _, sfx := range []string{" - 文件资源管理器", " - File Explorer"} {
		title = strings.TrimSuffix(title, sfx)
	}
	if isDir(title) {
		return title
	}
	if d := knownFolderByName(title); isDir(d) {
		return d
	}
	return ""
}

func knownFolderByName(name string) string {
	home := ""
	if IsSystem() {
		home = ActiveConsoleUserHomeDir()
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	useSpecial := !IsSystem()
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "桌面", "desktop":
		if useSpecial {
			if d := specialFolder(0x0010); d != "" {
				return d
			}
		}
		return filepath.Join(home, "Desktop")
	case "下载", "downloads":
		return filepath.Join(home, "Downloads")
	case "文档", "documents", "我的文档":
		if useSpecial {
			if d := specialFolder(0x0005 /*CSIDL_PERSONAL*/); d != "" {
				return d
			}
		}
		return filepath.Join(home, "Documents")
	case "图片", "pictures":
		if useSpecial {
			if d := specialFolder(0x0027 /*CSIDL_MYPICTURES*/); d != "" {
				return d
			}
		}
		return filepath.Join(home, "Pictures")
	case "音乐", "music":
		return filepath.Join(home, "Music")
	case "视频", "videos":
		return filepath.Join(home, "Videos")
	}
	return ""
}
