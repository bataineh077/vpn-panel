#!/usr/bin/env bash
# Installs AmneziaWG, a Telegram proxy, AdGuard Home and a web panel.
#   curl -fsSL https://raw.githubusercontent.com/bataineh077/vpn-panel/main/install.sh | sudo bash
# Run it again at any time to update. Users and settings are kept.
# shellcheck disable=SC2034  # the checksums are read through ${!sum}
set -Eeuo pipefail

REPO=bataineh077/vpn-panel
MTG_VERSION=2.3.0
MTG_SHA_amd64=11c038ea5eeebd5d49148048975c24f7b0c4fa4c1cf4f15a2410203e2da01812
MTG_SHA_arm64=86e0fc6f50bfb453b7a6e8b91497c6661a7d64a3f607828e0e42f534d795ac5a
AGH_VERSION=1.0.3
AGH_SHA_amd64=a0c599480f511178abec1fe1c05a7a7656a9772611618f1968243bd62ccabd2e
AGH_SHA_arm64=87ccc0d235f4d6b1746ca173d4df9e6badda0a03ff91c499c4bf6d2df78cee45

CONF=/etc/vpn-panel
AWG_CONF=/etc/amnezia/amneziawg/awg0.conf
AGH_DIR=/var/lib/vpn-panel-adguard
MTG_DIR=/etc/vpn-panel-proxy
WORK=
BACKUP=
STAGE=

say() { printf '\033[1m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[33mNote:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[31mError:\033[0m %s\n' "$*" >&2; exit 1; }

usage() {
	cat <<'USAGE'
Options (add them after "bash -s --"):
  --host ADDRESS           public IP address or domain (default: found automatically)
  --vpn-port PORT          VPN port, UDP (default 51443)
  --proxy-port PORT        Telegram proxy port, TCP (default 443)
  --panel-port PORT        panel port, TCP (default 8443)
  --public-vpn-port PORT   if your provider forwards another public port to the VPN
  --public-proxy-port PORT the same for the proxy
  --public-panel-port PORT the same for the panel, 0 if it is not forwarded
  --proxy-domain SITE      site the proxy pretends to be (default www.cloudflare.com)
  --no-proxy               leave out the Telegram proxy
  --no-adguard             leave out AdGuard Home
  --with-whatsapp          install the official WhatsApp proxy (requires Docker)
  --no-whatsapp            disable WhatsApp proxy
  --whatsapp-chat-port PORT         local TCP chat port (default 9444)
  --whatsapp-media-port PORT        local TCP media port (default 587)
  --whatsapp-metrics-port PORT      loopback metrics port (default 8199)
  --public-whatsapp-chat-port PORT  forwarded public chat port
  --public-whatsapp-media-port PORT forwarded public media port
  --import-client FILE     client config of a user of the VPN that is already here
  --import-client-name NAME
  --version TAG            install this release instead of the newest
  --package FILE           use a package built with build.sh
  --reuse-installed        keep existing proxy/DNS binaries and WhatsApp image on a panel update
  --uninstall              remove everything, but keep settings and keys
  --purge                  with --uninstall: delete settings and keys too
USAGE
}

fetch() { curl -fsSL --retry 3 --connect-timeout 15 -o "$2" "$1" || die "could not download $1"; }

check_sha() { # file sum
	[ "$(sha256sum "$1" | cut -d' ' -f1)" = "$2" ] || die "$(basename "$1") does not have the expected checksum, so it was not installed"
}

port_used() { [ -n "$(ss -H -ln"$1" "sport = :$2" 2>/dev/null)" ]; } # t|u port

free_port() { # t|u port...
	local proto=$1 p
	shift
	for p; do port_used "$proto" "$p" || { echo "$p"; return; }; done
	die "all of these ports are in use: $*"
}

# put FILE TARGET MODE copies a file and says whether it changed.
put() {
	cmp -s "$1" "$2" && return 1
	install -D -m "$3" "$1" "$2.new" && mv -f "$2.new" "$2"
}

system_user() {
	id "$1" >/dev/null 2>&1 || useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$1"
}

cleanup() { [ -z "$WORK" ] || rm -rf "$WORK"; }

