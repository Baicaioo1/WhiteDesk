//go:build darwin && cgo

// Package uimac renders the native macOS WhiteDesk UI using the exact same
// SwiftUI vector Canvas layout as Windows so both platforms look and work identically.
package uimac

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -mmacosx-version-min=12.3
#cgo LDFLAGS: -mmacosx-version-min=12.3 -framework Cocoa -framework QuartzCore
#include <stdlib.h>
#include "cocoa_bridge.h"
*/
import "C"

import (
	"context"
	"errors"
	"flag"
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
	"unsafe"

	"landesk/internal/config"
	"landesk/internal/discovery"
	"landesk/internal/host"
	"landesk/internal/mac"
	"landesk/internal/proto"
	"landesk/internal/ui"
	"landesk/internal/updater"
	"landesk/internal/viewer"
)

const AppName = "WhiteDesk"

// Hit targets (exact 1:1 match with internal/ui/launcher.go).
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
	hitHostRowBase
)

type lRect struct{ x, y, w, h int }

func (r lRect) contains(px, py int) bool {
	return px >= r.x && py >= r.y && px < r.x+r.w && py < r.y+r.h
}

type appState struct {
	cfg     *config.Config
	tracker *ui.PeerTracker

	mu                    sync.Mutex
	srv                   *host.Server
	activePort            int
	clip                  *mac.Clipboard
	cancelDisc            context.CancelFunc
	clients               int
	controllers           []string
	connecting            bool
	autoOn                bool
	screenPerm            bool
	inputPerm             bool
	reqPermBusy           bool
	lockFile              *os.File
	curBinHash            string
	stalePermAfterUpgrade bool
	askedSCKPerm          bool
	checkingUpdate        bool
	updating              bool
	updatePct             int
	updateCancel          context.CancelFunc
	availUpdate           *updater.ReleaseInfo
	updateDialogOpen      bool
	peers                 []ui.PeerRow
	logs                  []string
	autoPwForAddr         string

	hoverHit     int
	pressHit     int
	selectedIdx  int
	scrollOff    int
	lastClick    time.Time
	lastClickIdx int
}

var gApp *appState

func setupLogging() {
	dir := config.Dir()
	_ = os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "whitedesk.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 5<<20 {
		_ = os.Remove(p)
	}
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		log.SetOutput(f)
	}
}

func primaryIP() string {
	ips := discovery.LocalIPv4()
	if len(ips) == 0 {
		return "未连接网络"
	}
	return ips[0]
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "Mac"
	}
	return strings.TrimSuffix(h, ".local")
}

func shortenPath(p string, maxRunes int) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		p = "~" + p[len(home):]
	}
	r := []rune(p)
	if len(r) <= maxRunes {
		return p
	}
	base := filepath.Base(p)
	br := []rune(base)
	if len(br)+6 >= maxRunes {
		return "…/" + base
	}
	head := maxRunes - len(br) - 2
	return string(r[:head]) + "…/" + base
}

// Run starts the macOS Cocoa application on the locked main OS thread.
func Run() {
	hostFlag := flag.Bool("host", false, "启动后立即开启被控服务")
	minFlag := flag.Bool("minimized", false, "启动后隐藏到顶部状态栏")
	trayFlag := flag.Bool("tray", false, "启动后隐藏到顶部状态栏")
	connFlag := flag.String("connect", "", "启动后连接到指定地址 (ip[:port])")
	pwFlag := flag.String("password", "", "连接密码 (与 --connect 一起使用)")
	flag.Parse()

	setupLogging()
	_ = os.MkdirAll(config.TempDir(), 0o755)
	startInTray := *minFlag || *trayFlag

	// Single-instance check matching Windows: if WhiteDesk is already running in
	// the menu bar (e.g. from LaunchAgent or another folder), wake up its window
	// instead of launching a duplicate copy that fights over port 7890.
	var lockFile *os.File
	if *connFlag == "" {
		var ok bool
		lockFile, ok = mac.AcquireSingleInstance(filepath.Join(config.UserDir(), "whitedesk.lock"))
		if !ok {
			if !startInTray {
				C.wd_ui_notify_existing_instance()
			}
			return
		}
	}

	cfg := config.Load()
	if cfg.LauncherWin.Valid {
		C.wd_ui_set_launcher_pos(C.int(cfg.LauncherWin.X), C.int(cfg.LauncherWin.Y), 1)
	}
	autoEnabled := mac.AutostartEnabled()
	if autoEnabled {
		// Keep LaunchAgent path pointed to the currently running .app bundle (e.g. /Applications).
		_ = mac.SetAutostart(true)
	}
	pt := ui.NewPeerTracker()
	gApp = &appState{
		cfg:          cfg,
		tracker:      pt,
		lockFile:     lockFile,
		selectedIdx:  -1,
		lastClickIdx: -1,
		autoOn:       autoEnabled,
		askedSCKPerm: cfg.MacPermAsked,
		peers:        pt.BuildRows(cfg, discovery.LocalIPv4(), nil, time.Now()),
	}
	defer gApp.releaseLock()
	if cfg.LastHost != "" && cfg.LastPassword != "" {
		gApp.autoPwForAddr = config.NormalizePeerAddr(cfg.LastHost)
	}
	gApp.logs = append(gApp.logs, time.Now().Format("15:04:05  ")+"就绪 — 开启上方开关即可常驻被控，关闭窗口将驻留于顶部状态栏")

	go func() {
		time.Sleep(220 * time.Millisecond)
		// Check TCC permissions AFTER NSApplication is initialized so SkyLight does not cache stale pre-init values.
		curHash := mac.ExecutableFingerprint()
		sp := mac.HasScreenPermission()
		if !sp && (cfg.MacPermAsked || cfg.MacPermEverGranted) {
			sp = mac.ProbeScreenPermission()
		}
		ip := mac.HasInputPermission()

		shouldPromptUpgrade := false
		gApp.mu.Lock()
		gApp.curBinHash = curHash
		gApp.screenPerm = sp
		gApp.inputPerm = ip
		if sp && ip {
			gApp.stalePermAfterUpgrade = false
			changed := false
			if !cfg.MacPermEverGranted {
				cfg.MacPermEverGranted = true
				changed = true
			}
			if curHash != "" && cfg.MacLastBinHash != curHash {
				cfg.MacLastBinHash = curHash
				changed = true
			}
			if cfg.MacUpgradeNotifiedHash != "" {
				cfg.MacUpgradeNotifiedHash = ""
				changed = true
			}
			if changed {
				_ = cfg.Save()
			}
		} else {
			prior := cfg.MacPermEverGranted || cfg.MacPermAsked
			binChanged := cfg.MacLastBinHash != "" && curHash != "" && cfg.MacLastBinHash != curHash
			legacyPrior := cfg.MacLastBinHash == "" && prior
			stale := binChanged || legacyPrior
			gApp.stalePermAfterUpgrade = stale
			if !startInTray && stale && curHash != "" && cfg.MacUpgradeNotifiedHash != curHash {
				cfg.MacUpgradeNotifiedHash = curHash
				_ = cfg.Save()
				shouldPromptUpgrade = true
			}
		}
		gApp.mu.Unlock()
		gApp.syncUpdateMenus()

		gApp.setFieldText(1, cfg.Password)
		gApp.setFieldText(2, cfg.LastHost)
		initPw := cfg.LastPassword
		if cfg.LastHost != "" {
			if saved, ok := cfg.LookupPassword(cfg.LastHost, ""); ok {
				initPw = saved
			}
		}
		gApp.setFieldText(3, initPw)

		if *hostFlag || cfg.HostEnabled {
			gApp.startHost(false)
		} else {
			gApp.syncTrayAndRedraw()
		}
		go gApp.discoveryLoop()
		go gApp.statusRefreshLoop()
		gApp.startAutoUpdateCheck()

		if *connFlag != "" {
			pw := *pwFlag
			if pw == "" {
				if saved, ok := cfg.LookupPassword(*connFlag, ""); ok {
					pw = saved
				} else {
					pw = cfg.LastPassword
				}
			}
			gApp.connect(*connFlag, pw)
		} else if shouldPromptUpgrade {
			gApp.logf("检测到 WhiteDesk 已替换或升级为新版，需重新激活 macOS 录屏与控制权限")
			go func() {
				time.Sleep(450 * time.Millisecond)
				gApp.requestMissingPerm(false)
			}()
		}
	}()

	trayC := C.int(0)
	if startInTray {
		trayC = 1
	}
	iconPx := 128
	iconBGRA := ui.RenderAppIconBGRA(iconPx)
	C.wd_ui_init_and_run(trayC, (*C.uint8_t)(unsafe.Pointer(&iconBGRA[0])), C.int(iconPx))
}

func (a *appState) setFieldText(which int, val string) {
	cs := C.CString(val)
	defer C.free(unsafe.Pointer(cs))
	switch which {
	case 1:
		C.wd_ui_set_pw_field(cs)
	case 2:
		C.wd_ui_set_addr_field(cs)
	case 3:
		C.wd_ui_set_conn_pw_field(cs)
	}
}

func (a *appState) getConnectInputs() (addr, pw string) {
	var ca, cp *C.char
	C.wd_ui_get_connect_inputs(&ca, &cp)
	if ca != nil {
		addr = C.GoString(ca)
		C.free(unsafe.Pointer(ca))
	}
	if cp != nil {
		pw = C.GoString(cp)
		C.free(unsafe.Pointer(cp))
	}
	return addr, pw
}

