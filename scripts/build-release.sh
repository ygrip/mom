#!/bin/sh
# Cross-compile one static mom binary per supported platform into dist/,
# with a SHA-256 checksum file the installers verify against.
#
# Usage: scripts/build-release.sh v1.2.3
set -eu

VERSION="${1:?usage: scripts/build-release.sh <version>}"
PLATFORMS="darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64"
LDFLAGS="-s -w -X mom/internal/version.released=$VERSION"

rm -rf dist
mkdir -p dist

for platform in $PLATFORMS; do
	os="${platform%/*}"
	arch="${platform#*/}"
	suffix=""
	if [ "$os" = "windows" ]; then
		suffix=".exe"
	fi

	printf '==> building %s/%s\n' "$os" "$arch"
	CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
		go build -trimpath -ldflags "$LDFLAGS" -o "dist/mom_${os}_${arch}${suffix}" ./cmd/mom
done

cd dist
if command -v sha256sum >/dev/null 2>&1; then
	sha256sum mom_* >checksums.txt
else
	shasum -a 256 mom_* >checksums.txt
fi
