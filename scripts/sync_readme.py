#!/usr/bin/env python3
"""Generate dark/light bilingual README SVGs and auto-sync README.md / docs/README.en.md.

Single source of truth:
  - internal/config/version.go  (version & GitHub repo)
  - go.mod                      (Go version & 0 external dependency verification)
  - CHANGELOG.md                (latest release spotlight & CI release notes)
  - docs/release-meta.json      (cached installer byte sizes, refreshed via --from-github / --from-dist)
  - internal/                   (module count)

Pure Python 3 standard library (zero external packages required).
"""

from __future__ import annotations

import argparse
import json
import os
import pathlib
import re
import sys
import urllib.request
import xml.etree.ElementTree as ET
from xml.sax.saxutils import escape

ROOT = pathlib.Path(__file__).resolve().parent.parent
META_PATH = ROOT / "docs" / "release-meta.json"
ASSETS_DIR = ROOT / "docs" / "assets"
README_ZH = ROOT / "README.md"
README_EN = ROOT / "docs" / "README.en.md"

ASSET_SPECS = [
    ("WhiteDesk-Windows-x64-Setup.exe", "windows", "setup"),
    ("WhiteDesk-Windows-x64-Portable.exe", "windows", "portable"),
    ("WhiteDesk-macOS-Universal.dmg", "darwin", "dmg"),
    ("WhiteDesk-macOS-Universal.zip", "darwin", "zip"),
]

DEFAULT_SIZES = {
    "WhiteDesk-Windows-x64-Setup.exe": 4610241,
    "WhiteDesk-Windows-x64-Portable.exe": 7992832,
    "WhiteDesk-macOS-Universal.dmg": 7608684,
    "WhiteDesk-macOS-Universal.zip": 6817194,
    "SHA256SUMS.txt": 391,
}

FONT_SANS = (
    '-apple-system, BlinkMacSystemFont, "SF Pro Text", "SF Pro Display", '
    '"PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", "Segoe UI", sans-serif'
)
FONT_MONO = 'ui-monospace, "SF Mono", SFMono-Regular, Menlo, Monaco, Consolas, monospace'


def esc(text: str) -> str:
    return escape(text, {'"': "&quot;", "'": "&apos;"})


def format_mb(num_bytes: int | None) -> str:
    if not num_bytes or num_bytes <= 0:
        return "—"
    return f"{num_bytes / (1024 * 1024):.1f} MB"


def read_version_info() -> tuple[str, str]:
    txt = (ROOT / "internal" / "config" / "version.go").read_text(encoding="utf-8")
    vm = re.search(r'var\s+AppVersion\s*=\s*"([^"]+)"', txt)
    rm = re.search(r'const\s+GitHubRepo\s*=\s*"([^"]+)"', txt)
    if not vm or not rm:
        raise RuntimeError("Failed to parse AppVersion / GitHubRepo from internal/config/version.go")
    return vm.group(1).strip(), rm.group(1).strip()


def read_go_mod_info() -> tuple[str, int]:
    txt = (ROOT / "go.mod").read_text(encoding="utf-8")
    gm = re.search(r"^go\s+([0-9]+\.[0-9]+)", txt, flags=re.M)
    go_ver = gm.group(1) if gm else "1.24"
    # Count external required modules (single-line or block require statements)
    ext = 0
    in_block = False
    for raw in txt.splitlines():
        line = raw.split("//", 1)[0].strip()
        if not line:
            continue
        if in_block:
            if line == ")":
                in_block = False
                continue
            ext += 1
        elif line.startswith("require ("):
            in_block = True
        elif line.startswith("require "):
            ext += 1
    return go_ver, ext


def count_internal_modules() -> int:
    internal = ROOT / "internal"
    return sum(1 for p in internal.iterdir() if p.is_dir() and not p.name.startswith("."))


def parse_changelog() -> list[dict]:
    path = ROOT / "CHANGELOG.md"
    if not path.exists():
        return []
    txt = path.read_text(encoding="utf-8")
    entries: list[dict] = []
    cur: dict | None = None
    section: str | None = None
    for raw in txt.splitlines():
        line = raw.rstrip()
        hm = re.match(r"^##\s+\[?v?([0-9A-Za-z.\-]+)\]?(?:\s*-\s*([0-9\-]+))?", line)
        if hm:
            if cur:
                entries.append(cur)
            cur = {
                "version": hm.group(1),
                "tag": "v" + hm.group(1).lstrip("vV"),
                "date": hm.group(2) or "",
                "zh": [],
                "en": [],
                "raw_lines": [line],
            }
            section = None
            continue
        if cur is None:
            continue
        if line.strip() == "---":
            continue
        cur["raw_lines"].append(line)
        if re.match(r"^###\s+.*中文", line):
            section = "zh"
            continue
        if re.match(r"^###\s+.*\(EN\)|^###\s+Highlights", line, flags=re.I):
            section = "en"
            continue
        if line.startswith("- ") or line.startswith("* "):
            bullet = line[2:].strip()
            if section == "zh":
                cur["zh"].append(bullet)
            elif section == "en":
                cur["en"].append(bullet)
    if cur:
        entries.append(cur)
    return entries


def load_release_meta() -> dict:
    if META_PATH.exists():
        try:
            data = json.loads(META_PATH.read_text(encoding="utf-8"))
            if isinstance(data, dict):
                return data
        except Exception:
            pass
    return {"version": "", "tag": "", "published_at": "", "assets": dict(DEFAULT_SIZES)}


def fetch_github_release_meta(repo: str) -> dict | None:
    url = f"https://api.github.com/repos/{repo}/releases/latest"
    headers = {
        "Accept": "application/vnd.github+json",
        "User-Agent": "WhiteDesk-README-Sync/1.0",
    }
    tok = os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN")
    if tok:
        headers["Authorization"] = f"Bearer {tok}"
    req = urllib.request.Request(url, headers=headers)
    with urllib.request.urlopen(req, timeout=15) as resp:
        rel = json.loads(resp.read().decode("utf-8"))
    assets = {}
    for a in rel.get("assets", []):
        if a.get("name") and isinstance(a.get("size"), int):
            assets[a["name"]] = a["size"]
    tag = str(rel.get("tag_name", "")).strip()
    return {
        "version": tag.lstrip("vV"),
        "tag": tag,
        "published_at": str(rel.get("published_at", ""))[:10],
        "assets": assets,
    }


def read_dist_meta(version: str) -> dict | None:
    dist = ROOT / "dist"
    if not dist.exists():
        return None
    assets: dict[str, int] = {}
    for name, _, _ in ASSET_SPECS:
        p = dist / name
        if p.exists():
            assets[name] = p.stat().st_size
    if not assets:
        return None
    merged = dict(DEFAULT_SIZES)
    if META_PATH.exists():
        merged.update(load_release_meta().get("assets", {}))
    merged.update(assets)
    return {
        "version": version,
        "tag": f"v{version}",
        "published_at": load_release_meta().get("published_at", ""),
        "assets": merged,
    }


