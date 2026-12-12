#!/usr/bin/env bash
# Build the vendored ksu_susfs (third_party/ksu_susfs) for x86_64 or arm64 Android.
#   build_ksu_susfs.sh <android-ndk-dir> <out-file> [x86_64|aarch64]
#   build_ksu_susfs.sh --docker <out-file> [x86_64|aarch64]
# Same compiler flags as upstream's Android.mk, plus 16 KB LOAD alignment: the 16 KB page-size
# images (API 35/36.0 _ps16k, 37.1, 37.2) cannot exec an ELF aligned to 4 KB. Fails if any LOAD
# segment ends up below 16 KB or the ELF machine does not match the requested architecture.
# With --docker, builds inside the pinned Android NDK r29 container (docker/Dockerfile.android-ndk,
# or $NDK_DOCKER_IMAGE) so local macOS/Linux builds match CI/CD without a host NDK.
set -euo pipefail
[ $# -ge 2 ] && [ $# -le 3 ] || { sed -n '2,4p' "$0"; exit 2; }

ROOT=$(cd "$(dirname "$0")/.." && pwd)
if [ "$1" = --docker ]; then
  OUT=$2; ARCH=${3:-x86_64}
  IMAGE=${NDK_DOCKER_IMAGE:-avd-ksu-ndk:r29}
  OUT_DIR=$(mkdir -p "$(dirname "$OUT")" && cd "$(dirname "$OUT")" && pwd)
  OUT_BASE=$(basename "$OUT")
  winpath() { if command -v cygpath >/dev/null; then cygpath -w "$1"; else echo "$1"; fi; }
  export MSYS_NO_PATHCONV=1
  if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
    echo "== building NDK container $IMAGE (docker/Dockerfile.android-ndk)"
    docker build --platform linux/amd64 -f "$ROOT/docker/Dockerfile.android-ndk" -t "$IMAGE" "$ROOT"
  fi
  exec docker run --rm --platform linux/amd64 \
    -v "$(winpath "$ROOT"):/src:ro" \
    -v "$(winpath "$OUT_DIR"):/out" \
    "$IMAGE" bash /src/scripts/build_ksu_susfs.sh /opt/android-ndk "/out/$OUT_BASE" "$ARCH"
fi

NDK=$1; OUT=$2; ARCH=${3:-x86_64}
case "$ARCH" in
  x86_64|x64)             ARCH=x86_64;  TARGET=x86_64-linux-android26;  ELF_MACHINE="Advanced Micro Devices X86-64" ;;
  aarch64|arm64|arm64-v8a) ARCH=aarch64; TARGET=aarch64-linux-android26; ELF_MACHINE="AArch64" ;;
  *) echo "unsupported arch '$ARCH' (use x86_64 or aarch64)" >&2; exit 2 ;;
esac
SRC=$(cd "$(dirname "$0")/../third_party/ksu_susfs" && pwd)

BIN=
for host in darwin-arm64 darwin-x86_64 linux-x86_64 windows-x86_64; do
  [ -d "$NDK/toolchains/llvm/prebuilt/$host/bin" ] && BIN=$NDK/toolchains/llvm/prebuilt/$host/bin && break
done
[ -n "$BIN" ] || { echo "no LLVM toolchain under $NDK/toolchains/llvm/prebuilt" >&2; exit 1; }
EXE=; [ -e "$BIN/clang.exe" ] && EXE=.exe
# API 26 like ksuinit: the AVDs this serves are API 33+, nothing newer is needed.
CC=("$BIN/clang$EXE" --target="$TARGET")
READELF=$BIN/llvm-readelf$EXE

mkdir -p "$(dirname "$OUT")"
"${CC[@]}" -I"$SRC/includes" -O3 -fstack-protector-strong -D_FORTIFY_SOURCE=2 -fPIE -pie \
  -flto=thin -ffunction-sections -fdata-sections -fvisibility=hidden \
  -Wl,--gc-sections -Wl,-z,max-page-size=16384 -s \
  -o "$OUT" "$SRC"/*.c "$SRC"/features/*.c

hdr=$("$READELF" -h "$OUT")
echo "$hdr" | grep -q "Machine:.*$ELF_MACHINE" || { echo "$OUT: unexpected ELF machine (want $ELF_MACHINE)" >&2; exit 1; }
aligns=$("$READELF" -lW "$OUT" | awk '$1 == "LOAD" { print $NF }')
[ -n "$aligns" ] || { echo "no LOAD segments in $OUT" >&2; exit 1; }
for a in $aligns; do
  [ $((a)) -ge 16384 ] || { echo "$OUT: LOAD align $a < 16 KB" >&2; exit 1; }
done
echo "$OUT: $ARCH ksu_susfs, LOAD segments aligned to $(echo $aligns | tr '\n' ' ')"
