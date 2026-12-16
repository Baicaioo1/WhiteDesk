#!/usr/bin/env python3
"""Generate LanDesk multi-size高清 .ico and Windows amd64 COFF resource (.syso)."""

import math
import os
import shutil
import struct
import subprocess
import tempfile
import zlib


def clamp01(v: float) -> float:
    return 0.0 if v <= 0.0 else (1.0 if v >= 1.0 else v)


def sd_round_rect(px: float, py: float, cx: float, cy: float, hx: float, hy: float, r: float) -> float:
    dx = abs(px - cx) - (hx - r)
    dy = abs(py - cy) - (hy - r)
    if dx > 0.0 and dy > 0.0:
        return math.hypot(dx, dy) - r
    return (dx if dx > dy else dy) - r


def sd_polygon(px: float, py: float, pts) -> float:
    """Signed distance to a 2D simple polygon (negative inside, positive outside)."""
    n = len(pts)
    vx0, vy0 = px - pts[0][0], py - pts[0][1]
    d = vx0 * vx0 + vy0 * vy0
    s = 1.0
    j = n - 1
    for i in range(n):
        xi, yi = pts[i]
        xj, yj = pts[j]
        ex, ey = xj - xi, yj - yi
        wx, wy = px - xi, py - yi
        ee = ex * ex + ey * ey
        t = 0.0 if ee == 0.0 else clamp01((wx * ex + wy * ey) / ee)
        bx, by = wx - ex * t, wy - ey * t
        bb = bx * bx + by * by
        if bb < d:
            d = bb
        c1 = py >= yi
        c2 = py < yj
        c3 = ex * wy > ey * wx
        if (c1 and c2 and c3) or ((not c1) and (not c2) and (not c3)):
            s = -s
        j = i
    return s * math.sqrt(d)