def palette(mode: str) -> dict[str, str]:
    if mode == "dark":
        return {
            "bg0": "#0A0F1C",
            "bg1": "#111A2E",
            "card": "#141E33",
            "card2": "#19253F",
            "inset": "#0D1526",
            "chrome": "#1B263F",
            "border": "#263653",
            "borderStrong": "#354B70",
            "text": "#F1F5F9",
            "text2": "#CBD5E1",
            "muted": "#94A3B8",
            "blue": "#38BDF8",
            "blueFill": "#0A84FF",
            "blueSoft": "#132B4D",
            "green": "#34D399",
            "greenSoft": "#0D2D24",
            "amber": "#FBBF24",
            "amberSoft": "#33250C",
            "indigo": "#818CF8",
            "pill": "#1E293B",
            "glowOpacity": "0.20",
            "desktop0": "#0F294A",
            "desktop1": "#1B1E4B",
            "dotOff": "#64748B",
            "shadow": "#020617",
        }
    return {
        "bg0": "#F2F5FA",
        "bg1": "#FFFFFF",
        "card": "#FFFFFF",
        "card2": "#F8FAFC",
        "inset": "#F1F5F9",
        "chrome": "#F3F4F6",
        "border": "#E2E8F0",
        "borderStrong": "#CBD5E1",
        "text": "#0F172A",
        "text2": "#334155",
        "muted": "#64748B",
        "blue": "#007AFF",
        "blueFill": "#007AFF",
        "blueSoft": "#EBF4FF",
        "green": "#16A34A",
        "greenSoft": "#ECFDF3",
        "amber": "#D97706",
        "amberSoft": "#FFFBEB",
        "indigo": "#5E5CE6",
        "pill": "#F1F5F9",
        "glowOpacity": "0.14",
        "desktop0": "#DBEAFE",
        "desktop1": "#E0E7FF",
        "dotOff": "#94A3B8",
        "shadow": "#0F172A",
    }


def svg_mini_logo(x: float, y: float, size: float, grad_id: str) -> str:
    r = size * 0.2237
    s = size / 38.0
    return f"""
  <g transform="translate({x:.1f},{y:.1f})">
    <rect width="{size:.1f}" height="{size:.1f}" rx="{r:.2f}" fill="url(#{grad_id})" />
    <rect x="{7*s:.2f}" y="{8*s:.2f}" width="{17*s:.2f}" height="{12*s:.2f}" rx="{2.5*s:.2f}" fill="none" stroke="#FFFFFF" stroke-opacity="0.78" stroke-width="{1.5*s:.2f}" />
    <rect x="{14*s:.2f}" y="{15*s:.2f}" width="{17*s:.2f}" height="{13*s:.2f}" rx="{2.5*s:.2f}" fill="#FFFFFF" />
    <rect x="{19*s:.2f}" y="{29.5*s:.2f}" width="{7*s:.2f}" height="{1.8*s:.2f}" rx="{0.9*s:.2f}" fill="#FFFFFF" fill-opacity="0.88" />
    <polygon points="{19.5*s:.2f},{18.2*s:.2f} {25.3*s:.2f},{20.6*s:.2f} {22.7*s:.2f},{21.6*s:.2f} {24.3*s:.2f},{23.9*s:.2f} {23.0*s:.2f},{24.7*s:.2f} {21.4*s:.2f},{22.4*s:.2f} {20.3*s:.2f},{24.6*s:.2f}" fill="#006CF5" />
  </g>"""


