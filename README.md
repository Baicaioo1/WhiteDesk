<div align="center">

<img src="assets/icon.png" width="88" height="88" alt="WhiteDesk Logo" />

# WhiteDesk

**零依赖、全链路 GPU 硬件加速的跨平台局域网远程桌面与无缝文件传输工具**

**简体中文（当前）** | [English](docs/README.en.md)

<!-- AUTO:BADGES -->
<p>
  <a href="https://github.com/Baicaioo1/WhiteDesk/releases/latest"><img src="https://img.shields.io/github/v/release/Baicaioo1/WhiteDesk?style=flat-square&color=0A84FF&labelColor=0F172A&label=Release" alt="Release" /></a>
  <img src="https://img.shields.io/badge/Platform-Windows%20x64%20%7C%20macOS%20Universal-34C759?style=flat-square&labelColor=0F172A" alt="Platform" />
  <img src="https://img.shields.io/badge/Go-1.24%2B-00ADD8?style=flat-square&labelColor=0F172A&logo=go&logoColor=white" alt="Go 1.24+" />
  <img src="https://img.shields.io/badge/Go%20Deps-0-38BDF8?style=flat-square&labelColor=0F172A" alt="Zero Go Dependencies" />
  <a href="https://github.com/Baicaioo1/WhiteDesk/actions/workflows/release.yml"><img src="https://img.shields.io/github/actions/workflow/status/Baicaioo1/WhiteDesk/release.yml?branch=main&style=flat-square&labelColor=0F172A&label=CI" alt="CI" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-64748B?style=flat-square&labelColor=0F172A" alt="MIT License" /></a>
</p>
<!-- /AUTO:BADGES -->

