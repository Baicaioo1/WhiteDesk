<div align="center">

<img src="../assets/icon.png" width="88" height="88" alt="WhiteDesk Logo" />

# WhiteDesk

**Zero-dependency, GPU-accelerated cross-platform LAN remote desktop & smart file transfer**

[简体中文](../README.md) | **English (Current)**

<!-- AUTO:BADGES -->
<p>
  <a href="https://github.com/Baicaioo1/WhiteDesk/releases/latest"><img src="https://img.shields.io/github/v/release/Baicaioo1/WhiteDesk?style=flat-square&color=0A84FF&labelColor=0F172A&label=Release" alt="Release" /></a>
  <img src="https://img.shields.io/badge/Platform-Windows%20x64%20%7C%20macOS%20Universal-34C759?style=flat-square&labelColor=0F172A" alt="Platform" />
  <img src="https://img.shields.io/badge/Go-1.24%2B-00ADD8?style=flat-square&labelColor=0F172A&logo=go&logoColor=white" alt="Go 1.24+" />
  <img src="https://img.shields.io/badge/Go%20Deps-0-38BDF8?style=flat-square&labelColor=0F172A" alt="Zero Go Dependencies" />
  <a href="https://github.com/Baicaioo1/WhiteDesk/actions/workflows/release.yml"><img src="https://img.shields.io/github/actions/workflow/status/Baicaioo1/WhiteDesk/release.yml?branch=main&style=flat-square&labelColor=0F172A&label=CI" alt="CI" /></a>
  <a href="../LICENSE"><img src="https://img.shields.io/badge/License-MIT-64748B?style=flat-square&labelColor=0F172A" alt="MIT License" /></a>
</p>
<!-- /AUTO:BADGES -->