func (a *appState) logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Printf("%s", msg)
	line := time.Now().Format("15:04:05  ") + msg
	a.mu.Lock()
	a.logs = append(a.logs, line)
	if len(a.logs) > 50 {
		a.logs = a.logs[len(a.logs)-50:]
	}
	a.mu.Unlock()
	C.wd_ui_invalidate()
}

func (a *appState) alert(title, msg string, isErr bool) {
	ct := C.CString(title)
	cm := C.CString(msg)
	e := C.int(0)
	if isErr {
		e = 1
	}
	C.wd_ui_alert(ct, cm, e)
	C.free(unsafe.Pointer(ct))
	C.free(unsafe.Pointer(cm))
}

func (a *appState) activePortLocked() int {
	if a.srv != nil && a.activePort > 0 {
		return a.activePort
	}
	if a.cfg.Port > 0 {
		return a.cfg.Port
	}
	return config.DefaultPort
}

func (a *appState) syncTrayAndRedraw() {
	a.mu.Lock()
	hostOn := a.srv != nil
	n := a.clients
	ctrls := append([]string(nil), a.controllers...)
	port := a.activePortLocked()
	autoOn := a.autoOn
	a.mu.Unlock()

	var tip string
	switch {
	case !hostOn:
		tip = "WhiteDesk — 被控未开启"
	case n > 0 && len(ctrls) > 0:
		tip = fmt.Sprintf("WhiteDesk — 正被「%s」远程控制", strings.Join(ctrls, "、"))
	case n > 0:
		tip = fmt.Sprintf("WhiteDesk — 正在被远程控制 (%d) · %s", n, primaryIP())
	default:
		tip = fmt.Sprintf("WhiteDesk — 常驻待命中 (%s:%d)", primaryIP(), port)
	}
	cs := C.CString(tip)
	hC, aC := C.int(0), C.int(0)
	if hostOn {
		hC = 1
	}
	if autoOn {
		aC = 1
	}
	C.wd_ui_set_tray_status(cs, hC, aC)
	C.free(unsafe.Pointer(cs))
	C.wd_ui_invalidate()
}

func (a *appState) statusRefreshLoop() {
	tk := time.NewTicker(1500 * time.Millisecond)
	defer tk.Stop()
	for range tk.C {
		sp := mac.HasScreenPermission()
		ip := mac.HasInputPermission()
		au := mac.AutostartEnabled()
		a.mu.Lock()
		changed := sp != a.screenPerm || ip != a.inputPerm || au != a.autoOn
		a.screenPerm, a.inputPerm, a.autoOn = sp, ip, au
		bothReady := sp && ip && a.stalePermAfterUpgrade
		a.mu.Unlock()
		if bothReady {
			a.markPermissionsGranted()
		}
		if changed {
			a.syncTrayAndRedraw()
		}
	}
}

func (a *appState) rebuildPeerRows() {
	rows := a.tracker.BuildRows(a.cfg, discovery.LocalIPv4(), activeMacViewerAddrs(), time.Now())
	a.mu.Lock()
	a.peers = rows
	if a.scrollOff > max(0, len(rows)-3) {
		a.scrollOff = max(0, len(rows)-3)
	}
	a.mu.Unlock()
}

func (a *appState) onRemotePeerExited(devID, addr, label string) {
	a.tracker.MarkOffline(devID, addr)
	a.rebuildPeerRows()
	a.logf("设备「%s」已退出远程", label)
	C.wd_ui_invalidate()
	a.alert(AppName+" — 该设备已退出远程", fmt.Sprintf("设备「%s」已退出远程。", label), false)
}

func (a *appState) applySavedPasswordForAddr(addr, name string) {
	a.applySavedPasswordForPeer("", addr, name)
}

func (a *appState) applySavedPasswordForPeer(devID, addr, name string) {
	a.mu.Lock()
	pw, ok := a.cfg.LookupPasswordWithID(devID, addr, name)
	prevAuto := a.autoPwForAddr
	if ok {
		a.autoPwForAddr = config.NormalizePeerAddr(addr)
	} else if prevAuto != "" && !strings.EqualFold(config.NormalizePeerAddr(addr), prevAuto) {
		a.autoPwForAddr = ""
	}
	a.mu.Unlock()

	if ok {
		a.setFieldText(3, pw)
	} else if prevAuto != "" && !strings.EqualFold(config.NormalizePeerAddr(addr), prevAuto) {
		a.setFieldText(3, "")
	}
}

// ---- Hit Testing & Exact 600x656 SwiftUI Vector Paint ----

func (a *appState) hitTest(lx, ly int) int {
	a.mu.Lock()
	allPerm := a.screenPerm && a.inputPerm
	connecting := a.connecting
	nPeers := len(a.peers)
	scrollOff := a.scrollOff
	a.mu.Unlock()

	if (lRect{114, 61, 134, 23}).contains(lx, ly) {
		return hitCheckUpdate
	}
	if (lRect{330, 61, 250, 24}).contains(lx, ly) {
		return hitRenameSelf
	}
	if (lRect{514, 102, 48, 26}).contains(lx, ly) {
		return hitHostToggle
	}
	if (lRect{94, 149, 170, 30}).contains(lx, ly) {
		return hitCopyIP
	}
	if (lRect{492, 149, 70, 30}).contains(lx, ly) {
		return hitRandomPw
	}
	if (lRect{514, 199, 48, 26}).contains(lx, ly) {
		return hitAutostart
	}
	if !allPerm && (lRect{204, 198, 224, 28}).contains(lx, ly) {
		return hitElevate
	}
	if (lRect{304, 247, 258, 28}).contains(lx, ly) {
		return hitOpenInbox
	}
	if !connecting && (lRect{436, 472, 130, 36}).contains(lx, ly) {
		return hitConnect
	}
	if (lRect{482, 545, 82, 24}).contains(lx, ly) {
		return hitQuit
	}
	for row := 0; row < 3; row++ {
		idx := scrollOff + row
		if idx >= nPeers {
			break
		}
		if (lRect{40, 337 + row*39, 520, 36}).contains(lx, ly) {
			return hitHostRowBase + idx
		}
	}
	return hitNone
}

func drawMacText(s string, fontKind int, col ui.Color, x, y, w, h float64, align int) {
	cs := C.CString(s)
	C.wd_canvas_draw_text(cs, C.double(x), C.double(y), C.double(w), C.double(h),
		C.int(fontKind), C.uint8_t(col.R), C.uint8_t(col.G), C.uint8_t(col.B), C.int(align))
	C.free(unsafe.Pointer(cs))
}

func drawMacInputBox(cv *ui.Canvas, x, y, w, h float64, focused bool, sc float64) {
	sf := func(v float64) float64 { return v * sc }
	if focused {
		cv.FillRoundRect(sf(x-2.5), sf(y-2.5), sf(w+5), sf(h+5), sf(11), ui.HexA(0x007AFF, 45))
		cv.FillRoundRect(sf(x), sf(y), sf(w), sf(h), sf(8.5), ui.ColCard)
		cv.StrokeRoundRect(sf(x), sf(y), sf(w), sf(h), sf(8.5), max(1.2, 1.4*sc), ui.ColBlue)
	} else {
		cv.FillRoundRect(sf(x), sf(y), sf(w), sf(h), sf(8.5), ui.ColInputFill)
		cv.StrokeRoundRect(sf(x), sf(y), sf(w), sf(h), sf(8.5), max(1.0, 0.9*sc), ui.ColInputBorder)
	}
}

