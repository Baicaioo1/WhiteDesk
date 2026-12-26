// Package host implements the controlled side: it streams the screen,
// injects input, syncs the clipboard and receives / serves files.
package host

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"landesk/internal/codec"
	"landesk/internal/platform"
	"landesk/internal/proto"
	"landesk/internal/transfer"
)

// Server is the host service.
type Server struct {
	Password      string
	Name          string
	DeviceID      string
	InboxDir      string
	TempDir       string
	Elevated      bool
	Screen        platform.Screen
	Input         platform.Injector
	Clip          platform.Clipboard                        // optional
	DropResolver  func(x, y int, fallbackDir string) string // optional
	WakeDisplay   func()                                    // optional: powers on display on start & connect
	SwitchDesktop func() bool                               // optional: attaches thread to Winlogon / Default desktop
	PowerAction   func(action string) error                 // optional: executes authenticated "reboot" or "shutdown"

	Logf          func(format string, args ...any)
	OnClients     func(n int)
	OnControllers func(names []string)

	tlsCfg       *tls.Config
	ln           net.Listener
	mu           sync.Mutex
	ctrls        map[*proto.Conn]string
	offers       map[string][]string
	offerIDs     []string
	inTransfers  map[string]*hostIncoming
	outTransfers map[string]*hostOutgoing
	clipGen      atomic.Uint64
	lastSet      string
	lastSent     string
	clipSetCh    chan clipSetReq
	closed       chan struct{}
	authSem      chan struct{}
	authMu       sync.Mutex
	authFails    map[string]*authFailState
}

const (
	maxConcurrentHandshakes = 16
	authFailWindow          = 5 * time.Minute
	authFailMax             = 5
	authLockDuration        = 30 * time.Second
)

type authFailState struct {
	count       int
	windowStart time.Time
	lockedUntil time.Time
}

type hostIncoming struct {
	mu         sync.Mutex
	connMu     sync.Mutex
	activeConn *proto.Conn
	dest       string
	purpose    string
	count      int
	total      int64
	state      *transfer.ReceiveState
	lastActive atomic.Int64
	done       bool
}

type hostOutgoing struct {
	mu         sync.Mutex
	connMu     sync.Mutex
	activeConn *proto.Conn
	entries    []proto.Entry
	total      int64
	count      int
	lastActive atomic.Int64
	done       bool
}

// SetInboxDir updates the receive directory safely while the server is running.
func (s *Server) SetInboxDir(dir string) {
	s.mu.Lock()
	s.InboxDir = dir
	s.mu.Unlock()
}

func (s *Server) getInboxDir() string {
	s.mu.Lock()
	d := s.InboxDir
	s.mu.Unlock()
	return d
}

type clipSetReq struct {
	cc   platform.ClipContent
	done chan struct{}
}

// SetClipboard attaches or replaces the clipboard provider safely at runtime.
func (s *Server) SetClipboard(c platform.Clipboard) {
	s.mu.Lock()
	s.Clip = c
	s.mu.Unlock()
}

// GetClipboard returns the current clipboard provider.
func (s *Server) GetClipboard() platform.Clipboard {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Clip
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Server) recoverSession(tag string) {
	if r := recover(); r != nil {
		log.Printf("host %s panic: %v\n%s", tag, r, debug.Stack())
		s.logf("内部异常已恢复 (%s): %v", tag, r)
	}
}

func randID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Listen starts serving on addr (e.g. ":7890").
func (s *Server) Listen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return s.Serve(ln)
}

// ListenAuto tries preferredPort first (with brief retries for sockets closing
// after a local toggle), then automatically falls back to nearby free ports
// when preferredPort (e.g. 7890) is occupied by another local program such as
// Clash / proxy tools. Returns the actual bound TCP port.
func (s *Server) ListenAuto(preferredPort int) (int, error) {
	if preferredPort <= 0 {
		preferredPort = 7890
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if ln, err := net.Listen("tcp", ":"+strconv.Itoa(preferredPort)); err == nil {
			if err := s.Serve(ln); err != nil {
				return 0, err
			}
			return preferredPort, nil
		} else {
			lastErr = err
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Skip 7891 (UDP discovery / Clash SOCKS default).
	fallbacks := []int{7892, 7893, 7894, 7895, 7896, 7897, 7898, 7899, 17890, 17891, 17892}
	for _, p := range fallbacks {
		if p == preferredPort {
			continue
		}
		if ln, err := net.Listen("tcp", ":"+strconv.Itoa(p)); err == nil {
			if err := s.Serve(ln); err != nil {
				return 0, err
			}
			return p, nil
		} else {
			lastErr = err
		}
	}
	return 0, lastErr
}

// SetPassword updates the access password dynamically without restarting the listener.
func (s *Server) SetPassword(pw string) {
	s.mu.Lock()
	s.Password = pw
	s.mu.Unlock()
}

func (s *Server) getPassword() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Password
}

// SetName updates the host's advertised device name dynamically.
func (s *Server) SetName(name string) {
	s.mu.Lock()
	s.Name = name
	s.mu.Unlock()
}

func (s *Server) getName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Name
}

