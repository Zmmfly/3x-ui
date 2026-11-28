#!/bin/sh
set -eu

if [ "$#" -ne 2 ]; then
    echo "usage: $0 <os>-<arch> <bin-directory>" >&2
    exit 1
fi

# Compressed asset SHA-256 digests from the MetaCubeX/mihomo release.
version=v1.19.34
platform=$1
case "$platform" in
    linux-amd64)   digest=2763f5b414527f7baf6dc57e3f82f3ab561eedf34bfd7c2f2cde1f7e592efe06 ;;
    linux-arm64)   digest=daaf78a6240a282cdfd75bcbf98fe321f6bd52765cc29e79f344191198f0b50f ;;
    linux-armv7)   digest=aa5e51572e29ce22ace7b6e28e611e1f1f635210d76420d161ce12a5431bf93e ;;
    linux-armv6)   digest=f94f85f14056b5e2cfcea6faf40236dd4f2b785f8780ed4cf91eb56379ba8f2d ;;
    linux-armv5)   digest=ff8aad1070774531e42e84edf60634ec9f24945d71caf9806da7788cf85c849d ;;
    linux-386)     digest=035c37e926a396bffacf4109caab451df891b8c32978238f3757e2b788715287 ;;
    linux-s390x)   digest=64dc53a512d8f7861c7b8ba94bdcc0a7ed97fcc86536d869af6fdeca2963ae18 ;;
    windows-amd64) digest=cd6738d4648cc1a5f48049a1343b697ab510889d648f045c5c780fc1ab443a79 ;;
    darwin-amd64)  digest=703bceaa494732fa456f47e6ac2f06bf0bc5593d4c927d5f61e10f1a31039c37 ;;
    darwin-arm64)  digest=1a7a20eca63fbbaec90137717465bfde488d0db2a3a79b8fadebf9b2545b6e4c ;;
    *) echo "No bundled Mihomo for $platform" >&2; exit 1 ;;
esac
case "$platform" in
    *-amd64) platform="$platform-compatible" ;;
esac
name=mihomo
extension=gz
case "$platform" in
    windows-*) name=mihomo.exe; extension=zip ;;
esac

asset="mihomo-$platform-$version.$extension"
source_license=$(CDPATH='' cd "$(dirname "$0")/.." && pwd)/LICENSE
mkdir -p "$2"
cd "$2"
stage=$(mktemp -d .mihomo-install.XXXXXXXX)
trap 'rm -rf "$stage"' EXIT
trap 'exit 1' HUP INT TERM
curl -fsSL --retry 4 --connect-timeout 15 -o "$stage/archive" \
    "https://github.com/MetaCubeX/mihomo/releases/download/$version/$asset"

if command -v sha256sum >/dev/null 2>&1; then
    actual=$(sha256sum "$stage/archive")
else
    actual=$(shasum -a 256 "$stage/archive")
fi
if [ "${actual%% *}" != "$digest" ]; then
    echo "Mihomo SHA-256 mismatch for $asset" >&2
    exit 1
fi
if [ "$extension" = "zip" ]; then
    unzip -p "$stage/archive" "mihomo-$platform.exe" > "$stage/$name"
else
    gzip -dc "$stage/archive" > "$stage/$name"
fi
chmod 755 "$stage/$name"
{
    printf 'Mihomo %s, distributed by MetaCubeX.\n' "$version"
    printf 'Corresponding source: https://github.com/MetaCubeX/mihomo/releases/tag/%s\n\n' "$version"
    cat "$source_license"
} > "$stage/mihomo.LICENSE"
mv -f "$stage/mihomo.LICENSE" mihomo.LICENSE
mv -f "$stage/$name" "$name"