//export goLauncherPaint
func goLauncherPaint(physW, physH C.int, scale C.double, focusedField C.int, pixPtr *C.uint8_t) {
	if gApp == nil || pixPtr == nil || physW <= 0 || physH <= 0 {
		return
	}
	pw, ph := int(physW), int(physH)
	sc := float64(scale)
	sf := func(v float64) float64 { return v * sc }
	si := func(v int) int { return int(float64(v)*sc + 0.5) }

	pix := unsafe.Slice((*byte)(unsafe.Pointer(pixPtr)), pw*ph*4)
	cv := ui.Canvas{W: pw, H: ph, Pix: pix}
	cv.Clear(ui.ColCanvas)

	gApp.mu.Lock()
	hostOn := gApp.srv != nil
	nClients := gApp.clients
	ctrls := append([]string(nil), gApp.controllers...)
	selfName := gApp.cfg.EffectiveDeviceName(hostname())
	port := gApp.activePortLocked()
	inboxDir := gApp.cfg.InboxDir
	autoOn := gApp.autoOn
	screenPerm := gApp.screenPerm
	inputPerm := gApp.inputPerm
	stalePerm := gApp.stalePermAfterUpgrade
	checkingUpd := gApp.checkingUpdate
	updating := gApp.updating
	updatePct := gApp.updatePct
	availUpd := gApp.availUpdate
	connecting := gApp.connecting
	hoverHit := gApp.hoverHit
	pressHit := gApp.pressHit
	selectedIdx := gApp.selectedIdx
	scrollOff := gApp.scrollOff
	peers := append([]ui.PeerRow(nil), gApp.peers...)
	logs := append([]string(nil), gApp.logs...)
	gApp.mu.Unlock()

	// 1. Header: App Squircle Icon + Live Pill Badge
	cv.AppLogo(sf(20), sf(14), sf(40))

	var badgeBg, badgeDot, badgeFg ui.Color
	var badgeText string
	switch {
	case !hostOn:
		badgeBg, badgeDot, badgeFg = ui.Hex(0xE8E8ED), ui.ColTextMuted, ui.ColTextSecond
		badgeText = "被控服务未开启"
	case nClients == 0:
		badgeBg, badgeDot, badgeFg = ui.ColGreenSoft, ui.ColGreen, ui.Hex(0x1E8E3E)
		badgeText = "常驻待命中"
	case len(ctrls) == 1:
		badgeBg, badgeDot, badgeFg = ui.ColBlueSoft, ui.ColBlue, ui.ColBlue
		shortWho := ctrls[0]
		if idx := strings.Index(shortWho, " ("); idx > 0 {
			shortWho = shortWho[:idx]
		}
		badgeText = fmt.Sprintf("正被 %s 控制", shortWho)
	default:
		badgeBg, badgeDot, badgeFg = ui.ColBlueSoft, ui.ColBlue, ui.ColBlue
		badgeText = fmt.Sprintf("正在被 %d 台设备控制", nClients)
	}
	cv.FillRoundRect(sf(384), sf(20), sf(196), sf(28), sf(14), badgeBg)
	cv.FillCircle(sf(400), sf(34), sf(4.2), badgeDot)

	// Check Update Pill + Editable Self Device Name Pill above Section 1 Card
	updBg := ui.ColCard
	updBorder := ui.ColSeparator
	updFg := ui.ColTextSecond
	updLabel := fmt.Sprintf("检查更新 · v%s", config.AppVersion)
	if updating {
		updBg = ui.ColBlueSoft
		updBorder = ui.HexA(0x007AFF, 120)
		updFg = ui.ColBlue
		if updatePct >= 0 && updatePct < 90 {
			updLabel = fmt.Sprintf("正在更新 %d%%…", updatePct)
		} else {
			updLabel = "正在安装更新…"
		}
	} else if availUpd != nil {
		updBg = ui.ColBlueSoft
		updBorder = ui.HexA(0x007AFF, 120)
		updFg = ui.ColBlue
		updLabel = fmt.Sprintf("● 有新版 v%s", availUpd.Version)
	} else if checkingUpd {
		updBg = ui.ColBlueSoft
		updFg = ui.ColBlue
		updLabel = "正在检查更新…"
	} else if hoverHit == hitCheckUpdate {
		updBg = ui.ColBlueSoft
		updFg = ui.ColBlue
	}
	cv.FillRoundRect(sf(114), sf(61), sf(134), sf(23), sf(11.5), updBg)
	cv.StrokeRoundRect(sf(114), sf(61), sf(134), sf(23), sf(11.5), max(1.0, 0.8*sc), updBorder)

	nameBg := ui.ColCard
	nameFg := ui.ColTextSecond
	if hoverHit == hitRenameSelf {
		nameBg = ui.ColBlueSoft
		nameFg = ui.ColBlue
	}
	cv.FillRoundRect(sf(330), sf(61), sf(250), sf(23), sf(11.5), nameBg)
	cv.StrokeRoundRect(sf(330), sf(61), sf(250), sf(23), sf(11.5), max(1.0, 0.8*sc), ui.ColSeparator)

	// 2. Section 1: Host Settings Card
	cv.Card(sf(20), sf(88), sf(560), sf(198), sf(14), sc)
	cv.Toggle(sf(514), sf(102), sf(46), sf(26), hostOn, hoverHit == hitHostToggle, sc)
	cv.HLine(si(38), si(562), si(140), ui.ColSeparator)

	ipFill := ui.ColInputFill
	if hoverHit == hitCopyIP {
		ipFill = ui.ColBlueSoft
	}
	cv.FillRoundRect(sf(94), sf(149), sf(170), sf(30), sf(8), ipFill)
	drawMacInputBox(&cv, 342, 149, 142, 30, int(focusedField) == 1, sc)

	rndBg := ui.ColInputFill
	if pressHit == hitRandomPw {
		rndBg = ui.Hex(0xD8D8DF)
	} else if hoverHit == hitRandomPw {
		rndBg = ui.ColGrayHover
	}
	cv.FillRoundRect(sf(492), sf(149), sf(70), sf(30), sf(8), rndBg)
	cv.HLine(si(38), si(562), si(188), ui.ColSeparator)

	allPerm := screenPerm && inputPerm
	if allPerm {
		cv.FillRoundRect(sf(204), sf(198), sf(224), sf(26), sf(13), ui.ColGreenSoft)
	} else {
		elBg := ui.ColOrangeSoft
		if hoverHit == hitElevate {
			elBg = ui.Hex(0xFFE5BD)
		}
		cv.FillRoundRect(sf(204), sf(198), sf(224), sf(28), sf(14), elBg)
	}
	cv.Toggle(sf(514), sf(199), sf(46), sf(26), autoOn, hoverHit == hitAutostart, sc)
	cv.HLine(si(38), si(562), si(236), ui.ColSeparator)

	inBg := ui.ColInputFill
	if hoverHit == hitOpenInbox {
		inBg = ui.ColGrayHover
	}
	cv.FillRoundRect(sf(304), sf(247), sf(258), sf(28), sf(8), inBg)

	// 3. Section 2: Connect Remote PC Card
	cv.Card(sf(20), sf(320), sf(560), sf(204), sf(14), sc)
	cv.FillRoundRect(sf(34), sf(332), sf(532), sf(124), sf(10), ui.Hex(0xF8F8FA))
	cv.StrokeRoundRect(sf(34), sf(332), sf(532), sf(124), sf(10), max(1.0, 0.8*sc), ui.ColSeparator)

	type rowMeta struct {
		ry        int
		peer      ui.PeerRow
		tagText   string
		tagFg     ui.Color
		nameWidth float64
	}
	var visRows []rowMeta
	for row := 0; row < 3; row++ {
		idx := scrollOff + row
		if idx >= len(peers) {
			break
		}
		p := peers[idx]
		ry := 337 + row*39
		sel := idx == selectedIdx
		hov := hoverHit == hitHostRowBase+idx
		if sel {
			cv.FillRoundRect(sf(40), sf(float64(ry)), sf(520), sf(36), sf(8), ui.ColRowSelect)
			cv.StrokeRoundRect(sf(40), sf(float64(ry)), sf(520), sf(36), sf(8), max(1.0, sc), ui.HexA(0x007AFF, 90))
		} else if hov {
			cv.FillRoundRect(sf(40), sf(float64(ry)), sf(520), sf(36), sf(8), ui.ColRowHover)
		}

		iconBg := ui.ColBlueSoft
		iconFg := ui.ColBlue
		dotCol := ui.ColGreen
		if !p.Online {
			iconBg = ui.Hex(0xECECEF)
			iconFg = ui.ColTextMuted
			dotCol = ui.ColTextMuted
		}
		cv.FillCircle(sf(58), sf(float64(ry+18)), sf(11), iconBg)
		cv.StrokeRoundRect(sf(52.5), sf(float64(ry+13)), sf(11), sf(8), sf(1.8), max(1.0, 1.2*sc), iconFg)
		cv.FillCircle(sf(66.5), sf(float64(ry)+25.5), sf(4.2), ui.ColCard)
		cv.FillCircle(sf(66.5), sf(float64(ry)+25.5), sf(3.1), dotCol)

		nw := 260.0
		tagText := ""
		tagFg := ui.ColTextMuted
		switch {
		case p.Controlling:
			nw = 206.0
			tagText, tagFg = "控制中", ui.ColBlue
			cv.FillRoundRect(sf(286), sf(float64(ry+8)), sf(62), sf(20), sf(6), ui.ColBlueSoft)
		case !p.Online:
			nw = 206.0
			tagText = "离线"
			if p.HasPassword {
				tagText = "离线·已存"
			}
			tagFg = ui.ColTextMuted
			cv.FillRoundRect(sf(286), sf(float64(ry+8)), sf(62), sf(20), sf(6), ui.Hex(0xECECEF))
		case p.HasPassword:
			nw = 206.0
			tagText, tagFg = "已存密码", ui.Hex(0x1E8E3E)
			cv.FillRoundRect(sf(286), sf(float64(ry+8)), sf(62), sf(20), sf(6), ui.ColGreenSoft)
		}
		visRows = append(visRows, rowMeta{ry: ry, peer: p, tagText: tagText, tagFg: tagFg, nameWidth: nw})
	}

	drawMacInputBox(&cv, 34, 472, 216, 36, int(focusedField) == 2, sc)
	drawMacInputBox(&cv, 260, 472, 166, 36, int(focusedField) == 3, sc)

	btnCol := ui.ColBlue
	btnLabel := "连接远程桌面"
	if connecting {
		btnCol = ui.Hex(0x8EBBFF)
		btnLabel = "正在连接…"
	} else if pressHit == hitConnect {
		btnCol = ui.ColBluePress
	} else if hoverHit == hitConnect {
		btnCol = ui.ColBlueHover
	}
	cv.DropShadow(sf(436), sf(472), sf(130), sf(36), sf(10), 2*sc, 6*sc, 28)
	cv.FillRoundRect(sf(436), sf(472), sf(130), sf(36), sf(10), btnCol)

	// 4. Section 3: Activity Card
	cv.Card(sf(20), sf(538), sf(560), sf(102), sf(14), sc)
	qBg := ui.ColInputFill
	if pressHit == hitQuit {
		qBg = ui.ColBlueSoft
	} else if hoverHit == hitQuit {
		qBg = ui.ColGrayHover
	}
	cv.FillRoundRect(sf(482), sf(545), sf(82), sf(24), sf(12), qBg)

	// Blit vector canvas at native Retina resolution, then overlay CoreText typography!
	C.wd_canvas_blit_bgra(pixPtr, physW, physH, 600.0, 656.0)

	// Header texts
	drawMacText("WhiteDesk", C.WDFontTitle, ui.ColTextPrimary, 72, 13, 240, 26, C.WDAlignLeft)
	drawMacText("局域网 GPU 低延迟远程桌面 · 拖拽直达文件夹", C.WDFontCaption, ui.ColTextSecond, 73, 38, 305, 18, C.WDAlignLeft)
	drawMacText(badgeText, C.WDFontCaption, badgeFg, 410, 20, 164, 28, C.WDAlignLeft)

	// Section 1 texts + Check Update Pill + Self Device Name
	drawMacText("本机共享设置", C.WDFontSection, ui.ColTextSecond, 26, 66, 82, 18, C.WDAlignLeft)
	drawMacText(updLabel, C.WDFontCaption, updFg, 114, 61, 134, 23, C.WDAlignCenter)
	drawMacText("本机名称："+selfName+"  ✎", C.WDFontCaption, nameFg, 340, 61, 232, 23, C.WDAlignRight)
	drawMacText("允许远程控制本机", C.WDFontBodyBold, ui.ColTextPrimary, 38, 95, 320, 22, C.WDAlignLeft)
	if nClients > 0 && len(ctrls) > 0 {
		drawMacText("当前控制端："+strings.Join(ctrls, "、"), C.WDFontCaption, ui.ColBlue, 38, 116, 462, 16, C.WDAlignLeft)
	} else {
		drawMacText("开启后可被局域网内 Windows 或 Mac 电脑连接控制与互传文件", C.WDFontCaption, ui.ColTextSecond, 38, 116, 455, 16, C.WDAlignLeft)
	}

	drawMacText("本机地址", C.WDFontBody, ui.ColTextSecond, 38, 149, 56, 30, C.WDAlignLeft)
	ipStr := fmt.Sprintf("%s:%d", primaryIP(), port)
	drawMacText(ipStr, C.WDFontMono, ui.ColTextPrimary, 102, 149, 130, 30, C.WDAlignLeft)
	drawMacText("复制", C.WDFontCaption, ui.ColBlue, 230, 149, 28, 30, C.WDAlignRight)
	drawMacText("访问密码", C.WDFontBody, ui.ColTextSecond, 278, 149, 60, 30, C.WDAlignLeft)
	drawMacText("↻ 随机", C.WDFontBody, ui.ColTextPrimary, 492, 149, 70, 30, C.WDAlignCenter)

	drawMacText("开机自动启动后台常驻", C.WDFontBody, ui.ColTextPrimary, 38, 188, 162, 48, C.WDAlignLeft)
	switch {
	case allPerm:
		drawMacText("✓ 录屏与键鼠控制权限已就绪", C.WDFontCaption, ui.Hex(0x1E8E3E), 204, 198, 224, 26, C.WDAlignCenter)
	case stalePerm && !screenPerm && !inputPerm:
		drawMacText("⚡ 新版需刷新录屏与控制权限", C.WDFontCaption, ui.Hex(0xC96A00), 204, 198, 224, 28, C.WDAlignCenter)
	case stalePerm && !screenPerm:
		drawMacText("⚡ 新版需刷新屏幕录制权限", C.WDFontCaption, ui.Hex(0xC96A00), 204, 198, 224, 28, C.WDAlignCenter)
	case stalePerm && !inputPerm:
		drawMacText("⚡ 新版需刷新键鼠控制权限", C.WDFontCaption, ui.Hex(0xC96A00), 204, 198, 224, 28, C.WDAlignCenter)
	case !screenPerm && !inputPerm:
		drawMacText("⚡ 授权录屏与控制（仅被控需开）", C.WDFontCaption, ui.Hex(0xC96A00), 204, 198, 224, 28, C.WDAlignCenter)
	case screenPerm && !inputPerm:
		drawMacText("录屏已开 ✓ · 点此授权键鼠控制", C.WDFontCaption, ui.Hex(0xC96A00), 204, 198, 224, 28, C.WDAlignCenter)
	default:
		drawMacText("控制已开 ✓ · 点此授权屏幕录制", C.WDFontCaption, ui.Hex(0xC96A00), 204, 198, 224, 28, C.WDAlignCenter)
	}

	drawMacText("默认接收文件夹", C.WDFontBody, ui.ColTextPrimary, 38, 241, 200, 20, C.WDAlignLeft)
	drawMacText("拖入远程桌面或打开的文件夹时将直存对应目录", C.WDFontCaption, ui.ColTextSecond, 38, 261, 265, 16, C.WDAlignLeft)
	drawMacText(shortenPath(inboxDir, 28)+"  ›", C.WDFontCaption, ui.ColTextPrimary, 314, 247, 238, 28, C.WDAlignRight)

	// Section 2 texts
	drawMacText("连接远程电脑", C.WDFontSection, ui.ColTextSecond, 26, 298, 180, 18, C.WDAlignLeft)
	drawMacText("右键管理设备 · 单击填密码 · 双击直连", C.WDFontCaption, ui.ColTextMuted, 300, 298, 274, 18, C.WDAlignRight)

	if len(peers) == 0 {
		drawMacText("正在自动搜索同一局域网内开启服务的其他电脑…", C.WDFontBody, ui.ColTextMuted, 34, 332, 532, 124, C.WDAlignCenter)
	} else {
		for _, r := range visRows {
			titleCol := ui.ColTextPrimary
			addrCol := ui.ColTextSecond
			chevCol := ui.ColBlue
			if !r.peer.Online {
				titleCol = ui.ColTextMuted
				addrCol = ui.ColTextMuted
				chevCol = ui.ColTextMuted
			}
			drawMacText(r.peer.Title, C.WDFontBodyBold, titleCol, 76, float64(r.ry), r.nameWidth, 36, C.WDAlignLeft)
			if r.tagText != "" {
				drawMacText(r.tagText, C.WDFontCaption, r.tagFg, 286, float64(r.ry+8), 62, 20, C.WDAlignCenter)
			}
			drawMacText(r.peer.Addr, C.WDFontMono, addrCol, 352, float64(r.ry), 183, 36, C.WDAlignRight)
			drawMacText("›", C.WDFontBodyBold, chevCol, 538, float64(r.ry-1), 16, 36, C.WDAlignCenter)
		}
	}
	drawMacText(btnLabel, C.WDFontBodyBold, ui.ColCard, 436, 472, 130, 36, C.WDAlignCenter)

	// Section 3 texts
	drawMacText("运行动态", C.WDFontSection, ui.ColTextSecond, 38, 547, 120, 20, C.WDAlignLeft)
	qFg := ui.ColTextSecond
	if hoverHit == hitQuit || pressHit == hitQuit {
		qFg = ui.ColBlue
	}
	drawMacText("隐藏到托盘", C.WDFontCaption, qFg, 482, 545, 82, 24, C.WDAlignCenter)

	start := max(0, len(logs)-3)
	for i, line := range logs[start:] {
		col := ui.ColTextSecond
		if start+i == len(logs)-1 {
			col = ui.ColTextPrimary
		}
		drawMacText(line, C.WDFontCaption, col, 38, float64(573+i*20), 524, 19, C.WDAlignLeft)
	}
}

