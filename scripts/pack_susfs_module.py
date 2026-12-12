#!/usr/bin/env python3
"""Pack the SUSFS guard LKMs of a kernelsu-next-susfs build into a KernelSU module zip.

  pack_susfs_module.py --ko-dir DIR --cli KSU_SUSFS --version V --out FILE.zip [--arch x86_64|aarch64] [--source TEXT]
  pack_susfs_module.py --kernel RELEASE=FILE.ko ... --cli KSU_SUSFS --version V --out FILE.zip --arch aarch64

With --ko-dir, DIR holds one <target-id>_..._susfs_guard_lkm.ko per target of the arch's targets
json (.github/avd-targets.json for x86_64, .github/avd-targets-arm64.json for aarch64). With
--kernel, explicit RELEASE=PATH pairs are packed directly (useful for local single-AVD builds).
KSU_SUSFS is the matching-arch ksu_susfs from scripts/build_ksu_susfs.sh; the module installs it
as /data/adb/ksu/bin/ksu_susfs.
Standard library only; the output is reproducible (fixed timestamps, sorted entries).
"""
import argparse
import json
import re
import sys
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
MODULE_ID = "susfs_guard_lkm_avd"
SCRIPTS = ("customize.sh", "load.sh", "run-hooks.sh", "post-fs-data.sh", "service.sh", "uninstall.sh")
EPOCH = (1980, 1, 1, 0, 0, 0)


def version_code(v):
    """v3.4.2 -> 30402000, v3.4.2-110-g2eed7e95 -> 30402110 (git describe distance in the
    last three digits, so later commits on the same base sort higher)."""
    m = re.fullmatch(r"v(\d+)\.(\d+)\.(\d+)(?:-(\d+)-g[0-9a-f]+)?", v)
    if not m:
        sys.exit(f"unexpected version {v!r}: want vX.Y.Z or vX.Y.Z-N-gHASH")
    major, minor, patch, n = (int(x or 0) for x in m.groups())
    if minor > 99 or patch > 99 or n > 999:
        sys.exit(f"version {v!r} does not fit the versionCode scheme")
    return major * 10_000_000 + minor * 100_000 + patch * 1_000 + n


def add(z, name, data, mode=0o644):
    info = zipfile.ZipInfo(name, EPOCH)
    info.external_attr = (0o100000 | mode) << 16
    info.compress_type = zipfile.ZIP_DEFLATED
    z.writestr(info, data)


ARCH_SPEC = {
    "x86_64":  {"elf_machine": 62,  "ksu_arch": "x64",   "display": "x86_64", "targets": "avd-targets.json"},
    "aarch64": {"elf_machine": 183, "ksu_arch": "arm64", "display": "arm64",  "targets": "avd-targets-arm64.json"},
}


def normalize_arch(raw):
    if raw in ("x86_64", "x64"):
        return "x86_64"
    if raw in ("aarch64", "arm64", "arm64-v8a"):
        return "aarch64"
    sys.exit(f"unsupported --arch {raw!r} (use x86_64 or aarch64)")


