// Package viewer implements the controlling side's session logic.
package viewer

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"log"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"landesk/internal/codec"
	"landesk/internal/host"
	"landesk/internal/platform"
	"landesk/internal/proto"
	"landesk/internal/transfer"
)

// Options configures a session.
type Options struct {
	Addr       string
	Password   string
	ClientName string
	ClientID   string
	Video      proto.VideoSettings
	TempDir    string
	AutoLimit  int64              // bytes; clipboard files above this need confirmation
	Clip       platform.Clipboard // optional
}

// Callbacks are invoked from background goroutines.
type Callbacks struct {
	Screen          func(info proto.ScreenInfo)
	Frame           func(dirty []image.Rectangle)
	H264Presented   func(paintMs float64)
	Status          func(text string)
	Closed          func(err error)
	ConfirmDownload func(offer proto.ClipFilesOffer) bool
	Cursor          func(id byte)
	Stats           func(host proto.Stats, decodeMs float64)
}

type outMsg struct {
	t byte
	b []byte
}

// Session is a connection to one host.
type Session struct {
	opt   Options
	cb    Callbacks
	ctrl  *proto.Conn
	video *proto.Conn
	Host  proto.HostInfo

	fbMu sync.Mutex
	fb   []byte
	info proto.ScreenInfo

	sinkMu sync.Mutex
	sink   platform.H264Sink

	inq       chan outMsg
	moveMu    sync.Mutex
	moveX     int
	moveY     int
	hasMove   bool
	moveSig   chan struct{}
	closed    chan struct{}
	closeOnce sync.Once

	activeTransfers atomic.Int32
	xferMu          sync.Mutex
	xferCancel      chan struct{}
	cancelOnce      sync.Once

	decodeMsSum float64
	decodeN     int

	mu       sync.Mutex
	vs       proto.VideoSettings
	lastSet  string
	lastSent string
}

// Connect dials the control and video channels.
func Connect(opt Options, cb Callbacks) (*Session, error) {
	ctrl, err := proto.Dial(opt.Addr, opt.Password, proto.ChanControl)
	if err != nil {
		return nil, err
	}
	s := &Session{opt: opt, cb: cb, ctrl: ctrl, inq: make(chan outMsg, 4096), moveSig: make(chan struct{}, 1), closed: make(chan struct{}), xferCancel: make(chan struct{}), vs: opt.Video}
	if err := ctrl.ReadJSON(proto.MsgHostInfo, &s.Host); err != nil {
		ctrl.Close()
		return nil, err
	}
	_ = ctrl.WriteJSON(proto.MsgClientInfo, proto.ClientInfo{
		Name:     opt.ClientName,
		DeviceID: opt.ClientID,
		OS:       runtime.GOOS,
	})
	video, err := proto.Dial(opt.Addr, opt.Password, proto.ChanVideo)
	if err != nil {
		ctrl.Close()
		return nil, err
	}
	s.video = video
	if err := video.WriteJSON(proto.MsgVideoStart, opt.Video); err != nil {
		s.Close()
		return nil, err
	}
	go s.ctrlReader()
	go s.inputWriter()
	go s.videoReader()
	if opt.Clip != nil {
		go s.clipLoop()
		// Immediately push any text/image already copied on the controlling PC
		// before opening the session so pasting into the remote PC works right away!
		go s.SyncLocalClipboard()
	}
	return s, nil
}