def render_hero_svg(lang: str, mode: str, version: str) -> str:
    p = palette(mode)
    zh = lang == "zh"
    title = "WhiteDesk 跨平台局域网 GPU 远程桌面演示" if zh else "WhiteDesk Native LAN GPU Remote Desktop Showcase"
    lbl_ready = "常驻待命中" if zh else "Host Ready"
    lbl_check_upd = f"检查更新 · v{version}" if zh else f"Updates · v{version}"
    lbl_self = "本机：Studio-Mac" if zh else "Host: Studio-Mac"
    lbl_sec1 = "本机共享" if zh else "Host Sharing"
    lbl_allow = "允许远程控制本机" if zh else "Allow Remote Control"
    lbl_ip = "192.168.1.20:7890"
    lbl_perm = "✓ 录屏与控制就绪" if zh else "✓ Permissions Ready"
    lbl_sec2 = "局域网设备" if zh else "LAN Devices"
    lbl_tag_saved = "已存密码" if zh else "Saved"
    lbl_tag_ctrl = "控制中" if zh else "Active"
    lbl_tag_off = "离线·已存" if zh else "Offline"
    lbl_btn = "连接远程桌面" if zh else "Connect"
    lbl_log = "✓ 已连接 Office-Mac (120 FPS)" if zh else "✓ Connected Office-Mac (120 FPS)"
    lbl_bridge_top = "TLS 1.3 · EKM"
    lbl_bridge_mid = "H.264 120 FPS"
    lbl_bridge_bot = "局域网直连" if zh else "Zero Relay"
    lbl_viewer_hdr = "Office-Mac · 192.168.1.48:7892"
    lbl_hud = "120 FPS · BT.709 / sRGB · HW"
    lbl_doc_t = "项目资料 · Finder / Explorer" if zh else "Project Files · Finder / Explorer"
    lbl_drop_t = "智能拖拽直达当前目录" if zh else "Smart Drop → Active Folder"
    lbl_drop_s = "~/Desktop/Report.pdf  ·  不覆盖剪贴板" if zh else "~/Desktop/Report.pdf · Clipboard untouched"
    lbl_foot = (
        "零第三方 Go 依赖  ·  原生 Win32 / DXGI / D3D11  ·  原生 Cocoa / ScreenCaptureKit / VideoToolbox"
        if zh
        else "Zero Go Dependencies  ·  Native Win32 / DXGI / D3D11  ·  Native Cocoa / ScreenCaptureKit / VideoToolbox"
    )

    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 960 390" width="960" height="390" role="img" aria-label="{esc(title)}">
  <title>{esc(title)}</title>
  <defs>
    <style>
      .sans {{ font-family: {FONT_SANS}; }}
      .mono {{ font-family: {FONT_MONO}; }}
      @keyframes flowFwd {{ from {{ stroke-dashoffset: 24; }} to {{ stroke-dashoffset: 0; }} }}
      @keyframes flowRev {{ from {{ stroke-dashoffset: 0; }} to {{ stroke-dashoffset: 24; }} }}
      @keyframes pulseDot {{ 0%, 100% {{ opacity: 1; }} 50% {{ opacity: 0.45; }} }}
      .dash-fwd {{ stroke-dasharray: 6 6; animation: flowFwd 1.2s linear infinite; }}
      .dash-rev {{ stroke-dasharray: 6 6; animation: flowRev 1.2s linear infinite; }}
      .pulse {{ animation: pulseDot 2.2s ease-in-out infinite; }}
    </style>
    <linearGradient id="bg" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0%" stop-color="{p['bg0']}"/>
      <stop offset="100%" stop-color="{p['bg1']}"/>
    </linearGradient>
    <linearGradient id="logoGrad" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="#0A84FF"/>
      <stop offset="100%" stop-color="#5E5CE6"/>
    </linearGradient>
    <linearGradient id="deskGrad" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0%" stop-color="{p['desktop0']}"/>
      <stop offset="100%" stop-color="{p['desktop1']}"/>
    </linearGradient>
    <radialGradient id="glowBlue" cx="50%" cy="50%" r="50%">
      <stop offset="0%" stop-color="#0A84FF" stop-opacity="{p['glowOpacity']}"/>
      <stop offset="100%" stop-color="#0A84FF" stop-opacity="0"/>
    </radialGradient>
    <radialGradient id="glowGreen" cx="50%" cy="50%" r="50%">
      <stop offset="0%" stop-color="#34C759" stop-opacity="{p['glowOpacity']}"/>
      <stop offset="100%" stop-color="#34C759" stop-opacity="0"/>
    </radialGradient>
    <linearGradient id="streamLine" x1="0" y1="0" x2="1" y2="0">
      <stop offset="0%" stop-color="{p['blue']}"/>
      <stop offset="100%" stop-color="{p['green']}"/>
    </linearGradient>
    <filter id="cardSh" x="-6%" y="-6%" width="112%" height="118%">
      <feDropShadow dx="0" dy="8" stdDeviation="12" flood-color="{p['shadow']}" flood-opacity="0.16"/>
    </filter>
  </defs>

  <rect width="960" height="390" rx="18" fill="url(#bg)" stroke="{p['border']}" stroke-width="1"/>
  <ellipse cx="235" cy="185" rx="220" ry="145" fill="url(#glowBlue)"/>
  <ellipse cx="735" cy="195" rx="220" ry="145" fill="url(#glowGreen)"/>

  <!-- Left Window: WhiteDesk Launcher -->
  <g filter="url(#cardSh)">
    <rect x="26" y="26" width="398" height="324" rx="14" fill="{p['card']}" stroke="{p['border']}" stroke-width="1"/>
    <path d="M26 40 a14 14 0 0 1 14 -14 h370 a14 14 0 0 1 14 14 v14 H26 Z" fill="{p['chrome']}"/>
    <line x1="26" y1="54" x2="424" y2="54" stroke="{p['border']}" stroke-width="0.9"/>
    <circle cx="44" cy="40" r="4.5" fill="#FF5F57"/>
    <circle cx="58" cy="40" r="4.5" fill="#FEBC2E"/>
    <circle cx="72" cy="40" r="4.5" fill="#28C840"/>
    <text x="225" y="44" text-anchor="middle" class="sans" font-size="11" font-weight="600" fill="{p['muted']}">WhiteDesk</text>

    <!-- App Header -->
    {svg_mini_logo(42, 65, 32, 'logoGrad')}
    <text x="82" y="79" class="sans" font-size="14" font-weight="700" fill="{p['text']}">WhiteDesk</text>
    <text x="82" y="94" class="sans" font-size="9.5" fill="{p['muted']}">{esc('局域网低延迟远程桌面 · 文件直投' if zh else 'LAN GPU Remote Desktop · Smart Drop')}</text>
    <rect x="306" y="69" width="102" height="22" rx="11" fill="{p['greenSoft']}"/>
    <circle cx="319" cy="80" r="3.4" fill="{p['green']}" class="pulse"/>
    <text x="362" y="83.5" text-anchor="middle" class="sans" font-size="9.5" font-weight="600" fill="{p['green']}">{esc(lbl_ready)}</text>

    <!-- Section 1 Header Pills -->
    <text x="42" y="114" class="sans" font-size="9.5" font-weight="600" fill="{p['muted']}">{esc(lbl_sec1)}</text>
    <rect x="114" y="101" width="110" height="19" rx="9.5" fill="{p['blueSoft']}" stroke="{p['blue']}" stroke-opacity="0.45" stroke-width="0.9"/>
    <text x="169" y="114" text-anchor="middle" class="sans" font-size="9" font-weight="600" fill="{p['blue']}">{esc(lbl_check_upd)}</text>
    <rect x="292" y="101" width="116" height="19" rx="9.5" fill="{p['card2']}" stroke="{p['border']}" stroke-width="0.9"/>
    <text x="350" y="114" text-anchor="middle" class="sans" font-size="9" fill="{p['text2']}">{esc(lbl_self)}</text>

    <!-- Host Card -->
    <rect x="42" y="125" width="366" height="72" rx="10" fill="{p['card2']}" stroke="{p['border']}" stroke-width="0.9"/>
    <text x="54" y="146" class="sans" font-size="11" font-weight="600" fill="{p['text']}">{esc(lbl_allow)}</text>
    <rect x="360" y="133" width="36" height="19" rx="9.5" fill="{p['green']}"/>
    <circle cx="386" cy="142.5" r="7.5" fill="#FFFFFF"/>
    <line x1="54" y1="158" x2="396" y2="158" stroke="{p['border']}" stroke-width="0.8"/>
    <rect x="54" y="166" width="144" height="22" rx="6" fill="{p['inset']}"/>
    <text x="126" y="180.5" text-anchor="middle" class="mono" font-size="9.5" fill="{p['text']}">{esc(lbl_ip)}</text>
    <rect x="206" y="166" width="66" height="22" rx="6" fill="{p['inset']}"/>
    <text x="239" y="180.5" text-anchor="middle" class="mono" font-size="10" fill="{p['muted']}">••••••••</text>
    <rect x="280" y="166" width="116" height="22" rx="11" fill="{p['greenSoft']}"/>
    <text x="338" y="180.5" text-anchor="middle" class="sans" font-size="8.8" font-weight="600" fill="{p['green']}">{esc(lbl_perm)}</text>

    <!-- Section 2: LAN Devices -->
    <text x="42" y="214" class="sans" font-size="9.5" font-weight="600" fill="{p['muted']}">{esc(lbl_sec2)}</text>
    <rect x="42" y="221" width="366" height="86" rx="10" fill="{p['inset']}" stroke="{p['border']}" stroke-width="0.9"/>

    <!-- Row 1 -->
    <circle cx="58" cy="238" r="5" fill="{p['blueSoft']}"/>
    <circle cx="58" cy="238" r="3" fill="{p['green']}"/>
    <text x="70" y="241.5" class="sans" font-size="10" font-weight="600" fill="{p['text']}">Studio-Win11</text>
    <rect x="196" y="230" width="54" height="16" rx="5" fill="{p['greenSoft']}"/>
    <text x="223" y="241" text-anchor="middle" class="sans" font-size="8.2" font-weight="600" fill="{p['green']}">{esc(lbl_tag_saved)}</text>
    <text x="396" y="241.5" text-anchor="end" class="mono" font-size="9" fill="{p['muted']}">192.168.1.34:7890</text>

    <!-- Row 2 (Selected) -->
    <rect x="48" y="250" width="354" height="26" rx="6" fill="{p['blueSoft']}" stroke="{p['blue']}" stroke-opacity="0.55" stroke-width="0.9"/>
    <circle cx="58" cy="263" r="5" fill="{p['blueSoft']}"/>
    <circle cx="58" cy="263" r="3" fill="{p['green']}"/>
    <text x="70" y="266.5" class="sans" font-size="10" font-weight="600" fill="{p['text']}">Office-Mac</text>
    <rect x="196" y="255" width="54" height="16" rx="5" fill="{p['blueFill']}" fill-opacity="0.18"/>
    <text x="223" y="266" text-anchor="middle" class="sans" font-size="8.2" font-weight="600" fill="{p['blue']}">{esc(lbl_tag_ctrl)}</text>
    <text x="396" y="266.5" text-anchor="end" class="mono" font-size="9" fill="{p['text2']}">192.168.1.48:7892</text>

    <!-- Row 3 (Offline) -->
    <circle cx="58" cy="291" r="3" fill="{p['dotOff']}"/>
    <text x="70" y="294.5" class="sans" font-size="10" fill="{p['muted']}">Render-PC</text>
    <rect x="196" y="283" width="54" height="16" rx="5" fill="{p['pill']}"/>
    <text x="223" y="294" text-anchor="middle" class="sans" font-size="8.2" fill="{p['muted']}">{esc(lbl_tag_off)}</text>
    <text x="396" y="294.5" text-anchor="end" class="mono" font-size="9" fill="{p['muted']}">192.168.1.55:7890</text>

    <!-- Connect Bar & Activity Line -->
    <rect x="42" y="314" width="150" height="24" rx="7" fill="{p['inset']}" stroke="{p['border']}" stroke-width="0.9"/>
    <text x="52" y="329.5" class="mono" font-size="9.2" fill="{p['text2']}">192.168.1.48:7892</text>
    <rect x="199" y="314" width="96" height="24" rx="7" fill="{p['inset']}" stroke="{p['border']}" stroke-width="0.9"/>
    <text x="247" y="329.5" text-anchor="middle" class="mono" font-size="9.5" fill="{p['muted']}">••••••••</text>
    <rect x="303" y="314" width="105" height="24" rx="7" fill="{p['blueFill']}"/>
    <text x="355.5" y="329.5" text-anchor="middle" class="sans" font-size="9.8" font-weight="600" fill="#FFFFFF">{esc(lbl_btn)}</text>
    <text x="44" y="346.5" class="mono" font-size="8" fill="{p['green']}">{esc(lbl_log)}</text>
  </g>

  <!-- Center Animated Bridge -->
  <g>
    <line x1="428" y1="166" x2="532" y2="166" stroke="url(#streamLine)" stroke-width="2.2" class="dash-fwd"/>
    <line x1="532" y1="210" x2="428" y2="210" stroke="url(#streamLine)" stroke-width="2.2" class="dash-rev"/>
    <polygon points="529,161.5 536,166 529,170.5" fill="{p['green']}"/>
    <polygon points="431,205.5 424,210 431,214.5" fill="{p['blue']}"/>
    <rect x="434" y="174" width="92" height="28" rx="9" fill="{p['card']}" stroke="{p['borderStrong']}" stroke-width="1"/>
    <text x="480" y="186.5" text-anchor="middle" class="mono" font-size="8.6" font-weight="700" fill="{p['blue']}">{esc(lbl_bridge_top)}</text>
    <text x="480" y="197.5" text-anchor="middle" class="sans" font-size="8" font-weight="600" fill="{p['text2']}">{esc(lbl_bridge_mid)}</text>
    <rect x="443" y="218" width="74" height="17" rx="8.5" fill="{p['greenSoft']}"/>
    <text x="480" y="229.5" text-anchor="middle" class="sans" font-size="8.2" font-weight="600" fill="{p['green']}">{esc(lbl_bridge_bot)}</text>
  </g>

  <!-- Right Window: Controlled Viewer -->
  <g filter="url(#cardSh)">
    <rect x="536" y="26" width="398" height="324" rx="14" fill="{p['card']}" stroke="{p['border']}" stroke-width="1"/>
    <path d="M536 40 a14 14 0 0 1 14 -14 h370 a14 14 0 0 1 14 14 v14 H536 Z" fill="{p['chrome']}"/>
    <line x1="536" y1="54" x2="934" y2="54" stroke="{p['border']}" stroke-width="0.9"/>
    <circle cx="554" cy="40" r="4.5" fill="#FF5F57"/>
    <circle cx="568" cy="40" r="4.5" fill="#FEBC2E"/>
    <circle cx="582" cy="40" r="4.5" fill="#28C840"/>
    <text x="735" y="44" text-anchor="middle" class="mono" font-size="10.2" font-weight="600" fill="{p['muted']}">{esc(lbl_viewer_hdr)}</text>

    <!-- Desktop Canvas -->
    <rect x="546" y="64" width="378" height="276" rx="10" fill="url(#deskGrad)"/>

    <!-- Live HUD Pill -->
    <rect x="720" y="74" width="194" height="21" rx="10.5" fill="{p['card']}" fill-opacity="0.90" stroke="{p['border']}" stroke-width="0.8"/>
    <circle cx="734" cy="84.5" r="3" fill="{p['green']}"/>
    <text x="824" y="88" text-anchor="middle" class="mono" font-size="8.6" font-weight="600" fill="{p['text']}">{esc(lbl_hud)}</text>

    <!-- Controlled App Window Inside Desktop -->
    <rect x="572" y="106" width="276" height="148" rx="10" fill="{p['card']}" stroke="{p['border']}" stroke-width="1"/>
    <path d="M572 116 a10 10 0 0 1 10 -10 h256 a10 10 0 0 1 10 10 v14 H572 Z" fill="{p['card2']}"/>
    <text x="586" y="122" class="sans" font-size="9.5" font-weight="600" fill="{p['text2']}">{esc(lbl_doc_t)}</text>
    <line x1="572" y1="130" x2="848" y2="130" stroke="{p['border']}" stroke-width="0.8"/>
    <rect x="588" y="146" width="52" height="58" rx="7" fill="{p['blueSoft']}"/>
    <rect x="600" y="160" width="28" height="20" rx="3" fill="{p['blueFill']}" fill-opacity="0.8"/>
    <rect x="652" y="146" width="52" height="58" rx="7" fill="{p['greenSoft']}"/>
    <rect x="664" y="160" width="28" height="20" rx="3" fill="{p['green']}" fill-opacity="0.8"/>
    <rect x="716" y="146" width="52" height="58" rx="7" fill="{p['amberSoft']}"/>
    <rect x="728" y="160" width="28" height="20" rx="3" fill="{p['amber']}" fill-opacity="0.85"/>
    <rect x="780" y="146" width="52" height="58" rx="7" fill="{p['inset']}"/>
    <rect x="588" y="218" width="164" height="8" rx="4" fill="{p['borderStrong']}" fill-opacity="0.6"/>
    <rect x="588" y="232" width="110" height="8" rx="4" fill="{p['border']}" fill-opacity="0.85"/>

    <!-- Hardware Local Cursor -->
    <g transform="translate(708,188)">
      <polygon points="0,0 0,20 5.5,15.5 9.5,23 12.5,21.5 8.5,14 15,13.5" fill="#0F172A" stroke="#FFFFFF" stroke-width="1.6"/>
    </g>

    <!-- Smart Drop Floating Toast -->
    <rect x="598" y="270" width="298" height="50" rx="11" fill="{p['card']}" stroke="{p['blue']}" stroke-opacity="0.65" stroke-width="1.2"/>
    <rect x="610" y="281" width="28" height="28" rx="7" fill="{p['blueSoft']}"/>
    <path d="M624 288 v10 M619 294 l5 5 l5 -5" fill="none" stroke="{p['blue']}" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>
    <text x="648" y="292" class="sans" font-size="10.8" font-weight="700" fill="{p['text']}">{esc(lbl_drop_t)}</text>
    <text x="648" y="307.5" class="mono" font-size="8.8" fill="{p['muted']}">{esc(lbl_drop_s)}</text>
  </g>

  <!-- Footer Line -->
  <text x="480" y="374" text-anchor="middle" class="sans" font-size="10.5" font-weight="500" fill="{p['muted']}">{esc(lbl_foot)}</text>