// Controllers returns the display names/IPs of all currently connected remote controllers.
func (s *Server) Controllers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.ctrls))
	for _, label := range s.ctrls {
		if label != "" {
			out = append(out, label)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Server) notifyClients() {
	n := s.clientCount()
	names := s.Controllers()
	if s.OnClients != nil {
		s.OnClients(n)
	}
	if s.OnControllers != nil {
		s.OnControllers(names)
	}
}

// Serve starts serving on an existing listener (non-blocking).
func (s *Server) Serve(ln net.Listener) error {
	cfg, err := proto.ServerTLSConfig()
	if err != nil {
		ln.Close()
		return err
	}
	s.tlsCfg = cfg
	s.ln = ln
	s.ctrls = map[*proto.Conn]string{}
	s.offers = map[string][]string{}
	s.inTransfers = map[string]*hostIncoming{}
	s.outTransfers = map[string]*hostOutgoing{}
	s.clipSetCh = make(chan clipSetReq, 16)
	s.closed = make(chan struct{})
	s.authSem = make(chan struct{}, maxConcurrentHandshakes)
	s.authFails = map[string]*authFailState{}
	if s.WakeDisplay != nil {
		s.WakeDisplay()
	}
	go s.acceptLoop()
	go s.clipSetterLoop()
	go s.clipLoop()
	go s.transferReaper()
	return nil
}

// Addr returns the listening address.
func (s *Server) Addr() net.Addr { return s.ln.Addr() }

// Close stops the server, notifies active controllers immediately, and drops all connections.
func (s *Server) Close() {
	select {
	case <-s.closed:
		return
	default:
	}
	s.mu.Lock()
	ctrls := make([]*proto.Conn, 0, len(s.ctrls))
	for c := range s.ctrls {
		ctrls = append(ctrls, c)
	}
	inTrs := make([]*hostIncoming, 0, len(s.inTransfers))
	for _, tr := range s.inTransfers {
		inTrs = append(inTrs, tr)
	}
	s.inTransfers = map[string]*hostIncoming{}
	s.outTransfers = map[string]*hostOutgoing{}
	s.mu.Unlock()
	for _, c := range ctrls {
		c.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
		_ = c.WriteMsg(proto.MsgHostExit)
	}
	close(s.closed)
	s.ln.Close()
	for _, c := range ctrls {
		c.Close()
	}
	for _, tr := range inTrs {
		tr.connMu.Lock()
		ac := tr.activeConn
		tr.connMu.Unlock()
		if ac != nil {
			_ = ac.Close()
		}
		if tr.mu.TryLock() {
			tr.state.CleanupPartial()
			tr.mu.Unlock()
		}
	}
}

func (s *Server) allowAuthAttempt(ip string, now time.Time) bool {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	st, ok := s.authFails[ip]
	if !ok {
		return true
	}
	if now.Before(st.lockedUntil) {
		return false
	}
	if now.Sub(st.windowStart) > authFailWindow {
		delete(s.authFails, ip)
	}
	return true
}

func (s *Server) recordAuthFailure(ip string, now time.Time) bool {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if s.authFails == nil {
		s.authFails = map[string]*authFailState{}
	}
	st, ok := s.authFails[ip]
	if !ok || now.Sub(st.windowStart) > authFailWindow {
		st = &authFailState{windowStart: now}
		s.authFails[ip] = st
	}
	st.count++
	if st.count >= authFailMax {
		st.lockedUntil = now.Add(authLockDuration)
		st.count = 0
		st.windowStart = now
		return true
	}
	return false
}

func (s *Server) clearAuthFailure(ip string) {
	s.authMu.Lock()
	delete(s.authFails, ip)
	s.authMu.Unlock()
}

func (s *Server) acceptLoop() {
	defer s.recoverSession("acceptLoop")
	for {
		raw, err := s.ln.Accept()
		if err != nil {
			return
		}
		remoteIP := hostOnly(raw.RemoteAddr())
		if !s.allowAuthAttempt(remoteIP, time.Now()) {
			raw.Close()
			continue
		}
		select {
		case s.authSem <- struct{}{}:
		default:
			raw.Close()
			continue
		}
		go func(ip string) {
			defer s.recoverSession("conn")
			released := false
			release := func() {
				if !released {
					released = true
					<-s.authSem
				}
			}
			defer release()
			c, ch, err := proto.Accept(raw, s.tlsCfg, s.getPassword())
			if err != nil {
				if errors.Is(err, proto.ErrBadPassword) {
					locked := s.recordAuthFailure(ip, time.Now())
					if locked {
						s.logf("%s 密码连续错误已触发临时锁定 (%s)", ip, authLockDuration)
					} else {
						s.logf("%s 尝试连接，但密码错误", raw.RemoteAddr())
					}
				}
				raw.Close()
				return
			}
			s.clearAuthFailure(ip)
			release()
			defer c.Close()
			done := make(chan struct{})
			defer close(done)
			go func() {
				select {
				case <-s.closed:
					c.Close()
				case <-done:
				}
			}()
			switch ch {
			case proto.ChanControl:
				s.handleControl(c)
			case proto.ChanVideo:
				s.handleVideo(c)
			case proto.ChanFile:
				s.handleFile(c)
			}
		}(remoteIP)
	}
}

func (s *Server) clientCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.ctrls)
}