// ---- Mouse & Input Events on Canvas ----

//export goLauncherMouseMove
func goLauncherMouseMove(lx, ly C.int) C.int {
	if gApp == nil {
		return 0
	}
	h := gApp.hitTest(int(lx), int(ly))
	gApp.mu.Lock()
	changed := h != gApp.hoverHit
	gApp.hoverHit = h
	gApp.mu.Unlock()
	if changed {
		C.wd_ui_invalidate()
	}
	return C.int(h)
}

//export goLauncherMouseLeave
func goLauncherMouseLeave() {
	if gApp == nil {
		return
	}
	gApp.mu.Lock()
	changed := gApp.hoverHit != hitNone || gApp.pressHit != hitNone
	gApp.hoverHit, gApp.pressHit = hitNone, hitNone
	gApp.mu.Unlock()
	if changed {
		C.wd_ui_invalidate()
	}
}

//export goLauncherMouseDown
func goLauncherMouseDown(lx, ly C.int) {
	if gApp == nil {
		return
	}
	h := gApp.hitTest(int(lx), int(ly))
	gApp.mu.Lock()
	gApp.pressHit = h
	gApp.mu.Unlock()
	C.wd_ui_invalidate()
}

//export goLauncherMouseUp
func goLauncherMouseUp(lx, ly C.int) {
	if gApp == nil {
		return
	}
	h := gApp.hitTest(int(lx), int(ly))
	gApp.mu.Lock()
	pressed := gApp.pressHit
	gApp.pressHit = hitNone
	gApp.mu.Unlock()
	C.wd_ui_invalidate()
	if h != hitNone && h == pressed {
		gApp.activateHit(h)
	}
}

//export goLauncherRightClick
func goLauncherRightClick(lx, ly C.int) {
	if gApp == nil {
		return
	}
	h := gApp.hitTest(int(lx), int(ly))
	if h >= hitHostRowBase {
		idx := h - hitHostRowBase
		go gApp.showPeerContextMenu(idx)
	}
}

