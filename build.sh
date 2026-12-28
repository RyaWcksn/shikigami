#!/usr/bin/env bash
# Builds release archives into dist/: ./build.sh linux | windows | all (default)
#   linux:   needs the dev files of Wayland, X11, xkbcommon and EGL (package names: .github/workflows/release.yml); output shikigami-linux.tar.gz
#   windows: needs a Windows C cross-compiler (onnxruntime_go uses cgo), either
#            sudo pacman -S mingw-w64-gcc   (default CC)
#            or Zig: CC="zig cc -target x86_64-windows-gnu" ./build.sh windows
# The app is one file per platform: the model and ONNX Runtime are embedded (see ort_*.go).
set -euo pipefail
cd "$(dirname "$0")"

ORT_VERSION=1.32.0 # >= 1.31 (onnxruntime_go v1.38 needs C API v31)
DL=dist/.cache
mkdir -p "$DL" lib third_party

# fetch <archive> <path of the library inside it> <name in lib/>: download ONNX Runtime once, with its licenses.
fetch() {
  [ -f "lib/$3" ] && return
  curl -fsSL "https://github.com/microsoft/onnxruntime/releases/download/v$ORT_VERSION/$1" -o "$DL/$1"
  rm -rf "$DL/x" && mkdir "$DL/x"
  case "$1" in
    *.tgz) tar -xzf "$DL/$1" -C "$DL/x" ;;
    *) 7z x -y -o"$DL/x" "$DL/$1" >/dev/null ;;
  esac
  cp "$DL"/x/*/"$2" "lib/$3"
  cp "$DL"/x/*/LICENSE third_party/onnxruntime-LICENSE.txt
  cp "$DL"/x/*/ThirdPartyNotices.txt third_party/onnxruntime-ThirdPartyNotices.txt
}

# pack <folder>: add the README and licenses next to the app.
pack() {
  cp README.md LICENSE third_party/* "dist/$1/"
}

linux() {
  fetch "onnxruntime-linux-x64-$ORT_VERSION.tgz" "lib/libonnxruntime.so.$ORT_VERSION" libonnxruntime.so
  rm -rf dist/shikigami-linux && mkdir -p dist/shikigami-linux
  go build -tags novulkan -trimpath -ldflags "-s -w" -o dist/shikigami-linux/shikigami .
  pack shikigami-linux
  tar -czf dist/shikigami-linux.tar.gz -C dist shikigami-linux
}

windows() {
  fetch "onnxruntime-win-x64-$ORT_VERSION.zip" lib/onnxruntime.dll onnxruntime.dll
  rm -rf dist/shikigami-windows && mkdir -p dist/shikigami-windows
  # windowsgui + --subsystem: no console window behind the app (the second is needed with Zig's linker).
  GOOS=windows GOARCH=amd64 CGO_ENABLED=1 CC="${CC:-x86_64-w64-mingw32-gcc}" go build -trimpath \
    -ldflags "-s -w -H windowsgui -extldflags=-Wl,--subsystem,windows" -o "dist/shikigami-windows/Shikigami.exe" .
  pack shikigami-windows
  rm -f dist/shikigami-windows.zip && (cd dist && 7z a -tzip shikigami-windows.zip shikigami-windows >/dev/null)
}

case "${1:-all}" in
  linux) linux ;;
  windows) windows ;;
  all) linux; windows ;;
  *) echo "usage: $0 [linux|windows|all]" >&2; exit 2 ;;
esac
ls -la dist/*.tar.gz dist/*.zip 2>/dev/null
