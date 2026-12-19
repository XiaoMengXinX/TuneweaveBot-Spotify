#!/bin/sh
set -eu
cd "$(dirname "$0")"
export GOWORK=off
name=spotify
version=$(sed -n 's/^const pluginVersion = "\(.*\)"$/\1/p' main.go)
commit=$(git rev-parse --verify HEAD 2>/dev/null || true)
built=$(date -u +%Y-%m-%dT%H:%M:%SZ)
flags="-s -w -X main.commitSHA=$commit -X main.buildTime=$built"
if [ -n "${RELEASE_URL:-}" ]; then
    flags="$flags -X main.updateURL=$RELEASE_URL/$name.wasm.gz -X main.versionURL=$RELEASE_URL/version.json"
fi
mkdir -p dist
CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -trimpath \
    -ldflags="$flags" -o "dist/$name.wasm" .
gzip -9 -n -c "dist/$name.wasm" > "dist/$name.wasm.gz"
if command -v sha256sum >/dev/null; then
    hash=$(sha256sum "dist/$name.wasm.gz")
else
    hash=$(shasum -a 256 "dist/$name.wasm.gz")
fi
printf '{"version":"%s","build_time":"%s","commit":"%s","sha256":"%s"}\n' \
    "$version" "$built" "$commit" "${hash%% *}" > dist/version.json
echo "dist/$name.wasm.gz $version $commit $built"