failed() {
	local code=$?
	trap - ERR
	if [ "$STAGE" = takeover ]; then
		warn "the installation failed, putting the previous VPN and proxy back"
		systemctl stop vpn-panel vpn-panel-adguard vpn-panel-whatsapp mtg awg-quick@awg0 2>/dev/null || true
		rm -rf "$CONF" "$MTG_DIR"
		cp -a "$BACKUP/awg0.conf" "$AWG_CONF" 2>/dev/null || true
		if [ -f "$BACKUP/mtg.service" ]; then cp -a "$BACKUP/mtg.service" /etc/systemd/system/mtg.service; fi
		if [ -f "$BACKUP/mtg" ]; then install -m 755 "$BACKUP/mtg" /usr/local/bin/mtg; fi
		systemctl daemon-reload || true
		if [ -f "$BACKUP/awg0.conf" ]; then systemctl start awg-quick@awg0 || true; fi
		if [ -f "$BACKUP/mtg.service" ]; then systemctl start mtg || true; fi
	fi
	printf '\033[31mError:\033[0m the installation stopped. The messages above show the reason.\n' >&2
	exit "$code"
}

uninstall() {
	say "Removing"
	# Stop the panel first, while its unit and binaries are still present. Its
	# periodic firewall reconciliation must not race with hook-down. Do not
	# batch optional/missing units into a single disable --now operation.
	if [ -f /etc/systemd/system/vpn-panel.service ]; then
		systemctl stop vpn-panel.service || die "could not stop the panel"
		systemctl disable -q vpn-panel.service || die "could not disable the panel"
	fi
	# The optional L2TP service has an independently provisioned configuration.
	# Stop it before removing the panel or purging its profile.
	if [ -f /etc/systemd/system/vpn-panel-l2tp.service ]; then
		systemctl stop vpn-panel-l2tp || die "could not stop the L2TP service"
		if [ "$1" = yes ]; then
			rm -f /etc/systemd/system/vpn-panel-l2tp.service /usr/local/libexec/vpn-panel-l2tp
		fi
	fi
	local unit
	for unit in vpn-panel-adguard vpn-panel-whatsapp mtg; do
		if [ -f "/etc/systemd/system/$unit.service" ]; then
			systemctl stop "$unit.service" || die "could not stop $unit"
			systemctl disable -q "$unit.service" || die "could not disable $unit"
		fi
	done
	if [ -f /etc/systemd/system/awg-quick@.service ]; then
		systemctl stop awg-quick@awg0.service || die "could not stop AmneziaWG"
		systemctl disable -q awg-quick@awg0.service || die "could not disable AmneziaWG"
	fi
	if [ -x /usr/local/bin/vpn-panel ]; then
		/usr/local/bin/vpn-panel hook-down || die "could not remove panel firewall rules; configuration retained for retry"
	fi
	rm -f /etc/systemd/system/{vpn-panel,vpn-panel-adguard,vpn-panel-whatsapp,mtg,awg-quick@}.service
	rm -f /usr/local/bin/{vpn-panel,mtg,awg,awg-quick,amneziawg-go} /etc/sysctl.d/99-vpn-panel.conf
	rm -rf /opt/vpn-panel
	systemctl daemon-reload
	if [ "$1" = yes ]; then
		rm -rf "$CONF" "$MTG_DIR" /var/lib/vpn-panel "$AGH_DIR"
		rm -f "$AWG_CONF"
		userdel vpn-panel-dns 2>/dev/null || true
		userdel vpn-panel-proxy 2>/dev/null || true
		say "Everything is removed."
	else
		say "Removed. Settings and keys are still in $CONF, $MTG_DIR, /var/lib/vpn-panel, $AGH_DIR and $AWG_CONF."
	fi
}

