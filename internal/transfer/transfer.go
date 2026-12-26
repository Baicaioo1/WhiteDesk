// Package transfer streams files and directory trees over a file channel.
package transfer

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"landesk/internal/proto"
)

// Chunked v2 file transfer tuning constants.
const (
	DefaultChunkSize = 2 << 20  // 2 MiB per framed chunk
	MinChunkSize     = 64 << 10 // 64 KiB floor
	MaxChunkSize     = 8 << 20  // 8 MiB ceiling
	AckInterval      = 8 << 20  // receiver ACKs every 8 MiB (and at every entry boundary)
	MaxInFlight      = 16 << 20 // sliding window cap between sender and receiver ACKs
)

// IOTimeout bounds individual read/write stalls on ChanFile.
var IOTimeout = 30 * time.Second

// Progress reports bytes done out of total and the current file name.
type Progress func(done, total int64, name string)

// PermanentError wraps an error that should not be retried automatically.
type PermanentError struct {
	Err error
}

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// IsPermanent reports whether err should abort retry loops immediately.
func IsPermanent(err error) bool {
	var pe *PermanentError
	return errors.As(err, &pe)
}

// ClassifyLocalErr maps local filesystem errors to user-facing messages and
// indicates whether retrying automatically would be futile.
func ClassifyLocalErr(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	if isDiskFull(err) {
		return "目标磁盘空间不足", true
	}
	if errors.Is(err, fs.ErrPermission) {
		return "目标目录无写入权限", true
	}
	if errors.Is(err, fs.ErrInvalid) {
		return err.Error(), true
	}
	return err.Error(), false
}

// ClampChunkSize returns a valid v2 chunk size within [MinChunkSize, MaxChunkSize].
func ClampChunkSize(n int) int {
	if n <= 0 {
		return DefaultChunkSize
	}
	if n < MinChunkSize {
		return MinChunkSize
	}
	if n > MaxChunkSize {
		return MaxChunkSize
	}
	return n
}

func renameWithRetry(src, dst string) error {
	var err error
	for i := 0; i < 8; i++ {
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
		wait := time.Duration(i+1) * 50 * time.Millisecond
		if wait > 400*time.Millisecond {
			wait = 400 * time.Millisecond
		}
		time.Sleep(wait)
	}
	return err
}

// Scan expands local paths (files or folders) into transfer entries.
func Scan(paths []string) ([]proto.Entry, int64, error) {
	var entries []proto.Entry
	var total int64
	seen := map[string]bool{}
	for _, p := range paths {
		p = filepath.Clean(p)
		base := filepath.Base(p)
		if seen[strings.ToLower(base)] {
			continue // two top-level items with the same name: skip the duplicate
		}
		seen[strings.ToLower(base)] = true
		root := filepath.Dir(p)
		err := filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if path != p && errors.Is(err, fs.ErrNotExist) {
					return nil // transient nested file disappeared mid-scan
				}
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				if path != p && errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			e := proto.Entry{Path: filepath.ToSlash(rel), Mtime: info.ModTime().UnixNano(), Src: path}
			switch {
			case d.IsDir():
				e.Dir = true
			case info.Mode().IsRegular():
				e.Size = info.Size()
				total += e.Size
			default:
				return nil // skip symlinks, devices
			}
			entries = append(entries, e)
			return nil
		})
		if err != nil {
			return nil, 0, err
		}
	}
	return entries, total, nil
}

// TopNames returns the distinct top-level names of the given paths.
func TopNames(paths []string) []string {
	var out []string
	for _, p := range paths {
		out = append(out, filepath.Base(filepath.Clean(p)))
	}
	return out
}

type countingWriter struct {
	w     io.Writer
	done  *int64
	total int64
	name  string
	prog  Progress
	last  time.Time
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	*c.done += int64(n)
	if c.prog != nil && time.Since(c.last) > 100*time.Millisecond {
		c.last = time.Now()
		c.prog(*c.done, c.total, c.name)
	}
	return n, err
}

type rawWriter struct{ c *proto.Conn }

func (r rawWriter) Write(p []byte) (int, error) {
	r.c.SetWriteDeadline(time.Now().Add(IOTimeout))
	return r.c.WriteRaw(p)
}