</svg>
"""


def render_features_svg(lang: str, mode: str, version: str) -> str:
    p = palette(mode)
    zh = lang == "zh"
    heading = "WhiteDesk 核心能力图解" if zh else "WhiteDesk Core Capabilities"
    cards = [
        (
            "防拖影净画与 sRGB 精准色彩" if zh else "Anti-Ghosting & True sRGB Color",
            "2 帧在途流控 + 拖拽收尾 IDR 刷新 · BT.709 (1-13-1)" if zh else "2-frame flow + settle IDR · BT.709 (1-13-1)",
            "color",
        ),
        (
            "全格式剪贴板与智能落点拖放" if zh else "Full Clipboard & Smart File Drop",
            "文本 / DIB↔PNG / 文件互通 · 桌面与访达/资源管理器直存" if zh else "Text / DIB↔PNG / Files · Desktop, Explorer & Finder",
            "drop",
        ),
        (
            "多设备去重与右键电源管理" if zh else "Multi-Device & Context Controls",
            "DeviceID 去重 · 备注名 · 断开 / 重启 / 关机 / 忘密" if zh else "DeviceID dedup · Remarks · Reboot / Shutdown / Forget",
            "devices",
        ),
        (
            f"应用内直连更新 (v{version}) & 端口避让" if zh else f"In-App Updater (v{version}) & Port Fallback",
            "SHA-256 + codesign 校验原地重启 · :7890 自动避让" if zh else "SHA-256 + codesign hot swap · Auto :7890 fallback",
            "update",
        ),
    ]
    swatches = ["#0F172A", "#64748B", "#FFFFFF", "#EF4444", "#22C55E", "#3B82F6"]

    def card_visual(kind: str, x: int, y: int) -> str:
        if kind == "color":
            bars = "".join(
                f'<rect x="{x+18+i*36}" y="{y+64}" width="32" height="24" rx="4" fill="{c}" stroke="{p["border"]}" stroke-width="0.7"/>'
                for i, c in enumerate(swatches)
            )
            return f"""
      {bars}
      <rect x="{x+246}" y="{y+64}" width="174" height="24" rx="6" fill="{p['greenSoft']}"/>
      <text x="{x+333}" y="{y+79.5}" text-anchor="middle" class="mono" font-size="9.5" font-weight="600" fill="{p['green']}">{esc('SDR 1-13-1 · 0 过曝' if zh else 'SDR 1-13-1 · No Clip')}</text>
      <text x="{x+18}" y="{y+106}" class="sans" font-size="9.3" fill="{p['muted']}">{esc('macOS ScreenCaptureKit + IOSurface ICC · Windows D3D11 HLSL' if zh else 'macOS ScreenCaptureKit + IOSurface ICC · Windows D3D11 HLSL')}</text>"""
        if kind == "drop":
            items = [
                ("Desktop" if not zh else "桌面", p["blueSoft"], p["blue"]),
                ("Explorer / Finder", p["greenSoft"], p["green"]),
                ("Text · PNG · Files" if not zh else "文本 · 图片 · 文件", p["amberSoft"], p["amber"]),
            ]
            pills = "".join(
                f'<rect x="{x+18+i*136}" y="{y+64}" width="128" height="26" rx="7" fill="{bg}"/>'
                f'<text x="{x+82+i*136}" y="{y+80.5}" text-anchor="middle" class="sans" font-size="9.5" font-weight="600" fill="{fg}">{esc(lbl)}</text>'
                for i, (lbl, bg, fg) in enumerate(items)
            )
            return f"""
      {pills}
      <text x="{x+18}" y="{y+106}" class="sans" font-size="9.3" fill="{p['muted']}">{esc('2 MB 分块 CRC32 校验 · 断线自动断点续传 · 拖放不覆剪贴板' if zh else '2 MB CRC32 chunks · Auto-resume on drop · Clipboard-safe drop')}</text>"""
        if kind == "devices":
            opts = [
                ("连接" if zh else "Connect"),
                ("断开" if zh else "Disconnect"),
                ("备注" if zh else "Remark"),
                ("重启" if zh else "Reboot"),
                ("关机" if zh else "Shutdown"),
            ]
            chips = "".join(
                f'<rect x="{x+18+i*81}" y="{y+64}" width="74" height="24" rx="6" fill="{p["blueSoft"] if i==0 else p["inset"]}" stroke="{p["border"]}" stroke-width="0.8"/>'
                f'<text x="{x+55+i*81}" y="{y+79.5}" text-anchor="middle" class="sans" font-size="9.2" font-weight="600" fill="{p["blue"] if i==0 else p["text2"]}">{esc(t)}</text>'
                for i, t in enumerate(opts)
            )
            return f"""
      {chips}
      <text x="{x+18}" y="{y+106}" class="sans" font-size="9.3" fill="{p['muted']}">{esc('被控端实时显示控制者名称 · 退出远控即关窗并提示' if zh else 'Host shows controller identity · Instant viewer close on exit')}</text>"""
        # update
        return f"""
      <rect x="{x+18}" y="{y+67}" width="210" height="10" rx="5" fill="{p['inset']}"/>
      <rect x="{x+18}" y="{y+67}" width="166" height="10" rx="5" fill="{p['blueFill']}"/>
      <text x="{x+238}" y="{y+76}" class="mono" font-size="9.2" font-weight="700" fill="{p['blue']}">79%</text>
      <rect x="{x+280}" y="{y+62}" width="140" height="22" rx="6" fill="{p['amberSoft']}"/>
      <text x="{x+350}" y="{y+76.5}" text-anchor="middle" class="mono" font-size="9.2" font-weight="600" fill="{p['amber']}">:7890 → :7892</text>
      <text x="{x+18}" y="{y+106}" class="sans" font-size="9.3" fill="{p['muted']}">{esc('自动核对 SHA256SUMS · 支持 Clash 冲突端口无感顺延' if zh else 'Verifies SHA256SUMS · Seamless Clash port conflict fallback')}</text>"""

    positions = [(26, 48), (494, 48), (26, 180), (494, 180)]
    rendered = []
    for (ctitle, csub, kind), (cx, cy) in zip(cards, positions):
        rendered.append(
            f"""
  <g>
    <rect x="{cx}" y="{cy}" width="440" height="118" rx="12" fill="{p['card']}" stroke="{p['border']}" stroke-width="1"/>
    <text x="{cx+18}" y="{cy+28}" class="sans" font-size="13" font-weight="700" fill="{p['text']}">{esc(ctitle)}</text>
    <text x="{cx+18}" y="{cy+48}" class="sans" font-size="10.2" fill="{p['text2']}">{esc(csub)}</text>
    {card_visual(kind, cx, cy)}
  </g>"""
        )

    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 960 314" width="960" height="314" role="img" aria-label="{esc(heading)}">
  <title>{esc(heading)}</title>
  <defs>
    <style>
      .sans {{ font-family: {FONT_SANS}; }}
      .mono {{ font-family: {FONT_MONO}; }}
    </style>
  </defs>
  <rect width="960" height="314" rx="18" fill="{p['bg0']}" stroke="{p['border']}" stroke-width="1"/>
  <text x="28" y="31" class="sans" font-size="13.5" font-weight="700" fill="{p['text']}">{esc(heading)}</text>
  <rect x="744" y="15" width="190" height="22" rx="11" fill="{p['blueSoft']}"/>
  <text x="839" y="29.5" text-anchor="middle" class="mono" font-size="9.5" font-weight="600" fill="{p['blue']}">{esc(f'WhiteDesk v{version} · Win + Mac')}</text>
  {''.join(rendered)}
</svg>
"""