[下载安装](#安装包下载) · [核心特性](#核心特性一览) · [横向对比](#横向对比) · [技术架构](#技术架构与原生栈) · [快速上手](#详细文档与常见问题) · [更新日志](CHANGELOG.md)

<br />

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/hero-zh-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/hero-zh-light.svg" />
  <img src="docs/assets/hero-zh-dark.svg" width="960" alt="WhiteDesk 主界面与受控桌面演示：零云中转、TLS 1.3、GPU H.264 120 FPS 与智能文件拖放" />
</picture>

</div>

<br />

> 局域网控另一台电脑，不该被迫安装几十上百 MB 的 Electron 客户端，也不该把画面绕道第三方云端中转。**WhiteDesk** 直接调用 Windows 原生 `Win32 / DXGI / D3D11 / Media Foundation` 与 macOS 原生 `Cocoa / ScreenCaptureKit / VideoToolbox / IOSurface`，以零第三方 Go 依赖实现毫秒级低延迟、防拖影净画与双端高度统一的现代卡片体验。

<!-- AUTO:KPI -->
| Go 第三方依赖 | 硬件帧率 | 传输安全 | 原生安装包体积 |
| :---: | :---: | :---: | :---: |
| **`0`**<br><sub>100% 原生 OS API</sub> | **`120 FPS`**<br><sub>DXGI / SCK + 硬编硬解</sub> | **`TLS 1.3`**<br><sub>EKM 鉴权 · 零云中转</sub> | **`4.4 MB–7.6 MB`**<br><sub>Win x64 / Mac Universal</sub> |
<!-- /AUTO:KPI -->

<br />

<!-- AUTO:WHATS_NEW -->
## ✨ `v1.2.3` 最新更新（2026-12-19）

- **分块校验与断线自动断点续传（文件通道 v2）**：大文件按 `2 MB` 分块并附带 IEEE CRC32 校验与滑动 ACK 窗口，写入 `.wdpart` 临时文件后原子重命名（兼容 Windows 杀毒短暂锁定重试），局域网抖动或断开时自动从断点续传，不再丢失已传进度；同时完全兼容 `v1.2.2` 及更早版本。
- **传输吞吐与稳定性优化**：`ChanFile` 独立调优为 `2 MB` TCP 收发缓冲与 `256 KB` I/O 缓冲并增加滚动超时；大文件满速传输期间放宽视频心跳超时与重连窗口，避免误断开远控会话；真实错误（如磁盘空间不足、权限不足）即时回传不再被 `broken pipe` 掩盖。
- **修复 macOS 拖拽发送与多处细节**：修正 macOS Cocoa `performDragOperation:` 选择器拼写并补全 `draggingUpdated:`（此前拖放文件不会触发发送）；剪贴板文件扫描改为异步避免阻塞文本/图片同步；传输标题栏实时显示速率与重试状态；新增临时目录 `4 GB` 容量预算清理。

<sub>完整历史见 [CHANGELOG.md](CHANGELOG.md) · 安装包均在发布时自动同步本页</sub>
<!-- /AUTO:WHATS_NEW -->

---

## 安装包下载

<!-- AUTO:DOWNLOADS -->
| 平台 | 类型 | 直链下载 | 体积 | 说明 |
| :--- | :--- | :--- | :---: | :--- |
| **Windows 10/11 (x64)** | 安装向导版 | [`WhiteDesk-Windows-x64-Setup.exe`](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-Windows-x64-Setup.exe) | `4.4 MB` | 创建快捷方式，无写入权限目录静默升级 |
| **Windows 10/11 (x64)** | 单文件便携版 | [`WhiteDesk-Windows-x64-Portable.exe`](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-Windows-x64-Portable.exe) | `7.6 MB` | 免安装双击即用，支持应用内原地热替换 |
| **macOS 12.3+ (M 系列 & Intel)** | 标准镜像 | [`WhiteDesk-macOS-Universal.dmg`](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-macOS-Universal.dmg) | `7.3 MB` | 打开拖入 `Applications` 即可完成安装 |
| **macOS 12.3+ (M 系列 & Intel)** | 便携压缩包 | [`WhiteDesk-macOS-Universal.zip`](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-macOS-Universal.zip) | `6.5 MB` | 解压即用，亦为应用内直连更新默认包 |
| **校验清单** | SHA-256 | [`SHA256SUMS.txt`](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/SHA256SUMS.txt) | — | 应用内更新自动核验文件完整性 |
<!-- /AUTO:DOWNLOADS -->

> [!NOTE]
> **开源版首次运行提示**
> - **Windows SmartScreen**：本开源版未使用商业 EV 证书签名；如弹出「Windows 已保护你的电脑」，点击 **更多信息 → 仍要运行**。首次防火墙提示请同时勾选「专用网络」和「公用网络」。
> - **macOS Gatekeeper**：本开源版使用本地 Ad-hoc 签名而非付费 Apple Developer 公证；如提示“无法验证开发者”，请在 **系统设置 → 隐私与安全性** 底部点击 **仍要打开**（或执行 `xattr -cr /Applications/WhiteDesk.app`）。
> - **macOS 替换新版后的权限激活**：覆盖安装新版 `WhiteDesk.app` 后，因 Ad-hoc 签名哈希变化，旧开关虽仍显示开启但需重新激活——打开新版后按弹窗点击 **「清理旧记录并重新授权」** 或 **「我已开启，立即重启」** 即可（本地编译可设置 `CODESIGN_IDENTITY="证书名" sh ./build.sh` 保持跨版本签名一致）。

> [!TIP]
> 从 **`v1.2.2`** 起，点击更新弹窗中的 **「立即更新」** 即可在应用内完成带进度条下载、`SHA256SUMS.txt` 校验、替换与自动重启，无需手动跳转浏览器。

---

## 核心特性一览

<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/features-zh-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/features-zh-light.svg" />
  <img src="docs/assets/features-zh-dark.svg" width="960" alt="WhiteDesk 四大核心能力图解：防拖影与精准色彩、智能文件拖放与剪贴板互通、多设备管理、应用内更新与端口自动避让" />
</picture>
</div>

<br />

- **防拖影净画与精准色彩**：2 帧紧凑在途流控 + 紧密 `MaxQP` + 拖拽收尾自动补发净画 IDR 帧；Windows D3D11 SDR 白电平自适应与 macOS `ScreenCaptureKit / VideoToolbox` 端到端 sRGB / BT.709 (`1-13-1`) 对齐，支持 **自动 / 流畅 / 均衡 / 超清 / 64×64 像素无损** 与 **30 / 60 / 120 FPS** 实时切换。
- **双端统一界面与完整设备管理**：基于 `DeviceID` 的局域网自动去重（1 台电脑只显示 1 行），在线绿点置顶 / 离线置灰，多台设备独立记忆密码、自定义本机名与备注名；右键菜单支持连接、断开、改备注、远程重启/关机、忘记密码与移除离线记录；被控端退出时控制端立即关窗并提示，不再卡死末帧。
- **无缝剪贴板与智能落点拖放**：双向同步文本、截图（Windows DIB ↔ macOS PNG 无损互转）及文件复制粘贴；拖入远控窗口的文件自动识别光标下方的 **桌面**、**资源管理器（含 Win11 多标签页）** 或 **访达（Finder）窗口** 并直存对应目录，其余情况存入默认接收文件夹，**不覆盖剪贴板**。
- **跨系统键位、常驻守护与应用内更新**：Mac 控 Windows 自动映射 `⌘ → Ctrl`，Windows 控 Mac 自动映射 `Ctrl → ⌘`；Windows 可开启 **SYSTEM 系统级常驻服务**（支持锁屏、UAC、重启更新后不断连），macOS 支持 `LaunchAgent` 驻留与防息屏；`7890` 被 Clash/Mihomo 占用时自动顺延至 `7892–7899` / `17890–17892`；全链路 `TLS 1.3` + EKM 绑定 `PBKDF2-SHA256 + HMAC` 双向零明文鉴权。

---

## 横向对比

<sub>仅对比可客观核实的架构与公开特性，不虚构跑分。</sub>

| 能力 | **WhiteDesk** | TeamViewer / AnyDesk | RustDesk | Parsec | Moonlight + Sunshine |
| :--- | :---: | :---: | :---: | :---: | :---: |
| **无需账号 / 无供应商云端** | **是**（纯局域网直连） | 否（依赖云端/弹窗） | 需自建中继或官方服务器 | 否（需账号） | **是**（LAN / VPN） |
| **第三方 Go 依赖 / 包体积** | **`0` 依赖 / 4–8 MB** | ~100–200 MB+ | ~20–40 MB | ~25–70 MB | ~40–100+ MB |
| **原生 GPU 120 FPS 硬编硬解** | **是**（Win + Mac） | 偏办公帧率 | 部分支持 | **是** | **是** |
| **拖放文件直存对方打开的目录** | **是**（Desktop / Explorer / Finder） | 手动文件管理器 | 手动文件传输 | 否 | 否 |
| **应用内直连更新 + SHA-256 校验** | **是**（Win + Mac） | **是** | **是** | **是** | 手动 |
| **端口冲突自动避让（如 Clash :7890）** | **是**（自动顺延并广播） | — | 手动配置 | — | 手动配置 |
| **跨公网 / 移动端客户端** | 暂不支持（专注局域网桌面） | **是** | **是** | **是** | **是** |

---

## 技术架构与原生栈

<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/arch-zh-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/arch-zh-light.svg" />
  <img src="docs/assets/arch-zh-dark.svg" width="960" alt="WhiteDesk 零中转局域网加密架构图" />
</picture>

<br /><br />

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/stack-zh-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/stack-zh-light.svg" />
  <img src="docs/assets/stack-zh-dark.svg" width="960" alt="WhiteDesk Windows x64 与 macOS Universal 零框架原生技术栈对比" />
</picture>
</div>

---

## 详细文档与常见问题

<details>
<summary><strong>快速上手（Windows &amp; macOS 详细步骤）</strong></summary>

### Windows 端
1. 运行 `WhiteDesk-Windows-x64-Setup.exe` 安装（或直接双击 `WhiteDesk-Windows-x64-Portable.exe`）。
2. 首次防火墙弹窗请同时勾选「专用网络」和「公用网络」并允许。
3. **作为被控电脑**：打开主开关，记录 IP 地址与密码。如需远控任务管理器、UAC 弹窗或重启后自动可连，点击 **「开启 SYSTEM 系统级最高权限」** 并授权 UAC 一次即可。
4. **作为控制电脑**：双击局域网列表中的在线设备，或手动输入对方 IP 与密码点击连接。

### macOS 端
1. 打开 `WhiteDesk-macOS-Universal.dmg`，将 `WhiteDesk.app` 拖入 `Applications`（应用程序）。
2. 若首次提示“无法验证开发者”，前往 **系统设置 → 隐私与安全性** 底部点击 **仍要打开**。
3. **作为被控 Mac**：开启主开关后按提示依次授权 **屏幕录制** 与 **辅助功能** 权限。

</details>

<details>
<summary><strong>快捷键、右键菜单与命令行参数</strong></summary>

- **全屏切换**：Windows 控制端 `Ctrl + Alt + Enter`；macOS 控制端 `Control + Command + F`（或 `Control + Option + Return`）。
- **设备右键菜单**：在设备列表行右键（Mac 支持双指点击或 `Control + 左键`），可执行连接、断开、改备注名、远程重启/关机、忘记密码、移除离线记录。
- **控制菜单**：Windows 位于远控窗口左上角系统菜单；macOS 位于顶部菜单栏 **「远程控制」**（可调节画质/帧率、切换远端显示器、切换 `⌘ ↔ Ctrl`、释放修饰键、打开接收目录）。
- **命令行启动**：
  ```sh
  WhiteDesk --host --tray                          # 启动即开启被控并最小化到托盘 / 菜单栏
  WhiteDesk --connect 192.168.1.20 --password xxx  # 直接发起远程连接
  ```

</details>

<details>
<summary><strong>源码目录结构、本地编译与 README 自动同步</strong></summary>

```text
.
├── main.go / main_darwin.go / main_other.go   # 跨平台入口与主线程锁定
├── internal/
│   ├── proto/       # TLS 1.3 + EKM 绑定 PBKDF2-HMAC 鉴权、分帧协议与多通道调度
│   ├── host/        # 被控端引擎：音视频流控、输入调度、剪贴板监听、远程电源指令
│   ├── viewer/      # 控制端会话：快连与断线探测、高频指针合并、文件上下行
│   ├── codec/       # 像素无损 64×64 分块差分编码器/解码器
│   ├── transfer/    # 独立文件传输通道、目录流式收发与路径安全校验
│   ├── discovery/   # UDP 7891 局域网广播发现与多网卡 /24 优选
│   ├── config/      # 共享配置、持久化 DeviceID、版本号、多设备密码记忆与备注名
│   ├── updater/     # GitHub Releases 检测、SHA-256 校验、应用内原地替换与重启
│   ├── platform/    # 跨平台屏幕采集、H.264 Sink、输入与剪贴板抽象接口
│   ├── win/         # Windows 底层：DXGI、D3D11、MF H.264、SYSTEM 服务、Win32/Tray/Dialog
│   ├── ui/          # Windows 界面与双端共享的纯矢量 Canvas 渲染与设备去重
│   ├── mac/         # macOS 底层：ScreenCaptureKit、VideoToolbox、CGEvent、NSPasteboard、Finder 落点
│   └── uimac/       # macOS 原生 Cocoa / QuartzCore 界面与 IOSurface 零拷贝视图
├── assets/          # 统一高分屏图标（AppIcon.icns / app.ico / icon.png）
├── docs/            # 英文 README、发布体积元数据（release-meta.json）与暗/亮双主题 SVG
├── scripts/         # gen_icon.py / whitedesk.iss / sync_readme.py（README 自动同步生成器）
├── build.sh         # 一键编译 Windows 单文件 + macOS Universal (.app / .dmg / .zip)
└── .github/workflows/
    ├── release.yml      # 自动静态检查、竞态测试、双端打包与 Release 发布
    └── sync-readme.yml  # 每次发布或版本变更后自动重绘 SVG 并同步中英文 README
```

```sh
# 静态检查 & 竞态测试
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
go vet ./...
go test -race -count=1 ./...

# 编译双端产物到 dist/
sh ./build.sh

# 校验 / 同步 README 与 16 张暗/亮双主题 SVG（需 Python 3，零第三方包）
python3 scripts/sync_readme.py --check
python3 scripts/sync_readme.py --from-github
```

</details>

<details>
<summary><strong>常见问题（FAQ）</strong></summary>

1. **提示端口 `7890` 被占用（Clash / Mihomo 冲突）怎么办？**
   - 无需手动修改。WhiteDesk 会自动顺延至 `7892–7899` / `17890–17892` 中首个空闲端口，并在界面与局域网广播中实时同步实际端口。
2. **Windows 被控时如何控制任务管理器、UAC 弹窗及系统更新重启后继续连接？**
   - 请在主界面开启 **「开启 SYSTEM 系统级最高权限」** 并授权 UAC。后台代理运行在 `NT AUTHORITY\SYSTEM`，开机未登录即可待命。
3. **macOS 开启 FileVault 全盘加密，重启未输密码前能被控吗？**
   - 不能。系统在首次解锁磁盘前会阻止任何第三方应用加载；登录后 `LaunchAgent` 会自动驻留顶部菜单栏待命。
4. **拖拽文件到被控 Mac 的访达（Finder）窗口时弹出权限询问？**
   - 首次直投访达窗口时 macOS 会提示“WhiteDesk 想要控制 Finder”，点击「允许」即可；暂不授权时文件仍会安全存入默认接收文件夹（`~/Downloads/WhiteDesk`）。

</details>

---

## 开源协议

本项目基于 [MIT License](LICENSE) 开源 · 图标比例已对齐 [WhiteSee](https://github.com/Baicaioo1/WhiteSee) 与 macOS Dock 标准。