def check_elf(data, arch, label):
    want = ARCH_SPEC[arch]["elf_machine"]
    if data[:6] != b"\x7fELF\x02\x01" or int.from_bytes(data[18:20], "little") != want:
        sys.exit(f"{label} is not a {arch} ELF (want e_machine {want})")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--ko-dir", help="directory with <target-id>_..._susfs_guard_lkm.ko files")
    ap.add_argument("--kernel", action="append", default=[], metavar="RELEASE=PATH",
                    help="pack an explicit kernel release and .ko file (repeatable; skips --ko-dir)")
    ap.add_argument("--arch", default="x86_64", help="target architecture: x86_64 (default) or aarch64")
    ap.add_argument("--cli", required=True, help="matching-arch ksu_susfs (scripts/build_ksu_susfs.sh)")
    ap.add_argument("--version", required=True, help="release version, e.g. v3.4.2-110-g2eed7e95")
    ap.add_argument("--out", required=True)
    ap.add_argument("--targets", help="targets json (defaults by --arch)")
    ap.add_argument("--source", default="", help="provenance line(s) for SOURCES.txt")
    a = ap.parse_args()

    arch = normalize_arch(a.arch)
    spec = ARCH_SPEC[arch]
    if not a.ko_dir and not a.kernel:
        sys.exit("pass --ko-dir DIR or at least one --kernel RELEASE=PATH")

    files, kos_lines, label_list = {}, [], []
    if a.kernel:
        for i, item in enumerate(a.kernel):
            if "=" not in item:
                sys.exit(f"--kernel expects RELEASE=PATH, got {item!r}")
            rel, path = item.split("=", 1)
            p = Path(path)
            data = p.read_bytes()
            check_elf(data, arch, str(p))
            name = f"k{i}-{p.stem}.ko" if not p.name.endswith(".ko") else p.name
            if f"lib/{name}" in files:
                name = f"k{i}-{name}"
            files[f"lib/{name}"] = data
            kos_lines.append(f"{rel} {name}\n")
            label_list.append(rel)
    else:
        targets_path = Path(a.targets) if a.targets else (ROOT / ".github" / spec["targets"])
        targets = [t for t in json.loads(targets_path.read_text(encoding="utf-8"))["targets"]
                   if normalize_arch(t.get("arch", "x86_64")) == arch]
        kos = sorted(Path(a.ko_dir).glob("*_susfs_guard_lkm.ko"))
        missing = []
        for t in targets:
            found = [p for p in kos if p.name.startswith(t["id"] + "_")]
            if len(found) != 1:
                missing.append(f"{t['id']} ({len(found)} matches)")
                continue
            data = found[0].read_bytes()
            check_elf(data, arch, str(found[0]))
            name = f"{t['id']}.ko"
            files[f"lib/{name}"] = data
            kos_lines.append(f"{t['kernel_release']} {name}\n")
            label_list.append(t["label"])
        if missing:
            sys.exit(f"need exactly one *_susfs_guard_lkm.ko per target in {a.ko_dir}; bad: {', '.join(missing)}")

    cli = Path(a.cli).read_bytes()
    check_elf(cli, arch, a.cli)

    labels = ", ".join(label_list)
    prop = (f"id={MODULE_ID}\n"
            f"name=SUSFS guard LKM (AVD {spec['display']})\n"
            f"version={a.version}\n"
            f"versionCode={version_code(a.version)}\n"
            "author=leemikepop/avd-kernelsu-x86_64\n"
            "description=Not loaded yet. Loads the SUSFS guard LKM built for this AVD's exact kernel "
            "at every boot (kernelsu-next-susfs preview) and installs the ksu_susfs command-line tool. "
            "Sets no rules.\n")
    sources = (f"SUSFS guard LKM module ({arch}), kernelsu-next-susfs {a.version}\n"
               f"Kernels: {labels}\n"
               "lib/*.ko: GPL-2.0-only, the SUSFS guard LKM of https://github.com/inforcqb/susfs4ksu-lkm as "
               "carried in KernelSU-Next kernel/susfs, built per AVD kernel (see the Built from line).\n"
               "Scripts: Apache-2.0, from "
               "https://github.com/leemikepop/avd-kernelsu-x86_64/tree/main/susfs-module\n"
               "bin/ksu_susfs: GPL-3.0, the unmodified ksu_susfs of simonpunk/susfs4ksu "
               f"6937dd3a4e84b01159949e737cb0d1c448f105f0, built for {arch}. Source and license: "
               "https://github.com/leemikepop/avd-kernelsu-x86_64/tree/main/third_party/ksu_susfs\n"
               + (a.source.rstrip("\n") + "\n" if a.source else ""))

    out = Path(a.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(out, "w") as z:
        add(z, "module.prop", prop)
        add(z, "arch", spec["ksu_arch"] + "\n")
        add(z, "kos", "".join(kos_lines))
        add(z, "skip_mount", "")
        add(z, "SOURCES.txt", sources)
        for s in SCRIPTS:
            text = (ROOT / "susfs-module" / s).read_text(encoding="utf-8").replace("\r\n", "\n")
            add(z, s, text, 0o755)
        add(z, "bin/ksu_susfs", cli, 0o755)
        for name in sorted(files):
            add(z, name, files[name])
    print(f"{out}: {arch}, {len(files)} kernels, versionCode {version_code(a.version)}")


if __name__ == "__main__":
    main()
