#!/bin/sh
# Builds dist/dashboard.tar.gz: binaries for x86-64, 64-bit ARM and 32-bit ARM,
# the modules and the install scripts. Copy it to a machine, unpack it and run install.sh.
set -eu
cd "$(dirname "$0")"
go vet ./...
go test ./...
rm -rf dist
mkdir -p dist/dashboard/bin
version=${VERSION:-$(date -u +%Y.%m.%d)}
for arch in amd64 arm64 arm; do
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch GOARM=7 go build -trimpath -ldflags="-s -w -X main.version=$version" -o "dist/dashboard/bin/dashboard-$arch" .
done
cp -R modules install.sh uninstall.sh README.md dist/dashboard/
tar -C dist -czf dist/dashboard.tar.gz dashboard
echo "built dist/dashboard.tar.gz"
