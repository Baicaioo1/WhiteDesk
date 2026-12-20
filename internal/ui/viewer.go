//go:build windows

package ui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"landesk/internal/config"
	"landesk/internal/host"
	"landesk/internal/platform"
	"landesk/internal/proto"
	"landesk/internal/viewer"
	"landesk/internal/win"
)

const (
	wmVScreen      = win.WM_APP + 30
	wmVStatus      = win.WM_APP + 31
	wmVClosed      = win.WM_APP + 32
	wmVFull        = win.WM_APP + 33
	wmVCursor      = win.WM_APP + 34
	wmVPresent     = win.WM_APP + 35
	wmVReconnected = win.WM_APP + 36

	timerFPS     = 1
	timerQuality = 2

	// while frames keep arriving the picture is scaled with the fast
	// COLORONCOLOR mode; once idle it is repainted with smooth HALFTONE
	idleRepaint = 350 * time.Millisecond

	menuMonitor = 0x100 // + i*0x10
	menuMode    = 0x200 // + mode*0x10
	menuFPS30   = 0x300
	menuFPS60   = 0x310
	menuFPS120  = 0x320
	menuFull    = 0x400
	menuInbox   = 0x410
	menuSendCAD = 0x420
	menuMacCmd  = 0x430
	menuMaxWin  = 0x440
	menuPreset0 = 0x500 // + i*0x10
	maxMonitors = 8
)

var winPresetDefs = []struct {
	key   string
	label string
}{
	{config.PresetRemember, "记忆上次窗口"},
	{config.PresetFit, "自适应屏幕（92%）"},
	{config.PresetNative, "原始像素 1:1"},
	{config.Preset720p, "1280 × 720 (HD)"},
	{config.Preset900p, "1440 × 900"},
	{config.Preset1600, "1600 × 900"},
	{config.Preset1080p, "1920 × 1080 (FHD)"},
}

var (
	viewers            = map[uintptr]*viewerWin{}
	onViewersChanged   func()
	onRemotePeerExited func(devID, addr, label string)
)

func activeViewerAddrs() map[string]bool {
	out := make(map[string]bool, len(viewers))
	for _, v := range viewers {
		norm := strings.ToLower(config.NormalizePeerAddr(v.addr))
		if norm != "" {
			out[norm] = true
		}
	}
	return out
}

func disconnectViewerByAddr(addr string) bool {
	target := strings.ToLower(config.NormalizePeerAddr(addr))
	found := false
	for hwnd, v := range viewers {
		if strings.ToLower(config.NormalizePeerAddr(v.addr)) == target {
			v.userClosing = true
			if v.reconCancel != nil {
				v.reconCancel()
				v.reconCancel = nil
			}
			if v.sess != nil {
				v.sess.Close()
			}
			win.DestroyWindow(hwnd)
			found = true
		}
	}
	return found
}

func refreshViewerTitles() {
	for hwnd, v := range viewers {
		win.SetWindowText(hwnd, v.title())
	}
}

type keyInfo struct {
	vk   uint16
	scan uint16
	ext  bool
}

type viewerWin struct {
	cfg       *config.Config
	addr      string
	password  string
	hostName  string
	hostDevID string
	hostOS    string
	sess      *viewer.Session
	clip      *win.Clipboard
	hwnd      atomic.Uintptr

	userClosing  bool
	reconnecting bool
	reconCancel  context.CancelFunc
	nextSess     *viewer.Session

	mu       sync.Mutex
	status   string
	statusAt time.Time
	closeErr error
	frames   atomic.Int64
	fps      int64

	held           map[uint16]keyInfo
	swallow        map[uint16]bool
	buttons        [5]bool
	lastX          int
	lastY          int
	full           bool
	savedWP        win.WINDOWPLACEMENT
	savedStyle     uintptr
	sized          bool
	monCount       int
	dot            uintptr
	dpi            int
	barSurf        *win.MemSurface
	barHover       bool
	inTopBar       bool
	btnRect        win.RECT
	barFont        uintptr
	barFontBold    uintptr
	suppressBounds bool
	lastNormalW    int
	lastNormalH    int

	cursorID    atomic.Uint32
	lastFrame   atomic.Int64
	fastPainted bool
	d3d         *win.H264View
	usingH264   atomic.Bool
	d3dPaintSum float64
	d3dPaintN   int
	paintDur    time.Duration
	paintN      int
	paintMs     float64
	hostStats   proto.Stats
	decodeMs    float64
}

func newViewerWin(cfg *config.Config, addr, pw string) *viewerWin {
	v := &viewerWin{cfg: cfg, addr: addr, password: pw, held: map[uint16]keyInfo{}, swallow: map[uint16]bool{}, lastX: -1}
	v.cursorID.Store(uint32(proto.CursorArrow))
	if c, err := win.NewClipboard(); err == nil {
		v.clip = c
	} else {
		log.Printf("viewer NewClipboard failed: %v", err)
	}
	return v
}

// discard is used when the connection failed before a window was created.
func (v *viewerWin) discard() {
	if v.clip != nil {
		v.clip.Close()
	}
}

func (v *viewerWin) post(msg uint32) {
	if h := v.hwnd.Load(); h != 0 {
		win.PostMessage(h, msg, 0, 0)
	}
}

func (v *viewerWin) callbacks() viewer.Callbacks {
	return viewer.Callbacks{
		Screen: func(proto.ScreenInfo) { v.post(wmVScreen) },
		Frame: func(dirty []image.Rectangle) {
			v.usingH264.Store(false)
			if v.d3d != nil {
				v.d3d.SetVisible(false)
			}
			v.frames.Add(1)
			v.lastFrame.Store(time.Now().UnixNano())
			v.invalidate(dirty)
		},
		H264Presented: func(paintMs float64) {
			v.usingH264.Store(true)
			v.frames.Add(1)
			v.mu.Lock()
			v.d3dPaintSum += paintMs
			v.d3dPaintN++
			v.mu.Unlock()
		},
		Cursor: func(id byte) {
			v.cursorID.Store(uint32(id))
			v.post(wmVCursor)
		},
		Stats: func(st proto.Stats, decodeMs float64) {
			v.mu.Lock()
			v.hostStats, v.decodeMs = st, decodeMs
			v.mu.Unlock()
		},
		Status: func(s string) {
			v.mu.Lock()
			v.status, v.statusAt = s, time.Now()
			v.mu.Unlock()
			v.post(wmVStatus)
		},
		Closed: func(err error) {
			v.mu.Lock()
			v.closeErr = err
			v.mu.Unlock()
			v.post(wmVClosed)
		},
		ConfirmDownload: func(off proto.ClipFilesOffer) bool {
			names := strings.Join(off.Names, "、")
			if len([]rune(names)) > 120 {
				names = string([]rune(names)[:120]) + "…"
			}
			r := win.MessageBox(0, fmt.Sprintf("远程电脑上复制了 %d 个文件，共 %s：\n%s\n\n是否传输到本机（之后可在本机 Ctrl+V 粘贴）？", off.Count, host.HumanSize(off.Total), names),
				AppName+" - 文件较大", win.MB_YESNO|win.MB_ICONINFO|win.MB_TOPMOST|win.MB_SETFOREGROUND)
			return r == win.IDYES
		},
	}
}

