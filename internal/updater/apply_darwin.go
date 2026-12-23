//go:build darwin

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
	"time"
)

// PreparedUpdate represents a verified, unpacked macOS application update
// ready to replace the running bundle or executable cleanly.
type PreparedUpdate struct {
	stageDir        string
	newApp          string
	targetPath      string
	expectedVersion string
	isBundle        bool
	needsAdmin      bool
}

// Prepare downloads, SHA-256 verifies, unpacks, and signature-checks the latest
// macOS update without disrupting the running app.
func Prepare(ctx context.Context, info *ReleaseInfo, onProgress ProgressFunc) (*PreparedUpdate, error) {
	if info == nil || !SafeDownloadURL(info.DownloadURL) {
		return nil, fmt.Errorf("未找到可信的 macOS 安装包下载地址")
	}
	lowerName := strings.ToLower(info.AssetName)
	if !strings.HasSuffix(lowerName, ".zip") && !strings.HasSuffix(lowerName, ".dmg") {
		return nil, fmt.Errorf("当前 Release 未附带可自动安装的 macOS 安装包")
	}

	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	targetPath, isBundle := enclosingAppBundle(exe)
	if !isBundle {
		targetPath = exe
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

	if info.ChecksumsURL == "" || info.AssetName == "" {
		return nil, fmt.Errorf("未找到官方 SHA256SUMS.txt 校验清单，已中止自动更新")
	}
	reportProgress(onProgress, "正在获取更新校验信息…", -1)
	expectedSHA, err := FetchExpectedSHA256(ctx, info.ChecksumsURL, info.AssetName)
	if err != nil || expectedSHA == "" {
		if err == nil {
			err = fmt.Errorf("校验清单未包含 %s", info.AssetName)
		}
		return nil, err
	}

	ext := ".zip"
	if strings.HasSuffix(lowerName, ".dmg") {
		ext = ".dmg"
	}
	archivePath := filepath.Join(stageDir, "WhiteDesk-update"+ext)

	err = DownloadFile(ctx, info.DownloadURL, archivePath, expectedSHA, func(dl, total int64) {
		if total > 0 {
			pct := 5 + int((dl*80)/total)
			if pct > 85 {
				pct = 85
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

	reportProgress(onProgress, "正在解压并校验新版应用…", 88)
	extractDir := filepath.Join(stageDir, "unpacked")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return nil, err
	}
	if ext == ".zip" {
		if out, err := exec.CommandContext(ctx, "/usr/bin/ditto", "-x", "-k", archivePath, extractDir).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("解压安装包失败: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	} else {
		if err := extractDMGApp(ctx, archivePath, extractDir); err != nil {
			return nil, err
		}
	}

	newApp, err := findAppBundle(extractDir)
	if err != nil {
		return nil, err
	}

	reportProgress(onProgress, "正在验证代码签名…", 95)
	if out, err := exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", newApp).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("新版应用签名校验失败: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	_ = exec.Command("/usr/bin/xattr", "-dr", "com.apple.quarantine", newApp).Run()

	keepStage = true
	return &PreparedUpdate{
		stageDir:        stageDir,
		newApp:          newApp,
		targetPath:      targetPath,
		expectedVersion: strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(info.Version), "v"), "V"),
		isBundle:        isBundle,
		needsAdmin:      !isDirWritable(filepath.Dir(targetPath)),
	}, nil
}

const lsregisterPath = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"

// relaunchShellCmd waits for the old PID to exit (escalating to TERM/KILL),
// refreshes LaunchServices for swapped bundles, and reopens without `open -n`.
func relaunchShellCmd(isBundle bool) string {
	wait := `i=0; while kill -0 "$1" 2>/dev/null && [ "$i" -lt 60 ]; do sleep 0.1; i=$((i+1)); done; ` +
		`if kill -0 "$1" 2>/dev/null; then kill -TERM "$1" 2>/dev/null || true; sleep 0.5; fi; ` +
		`if kill -0 "$1" 2>/dev/null; then kill -KILL "$1" 2>/dev/null || true; sleep 0.2; fi; `
	if isBundle {
		return wait + lsregisterPath + ` -f "$2" >/dev/null 2>&1 || true; sleep 0.2; open "$2" >/dev/null 2>&1 &`
	}
	return wait + `sleep 0.2; "$2" >/dev/null 2>&1 &`
}

func readBundleShortVersionFromDisk(appPath string) string {
	data, err := os.ReadFile(filepath.Join(appPath, "Contents", "Info.plist"))
	if err != nil {
		return ""
	}
	s := string(data)
	idx := strings.Index(s, "<key>CFBundleShortVersionString</key>")
	if idx < 0 {
		return ""
	}
	rest := s[idx+len("<key>CFBundleShortVersionString</key>"):]
	start := strings.Index(rest, "<string>")
	if start < 0 {
		return ""
	}
	rest = rest[start+len("<string>"):]
	end := strings.Index(rest, "</string>")
	if end < 0 {
		return ""
	}
	return strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rest[:end]), "v"), "V")
}

