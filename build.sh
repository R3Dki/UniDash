#!/bin/sh
# Builds dist/unidash.tar.gz: binaries for x86-64, 64-bit ARM and 32-bit ARM, and the install
# scripts. Copy it to a machine, unpack it and run install.sh. Modules come separately, from the
# UniDash-Modules repository. The command's main is main.go here; the code is in src, and test holds the tests
# that run the built binary beside real programs, each only with its UNIDASH_TEST_* variable set.
set -eu
cd "$(dirname "$0")"
go vet ./...
go test ./...
rm -rf dist
mkdir -p dist/unidash/bin
version=${VERSION:-$(date -u +%Y.%m.%d)}
for arch in amd64 arm64 arm; do
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch GOARM=7 go build -trimpath -ldflags="-s -w -X unidash/src.version=$version" -o "dist/unidash/bin/unidash-$arch" .
done
echo "$version" > dist/unidash/bin/VERSION # the server offers this version to agents (docs/catalog.md)
# With a release key (unidash catalog keygen -out release.key), each binary gets unidash-<arch>.sig, which agents whose
# policy says "updates": "signed" check against the release keys they trust.
if [ -n "${UNIDASH_RELEASE_KEY:-}" ]; then
	go run . catalog sign-release -key "$UNIDASH_RELEASE_KEY" -publisher "${UNIDASH_RELEASE_PUBLISHER:-UniDash}" -version "$version" \
		dist/unidash/bin/unidash-amd64 dist/unidash/bin/unidash-arm64 dist/unidash/bin/unidash-arm
else
	echo "no UNIDASH_RELEASE_KEY: the binaries are unsigned, so agents whose policy says \"updates\": \"signed\" won't take them"
fi
cp install.sh uninstall.sh README.md dist/unidash/
tar -C dist -czf dist/unidash.tar.gz unidash
echo "built dist/unidash.tar.gz"
