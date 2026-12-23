//go:build windows

package ui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"landesk/internal/config"
	"landesk/internal/discovery"
	"landesk/internal/host"
	"landesk/internal/proto"
	"landesk/internal/updater"
	"landesk/internal/viewer"
	"landesk/internal/win"
)

// Native edit control IDs.
const (
	idOK       = 1 // Enter key in dialog loop
	idPassword = 100 + iota
	idAddr
	idConnPw
)

// Window messages & timers.
const (
	wmLog         = win.WM_APP + 10
	wmHostState   = win.WM_APP + 11
	wmHosts       = win.WM_APP + 12
	wmConnected   = win.WM_APP + 13
	wmTrayIcon    = win.WM_APP + 14
	wmTrayRestore = win.WM_APP + 15
	wmPeerExited  = win.WM_APP + 16
	wmUpdateReady = win.WM_APP + 17

	timerDaemonSync = 10
)

// Edit styles & notifications.
const (
	esAutoHScroll  = 0x0080
	esPassword     = 0x0020
	emSetLimit     = 0x00C5
	emSetCueBanner = 0x1501
	enSetFocus     = 0x0100
	enKillFocus    = 0x0200
	enChange       = 0x0300
)

// Interactive SwiftUI hit targets.
const (
	hitNone = iota
	hitHostToggle
	hitCopyIP
	hitRandomPw
	hitAutostart
	hitElevate
	hitOpenInbox
	hitConnect
	hitQuit
	hitRenameSelf
	hitCheckUpdate
	hitHostRowBase // + index in visible list
)

type lRect struct{ x, y, w, h int }

func (r lRect) contains(px, py int) bool {
	return px >= r.x && py >= r.y && px < r.x+r.w && py < r.y+r.h
}

type launcher struct {
	cfg  *config.Config
	hwnd uintptr
	dpi  int

	surf       *win.MemSurface
	fTitle     uintptr
	fSection   uintptr
	fBody      uintptr
	fBodyBold  uintptr
	fCaption   uintptr
	fMono      uintptr
	brEditIdle uintptr
	brEditFoc  uintptr

	edPw     uintptr
	edAddr   uintptr
	edConnPw uintptr
	focused  uintptr

	hoverHit     int
	pressHit     int
	tracking     bool
	autoOn       bool
	selectedIdx  int
	scrollOff    int
	lastClick    time.Time
	lastClickIdx int

	srv        *host.Server
	activePort int
	clip       interface{ Close() }
	cancelDisc context.CancelFunc

	tray         *win.TrayIcon
	wmTaskbar    uint32
	inTray       bool
	shownTrayTip bool

	daemonActive  bool
	daemonSystem  bool
	daemonClients int
	daemonPort    int
	daemonCtrls   []string
	lastDaemonLog string

	tracker            *PeerTracker
	mu                 sync.Mutex
	logs               []string
	peers              []PeerRow
	clients            int
	controllers        []string
	pending            *viewer.Session
	pendErr            error
	pendAddr           string
	pendPw             string
	pendV              *viewerWin
	connecting         bool
	autoPwForAddr      string
	suppressEditChange bool
	exitedPeerLabel    string
	checkingUpdate     bool
	updating           bool
	updatePct          int
	availUpdate        *updater.ReleaseInfo
	pendUpdateInfo     *updater.ReleaseInfo
	pendUpdateHas      bool
	pendUpdateErr      error
	pendUpdateManual   bool
	updateDialogOpen   bool
}

func (l *launcher) s(v int) int          { return v * l.dpi / 96 }
func (l *launcher) sf(v float64) float64 { return v * float64(l.dpi) / 96.0 }

func newLauncher(cfg *config.Config, startInTray, postUpdate bool) *launcher {
	pt := NewPeerTracker()
	l := &launcher{
		cfg:          cfg,
		tracker:      pt,
		selectedIdx:  -1,
		lastClickIdx: -1,
		autoOn:       autostartEnabled(),
	}
	l.peers = pt.BuildRows(cfg, discovery.LocalIPv4(), nil, time.Now())
	onViewersChanged = func() {
		l.rebuildPeerRows()
		l.redraw()
	}
	onRemotePeerExited = func(devID, addr, label string) {
		l.tracker.MarkOffline(devID, addr)
		l.rebuildPeerRows()
		l.log("设备「%s」已退出远程", label)
		l.mu.Lock()
		l.exitedPeerLabel = label
		l.mu.Unlock()
		win.PostMessage(l.hwnd, wmPeerExited, 0, 0)
	}
	if cfg.LastHost != "" && cfg.LastPassword != "" {
		l.autoPwForAddr = config.NormalizePeerAddr(cfg.LastHost)
	}
	style := uintptr(win.WS_OVERLAPPED | win.WS_CAPTION | win.WS_SYSMENU | win.WS_MINIMIZEBOX | win.WS_CLIPCHILDREN)
	l.hwnd = create(l, win.WS_EX_CONTROLPARENT, classLauncher, AppName, style, -0x80000000, -0x80000000, 620, 700)
	l.dpi = win.DpiForWindow(l.hwnd)
	win.ApplyAppIcon(l.hwnd)
	win.StyleModernWindow(l.hwnd)

	r := win.RECT{Right: int32(l.s(600)), Bottom: int32(l.s(656))}
	win.AdjustWindowRect(&r, style)
	_, work := win.MonitorRectForWindow(l.hwnd)
	w, h := int(r.Right-r.Left), int(r.Bottom-r.Top)
	x := int(work.Left) + (int(work.Right-work.Left)-w)/2
	y := int(work.Top) + (int(work.Bottom-work.Top)-h)/2
	if cfg.LauncherWin.Valid {
		var screens []config.ScreenRect
		for _, rc := range win.AllMonitorWorkRects() {
			screens = append(screens, config.ScreenRect{X: int(rc.Left), Y: int(rc.Top), W: int(rc.Right - rc.Left), H: int(rc.Bottom - rc.Top)})
		}
		cb := config.ClampWindowBounds(config.WindowBounds{X: cfg.LauncherWin.X, Y: cfg.LauncherWin.Y, W: w, H: h, Valid: true}, screens, w, h)
		x, y = cb.X, cb.Y
	}
	win.MoveWindow(l.hwnd, x, y, w, h)

	l.build()
	l.wmTaskbar = win.RegisterTaskbarCreatedMsg()
	l.syncDaemonState()
	l.tray = win.NewTrayIcon(l.hwnd, wmTrayIcon, l.trayTip())
	win.SetTimer(l.hwnd, timerDaemonSync, 1200)

	if l.daemonActive {
		l.log("系统级守护服务运行中 — 锁屏、UAC 及重启更新后均可直接连接")
	} else {
		l.log("就绪 — 开启上方开关即可常驻被控，关闭窗口将驻留于右下角状态栏")
	}

	if startInTray {
		l.inTray = true
		win.ShowWindow(l.hwnd, win.SW_HIDE)
	} else {
		win.ShowWindow(l.hwnd, win.SW_SHOWNORMAL)
		win.UpdateWindow(l.hwnd)
	}
	instSvc, _ := win.QueryServiceState()
	if serviceNeedsBinaryUpgrade() || win.HasLegacyService() || (postUpdate && instSvc) {
		go l.autoUpgradeServiceBinary()
	}
	go l.discoveryLoop()
	go l.startAutoUpdateCheck()
	return l
}

func (l *launcher) autoUpgradeServiceBinary() {
	defer func() { recover() }()
	l.log("检测到新版程序，正在同步更新后台 SYSTEM 守护服务…")
	if win.IsAdmin() {
		if err := installSystemServiceAndAutostart(l.cfg); err == nil {
			l.log("✓ 后台 SYSTEM 守护服务已更新为当前最新版本")
		}
		return
	}
	if runElevatedSelf(l.hwnd, "--install-service") == nil {
		for i := 0; i < 35; i++ {
			time.Sleep(150 * time.Millisecond)
			if !serviceNeedsBinaryUpgrade() {
				l.log("✓ 后台 SYSTEM 守护服务已更新为当前最新版本")
				win.PostMessage(l.hwnd, wmHostState, 0, 0)
				return
			}
		}
	}
}

func (l *launcher) build() {
	l.fTitle = win.CreateUIFont("Microsoft YaHei UI", 15, true, l.dpi)
	l.fSection = win.CreateUIFont("Microsoft YaHei UI", 9, true, l.dpi)
	l.fBody = win.CreateUIFont("Microsoft YaHei UI", 9, false, l.dpi)
	l.fBodyBold = win.CreateUIFont("Microsoft YaHei UI", 10, true, l.dpi)
	l.fCaption = win.CreateUIFont("Microsoft YaHei UI", 8, false, l.dpi)
	l.fMono = win.CreateUIFont("Consolas", 10, false, l.dpi)

	l.brEditIdle = win.CreateSolidBrush(ColInputFill.R, ColInputFill.G, ColInputFill.B)
	l.brEditFoc = win.CreateSolidBrush(ColCard.R, ColCard.G, ColCard.B)

	// Borderless native EDIT controls embedded inside SDF rounded input pills.
	l.edPw = win.CreateWindow(0, "EDIT", l.cfg.Password,
		win.WS_CHILD|win.WS_VISIBLE|win.WS_TABSTOP|esAutoHScroll,
		l.s(352), l.s(156), l.s(122), l.s(18), l.hwnd, idPassword)
	win.SendMessage(l.edPw, win.WM_SETFONT, l.fMono, 1)
	win.SendMessage(l.edPw, emSetLimit, 64, 0)

	l.edAddr = win.CreateWindow(0, "EDIT", l.cfg.LastHost,
		win.WS_CHILD|win.WS_VISIBLE|win.WS_TABSTOP|esAutoHScroll,
		l.s(46), l.s(481), l.s(192), l.s(19), l.hwnd, idAddr)
	win.SendMessage(l.edAddr, win.WM_SETFONT, l.fBody, 1)
	win.SendMessage(l.edAddr, emSetCueBanner, 1, win.UTF16Ptr("输入对方 IP（如 192.168.1.20）"))

	l.edConnPw = win.CreateWindow(0, "EDIT", l.cfg.LastPassword,
		win.WS_CHILD|win.WS_VISIBLE|win.WS_TABSTOP|esAutoHScroll|esPassword,
		l.s(272), l.s(481), l.s(142), l.s(19), l.hwnd, idConnPw)
	win.SendMessage(l.edConnPw, win.WM_SETFONT, l.fBody, 1)
	win.SendMessage(l.edConnPw, emSetCueBanner, 1, win.UTF16Ptr("访问密码"))
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "Windows-PC"
	}
	return h
}

