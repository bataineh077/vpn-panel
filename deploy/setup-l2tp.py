#!/usr/bin/env python3
"""Optional, single-router L2TP lab service. Never runs during panel updates."""
import argparse
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import sys

CONF = Path('/etc/vpn-panel')
DIR = CONF / 'l2tp'
PROFILE = CONF / 'l2tp-profile.json'
HELPER = Path('/usr/local/libexec/vpn-panel-l2tp')
UNIT = Path('/etc/systemd/system/vpn-panel-l2tp.service')
RUNTIME = Path('/run/vpn-panel-l2tp')
IFACE = 'vpnl2tp0'
TABLE = 'vpn_panel_l2tp_guard'


def run(*args, **kwargs):
    return subprocess.run(args, check=True, text=True, **kwargs)


def output(*args):
    return run(*args, capture_output=True).stdout


def exists(*args):
    return subprocess.run(args, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0


def require(condition, message):
    if not condition:
        raise ValueError(message)


def private_network(value):
    net = ipaddress.IPv4Network(value)
    blocks = [ipaddress.IPv4Network(x) for x in ('10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16')]
    require(any(net.subnet_of(block) for block in blocks), 'Use an RFC1918 private network')
    return net


def public_source(value):
    addr = ipaddress.IPv4Address(value)
    require(addr.is_global and not addr.is_multicast, 'A single public home IPv4 address is required')
    return str(addr)


def allowed_source(value):
    # Explicit opt-in: invalid or missing sources must never open the listener.
    return 'any' if value == 'any' else public_source(value)


def host_name(value):
    try:
        return str(ipaddress.IPv4Address(value))
    except ValueError:
        require(len(value) <= 200 and '.' in value and all(re.fullmatch(r'[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?', part) for part in value.split('.')), 'Invalid LNS host')
        return value


def routes_clear(lan, tunnel):
    for route in json.loads(output('ip', '-j', '-4', 'route', 'show', 'table', 'all')):
        dst = route.get('dst', 'default')
        if dst == 'default':
            continue
        other = ipaddress.IPv4Network(dst, strict=False)
        require(not lan.overlaps(other) and not tunnel.overlaps(other), f'Overlapping VPS route: {other}')


def write(path, data, mode=0o600):
    with path.open('x', encoding='utf-8') as f:
        os.fchmod(f.fileno(), mode)
        f.write(data)


def profile():
    p = json.loads(PROFILE.read_text(encoding='utf-8'))
    allowed_source(p['allowed_source'])
    lan = private_network(p['home_lan'])
    tunnel = ipaddress.IPv4Network(p['local_ip'] + '/30', strict=False)
    private_network(str(tunnel))
    require(lan.prefixlen >= 16 and not lan.overlaps(tunnel) and list(tunnel.hosts()) == [ipaddress.IPv4Address(p['local_ip']), ipaddress.IPv4Address(p['peer_ip'])], 'Invalid tunnel or LAN configuration')
    return p, lan, tunnel


def rule(source):
    source = allowed_source(source)
    match = [] if source == 'any' else ['-s', source]
    return ['-p', 'udp', '--dport', '1701', *match, '-m', 'comment', '--comment', 'vpn-panel-l2tp', '-j', 'ACCEPT']


def guard_up():
    p, lan, tunnel = profile()
    routes_clear(lan, tunnel)
    require(not output('ss', '-H', '-lun', 'sport = :1701').strip(), 'UDP 1701 is already in use')
    require(not exists('ip', 'link', 'show', IFACE), 'Dedicated PPP interface is already in use')
    require(not exists('nft', 'list', 'table', 'inet', TABLE), 'Existing L2TP firewall table; inspect before retrying')
    source = allowed_source(p['allowed_source'])
    source_guard = '' if source == 'any' else f'  udp dport 1701 ip saddr != {source} drop\n'
    rules = f'''table inet {TABLE} {{
 chain input {{ type filter hook input priority -150; policy accept;
  udp dport 1701 meta nfproto ipv6 drop
{source_guard}  iifname "{IFACE}" ip saddr {{ {lan}, {p['peer_ip']} }} ct state established,related accept
  iifname "{IFACE}" drop
 }}
 chain forward {{ type filter hook forward priority -150; policy accept;
  iifname "{IFACE}" drop
  oifname "{IFACE}" drop
 }}
 chain output {{ type filter hook output priority -150; policy accept;
  oifname "{IFACE}" ip daddr {{ {lan}, {p['peer_ip']} }} accept
  oifname "{IFACE}" drop
 }}
}}
'''
    run('nft', '-f', '-', input=rules)
    write(RUNTIME / 'guard-owned', source)
    run('iptables', '-w', '10', '-I', 'INPUT', '1', *rule(source))
    # Permit replies to connections originating on the VPS only. The earlier
    # nft guard drops every other packet from the PPP interface.
    run('iptables', '-w', '10', '-I', 'INPUT', '1', '-i', IFACE, '-m', 'conntrack', '--ctstate', 'RELATED,ESTABLISHED', '-m', 'comment', '--comment', 'vpn-panel-l2tp', '-j', 'ACCEPT')


def guard_down():
    marker = RUNTIME / 'guard-owned'
    if not marker.is_file():
        return
    source = allowed_source(marker.read_text())
    for args in (rule(source), ['-i', IFACE, '-m', 'conntrack', '--ctstate', 'RELATED,ESTABLISHED', '-m', 'comment', '--comment', 'vpn-panel-l2tp', '-j', 'ACCEPT']):
        if exists('iptables', '-w', '10', '-C', 'INPUT', *args):
            run('iptables', '-w', '10', '-D', 'INPUT', *args)
    if exists('nft', 'list', 'table', 'inet', TABLE):
        run('nft', 'delete', 'table', 'inet', TABLE)
    marker.unlink()


def link_up(args):
    p, lan, _ = profile()
    require(len(args) >= 5 and args[0] == IFACE and args[3] == p['local_ip'] and args[4] == p['peer_ip'], 'PPP link does not match installed profile')
    # Never replace an existing route. Linux removes this device route when
    # PPP disconnects. No default route or masquerading is installed.
    run('ip', '-4', 'route', 'add', str(lan), 'dev', IFACE, 'src', p['local_ip'])


def setup(args):
    require(args.allow_plaintext, 'Plain L2TP does not encrypt traffic. Explicit --allow-plaintext is required for a restricted test.')
    require(CONF.is_dir() and (CONF / 'config.json').is_file(), 'Install VPN panel first')
    require(not any(x.exists() for x in (DIR, PROFILE, HELPER, UNIT)), 'An L2TP installation already exists; no files were overwritten')
    source = allowed_source(args.home_public_ip)
    host = host_name(args.lns_host)
    lan = private_network(args.home_lan)
    tunnel = private_network(args.tunnel_network)
    require(lan.prefixlen >= 16 and tunnel.prefixlen == 30 and not lan.overlaps(tunnel), 'Use a nonoverlapping private LAN and /30 tunnel network')
    for cmd in ('xl2tpd', 'pppd', 'nft', 'iptables', 'ip', 'ss', 'systemctl'):
        require(shutil.which(cmd), f'Missing dependency: {cmd}')
    for path in ('/dev/ppp', '/etc/ppp/options', '/etc/ppp/chap-secrets', '/etc/ppp/ip-up', '/etc/ppp/ip-down'):
        require(Path(path).exists(), f'Missing dependency: {path}')
    routes_clear(lan, tunnel)
    require(not output('ss', '-H', '-lun', 'sport = :1701').strip(), 'UDP 1701 is already occupied; do not modify the existing service')
    require(not exists('ip', 'link', 'show', IFACE), 'PPP interface already exists')
    require(not exists('nft', 'list', 'table', 'inet', TABLE), 'L2TP firewall table already exists')
    local, peer = map(str, tunnel.hosts())
    p = dict(host=host, hostname='home-router', username='home-router', tunnel_password=secrets.token_hex(16), password=secrets.token_hex(16), local_ip=local, peer_ip=peer, home_lan=str(lan), allowed_source=source)
    DIR.mkdir(mode=0o700)
    write(DIR / 'xl2tpd.conf', f'''[global]
port = 1701
; IPv4 only
listen-addr = 0.0.0.0
auth file = {DIR}/l2tp-secrets
[lns default]
ip range = {peer}-{peer}
local ip = {local}
hostname = vpn-panel-lns
require chap = yes
refuse pap = yes
require authentication = yes
challenge = yes
pppoptfile = {DIR}/ppp-options
''')
    write(DIR / 'l2tp-secrets', f"vpn-panel-lns {p['hostname']} {p['tunnel_password']}\n")
    write(DIR / 'chap-secrets', f"{p['username']} vpn-panel-lns {p['password']} {peer}\n")
    write(DIR / 'ppp-options', f'''name vpn-panel-lns
auth
require-chap
refuse-pap
refuse-eap
ifname {IFACE}
nodefaultroute
noproxyarp
noipv6
mtu 1400
mru 1400
lcp-echo-interval 30
lcp-echo-failure 3
''')
    write(DIR / 'ip-up', f'#!/bin/sh\nexec {HELPER} link-up "$@"\n', 0o700)
    write(DIR / 'ip-down', '#!/bin/sh\nexit 0\n', 0o700)
    HELPER.parent.mkdir(parents=True, exist_ok=True)
    write(HELPER, Path(__file__).read_text(encoding='utf-8'), 0o700)
    write(UNIT, '''[Unit]
Description=VPN panel restricted home LAN L2TP
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
UMask=0077
RuntimeDirectory=vpn-panel-l2tp
RuntimeDirectoryMode=0700
ExecStartPre=/usr/local/libexec/vpn-panel-l2tp guard-up
ExecStart=/usr/sbin/xl2tpd -D -c /etc/vpn-panel/l2tp/xl2tpd.conf -s /etc/vpn-panel/l2tp/l2tp-secrets -p /run/vpn-panel-l2tp/pid -C /run/vpn-panel-l2tp/control
ExecStopPost=/usr/local/libexec/vpn-panel-l2tp guard-down
KillMode=control-group
BindReadOnlyPaths=/etc/vpn-panel/l2tp/ppp-options:/etc/ppp/options /etc/vpn-panel/l2tp/chap-secrets:/etc/ppp/chap-secrets /etc/vpn-panel/l2tp/ip-up:/etc/ppp/ip-up /etc/vpn-panel/l2tp/ip-down:/etc/ppp/ip-down
''', 0o644)
    run('systemctl', 'daemon-reload')
    write(PROFILE, json.dumps(p, indent=2) + '\n')
    print('L2TP configured but stopped. Use Home LAN (L2TP) in the panel to start the restricted test.')


def main():
    os.umask(0o077)
    require(os.geteuid() == 0, 'Run as root')
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest='action', required=True)
    install = actions.add_parser('setup')
    install.add_argument('--lns-host', required=True)
    install.add_argument('--home-public-ip', required=True, help='Single public IPv4, or any to allow dynamic IPv4 sources')
    install.add_argument('--home-lan', default='192.168.8.0/24')
    install.add_argument('--tunnel-network', default='10.254.73.0/30')
    install.add_argument('--allow-plaintext', action='store_true')
    actions.add_parser('guard-up')
    actions.add_parser('guard-down')
    up = actions.add_parser('link-up')
    up.add_argument('args', nargs=argparse.REMAINDER)
    args = parser.parse_args()
    {'setup': lambda: setup(args), 'guard-up': guard_up, 'guard-down': guard_down, 'link-up': lambda: link_up(args.args)}[args.action]()


if __name__ == '__main__':
    try:
        main()
    except (ValueError, OSError, subprocess.CalledProcessError) as error:
        print(f'L2TP: {error}', file=sys.stderr)
        sys.exit(1)
