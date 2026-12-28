#!/usr/bin/env bash
# Update an existing installation from the mobile-links / WhatsApp branch.
# This builds only the panel and reuses the already installed VPN tools.
set -Eeuo pipefail
WORK=
BACKUP=

main() {
	local repo=bataineh077/vpn-panel branch=feature/vpn-user-archive-adblock-fix
	local arch go_sha go_version=1.27.5
	[ "$(id -u)" = 0 ] || { echo "Run this updater as root (sudo bash)." >&2; exit 1; }
	[ -f /etc/vpn-panel/config.json ] && [ -x /usr/local/bin/vpn-panel ] || {
		echo "This updater requires an existing VPN panel installation." >&2; exit 1;
	}
	case "$(uname -m)" in
		x86_64) arch=amd64; go_sha=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91 ;;
		aarch64) arch=arm64; go_sha=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb ;;
		*) echo "Unsupported architecture." >&2; exit 1 ;;
	esac
	for tool in awg awg-quick amneziawg-go; do
		[ -x "/usr/local/bin/$tool" ] || { echo "Missing installed VPN tool: $tool" >&2; exit 1; }
	done

	umask 077
	local backup
	install -d /var/backups
	backup=$(mktemp /var/backups/vpn-panel-before-whatsapp-XXXXXXXX.json)
	BACKUP=$backup
	/usr/local/bin/vpn-panel backup "$backup"
	printf 'Backup saved to %s\n' "$backup"

	# Existing installations normally already have these prerequisites.
	if ! command -v python3 >/dev/null; then
		apt-get -qq update
		apt-get -qq -y install --no-install-recommends python3
	fi
	local work
	work=$(mktemp -d /var/tmp/vpn-panel-update.XXXXXXXX)
	WORK=$work
	trap '[ -z "$WORK" ] || rm -rf -- "$WORK"' EXIT
	trap 'echo "Update failed. Your configuration backup is at $BACKUP." >&2' ERR
	mkdir "$work/source" "$work/package" "$work/toolchain"
	printf 'Downloading VPN panel source (%s)...\n' "$branch"
	if curl -fsSL --retry 3 "https://github.com/$repo/archive/refs/heads/$branch.tar.gz" -o "$work/source.tar.gz" ||
		curl -fsSL --retry 3 "https://codeload.github.com/$repo/tar.gz/refs/heads/$branch" -o "$work/source.tar.gz"; then
		tar -xzf "$work/source.tar.gz" -C "$work/source" --strip-components=1
		rm "$work/source.tar.gz"
	else
		echo 'GitHub archive download failed; trying a shallow Git clone.' >&2
		if ! command -v git >/dev/null; then
			apt-get -qq update
			apt-get -qq -y install --no-install-recommends git
		fi
		git clone --depth 1 --single-branch --branch "$branch" "https://github.com/$repo.git" "$work/source"
	fi

	# Use a checksum-verified temporary compiler, without installing Go globally.
	printf 'Downloading Go %s (%s)...\n' "$go_version" "$arch"
	if ! curl -fsSL --retry 3 "https://go.dev/dl/go$go_version.linux-$arch.tar.gz" -o "$work/go.tar.gz"; then
		echo 'Go download redirect failed; trying the official direct download URL.' >&2
		curl -fsSL --retry 3 "https://dl.google.com/go/go$go_version.linux-$arch.tar.gz" -o "$work/go.tar.gz"
	fi
	printf '%s  %s\n' "$go_sha" "$work/go.tar.gz" | sha256sum -c -
	tar -xzf "$work/go.tar.gz" -C "$work/toolchain"
	rm "$work/go.tar.gz"
	export GOCACHE="$work/gocache" GOMODCACHE="$work/gomodcache"
	export GOTOOLCHAIN=local CGO_ENABLED=0 GOMAXPROCS=1 GOOS=linux GOARCH="$arch"
	local out="$work/package/vpn-panel"
	mkdir -p "$out/licenses"
	(
		cd "$work/source"
		printf 'Testing VPN panel source...\n'
		"$work/toolchain/go/bin/go" test -p=1 ./...
		"$work/toolchain/go/bin/go" build -p=1 -trimpath -ldflags "-s -w -X main.version=vpn-user-archive-adblock-fix" -o "$out/vpn-panel" .
	)
	for tool in awg awg-quick amneziawg-go; do
		install -m 755 "/usr/local/bin/$tool" "$out/$tool"
	done
	install -m 644 "$work/source"/deploy/*.service "$out/"
	if [ -d /opt/vpn-panel/licenses ]; then cp -a /opt/vpn-panel/licenses/. "$out/licenses/"; fi
	install -m 644 "$work/source/LICENSE" "$out/licenses/vpn-panel.txt"
	local pkg="$work/vpn-panel_linux_$arch.tar.gz"
	tar -C "$work/package" --owner=0 --group=0 -czf "$pkg" vpn-panel

	# Reclaim temporary compiler/cache space before Docker is installed.
	rm -rf -- "$work/toolchain" "$work/gocache" "$work/gomodcache" "$work/package"
	local -a options=(--with-whatsapp)
	# Preserve components that were deliberately omitted from the old installation.
	local existing_flags
	existing_flags=$(
		python3 - "$backup" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as f:
    config = json.load(f)
if not config["proxy"]["installed"]:
    print("--no-proxy")
if not config["adguard"]["installed"]:
    print("--no-adguard")
PY
	)
	while IFS= read -r flag; do
		[ -z "$flag" ] || options+=("$flag")
	done <<<"$existing_flags"
	bash "$work/source/install.sh" --package "$pkg" "${options[@]}" "$@"
	printf 'Update complete. Original backup: %s\n' "$backup"
}

main "$@"
