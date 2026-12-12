#!/usr/bin/env bash
# Host-side driver (CI and local): resolve a target, then build kernelsu.ko in the DDK container.
# Usage: scripts/build-target.sh <target-id> <kernelsu|kernelsu-next|kernelsu-next-susfs> <ksu-repo-dir> <ksu-ref> <work-dir>
# Env:   KERNEL_RANCHU=/path/to/kernel-ranchu  resolve from a local kernel-ranchu instead of avd-targets*.json
#        DOCKER_PLATFORM=linux/amd64           override container platform (auto-set on arm64 hosts)
# Output: <work-dir>/<target-id>/out-<variant>/kernelsu.ko, plus susfs_guard_lkm.ko for
#         kernelsu-next-susfs
set -euo pipefail
TARGET=$1; VARIANT=$2; KSU_REPO=$3; KSU_REF=$4; WORK=$5
ROOT=$(cd "$(dirname "$0")/.." && pwd)
PY=${PYTHON:-python3}; "$PY" -c pass 2>/dev/null || PY=python
# Docker Desktop on Windows (Git Bash) needs Windows paths and no MSYS path mangling.
winpath() { if command -v cygpath >/dev/null; then cygpath -w "$1"; else echo "$1"; fi; }
export MSYS_NO_PATHCONV=1

TDIR=$WORK/$TARGET; mkdir -p "$TDIR"
if [ -n "${KERNEL_RANCHU:-}" ]; then
  "$PY" -I "$(winpath "$ROOT/scripts/fetch_kernel_source.py")" \
    --kernel-ranchu "$(winpath "$KERNEL_RANCHU")" --target-id "$TARGET" --out "$(winpath "$TDIR")"
else
  "$PY" -I "$(winpath "$ROOT/scripts/fetch_kernel_source.py")" --target "$TARGET" --out "$(winpath "$TDIR")"
fi
# shellcheck disable=SC1090,SC1091
source <(tr -d '\r' < "$TDIR/target.env")
TARGET_ARCH=${TARGET_ARCH:-x86_64}
PVAR=PATCHES_$(echo "$VARIANT" | tr 'a-z-' 'A-Z_')
[ -n "${!PVAR+x}" ] || { echo "unknown variant $VARIANT"; exit 1; }
read -r -a PATCHES <<< "${!PVAR}"

DOCKER_ARGS=()
if [ -n "${DOCKER_PLATFORM:-}" ]; then
  DOCKER_ARGS+=(--platform "$DOCKER_PLATFORM")
elif [ "$(uname -m)" = arm64 ] || [ "$(uname -m)" = aarch64 ]; then
  # ghcr.io/ylarod/ddk-min ships linux/amd64 prebuilt Android clang toolchains.
  DOCKER_ARGS+=(--platform linux/amd64)
fi

echo "== $TARGET ($TARGET_ARCH) / $VARIANT @ $KSU_REF in $DDK_IMAGE (patches: ${PATCHES[*]:-none})"
SUSFS=0; [ "$VARIANT" = kernelsu-next-susfs ] && SUSFS=1
docker run --rm ${DOCKER_ARGS[@]+"${DOCKER_ARGS[@]}"} \
  -e KERNEL_RELEASE="$KERNEL_RELEASE" -e TARGET_ARCH="$TARGET_ARCH" -e BUILD_SUSFS="$SUSFS" \
  -v "$(winpath "$TDIR"):/in" \
  -v "$(winpath "$KSU_REPO"):/ksu:ro" \
  -v "$(winpath "$ROOT/patches"):/patches:ro" \
  -v "$(winpath "$ROOT/scripts/build-lkm.sh"):/build-lkm.sh:ro" \
  "$DDK_IMAGE" bash /build-lkm.sh "$SRC_TGZ" "$KSU_REF" "out-$VARIANT" ${PATCHES[@]+"${PATCHES[@]}"}

if [ "$TARGET_ARCH" = x86_64 ]; then
  # A kernel with the kCFI caller rewrite (6.2+) patches bytes in front of unchecked indirect
  # calls at load time; fail the build if any could be mistaken for a kCFI sequence.
  "$PY" -I "$(winpath "$ROOT/scripts/x86_icall_windows.py")" "$(winpath "$TDIR/out-$VARIANT/kernelsu.ko")"
  if [ "$SUSFS" = 1 ]; then
    # Unchecked calls only in SUSFS_ICALL's trampoline, checked calls only into the module's own callbacks.
    "$PY" -I "$(winpath "$ROOT/scripts/x86_icall_windows.py")" --trampoline susfs_icall8 \
      --allow init_module,susfs_layers_down,susfs_tw_func,susfs_watch_freeing \
      "$(winpath "$TDIR/out-$VARIANT/susfs_guard_lkm.ko")"
  fi
else
  # Sanity-check ELF64 little-endian AArch64 (e_machine 183) on every built arm64 module.
  ELF_FILES=("$(winpath "$TDIR/out-$VARIANT/kernelsu.ko")")
  if [ "$SUSFS" = 1 ]; then
    ELF_FILES+=("$(winpath "$TDIR/out-$VARIANT/susfs_guard_lkm.ko")")
  fi
  "$PY" -I -c '
import sys
from pathlib import Path
for p in sys.argv[1:]:
    b = Path(p).read_bytes()
    if b[:6] != b"\x7fELF\x02\x01" or int.from_bytes(b[18:20], "little") != 183:
        sys.exit(f"{p}: not an AArch64 ELF")
    print(f"ok AArch64 ELF: {p} ({len(b)} bytes)")
' "${ELF_FILES[@]}"
fi