type deadlineReader struct {
	c *proto.Conn
	r io.Reader
}

func (d deadlineReader) Read(p []byte) (int, error) {
	d.c.SetReadDeadline(time.Now().Add(IOTimeout))
	return d.r.Read(p)
}

// Send streams entries using legacy v1 raw framing; total is used for progress only.
func Send(c *proto.Conn, entries []proto.Entry, total int64, prog Progress) error {
	var done int64
	buf := make([]byte, 1<<20)
	for _, e := range entries {
		c.SetWriteDeadline(time.Now().Add(IOTimeout))
		if err := c.WriteJSON(proto.MsgEntry, e); err != nil {
			return err
		}
		if e.Dir {
			continue
		}
		f, err := os.Open(e.Src)
		if err != nil {
			return err
		}
		cw := &countingWriter{w: rawWriter{c}, done: &done, total: total, name: e.Path, prog: prog}
		n, err := io.CopyBuffer(cw, io.LimitReader(f, e.Size), buf)
		f.Close()
		if err != nil {
			return err
		}
		if n != e.Size {
			return fmt.Errorf("%s: 文件在传输时被修改", e.Src)
		}
	}
	c.SetWriteDeadline(time.Now().Add(IOTimeout))
	if err := c.Flush(); err != nil {
		return err
	}
	if prog != nil {
		prog(done, total, "")
	}
	c.SetWriteDeadline(time.Now().Add(IOTimeout))
	return c.WriteMsg(proto.MsgEnd)
}

// sanitize validates a relative slash path from the peer.
func sanitize(p string) ([]string, error) {
	if p == "" || strings.HasPrefix(p, "/") {
		return nil, fmt.Errorf("非法路径 %q", p)
	}
	parts := strings.Split(p, "/")
	for _, s := range parts {
		if s == "" || s == "." || s == ".." || strings.ContainsAny(s, `\:*?"<>|`) {
			return nil, fmt.Errorf("非法路径 %q", p)
		}
		for _, r := range s {
			if r < 32 {
				return nil, fmt.Errorf("非法路径 %q", p)
			}
		}
	}
	return parts, nil
}

func uniqueName(dir, name string) string {
	if _, err := os.Lstat(filepath.Join(dir, name)); errors.Is(err, fs.ErrNotExist) {
		return name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		n := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if _, err := os.Lstat(filepath.Join(dir, n)); errors.Is(err, fs.ErrNotExist) {
			return n
		}
	}
}

type dirTime struct {
	path string
	t    time.Time
}

// ReceiveState persists entry rename mapping, completed bytes, and active
// .wdpart staging state across reconnects for one chunked v2 transfer.
type ReceiveState struct {
	dest         string
	unique       bool
	idTag        string
	rename       map[string]string
	tops         []string
	dirTimes     []dirTime
	resumeIndex  int
	resumeOffset int64
	resumePath   string
	partPath     string
	doneBefore   int64
}

// NewReceiveState initializes resumable receive state targeting dest.
func NewReceiveState(dest string, unique bool, transferID string) *ReceiveState {
	var b strings.Builder
	for _, r := range transferID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			if b.Len() >= 8 {
				break
			}
		}
	}
	tag := b.String()
	if tag == "" {
		tag = "tmp"
	}
	return &ReceiveState{
		dest:   dest,
		unique: unique,
		idTag:  tag,
		rename: map[string]string{},
	}
}

// VerifyOnDisk checks the partial file on disk and clamps resumeOffset if truncated.
func (st *ReceiveState) VerifyOnDisk() {
	if st.partPath == "" || st.resumeOffset <= 0 {
		st.resumeOffset = 0
		st.resumePath = ""
		st.partPath = ""
		return
	}
	info, err := os.Stat(st.partPath)
	if err != nil {
		st.resumeOffset = 0
		st.resumePath = ""
		st.partPath = ""
		return
	}
	if info.Size() < st.resumeOffset {
		st.resumeOffset = info.Size()
	}
}

// Dest returns the resolved destination directory.
func (st *ReceiveState) Dest() string { return st.dest }

