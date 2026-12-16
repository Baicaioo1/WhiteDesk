// Package transfer streams files and directory trees over a file channel.
package transfer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"landesk/internal/proto"
)

// Progress reports bytes done out of total and the current file name.
type Progress func(done, total int64, name string)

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
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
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

func (r rawWriter) Write(p []byte) (int, error) { return r.c.WriteRaw(p) }

// Send streams entries; total is used for progress only.
func Send(c *proto.Conn, entries []proto.Entry, total int64, prog Progress) error {
	var done int64
	buf := make([]byte, 1<<20)
	for _, e := range entries {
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
	if err := c.Flush(); err != nil {
		return err
	}
	if prog != nil {
		prog(done, total, "")
	}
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

// Receive reads entries until MsgEnd and writes them under dest. When unique
// is set, top-level names that already exist are renamed "name (1)".
// It returns the absolute paths of the top-level items.
func Receive(c *proto.Conn, dest string, unique bool, total int64, prog Progress) ([]string, error) {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, err
	}
	rename := map[string]string{}
	var tops []string
	var done int64
	buf := make([]byte, 1<<20)
	type dirTime struct {
		path string
		t    time.Time
	}
	var dirTimes []dirTime
	for {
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
		n, err := io.CopyBuffer(cw, io.LimitReader(c.RawReader(), e.Size), buf)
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