def render_arch_svg(lang: str, mode: str) -> str:
    p = palette(mode)
    zh = lang == "zh"
    title = "WhiteDesk 零中转局域网加密架构" if zh else "WhiteDesk Zero-Relay Encrypted LAN Architecture"
    left_title = "被控端主机 · Host" if zh else "Controlled Host"
    right_title = "控制端 · Viewer" if zh else "Viewer Client"
    mid_title = "局域网直连 · 零云端中转" if zh else "Direct LAN · Zero Cloud Relay"
    left_items = (
        ["DXGI / ScreenCaptureKit 采集", "H.264 硬编码 · 64×64 无损块", "输入注入 & 智能落点识别", "剪贴板监听 & SYSTEM/LaunchAgent"]
        if zh
        else ["DXGI / ScreenCaptureKit Capture", "HW H.264 · 64×64 Lossless Tiles", "Input Injection & Smart Drop", "Clipboard & SYSTEM / LaunchAgent"]
    )
    right_items = (
        ["D3D11 / IOSurface 零拷贝上屏", "本地硬件光标（零粘滞感）", "⌘ ↔ Ctrl 跨系统键位映射", "多设备密码记忆 & 电源控制"]
        if zh
        else ["D3D11 / IOSurface Zero-Copy", "Local Hardware Cursor", "⌘ ↔ Ctrl Keymap Adaptation", "Saved Passwords & Power Control"]
    )
    ch1 = ("UDP :7891", "局域网发现广播 · DeviceID 去重" if zh else "LAN Discovery · DeviceID Dedup")
    ch2 = ("TCP :7890+", "TLS 1.3 · EKM PBKDF2-HMAC 鉴权" if zh else "TLS 1.3 · EKM PBKDF2-HMAC Auth")
    ch3 = ("Streams", "视频帧 · 光标 · 剪贴板 · 独立文件通道" if zh else "Video · Cursor · Clipboard · Files")

    def draw_list(items: list[str], x: int, y0: int) -> str:
        out = []
        for i, t in enumerate(items):
            yy = y0 + i * 38
            out.append(
                f'<rect x="{x}" y="{yy}" width="214" height="30" rx="7" fill="{p["inset"]}" stroke="{p["border"]}" stroke-width="0.8"/>'
                f'<text x="{x+107}" y="{yy+18.5}" text-anchor="middle" class="sans" font-size="9.6" font-weight="500" fill="{p["text2"]}">{esc(t)}</text>'
            )
        return "\n  ".join(out)

    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 960 274" width="960" height="274" role="img" aria-label="{esc(title)}">
  <title>{esc(title)}</title>
  <defs>
    <style>
      .sans {{ font-family: {FONT_SANS}; }}
      .mono {{ font-family: {FONT_MONO}; }}
      @keyframes archFwd {{ from {{ stroke-dashoffset: 24; }} to {{ stroke-dashoffset: 0; }} }}
      @keyframes archRev {{ from {{ stroke-dashoffset: 0; }} to {{ stroke-dashoffset: 24; }} }}
      .af {{ stroke-dasharray: 6 6; animation: archFwd 1.3s linear infinite; }}
      .ar {{ stroke-dasharray: 6 6; animation: archRev 1.3s linear infinite; }}
    </style>
  </defs>
  <rect width="960" height="274" rx="18" fill="{p['bg0']}" stroke="{p['border']}" stroke-width="1"/>
  <text x="480" y="34" text-anchor="middle" class="sans" font-size="13.5" font-weight="700" fill="{p['text']}">{esc(mid_title)}</text>

  <!-- Left Host -->
  <rect x="26" y="52" width="246" height="198" rx="14" fill="{p['card']}" stroke="{p['border']}" stroke-width="1"/>
  <rect x="42" y="64" width="214" height="24" rx="12" fill="{p['greenSoft']}"/>
  <text x="149" y="79.5" text-anchor="middle" class="sans" font-size="10.8" font-weight="700" fill="{p['green']}">{esc(left_title)}</text>
  {draw_list(left_items, 42, 98)}

  <!-- Center Channels -->
  <rect x="314" y="60" width="332" height="48" rx="10" fill="{p['card']}" stroke="{p['indigo']}" stroke-opacity="0.5" stroke-width="1"/>
  <text x="480" y="80" text-anchor="middle" class="mono" font-size="10.8" font-weight="700" fill="{p['indigo']}">{esc(ch1[0])}</text>
  <text x="480" y="97" text-anchor="middle" class="sans" font-size="9.8" fill="{p['text2']}">{esc(ch1[1])}</text>

  <rect x="314" y="122" width="332" height="48" rx="10" fill="{p['card']}" stroke="{p['blue']}" stroke-opacity="0.55" stroke-width="1"/>
  <text x="480" y="142" text-anchor="middle" class="mono" font-size="10.8" font-weight="700" fill="{p['blue']}">{esc(ch2[0])}</text>
  <text x="480" y="159" text-anchor="middle" class="sans" font-size="9.8" fill="{p['text2']}">{esc(ch2[1])}</text>

  <rect x="314" y="184" width="332" height="48" rx="10" fill="{p['card']}" stroke="{p['green']}" stroke-opacity="0.55" stroke-width="1"/>
  <text x="480" y="204" text-anchor="middle" class="mono" font-size="10.8" font-weight="700" fill="{p['green']}">{esc(ch3[0])}</text>
  <text x="480" y="221" text-anchor="middle" class="sans" font-size="9.8" fill="{p['text2']}">{esc(ch3[1])}</text>

  <!-- Animated Link Arrows -->
  <line x1="272" y1="84" x2="314" y2="84" stroke="{p['indigo']}" stroke-width="1.8" class="af"/>
  <line x1="646" y1="84" x2="688" y2="84" stroke="{p['indigo']}" stroke-width="1.8" class="ar"/>
  <line x1="272" y1="146" x2="314" y2="146" stroke="{p['blue']}" stroke-width="2" class="af"/>
  <line x1="646" y1="146" x2="688" y2="146" stroke="{p['blue']}" stroke-width="2" class="af"/>
  <line x1="272" y1="208" x2="314" y2="208" stroke="{p['green']}" stroke-width="2" class="af"/>
  <line x1="646" y1="208" x2="688" y2="208" stroke="{p['green']}" stroke-width="2" class="af"/>

  <!-- Right Viewer -->
  <rect x="688" y="52" width="246" height="198" rx="14" fill="{p['card']}" stroke="{p['border']}" stroke-width="1"/>
  <rect x="704" y="64" width="214" height="24" rx="12" fill="{p['blueSoft']}"/>
  <text x="811" y="79.5" text-anchor="middle" class="sans" font-size="10.8" font-weight="700" fill="{p['blue']}">{esc(right_title)}</text>
  {draw_list(right_items, 704, 98)}