// ConnectQuick attempts to establish a session within timeout, aborting cleanly if late.
func ConnectQuick(opt Options, cb Callbacks, timeout time.Duration) (*Session, error) {
	type res struct {
		s   *Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := Connect(opt, cb)
		ch <- res{s, err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.s, r.err
	case <-timer.C:
		go func() {
			if r := <-ch; r.s != nil {
				r.s.Close()
			}
		}()
		return nil, errors.New("remote host unreachable")
	}
}

func (s *Session) status(format string, args ...any) {
	if s.cb.Status != nil {
		s.cb.Status(fmt.Sprintf(format, args...))
	}
}

// SendPowerCommand sends an authenticated remote "reboot" or "shutdown" command to a host.
func SendPowerCommand(addr, password, action, clientName string) error {
	ctrl, err := proto.Dial(addr, password, proto.ChanControl)
	if err != nil {
		return err
	}
	defer ctrl.Close()
	ctrl.SetReadDeadline(time.Now().Add(6 * time.Second))
	var hi proto.HostInfo
	if err := ctrl.ReadJSON(proto.MsgHostInfo, &hi); err != nil {
		return err
	}
	if err := ctrl.WriteJSON(proto.MsgPowerCmd, proto.PowerCmd{Action: action, By: clientName}); err != nil {
		return err
	}
	var res proto.FileResult
	if err := ctrl.ReadJSON(proto.MsgPowerAck, &res); err != nil {
		return err
	}
	if !res.OK {
		if res.Error != "" {
			return errors.New(res.Error)
		}
		return errors.New("远程主机拒绝了电源操作")
	}
	return nil
}

// Close ends the session.
func (s *Session) Close() { s.fail(nil) }

// CancelTransfers stops any active or retrying file transfer cleanly.
func (s *Session) CancelTransfers() {
	s.cancelOnce.Do(func() { close(s.xferCancel) })
}

func (s *Session) fail(err error) {
	s.closeOnce.Do(func() {
		close(s.closed)
		s.ctrl.Close()
		if s.video != nil {
			s.video.Close()
		}
		if s.cb.Closed != nil {
			s.cb.Closed(err)
		}
	})
}

// Done is closed when the session ends.
func (s *Session) Done() <-chan struct{} { return s.closed }

// WithFrame gives locked access to the framebuffer (BGRA, stride w*4).
func (s *Session) WithFrame(fn func(fb []byte, w, h int)) {
	s.fbMu.Lock()
	defer s.fbMu.Unlock()
	fn(s.fb, s.info.W, s.info.H)
}

// Info returns the current screen info.
func (s *Session) Info() proto.ScreenInfo {
	s.fbMu.Lock()
	defer s.fbMu.Unlock()
	return s.info
}

// Settings returns the current video settings.
func (s *Session) Settings() proto.VideoSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.vs
}

// SetVideo changes monitor / quality / fps without blocking the UI thread.
func (s *Session) SetVideo(vs proto.VideoSettings) {
	s.mu.Lock()
	s.vs = vs
	s.mu.Unlock()
	go s.video.WriteJSON(proto.MsgVideoSettings, vs)
}

// SetH264Sink attaches the GPU H.264 decoder/renderer once the viewer window is created.
func (s *Session) SetH264Sink(sink platform.H264Sink) {
	s.fbMu.Lock()
	w, h := s.info.W, s.info.H
	s.fbMu.Unlock()

	s.sinkMu.Lock()
	s.sink = sink
	if sink != nil && w > 0 && h > 0 {
		sink.Configure(w, h)
	}
	s.sinkMu.Unlock()
	if sink != nil {
		go s.video.WriteMsg(proto.MsgRequestIDR)
	}
}

func (s *Session) recoverLoop(tag string) {
	if r := recover(); r != nil {
		log.Printf("viewer %s panic: %v\n%s", tag, r, debug.Stack())
		s.fail(fmt.Errorf("internal error (%s): %v", tag, r))
	}
}

