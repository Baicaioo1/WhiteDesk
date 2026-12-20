//go:build darwin && cgo

package uimac

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -mmacosx-version-min=12.3
#include <stdlib.h>
#include "cocoa_bridge.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"landesk/internal/config"
	"landesk/internal/host"
	"landesk/internal/mac"
	"landesk/internal/proto"
	"landesk/internal/viewer"
)

const (
	menuActMonitor    = 1
	menuActMode       = 2
	menuActFPS        = 3
	menuActCmdMode    = 4
	menuActFullscreen = 5
	menuActSendWinKey = 6
	menuActResetMods  = 7
	menuActOpenInbox  = 8
)

var (
	nextViewerID atomic.Int32
	viewersMu    sync.RWMutex
	macViewers   = map[int]*macViewer{}
)

type macViewer struct {
	id        int
	cfg       *config.Config
	addr      string
	password  string
	hostName  string
	hostDevID string
	sess      *viewer.Session
	clip      *mac.Clipboard
	sink      *mac.H264Sink

	mu           sync.Mutex
	opened       bool
	sized        bool
	userClosing  bool
	reconnecting bool
	reconCancel  context.CancelFunc
	stopTick     chan struct{}

	held    map[uint16]mac.WinKey
	buttons [5]bool
	lastX   int
	lastY   int

	frames    atomic.Int64
	fps       int64
	paintSum  float64
	paintN    int
	paintMs   float64
	hostStats proto.Stats
	decodeMs  float64
	status    string
	statusAt  time.Time
}

func newMacViewer(cfg *config.Config, addr, pw string) *macViewer {
	id := int(nextViewerID.Add(1))
	v := &macViewer{
		id:       id,
		cfg:      cfg,
		addr:     addr,
		password: pw,
		held:     map[uint16]mac.WinKey{},
		lastX:    -1,
		stopTick: make(chan struct{}),
	}
	if c, err := mac.NewClipboard(); err == nil {
		v.clip = c
	}
	return v
}

func (v *macViewer) discard() {
	if v.clip != nil {
		v.clip.Close()
		v.clip = nil
	}
}

func getMacViewer(id int) *macViewer {
	viewersMu.RLock()
	v := macViewers[id]
	viewersMu.RUnlock()
	return v
}

func closeAllMacViewers() {
	viewersMu.Lock()
	list := make([]*macViewer, 0, len(macViewers))
	for _, v := range macViewers {
		list = append(list, v)
	}
	macViewers = map[int]*macViewer{}
	viewersMu.Unlock()
	for _, v := range list {
		v.shutdown(true)
	}
}

func activeMacViewerAddrs() map[string]bool {
	viewersMu.RLock()
	defer viewersMu.RUnlock()
	out := make(map[string]bool, len(macViewers))
	for _, v := range macViewers {
		norm := strings.ToLower(config.NormalizePeerAddr(v.addr))
		if norm != "" {
			out[norm] = true
		}
	}
	return out
}

func disconnectMacViewerByAddr(addr string) bool {
	target := strings.ToLower(config.NormalizePeerAddr(addr))
	viewersMu.RLock()
	var matches []*macViewer
	for _, v := range macViewers {
		if strings.ToLower(config.NormalizePeerAddr(v.addr)) == target {
			matches = append(matches, v)
		}
	}
	viewersMu.RUnlock()
	for _, v := range matches {
		v.shutdown(true)
	}
	return len(matches) > 0
}

func refreshMacViewerTitles() {
	viewersMu.RLock()
	list := make([]*macViewer, 0, len(macViewers))
	for _, v := range macViewers {
		list = append(list, v)
	}
	viewersMu.RUnlock()
	for _, v := range list {
		v.pushTitle()
	}
}

