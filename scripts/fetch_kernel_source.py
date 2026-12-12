#!/usr/bin/env python3
"""Resolve one AVD target to its exact kernel source.

Steps (no device, no full image download):
  1. Range-read `kernel-ranchu` out of the Google system image zip.
  2. Check its version string against the target's kernel_release / build_id.
  3. Read the ci.android.com manifest for that Build ID and take the kernel/common revision.
  4. Download that revision as a gitiles tarball.

Outputs in --out: kernel-ranchu, manifest.xml, common-<sha>.tar.gz, target.env
(target.env is shell-sourceable: TARGET_ID, TARGET_ARCH, KMI, BUILD_ID, COMMON_SHA, SRC_TGZ,
 DDK_IMAGE, PATCHES_KERNELSU, PATCHES_KERNELSU_NEXT, PATCHES_KERNELSU_NEXT_SUSFS).
"""
import argparse
import io
import json
import re
import shutil
import struct
import sys
import time
import urllib.request
import xml.etree.ElementTree as ET
import zipfile
import zlib
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TARGETS = ROOT / ".github" / "avd-targets.json"
TARGETS_ARM64 = ROOT / ".github" / "avd-targets-arm64.json"
MANIFEST_URLS = {
    "x86_64": "https://ci.android.com/builds/submitted/{bid}/kernel_virt_x86_64/latest/raw/manifest_{bid}.xml",
    "aarch64": "https://ci.android.com/builds/submitted/{bid}/kernel_aarch64/latest/raw/manifest_{bid}.xml",
}
TARBALL_URL = "https://android.googlesource.com/kernel/common/+archive/{sha}.tar.gz"
UA = {"User-Agent": "avd-kernelsu-x86_64"}


def http_get(url, headers=None, retries=4):
    for i in range(retries):
        try:
            req = urllib.request.Request(url, headers={**UA, **(headers or {})})
            return urllib.request.urlopen(req, timeout=120)
        except Exception as e:  # noqa: BLE001 - network retry
            if i == retries - 1:
                raise
            print(f"  retry {url}: {e}", file=sys.stderr)
            time.sleep(5 * (i + 1))


class HttpRangeFile(io.RawIOBase):
    """Seekable read-only file over HTTP Range requests (enough for zipfile)."""

    def __init__(self, url):
        self.url, self.pos = url, 0
        with http_get(url, {"Range": "bytes=0-0"}) as r:
            cr = r.headers.get("Content-Range", "")
            if not cr.startswith("bytes "):
                raise RuntimeError(f"server does not support Range: {url}")
            self.size = int(cr.rsplit("/", 1)[1])

    def seekable(self):
        return True

    def readable(self):
        return True

    def tell(self):
        return self.pos

    def seek(self, off, whence=0):
        self.pos = {0: off, 1: self.pos + off, 2: self.size + off}[whence]
        return self.pos

    def readinto(self, b):
        if self.pos >= self.size or len(b) == 0:
            return 0
        end = min(self.pos + len(b), self.size) - 1
        with http_get(self.url, {"Range": f"bytes={self.pos}-{end}"}) as r:
            data = r.read()
        b[: len(data)] = data
        self.pos += len(data)
        return len(data)


def inspect_kernel(data: bytes) -> tuple[str, str]:
    """Return (arch, kernel_release) for an x86_64 bzImage or arm64 raw/gzipped Image."""
    if len(data) >= 0x210 and data[0x202:0x206] == b"HdrS":
        off = struct.unpack_from("<H", data, 0x20E)[0] + 0x200
        rel = data[off: data.index(b"\0", off)].decode().split(" ")[0]
        return "x86_64", rel
    raw = zlib.decompressobj(16 + zlib.MAX_WBITS).decompress(data) if data[:2] == b"\x1f\x8b" else data
    if len(raw) >= 64 and raw[56:60] == b"ARM\x64":
        m = re.search(rb"Linux version ([0-9]+\.[0-9]+\.[0-9]+[^\s\x00]*)", raw)
        if not m:
            raise ValueError("arm64 kernel banner not found")
        return "aarch64", m.group(1).decode()
    raise ValueError("unrecognized kernel image (neither x86_64 bzImage nor arm64 Image)")


def parse_kmi(rel: str) -> str:
    m = re.match(r"^(\d+\.\d+)\.\d+-(android\d+)-", rel)
    if not m:
        raise ValueError(f"cannot extract KMI from kernel release {rel!r}")
    return f"{m.group(2)}-{m.group(1)}"


def parse_build_id(rel: str) -> str:
    m = re.search(r"-ab(\d+)(?:-4k)?$", rel)
    if not m:
        raise ValueError(f"cannot extract build_id from kernel release {rel!r}")
    return m.group(1)