func primaryIP() string {
	ips := discovery.LocalIPv4()
	if len(ips) == 0 {
		return "未连接网络"
	}
	return ips[0]
}

// log appends a timestamped status message safely from any goroutine.
func (l *launcher) log(format string, args ...any) {
	line := time.Now().Format("15:04:05  ") + fmt.Sprintf(format, args...)
	l.mu.Lock()
	l.logs = append(l.logs, line)
	if len(l.logs) > 50 {
		l.logs = l.logs[len(l.logs)-50:]
	}
	l.mu.Unlock()
	win.PostMessage(l.hwnd, wmLog, 0, 0)
}

func (l *launcher) redraw() {
	win.InvalidateRect(l.hwnd, nil)
}

// ---- Hit testing & geometry (logical 600x656 coordinates scaled by DPI) ----

func (l *launcher) rc(x, y, w, h int) lRect {
	return lRect{l.s(x), l.s(y), l.s(w), l.s(h)}
}

func (l *launcher) hitTest(px, py int) int {
	if l.rc(114, 61, 134, 23).contains(px, py) {
		return hitCheckUpdate
	}
	if l.rc(330, 61, 250, 24).contains(px, py) {
		return hitRenameSelf
	}
	if l.rc(514, 102, 48, 26).contains(px, py) {
		return hitHostToggle
	}
	if l.rc(94, 149, 170, 30).contains(px, py) {
		return hitCopyIP
	}
	if l.rc(492, 149, 70, 30).contains(px, py) {
		return hitRandomPw
	}
	if l.rc(514, 199, 48, 26).contains(px, py) {
		return hitAutostart
	}
	if !l.daemonSystem && l.rc(218, 198, 174, 28).contains(px, py) {
		return hitElevate
	}
	if l.rc(304, 247, 258, 28).contains(px, py) {
		return hitOpenInbox
	}
	if !l.connecting && l.rc(436, 472, 130, 36).contains(px, py) {
		return hitConnect
	}
	if l.rc(482, 545, 82, 24).contains(px, py) {
		return hitQuit
	}
	// Device list rows (up to 3 visible rows inside 34..566, 332..456).
	l.mu.Lock()
	nPeers := len(l.peers)
	l.mu.Unlock()
	for row := 0; row < 3; row++ {
		idx := l.scrollOff + row
		if idx >= nPeers {
			break
		}
		if l.rc(40, 337+row*39, 520, 36).contains(px, py) {
			return hitHostRowBase + idx
		}
	}
	return hitNone
}

// ---- SwiftUI Vector Rendering ----