//export goLauncherScroll
func goLauncherScroll(delta C.int) {
	if gApp == nil {
		return
	}
	gApp.mu.Lock()
	n := len(gApp.peers)
	changed := false
	if n > 3 {
		if int(delta) < 0 && gApp.scrollOff < n-3 {
			gApp.scrollOff++
			changed = true
		} else if int(delta) > 0 && gApp.scrollOff > 0 {
			gApp.scrollOff--
			changed = true
		}
	}
	gApp.mu.Unlock()
	if changed {
		C.wd_ui_invalidate()
	}
}

func (a *appState) activateHit(h int) {
	switch {
	case h == hitHostToggle:
		a.mu.Lock()
		on := a.srv != nil
		a.mu.Unlock()
		go func() {
			if on {
				a.stopHost()
			} else {
				a.startHost(true)
			}
		}()
	case h == hitCopyIP:
		a.mu.Lock()
		port := a.activePortLocked()
		a.mu.Unlock()
		addr := fmt.Sprintf("%s:%d", primaryIP(), port)
		if mac.CopyText(addr) {
			a.logf("已复制本机地址 %s 到剪贴板", addr)
		}
	case h == hitRandomPw:
		pw := config.RandomPassword()
		a.mu.Lock()
		a.cfg.Password = pw
		_ = a.cfg.Save()
		srv := a.srv
		a.mu.Unlock()
		if srv != nil {
			srv.SetPassword(pw)
		}
		a.setFieldText(1, pw)
		a.logf("已生成新随机访问密码并实时同步")
	case h == hitAutostart:
		a.toggleAutostart()
	case h == hitElevate:
		go a.requestMissingPerm(false)
	case h == hitOpenInbox:
		a.openInbox()
	case h == hitConnect:
		addr, pw := a.getConnectInputs()
		a.connect(addr, pw)
	case h == hitQuit:
		C.wd_ui_hide_launcher()
	case h == hitRenameSelf:
		go a.promptRenameSelf()
	case h == hitCheckUpdate:
		a.checkForUpdates(true)
	case h >= hitHostRowBase:
		idx := h - hitHostRowBase
		a.mu.Lock()
		var picked *ui.PeerRow
		if idx >= 0 && idx < len(a.peers) {
			cp := a.peers[idx]
			picked = &cp
		}
		now := time.Now()
		dbl := idx == a.lastClickIdx && now.Sub(a.lastClick) < 450*time.Millisecond
		a.lastClick, a.lastClickIdx = now, idx
		a.selectedIdx = idx
		a.mu.Unlock()

		if picked != nil {
			a.setFieldText(2, picked.Addr)
			a.applySavedPasswordForPeer(picked.DeviceID, picked.Addr, picked.RawName)
			C.wd_ui_invalidate()
			if dbl {
				_, pw := a.getConnectInputs()
				if pw == "" {
					a.mu.Lock()
					if saved, ok := a.cfg.LookupPasswordWithID(picked.DeviceID, picked.Addr, picked.RawName); ok {
						pw = saved
					}
					a.mu.Unlock()
				}
				a.connect(picked.Addr, pw)
			}
		}
	}
}

func (a *appState) promptTextDialog(title, msg, initial string) (string, bool) {
	ct := C.CString(title)
	cm := C.CString(msg)
	ci := C.CString(initial)
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cm))
	defer C.free(unsafe.Pointer(ci))
	var outC *C.char
	ok := C.wd_ui_prompt_text(ct, cm, ci, &outC) != 0
	var res string
	if outC != nil {
		res = C.GoString(outC)
		C.free(unsafe.Pointer(outC))
	}
	return res, ok
}

func (a *appState) promptRenameSelf() {
	a.mu.Lock()
	cur := a.cfg.EffectiveDeviceName(hostname())
	a.mu.Unlock()
	val, ok := a.promptTextDialog("设置本机设备名称", "输入本机在局域网列表与被控端显示的名称（留空恢复系统主机名）：", cur)
	if !ok {
		return
	}
	a.mu.Lock()
	a.cfg.DeviceName = strings.TrimSpace(val)
	_ = a.cfg.Save()
	eff := a.cfg.EffectiveDeviceName(hostname())
	srv := a.srv
	a.mu.Unlock()

	if srv != nil {
		srv.SetName(eff)
		a.restartLocalDiscovery()
	}
	a.logf("本机显示名称已更新为「%s」", eff)
	C.wd_ui_invalidate()
}

func (a *appState) showPeerContextMenu(idx int) {
	a.mu.Lock()
	if idx < 0 || idx >= len(a.peers) {
		a.mu.Unlock()
		return
	}
	p := a.peers[idx]
	a.selectedIdx = idx
	a.mu.Unlock()

	a.setFieldText(2, p.Addr)
	a.applySavedPasswordForPeer(p.DeviceID, p.Addr, p.RawName)
	C.wd_ui_invalidate()

	b2i := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	spec := strings.Join([]string{
		fmt.Sprintf("1\t0\t0\t连接远程桌面"),
		fmt.Sprintf("2\t%d\t0\t断开当前远控", b2i(!p.Controlling)),
		fmt.Sprintf("3\t0\t0\t修改设备备注名…"),
		"-",
		fmt.Sprintf("4\t0\t0\t远程重启该电脑…"),
		fmt.Sprintf("5\t0\t0\t远程关机该电脑…"),
		"-",
		fmt.Sprintf("6\t%d\t0\t忘记已保存的密码", b2i(!p.HasPassword)),
		fmt.Sprintf("7\t%d\t0\t从列表中移除离线记录", b2i(p.Online)),
	}, "\n")
	cs := C.CString(spec)
	cmd := int(C.wd_ui_popup_menu(cs))
	C.free(unsafe.Pointer(cs))

	switch cmd {
	case 1:
		_, pw := a.getConnectInputs()
		a.connect(p.Addr, pw)
	case 2:
		if disconnectMacViewerByAddr(p.Addr) {
			a.logf("已断开与「%s」的远程控制连接", p.Title)
			a.rebuildPeerRows()
			C.wd_ui_invalidate()
		}
	case 3:
		raw := p.RawName
		if raw == "" {
			raw = p.Addr
		}
		val, ok := a.promptTextDialog("修改设备备注名", fmt.Sprintf("为「%s (%s)」设置备注名称（留空恢复原名）：", raw, p.Addr), p.Remark)
		if ok {
			a.mu.Lock()
			a.cfg.SetPeerRemark(p.DeviceID, p.Addr, p.RawName, val)
			_ = a.cfg.Save()
			a.mu.Unlock()
			a.rebuildPeerRows()
			refreshMacViewerTitles()
			C.wd_ui_invalidate()
		}
	case 4:
		a.confirmAndSendPower(p, "reboot", "重启")
	case 5:
		a.confirmAndSendPower(p, "shutdown", "关机")
	case 6:
		a.mu.Lock()
		a.cfg.ForgetPeerPassword(p.DeviceID, p.Addr, p.RawName)
		_ = a.cfg.Save()
		a.autoPwForAddr = ""
		a.mu.Unlock()
		a.setFieldText(3, "")
		a.rebuildPeerRows()
		a.logf("已忘记「%s」的保存密码", p.Title)
		C.wd_ui_invalidate()
	case 7:
		a.mu.Lock()
		a.cfg.RemovePeer(p.DeviceID, p.Addr, p.RawName)
		_ = a.cfg.Save()
		a.mu.Unlock()
		a.rebuildPeerRows()
		C.wd_ui_invalidate()
	}
}

func (a *appState) confirmAndSendPower(p ui.PeerRow, action, actLabel string) {
	a.mu.Lock()
	pw, ok := a.cfg.LookupPasswordWithID(p.DeviceID, p.Addr, p.RawName)
	selfName := a.cfg.EffectiveDeviceName(hostname())
	a.mu.Unlock()
	if !ok || pw == "" {
		_, pw = a.getConnectInputs()
		pw = strings.TrimSpace(pw)
	}
	if pw == "" {
		entered, ok := a.promptTextDialog("输入访问密码", fmt.Sprintf("请输入「%s」的远程访问密码以执行%s：", p.Title, actLabel), "")
		if !ok || strings.TrimSpace(entered) == "" {
			return
		}
		pw = strings.TrimSpace(entered)
	}
	warn := fmt.Sprintf("确定要远程%s「%s (%s)」吗？", actLabel, p.Title, p.Addr)
	if action == "shutdown" {
		warn += "\n\n注意：关机后无法直接远程开机（除非已配置主板网络唤醒）。"
	}
	if !a.choiceDialog("远程"+actLabel+"确认", warn, "确认"+actLabel, "取消") {
		return
	}
	go func() {
		if err := viewer.SendPowerCommand(p.Addr, pw, action, selfName); err != nil {
			a.logf("向「%s」发送远程%s失败: %v", p.Title, actLabel, err)
			return
		}
		a.logf("✓ 已向「%s」发送远程%s指令", p.Title, actLabel)
	}()
}

func (a *appState) toggleAutostart() {
	a.mu.Lock()
	next := !a.autoOn
	a.mu.Unlock()
	if err := mac.SetAutostart(next); err != nil {
		a.alert(AppName, "设置开机自动启动失败："+err.Error(), true)
		return
	}
	a.mu.Lock()
	a.autoOn = mac.AutostartEnabled()
	a.mu.Unlock()
	if next {
		a.logf("已开启开机自动启动 — 登录后自动驻留状态栏待命")
	} else {
		a.logf("已关闭开机自动启动")
	}
	a.syncTrayAndRedraw()
}