// ResumeIndex returns the next entry index expected by the receiver.
func (st *ReceiveState) ResumeIndex() int { return st.resumeIndex }

// ResumeOffset returns the byte offset already written for ResumeIndex.
func (st *ReceiveState) ResumeOffset() int64 { return st.resumeOffset }

// ResumePath returns the relative path of the partially written entry, if any.
func (st *ReceiveState) ResumePath() string { return st.resumePath }

// Tops returns the absolute paths of committed top-level items so far.
func (st *ReceiveState) Tops() []string { return st.tops }

// CompletedBytes returns the total bytes written (committed + active partial).
func (st *ReceiveState) CompletedBytes() int64 { return st.doneBefore + st.resumeOffset }

// CleanupPartial deletes any staged .wdpart file held by this transfer.
func (st *ReceiveState) CleanupPartial() {
	if st.partPath != "" {
		_ = os.Remove(st.partPath)
		st.partPath = ""
	}
	st.resumeOffset = 0
	st.resumePath = ""
}

// SendChunked streams entries starting at (startIdx, startOffset) using framed
// CRC32 chunks with a sliding ACK window. It reads ACKs and remote MsgResult
// concurrently on c so permanent errors (e.g. disk full) beat broken pipe.
// Always closes c on early failure before joining the reader goroutine.
func SendChunked(c *proto.Conn, entries []proto.Entry, total int64, startIdx int, startOffset int64, chunkSize int, prog Progress) (proto.FileResult, int64, error) {
	if startIdx < 0 || startIdx > len(entries) || startOffset < 0 {
		return proto.FileResult{Permanent: true}, 0, &PermanentError{Err: fmt.Errorf("无效的断点位置: idx=%d offset=%d", startIdx, startOffset)}
	}
	chunkSize = ClampChunkSize(chunkSize)
	prefix := make([]int64, len(entries)+1)
	for i, e := range entries {
		prefix[i+1] = prefix[i]
		if !e.Dir {
			prefix[i+1] += e.Size
		}
	}
	if startIdx == len(entries) && startOffset > 0 {
		return proto.FileResult{Permanent: true}, 0, &PermanentError{Err: errors.New("无效的断点偏移")}
	}
	if startIdx < len(entries) && startOffset > 0 {
		if entries[startIdx].Dir || startOffset > entries[startIdx].Size {
			return proto.FileResult{Permanent: true}, 0, &PermanentError{Err: fmt.Errorf("无效的断点偏移: %d", startOffset)}
		}
	}

	startTotalDone := prefix[startIdx] + startOffset
	sentTotal := startTotalDone

	var acked atomic.Int64
	acked.Store(startTotalDone)
	ackNotify := make(chan struct{}, 1)

	type readerOutcome struct {
		res proto.FileResult
		err error
	}
	doneCh := make(chan readerOutcome, 1)
	readerJoined := false

	go func() {
		defer close(doneCh)
		for {
			t, b, err := c.ReadMsg()
			if err != nil {
				doneCh <- readerOutcome{err: err}
				return
			}
			switch t {
			case proto.MsgFileChunkAck:
				idx, off, derr := proto.DecFileChunkAck(b)
				if derr != nil || int(idx) >= len(entries) {
					continue
				}
				pos := prefix[idx] + off
				if pos > total {
					pos = total
				}
				for {
					cur := acked.Load()
					if pos <= cur || acked.CompareAndSwap(cur, pos) {
						break
					}
				}
				select {
				case ackNotify <- struct{}{}:
				default:
				}
			case proto.MsgResult:
				var res proto.FileResult
				if uerr := json.Unmarshal(b, &res); uerr != nil {
					doneCh <- readerOutcome{err: uerr}
					return
				}
				doneCh <- readerOutcome{res: res}
				return
			default:
				doneCh <- readerOutcome{err: fmt.Errorf("unexpected message %d", t)}
				return
			}
		}
	}()

	abortAndJoin := func() (readerOutcome, bool) {
		if readerJoined {
			return readerOutcome{}, false
		}
		_ = c.Close()
		out, ok := <-doneCh
		readerJoined = true
		return out, ok
	}

	waitRemoteOnWriteErr := func(werr error) (proto.FileResult, int64, error) {
		var out readerOutcome
		var ok bool
		if !readerJoined {
			timer := time.NewTimer(300 * time.Millisecond)
			select {
			case out, ok = <-doneCh:
				readerJoined = true
				timer.Stop()
			case <-timer.C:
				out, ok = abortAndJoin()
			}
		}
		adv := max(int64(0), acked.Load()-startTotalDone)
		if ok && out.err == nil && !out.res.OK && out.res.Error != "" {
			if out.res.Permanent {
				return out.res, adv, &PermanentError{Err: errors.New(out.res.Error)}
			}
			return out.res, adv, errors.New(out.res.Error)
		}
		return proto.FileResult{}, adv, werr
	}

	outcomeToResult := func(out readerOutcome) (proto.FileResult, int64, error) {
		adv := max(int64(0), acked.Load()-startTotalDone)
		if out.err != nil {
			return proto.FileResult{}, adv, out.err
		}
		if !out.res.OK {
			msg := out.res.Error
			if msg == "" {
				msg = "远程保存失败"
			}
			if out.res.Permanent {
				return out.res, adv, &PermanentError{Err: errors.New(msg)}
			}
			return out.res, adv, errors.New(msg)
		}
		return out.res, adv, nil
	}

	buf := make([]byte, chunkSize)
	var lastProg time.Time

	for i := startIdx; i < len(entries); i++ {
		select {
		case out := <-doneCh:
			readerJoined = true
			return outcomeToResult(out)
		default:
		}

		e := entries[i]
		e.Index = i
		var f *os.File
		var curOff int64
		if !e.Dir {
			var err error
			f, err = os.Open(e.Src)
			if err != nil {
				_, _ = abortAndJoin()
				msg, perm := ClassifyLocalErr(err)
				if perm || errors.Is(err, fs.ErrNotExist) {
					return proto.FileResult{Permanent: true}, max(int64(0), acked.Load()-startTotalDone), &PermanentError{Err: fmt.Errorf("%s: %s", filepath.Base(e.Src), msg)}
				}
				return proto.FileResult{}, max(int64(0), acked.Load()-startTotalDone), err
			}
			info, err := f.Stat()
			if err != nil {
				f.Close()
				_, _ = abortAndJoin()
				return proto.FileResult{}, max(int64(0), acked.Load()-startTotalDone), err
			}
			if info.Size() != e.Size {
				f.Close()
				_, _ = abortAndJoin()
				return proto.FileResult{Permanent: true}, max(int64(0), acked.Load()-startTotalDone), &PermanentError{Err: fmt.Errorf("%s: 文件在传输过程中被修改，请重新传输", filepath.Base(e.Src))}
			}
			if i == startIdx && startOffset > 0 {
				if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
					f.Close()
					_, _ = abortAndJoin()
					return proto.FileResult{}, max(int64(0), acked.Load()-startTotalDone), err
				}
				curOff = startOffset
			}
		}

		c.SetWriteDeadline(time.Now().Add(IOTimeout))
		if err := c.WriteJSON(proto.MsgEntry, e); err != nil {
			if f != nil {
				f.Close()
			}
			return waitRemoteOnWriteErr(err)
		}
		if e.Dir {
			continue
		}

		for curOff < e.Size {
			select {
			case out := <-doneCh:
				f.Close()
				readerJoined = true
				return outcomeToResult(out)
			default:
			}

			for sentTotal-acked.Load() >= MaxInFlight {
				timer := time.NewTimer(IOTimeout)
				select {
				case <-ackNotify:
					timer.Stop()
				case out := <-doneCh:
					timer.Stop()
					f.Close()
					readerJoined = true
					return outcomeToResult(out)
				case <-timer.C:
					f.Close()
					_, _ = abortAndJoin()
					return proto.FileResult{}, max(int64(0), acked.Load()-startTotalDone), errors.New("等待接收端确认超时")
				}
			}

			want := int64(chunkSize)
			if rem := e.Size - curOff; rem < want {
				want = rem
			}
			n, rerr := io.ReadFull(f, buf[:want])
			if rerr != nil {
				f.Close()
				_, _ = abortAndJoin()
				if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
					return proto.FileResult{Permanent: true}, max(int64(0), acked.Load()-startTotalDone), &PermanentError{Err: fmt.Errorf("%s: 文件在传输过程中被修改，请重新传输", filepath.Base(e.Src))}
				}
				return proto.FileResult{}, max(int64(0), acked.Load()-startTotalDone), rerr
			}

			hdr := proto.EncFileChunkHeader(uint32(i), curOff, crc32.ChecksumIEEE(buf[:n]))
			c.SetWriteDeadline(time.Now().Add(IOTimeout))
			if err := c.WriteMsg(proto.MsgFileChunk, hdr[:], buf[:n]); err != nil {
				f.Close()
				return waitRemoteOnWriteErr(err)
			}
			curOff += int64(n)
			sentTotal += int64(n)
			if prog != nil && time.Since(lastProg) > 100*time.Millisecond {
				lastProg = time.Now()
				prog(sentTotal, total, e.Path)
			}
		}
		f.Close()
	}

	c.SetWriteDeadline(time.Now().Add(IOTimeout))
	if err := c.WriteMsg(proto.MsgEnd); err != nil {
		return waitRemoteOnWriteErr(err)
	}
	if prog != nil {
		prog(sentTotal, total, "")
	}

	timer := time.NewTimer(IOTimeout)
	var out readerOutcome
	var ok bool
	select {
	case out, ok = <-doneCh:
		readerJoined = true
		timer.Stop()
	case <-timer.C:
		_, _ = abortAndJoin()
		return proto.FileResult{}, max(int64(0), acked.Load()-startTotalDone), errors.New("等待接收端完成确认超时")
	}
	if !ok {
		return proto.FileResult{}, max(int64(0), acked.Load()-startTotalDone), io.ErrUnexpectedEOF
	}
	return outcomeToResult(out)
}