[Download](#downloads) · [Highlights](#feature-highlights) · [Compare](#how-it-compares) · [Architecture](#architecture--native-stack) · [Docs](#guides--faq) · [Changelog](../CHANGELOG.md)

<br />

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/hero-en-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="assets/hero-en-light.svg" />
  <img src="assets/hero-en-dark.svg" width="960" alt="WhiteDesk launcher and remote viewer preview: zero cloud relay, TLS 1.3, GPU H.264 120 FPS, and smart file drop" />
</picture>

</div>

<br />

> Controlling another machine on your LAN shouldn't require a 100 MB Electron app or cloud relay servers. **WhiteDesk** talks directly to Windows `Win32 / DXGI / D3D11 / Media Foundation` and macOS `Cocoa / ScreenCaptureKit / VideoToolbox / IOSurface` with zero external Go dependencies — delivering low-latency hardware video, crisp text, and consistent cross-platform UI.

<!-- AUTO:KPI -->
| External Go Deps | Hardware Stream | Transport Security | Native Installers |
| :---: | :---: | :---: | :---: |
| **`0`**<br><sub>100% Native OS APIs</sub> | **`120 FPS`**<br><sub>DXGI / SCK + HW H.264</sub> | **`TLS 1.3`**<br><sub>EKM Auth · Zero Relay</sub> | **`4.4 MB–7.6 MB`**<br><sub>Win x64 / Mac Universal</sub> |
<!-- /AUTO:KPI -->

<br />

<!-- AUTO:WHATS_NEW -->
## ✨ What's New in `v1.2.3` (2026-12-19)

- **Chunked CRC32 file transfers with auto-resume (protocol v2)**: Streams files in `2 MB` CRC32-verified chunks with a sliding ACK window into `.wdpart` staging files with atomic rename (including retry backoff for transient Windows AV locks). Transient LAN drops resume automatically from the exact byte offset without losing progress, while remaining backward-compatible with `v1.2.2` peers.
- **Throughput & session resilience**: Tuned `ChanFile` sockets to `2 MB` TCP buffers and `256 KB` bufio buffers with rolling I/O deadlines, widened video heartbeat/reconnect timeouts during active bulk transfers so LAN saturation no longer kills sessions, and surfaced remote permanent errors (e.g. disk full, permission denied) immediately instead of masking them as `broken pipe`.
- **macOS drag-and-drop fix & polish**: Fixed the Cocoa `performDragOperation:` selector typo and added `draggingUpdated:` so macOS drag-and-drop uploads fire properly; made host clipboard file scanning asynchronous, added live transfer speed & retry status in the viewer title bar, and added a `4 GB` clipboard temp-cache budget.

<sub>Full history in [CHANGELOG.md](../CHANGELOG.md) · Release versions and file sizes auto-sync on every publish</sub>
<!-- /AUTO:WHATS_NEW -->

---

## Downloads

<!-- AUTO:DOWNLOADS -->
| Platform | Package | Direct Download | Size | Notes |
| :--- | :--- | :--- | :---: | :--- |
| **Windows 10/11 (x64)** | Setup Installer | [`WhiteDesk-Windows-x64-Setup.exe`](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-Windows-x64-Setup.exe) | `4.4 MB` | Start menu & desktop shortcuts, silent upgrade fallback |
| **Windows 10/11 (x64)** | Portable Single `.exe` | [`WhiteDesk-Windows-x64-Portable.exe`](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-Windows-x64-Portable.exe) | `7.6 MB` | No install needed, supports in-place hot self-update |
| **macOS 12.3+ (Universal)** | Disk Image | [`WhiteDesk-macOS-Universal.dmg`](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-macOS-Universal.dmg) | `7.3 MB` | Drag `WhiteDesk.app` into `/Applications` |
| **macOS 12.3+ (Universal)** | Zip Archive | [`WhiteDesk-macOS-Universal.zip`](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/WhiteDesk-macOS-Universal.zip) | `6.5 MB` | Ready to run, default payload for in-app updates |
| **Checksums** | SHA-256 | [`SHA256SUMS.txt`](https://github.com/Baicaioo1/WhiteDesk/releases/latest/download/SHA256SUMS.txt) | — | Automatically verified by the in-app updater |
<!-- /AUTO:DOWNLOADS -->

> [!NOTE]
> **First-Launch OS Security Notes (Open-Source Builds)**
> - **Windows SmartScreen**: Without a commercial EV signing certificate, Windows may show *"Windows protected your PC"* — click **More info → Run anyway**, and allow both Private & Public networks in the firewall prompt.
> - **macOS Gatekeeper**: Unsigned/ad-hoc open-source bundles may trigger an unverified developer prompt — open **System Settings → Privacy & Security** and click **Open Anyway** (or run `xattr -cr /Applications/WhiteDesk.app`).
> - **macOS TCC permissions after replacing `.app`**: Ad-hoc signatures change `cdhash` on each build, so old toggles stay visually ON while TCC rejects the new binary. WhiteDesk detects this automatically and offers **Reset & Re-authorize** / **Relaunch Now** (local builders can keep a stable identity via `CODESIGN_IDENTITY="Your Cert" sh ./build.sh`).

> [!TIP]
> Starting from **`v1.2.2`**, clicking **Update Now** in the update dialog downloads, verifies `SHA256SUMS.txt`, replaces the running app, and relaunches directly inside WhiteDesk — no browser redirect required.

---

## Feature Highlights

<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/features-en-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="assets/features-en-light.svg" />
  <img src="assets/features-en-dark.svg" width="960" alt="WhiteDesk core capabilities: anti-ghosting sRGB pipeline, smart file drop & clipboard, multi-device controls, in-app updater & port fallback" />
</picture>
</div>

<br />

- **Anti-Ghosting & True Color Pipeline**: Tight 2-frame inflight control, strict `MaxQP`, and settle IDR refresh after drags/scrolls eliminate smeared text. Windows D3D11 SDR white-level matching and macOS end-to-end `sRGB / BT.709 (1-13-1)` color tagging keep colors accurate. Switch live between **Auto / Smooth / Balanced / Ultra / 64×64 Lossless Tiles** and **30 / 60 / 120 FPS**.
- **Consistent Dual-OS UI & Device Management**: Persistent `DeviceID` deduplication merges multi-NIC / DHCP changes into a single row, highlights online peers with green dots, grays out offline peers, stores per-peer passwords & custom remarks, and offers right-click connect, disconnect, remark, remote reboot/shutdown, forget password, and cleanup. Hosts display the active controller name, and viewers close immediately with a clear prompt when the host exits.
- **Full Clipboard Sync & Smart File Drops**: Bidirectional sync for text, screenshots (lossless Windows DIB ↔ macOS PNG), and copied files. Dragging files onto a remote desktop, **Windows Explorer (including Win11 tabs)**, or **macOS Finder** window drops straight into that exact folder without overwriting the clipboard.
- **Cross-OS Shortcuts, Daemons & Direct Updates**: Maps `⌘ → Ctrl` when controlling Windows from Mac and `Ctrl → ⌘` from Windows to Mac. Windows includes an optional **SYSTEM service** for Lock Screen / UAC / reboot survival; macOS registers a `LaunchAgent` and inhibits idle sleep. Auto-advances past occupied `:7890` (e.g., Clash / Mihomo) to `7892–7899` / `17890–17892`, protected by **TLS 1.3** + EKM-bound `PBKDF2-SHA256 + HMAC` mutual auth.

---

## How It Compares

<sub>Objective architecture and published feature comparison only — no synthetic benchmarks.</sub>

| Feature | **WhiteDesk** | TeamViewer / AnyDesk | RustDesk | Parsec | Moonlight + Sunshine |
| :--- | :---: | :---: | :---: | :---: | :---: |
| **No vendor cloud / no account** | **Yes** (LAN only) | No (cloud / popups) | Self-host or relay | No (account) | **Yes** (LAN / VPN) |
| **External Go deps / package size** | **`0` deps / 4–8 MB** | ~100–200 MB+ | ~20–40 MB | ~25–70 MB | ~40–100+ MB |
| **Native GPU 120 FPS H.264** | **Yes** (Win + Mac) | Office FPS focus | Partial | **Yes** | **Yes** |
| **Drop straight into open folder** | **Yes** (Desktop / Explorer / Finder) | Manual file manager | Manual transfer | No | No |
| **In-app updater + SHA-256 verify** | **Yes** (Win + Mac) | **Yes** | **Yes** | **Yes** | Manual |
| **Auto fallback for busy `:7890`** | **Yes** (auto-broadcast) | — | Manual | — | Manual |
| **WAN relay / mobile apps** | No (LAN desktop focus) | **Yes** | **Yes** | **Yes** | **Yes** |

---

## Architecture & Native Stack

<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/arch-en-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="assets/arch-en-light.svg" />
  <img src="assets/arch-en-dark.svg" width="960" alt="WhiteDesk zero-relay encrypted LAN architecture diagram" />
</picture>

<br /><br />

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/stack-en-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="assets/stack-en-light.svg" />
  <img src="assets/stack-en-dark.svg" width="960" alt="WhiteDesk Windows x64 and macOS Universal zero-framework native stack comparison" />
</picture>
</div>

---

## Guides & FAQ

<details>
<summary><strong>Quick Start (Windows &amp; macOS)</strong></summary>

### Windows
1. Run `WhiteDesk-Windows-x64-Setup.exe` (or double-click `WhiteDesk-Windows-x64-Portable.exe`).
2. Allow both Private and Public networks on the initial firewall dialog.
3. **Host mode**: Toggle sharing ON; optionally click **Enable SYSTEM Service** once (UAC) for Lock Screen, Task Manager, and post-reboot availability.
4. **Viewer mode**: Double-click any online LAN device or enter its IP and password.

### macOS
1. Open `WhiteDesk-macOS-Universal.dmg` and drag `WhiteDesk.app` into `/Applications`.
2. If blocked on first launch, open **System Settings → Privacy & Security → Open Anyway**.
3. **Host mode**: Enable sharing and grant **Screen Recording** and **Accessibility** permissions when prompted.

</details>

<details>
<summary><strong>Shortcuts, Context Menu &amp; CLI Flags</strong></summary>

- **Fullscreen**: `Ctrl + Alt + Enter` on Windows; `Control + Command + F` (or `Control + Option + Return`) on macOS.
- **Device context menu**: Right-click any peer row (two-finger tap or `Control + Click` on macOS) to connect, disconnect, edit remark, remotely reboot/shut down, forget password, or remove offline history.
- **Viewer control menu**: Window system menu (Windows) or **Remote Control** menu bar (macOS) for quality/FPS presets, display switching, `⌘ ↔ Ctrl` mode, modifier release, and inbox folder shortcut.
- **CLI flags**:
  ```sh
  WhiteDesk --host --tray                          # Start host in tray / menu bar
  WhiteDesk --connect 192.168.1.20 --password xxx  # Connect directly on launch
  ```

</details>

<details>
<summary><strong>Repository Layout, Local Build &amp; Auto-Sync</strong></summary>

```text
.
├── main.go / main_darwin.go / main_other.go   # Cross-platform entrypoints & main-thread lock
├── internal/
│   ├── proto/       # TLS 1.3 + EKM-bound PBKDF2-HMAC auth, framing, multiplexed channels
│   ├── host/        # Capture orchestration, input dispatch, clipboard watch, power actions
│   ├── viewer/      # Fast connect, disconnect detection, coalesced input, file transfer
│   ├── codec/       # Lossless 64×64 tiled diff codec
│   ├── transfer/    # Dedicated streaming file/directory transfer channel
│   ├── discovery/   # UDP 7891 LAN broadcast & multi-NIC /24 preference
│   ├── config/      # Shared config, DeviceID, version constant, peer memory & remarks
│   ├── updater/     # GitHub Releases check, SHA-256 verification, atomic self-update
│   ├── platform/    # Cross-platform screen, H.264 sink, input & clipboard interfaces
│   ├── win/         # DXGI, D3D11, MF H.264, SYSTEM service, Win32/Tray/Dialogs
│   ├── ui/          # Windows UI + shared pure-vector Canvas renderer & peer tracker
│   ├── mac/         # ScreenCaptureKit, VideoToolbox, CGEvent, NSPasteboard, Finder drop
│   └── uimac/       # Native Cocoa / QuartzCore UI & IOSurface zero-copy viewer
├── assets/          # High-DPI unified app icons (.icns / .ico / .png)
├── docs/            # English README, release-meta.json & dark/light SVG visuals
├── scripts/         # gen_icon.py / whitedesk.iss / sync_readme.py
├── build.sh         # Builds Windows single .exe + macOS Universal (.app / .dmg / .zip)
└── .github/workflows/
    ├── release.yml      # Vet, race tests, dual-OS build & GitHub Release publishing
    └── sync-readme.yml  # Auto-regenerates SVGs and bilingual READMEs on every release
```

```sh
# Vet & race tests
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
go vet ./...
go test -race -count=1 ./...

# Build both platforms into dist/
sh ./build.sh

# Verify / regenerate READMEs & 16 dark/light SVGs (Python 3 stdlib only)
python3 scripts/sync_readme.py --check
python3 scripts/sync_readme.py --from-github
```

</details>

<details>
<summary><strong>FAQ</strong></summary>

1. **Port `7890` is already used by Clash / Mihomo — what happens?**
   - WhiteDesk automatically shifts to the first free fallback port (`7892–7899` or `17890–17892`) and announces it via the UI and LAN discovery.
2. **How do I control Task Manager, UAC prompts, or reconnect after Windows Updates?**
   - Enable **SYSTEM Service** once from the main window. It runs as `NT AUTHORITY\SYSTEM` even before user sign-in.
3. **Can macOS be controlled before unlocking FileVault after a cold boot?**
   - No. FileVault blocks third-party processes until initial disk unlock; afterward, the `LaunchAgent` brings WhiteDesk up in the menu bar automatically.
4. **Why does macOS ask for Finder automation permission on first drop?**
   - Resolving the active Finder window folder requires Automation permission once. If declined, dropped files still save safely to `~/Downloads/WhiteDesk`.

</details>

---

## License

Released under the [MIT License](../LICENSE) · App icon proportions aligned with [WhiteSee](https://github.com/Baicaioo1/WhiteSee) and macOS Dock standards.
