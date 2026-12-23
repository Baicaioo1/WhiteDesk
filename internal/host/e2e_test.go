package host_test

import (
	"bytes"
	"errors"
	"image"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"landesk/internal/codec"
	"landesk/internal/host"
	"landesk/internal/platform"
	"landesk/internal/proto"
	"landesk/internal/viewer"
)

// ---- fakes ----

type fakeScreen struct {
	mu  sync.Mutex
	pix []byte
	w   int
	h   int
}

func (f *fakeScreen) Monitors() ([]proto.Monitor, error) {
	return []proto.Monitor{{X: 0, Y: 0, W: f.w, H: f.h, Primary: true}, {X: f.w, Y: 0, W: 100, H: 80}}, nil
}
func (f *fakeScreen) Open(m proto.Monitor) (platform.Capturer, error) {
	return &fakeCap{s: f, m: m, buf: make([]byte, m.W*m.H*4)}, nil
}

type fakeCap struct {
	s   *fakeScreen
	m   proto.Monitor
	buf []byte
}

func (c *fakeCap) Capture() (*platform.Frame, error) {
	if c.m.W == c.s.w {
		c.s.mu.Lock()
		copy(c.buf, c.s.pix)
		c.s.mu.Unlock()
	}
	return &platform.Frame{W: c.m.W, H: c.m.H, Pix: c.buf}, nil
}
func (c *fakeCap) Close() {}

type fakeInput struct {
	mu      sync.Mutex
	events  []string
	onPaste func()
}

func (f *fakeInput) add(s string) { f.mu.Lock(); f.events = append(f.events, s); f.mu.Unlock() }
func (f *fakeInput) MouseMove(x, y int) {
	f.add("move")
	if x == 150 && y == 40 {
		f.add("move-ok")
	}
}
func (f *fakeInput) MouseButton(b byte, d bool) { f.add("btn") }
func (f *fakeInput) Wheel(d int, h bool)        { f.add("wheel") }
func (f *fakeInput) Key(vk, scan uint16, e, u bool) {
	if vk == 0x41 && scan == 0x1e && !e && u {
		f.add("key-ok")
	}
	if vk == 0x56 && !u {
		f.mu.Lock()
		cb := f.onPaste
		f.mu.Unlock()
		if cb != nil {
			cb()
		}
	}
}
func (f *fakeInput) has(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.events {
		if e == s {
			return true
		}
	}
	return false
}

type fakeClip struct {
	ch  chan platform.ClipContent
	mu  sync.Mutex
	cur platform.ClipContent
	set []platform.ClipContent
}

