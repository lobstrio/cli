#!/bin/sh
# Builds lobstr for every platform into dist/, with the list of checksums the installer checks.
#
#   scripts/build.sh 0.1.0
set -eu

VERSION="${1:?a version, as 0.1.0}"
cd "$(dirname "$0")/.."
mkdir -p dist
rm -f dist/lobstr-* dist/SHA256SUMS

for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do
  os="${target%/*}"
  arch="${target#*/}"
  out="dist/lobstr-$os-$arch"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$out" .
  printf '%s  %s\n' "$out" "$(du -h "$out" | awk '{print $1}')"
done

cd dist
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum lobstr-* > SHA256SUMS
else
  shasum -a 256 lobstr-* > SHA256SUMS
fi
cat SHA256SUMS
