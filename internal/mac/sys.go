//go:build darwin && cgo

package mac

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -mmacosx-version-min=12.3
#include <stdlib.h>
#include "sys_bridge.h"
*/
import "C"

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"landesk/internal/platform"
)

// AcquireSingleInstance acquires a non-blocking exclusive flock on lockPath so
// opening WhiteDesk from a different path (e.g. Downloads vs /Applications) or
// alongside a LaunchAgent background instance never launches duplicate servers.
func AcquireSingleInstance(lockPath string) (*os.File, bool) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, true
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, true
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, false
	}
	return f, true
}

// HasInputPermission reports whether macOS Accessibility input injection is trusted.
func HasInputPermission() bool {
	return C.wd_mac_has_input_permission() != 0
}

// RequestInputPermission opens the macOS Accessibility trust prompt.
func RequestInputPermission() {
	C.wd_mac_request_input_permission()
}

// OpenInputSettings opens System Settings -> Privacy & Security -> Accessibility.
func OpenInputSettings() {
	C.wd_mac_open_input_settings()
}

// ResetTCCPermission runs Apple's official /usr/bin/tccutil to clear a stale
// ad-hoc signature record for com.whitedesk.app when explicitly requested by the user.
func ResetTCCPermission(service string) error {
	out, err := exec.Command("/usr/bin/tccutil", "reset", service, "com.whitedesk.app").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%s: %w (%s)", service, err, msg)
		}
		return fmt.Errorf("%s: %w", service, err)
	}
	return nil
}

// ExecutableFingerprint returns a short SHA-256 fingerprint of the running executable
// so macOS upgrade checks can detect when an ad-hoc .app bundle was replaced.
func ExecutableFingerprint() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	f, err := os.Open(exe)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// SpawnRelaunch waits for the current PID to exit and releases its single-instance
// lock before launching a fresh instance of WhiteDesk.
func SpawnRelaunch() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	pid := strconv.Itoa(os.Getpid())
	wait := `i=0; while kill -0 "$1" 2>/dev/null && [ "$i" -lt 60 ]; do sleep 0.1; i=$((i+1)); done; ` +
		`if kill -0 "$1" 2>/dev/null; then kill -TERM "$1" 2>/dev/null || true; sleep 0.5; fi; ` +
		`if kill -0 "$1" 2>/dev/null; then kill -KILL "$1" 2>/dev/null || true; sleep 0.2; fi; `
	if appDir, ok := enclosingAppBundle(exe); ok {
		cmd := wait + `/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -f "$2" >/dev/null 2>&1 || true; sleep 0.2; open "$2" >/dev/null 2>&1 &`
		return exec.Command("/bin/sh", "-c", cmd, "_", pid, appDir).Start()
	}
	return exec.Command("/bin/sh", "-c", wait+`sleep 0.2; "$2" >/dev/null 2>&1 &`, "_", pid, exe).Start()
}

func enclosingAppBundle(exePath string) (string, bool) {
	macOSDir := filepath.Dir(exePath)
	contentsDir := filepath.Dir(macOSDir)
	appDir := filepath.Dir(contentsDir)
	if filepath.Base(macOSDir) == "MacOS" && filepath.Base(contentsDir) == "Contents" && strings.HasSuffix(strings.ToLower(appDir), ".app") {
		return appDir, true
	}
	return "", false
}

// SystemPowerAction performs an authenticated macOS "reboot" or "shutdown".
func SystemPowerAction(action string) error {
	var script string
	switch action {
	case "reboot":
		script = `tell application "System Events" to restart`
	case "shutdown":
		script = `tell application "System Events" to shut down`
	default:
		return errors.New("unsupported power action")
	}
	return exec.Command("/usr/bin/osascript", "-e", script).Start()
}

// WakeDisplay wakes the Mac display when a remote client connects.
func WakeDisplay() {
	C.wd_mac_wake_display()
}

// KeepSystemAwake prevents display/idle sleep while remote clients are active.
func KeepSystemAwake(active bool) {
	v := C.int(0)
	if active {
		v = 1
	}
	C.wd_mac_keep_awake(v)
}