func layoutRect(cw, ch, w, h int) (dx, dy, dw, dh int) {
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

func (v *macViewer) callbacks() viewer.Callbacks {
	return viewer.Callbacks{
		Screen: func(info proto.ScreenInfo) {
			v.onScreenInfo(info)
		},
		Frame: func(_ []image.Rectangle) {
			v.frames.Add(1)
			v.drawTileFrame()
		},
		H264Presented: func(paintMs float64) {
			v.frames.Add(1)
			v.mu.Lock()
			v.paintSum += paintMs
			v.paintN++
			v.mu.Unlock()
		},
		Cursor: func(id byte) {
			C.wd_viewer_set_cursor(C.int(v.id), C.int(id))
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
			v.pushTitle()
		},
		Closed: func(err error) {
			v.onSessionClosed(err)
		},
		ConfirmDownload: func(off proto.ClipFilesOffer) bool {
			names := strings.Join(off.Names, "、")
			if len([]rune(names)) > 120 {
				names = string([]rune(names)[:120]) + "…"
			}
			ct := C.CString(AppName + " — 远程文件传输")
			cm := C.CString(fmt.Sprintf("远程电脑上复制了 %d 个文件，共 %s：\n%s\n\n是否传输到本机（之后可在本机 ⌘V 粘贴）？",
				off.Count, host.HumanSize(off.Total), names))
			defer C.free(unsafe.Pointer(ct))
			defer C.free(unsafe.Pointer(cm))
			return C.wd_ui_confirm(ct, cm) != 0
		},
	}
}

func (v *macViewer) open(sess *viewer.Session) {
	v.mu.Lock()
	v.sess = sess
	v.hostName = sess.Host.Name
	v.hostDevID = sess.Host.DeviceID
	v.opened = true
	mode, fps, cmdMode := v.cfg.Mode, v.cfg.FPS, v.cfg.MacCmdMode
	v.mu.Unlock()

	viewersMu.Lock()
	macViewers[v.id] = v
	viewersMu.Unlock()

	info := sess.Info()
	preset := config.NormalizeViewerPreset(v.cfg.ViewerPreset)
	saved, hasBounds := v.cfg.LookupViewerWindow(v.hostDevID, v.addr, v.hostName)
	hb, bx, by, bw, bh, bmax := C.int(0), C.int(0), C.int(0), C.int(0), C.int(0), C.int(0)
	if hasBounds {
		hb = 1
		bx, by, bw, bh = C.int(saved.X), C.int(saved.Y), C.int(saved.W), C.int(saved.H)
		if saved.Maximized {
			bmax = 1
		}
	}
	ct := C.CString(v.title())
	cp := C.CString(preset)
	C.wd_viewer_create(C.int(v.id), ct, C.int(info.W), C.int(info.H), C.int(mode), C.int(fps), C.int(cmdMode), cp, hb, bx, by, bw, bh, bmax)
	C.free(unsafe.Pointer(ct))
	C.free(unsafe.Pointer(cp))

	if layerPtr := C.wd_viewer_get_video_layer(C.int(v.id)); layerPtr != nil {
		v.sink = mac.NewH264Sink(layerPtr)
		sess.SetH264Sink(v.sink)
	}
	if preset == config.PresetRemember && hasBounds {
		v.mu.Lock()
		v.sized = true
		v.mu.Unlock()
	} else if preset != config.PresetFit && preset != config.PresetNative {
		v.mu.Lock()
		v.sized = true
		v.mu.Unlock()
	}
	if info.W > 0 && info.H > 0 {
		v.onScreenInfo(info)
	}
	if gApp != nil {
		gApp.rebuildPeerRows()
		C.wd_ui_invalidate()
	}
	go v.telemetryLoop()
}

func (v *macViewer) telemetryLoop() {
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	for {
		select {
		case <-v.stopTick:
			return
		case <-tk.C:
			v.fps = v.frames.Swap(0)
			v.mu.Lock()
			ps, pn := v.paintSum, v.paintN
			v.paintSum, v.paintN = 0, 0
			if pn > 0 {
				v.paintMs = ps / float64(pn)
			}
			v.mu.Unlock()
			v.pushTitle()
		}
	}
}

func (v *macViewer) peerLabel() string {
	v.mu.Lock()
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
	v.mu.Unlock()
	if rem := v.cfg.LookupRemark(devID, v.addr, hostName); rem != "" {
		return rem
	}
	if hostName != "" {
		return hostName
	}
	return v.addr
}

func (v *macViewer) title() string {
	v.mu.Lock()
	sess := v.sess
	hostName := v.hostName
	devID := v.hostDevID
	st, at := v.status, v.statusAt
	hs, dec, pms := v.hostStats, v.decodeMs, v.paintMs
	recon := v.reconnecting
	v.mu.Unlock()

	name := v.addr
	if sess != nil {
		hostName = sess.Host.Name
		devID = sess.Host.DeviceID
	}
	if rem := v.cfg.LookupRemark(devID, v.addr, hostName); rem != "" {
		name = fmt.Sprintf("%s (%s)", rem, v.addr)
	} else if hostName != "" {
		name = fmt.Sprintf("%s (%s)", hostName, v.addr)
	}
	t := fmt.Sprintf("%s — %s", name, AppName)
	if sess != nil {
		info := sess.Info()
		if info.W > 0 {
			t += fmt.Sprintf("  |  %d×%d  %d fps", info.W, info.H, v.fps)
		}
	}
	if hs.Method != "" {
		t += fmt.Sprintf("  |  %s 采集%.1fms 编码%.1fms 解码%.1fms 渲染%.1fms  %.1f Mbps",
			hs.Method, hs.CapMs, hs.EncMs, dec, pms, float64(hs.Kbps)/1000)
	}
	if st != "" {
		inProg := strings.HasPrefix(st, "↑") || strings.HasPrefix(st, "↓") || strings.HasPrefix(st, "⟳") || strings.HasPrefix(st, "⏳")
		isErr := strings.HasPrefix(st, "✕")
		if recon || time.Since(at) < 12*time.Second || (isErr && time.Since(at) < 25*time.Second) || (inProg && time.Since(at) < 60*time.Second) {
			t += "  |  " + st
		}
	}
	return t
}

func (v *macViewer) pushTitle() {
	v.mu.Lock()
	opened := v.opened && !v.userClosing
	v.mu.Unlock()
	if !opened {
		return
	}
	ct := C.CString(v.title())
	C.wd_viewer_set_title(C.int(v.id), ct)
	C.free(unsafe.Pointer(ct))
}

func (v *macViewer) onScreenInfo(info proto.ScreenInfo) {
	v.mu.Lock()
	opened := v.opened && !v.userClosing
	needFit := !v.sized && info.W > 0 && info.H > 0
	if needFit {
		v.sized = true
	}
	v.mu.Unlock()
	if !opened {
		return
	}
	if needFit {
		C.wd_viewer_fit_remote(C.int(v.id), C.int(info.W), C.int(info.H))
	}

	var lines []string
	for i, m := range info.Monitors {
		s := fmt.Sprintf("显示器 %d（%d×%d）", i+1, m.W, m.H)
		if m.Primary {
			s += " 主屏"
		}
		lines = append(lines, s)
	}
	cs := C.CString(strings.Join(lines, "\n"))
	C.wd_viewer_set_monitors(C.int(v.id), cs, C.int(info.Current))
	C.free(unsafe.Pointer(cs))
	v.pushTitle()
}

func (v *macViewer) drawTileFrame() {
	v.mu.Lock()
	sess := v.sess
	opened := v.opened && !v.userClosing
	v.mu.Unlock()
	if !opened || sess == nil {
		return
	}
	t0 := time.Now()
	sess.WithFrame(func(fb []byte, w, h int) {
		if w <= 0 || h <= 0 || len(fb) < w*h*4 {
			return
		}
		C.wd_viewer_draw_bgra(C.int(v.id), (*C.uint8_t)(unsafe.Pointer(&fb[0])), C.int(w), C.int(h))
	})
	ms := float64(time.Since(t0).Microseconds()) / 1000
	v.mu.Lock()
	v.paintSum += ms
	v.paintN++
	v.mu.Unlock()
}

func (v *macViewer) toRemote(vx, vy, vw, vh int) (int, int, bool) {
	v.mu.Lock()
	sess := v.sess
	v.mu.Unlock()
	if sess == nil {
		return 0, 0, false
	}
	info := sess.Info()
	if info.W <= 0 || info.H <= 0 {
		return 0, 0, false
	}
	dx, dy, dw, dh := layoutRect(vw, vh, info.W, info.H)
	if dw <= 0 || dh <= 0 {
		return 0, 0, false
	}
	rx := (vx - dx) * info.W / dw
	ry := (vy - dy) * info.H / dh
	rx = max(0, min(info.W-1, rx))
	ry = max(0, min(info.H-1, ry))
	return rx, ry, true
}

func (v *macViewer) cmdAsCtrl() bool {
	v.mu.Lock()
	mode := v.cfg.MacCmdMode
	sess := v.sess
	v.mu.Unlock()
	switch mode {
	case 1:
		return true
	case 2:
		return false
	default: // Auto: map Cmd -> Ctrl when controlling Windows, keep Cmd when controlling Mac
		if sess != nil && sess.Host.OS == "darwin" {
			return false
		}
		return true
	}
}

func (v *macViewer) releaseAll() {
	v.mu.Lock()
	sess := v.sess
	held := v.held
	v.held = map[uint16]mac.WinKey{}
	btns := v.buttons
	v.buttons = [5]bool{}
	v.mu.Unlock()
	if sess == nil {
		return
	}
	for _, wk := range held {
		sess.Key(wk.VK, wk.Scan, wk.Ext, true)
	}
	for i, b := range btns {
		if b {
			sess.MouseButton(byte(i), false)
		}
	}
}

func (v *macViewer) resetModifiers() {
	v.releaseAll()
	v.mu.Lock()
	sess := v.sess
	v.mu.Unlock()
	if sess == nil {
		return
	}
	for _, m := range []mac.WinKey{
		{VK: 0xA2, Scan: 0x1D, Ext: false},
		{VK: 0xA3, Scan: 0x1D, Ext: true},
		{VK: 0xA0, Scan: 0x2A, Ext: false},
		{VK: 0xA1, Scan: 0x36, Ext: false},
		{VK: 0xA4, Scan: 0x38, Ext: false},
		{VK: 0xA5, Scan: 0x38, Ext: true},
		{VK: 0x5B, Scan: 0x5B, Ext: true},
		{VK: 0x5C, Scan: 0x5C, Ext: true},
	} {
		sess.Key(m.VK, m.Scan, m.Ext, true)
	}
}

func (v *macViewer) onSessionClosed(err error) {
	v.mu.Lock()
	closing := v.userClosing
	recon := v.reconnecting
	devID := v.hostDevID
	addr := v.addr
	v.mu.Unlock()
	if closing || (err == nil && !recon) {
		v.shutdown(true)
		return
	}
	if errors.Is(err, proto.ErrBadPassword) {
		v.shutdown(true)
		if gApp != nil {
			gApp.alert(AppName, "远程电脑访问密码已更改，请重新输入密码连接。", true)
		}
		return
	}
	if errors.Is(err, proto.ErrHostExited) {
		label := v.peerLabel()
		v.shutdown(true)
		if gApp != nil {
			gApp.onRemotePeerExited(devID, addr, label)
		}
		return
	}
	v.tryQuickRecoverOrExit()
}

func (v *macViewer) tryQuickRecoverOrExit() {
	v.mu.Lock()
	if v.reconnecting || v.userClosing {
		v.mu.Unlock()
		return
	}
	v.reconnecting = true
	oldSess := v.sess
	vs := proto.VideoSettings{Monitor: -1, Mode: v.cfg.Mode, FPS: v.cfg.FPS}
	if oldSess != nil {
		vs = oldSess.Settings()
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.reconCancel = cancel
	addr, pw := v.addr, v.password
	devID := v.hostDevID
	autoLim := int64(v.cfg.AutoFileLimitMB) << 20
	v.mu.Unlock()

	label := v.peerLabel()
	v.releaseAll()
	if oldSess != nil {
		oldSess.SetH264Sink(nil)
		oldSess.Close()
	}

	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("mac quickRecover panic: %v\n%s", r, debug.Stack())
			}
		}()
		sess, err := viewer.ConnectQuick(viewer.Options{
			Addr:       addr,
			Password:   pw,
			ClientName: v.cfg.EffectiveDeviceName(hostname()),
			ClientID:   v.cfg.DeviceID,
			Video:      vs,
			TempDir:    config.TempDir(),
			AutoLimit:  autoLim,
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
			if v.userClosing {
				v.mu.Unlock()
				sess.Close()
				return
			}
			v.reconnecting = false
			v.reconCancel = nil
			v.sess = sess
			v.status = "✓ 控制连接已恢复"
			v.statusAt = time.Now()
			sink := v.sink
			v.mu.Unlock()

			if sink != nil {
				sess.SetH264Sink(sink)
			}
			v.onScreenInfo(sess.Info())
			return
		}
		v.shutdown(true)
		if gApp != nil {
			if errors.Is(err, proto.ErrBadPassword) {
				gApp.alert(AppName, "远程电脑访问密码已更改，请重新连接。", true)
			} else {
				gApp.onRemotePeerExited(devID, addr, label)
			}
		}
	}()
}