func (s *Server) handleControl(c *proto.Conn) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if s.WakeDisplay != nil {
		s.WakeDisplay()
	}
	if s.SwitchDesktop != nil {
		s.SwitchDesktop()
	}
	if err := c.WriteJSON(proto.MsgHostInfo, proto.HostInfo{
		Name:      s.getName(),
		DeviceID:  s.DeviceID,
		Elevated:  s.Elevated,
		Inbox:     s.getInboxDir(),
		OS:        runtime.GOOS,
		FileProto: 2,
	}); err != nil {
		return
	}
	remoteIP := hostOnly(c.RemoteAddr())
	s.mu.Lock()
	s.ctrls[c] = remoteIP
	s.mu.Unlock()
	loggedConnect := false
	s.notifyClients()
	defer func() {
		s.mu.Lock()
		who, wasCtrl := s.ctrls[c]
		delete(s.ctrls, c)
		s.mu.Unlock()
		if wasCtrl {
			if !loggedConnect {
				s.logf("%s 已断开", who)
			} else {
				s.logf("%s 已结束远程控制", who)
			}
			s.notifyClients()
		}
	}()
	var pendClipDone chan struct{}
	for {
		t, b, err := c.ReadMsg()
		if err != nil {
			return
		}
		if !loggedConnect && t != proto.MsgClientInfo && t != proto.MsgPowerCmd {
			loggedConnect = true
			s.logf("%s 已连接并开始控制本机", remoteIP)
		}
		if s.SwitchDesktop != nil {
			s.SwitchDesktop()
		}
		switch t {
		case proto.MsgClientInfo:
			var ci proto.ClientInfo
			if json.Unmarshal(b, &ci) == nil {
				label := remoteIP
				if nm := strings.TrimSpace(ci.Name); nm != "" {
					label = fmt.Sprintf("%s (%s)", nm, remoteIP)
				}
				s.mu.Lock()
				if _, ok := s.ctrls[c]; ok {
					s.ctrls[c] = label
				}
				s.mu.Unlock()
				if !loggedConnect {
					loggedConnect = true
					s.logf("%s 已连接并开始控制本机", label)
				}
				s.notifyClients()
			}
		case proto.MsgPowerCmd:
			// One-shot authenticated power command; do not register as an interactive viewer.
			s.mu.Lock()
			delete(s.ctrls, c)
			s.mu.Unlock()
			s.notifyClients()

			var pc proto.PowerCmd
			if json.Unmarshal(b, &pc) != nil || (pc.Action != "reboot" && pc.Action != "shutdown") {
				_ = c.WriteJSON(proto.MsgPowerAck, proto.FileResult{OK: false, Error: "无效的电源指令"})
				return
			}
			if s.PowerAction == nil {
				_ = c.WriteJSON(proto.MsgPowerAck, proto.FileResult{OK: false, Error: "被控端不支持远程电源控制"})
				return
			}
			by := remoteIP
			if strings.TrimSpace(pc.By) != "" {
				by = fmt.Sprintf("%s (%s)", strings.TrimSpace(pc.By), remoteIP)
			}
			actName := "重启"
			if pc.Action == "shutdown" {
				actName = "关机"
			}
			s.logf("收到来自 %s 的远程%s指令，即将执行…", by, actName)
			_ = c.WriteJSON(proto.MsgPowerAck, proto.FileResult{OK: true})
			go func(act string) {
				time.Sleep(350 * time.Millisecond)
				if err := s.PowerAction(act); err != nil {
					s.logf("执行远程%s失败: %v", actName, err)
				}
			}(pc.Action)
			return
		case proto.MsgMouseMove:
			if x, y, err := proto.DecMouseMove(b); err == nil {
				s.Input.MouseMove(x, y)
			}
		case proto.MsgMouseButton:
			if btn, down, err := proto.DecMouseButton(b); err == nil {
				s.Input.MouseButton(btn, down)
			}
		case proto.MsgWheel:
			if d, h, err := proto.DecWheel(b); err == nil {
				s.Input.Wheel(d, h)
			}
		case proto.MsgKey:
			if vk, scan, fl, err := proto.DecKey(b); err == nil {
				// Ensure any preceding MsgClip write completes BEFORE injecting
				// paste keys (Ctrl+V / Shift+Insert) so paste never sees stale text!
				if pendClipDone != nil && fl&proto.KeyUp == 0 && (vk == 0x56 /*V*/ || vk == 0x2D /*Insert*/) {
					select {
					case <-pendClipDone:
					case <-time.After(200 * time.Millisecond):
					}
					pendClipDone = nil
				}
				s.Input.Key(vk, scan, fl&proto.KeyExtended != 0, fl&proto.KeyUp != 0)
			}
		case proto.MsgClip:
			var cd proto.ClipData
			if json.Unmarshal(b, &cd) == nil {
				pendClipDone = s.enqueueSetClip(platform.ClipContent{Text: cd.Text, HasText: cd.HasText, DIB: cd.DIB})
			}
		case proto.MsgPing:
		}
	}
}

func hostOnly(a net.Addr) string {
	h, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	return h
}

func (s *Server) enqueueSetClip(cc platform.ClipContent) chan struct{} {
	done := make(chan struct{})
	select {
	case s.clipSetCh <- clipSetReq{cc: cc, done: done}:
	default:
		// Drop oldest pending clipboard write if flooded.
		select {
		case old := <-s.clipSetCh:
			close(old.done)
		default:
		}
		select {
		case s.clipSetCh <- clipSetReq{cc: cc, done: done}:
		default:
			close(done)
		}
	}
	return done
}

func (s *Server) clipSetterLoop() {
	defer s.recoverSession("clipSetterLoop")
	for {
		select {
		case <-s.closed:
			return
		case req := <-s.clipSetCh:
			s.setClip(req.cc)
			close(req.done)
		}
	}
}

func (s *Server) setClip(cc platform.ClipContent) {
	defer s.recoverSession("setClip")
	clip := s.GetClipboard()
	if clip == nil {
		return
	}
	s.mu.Lock()
	s.lastSet = cc.Hash()
	s.mu.Unlock()
	if err := clip.Set(cc); err != nil {
		s.logf("设置剪贴板失败: %v", err)
	}
}

func (s *Server) broadcast(t byte, v any) {
	s.mu.Lock()
	conns := make([]*proto.Conn, 0, len(s.ctrls))
	for c := range s.ctrls {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		conn := c
		go func() {
			conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_ = conn.WriteJSON(t, v)
		}()
	}
}

