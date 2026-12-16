<div align="center">
  <img src="assets/icon.png" width="96" height="96" alt="WhiteDesk">
  <h1>WhiteDesk</h1>
  <p><strong>零依赖、全链路 GPU 硬件加速的跨平台局域网远程桌面与无缝文件传输工具（Windows + macOS）</strong></p>

  <p>
    <a href="https://github.com/Baicaioo1/WhiteDesk/releases/latest">
      <img src="https://img.shields.io/github/v/release/Baicaioo1/WhiteDesk?style=flat-square&label=Release" alt="Release">
    </a>
    <img src="https://img.shields.io/badge/Platform-Windows%20x64%20%7C%20macOS%20Universal-0A84FF?style=flat-square" alt="Platform">
    <img src="https://img.shields.io/badge/Go-1.24%2B%20(%E9%9B%B6%E7%AC%AC%E4%B8%89%E6%96%B9%E4%BE%9D%E8%B5%96)-00ADD8?style=flat-square" alt="Go">
    <a href="LICENSE">
      <img src="https://img.shields.io/badge/License-MIT-34C759?style=flat-square" alt="License">
    </a>
  </p>
</div>

---

**WhiteDesk** 是一款专为局域网高速协作打造的轻量级远程桌面工具。代码库**零第三方 Go 依赖**，分别调用 Windows 原生 Win32 / DXGI / D3D11 / Media Foundation 与 macOS 原生 Cocoa / ScreenCaptureKit / VideoToolbox / IOSurface 接口，实现毫秒级低延迟画面串流、无拖影清晰文字与双端高度统一的现代卡片式 UI。

## 安装包下载