def render_icon_rgba(size: int) -> bytes:
    """Render a crisp macOS/SwiftUI-style squircle app icon matching macOS/WhiteSee proportions."""
    s = float(size)
    aa = max(0.65, 0.85 * (64.0 / max(size, 64)))

    # Standardized ~8.30% transparent margin (83.4% visible squircle tile) and ~22.37% corner radius,
    # matching GitHub Baicaioo1/WhiteSee and native macOS Dock app icon sizing.
    pad = s * 0.083
    box = s - 2.0 * pad
    tu = box / 236.0
    cx, cy = s * 0.5, s * 0.5
    hx, hy = box * 0.5, box * 0.5
    rad = box * 0.2237

    out = bytearray(size * size * 4)

    # Precomputed pointer polygon in 236-unit tile-artboard coordinates centered at (128, 128).
    arrow_pts = [
        (134.0, 123.0),
        (171.0, 138.0),
        (154.5, 144.5),
        (164.5, 159.0),
        (156.5, 164.5),
        (146.5, 150.0),
        (139.0, 164.0),
    ]

    for y in range(size):
        fy = y + 0.5
        gy = clamp01((fy - pad) / max(1.0, box))
        ay = 128.0 + (fy - cy) / tu
        for x in range(size):
            fx = x + 0.5
            gx = clamp01((fx - pad) / max(1.0, box))

            d_bg = sd_round_rect(fx, fy, cx, cy, hx, hy, rad)
            bg_cov = clamp01(0.5 - d_bg / aa)
            if bg_cov <= 0.0:
                continue

            ax = 128.0 + (fx - cx) / tu

            # Rich Apple-style diagonal gradient: Electric Cyan-Blue -> Royal Indigo
            t = clamp01(0.65 * gy + 0.35 * gx)
            # Subtle top specular glow
            glow = max(0.0, 1.0 - math.hypot((gx - 0.32) * 1.1, (gy - 0.15) * 1.4)) * 0.22
            br = clamp01((12.0 + t * 82.0) / 255.0 + glow)
            bg = clamp01((148.0 - t * 66.0) / 255.0 + glow * 0.85)
            bb = clamp01((255.0 - t * 18.0) / 255.0 + glow * 0.5)

            # Inner subtle rim highlight (1.5tu inside border)
            rim = clamp01(1.0 - abs(d_bg + 1.5 * tu) / max(1.0, 1.5 * tu)) * (1.0 - gy * 0.7) * 0.22
            br = clamp01(br + rim)
            bg = clamp01(bg + rim)
            bb = clamp01(bb + rim)

            # Back screen (translucent frosted glass card, top-left)
            d_back = sd_round_rect(ax, ay, 106.0, 102.0, 52.0, 37.0, 11.0)
            back_fill = clamp01(0.5 - (d_back * tu) / aa) * 0.30
            back_ring = clamp01((2.8 - abs(d_back)) * tu / max(1.0, 1.2 * tu)) * 0.72
            w_alpha = max(back_fill, back_ring)

            # Cut out behind front screen for crisp depth separation
            d_front_outer = sd_round_rect(ax, ay, 150.0, 144.0, 60.0, 43.0, 13.0)
            if d_front_outer < 4.0:
                cut = clamp01((d_front_outer + 2.0) * tu / max(1.0, 6.0 * tu))
                w_alpha *= cut

            # Drop shadow under front screen
            d_fshad = sd_round_rect(ax, ay - 6.0, 150.0, 144.0, 56.0, 39.0, 12.0)
            if d_fshad < 12.0:
                sh = clamp01(1.0 - max(0.0, d_fshad * tu) / max(1.0, 12.0 * tu))
                sh = sh * sh * 0.28
                br *= 1.0 - sh
                bg *= 1.0 - sh
                bb *= 1.0 - sh

            # Front primary screen (solid crisp white rounded display)
            d_front = sd_round_rect(ax, ay, 150.0, 144.0, 56.0, 39.0, 12.0)
            front_cov = clamp01(0.5 - (d_front * tu) / aa)

            # Stand pill under front screen
            d_stand = sd_round_rect(ax, ay, 150.0, 198.0, 22.0, 5.2, 5.2)
            stand_cov = clamp01(0.5 - (d_stand * tu) / aa) * 0.92

            fg = max(w_alpha, max(front_cov, stand_cov))

            # Crisp rounded cursor pointer inside the front screen
            bolt = 0.0
            if front_cov > 0.5 and size >= 24:
                db = sd_polygon(ax, ay, arrow_pts) - 1.8
                bolt = clamp01(0.5 - (db * tu) / aa)

            r = br * (1.0 - fg) + 1.0 * fg
            g = bg * (1.0 - fg) + 1.0 * fg
            b = bb * (1.0 - fg) + 1.0 * fg

            if bolt > 0.0:
                # Accent #0066EE inside white screen
                r = r * (1.0 - bolt) + (0.0 / 255.0) * bolt
                g = g * (1.0 - bolt) + (108.0 / 255.0) * bolt
                b = b * (1.0 - bolt) + (245.0 / 255.0) * bolt

            idx = (y * size + x) * 4
            out[idx + 0] = int(clamp01(r) * 255.0 + 0.5)
            out[idx + 1] = int(clamp01(g) * 255.0 + 0.5)
            out[idx + 2] = int(clamp01(b) * 255.0 + 0.5)
            out[idx + 3] = int(clamp01(bg_cov) * 255.0 + 0.5)

    return bytes(out)


def encode_png(w: int, h: int, rgba: bytes) -> bytes:
    def chunk(tag: bytes, data: bytes) -> bytes:
        crc = zlib.crc32(tag + data) & 0xFFFFFFFF
        return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", crc)

    raw = bytearray()
    stride = w * 4
    for y in range(h):
        raw.append(0)  # filter type 0
        raw.extend(rgba[y * stride : (y + 1) * stride])

    ihdr = struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0)
    comp = zlib.compress(bytes(raw), 9)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr) + chunk(b"IDAT", comp) + chunk(b"IEND", b"")