func sendAck(c *proto.Conn, idx int, offset int64) error {
	ack := proto.EncFileChunkAck(uint32(idx), offset)
	c.SetWriteDeadline(time.Now().Add(IOTimeout))
	return c.WriteMsg(proto.MsgFileChunkAck, ack[:])
}

// ReceiveChunked reads framed CRC32 chunks into st with atomic .wdpart staging
// and resumable state updates. On transient network or CRC errors it preserves
// the partial file and returns permanent=false so the caller can resume.
func ReceiveChunked(c *proto.Conn, st *ReceiveState, total int64, prog Progress) ([]string, int64, bool, error) {
	if err := os.MkdirAll(st.dest, 0o755); err != nil {
		msg, perm := ClassifyLocalErr(err)
		return st.tops, 0, perm, errors.New(msg)
	}
	rxBuf := make([]byte, MaxChunkSize+64)
	var advanced int64
	var lastProg time.Time

	for {
		c.SetReadDeadline(time.Now().Add(IOTimeout))
		t, b, err := c.ReadMsgInto(rxBuf)
		if err != nil {
			return st.tops, advanced, false, err
		}
		if cap(b) > cap(rxBuf) {
			rxBuf = b[:cap(b)]
		}
		if t == proto.MsgEnd {
			for i := len(st.dirTimes) - 1; i >= 0; i-- {
				_ = os.Chtimes(st.dirTimes[i].path, st.dirTimes[i].t, st.dirTimes[i].t)
			}
			if prog != nil {
				prog(st.doneBefore, total, "")
			}
			return st.tops, advanced, false, nil
		}
		if t != proto.MsgEntry {
			return st.tops, advanced, false, fmt.Errorf("unexpected message %d", t)
		}
		var e proto.Entry
		if err := json.Unmarshal(b, &e); err != nil {
			return st.tops, advanced, true, err
		}
		parts, err := sanitize(e.Path)
		if err != nil {
			return st.tops, advanced, true, err
		}
		if e.Size < 0 {
			return st.tops, advanced, true, errors.New("negative size")
		}
		if e.Index != st.resumeIndex {
			return st.tops, advanced, true, fmt.Errorf("条目序号不匹配: got %d want %d", e.Index, st.resumeIndex)
		}

		origTop := parts[0]
		top, ok := st.rename[origTop]
		if !ok {
			top = origTop
			if st.unique {
				top = uniqueName(st.dest, top)
			}
			st.rename[origTop] = top
			st.tops = append(st.tops, filepath.Join(st.dest, top))
		}
		parts[0] = top
		target := filepath.Join(append([]string{st.dest}, parts...)...)
		mt := time.Unix(0, e.Mtime)

		if e.Dir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				msg, perm := ClassifyLocalErr(err)
				return st.tops, advanced, perm, errors.New(msg)
			}
			if e.Mtime != 0 {
				st.dirTimes = append(st.dirTimes, dirTime{target, mt})
			}
			st.resumeIndex++
			st.resumeOffset = 0
			st.resumePath = ""
			st.partPath = ""
			_ = sendAck(c, e.Index, 0)
			continue
		}

		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			msg, perm := ClassifyLocalErr(err)
			return st.tops, advanced, perm, errors.New(msg)
		}

		partPath := target + "." + st.idTag + ".wdpart"
		var f *os.File
		var curOff int64
		resuming := st.resumeOffset > 0 && st.resumePath == e.Path && st.partPath != ""
		if resuming {
			f, err = os.OpenFile(st.partPath, os.O_WRONLY, 0o644)
			if err == nil {
				var info os.FileInfo
				info, err = f.Stat()
				if err == nil && info.Size() >= st.resumeOffset {
					if terr := f.Truncate(st.resumeOffset); terr != nil {
						err = terr
					} else if _, serr := f.Seek(st.resumeOffset, io.SeekStart); serr != nil {
						err = serr
					} else {
						curOff = st.resumeOffset
						partPath = st.partPath
					}
				} else if err == nil {
					f.Close()
					f = nil
					resuming = false
				}
			}
			if err != nil {
				if f != nil {
					f.Close()
					f = nil
				}
				resuming = false
			}
		}
		if !resuming {
			f, err = os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				msg, perm := ClassifyLocalErr(err)
				return st.tops, advanced, perm, errors.New(msg)
			}
			st.partPath = partPath
			st.resumePath = e.Path
			st.resumeOffset = 0
			curOff = 0
		}

		var unacked int64
		for curOff < e.Size {
			c.SetReadDeadline(time.Now().Add(IOTimeout))
			ct, cb, rerr := c.ReadMsgInto(rxBuf)
			if rerr != nil {
				f.Close()
				st.resumeOffset = curOff
				return st.tops, advanced, false, rerr
			}
			if cap(cb) > cap(rxBuf) {
				rxBuf = cb[:cap(cb)]
			}
			if ct != proto.MsgFileChunk {
				f.Close()
				st.resumeOffset = curOff
				return st.tops, advanced, false, fmt.Errorf("unexpected chunk message %d", ct)
			}
			idx, off, crc, data, derr := proto.DecFileChunkHeader(cb)
			if derr != nil || idx != uint32(e.Index) || off != curOff || len(data) == 0 || len(data) > MaxChunkSize || curOff+int64(len(data)) > e.Size {
				f.Close()
				st.resumeOffset = curOff
				return st.tops, advanced, false, errors.New("分块偏移或长度异常，准备重传")
			}
			if crc32.ChecksumIEEE(data) != crc {
				f.Close()
				st.resumeOffset = curOff
				return st.tops, advanced, false, errors.New("数据分块校验失败，准备重传")
			}
			if _, werr := f.Write(data); werr != nil {
				f.Close()
				msg, perm := ClassifyLocalErr(werr)
				if perm {
					st.CleanupPartial()
				} else {
					st.resumeOffset = curOff
				}
				return st.tops, advanced, perm, errors.New(msg)
			}
			curOff += int64(len(data))
			st.resumeOffset = curOff
			advanced += int64(len(data))
			unacked += int64(len(data))
			if prog != nil && time.Since(lastProg) > 100*time.Millisecond {
				lastProg = time.Now()
				prog(st.doneBefore+curOff, total, e.Path)
			}
			if unacked >= AckInterval {
				unacked = 0
				if aerr := sendAck(c, e.Index, curOff); aerr != nil {
					f.Close()
					return st.tops, advanced, false, aerr
				}
			}
		}

		if cerr := f.Close(); cerr != nil {
			msg, perm := ClassifyLocalErr(cerr)
			if perm {
				st.CleanupPartial()
			}
			return st.tops, advanced, perm, errors.New(msg)
		}

		if st.unique && len(parts) == 1 {
			if _, lerr := os.Lstat(target); lerr == nil {
				oldPath := target
				newTop := uniqueName(st.dest, top)
				st.rename[origTop] = newTop
				target = filepath.Join(st.dest, newTop)
				for i, tp := range st.tops {
					if tp == oldPath {
						st.tops[i] = target
						break
					}
				}
			}
		}
		if rerr := renameWithRetry(partPath, target); rerr != nil {
			msg, perm := ClassifyLocalErr(rerr)
			if perm {
				st.CleanupPartial()
			}
			return st.tops, advanced, perm, errors.New(msg)
		}
		if e.Mtime != 0 {
			_ = os.Chtimes(target, mt, mt)
		}
		st.doneBefore += e.Size
		st.resumeIndex++
		st.resumeOffset = 0
		st.resumePath = ""
		st.partPath = ""
		_ = sendAck(c, e.Index, e.Size)
	}
}

