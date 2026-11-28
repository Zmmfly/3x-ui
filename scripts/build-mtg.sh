#!/bin/sh
# Build the MTProto sidecar shipped in Docker images and release archives.
set -eu

if [ "$#" -ne 3 ]; then
    echo "usage: $0 <os> <release-arch> <output>" >&2
    exit 2
fi
os=$1
arch=$2
case "$arch" in
    armv5|armv6|armv7)
        export GOARM="${arch#armv}"
        arch=arm
        ;;
esac
scripts=$(cd "$(dirname "$0")" && pwd)
toolchain=go$(awk '$1 == "go" {print $2; exit}' "$scripts/../go.mod")
mkdir -p "$(dirname "$3")"
output=$(cd "$(dirname "$3")" && pwd)/$(basename "$3")

upstream=https://github.com/mhsanaei/mtg-multi
tag=v1.16.1
commit=a45ebefed80e16949426381ef53fb5f1c1e4958d
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
cd "$work"
git init -q
git config core.autocrlf false
attempt=1
until git -c fetch.fsckObjects=true fetch --quiet --depth=1 --no-tags "$upstream" "refs/tags/$tag"; do
    [ "$attempt" -lt 5 ] || exit 1
    sleep $((attempt * 2))
    attempt=$((attempt + 1))
done
actual=$(git rev-parse 'FETCH_HEAD^{commit}')
if [ "$actual" != "$commit" ]; then
    echo "unexpected mtg-multi commit for $tag: got $actual, want $commit" >&2
    exit 1
fi
git checkout -q --detach "$commit"
git apply --index "$scripts/mtg-client-egress.patch"

GOTOOLCHAIN="$toolchain" GOWORK=off CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
    go build -trimpath -mod=readonly -buildvcs=true -ldflags "-s -w -X main.version=${tag#v}+3xui" -o "$output" .