func newFakeClip() *fakeClip                             { return &fakeClip{ch: make(chan platform.ClipContent, 8)} }
func (f *fakeClip) Updates() <-chan platform.ClipContent { return f.ch }
func (f *fakeClip) Read() (platform.ClipContent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cur, nil
}
func (f *fakeClip) Set(c platform.ClipContent) error {
	f.mu.Lock()
	f.cur = c
	f.set = append(f.set, c)
	f.mu.Unlock()
	return nil
}
func (f *fakeClip) setLocalOnly(c platform.ClipContent) {
	f.mu.Lock()
	f.cur = c
	f.mu.Unlock()
}
func (f *fakeClip) Close() {}
func (f *fakeClip) last() (platform.ClipContent, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.set) == 0 {
		return platform.ClipContent{}, false
	}
	return f.set[len(f.set)-1], true
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	scr := &fakeScreen{w: 300, h: 200}
	scr.pix = make([]byte, scr.w*scr.h*4)
	rand.Read(scr.pix)
	in := &fakeInput{}
	hclip := newFakeClip()
	srv := &host.Server{Password: "secret", Name: "pc2", InboxDir: filepath.Join(tmp, "inbox"), TempDir: filepath.Join(tmp, "htmp"),
		Screen: scr, Input: in, Clip: hclip, Logf: t.Logf}
	ln := newMemListener()
	if err := srv.Serve(ln); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// wrong password
	if _, err := viewer.Connect(viewer.Options{Addr: ln.Addr().String(), Password: "nope"}, viewer.Callbacks{}); err != proto.ErrBadPassword {
		t.Fatalf("expected bad password, got %v", err)
	}

	vclip := newFakeClip()
	// Pre-populate clipboard text copied BEFORE opening the connection!
	vclip.setLocalOnly(platform.ClipContent{Text: "连接前已复制的文本", HasText: true})
	var mu sync.Mutex
	frames := 0
	var statuses []string
	sess, err := viewer.Connect(viewer.Options{
		Addr: ln.Addr().String(), Password: "secret",
		Video:   proto.VideoSettings{Monitor: -1, Mode: proto.ModeAuto, FPS: 60},
		TempDir: filepath.Join(tmp, "vtmp"), AutoLimit: 1 << 30, Clip: vclip,
	}, viewer.Callbacks{
		Frame:  func(d []image.Rectangle) { mu.Lock(); frames++; mu.Unlock() },
		Status: func(s string) { mu.Lock(); statuses = append(statuses, s); mu.Unlock(); t.Log("status:", s) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if sess.Host.Name != "pc2" {
		t.Fatal("host info")
	}

	// screen arrives and converges to a lossless copy (auto mode refines)
	waitFor(t, "lossless screen", func() bool {
		eq := false
		sess.WithFrame(func(fb []byte, w, h int) {
			if w != scr.w || h != scr.h {
				return
			}
			scr.mu.Lock()
			eq = sameRGB(fb, scr.pix)
			scr.mu.Unlock()
		})
		return eq
	})

	// change part of the screen and wait for convergence
	scr.mu.Lock()
	for i := 0; i < 4000; i++ {
		scr.pix[i] = 7
	}
	scr.mu.Unlock()
	waitFor(t, "updated screen", func() bool {
		eq := false
		sess.WithFrame(func(fb []byte, w, h int) {
			scr.mu.Lock()
			eq = sameRGB(fb, scr.pix)
			scr.mu.Unlock()
		})
		return eq
	})

	// switch monitor
	vs := sess.Settings()
	vs.Monitor = 1
	sess.SetVideo(vs)
	waitFor(t, "monitor switch", func() bool { i := sess.Info(); return i.Current == 1 && i.W == 100 })

	// input: (50,40) on monitor 1 at X=300 -> host (350,40)? monitor 1 X = 300
	sess.MouseMove(-150, 40) // 300-150 = 150
	sess.MouseButton(proto.BtnLeft, true)
	sess.Wheel(120, false)
	sess.Key(0x41, 0x1e, false, true)
	waitFor(t, "input", func() bool { return in.has("move-ok") && in.has("btn") && in.has("wheel") && in.has("key-ok") })

	// Initial clipboard text copied BEFORE connect must auto-sync to host!
	waitFor(t, "initial pre-connect clip text", func() bool { c, ok := hclip.last(); return ok && c.Text == "连接前已复制的文本" })

	// Just-in-time Ctrl+V sync: copying text locally without firing Updates()
	// and immediately pressing V key-down must update host clipboard BEFORE paste keystroke!
	pastedText := ""
	var pasteMu sync.Mutex
	in.mu.Lock()
	in.onPaste = func() {
		if c, ok := hclip.last(); ok {
			pasteMu.Lock()
			pastedText = c.Text
			pasteMu.Unlock()
		}
	}
	in.mu.Unlock()
	vclip.setLocalOnly(platform.ClipContent{Text: "即时粘贴不丢字", HasText: true})
	sess.Key(0x56 /*VK_V*/, 0x2F, false, false)
	sess.Key(0x56 /*VK_V*/, 0x2F, false, true)
	waitFor(t, "just-in-time Ctrl+V clip", func() bool {
		pasteMu.Lock()
		defer pasteMu.Unlock()
		return pastedText == "即时粘贴不丢字"
	})

	// clipboard text: viewer -> host
	vclip.ch <- platform.ClipContent{Text: "你好 LAN", HasText: true}
	waitFor(t, "host clip text", func() bool { c, ok := hclip.last(); return ok && c.Text == "你好 LAN" })
	// echo suppression: host reports the same content back; it must not be resent
	hclip.ch <- platform.ClipContent{Text: "你好 LAN", HasText: true}
	// clipboard image host -> viewer
	hclip.ch <- platform.ClipContent{DIB: []byte{1, 2, 3, 4}}
	waitFor(t, "viewer clip dib", func() bool { c, ok := vclip.last(); return ok && bytes.Equal(c.DIB, []byte{1, 2, 3, 4}) })
	vclip.mu.Lock()
	for _, c := range vclip.set {
		if c.Text == "你好 LAN" {
			t.Fatal("echoed clipboard back to viewer")
		}
	}
	vclip.mu.Unlock()

	// drag & drop upload of a folder + file
	// drag & drop upload of a folder + file straight to the folder under the cursor (without touching host clipboard!)
	dropTarget := filepath.Join(tmp, "explorer_folder")
	os.MkdirAll(dropTarget, 0o755)
	srv.DropResolver = func(x, y int, fallback string) string {
		if x == 350 && y == 40 { // monitor 1 starts at X=300, drop at (50, 40) -> (350, 40)
			return dropTarget
		}
		return fallback
	}
	src := filepath.Join(tmp, "src")
	os.MkdirAll(filepath.Join(src, "dir", "sub", "empty"), 0o755)
	big := make([]byte, 3<<20+17)
	rand.Read(big)
	os.WriteFile(filepath.Join(src, "dir", "sub", "big.bin"), big, 0o644)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o644)
	os.WriteFile(filepath.Join(dropTarget, "a.txt"), []byte("existing"), 0o644)
	if err := sess.UploadDrop([]string{filepath.Join(src, "dir"), filepath.Join(src, "a.txt")}, 50, 40, true); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dropTarget, "dir", "sub", "big.bin"))
	if !bytes.Equal(got, big) {
		t.Fatal("big file mismatch")
	}
	if b, _ := os.ReadFile(filepath.Join(dropTarget, "a (1).txt")); string(b) != "hello" {
		t.Fatal("conflict rename failed")
	}
	if st, err := os.Stat(filepath.Join(dropTarget, "dir", "sub", "empty")); err != nil || !st.IsDir() {
		t.Fatal("empty dir missing")
	}
	c, _ := hclip.last()
	if len(c.Files) != 0 {
		t.Fatalf("drag-drop must not overwrite host clipboard, got: %v", c.Files)
	}

	// host copies files -> viewer downloads and sets its clipboard
	hsrc := filepath.Join(tmp, "hostfiles")
	os.MkdirAll(hsrc, 0o755)
	os.WriteFile(filepath.Join(hsrc, "report.docx"), big[:12345], 0o644)
	hclip.ch <- platform.ClipContent{Files: []string{filepath.Join(hsrc, "report.docx")}}
	waitFor(t, "viewer clip files", func() bool { c, ok := vclip.last(); return ok && len(c.Files) == 1 })
	vc, _ := vclip.last()
	if b, _ := os.ReadFile(vc.Files[0]); !bytes.Equal(b, big[:12345]) {
		t.Fatal("downloaded content mismatch")
	}
	// the viewer clipboard now reports those files; they must not bounce back
	vclip.ch <- platform.ClipContent{Files: vc.Files}

	// viewer copies files -> auto upload to host clipboard
	os.WriteFile(filepath.Join(src, "clip.txt"), []byte("clip"), 0o644)
	vclip.ch <- platform.ClipContent{Files: []string{filepath.Join(src, "clip.txt")}}
	waitFor(t, "host clip files", func() bool {
		c, ok := hclip.last()
		return ok && len(c.Files) == 1 && filepath.Base(c.Files[0]) == "clip.txt"
	})

	mu.Lock()
	t.Logf("frames received: %d", frames)
	mu.Unlock()
}