func (v *macViewer) shutdown(closeWin bool) {
	v.mu.Lock()
	if v.userClosing {
		v.mu.Unlock()
		return
	}
	v.userClosing = true
	cancel := v.reconCancel
	v.reconCancel = nil
	sess := v.sess
	v.sess = nil
	sink := v.sink
	v.sink = nil
	clip := v.clip
	v.clip = nil
	close(v.stopTick)
	v.mu.Unlock()

	viewersMu.Lock()
	delete(macViewers, v.id)
	viewersMu.Unlock()

	if gApp != nil {
		gApp.rebuildPeerRows()
		C.wd_ui_invalidate()
	}

	if cancel != nil {
		cancel()
	}
	if sess != nil {
		sess.CancelTransfers()
		sess.SetH264Sink(nil)
		sess.Close()
	}
	if sink != nil {
		sink.Close()
	}
	if clip != nil {
		clip.Close()
	}
	if closeWin {
		C.wd_viewer_close(C.int(v.id))
	}
}

// ---- Exported CGO Callbacks for Viewer ----

//export goViewerOnMouseMove
func goViewerOnMouseMove(id, vx, vy, vw, vh C.int) {
	v := getMacViewer(int(id))
	if v == nil {
		return
	}
	rx, ry, ok := v.toRemote(int(vx), int(vy), int(vw), int(vh))
	if !ok {
		return
	}
	v.mu.Lock()
	if rx == v.lastX && ry == v.lastY {
		v.mu.Unlock()
		return
	}
	v.lastX, v.lastY = rx, ry
	sess := v.sess
	v.mu.Unlock()
	if sess != nil {
		sess.MouseMove(rx, ry)
	}
}