func (l *launcher) paint(hwnd uintptr) {
	var ps win.PAINTSTRUCT
	hdc := win.BeginPaint(hwnd, &ps)
	defer win.EndPaint(hwnd, &ps)

	cr := win.ClientRect(hwnd)
	cw, ch := int(cr.Right), int(cr.Bottom)
	if cw <= 0 || ch <= 0 {
		return
	}
	if l.surf == nil || l.surf.W != cw || l.surf.H != ch {
		l.surf.Close()
		l.surf = win.NewMemSurface(cw, ch)
	}
	if l.surf == nil {
		return
	}

	sc := float64(l.dpi) / 96.0
	cv := Canvas{W: cw, H: ch, Pix: l.surf.Pix}
	cv.Clear(ColCanvas)

	// 1. Header: App Squircle Icon + Title + Live Pill Badge
	cv.AppLogo(l.sf(20), l.sf(14), l.sf(40))
	l.drawText("WhiteDesk", l.fTitle, ColTextPrimary, 72, 13, 240, 26, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)
	l.drawText("局域网 GPU 低延迟远程桌面 · 拖拽直达文件夹", l.fCaption, ColTextSecond, 73, 38, 330, 18, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)

	l.mu.Lock()
	nClients := l.clients
	ctrls := append([]string(nil), l.controllers...)
	peers := append([]PeerRow(nil), l.peers...)
	logs := append([]string(nil), l.logs...)
	checkingUpd := l.checkingUpdate
	updating := l.updating
	updatePct := l.updatePct
	availUpd := l.availUpdate
	l.mu.Unlock()
	if l.daemonActive {
		if l.daemonClients > nClients {
			nClients = l.daemonClients
		}
		if len(l.daemonCtrls) > 0 {
			ctrls = append([]string(nil), l.daemonCtrls...)
		}
	}
	hostOn := l.isHostActive()

	var badgeBg, badgeDot, badgeFg Color
	var badgeText string
	switch {
	case !hostOn:
		badgeBg, badgeDot, badgeFg = Hex(0xE8E8ED), ColTextMuted, ColTextSecond
		badgeText = "被控服务未开启"
	case nClients == 0:
		badgeBg, badgeDot, badgeFg = ColGreenSoft, ColGreen, Hex(0x1E8E3E)
		badgeText = "常驻待命中"
	case len(ctrls) == 1:
		badgeBg, badgeDot, badgeFg = ColBlueSoft, ColBlue, ColBlue
		shortWho := ctrls[0]
		if idx := strings.Index(shortWho, " ("); idx > 0 {
			shortWho = shortWho[:idx]
		}
		badgeText = fmt.Sprintf("正被 %s 控制", shortWho)
	default:
		badgeBg, badgeDot, badgeFg = ColBlueSoft, ColBlue, ColBlue
		badgeText = fmt.Sprintf("正在被 %d 台设备控制", nClients)
	}
	cv.FillRoundRect(l.sf(384), l.sf(20), l.sf(196), l.sf(28), l.sf(14), badgeBg)
	cv.FillCircle(l.sf(400), l.sf(34), l.sf(4.2), badgeDot)
	l.drawText(badgeText, l.fCaption, badgeFg, 410, 20, 164, 28, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE|win.DT_END_ELLIPSIS)

	// 2. Section 1: Host Settings Card + Check Update Pill + Editable Self Device Name Pill
	l.drawText("本机共享设置", l.fSection, ColTextSecond, 26, 66, 82, 18, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)

	updBg, updBorder, updFg := ColCard, ColSeparator, ColTextSecond
	updLabel := fmt.Sprintf("检查更新 · v%s", config.AppVersion)
	if updating {
		updBg = ColBlueSoft
		updBorder = HexA(0x007AFF, 120)
		updFg = ColBlue
		if updatePct >= 0 && updatePct < 90 {
			updLabel = fmt.Sprintf("正在更新 %d%%…", updatePct)
		} else {
			updLabel = "正在安装更新…"
		}
	} else if availUpd != nil {
		updBg = ColBlueSoft
		updBorder = HexA(0x007AFF, 120)
		updFg = ColBlue
		updLabel = fmt.Sprintf("● 有新版 v%s", availUpd.Version)
	} else if checkingUpd {
		updBg = ColBlueSoft
		updFg = ColBlue
		updLabel = "正在检查更新…"
	} else if l.hoverHit == hitCheckUpdate {
		updBg = ColBlueSoft
		updFg = ColBlue
	}
	cv.FillRoundRect(l.sf(114), l.sf(61), l.sf(134), l.sf(23), l.sf(11.5), updBg)
	cv.StrokeRoundRect(l.sf(114), l.sf(61), l.sf(134), l.sf(23), l.sf(11.5), max(1.0, 0.8*sc), updBorder)
	l.drawText(updLabel, l.fCaption, updFg, 114, 61, 134, 23, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE|win.DT_END_ELLIPSIS)

	nameBg := ColCard
	nameFg := ColTextSecond
	if l.hoverHit == hitRenameSelf {
		nameBg = ColBlueSoft
		nameFg = ColBlue
	}
	cv.FillRoundRect(l.sf(330), l.sf(61), l.sf(250), l.sf(23), l.sf(11.5), nameBg)
	cv.StrokeRoundRect(l.sf(330), l.sf(61), l.sf(250), l.sf(23), l.sf(11.5), max(1.0, 0.8*sc), ColSeparator)
	selfName := l.cfg.EffectiveDeviceName(hostname())
	l.drawText("本机名称："+selfName+"  ✎", l.fCaption, nameFg, 340, 61, 232, 23, win.DT_RIGHT|win.DT_VCENTER|win.DT_SINGLELINE|win.DT_END_ELLIPSIS)

	cv.Card(l.sf(20), l.sf(88), l.sf(560), l.sf(198), l.sf(14), sc)

	// Row 1: Host Service Toggle + Live Controller Identity Subtitle
	l.drawText("允许远程控制本机", l.fBodyBold, ColTextPrimary, 38, 95, 320, 22, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)
	if nClients > 0 && len(ctrls) > 0 {
		l.drawText("当前控制端："+strings.Join(ctrls, "、"), l.fCaption, ColBlue, 38, 116, 462, 16, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE|win.DT_END_ELLIPSIS)
	} else {
		l.drawText("电脑运行即自动唤醒亮屏，锁屏与系统更新后自动恢复可连", l.fCaption, ColTextSecond, 38, 116, 455, 16, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)
	}
	cv.Toggle(l.sf(514), l.sf(102), l.sf(46), l.sf(26), hostOn, l.hoverHit == hitHostToggle, sc)
	cv.HLine(l.s(38), l.s(562), l.s(140), ColSeparator)

	// Row 2: IP Badge (click to copy) + Password Input + Random Button
	l.drawText("本机地址", l.fBody, ColTextSecond, 38, 149, 56, 30, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)
	ipFill := ColInputFill
	if l.hoverHit == hitCopyIP {
		ipFill = ColBlueSoft
	}
	cv.FillRoundRect(l.sf(94), l.sf(149), l.sf(170), l.sf(30), l.sf(8), ipFill)
	ipStr := fmt.Sprintf("%s:%d", primaryIP(), l.activePortNum())
	l.drawText(ipStr, l.fMono, ColTextPrimary, 102, 149, 130, 30, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)
	l.drawText("复制", l.fCaption, ColBlue, 230, 149, 28, 30, win.DT_RIGHT|win.DT_VCENTER|win.DT_SINGLELINE)

	l.drawText("访问密码", l.fBody, ColTextSecond, 278, 149, 60, 30, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)
	l.drawInputBox(&cv, 342, 149, 142, 30, l.focused == l.edPw, sc)

	rndBg := ColInputFill
	rndFg := ColTextPrimary
	if l.pressHit == hitRandomPw {
		rndBg = Hex(0xD8D8DF)
	} else if l.hoverHit == hitRandomPw {
		rndBg = ColGrayHover
	}
	cv.FillRoundRect(l.sf(492), l.sf(149), l.sf(70), l.sf(30), l.sf(8), rndBg)
	l.drawText("↻ 随机", l.fBody, rndFg, 492, 149, 70, 30, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)
	cv.HLine(l.s(38), l.s(562), l.s(188), ColSeparator)

	// Row 3: Autostart Toggle + SYSTEM Privilege Pill
	l.drawText("开机自动启动系统级守护", l.fBody, ColTextPrimary, 38, 188, 180, 48, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)
	if l.daemonSystem {
		cv.FillRoundRect(l.sf(218), l.sf(198), l.sf(178), l.sf(26), l.sf(13), ColGreenSoft)
		l.drawText("✓ SYSTEM 最高权限 · 锁屏不断连", l.fCaption, Hex(0x1E8E3E), 218, 198, 178, 26, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)
	} else {
		elBg := ColOrangeSoft
		if l.hoverHit == hitElevate {
			elBg = Hex(0xFFE5BD)
		}
		cv.FillRoundRect(l.sf(218), l.sf(198), l.sf(174), l.sf(28), l.sf(14), elBg)
		l.drawText("⚡ 开启 SYSTEM 系统级最高权限", l.fCaption, Hex(0xC96A00), 218, 198, 174, 28, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)
	}
	cv.Toggle(l.sf(514), l.sf(199), l.sf(46), l.sf(26), l.autoOn, l.hoverHit == hitAutostart, sc)
	cv.HLine(l.s(38), l.s(562), l.s(236), ColSeparator)

	// Row 4: Default Inbox Folder
	l.drawText("默认接收文件夹", l.fBody, ColTextPrimary, 38, 241, 200, 20, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)
	l.drawText("拖入远程桌面或打开的文件夹时将直存对应目录", l.fCaption, ColTextSecond, 38, 261, 265, 16, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)
	inBg := ColInputFill
	if l.hoverHit == hitOpenInbox {
		inBg = ColGrayHover
	}
	cv.FillRoundRect(l.sf(304), l.sf(247), l.sf(258), l.sf(28), l.sf(8), inBg)
	shortInbox := shortenPath(l.cfg.InboxDir, 28)
	l.drawText(shortInbox+"  ›", l.fCaption, ColTextPrimary, 314, 247, 238, 28, win.DT_RIGHT|win.DT_VCENTER|win.DT_SINGLELINE|win.DT_END_ELLIPSIS)

	// 3. Section 2: Connect Remote PC Card
	l.drawText("连接远程电脑", l.fSection, ColTextSecond, 26, 298, 180, 18, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)
	l.drawText("右键管理设备 · 单击填密码 · 双击直连", l.fCaption, ColTextMuted, 300, 298, 274, 18, win.DT_RIGHT|win.DT_VCENTER|win.DT_SINGLELINE)
	cv.Card(l.sf(20), l.sf(320), l.sf(560), l.sf(204), l.sf(14), sc)

	// Discovered LAN Devices Inset Box
	cv.FillRoundRect(l.sf(34), l.sf(332), l.sf(532), l.sf(124), l.sf(10), Hex(0xF8F8FA))
	cv.StrokeRoundRect(l.sf(34), l.sf(332), l.sf(532), l.sf(124), l.sf(10), max(1.0, 0.8*sc), ColSeparator)

	if len(peers) == 0 {
		l.drawText("正在自动搜索同一局域网内开启服务的其他电脑…", l.fBody, ColTextMuted, 34, 332, 532, 124, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)
	} else {
		for row := 0; row < 3; row++ {
			idx := l.scrollOff + row
			if idx >= len(peers) {
				break
			}
			p := peers[idx]
			ry := 337 + row*39
			sel := idx == l.selectedIdx
			hov := l.hoverHit == hitHostRowBase+idx
			if sel {
				cv.FillRoundRect(l.sf(40), l.sf(float64(ry)), l.sf(520), l.sf(36), l.sf(8), ColRowSelect)
				cv.StrokeRoundRect(l.sf(40), l.sf(float64(ry)), l.sf(520), l.sf(36), l.sf(8), max(1.0, sc), HexA(0x007AFF, 90))
			} else if hov {
				cv.FillRoundRect(l.sf(40), l.sf(float64(ry)), l.sf(520), l.sf(36), l.sf(8), ColRowHover)
			}

			// Online vs Offline visual styling + green/gray presence dot
			iconBg := ColBlueSoft
			iconFg := ColBlue
			dotCol := ColGreen
			titleCol := ColTextPrimary
			addrCol := ColTextSecond
			chevCol := ColBlue
			if !p.Online {
				iconBg = Hex(0xECECEF)
				iconFg = ColTextMuted
				dotCol = ColTextMuted
				titleCol = ColTextMuted
				addrCol = ColTextMuted
				chevCol = ColTextMuted
			}
			cv.FillCircle(l.sf(58), l.sf(float64(ry+18)), l.sf(11), iconBg)
			cv.StrokeRoundRect(l.sf(52.5), l.sf(float64(ry+13)), l.sf(11), l.sf(8), l.sf(1.8), max(1.0, 1.2*sc), iconFg)
			cv.FillCircle(l.sf(66.5), l.sf(float64(ry)+25.5), l.sf(4.2), ColCard)
			cv.FillCircle(l.sf(66.5), l.sf(float64(ry)+25.5), l.sf(3.1), dotCol)

			nameW := 260
			switch {
			case p.Controlling:
				nameW = 206
				cv.FillRoundRect(l.sf(286), l.sf(float64(ry+8)), l.sf(62), l.sf(20), l.sf(6), ColBlueSoft)
				l.drawText("控制中", l.fCaption, ColBlue, 286, ry+8, 62, 20, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)
			case !p.Online:
				nameW = 206
				tag := "离线"
				if p.HasPassword {
					tag = "离线·已存"
				}
				cv.FillRoundRect(l.sf(286), l.sf(float64(ry+8)), l.sf(62), l.sf(20), l.sf(6), Hex(0xECECEF))
				l.drawText(tag, l.fCaption, ColTextMuted, 286, ry+8, 62, 20, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)
			case p.HasPassword:
				nameW = 206
				cv.FillRoundRect(l.sf(286), l.sf(float64(ry+8)), l.sf(62), l.sf(20), l.sf(6), ColGreenSoft)
				l.drawText("已存密码", l.fCaption, Hex(0x1E8E3E), 286, ry+8, 62, 20, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)
			}
			l.drawText(p.Title, l.fBodyBold, titleCol, 76, ry, nameW, 36, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE|win.DT_END_ELLIPSIS)
			l.drawText(p.Addr, l.fMono, addrCol, 352, ry, 183, 36, win.DT_RIGHT|win.DT_VCENTER|win.DT_SINGLELINE)
			l.drawText("›", l.fBodyBold, chevCol, 538, ry-1, 16, 36, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)
		}
	}

	// Address & Password Pills + Apple Blue Primary Connect Button
	l.drawInputBox(&cv, 34, 472, 216, 36, l.focused == l.edAddr, sc)
	l.drawInputBox(&cv, 260, 472, 166, 36, l.focused == l.edConnPw, sc)

	btnCol := ColBlue
	btnLabel := "连接远程桌面"
	if l.connecting {
		btnCol = Hex(0x8EBBFF)
		btnLabel = "正在连接…"
	} else if l.pressHit == hitConnect {
		btnCol = ColBluePress
	} else if l.hoverHit == hitConnect {
		btnCol = ColBlueHover
	}
	cv.DropShadow(l.sf(436), l.sf(472), l.sf(130), l.sf(36), l.sf(10), 2*sc, 6*sc, 28)
	cv.FillRoundRect(l.sf(436), l.sf(472), l.sf(130), l.sf(36), l.sf(10), btnCol)
	l.drawText(btnLabel, l.fBodyBold, ColCard, 436, 472, 130, 36, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)

	// 4. Section 3: Activity Card
	cv.Card(l.sf(20), l.sf(538), l.sf(560), l.sf(102), l.sf(14), sc)
	l.drawText("运行动态", l.fSection, ColTextSecond, 38, 547, 120, 20, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE)

	qBg := ColInputFill
	if l.pressHit == hitQuit {
		qBg = ColBlueSoft
	} else if l.hoverHit == hitQuit {
		qBg = ColGrayHover
	}
	cv.FillRoundRect(l.sf(482), l.sf(545), l.sf(82), l.sf(24), l.sf(12), qBg)
	qFg := ColTextSecond
	if l.hoverHit == hitQuit || l.pressHit == hitQuit {
		qFg = ColBlue
	}
	l.drawText("隐藏到托盘", l.fCaption, qFg, 482, 545, 82, 24, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)

	// Show up to the latest 3 activity log lines cleanly.
	start := max(0, len(logs)-3)
	for i, line := range logs[start:] {
		col := ColTextSecond
		if start+i == len(logs)-1 {
			col = ColTextPrimary
		}
		l.drawText(line, l.fCaption, col, 38, 573+i*20, 524, 19, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE|win.DT_END_ELLIPSIS)
	}

	l.surf.BlitTo(hdc)
}

