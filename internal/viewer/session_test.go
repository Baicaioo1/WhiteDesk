package viewer

import (
	"testing"

	"landesk/internal/proto"
)

func TestDownloadRejectsPathTraversalID(t *testing.T) {
	s := &Session{opt: Options{TempDir: t.TempDir()}}
	for _, id := range []string{"", "../evil", `..\..\Windows`, "a/b"} {
		if _, err := s.Download(proto.ClipFilesOffer{ID: id, Total: 1}); err == nil {
			t.Fatalf("expected rejection for malicious offer ID %q", id)
		}
	}
}

func TestMouseMoveSafeOnNegativeCurrentMonitor(t *testing.T) {
	s := &Session{
		info:    proto.ScreenInfo{Current: -1, Monitors: []proto.Monitor{{X: 100, Y: 200, W: 800, H: 600}}},
		moveSig: make(chan struct{}, 1),
	}
	s.MouseMove(10, 20)
	if s.moveX != 10 || s.moveY != 20 {
		t.Fatalf("expected unmodified coords on invalid monitor index, got (%d,%d)", s.moveX, s.moveY)
	}
}
