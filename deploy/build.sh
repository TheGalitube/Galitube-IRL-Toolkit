#!/bin/sh
# Builds release packages into dist/. Only needs Go.
set -eu
cd "$(dirname "$0")/.."
VERSION="${1:-dev}"
export CGO_ENABLED=0 GOOS=linux COPYFILE_DISABLE=1
rm -rf dist
build() {
  tmp="dist/tmp"
  mkdir -p "$tmp"
  GOARCH="$1" GOARM="${2:-}" go build -buildvcs=false -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$tmp/galirl" ./cmd/galirl
  cp -R deploy/galirl.service LICENSE LICENSES LICENSES.md README.md "$tmp/"
  tar -C "$tmp" --no-xattrs -czf "dist/galirl-linux-$1.tar.gz" galirl galirl.service LICENSE LICENSES LICENSES.md README.md
  rm -rf "$tmp"
}
build arm64
build arm 6 # runs on every 32-bit Pi
build amd64
cd dist
if command -v sha256sum >/dev/null; then sha256sum ./*.tar.gz; else shasum -a 256 ./*.tar.gz; fi | sed 's|\./||' >SHA256SUMS
cat SHA256SUMS