func (v *viewerWin) open(sess *viewer.Session) {
	v.sess = sess
	v.hostName = sess.Host.Name
	v.hostDevID = sess.Host.DeviceID
	v.hostOS = sess.Host.OS
	style := uintptr(win.WS_OVERLAPPEDWINDOW | win.WS_CLIPCHILDREN)
	hwnd := create(v, win.WS_EX_ACCEPTFILES, classViewer, v.title(), style, -0x80000000, -0x80000000, 1280, 760)
	v.hwnd.Store(hwnd)
	v.dpi = win.DpiForWindow(hwnd)
	v.barFont = win.CreateUIFont("Microsoft YaHei UI", 9, false, v.dpi)
	v.barFontBold = win.CreateUIFont("Microsoft YaHei UI", 9, true, v.dpi)
	win.ApplyAppIcon(hwnd)
	win.StyleModernWindow(hwnd)
	viewers[hwnd] = v
	if onViewersChanged != nil {
		onViewersChanged()
	}
	installHook()
	win.DragAcceptFiles(hwnd, true)
	win.AllowDropFromNonElevated(hwnd)
	v.dot = createDotCursor()
	v.buildMenu()
	if d3d, err := win.NewH264View(hwnd); err == nil {
		v.d3d = d3d
		v.syncH264Bounds(hwnd)
		sess.SetH264Sink(d3d)
	} else {
		log.Printf("NewH264View failed: %v", err)
	}
	win.SetTimer(hwnd, timerFPS, 1000)
	win.SetTimer(hwnd, timerQuality, 120)
	v.applyWindowStartup()
	win.ShowWindow(hwnd, win.SW_SHOWNORMAL)
	if !v.full && config.NormalizeViewerPreset(v.cfg.ViewerPreset) == config.PresetRemember {
		if saved, ok := v.cfg.LookupViewerWindow(v.hostDevID, v.addr, v.hostName); ok && saved.Maximized {
			win.ShowWindow(hwnd, win.SW_MAXIMIZE)
		}
	}
	win.SetForegroundWindow(hwnd)
	v.post(wmVScreen)
}

func (v *viewerWin) peerLabel() string {
	hostName := v.hostName
	devID := v.hostDevID
	if v.sess != nil {
		if v.sess.Host.Name != "" {
			hostName = v.sess.Host.Name
		}
		if v.sess.Host.DeviceID != "" {
			devID = v.sess.Host.DeviceID
		}
	}
	if rem := v.cfg.LookupRemark(devID, v.addr, hostName); rem != "" {
		return rem
	}
	if hostName != "" {
		return hostName
	}
	return v.addr
}

func (v *viewerWin) title() string {
	name := v.addr
	hostName := v.hostName
	devID := v.hostDevID
	if v.sess != nil {
		hostName = v.sess.Host.Name
		devID = v.sess.Host.DeviceID
	}
	rem := v.cfg.LookupRemark(devID, v.addr, hostName)
	if rem != "" {
		name = fmt.Sprintf("%s (%s)", rem, v.addr)
	} else if hostName != "" {
		name = fmt.Sprintf("%s (%s)", hostName, v.addr)
	}
	t := fmt.Sprintf("%s — %s", name, AppName)
	if v.sess != nil {
		info := v.sess.Info()
		if info.W > 0 {
			t += fmt.Sprintf("  |  %d×%d  %d fps", info.W, info.H, v.fps)
		}
	}
	v.mu.Lock()
	st, at := v.status, v.statusAt
	hs, dec := v.hostStats, v.decodeMs
	v.mu.Unlock()
	if hs.Method != "" {
		t += fmt.Sprintf("  |  %s 采集%.1fms 编码%.1fms 解码%.1fms 绘制%.1fms  %.1f Mbps", hs.Method, hs.CapMs, hs.EncMs, dec, v.paintMs, float64(hs.Kbps)/1000)
	}
	if st != "" {
		inProgress := strings.HasPrefix(st, "↑") || strings.HasPrefix(st, "↓") || strings.HasPrefix(st, "⟳") || strings.HasPrefix(st, "⏳")
		isErr := strings.HasPrefix(st, "✕")
		if v.reconnecting || time.Since(at) < 12*time.Second || (isErr && time.Since(at) < 25*time.Second) || (inProgress && time.Since(at) < 60*time.Second) {
			t += "  |  " + st
		}
	}
	return t
}

// layout returns the destination rectangle of the remote image in the
// client area, preserving aspect ratio.
func layout(cw, ch, w, h int) (dx, dy, dw, dh int) {
	if w <= 0 || h <= 0 || cw <= 0 || ch <= 0 {
		return 0, 0, cw, ch
	}
	if cw*h > ch*w {
		dh = ch
		dw = w * ch / h
	} else {
		dw = cw
		dh = h * cw / w
	}
	return (cw - dw) / 2, (ch - dh) / 2, dw, dh
}

func (v *viewerWin) topBarHeight() int {
	if v.full {
		return 0
	}
	d := v.dpi
	if d <= 0 {
		d = 96
	}
	return max(32, 34*d/96)
}

func (v *viewerWin) syncH264Bounds(hwnd uintptr) {
	if v.d3d == nil || hwnd == 0 {
		return
	}
	cr := win.ClientRect(hwnd)
	bh := v.topBarHeight()
	v.d3d.SetBounds(0, bh, max(1, int(cr.Right)), max(1, int(cr.Bottom)-bh))
}

func (v *viewerWin) invalidateTopBar(hwnd uintptr) {
	bh := v.topBarHeight()
	if bh <= 0 || hwnd == 0 {
		return
	}
	cr := win.ClientRect(hwnd)
	rc := win.RECT{Left: 0, Top: 0, Right: cr.Right, Bottom: int32(bh)}
	win.InvalidateRect(hwnd, &rc)
}

func (v *viewerWin) barSummary() string {
	var parts []string
	if v.sess != nil {
		info := v.sess.Info()
		if info.W > 0 {
			parts = append(parts, fmt.Sprintf("%d×%d · %d fps", info.W, info.H, v.fps))
		}
	}
	v.mu.Lock()
	st, at := v.status, v.statusAt
	hs, dec := v.hostStats, v.decodeMs
	v.mu.Unlock()
	if hs.Method != "" {
		parts = append(parts, fmt.Sprintf("%s  %.1f Mbps  解码%.1fms", hs.Method, float64(hs.Kbps)/1000, dec))
	}
	if st != "" {
		inProg := strings.HasPrefix(st, "↑") || strings.HasPrefix(st, "↓") || strings.HasPrefix(st, "⟳") || strings.HasPrefix(st, "⏳")
		isErr := strings.HasPrefix(st, "✕")
		if v.reconnecting || time.Since(at) < 12*time.Second || (isErr && time.Since(at) < 25*time.Second) || (inProg && time.Since(at) < 60*time.Second) {
			parts = append(parts, st)
		}
	}
	if len(parts) == 0 {
		return AppName + " — 正在连接画面…"
	}
	return strings.Join(parts, "  |  ")
}

func (v *viewerWin) paintTopBar(hdc uintptr, cw int) {
	bh := v.topBarHeight()
	if bh <= 0 || cw <= 0 {
		return
	}
	if v.barSurf == nil || v.barSurf.W != cw || v.barSurf.H != bh {
		if v.barSurf != nil {
			v.barSurf.Close()
		}
		v.barSurf = win.NewMemSurface(cw, bh)
		if v.barSurf == nil {
			return
		}
	}
	c := Canvas{Pix: v.barSurf.Pix, W: cw, H: bh}
	c.Clear(Hex(0xF5F5F7))
	c.HLine(0, cw, bh-1, Hex(0xD8DCE3))

	d := max(96, v.dpi)
	btnW := max(72, 78*d/96)
	btnH := max(22, 24*d/96)
	bx := cw - btnW - max(8, 10*d/96)
	by := (bh - btnH) / 2
	v.btnRect = win.RECT{Left: int32(bx), Top: int32(by), Right: int32(bx + btnW), Bottom: int32(by + btnH)}

	if v.barHover {
		c.FillRoundRect(float64(bx), float64(by), float64(btnW), float64(btnH), 6, Hex(0xE8F2FF))
		c.StrokeRoundRect(float64(bx), float64(by), float64(btnW), float64(btnH), 6, 1.0, Hex(0x007AFF))
	} else {
		c.FillRoundRect(float64(bx), float64(by), float64(btnW), float64(btnH), 6, Hex(0xFFFFFF))
		c.StrokeRoundRect(float64(bx), float64(by), float64(btnW), float64(btnH), 6, 1.0, Hex(0xCFD5DE))
	}

	leftW := max(0, bx-22)
	if leftW > 0 {
		v.barSurf.DrawText(v.barSummary(), v.barFont, 88, 94, 106, 12, 0, leftW, bh-1, win.DT_LEFT|win.DT_VCENTER|win.DT_SINGLELINE|win.DT_END_ELLIPSIS)
	}
	var tr, tg, tb uint8 = 29, 29, 31
	if v.barHover {
		tr, tg, tb = 0, 122, 255
	}
	v.barSurf.DrawText("设置 ▾", v.barFontBold, tr, tg, tb, bx, by, btnW, btnH, win.DT_CENTER|win.DT_VCENTER|win.DT_SINGLELINE)
	v.barSurf.BlitTo(hdc)
}