// ApplyAndRelaunch atomically swaps the installed .app (or binary) and schedules
// a clean PID-wait relaunch of the updated version.
func (u *PreparedUpdate) ApplyAndRelaunch(_ []string) error {
	if u == nil {
		return fmt.Errorf("更新包未就绪")
	}
	if u.isBundle {
		if u.needsAdmin {
			if err := applyBundleWithAdmin(u.newApp, u.targetPath, u.stageDir); err != nil {
				return err
			}
		} else {
			if err := swapDirAtomic(u.newApp, u.targetPath); err != nil {
				// macOS App Management may block direct writes despite POSIX write probe; escalate cleanly.
				if adminErr := applyBundleWithAdmin(u.newApp, u.targetPath, u.stageDir); adminErr != nil {
					return fmt.Errorf("直接替换失败 (%v)；%v", err, adminErr)
				}
			} else {
				now := time.Now()
				_ = os.Chtimes(u.targetPath, now, now)
				_ = os.RemoveAll(u.stageDir)
			}
		}
		if u.expectedVersion != "" {
			if diskVer := readBundleShortVersionFromDisk(u.targetPath); diskVer != "" && CompareVersions(diskVer, u.expectedVersion) != 0 {
				return fmt.Errorf("磁盘应用版本校验未通过（期望 v%s，实际 v%s），已保留当前进程", u.expectedVersion, diskVer)
			}
		}
		return exec.Command("/bin/sh", "-c", relaunchShellCmd(true), "_", strconv.Itoa(os.Getpid()), u.targetPath).Start()
	}

	binSrc := filepath.Join(u.newApp, "Contents", "MacOS", "WhiteDesk")
	if err := swapFileAtomic(binSrc, u.targetPath); err != nil {
		return err
	}
	_ = os.RemoveAll(u.stageDir)
	return exec.Command("/bin/sh", "-c", relaunchShellCmd(false), "_", strconv.Itoa(os.Getpid()), u.targetPath).Start()
}

// Cleanup removes any temporary staging files left from a cancelled or failed update.
func (u *PreparedUpdate) Cleanup() {
	if u != nil && u.stageDir != "" {
		_ = os.RemoveAll(u.stageDir)
	}
}

