#!/usr/bin/env bash
# Update an existing installation using the tested, prebuilt panel release.
# Reuse the installed AmneziaWG tools; no Go compiler is needed on the VPS.
set -Eeuo pipefail
WORK=
BACKUP=

main() {
	local repo=bataineh077/vpn-panel release=panel-update-home-lan-l2tp-20261231-3
	local arch tool
	[ "$(id -u)" = 0 ] || { echo 'Run this updater as root (sudo bash).' >&2; exit 1; }
	if [ ! -f /etc/vpn-panel/config.json ] || [ ! -x /usr/local/bin/vpn-panel ]; then
		echo 'This updater requires an existing VPN panel installation.' >&2; exit 1
	fi
	case "$(uname -m)" in
		x86_64) arch=amd64 ;;
		aarch64) arch=arm64 ;;
		*) echo 'Unsupported architecture.' >&2; exit 1 ;;
	esac
	for tool in awg awg-quick amneziawg-go; do
		[ -x "/usr/local/bin/$tool" ] || { echo "Missing installed VPN tool: $tool" >&2; exit 1; }
	done

	umask 077
	local work asset base expected
	work=$(mktemp -d /var/tmp/vpn-panel-update.XXXXXXXX)
	WORK=$work
	trap '[ -z "$WORK" ] || rm -rf -- "$WORK"' EXIT
	trap 'if [ -n "$BACKUP" ]; then echo "Update failed. Your configuration backup is at $BACKUP." >&2; else echo "Update stopped before configuration backup and installation." >&2; fi' ERR
	asset="panel-update-linux-$arch.tar.gz"
	base="https://github.com/$repo/releases/download/$release"
	printf 'Downloading prebuilt VPN panel %s (%s)...\n' "$release" "$arch"
	if ! curl -fsSL --retry 2 "$base/$asset" -o "$work/$asset" ||
		! curl -fsSL --retry 2 "$base/SHA256SUMS" -o "$work/SHA256SUMS"; then
		echo "Prebuilt release $release is unavailable. Wait for the 'Build panel update' GitHub Actions workflow to finish successfully." >&2
		echo "Release: https://github.com/$repo/releases/tag/$release" >&2
		return 1
	fi
	expected=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1 }' "$work/SHA256SUMS")
	if ! [[ "$expected" =~ ^[0-9a-fA-F]{64}$ ]]; then
		echo 'Missing or invalid release checksum.' >&2; return 1
	fi
	printf '%s  %s\n' "$expected" "$work/$asset" | sha256sum -c -
	mkdir "$work/payload"
	tar --no-same-owner --no-same-permissions -xzf "$work/$asset" -C "$work/payload"
	local payload="$work/payload/panel-update" out="$work/payload/panel-update/vpn-panel"
	if [ ! -f "$payload/install.sh" ] || [ ! -x "$out/vpn-panel" ] || [ ! -f "$out/vpn-panel-whatsapp.service" ]; then
		echo 'Invalid prebuilt panel package.' >&2; return 1
	fi
	for tool in awg awg-quick amneziawg-go; do
		install -m 755 "/usr/local/bin/$tool" "$out/$tool"
	done
	mkdir -p "$out/licenses"
	if [ -d /opt/vpn-panel/licenses ]; then cp -a /opt/vpn-panel/licenses/. "$out/licenses/"; fi
	local pkg="$work/vpn-panel_linux_$arch.tar.gz"
	tar -C "$payload" --owner=0 --group=0 -czf "$pkg" vpn-panel

	# Back up only after the package is downloaded and verified. Any failed
	# download above leaves the installed system and configuration untouched.
	local backup
	install -d /var/backups
	backup=$(mktemp /var/backups/vpn-panel-before-update-XXXXXXXX.json)
	BACKUP=$backup
	/usr/local/bin/vpn-panel backup "$backup"
	printf 'Backup saved to %s\n' "$backup"

	if ! command -v python3 >/dev/null; then
		apt-get -qq update
		apt-get -qq -y install --no-install-recommends python3
	fi
	local -a options=(--with-whatsapp --reuse-installed)
	local existing_flags flag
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
	bash "$payload/install.sh" --package "$pkg" "${options[@]}" "$@"
	printf 'Update complete. Original backup: %s\n' "$backup"
}

main "$@"