func (s *Session) videoReader() {
	defer s.recoverLoop("videoReader")
	needIDR := true
	for {
		// Host emits MsgStats every 1s on ChanVideo; an 8s read deadline detects
		// sudden remote OS reboots promptly, widening to 15s during bulk file transfers.
		rd := 8 * time.Second
		if s.activeTransfers.Load() > 0 {
			rd = 15 * time.Second
		}
		s.video.SetReadDeadline(time.Now().Add(rd))
		t, b, err := s.video.ReadMsg()
		if err != nil {
			s.fail(err)
			return
		}
		switch t {
		case proto.MsgScreenInfo:
			var info proto.ScreenInfo
			if json.Unmarshal(b, &info) != nil {
				continue
			}
			if info.W <= 0 || info.H <= 0 || info.W > 16384 || info.H > 16384 || int64(info.W)*int64(info.H) > (64<<20) {
				continue
			}
			if info.Current < 0 || (len(info.Monitors) > 0 && info.Current >= len(info.Monitors)) {
				info.Current = 0
			}
			s.fbMu.Lock()
			if info.W != s.info.W || info.H != s.info.H || s.fb == nil {
				s.fb = make([]byte, info.W*info.H*4)
			}
			s.info = info
			s.fbMu.Unlock()
			s.sinkMu.Lock()
			if s.sink != nil && info.W > 0 && info.H > 0 {
				s.sink.Configure(info.W, info.H)
			}
			s.sinkMu.Unlock()
			needIDR = true
			s.mu.Lock()
			s.vs.Monitor = info.Current
			s.mu.Unlock()
			if s.cb.Screen != nil {
				s.cb.Screen(info)
			}
		case proto.MsgCursor:
			if len(b) == 1 && s.cb.Cursor != nil {
				s.cb.Cursor(b[0])
			}
		case proto.MsgStats:
			var st proto.Stats
			if json.Unmarshal(b, &st) == nil && s.cb.Stats != nil {
				ms := 0.0
				if s.decodeN > 0 {
					ms = s.decodeMsSum / float64(s.decodeN)
				}
				s.decodeMsSum, s.decodeN = 0, 0
				s.cb.Stats(st, ms)
			}
		case proto.MsgH264Frame:
			if len(b) < 2 {
				s.video.WriteMsg(proto.MsgFrameAck)
				continue
			}
			key := b[0]&1 != 0
			au := b[1:]
			s.sinkMu.Lock()
			sink := s.sink
			s.sinkMu.Unlock()
			if sink == nil {
				s.video.WriteMsg(proto.MsgFrameAck)
				needIDR = true
				continue
			}
			if needIDR && !key {
				s.video.WriteMsg(proto.MsgFrameAck)
				s.video.WriteMsg(proto.MsgRequestIDR)
				continue
			}
			needIDR = false
			decMs, paintMs, err := sink.DecodeAndPresent(au, key)
			// Send ACK after DecodeAndPresent so host pacing stays tightly
			// locked to actual presentation with zero multi-frame queue buildup.
			s.video.WriteMsg(proto.MsgFrameAck)
			if err != nil {
				needIDR = true
				s.video.WriteMsg(proto.MsgRequestIDR)
				continue
			}
			s.decodeMsSum += decMs
			s.decodeN++
			if s.cb.H264Presented != nil {
				s.cb.H264Presented(paintMs)
			}
		case proto.MsgFrame:
			s.video.WriteMsg(proto.MsgFrameAck)
			s.fbMu.Lock()
			w, h := s.info.W, s.info.H
			s.fbMu.Unlock()
			t0 := time.Now()
			patches, err := codec.Decode(b, w, h)
			s.decodeMsSum += float64(time.Since(t0).Microseconds()) / 1000
			s.decodeN++
			if err != nil {
				continue
			}
			dirty := make([]image.Rectangle, len(patches))
			s.fbMu.Lock()
			if s.info.W == w && s.info.H == h {
				codec.Blit(s.fb, w, patches)
			}
			s.fbMu.Unlock()
			for i, p := range patches {
				dirty[i] = image.Rect(p.X, p.Y, p.X+p.W, p.Y+p.H)
			}
			if s.cb.Frame != nil {
				s.cb.Frame(dirty)
			}
		}
	}
}

func (s *Session) writeInputMsg(m outMsg) error {
	// Just-in-time pre-paste sync: if the user pressed Ctrl+V / Shift+Insert
	// right after copying text locally, push any unsent text/image clipboard
	// onto s.ctrl BEFORE sending the paste keystroke!
	if m.t == proto.MsgKey && len(m.b) == 5 {
		if vk, _, fl, err := proto.DecKey(m.b); err == nil && fl&proto.KeyUp == 0 && (vk == 0x56 /*V*/ || vk == 0x2D /*Insert*/) {
			s.syncTextOrImageNow()
		}
	}
	return s.ctrl.WriteMsg(m.t, m.b)
}

func (s *Session) inputWriter() {
	defer s.recoverLoop("inputWriter")
	const minMoveInterval = 7 * time.Millisecond // ~142Hz cursor tracking without flooding Win32 WM_MOUSEMOVE relayouts
	var lastMove time.Time
	for {
		// Always prioritize discrete button/key events in order.
		select {
		case <-s.closed:
			return
		case m := <-s.inq:
			if err := s.writeInputMsg(m); err != nil {
				s.fail(err)
				return
			}
			continue
		default:
		}
		select {
		case <-s.closed:
			return
		case m := <-s.inq:
			if err := s.writeInputMsg(m); err != nil {
				s.fail(err)
				return
			}
		case <-s.moveSig:
			if wait := minMoveInterval - time.Since(lastMove); wait > 0 {
				// Wait up to 4ms to coalesce 1000Hz gaming mouse bursts, while
				// waking immediately if a click or key press arrives.
				timer := time.NewTimer(wait)
				select {
				case <-s.closed:
					timer.Stop()
					return
				case m := <-s.inq:
					timer.Stop()
					if err := s.writeInputMsg(m); err != nil {
						s.fail(err)
						return
					}
					select {
					case s.moveSig <- struct{}{}:
					default:
					}
					continue
				case <-timer.C:
				}
			}
			s.moveMu.Lock()
			ok, x, y := s.hasMove, s.moveX, s.moveY
			s.hasMove = false
			s.moveMu.Unlock()
			if ok {
				lastMove = time.Now()
				if err := s.ctrl.WriteMsg(proto.MsgMouseMove, proto.EncMouseMove(x, y)); err != nil {
					s.fail(err)
					return
				}
			}
		}
	}
}

