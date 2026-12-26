//go:build windows

package ui

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"landesk/internal/config"
	"landesk/internal/win"
)

func syscallLazy(n string) *syscall.LazyDLL { return syscall.NewLazyDLL(n) }

const (
	legacyTaskName = "LanDeskHost"
	legacyRunName  = "LanDesk"
	runValueName   = "WhiteDesk"
)

// runHidden executes a system utility without flashing a console window.
func runHidden(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func exePath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p
}

// serviceBinDir returns the admin-only writable directory (%ProgramData%\WhiteDesk\bin)
// housing the LocalSystem service binary to prevent unprivileged binary replacement (LPE).
func serviceBinDir() string {
	return filepath.Join(config.SharedDir(), "bin")
}

// serviceExePath returns the canonical machine-wide path (%ProgramData%\WhiteDesk\bin\WhiteDesk.exe)
// so boot-time LocalSystem autostart works even before user profile unlock or if the
// user moves/deletes the downloaded binary from Desktop/Downloads.
func serviceExePath() string {
	return filepath.Join(serviceBinDir(), "WhiteDesk.exe")
}

// userInstalledExePath returns a stable per-user binary location for non-admin fallback.
func userInstalledExePath() string {
	return filepath.Join(config.UserDir(), "WhiteDesk.exe")
}

func copyBinarySafe(src, dst string) error {
	if strings.EqualFold(filepath.Clean(src), filepath.Clean(dst)) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o777); err != nil {
		return err
	}
	// On Windows a running .exe cannot be truncated, so rename any existing binary out of the way first.
	old := dst + ".old"
	os.Remove(old)
	if _, err := os.Stat(dst); err == nil {
		_ = os.Rename(dst, old)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	out.Close()
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	os.Remove(old)
	return nil
}

// grantSharedDirAccess grants BUILTIN\Users (*S-1-5-32-545, locale-independent SID)
// modify rights on %ProgramData%\WhiteDesk root files (NOT recursively into bin\)
// so the user tray UI and NT AUTHORITY\SYSTEM service share host settings and daemon_state.json.
func grantSharedDirAccess() {
	sd := config.SharedDir()
	os.MkdirAll(sd, 0o755)
	runHidden("icacls", sd, "/grant", "*S-1-5-32-545:M", "/C", "/Q")
	if _, err := os.Stat(serviceBinDir()); err == nil {
		hardenServiceBinDir()
	}
}

