//go:build windows

package updater

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

var (
	modShell32       = syscall.NewLazyDLL("shell32.dll")
	procShellExecute = modShell32.NewProc("ShellExecuteW")
)

// PreparedUpdate holds a verified Windows binary or setup installer staged
// locally before replacing the running WhiteDesk executable.
type PreparedUpdate struct {
	stageDir   string
	stagedPath string
	targetPath string
	isSetup    bool
}

// Prepare downloads and SHA-256 verifies the Windows update binary (using the
// standalone executable when the install folder is writable, or Setup.exe otherwise).
func Prepare(ctx context.Context, info *ReleaseInfo, onProgress ProgressFunc) (*PreparedUpdate, error) {
	if info == nil {
		return nil, fmt.Errorf("更新信息为空")
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}

	writable := isDirWritable(filepath.Dir(exe))
	dlURL := info.DownloadURL
	assetName := info.AssetName
	isSetup := false
	if !writable && SafeDownloadURL(info.SetupURL) {
		dlURL = info.SetupURL
		assetName = info.SetupAssetName
		isSetup = true
	} else if strings.HasSuffix(strings.ToLower(assetName), "setup.exe") {
		isSetup = true
	}
	if !SafeDownloadURL(dlURL) || !strings.HasSuffix(strings.ToLower(assetName), ".exe") {
		return nil, fmt.Errorf("当前 Release 未附带可信的 Windows 程序包")
	}

	stageDir, err := os.MkdirTemp("", "whitedesk-update-*")
	if err != nil {
		return nil, err
	}
	keepStage := false
	defer func() {
		if !keepStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	if info.ChecksumsURL == "" || assetName == "" {
		return nil, fmt.Errorf("未找到官方 SHA256SUMS.txt 校验清单，已中止自动更新")
	}
	reportProgress(onProgress, "正在获取更新校验信息…", -1)
	expectedSHA, err := FetchExpectedSHA256(ctx, info.ChecksumsURL, assetName)
	if err != nil || expectedSHA == "" {
		if err == nil {
			err = fmt.Errorf("校验清单未包含 %s", assetName)
		}
		return nil, err
	}

	stagedName := "WhiteDesk-update.exe"
	if isSetup {
		stagedName = "WhiteDesk-Setup.exe"
	}
	stagedPath := filepath.Join(stageDir, stagedName)

	err = DownloadFile(ctx, dlURL, stagedPath, expectedSHA, func(dl, total int64) {
		if total > 0 {
			pct := 5 + int((dl*85)/total)
			if pct > 90 {
				pct = 90
			}
			reportProgress(onProgress, fmt.Sprintf("正在下载 v%s (%s / %s)…", info.Version, formatMB(dl), formatMB(total)), pct)
		} else {
			reportProgress(onProgress, fmt.Sprintf("正在下载 v%s (%s)…", info.Version, formatMB(dl)), -1)
		}
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	reportProgress(onProgress, "正在校验可执行文件格式…", 95)
	if err := verifyPEExecutable(stagedPath); err != nil {
		return nil, err
	}

	keepStage = true
	return &PreparedUpdate{
		stageDir:   stageDir,
		stagedPath: stagedPath,
		targetPath: exe,
		isSetup:    isSetup,
	}, nil
}

// ApplyAndRelaunch swaps the running WhiteDesk.exe atomically (with rollback)
// and launches a hidden PID-wait script to restart into the new binary, or runs
// the silent Inno Setup installer when directory permissions require UAC.
func (u *PreparedUpdate) ApplyAndRelaunch(extraArgs []string) error {
	if u == nil {
		return fmt.Errorf("更新包未就绪")
	}
	if u.isSetup {
		return shellOpen(u.stagedPath, "/SILENT /CLOSEAPPLICATIONS /RESTARTAPPLICATIONS")
	}

	dir := filepath.Dir(u.targetPath)
	pid := strconv.Itoa(os.Getpid())
	stagedNew := u.targetPath + ".new." + pid
	backup := u.targetPath + ".old." + pid
	_ = os.Remove(stagedNew)
	_ = os.Remove(backup)

	if err := os.Rename(u.stagedPath, stagedNew); err != nil {
		if err := copyFile(u.stagedPath, stagedNew, 0o755); err != nil {
			return fmt.Errorf("写入新版程序失败: %w", err)
		}
	}

	if err := os.Rename(u.targetPath, backup); err != nil {
		_ = os.Remove(stagedNew)
		return fmt.Errorf("替换当前程序失败: %w", err)
	}
	if err := os.Rename(stagedNew, u.targetPath); err != nil {
		_ = os.Rename(backup, u.targetPath)
		_ = os.Remove(stagedNew)
		return fmt.Errorf("启用新版程序失败: %w", err)
	}

	argsStr := ""
	for _, a := range extraArgs {
		a = strings.TrimSpace(a)
		if a != "" {
			argsStr += ` "` + a + `"`
		}
	}
	batFile, err := os.CreateTemp("", "whitedesk-relaunch-*.cmd")
	if err != nil {
		// Fall back to direct spawn if batch creation fails.
		cmd := exec.Command(u.targetPath, extraArgs...)
		cmd.Dir = dir
		return cmd.Start()
	}
	batPath := batFile.Name()
	bat := fmt.Sprintf("@echo off\r\n"+
		"for /L %%%%i in (1,1,60) do (\r\n"+
		"  tasklist /FO CSV /NH /FI \"PID eq %s\" 2>nul | findstr /C:\",\\\"%s\\\",\" >nul || goto run\r\n"+
		"  ping -n 2 127.0.0.1 >nul\r\n"+
		")\r\n"+
		":run\r\n"+
		"start \"\" \"%s\"%s\r\n"+
		"ping -n 2 127.0.0.1 >nul\r\n"+
		"del /f /q \"%s\" >nul 2>&1\r\n"+
		"rmdir /s /q \"%s\" >nul 2>&1\r\n"+
		"del /f /q \"%%~f0\" >nul 2>&1\r\n",
		pid, pid, u.targetPath, argsStr, backup, u.stageDir,
	)
	if _, err := batFile.WriteString(bat); err != nil {
		_ = batFile.Close()
		_ = os.Remove(batPath)
		cmd := exec.Command(u.targetPath, extraArgs...)
		cmd.Dir = dir
		return cmd.Start()
	}
	_ = batFile.Close()

	cmd := exec.Command("cmd.exe", "/C", batPath)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return cmd.Start()
}

// Cleanup removes staged temporary update artifacts.
func (u *PreparedUpdate) Cleanup() {
	if u != nil && u.stageDir != "" {
		_ = os.RemoveAll(u.stageDir)
	}
}

func isDirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".whitedesk-wcheck-*")
	if err != nil {
		return false
	}
	nm := f.Name()
	_ = f.Close()
	_ = os.Remove(nm)
	return true
}

func verifyPEExecutable(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() < 512<<10 {
		return fmt.Errorf("安装包体积异常 (%d 字节)", st.Size())
	}
	var hdr [2]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return err
	}
	if hdr[0] != 'M' || hdr[1] != 'Z' {
		return fmt.Errorf("下载文件不是有效的 Windows 可执行文件")
	}
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

func shellOpen(file, args string) error {
	verbPtr, _ := syscall.UTF16PtrFromString("open")
	filePtr, _ := syscall.UTF16PtrFromString(file)
	var argsPtr *uint16
	if args != "" {
		argsPtr, _ = syscall.UTF16PtrFromString(args)
	}
	r, _, err := procShellExecute.Call(0, uintptr(unsafe.Pointer(verbPtr)), uintptr(unsafe.Pointer(filePtr)), uintptr(unsafe.Pointer(argsPtr)), 0, 1)
	if r <= 32 {
		return err
	}
	return nil
}

func reportProgress(cb ProgressFunc, stage string, pct int) {
	if cb != nil {
		cb(stage, pct)
	}
}