// NotifyNotice sends a status notice to all connected viewers without blocking.
func (s *Server) NotifyNotice(text string) {
	s.broadcast(proto.MsgNotice, proto.Notice{Text: text})
}

func (s *Server) clipLoop() {
	defer s.recoverSession("clipLoop")
	for {
		clip := s.GetClipboard()
		if clip == nil {
			select {
			case <-s.closed:
				return
			case <-time.After(500 * time.Millisecond):
				continue
			}
		}
		var cc platform.ClipContent
		var ok bool
		select {
		case <-s.closed:
			return
		case cc, ok = <-clip.Updates():
			if !ok {
				time.Sleep(300 * time.Millisecond)
				continue
			}
		}
		if cc.Empty() {
			continue
		}
		h := cc.Hash()
		s.mu.Lock()
		skip := h == s.lastSet || h == s.lastSent || len(s.ctrls) == 0
		if !skip {
			s.lastSent = h
		}
		s.mu.Unlock()
		if skip {
			continue
		}
		if len(cc.Files) > 0 {
			gen := s.clipGen.Add(1)
			files := append([]string(nil), cc.Files...)
			go func() {
				defer s.recoverSession("clipScan")
				entries, total, err := transfer.Scan(files)
				if err != nil || s.clipGen.Load() != gen {
					return
				}
				n := 0
				for _, e := range entries {
					if !e.Dir {
						n++
					}
				}
				id := randID()
				s.mu.Lock()
				if s.clipGen.Load() != gen {
					s.mu.Unlock()
					return
				}
				s.offers[id] = files
				s.offerIDs = append(s.offerIDs, id)
				if len(s.offerIDs) > 16 {
					delete(s.offers, s.offerIDs[0])
					s.offerIDs = s.offerIDs[1:]
				}
				s.mu.Unlock()
				s.broadcast(proto.MsgClipFiles, proto.ClipFilesOffer{ID: id, Names: transfer.TopNames(files), Count: n, Total: total})
			}()
		} else {
			s.clipGen.Add(1)
			s.broadcast(proto.MsgClip, proto.ClipData{Text: cc.Text, HasText: cc.HasText, DIB: cc.DIB})
		}
	}
}

func (s *Server) handleFile(c *proto.Conn) {
	t, b, err := c.ReadMsg()
	if err != nil {
		return
	}
	var hdr proto.FileHeader
	if err := json.Unmarshal(b, &hdr); err != nil {
		return
	}
	who := hostOnly(c.RemoteAddr())
	switch t {
	case proto.MsgFilePut:
		inbox := s.getInboxDir()
		dest, unique := inbox, true
		switch hdr.Purpose {
		case "clip":
			dest, unique = filepath.Join(s.TempDir, "clip", randID()), false
		case "drop":
			if hdr.HasDropPos && s.DropResolver != nil {
				if cand := s.DropResolver(hdr.DropX, hdr.DropY, inbox); writableDir(cand) {
					dest = cand
				}
			}
		}
		tops, err := transfer.Receive(c, dest, unique, hdr.Total, nil)
		if err != nil {
			c.WriteJSON(proto.MsgResult, proto.FileResult{Error: err.Error()})
			s.logf("接收 %s 的文件失败: %v", who, err)
			return
		}
		c.WriteJSON(proto.MsgResult, proto.FileResult{OK: true, Paths: tops, DestDir: dest})
		if hdr.Purpose == "drop" {
			s.logf("收到 %s 拖入的 %d 个文件 (%s) → %s", who, hdr.Count, HumanSize(hdr.Total), dest)
		} else if len(tops) > 0 {
			// Only clipboard sync (Ctrl+C) touches the remote clipboard;
			// drag-and-drop saves straight into the target folder!
			s.setClip(platform.ClipContent{Files: tops})
		}
	case proto.MsgFileGet:
		s.mu.Lock()
		paths := s.offers[hdr.ID]
		s.mu.Unlock()
		if paths == nil {
			c.WriteJSON(proto.MsgFileHeader, proto.FileHeader{Error: "文件已失效，请重新复制"})
			return
		}
		entries, total, err := transfer.Scan(paths)
		if err != nil {
			c.WriteJSON(proto.MsgFileHeader, proto.FileHeader{Error: err.Error()})
			return
		}
		if err := c.WriteJSON(proto.MsgFileHeader, proto.FileHeader{ID: hdr.ID, Count: len(entries), Total: total}); err != nil {
			return
		}
		if err := transfer.Send(c, entries, total, nil); err != nil {
			s.logf("向 %s 发送文件失败: %v", who, err)
			return
		}
		// wait for the peer to close so all data is delivered
		c.ReadMsg()
	case proto.MsgFilePutV2:
		s.handleFilePutV2(c, hdr, who)
	case proto.MsgFileGetV2:
		s.handleFileGetV2(c, hdr, who)
	}
}