前往 [**Releases 最新版本页**](https://github.com/Baicaioo1/WhiteDesk/releases/latest) 获取官方预编译安装包（均由 GitHub Actions 自动构建并附带 `SHA256SUMS.txt` 校验）：

| 平台 | 安装包类型 | 下载文件 | 说明 |
|---|---|---|---|
| **Windows 10/11 (x64)** | 安装向导版 | `WhiteDesk-Windows-x64-Setup.exe` | 标准安装器，自动创建开始菜单与桌面快捷方式，支持一键升级 |
| **Windows 10/11 (x64)** | 单文件便携版 | `WhiteDesk-Windows-x64-Portable.exe` | 约 6.5 MB 免安装单文件，任意目录双击直接运行 |
| **macOS 12.3+ (Apple Silicon & Intel)** | 标准安装镜像 | `WhiteDesk-macOS-Universal.dmg` | 打开后将 `WhiteDesk.app` 拖入 `Applications` 即可完成安装 |
| **macOS 12.3+ (Apple Silicon & Intel)** | 便携压缩包 | `WhiteDesk-macOS-Universal.zip` | 解压即用的 Universal (`arm64` + `x86_64`) 应用包 |

---

## 核心特性

### 1. GPU 硬件串流与防拖影净画管线
- **全链路硬件编解码**：
  - **Windows**：`DXGI Desktop Duplication` VSync 采集 → D3D11 着色器精准色彩转换（HDR SDR 白电平自适应 + BT.709 / sRGB，不偏白过曝）→ **NVENC / QSV / AMF H.264 硬编码** → 控制端 **DXVA 硬解 + D3D11 Flip-Model** 上屏。
  - **macOS**：`ScreenCaptureKit` 零拷贝采集 → **VideoToolbox 硬件 H.264 编码/解码** → `IOSurface` 直接绑定 `CALayer` 显示（持引用计数保护防画面撕裂/闪帧）。
- **防拖影机制**：2 帧紧凑在途流控、紧密 `MaxQP` 限制，并在窗口拖动或快速滚动结束收尾帧自动补发净画关键帧，快速擦除 `P_Skip` 残留。
- **按需切换画质与帧率**：支持 **自动 / 流畅 / 均衡 / 超清 / 像素无损（静态设计模式）**，以及 **30 / 60 / 120 FPS** 实时调节。

### 2. 双端 1:1 统一界面与设备管理
- **多设备列表与自动去重**：基于持久化 `DeviceID` + 局域网广播（UDP `7891`），自动过滤本机自身广播并合并多网卡 / DHCP 改 IP 后的同台电脑，保证 1 台远端电脑只显示 1 行。
- **清晰在线状态**：在线设备左侧显示绿色圆点并高亮置顶；离线或已断开的记忆设备置灰并标记“离线 / 离线·已存”。
- **多台密码记忆与自定义命名**：为不同电脑分别记忆访问密码；支持点击顶部胶囊自定义 **本机名称**，支持为被控电脑设置 **自定义备注名**（同时显示在列表与远控窗口标题栏）。
- **右键设备管理菜单**：右键任意设备可执行 **连接远程桌面**、**断开当前远控**、**修改设备备注名…**、**远程重启该电脑…**（带密码鉴权与二次确认）、**远程关机该电脑…**、**忘记已保存的密码**、**移除离线记录**。
- **控制端身份可见 & 退出即关窗提示**：被控电脑状态栏与卡片实时显示 **`正被 <设备名> 控制`**；被控端退出远控服务时，控制端不再卡在最后一帧，立即关闭窗口、列表置灰并弹出 **`设备「XXX」已退出远程`** 提示。

### 3. 无缝剪贴板与智能文件传输
- **全格式剪贴板双向同步**：支持 **文本**、**截图图片**（Windows DIB 与 macOS PNG 自动无损互转）以及 **文件复制粘贴**（一端 `Ctrl+C` / `⌘C`，另一端直接 `Ctrl+V` / `⌘V`）。大文件（默认 > 2 GB，可调）传输前先弹窗确认。
- **拖拽智能识别落点**：将文件/文件夹直接拖入远控窗口松手，自动识别被控端光标下方窗口：
  - 落在 **桌面**：直接保存到对方桌面；
  - 落在打开的 **Windows 资源管理器（含 Win11 多标签页）** 或 **macOS 访达 (Finder) 窗口**：直接存入该目录；
  - 落在其他窗口：自动保存到默认接收目录（默认 `下载/WhiteDesk`），**完全不覆盖对方剪贴板**。

### 4. 跨平台交互、后台常驻与端到端安全
- **跨系统快捷键自适应**：Mac 控 Windows 时默认将 `⌘` 映射为 `Ctrl`（`⌘C`/`⌘V` 即对应 Windows 复制粘贴）；Windows 控 Mac 时默认将 `Ctrl` 映射为 `⌘ Command`；均可直接在控制菜单按需切换。
- **零延迟本地光标**：光标移动先由本地硬件同步对应形状（箭头、文本 I 型、手型、缩放、十字），配合鼠标高频移动合并，消除指针粘滞感。
- **后台常驻与开机自启**：关闭主窗口默认最小化到 Windows 系统托盘 / macOS 顶部菜单栏。Windows 支持安装 **SYSTEM 系统级守护服务**（支持锁屏、UAC 安全桌面、系统重启后自动恢复可连）；macOS 支持注册 `LaunchAgent` 登录后自动驻留菜单栏，同时自动阻止空闲息屏。
- **应用内一键直连更新**：双端设置栏与系统托盘/菜单栏均提供 **「检查更新」**、**「启动时自动检查更新」** 与 **「不提示更新」** 开关；发现新版时直接弹窗展示本次更新内容，点击 **「立即更新」** 即可在应用内完成带进度条下载、`SHA256SUMS` 校验、替换并自动重启（macOS 支持 `codesign` 校验与管理员授权覆盖 `/Applications`，Windows 支持便携单文件原地热替换与安装版静默升级）。
- **端口冲突自动避让**：若本机默认 `7890` 端口已被代理软件（如 Clash / Mihomo 等）占用，服务端自动无感顺延切换至空闲备用端口（`7892–7899`、`17890–17892`），并通过界面与局域网广播同步。
- **传输加密**：全通道使用 **TLS 1.3** 传输，共享密码通过导出密钥材料（TLS EKM）绑定的 **PBKDF2-SHA256 + HMAC** 双向零明文鉴权，防止中间人攻击与密码嗅探。

---

## 快速上手

### Windows 端使用说明
1. 下载运行 `WhiteDesk-Windows-x64-Setup.exe` 安装（或直接运行便携版 `WhiteDesk-Windows-x64-Portable.exe`）。
2. **首次防火墙弹窗**请同时勾选「专用网络」和「公用网络」并允许访问。
3. **作为被控电脑**：点击主界面开关启用服务，记下 IP 地址与随机/自定义密码。如需操作任务管理器、安装器或锁屏后自动可连，点击 **「开启 SYSTEM 系统级常驻服务」** 并授权 UAC 一次即可。
4. **作为控制电脑**：在同一局域网内的设备列表中双击在线设备，或输入对方 IP 与密码点击连接。

### macOS 端使用说明
1. 下载打开 `WhiteDesk-macOS-Universal.dmg`，将 `WhiteDesk.app` 拖入 `Applications`（应用程序）文件夹。
2. **首次打开未公证应用**：如 macOS 拦截提示"无法打开 / 无法验证开发者"，先点击「取消 / 完成」，然后打开 **系统设置 → 隐私与安全性**，拉到底部点击 **「仍要打开」**（或终端执行 `xattr -cr /Applications/WhiteDesk.app`）。
3. **作为被控 Mac**：开启主开关后，按界面提示按钮依次授予：
   - **屏幕录制权限**（用于采集 Mac 桌面画面）
   - **辅助功能权限**（用于接收远程键鼠操作）
   > **关于替换新版 `WhiteDesk.app` 后仍提示无权限的说明**：未签名/Ad-hoc 签名的开源应用每次更新二进制签名哈希都会变化，系统设置里虽然仍显示旧版开关为开启状态，但 macOS 隐私库不会自动信任新包。WhiteDesk 现已自动识别版本替换，只需点击提示中的 **「清理旧记录并重新授权」**（或在系统设置用 `−` 删除旧项重新勾选后点 **「我已开启，立即重启」**）即可；如本地自行编译且希望跨版本保留权限，可通过 `CODESIGN_IDENTITY="你的证书名称" sh ./build.sh` 使用固定签名证书。

---

## 操作与快捷键

- **全屏切换**：Windows 控制端按 `Ctrl + Alt + Enter`；macOS 控制端按 `Control + Command + F`（或 `Control + Option + Return`）。
- **设备右键菜单**：在主界面设备列表行右键（Mac 触控板支持双指点击或 `Control + 左键`）。
- **控制菜单**：Windows 在远控窗口左上角系统图标菜单，macOS 在顶部菜单栏 **「远程控制」** 中调节画质、帧率、切换远端显示器、切换 `⌘ ↔ Ctrl` 映射、释放卡住的修饰键、打开接收文件夹。
- **命令行参数**：
  ```sh
  WhiteDesk --host --tray                       # 启动即开启被控服务并最小化到状态栏
  WhiteDesk --connect 192.168.1.20 --password xxx # 直接发起远程连接
  ```

---

## 技术架构与源码结构

核心网络、图形、编解码与系统交互均直接调用操作系统底层 API，Go 代码模块清晰且无外部依赖：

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
│   ├── config/      # 共享配置、持久化 DeviceID、多设备密码记忆与备注名
│   ├── updater/     # GitHub Releases 版本检测、SemVer 比较与更新日志格式化
│   ├── platform/    # 跨平台屏幕采集、H.264 Sink、输入与剪贴板抽象接口
│   ├── win/         # Windows 底层：DXGI、D3D11 HLSL/VideoProcessor、Media Foundation H.264、SYSTEM 服务、Win32/Tray
│   ├── ui/          # Windows 界面与双端共享的 SwiftUI 风格纯矢量 Canvas 渲染与设备去重引擎
│   ├── mac/         # macOS 底层：ScreenCaptureKit、VideoToolbox、CGEvent、NSPasteboard、Finder 落点识别、LaunchAgent
│   └── uimac/       # macOS 原生 Cocoa / QuartzCore 界面与基于 IOSurface 的零拷贝渲染视图
├── assets/          # 统一高分屏图标（AppIcon.icns / app.ico / icon.png）
├── scripts/         # 图标生成脚本（gen_icon.py）与 Windows 安装包脚本（whitedesk.iss）
├── build.sh         # 一键编译 Windows 单文件 + macOS Universal (.app / .dmg / .zip)
└── .github/workflows/release.yml   # GitHub Actions 自动化测试与双端安装包发布流
```

---

## 本地编译与测试

环境要求：**Go 1.24+**、**Python 3**（生成图标）；编译 macOS Universal 包需 macOS + Xcode Command Line Tools；打包 Windows `.exe` 支持在 macOS / Linux / Windows 上直接交叉编译。

```sh
# 1. 静态检查（同时覆盖 Windows 交叉编译与本机平台）
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
go vet ./...

# 2. 运行全套竞态与端到端测试（使用内存模拟屏幕/输入/剪贴板）
go test -race -count=1 ./...

# 3. 编译产物到 dist/
sh ./build.sh
```

---

## 常见问题（FAQ）

1. **提示端口 `7890` 被占用 / 与代理软件冲突怎么办？**
   - 无需手动修改配置。如果本机运行了 Clash / Mihomo 等占用 `7890` 端口的工具，WhiteDesk 会自动顺延监听 `7892`（或后续可用端口），并在主界面直接展示实际地址（如 `192.168.1.20:7892`），设备列表也会自动识别该端口。
2. **Windows 被控时如何操作管理员窗口、UAC 弹窗和系统重启后继续控制？**
   - 请在主界面启用 **「开启 SYSTEM 系统级常驻服务」** 并允许 UAC 授权。开启后后台代理运行在 `NT AUTHORITY\SYSTEM`，开机未登录即可亮屏待命，并支持系统更新重启后自动恢复连接。
3. **macOS 开启了 FileVault 全盘加密，冷开机未输磁盘密码前能被控吗？**
   - 不能。FileVault 会在输入首次登录密码解密系统卷前阻止任何第三方应用加载；完成首次登录解锁系统后，WhiteDesk 会随 `LaunchAgent` 自动在后台菜单栏常驻可用。
4. **拖拽文件到被控 Mac 的访达窗口时出现授权提示？**
   - 首次向被控 Mac 的访达（Finder）窗口内拖放文件时，macOS 会弹出一次“WhiteDesk 想要控制 Finder”隐私授权提示，点击「允许」即可直存该访达窗口目录；若暂不授权，文件仍会安全保存至默认接收目录（`~/Downloads/WhiteDesk`）。

---

## 开源协议

本项目基于 [MIT License](LICENSE) 开源。