def encode_bmp_ico_entry(size: int, rgba: bytes) -> bytes:
    """32-bit BGRA bottom-up DIB + 1-bit AND mask (classic Win32 compatibility for 16..64px)."""
    bih = struct.pack("<IIIHHIIIIII", 40, size, size * 2, 1, 32, 0, size * size * 4, 0, 0, 0, 0)
    xor_buf = bytearray(size * size * 4)
    mask_row_bytes = ((size + 31) // 32) * 4
    and_buf = bytearray(mask_row_bytes * size)

    for y in range(size):
        src_y = size - 1 - y
        for x in range(size):
            si = (src_y * size + x) * 4
            di = (y * size + x) * 4
            r, g, b, a = rgba[si], rgba[si + 1], rgba[si + 2], rgba[si + 3]
            xor_buf[di + 0] = b
            xor_buf[di + 1] = g
            xor_buf[di + 2] = r
            xor_buf[di + 3] = a
            if a == 0:
                and_buf[y * mask_row_bytes + (x >> 3)] |= 0x80 >> (x & 7)

    return bih + bytes(xor_buf) + bytes(and_buf)


def build_ico(sizes):
    entries = []
    for sz in sizes:
        rgba = render_icon_rgba(sz)
        if sz >= 256:
            blob = encode_png(sz, sz, rgba)
        else:
            blob = encode_bmp_ico_entry(sz, rgba)
        entries.append((sz, blob))

    header = struct.pack("<HHH", 0, 1, len(entries))
    offset = 6 + 16 * len(entries)
    dir_bytes = bytearray()
    payload = bytearray()
    for sz, blob in entries:
        b_sz = 0 if sz >= 256 else sz
        dir_bytes.extend(struct.pack("<BBBBHHII", b_sz, b_sz, 0, 0, 1, 32, len(blob), offset))
        payload.extend(blob)
        offset += len(blob)

    return header + bytes(dir_bytes) + bytes(payload), entries


def build_grp_icon_resource(entries) -> bytes:
    """GRPICONDIR resource payload (RT_GROUP_ICON = 14)."""
    out = bytearray(struct.pack("<HHH", 0, 1, len(entries)))
    for i, (sz, blob) in enumerate(entries, start=1):
        b_sz = 0 if sz >= 256 else sz
        # GRPICONDIRENTRY ends with uint16 nID (14 bytes total, packed)
        out.extend(struct.pack("<BBBBHHIH", b_sz, b_sz, 0, 0, 1, 32, len(blob), i))
    return bytes(out)


def build_coff_syso(entries) -> bytes:
    """Build a valid x86_64 Windows COFF (.syso) containing .rsrc section for Go's PE linker."""
    # Resource items: RT_ICON (type 3) IDs 1..N, and RT_GROUP_ICON (type 14) ID 1
    rt_icons = [(i + 1, blob) for i, (_, blob) in enumerate(entries)]
    grp_blob = build_grp_icon_resource(entries)

    # Layout .rsrc section:
    #   Level 1 root dir (16B) + 2 entries (type 3, type 14) (16B) = 32B
    #   Level 2 dir for type 3: 16B + N*8B
    #   Level 2 dir for type 14: 16B + 1*8B = 24B
    #   Level 3 language dirs (N + 1 dirs, each 16B + 8B = 24B)
    #   IMAGE_RESOURCE_DATA_ENTRY array ((N + 1) * 16B)
    #   Raw resource payloads (8-byte aligned)
    n = len(rt_icons)
    total_leafs = n + 1

    off_root = 0
    off_t3 = off_root + 16 + 2 * 8
    off_t14 = off_t3 + 16 + n * 8
    off_langs = off_t14 + 16 + 1 * 8
    off_data_entries = off_langs + total_leafs * 24
    off_blobs = (off_data_entries + total_leafs * 16 + 7) & ~7

    rsrc = bytearray(off_blobs)

    def put_dir(pos: int, id_entries):
        struct.pack_into("<IIHHHH", rsrc, pos, 0, 0, 0, 0, 0, len(id_entries))
        p = pos + 16
        for eid, target, is_dir in id_entries:
            val = (target | 0x80000000) if is_dir else target
            struct.pack_into("<II", rsrc, p, eid, val)
            p += 8

    # Root: Type 3 (RT_ICON) and Type 14 (RT_GROUP_ICON), sorted by ID
    put_dir(off_root, [(3, off_t3, True), (14, off_t14, True)])

    # Type 3 -> IDs 1..n
    t3_list = []
    for idx in range(n):
        lang_off = off_langs + idx * 24
        t3_list.append((idx + 1, lang_off, True))
    put_dir(off_t3, t3_list)

    # Type 14 -> ID 1 (AppIcon)
    put_dir(off_t14, [(1, off_langs + n * 24, True)])

    # Language dirs (0x0409 = en-US / neutral standard) & Data entries
    all_blobs = [blob for _, blob in rt_icons] + [grp_blob]
    reloc_offsets = []

    for idx, blob in enumerate(all_blobs):
        lang_off = off_langs + idx * 24
        de_off = off_data_entries + idx * 16
        put_dir(lang_off, [(0x0409, de_off, False)])

        # Align payload to 8 bytes
        while len(rsrc) % 8 != 0:
            rsrc.append(0)
        data_rva_off = len(rsrc)
        rsrc.extend(blob)

        # IMAGE_RESOURCE_DATA_ENTRY: OffsetToData, Size, CodePage, Reserved
        struct.pack_into("<IIII", rsrc, de_off, data_rva_off, len(blob), 0, 0)
        reloc_offsets.append(de_off)  # OffsetToData needs ADDR32NB relocation!

    while len(rsrc) % 8 != 0:
        rsrc.append(0)

    # Build COFF Header + 1 Section Header (.rsrc) + Section Data + Relocations + Symbol Table + String Table
    # IMAGE_FILE_HEADER (20B): Machine=0x8664 (AMD64), NumberOfSections=1, TimeDateStamp=0,
    # PointerToSymbolTable, NumberOfSymbols=1, SizeOfOptionalHeader=0, Characteristics=0
    sec_hdr_size = 40
    coff_hdr_size = 20
    raw_ptr = coff_hdr_size + sec_hdr_size
    reloc_ptr = raw_ptr + len(rsrc)
    num_relocs = len(reloc_offsets)
    symtab_ptr = reloc_ptr + num_relocs * 10

    coff_hdr = struct.pack("<HHIIIHH", 0x8664, 1, 0, symtab_ptr, 1, 0, 0)

    # IMAGE_SECTION_HEADER (40B): Name=".rsrc\0\0\0", VirtualSize=0, VirtualAddress=0,
    # SizeOfRawData, PointerToRawData, PointerToRelocations, PointerToLinenumbers=0,
    # NumberOfRelocations, NumberOfLinenumbers=0, Characteristics=0x40000040 (INITIALIZED_DATA | MEM_READ)
    sec_hdr = struct.pack(
        "<8sIIIIIIHHI",
        b".rsrc\x00\x00\x00",
        0,
        0,
        len(rsrc),
        raw_ptr,
        reloc_ptr,
        0,
        num_relocs,
        0,
        0x40000040,
    )

    # IMAGE_RELOCATION (10B each): VirtualAddress, SymbolTableIndex=0, Type=0x0003 (IMAGE_REL_AMD64_ADDR32NB)
    relocs = bytearray()
    for roff in reloc_offsets:
        relocs.extend(struct.pack("<IIH", roff, 0, 0x0003))

    # 1 COFF Symbol (18B): Name=".rsrc\0\0\0", Value=0, SectionNumber=1, Type=0, StorageClass=3 (STATIC), Aux=0
    symtab = struct.pack("<8sIhHBB", b".rsrc\x00\x00\x00", 0, 1, 0, 3, 0)
    # Empty COFF String Table (4B length = 4)
    strtab = struct.pack("<I", 4)

    return coff_hdr + sec_hdr + bytes(rsrc) + bytes(relocs) + symtab + strtab


def build_icns(icns_path: str) -> bytes:
    """Build an Apple Retina .icns with full @1x/@2x tiers (16..1024px), preferring /usr/bin/iconutil."""
    png_cache = {}
    for sz in (16, 32, 64, 128, 256, 512):
        png_cache[sz] = encode_png(sz, sz, render_icon_rgba(sz))

    if shutil.which("iconutil"):
        with tempfile.TemporaryDirectory() as tmp:
            iconset = os.path.join(tmp, "AppIcon.iconset")
            os.makedirs(iconset, exist_ok=True)
            pairs = [
                ("icon_16x16.png", 16),
                ("icon_16x16@2x.png", 32),
                ("icon_32x32.png", 32),
                ("icon_32x32@2x.png", 64),
                ("icon_128x128.png", 128),
                ("icon_128x128@2x.png", 256),
                ("icon_256x256.png", 256),
                ("icon_256x256@2x.png", 512),
                ("icon_512x512.png", 512),
            ]
            for fname, sz in pairs:
                with open(os.path.join(iconset, fname), "wb") as f:
                    f.write(png_cache[sz])
            p1024 = os.path.join(iconset, "icon_512x512@2x.png")
            if shutil.which("sips"):
                subprocess.run(
                    ["sips", "-z", "1024", "1024", os.path.join(iconset, "icon_512x512.png"), "--out", p1024],
                    stdout=subprocess.DEVNULL,
                    stderr=subprocess.DEVNULL,
                    check=False,
                )
            if not os.path.exists(p1024):
                with open(p1024, "wb") as f:
                    f.write(encode_png(1024, 1024, render_icon_rgba(1024)))
            res = subprocess.run(["iconutil", "-c", "icns", iconset, "-o", icns_path], capture_output=True)
            if res.returncode == 0 and os.path.exists(icns_path):
                with open(icns_path, "rb") as f:
                    return f.read()

    # Pure-Python fallback (includes standard + @2x Retina OSTypes)
    specs = [
        (b"icp4", 16),
        (b"ic11", 32),
        (b"icp5", 32),
        (b"ic12", 64),
        (b"ic07", 128),
        (b"ic13", 256),
        (b"ic08", 256),
        (b"ic14", 512),
        (b"ic09", 512),
    ]
    chunks = bytearray()
    for ostype, sz in specs:
        png = png_cache[sz]
        chunks.extend(ostype)
        chunks.extend(struct.pack(">I", 8 + len(png)))
        chunks.extend(png)
    data = b"icns" + struct.pack(">I", 8 + len(chunks)) + bytes(chunks)
    with open(icns_path, "wb") as f:
        f.write(data)
    return data


def main():
    root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    assets_dir = os.path.join(root, "assets")
    os.makedirs(assets_dir, exist_ok=True)

    ico_bytes, entries = build_ico([16, 32, 48, 64, 256])
    ico_path = os.path.join(assets_dir, "app.ico")
    with open(ico_path, "wb") as f:
        f.write(ico_bytes)

    syso_bytes = build_coff_syso(entries)
    syso_path = os.path.join(root, "rsrc_windows_amd64.syso")
    with open(syso_path, "wb") as f:
        f.write(syso_bytes)

    icns_path = os.path.join(assets_dir, "AppIcon.icns")
    icns_bytes = build_icns(icns_path)

    png_path = os.path.join(assets_dir, "icon.png")
    with open(png_path, "wb") as f:
        f.write(encode_png(256, 256, render_icon_rgba(256)))

    print(
        f"generated {ico_path} ({len(ico_bytes)} B), "
        f"{syso_path} ({len(syso_bytes)} B), "
        f"{icns_path} ({len(icns_bytes)} B), "
        f"{png_path}"
    )


if __name__ == "__main__":
    main()