func (s *Server) handleFilePutV2(c *proto.Conn, hdr proto.FileHeader, who string) {
	tid := hdr.TransferID
	if tid == "" {
		tid = randID()
	}
	s.mu.Lock()
	tr := s.inTransfers[tid]
	inbox := s.InboxDir
	s.mu.Unlock()

	// Resolve destination & sweep temp outside s.mu so slow osascript/disk I/O never stalls control sessions.
	var newDest string
	var newUnique bool
	if tr == nil {
		newDest, newUnique = inbox, true
		switch hdr.Purpose {
		case "clip":
			CleanTemp(s.TempDir)
			newDest, newUnique = filepath.Join(s.TempDir, "clip", randID()), false
		case "drop":
			if hdr.HasDropPos && s.DropResolver != nil {
				if cand := s.DropResolver(hdr.DropX, hdr.DropY, inbox); writableDir(cand) {
					newDest = cand
				}
			}
		}
	}

	var prev *proto.Conn
	s.mu.Lock()
	tr = s.inTransfers[tid]
	if tr == nil {
		if newDest == "" {
			newDest, newUnique = s.InboxDir, true
		}
		tr = &hostIncoming{
			dest:    newDest,
			purpose: hdr.Purpose,
			count:   hdr.Count,
			total:   hdr.Total,
			state:   transfer.NewReceiveState(newDest, newUnique, tid),
		}
		tr.lastActive.Store(time.Now().UnixNano())
		s.inTransfers[tid] = tr
	}
	tr.connMu.Lock()
	prev = tr.activeConn
	tr.activeConn = c
	tr.connMu.Unlock()
	tr.lastActive.Store(time.Now().UnixNano())
	s.mu.Unlock()

	if prev != nil && prev != c {
		_ = prev.Close()
	}

	tr.mu.Lock()
	defer func() {
		tr.mu.Unlock()
		tr.connMu.Lock()
		if tr.activeConn == c {
			tr.activeConn = nil
		}
		tr.connMu.Unlock()
	}()

	if tr.done {
		c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_ = c.WriteJSON(proto.MsgFileResume, proto.FileResume{OK: false, Permanent: true, Error: "传输已结束或已取消"})
		return
	}

	tr.state.VerifyOnDisk()
	tr.lastActive.Store(time.Now().UnixNano())
	chunkSize := transfer.ClampChunkSize(hdr.ChunkSize)
	c.SetWriteDeadline(time.Now().Add(transfer.IOTimeout))
	if err := c.WriteJSON(proto.MsgFileResume, proto.FileResume{
		OK:           true,
		DestDir:      tr.dest,
		ChunkSize:    chunkSize,
		ResumeIndex:  tr.state.ResumeIndex(),
		ResumeOffset: tr.state.ResumeOffset(),
		ResumePath:   tr.state.ResumePath(),
	}); err != nil {
		return
	}

	tops, _, perm, err := transfer.ReceiveChunked(c, tr.state, hdr.Total, nil)
	if err != nil {
		c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_ = c.WriteJSON(proto.MsgResult, proto.FileResult{OK: false, Error: err.Error(), Permanent: perm})
		if perm {
			tr.done = true
			tr.state.CleanupPartial()
			s.mu.Lock()
			if s.inTransfers[tid] == tr {
				delete(s.inTransfers, tid)
			}
			s.mu.Unlock()
			s.logf("接收 %s 的文件失败: %v", who, err)
		} else {
			tr.lastActive.Store(time.Now().UnixNano())
			s.logf("接收 %s 的文件中断（已保留断点 %s），等待续传: %v", who, HumanSize(tr.state.CompletedBytes()), err)
		}
		return
	}

	tr.done = true
	s.mu.Lock()
	if s.inTransfers[tid] == tr {
		delete(s.inTransfers, tid)
	}
	s.mu.Unlock()
	c.SetWriteDeadline(time.Now().Add(transfer.IOTimeout))
	_ = c.WriteJSON(proto.MsgResult, proto.FileResult{OK: true, Paths: tops, DestDir: tr.dest})
	if tr.purpose == "drop" {
		s.logf("收到 %s 拖入的 %d 个文件 (%s) → %s", who, tr.count, HumanSize(tr.total), tr.dest)
	} else if len(tops) > 0 {
		s.setClip(platform.ClipContent{Files: tops})
	}
}

func (s *Server) handleFileGetV2(c *proto.Conn, hdr proto.FileHeader, who string) {
	tid := hdr.TransferID
	if tid == "" {
		tid = randID()
	}
	s.mu.Lock()
	out := s.outTransfers[tid]
	paths := s.offers[hdr.ID]
	s.mu.Unlock()

	if out == nil {
		if paths == nil {
			c.SetWriteDeadline(time.Now().Add(2 * time.Second))
			_ = c.WriteJSON(proto.MsgFileHeader, proto.FileHeader{Error: "文件已失效，请重新复制"})
			return
		}
		entries, total, err := transfer.Scan(paths)
		if err != nil {
			c.SetWriteDeadline(time.Now().Add(2 * time.Second))
			_ = c.WriteJSON(proto.MsgFileHeader, proto.FileHeader{Error: err.Error()})
			return
		}
		n := 0
		for _, e := range entries {
			if !e.Dir {
				n++
			}
		}
		s.mu.Lock()
		out = s.outTransfers[tid]
		if out == nil {
			out = &hostOutgoing{entries: entries, total: total, count: n}
			out.lastActive.Store(time.Now().UnixNano())
			s.outTransfers[tid] = out
		}
		s.mu.Unlock()
	}

	s.mu.Lock()
	out.connMu.Lock()
	prev := out.activeConn
	out.activeConn = c
	out.connMu.Unlock()
	out.lastActive.Store(time.Now().UnixNano())
	s.mu.Unlock()
	if prev != nil && prev != c {
		_ = prev.Close()
	}

	out.mu.Lock()
	defer func() {
		out.mu.Unlock()
		out.connMu.Lock()
		if out.activeConn == c {
			out.activeConn = nil
		}
		out.connMu.Unlock()
	}()

	if out.done {
		c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_ = c.WriteJSON(proto.MsgFileHeader, proto.FileHeader{Error: "传输已结束，请重新复制"})
		return
	}

	startIdx := hdr.ResumeIndex
	startOff := hdr.ResumeOffset
	if startIdx < 0 || startIdx > len(out.entries) || startOff < 0 ||
		(startIdx < len(out.entries) && hdr.ResumePath != "" && out.entries[startIdx].Path != hdr.ResumePath) ||
		(startIdx < len(out.entries) && startOff > out.entries[startIdx].Size) {
		c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_ = c.WriteJSON(proto.MsgFileHeader, proto.FileHeader{Error: "断点状态已失效，请重新复制"})
		return
	}

	out.lastActive.Store(time.Now().UnixNano())
	chunkSize := transfer.ClampChunkSize(hdr.ChunkSize)
	c.SetWriteDeadline(time.Now().Add(transfer.IOTimeout))
	if err := c.WriteJSON(proto.MsgFileHeader, proto.FileHeader{
		ID:           hdr.ID,
		TransferID:   tid,
		Count:        out.count,
		Total:        out.total,
		ChunkSize:    chunkSize,
		ResumeIndex:  startIdx,
		ResumeOffset: startOff,
	}); err != nil {
		return
	}

	res, _, err := transfer.SendChunked(c, out.entries, out.total, startIdx, startOff, chunkSize, nil)
	if (err == nil && res.OK) || transfer.IsPermanent(err) || res.Permanent {
		out.done = true
		s.mu.Lock()
		if s.outTransfers[tid] == out {
			delete(s.outTransfers, tid)
		}
		s.mu.Unlock()
		if err != nil {
			s.logf("向 %s 发送文件失败: %v", who, err)
		}
		return
	}
	out.lastActive.Store(time.Now().UnixNano())
	if err != nil {
		s.logf("向 %s 发送文件中断，等待续传: %v", who, err)
	}
}