//export goViewerOnMouseButton
func goViewerOnMouseButton(id, btn, down, vx, vy, vw, vh C.int) {
	v := getMacViewer(int(id))
	if v == nil {
		return
	}
	goViewerOnMouseMove(id, vx, vy, vw, vh)
	b := byte(btn)
	isDown := down != 0
	v.mu.Lock()
	if int(b) < len(v.buttons) {
		v.buttons[b] = isDown
	}
	sess := v.sess
	v.mu.Unlock()
	if sess != nil {
		sess.MouseButton(b, isDown)
	}
}

//export goViewerOnWheel
func goViewerOnWheel(id, delta, horiz C.int) {
	v := getMacViewer(int(id))
	if v == nil {
		return
	}
	v.mu.Lock()
	sess := v.sess
	v.mu.Unlock()
	if sess != nil {
		sess.Wheel(int(delta), horiz != 0)
	}
}

//export goViewerOnKey
func goViewerOnKey(id C.int, macKeyCode C.uint16_t, up C.int) {
	v := getMacViewer(int(id))
	if v == nil {
		return
	}
	kc := uint16(macKeyCode)
	isUp := up != 0

	v.mu.Lock()
	sess := v.sess
	if sess == nil {
		v.mu.Unlock()
		return
	}
	if isUp {
		wk, had := v.held[kc]
		delete(v.held, kc)
		v.mu.Unlock()
		if !had {
			var ok bool
			wk, ok = mac.MacKeyToWin(kc, v.cmdAsCtrl())
			if !ok {
				return
			}
		}
		sess.Key(wk.VK, wk.Scan, wk.Ext, true)
		return
	}
	v.mu.Unlock()

	wk, ok := mac.MacKeyToWin(kc, v.cmdAsCtrl())
	if !ok {
		return
	}
	v.mu.Lock()
	v.held[kc] = wk
	v.mu.Unlock()
	sess.Key(wk.VK, wk.Scan, wk.Ext, false)
}

