package host_test

import (
	"runtime"
	"testing"
	"time"

	"landesk/internal/host"
	"landesk/internal/proto"
	"landesk/internal/viewer"
)

func init() {
	proto.BadPasswordDelay = 10 * time.Millisecond
	viewer.RetryBackoffs = []time.Duration{
		20 * time.Millisecond,
		30 * time.Millisecond,
		40 * time.Millisecond,
	}
}

func TestSetInboxDirAndVideoCtrlNoLeak(t *testing.T) {
	dir := t.TempDir()
	srv := &host.Server{
		Name:     "test-host",
		Password: "pw",
		InboxDir: dir,
		TempDir:  dir,
		Screen:   &fakeScreen{w: 64, h: 64, pix: make([]byte, 64*64*4)},
		Input:    &fakeInput{},
	}
	ln := newMemListener()
	if err := srv.Serve(ln); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Exercise concurrent SetInboxDir without data race
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			srv.SetInboxDir(dir)
		}
	}()
	<-done

	before := runtime.NumGoroutine()
	vc, err := proto.Dial(ln.Addr().String(), "pw", proto.ChanVideo)
	if err != nil {
		t.Fatal(err)
	}
	_ = vc.WriteJSON(proto.MsgVideoStart, proto.VideoSettings{Monitor: 0, Mode: proto.ModeAuto, FPS: 30})
	for i := 0; i < 24; i++ {
		_ = vc.WriteJSON(proto.MsgVideoSettings, proto.VideoSettings{Monitor: 0, Mode: proto.ModeAuto, FPS: 30 + (i % 10)})
	}
	_ = vc.Close()
	time.Sleep(150 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after > before+6 {
		t.Fatalf("potential videoCtrl goroutine leak: before=%d after=%d", before, after)
	}

	srv.NotifyNotice("ping")
}