func (v *viewerWin) inBtn(x, y int) bool {
	return v.topBarHeight() > 0 && x >= int(v.btnRect.Left) && x < int(v.btnRect.Right) && y >= int(v.btnRect.Top) && y < int(v.btnRect.Bottom)
}

func (v *viewerWin) showSettingsPopup(hwnd uintptr) {
	vs := v.sess.Settings()
	curPreset := config.NormalizeViewerPreset(v.cfg.ViewerPreset)
	var presetItems []win.PopupMenuItem
	for i, p := range winPresetDefs {
		presetItems = append(presetItems, win.PopupMenuItem{
			ID:      uintptr(menuPreset0 + i*0x10),
			Text:    p.label,
			Checked: curPreset == p.key,
		})
	}
	presetItems = append(presetItems,
		win.PopupMenuItem{Separator: true},
		win.PopupMenuItem{ID: menuMaxWin, Text: map[bool]string{true: "还原窗口大小", false: "最大化窗口"}[win.IsZoomed(hwnd)]},
		win.PopupMenuItem{ID: menuFull, Text: map[bool]string{true: "退出全屏", false: "进入全屏 (Ctrl+Alt+Enter)"}[v.full]},
	)

	modeLabels := []string{
		"自动（推荐 · 动态 38M）",
		"流畅（省流 · 8M）",
		"均衡（办公 · 22M）",
		"超清（原画 · 60M）",
		"像素无损（真无损分块）",
	}
	var modeItems []win.PopupMenuItem
	for i, lbl := range modeLabels {
		modeItems = append(modeItems, win.PopupMenuItem{
			ID:      uintptr(menuMode + i*0x10),
			Text:    lbl,
			Checked: vs.Mode == i,
		})
	}

	fpsItems := []win.PopupMenuItem{
		{ID: menuFPS30, Text: "30 FPS", Checked: vs.FPS <= 30},
		{ID: menuFPS60, Text: "60 FPS", Checked: vs.FPS > 30 && vs.FPS <= 60},
		{ID: menuFPS120, Text: "120 FPS（高刷流畅）", Checked: vs.FPS > 60},
	}

	var monItems []win.PopupMenuItem
	info := v.sess.Info()
	n := min(len(info.Monitors), maxMonitors)
	if n == 0 {
		monItems = append(monItems, win.PopupMenuItem{Text: "默认显示器", Disabled: true})
	} else {
		for i := 0; i < n; i++ {
			mon := info.Monitors[i]
			s := fmt.Sprintf("显示器 %d（%d×%d）", i+1, mon.W, mon.H)
			if mon.Primary {
				s += " 主屏"
			}
			monItems = append(monItems, win.PopupMenuItem{
				ID:      uintptr(menuMonitor + i*0x10),
				Text:    s,
				Checked: vs.Monitor == i,
			})
		}
	}

	items := []win.PopupMenuItem{
		{Text: "窗口大小预设", SubItems: presetItems},
		{Text: "画质模式", SubItems: modeItems},
		{Text: "帧率上限", SubItems: fpsItems},
		{Text: "切换远程显示器", SubItems: monItems},
		{Separator: true},
		{ID: menuMacCmd, Text: "控 Mac 键位：Ctrl 映射为 ⌘ Command", Checked: v.cfg.WinCtrlMode == 0},
		{ID: menuSendCAD, Text: "释放卡住的修饰键 (Ctrl/Alt/Win)"},
		{ID: menuInbox, Text: "打开本机接收文件夹"},
	}

	sx, sy := win.ClientToScreen(hwnd, int(v.btnRect.Right), int(v.btnRect.Bottom)+4)
	if cmd := win.ShowPopupMenuAt(hwnd, sx, sy, true, items); cmd != 0 {
		v.sysCommand(int(cmd))
	}
}

func (v *viewerWin) invalidate(dirty []image.Rectangle) {
	hwnd := v.hwnd.Load()
	if hwnd == 0 {
		return
	}
	info := v.sess.Info()
	cr := win.ClientRect(hwnd)
	bh := v.topBarHeight()
	vh := max(0, int(cr.Bottom)-bh)
	dx, dy, dw, dh := layout(int(cr.Right), vh, info.W, info.H)
	dy += bh
	if info.W == 0 || len(dirty) > 64 {
		rc := win.RECT{Left: 0, Top: int32(bh), Right: cr.Right, Bottom: cr.Bottom}
		win.InvalidateRect(hwnd, &rc)
		return
	}
	for _, r := range dirty {
		rc := win.RECT{
			Left:   int32(dx + r.Min.X*dw/info.W - 2),
			Top:    int32(dy + r.Min.Y*dh/info.H - 2),
			Right:  int32(dx + (r.Max.X*dw+info.W-1)/info.W + 2),
			Bottom: int32(dy + (r.Max.Y*dh+info.H-1)/info.H + 2),
		}
		if rc.Top < int32(bh) {
			rc.Top = int32(bh)
		}
		win.InvalidateRect(hwnd, &rc)
	}
}

func (v *viewerWin) toRemote(x, y int) (int, int, bool) {
	bh := v.topBarHeight()
	if y < bh {
		return 0, 0, false
	}
	info := v.sess.Info()
	if info.W == 0 {
		return 0, 0, false
	}
	cr := win.ClientRect(v.hwnd.Load())
	dx, dy, dw, dh := layout(int(cr.Right), max(0, int(cr.Bottom)-bh), info.W, info.H)
	if dw <= 0 || dh <= 0 {
		return 0, 0, false
	}
	rx := (x - dx) * info.W / dw
	ry := (y - bh - dy) * info.H / dh
	rx = max(0, min(info.W-1, rx))
	ry = max(0, min(info.H-1, ry))
	return rx, ry, true
}

func (v *viewerWin) mouseMove(lp uintptr) {
	x, y, ok := v.toRemote(win.GetXLParam(lp), win.GetYLParam(lp))
	if !ok || (x == v.lastX && y == v.lastY) {
		return
	}
	v.lastX, v.lastY = x, y
	v.sess.MouseMove(x, y)
}

func (v *viewerWin) button(btn byte, down bool, lp uintptr) {
	hwnd := v.hwnd.Load()
	v.mouseMove(lp)
	if down {
		if !v.anyButton() {
			win.SetCapture(hwnd)
		}
		v.buttons[btn] = true
	} else {
		v.buttons[btn] = false
		if !v.anyButton() {
			win.ReleaseCapture()
		}
	}
	v.sess.MouseButton(btn, down)
}

// resetModifiers forcibly sends KeyUp for all modifier keys in case a host/local
// system hotkey (e.g. Ctrl+Alt+Del or UAC switch) swallowed a key release.
func (v *viewerWin) resetModifiers() {
	v.releaseAll()
	mods := []struct {
		vk, scan uint16
		ext      bool
	}{
		{0xA2, 0x1D, false}, // LControl
		{0xA3, 0x1D, true},  // RControl
		{0xA0, 0x2A, false}, // LShift
		{0xA1, 0x36, false}, // RShift
		{0xA4, 0x38, false}, // LAlt
		{0xA5, 0x38, true},  // RAlt
		{0x5B, 0x5B, true},  // LWin
		{0x5C, 0x5C, true},  // RWin
	}
	for _, m := range mods {
		v.sess.Key(m.vk, m.scan, m.ext, true)
	}
}