type fakeH264Screen struct {
	fakeScreen
	onOpen func(fps, bitrate int)
	onRate func(fps, bitrate int)
}

func (f *fakeH264Screen) OpenH264(m proto.Monitor, fps, bitrate int) (platform.H264Capturer, error) {
	if f.onOpen != nil {
		f.onOpen(fps, bitrate)
	}
	return &fakeH264Cap{w: m.W &^ 1, h: m.H &^ 1, onRate: f.onRate}, nil
}

type fakeH264Cap struct {
	w, h   int
	seq    byte
	onRate func(fps, bitrate int)
}

func (c *fakeH264Cap) NextPacket(waitMs int, forceIDR bool) ([]byte, bool, float64, float64, error) {
	c.seq++
	return []byte{0, 0, 0, 1, c.seq}, forceIDR || c.seq == 1, 0.5, 0.8, nil
}
func (c *fakeH264Cap) SetRate(fps, bitrate int) {
	if c.onRate != nil {
		c.onRate(fps, bitrate)
	}
}
func (c *fakeH264Cap) Method() string   { return "NVENC" }
func (c *fakeH264Cap) Size() (int, int) { return c.w, c.h }
func (c *fakeH264Cap) Close()           {}

type fakeSink struct {
	mu      sync.Mutex
	w, h    int
	frames  int
	keys    int
	failOne bool
}

