# Changelog

WhiteDesk 的版本变更记录。每次发布新版时，`scripts/sync_readme.py` 会自动读取本文件顶部最新条目，同步更新中英文 README 的「最新更新 / What's New」卡片以及 GitHub Release 发布说明。

## [v1.2.7] - 2026-12-24

### 中文更新摘要
- **修复检查更新时 GitHub API 返回 403 限流导致无法更新的问题**：在共享代理/VPN/NAT IP 触发 `api.github.com` 匿名 60 次/小时限流（HTTP 403/429）或超时时，自动回退到无限流的 `github.com` 网页端接口（`/releases/latest`、`SHA256SUMS.txt` / `expanded_assets` 与 `releases.atom`），并按 `X-RateLimit-Reset` 冷却跳过重复限流请求。
- **双端更新超时放宽**：Windows 与 macOS 检查更新超时由 9 秒调整为 12 秒（API 单次最多 5 秒），为网页回退留出充足时间；同时补齐网页回退、展开资产解析、JSON 200 响应及 Atom HTML 说明解析单元测试。

### Highlights (EN)
- **Fix GitHub API 403 rate-limit failures during update checks**: When shared proxy/VPN/NAT IPs hit `api.github.com`'s unauthenticated 60 req/hr limit (HTTP 403/429) or timeout, the updater now falls back automatically to rate-limit-free `github.com` web endpoints (`/releases/latest`, `SHA256SUMS.txt` / `expanded_assets`, and `releases.atom`) and honors `X-RateLimit-Reset` cooldowns.
- **Improved timeout budget & test coverage**: Raised update-check timeout from 9s to 12s (capping the API attempt at 5s) on both Windows and macOS, with unit tests covering 403 rate-limit cooldown, `expanded_assets` fallback, HTTP 200 JSON responses, and Atom HTML release-note conversion.

---

## [v1.2.6] - 2026-12-24

### 中文更新摘要
- **修复 macOS 更新或重启后出现两个 WhiteDesk 的问题**：修复更新替换与权限重启时提前释放单实例文件锁（`whitedesk.lock`）、以及重启脚本使用 `open -n` 强制拉起新实例导致的双开与双 Dock 图标问题。
- **可靠退出与 LaunchServices 刷新**：重启前新增 2.5 秒兜底退出定时器，重启脚本等待旧进程退出（超时依次 `TERM`/`KILL`）并执行 `lsregister -f` 刷新 `.app` 缓存后改用 `open "$2"` 单实例拉起；移除 `onQuitClicked:` 重复调用 `goLauncherOnQuitApp()`。
- **构建产物防污染系统启动库**：`build.sh` 打包完成后自动注销 `dist/WhiteDesk.app` 在 LaunchServices 中的注册记录，避免开发目录构建包干扰正式安装的 `/Applications/WhiteDesk.app`。

### Highlights (EN)
- **Fix duplicate WhiteDesk instances after macOS update or relaunch**: Stopped releasing the single-instance lock (`whitedesk.lock`) before process exit and replaced `open -n` with plain `open` so relaunching after an in-app update or permission reset no longer spawns two processes or duplicate Dock icons.
- **Deterministic exit & LaunchServices refresh**: Added a 2.5s watchdog exit on relaunch, escalated PID wait (`TERM`/`KILL` fallback) plus `lsregister -f` cache refresh before reopening the swapped `.app`, and removed the duplicate `goLauncherOnQuitApp()` call in `onQuitClicked:`.
- **Clean build hygiene**: Unregisters `dist/WhiteDesk.app` via `lsregister -u` at the end of `build.sh` so local build artifacts do not pollute macOS LaunchServices.

---

## [v1.2.5] - 2026-12-21

### 中文更新摘要
- **紧急修复 Windows 控 Windows 连接空白画面与未响应**：修复 `v1.2.4` 中 `viewerWin.paint` 在持有 `WithFrame` 锁期间调用 `paintTopBar` -> `barSummary()` -> `Info()` 导致的同线程自死锁，首帧渲染前即彻底卡死的问题。
- **Windows 顶栏与高分屏细节完善**：`1:1` 预设改按物理像素精确计算（适配 `PER_MONITOR_AWARE_V2` 高分屏）；补全顶栏普通区域箭头光标与 `设置 ▾` 按钮手型光标；避免未变更窗口几何信息时重复写入 `config.json`；关闭窗口时释放顶栏字体 GDI 句柄；`AllMonitorWorkRects` 增加互斥锁保护。

### Highlights (EN)
- **Hotfix for Windows blank-screen hang on connect**: Fixed a self-deadlock introduced in `v1.2.4` where `viewerWin.paint` called `paintTopBar` -> `barSummary()` -> `Info()` while holding `WithFrame`'s `fbMu` mutex, freezing the Windows viewer UI thread before the first frame rendered.
- **Windows top-bar & High-DPI polish**: Use exact physical pixels (`scale=1.0`) for `1:1` presets under `PER_MONITOR_AWARE_V2`, show standard arrow cursor across the non-button top bar, skip redundant `config.json` writes when window bounds are unchanged, release top-bar GDI font handles on `WM_DESTROY`, and guard `AllMonitorWorkRects` with a `sync.Mutex`.