//export goViewerOnFocus
func goViewerOnFocus(id, focused C.int) {
	v := getMacViewer(int(id))
	if v == nil {
		return
	}
	if focused == 0 {
		v.releaseAll()
		return
	}
	v.mu.Lock()
	sess := v.sess
	v.mu.Unlock()
	if sess != nil {
		go sess.SyncLocalClipboard()
	}
}

//export goViewerOnDropFiles
func goViewerOnDropFiles(id C.int, pathsJoined *C.char, vx, vy, vw, vh C.int) {
	v := getMacViewer(int(id))
	if v == nil || pathsJoined == nil {
		return
	}
	raw := C.GoString(pathsJoined)
	var paths []string
	for _, p := range strings.Split(raw, "\n") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return
	}
	rx, ry, ok := v.toRemote(int(vx), int(vy), int(vw), int(vh))
	v.mu.Lock()
	sess := v.sess
	v.mu.Unlock()
	if sess != nil {
		go sess.UploadDrop(paths, rx, ry, ok)
	}
}

//export goViewerOnMenuAction
func goViewerOnMenuAction(id, action, param C.int) {
	v := getMacViewer(int(id))
	if v == nil {
		return
	}
	v.mu.Lock()
	sess := v.sess
	v.mu.Unlock()
	if sess == nil {
		return
	}

	vs := sess.Settings()
	switch int(action) {
	case menuActMonitor:
		vs.Monitor = int(param)
		p := config.NormalizeViewerPreset(v.cfg.ViewerPreset)
		if p == config.PresetFit || p == config.PresetNative {
			v.mu.Lock()
			v.sized = false
			v.mu.Unlock()
		}
		sess.SetVideo(vs)
	case menuActMode:
		vs.Mode = int(param)
		v.cfg.Mode = vs.Mode
		_ = v.cfg.Save()
		sess.SetVideo(vs)
	case menuActFPS:
		vs.FPS = int(param)
		v.cfg.FPS = vs.FPS
		_ = v.cfg.Save()
		sess.SetVideo(vs)
	case menuActCmdMode:
		v.releaseAll()
		v.cfg.MacCmdMode = int(param)
		_ = v.cfg.Save()
	case menuActSendWinKey:
		sess.Key(0x5B, 0x5B, true, false)
		sess.Key(0x5B, 0x5B, true, true)
		return
	case menuActResetMods:
		v.resetModifiers()
		return
	case menuActOpenInbox:
		dir := filepath.Join(config.TempDir(), "clip")
		_ = os.MkdirAll(dir, 0o755)
		cs := C.CString(dir)
		C.wd_ui_open_folder(cs)
		C.free(unsafe.Pointer(cs))
		return
	}
	cp := C.CString(config.NormalizeViewerPreset(v.cfg.ViewerPreset))
	C.wd_viewer_update_checks(C.int(v.id), C.int(vs.Mode), C.int(vs.FPS), C.int(v.cfg.MacCmdMode), cp)
	C.free(unsafe.Pointer(cp))
}

