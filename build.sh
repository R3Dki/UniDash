#!/bin/sh
# Builds dist/unidash.tar.gz: binaries for x86-64, 64-bit ARM and 32-bit ARM, and the install
# scripts. Copy it to a machine, unpack it and run install.sh. Modules come separately, from the
# UniDash-Modules repository.
set -eu
cd "$(dirname "$0")"
go vet ./...
go test ./...
rm -rf dist
mkdir -p dist/unidash/bin
version=${VERSION:-$(date -u +%Y.%m.%d)}
for arch in amd64 arm64 arm; do
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch GOARM=7 go build -trimpath -ldflags="-s -w -X main.version=$version" -o "dist/unidash/bin/unidash-$arch" .
done
echo "$version" > dist/unidash/bin/VERSION # the server offers this version to agents (docs/catalog.md)
cp install.sh uninstall.sh README.md dist/unidash/
tar -C dist -czf dist/unidash.tar.gz unidash
echo "built dist/unidash.tar.gz"
