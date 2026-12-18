package transfer

import (
	"bytes"
	"hash/crc32"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"landesk/internal/proto"
)

func TestSanitize(t *testing.T) {
	bad := []string{"", "/etc/passwd", "../x", "a/../../x", "a//b", "C:/x", `a\..\b`, "a/./b", "a/b\x00c"}
	for _, p := range bad {
		if _, err := sanitize(p); err == nil {
			t.Errorf("%q should be rejected", p)
		}
	}
	good := []string{"a.txt", "文件夹/子目录/报告 (1).docx", "dir/sub/.hidden"}
	for _, p := range good {
		if _, err := sanitize(p); err != nil {
			t.Errorf("%q rejected: %v", p, err)
		}
	}
}

func tcpPair(t *testing.T) (*proto.Conn, *proto.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	acc := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		acc <- c
	}()
	cli, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	srv := <-acc
	if srv == nil {
		cli.Close()
		t.Fatal("accept failed")
	}
	t.Cleanup(func() {
		_ = cli.Close()
		_ = srv.Close()
	})
	return proto.NewConnForChannel(cli, proto.ChanFile), proto.NewConnForChannel(srv, proto.ChanFile)
}

func assertNoPartFiles(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".wdpart") {
			t.Errorf("leftover partial file: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestChunkedRoundTripLargeMultiFile(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	os.MkdirAll(filepath.Join(src, "pkg", "empty"), 0o755)
	big := make([]byte, (2<<20)+123)
	rand.New(rand.NewSource(1)).Read(big)
	bigPath := filepath.Join(src, "pkg", "big.bin")
	if err := os.WriteFile(bigPath, big, 0o644); err != nil {
		t.Fatal(err)
	}
	wantTime := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	_ = os.Chtimes(bigPath, wantTime, wantTime)
	if err := os.WriteFile(filepath.Join(src, "pkg", "zero.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	small := []byte("chunked v2 ok")
	if err := os.WriteFile(filepath.Join(src, "small.txt"), small, 0o644); err != nil {
		t.Fatal(err)
	}

	entries, total, err := Scan([]string{filepath.Join(src, "pkg"), filepath.Join(src, "small.txt")})
	if err != nil {
		t.Fatal(err)
	}

	c1, c2 := tcpPair(t)
	st := NewReceiveState(dst, true, "roundtrip1")
	recvErr := make(chan error, 1)
	go func() {
		tops, _, _, err := ReceiveChunked(c2, st, total, nil)
		if err != nil {
			_ = c2.WriteJSON(proto.MsgResult, proto.FileResult{Error: err.Error()})
			recvErr <- err
			return
		}
		_ = c2.WriteJSON(proto.MsgResult, proto.FileResult{OK: true, Paths: tops, DestDir: dst})
		recvErr <- nil
	}()

	res, _, err := SendChunked(c1, entries, total, 0, 0, 256<<10, nil)
	if err != nil || !res.OK {
		t.Fatalf("SendChunked failed: res=%+v err=%v", res, err)
	}
	if err := <-recvErr; err != nil {
		t.Fatalf("ReceiveChunked failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "pkg", "big.bin"))
	if err != nil || !bytes.Equal(got, big) {
		t.Fatal("big.bin mismatch")
	}
	info, _ := os.Stat(filepath.Join(dst, "pkg", "big.bin"))
	if !info.ModTime().Equal(wantTime) {
		t.Fatalf("mtime mismatch: got %v want %v", info.ModTime(), wantTime)
	}
	if stEmpty, err := os.Stat(filepath.Join(dst, "pkg", "empty")); err != nil || !stEmpty.IsDir() {
		t.Fatal("empty dir missing")
	}
	if stZero, err := os.Stat(filepath.Join(dst, "pkg", "zero.txt")); err != nil || stZero.Size() != 0 {
		t.Fatal("zero.txt invalid")
	}
	if gotSmall, _ := os.ReadFile(filepath.Join(dst, "small.txt")); !bytes.Equal(gotSmall, small) {
		t.Fatal("small.txt mismatch")
	}
	assertNoPartFiles(t, dst)
}

func TestChunkedResumeAfterMidFileDisconnect(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	const chunkSz = 128 << 10
	data := make([]byte, chunkSz*3+77)
	rand.New(rand.NewSource(2)).Read(data)
	p := filepath.Join(src, "video.bin")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	entries, total, err := Scan([]string{p})
	if err != nil {
		t.Fatal(err)
	}

	// Attempt 1: sender only sends 1 chunk then drops the connection abruptly.
	c1, c2 := tcpPair(t)
	st := NewReceiveState(dst, true, "resume1")
	recvDone := make(chan error, 1)
	go func() {
		_, _, perm, err := ReceiveChunked(c2, st, total, nil)
		if perm {
			t.Errorf("unexpected permanent error on disconnect: %v", err)
		}
		recvDone <- err
	}()

	e := entries[0]
	e.Index = 0
	if err := c1.WriteJSON(proto.MsgEntry, e); err != nil {
		t.Fatal(err)
	}
	hdr := proto.EncFileChunkHeader(0, 0, crc32.ChecksumIEEE(data[:chunkSz]))
	if err := c1.WriteMsg(proto.MsgFileChunk, hdr[:], data[:chunkSz]); err != nil {
		t.Fatal(err)
	}
	c1.Close()
	if err := <-recvDone; err == nil {
		t.Fatal("expected error when sender dropped mid-file")
	}
	st.VerifyOnDisk()
	if st.ResumeIndex() != 0 || st.ResumeOffset() != chunkSz {
		t.Fatalf("unexpected resume state: idx=%d off=%d", st.ResumeIndex(), st.ResumeOffset())
	}
	if _, err := os.Stat(st.partPath); err != nil {
		t.Fatalf("expected .wdpart to remain: %v", err)
	}

	// Attempt 2: resume from exact byte offset.
	s1, s2 := tcpPair(t)
	recvDone2 := make(chan error, 1)
	go func() {
		tops, _, _, err := ReceiveChunked(s2, st, total, nil)
		if err != nil {
			_ = s2.WriteJSON(proto.MsgResult, proto.FileResult{Error: err.Error()})
			recvDone2 <- err
			return
		}
		_ = s2.WriteJSON(proto.MsgResult, proto.FileResult{OK: true, Paths: tops, DestDir: dst})
		recvDone2 <- nil
	}()
	res, adv, err := SendChunked(s1, entries, total, st.ResumeIndex(), st.ResumeOffset(), chunkSz, nil)
	if err != nil || !res.OK {
		t.Fatalf("resume failed: res=%+v err=%v", res, err)
	}
	if adv != int64(len(data)-chunkSz) {
		t.Fatalf("expected resumed bytes %d, got %d", len(data)-chunkSz, adv)
	}
	if err := <-recvDone2; err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "video.bin"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("resumed file mismatch")
	}
	assertNoPartFiles(t, dst)
}

func TestChunkedResumeAcrossMultipleFiles(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	const chunkSz = 64 << 10
	f1 := make([]byte, chunkSz+10)
	f2 := make([]byte, chunkSz*2+20)
	f3 := make([]byte, chunkSz+30)
	rng := rand.New(rand.NewSource(3))
	rng.Read(f1)
	rng.Read(f2)
	rng.Read(f3)
	os.MkdirAll(filepath.Join(src, "batch"), 0o755)
	os.WriteFile(filepath.Join(src, "batch", "1.bin"), f1, 0o644)
	os.WriteFile(filepath.Join(src, "batch", "2.bin"), f2, 0o644)
	os.WriteFile(filepath.Join(src, "batch", "3.bin"), f3, 0o644)

	entries, total, err := Scan([]string{filepath.Join(src, "batch")})
	if err != nil {
		t.Fatal(err)
	}

	// Send dir (0) + 1.bin (1) fully + first chunk of 2.bin (2), then drop.
	c1, c2 := tcpPair(t)
	st := NewReceiveState(dst, true, "multi1")
	recvDone := make(chan error, 1)
	go func() {
		_, _, _, err := ReceiveChunked(c2, st, total, nil)
		recvDone <- err
	}()
	// Entry 0: dir
	e0 := entries[0]
	e0.Index = 0
	c1.WriteJSON(proto.MsgEntry, e0)
	// Entry 1: 1.bin
	e1 := entries[1]
	e1.Index = 1
	c1.WriteJSON(proto.MsgEntry, e1)
	h1 := proto.EncFileChunkHeader(1, 0, crc32.ChecksumIEEE(f1))
	c1.WriteMsg(proto.MsgFileChunk, h1[:], f1)
	// Entry 2: first chunk of 2.bin
	e2 := entries[2]
	e2.Index = 2
	c1.WriteJSON(proto.MsgEntry, e2)
	h2 := proto.EncFileChunkHeader(2, 0, crc32.ChecksumIEEE(f2[:chunkSz]))
	c1.WriteMsg(proto.MsgFileChunk, h2[:], f2[:chunkSz])
	c1.Close()
	<-recvDone

	st.VerifyOnDisk()
	if st.ResumeIndex() != 2 || st.ResumeOffset() != chunkSz {
		t.Fatalf("expected resume at idx=2 off=%d, got idx=%d off=%d", chunkSz, st.ResumeIndex(), st.ResumeOffset())
	}

	s1, s2 := tcpPair(t)
	recvDone2 := make(chan error, 1)
	go func() {
		tops, _, _, err := ReceiveChunked(s2, st, total, nil)
		if err != nil {
			_ = s2.WriteJSON(proto.MsgResult, proto.FileResult{Error: err.Error()})
			recvDone2 <- err
			return
		}
		_ = s2.WriteJSON(proto.MsgResult, proto.FileResult{OK: true, Paths: tops, DestDir: dst})
		recvDone2 <- nil
	}()
	res, _, err := SendChunked(s1, entries, total, st.ResumeIndex(), st.ResumeOffset(), chunkSz, nil)
	if err != nil || !res.OK {
		t.Fatalf("resume across files failed: res=%+v err=%v", res, err)
	}
	if err := <-recvDone2; err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]byte{"1.bin": f1, "2.bin": f2, "3.bin": f3} {
		got, err := os.ReadFile(filepath.Join(dst, "batch", name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s mismatch", name)
		}
	}
	assertNoPartFiles(t, dst)
}

func TestChunkedCRC32CorruptionDetected(t *testing.T) {
	dst := t.TempDir()
	data := bytes.Repeat([]byte("A"), 4096)
	bad := append([]byte(nil), data...)
	bad[100] ^= 0x01
	goodCRC := crc32.ChecksumIEEE(data)

	c1, c2 := tcpPair(t)
	st := NewReceiveState(dst, false, "crc1")
	recvDone := make(chan struct {
		perm bool
		err  error
	}, 1)
	go func() {
		_, _, perm, err := ReceiveChunked(c2, st, int64(len(data)), nil)
		recvDone <- struct {
			perm bool
			err  error
		}{perm, err}
	}()
	_ = c1.WriteJSON(proto.MsgEntry, proto.Entry{Index: 0, Path: "corrupt.bin", Size: int64(len(data))})
	hdr := proto.EncFileChunkHeader(0, 0, goodCRC)
	_ = c1.WriteMsg(proto.MsgFileChunk, hdr[:], bad)

	out := <-recvDone
	if out.err == nil || out.perm || !strings.Contains(out.err.Error(), "校验") {
		t.Fatalf("expected retryable CRC error, got perm=%v err=%v", out.perm, out.err)
	}
}

func TestChunkedPermanentErrorPropagates(t *testing.T) {
	src := t.TempDir()
	data := make([]byte, 512<<10)
	rand.New(rand.NewSource(4)).Read(data)
	p := filepath.Join(src, "big.bin")
	os.WriteFile(p, data, 0o644)
	entries, total, err := Scan([]string{p})
	if err != nil {
		t.Fatal(err)
	}

	c1, c2 := tcpPair(t)
	go func() {
		_, _, _ = c2.ReadMsg() // MsgEntry
		_, _, _ = c2.ReadMsg() // first chunk
		_ = c2.WriteJSON(proto.MsgResult, proto.FileResult{OK: false, Permanent: true, Error: "目标磁盘空间不足"})
		time.Sleep(50 * time.Millisecond)
		c2.Close()
	}()

	_, _, err = SendChunked(c1, entries, total, 0, 0, 64<<10, nil)
	if !IsPermanent(err) || !strings.Contains(err.Error(), "目标磁盘空间不足") {
		t.Fatalf("expected permanent disk-full error, got %v (perm=%v)", err, IsPermanent(err))
	}
}

func TestLegacyV1RoundTrip(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	data := []byte("legacy v1 payload")
	p := filepath.Join(src, "old.txt")
	os.WriteFile(p, data, 0o644)
	entries, total, err := Scan([]string{p})
	if err != nil {
		t.Fatal(err)
	}
	c1, c2 := tcpPair(t)
	done := make(chan error, 1)
	go func() {
		_, err := Receive(c2, dst, true, total, nil)
		done <- err
	}()
	if err := Send(c1, entries, total, nil); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "old.txt"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("legacy v1 mismatch")
	}
}