func (s *Session) flushPendingMove() {
	s.moveMu.Lock()
	ok, x, y := s.hasMove, s.moveX, s.moveY
	s.hasMove = false
	s.moveMu.Unlock()
	if ok {
		select {
		case s.inq <- outMsg{proto.MsgMouseMove, proto.EncMouseMove(x, y)}:
		case <-s.closed:
		default:
		}
	}
}

// send is called from the UI thread and WH_KEYBOARD_LL hook: it MUST NEVER block.
func (s *Session) send(t byte, b []byte) {
	s.flushPendingMove()
	select {
	case s.inq <- outMsg{t, b}:
	case <-s.closed:
	default:
	}
}

// MouseMove moves the remote pointer; x,y are pixels of the streamed monitor.
// Rapid 1000Hz movements coalesce into the latest position so the control
// channel never builds up pointer lag.
func (s *Session) MouseMove(x, y int) {
	s.fbMu.Lock()
	info := s.info
	s.fbMu.Unlock()
	if info.Current >= 0 && info.Current < len(info.Monitors) {
		m := info.Monitors[info.Current]
		x += m.X
		y += m.Y
	}
	s.moveMu.Lock()
	s.moveX, s.moveY, s.hasMove = x, y, true
	s.moveMu.Unlock()
	select {
	case s.moveSig <- struct{}{}:
	default:
	}
}

// MouseButton presses or releases a button.
func (s *Session) MouseButton(btn byte, down bool) {
	s.send(proto.MsgMouseButton, proto.EncMouseButton(btn, down))
}

// Wheel scrolls.
func (s *Session) Wheel(delta int, horiz bool) { s.send(proto.MsgWheel, proto.EncWheel(delta, horiz)) }

// Key sends a key event.
func (s *Session) Key(vk, scan uint16, extended, up bool) {
	var f byte
	if extended {
		f |= proto.KeyExtended
	}
	if up {
		f |= proto.KeyUp
	}
	s.send(proto.MsgKey, proto.EncKey(vk, scan, f))
}

func (s *Session) ctrlReader() {
	defer s.recoverLoop("ctrlReader")
	for {
		t, b, err := s.ctrl.ReadMsg()
		if err != nil {
			s.fail(err)
			return
		}
		switch t {
		case proto.MsgClip:
			var cd proto.ClipData
			if json.Unmarshal(b, &cd) == nil {
				go s.setLocalClip(platform.ClipContent{Text: cd.Text, HasText: cd.HasText, DIB: cd.DIB})
			}
		case proto.MsgClipFiles:
			var off proto.ClipFilesOffer
			if json.Unmarshal(b, &off) != nil {
				continue
			}
			go func() {
				confirmed := false
				if off.Total > s.opt.AutoLimit {
					if s.cb.ConfirmDownload == nil || !s.cb.ConfirmDownload(off) {
						return
					}
					confirmed = true
				}
				var limit int64
				if !confirmed && s.opt.AutoLimit > 0 {
					limit = s.opt.AutoLimit
				}
				s.downloadWithLimit(off, limit)
			}()
		case proto.MsgNotice:
			var n proto.Notice
			if json.Unmarshal(b, &n) == nil {
				s.status("%s", n.Text)
			}
		case proto.MsgHostExit:
			s.fail(proto.ErrHostExited)
			return
		}
	}
}

func (s *Session) setLocalClip(cc platform.ClipContent) {
	if s.opt.Clip == nil {
		return
	}
	s.mu.Lock()
	s.lastSet = cc.Hash()
	s.mu.Unlock()
	s.opt.Clip.Set(cc)
}

// SyncLocalClipboard checks the controlling PC's current clipboard and pushes
// any unsent text or image to the remote host (called on connect & window focus).
func (s *Session) SyncLocalClipboard() {
	defer s.recoverLoop("SyncLocalClipboard")
	s.syncTextOrImageNow()
}

func (s *Session) syncTextOrImageNow() {
	if s.opt.Clip == nil {
		return
	}
	cc, err := s.opt.Clip.Read()
	if err != nil || (!cc.HasText && len(cc.DIB) == 0) {
		return
	}
	cc.Files = nil
	h := cc.Hash()
	s.mu.Lock()
	skip := h == s.lastSet || h == s.lastSent
	if !skip {
		s.lastSent = h
	}
	s.mu.Unlock()
	if !skip {
		_ = s.ctrl.WriteJSON(proto.MsgClip, proto.ClipData{Text: cc.Text, HasText: cc.HasText, DIB: cc.DIB})
	}
}