func (l *launcher) drawInputBox(cv *Canvas, x, y, w, h float64, focused bool, sc float64) {
	if focused {
		// SwiftUI soft blue focus ring
		cv.FillRoundRect(l.sf(x-2.5), l.sf(y-2.5), l.sf(w+5), l.sf(h+5), l.sf(11), HexA(0x007AFF, 45))
		cv.FillRoundRect(l.sf(x), l.sf(y), l.sf(w), l.sf(h), l.sf(8.5), ColCard)
		cv.StrokeRoundRect(l.sf(x), l.sf(y), l.sf(w), l.sf(h), l.sf(8.5), max(1.2, 1.4*sc), ColBlue)
	} else {
		cv.FillRoundRect(l.sf(x), l.sf(y), l.sf(w), l.sf(h), l.sf(8.5), ColInputFill)
		cv.StrokeRoundRect(l.sf(x), l.sf(y), l.sf(w), l.sf(h), l.sf(8.5), max(1.0, 0.9*sc), ColInputBorder)
	}
}

func (l *launcher) drawText(s string, font uintptr, c Color, x, y, w, h int, flags uint32) {
	l.surf.DrawText(s, font, c.R, c.G, c.B, l.s(x), l.s(y), l.s(w), l.s(h), flags)
}

func shortenPath(p string, maxRunes int) string {
	r := []rune(p)
	if len(r) <= maxRunes {
		return p
	}
	base := filepath.Base(p)
	br := []rune(base)
	if len(br)+6 >= maxRunes {
		return "…\\" + base
	}
	head := maxRunes - len(br) - 2
	return string(r[:head]) + "…\\" + base
}

// ---- Window Procedure & Events ----

func (l *launcher) wndProc(hwnd uintptr, msg uint32, w, lp uintptr) (uintptr, bool) {
	if l.wmTaskbar != 0 && msg == l.wmTaskbar {
		l.tray.ForceReAdd(l.trayTip())
		return 0, true
	}
	switch msg {
	case win.WM_ERASEBKGND:
		return 1, true
	case win.WM_PAINT:
		l.paint(hwnd)
		return 0, true
	case win.WM_CTLCOLOREDIT, win.WM_CTLCOLORSTATIC:
		if lp == l.focused {
			win.SetEditColors(w, ColTextPrimary.R, ColTextPrimary.G, ColTextPrimary.B, ColCard.R, ColCard.G, ColCard.B)
			return l.brEditFoc, true
		}
		win.SetEditColors(w, ColTextPrimary.R, ColTextPrimary.G, ColTextPrimary.B, ColInputFill.R, ColInputFill.G, ColInputFill.B)
		return l.brEditIdle, true
	case win.WM_SETCURSOR:
		if win.LoWord(lp) == win.HTCLIENT && l.hoverHit != hitNone {
			win.SetCursor(win.LoadCursor(win.IDC_HAND))
			return 1, true
		}
	case win.WM_MOUSEMOVE:
		if !l.tracking {
			win.TrackMouseLeave(hwnd)
			l.tracking = true
		}
		h := l.hitTest(win.GetXLParam(lp), win.GetYLParam(lp))
		if h != l.hoverHit {
			l.hoverHit = h
			if h != hitNone {
				win.SetCursor(win.LoadCursor(win.IDC_HAND))
			}
			l.redraw()
		}
		return 0, true
	case win.WM_MOUSELEAVE:
		l.tracking = false
		if l.hoverHit != hitNone || l.pressHit != hitNone {
			l.hoverHit, l.pressHit = hitNone, hitNone
			l.redraw()
		}
		return 0, true
	case win.WM_LBUTTONDOWN, win.WM_LBUTTONDBLCLK:
		// Clicking canvas clears edit focus cleanly.
		win.SetForegroundWindow(hwnd)
		h := l.hitTest(win.GetXLParam(lp), win.GetYLParam(lp))
		l.pressHit = h
		l.redraw()
		return 0, true
	case win.WM_LBUTTONUP:
		h := l.hitTest(win.GetXLParam(lp), win.GetYLParam(lp))
		pressed := l.pressHit
		l.pressHit = hitNone
		l.redraw()
		if h != hitNone && h == pressed {
			l.activateHit(h)
		}
		return 0, true
	case win.WM_RBUTTONUP:
		h := l.hitTest(win.GetXLParam(lp), win.GetYLParam(lp))
		if h >= hitHostRowBase {
			l.showPeerContextMenu(h - hitHostRowBase)
		}
		return 0, true
	case win.WM_MOUSEWHEEL:
		delta := int(int16(win.HiWord(w)))
		l.mu.Lock()
		n := len(l.peers)
		l.mu.Unlock()
		if n > 3 {
			if delta < 0 && l.scrollOff < n-3 {
				l.scrollOff++
				l.redraw()
			} else if delta > 0 && l.scrollOff > 0 {
				l.scrollOff--
				l.redraw()
			}
		}
		return 0, true
	case win.WM_COMMAND:
		id, code := int(win.LoWord(w)), int(win.HiWord(w))
		if code == enSetFocus {
			l.focused = lp
			l.redraw()
		} else if code == enKillFocus && l.focused == lp {
			l.focused = 0
			if lp == l.edPw {
				l.syncPasswordInput()
			}
			l.redraw()
		} else if code == enChange && lp == l.edPw {
			pw := strings.TrimSpace(win.GetWindowText(l.edPw))
			if len(pw) >= 4 && pw != l.cfg.Password {
				l.cfg.Password = pw
				l.cfg.Save()
				if l.srv != nil {
					l.srv.SetPassword(pw)
				}
			}
		} else if code == enChange && lp == l.edAddr && !l.suppressEditChange {
			l.applySavedPasswordForAddr(win.GetWindowText(l.edAddr), "")
		} else if code == enChange && lp == l.edConnPw && !l.suppressEditChange {
			l.autoPwForAddr = ""
		} else if id == idOK {
			f := win.GetFocus()
			if f == l.edAddr || f == l.edConnPw {
				l.connect(win.GetWindowText(l.edAddr), win.GetWindowText(l.edConnPw))
			}
		}
		return 0, true
	case win.WM_TIMER:
		if w == timerDaemonSync {
			if l.syncDaemonState() {
				l.tray.UpdateTip(l.trayTip())
				l.redraw()
			}
		}
		return 0, true
	case wmTrayRestore:
		l.restoreFromTray()
		return 0, true
	case wmTrayIcon:
		ev := uint32(lp & 0xFFFF)
		switch ev {
		case win.WM_LBUTTONUP, win.WM_LBUTTONDBLCLK:
			l.restoreFromTray()
		case win.WM_RBUTTONUP, 0x007B /*WM_CONTEXTMENU*/ :
			l.showTrayPopup()
		}
		return 0, true
	case wmLog, wmHostState, wmHosts:
		l.tray.UpdateTip(l.trayTip())
		l.redraw()
		return 0, true
	case wmConnected:
		l.finishConnect()
		l.redraw()
		return 0, true
	case wmPeerExited:
		l.mu.Lock()
		label := l.exitedPeerLabel
		l.exitedPeerLabel = ""
		l.mu.Unlock()
		l.redraw()
		if label != "" {
			parent := l.hwnd
			if l.inTray {
				parent = 0
			}
			win.MessageBox(parent, fmt.Sprintf("设备「%s」已退出远程。", label), AppName+" — 该设备已退出远程", win.MB_ICONINFO|win.MB_TOPMOST|win.MB_SETFOREGROUND)
		}
		return 0, true
	case wmUpdateReady:
		l.handleUpdateReady()
		return 0, true
	case win.WM_EXITSIZEMOVE:
		l.saveLauncherBounds()
		return 0, true
	case win.WM_CLOSE:
		l.saveLauncherBounds()
		// Closing the window hides LanDesk to the system tray (status bar) instead
		// of terminating it, matching NetEase UU Remote / modern background utilities.
		l.hideToTray()
		return 0, true
	case win.WM_DESTROY:
		l.saveLauncherBounds()
		win.KillTimer(hwnd, timerDaemonSync)
		l.tray.Close()
		l.surf.Close()
		win.PostQuitMessage(0)
		return 0, true
	}
	return 0, false
}