func (v *viewerWin) anyButton() bool {
	for _, b := range v.buttons {
		if b {
			return true
		}
	}
	return false
}

// releaseAll lifts every key/button we pressed on the remote, so nothing
// stays stuck when focus leaves the window.
func (v *viewerWin) releaseAll() {
	if v.sess != nil {
		for vk, ki := range v.held {
			sendVK := ki.vk
			if sendVK == 0 {
				sendVK = vk
			}
			v.sess.Key(sendVK, ki.scan, ki.ext, true)
		}
	}
	v.held = map[uint16]keyInfo{}
	for i, b := range v.buttons {
		if b {
			if v.sess != nil {
				v.sess.MouseButton(byte(i), false)
			}
			v.buttons[i] = false
		}
	}
}

func (v *viewerWin) ctrlAsMacCmd() bool {
	osName := v.hostOS
	if v.sess != nil && v.sess.Host.OS != "" {
		osName = v.sess.Host.OS
	}
	return osName == "darwin" && v.cfg.WinCtrlMode == 0
}

func (v *viewerWin) mapRemoteKey(vk, scan uint16, ext bool) (uint16, uint16, bool) {
	if !v.ctrlAsMacCmd() {
		return vk, scan, ext
	}
	switch vk {
	case 0xA2, 0x11: // LCtrl -> LWin (Command ⌘ on Mac)
		return 0x5B, 0x5B, true
	case 0xA3: // RCtrl -> RWin (Right Command ⌘ on Mac)
		return 0x5C, 0x5C, true
	case 0x5B: // LWin -> LCtrl (Control ⌃ on Mac)
		return 0xA2, 0x1D, false
	case 0x5C: // RWin -> RCtrl (Right Control ⌃ on Mac)
		return 0xA3, 0x1D, true
	default:
		return vk, scan, ext
	}
}

const (
	vkReturn   = 0x0D
	vkLControl = 0xA2
	vkRControl = 0xA3
	vkLMenu    = 0xA4
	vkRMenu    = 0xA5
)

// hookKey handles a low-level keyboard event while this viewer is in front.
// Returning true swallows the key locally.
func (v *viewerWin) hookKey(k *win.KBDLLHOOKSTRUCT, msg uint32) bool {
	if v.sess == nil {
		return false
	}
	up := k.Flags&win.LLKHF_UP != 0
	vk := uint16(k.VkCode)
	scan := uint16(k.ScanCode)
	ext := k.Flags&win.LLKHF_EXTENDED != 0
	_, lc := v.held[vkLControl]
	_, rc := v.held[vkRControl]
	_, la := v.held[vkLMenu]
	_, ra := v.held[vkRMenu]
	if vk == vkReturn && !up && (lc || rc) && (la || ra) {
		v.swallow[vk] = true
		v.post(wmVFull)
		return true
	}
	if up && v.swallow[vk] {
		delete(v.swallow, vk)
		return true
	}
	if up {
		ki, had := v.held[vk]
		delete(v.held, vk)
		if had && ki.vk != 0 {
			v.sess.Key(ki.vk, ki.scan, ki.ext, true)
			return true
		}
		mvk, msc, mext := v.mapRemoteKey(vk, scan, ext)
		v.sess.Key(mvk, msc, mext, true)
		return true
	}
	mvk, msc, mext := v.mapRemoteKey(vk, scan, ext)
	v.held[vk] = keyInfo{vk: mvk, scan: msc, ext: mext}
	v.sess.Key(mvk, msc, mext, false)
	return true
}

// windowKey is the fallback when the hook is unavailable.
func (v *viewerWin) windowKey(w, lp uintptr, up bool) {
	vk := uint16(w)
	scan := uint16((lp >> 16) & 0xFF)
	ext := (lp>>24)&1 != 0
	if up {
		ki, had := v.held[vk]
		delete(v.held, vk)
		if had && ki.vk != 0 {
			v.sess.Key(ki.vk, ki.scan, ki.ext, true)
			return
		}
		mvk, msc, mext := v.mapRemoteKey(vk, scan, ext)
		v.sess.Key(mvk, msc, mext, true)
		return
	}
	mvk, msc, mext := v.mapRemoteKey(vk, scan, ext)
	v.held[vk] = keyInfo{vk: mvk, scan: msc, ext: mext}
	v.sess.Key(mvk, msc, mext, false)
}

func (v *viewerWin) buildMenu() {
	m := win.SystemMenu(v.hwnd.Load())
	win.AppendMenu(m, win.MF_SEPARATOR, 0, "")
	win.AppendMenu(m, win.MF_STRING, menuFull, "全屏 / 退出全屏\tCtrl+Alt+Enter")
	win.AppendMenu(m, win.MF_SEPARATOR, 0, "")
	modes := []string{
		"画质：自动（推荐 · 动态 38M）",
		"画质：流畅（省流 · 8M）",
		"画质：均衡（办公 · 22M）",
		"画质：超清（原画 · 60M）",
		"画质：像素无损（真无损分块）",
	}
	for i, s := range modes {
		win.AppendMenu(m, win.MF_STRING, uintptr(menuMode+i*0x10), s)
	}
	win.AppendMenu(m, win.MF_SEPARATOR, 0, "")
	for i, p := range winPresetDefs {
		win.AppendMenu(m, win.MF_STRING, uintptr(menuPreset0+i*0x10), "窗口："+p.label)
	}
	win.AppendMenu(m, win.MF_SEPARATOR, 0, "")
	win.AppendMenu(m, win.MF_STRING, menuFPS30, "帧率：30 fps")
	win.AppendMenu(m, win.MF_STRING, menuFPS60, "帧率：60 fps")
	win.AppendMenu(m, win.MF_STRING, menuFPS120, "帧率：120 fps（高刷屏）")
	win.AppendMenu(m, win.MF_SEPARATOR, 0, "")
	win.AppendMenu(m, win.MF_STRING, menuMacCmd, "控 Mac 键位：Ctrl 映射为 ⌘ Command（复制粘贴）")
	win.AppendMenu(m, win.MF_STRING, menuSendCAD, "释放卡住的修饰键（Ctrl/Alt/Win）")
	win.AppendMenu(m, win.MF_STRING, menuInbox, "打开本机临时接收文件夹")
	win.AppendMenu(m, win.MF_SEPARATOR, 0, "")
	v.updateMenuChecks()
}

func (v *viewerWin) rebuildMonitors() {
	m := win.SystemMenu(v.hwnd.Load())
	for i := 0; i < v.monCount; i++ {
		win.DeleteMenu(m, uintptr(menuMonitor+i*0x10))
	}
	info := v.sess.Info()
	n := min(len(info.Monitors), maxMonitors)
	if n > 1 {
		for i := 0; i < n; i++ {
			mon := info.Monitors[i]
			s := fmt.Sprintf("显示器 %d（%d×%d）", i+1, mon.W, mon.H)
			if mon.Primary {
				s += " 主屏"
			}
			win.AppendMenu(m, win.MF_STRING, uintptr(menuMonitor+i*0x10), s)
		}
		v.monCount = n
	} else {
		v.monCount = 0
	}
	v.updateMenuChecks()
}

