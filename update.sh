#!/usr/bin/env bash
# Updates an existing installation to the newest release. It does the same as
# the button in the panel, and also works for versions without that button.
set -Eeuo pipefail

main() {
	local conf=/etc/vpn-panel/config.json flags=() part
	[ "$(id -u)" = 0 ] || { echo 'Run this updater as root (sudo bash).' >&2; exit 1; }
	[ -f "$conf" ] || { echo 'This updater requires an existing VPN panel installation.' >&2; exit 1; }
	# Parts that this server was installed without stay out.
	for part in proxy adguard; do
		if awk -v p="\"$part\": {" 'index($0, p) { on = 1 } on && /"installed":/ { exit !/false/ } END { if (!on) exit 1 }' "$conf"; then
			flags+=("--no-$part")
		fi
	done
	curl -fsSL --retry 3 https://raw.githubusercontent.com/bataineh077/vpn-panel/main/install.sh |
		bash -s -- ${flags[@]+"${flags[@]}"} "$@"
}

main "$@"