func (a *appState) choiceDialog(title, msg, btn1, btn2 string) bool {
	ct := C.CString(title)
	cm := C.CString(msg)
	cb1 := C.CString(btn1)
	cb2 := C.CString(btn2)
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cm))
	defer C.free(unsafe.Pointer(cb1))
	defer C.free(unsafe.Pointer(cb2))
	return C.wd_ui_choice(ct, cm, cb1, cb2) != 0
}

func (a *appState) choice3Dialog(title, msg, btn1, btn2, btn3 string) int {
	ct := C.CString(title)
	cm := C.CString(msg)
	cb1 := C.CString(btn1)
	cb2 := C.CString(btn2)
	cb3 := C.CString(btn3)
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cm))
	defer C.free(unsafe.Pointer(cb1))
	defer C.free(unsafe.Pointer(cb2))
	defer C.free(unsafe.Pointer(cb3))
	return int(C.wd_ui_choice3(ct, cm, cb1, cb2, cb3))
}

func (a *appState) releaseLock() {
	a.mu.Lock()
	f := a.lockFile
	a.lockFile = nil
	a.mu.Unlock()
	if f != nil {
		_ = f.Close()
	}
}

func (a *appState) markPermissionsGranted() {
	a.mu.Lock()
	h := a.curBinHash
	changed := false
	a.screenPerm = true
	a.inputPerm = true
	a.stalePermAfterUpgrade = false
	if !a.cfg.MacPermEverGranted {
		a.cfg.MacPermEverGranted = true
		changed = true
	}
	if h != "" && a.cfg.MacLastBinHash != h {
		a.cfg.MacLastBinHash = h
		changed = true
	}
	if a.cfg.MacUpgradeNotifiedHash != "" {
		a.cfg.MacUpgradeNotifiedHash = ""
		changed = true
	}
	if changed {
		_ = a.cfg.Save()
	}
	a.mu.Unlock()
	a.syncTrayAndRedraw()
}

func quitForRelaunch() {
	// Fallback exit ensures the OS releases whitedesk.lock even if AppKit termination stalls.
	time.AfterFunc(2500*time.Millisecond, func() { os.Exit(0) })
	C.wd_ui_quit()
}

func (a *appState) relaunchApp() {
	if err := mac.SpawnRelaunch(); err != nil {
		a.alert(AppName, "自动重启失败："+err.Error()+"\n\n请手动退出 WhiteDesk 后重新打开。", true)
		return
	}
	quitForRelaunch()
}

func (a *appState) requestMissingPerm(forceReset bool) {
	a.mu.Lock()
	if a.reqPermBusy {
		a.mu.Unlock()
		return
	}
	a.reqPermBusy = true
	a.askedSCKPerm = true
	stale := a.stalePermAfterUpgrade
	askedBefore := a.cfg.MacPermAsked || a.cfg.MacPermEverGranted
	if !a.cfg.MacPermAsked {
		a.cfg.MacPermAsked = true
		_ = a.cfg.Save()
	}
	a.mu.Unlock()

	go func() {
		defer func() {
			a.mu.Lock()
			a.reqPermBusy = false
			a.mu.Unlock()
		}()

		sp := mac.HasScreenPermission() || mac.ProbeScreenPermission()
		ip := mac.HasInputPermission()
		if sp && ip {
			a.markPermissionsGranted()
			a.logf("✓ 屏幕录制与辅助功能权限均已生效")
			return
		}

		var missing []string
		if !sp {
			missing = append(missing, "屏幕录制")
		}
		if !ip {
			missing = append(missing, "辅助功能（键鼠控制）")
		}

		needReset := forceReset
		if !forceReset && (stale || askedBefore) {
			msg := fmt.Sprintf(
				"当前版本缺少对新二进制包生效的权限：%s。\n\n"+
					"为什么系统设置里开关还是开着，软件却依然提示要权限？\n"+
					"开源版未使用付费 Apple 开发者证书公证，每次替换 WhiteDesk.app 更新包后，macOS 会按程序签名哈希重新校验权限；系统设置界面虽然继续显示旧记录“已开启”，但实际并未对当前新版生效。\n\n"+
					"请点击【清理旧记录并重新授权】刷新系统记录并重新勾选；如果您刚刚已在系统设置中删除旧项并重新勾选，可点击【我已开启，立即重启】。",
				strings.Join(missing, "、"),
			)
			choice := a.choice3Dialog("需要重新激活新版 WhiteDesk 权限", msg, "清理旧记录并重新授权", "我已开启，立即重启", "取消")
			switch choice {
			case 3:
				return
			case 2:
				sp2 := mac.HasScreenPermission() || mac.ProbeScreenPermission()
				ip2 := mac.HasInputPermission()
				if sp2 && ip2 {
					a.markPermissionsGranted()
					a.logf("✓ 权限已直接生效")
					return
				}
				a.relaunchApp()
				return
			case 1:
				needReset = true
			}
		}

		var resetErrs []string
		if !sp && needReset {
			if err := mac.ResetTCCPermission("ScreenCapture"); err != nil {
				resetErrs = append(resetErrs, err.Error())
			}
		}
		if !ip && needReset {
			if err := mac.ResetTCCPermission("Accessibility"); err != nil {
				resetErrs = append(resetErrs, err.Error())
			}
		}

		if !sp {
			a.logf("正在向 macOS 请求屏幕录制权限…")
			granted, fastDenied := mac.RequestScreenPermission()
			if granted {
				sp = true
				a.logf("✓ 屏幕录制权限已成功开启")
			} else {
				if fastDenied && !needReset {
					_ = mac.ResetTCCPermission("ScreenCapture")
					if ok, _ := mac.RequestScreenPermission(); ok {
						sp = true
						a.logf("✓ 屏幕录制权限已刷新并开启")
					}
				}
				if !sp {
					mac.OpenScreenSettings()
					a.logf("请在【录屏与系统录音】中重新开启 WhiteDesk（如开关已存在请先点「-」移除再添加）")
				}
			}
		}

		ip = mac.HasInputPermission()
		if !ip {
			mac.RequestInputPermission()
			a.logf("请在【辅助功能】中重新勾选 WhiteDesk（如旧开关无效请选中点「-」删除后再重新勾选）")
		}

		time.Sleep(350 * time.Millisecond)
		if !sp {
			sp = mac.HasScreenPermission() || mac.ProbeScreenPermission()
		}
		ip = mac.HasInputPermission()
		if len(resetErrs) > 0 && (!sp || !ip) {
			a.logf("提示：系统限制自动清除旧 TCC 记录（%s），可在系统设置点「-」删除旧项后重勾并重启本应用", strings.Join(resetErrs, "; "))
		}

		if sp && ip {
			a.markPermissionsGranted()
		} else {
			a.mu.Lock()
			a.screenPerm = sp
			a.inputPerm = ip
			a.mu.Unlock()
			a.syncTrayAndRedraw()
		}
	}()
}

func (a *appState) syncUpdateMenus() {
	a.mu.Lock()
	autoI, suppI := C.int(0), C.int(0)
	if a.cfg.AutoCheckUpdateEnabled() {
		autoI = 1
	}
	if a.cfg.SuppressUpdatePrompt {
		suppI = 1
	}
	a.mu.Unlock()
	C.wd_ui_set_update_menu_state(autoI, suppI)
}

func (a *appState) startAutoUpdateCheck() {
	go func() {
		time.Sleep(2500 * time.Millisecond)
		a.mu.Lock()
		enabled := a.cfg.AutoCheckUpdateEnabled() && !a.cfg.SuppressUpdatePrompt
		a.mu.Unlock()
		if enabled {
			a.checkForUpdates(false)
		}
	}()
}

func (a *appState) checkForUpdates(manual bool) {
	a.mu.Lock()
	if a.checkingUpdate || a.updating {
		a.mu.Unlock()
		return
	}
	a.checkingUpdate = true
	a.mu.Unlock()
	C.wd_ui_invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		info, hasUpdate, err := updater.CheckLatest(ctx, config.AppVersion)
		cancel()

		a.mu.Lock()
		a.checkingUpdate = false
		if err == nil && info != nil {
			if hasUpdate {
				a.availUpdate = info
			} else {
				a.availUpdate = nil
			}
		}
		suppressAuto := !manual && a.cfg.SuppressUpdatePrompt
		dialogBusy := a.updateDialogOpen
		a.mu.Unlock()
		C.wd_ui_invalidate()

		if err != nil {
			if manual {
				a.logf("检查更新失败：%v", err)
				a.alert(AppName+" — 检查更新失败", "无法连接到 GitHub 获取最新版本信息："+err.Error()+"\n\n请检查网络连接或代理设置后重试。", true)
			}
			return
		}
		if !hasUpdate {
			if manual {
				a.logf("当前已是最新版本 v%s", config.AppVersion)
				a.showUpdateDialog(info, false)
			}
			return
		}
		a.logf("发现新版本 v%s（当前 v%s）", info.Version, config.AppVersion)
		if suppressAuto || dialogBusy {
			return
		}
		a.showUpdateDialog(info, true)
	}()
}

