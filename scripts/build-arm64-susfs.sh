#!/usr/bin/env bash
# Containerized helper to build arm64 kernelsu.ko + susfs_guard_lkm.ko + ksu_susfs + module zip
# for kernelsu-next-susfs on macOS/Linux/CI (Docker only; no host Android NDK required).
#
# Examples:
#   scripts/build-arm64-susfs.sh --target arm64-a16-api36.0-6.6 --out dist-arm64
#   scripts/build-arm64-susfs.sh --kernel-ranchu "$ANDROID_SDK_ROOT/system-images/android-36/google_apis_playstore/arm64-v8a/kernel-ranchu" --out dist-arm64
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
PY=${PYTHON:-python3}; "$PY" -c pass 2>/dev/null || PY=python

TARGET=""
KERNEL_RANCHU=""
KSU_REPO=""
KSU_UPSTREAM="https://github.com/leemikepop/KernelSU-Next.git"
KSU_REF="susfs-x64-avd"
NDK="${ANDROID_NDK_HOME:-}"
CLI=""
SKIP_CLI=0
WORK=""
OUT=""

usage() {
  cat <<'EOF'
Usage: scripts/build-arm64-susfs.sh (--target <id> | --kernel-ranchu <path>) [options]

Options:
  --target <id>          target id from .github/avd-targets-arm64.json (e.g. arm64-a16-api36.0-6.6)
  --kernel-ranchu <path> local arm64 kernel-ranchu file from an installed Android SDK system image
  --ksu-repo <dir>       existing KernelSU-Next fork checkout (default: clone into work dir)
  --ksu-upstream <url>   git remote when cloning (default: https://github.com/leemikepop/KernelSU-Next.git)
  --ref <ref>            branch, tag, or commit to build (default: susfs-x64-avd)
  --ndk <dir>            host Android NDK root (default: build ksu_susfs inside Docker NDK container)
  --cli <path>           prebuilt arm64 ksu_susfs binary (skips NDK build)
  --skip-cli             only build kernelsu.ko and susfs_guard_lkm.ko (skip ksu_susfs & module zip)
  --work <dir>           working/cache directory (default: .work-arm64-susfs)
  --out <dir>            output directory for built assets (default: dist-arm64-susfs)
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --target)        TARGET=$2; shift 2 ;;
    --kernel-ranchu) KERNEL_RANCHU=$2; shift 2 ;;
    --ksu-repo)      KSU_REPO=$2; shift 2 ;;
    --ksu-upstream)  KSU_UPSTREAM=$2; shift 2 ;;
    --ref)           KSU_REF=$2; shift 2 ;;
    --ndk)           NDK=$2; shift 2 ;;
    --cli)           CLI=$2; shift 2 ;;
    --skip-cli)      SKIP_CLI=1; shift ;;
    --work)          WORK=$2; shift 2 ;;
    --out)           OUT=$2; shift 2 ;;
    -h|--help)       usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[ -n "$TARGET" ] || [ -n "$KERNEL_RANCHU" ] || { echo "pass --target or --kernel-ranchu" >&2; usage >&2; exit 2; }
WORK=${WORK:-"$ROOT/.work-arm64-susfs"}
OUT=${OUT:-"$ROOT/dist-arm64-susfs"}
mkdir -p "$WORK" "$OUT"

if [ -z "$KSU_REPO" ]; then
  KSU_REPO=$WORK/KernelSU-Next
  if [ ! -d "$KSU_REPO/.git" ]; then
    echo "== cloning $KSU_UPSTREAM ($KSU_REF)"
    git clone "$KSU_UPSTREAM" "$KSU_REPO"
  else
    echo "== updating $KSU_REPO"
    git -C "$KSU_REPO" fetch --all --tags
  fi
  git -C "$KSU_REPO" fetch -q --tags https://github.com/KernelSU-Next/KernelSU-Next
fi

if ! git -C "$KSU_REPO" rev-parse --verify "$KSU_REF^{commit}" >/dev/null 2>&1; then
  if git -C "$KSU_REPO" rev-parse --verify "origin/$KSU_REF^{commit}" >/dev/null 2>&1; then
    KSU_REF="origin/$KSU_REF"
  else
    echo "cannot resolve ref '$KSU_REF' in $KSU_REPO" >&2
    exit 1
  fi
fi

VER=v$(git -C "$KSU_REPO" describe --tags --always "$KSU_REF" | sed 's/^v//')
SHA=$(git -C "$KSU_REPO" rev-parse "$KSU_REF^{commit}")
echo "== version: $VER ($SHA)"

if [ -n "$KERNEL_RANCHU" ]; then
  TARGET=${TARGET:-local-arm64}
  KERNEL_RANCHU="$KERNEL_RANCHU" bash "$ROOT/scripts/build-target.sh" \
    "$TARGET" kernelsu-next-susfs "$KSU_REPO" "$SHA" "$WORK"
else
  bash "$ROOT/scripts/build-target.sh" \
    "$TARGET" kernelsu-next-susfs "$KSU_REPO" "$SHA" "$WORK"
fi

# shellcheck disable=SC1090,SC1091
source <(tr -d '\r' < "$WORK/$TARGET/target.env")
[ "${TARGET_ARCH:-}" = aarch64 ] || { echo "expected aarch64 kernel, got '${TARGET_ARCH:-unknown}'" >&2; exit 1; }

KO_OUT="$WORK/$TARGET/out-kernelsu-next-susfs"
cp "$KO_OUT/kernelsu.ko" "$OUT/${TARGET_ID}_kernelsu-next-susfs-${VER}_kernelsu.ko"
cp "$KO_OUT/susfs_guard_lkm.ko" "$OUT/${TARGET_ID}_kernelsu-next-susfs-${VER}_susfs_guard_lkm.ko"

# Emit a matching avd-targets-arm64.json for --assets-dir usage.
"$PY" -I - "$OUT/avd-targets-arm64.json" "$TARGET_ID" "$KMI" "$BUILD_ID" "$KERNEL_RELEASE" <<'PY'
import json, sys
from pathlib import Path
out, tid, kmi, bid, rel = sys.argv[1:]
Path(out).write_text(json.dumps({
    "targets": [{
        "id": tid,
        "arch": "aarch64",
        "label": f"ARM64 ({kmi})",
        "kmi": kmi,
        "build_id": bid,
        "kernel_release": rel,
    }]
}, indent=2) + "\n", encoding="utf-8")
PY

if [ "$SKIP_CLI" = 0 ] && [ -z "$CLI" ]; then
  CLI=$OUT/ksu_susfs-aarch64
  if [ -n "$NDK" ]; then
    bash "$ROOT/scripts/build_ksu_susfs.sh" "$NDK" "$CLI" aarch64
  else
    bash "$ROOT/scripts/build_ksu_susfs.sh" --docker "$CLI" aarch64
  fi
fi

if [ -n "$CLI" ]; then
  ZIP="$OUT/susfs_guard_lkm_avd-aarch64-${VER}.zip"
  "$PY" -I "$ROOT/scripts/pack_susfs_module.py" \
    --arch aarch64 \
    --kernel "${KERNEL_RELEASE}=${OUT}/${TARGET_ID}_kernelsu-next-susfs-${VER}_susfs_guard_lkm.ko" \
    --cli "$CLI" \
    --version "$VER" \
    --out "$ZIP" \
    --source "Built locally from $KSU_UPSTREAM@$SHA"
  echo "== packed $ZIP"
else
  echo "note: skipped ksu_susfs & module zip (--skip-cli)"
fi

echo "== done: $OUT"
ls -la "$OUT"
