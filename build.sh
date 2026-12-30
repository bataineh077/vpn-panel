#!/usr/bin/env bash
# Builds dist/vpn-panel_linux_ARCH.tar.gz with everything we compile ourselves.
# Usage: ./build.sh amd64|arm64 [VERSION]     Needs: go, git, make, a C compiler
# (gcc-aarch64-linux-gnu when building arm64 on another machine).
set -euo pipefail
cd "$(dirname "$0")"

AWG_GO_TAG=v3.1.20261221
AWG_GO_COMMIT=1015ffbe5c7c17b1911521bdd9c8f63b8bfc5c11
AWG_TOOLS_TAG=v3.1.20260812
AWG_TOOLS_COMMIT=ee0f0a9aa34ff0a0da4b3433b9512781cfe02843

arch=${1:?architecture missing}
version=${2:-dev}
cc=${CC:-gcc}
if [ -z "${CC:-}" ] && [ "$arch" = arm64 ] && [ "$(uname -m)" != aarch64 ]; then cc=aarch64-linux-gnu-gcc; fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
out="$work/vpn-panel"
mkdir -p "$out/licenses" dist

fetch() { # name tag commit
	git clone -q --depth 1 --branch "$2" "https://github.com/amnezia-vpn/$1" "$work/$1" 2>/dev/null
	[ "$(git -C "$work/$1" rev-parse HEAD)" = "$3" ] || { echo "$1 $2 is not the commit we expect" >&2; exit 1; }
}
fetch amneziawg-go "$AWG_GO_TAG" "$AWG_GO_COMMIT"
fetch amneziawg-tools "$AWG_TOOLS_TAG" "$AWG_TOOLS_COMMIT"

export CGO_ENABLED=0 GOOS=linux GOARCH="$arch"
go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$out/vpn-panel" .
(cd "$work/amneziawg-go" && go build -trimpath -ldflags "-s -w" -o "$out/amneziawg-go" .)
make -s -C "$work/amneziawg-tools/src" CC="$cc" LDFLAGS=-static wg
install -m 755 "$work/amneziawg-tools/src/wg" "$out/awg"
install -m 755 "$work/amneziawg-tools/src/wg-quick/linux.bash" "$out/awg-quick"
install -m 644 deploy/*.service "$out/"
install -m 755 deploy/setup-l2tp.py "$out/"
cp LICENSE "$out/licenses/vpn-panel.txt"
cp "$work/amneziawg-go/LICENSE" "$out/licenses/amneziawg-go.txt"
cp "$work/amneziawg-tools/COPYING" "$out/licenses/amneziawg-tools.txt"
printf 'amneziawg-tools source: https://github.com/amnezia-vpn/amneziawg-tools/tree/%s\namneziawg-go source: https://github.com/amnezia-vpn/amneziawg-go/tree/%s\n' "$AWG_TOOLS_TAG" "$AWG_GO_TAG" > "$out/licenses/SOURCES.txt"
tar -C "$work" --owner=0 --group=0 -czf "dist/vpn-panel_linux_$arch.tar.gz" vpn-panel
echo "dist/vpn-panel_linux_$arch.tar.gz"