func (a *appState) showUpdateDialog(info *updater.ReleaseInfo, hasUpdate bool) {
	a.mu.Lock()
	if a.updateDialogOpen {
		a.mu.Unlock()
		return
	}
	a.updateDialogOpen = true
	prevAuto := a.cfg.AutoCheckUpdateEnabled()
	prevSupp := a.cfg.SuppressUpdatePrompt
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.updateDialogOpen = false
		a.mu.Unlock()
	}()

	title := "当前已是最新版本"
	subtitle := fmt.Sprintf("当前版本：v%s（GitHub 最新：%s）", config.AppVersion, info.TagName)
	notes := info.Notes
	primary := ""
	secondary := "关闭"
	if hasUpdate {
		title = fmt.Sprintf("发现新版本 v%s", info.Version)
		pub := ""
		if info.PublishedAt != "" {
			pub = " · 发布于 " + info.PublishedAt
		}
		subtitle = fmt.Sprintf("当前版本 v%s  →  最新版本 v%s%s", config.AppVersion, info.Version, pub)
		primary = "立即更新"
		secondary = "稍后再说"
	}

	autoC, suppC := C.int(0), C.int(0)
	if prevAuto {
		autoC = 1
	}
	if prevSupp {
		suppC = 1
	}
	ct := C.CString(title)
	cs := C.CString(subtitle)
	cn := C.CString(notes)
	cp := C.CString(primary)
	csec := C.CString(secondary)
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cs))
	defer C.free(unsafe.Pointer(cn))
	defer C.free(unsafe.Pointer(cp))
	defer C.free(unsafe.Pointer(csec))

	updateClicked := C.wd_ui_update_dialog(ct, cs, cn, cp, csec, &autoC, &suppC) != 0
	newAuto := autoC != 0
	newSupp := suppC != 0
	if newAuto != prevAuto || newSupp != prevSupp {
		a.mu.Lock()
		a.cfg.SetAutoCheckUpdate(newAuto)
		a.cfg.SuppressUpdatePrompt = newSupp
		_ = a.cfg.Save()
		a.mu.Unlock()
		a.syncUpdateMenus()
		a.logf("已更新检查设置：启动自动检查=%v，不提示更新=%v", newAuto, newSupp)
	}

	if updateClicked {
		go a.performInAppUpdate(info)
	}
}

func (a *appState) openReleasePageFallback(info *updater.ReleaseInfo) {
	target := updater.ReleasesPageURL
	if info != nil && updater.SafeHTTPURL(info.ReleaseURL) {
		target = info.ReleaseURL
	}
	cu := C.CString(target)
	C.wd_ui_open_url(cu)
	C.free(unsafe.Pointer(cu))
}

func (a *appState) setProgressUI(msg string, pct int) {
	a.mu.Lock()
	a.updatePct = pct
	a.mu.Unlock()
	cm := C.CString(msg)
	C.wd_ui_progress_set(cm, C.int(pct))
	C.free(unsafe.Pointer(cm))
	C.wd_ui_invalidate()
}

func (a *appState) performInAppUpdate(info *updater.ReleaseInfo) {
	a.mu.Lock()
	if a.updating {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.updating = true
	a.updatePct = -1
	a.updateCancel = cancel
	a.mu.Unlock()

	ct := C.CString("正在更新 WhiteDesk v" + info.Version)
	cm := C.CString("正在准备下载更新包…")
	C.wd_ui_progress_open(ct, cm)
	C.free(unsafe.Pointer(ct))
	C.free(unsafe.Pointer(cm))
	C.wd_ui_invalidate()

	progClosed := false
	closeProg := func() {
		if !progClosed {
			progClosed = true
			C.wd_ui_progress_close()
		}
	}
	defer func() {
		cancel()
		closeProg()
		a.mu.Lock()
		a.updating = false
		a.updatePct = 0
		a.updateCancel = nil
		a.mu.Unlock()
		C.wd_ui_invalidate()
	}()

	a.logf("正在应用内下载并安装 WhiteDesk v%s…", info.Version)
	prep, err := updater.Prepare(ctx, info, a.setProgressUI)
	if err != nil {
		closeProg()
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			a.logf("已取消更新")
			return
		}
		a.logf("自动更新失败：%v", err)
		if a.choiceDialog("自动更新失败", fmt.Sprintf("应用内更新失败：%v\n\n是否改用浏览器前往 GitHub 下载页手动下载？", err), "前往手动下载", "关闭") {
			a.openReleasePageFallback(info)
		}
		return
	}

	a.setProgressUI("正在替换应用并准备重启…", 99)
	if err := prep.ApplyAndRelaunch(nil); err != nil {
		prep.Cleanup()
		closeProg()
		a.logf("替换应用失败：%v", err)
		if a.choiceDialog("安装更新失败", fmt.Sprintf("替换应用时出错：%v\n\n是否改用浏览器前往 GitHub 下载页？", err), "前往手动下载", "关闭") {
			a.openReleasePageFallback(info)
		}
		return
	}

	closeProg()
	a.logf("✓ 已更新到 v%s，正在自动重启…", info.Version)
	quitForRelaunch()
}

//export goLauncherCancelUpdate
func goLauncherCancelUpdate() {
	if gApp == nil {
		return
	}
	gApp.mu.Lock()
	cancel := gApp.updateCancel
	gApp.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *appState) openInbox() {
	a.mu.Lock()
	dir := a.cfg.InboxDir
	a.mu.Unlock()
	_ = os.MkdirAll(dir, 0o755)
	cs := C.CString(dir)
	C.wd_ui_open_folder(cs)
	C.free(unsafe.Pointer(cs))
}

// ---- Host Lifecycle & LAN Discovery ----

func (a *appState) startHost(interactive bool) {
	a.mu.Lock()
	if a.srv != nil {
		a.mu.Unlock()
		a.syncTrayAndRedraw()
		return
	}
	pw := strings.TrimSpace(a.cfg.Password)
	port := a.cfg.Port
	inbox := a.cfg.InboxDir
	a.mu.Unlock()

	if len(pw) < 4 {
		if interactive {
			a.alert(AppName, "访问密码至少需要 4 个字符。", true)
		}
		a.syncTrayAndRedraw()
		return
	}

	host.CleanTemp(config.TempDir())
	clip, err := mac.NewClipboard()
	if err != nil {
		a.logf("剪贴板同步不可用：%v", err)
	}

	var srv *host.Server
	inj := mac.Injector{
		OnBlocked: func() {
			if srv != nil {
				srv.NotifyNotice("⚠ 被控 Mac 尚未授予“辅助功能”控制权限：请在 Mac 主界面点击橙色按钮授权")
			}
		},
	}
	srv = &host.Server{
		Password:     pw,
		Name:         a.cfg.EffectiveDeviceName(hostname()),
		DeviceID:     a.cfg.DeviceID,
		InboxDir:     inbox,
		TempDir:      config.TempDir(),
		Elevated:     true,
		Screen:       mac.Screen{},
		Input:        inj,
		DropResolver: mac.ResolveDropFolder,
		WakeDisplay:  mac.WakeDisplay,
		PowerAction:  mac.SystemPowerAction,
		Logf:         a.logf,
		OnClients: func(n int) {
			a.mu.Lock()
			a.clients = n
			a.mu.Unlock()
			mac.KeepSystemAwake(n > 0)
			a.syncTrayAndRedraw()
		},
		OnControllers: func(names []string) {
			a.mu.Lock()
			a.controllers = append([]string(nil), names...)
			a.mu.Unlock()
			a.syncTrayAndRedraw()
		},
	}
	if clip != nil {
		srv.Clip = clip
	}

	boundPort, listenErr := srv.ListenAuto(port)
	if listenErr != nil {
		if clip != nil {
			clip.Close()
		}
		if interactive {
			a.alert(AppName, fmt.Sprintf("无法监听端口 %d 及备用端口：%v\n请检查防火墙或端口占用情况。", port, listenErr), true)
		}
		a.syncTrayAndRedraw()
		return
	}

	a.mu.Lock()
	a.srv = srv
	a.activePort = boundPort
	a.clip = clip
	a.cfg.HostEnabled = true
	_ = a.cfg.Save()
	a.mu.Unlock()

	a.restartLocalDiscovery()
	if boundPort != port {
		a.logf("端口 %d 已被本机其他程序（如 Clash 等代理软件）占用，已自动切换至端口 %d", port, boundPort)
	}
	a.logf("被控服务已启动 — 本机地址 %s:%d", primaryIP(), boundPort)
	a.syncTrayAndRedraw()
}

func (a *appState) restartLocalDiscovery() {
	a.mu.Lock()
	if a.cancelDisc != nil {
		a.cancelDisc()
		a.cancelDisc = nil
	}
	if a.srv == nil {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancelDisc = cancel
	id := a.cfg.DeviceID
	nm := a.cfg.EffectiveDeviceName(hostname())
	port := a.activePortLocked()
	a.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("discovery respond panic: %v\n%s", r, debug.Stack())
			}
		}()
		if err := discovery.RespondWithID(ctx, id, nm, port); err != nil {
			a.logf("自动发现广播不可用（%v），可手动输入 IP 连接", err)
		}
	}()
}

func (a *appState) stopHost() {
	a.mu.Lock()
	srv := a.srv
	clip := a.clip
	cancel := a.cancelDisc
	a.srv = nil
	a.clip = nil
	a.cancelDisc = nil
	a.clients = 0
	a.controllers = nil
	a.cfg.HostEnabled = false
	_ = a.cfg.Save()
	a.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if srv != nil {
		srv.Close()
	}
	if clip != nil {
		clip.Close()
	}
	mac.KeepSystemAwake(false)
	a.logf("被控服务已暂停")
	a.syncTrayAndRedraw()
}

