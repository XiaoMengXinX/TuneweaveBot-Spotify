#!/bin/sh
set -eu
cd "$(dirname "$0")"
name=spotify
sdk=github.com/XiaoMengXinX/TuneweaveBot/pluginsdk
case "$(go env GOWORK)" in
    ""|off)
        # 在临时模块文件中解析一次，测试与发布使用同一版本。
        tmp=$(mktemp -d)
        trap 'rm -f "$tmp/sdk.mod" "$tmp/sdk.sum"; rmdir "$tmp"' EXIT
        cp go.mod "$tmp/sdk.mod"
        cp go.sum "$tmp/sdk.sum"
        export GOFLAGS="${GOFLAGS:-} -modfile=$tmp/sdk.mod"
        # Go 模块代理的 @latest 可能仍指向上次发布，直接向上游解析版本。
        latest=$(GOPROXY=direct go list -m -f "{{.Version}}" "$sdk@latest")
        go get "$sdk@$latest"
        ;;
esac
sdk_version=$(go list -m -f '{{if .Main}}workspace{{else}}{{.Version}}{{end}}' "$sdk")
echo "pluginsdk $sdk_version"
if [ "${1:-}" = "--check" ]; then
    GOOS=wasip1 GOARCH=wasm go vet ./...
    go test -race ./...
fi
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
printf '{"version":"%s","build_time":"%s","commit":"%s","sha256":"%s","sdk":"%s"}\n' \
    "$version" "$built" "$commit" "${hash%% *}" "$sdk_version" > dist/version.json
echo "dist/$name.wasm.gz $version $commit $built"