func (v *viewerWin) updateMenuChecks() {
	m := win.SystemMenu(v.hwnd.Load())
	vs := v.sess.Settings()
	for i := 0; i < 5; i++ {
		win.CheckMenuItem(m, uintptr(menuMode+i*0x10), vs.Mode == i)
	}
	win.CheckMenuItem(m, menuFPS30, vs.FPS <= 30)
	win.CheckMenuItem(m, menuFPS60, vs.FPS > 30 && vs.FPS <= 60)
	win.CheckMenuItem(m, menuFPS120, vs.FPS > 60)
	for i := 0; i < v.monCount; i++ {
		win.CheckMenuItem(m, uintptr(menuMonitor+i*0x10), vs.Monitor == i)
	}
	curPreset := config.NormalizeViewerPreset(v.cfg.ViewerPreset)
	for i, p := range winPresetDefs {
		win.CheckMenuItem(m, uintptr(menuPreset0+i*0x10), curPreset == p.key)
	}
	win.CheckMenuItem(m, menuFull, v.full)
	win.CheckMenuItem(m, menuMacCmd, v.cfg.WinCtrlMode == 0)
}

func (v *viewerWin) sysCommand(id int) bool {
	vs := v.sess.Settings()
	switch {
	case id >= menuMonitor && id < menuMonitor+maxMonitors*0x10:
		vs.Monitor = (id - menuMonitor) / 0x10
		p := config.NormalizeViewerPreset(v.cfg.ViewerPreset)
		if p == config.PresetFit || p == config.PresetNative {
			v.sized = false
		}
	case id >= menuMode && id < menuMode+5*0x10:
		vs.Mode = (id - menuMode) / 0x10
		v.cfg.Mode = vs.Mode
		_ = v.cfg.Save()
	case id >= menuPreset0 && id < menuPreset0+len(winPresetDefs)*0x10:
		idx := (id - menuPreset0) / 0x10
		v.applySizePreset(winPresetDefs[idx].key)
		return true
	case id == menuMaxWin:
		hwnd := v.hwnd.Load()
		if !v.full && hwnd != 0 {
			if win.IsZoomed(hwnd) {
				win.ShowWindow(hwnd, win.SW_RESTORE)
			} else {
				win.ShowWindow(hwnd, win.SW_MAXIMIZE)
			}
			v.saveWindowBounds(false)
		}
		return true
	case id == menuFPS30 || id == menuFPS60 || id == menuFPS120:
		switch id {
		case menuFPS30:
			vs.FPS = 30
		case menuFPS60:
			vs.FPS = 60
		default:
			vs.FPS = 120
		}
		v.cfg.FPS = vs.FPS
		v.cfg.Save()
	case id == menuFull:
		v.toggleFull()
		return true
	case id == menuMacCmd:
		v.releaseAll()
		if v.cfg.WinCtrlMode == 0 {
			v.cfg.WinCtrlMode = 1
		} else {
			v.cfg.WinCtrlMode = 0
		}
		v.cfg.Save()
		v.updateMenuChecks()
		return true
	case id == menuSendCAD:
		v.resetModifiers()
		return true
	case id == menuInbox:
		dir := config.TempDir() + `\clip`
		win.ShellExecute(v.hwnd.Load(), "open", dir, "", win.SW_SHOWNORMAL)
		return true
	default:
		return false
	}
	v.sess.SetVideo(vs)
	v.updateMenuChecks()
	return true
}

func (v *viewerWin) toggleFull() {
	hwnd := v.hwnd.Load()
	if !v.full {
		v.savedWP = win.GetWindowPlacement(hwnd)
		v.savedStyle = win.GetWindowLongPtr(hwnd, win.GWL_STYLE)
		win.SetWindowLongPtr(hwnd, win.GWL_STYLE, v.savedStyle&^uintptr(win.WS_OVERLAPPEDWINDOW))
		mon, _ := win.MonitorRectForWindow(hwnd)
		win.SetWindowPos(hwnd, win.HWND_TOP, int(mon.Left), int(mon.Top), int(mon.Right-mon.Left), int(mon.Bottom-mon.Top), win.SWP_NOOWNERZORDER|win.SWP_FRAMECHANGED)
		v.full = true
	} else {
		win.SetWindowLongPtr(hwnd, win.GWL_STYLE, v.savedStyle)
		win.SetWindowPlacement(hwnd, &v.savedWP)
		win.SetWindowPos(hwnd, 0, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOOWNERZORDER|win.SWP_FRAMECHANGED)
		v.full = false
	}
	v.updateMenuChecks()
	v.syncH264Bounds(hwnd)
	win.InvalidateRect(hwnd, nil)
}

func (v *viewerWin) allScreens() []config.ScreenRect {
	var out []config.ScreenRect
	for _, rc := range win.AllMonitorWorkRects() {
		out = append(out, config.ScreenRect{X: int(rc.Left), Y: int(rc.Top), W: int(rc.Right - rc.Left), H: int(rc.Bottom - rc.Top)})
	}
	return out
}

func (v *viewerWin) frameOverhead() (fw, fh int) {
	style := uintptr(win.WS_OVERLAPPEDWINDOW | win.WS_CLIPCHILDREN)
	frame := win.RECT{Right: 100, Bottom: 100}
	win.AdjustWindowRect(&frame, style)
	return int(frame.Right-frame.Left) - 100, int(frame.Bottom-frame.Top) - 100
}

func (v *viewerWin) applyWindowStartup() {
	hwnd := v.hwnd.Load()
	if hwnd == 0 {
		return
	}
	preset := config.NormalizeViewerPreset(v.cfg.ViewerPreset)
	saved, hasBounds := v.cfg.LookupViewerWindow(v.hostDevID, v.addr, v.hostName)
	v.suppressBounds = true
	defer func() { v.suppressBounds = false }()

	if preset == config.PresetRemember && hasBounds {
		cb := config.ClampWindowBounds(saved, v.allScreens(), 400, 280)
		win.MoveWindow(hwnd, cb.X, cb.Y, cb.W, cb.H)
		v.lastNormalW, v.lastNormalH = cb.W, cb.H
		v.sized = true
		v.syncH264Bounds(hwnd)
		return
	}
	if preset == config.Preset720p || preset == config.Preset900p || preset == config.Preset1600 || preset == config.Preset1080p {
		v.resizeToPreset(hwnd, preset, hasBounds, saved)
		v.sized = true
		return
	}
	if v.sess.Info().W > 0 {
		v.fitWindow()
	}
}

func (v *viewerWin) resizeToPreset(hwnd uintptr, preset string, keepOrigin bool, saved config.WindowBounds) {
	info := v.sess.Info()
	fw, fh := v.frameOverhead()
	bh := v.topBarHeight()
	_, work := win.MonitorRectForWindow(hwnd)
	ww, wh := int(work.Right-work.Left), int(work.Bottom-work.Top)

	// Win32 uses PER_MONITOR_AWARE_V2 physical pixels, so scale=1.0 gives exact 1:1.
	cw, ch, ok := config.PresetVideoSize(preset, info.W, info.H, 1.0)
	if !ok {
		v.fitWindow()
		return
	}
	maxCW := max(400, ww*96/100-fw)
	maxCH := max(280, wh*94/100-fh-bh)
	if cw > maxCW || ch > maxCH {
		_, _, cw, ch = layout(maxCW, maxCH, cw, ch)
	}
	w, h := cw+fw, ch+fh+bh
	x := int(work.Left) + (ww-w)/2
	y := int(work.Top) + (wh-h)/2
	if keepOrigin && saved.Valid {
		cb := config.ClampWindowBounds(config.WindowBounds{X: saved.X, Y: saved.Y, W: w, H: h, Valid: true}, v.allScreens(), 400, 280)
		x, y, w, h = cb.X, cb.Y, cb.W, cb.H
	}
	win.MoveWindow(hwnd, x, y, w, h)
	v.lastNormalW, v.lastNormalH = w, h
	v.syncH264Bounds(hwnd)
	win.InvalidateRect(hwnd, nil)
}