func (l *launcher) saveLauncherBounds() {
	if l.hwnd == 0 || win.IsIconic(l.hwnd) {
		return
	}
	wp := win.GetWindowPlacement(l.hwnd)
	rc := wp.RcNormalPosition
	w, h := int(rc.Right-rc.Left), int(rc.Bottom-rc.Top)
	if w < 200 || h < 200 {
		return
	}
	b := config.WindowBounds{X: int(rc.Left), Y: int(rc.Top), W: w, H: h, Valid: true}
	if !l.cfg.LauncherWin.Valid || l.cfg.LauncherWin.X != b.X || l.cfg.LauncherWin.Y != b.Y {
		l.cfg.LauncherWin = b
		_ = l.cfg.Save()
	}
}

func (l *launcher) isHostActive() bool {
	return l.daemonActive || l.srv != nil
}

func (l *launcher) activePortNum() int {
	if l.daemonActive && l.daemonPort > 0 {
		return l.daemonPort
	}
	if l.srv != nil && l.activePort > 0 {
		return l.activePort
	}
	if l.cfg.Port > 0 {
		return l.cfg.Port
	}
	return config.DefaultPort
}

func (l *launcher) trayTip() string {
	if !l.isHostActive() {
		return "WhiteDesk — 被控未开启（点击打开主界面）"
	}
	l.mu.Lock()
	n := l.clients
	ctrls := append([]string(nil), l.controllers...)
	l.mu.Unlock()
	if l.daemonClients > n {
		n = l.daemonClients
	}
	if len(l.daemonCtrls) > 0 {
		ctrls = l.daemonCtrls
	}
	if n > 0 {
		if len(ctrls) > 0 {
			return fmt.Sprintf("WhiteDesk — 正被「%s」控制", strings.Join(ctrls, "、"))
		}
		return fmt.Sprintf("WhiteDesk — 正在被远程控制 (%d) · %s", n, primaryIP())
	}
	return fmt.Sprintf("WhiteDesk — 常驻待命中 (%s:%d)", primaryIP(), l.activePortNum())
}

func (l *launcher) hideToTray() {
	l.inTray = true
	win.ShowWindow(l.hwnd, win.SW_HIDE)
	l.tray.UpdateTip(l.trayTip())
	if !l.shownTrayTip {
		l.shownTrayTip = true
		l.tray.ShowBalloon(AppName, "已最小化到右下角状态栏托盘。单击托盘图标可重新打开界面，右键可彻底退出。")
	}
}

func (l *launcher) restoreFromTray() {
	l.inTray = false
	if win.IsIconic(l.hwnd) {
		win.ShowWindow(l.hwnd, win.SW_RESTORE)
	} else {
		win.ShowWindow(l.hwnd, win.SW_SHOWNORMAL)
	}
	win.SetForegroundWindow(l.hwnd)
	l.redraw()
}

func (l *launcher) showTrayPopup() {
	const (
		cmdShow           = 1
		cmdToggleH        = 2
		cmdToggleA        = 3
		cmdQuitUI         = 4
		cmdQuitAll        = 5
		cmdCheckUpdate    = 6
		cmdToggleAutoUpd  = 7
		cmdToggleSuppress = 8
	)
	hostOn := l.isHostActive()
	items := []win.TrayMenuItem{
		{ID: cmdShow, Text: "打开 WhiteDesk 主界面"},
		{Separator: true},
		{ID: cmdToggleH, Text: "允许远程控制本机", Checked: hostOn},
		{ID: cmdToggleA, Text: "开机自动启动（系统级守护）", Checked: l.autoOn},
		{Separator: true},
		{ID: cmdCheckUpdate, Text: "检查更新…"},
		{ID: cmdToggleAutoUpd, Text: "启动时自动检查更新", Checked: l.cfg.AutoCheckUpdateEnabled()},
		{ID: cmdToggleSuppress, Text: "不提示更新", Checked: l.cfg.SuppressUpdatePrompt},
		{Separator: true},
	}
	if l.daemonActive {
		items = append(items,
			win.TrayMenuItem{ID: cmdQuitUI, Text: "仅退出界面（保持后台被控在线）"},
			win.TrayMenuItem{ID: cmdQuitAll, Text: "停止后台服务并彻底退出"},
		)
	} else {
		items = append(items, win.TrayMenuItem{ID: cmdQuitAll, Text: "彻底退出 WhiteDesk"})
	}

	switch win.ShowTrayMenu(l.hwnd, items) {
	case cmdShow:
		l.restoreFromTray()
	case cmdToggleH:
		if hostOn {
			l.disableAllHost()
		} else {
			l.ensureHostActive(true)
		}
	case cmdToggleA:
		l.toggleAutostart()
	case cmdCheckUpdate:
		l.checkForUpdates(true)
	case cmdToggleAutoUpd:
		next := !l.cfg.AutoCheckUpdateEnabled()
		l.cfg.SetAutoCheckUpdate(next)
		_ = l.cfg.Save()
		if next {
			l.log("已开启启动时自动检查更新")
		} else {
			l.log("已关闭启动时自动检查更新")
		}
	case cmdToggleSuppress:
		l.cfg.SuppressUpdatePrompt = !l.cfg.SuppressUpdatePrompt
		_ = l.cfg.Save()
		if l.cfg.SuppressUpdatePrompt {
			l.log("已开启“不提示更新”（仍可点击检查更新手动查看）")
		} else {
			l.log("已恢复新版本更新弹窗提示")
		}
	case cmdQuitUI:
		l.quit(false)
	case cmdQuitAll:
		l.quit(true)
	}
}

func (l *launcher) syncPasswordInput() {
	pw := strings.TrimSpace(win.GetWindowText(l.edPw))
	if len(pw) >= 4 && pw != l.cfg.Password {
		l.cfg.Password = pw
		l.cfg.Save()
		if l.srv != nil {
			l.srv.SetPassword(pw)
		}
		l.log("访问密码已保存并实时生效")
	}
}

func (l *launcher) syncDaemonState() bool {
	svcInst, svcRun := win.QueryServiceState()
	st, stateOK := config.ReadDaemonState()

	active := stateOK || (svcRun && l.cfg.HostEnabled)
	sysPriv := (stateOK && st.System) || svcInst
	nCli := 0
	dPort := 0
	var dCtrls []string
	if stateOK {
		nCli = st.Clients
		dPort = st.Port
		dCtrls = st.Controllers
	}

	// If the background SYSTEM daemon took over the host port, release any duplicate local listener.
	if active && l.srv != nil {
		l.stopLocalHostQuiet()
	}

	ctrlsChanged := len(dCtrls) != len(l.daemonCtrls)
	if !ctrlsChanged {
		for i := range dCtrls {
			if dCtrls[i] != l.daemonCtrls[i] {
				ctrlsChanged = true
				break
			}
		}
	}
	changed := active != l.daemonActive || sysPriv != l.daemonSystem || nCli != l.daemonClients || dPort != l.daemonPort || ctrlsChanged
	l.daemonActive = active
	l.daemonSystem = sysPriv
	l.daemonClients = nCli
	l.daemonPort = dPort
	l.daemonCtrls = dCtrls

	if auto := autostartEnabled(); auto != l.autoOn {
		l.autoOn = auto
		changed = true
	}

	if stateOK && len(st.Logs) > 0 {
		latest := st.Logs[len(st.Logs)-1]
		if latest != l.lastDaemonLog {
			l.lastDaemonLog = latest
			l.mu.Lock()
			l.logs = append(l.logs, latest)
			if len(l.logs) > 50 {
				l.logs = l.logs[len(l.logs)-50:]
			}
			l.mu.Unlock()
			changed = true
		}
	}
	return changed
}

func (l *launcher) activateHit(h int) {
	switch {
	case h == hitHostToggle:
		if !l.isHostActive() {
			l.ensureHostActive(true)
		} else {
			l.disableAllHost()
		}
	case h == hitCopyIP:
		addr := fmt.Sprintf("%s:%d", primaryIP(), l.activePortNum())
		if win.CopyTextToClipboard(l.hwnd, addr) {
			l.log("已复制本机地址 %s 到剪贴板", addr)
		}
	case h == hitRandomPw:
		pw := config.RandomPassword()
		win.SetWindowText(l.edPw, pw)
		l.cfg.Password = pw
		l.cfg.Save()
		if l.srv != nil {
			l.srv.SetPassword(pw)
		}
		l.log("已生成新随机访问密码并实时同步")
	case h == hitAutostart:
		l.toggleAutostart()
	case h == hitElevate:
		l.upgradeToSystemDaemon()
	case h == hitOpenInbox:
		os.MkdirAll(l.cfg.InboxDir, 0o755)
		win.ShellExecute(l.hwnd, "open", l.cfg.InboxDir, "", win.SW_SHOWNORMAL)
	case h == hitConnect:
		l.connect(win.GetWindowText(l.edAddr), win.GetWindowText(l.edConnPw))
	case h == hitQuit:
		l.hideToTray()
	case h == hitRenameSelf:
		l.promptRenameSelf()
	case h == hitCheckUpdate:
		l.checkForUpdates(true)
	case h >= hitHostRowBase:
		idx := h - hitHostRowBase
		l.mu.Lock()
		var picked *PeerRow
		if idx >= 0 && idx < len(l.peers) {
			cp := l.peers[idx]
			picked = &cp
		}
		l.mu.Unlock()
		if picked != nil {
			now := time.Now()
			dbl := idx == l.lastClickIdx && now.Sub(l.lastClick) < 450*time.Millisecond
			l.lastClick, l.lastClickIdx = now, idx
			l.selectedIdx = idx
			l.suppressEditChange = true
			win.SetWindowText(l.edAddr, picked.Addr)
			l.suppressEditChange = false
			l.applySavedPasswordForPeer(picked.DeviceID, picked.Addr, picked.RawName)
			l.redraw()
			if dbl {
				l.connect(picked.Addr, win.GetWindowText(l.edConnPw))
			}
		}
	}
}