func (s *Server) transferReaper() {
	defer s.recoverSession("transferReaper")
	tk := time.NewTicker(2 * time.Minute)
	defer tk.Stop()
	for {
		select {
		case <-s.closed:
			return
		case <-tk.C:
			cutoff := time.Now().Add(-15 * time.Minute).UnixNano()
			var expired []*hostIncoming
			s.mu.Lock()
			for k, tr := range s.inTransfers {
				tr.connMu.Lock()
				busy := tr.activeConn != nil
				tr.connMu.Unlock()
				if !busy && tr.lastActive.Load() < cutoff {
					delete(s.inTransfers, k)
					expired = append(expired, tr)
				}
			}
			for k, out := range s.outTransfers {
				out.connMu.Lock()
				busy := out.activeConn != nil
				out.connMu.Unlock()
				if !busy && out.lastActive.Load() < cutoff {
					delete(s.outTransfers, k)
				}
			}
			s.mu.Unlock()
			s.authMu.Lock()
			now := time.Now()
			for ip, st := range s.authFails {
				if now.After(st.lockedUntil) && now.Sub(st.windowStart) > authFailWindow {
					delete(s.authFails, ip)
				}
			}
			s.authMu.Unlock()
			for _, tr := range expired {
				if tr.mu.TryLock() {
					tr.done = true
					tr.state.CleanupPartial()
					tr.mu.Unlock()
				}
			}
		}
	}
}

// HumanSize formats a byte count.
func HumanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// ---- video ----