func (v *viewerWin) applySizePreset(preset string) {
	p := config.NormalizeViewerPreset(preset)
	v.cfg.ViewerPreset = p
	_ = v.cfg.Save()
	hwnd := v.hwnd.Load()
	if hwnd == 0 {
		return
	}
	v.sized = true
	v.updateMenuChecks()
	if p == config.PresetRemember || v.full {
		return
	}
	v.suppressBounds = true
	if win.IsZoomed(hwnd) {
		win.ShowWindow(hwnd, win.SW_RESTORE)
	}
	wp := win.GetWindowPlacement(hwnd)
	saved := config.WindowBounds{X: int(wp.RcNormalPosition.Left), Y: int(wp.RcNormalPosition.Top), Valid: true}
	v.resizeToPreset(hwnd, p, true, saved)
	v.suppressBounds = false
	v.saveWindowBounds(false)
}

func (v *viewerWin) saveWindowBounds(checkResize bool) {
	hwnd := v.hwnd.Load()
	if hwnd == 0 || v.suppressBounds || v.full || win.IsIconic(hwnd) {
		return
	}
	wp := win.GetWindowPlacement(hwnd)
	rc := wp.RcNormalPosition
	w, h := int(rc.Right-rc.Left), int(rc.Bottom-rc.Top)
	if w < 400 || h < 280 {
		return
	}
	resized := checkResize && v.lastNormalW > 0 && (w != v.lastNormalW || h != v.lastNormalH)
	v.lastNormalW, v.lastNormalH = w, h
	b := config.WindowBounds{
		X:         int(rc.Left),
		Y:         int(rc.Top),
		W:         w,
		H:         h,
		Maximized: win.IsZoomed(hwnd),
		Valid:     true,
	}
	prev, hadPrev := v.cfg.LookupViewerWindow(v.hostDevID, v.addr, v.hostName)
	needPresetFlip := resized && config.NormalizeViewerPreset(v.cfg.ViewerPreset) != config.PresetRemember
	if hadPrev && prev == b && !needPresetFlip {
		return
	}
	v.cfg.SaveViewerWindow(v.hostDevID, v.addr, v.hostName, b)
	if needPresetFlip {
		v.cfg.ViewerPreset = config.PresetRemember
		v.updateMenuChecks()
	}
	_ = v.cfg.Save()
}

// fitWindow sizes the window to the remote resolution (or 1:1 preset), limited
// to 92% of the local work area.
func (v *viewerWin) fitWindow() {
	hwnd := v.hwnd.Load()
	info := v.sess.Info()
	if info.W == 0 || v.full || win.IsIconic(hwnd) {
		return
	}
	v.suppressBounds = true
	defer func() { v.suppressBounds = false }()
	if config.NormalizeViewerPreset(v.cfg.ViewerPreset) == config.PresetNative {
		v.resizeToPreset(hwnd, config.PresetNative, false, config.WindowBounds{})
		v.sized = true
		return
	}
	_, work := win.MonitorRectForWindow(hwnd)
	ww, wh := int(work.Right-work.Left), int(work.Bottom-work.Top)
	fw, fh := v.frameOverhead()
	bh := v.topBarHeight()
	maxW, maxH := ww*92/100-fw, wh*92/100-fh-bh
	cw, ch := info.W, info.H
	if cw > maxW || ch > maxH {
		_, _, cw, ch = layout(maxW, maxH, info.W, info.H)
	}
	w, h := cw+fw, ch+fh+bh
	win.MoveWindow(hwnd, int(work.Left)+(ww-w)/2, int(work.Top)+(wh-h)/2, w, h)
	v.lastNormalW, v.lastNormalH = w, h
	v.sized = true
	v.syncH264Bounds(hwnd)
}

var bmiPool = sync.Pool{New: func() any { return new(win.BITMAPINFO) }}

func (v *viewerWin) paint(hwnd uintptr) {
	t0 := time.Now()
	defer func() {
		v.paintDur += time.Since(t0)
		v.paintN++
	}()
	var ps win.PAINTSTRUCT
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	cr := win.ClientRect(hwnd)
	cw, ch := int(cr.Right), int(cr.Bottom)
	black := win.GetStockObject(win.BLACK_BRUSH)
	// Paint top bar BEFORE locking v.sess.WithFrame (barSummary calls v.sess.Info,
	// which acquires the same fbMu mutex and would self-deadlock inside WithFrame).
	bh := v.topBarHeight()
	if bh > 0 {
		v.paintTopBar(hdc, cw)
	}
	v.sess.WithFrame(func(fb []byte, w, h int) {
		vh := max(0, ch-bh)
		dx, dy, dw, dh := layout(cw, vh, w, h)
		dy += bh
		// letterbox bars
		bars := []win.RECT{
			{Left: 0, Top: int32(bh), Right: int32(cw), Bottom: int32(dy)},
			{Left: 0, Top: int32(dy + dh), Right: int32(cw), Bottom: int32(ch)},
			{Left: 0, Top: int32(dy), Right: int32(dx), Bottom: int32(dy + dh)},
			{Left: int32(dx + dw), Top: int32(dy), Right: int32(cw), Bottom: int32(dy + dh)},
		}
		for i := range bars {
			if bars[i].Right > bars[i].Left && bars[i].Bottom > bars[i].Top {
				procFillRect.Call(hdc, uintptr(unsafe.Pointer(&bars[i])), black)
			}
		}
		if len(fb) < w*h*4 || w == 0 || dw <= 0 || dh <= 0 {
			full := win.RECT{Left: 0, Top: int32(bh), Right: int32(cw), Bottom: int32(ch)}
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&full)), black)
			return
		}
		// source rows/cols covering the update rectangle
		rc := ps.RcPaint
		l := max(int(rc.Left), dx)
		t := max(int(rc.Top), dy)
		r := min(int(rc.Right), dx+dw)
		b := min(int(rc.Bottom), dy+dh)
		if r <= l || b <= t {
			return
		}
		sx0 := max(0, (l-dx)*w/dw-1)
		sy0 := max(0, (t-dy)*h/dh-1)
		sx1 := min(w, ((r-dx)*w+dw-1)/dw+1)
		sy1 := min(h, ((b-dy)*h+dh-1)/dh+1)
		ddx0 := dx + sx0*dw/w
		ddy0 := dy + sy0*dh/h
		ddx1 := dx + sx1*dw/w
		ddy1 := dy + sy1*dh/h
		rows := sy1 - sy0
		bmi := bmiPool.Get().(*win.BITMAPINFO)
		defer bmiPool.Put(bmi)
		*bmi = win.BITMAPINFO{Header: win.BITMAPINFOHEADER{
			BiWidth: int32(w), BiHeight: -int32(rows), BiPlanes: 1, BiBitCount: 32, BiCompression: win.BI_RGB,
		}}
		bmi.Header.BiSize = uint32(unsafe.Sizeof(bmi.Header))
		mode := uintptr(win.COLORONCOLOR)
		if dw < w {
			if time.Since(time.Unix(0, v.lastFrame.Load())) < idleRepaint {
				v.fastPainted = true // smooth repaint scheduled by timerQuality
			} else {
				mode = win.HALFTONE
			}
		}
		procSetStretchBltMode.Call(hdc, mode)
		procSetBrushOrgEx.Call(hdc, 0, 0, 0)
		// The DIB passed to GDI starts at row sy0 and is exactly `rows`
		// tall, so the source y offset is 0 regardless of DIB orientation.
		procStretchDIBits.Call(hdc,
			uintptr(ddx0), uintptr(ddy0), uintptr(ddx1-ddx0), uintptr(ddy1-ddy0),
			uintptr(sx0), 0, uintptr(sx1-sx0), uintptr(rows),
			uintptr(unsafe.Pointer(&fb[sy0*w*4])), uintptr(unsafe.Pointer(bmi)), win.DIB_RGB_COLORS, win.SRCCOPY)
	})
}