func (s *Session) clipLoop() {
	defer s.recoverLoop("clipLoop")
	for {
		var cc platform.ClipContent
		var ok bool
		select {
		case <-s.closed:
			return
		case cc, ok = <-s.opt.Clip.Updates():
			if !ok {
				return
			}
		}
		if cc.Empty() {
			continue
		}
		h := cc.Hash()
		s.mu.Lock()
		skip := h == s.lastSet || h == s.lastSent
		if !skip {
			s.lastSent = h
		}
		s.mu.Unlock()
		if skip {
			continue
		}
		if len(cc.Files) > 0 {
			_, total, err := transfer.Scan(cc.Files)
			if err != nil {
				continue
			}
			if total > s.opt.AutoLimit {
				s.status("本机复制的文件较大 (%s)，未自动同步；可直接拖拽到远程窗口发送", host.HumanSize(total))
				continue
			}
			go s.Upload(cc.Files, "clip")
		} else {
			s.ctrl.WriteJSON(proto.MsgClip, proto.ClipData{Text: cc.Text, HasText: cc.HasText, DIB: cc.DIB})
		}
	}
}

var RetryBackoffs = []time.Duration{
	1 * time.Second,
	2 * time.Second,
	4 * time.Second,
	6 * time.Second,
	8 * time.Second,
}

func newTransferID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sleepOrCancel(d time.Duration, cancel <-chan struct{}) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-cancel:
		return false
	case <-t.C:
		return true
	}
}

func fmtRate(bytes int64, dur time.Duration) string {
	if bytes <= 0 || dur <= 0 {
		return ""
	}
	bps := float64(bytes) / dur.Seconds()
	if bps >= 1<<20 {
		return fmt.Sprintf("%.1f MB/s", bps/(1<<20))
	}
	return fmt.Sprintf("%.0f KB/s", bps/(1<<10))
}

func progressFn(s *Session, verb string, startAt time.Time, startBase int64) transfer.Progress {
	return func(done, total int64, name string) {
		if name == "" {
			return
		}
		pct := 100.0
		if total > 0 {
			pct = float64(done) * 100 / float64(total)
		}
		rate := fmtRate(done-startBase, time.Since(startAt))
		if rate != "" {
			s.status("%s %.0f%%  %s / %s  (%s)  %s", verb, pct, host.HumanSize(done), host.HumanSize(total), rate, filepath.Base(name))
			return
		}
		s.status("%s %.0f%%  %s / %s  %s", verb, pct, host.HumanSize(done), host.HumanSize(total), filepath.Base(name))
	}
}

func entryPrefix(entries []proto.Entry) []int64 {
	p := make([]int64, len(entries)+1)
	for i, e := range entries {
		p[i+1] = p[i]
		if !e.Dir {
			p[i+1] += e.Size
		}
	}
	return p
}

// Upload sends local files to the host ("drop" or "clip").
func (s *Session) Upload(paths []string, purpose string) error {
	return s.uploadWithPos(paths, purpose, 0, 0, false)
}

// UploadDrop sends dropped files to the folder under (monX, monY) on the streamed monitor.
func (s *Session) UploadDrop(paths []string, monX, monY int, hasPos bool) error {
	if hasPos {
		s.fbMu.Lock()
		info := s.info
		s.fbMu.Unlock()
		if info.Current >= 0 && info.Current < len(info.Monitors) {
			m := info.Monitors[info.Current]
			monX += m.X
			monY += m.Y
		}
	}
	return s.uploadWithPos(paths, "drop", monX, monY, hasPos)
}

func (s *Session) lockTransfer() {
	if !s.xferMu.TryLock() {
		s.status("⏳ 等待上一个文件传输完成…")
		s.xferMu.Lock()
	}
}

func (s *Session) uploadWithPos(paths []string, purpose string, dropX, dropY int, hasPos bool) error {
	s.status("⏳ 正在扫描文件…")
	entries, total, err := transfer.Scan(paths)
	if err != nil {
		s.status("✕ 读取文件失败: %v", err)
		return err
	}
	n := 0
	for _, e := range entries {
		if !e.Dir {
			n++
		}
	}
	s.lockTransfer()
	defer s.xferMu.Unlock()
	s.activeTransfers.Add(1)
	defer s.activeTransfers.Add(-1)

	if s.Host.FileProto >= 2 {
		return s.uploadV2(entries, n, total, purpose, dropX, dropY, hasPos)
	}
	return s.uploadV1(entries, n, total, purpose, dropX, dropY, hasPos)
}