func writableDir(dir string) bool {
	if dir == "" {
		return false
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".landesk-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

const maxInflight = 2

// CalcBitrate computes a distinct target H.264 bitrate (bps) for each quality
// mode, scaled by pixel area and frame-rate cap.
func CalcBitrate(w, h, fps, mode int) int {
	base, capBR := 38_000_000, 65_000_000 // ModeAuto default
	switch mode {
	case proto.ModeSmooth:
		base, capBR = 8_000_000, 20_000_000
	case proto.ModeBalanced:
		base, capBR = 22_000_000, 42_000_000
	case proto.ModeSharp:
		base, capBR = 60_000_000, 100_000_000
	}
	scale := float64(max(1, w*h)) / (1920.0 * 1080.0)
	if scale < 0.5 {
		scale = 0.5
	} else if scale > 2.4 {
		scale = 2.4
	}
	switch {
	case fps > 60:
		scale *= 1.25
	case fps > 0 && fps <= 30:
		scale *= 0.72
	}
	br := int(float64(base) * scale)
	if br < 2_000_000 {
		return 2_000_000
	}
	return min(br, capBR)
}

func calcBitrate(w, h, fps, mode int) int {
	return CalcBitrate(w, h, fps, mode)
}

func sameMonitors(a, b []proto.Monitor) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *Server) handleVideo(c *proto.Conn) {
	runtime.LockOSThread() // GDI objects are happiest on one thread
	defer runtime.UnlockOSThread()

	var vs proto.VideoSettings
	if err := c.ReadJSON(proto.MsgVideoStart, &vs); err != nil {
		return
	}
	settings := make(chan proto.VideoSettings, 8)
	acks := make(chan struct{}, 32)
	idrReq := make(chan struct{}, 4)
	done := make(chan struct{})
	videoDone := make(chan struct{})
	defer close(videoDone)
	go func() {
		defer s.recoverSession("videoCtrl")
		defer close(done)
		for {
			t, b, err := c.ReadMsg()
			if err != nil {
				return
			}
			switch t {
			case proto.MsgFrameAck:
				select {
				case acks <- struct{}{}:
				default:
				}
			case proto.MsgRequestIDR:
				select {
				case idrReq <- struct{}{}:
				default:
				}
			case proto.MsgVideoSettings:
				var v proto.VideoSettings
				if json.Unmarshal(b, &v) == nil {
					select {
					case settings <- v:
					case <-videoDone:
						return
					default:
						select {
						case <-settings:
						default:
						}
						select {
						case settings <- v:
						case <-videoDone:
							return
						default:
						}
					}
				}
			}
		}
	}()

	var (
		h264Cap    platform.H264Capturer
		capt       platform.Capturer
		enc        *codec.Encoder
		mons       []proto.Monitor
		inflight   int
		stallSince time.Time
		forceIDR   bool
		lastChk    time.Time
		sent       *proto.ScreenInfo
		method     string
		lastOpen   time.Time
		nextTick   time.Time

		lastCursor = byte(254) // force initial send
		statT      = time.Now()
		statFrames int
		statBytes  int64
		statCaps   int
		statEncs   int
		statCapMs  float64
		statEncMs  float64
	)
	closeCaps := func() {
		if h264Cap != nil {
			h264Cap.Close()
			h264Cap = nil
		}
		if capt != nil {
			capt.Close()
			capt = nil
		}
	}
	defer closeCaps()

	fpsVal := func() int {
		if vs.FPS <= 0 || vs.FPS > 144 {
			return 60
		}
		return vs.FPS
	}
	interval := func() time.Duration {
		return time.Second / time.Duration(fpsVal())
	}

	open := func() error {
		closeCaps()
		if s.WakeDisplay != nil {
			s.WakeDisplay()
		}
		if s.SwitchDesktop != nil {
			s.SwitchDesktop()
		}
		inflight = 0
		stallSince = time.Time{}
		m, err := s.Screen.Monitors()
		if err != nil || len(m) == 0 {
			return fmt.Errorf("no monitors: %v", err)
		}
		mons = m
		if vs.Monitor < 0 || vs.Monitor >= len(mons) {
			vs.Monitor = 0
			for i, mm := range mons {
				if mm.Primary {
					vs.Monitor = i
				}
			}
		}
		mon := mons[vs.Monitor]
		outW, outH := mon.W, mon.H

		// Prefer GPU H.264 pipeline unless lossless tile mode was requested.
		if vs.Mode != proto.ModeLossless {
			if hp, ok := s.Screen.(platform.H264Provider); ok {
				fps := fpsVal()
				if hc, err := hp.OpenH264(mon, fps, calcBitrate(mon.W, mon.H, fps, vs.Mode)); err == nil {
					h264Cap = hc
					method = hc.Method()
					outW, outH = hc.Size()
					forceIDR = true
					enc = nil
				}
			}
		}
		if h264Cap == nil {
			cp, err := s.Screen.Open(mon)
			if err != nil {
				return err
			}
			capt = cp
			method = "?"
			if mn, ok := cp.(platform.MethodNamer); ok {
				method = mn.Method()
			}
			if enc == nil || enc.W != mon.W || enc.H != mon.H {
				enc = codec.NewEncoder(mon.W, mon.H, vs.Mode)
			} else {
				enc.ForceFull()
			}
		}
		lastOpen = time.Now()
		lastChk = time.Now()
		info := proto.ScreenInfo{Monitors: mons, Current: vs.Monitor, W: outW, H: outH}
		// Always emit MsgScreenInfo when a new H.264 encoder instance starts so
		// the viewer resets its decoder PTS & state cleanly after UAC / desktop switches!
		if h264Cap == nil && sent != nil && sent.Current == info.Current && sent.W == info.W && sent.H == info.H && sameMonitors(sent.Monitors, info.Monitors) {
			return nil
		}
		sent = &info
		return c.WriteJSON(proto.MsgScreenInfo, info)
	}

	type outPacket struct {
		msg  byte
		flag byte
		hasF bool
		data []byte
	}
	txCh := make(chan outPacket, 2)
	txErr := make(chan struct{})
	go func() {
		defer s.recoverSession("videoTX")
		defer close(txErr)
		for pkt := range txCh {
			var err error
			if pkt.hasF {
				err = c.WriteMsg(pkt.msg, []byte{pkt.flag}, pkt.data)
			} else {
				err = c.WriteMsg(pkt.msg, pkt.data)
			}
			if err != nil {
				return
			}
		}
	}()
	defer close(txCh)

	if err := open(); err != nil {
		s.logf("屏幕捕获失败: %v", err)
	}

	for {
		// 1. Drain control signals & acks without blocking.
		select {
		case <-done:
			return
		case <-s.closed:
			return
		default:
		}
	drainLoop:
		for {
			select {
			case <-done:
				return
			case <-s.closed:
				return
			case <-acks:
				if inflight > 0 {
					inflight--
				}
			case <-idrReq:
				forceIDR = true
			case v := <-settings:
				reopen := v.Monitor != vs.Monitor || v.Mode != vs.Mode
				vs = v
				if reopen {
					open()
				} else if h264Cap != nil {
					w, h := h264Cap.Size()
					h264Cap.SetRate(fpsVal(), calcBitrate(w, h, fpsVal(), vs.Mode))
					forceIDR = true
				} else if enc != nil {
					enc.SetMode(vs.Mode)
				}
			default:
				break drainLoop
			}
		}

		// 2. Cursor shape updates immediately (zero flow-control delay).
		if cs, ok := s.Screen.(platform.CursorSource); ok {
			if id := cs.CursorID(); id != lastCursor {
				lastCursor = id
				if err := c.WriteMsg(proto.MsgCursor, []byte{id}); err != nil {
					return
				}
			}
		}

		// 3. Emit 1-second telemetry stats.
		if elapsed := time.Since(statT); elapsed >= time.Second {
			st := proto.Stats{Method: method, FPS: statFrames, Kbps: int(float64(statBytes*8) / 1000 / elapsed.Seconds())}
			if statCaps > 0 {
				st.CapMs = statCapMs / float64(statCaps)
			}
			if statEncs > 0 {
				st.EncMs = statEncMs / float64(statEncs)
			}
			c.WriteJSON(proto.MsgStats, st)
			statT, statFrames, statBytes, statCaps, statEncs, statCapMs, statEncMs = time.Now(), 0, 0, 0, 0, 0, 0
		}

		// 4. Periodic monitor / fallback / Winlogon desktop switch check.
		if time.Since(lastChk) > 800*time.Millisecond {
			lastChk = time.Now()
			deskSwitched := s.SwitchDesktop != nil && s.SwitchDesktop()
			m, err := s.Screen.Monitors()
			_, hasH264 := s.Screen.(platform.H264Provider)
			retryGPU := hasH264 && h264Cap == nil && vs.Mode != proto.ModeLossless && time.Since(lastOpen) > 2*time.Second
			if deskSwitched || (err == nil && !sameMonitors(m, mons)) || retryGPU {
				if open() != nil {
					continue
				}
			}
		}

		// 5. Flow control: wait briefly for an ACK, with 300ms self-healing reset
		// so a lost/mismatched ACK can never freeze the video stream forever.
		if inflight >= maxInflight {
			if stallSince.IsZero() {
				stallSince = time.Now()
			} else if time.Since(stallSince) > 300*time.Millisecond {
				inflight = 0
				stallSince = time.Time{}
				forceIDR = true
				continue
			}
			select {
			case <-acks:
				if inflight > 0 {
					inflight--
				}
				for inflight > 0 {
					select {
					case <-acks:
						inflight--
					default:
						goto ackReady
					}
				}
			ackReady:
				stallSince = time.Time{}
			case <-done:
				return
			case <-s.closed:
				return
			case <-time.After(4 * time.Millisecond):
				continue
			}
		}
		stallSince = time.Time{}

		// 6. Frame rate cap pacing for non-H264 fallback (H264Capturer paces
		// directly against hardware VSync & pre-encode capture timestamps).
		if h264Cap == nil {
			iv := interval()
			if now := time.Now(); now.Before(nextTick) {
				time.Sleep(nextTick.Sub(now))
			}
			nextTick = time.Now().Add(iv)
		}

		if h264Cap == nil && capt == nil {
			if open() != nil {
				time.Sleep(250 * time.Millisecond)
				continue
			}
		}

		// 7A. Fast path: VSync-driven GPU H.264 stream (network TX pipelined).
		if h264Cap != nil {
			au, key, capMs, encMs, err := h264Cap.NextPacket(16, forceIDR)
			if err != nil {
				closeCaps()
				time.Sleep(40 * time.Millisecond)
				continue
			}
			if len(au) == 0 {
				continue
			}
			forceIDR = false
			statCapMs += capMs
			statCaps++
			statEncMs += encMs
			statEncs++
			var flag byte
			if key {
				flag = 1
			}
			select {
			case txCh <- outPacket{msg: proto.MsgH264Frame, flag: flag, hasF: true, data: au}:
			case <-txErr:
				return
			case <-done:
				return
			case <-s.closed:
				return
			}
			statFrames++
			statBytes += int64(len(au) + 1)
			inflight++
			continue
		}

		// 7B. Tile codec path (lossless mode or non-H.264 fallback).
		t0 := time.Now()
		f, err := capt.Capture()
		if err != nil {
			closeCaps()
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if f.W != enc.W || f.H != enc.H {
			open()
			continue
		}
		if !f.Unchanged {
			statCapMs += float64(time.Since(t0).Microseconds()) / 1000
			statCaps++
		}
		t1 := time.Now()
		payload, err := enc.Encode(f.Pix, f.Unchanged)
		if err != nil || payload == nil {
			continue
		}
		statEncMs += float64(time.Since(t1).Microseconds()) / 1000
		statEncs++
		select {
		case txCh <- outPacket{msg: proto.MsgFrame, data: payload}:
		case <-txErr:
			return
		case <-done:
			return
		case <-s.closed:
			return
		}
		statFrames++
		statBytes += int64(len(payload))
		inflight++
	}
}

// CleanTemp removes clipboard transfer leftovers older than a day, and trims
// older (>10 min) cache folders if total size exceeds 4 GiB.
func CleanTemp(dir string) {
	clip := filepath.Join(dir, "clip")
	ents, err := os.ReadDir(clip)
	if err != nil {
		return
	}
	type item struct {
		path    string
		modTime time.Time
		size    int64
	}
	var kept []item
	var totalSize int64
	for _, e := range ents {
		p := filepath.Join(clip, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		if time.Since(info.ModTime()) > 24*time.Hour {
			_ = os.RemoveAll(p)
			continue
		}
		sz := dirSize(p)
		totalSize += sz
		kept = append(kept, item{path: p, modTime: info.ModTime(), size: sz})
	}
	const budget int64 = 4 << 30
	if totalSize <= budget || len(kept) <= 2 {
		return
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].modTime.Before(kept[j].modTime) })
	for i := 0; i < len(kept)-2 && totalSize > budget; i++ {
		if time.Since(kept[i].modTime) <= 10*time.Minute {
			break
		}
		_ = os.RemoveAll(kept[i].path)
		totalSize -= kept[i].size
	}
}

func dirSize(path string) int64 {
	var sz int64
	_ = filepath.WalkDir(path, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			sz += info.Size()
		}
		return nil
	})
	return sz
}
