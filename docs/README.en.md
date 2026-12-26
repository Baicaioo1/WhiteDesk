<div align="center">

<img src="../assets/icon.png" alt="WhiteDesk" width="72" height="72" />

# WhiteDesk

Zero-dependency, GPU-accelerated LAN remote desktop &amp; file transfer

<!-- AUTO:BADGES -->
<p>
  <a href="https://github.com/Baicaioo1/WhiteDesk/releases/latest"><img src="https://img.shields.io/github/v/release/Baicaioo1/WhiteDesk?style=flat-square&color=0A84FF&labelColor=18181B&label=release" alt="Release" /></a>
  <img src="https://img.shields.io/badge/platform-macOS%2012.3%2B%20%7C%20Windows%2010%2F11-27272A?style=flat-square&labelColor=18181B" alt="Platform" />
  <a href="https://github.com/Baicaioo1/WhiteDesk/actions/workflows/release.yml"><img src="https://img.shields.io/github/actions/workflow/status/Baicaioo1/WhiteDesk/release.yml?branch=main&style=flat-square&labelColor=18181B&label=CI" alt="CI" /></a>
  <a href="../LICENSE"><img src="https://img.shields.io/badge/license-MIT-27272A?style=flat-square&labelColor=18181B" alt="MIT License" /></a>
</p>
<!-- /AUTO:BADGES -->

[Download](#download) · [Features](#features) · [Changelog](../CHANGELOG.md) · [简体中文](../README.md)

<br />

<img src="assets/preview.png" width="860" alt="WhiteDesk LAN remote desktop" />

</div>

<a id="download"></a>

## Download

<!-- AUTO:DOWNLOADS -->
| Platform | Packages | Requirements |
| :--- | :--- | :--- |
| **macOS** | [DMG](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-macOS-Universal.dmg) (`7.6 MB`) · [ZIP](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-macOS-Universal.zip) (`6.8 MB`) | macOS 12.3+ · Apple Silicon / Intel |
| **Windows** | [Setup](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-Windows-x64-Setup.exe) (`4.4 MB`) · [Portable](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-Windows-x64-Portable.exe) (`7.6 MB`) | Windows 10/11 (x64) |

<sub>Checksums: [SHA256SUMS.txt](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/SHA256SUMS.txt) · All versions: [GitHub Releases](https://github.com/Baicaioo1/WhiteDesk/releases)</sub>
<!-- /AUTO:DOWNLOADS -->

<a id="features"></a>

## Features

- **Zero Go dependencies** — Built directly on native OS APIs with 4–8 MB standalone installers.
- **Hardware 120 FPS streaming** — Windows DXGI / Media Foundation and macOS ScreenCaptureKit / VideoToolbox with crisp 30/60/120 FPS pacing.
- **Direct LAN TLS 1.3** — No accounts or cloud relays; EKM-bound authentication, rate limiting, and sensitive clipboard filtering.
- **Smart file drop & clipboard** — Dropped files land directly inside the hovered Desktop, Explorer, or Finder folder alongside synced text, images, and files.
- **Cross-OS shortcuts & port fallback** — Automatic `⌘ ↔ Ctrl` mapping and automatic fallback when port `7890` is busy.
- **In-app updates & daemon mode** — Verified `SHA256SUMS.txt` updates, Windows SYSTEM service, and macOS LaunchAgent support.

<!-- AUTO:WHATS_NEW -->
<details>
<summary><strong>What's New · v1.2.9 (2026-12-27)</strong></summary>

- **`LDSK2` P-256 SPAKE2 auth bound to TLS `ekm`**: Zero-dependency server-proves-first handshake with legacy `LDSK1` compatibility and strict brute-force failure counting on disconnects.
- **Path traversal, Windows SYSTEM LPE & bomb protections**: Rejects traversal IDs, oversized chunks, and unsafe system inbox paths; enforces decoder pixel caps and macOS clipboard mutex/size limits.
- **Media lifecycle, race fixes & tests**: Added `ScreenCaptureKit`/`VideoToolbox` `-shutdown` cleanup, Cocoa frame coalescing, race fixes across host/viewer/win, fuzz + `-race` suites, and a parallel `Makefile` workflow.

Full history in [CHANGELOG.md](../CHANGELOG.md).
</details>
<!-- /AUTO:WHATS_NEW -->

<details>
<summary><strong>Shortcuts &amp; CLI</strong></summary>

- **Fullscreen**: macOS `⌃ ⌘ F` · Windows `Ctrl + Alt + Enter`
- **CLI flags**:
  ```sh
  WhiteDesk --host --tray                          # Start as host in tray / menu bar
  WhiteDesk --connect 192.168.1.20 --password xxx  # Connect directly
  ```

</details>

<details>
<summary><strong>First Launch &amp; FAQ</strong></summary>

- **macOS**: Ad-hoc signed open-source builds. Allow first launch in **System Settings → Privacy & Security → Open Anyway**, then grant **Screen Recording** and **Accessibility**. After replacing `.app`, click **Reset & Re-authorize** if old toggles reject the new binary.
- **Windows**: Click **More info → Run anyway** on SmartScreen and allow Private/Public networks. Enable the **SYSTEM service** in-app for UAC/Task Manager and reboot persistence.
- **Port conflict**: If `7890` is occupied by Clash/Mihomo, WhiteDesk shifts automatically to `7892–7899` / `17890–17892`.

</details>

<details>
<summary><strong>Architecture &amp; Build</strong></summary>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/arch-en-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="assets/arch-en-light.svg" />
    <img src="assets/arch-en-dark.svg" width="840" alt="WhiteDesk architecture" />
  </picture>
</p>

```sh
# Vet & race tests
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
go vet ./...
go test -race -count=1 ./...

# Build installers
sh ./build.sh

# Upload macOS release locally
./scripts/upload_macos_release.sh
```

</details>

<br />

<div align="center">

<sub>[WhitePin](https://github.com/Baicaioo1/WhitePin) · [WhiteSee](https://github.com/Baicaioo1/WhiteSee) · [WhiteDesk](https://github.com/Baicaioo1/WhiteDesk) · [WhitePaste](https://github.com/Baicaioo1/WhitePaste)</sub><br />
<sub>MIT License © 2026 Baicaioo1</sub>

</div>
