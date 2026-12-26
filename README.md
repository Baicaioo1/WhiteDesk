<div align="center">

<img src="assets/icon.png" alt="WhiteDesk" width="72" height="72" />

# WhiteDesk

零依赖、GPU 加速的跨平台局域网远程桌面与文件传输工具

<!-- AUTO:BADGES -->
<p>
  <a href="https://github.com/Baicaioo1/WhiteDesk/releases/latest"><img src="https://img.shields.io/github/v/release/Baicaioo1/WhiteDesk?style=flat-square&color=0A84FF&labelColor=18181B&label=release" alt="Release" /></a>
  <img src="https://img.shields.io/badge/platform-macOS%2012.3%2B%20%7C%20Windows%2010%2F11-27272A?style=flat-square&labelColor=18181B" alt="Platform" />
  <a href="https://github.com/Baicaioo1/WhiteDesk/actions/workflows/release.yml"><img src="https://img.shields.io/github/actions/workflow/status/Baicaioo1/WhiteDesk/release.yml?branch=main&style=flat-square&labelColor=18181B&label=CI" alt="CI" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-27272A?style=flat-square&labelColor=18181B" alt="MIT License" /></a>
</p>
<!-- /AUTO:BADGES -->

[下载](#download) · [特性](#features) · [更新日志](CHANGELOG.md) · [English](docs/README.en.md)

<br />

<img src="docs/assets/preview.png" width="860" alt="WhiteDesk 局域网远程桌面" />

</div>

<a id="download"></a>

## 下载

<!-- AUTO:DOWNLOADS -->
| 平台 | 安装包 | 版本与要求 |
| :--- | :--- | :--- |
| **macOS** | [DMG](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-macOS-Universal.dmg) (`7.6 MB`) · [ZIP](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-macOS-Universal.zip) (`6.8 MB`) | macOS 12.3+ · Apple Silicon / Intel |
| **Windows** | [Setup](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-Windows-x64-Setup.exe) (`4.4 MB`) · [Portable](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-Windows-x64-Portable.exe) (`7.6 MB`) | Windows 10/11 (x64) |

<sub>校验清单：[SHA256SUMS.txt](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/SHA256SUMS.txt) · 全部版本：[GitHub Releases](https://github.com/Baicaioo1/WhiteDesk/releases)</sub>
<!-- /AUTO:DOWNLOADS -->

<a id="features"></a>

## 特性

- **零依赖纯原生** — 基于 Go 与系统原生图形栈构建，零第三方 Go 依赖，单包仅 4–8 MB。
- **GPU 120 FPS 低延迟** — 调用 Windows DXGI / Media Foundation 与 macOS ScreenCaptureKit / VideoToolbox，支持 30/60/120 FPS 与防拖影净画。
- **纯局域网 TLS 1.3 直连** — 无需账号与云端中转，EKM 双向零明文鉴权，自动限流防爆破并过滤隐私剪贴板内容。
- **智能拖放与双向剪贴板** — 拖入远控窗口的文件直存光标下的桌面、资源管理器或访达目录，同步文本、图片与文件。
- **跨系统键位与自动避让** — 自动映射 `⌘ ↔ Ctrl`，`7890` 被占用时自动顺延端口并广播发现。
- **应用内更新与常驻守护** — 支持 `SHA256SUMS.txt` 校验更新、Windows SYSTEM 常驻服务与 macOS LaunchAgent。

<!-- AUTO:WHATS_NEW -->
<details>
<summary><strong>最新更新 · v1.2.9（2026-12-27）</strong></summary>

- **`LDSK2` P-256 SPAKE2 双向鉴权与 TLS 绑定**：升级零依赖 P-256 SPAKE2 握手并绑定 TLS `ekm`（服务端先证知口令，防离线词典与中继攻击），`Accept` 向后兼容旧版 `LDSK1` 并加固错误口令限流计数。
- **路径穿越、Windows SYSTEM 提权与资源炸弹防护**：文件传输拒绝 `..` 穿越、超限分片与不安全收件箱目录（屏蔽服务二进制目录及 `%SystemRoot%` / `Program Files`）；解码器限制总像素上限，macOS 剪贴板锁定并发并限制文本/PNG 大小。
- **音视频生命周期、竞态修复与测试**：补齐 `ScreenCaptureKit` / `VideoToolbox` `-shutdown` 销毁释放与 Cocoa 帧合并；修复 `host`/`viewer`/`win` 多处数据竞态，新增 9 包 `-race` 与 fuzz 测试及 `Makefile` 并行构建。

完整记录见 [CHANGELOG.md](CHANGELOG.md)。
</details>
<!-- /AUTO:WHATS_NEW -->

<details>
<summary><strong>快捷键与命令行</strong></summary>

- **全屏切换**：macOS `⌃ ⌘ F` · Windows `Ctrl + Alt + Enter`
- **常用参数**：
  ```sh
  WhiteDesk --host --tray                          # 启动即开启被控并驻留托盘 / 菜单栏
  WhiteDesk --connect 192.168.1.20 --password xxx  # 直接发起远程连接
  ```

</details>

<details>
<summary><strong>首次运行与常见问题</strong></summary>

- **macOS**：开源版采用本地 Ad-hoc 签名，首次打开若拦截请在「系统设置 → 隐私与安全性」点击「仍要打开」，并按引导开启 **屏幕录制** 与 **辅助功能**；升级覆盖后如旧开关失效，点弹窗「清理旧记录并重新授权」即可。
- **Windows**：SmartScreen 提示时点击「更多信息 → 仍要运行」，防火墙同时允许专用/公用网络；如需控制任务管理器、UAC 或开机待命，可在界面开启「SYSTEM 系统级最高权限」。
- **端口冲突**：默认 `7890` 被 Clash/Mihomo 占用时自动顺延至 `7892–7899` / `17890–17892`，无需手动修改。

</details>

<details>
<summary><strong>架构与源码构建</strong></summary>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/arch-zh-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/arch-zh-light.svg" />
    <img src="docs/assets/arch-zh-dark.svg" width="840" alt="WhiteDesk 架构图" />
  </picture>
</p>

```sh
# 检查与测试
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
go vet ./...
go test -race -count=1 ./...

# 编译双端安装包
sh ./build.sh

# macOS 本地上传 Release
./scripts/upload_macos_release.sh
```

</details>

<br />

<div align="center">

<sub>[WhitePin](https://github.com/Baicaioo1/WhitePin) · [WhiteSee](https://github.com/Baicaioo1/WhiteSee) · [WhiteDesk](https://github.com/Baicaioo1/WhiteDesk) · [WhitePaste](https://github.com/Baicaioo1/WhitePaste)</sub><br />
<sub>MIT License © 2026 Baicaioo1</sub>

</div>