main() {
	local args=() version='' package='' proxy=yes adguard=yes remove=no purge=no import_client='' import_name=''
	local vpn_port='' proxy_port='' panel_port=''
	local reuse=no mtg_reused=no agh_reused=no
	local whatsapp=no wa_chat='' wa_media='' wa_metrics=''
	[ ! -f /etc/systemd/system/vpn-panel-whatsapp.service ] || whatsapp=yes
	while [ $# -gt 0 ]; do
		case $1 in
		--host | --public-vpn-port | --public-proxy-port | --public-panel-port | --proxy-domain | --public-whatsapp-chat-port | --public-whatsapp-media-port) args+=("$1" "${2:?value missing for $1}"); shift ;;
		--vpn-port) vpn_port=${2:?}; shift ;;
		--proxy-port) proxy_port=${2:?}; shift ;;
		--panel-port) panel_port=${2:?}; shift ;;
		--import-client) import_client=${2:?}; shift ;;
		--import-client-name) import_name=${2:?}; shift ;;
		--version) version=${2:?}; shift ;;
		--package) package=${2:?}; shift ;;
		--reuse-installed) reuse=yes ;;
		--no-proxy) proxy=no ;;
		--no-adguard) adguard=no ;;
		--with-whatsapp) whatsapp=yes ;;
		--no-whatsapp) whatsapp=no ;;
		--whatsapp-chat-port) wa_chat=${2:?}; shift ;;
		--whatsapp-media-port) wa_media=${2:?}; shift ;;
		--whatsapp-metrics-port) wa_metrics=${2:?}; shift ;;
		--uninstall) remove=yes ;;
		--purge) purge=yes ;;
		-h | --help) usage; exit ;;
		*) usage >&2; die "unknown option $1" ;;
		esac
		shift
	done

	[ "$(id -u)" = 0 ] || die "run this as root, for example with sudo"
	[ -d /run/systemd/system ] || die "this needs a Linux server that runs systemd"
	if [ "$remove" = yes ]; then uninstall "$purge"; exit; fi
	command -v apt-get >/dev/null || die "only Debian and Ubuntu are supported"
	[ -c /dev/net/tun ] || die "this server has no /dev/net/tun. Ask the provider to turn on TUN/TAP"
	local arch
	case $(uname -m) in
	x86_64) arch=amd64 ;;
	aarch64) arch=arm64 ;;
	*) die "this processor type is not supported: $(uname -m)" ;;
	esac

	local need=() c
	for c in curl:curl iptables:iptables ip:iproute2 sysctl:procps tar:tar; do
		command -v "${c%%:*}" >/dev/null || need+=("${c##*:}")
	done
	[ -e /etc/ssl/certs/ca-certificates.crt ] || need+=(ca-certificates)
	if [ ${#need[@]} -gt 0 ]; then
		say "Installing ${need[*]}"
		export DEBIAN_FRONTEND=noninteractive
		apt-get -qq -o DPkg::Lock::Timeout=180 update
		apt-get -qq -y -o DPkg::Lock::Timeout=180 install --no-install-recommends "${need[@]}" >/dev/null
	fi

	WORK=$(mktemp -d)
	trap cleanup EXIT
	trap failed ERR

	# Everything is downloaded and checked before anything on the server changes.
	say "Downloading"
	local pkg="vpn-panel_linux_$arch.tar.gz" base
	if [ -n "$package" ]; then
		cp "$package" "$WORK/$pkg"
	else
		base="https://github.com/$REPO/releases/latest/download"
		[ -z "$version" ] || base="https://github.com/$REPO/releases/download/$version"
		fetch "$base/$pkg" "$WORK/$pkg"
		fetch "$base/SHA256SUMS" "$WORK/SHA256SUMS"
		check_sha "$WORK/$pkg" "$(awk -v f="$pkg" '$2 == f { print $1 }' "$WORK/SHA256SUMS")"
	fi
	tar -C "$WORK" -xzf "$WORK/$pkg"
	local src="$WORK/vpn-panel" sum
	if [ "$whatsapp" = yes ]; then
		[ -f "$src/vpn-panel-whatsapp.service" ] || die "this package does not include WhatsApp support; build the updated source first"
		if [ ! -f /etc/systemd/system/vpn-panel-whatsapp.service ]; then
			# Pick/check ports before starting a new container. Existing installations retain their ports.
			[ -n "$wa_chat" ] || wa_chat=$(free_port t 9444 9445 9446)
			[ -n "$wa_media" ] || wa_media=$(free_port t 587 7777 7787)
			[ -n "$wa_metrics" ] || wa_metrics=$(free_port t 8199 8200 8201)
			for c in "$wa_chat" "$wa_media" "$wa_metrics"; do
				if ! [[ $c =~ ^[0-9]+$ ]] || ! [ "$c" -ge 1 ] || ! [ "$c" -le 65535 ]; then
					die "invalid WhatsApp port: $c"
				fi
				port_used t "$c" && die "WhatsApp port $c is already in use"
			done
		fi
		if [ ! -x /usr/bin/docker ]; then
			say "Installing Docker for WhatsApp"
			export DEBIAN_FRONTEND=noninteractive
			apt-get -qq -o DPkg::Lock::Timeout=180 update
			apt-get -qq -y -o DPkg::Lock::Timeout=180 install --no-install-recommends docker.io >/dev/null
			# Debian packages the daemon and CLI separately on newer releases.
			# Older Debian/Ubuntu docker.io packages already provide the CLI.
			if [ ! -x /usr/bin/docker ]; then
				say "Installing Docker command-line client"
				apt-get -qq -y -o DPkg::Lock::Timeout=180 install --no-install-recommends docker-cli >/dev/null
			fi
		fi
		[ -x /usr/bin/docker ] || die "Docker command-line client (/usr/bin/docker) is missing"
		systemctl enable --now docker.service
		/usr/bin/docker info >/dev/null || die "Docker daemon is not responding; check systemctl status docker.service"
		if [ "$reuse" = yes ] && [ -f "$CONF/config.json" ] && /usr/bin/docker image inspect facebook/whatsapp_proxy:latest >/dev/null 2>&1; then
			say 'Keeping installed WhatsApp proxy image'
		else
			/usr/bin/docker pull facebook/whatsapp_proxy:latest
		fi
		args+=(--with-whatsapp)
		[ -z "$wa_chat" ] || args+=(--whatsapp-chat-port "$wa_chat")
		[ -z "$wa_media" ] || args+=(--whatsapp-media-port "$wa_media")
		[ -z "$wa_metrics" ] || args+=(--whatsapp-metrics-port "$wa_metrics")
	else
		[ ! -f "$src/vpn-panel-whatsapp.service" ] || args+=(--no-whatsapp)
	fi
	if [ "$proxy" = yes ] && [ "$reuse" = yes ] && [ -f "$CONF/config.json" ] && [ -x /usr/local/bin/mtg ]; then
		mtg_reused=yes
		say 'Keeping installed Telegram proxy binary'
	elif [ "$proxy" = yes ]; then
		fetch "https://github.com/9seconds/mtg/releases/download/v$MTG_VERSION/mtg-$MTG_VERSION-linux-$arch.tar.gz" "$WORK/mtg.tgz"
		sum=MTG_SHA_$arch
		check_sha "$WORK/mtg.tgz" "${!sum}"
		mkdir "$WORK/mtg"
		tar -C "$WORK/mtg" --strip-components=1 -xzf "$WORK/mtg.tgz"
	fi
	if [ "$adguard" = yes ] && [ ! -e "$AGH_DIR" ] && ss -H -lntu 'sport = :53' | awk '{print $5}' | grep -qE '^(0\.0\.0\.0|\*|\[::\]):53$'; then
		warn "another DNS server already uses port 53 on this machine, so AdGuard Home is left out"
		adguard=no
	fi
	if [ "$adguard" = yes ] && [ "$reuse" = yes ] && [ -f "$CONF/config.json" ] && [ -x /opt/vpn-panel/AdGuardHome ]; then
		agh_reused=yes
		say 'Keeping installed AdGuard Home binary'
	elif [ "$adguard" = yes ]; then
		fetch "https://github.com/AdguardTeam/AdGuardHome/releases/download/v$AGH_VERSION/AdGuardHome_linux_$arch.tar.gz" "$WORK/agh.tgz"
		sum=AGH_SHA_$arch
		check_sha "$WORK/agh.tgz" "${!sum}"
		tar -C "$WORK" -xzf "$WORK/agh.tgz" ./AdGuardHome/AdGuardHome 2>/dev/null || tar -C "$WORK" -xzf "$WORK/agh.tgz" AdGuardHome/AdGuardHome
	fi

	# A VPN or proxy that is already here is taken over, so devices stay connected.
	local fresh=no
	[ -f "$CONF/config.json" ] || fresh=yes
	if [ $fresh = yes ] && { [ -f "$AWG_CONF" ] || [ -f /etc/mtg.toml ]; }; then
		BACKUP="/var/backups/vpn-panel-$(date +%Y%m%d-%H%M%S)"
		install -d -m 700 "$BACKUP"
		say "Taking over the VPN and proxy that are already here (backup in $BACKUP)"
		for c in "$AWG_CONF" /etc/mtg.toml /etc/systemd/system/mtg.service /usr/local/bin/mtg; do
			[ ! -f "$c" ] || cp -a "$c" "$BACKUP/"
		done
		STAGE=takeover
		if [ -f "$AWG_CONF" ]; then
			args+=(--import-awg "$BACKUP/awg0.conf")
			[ -z "$import_client" ] || args+=(--import-client "$import_client" --import-client-name "$import_name")
			systemctl stop awg-quick@awg0 2>/dev/null || true
		fi
		if [ -f /etc/mtg.toml ] && [ "$proxy" = yes ]; then
			args+=(--import-mtg /etc/mtg.toml)
			systemctl stop mtg 2>/dev/null || true
		fi
	fi
	if [ $fresh = yes ]; then
		[ -n "$vpn_port" ] || [ -f "$AWG_CONF" ] || vpn_port=$(free_port u 51443 51820 47443)
		if [ "$proxy" = yes ] && [ -z "$proxy_port" ] && [ ! -f /etc/mtg.toml ]; then proxy_port=$(free_port t 443 9443 2083 5443); fi
		[ -n "$panel_port" ] || panel_port=$(free_port t 8443 8444 7443 2096)
	fi
	[ -z "$vpn_port" ] || args+=(--vpn-port "$vpn_port")
	[ -z "$proxy_port" ] || args+=(--proxy-port "$proxy_port")
	[ -z "$panel_port" ] || args+=(--panel-port "$panel_port")
	[ "$proxy" = yes ] || args+=(--no-proxy)
	[ "$adguard" = yes ] || args+=(--no-adguard)

	say "Installing"
	local vpn_new=no proxy_new=no
	put "$src/vpn-panel" /usr/local/bin/vpn-panel 755 || true
	for c in amneziawg-go awg awg-quick; do if put "$src/$c" "/usr/local/bin/$c" 755; then vpn_new=yes; fi; done
	put "$src/awg-quick@.service" /etc/systemd/system/awg-quick@.service 644 || true
	put "$src/vpn-panel.service" /etc/systemd/system/vpn-panel.service 644 || true
	if [ "$whatsapp" = yes ]; then
		put "$src/vpn-panel-whatsapp.service" /etc/systemd/system/vpn-panel-whatsapp.service 644 || true
	else
		systemctl disable -q --now vpn-panel-whatsapp 2>/dev/null || true
		rm -f /etc/systemd/system/vpn-panel-whatsapp.service
	fi
	mkdir -p /opt/vpn-panel
	if [ -f "$src/setup-l2tp.py" ]; then
		put "$src/setup-l2tp.py" /opt/vpn-panel/setup-l2tp.py 755 || true
		# Upgrade provisioned helpers without changing profiles or restarting L2TP.
		# The new guard-down also understands old source markers.
		if [ -f /etc/systemd/system/vpn-panel-l2tp.service ] && [ -f /usr/local/libexec/vpn-panel-l2tp ]; then
			put "$src/setup-l2tp.py" /usr/local/libexec/vpn-panel-l2tp 700 || true
			cmp -s "$src/setup-l2tp.py" /usr/local/libexec/vpn-panel-l2tp || die "could not update L2TP helper"
		fi
	fi
	rm -rf /opt/vpn-panel/licenses
	cp -r "$src/licenses" /opt/vpn-panel/
	if [ "$proxy" = yes ]; then
		system_user vpn-panel-proxy
		# New files in this folder belong to the proxy's group, so it can read them.
		install -d -m 2750 -o root -g vpn-panel-proxy "$MTG_DIR"
		if [ "$mtg_reused" = no ] && put "$WORK/mtg/mtg" /usr/local/bin/mtg 755; then proxy_new=yes; fi
		if put "$src/mtg.service" /etc/systemd/system/mtg.service 644; then proxy_new=yes; fi
	fi
	if [ "$adguard" = yes ]; then
		system_user vpn-panel-dns
		if [ "$agh_reused" = no ]; then
			put "$WORK/AdGuardHome/AdGuardHome" /opt/vpn-panel/AdGuardHome 755 || true
		fi
		put "$src/vpn-panel-adguard.service" /etc/systemd/system/vpn-panel-adguard.service 644 || true
	fi
	echo 'net.ipv4.ip_forward = 1' >/etc/sysctl.d/99-vpn-panel.conf
	sysctl -qw net.ipv4.ip_forward=1 2>/dev/null || [ "$(cat /proc/sys/net/ipv4/ip_forward)" = 1 ] || die "could not turn on IP forwarding"

	cp "$MTG_DIR/mtg.toml" "$WORK/mtg.before" 2>/dev/null || true
	/usr/local/bin/vpn-panel setup ${args[@]+"${args[@]}"}
	cmp -s "$MTG_DIR/mtg.toml" "$WORK/mtg.before" || proxy_new=yes
	if [ "$adguard" = yes ]; then
		chown -R vpn-panel-dns: "$AGH_DIR"
		chmod 700 "$AGH_DIR"
	fi

	say "Starting"
	systemctl daemon-reload
	systemctl enable -q awg-quick@awg0 vpn-panel
	if [ $fresh = yes ] || [ $vpn_new = yes ]; then systemctl restart awg-quick@awg0; else systemctl start awg-quick@awg0; fi
	if [ "$adguard" = yes ]; then
		systemctl enable -q vpn-panel-adguard
		systemctl restart vpn-panel-adguard
	else
		systemctl disable -q --now vpn-panel-adguard 2>/dev/null || true
	fi
	if [ "$proxy" = yes ]; then
		systemctl enable -q mtg
		if [ $proxy_new = yes ]; then systemctl restart mtg; else systemctl start mtg; fi
	else
		systemctl disable -q --now mtg 2>/dev/null || true
	fi
	if [ "$whatsapp" = yes ]; then
		systemctl enable -q vpn-panel-whatsapp
		systemctl restart vpn-panel-whatsapp
	fi
	systemctl restart vpn-panel

	say "Checking"
	local port ok=no unit units=(awg-quick@awg0 vpn-panel)
	port=$(sed -n 's/^Panel, through the VPN: .*:\([0-9]*\)$/\1/p' <<<"$(vpn-panel info)")
	[ "$proxy" = no ] || units+=(mtg)
	[ "$adguard" = no ] || units+=(vpn-panel-adguard)
	[ "$whatsapp" = no ] || units+=(vpn-panel-whatsapp)
	for _ in $(seq 20); do
		if curl -fsk -o /dev/null --max-time 3 "https://127.0.0.1:$port/"; then ok=yes; break; fi
		sleep 1
	done
	awg show awg0 >/dev/null || ok=no
	if [ "$whatsapp" = yes ]; then
		local metrics_host wa_ok=no
		metrics_host=$(sed -n 's/^WA_METRICS=//p' "$CONF/whatsapp.env")
		for _ in $(seq 20); do
			if curl -fs -o /dev/null --max-time 2 "http://127.0.0.1:$metrics_host/metrics"; then wa_ok=yes; break; fi
			sleep 1
		done
		[ "$wa_ok" = yes ] || { warn "WhatsApp metrics endpoint did not respond"; ok=no; }
	fi
	for unit in "${units[@]}"; do
		if ! systemctl is-active -q "$unit"; then
			ok=no
			warn "$unit is not running:"
			journalctl -u "$unit" -n 15 --no-pager >&2 || true
		fi
	done
	[ $ok = yes ] || { warn "the panel or one of its services did not start"; false; }
	STAGE=

	printf '\n\033[1;32mDone.\033[0m\n\n'
	vpn-panel info
	if [ -f "$CONF/first-password" ]; then
		printf 'Panel password:         \033[1m%s\033[0m\n' "$(cat "$CONF/first-password")"
		rm -f "$CONF/first-password"
		printf '\nWrite the password down, it is not shown again. To make a new one: vpn-panel reset-password\n'
	fi
	printf 'The browser warns about the certificate because the panel made it itself. Continue past the warning.\n'

	local host
	host=$(sed -n 's/^  "public_host": "\(.*\)",$/\1/p' "$CONF/config.json")
	if [ $fresh = yes ] && [[ $host =~ ^[0-9.]+$ ]] && ! ip -4 -o addr | grep -qF " $host/"; then
		printf '\n'
		warn "this server is behind a shared address. In your provider's control panel, forward public ports to the VPN (UDP), the proxy (TCP) and the panel (TCP). If the public numbers are different, enter them in the panel under Settings."
	fi
}

main "$@"
