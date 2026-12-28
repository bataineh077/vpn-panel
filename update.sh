#!/usr/bin/env bash
# Update an existing installation from the mobile-links / WhatsApp branch.
# This builds only the panel and reuses the already installed VPN tools.
set -Eeuo pipefail
WORK=
BACKUP=

main() {
	local repo=bataineh077/vpn-panel branch=feature/vpn-user-archive-adblock-fix
	local arch go_sha go_version go_bin archive minimum installed_version
	[ "$(id -u)" = 0 ] || { echo "Run this updater as root (sudo bash)." >&2; exit 1; }
	[ -f /etc/vpn-panel/config.json ] && [ -x /usr/local/bin/vpn-panel ] || {
		echo "This updater requires an existing VPN panel installation." >&2; exit 1;
	}
	case "$(uname -m)" in
		x86_64) arch=amd64 ;;
		aarch64) arch=arm64 ;;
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

	# Respect the compiler requirement in the downloaded project. Reuse a
	# compatible local compiler, or select a stable release from Go's official
	# release metadata instead of relying on one hard-coded archive URL.
	minimum=$(awk '$1 == "go" { print $2; exit }' "$work/source/go.mod")
	[[ "$minimum" =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ ]] || { echo 'Invalid Go version in go.mod.' >&2; return 1; }
	go_bin=''
	if command -v go >/dev/null; then
		installed_version=$(GOTOOLCHAIN=local go version | awk '{ print $3 }' | sed 's/^go//' || true)
		if [[ "$installed_version" =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ ]] &&
			printf '%s\n%s\n' "$minimum" "$installed_version" | sort -V -C; then
			go_bin=$(command -v go)
			printf 'Using installed Go %s...\n' "$installed_version"
		fi
	fi
	if [ -z "$go_bin" ]; then
		printf 'Finding available stable Go releases (requires Go %s or newer)...\n' "$minimum"
		curl -fsSL --retry 2 'https://go.dev/dl/?mode=json&include=all' -o "$work/go-releases.json"
		python3 - "$work/go-releases.json" "$minimum" "$arch" > "$work/go-candidates.txt" <<'PY'
import json, re, sys

path, minimum, arch = sys.argv[1:]
def version(value):
    match = re.fullmatch(r'(?:go)?(\d+)\.(\d+)(?:\.(\d+))?', value)
    return tuple(int(n or 0) for n in match.groups()) if match else None

with open(path, encoding='utf-8') as f:
    releases = json.load(f)
required = version(minimum)
candidates = []
for release in releases:
    name = release.get('version', '')
    number = version(name)
    if not release.get('stable') or number is None or number < required:
        continue
    expected = f'{name}.linux-{arch}.tar.gz'
    for item in release.get('files', []):
        sha = item.get('sha256', '')
        if (item.get('os') == 'linux' and item.get('arch') == arch
                and item.get('kind') == 'archive' and item.get('filename') == expected
                and re.fullmatch(r'[0-9a-f]{64}', sha)):
            candidates.append((number, name, expected, sha))
            break
if not candidates:
    print(f'No stable Go release matching Go {minimum} or newer is listed for linux/{arch}.', file=sys.stderr)
    sys.exit(1)
for _, name, filename, sha in sorted(candidates, reverse=True)[:8]:
    print(name, filename, sha)
PY
		while read -r go_version archive go_sha; do
			printf 'Downloading %s (%s)...\n' "$go_version" "$arch"
			if ! curl -fsSL --retry 2 "https://go.dev/dl/$archive" -o "$work/go.tar.gz" &&
				! curl -fsSL --retry 2 "https://dl.google.com/go/$archive" -o "$work/go.tar.gz"; then
				echo "Download failed for $go_version; trying another compatible release." >&2
				continue
			fi
			printf '%s  %s\n' "$go_sha" "$work/go.tar.gz" | sha256sum -c -
			tar -xzf "$work/go.tar.gz" -C "$work/toolchain"
			rm "$work/go.tar.gz"
			go_bin="$work/toolchain/go/bin/go"
			break
		done < "$work/go-candidates.txt"
		[ -n "$go_bin" ] || { echo 'All listed compatible Go archive downloads failed. No update was installed.' >&2; return 1; }
	fi
	export GOCACHE="$work/gocache" GOMODCACHE="$work/gomodcache"
	export GOTOOLCHAIN=local CGO_ENABLED=0 GOMAXPROCS=1 GOOS=linux GOARCH="$arch"
	local out="$work/package/vpn-panel"
	mkdir -p "$out/licenses"
	(
		cd "$work/source"
		printf 'Testing VPN panel source...\n'
		"$go_bin" test -p=1 ./...
		"$go_bin" build -p=1 -trimpath -ldflags "-s -w -X main.version=vpn-user-archive-adblock-fix" -o "$out/vpn-panel" .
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
