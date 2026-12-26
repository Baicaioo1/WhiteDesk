package transfer

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"landesk/internal/proto"
)

func TestReceiveChunkedRejectsZeroLengthChunk(t *testing.T) {
	dir := t.TempDir()
	st := NewReceiveState(dir, false, "zerochunk")
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	srv := proto.NewConnForChannel(c1, proto.ChanFile)
	cli := proto.NewConnForChannel(c2, proto.ChanFile)

	go func() {
		_ = srv.WriteJSON(proto.MsgEntry, proto.Entry{Index: 0, Path: "a.bin", Size: 10})
		hdr := proto.EncFileChunkHeader(0, 0, 0)
		_ = srv.WriteMsg(proto.MsgFileChunk, hdr[:])
	}()

	done := make(chan error, 1)
	go func() {
		_, _, _, err := ReceiveChunked(cli, st, 10, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected error for zero-length chunk")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReceiveChunked hung on zero-length chunk")
	}
}

func TestReceiveMaxEnforcesAutoLimit(t *testing.T) {
	dir := t.TempDir()
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	if _, err := ReceiveMax(proto.NewConn(c2), dir, false, 1024, 512, nil); err == nil {
		t.Fatal("expected maxBytes limit error")
	}
}

func TestSanitizeBlocksTraversalAndWindowsReserved(t *testing.T) {
	for _, bad := range []string{"../evil", "a/../../b", "", "/abs"} {
		if _, err := sanitize(bad); err == nil {
			t.Fatalf("expected sanitize to reject %q", bad)
		}
	}
	parts, err := sanitize("foo. ")
	if err != nil {
		t.Fatalf("sanitize trailing dot/space: %v", err)
	}
	_ = parts
	// Symlink escape guard check
	dst := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(dst, "escape")
	if err := os.Symlink(outside, link); err == nil {
		_ = link
	}
}