---

## [v1.2.4] - 2026-12-20

### 中文更新摘要
- **顶栏独立「设置 ▾」按钮（Windows + macOS）**：远控窗口顶栏右侧新增原生「设置 ▾」下拉按钮（不抢占键盘焦点），集中提供窗口大小预设、画质模式、帧率上限、远程显示器切换、按键映射与快捷工具。
- **窗口位置/大小记忆与预设**：自动记住主窗口位置及每台被控设备的远控窗口位置、尺寸与最大化状态（多屏断连自动回拉到可见区域，原子写入 `config.json`）；支持「记忆上次窗口 / 自适应屏幕 / 原始像素 1:1 / 1280×720 / 1440×900 / 1600×900 / 1920×1080 / 最大化 / 全屏」预设。
- **画质与帧率设置真实生效**：重新划分 4 档独立 H.264 码率/QP 档位（流畅 `8M` / 均衡 `22M` / 自动 `38M` / 超清 `60M`，并按分辨率与帧率动态缩放），切换画质时重启硬件编码器即时生效；双端补全严格帧率上限节流（`30 / 60 / 120 FPS`），不再出现“选项看着不同但实际画质/帧率没变化”。

### Highlights (EN)
- **Dedicated top-bar **Settings ▾** button (Windows + macOS)**: Added a non-focus-stealing native dropdown button on the right edge of every viewer window top bar with cascading menus for window size presets, quality modes, FPS caps, monitor switching, key mapping, and quick tools.
- **Window geometry memory & size presets**: Automatically persists the launcher position and per-peer viewer bounds/maximized state (with atomic `config.json` writes and multi-monitor off-screen clamping). Includes presets for Remember Last, Fit Screen, 1:1 Native, `1280×720`, `1440×900`, `1600×900`, `1920×1080`, Maximize, and Fullscreen.
- **Genuine quality & FPS enforcement**: Split H.264 profiles into 4 clearly distinct bitrate/QP tiers (Smooth `8M`, Balanced `22M`, Auto `38M`, Sharp `60M`, scaled by resolution and FPS), reopens the hardware encoder on every quality mode change, and enforces exact `30 / 60 / 120 FPS` pacing on both Windows and macOS.

---

## [v1.2.3] - 2026-12-19

### 中文更新摘要
- **分块校验与断线自动断点续传（文件通道 v2）**：大文件按 `2 MB` 分块并附带 IEEE CRC32 校验与滑动 ACK 窗口，写入 `.wdpart` 临时文件后原子重命名（兼容 Windows 杀毒短暂锁定重试），局域网抖动或断开时自动从断点续传，不再丢失已传进度；同时完全兼容 `v1.2.2` 及更早版本。
- **传输吞吐与稳定性优化**：`ChanFile` 独立调优为 `2 MB` TCP 收发缓冲与 `256 KB` I/O 缓冲并增加滚动超时；大文件满速传输期间放宽视频心跳超时与重连窗口，避免误断开远控会话；真实错误（如磁盘空间不足、权限不足）即时回传不再被 `broken pipe` 掩盖。
- **修复 macOS 拖拽发送与多处细节**：修正 macOS Cocoa `performDragOperation:` 选择器拼写并补全 `draggingUpdated:`（此前拖放文件不会触发发送）；剪贴板文件扫描改为异步避免阻塞文本/图片同步；传输标题栏实时显示速率与重试状态；新增临时目录 `4 GB` 容量预算清理。

### Highlights (EN)
- **Chunked CRC32 file transfers with auto-resume (protocol v2)**: Streams files in `2 MB` CRC32-verified chunks with a sliding ACK window into `.wdpart` staging files with atomic rename (including retry backoff for transient Windows AV locks). Transient LAN drops resume automatically from the exact byte offset without losing progress, while remaining backward-compatible with `v1.2.2` peers.
- **Throughput & session resilience**: Tuned `ChanFile` sockets to `2 MB` TCP buffers and `256 KB` bufio buffers with rolling I/O deadlines, widened video heartbeat/reconnect timeouts during active bulk transfers so LAN saturation no longer kills sessions, and surfaced remote permanent errors (e.g. disk full, permission denied) immediately instead of masking them as `broken pipe`.
- **macOS drag-and-drop fix & polish**: Fixed the Cocoa `performDragOperation:` selector typo and added `draggingUpdated:` so macOS drag-and-drop uploads fire properly; made host clipboard file scanning asynchronous, added live transfer speed & retry status in the viewer title bar, and added a `4 GB` clipboard temp-cache budget.

---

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