func extractDMGApp(ctx context.Context, dmgPath, extractDir string) error {
	mntDir, err := os.MkdirTemp("", "whitedesk-dmg-*")
	if err != nil {
		return err
	}
	defer func() {
		_ = exec.Command("/usr/bin/hdiutil", "detach", "-force", "-quiet", mntDir).Run()
		_ = os.RemoveAll(mntDir)
	}()
	if out, err := exec.CommandContext(ctx, "/usr/bin/hdiutil", "attach", "-nobrowse", "-readonly", "-quiet", "-mountpoint", mntDir, dmgPath).CombinedOutput(); err != nil {
		return fmt.Errorf("挂载 DMG 失败: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	appSrc, err := findAppBundle(mntDir)
	if err != nil {
		return err
	}
	dst := filepath.Join(extractDir, filepath.Base(appSrc))
	if out, err := exec.CommandContext(ctx, "/usr/bin/ditto", appSrc, dst).CombinedOutput(); err != nil {
		return fmt.Errorf("复制应用包失败: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func findAppBundle(root string) (string, error) {
	direct := filepath.Join(root, "WhiteDesk.app")
	if st, err := os.Stat(filepath.Join(direct, "Contents", "MacOS", "WhiteDesk")); err == nil && !st.IsDir() {
		return direct, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".app") {
			cand := filepath.Join(root, e.Name())
			if st, err := os.Stat(filepath.Join(cand, "Contents", "MacOS", "WhiteDesk")); err == nil && !st.IsDir() {
				return cand, nil
			}
		}
	}
	return "", fmt.Errorf("安装包内未找到完整的 WhiteDesk.app")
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

func isDirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".whitedesk-wcheck-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func swapDirAtomic(newDir, targetDir string) error {
	return swapDirAtomicWithRename(newDir, targetDir, os.Rename)
}

func swapDirAtomicWithRename(newDir, targetDir string, renameFn func(oldpath, newpath string) error) error {
	parent := filepath.Dir(targetDir)
	pid := strconv.Itoa(os.Getpid())
	stagedNew := filepath.Join(parent, ".WhiteDesk.app.new."+pid)
	backup := filepath.Join(parent, ".WhiteDesk.app.old."+pid)
	_ = os.RemoveAll(stagedNew)
	_ = os.RemoveAll(backup)

	if err := renameFn(newDir, stagedNew); err != nil {
		if out, derr := exec.Command("/usr/bin/ditto", newDir, stagedNew).CombinedOutput(); derr != nil {
			return fmt.Errorf("准备新版应用目录失败: %w (%s)", derr, strings.TrimSpace(string(out)))
		}
	}

	_, statErr := os.Stat(targetDir)
	hadTarget := statErr == nil
	if hadTarget {
		if err := renameFn(targetDir, backup); err != nil {
			_ = os.RemoveAll(stagedNew)
			return err
		}
	}
	if err := renameFn(stagedNew, targetDir); err != nil {
		if hadTarget {
			_ = renameFn(backup, targetDir)
		}
		_ = os.RemoveAll(stagedNew)
		return err
	}
	if hadTarget {
		_ = os.RemoveAll(backup)
	}
	return nil
}

func swapFileAtomic(srcFile, targetFile string) error {
	parent := filepath.Dir(targetFile)
	pid := strconv.Itoa(os.Getpid())
	staged := filepath.Join(parent, ".WhiteDesk.bin.new."+pid)
	backup := filepath.Join(parent, ".WhiteDesk.bin.old."+pid)
	_ = os.Remove(staged)
	_ = os.Remove(backup)

	in, err := os.Open(srcFile)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(staged, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		_ = in.Close()
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = in.Close()
		_ = out.Close()
		_ = os.Remove(staged)
		return err
	}
	_ = in.Close()
	if err := out.Close(); err != nil {
		_ = os.Remove(staged)
		return err
	}

	if err := os.Rename(targetFile, backup); err != nil {
		_ = os.Remove(staged)
		return err
	}
	if err := os.Rename(staged, targetFile); err != nil {
		_ = os.Rename(backup, targetFile)
		_ = os.Remove(staged)
		return err
	}
	_ = os.Remove(backup)
	return nil
}

func applyBundleWithAdmin(newApp, targetApp, stageDir string) error {
	script := fmt.Sprintf(
		`set -e; target=%s; new=%s; stage=%s; bak="${target}.old.$$"; rm -rf "$bak"; `+
			`if [ -e "$target" ]; then mv "$target" "$bak"; fi; `+
			`if ! /usr/bin/ditto "$new" "$target"; then rm -rf "$target"; [ -e "$bak" ] && mv "$bak" "$target"; exit 1; fi; `+
			`rm -rf "$bak" "$stage"; touch "$target"`,
		shQuote(targetApp), shQuote(newApp), shQuote(stageDir),
	)
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(script)
	osa := fmt.Sprintf(`do shell script "%s" with administrator privileges`, escaped)
	out, err := exec.Command("/usr/bin/osascript", "-e", osa).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("管理员授权安装失败: %s", msg)
		}
		return fmt.Errorf("管理员授权安装失败: %w", err)
	}
	return nil
}

func shQuote(s string) string {
	return `'` + strings.ReplaceAll(s, `'`, `'\''`) + `'`
}

func reportProgress(cb ProgressFunc, stage string, pct int) {
	if cb != nil {
		cb(stage, pct)
	}
}