func mouseBtnFromX(w uintptr) byte {
	if win.HiWord(w) == 2 {
		return proto.BtnX2
	}
	return proto.BtnX1
}

func (v *viewerWin) wndProc(hwnd uintptr, msg uint32, w, lp uintptr) (uintptr, bool) {
	if v.sess == nil {
		return 0, false
	}
	switch msg {
	case win.WM_ERASEBKGND:
		return 1, true
	case win.WM_PAINT:
		if v.usingH264.Load() && v.d3d != nil && v.d3d.HasFrame() {
			var ps win.PAINTSTRUCT
			hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			cr := win.ClientRect(hwnd)
			v.paintTopBar(hdc, int(cr.Right))
			procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			return 0, true
		}
		v.paint(hwnd)
		return 0, true
	case win.WM_SIZE:
		if v.d3d != nil {
			v.syncH264Bounds(hwnd)
		}
		if w == win.SIZE_MAXIMIZED || w == win.SIZE_RESTORED {
			v.saveWindowBounds(false)
		}
		if !v.usingH264.Load() {
			win.InvalidateRect(hwnd, nil)
		} else {
			v.invalidateTopBar(hwnd)
		}
		return 0, true
	case win.WM_EXITSIZEMOVE:
		v.saveWindowBounds(true)
		return 0, true
	case win.WM_SETCURSOR:
		if win.LoWord(lp) == win.HTCLIENT {
			if v.barHover {
				win.SetCursor(win.LoadCursor(win.IDC_HAND))
				return 1, true
			}
			if v.inTopBar {
				win.SetCursor(win.LoadCursor(win.IDC_ARROW))
				return 1, true
			}
			win.SetCursor(v.cursorHandle())
			return 1, true
		}
	case win.WM_MOUSEMOVE:
		mx, my := win.GetXLParam(lp), win.GetYLParam(lp)
		if bh := v.topBarHeight(); my < bh {
			wasInBar := v.inTopBar
			v.inTopBar = true
			hov := v.inBtn(mx, my)
			if hov != v.barHover {
				v.barHover = hov
				v.invalidateTopBar(hwnd)
			}
			if !wasInBar || hov {
				win.TrackMouseLeave(hwnd)
			}
			return 0, true
		}
		v.inTopBar = false
		if v.barHover {
			v.barHover = false
			v.invalidateTopBar(hwnd)
		}
		v.mouseMove(lp)
		return 0, true
	case win.WM_MOUSELEAVE:
		v.inTopBar = false
		if v.barHover {
			v.barHover = false
			v.invalidateTopBar(hwnd)
		}
		return 0, true
	case win.WM_LBUTTONDOWN:
		mx, my := win.GetXLParam(lp), win.GetYLParam(lp)
		if my < v.topBarHeight() {
			if v.inBtn(mx, my) {
				v.showSettingsPopup(hwnd)
			}
			return 0, true
		}
		v.button(proto.BtnLeft, true, lp)
		return 0, true
	case win.WM_LBUTTONUP:
		if win.GetYLParam(lp) < v.topBarHeight() {
			return 0, true
		}
		v.button(proto.BtnLeft, false, lp)
		return 0, true
	case win.WM_RBUTTONDOWN, win.WM_RBUTTONUP:
		if win.GetYLParam(lp) < v.topBarHeight() {
			return 0, true
		}
		v.button(proto.BtnRight, msg == win.WM_RBUTTONDOWN, lp)
		return 0, true
	case win.WM_MBUTTONDOWN, win.WM_MBUTTONUP:
		if win.GetYLParam(lp) < v.topBarHeight() {
			return 0, true
		}
		v.button(proto.BtnMiddle, msg == win.WM_MBUTTONDOWN, lp)
		return 0, true
	case win.WM_XBUTTONDOWN, win.WM_XBUTTONUP:
		if win.GetYLParam(lp) < v.topBarHeight() {
			return 0, true
		}
		v.button(mouseBtnFromX(w), msg == win.WM_XBUTTONDOWN, lp)
		return 1, true
	case win.WM_MOUSEWHEEL:
		v.sess.Wheel(int(int16(win.HiWord(w))), false)
		return 0, true
	case win.WM_MOUSEHWHEEL:
		v.sess.Wheel(int(int16(win.HiWord(w))), true)
		return 0, true
	case win.WM_CAPTURECHANGED:
		if win.GetForegroundWindow() != hwnd {
			v.releaseAll()
		}
	case win.WM_KEYDOWN, win.WM_SYSKEYDOWN:
		v.windowKey(w, lp, false)
		return 0, true
	case win.WM_KEYUP, win.WM_SYSKEYUP:
		v.windowKey(w, lp, true)
		return 0, true
	case win.WM_SETFOCUS:
		if v.sess != nil {
			go v.sess.SyncLocalClipboard()
		}
	case win.WM_ACTIVATE:
		if win.LoWord(w) == win.WA_INACTIVE {
			v.releaseAll()
		} else if v.sess != nil {
			go v.sess.SyncLocalClipboard()
		}
	case win.WM_DROPFILES:
		paths, dx, dy := win.DropFilesAndPoint(w)
		win.DragFinish(w)
		if len(paths) > 0 {
			rx, ry, ok := v.toRemote(dx, dy)
			go v.sess.UploadDrop(paths, rx, ry, ok)
		}
		return 0, true
	case win.WM_SYSCOMMAND:
		if v.sysCommand(int(w & 0xFFF0)) {
			return 0, true
		}
	case win.WM_TIMER:
		if w == timerQuality {
			if !v.usingH264.Load() && v.fastPainted && time.Since(time.Unix(0, v.lastFrame.Load())) >= idleRepaint {
				v.fastPainted = false
				win.InvalidateRect(hwnd, nil)
			}
			return 0, true
		}
		v.fps = v.frames.Swap(0)
		v.mu.Lock()
		ds, dn := v.d3dPaintSum, v.d3dPaintN
		v.d3dPaintSum, v.d3dPaintN = 0, 0
		v.mu.Unlock()
		if dn > 0 {
			v.paintMs = ds / float64(dn)
		} else if v.paintN > 0 {
			v.paintMs = float64(v.paintDur.Microseconds()) / 1000 / float64(v.paintN)
		}
		v.paintDur, v.paintN = 0, 0
		win.SetWindowText(hwnd, v.title())
		v.invalidateTopBar(hwnd)
		return 0, true
	case wmVCursor:
		if v.mouseInClient(hwnd) {
			win.SetCursor(v.cursorHandle())
		}
		return 0, true
	case wmVScreen:
		v.rebuildMonitors()
		if !v.sized {
			v.fitWindow()
		}
		win.SetWindowText(hwnd, v.title())
		v.invalidateTopBar(hwnd)
		win.InvalidateRect(hwnd, nil)
		return 0, true
	case wmVStatus:
		win.SetWindowText(hwnd, v.title())
		v.invalidateTopBar(hwnd)
		return 0, true
	case wmVFull:
		v.toggleFull()
		return 0, true
	case wmVClosed:
		v.mu.Lock()
		err := v.closeErr
		v.mu.Unlock()
		if v.userClosing || (err == nil && !v.reconnecting) {
			win.DestroyWindow(hwnd)
			return 0, true
		}
		if errors.Is(err, proto.ErrBadPassword) {
			v.userClosing = true
			win.DestroyWindow(hwnd)
			win.MessageBox(0, "远程电脑访问密码已更改，请重新输入密码连接。", AppName, win.MB_ICONWARNING|win.MB_TOPMOST|win.MB_SETFOREGROUND)
			return 0, true
		}
		if errors.Is(err, proto.ErrHostExited) {
			label, devID, addr := v.peerLabel(), v.hostDevID, v.addr
			v.userClosing = true
			win.DestroyWindow(hwnd)
			if onRemotePeerExited != nil {
				onRemotePeerExited(devID, addr, label)
			}
			return 0, true
		}
		// Perform 1 quick 1.2s probe in case of a split-second Wi-Fi packet drop;
		// if the host has left remote control, close the window and alert immediately.
		v.tryQuickRecoverOrExit()
		return 0, true
	case wmVReconnected:
		v.finishAutoReconnect(hwnd)
		return 0, true
	case win.WM_CLOSE:
		v.saveWindowBounds(false)
		v.userClosing = true
		if v.reconCancel != nil {
			v.reconCancel()
			v.reconCancel = nil
		}
		v.releaseAll()
		if v.sess != nil {
			v.sess.CancelTransfers()
			v.sess.Close()
		}
		win.DestroyWindow(hwnd)
		return 0, true
	case win.WM_DESTROY:
		v.saveWindowBounds(false)
		if v.barSurf != nil {
			v.barSurf.Close()
			v.barSurf = nil
		}
		if v.barFont != 0 {
			win.DeleteObject(v.barFont)
			v.barFont = 0
		}
		if v.barFontBold != 0 {
			win.DeleteObject(v.barFontBold)
			v.barFontBold = 0
		}
		v.userClosing = true
		if v.reconCancel != nil {
			v.reconCancel()
			v.reconCancel = nil
		}
		win.KillTimer(hwnd, timerFPS)
		win.KillTimer(hwnd, timerQuality)
		delete(viewers, hwnd)
		v.hwnd.Store(0)
		if onViewersChanged != nil {
			onViewersChanged()
		}
		if len(viewers) == 0 {
			removeHook()
		}
		if v.clip != nil {
			v.clip.Close()
		}
		if v.sess != nil {
			v.sess.CancelTransfers()
			v.sess.SetH264Sink(nil)
			v.sess.Close()
		}
		if v.d3d != nil {
			v.d3d.Close()
			v.d3d = nil
		}
		return 0, true
	}
	return 0, false
}

