# VPN panel

One command turns a small Linux server into:

- **AmneziaWG VPN**: a WireGuard VPN with masked traffic, for networks that block ordinary WireGuard
- **Telegram proxy** ([mtg](https://github.com/9seconds/mtg)) that looks like a normal HTTPS site
- **WhatsApp proxy** (optional), for chat and media on iPhone and Android
- **AdGuard Home**: blocks ads and trackers for everyone on the VPN
- **A web panel** to manage all of it, on a computer or a phone

### Home LAN (L2TP) — optional service integration

The panel includes a Home LAN page for a separately provisioned L2TP server.
It displays the router connection settings, reveals the passwords on demand,
shows the PPP link state, and provides start, stop, restart and service logs.
The optional setup helper provisions the service but leaves it stopped. The current AmneziaWG,
Telegram, WhatsApp and AdGuard settings are unaffected.

Before provisioning the service, confirm that the provider can forward
public UDP port 1701 to the VPS, that the home router can retain its normal
internet route, and that the home LAN does not overlap with existing VPS routes.
Bare L2TP does not provide confidentiality. Do not use it for sensitive traffic.
Prefer an encrypted tunnel where the router supports one.

On an updated installation, `/opt/vpn-panel/setup-l2tp.py` is available.
Install the Debian/Ubuntu packages `xl2tpd`, `ppp`, `nftables`, `iptables`,
`iproute2` and `python3` first. Verify that UDP 1701 is unused; a newly
installed stock xl2tpd service may need to be stopped and disabled. Never
stop another existing VPN service just to free the port. Confirm `/dev/ppp`
exists. Then, for a restricted test only, replace the placeholders below:

```bash
sudo python3 /opt/vpn-panel/setup-l2tp.py setup \
  --lns-host YOUR_VPS_PUBLIC_HOST \
  --home-public-ip YOUR_HOME_PUBLIC_IPV4 \
  --home-lan 192.168.8.0/24 --allow-plaintext
```

The helper generates separate random tunnel and PPP passwords and creates a
private service configuration. Start it from **Home LAN (L2TP)** in the panel.
If your home public IP changes, stop L2TP in the panel, choose **Allow any IP**,
confirm, then start L2TP again. For new setups, `--home-public-ip any` selects
this mode explicitly. Restore a fixed source IP later using **Save IP**.
The firewall guard is installed before the service listens. Tunnel and PPP
credentials, LAN subnet and other VPN services remain unchanged. Allowing any IP
exposes UDP 1701 to connection attempts from all IPv4 addresses; it does not
provide encryption. Prefer a fixed source restriction or encrypted tunnel when possible.
It refuses overlapping routes, an occupied listener, missing dependencies,
and an existing installation. Do not enable the router until the service runs
and the provider-side UDP port mapping is confirmed. The helper does not open
ports at the provider or change router settings.

The service integration expects a root-managed `vpn-panel-l2tp.service`
systemd unit and `/etc/vpn-panel/l2tp-profile.json` (mode `0600`). Provisioning
must configure a dedicated PPP interface called `vpnl2tp0`, authenticate the
router using CHAP and a separate tunnel secret, enforce the chosen UDP 1701 source
policy (single IPv4 or explicit `any`), and install only the home-LAN destination
route on the VPS while the link is up. It must block tunnel forwarding in both
directions and must not masquerade home traffic or modify the default route.
Do not create the profile until those service and firewall requirements are met.
The profile fields are `host`, `hostname`, `username`, `tunnel_password`,
`password`, `local_ip`, `peer_ip`, `home_lan`, and `allowed_source`. The secrets
must match the provisioned server and are excluded from the ordinary panel
backup; keep a separate private backup. No actual credentials belong in Git.

After enabling the router VPN, compare the home's public IP before and after
connection and verify the VPS can reach a known LAN host. If normal internet
access fails or its public IP changes, disconnect and investigate router routing.
The PPP link indicator alone is not proof of LAN reachability or split routing.

## Install

You need a server with Debian 12 or newer, or Ubuntu 22.04 or newer. Run this as root:

```bash
curl -fsSL https://raw.githubusercontent.com/bataineh077/vpn-panel/main/install.sh | sudo bash
```

If the server has no `sudo` and you are already root, leave the word `sudo` out.

At the end you see the address of the panel, the user name and the password. The browser warns about the certificate, because the panel made it itself. Continue past the warning.

Then open **VPN users**, press **Connect** next to "My phone", and scan the QR code with the **AmneziaWG** app ([iPhone](https://apps.apple.com/app/amneziawg/id6478942365), [Android](https://play.google.com/store/apps/details?id=org.amnezia.awg)). The ordinary WireGuard app does not work.

## Update an existing installation (prebuilt panel)

The branch updater uses a tested, prebuilt panel package from the dedicated
`panel-update-home-lan-l2tp-20261231-3` GitHub prerelease. A repository maintainer must push
that tag and wait for the **Build panel update** workflow to succeed and publish
its two archives and `SHA256SUMS`. This is an explicitly addressed prerelease,
not a replacement for the upstream latest release.

On an existing server, run:

```bash
curl -fsSL https://raw.githubusercontent.com/bataineh077/vpn-panel/refs/heads/feature/home-lan-l2tp/update.sh | sudo bash
```

If already logged in as root, omit `sudo`. The updater:

- Downloads the prebuilt Linux package for the server architecture and verifies its SHA-256 checksum before installation or backup.
- Reuses the installed AmneziaWG tools and, when present, existing Telegram/AdGuard binaries and the WhatsApp container image. This panel update does not upgrade those separate components.
- Saves the configuration backup in `/var/backups` and retains existing users, keys, Telegram secret and settings.
- Installs or enables WhatsApp support, downloading the official container if needed, then restarts the affected services and checks their status.
- Removes temporary files. No Go compiler, source compilation or Go module downloads are needed on the VPS.

The server still needs outbound network access and free disk space; Docker is
required if enabling WhatsApp. If the release is unavailable, wait for the
workflow to complete before retrying. If custom WhatsApp ports are needed,
append installer options after `sudo bash -s --` as documented below.

## What the panel does

| Page | Features |
|---|---|
| Overview | Who is online, current speed, data used, processor, memory, disk, charts for 1 hour to 30 days |
| VPN users | Add, pause, or soft-delete users. View deleted users and their saved data. QR code or file for active accounts, data and speed limits, expiry, traffic per day |
| Telegram | iPhone and Android links, QR code, manual proxy details, connections, traffic, new link if the old one leaked |
| WhatsApp | Copyable chat and media settings, proxy status, available connection statistics, start/stop/restart |
| Ad block | Switch blocking on or off, block apps such as TikTok, block or allow sites, full AdGuard Home |
| Server | Restart services, read logs, activity list with sign-ins and changes |
| Settings | Public address and ports, DNS, password, backup |

Good to know:

- If AdGuard Home stops, VPN users are sent to a public DNS server (1.1.1.1) until it is back, so the internet keeps working.
- If the VPN process dies, the panel starts it again.
- The Telegram proxy has **one shared link**. mtg cannot tell its users apart, so there are no limits per person there.
- AdGuard Home keeps a log of the site names that VPN users look up for 24 hours. You can turn it off in AdGuard Home under Settings, General settings.

## Deleted VPN users

Choose **Delete** next to a user or inside their details. This revokes their peer
access without erasing their record or last sampled traffic counters. Use **Show deleted users** to open the read-only archive; select **View data** for their
saved settings, last connection, deletion date, traffic totals and the 30-day
chart ending at deletion. Names and IP addresses can be assigned to new users;
a new account has its own ID and keys. Archived accounts cannot be enabled,
edited or configured. Deleted users do not count toward the current user total,
but their previously recorded traffic remains in the overview's historical totals.
Records permanently removed in earlier releases cannot be recovered by this update.

## Application blocking

Select an app in **Ad block**. Blocking an app turns on AdGuard protection, sets
its global blocked-app schedule to always active, makes VPN clients with matching IPs inherit
the global app list and clears the DNS server cache. The panel also enables forced
DNS; ordinary DNS (TCP/UDP port 53) is redirected to AdGuard, and standard encrypted
DNS on TCP/UDP port 853 is rejected while AdGuard is healthy. Other selected apps
remain selected. Selecting an already-blocked app unblocks it.

DNS-based blocking is not an application firewall: encrypted DNS over HTTPS,
existing connections, direct IP traffic and devices not using the VPN may bypass
it. Disable strict Private DNS (Android) and any browser/app secure DNS override,
reconnect the VPN and restart the app to discard cached connections. If AdGuard
is unavailable, the existing public-DNS fallback temporarily disables enforcement.
To check a block on the server, query the VPN gateway (shown under Settings) with
`dig @10.66.66.1 facebook.com` (replace the gateway if different), and confirm that
AdGuard's query log reports the Facebook service rule. Test on a VPN-connected
phone, then unblock Facebook and check that it resolves again. A configured block
is not proof that every device's traffic is blocked.

## Ports

| Port | Used for |
|---|---|
| 51443 UDP | VPN |
| 443 TCP | Telegram proxy |
| 8443 TCP | panel |

If one is taken, the installer picks another and shows it. Open these ports in your provider's firewall if it has one.

**Shared IP address (NAT servers):** forward three public ports to the ports above in your provider's control panel. If the public numbers are different, give them to the installer or enter them later under **Settings**:

```bash
curl -fsSL https://raw.githubusercontent.com/bataineh077/vpn-panel/main/install.sh | sudo bash -s -- \
  --public-vpn-port 20001 --public-proxy-port 20002 --public-panel-port 0
```

`--public-panel-port 0` means the panel is not forwarded. It is then only reachable through the VPN, which is also the safest choice.

All options: `curl -fsSL .../install.sh | bash -s -- --help`

## Telegram proxy links

On the Telegram page, use the iPhone HTTPS link or the Android direct Telegram link.
If neither opens, copy the MTProto proxy type, server, public port and secret from
Manual proxy configuration and enter them in Telegram's proxy settings.

## Optional WhatsApp proxy

This version also supports the official [WhatsApp chat proxy](https://github.com/WhatsApp/proxy)
for messages and media (not voice or video calls). It runs in a Docker container
separate from Telegram, with its own systemd service. Build this modified source
on Linux before installing; the upstream release does not contain these changes.

```bash
./build.sh amd64
sudo ./install.sh --package dist/vpn-panel_linux_amd64.tar.gz --with-whatsapp
```

For ARM64, use `arm64` in both commands (the official image must support your architecture).
The installer installs Docker if needed, pulls Meta's official image and starts the proxy.
Docker needs extra disk space and RAM; check the available resources on a small VPS first.
Existing installations are not automatically opted in, and subsequent updates of an
enabled proxy keep it enabled. `--no-whatsapp` stops and disables the proxy.

Default TCP ports (a different free port may be selected):

| Port | Purpose |
| --- | --- |
| 443 | Existing Telegram proxy |
| 9444 | WhatsApp chat (container port 443) |
| 587 | WhatsApp media (container port 587) |
| 8199 | WhatsApp metrics, loopback only; do not forward this port |

Open or forward the WhatsApp chat and media TCP ports in the provider's firewall.
For a shared-IP server, set the provider's assigned public ports using
`--public-whatsapp-chat-port` and `--public-whatsapp-media-port`.
If local ports need changing, use `--whatsapp-chat-port`, `--whatsapp-media-port`,
and `--whatsapp-metrics-port`. The panel rejects collisions with its other TCP ports.
Docker publishes the two client ports; use provider firewall rules or Docker-compatible
firewall rules to limit exposure if desired. Do not publish the metrics port.

Open **WhatsApp** in the panel for the public host, chat and media ports,
copy buttons, service status and controls. The **Server** page includes the
service logs. On either iPhone or Android, open WhatsApp's Settings > Storage
and data > Proxy, set up a proxy with those values and save it.

## Commands on the server

```bash
vpn-panel info             # addresses and links
vpn-panel reset-password   # new panel password
vpn-panel backup FILE      # save users, keys and settings
vpn-panel restore FILE     # load them, also on a new server
```

Remove everything but keep settings and keys (add `--purge` to delete those too):

```bash
sudo ./install.sh --uninstall
```

## An existing AmneziaWG server

If `/etc/amnezia/amneziawg/awg0.conf` or `/etc/mtg.toml` is already there, the installer takes it over with the same keys, ports and proxy secret, so devices stay set up. It makes a backup in `/var/backups` first and puts everything back if the installation fails.

## Security

- The panel only uses HTTPS. After five wrong passwords an address has to wait ten minutes.
- To use your own certificate, replace `/etc/vpn-panel/tls.crt` and `tls.key`, then run `systemctl restart vpn-panel`.
- The panel runs as root, because it manages the VPN and the firewall. The proxy and AdGuard Home run as separate users without rights.
- `config.json` and backups contain private keys. Keep them safe.
- Downloads of mtg and AdGuard Home are checked against fixed checksums.

## Build it yourself

You need Go, git, make and gcc.

```bash
go test ./...
./build.sh amd64
sudo ./install.sh --package dist/vpn-panel_linux_amd64.tar.gz
```

To publish a release, push a tag such as `v0.2.0`. GitHub builds it, tries a real installation, and publishes it.

## Licenses

The panel is under the MIT license. The release package also contains [amneziawg-go](https://github.com/amnezia-vpn/amneziawg-go) (MIT) and [amneziawg-tools](https://github.com/amnezia-vpn/amneziawg-tools) (GPL-2.0), built from the versions named in `build.sh`. mtg (MIT) and AdGuard Home (GPL-3.0) are downloaded from their own releases.
