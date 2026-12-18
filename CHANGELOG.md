# Changelog

WhiteDesk 的版本变更记录。每次发布新版时，`scripts/sync_readme.py` 会自动读取本文件顶部最新条目，同步更新中英文 README 的「最新更新 / What's New」卡片以及 GitHub Release 发布说明。

## [v1.2.2] - 2026-12-16

### 中文更新摘要
- **应用内一键直连更新（无需跳转浏览器）**：点击更新弹窗「立即更新」后直接打开原生下载进度窗口，流式核对 `SHA256SUMS.txt` 校验值并支持随时取消。
- **macOS 原地原子替换**：自动使用 `ditto` 解压、校验 `codesign` 签名并移除隔离属性，只读目录自动唤起管理员授权覆盖后无感重启。
- **Windows 原地热替换与静默升级**：目录可写时校验 PE 文件头与 SHA-256 后原地替换并自动重启（含 `--post-update` 同步升级 SYSTEM 守护服务）；只读目录自动拉起静默安装器。

### Highlights (EN)
- **Direct in-app self-update**: Clicking **Update Now** opens a native progress window with live byte/percent progress, cancellation, and streaming `SHA256SUMS.txt` verification — no browser redirect needed.
- **Atomic macOS bundle swap**: Unpacks via `ditto`, verifies `codesign --verify --deep --strict`, strips quarantine attributes, elevates via system prompt when `/Applications` is read-only, and relaunches cleanly.
- **Windows hot swap & silent installer**: Atomically replaces the standalone `.exe` when writable (restarting the SYSTEM daemon via `--post-update` when active) or runs the silent Inno Setup installer when elevated access is required.

---

## [v1.2.1] - 2026-12-16

### 中文更新摘要
- **统一双端应用图标比例**：外围透明留白由 `3.91%` 调整为 `8.30%`（主体占画布 `83.4%`–`83.59%`，圆角率 `22.37%`），对齐 WhiteSee 与 macOS Dock 原生大小。
- **等比缩放内部构图**：按 `tu = box / 236.0` 等比缩放双屏、阴影、底座与光标箭头，重新生成 `AppIcon.icns`、`app.ico`、`icon.png` 及 Windows 内嵌资源。

### Highlights (EN)
- **Standardized icon geometry**: Outer transparent margin updated from `3.91%` to `8.30%` (`83.4%`–`83.59%` visible tile, `22.37%` corner radius) to match WhiteSee and native macOS Dock icon sizing.
- **Proportional artwork scaling**: Rescaled the dual-screen silhouette, shadow, stand, and pointer inside the squircle and regenerated `.icns`, `.ico`, `.png`, and `.syso` assets.

---

## [v1.2.0] - 2026-12-16

### 中文更新摘要
- **macOS 替换升级权限自动恢复**：新增二进制 SHA-256 指纹检测，识别 Ad-hoc 签名包替换后“系统设置开关仍亮但实际拦截”的 TCC 失效问题，提供「清理旧记录并重新授权」与「我已开启，立即重启」。
- **内置检查更新与更新日志弹窗**：Windows / macOS 主界面与托盘 / 菜单栏均新增「检查更新」、「启动时自动检查更新」与「不提示更新」开关，展示完整更新说明。
- **构建与警告清理**：替换 macOS VideoToolbox 已弃用的 `CVBufferGetAttachment`；`build.sh` 支持 `CODESIGN_IDENTITY` 本地固定证书签名并编译注入版本号。

### Highlights (EN)
- **macOS upgrade permission recovery**: Detects executable fingerprint changes across ad-hoc `.app` replacements and offers 1-click TCC reset or clean relaunch when System Settings toggles appear enabled but stale.
- **In-app update checker & changelog dialog**: Added Check for Updates, Auto-check on startup, and Suppress update prompts controls across both main windows and system tray / menu bar menus.
- **Build & deprecation cleanup**: Replaced deprecated `CVBufferGetAttachment` calls, added `CODESIGN_IDENTITY` support in `build.sh`, and embedded `AppVersion` via `-ldflags`.

---

## [v1.1.1] - 2026-12-16

### 中文更新摘要
- **统一 macOS 端到端色彩映射**：在 `ScreenCaptureKit`（`32BGRA` + `kCGColorSpaceSRGB` + `SCCaptureDynamicRangeSDR`）与 `VideoToolbox`（显式 `1-13-1` VUI、缺失 VUI 补丁及 `IOSurface` sRGB ICC 标记）统一色彩空间，修复偏色与过曝。
- **色彩映射回归测试**：新增 `TestMacH264ColorMapping` 端到端彩条编码/解码误差校验。

### Highlights (EN)
- **End-to-end macOS color accuracy**: Unified `ScreenCaptureKit` and `VideoToolbox` on sRGB / BT.709 (`1-13-1`) with missing-VUI patching and `IOSurface` sRGB ICC tagging.
- **Color mapping regression test**: Added `TestMacH264ColorMapping` verifying encoded/decoded color bars stay within tolerance.

---

## [v1.1.0] - 2026-12-16

### 中文更新摘要
- **首个开源双端正式版**：发布 Windows x64（`Setup.exe` + `Portable.exe`）与 macOS Universal（`arm64` + `x86_64` `.dmg` / `.zip`），零第三方 Go 依赖。
- **全链路 GPU 硬件串流与防拖影管线**：Windows DXGI / D3D11 / Media Foundation 与 macOS ScreenCaptureKit / VideoToolbox / IOSurface，2 帧流控 + 收尾净画关键帧。
- **设备管理、无缝剪贴板与智能拖放**：多设备去重、在线绿点/离线置灰、多台密码记忆、备注名与右键远程电源控制、文本/图片/文件剪贴板互通、桌面与资源管理器/访达直投及 `7890` 端口冲突自动避让。

### Highlights (EN)
- **Initial public cross-platform release**: Shipped Windows x64 (`Setup.exe` + `Portable.exe`) and macOS Universal (`arm64` + `x86_64` `.dmg` / `.zip`) with zero third-party Go dependencies.
- **Hardware-accelerated low-latency streaming**: Native DXGI/D3D11/Media Foundation (Windows) and ScreenCaptureKit/VideoToolbox/IOSurface (macOS) pipelines with 2-frame inflight control and settle IDR anti-ghosting.
- **Device management, clipboard & smart drop**: Deduplicated LAN discovery, per-peer password memory, custom remarks, right-click remote power actions, text/image/file clipboard sync, Desktop/Explorer/Finder smart drops, and automatic port fallback when `:7890` is occupied.