def load_target(tid, targets_path=None):
    paths = [Path(targets_path)] if targets_path else [p for p in (TARGETS, TARGETS_ARM64) if p.exists()]
    known = []
    for path in paths:
        cfg = json.loads(path.read_text(encoding="utf-8"))
        for t in cfg["targets"]:
            known.append(t["id"])
            if t["id"] == tid:
                return cfg, t
    sys.exit(f"unknown target {tid}; known: {known}")


def main():
    ap = argparse.ArgumentParser()
    src = ap.add_mutually_exclusive_group(required=True)
    src.add_argument("--target", help="target id from avd-targets.json or avd-targets-arm64.json")
    src.add_argument("--kernel-ranchu", type=Path, help="local kernel-ranchu file instead of downloading a probe image")
    ap.add_argument("--targets", type=Path, help="explicit targets json file")
    ap.add_argument("--target-id", default="", help="override TARGET_ID when using --kernel-ranchu")
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--skip-tarball", action="store_true", help="only resolve, do not download source")
    a = ap.parse_args()
    a.out.mkdir(parents=True, exist_ok=True)

    if a.kernel_ranchu:
        cfg_path = a.targets or (TARGETS_ARM64 if TARGETS_ARM64.exists() else TARGETS)
        cfg = json.loads(cfg_path.read_text(encoding="utf-8"))
        kernel = a.kernel_ranchu.read_bytes()
        (a.out / "kernel-ranchu").write_bytes(kernel)
        arch, rel = inspect_kernel(kernel)
        kmi = parse_kmi(rel)
        bid = parse_build_id(rel)
        tid = a.target_id or f"{'arm64' if arch == 'aarch64' else 'x86_64'}-{kmi}-ab{bid}{'-4k' if rel.endswith('-4k') else ''}"
        t = {"id": tid, "arch": arch, "kmi": kmi, "build_id": bid, "kernel_release": rel, "patches": {}}
        print(f"== local kernel-ranchu {a.kernel_ranchu}")
        print(f"   {arch} {rel} (KMI {kmi}, build {bid})")
    else:
        cfg, t = load_target(a.target, a.targets)
        arch = t.get("arch", "x86_64")
        url = cfg["image_base_url"] + t["probe_image"]
        print(f"== kernel-ranchu from {url}")
        with zipfile.ZipFile(io.BufferedReader(HttpRangeFile(url), 1 << 20)) as z:
            name = next(n for n in z.namelist() if n.endswith("/kernel-ranchu") or n == "kernel-ranchu")
            kernel = z.read(name)
        (a.out / "kernel-ranchu").write_bytes(kernel)
        got_arch, rel = inspect_kernel(kernel)
        print(f"   {got_arch} {rel}")
        if got_arch != arch:
            sys.exit(f"arch mismatch: image has {got_arch}, target expects {arch}")
        if rel != t["kernel_release"] or not (rel.endswith("-ab" + t["build_id"]) or rel.endswith("-ab" + t["build_id"] + "-4k")):
            sys.exit(f"kernel mismatch: image has {rel}, target expects {t['kernel_release']}")

    print(f"== manifest for build {t['build_id']} ({arch})")
    manifest = http_get(MANIFEST_URLS[arch].format(bid=t["build_id"])).read()
    (a.out / "manifest.xml").write_bytes(manifest)
    common = next(p for p in ET.fromstring(manifest).iter("project") if p.get("name") == "kernel/common")
    sha = common.get("revision")
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        sys.exit(f"unexpected kernel/common revision {sha!r}")
    if f"-g{sha[:12]}" not in rel:
        sys.exit(f"manifest revision {sha} does not match kernel release {rel}")
    print(f"   kernel/common {sha}")

    tgz = a.out / f"common-{sha}.tar.gz"
    if not a.skip_tarball and not tgz.exists():
        print(f"== source tarball {TARBALL_URL.format(sha=sha)}")
        tmp = tgz.with_suffix(".part")
        with http_get(TARBALL_URL.format(sha=sha)) as r, open(tmp, "wb") as f:
            shutil.copyfileobj(r, f, 1 << 20)
        tmp.rename(tgz)
        print(f"   {tgz.stat().st_size // (1 << 20)} MiB")

    env = {
        "TARGET_ID": t["id"], "TARGET_ARCH": arch, "KMI": t["kmi"], "BUILD_ID": t["build_id"],
        "KERNEL_RELEASE": rel, "COMMON_SHA": sha, "SRC_TGZ": tgz.name,
        "DDK_IMAGE": f"ghcr.io/ylarod/ddk-min:{t['kmi']}-{cfg['ddk_release']}",
    }
    for variant in ("kernelsu", "kernelsu-next", "kernelsu-next-susfs"):
        key = "PATCHES_" + variant.upper().replace("-", "_")
        env[key] = '"' + " ".join(t.get("patches", {}).get(variant, [])) + '"'
    (a.out / "target.env").write_text("".join(f"{k}={v}\n" for k, v in env.items()))
    print((a.out / "target.env").read_text())


if __name__ == "__main__":
    main()