func (l *launcher) promptRenameSelf() {
	cur := l.cfg.EffectiveDeviceName(hostname())
	val, ok := win.PromptText(l.hwnd, "设置本机设备名称", "输入本机在局域网列表与被控端显示的名称（留空恢复系统主机名）：", cur)
	if !ok {
		return
	}
	l.cfg.DeviceName = strings.TrimSpace(val)
	l.cfg.Save()
	eff := l.cfg.EffectiveDeviceName(hostname())
	if l.srv != nil {
		l.srv.SetName(eff)
		l.restartLocalDiscovery()
	}
	l.log("本机显示名称已更新为「%s」", eff)
	l.redraw()
}

func (l *launcher) startAutoUpdateCheck() {
	time.Sleep(2500 * time.Millisecond)
	if !l.cfg.AutoCheckUpdateEnabled() || l.cfg.SuppressUpdatePrompt {
		return
	}
	l.checkForUpdates(false)
}

func (l *launcher) checkForUpdates(manual bool) {
	l.mu.Lock()
	if l.checkingUpdate || l.updating {
		l.mu.Unlock()
		return
	}
	l.checkingUpdate = true
	l.mu.Unlock()
	win.PostMessage(l.hwnd, wmHosts, 0, 0)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		info, hasUpdate, err := updater.CheckLatest(ctx, config.AppVersion)
		cancel()

		l.mu.Lock()
		l.checkingUpdate = false
		if err == nil && info != nil {
			if hasUpdate {
				l.availUpdate = info
			} else {
				l.availUpdate = nil
			}
		}
		l.pendUpdateInfo = info
		l.pendUpdateHas = hasUpdate
		l.pendUpdateErr = err
		l.pendUpdateManual = manual
		l.mu.Unlock()
		win.PostMessage(l.hwnd, wmUpdateReady, 0, 0)
	}()
}

func (l *launcher) handleUpdateReady() {
	l.mu.Lock()
	info := l.pendUpdateInfo
	hasUpdate := l.pendUpdateHas
	err := l.pendUpdateErr
	manual := l.pendUpdateManual
	busy := l.updateDialogOpen
	l.pendUpdateInfo = nil
	l.pendUpdateErr = nil
	l.mu.Unlock()

	l.redraw()

	parent := l.hwnd
	if l.inTray {
		parent = 0
	}

	if err != nil {
		if manual {
			l.log("检查更新失败：%v", err)
			win.MessageBox(parent, "无法连接到 GitHub 获取最新版本信息："+err.Error()+"\n\n请检查网络或代理设置后重试。", AppName+" — 检查更新失败", win.MB_ICONERROR)
		}
		return
	}
	if info == nil {
		return
	}
	if !hasUpdate {
		if !manual || busy {
			return
		}
		l.log("当前已是最新版本 v%s", config.AppVersion)
		l.showUpdateDialog(parent, info, false)
		return
	}

	l.log("发现新版本 v%s（当前 v%s）", info.Version, config.AppVersion)
	if (!manual && l.cfg.SuppressUpdatePrompt) || busy {
		return
	}
	l.showUpdateDialog(parent, info, true)
}

func (l *launcher) showUpdateDialog(parent uintptr, info *updater.ReleaseInfo, hasUpdate bool) {
	l.updateDialogOpen = true
	defer func() { l.updateDialogOpen = false }()

	prevAuto := l.cfg.AutoCheckUpdateEnabled()
	prevSupp := l.cfg.SuppressUpdatePrompt

	opts := win.UpdateDialogOptions{
		Title:          AppName + " — 检查更新",
		Heading:        "当前已是最新版本",
		Subtitle:       fmt.Sprintf("当前版本：v%s（GitHub 最新：%s）", config.AppVersion, info.TagName),
		Notes:          info.Notes,
		SecondaryBtn:   "关闭",
		AutoCheck:      prevAuto,
		SuppressPrompt: prevSupp,
	}
	if hasUpdate {
		opts.Heading = fmt.Sprintf("发现新版本 v%s", info.Version)
		pub := ""
		if info.PublishedAt != "" {
			pub = " · 发布于 " + info.PublishedAt
		}
		opts.Subtitle = fmt.Sprintf("当前版本 v%s  →  最新版本 v%s%s", config.AppVersion, info.Version, pub)
		opts.PrimaryBtn = "立即更新"
		opts.SecondaryBtn = "稍后再说"
	}

	res := win.ShowUpdateDialog(parent, opts)
	if res.AutoCheck != prevAuto || res.SuppressPrompt != prevSupp {
		l.cfg.SetAutoCheckUpdate(res.AutoCheck)
		l.cfg.SuppressUpdatePrompt = res.SuppressPrompt
		_ = l.cfg.Save()
		l.log("已更新检查设置：启动自动检查=%v，不提示更新=%v", res.AutoCheck, res.SuppressPrompt)
	}
	if res.PrimaryClicked {
		l.performInAppUpdate(parent, info)
	}
}

func (l *launcher) openReleasePageFallback(parent uintptr, info *updater.ReleaseInfo) {
	target := updater.ReleasesPageURL
	if info != nil && updater.SafeHTTPURL(info.ReleaseURL) {
		target = info.ReleaseURL
	}
	_ = win.ShellExecute(parent, "open", target, "", win.SW_SHOWNORMAL)
}

func (l *launcher) performInAppUpdate(parent uintptr, info *updater.ReleaseInfo) {
	l.mu.Lock()
	if l.updating {
		l.mu.Unlock()
		return
	}
	l.updating = true
	l.updatePct = -1
	l.mu.Unlock()
	l.redraw()

	l.log("正在应用内下载并安装 WhiteDesk v%s…", info.Version)
	var prep *updater.PreparedUpdate
	cancelled, err := win.RunWithProgress(parent, AppName+" — 正在更新 v"+info.Version, "正在准备下载更新包…", func(ctx context.Context, report func(msg string, pct int)) error {
		var pErr error
		prep, pErr = updater.Prepare(ctx, info, func(stage string, pct int) {
			l.mu.Lock()
			l.updatePct = pct
			l.mu.Unlock()
			report(stage, pct)
		})
		return pErr
	})

	if cancelled || errors.Is(err, context.Canceled) {
		if prep != nil {
			prep.Cleanup()
		}
		l.mu.Lock()
		l.updating = false
		l.updatePct = 0
		l.mu.Unlock()
		l.redraw()
		l.log("已取消更新")
		return
	}
	if err != nil {
		if prep != nil {
			prep.Cleanup()
		}
		l.mu.Lock()
		l.updating = false
		l.updatePct = 0
		l.mu.Unlock()
		l.redraw()
		l.log("自动更新失败：%v", err)
		if win.MessageBox(parent, fmt.Sprintf("应用内更新失败：%v\n\n是否改用浏览器前往 GitHub 下载页手动下载？", err), AppName+" — 自动更新失败", win.MB_YESNO|win.MB_ICONERROR) == win.IDYES {
			l.openReleasePageFallback(parent, info)
		}
		return
	}

	var extraArgs []string
	if svcInst, _ := win.QueryServiceState(); svcInst || l.daemonActive {
		extraArgs = append(extraArgs, "--post-update")
	}
	if err := prep.ApplyAndRelaunch(extraArgs); err != nil {
		prep.Cleanup()
		l.mu.Lock()
		l.updating = false
		l.updatePct = 0
		l.mu.Unlock()
		l.redraw()
		l.log("安装更新失败：%v", err)
		if win.MessageBox(parent, fmt.Sprintf("替换程序时出错：%v\n\n是否改用浏览器前往 GitHub 下载页？", err), AppName+" — 安装更新失败", win.MB_YESNO|win.MB_ICONERROR) == win.IDYES {
			l.openReleasePageFallback(parent, info)
		}
		return
	}

	l.log("✓ 已更新到 v%s，正在自动重启…", info.Version)
	l.quit(false)
}

func (l *launcher) showPeerContextMenu(idx int) {
	l.mu.Lock()
	if idx < 0 || idx >= len(l.peers) {
		l.mu.Unlock()
		return
	}
	p := l.peers[idx]
	l.mu.Unlock()

	l.selectedIdx = idx
	l.suppressEditChange = true
	win.SetWindowText(l.edAddr, p.Addr)
	l.suppressEditChange = false
	l.applySavedPasswordForPeer(p.DeviceID, p.Addr, p.RawName)
	l.redraw()

	const (
		cmdConnect    = 1
		cmdDisconnect = 2
		cmdRemark     = 3
		cmdReboot     = 4
		cmdShutdown   = 5
		cmdForgetPw   = 6
		cmdRemove     = 7
	)
	items := []win.TrayMenuItem{
		{ID: cmdConnect, Text: "连接远程桌面"},
		{ID: cmdDisconnect, Text: "断开当前远控", Disabled: !p.Controlling},
		{ID: cmdRemark, Text: "修改设备备注名…"},
		{Separator: true},
		{ID: cmdReboot, Text: "远程重启该电脑…"},
		{ID: cmdShutdown, Text: "远程关机该电脑…"},
		{Separator: true},
		{ID: cmdForgetPw, Text: "忘记已保存的密码", Disabled: !p.HasPassword},
		{ID: cmdRemove, Text: "从列表中移除离线记录", Disabled: p.Online},
	}
	switch win.ShowTrayMenu(l.hwnd, items) {
	case cmdConnect:
		l.connect(p.Addr, win.GetWindowText(l.edConnPw))
	case cmdDisconnect:
		if disconnectViewerByAddr(p.Addr) {
			l.log("已断开与「%s」的远程控制连接", p.Title)
			l.rebuildPeerRows()
			l.redraw()
		}
	case cmdRemark:
		val, ok := win.PromptText(l.hwnd, "修改设备备注名", fmt.Sprintf("为「%s (%s)」设置备注名称（留空恢复原名）：", p.RawName, p.Addr), p.Remark)
		if ok {
			l.cfg.SetPeerRemark(p.DeviceID, p.Addr, p.RawName, val)
			l.cfg.Save()
			l.rebuildPeerRows()
			refreshViewerTitles()
			l.redraw()
		}
	case cmdReboot:
		l.confirmAndSendPower(p, "reboot", "重启")
	case cmdShutdown:
		l.confirmAndSendPower(p, "shutdown", "关机")
	case cmdForgetPw:
		l.cfg.ForgetPeerPassword(p.DeviceID, p.Addr, p.RawName)
		l.cfg.Save()
		l.suppressEditChange = true
		win.SetWindowText(l.edConnPw, "")
		l.suppressEditChange = false
		l.autoPwForAddr = ""
		l.rebuildPeerRows()
		l.log("已忘记「%s」的保存密码", p.Title)
		l.redraw()
	case cmdRemove:
		l.cfg.RemovePeer(p.DeviceID, p.Addr, p.RawName)
		l.cfg.Save()
		l.rebuildPeerRows()
		l.redraw()
	}
}

