//go:build windows

package ui

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"sync"
	"time"

	"landesk/internal/platform"
	"landesk/internal/win"
)

const (
	clipOpUpdate byte = 1
	clipOpSet    byte = 2
)

func writeClipFrame(w io.Writer, op byte, cc platform.ClipContent) error {
	b, err := json.Marshal(cc)
	if err != nil {
		return err
	}
	hdr := [5]byte{op}
	binary.LittleEndian.PutUint32(hdr[1:], uint32(len(b)))
	buf := make([]byte, 5+len(b))
	copy(buf[:5], hdr[:])
	copy(buf[5:], b)
	_, err = w.Write(buf)
	return err
}

func readClipFrame(r io.Reader) (byte, platform.ClipContent, error) {
	var hdr [5]byte
	var cc platform.ClipContent
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, cc, err
	}
	n := binary.LittleEndian.Uint32(hdr[1:])
	if n > 64<<20 {
		return 0, cc, errors.New("clip frame too large")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, cc, err
	}
	if err := json.Unmarshal(buf, &cc); err != nil {
		return 0, cc, err
	}
	return hdr[0], cc, nil
}

// runClipWorkerMode runs inside the logged-in user's genuine interactive token
// (spawned by the SYSTEM agent via CreateProcessAsUserW + anonymous pipes).
// Because it runs as the interactive user itself, Windows 10/11 per-user
// clipboard isolation never blocks reading or writing text/images/files, and
// closing Stdin automatically terminates this worker with zero orphan processes.
func runClipWorkerMode() {
	clip, err := win.NewClipboard()
	if err != nil {
		log.Printf("clip-worker NewClipboard failed: %v", err)
		return
	}
	defer clip.Close()

	var writeMu sync.Mutex
	sendUpdate := func(cc platform.ClipContent) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeClipFrame(os.Stdout, clipOpUpdate, cc)
	}

	// Emit initial clipboard snapshot if non-empty.
	if initCC, err := clip.Read(); err == nil && !initCC.Empty() {
		_ = sendUpdate(initCC)
	}

	done := make(chan struct{})
	go func() {
		defer func() { recover() }()
		for {
			select {
			case <-done:
				return
			case cc, ok := <-clip.Updates():
				if !ok {
					return
				}
				if sendUpdate(cc) != nil {
					return
				}
			}
		}
	}()

	for {
		op, cc, err := readClipFrame(os.Stdin)
		if err != nil {
			close(done)
			return
		}
		if op == clipOpSet {
			if err := clip.Set(cc); err != nil {
				log.Printf("clip-worker Set failed: %v", err)
			}
		}
	}
}

// newHostClipboard returns a normal win.Clipboard when running as a user, or a
// user-session-bridged clipboard when running as NT AUTHORITY\SYSTEM so the
// SYSTEM daemon seamlessly syncs with the interactive user's clipboard.
func newHostClipboard() (platform.Clipboard, error) {
	if !win.IsSystem() {
		return win.NewClipboard()
	}
	bc := &bridgedClipboard{
		updates: make(chan platform.ClipContent, 8),
		closed:  make(chan struct{}),
		exe:     exePath(),
	}
	bc.fallback, _ = win.NewClipboard()
	go bc.supervise()
	return bc, nil
}

type bridgedClipboard struct {
	exe     string
	updates chan platform.ClipContent
	closed  chan struct{}

	mu       sync.Mutex
	stdinMu  sync.Mutex
	stdinW   *os.File
	lastRead platform.ClipContent
	fallback *win.Clipboard
}

func (b *bridgedClipboard) emit(cc platform.ClipContent) {
	b.mu.Lock()
	b.lastRead = cc
	b.mu.Unlock()
	select {
	case b.updates <- cc:
	default:
		select {
		case <-b.updates:
		default:
		}
		b.updates <- cc
	}
}

func (b *bridgedClipboard) supervise() {
	defer func() { recover() }()

	// Also forward fallback clipboard updates when at the Lock Screen (no user worker active).
	if b.fallback != nil {
		go func() {
			defer func() { recover() }()
			for {
				select {
				case <-b.closed:
					return
				case cc, ok := <-b.fallback.Updates():
					if !ok {
						return
					}
					b.mu.Lock()
					hasWorker := b.stdinW != nil
					b.mu.Unlock()
					if !hasWorker {
						b.emit(cc)
					}
				}
			}
		}()
	}

	for {
		select {
		case <-b.closed:
			return
		default:
		}
		proc, inW, outR, sid, err := win.SpawnActiveUserPipeProcess(b.exe, "--clip-worker")
		if err != nil {
			select {
			case <-b.closed:
				return
			case <-time.After(time.Second):
				continue
			}
		}
		log.Printf("started user-token clip-worker in session %d", sid)
		b.mu.Lock()
		b.stdinW = inW
		b.mu.Unlock()

		workerDone := make(chan struct{})
		go func(r *os.File) {
			defer func() { recover() }()
			defer close(workerDone)
			for {
				op, cc, rerr := readClipFrame(r)
				if rerr != nil {
					return
				}
				if op == clipOpUpdate {
					b.emit(cc)
				}
			}
		}(outR)

		// Watch for process exit, console session switch, or Close().
		watchTick := time.NewTicker(time.Second)
	watchLoop:
		for {
			select {
			case <-b.closed:
				break watchLoop
			case <-workerDone:
				break watchLoop
			case <-watchTick.C:
				if cur := win.ActiveConsoleSessionID(); cur != sid {
					break watchLoop
				}
			}
		}
		watchTick.Stop()

		b.mu.Lock()
		b.stdinW = nil
		b.mu.Unlock()
		_ = inW.Close()
		_ = outR.Close()
		win.TerminateAndClose(&proc)
	}
}

func (b *bridgedClipboard) Updates() <-chan platform.ClipContent { return b.updates }

func (b *bridgedClipboard) Read() (platform.ClipContent, error) {
	b.mu.Lock()
	hasWorker := b.stdinW != nil
	cached := b.lastRead
	fb := b.fallback
	b.mu.Unlock()
	if hasWorker {
		return cached, nil
	}
	if fb != nil {
		return fb.Read()
	}
	return platform.ClipContent{}, nil
}

func (b *bridgedClipboard) Set(cc platform.ClipContent) error {
	b.mu.Lock()
	w := b.stdinW
	b.lastRead = cc
	fb := b.fallback
	b.mu.Unlock()
	if w != nil {
		b.stdinMu.Lock()
		err := writeClipFrame(w, clipOpSet, cc)
		b.stdinMu.Unlock()
		if err == nil {
			return nil
		}
	}
	if fb != nil {
		return fb.Set(cc)
	}
	return errors.New("clipboard worker unavailable")
}

func (b *bridgedClipboard) Close() {
	select {
	case <-b.closed:
		return
	default:
		close(b.closed)
	}
	b.mu.Lock()
	if b.stdinW != nil {
		_ = b.stdinW.Close()
		b.stdinW = nil
	}
	fb := b.fallback
	b.fallback = nil
	b.mu.Unlock()
	if fb != nil {
		fb.Close()
	}
}
