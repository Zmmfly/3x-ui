#!/bin/sh
# Build the pinned Xray core for the release archives, Docker and real-core tests.
set -eu

if [ "$#" -lt 3 ] || [ "$#" -gt 4 ]; then
    echo "usage: $0 <os> <arch> <output> [--race|--with-notices]" >&2
    exit 2
fi
os=$1
arch=$2
mode=${4:-}
case "$mode" in
    ""|--race|--with-notices) ;;
    *) echo "unknown Xray build option: $mode" >&2; exit 2 ;;
esac
case "$arch" in
    armv5|armv6|armv7) export GOARM="${arch#armv}"; arch=arm ;;
esac

scripts=$(cd "$(dirname "$0")" && pwd -P)
mkdir -p "$(dirname "$3")"
output=$(cd "$(dirname "$3")" && pwd -P)/$(basename "$3")
cd "$scripts/.."
export GOWORK=off
GOTOOLCHAIN=go$(awk '$1 == "go" {print $2; exit}' go.mod)
export GOTOOLCHAIN

# XTLS/Xray-core v26.11.9, commit 676eaf66f8f05d4d558ee7a74b4736623d3feeb9.
module=github.com/xtls/xray-core
version=v1.260327.1-0.20261109052709-676eaf66f8f0
sum=h1:p2uoadP+ulClbJ9dn+QioF2SfBqRly6VoKJosHqwcRo=
modsum=h1:qOpfp0I7DlfhmEHyiv0OV+6jbalzb41EFGegv0UfzBE=
selected=$(go list -mod=readonly -m -f '{{.Version}}{{if .Replace}} (replaced){{end}}' "$module")
if [ "$selected" != "$version" ] || ! grep -Fxq "$module $version $sum" go.sum ||
    ! grep -Fxq "$module $version/go.mod $modsum" go.sum; then
    echo "the Xray module or its checksums differ from the pinned v26.11.9 source" >&2
    exit 1
fi

work=$(mktemp -d)
work=$(cd "$work" && pwd -P)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
go mod download -json "$module@$version" > "$work/download.json"
GOOS=$(go env GOHOSTOS) GOARCH=$(go env GOHOSTARCH) CGO_ENABLED=0 \
    go run -mod=readonly ./scripts/xray-overlay "$work" "$sum" "$os" "$scripts/xray-chain-readv.patch"

build=676eaf6
set --
if [ "$os" = linux ]; then
    mkdir -p "$work/patched/proxy"
    cp "$work/core/proxy/proxy.go" "$work/patched/proxy/proxy.go"
    # git apply checks the hunk before writing the private replacement file.
    (cd "$work/patched" && GIT_CEILING_DIRECTORIES="$work" git apply "$work/chain.patch")
    set -- "-overlay=$work/overlay.json"
    build=676eaf6-3xui
fi
export CGO_ENABLED=0
if [ "$mode" = --race ]; then
    set -- "$@" -race
    export CGO_ENABLED=1
fi
cd "$work/core"
GOOS="$os" GOARCH="$arch" go build "$@" -mod=readonly -trimpath -buildvcs=false \
    -gcflags 'all=-l=4' -ldflags "-s -w -buildid= -X $module/core.build=$build" -o "$output" ./main
if [ "$mode" = --with-notices ]; then
    cp -f LICENSE README.md "$(dirname "$output")/"
fi