</svg>
"""


def render_stack_svg(
    lang: str,
    mode: str,
    version: str,
    go_ver: str,
    ext_deps: int,
    mod_count: int,
    assets: dict[str, int],
) -> str:
    p = palette(mode)
    zh = lang == "zh"
    title = "WhiteDesk 零框架双端原生技术栈" if zh else "WhiteDesk Zero-Framework Native Platform Stack"
    win_badge = f"Setup {format_mb(assets.get('WhiteDesk-Windows-x64-Setup.exe'))} · Portable {format_mb(assets.get('WhiteDesk-Windows-x64-Portable.exe'))}"
    mac_badge = f"DMG {format_mb(assets.get('WhiteDesk-macOS-Universal.dmg'))} · ZIP {format_mb(assets.get('WhiteDesk-macOS-Universal.zip'))}"
    layers = [
        ("画面采集" if zh else "Capture", "DXGI Desktop Duplication", "ScreenCaptureKit (32BGRA sRGB)"),
        ("编解码/渲染" if zh else "Codec / Render", "D3D11 + MF NVENC/QSV/AMF + DXVA", "VideoToolbox H.264 + IOSurface"),
        ("键鼠与拖放" if zh else "Input & Drop", "SendInput + Shell/Win11 Tab Drop", "CGEvent + Finder / Desktop Drop"),
        ("后台与常驻" if zh else "Daemon / Boot", "SYSTEM Service (UAC / Lockscreen)", "LaunchAgent + Sleep Inhibit"),
        ("界面与更新" if zh else "UI & Updater", "Win32 Vector Canvas · Hot Swap / Inno", "Cocoa / QuartzCore · ditto + codesign"),
    ]
    rows_xml = []
    for i, (layer, win_val, mac_val) in enumerate(layers):
        yy = 78 + i * 32
        rows_xml.append(
            f'<rect x="28" y="{yy}" width="114" height="25" rx="6" fill="{p["pill"]}"/>'
            f'<text x="85" y="{yy+16}" text-anchor="middle" class="sans" font-size="9.6" font-weight="600" fill="{p["text2"]}">{esc(layer)}</text>'
            f'<rect x="152" y="{yy}" width="380" height="25" rx="6" fill="{p["card"]}" stroke="{p["border"]}" stroke-width="0.8"/>'
            f'<text x="342" y="{yy+16}" text-anchor="middle" class="mono" font-size="9.6" fill="{p["text"]}">{esc(win_val)}</text>'
            f'<rect x="544" y="{yy}" width="388" height="25" rx="6" fill="{p["card"]}" stroke="{p["border"]}" stroke-width="0.8"/>'
            f'<text x="738" y="{yy+16}" text-anchor="middle" class="mono" font-size="9.6" fill="{p["text"]}">{esc(mac_val)}</text>'
        )
    foot = (
        f"Go {go_ver}  ·  {ext_deps} 第三方 Go 依赖  ·  {mod_count} 个 internal 模块  ·  MIT 开源协议  ·  v{version}"
        if zh
        else f"Go {go_ver}  ·  {ext_deps} Third-Party Go Deps  ·  {mod_count} internal packages  ·  MIT License  ·  v{version}"
    )
    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 960 286" width="960" height="286" role="img" aria-label="{esc(title)}">
  <title>{esc(title)}</title>
  <defs>
    <style>
      .sans {{ font-family: {FONT_SANS}; }}
      .mono {{ font-family: {FONT_MONO}; }}
    </style>
  </defs>
  <rect width="960" height="286" rx="18" fill="{p['bg0']}" stroke="{p['border']}" stroke-width="1"/>
  <text x="28" y="30" class="sans" font-size="13.5" font-weight="700" fill="{p['text']}">{esc(title)}</text>

  <!-- Column Headers -->
  <rect x="152" y="44" width="380" height="26" rx="7" fill="{p['blueSoft']}"/>
  <text x="166" y="60.5" class="sans" font-size="10.2" font-weight="700" fill="{p['blue']}">Windows 10/11 (x64)</text>
  <text x="520" y="60.5" text-anchor="end" class="mono" font-size="8.8" font-weight="600" fill="{p['text2']}">{esc(win_badge)}</text>

  <rect x="544" y="44" width="388" height="26" rx="7" fill="{p['greenSoft']}"/>
  <text x="558" y="60.5" class="sans" font-size="10.2" font-weight="700" fill="{p['green']}">macOS 12.3+ (Universal)</text>
  <text x="920" y="60.5" text-anchor="end" class="mono" font-size="8.8" font-weight="600" fill="{p['text2']}">{esc(mac_badge)}</text>

  {''.join(rows_xml)}

  <rect x="152" y="246" width="656" height="24" rx="12" fill="{p['card2']}" stroke="{p['borderStrong']}" stroke-width="0.9"/>
  <text x="480" y="261.5" text-anchor="middle" class="mono" font-size="9.8" font-weight="600" fill="{p['blue']}">{esc(foot)}</text>
</svg>
"""