//export goViewerOnPresetAction
func goViewerOnPresetAction(id C.int, presetC *C.char) {
	v := getMacViewer(int(id))
	if v == nil || presetC == nil {
		return
	}
	preset := config.NormalizeViewerPreset(C.GoString(presetC))
	v.cfg.ViewerPreset = preset
	_ = v.cfg.Save()
	var rw, rh int
	v.mu.Lock()
	sess := v.sess
	v.sized = true
	v.mu.Unlock()
	if sess != nil {
		info := sess.Info()
		rw, rh = info.W, info.H
	}
	cp := C.CString(preset)
	C.wd_viewer_apply_size_preset(C.int(v.id), cp, C.int(rw), C.int(rh))
	C.free(unsafe.Pointer(cp))
}

//export goViewerOnBoundsChanged
func goViewerOnBoundsChanged(id, x, y, w, h, maximized, userResized C.int) {
	v := getMacViewer(int(id))
	if v == nil {
		return
	}
	b := config.WindowBounds{
		X:         int(x),
		Y:         int(y),
		W:         int(w),
		H:         int(h),
		Maximized: maximized != 0,
		Valid:     true,
	}
	v.cfg.SaveViewerWindow(v.hostDevID, v.addr, v.hostName, b)
	if userResized != 0 && config.NormalizeViewerPreset(v.cfg.ViewerPreset) != config.PresetRemember {
		v.cfg.ViewerPreset = config.PresetRemember
		v.mu.Lock()
		sess := v.sess
		v.mu.Unlock()
		mode, fps := v.cfg.Mode, v.cfg.FPS
		if sess != nil {
			vs := sess.Settings()
			mode, fps = vs.Mode, vs.FPS
		}
		cp := C.CString(config.PresetRemember)
		C.wd_viewer_update_checks(C.int(v.id), C.int(mode), C.int(fps), C.int(v.cfg.MacCmdMode), cp)
		C.free(unsafe.Pointer(cp))
	}
	_ = v.cfg.Save()
}

//export goViewerOnClosed
func goViewerOnClosed(id C.int) {
	if v := getMacViewer(int(id)); v != nil {
		v.shutdown(false)
	}
}