// ResolveDropFolder inspects the window under virtual-monitor coordinates (x, y)
// on the controlled Mac (1:1 parity with Windows win.ResolveDropFolder):
//   - Desktop -> saves directly to ~/Desktop
//   - Open Finder window -> saves directly into that Finder window's folder
//   - Any other app window -> saves to fallbackDir
func ResolveDropFolder(x, y int, fallbackDir string) string {
	gx, gy, ok := mapVirtualToQuartzPoint(x, y)
	if !ok {
		return fallbackDir
	}
	cOwner := C.wd_mac_window_owner_at_point(C.double(gx), C.double(gy))
	if cOwner == nil {
		return fallbackDir
	}
	owner := C.GoString(cOwner)
	C.free(unsafe.Pointer(cOwner))

	if owner == "__DESKTOP__" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			desk := filepath.Join(home, "Desktop")
			if st, err := os.Stat(desk); err == nil && st.IsDir() {
				return desk
			}
		}
		return fallbackDir
	}

	if owner == "Finder" {
		if dir := queryFinderFolderAt(int(gx), int(gy)); dir != "" {
			if st, err := os.Stat(dir); err == nil && st.IsDir() {
				return dir
			}
		}
	}
	return fallbackDir
}

func queryFinderFolderAt(gx, gy int) string {
	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
	defer cancel()
	script := fmt.Sprintf(`tell application "Finder"
	if (count of Finder windows) > 0 then
		repeat with w in Finder windows
			try
				set b to bounds of w
				if %d >= (item 1 of b) and %d <= (item 3 of b) and %d >= (item 2 of b) and %d <= (item 4 of b) then
					return POSIX path of (target of w as alias)
				end if
			end try
		end repeat
		try
			return POSIX path of (target of Finder window 1 as alias)
		end try
	end if
end tell
return ""`, gx, gx, gy, gy)
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", script).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Injector implements platform.Injector via Quartz CGEvent tap injection.
type Injector struct {
	OnBlocked func()
}

var (
	injOnce      sync.Once
	injMoveMu    sync.Mutex
	injMoveX     int
	injMoveY     int
	injMoveHas   bool
	injMoveSig   chan struct{}
	injEventCh   chan func()
	lastPermWarn time.Time
)

func flushMacMove() {
	injMoveMu.Lock()
	ok, x, y := injMoveHas, injMoveX, injMoveY
	injMoveHas = false
	injMoveMu.Unlock()
	if ok {
		if gx, gy, mapped := mapVirtualToQuartzPoint(x, y); mapped {
			C.wd_mac_mouse_move(C.double(gx), C.double(gy))
		}
	}
}

func ensureMacInputWorker() {
	injOnce.Do(func() {
		injMoveSig = make(chan struct{}, 1)
		injEventCh = make(chan func(), 1024)
		go func() {
			for {
				select {
				case fn := <-injEventCh:
					flushMacMove()
					fn()
					continue
				default:
				}
				select {
				case fn := <-injEventCh:
					flushMacMove()
					fn()
				case <-injMoveSig:
					flushMacMove()
				}
			}
		}()
	})
}

func (inj Injector) checkPerm() {
	if !HasInputPermission() && inj.OnBlocked != nil && time.Since(lastPermWarn) > 5*time.Second {
		lastPermWarn = time.Now()
		inj.OnBlocked()
	}
}

func (inj Injector) MouseMove(x, y int) {
	ensureMacInputWorker()
	injMoveMu.Lock()
	injMoveX, injMoveY, injMoveHas = x, y, true
	injMoveMu.Unlock()
	select {
	case injMoveSig <- struct{}{}:
	default:
	}
}

func (inj Injector) MouseButton(btn byte, down bool) {
	ensureMacInputWorker()
	inj.checkPerm()
	d := C.int(0)
	if down {
		d = 1
	}
	select {
	case injEventCh <- func() {
		C.wd_mac_mouse_button(C.int(btn), d)
	}:
	default:
	}
}

func (inj Injector) Wheel(delta int, horiz bool) {
	ensureMacInputWorker()
	h := C.int(0)
	if horiz {
		h = 1
	}
	select {
	case injEventCh <- func() {
		C.wd_mac_mouse_wheel(C.int(delta), h)
	}:
	default:
	}
}

func (inj Injector) Key(vk, _ uint16, _, up bool) {
	mc, ok := WinVKToMac(vk)
	if !ok {
		return
	}
	ensureMacInputWorker()
	inj.checkPerm()
	u := C.int(0)
	if up {
		u = 1
	}
	select {
	case injEventCh <- func() {
		C.wd_mac_key_event(C.uint16_t(mc), u)
	}:
	default:
	}
}

// Clipboard implements platform.Clipboard backed by macOS NSPasteboard.
type Clipboard struct {
	mu      sync.Mutex
	lastCnt int64
	updates chan platform.ClipContent
	closed  chan struct{}
	once    sync.Once
}

func NewClipboard() (*Clipboard, error) {
	c := &Clipboard{
		lastCnt: int64(C.wd_mac_clip_change_count()),
		updates: make(chan platform.ClipContent, 8),
		closed:  make(chan struct{}),
	}
	go c.pollLoop()
	return c, nil
}

func (c *Clipboard) pollLoop() {
	tk := time.NewTicker(250 * time.Millisecond)
	defer tk.Stop()
	for {
		select {
		case <-c.closed:
			return
		case <-tk.C:
			cnt := int64(C.wd_mac_clip_change_count())
			c.mu.Lock()
			changed := cnt != c.lastCnt
			if changed {
				c.lastCnt = cnt
			}
			c.mu.Unlock()
			if !changed {
				continue
			}
			cc, err := c.Read()
			if err == nil && !cc.Empty() {
				select {
				case c.updates <- cc:
				default:
				}
			}
		}
	}
}

func (c *Clipboard) Updates() <-chan platform.ClipContent { return c.updates }

func (c *Clipboard) Read() (platform.ClipContent, error) {
	var filesC, textC *C.char
	var pngPtr *C.uint8_t
	var pngLen C.int
	if C.wd_mac_clip_read(&filesC, &textC, &pngPtr, &pngLen) != 0 {
		return platform.ClipContent{}, errors.New("NSPasteboard read failed")
	}
	var cc platform.ClipContent
	if filesC != nil {
		joined := C.GoString(filesC)
		C.free(unsafe.Pointer(filesC))
		for _, p := range strings.Split(joined, "\n") {
			if p != "" {
				cc.Files = append(cc.Files, p)
			}
		}
	}
	if textC != nil {
		cc.Text = C.GoString(textC)
		cc.HasText = true
		C.free(unsafe.Pointer(textC))
	}
	if pngPtr != nil && pngLen > 0 {
		pngBytes := C.GoBytes(unsafe.Pointer(pngPtr), pngLen)
		C.free(unsafe.Pointer(pngPtr))
		if dib, err := PNGToDIB(pngBytes); err == nil {
			cc.DIB = dib
		}
	}
	return cc, nil
}

func (c *Clipboard) Set(cc platform.ClipContent) error {
	var rc C.int = -1
	var pngBytes []byte
	if len(cc.DIB) > 0 && len(cc.Files) == 0 && !cc.HasText {
		var err error
		pngBytes, err = DIBToPNG(cc.DIB)
		if err != nil {
			return err
		}
	}
	c.mu.Lock()
	switch {
	case len(cc.Files) > 0:
		cs := C.CString(strings.Join(cc.Files, "\n"))
		rc = C.wd_mac_clip_write_files(cs)
		C.free(unsafe.Pointer(cs))
	case cc.HasText:
		cs := C.CString(cc.Text)
		rc = C.wd_mac_clip_write_text(cs)
		C.free(unsafe.Pointer(cs))
	case len(pngBytes) > 0:
		rc = C.wd_mac_clip_write_png((*C.uint8_t)(unsafe.Pointer(&pngBytes[0])), C.int(len(pngBytes)))
	default:
		c.mu.Unlock()
		return nil
	}
	c.lastCnt = int64(C.wd_mac_clip_change_count())
	c.mu.Unlock()
	if rc != 0 {
		return errors.New("NSPasteboard write failed")
	}
	return nil
}

func (c *Clipboard) Close() {
	c.once.Do(func() {
		close(c.closed)
	})
}

// CopyText writes a plain string directly to macOS NSPasteboard.
func CopyText(s string) bool {
	cs := C.CString(s)
	defer C.free(unsafe.Pointer(cs))
	return C.wd_mac_clip_write_text(cs) == 0
}

// ---- LaunchAgent Login Autostart ----

const launchAgentLabel = "com.whitedesk.agent"

func launchAgentPath() string {
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
}

// AutostartEnabled reports whether the macOS LaunchAgent plist is installed.
func AutostartEnabled() bool {
	p := launchAgentPath()
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

// SetAutostart installs or removes the user LaunchAgent plist so WhiteDesk
// starts automatically into the menu bar on macOS login.
func SetAutostart(enable bool) error {
	p := launchAgentPath()
	if p == "" {
		return errors.New("cannot locate ~/Library/LaunchAgents")
	}
	if !enable {
		err := os.Remove(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	xmlEsc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(exe)
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>--tray</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>ProcessType</key>
	<string>Interactive</string>
</dict>
</plist>
`, launchAgentLabel, xmlEsc)
	return os.WriteFile(p, []byte(plist), 0o644)
}