def build_readme_blocks(
    lang: str,
    version: str,
    repo: str,
    go_ver: str,
    ext_deps: int,
    assets: dict[str, int],
    latest: dict | None,
) -> dict[str, str]:
    zh = lang == "zh"
    win_setup = format_mb(assets.get("WhiteDesk-Windows-x64-Setup.exe"))
    win_port = format_mb(assets.get("WhiteDesk-Windows-x64-Portable.exe"))
    mac_dmg = format_mb(assets.get("WhiteDesk-macOS-Universal.dmg"))
    mac_zip = format_mb(assets.get("WhiteDesk-macOS-Universal.zip"))
    sizes_range = f"{format_mb(min(v for k, v in assets.items() if k.endswith(('.exe', '.dmg', '.zip'))))}–{format_mb(max(v for k, v in assets.items() if k.endswith(('.exe', '.dmg', '.zip'))))}"
    license_href = "LICENSE" if zh else "../LICENSE"
    changelog_href = "CHANGELOG.md" if zh else "../CHANGELOG.md"

    badges = (
        f'<p>\n'
        f'  <a href="https://github.com/{repo}/releases/latest">'
        f'<img src="https://img.shields.io/github/v/release/{repo}?style=flat-square&color=0A84FF&labelColor=0F172A&label=Release" alt="Release" /></a>\n'
        f'  <img src="https://img.shields.io/badge/Platform-Windows%20x64%20%7C%20macOS%20Universal-34C759?style=flat-square&labelColor=0F172A" alt="Platform" />\n'
        f'  <img src="https://img.shields.io/badge/Go-{go_ver}%2B-00ADD8?style=flat-square&labelColor=0F172A&logo=go&logoColor=white" alt="Go {go_ver}+" />\n'
        f'  <img src="https://img.shields.io/badge/Go%20Deps-{ext_deps}-38BDF8?style=flat-square&labelColor=0F172A" alt="Zero Go Dependencies" />\n'
        f'  <a href="https://github.com/{repo}/actions/workflows/release.yml">'
        f'<img src="https://img.shields.io/github/actions/workflow/status/{repo}/release.yml?branch=main&style=flat-square&labelColor=0F172A&label=CI" alt="CI" /></a>\n'
        f'  <a href="{license_href}">'
        f'<img src="https://img.shields.io/badge/License-MIT-64748B?style=flat-square&labelColor=0F172A" alt="MIT License" /></a>\n'
        f'</p>'
    )

    if zh:
        kpi = (
            f'| Go 第三方依赖 | 硬件帧率 | 传输安全 | 原生安装包体积 |\n'
            f'| :---: | :---: | :---: | :---: |\n'
            f'| **`{ext_deps}`**<br><sub>100% 原生 OS API</sub> | **`120 FPS`**<br><sub>DXGI / SCK + 硬编硬解</sub> | **`TLS 1.3`**<br><sub>EKM 鉴权 · 零云中转</sub> | **`{sizes_range}`**<br><sub>Win x64 / Mac Universal</sub> |'
        )
    else:
        kpi = (
            f'| External Go Deps | Hardware Stream | Transport Security | Native Installers |\n'
            f'| :---: | :---: | :---: | :---: |\n'
            f'| **`{ext_deps}`**<br><sub>100% Native OS APIs</sub> | **`120 FPS`**<br><sub>DXGI / SCK + HW H.264</sub> | **`TLS 1.3`**<br><sub>EKM Auth · Zero Relay</sub> | **`{sizes_range}`**<br><sub>Win x64 / Mac Universal</sub> |'
        )

    if latest:
        bullets = latest["zh"] if zh else latest["en"]
        date_str = f"（{latest['date']}）" if (zh and latest.get("date")) else (f" ({latest['date']})" if latest.get("date") else "")
        title_line = (
            f"## ✨ `v{version}` 最新更新{date_str}\n\n"
            if zh
            else f"## ✨ What's New in `v{version}`{date_str}\n\n"
        )
        items_md = "\n".join(f"- {b}" for b in bullets)
        more = (
            f"\n\n<sub>完整历史见 [CHANGELOG.md]({changelog_href}) · 安装包均在发布时自动同步本页</sub>"
            if zh
            else f"\n\n<sub>Full history in [CHANGELOG.md]({changelog_href}) · Release versions and file sizes auto-sync on every publish</sub>"
        )
        whats_new = title_line + items_md + more
    else:
        whats_new = f"## ✨ `v{version}`\n\n<sub>[CHANGELOG.md]({changelog_href})</sub>"

    base_dl = f"https://github.com/{repo}/releases/latest/download"
    if zh:
        downloads = (
            "| 平台 | 类型 | 直链下载 | 体积 | 说明 |\n"
            "| :--- | :--- | :--- | :---: | :--- |\n"
            f"| **Windows 10/11 (x64)** | 安装向导版 | [`WhiteDesk-Windows-x64-Setup.exe`]({base_dl}/WhiteDesk-Windows-x64-Setup.exe) | `{win_setup}` | 创建快捷方式，无写入权限目录静默升级 |\n"
            f"| **Windows 10/11 (x64)** | 单文件便携版 | [`WhiteDesk-Windows-x64-Portable.exe`]({base_dl}/WhiteDesk-Windows-x64-Portable.exe) | `{win_port}` | 免安装双击即用，支持应用内原地热替换 |\n"
            f"| **macOS 12.3+ (M 系列 & Intel)** | 标准镜像 | [`WhiteDesk-macOS-Universal.dmg`]({base_dl}/WhiteDesk-macOS-Universal.dmg) | `{mac_dmg}` | 打开拖入 `Applications` 即可完成安装 |\n"
            f"| **macOS 12.3+ (M 系列 & Intel)** | 便携压缩包 | [`WhiteDesk-macOS-Universal.zip`]({base_dl}/WhiteDesk-macOS-Universal.zip) | `{mac_zip}` | 解压即用，亦为应用内直连更新默认包 |\n"
            f"| **校验清单** | SHA-256 | [`SHA256SUMS.txt`]({base_dl}/SHA256SUMS.txt) | — | 应用内更新自动核验文件完整性 |"
        )
    else:
        downloads = (
            "| Platform | Package | Direct Download | Size | Notes |\n"
            "| :--- | :--- | :--- | :---: | :--- |\n"
            f"| **Windows 10/11 (x64)** | Setup Installer | [`WhiteDesk-Windows-x64-Setup.exe`]({base_dl}/WhiteDesk-Windows-x64-Setup.exe) | `{win_setup}` | Start menu & desktop shortcuts, silent upgrade fallback |\n"
            f"| **Windows 10/11 (x64)** | Portable Single `.exe` | [`WhiteDesk-Windows-x64-Portable.exe`]({base_dl}/WhiteDesk-Windows-x64-Portable.exe) | `{win_port}` | No install needed, supports in-place hot self-update |\n"
            f"| **macOS 12.3+ (Universal)** | Disk Image | [`WhiteDesk-macOS-Universal.dmg`]({base_dl}/WhiteDesk-macOS-Universal.dmg) | `{mac_dmg}` | Drag `WhiteDesk.app` into `/Applications` |\n"
            f"| **macOS 12.3+ (Universal)** | Zip Archive | [`WhiteDesk-macOS-Universal.zip`]({base_dl}/WhiteDesk-macOS-Universal.zip) | `{mac_zip}` | Ready to run, default payload for in-app updates |\n"
            f"| **Checksums** | SHA-256 | [`SHA256SUMS.txt`]({base_dl}/SHA256SUMS.txt) | — | Automatically verified by the in-app updater |"
        )

    return {
        "BADGES": badges,
        "KPI": kpi,
        "WHATS_NEW": whats_new,
        "DOWNLOADS": downloads,
    }