func (v *viewerWin) tryQuickRecoverOrExit() {
	if v.reconnecting || v.userClosing {
		return
	}
	v.reconnecting = true
	v.held = map[uint16]keyInfo{}
	v.buttons = [5]bool{}
	win.ReleaseCapture()

	vs := proto.VideoSettings{Monitor: -1, Mode: v.cfg.Mode, FPS: v.cfg.FPS}
	if v.sess != nil {
		vs = v.sess.Settings()
		v.sess.SetH264Sink(nil)
		v.sess.Close()
	}

	ctx, cancel := context.WithCancel(context.Background())
	v.reconCancel = cancel
	addr, pw := v.addr, v.password

	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("quickRecover panic: %v\n%s", r, debug.Stack())
			}
		}()
		sess, err := viewer.ConnectQuick(viewer.Options{
			Addr:       addr,
			Password:   pw,
			ClientName: v.cfg.EffectiveDeviceName(hostname()),
			ClientID:   v.cfg.DeviceID,
			Video:      vs,
			TempDir:    config.TempDir(),
			AutoLimit:  int64(v.cfg.AutoFileLimitMB) << 20,
			Clip:       v.clip,
		}, v.callbacks(), 3000*time.Millisecond)
		select {
		case <-ctx.Done():
			if sess != nil {
				sess.Close()
			}
			return
		default:
		}
		if err == nil && sess != nil {
			v.mu.Lock()
			v.nextSess = sess
			v.mu.Unlock()
			v.post(wmVReconnected)
			return
		}
		v.mu.Lock()
		if errors.Is(err, proto.ErrBadPassword) {
			v.closeErr = proto.ErrBadPassword
		} else {
			v.closeErr = proto.ErrHostExited
		}
		v.mu.Unlock()
		v.post(wmVClosed)
	}()
}

func (v *viewerWin) finishAutoReconnect(hwnd uintptr) {
	v.mu.Lock()
	sess := v.nextSess
	v.nextSess = nil
	v.mu.Unlock()
	if sess == nil || v.userClosing {
		if sess != nil {
			sess.Close()
		}
		return
	}
	if v.reconCancel != nil {
		v.reconCancel()
		v.reconCancel = nil
	}
	v.reconnecting = false
	v.sess = sess
	if v.d3d != nil {
		sess.SetH264Sink(v.d3d)
	}
	v.mu.Lock()
	v.status = "✓ 远程电脑已重新上线，控制连接已自动恢复"
	v.statusAt = time.Now()
	v.mu.Unlock()
	v.rebuildMonitors()
	win.SetWindowText(hwnd, v.title())
	win.InvalidateRect(hwnd, nil)
}

var (
	procBeginPaint        = user32.NewProc("BeginPaint")
	procEndPaint          = user32.NewProc("EndPaint")
	procFillRect          = user32.NewProc("FillRect")
	procCreateCursor      = user32.NewProc("CreateCursor")
	gdi32                 = syscallLazy("gdi32.dll")
	procSetStretchBltMode = gdi32.NewProc("SetStretchBltMode")
	procSetBrushOrgEx     = gdi32.NewProc("SetBrushOrgEx")
	procStretchDIBits     = gdi32.NewProc("StretchDIBits")
)

var dotCursor uintptr

// createDotCursor makes a small dot cursor: the remote PC draws its own
// cursor into the picture, so a large local arrow would be distracting.
func createDotCursor() uintptr {
	if dotCursor != 0 {
		return dotCursor
	}
	and := make([]byte, 32*4)
	xor := make([]byte, 32*4)
	for i := range and {
		and[i] = 0xFF // transparent
	}
	set := func(x, y int, white bool) {
		i := y*4 + x/8
		bit := byte(0x80 >> (x % 8))
		and[i] &^= bit
		if white {
			xor[i] |= bit
		} else {
			xor[i] &^= bit
		}
	}
	for y := 0; y < 5; y++ {
		for x := 0; x < 5; x++ {
			if (x == 0 || x == 4) && (y == 0 || y == 4) {
				continue
			}
			inner := x >= 1 && x <= 3 && y >= 1 && y <= 3
			set(x, y, inner)
		}
	}
	c, _, _ := procCreateCursor.Call(win.ModuleHandle(), 2, 2, 32, 32, uintptr(unsafe.Pointer(&and[0])), uintptr(unsafe.Pointer(&xor[0])))
	if c == 0 {
		c = win.LoadCursor(win.IDC_ARROW)
	}
	dotCursor = c
	return c
}

var _ platform.Clipboard = (*win.Clipboard)(nil)

var (
	procGetCursorPos   = user32.NewProc("GetCursorPos")
	procScreenToClient = user32.NewProc("ScreenToClient")
	stdCursorIDs       = []uintptr{32512, 32513, 32514, 32515, 32516, 32642, 32643, 32644, 32645, 32646, 32648, 32649, 32650, 32651}
	stdCursorCache     = map[uintptr]uintptr{}
)

// cursorHandle maps the host's cursor shape to a local cursor. The pointer
// is drawn locally, so moving it has no network latency.
func (v *viewerWin) cursorHandle() uintptr {
	id := byte(v.cursorID.Load())
	switch {
	case id == proto.CursorHidden:
		return 0
	case id == proto.CursorCustom:
		return v.dot // host draws the real shape into the picture
	case int(id) <= len(stdCursorIDs):
		res := stdCursorIDs[id-1]
		h, ok := stdCursorCache[res]
		if !ok {
			h = win.LoadCursor(res)
			stdCursorCache[res] = h
		}
		return h
	}
	return win.LoadCursor(win.IDC_ARROW)
}

func (v *viewerWin) mouseInClient(hwnd uintptr) bool {
	if win.GetForegroundWindow() != hwnd {
		return false
	}
	var pt win.POINT
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procScreenToClient.Call(hwnd, uintptr(unsafe.Pointer(&pt)))
	cr := win.ClientRect(hwnd)
	return pt.X >= 0 && pt.Y >= 0 && pt.X < cr.Right && pt.Y < cr.Bottom
}
