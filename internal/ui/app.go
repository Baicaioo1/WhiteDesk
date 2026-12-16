//go:build windows

// Package ui is the Win32 user interface: a launcher window (host service
// + connect panel) and one viewer window per remote session.
package ui

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"unsafe"

	"landesk/internal/config"
	"landesk/internal/win"
)

// AppName is shown in titles.
const AppName = "WhiteDesk"

type window interface {
	wndProc(hwnd uintptr, msg uint32, w, l uintptr) (uintptr, bool)
}

var (
	windows  = map[uintptr]window{}
	creating window
	wndProc  = syscall.NewCallback(func(hwnd, msg, w, l uintptr) uintptr {
		wnd := windows[hwnd]
		if wnd == nil && creating != nil {
			wnd = creating
			windows[hwnd] = wnd
			creating = nil
		}
		if wnd != nil {
			if r, ok := wnd.wndProc(hwnd, uint32(msg), w, l); ok {
				return r
			}
		}
		if uint32(msg) == 0x0082 { // WM_NCDESTROY
			delete(windows, hwnd)
		}
		return win.DefWindowProc(hwnd, uint32(msg), w, l)
	})
)

// create makes a top-level window bound to wnd.
func create(wnd window, exStyle uintptr, class, title string, style uintptr, x, y, w, h int) uintptr {
	creating = wnd
	hwnd := win.CreateWindow(exStyle, class, title, style, x, y, w, h, 0, 0)
	creating = nil
	if hwnd != 0 {
		windows[hwnd] = wnd
	}
	return hwnd
}

const (
	classLauncher = "WhiteDeskLauncher"
	classViewer   = "WhiteDeskViewer"
)

func setupLogging() {
	dir := config.Dir()
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "whitedesk.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 5<<20 {
		os.Remove(p)
	}
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		log.SetOutput(f)
	}
}

// Run starts the application. Must be called on the main, locked OS thread.
func Run() {
	hostFlag := flag.Bool("host", false, "启动后立即开启被控服务")
	minFlag := flag.Bool("minimized", false, "最小化隐藏到状态栏托盘启动")
	trayFlag := flag.Bool("tray", false, "隐藏到系统状态栏托盘启动")
	svcFlag := flag.Bool("service", false, "内部参数：以 Windows 系统守护服务运行")
	agentFlag := flag.Bool("agent", false, "内部参数：以控制台 SYSTEM 守护代理运行")
	clipWorkerFlag := flag.Bool("clip-worker", false, "内部参数：以当前登录用户令牌桥接剪贴板")
	instSvcFlag := flag.Bool("install-service", false, "内部参数：安装并启动系统级守护服务")
	uninstSvcFlag := flag.Bool("uninstall-service", false, "内部参数：卸载系统级守护服务")
	stopSvcFlag := flag.Bool("stop-service", false, "内部参数：停止系统级守护服务")
	postUpdateFlag := flag.Bool("post-update", false, "内部参数：应用内更新后同步升级后台服务")
	connFlag := flag.String("connect", "", "启动后连接到指定地址 (ip[:port])")
	pwFlag := flag.String("password", "", "连接密码 (与 --connect 一起使用)")
	flag.Parse()

	setupLogging()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic: %v\n%s", r, debug.Stack())
			if !*svcFlag && !*agentFlag && !*instSvcFlag && !*uninstSvcFlag && !*stopSvcFlag {
				win.MessageBox(0, fmt.Sprintf("程序发生错误：%v\n详细信息见 %s", r, filepath.Join(config.Dir(), "whitedesk.log")), AppName, win.MB_ICONERROR)
			}
		}
	}()

	win.SetDPIAware()
	win.EnableHighResTimer()

	// Background service / helper modes (no GUI window).
	if *instSvcFlag {
		if err := installSystemServiceAndAutostart(config.Load()); err != nil {
			log.Printf("install-service failed: %v", err)
			os.Exit(1)
		}
		return
	}
	if *uninstSvcFlag {
		_ = uninstallSystemServiceAndAutostart()
		return
	}
	if *stopSvcFlag {
		_ = win.StopServiceOnly()
		config.ClearDaemonState()
		return
	}
	if *clipWorkerFlag {
		runClipWorkerMode()
		return
	}
	if *svcFlag {
		runServiceMode()
		return
	}
	if *agentFlag {
		runAgentMode()
		return
	}

	// Single-instance check for the user GUI / tray process: if already running
	// in the system tray, wake up the existing window instead of duplicating icons.
	if *connFlag == "" {
		if _, ok := win.AcquireSingleInstance(`Local\WhiteDeskUISingleton`); !ok {
			if !*trayFlag && !*minFlag {
				if h := win.FindWindowByClass(classLauncher); h != 0 {
					win.PostMessage(h, wmTrayRestore, 0, 0)
				}
			}
			return
		}
	}
	if curExe := exePath(); curExe != "" {
		if backups, err := filepath.Glob(curExe + ".old*"); err == nil {
			for _, b := range backups {
				_ = os.Remove(b)
			}
		}
	}

	os.MkdirAll(config.TempDir(), 0o755)
	win.EnableVisualStyles(filepath.Join(config.TempDir(), "whitedesk.manifest"), func(p, c string) error {
		return os.WriteFile(p, []byte(c), 0o644)
	})
	arrow := win.LoadCursor(win.IDC_ARROW)
	if err := win.RegisterClass(classLauncher, wndProc, arrow, win.COLOR_BTNFACE+1); err != nil {
		win.MessageBox(0, "RegisterClass failed: "+err.Error(), AppName, win.MB_ICONERROR)
		return
	}
	win.RegisterClass(classViewer, wndProc, 0, 0)

	cfg := config.Load()
	startInTray := *minFlag || *trayFlag
	l := newLauncher(cfg, startInTray, *postUpdateFlag)
	if *hostFlag || (startInTray && cfg.HostEnabled) {
		l.ensureHostActive(false)
	}
	if *connFlag != "" {
		pw := *pwFlag
		if pw == "" {
			pw = cfg.LastPassword
		}
		l.connect(*connFlag, pw)
	}
	win.MessageLoop(func() []uintptr { return []uintptr{l.hwnd} })
}

// kbdHook is the low-level keyboard hook used while a viewer has focus, so
// that Win, Alt+Tab, Ctrl+Esc etc. go to the remote PC instead of this one.
var (
	kbdHook     uintptr
	kbdHookProc = syscall.NewCallback(func(code, w, l uintptr) uintptr {
		if int32(code) == win.HC_ACTION {
			if v := viewers[win.GetForegroundWindow()]; v != nil {
				k := *(**win.KBDLLHOOKSTRUCT)(unsafe.Pointer(&l))
				if k.Flags&win.LLKHF_INJECTED == 0 && v.hookKey(k, uint32(w)) {
					return 1
				}
			}
		}
		r, _, _ := procCallNextHookEx.Call(0, code, w, l)
		return r
	})
	user32                  = syscall.NewLazyDLL("user32.dll")
	procSetWindowsHookExW   = user32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx = user32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx      = user32.NewProc("CallNextHookEx")
)

func installHook() {
	if kbdHook != 0 {
		return
	}
	kbdHook, _, _ = procSetWindowsHookExW.Call(win.WH_KEYBOARD_LL, kbdHookProc, win.ModuleHandle(), 0)
	if kbdHook == 0 {
		log.Printf("SetWindowsHookEx failed; falling back to window key messages")
	}
}

func removeHook() {
	if kbdHook != 0 {
		procUnhookWindowsHookEx.Call(kbdHook)
		kbdHook = 0
	}
}