def apply_markers(text: str, blocks: dict[str, str], label: str) -> str:
    out = text
    for key, body in blocks.items():
        pat = re.compile(
            rf"(<!-- AUTO:{key} -->).*?(<!-- /AUTO:{key} -->)",
            flags=re.S,
        )
        if not pat.search(out):
            raise RuntimeError(f"Missing marker <!-- AUTO:{key} --> in {label}")
        replacement = f"\\1\n{body}\n\\2"
        out = pat.sub(lambda m, b=body: f"{m.group(1)}\n{b}\n{m.group(2)}", out, count=1)
    return out


def verify_local_links(md_path: pathlib.Path) -> list[str]:
    text = md_path.read_text(encoding="utf-8")
    missing: list[str] = []
    targets: list[str] = []
    # HTML src / srcset / href attributes
    targets.extend(re.findall(r'(?:src|srcset|href)="([^"]+)"', text))
    # Markdown links / images
    targets.extend(re.findall(r'\]\(([^)\s]+)\)', text))
    for t in targets:
        if t.startswith(("http://", "https://", "mailto:", "#")):
            continue
        clean = t.split("#", 1)[0].split("?", 1)[0].strip()
        if not clean:
            continue
        resolved = (md_path.parent / clean).resolve()
        if not resolved.exists():
            missing.append(f"{md_path.relative_to(ROOT)} -> {clean}")
    return sorted(set(missing))


def extract_release_notes(tag: str) -> str:
    want = tag.lstrip("vV")
    for entry in parse_changelog():
        if entry["version"] == want:
            body = "\n".join(entry["raw_lines"][1:]).strip()
            if body:
                return f"## WhiteDesk v{entry['version']}\n\n{body}\n"
    return ""


def main() -> int:
    parser = argparse.ArgumentParser(description="Sync WhiteDesk READMEs and dark/light SVG diagrams.")
    parser.add_argument("--check", action="store_true", help="Verify generated SVGs, README markers, and local links without writing.")
    parser.add_argument("--from-github", action="store_true", help="Fetch latest Release asset sizes from GitHub API and update docs/release-meta.json.")
    parser.add_argument("--from-dist", action="store_true", help="Read installer sizes from local dist/ folder and update docs/release-meta.json.")
    parser.add_argument("--release-notes", metavar="TAG", help="Print Markdown release notes for TAG from CHANGELOG.md and exit.")
    args = parser.parse_args()

    if args.release_notes:
        notes = extract_release_notes(args.release_notes)
        if not notes:
            return 1
        sys.stdout.write(notes)
        return 0

    version, repo = read_version_info()
    go_ver, ext_deps = read_go_mod_info()
    mod_count = count_internal_modules()
    entries = parse_changelog()
    latest = entries[0] if entries else None

    meta = load_release_meta()
    meta_updated = False
    if args.from_github:
        fetched = fetch_github_release_meta(repo)
        if fetched:
            meta = fetched
            meta_updated = True
    elif args.from_dist:
        local = read_dist_meta(version)
        if local:
            meta = local
            meta_updated = True

    assets = dict(DEFAULT_SIZES)
    assets.update(meta.get("assets", {}))

    if meta_updated and not args.check:
        META_PATH.parent.mkdir(parents=True, exist_ok=True)
        META_PATH.write_text(json.dumps(meta, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

    # Render all 16 SVGs
    expected_svgs: dict[pathlib.Path, str] = {}
    for lang in ("zh", "en"):
        for mode in ("dark", "light"):
            expected_svgs[ASSETS_DIR / f"hero-{lang}-{mode}.svg"] = render_hero_svg(lang, mode, version)
            expected_svgs[ASSETS_DIR / f"features-{lang}-{mode}.svg"] = render_features_svg(lang, mode, version)
            expected_svgs[ASSETS_DIR / f"arch-{lang}-{mode}.svg"] = render_arch_svg(lang, mode)
            expected_svgs[ASSETS_DIR / f"stack-{lang}-{mode}.svg"] = render_stack_svg(
                lang, mode, version, go_ver, ext_deps, mod_count, assets
            )

    # Validate SVG XML well-formedness first
    for path, content in expected_svgs.items():
        ET.fromstring(content)

    # Prepare updated README contents
    readme_targets = [
        (README_ZH, build_readme_blocks("zh", version, repo, go_ver, ext_deps, assets, latest)),
        (README_EN, build_readme_blocks("en", version, repo, go_ver, ext_deps, assets, latest)),
    ]

    stale: list[str] = []
    for path, content in expected_svgs.items():
        if args.check:
            if not path.exists() or path.read_text(encoding="utf-8") != content:
                stale.append(str(path.relative_to(ROOT)))
        else:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content, encoding="utf-8")

    for md_path, blocks in readme_targets:
        cur = md_path.read_text(encoding="utf-8")
        updated = apply_markers(cur, blocks, str(md_path.relative_to(ROOT)))
        if args.check:
            if cur != updated:
                stale.append(str(md_path.relative_to(ROOT)))
        else:
            md_path.write_text(updated, encoding="utf-8")

    if args.check:
        missing = verify_local_links(README_ZH) + verify_local_links(README_EN)
        if stale:
            print("Stale README / SVG artifacts (run `python3 scripts/sync_readme.py`):", file=sys.stderr)
            for s in stale:
                print(f"  - {s}", file=sys.stderr)
        if missing:
            print("Broken local links:", file=sys.stderr)
            for m in missing:
                print(f"  - {m}", file=sys.stderr)
        if stale or missing:
            return 1
        print(f"OK: {len(expected_svgs)} SVGs + 2 bilingual READMEs verified for v{version} (Go {go_ver}, {ext_deps} external deps)")
        return 0

    print(f"Synced {len(expected_svgs)} SVGs and 2 bilingual READMEs for v{version} ({mod_count} internal packages, {ext_deps} external deps)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