func (s *fakeSink) Configure(w, h int) error {
	s.mu.Lock()
	s.w, s.h = w, h
	s.mu.Unlock()
	return nil
}
func (s *fakeSink) DecodeAndPresent(au []byte, key bool) (float64, float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failOne {
		s.failOne = false
		return 0, 0, os.ErrInvalid
	}
	s.frames++
	if key {
		s.keys++
	}
	return 0.6, 0.2, nil
}
func (s *fakeSink) Close() {}

func TestH264StreamAndFallback(t *testing.T) {
	tmp := t.TempDir()
	scr := &fakeH264Screen{fakeScreen: fakeScreen{w: 1920, h: 1080, pix: make([]byte, 1920*1080*4)}}
	srv := &host.Server{
		Password: "pw", Name: "gpu-pc", InboxDir: tmp, TempDir: tmp,
		Screen: scr, Input: &fakeInput{},
	}
	ln := newMemListener()
	if err := srv.Serve(ln); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	var presented int
	var pmu sync.Mutex
	sess, err := viewer.Connect(viewer.Options{
		Addr: ln.Addr().String(), Password: "pw",
		Video: proto.VideoSettings{Monitor: 0, Mode: proto.ModeAuto, FPS: 120},
	}, viewer.Callbacks{
		H264Presented: func(ms float64) { pmu.Lock(); presented++; pmu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	sink := &fakeSink{failOne: true} // trigger IDR recovery once
	sess.SetH264Sink(sink)

	waitFor(t, "H.264 frames + IDR recovery", func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return sink.w == 1920 && sink.frames >= 5 && sink.keys >= 1
	})

	// Switch dynamically to lossless tile mode and verify fallback frames arrive.
	sess.SetVideo(proto.VideoSettings{Monitor: 0, Mode: proto.ModeLossless, FPS: 60})
	waitFor(t, "lossless tile fallback", func() bool {
		ok := false
		sess.WithFrame(func(fb []byte, w, h int) { ok = len(fb) == 1920*1080*4 })
		return ok
	})
}

func sameRGB(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i += 4 {
		if a[i] != b[i] || a[i+1] != b[i+1] || a[i+2] != b[i+2] {
			return false
		}
	}
	return true
}

func BenchmarkEncode1080p(b *testing.B) {
	w, h := 1920, 1080
	pix := make([]byte, w*h*4)
	// desktop-like content: flat areas with some noise
	for i := range pix {
		if (i/4)%37 < 3 {
			pix[i] = byte(rand.Intn(256))
		} else {
			pix[i] = 200
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		enc := codec.NewEncoder(w, h, proto.ModeBalanced)
		out, _ := enc.Encode(pix, false)
		b.SetBytes(int64(len(out)))
	}
}

func TestControllerIdentityAndPowerCommand(t *testing.T) {
	tmp := t.TempDir()
	scr := &fakeScreen{w: 160, h: 120, pix: make([]byte, 160*120*4)}

	var mu sync.Mutex
	var lastCtrls []string
	var powerActions []string

	srv := &host.Server{
		Password: "secret",
		Name:     "Office-PC",
		DeviceID: "aabbccddeeff",
		InboxDir: tmp,
		TempDir:  tmp,
		Screen:   scr,
		Input:    &fakeInput{},
		OnControllers: func(names []string) {
			mu.Lock()
			lastCtrls = append([]string(nil), names...)
			mu.Unlock()
		},
		PowerAction: func(action string) error {
			mu.Lock()
			powerActions = append(powerActions, action)
			mu.Unlock()
			return nil
		},
	}
	ln := newMemListener()
	if err := srv.Serve(ln); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Connect with explicit ClientName and ClientID.
	sess, err := viewer.Connect(viewer.Options{
		Addr:       ln.Addr().String(),
		Password:   "secret",
		ClientName: "My-MacBook",
		ClientID:   "112233445566",
		Video:      proto.VideoSettings{Monitor: 0, Mode: proto.ModeBalanced, FPS: 30},
	}, viewer.Callbacks{})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Host.DeviceID != "aabbccddeeff" || sess.Host.Name != "Office-PC" {
		t.Fatalf("unexpected HostInfo: %+v", sess.Host)
	}

	waitFor(t, "controller identity reported to host", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range lastCtrls {
			if strings.Contains(c, "My-MacBook") {
				return true
			}
		}
		return false
	})

	// Live host rename updates subsequent HostInfo.
	srv.SetName("Studio-PC")

	// Disconnecting clears controller list.
	sess.Close()
	waitFor(t, "controller cleared after disconnect", func() bool {
		return len(srv.Controllers()) == 0
	})

	// Wrong password must fail power command without invoking PowerAction.
	if err := viewer.SendPowerCommand(ln.Addr().String(), "wrong", "reboot", "My-MacBook"); err != proto.ErrBadPassword {
		t.Fatalf("expected ErrBadPassword, got %v", err)
	}
	mu.Lock()
	if len(powerActions) != 0 {
		mu.Unlock()
		t.Fatalf("power action should not fire on bad password: %v", powerActions)
	}
	mu.Unlock()

	// Authenticated reboot and shutdown commands invoke PowerAction.
	if err := viewer.SendPowerCommand(ln.Addr().String(), "secret", "reboot", "My-MacBook"); err != nil {
		t.Fatalf("reboot power command failed: %v", err)
	}
	if err := viewer.SendPowerCommand(ln.Addr().String(), "secret", "shutdown", "My-MacBook"); err != nil {
		t.Fatalf("shutdown power command failed: %v", err)
	}

	waitFor(t, "reboot and shutdown executed", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(powerActions) == 2 && powerActions[0] == "reboot" && powerActions[1] == "shutdown"
	})

	// When the controlled host stops remote control (srv.Close), connected viewers
	// must receive proto.ErrHostExited immediately so they close and alert cleanly.
	var closedMu sync.Mutex
	var closedErr error
	var closedFired bool
	sess2, err := viewer.Connect(viewer.Options{
		Addr:       ln.Addr().String(),
		Password:   "secret",
		ClientName: "My-MacBook",
		Video:      proto.VideoSettings{Monitor: 0, Mode: proto.ModeBalanced, FPS: 30},
	}, viewer.Callbacks{
		Closed: func(e error) {
			closedMu.Lock()
			closedErr = e
			closedFired = true
			closedMu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess2.Close()

	waitFor(t, "second session registered on host", func() bool {
		return len(srv.Controllers()) == 1
	})
	srv.Close()

	waitFor(t, "viewer notified with ErrHostExited on srv.Close", func() bool {
		closedMu.Lock()
		defer closedMu.Unlock()
		return closedFired && errors.Is(closedErr, proto.ErrHostExited)
	})
}

func TestListenAutoFallbackWhenPortBusy(t *testing.T) {
	// Occupy an ephemeral port to simulate another local app (e.g. Clash) holding the preferred port.
	busy, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port

	srv := &host.Server{Password: "secret", Name: "Mac-Host", InboxDir: t.TempDir(), TempDir: t.TempDir()}
	gotPort, err := srv.ListenAuto(busyPort)
	if err != nil {
		t.Fatalf("ListenAuto failed when preferred port %d was busy: %v", busyPort, err)
	}
	defer srv.Close()
	if gotPort == busyPort || gotPort <= 0 {
		t.Fatalf("expected fallback port different from busy port %d, got %d", busyPort, gotPort)
	}
}

type faultCutConn struct {
	net.Conn
	cutWrite bool
	cutRead  bool
	limit    int64
	seen     int64
	onCut    func()
	once     sync.Once
}

func (f *faultCutConn) Write(p []byte) (int, error) {
	n, err := f.Conn.Write(p)
	if f.cutWrite && n > 0 {
		f.seen += int64(n)
		if f.seen >= f.limit {
			f.once.Do(func() {
				if f.onCut != nil {
					f.onCut()
				}
				_ = f.Conn.Close()
			})
		}
	}
	return n, err
}

func (f *faultCutConn) Read(p []byte) (int, error) {
	n, err := f.Conn.Read(p)
	if f.cutRead && n > 0 {
		f.seen += int64(n)
		if f.seen >= f.limit {
			f.once.Do(func() {
				if f.onCut != nil {
					f.onCut()
				}
				_ = f.Conn.Close()
			})
		}
	}
	return n, err
}

func TestE2EFileTransferAutoResume(t *testing.T) {
	tmp := t.TempDir()
	inbox := filepath.Join(tmp, "inbox")
	vtmp := filepath.Join(tmp, "vtmp")
	src := filepath.Join(tmp, "src")
	hsrc := filepath.Join(tmp, "hsrc")
	os.MkdirAll(inbox, 0o755)
	os.MkdirAll(vtmp, 0o755)
	os.MkdirAll(src, 0o755)
	os.MkdirAll(hsrc, 0o755)

	hclip := newFakeClip()
	vclip := newFakeClip()
	srv := &host.Server{
		Password: "secret",
		Name:     "resume-host",
		InboxDir: inbox,
		TempDir:  filepath.Join(tmp, "htmp"),
		Screen:   &fakeScreen{pix: make([]byte, 320*240*4), w: 320, h: 240},
		Input:    &fakeInput{},
		Clip:     hclip,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Serve(ln); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	tcpDial := func(addr string) (net.Conn, error) {
		return net.DialTimeout("tcp", addr, 3*time.Second)
	}
	origDial := proto.DialRaw
	proto.DialRaw = tcpDial
	t.Cleanup(func() { proto.DialRaw = origDial })

	sess, err := viewer.Connect(viewer.Options{
		Addr:      ln.Addr().String(),
		Password:  "secret",
		Video:     proto.VideoSettings{Monitor: 0, Mode: proto.ModeBalanced, FPS: 30},
		TempDir:   vtmp,
		AutoLimit: 1 << 30,
		Clip:      vclip,
	}, viewer.Callbacks{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if sess.Host.FileProto != 2 {
		t.Fatalf("expected host FileProto=2, got %d", sess.Host.FileProto)
	}

	// 1. UploadDrop 5 MiB with forced disconnect on the first ChanFile attempt.
	payload := make([]byte, 5<<20+321)
	rand.New(rand.NewSource(9)).Read(payload)
	upPath := filepath.Join(src, "large-upload.bin")
	if err := os.WriteFile(upPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	var upDials atomic.Int32
	var upCut atomic.Bool
	proto.DialRaw = func(addr string) (net.Conn, error) {
		nc, err := tcpDial(addr)
		if err != nil {
			return nil, err
		}
		if upDials.Add(1) == 1 {
			return &faultCutConn{
				Conn:     nc,
				cutWrite: true,
				limit:    2560 << 10,
				onCut:    func() { upCut.Store(true) },
			}, nil
		}
		return nc, nil
	}
	if err := sess.UploadDrop([]string{upPath}, 0, 0, false); err != nil {
		t.Fatalf("UploadDrop with forced drop failed: %v", err)
	}
	if !upCut.Load() || upDials.Load() < 2 {
		t.Fatalf("expected upload fault injection & retry, cut=%v dials=%d", upCut.Load(), upDials.Load())
	}
	gotUp, err := os.ReadFile(filepath.Join(inbox, "large-upload.bin"))
	if err != nil || !bytes.Equal(gotUp, payload) {
		t.Fatal("uploaded file mismatch after auto-resume")
	}
	_ = filepath.WalkDir(inbox, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(d.Name(), ".wdpart") {
			t.Fatalf("leftover .wdpart in inbox: %s", p)
		}
		return nil
	})

	// 2. Download 5 MiB offered by host clipboard with forced disconnect on attempt 1.
	dlPayload := make([]byte, 5<<20+654)
	rand.New(rand.NewSource(11)).Read(dlPayload)
	dlPath := filepath.Join(hsrc, "large-download.bin")
	if err := os.WriteFile(dlPath, dlPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	var dlDials atomic.Int32
	var dlCut atomic.Bool
	proto.DialRaw = func(addr string) (net.Conn, error) {
		nc, err := tcpDial(addr)
		if err != nil {
			return nil, err
		}
		if dlDials.Add(1) == 1 {
			return &faultCutConn{
				Conn:    nc,
				cutRead: true,
				limit:   2560 << 10,
				onCut:   func() { dlCut.Store(true) },
			}, nil
		}
		return nc, nil
	}
	hclip.ch <- platform.ClipContent{Files: []string{dlPath}}
	waitFor(t, "resumed download clip files", func() bool {
		c, ok := vclip.last()
		return ok && len(c.Files) == 1 && filepath.Base(c.Files[0]) == "large-download.bin"
	})
	if !dlCut.Load() || dlDials.Load() < 2 {
		t.Fatalf("expected download fault injection & retry, cut=%v dials=%d", dlCut.Load(), dlDials.Load())
	}
	vc, _ := vclip.last()
	gotDL, err := os.ReadFile(vc.Files[0])
	if err != nil || !bytes.Equal(gotDL, dlPayload) {
		t.Fatal("downloaded file mismatch after auto-resume")
	}
	_ = filepath.WalkDir(vtmp, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(d.Name(), ".wdpart") {
			t.Fatalf("leftover .wdpart in vtmp: %s", p)
		}
		return nil
	})
}

func TestE2ELegacyV1Fallback(t *testing.T) {
	tmp := t.TempDir()
	inbox := filepath.Join(tmp, "inbox")
	vtmp := filepath.Join(tmp, "vtmp")
	src := filepath.Join(tmp, "src")
	os.MkdirAll(inbox, 0o755)
	os.MkdirAll(vtmp, 0o755)
	os.MkdirAll(src, 0o755)

	srv := &host.Server{
		Password: "secret",
		Name:     "v1-host",
		InboxDir: inbox,
		TempDir:  filepath.Join(tmp, "htmp"),
		Screen:   &fakeScreen{pix: make([]byte, 320*240*4), w: 320, h: 240},
		Input:    &fakeInput{},
		Clip:     newFakeClip(),
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Serve(ln); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	origDial := proto.DialRaw
	proto.DialRaw = func(addr string) (net.Conn, error) {
		return net.DialTimeout("tcp", addr, 3*time.Second)
	}
	t.Cleanup(func() { proto.DialRaw = origDial })

	sess, err := viewer.Connect(viewer.Options{
		Addr:     ln.Addr().String(),
		Password: "secret",
		Video:    proto.VideoSettings{Monitor: 0, Mode: proto.ModeBalanced, FPS: 30},
		TempDir:  vtmp,
	}, viewer.Callbacks{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	// Simulate an older v1.2.2 host that does not advertise FileProto=2.
	sess.Host.FileProto = 0

	p := filepath.Join(src, "legacy.txt")
	want := []byte("hello legacy peer")
	os.WriteFile(p, want, 0o644)
	if err := sess.UploadDrop([]string{p}, 0, 0, false); err != nil {
		t.Fatalf("legacy v1 UploadDrop failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(inbox, "legacy.txt"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("legacy v1 upload content mismatch")
	}
}

func TestCalcBitrateDistinctProfiles(t *testing.T) {
	smooth := host.CalcBitrate(1920, 1080, 60, proto.ModeSmooth)
	bal := host.CalcBitrate(1920, 1080, 60, proto.ModeBalanced)
	auto := host.CalcBitrate(1920, 1080, 60, proto.ModeAuto)
	sharp := host.CalcBitrate(1920, 1080, 60, proto.ModeSharp)
	if !(smooth < bal && bal < auto && auto < sharp) {
		t.Fatalf("expected strictly ascending bitrates, got smooth=%d bal=%d auto=%d sharp=%d", smooth, bal, auto, sharp)
	}
	f30 := host.CalcBitrate(1920, 1080, 30, proto.ModeBalanced)
	f120 := host.CalcBitrate(1920, 1080, 120, proto.ModeBalanced)
	if !(f30 < bal && bal < f120) {
		t.Fatalf("expected fps scaling 30<60<120, got %d %d %d", f30, bal, f120)
	}
	uhd := host.CalcBitrate(3840, 2160, 60, proto.ModeSharp)
	if uhd <= sharp {
		t.Fatalf("expected 4K bitrate (%d) > 1080p (%d)", uhd, sharp)
	}
}

func TestE2EVideoSettingsModeAndFPS(t *testing.T) {
	var mu sync.Mutex
	type call struct{ fps, br int }
	var opens []call
	var rates []call

	scr := &fakeH264Screen{
		fakeScreen: fakeScreen{w: 1920, h: 1080, pix: make([]byte, 1920*1080*4)},
		onOpen: func(fps, br int) {
			mu.Lock()
			opens = append(opens, call{fps, br})
			mu.Unlock()
		},
		onRate: func(fps, br int) {
			mu.Lock()
			rates = append(rates, call{fps, br})
			mu.Unlock()
		},
	}
	srv := &host.Server{
		Password: "secret",
		Name:     "rate-host",
		InboxDir: t.TempDir(),
		TempDir:  t.TempDir(),
		Screen:   scr,
		Input:    &fakeInput{},
		Clip:     newFakeClip(),
	}
	ln := newMemListener()
	if err := srv.Serve(ln); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	sess, err := viewer.Connect(viewer.Options{
		Addr:     ln.Addr().String(),
		Password: "secret",
		Video:    proto.VideoSettings{Monitor: 0, Mode: proto.ModeAuto, FPS: 60},
		TempDir:  t.TempDir(),
	}, viewer.Callbacks{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	sess.SetH264Sink(&fakeSink{})

	waitFor(t, "initial OpenH264", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(opens) >= 1
	})
	initLen := func() int { mu.Lock(); defer mu.Unlock(); return len(opens) }()

	// Switching H.264 mode MUST reopen encoder with the new distinct bitrate.
	sess.SetVideo(proto.VideoSettings{Monitor: 0, Mode: proto.ModeSmooth, FPS: 60})
	waitFor(t, "reopen on mode change to Smooth", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(opens) > initLen && opens[len(opens)-1].br == host.CalcBitrate(1920, 1080, 60, proto.ModeSmooth)
	})

	// Changing FPS alone MUST invoke SetRate with exact new FPS and updated bitrate.
	sess.SetVideo(proto.VideoSettings{Monitor: 0, Mode: proto.ModeSmooth, FPS: 30})
	waitFor(t, "SetRate on FPS change to 30", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(rates) >= 1 && rates[len(rates)-1].fps == 30 && rates[len(rates)-1].br == host.CalcBitrate(1920, 1080, 30, proto.ModeSmooth)
	})
}

func TestAuthBruteForceRateLimit(t *testing.T) {
	srv := &host.Server{
		Password: "correct-password",
		Name:     "rl-host",
		InboxDir: t.TempDir(),
		TempDir:  t.TempDir(),
		Screen:   &fakeScreen{w: 64, h: 64, pix: make([]byte, 64*64*4)},
		Input:    &fakeInput{},
		Clip:     newFakeClip(),
	}
	ln := newMemListener()
	if err := srv.Serve(ln); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	for i := 0; i < 5; i++ {
		_, err := viewer.Connect(viewer.Options{
			Addr:     ln.Addr().String(),
			Password: "wrong-password",
			TempDir:  t.TempDir(),
		}, viewer.Callbacks{})
		if err == nil {
			t.Fatalf("attempt %d unexpectedly succeeded", i+1)
		}
	}

	// 6th attempt from same IP should be rejected immediately while locked out, even with right password.
	start := time.Now()
	_, err := viewer.Connect(viewer.Options{
		Addr:     ln.Addr().String(),
		Password: "correct-password",
		TempDir:  t.TempDir(),
	}, viewer.Callbacks{})
	if err == nil {
		t.Fatal("expected locked-out IP to be rejected")
	}
	if time.Since(start) >= 900*time.Millisecond {
		t.Fatalf("expected immediate lockout rejection, took %v", time.Since(start))
	}
}