func (s *Session) uploadV2(entries []proto.Entry, n int, total int64, purpose string, dropX, dropY int, hasPos bool) error {
	xferID := newTransferID()
	prefix := entryPrefix(entries)
	t0 := time.Now()
	const maxNoProgress = 5
	const maxAttempts = 20
	noProgress := 0
	var lastErr error
	var lastDone int64

	for attempt := 0; attempt < maxAttempts; attempt++ {
		select {
		case <-s.xferCancel:
			s.status("✕ 发送已取消")
			return errors.New("传输已取消")
		default:
		}

		c, err := proto.Dial(s.opt.Addr, s.opt.Password, proto.ChanFile)
		if err != nil {
			lastErr = err
			if errors.Is(err, proto.ErrBadPassword) {
				s.status("✕ 发送失败: %v", err)
				return err
			}
			noProgress++
			if noProgress >= maxNoProgress {
				s.status("✕ 发送失败: %v", err)
				return err
			}
			s.status("⏳ 连接中断，正在重试 (%d/%d)…", noProgress, maxNoProgress)
			if !sleepOrCancel(RetryBackoffs[min(noProgress-1, len(RetryBackoffs)-1)], s.xferCancel) {
				s.status("✕ 发送已取消")
				return errors.New("传输已取消")
			}
			continue
		}

		hdr := proto.FileHeader{
			Purpose:    purpose,
			TransferID: xferID,
			Count:      n,
			Total:      total,
			DropX:      dropX,
			DropY:      dropY,
			HasDropPos: hasPos,
			ChunkSize:  transfer.DefaultChunkSize,
		}
		c.SetWriteDeadline(time.Now().Add(transfer.IOTimeout))
		if err := c.WriteJSON(proto.MsgFilePutV2, hdr); err != nil {
			c.Close()
			lastErr = err
		} else {
			var resume proto.FileResume
			c.SetReadDeadline(time.Now().Add(transfer.IOTimeout))
			if err := c.ReadJSON(proto.MsgFileResume, &resume); err != nil {
				c.Close()
				lastErr = err
			} else if !resume.OK {
				c.Close()
				msg := resume.Error
				if msg == "" {
					msg = "远程拒绝接收文件"
				}
				lastErr = errors.New(msg)
				if resume.Permanent {
					s.status("✕ 发送失败: %s", msg)
					return lastErr
				}
			} else {
				var startBase int64
				if resume.ResumeIndex >= 0 && resume.ResumeIndex < len(prefix) {
					startBase = prefix[resume.ResumeIndex] + resume.ResumeOffset
				}
				if startBase > lastDone {
					lastDone = startBase
				}
				res, adv, sendErr := transfer.SendChunked(c, entries, total, resume.ResumeIndex, resume.ResumeOffset, resume.ChunkSize, progressFn(s, "↑ 发送", time.Now(), startBase))
				c.Close()
				if sendErr == nil && res.OK {
					if purpose == "drop" {
						dir := res.DestDir
						if dir == "" {
							dir = s.Host.Inbox
							if len(res.Paths) > 0 {
								dir = filepath.Dir(res.Paths[0])
							}
						}
						if rate := fmtRate(total, time.Since(t0)); rate != "" {
							s.status("✓ 已发送 %d 个文件 (%s，%s) → %s", n, host.HumanSize(total), rate, dir)
						} else {
							s.status("✓ 已发送 %d 个文件 (%s) → %s", n, host.HumanSize(total), dir)
						}
					} else {
						s.status("✓ 本机复制的 %d 个文件已同步，可在远程 Ctrl+V 粘贴", n)
					}
					return nil
				}
				lastErr = sendErr
				if lastErr == nil {
					lastErr = errors.New(res.Error)
				}
				if transfer.IsPermanent(sendErr) || res.Permanent || errors.Is(sendErr, proto.ErrBadPassword) {
					s.status("✕ 发送失败: %v", lastErr)
					return lastErr
				}
				if adv > 0 {
					lastDone = max(lastDone, startBase+adv)
					noProgress = 0
				} else {
					noProgress++
				}
				goto checkRetry
			}
		}
		noProgress++
	checkRetry:
		if noProgress >= maxNoProgress {
			s.status("✕ 发送失败: %v", lastErr)
			return lastErr
		}
		pct := 0.0
		if total > 0 {
			pct = float64(lastDone) * 100 / float64(total)
		}
		s.status("⏳ 连接中断，正在从 %.0f%% 断点续传 (%d/%d)…", pct, noProgress, maxNoProgress)
		if !sleepOrCancel(RetryBackoffs[min(max(0, noProgress-1), len(RetryBackoffs)-1)], s.xferCancel) {
			s.status("✕ 发送已取消")
			return errors.New("传输已取消")
		}
	}
	s.status("✕ 发送失败: %v", lastErr)
	return lastErr
}

