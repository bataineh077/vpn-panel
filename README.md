# VPN panel

One command turns a small Linux server into:

- **AmneziaWG VPN**: a WireGuard VPN with masked traffic, for networks that block ordinary WireGuard
- **Telegram proxy** ([mtg](https://github.com/9seconds/mtg)) that looks like a normal HTTPS site
- **AdGuard Home**: blocks ads and trackers for everyone on the VPN
- **A web panel** to manage all of it, on a computer or a phone

## Install

You need a server with Debian 12 or newer, or Ubuntu 22.04 or newer. Run this as root:

```bash
curl -fsSL https://raw.githubusercontent.com/bataineh077/vpn-panel/main/install.sh | sudo bash
```

If the server has no `sudo` and you are already root, leave the word `sudo` out.

At the end you see the address of the panel, the user name and the password. The browser warns about the certificate, because the panel made it itself. Continue past the warning.

Then open **VPN users**, press **Connect** next to "My phone", and scan the QR code with the **AmneziaWG** app ([iPhone](https://apps.apple.com/app/amneziawg/id6478942365), [Android](https://play.google.com/store/apps/details?id=org.amnezia.awg)). The ordinary WireGuard app does not work.

**Update:** run the same command again. Users, keys and settings are kept.

## What the panel does

| Page | Features |
|---|---|
| Overview | Who is online, current speed, data used, processor, memory, disk, charts for 1 hour to 30 days |
| VPN users | Add, pause and delete users. QR code or file for each. Data limit, speed limits, last day of access, traffic per day |
| Telegram | Link and QR code, connections, traffic, new link if the old one leaked |
| Ad block | Switch blocking on or off, block apps such as TikTok, block or allow sites, full AdGuard Home |
| Server | Restart services, read logs, activity list with sign-ins and changes |
| Settings | Public address and ports, DNS, password, backup |

Good to know:

- If AdGuard Home stops, VPN users are sent to a public DNS server (1.1.1.1) until it is back, so the internet keeps working.
- If the VPN process dies, the panel starts it again.
- The Telegram proxy has **one shared link**. mtg cannot tell its users apart, so there are no limits per person there.
- AdGuard Home keeps a log of the site names that VPN users look up for 24 hours. You can turn it off in AdGuard Home under Settings, General settings.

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

## Commands on the server

```bash
vpn-panel info             # addresses and links
vpn-panel reset-password   # new panel password
vpn-panel backup FILE      # save users, keys and settings
vpn-panel restore FILE     # load them, also on a new server
```

Remove everything but keep settings and keys (add `--purge` to delete those too):

```bash
curl -fsSL https://raw.githubusercontent.com/bataineh077/vpn-panel/main/install.sh | sudo bash -s -- --uninstall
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