func (l *launcher) confirmAndSendPower(p PeerRow, action, actLabel string) {
	pw, ok := l.cfg.LookupPasswordWithID(p.DeviceID, p.Addr, p.RawName)
	if !ok || pw == "" {
		pw = strings.TrimSpace(win.GetWindowText(l.edConnPw))
	}
	if pw == "" {
		entered, ok := win.PromptText(l.hwnd, "输入访问密码", fmt.Sprintf("请输入「%s」的远程访问密码以执行%s：", p.Title, actLabel), "")
		if !ok || strings.TrimSpace(entered) == "" {
			return
		}
		pw = strings.TrimSpace(entered)
	}
	warn := fmt.Sprintf("确定要远程%s「%s (%s)」吗？", actLabel, p.Title, p.Addr)
	if action == "shutdown" {
		warn += "\n\n注意：关机后无法直接远程开机（除非已配置主板网络唤醒）。"
	}
	if win.MessageBox(l.hwnd, warn, AppName+" — 远程"+actLabel, win.MB_YESNO|win.MB_ICONWARNING) != win.IDYES {
		return
	}
	selfName := l.cfg.EffectiveDeviceName(hostname())
	go func() {
		if err := viewer.SendPowerCommand(p.Addr, pw, action, selfName); err != nil {
			l.log("向「%s」发送远程%s失败: %v", p.Title, actLabel, err)
			return
		}
		l.log("✓ 已向「%s」发送远程%s指令", p.Title, actLabel)
	}()
}

func (l *launcher) toggleAutostart() {
	next := !l.autoOn
	if err := setAutostart(l.hwnd, l.cfg, next); err != nil {
		win.MessageBox(l.hwnd, "设置开机启动失败："+err.Error(), AppName, win.MB_ICONERROR)
		return
	}
	l.syncDaemonState()
	l.autoOn = autostartEnabled()
	if next {
		l.log("已开启开机自启系统守护 — 电脑通电开机即自动亮起待命")
	} else {
		l.log("已关闭开机自动启动")
	}
	l.tray.UpdateTip(l.trayTip())
	l.redraw()
}

func (l *launcher) upgradeToSystemDaemon() {
	l.syncPasswordInput()
	l.cfg.HostEnabled = true
	l.cfg.Save()
	l.stopLocalHostQuiet()
	if win.IsAdmin() {
		if err := installSystemServiceAndAutostart(l.cfg); err != nil {
			win.MessageBox(l.hwnd, "安装系统级服务失败："+err.Error(), AppName, win.MB_ICONERROR)
			return
		}
	} else {
		if err := runElevatedSelf(l.hwnd, "--install-service"); err != nil {
			return
		}
		for i := 0; i < 35; i++ {
			time.Sleep(150 * time.Millisecond)
			if l.syncDaemonState(); l.daemonActive || l.daemonSystem {
				break
			}
		}
	}
	l.syncDaemonState()
	l.log("已启用 SYSTEM 系统级守护权限 — 支持锁屏、UAC 及系统更新重连")
	l.tray.UpdateTip(l.trayTip())
	l.redraw()
}

func (l *launcher) ensureHostActive(interactive bool) {
	pw := strings.TrimSpace(win.GetWindowText(l.edPw))
	if len(pw) < 4 {
		if interactive {
			win.MessageBox(l.hwnd, "访问密码至少需要 4 个字符。", AppName, win.MB_ICONWARNING)
		}
		return
	}
	if pw != l.cfg.Password {
		l.cfg.Password = pw
	}
	l.cfg.HostEnabled = true
	l.cfg.Save()

	l.syncDaemonState()
	if l.daemonActive {
		l.redraw()
		return
	}

	svcInst, svcRun := win.QueryServiceState()
	if svcInst {
		if !svcRun {
			if win.IsAdmin() {
				_ = installSystemServiceAndAutostart(l.cfg)
			} else {
				_ = runElevatedSelf(l.hwnd, "--install-service")
			}
		}
		for i := 0; i < 20; i++ {
			time.Sleep(150 * time.Millisecond)
			if l.syncDaemonState(); l.daemonActive {
				l.redraw()
				return
			}
		}
	}

	if win.IsAdmin() {
		if err := installSystemServiceAndAutostart(l.cfg); err == nil {
			for i := 0; i < 20; i++ {
				time.Sleep(150 * time.Millisecond)
				if l.syncDaemonState(); l.daemonActive {
					l.redraw()
					return
				}
			}
		}
	} else if interactive {
		r := win.MessageBox(l.hwnd,
			"是否开启【SYSTEM 系统级常驻服务】？（强烈推荐，仅需授权一次）\n\n"+
				"• 电脑开机/重启后无需登录即可自动亮屏连接\n"+
				"• Windows 系统更新期间不断开、重启后自动恢复\n"+
				"• 拥有最高控制权限（支持任务管理器、UAC 弹窗、锁屏密码输入）",
			AppName+" — 开启系统级常驻守护", win.MB_YESNO|win.MB_ICONINFO)
		if r == win.IDYES {
			if runElevatedSelf(l.hwnd, "--install-service") == nil {
				for i := 0; i < 35; i++ {
					time.Sleep(150 * time.Millisecond)
					if l.syncDaemonState(); l.daemonActive {
						l.log("系统级守护服务已启动 — 本机 IP %s", primaryIP())
						l.tray.UpdateTip(l.trayTip())
						l.redraw()
						return
					}
				}
			}
		}
	}

	l.startHost()
}

func (l *launcher) disableAllHost() {
	l.cfg.HostEnabled = false
	l.cfg.Save()
	l.stopHost()
	for i := 0; i < 15; i++ {
		if _, ok := config.ReadDaemonState(); !ok {
			break
		}
		time.Sleep(120 * time.Millisecond)
	}
	l.daemonActive = false
	l.daemonClients = 0
	l.log("被控服务已暂停")
	l.tray.UpdateTip(l.trayTip())
	l.redraw()
}

func (l *launcher) quit(stopDaemon bool) {
	if stopDaemon {
		l.cfg.HostEnabled = false
		l.cfg.Save()
		if inst, run := win.QueryServiceState(); inst && run {
			if win.IsAdmin() {
				_ = win.StopServiceOnly()
			} else {
				_ = runElevatedSelf(l.hwnd, "--stop-service")
			}
		}
	}
	l.stopLocalHostQuiet()
	for _, v := range viewers {
		v.userClosing = true
		v.sess.Close()
	}
	l.tray.Close()
	win.DestroyWindow(l.hwnd)
}

func (l *launcher) stopLocalHostQuiet() {
	if l.srv == nil {
		return
	}
	l.srv.Close()
	l.srv = nil
	if l.clip != nil {
		l.clip.Close()
		l.clip = nil
	}
	if l.cancelDisc != nil {
		l.cancelDisc()
		l.cancelDisc = nil
	}
	win.AllowSleep()
	l.mu.Lock()
	l.clients = 0
	l.controllers = nil
	l.mu.Unlock()
}

// ---- Host Service Lifecycle ----