// Receive reads legacy v1 entries until MsgEnd and writes them under dest.
// When unique is set, top-level names that already exist are renamed "name (1)".
// It returns the absolute paths of the top-level items.
func Receive(c *proto.Conn, dest string, unique bool, total int64, prog Progress) ([]string, error) {
	return ReceiveMax(c, dest, unique, total, 0, prog)
}

// ReceiveMax behaves like Receive while aborting if cumulative received bytes exceed maxBytes (>0).
func ReceiveMax(c *proto.Conn, dest string, unique bool, total, maxBytes int64, prog Progress) ([]string, error) {
	if maxBytes > 0 && total > maxBytes {
		return nil, errors.New("文件总大小超过自动接收上限")
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, err
	}
	rename := map[string]string{}
	var tops []string
	var done int64
	buf := make([]byte, 1<<20)
	var dirTimes []dirTime
	for {
		c.SetReadDeadline(time.Now().Add(IOTimeout))
		t, b, err := c.ReadMsg()
		if err != nil {
			return tops, err
		}
		if t == proto.MsgEnd {
			break
		}
		if t != proto.MsgEntry {
			return tops, fmt.Errorf("unexpected message %d", t)
		}
		var e proto.Entry
		if err := json.Unmarshal(b, &e); err != nil {
			return tops, err
		}
		parts, err := sanitize(e.Path)
		if err != nil {
			return tops, err
		}
		if e.Size < 0 {
			return tops, errors.New("negative size")
		}
		if maxBytes > 0 && done+e.Size > maxBytes {
			return tops, errors.New("文件累计大小超过自动接收上限")
		}
		top, ok := rename[parts[0]]
		if !ok {
			top = parts[0]
			if unique {
				top = uniqueName(dest, top)
			}
			rename[parts[0]] = top
			tops = append(tops, filepath.Join(dest, top))
		}
		parts[0] = top
		target := filepath.Join(append([]string{dest}, parts...)...)
		mt := time.Unix(0, e.Mtime)
		if e.Dir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return tops, err
			}
			if e.Mtime != 0 {
				dirTimes = append(dirTimes, dirTime{target, mt})
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return tops, err
		}
		f, err := os.Create(target)
		if err != nil {
			return tops, err
		}
		cw := &countingWriter{w: f, done: &done, total: total, name: e.Path, prog: prog}
		n, err := io.CopyBuffer(cw, io.LimitReader(deadlineReader{c: c, r: c.RawReader()}, e.Size), buf)
		if err == nil && n != e.Size {
			err = io.ErrUnexpectedEOF
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(target)
			return tops, err
		}
		if e.Mtime != 0 {
			os.Chtimes(target, mt, mt)
		}
	}
	for i := len(dirTimes) - 1; i >= 0; i-- {
		os.Chtimes(dirTimes[i].path, dirTimes[i].t, dirTimes[i].t)
	}
	if prog != nil {
		prog(done, total, "")
	}
	return tops, nil
}