// hardenServiceBinDir restricts %ProgramData%\WhiteDesk\bin so only SYSTEM and Administrators
// can modify the service executable while standard users have read/execute access only.
// isSafeSystemInboxDir blocks privilege-escalation targets when the SYSTEM service
// reloads user-writable config.json (never allow writing into bin\, System32, Program Files, or systemprofile).
func isSafeSystemInboxDir(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	clean := strings.ToLower(filepath.Clean(dir))
	binDir := strings.ToLower(filepath.Clean(serviceBinDir()))
	if clean == binDir || strings.HasPrefix(clean, binDir+string(filepath.Separator)) || strings.HasPrefix(clean, binDir+`\`) {
		return false
	}
	for _, blocked := range []string{`\systemprofile`, `\windows\`, `\program files`, `\program files (x86)`} {
		if strings.Contains(clean, blocked) {
			return false
		}
	}
	if sr := strings.ToLower(strings.TrimSpace(os.Getenv("SystemRoot"))); sr != "" {
		if clean == sr || strings.HasPrefix(clean, sr+`\`) {
			return false
		}
	}
	return true
}

func hardenServiceBinDir() {
	bd := serviceBinDir()
	os.MkdirAll(bd, 0o755)
	runHidden("icacls", bd, "/inheritance:r", "/grant:r",
		"*S-1-5-18:(OI)(CI)F",
		"*S-1-5-32-544:(OI)(CI)F",
		"*S-1-5-32-545:(OI)(CI)RX",
		"/T", "/C", "/Q")
}

// installSystemServiceAndAutostart performs elevated installation:
//  1. Stages WhiteDesk.exe into admin-only %ProgramData%\WhiteDesk\bin\WhiteDesk.exe
//  2. Persists sanitized shared config.json (HostEnabled=true)
//  3. Registers & starts WhiteDeskSvc (LocalSystem auto-start at boot, crash auto-restart)
//  4. Registers HKLM & HKCU Run `--tray` so the status-bar tray icon launches on logon
//  5. Configures Windows Firewall rules
func installSystemServiceAndAutostart(cfg *config.Config) error {
	if !win.IsAdmin() {
		return fmt.Errorf("需要管理员权限安装系统服务")
	}
	src := exePath()
	if src == "" {
		return fmt.Errorf("无法定位当前程序路径")
	}
	grantSharedDirAccess()
	hardenServiceBinDir()
	cfg.HostEnabled = true
	cfg.Save()

	// Clean up legacy LanDesk task, service, and Run keys if upgrading.
	runHidden("schtasks", "/Delete", "/F", "/TN", legacyTaskName)
	_ = win.SetRunRegistry(true, legacyRunName, "")
	_ = win.SetRunRegistry(false, legacyRunName, "")
	_ = win.UninstallLegacyService()
	_ = win.StopServiceOnly()

	dst := serviceExePath()
	if err := copyBinarySafe(src, dst); err != nil {
		log.Printf("copyBinarySafe(%s -> %s): %v (using src)", src, dst, err)
		dst = src
	} else {
		hardenServiceBinDir()
		// Clean up legacy binary previously placed in the writable SharedDir root.
		legacyBin := filepath.Join(config.SharedDir(), "WhiteDesk.exe")
		if !strings.EqualFold(filepath.Clean(legacyBin), filepath.Clean(dst)) {
			_ = os.Remove(legacyBin)
			_ = os.Remove(legacyBin + ".old")
		}
	}

	ensureFirewallFor(src)
	if !strings.EqualFold(src, dst) {
		ensureFirewallFor(dst)
	}

	svcCmd := fmt.Sprintf(`"%s" --service`, dst)
	if err := win.InstallOrUpdateService(svcCmd, "WhiteDesk 远程桌面系统守护服务"); err != nil {
		return err
	}
	// Configure immediate auto-start (not delayed) and 2s automatic restart on failure.
	runHidden("sc", "config", win.ServiceName, "start=", "auto")
	runHidden("sc", "failure", win.ServiceName, "reset=", "0", "actions=", "restart/2000/restart/2000/restart/5000")
	runHidden("sc", "failureflag", win.ServiceName, "1")

	trayCmd := fmt.Sprintf(`"%s" --tray`, dst)
	_ = win.SetRunRegistry(true, runValueName, trayCmd)
	_ = win.SetRunRegistry(false, runValueName, trayCmd)
	return nil
}

// uninstallSystemServiceAndAutostart removes boot service and Run entries.
func uninstallSystemServiceAndAutostart() error {
	_ = win.SetRunRegistry(false, runValueName, "")
	_ = win.SetRunRegistry(false, legacyRunName, "")
	if win.IsAdmin() {
		runHidden("schtasks", "/Delete", "/F", "/TN", legacyTaskName)
		_ = win.SetRunRegistry(true, runValueName, "")
		_ = win.SetRunRegistry(true, legacyRunName, "")
		_ = win.UninstallLegacyService()
		_ = win.UninstallService()
		config.ClearDaemonState()
	}
	return nil
}

func autostartEnabled() bool {
	if inst, _ := win.QueryServiceState(); inst {
		return true
	}
	return win.HasRunRegistry(runValueName)
}

func fileSHA256(path string) ([32]byte, bool) {
	var zero [32]byte
	f, err := os.Open(path)
	if err != nil {
		return zero, false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return zero, false
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out, true
}

// serviceNeedsBinaryUpgrade reports whether LanDeskSvc is installed at
// %ProgramData%\LanDesk\landesk.exe with an older binary than the currently
// launched executable, so opening a newly downloaded landesk.exe upgrades the
// background SYSTEM daemon automatically!
func serviceNeedsBinaryUpgrade() bool {
	inst, _ := win.QueryServiceState()
	if !inst {
		return false
	}
	src := exePath()
	dst := serviceExePath()
	if src == "" || strings.EqualFold(filepath.Clean(src), filepath.Clean(dst)) {
		return false
	}
	hSrc, ok1 := fileSHA256(src)
	hDst, ok2 := fileSHA256(dst)
	if !ok1 {
		return false
	}
	return !ok2 || !bytes.Equal(hSrc[:], hDst[:])
}

// runElevatedSelf spawns an elevated helper invocation of this binary (e.g.
// `--install-service`) and waits up to 8s for completion.
func runElevatedSelf(hwnd uintptr, flagArg string) error {
	exe := exePath()
	if exe == "" {
		return fmt.Errorf("无法确定程序路径")
	}
	if err := win.ShellExecute(hwnd, "runas", exe, flagArg, win.SW_HIDE); err != nil {
		return err
	}
	return nil
}

// setAutostart enables or disables boot-level autostart. Prefer installing the
// SYSTEM service (via UAC if needed) so the PC is controllable at boot, lock
// screen, and across Windows Updates; falls back to HKCU Run if UAC is declined.
func setAutostart(hwnd uintptr, cfg *config.Config, on bool) error {
	if !on {
		_ = win.SetRunRegistry(false, runValueName, "")
		inst, _ := win.QueryServiceState()
		if inst {
			if win.IsAdmin() {
				_ = uninstallSystemServiceAndAutostart()
			} else {
				_ = runElevatedSelf(hwnd, "--uninstall-service")
				for i := 0; i < 30; i++ {
					if inst2, _ := win.QueryServiceState(); !inst2 {
						break
					}
					time.Sleep(150 * time.Millisecond)
				}
			}
		}
		return nil
	}

	cfg.HostEnabled = true
	cfg.Save()

	if win.IsAdmin() {
		return installSystemServiceAndAutostart(cfg)
	}

	// Request one-time UAC elevation to install the LocalSystem boot service.
	if err := runElevatedSelf(hwnd, "--install-service"); err == nil {
		for i := 0; i < 40; i++ {
			if _, running := win.QueryServiceState(); running {
				return nil
			}
			time.Sleep(150 * time.Millisecond)
		}
		if inst, _ := win.QueryServiceState(); inst {
			return nil
		}
	}

	// Fallback if user cancelled UAC: stage into %APPDATA%\LanDesk\landesk.exe and set HKCU Run.
	src := exePath()
	dst := userInstalledExePath()
	if copyBinarySafe(src, dst) != nil {
		dst = src
	}
	return win.SetRunRegistry(false, runValueName, fmt.Sprintf(`"%s" --tray --host`, dst))
}

func ensureFirewallRule() {
	if !win.IsAdmin() {
		return
	}
	ensureFirewallFor(exePath())
}

func ensureFirewallFor(exe string) {
	if exe == "" || !win.IsAdmin() {
		return
	}
	if out, err := runHidden("netsh", "advfirewall", "firewall", "show", "rule", "name=WhiteDesk", "verbose"); err == nil &&
		strings.Contains(strings.ToLower(out), strings.ToLower(exe)) {
		return
	}
	for _, proto := range []string{"TCP", "UDP"} {
		out, err := runHidden("netsh", "advfirewall", "firewall", "add", "rule",
			"name=WhiteDesk", "dir=in", "action=allow", "enable=yes", "profile=any",
			"protocol="+proto, "program="+exe)
		if err != nil {
			log.Printf("firewall rule (%s): %v %s", exe, err, out)
		}
	}
}