func (s *Session) uploadV1(entries []proto.Entry, n int, total int64, purpose string, dropX, dropY int, hasPos bool) error {
	c, err := proto.Dial(s.opt.Addr, s.opt.Password, proto.ChanFile)
	if err != nil {
		s.status("✕ 传输连接失败: %v", err)
		return err
	}
	defer c.Close()
	hdr := proto.FileHeader{
		Purpose:    purpose,
		Count:      n,
		Total:      total,
		DropX:      dropX,
		DropY:      dropY,
		HasDropPos: hasPos,
	}
	if err := c.WriteJSON(proto.MsgFilePut, hdr); err != nil {
		s.status("✕ 发送失败: %v", err)
		return err
	}
	if err := transfer.Send(c, entries, total, progressFn(s, "↑ 发送", time.Now(), 0)); err != nil {
		s.status("✕ 发送失败: %v", err)
		return err
	}
	var res proto.FileResult
	if err := c.ReadJSON(proto.MsgResult, &res); err != nil {
		s.status("✕ 发送失败: %v", err)
		return err
	}
	if !res.OK {
		s.status("✕ 远程保存失败: %s", res.Error)
		return errors.New(res.Error)
	}
	if purpose == "drop" {
		dir := res.DestDir
		if dir == "" {
			dir = s.Host.Inbox
			if len(res.Paths) > 0 {
				dir = filepath.Dir(res.Paths[0])
			}
		}
		s.status("✓ 已发送 %d 个文件 (%s) → %s", n, host.HumanSize(total), dir)
	} else {
		s.status("✓ 本机复制的 %d 个文件已同步，可在远程 Ctrl+V 粘贴", n)
	}
	return nil
}

// Download fetches files the host offered and puts them on the local clipboard.
func (s *Session) Download(off proto.ClipFilesOffer) ([]string, error) {
	return s.downloadWithLimit(off, 0)
}