func (a *appState) discoveryLoop() {
	for {
		live, err := discovery.Browse(900 * time.Millisecond)
		now := time.Now()
		if err == nil {
			a.tracker.RecordBrowse(live, now)
		}
		rows := a.tracker.BuildRows(a.cfg, discovery.LocalIPv4(), activeMacViewerAddrs(), now)
		a.mu.Lock()
		changed := len(rows) != len(a.peers)
		if !changed {
			for i := range rows {
				if rows[i] != a.peers[i] {
					changed = true
					break
				}
			}
		}
		if changed {
			a.peers = rows
			if a.scrollOff > max(0, len(rows)-3) {
				a.scrollOff = max(0, len(rows)-3)
			}
		}
		a.mu.Unlock()
		if changed {
			C.wd_ui_invalidate()
		}
		time.Sleep(2500 * time.Millisecond)
	}
}

func (a *appState) connect(rawAddr, pw string) {
	trimmed := strings.TrimSpace(rawAddr)
	_, _, hadExplicitPort := net.SplitHostPort(trimmed)
	addr := config.NormalizePeerAddr(trimmed)
	if addr == "" {
		a.alert(AppName, "请输入对方电脑的 IP 地址，或在上方列表中选择设备。", false)
		return
	}
	a.mu.Lock()
	if a.connecting {
		a.mu.Unlock()
		return
	}
	// If user entered a bare IP and discovery already knows this host on a fallback port (e.g. 7892), use it.
	if hadExplicitPort != nil {
		if ipOnly, _, err := net.SplitHostPort(addr); err == nil {
			for _, p := range a.peers {
				if p.Online {
					if pip, _, err2 := net.SplitHostPort(p.Addr); err2 == nil && strings.EqualFold(pip, ipOnly) {
						addr = p.Addr
						break
					}
				}
			}
		}
	}
	if pw == "" {
		if saved, ok := a.cfg.LookupPassword(addr, ""); ok {
			pw = saved
			a.autoPwForAddr = addr
		}
	}
	a.connecting = true
	mode, fps := a.cfg.Mode, a.cfg.FPS
	autoLim := int64(a.cfg.AutoFileLimitMB) << 20
	a.mu.Unlock()

	if pw != "" {
		a.setFieldText(3, pw)
	}
	C.wd_ui_invalidate()
	host.CleanTemp(config.TempDir())

	v := newMacViewer(a.cfg, addr, pw)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("connect panic: %v\n%s", r, debug.Stack())
			}
			a.mu.Lock()
			a.connecting = false
			a.mu.Unlock()
			C.wd_ui_invalidate()
		}()

		dialOpt := viewer.Options{
			Addr:       addr,
			Password:   pw,
			ClientName: a.cfg.EffectiveDeviceName(hostname()),
			ClientID:   a.cfg.DeviceID,
			Video:      proto.VideoSettings{Monitor: -1, Mode: mode, FPS: fps},
			TempDir:    config.TempDir(),
			AutoLimit:  autoLim,
			Clip:       v.clip,
		}
		sess, err := viewer.Connect(dialOpt, v.callbacks())
		// If user entered a bare IP and default port 7890 failed (e.g. remote runs Clash on 7890),
		// transparently try WhiteDesk's primary fallback port 7892.
		if err != nil && !errors.Is(err, proto.ErrBadPassword) && hadExplicitPort != nil {
			if hostIP, portStr, splitErr := net.SplitHostPort(addr); splitErr == nil && portStr == strconv.Itoa(config.DefaultPort) {
				alt := net.JoinHostPort(hostIP, "7892")
				dialOpt.Addr = alt
				if s2, e2 := viewer.ConnectQuick(dialOpt, v.callbacks(), 1800*time.Millisecond); e2 == nil && s2 != nil {
					addr = alt
					v.addr = alt
					sess, err = s2, nil
				} else if errors.Is(e2, proto.ErrBadPassword) {
					addr = alt
					err = e2
				}
			}
		}
		if err != nil {
			v.discard()
			msg := err.Error()
			if errors.Is(err, proto.ErrBadPassword) {
				msg = "密码错误，请输入被控电脑上显示的访问密码。"
			} else {
				msg = fmt.Sprintf("无法连接到 %s：%v\n\n请确认：\n1. 对方电脑已打开“允许远程控制本机”开关\n2. 两台电脑在同一局域网且 IP 正确", addr, msg)
			}
			a.alert(AppName, msg, true)
			return
		}

		a.mu.Lock()
		a.cfg.RememberPeerWithID(sess.Host.DeviceID, addr, sess.Host.Name, pw)
		_ = a.cfg.Save()
		a.autoPwForAddr = addr
		disp := sess.Host.Name
		if rem := a.cfg.LookupRemark(sess.Host.DeviceID, addr, sess.Host.Name); rem != "" {
			disp = rem
		}
		a.mu.Unlock()
		a.rebuildPeerRows()
		C.wd_ui_invalidate()

		a.logf("已连接到 %s (%s)", disp, addr)
		v.open(sess)
	}()
}

// ---- Text Field & Tray Callbacks ----

//export goLauncherOnPwChanged
func goLauncherOnPwChanged(newPw *C.char) {
	if gApp == nil || newPw == nil {
		return
	}
	pw := strings.TrimSpace(C.GoString(newPw))
	if len(pw) < 4 {
		return
	}
	gApp.mu.Lock()
	gApp.cfg.Password = pw
	_ = gApp.cfg.Save()
	srv := gApp.srv
	gApp.mu.Unlock()
	if srv != nil {
		srv.SetPassword(pw)
	}
}

//export goLauncherOnAddrChanged
func goLauncherOnAddrChanged(newAddr *C.char) {
	if gApp == nil || newAddr == nil {
		return
	}
	gApp.applySavedPasswordForAddr(C.GoString(newAddr), "")
}

//export goLauncherOnConnPwManualEdit
func goLauncherOnConnPwManualEdit() {
	if gApp == nil {
		return
	}
	gApp.mu.Lock()
	gApp.autoPwForAddr = ""
	gApp.mu.Unlock()
}

//export goLauncherOnSubmitConnect
func goLauncherOnSubmitConnect(addr *C.char, pw *C.char) {
	if gApp == nil {
		return
	}
	a, p := "", ""
	if addr != nil {
		a = C.GoString(addr)
	}
	if pw != nil {
		p = C.GoString(pw)
	}
	gApp.connect(a, p)
}

//export goLauncherOnTrayAction
func goLauncherOnTrayAction(action C.int) {
	if gApp == nil {
		return
	}
	switch int(action) {
	case 1:
		gApp.activateHit(hitHostToggle)
	case 2:
		gApp.toggleAutostart()
	case 3:
		gApp.openInbox()
	case 4:
		go func() {
			gApp.mu.Lock()
			needProbe := (gApp.askedSCKPerm || gApp.cfg.MacPermEverGranted) && !gApp.screenPerm && !gApp.reqPermBusy
			gApp.mu.Unlock()
			sp := mac.HasScreenPermission()
			if !sp && needProbe {
				sp = mac.ProbeScreenPermission()
			}
			ip := mac.HasInputPermission()
			if sp && ip {
				gApp.markPermissionsGranted()
				return
			}
			gApp.mu.Lock()
			changed := sp != gApp.screenPerm || ip != gApp.inputPerm
			gApp.screenPerm, gApp.inputPerm = sp, ip
			gApp.mu.Unlock()
			if changed {
				gApp.syncTrayAndRedraw()
			}
		}()
	case 5:
		gApp.checkForUpdates(true)
	case 6:
		gApp.mu.Lock()
		next := !gApp.cfg.AutoCheckUpdateEnabled()
		gApp.cfg.SetAutoCheckUpdate(next)
		_ = gApp.cfg.Save()
		gApp.mu.Unlock()
		gApp.syncUpdateMenus()
		if next {
			gApp.logf("已开启启动时自动检查更新")
		} else {
			gApp.logf("已关闭启动时自动检查更新")
		}
	case 7:
		gApp.mu.Lock()
		next := !gApp.cfg.SuppressUpdatePrompt
		gApp.cfg.SuppressUpdatePrompt = next
		_ = gApp.cfg.Save()
		gApp.mu.Unlock()
		gApp.syncUpdateMenus()
		if next {
			gApp.logf("已开启“不提示更新”（仍可点击检查更新手动查看）")
		} else {
			gApp.logf("已恢复新版本更新弹窗提示")
		}
	}
}

//export goLauncherOnWindowMoved
func goLauncherOnWindowMoved(x, y C.int) {
	if gApp == nil {
		return
	}
	gApp.mu.Lock()
	changed := !gApp.cfg.LauncherWin.Valid || gApp.cfg.LauncherWin.X != int(x) || gApp.cfg.LauncherWin.Y != int(y)
	if changed {
		gApp.cfg.LauncherWin = config.WindowBounds{X: int(x), Y: int(y), W: 600, H: 656, Valid: true}
	}
	gApp.mu.Unlock()
	if changed {
		_ = gApp.cfg.Save()
	}
}

//export goLauncherOnQuitApp
func goLauncherOnQuitApp() {
	closeAllMacViewers()
	if gApp != nil {
		gApp.mu.Lock()
		srv := gApp.srv
		clip := gApp.clip
		cancel := gApp.cancelDisc
		gApp.srv = nil
		gApp.clip = nil
		gApp.cancelDisc = nil
		gApp.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if srv != nil {
			srv.Close()
		}
		if clip != nil {
			clip.Close()
		}
		mac.KeepSystemAwake(false)
	}
}
