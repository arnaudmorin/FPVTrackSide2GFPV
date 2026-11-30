#!/bin/sh
# Builds fpvt2gfpv for Windows, Linux and macOS into dist/.
# Usage: scripts/release.sh [version]   (default: the version in main.go)
set -eu
cd "$(dirname "$0")/.."

version=${1:-$(sed -n 's/^var version = "\(.*\)".*/\1/p' main.go)}
go vet ./...
go test ./...

rm -rf dist && mkdir dist
for target in windows/amd64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
	os=${target%/*}
	arch=${target#*/}
	ext=""
	[ "$os" = windows ] && ext=".exe"
	out="dist/fpvt2gfpv-$version-$os-$arch$ext"
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$out" .
	echo "$out"
done
if command -v sha256sum >/dev/null; then sum="sha256sum"; else sum="shasum -a 256"; fi
(cd dist && $sum fpvt2gfpv-* > SHA256SUMS)
echo dist/SHA256SUMS