func (s *Session) downloadWithLimit(off proto.ClipFilesOffer, maxBytes int64) ([]string, error) {
	if off.ID == "" || strings.ContainsAny(off.ID, `/\`) || strings.Contains(off.ID, "..") {
		return nil, errors.New("非法的远程文件传输标识")
	}
	s.lockTransfer()
	defer s.xferMu.Unlock()
	s.activeTransfers.Add(1)
	defer s.activeTransfers.Add(-1)
	host.CleanTemp(s.opt.TempDir)

	// Never embed remote-supplied off.ID into local filesystem paths.
	dest := filepath.Join(s.opt.TempDir, "clip", newTransferID())
	if s.Host.FileProto >= 2 {
		return s.downloadV2(off, dest, maxBytes)
	}
	return s.downloadV1(off, dest, maxBytes)
}

func (s *Session) downloadV2(off proto.ClipFilesOffer, dest string, maxBytes int64) ([]string, error) {
	xferID := newTransferID()
	st := transfer.NewReceiveState(dest, false, xferID)
	t0 := time.Now()
	const maxNoProgress = 5
	const maxAttempts = 20
	noProgress := 0
	var lastErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		select {
		case <-s.xferCancel:
			st.CleanupPartial()
			s.status("✕ 下载已取消")
			return nil, errors.New("传输已取消")
		default:
		}

		st.VerifyOnDisk()
		c, err := proto.Dial(s.opt.Addr, s.opt.Password, proto.ChanFile)
		if err != nil {
			lastErr = err
			if errors.Is(err, proto.ErrBadPassword) {
				st.CleanupPartial()
				s.status("✕ 下载失败: %v", err)
				return nil, err
			}
			noProgress++
			if noProgress >= maxNoProgress {
				st.CleanupPartial()
				s.status("✕ 下载失败: %v", err)
				return nil, err
			}
			s.status("⏳ 连接中断，正在重试 (%d/%d)…", noProgress, maxNoProgress)
			if !sleepOrCancel(RetryBackoffs[min(noProgress-1, len(RetryBackoffs)-1)], s.xferCancel) {
				st.CleanupPartial()
				s.status("✕ 下载已取消")
				return nil, errors.New("传输已取消")
			}
			continue
		}

		c.SetWriteDeadline(time.Now().Add(transfer.IOTimeout))
		if err := c.WriteJSON(proto.MsgFileGetV2, proto.FileHeader{
			ID:           off.ID,
			TransferID:   xferID,
			ChunkSize:    transfer.DefaultChunkSize,
			ResumeIndex:  st.ResumeIndex(),
			ResumeOffset: st.ResumeOffset(),
			ResumePath:   st.ResumePath(),
		}); err != nil {
			c.Close()
			lastErr = err
		} else {
			var hdr proto.FileHeader
			c.SetReadDeadline(time.Now().Add(transfer.IOTimeout))
			if err := c.ReadJSON(proto.MsgFileHeader, &hdr); err != nil {
				c.Close()
				lastErr = err
			} else if hdr.Error != "" {
				c.Close()
				st.CleanupPartial()
				s.status("✕ 下载失败: %s", hdr.Error)
				return nil, errors.New(hdr.Error)
			} else if maxBytes > 0 && hdr.Total > maxBytes {
				c.Close()
				st.CleanupPartial()
				err := errors.New("远程文件实际大小超过自动接收上限")
				s.status("✕ 下载已拦截: %v", err)
				return nil, err
			} else {
				startBase := st.CompletedBytes()
				tops, adv, perm, rerr := transfer.ReceiveChunked(c, st, hdr.Total, progressFn(s, "↓ 接收", time.Now(), startBase))
				if rerr == nil {
					c.SetWriteDeadline(time.Now().Add(2 * time.Second))
					_ = c.WriteJSON(proto.MsgResult, proto.FileResult{OK: true})
					c.Close()
					s.setLocalClip(platform.ClipContent{Files: tops})
					if rate := fmtRate(hdr.Total, time.Since(t0)); rate != "" {
						s.status("✓ 远程复制的 %d 个文件 (%s，%s) 已就绪，可在本机 Ctrl+V 粘贴", off.Count, host.HumanSize(hdr.Total), rate)
					} else {
						s.status("✓ 远程复制的 %d 个文件 (%s) 已就绪，可在本机 Ctrl+V 粘贴", off.Count, host.HumanSize(hdr.Total))
					}
					return tops, nil
				}
				c.SetWriteDeadline(time.Now().Add(2 * time.Second))
				_ = c.WriteJSON(proto.MsgResult, proto.FileResult{OK: false, Permanent: perm, Error: rerr.Error()})
				c.Close()
				lastErr = rerr
				if perm {
					st.CleanupPartial()
					s.status("✕ 下载失败: %v", rerr)
					return nil, rerr
				}
				if adv > 0 {
					noProgress = 0
				} else {
					noProgress++
				}
				goto checkDlRetry
			}
		}
		noProgress++
	checkDlRetry:
		if noProgress >= maxNoProgress {
			st.CleanupPartial()
			s.status("✕ 下载失败: %v", lastErr)
			return nil, lastErr
		}
		pct := 0.0
		if off.Total > 0 {
			pct = float64(st.CompletedBytes()) * 100 / float64(off.Total)
		}
		s.status("⏳ 连接中断，正在从 %.0f%% 断点续传 (%d/%d)…", pct, noProgress, maxNoProgress)
		if !sleepOrCancel(RetryBackoffs[min(max(0, noProgress-1), len(RetryBackoffs)-1)], s.xferCancel) {
			st.CleanupPartial()
			s.status("✕ 下载已取消")
			return nil, errors.New("传输已取消")
		}
	}
	st.CleanupPartial()
	s.status("✕ 下载失败: %v", lastErr)
	return nil, lastErr
}

func (s *Session) downloadV1(off proto.ClipFilesOffer, dest string, maxBytes int64) ([]string, error) {
	c, err := proto.Dial(s.opt.Addr, s.opt.Password, proto.ChanFile)
	if err != nil {
		s.status("✕ 传输连接失败: %v", err)
		return nil, err
	}
	defer c.Close()
	if err := c.WriteJSON(proto.MsgFileGet, proto.FileHeader{ID: off.ID}); err != nil {
		s.status("✕ 下载失败: %v", err)
		return nil, err
	}
	var hdr proto.FileHeader
	if err := c.ReadJSON(proto.MsgFileHeader, &hdr); err != nil {
		s.status("✕ 下载失败: %v", err)
		return nil, err
	}
	if hdr.Error != "" {
		s.status("✕ 下载失败: %s", hdr.Error)
		return nil, errors.New(hdr.Error)
	}
	tops, err := transfer.ReceiveMax(c, dest, false, hdr.Total, maxBytes, progressFn(s, "↓ 接收", time.Now(), 0))
	if err != nil {
		s.status("✕ 下载失败: %v", err)
		return nil, err
	}
	s.setLocalClip(platform.ClipContent{Files: tops})
	s.status("✓ 远程复制的 %d 个文件 (%s) 已就绪，可在本机 Ctrl+V 粘贴", off.Count, host.HumanSize(hdr.Total))
	return tops, nil
}