func (l *launcher) startHost() {
	pw := strings.TrimSpace(win.GetWindowText(l.edPw))
	if len(pw) < 4 {
		win.MessageBox(l.hwnd, "访问密码至少需要 4 个字符。", AppName, win.MB_ICONWARNING)
		return
	}
	if pw != l.cfg.Password {
		l.cfg.Password = pw
		l.cfg.Save()
	}
	ensureFirewallRule()
	win.Logf = func(m string) { l.log("%s", m) }
	host.CleanTemp(config.TempDir())
	clip, err := win.NewClipboard()
	if err != nil {
		l.log("剪贴板同步不可用：%v", err)
	}
	var srv *host.Server
	var warnMu sync.Mutex
	var lastWarn time.Time
	inj := win.Injector{
		OnBlocked: func() {
			warnMu.Lock()
			if time.Since(lastWarn) < 4*time.Second {
				warnMu.Unlock()
				return
			}
			lastWarn = time.Now()
			warnMu.Unlock()
			if srv != nil {
				srv.NotifyNotice("⚠ 当前窗口（如任务管理器）需管理员权限：请在被控电脑点“提权为管理员运行”")
			}
		},
	}
	srv = &host.Server{
		Password:      pw,
		Name:          l.cfg.EffectiveDeviceName(hostname()),
		DeviceID:      l.cfg.DeviceID,
		InboxDir:      l.cfg.InboxDir,
		TempDir:       config.TempDir(),
		Elevated:      win.IsAdmin(),
		Screen:        win.Screen{},
		Input:         inj,
		DropResolver:  win.ResolveDropFolder,
		WakeDisplay:   win.WakeDisplay,
		SwitchDesktop: win.SwitchToInputDesktop,
		PowerAction:   win.SystemPowerAction,
		Logf:          l.log,
		OnClients: func(n int) {
			l.mu.Lock()
			l.clients = n
			l.mu.Unlock()
			win.KeepSystemAwake(n > 0)
			win.PostMessage(l.hwnd, wmHostState, 0, 0)
		},
		OnControllers: func(names []string) {
			l.mu.Lock()
			l.controllers = append([]string(nil), names...)
			l.mu.Unlock()
			win.PostMessage(l.hwnd, wmHostState, 0, 0)
		},
	}
	if clip != nil {
		srv.Clip = clip
	}
	boundPort, listenErr := srv.ListenAuto(l.cfg.Port)
	if listenErr != nil {
		if clip != nil {
			clip.Close()
		}
		win.MessageBox(l.hwnd, fmt.Sprintf("无法监听端口 %d 及备用端口：%v\n\n请检查防火墙或端口占用情况。", l.cfg.Port, listenErr), AppName, win.MB_ICONERROR)
		return
	}
	l.srv = srv
	l.activePort = boundPort
	if clip != nil {
		l.clip = clip
	}
	l.restartLocalDiscovery()
	win.KeepSystemAwake(false)
	if boundPort != l.cfg.Port {
		l.log("端口 %d 已被本机其他程序（如 Clash 等代理软件）占用，已自动切换至端口 %d", l.cfg.Port, boundPort)
	}
	l.log("被控服务已启动 — 本机地址 %s:%d", primaryIP(), boundPort)
	l.tray.UpdateTip(l.trayTip())
	l.redraw()
}

func (l *launcher) restartLocalDiscovery() {
	if l.cancelDisc != nil {
		l.cancelDisc()
		l.cancelDisc = nil
	}
	if l.srv == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.cancelDisc = cancel
	id := l.cfg.DeviceID
	nm := l.cfg.EffectiveDeviceName(hostname())
	port := l.activePortNum()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("discovery respond panic: %v\n%s", r, debug.Stack())
			}
		}()
		if err := discovery.RespondWithID(ctx, id, nm, port); err != nil {
			l.log("自动发现广播不可用（%v），可手动输入 IP 连接", err)
		}
	}()
}

func (l *launcher) stopHost() {
	if l.srv == nil {
		return
	}
	l.stopLocalHostQuiet()
	l.log("被控服务已停止")
	l.tray.UpdateTip(l.trayTip())
	l.redraw()
}

// ---- LAN Discovery ----

func (l *launcher) rebuildPeerRows() {
	rows := l.tracker.BuildRows(l.cfg, discovery.LocalIPv4(), activeViewerAddrs(), time.Now())
	l.mu.Lock()
	l.peers = rows
	if l.scrollOff > max(0, len(rows)-3) {
		l.scrollOff = max(0, len(rows)-3)
	}
	l.mu.Unlock()
}

func (l *launcher) applySavedPasswordForAddr(addr, name string) {
	l.applySavedPasswordForPeer("", addr, name)
}

func (l *launcher) applySavedPasswordForPeer(devID, addr, name string) {
	if pw, ok := l.cfg.LookupPasswordWithID(devID, addr, name); ok {
		l.suppressEditChange = true
		win.SetWindowText(l.edConnPw, pw)
		l.suppressEditChange = false
		l.autoPwForAddr = config.NormalizePeerAddr(addr)
	} else if l.autoPwForAddr != "" && !strings.EqualFold(config.NormalizePeerAddr(addr), l.autoPwForAddr) {
		l.suppressEditChange = true
		win.SetWindowText(l.edConnPw, "")
		l.suppressEditChange = false
		l.autoPwForAddr = ""
	}
}

func (l *launcher) discoveryLoop() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("discovery browse panic: %v\n%s", r, debug.Stack())
		}
	}()
	for {
		live, err := discovery.Browse(900 * time.Millisecond)
		now := time.Now()
		if err == nil {
			l.tracker.RecordBrowse(live, now)
		}
		rows := l.tracker.BuildRows(l.cfg, discovery.LocalIPv4(), activeViewerAddrs(), now)
		l.mu.Lock()
		changed := len(rows) != len(l.peers)
		if !changed {
			for i := range rows {
				if rows[i] != l.peers[i] {
					changed = true
					break
				}
			}
		}
		if changed {
			l.peers = rows
			if l.scrollOff > max(0, len(rows)-3) {
				l.scrollOff = max(0, len(rows)-3)
			}
		}
		l.mu.Unlock()
		if changed {
			win.PostMessage(l.hwnd, wmHosts, 0, 0)
		}
		time.Sleep(2500 * time.Millisecond)
	}
}

// ---- Remote Session Connection ----

func normalizeAddr(a string, port int) string {
	a = strings.TrimSpace(a)
	if a == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(a); err != nil {
		a = net.JoinHostPort(strings.Trim(a, "[]"), strconv.Itoa(port))
	}
	return a
}

func (l *launcher) connect(rawAddr, pw string) {
	trimmed := strings.TrimSpace(rawAddr)
	_, _, hadExplicitPort := net.SplitHostPort(trimmed)
	addr := normalizeAddr(trimmed, config.DefaultPort)
	if addr == "" {
		win.MessageBox(l.hwnd, "请输入对方电脑的 IP 地址，或在上方列表中选择设备。", AppName, win.MB_ICONINFO)
		return
	}
	if hadExplicitPort != nil {
		if ipOnly, _, err := net.SplitHostPort(addr); err == nil {
			l.mu.Lock()
			for _, p := range l.peers {
				if p.Online {
					if pip, _, err2 := net.SplitHostPort(p.Addr); err2 == nil && strings.EqualFold(pip, ipOnly) {
						addr = p.Addr
						break
					}
				}
			}
			l.mu.Unlock()
		}
	}
	if pw == "" {
		if saved, ok := l.cfg.LookupPassword(addr, ""); ok {
			pw = saved
			l.suppressEditChange = true
			win.SetWindowText(l.edConnPw, pw)
			l.suppressEditChange = false
			l.autoPwForAddr = addr
		}
	}
	if l.connecting {
		return
	}
	l.connecting = true
	host.CleanTemp(config.TempDir())
	l.redraw()

	v := newViewerWin(l.cfg, addr, pw)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("connect panic: %v\n%s", r, debug.Stack())
			}
		}()
		dialOpt := viewer.Options{
			Addr:       addr,
			Password:   pw,
			ClientName: l.cfg.EffectiveDeviceName(hostname()),
			ClientID:   l.cfg.DeviceID,
			Video:      proto.VideoSettings{Monitor: -1, Mode: l.cfg.Mode, FPS: l.cfg.FPS},
			TempDir:    config.TempDir(),
			AutoLimit:  int64(l.cfg.AutoFileLimitMB) << 20,
			Clip:       v.clip,
		}
		sess, err := viewer.Connect(dialOpt, v.callbacks())
		if err != nil && err != proto.ErrBadPassword && hadExplicitPort != nil {
			if hostIP, portStr, splitErr := net.SplitHostPort(addr); splitErr == nil && portStr == strconv.Itoa(config.DefaultPort) {
				alt := net.JoinHostPort(hostIP, "7892")
				dialOpt.Addr = alt
				if s2, e2 := viewer.ConnectQuick(dialOpt, v.callbacks(), 1800*time.Millisecond); e2 == nil && s2 != nil {
					addr = alt
					v.addr = alt
					sess, err = s2, nil
				} else if e2 == proto.ErrBadPassword {
					addr = alt
					err = e2
				}
			}
		}
		l.mu.Lock()
		l.pending, l.pendErr, l.pendAddr, l.pendPw, l.pendV = sess, err, addr, pw, v
		l.mu.Unlock()
		win.PostMessage(l.hwnd, wmConnected, 0, 0)
	}()
}

func (l *launcher) finishConnect() {
	l.mu.Lock()
	sess, err, addr, pw, v := l.pending, l.pendErr, l.pendAddr, l.pendPw, l.pendV
	l.pending, l.pendV = nil, nil
	l.mu.Unlock()
	l.connecting = false
	if err != nil {
		v.discard()
		msg := err.Error()
		if err == proto.ErrBadPassword {
			msg = "密码错误，请输入被控电脑上显示的访问密码。"
		} else {
			msg = fmt.Sprintf("无法连接到 %s：%v\n\n请确认：\n1. 对方电脑已打开“允许远程控制本机”开关\n2. 两台电脑在同一局域网且 IP 正确\n3. 对方 Windows 防火墙已放行 WhiteDesk", addr, msg)
		}
		win.MessageBox(l.hwnd, msg, AppName, win.MB_ICONERROR)
		return
	}
	l.cfg.RememberPeerWithID(sess.Host.DeviceID, addr, sess.Host.Name, pw)
	l.cfg.Save()
	l.autoPwForAddr = config.NormalizePeerAddr(addr)
	l.rebuildPeerRows()
	disp := sess.Host.Name
	if rem := l.cfg.LookupRemark(sess.Host.DeviceID, addr, sess.Host.Name); rem != "" {
		disp = rem
	}
	l.log("已连接到 %s (%s)", disp, addr)
	if !sess.Host.Elevated {
		l.log("提示：对方未开启管理员权限，将无法点击其任务管理器等提权窗口")
	}
	v.open(sess)
}
