package main

import (
	"errors"
	"fmt"
	"log"
	"net/netip"
	"strings"
	"time"
)

// All rules live in chains of our own, so removing them never touches rules
// that belong to somebody else.
type jump struct{ table, from, chain string }

var jumps = []jump{
	{"filter", "INPUT", "VPNPANEL-IN"},
	{"filter", "FORWARD", "VPNPANEL-FWD"},
	{"mangle", "FORWARD", "VPNPANEL-MSS"},
	{"nat", "PREROUTING", "VPNPANEL-PRE"},
	{"nat", "POSTROUTING", "VPNPANEL-POST"},
}

func ipt(args ...string) error {
	_, err := run("iptables", append([]string{"-w", "10"}, args...)...)
	return err
}

type fwRule struct {
	table, chain, rule string
}

// firewallRules lists the rules for a configuration. dnsOK says whether
// AdGuard Home is answering; when it is not, VPN users get a public DNS
// server instead, so that a broken ad blocker never cuts off the internet.
func firewallRules(c *Config, dnsOK bool) []fwRule {
	var r []fwRule
	add := func(table, chain, format string, a ...any) {
		r = append(r, fwRule{table, chain, fmt.Sprintf(format, a...)})
	}
	gw, net := c.gateway(), c.subnet()

	add("filter", "VPNPANEL-IN", "-p udp --dport %d -j ACCEPT", c.VPN.Port)
	add("filter", "VPNPANEL-IN", "-p tcp --dport %d -j ACCEPT", c.Panel.Port)
	if c.Proxy.Installed {
		add("filter", "VPNPANEL-IN", "-p tcp --dport %d -j ACCEPT", c.Proxy.Port)
	}
	add("filter", "VPNPANEL-IN", "-i %s -d %s -p udp --dport 53 -j ACCEPT", iface, gw)
	add("filter", "VPNPANEL-IN", "-i %s -d %s -p tcp --dport 53 -j ACCEPT", iface, gw)

	if c.VPN.Isolate {
		add("filter", "VPNPANEL-FWD", "-i %s -o %s -j DROP", iface, iface)
	}
	if c.AdGuard.Installed && dnsOK && c.VPN.ForceDNS {
		// Do not let standard DNS-over-TLS or DNS-over-QUIC bypass AdGuard.
		// Automatic Private DNS can fall back to ordinary DNS; strict mode
		// must be disabled on the device. HTTPS DNS cannot be identified here.
		for _, proto := range []string{"tcp", "udp"} {
			add("filter", "VPNPANEL-FWD", "-i %s -p %s --dport 853 -j REJECT", iface, proto)
		}
	}
	add("filter", "VPNPANEL-FWD", "-i %s -s %s -j ACCEPT", iface, net)
	add("filter", "VPNPANEL-FWD", "-o %s -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT", iface)

	add("mangle", "VPNPANEL-MSS", "-o %s -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu", iface)
	add("mangle", "VPNPANEL-MSS", "-i %s -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu", iface)

	for _, proto := range []string{"udp", "tcp"} {
		switch {
		case !c.AdGuard.Installed || !dnsOK:
			add("nat", "VPNPANEL-PRE", "-i %s -d %s -p %s --dport 53 -j DNAT --to-destination %s:53", iface, gw, proto, fallbackDNS)
		case c.VPN.ForceDNS:
			add("nat", "VPNPANEL-PRE", "-i %s ! -d %s -p %s --dport 53 -j DNAT --to-destination %s:53", iface, gw, proto, gw)
		}
	}
	// Many hosts cannot reach their own public address from inside. These
	// rules let VPN users open the proxy and the panel by public address.
	if a, err := netip.ParseAddr(c.PublicHost); err == nil && a.Is4() {
		if c.Proxy.Installed {
			add("nat", "VPNPANEL-PRE", "-i %s -d %s -p tcp --dport %d -j REDIRECT --to-ports %d", iface, a, c.Proxy.PublicPort, c.Proxy.Port)
		}
		if c.Panel.PublicPort != 0 {
			add("nat", "VPNPANEL-PRE", "-i %s -d %s -p tcp --dport %d -j REDIRECT --to-ports %d", iface, a, c.Panel.PublicPort, c.Panel.Port)
		}
	}
	add("nat", "VPNPANEL-POST", "-s %s ! -o %s -j MASQUERADE", net, iface)
	return r
}

func firewallUp(c *Config, dnsOK bool) error {
	for _, j := range jumps {
		ipt("-t", j.table, "-N", j.chain) // fails if it exists, which is fine
		if err := ipt("-t", j.table, "-F", j.chain); err != nil {
			return err
		}
	}
	var firstErr error
	for _, r := range firewallRules(c, dnsOK) {
		if err := ipt(append([]string{"-t", r.table, "-A", r.chain}, strings.Fields(r.rule)...)...); err != nil {
			log.Printf("firewall: %v", err)
			// Without the MSS rule things still work, just less well.
			if firstErr == nil && r.table != "mangle" {
				firstErr = err
			}
		}
	}
	for _, j := range jumps {
		if ipt("-t", j.table, "-C", j.from, "-j", j.chain) != nil {
			if err := ipt("-t", j.table, "-I", j.from, "1", "-j", j.chain); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// Inspect the table after cleanup instead of assuming that an unsuccessful
// delete means the rule was already absent. Other applications (e.g. Docker)
// can also be modifying iptables. Never flush a built-in or unrelated chain.
func firewallDown() error {
	var errs []error
	for _, j := range jumps {
		if err := removeFirewallJump(j, func(args ...string) (string, error) {
			return run("iptables", append([]string{"-w", "10", "-t", j.table}, args...)...)
		}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func removeFirewallJump(j jump, command func(...string) (string, error)) error {
	ownedJump := "-A " + j.from + " -j " + j.chain
	ownedChain := "-N " + j.chain
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		rules, err := command("-S")
		if err != nil {
			lastErr = err
		} else {
			count := 0
			chain := false
			for _, line := range strings.Split(rules, "\n") {
				switch strings.TrimSpace(line) {
				case ownedJump:
					count++
				case ownedChain:
					chain = true
				}
			}
			if count == 0 && !chain {
				return nil
			}
			for i := 0; i < count; i++ {
				if _, err := command("-D", j.from, "-j", j.chain); err != nil {
					lastErr = err
					break
				}
			}
			if chain {
				if _, err := command("-F", j.chain); err != nil {
					lastErr = err
				}
				if _, err := command("-X", j.chain); err != nil {
					lastErr = err
				}
			}
		}
		// Re-read the table on the next iteration, including after a transient
		// failure. No numeric rule positions are used (other rules may shift).
		time.Sleep(100 * time.Millisecond)
	}
	// Verify even the final attempt; never report success with stale rules.
	rules, err := command("-S")
	if err == nil {
		for _, line := range strings.Split(rules, "\n") {
			if line = strings.TrimSpace(line); line == ownedJump || line == ownedChain {
				return fmt.Errorf("firewall cleanup: %s/%s remains (last error: %v)", j.table, j.chain, lastErr)
			}
		}
		return nil
	}
	return fmt.Errorf("firewall cleanup: could not verify %s/%s: %w", j.table, j.chain, err)
}

// ---- speed limits ----

// shaperCommands returns the tc commands for users with a speed limit.
func shaperCommands(active []*User) [][]string {
	var down, up [][]string
	for i, u := range active {
		id := fmt.Sprintf("1:%x", i+16)
		prio := fmt.Sprint(i + 1)
		if u.DownKbps > 0 {
			rate := fmt.Sprintf("%dkbit", u.DownKbps)
			down = append(down,
				[]string{"class", "add", "dev", iface, "parent", "1:", "classid", id, "htb", "rate", rate, "burst", burst(u.DownKbps)},
				[]string{"qdisc", "add", "dev", iface, "parent", id, "fq_codel"},
				[]string{"filter", "add", "dev", iface, "parent", "1:", "protocol", "ip", "prio", prio, "u32", "match", "ip", "dst", u.IP + "/32", "flowid", id})
		}
		if u.UpKbps > 0 {
			up = append(up, []string{"filter", "add", "dev", iface, "parent", "ffff:", "protocol", "ip", "prio", prio, "u32", "match", "ip", "src", u.IP + "/32",
				"police", "rate", fmt.Sprintf("%dkbit", u.UpKbps), "burst", burst(u.UpKbps * 5), "drop", "flowid", ":1"})
		}
	}
	var out [][]string
	if len(down) > 0 {
		out = append(out, []string{"qdisc", "add", "dev", iface, "root", "handle", "1:", "htb", "default", "0"})
		out = append(out, down...)
	}
	if len(up) > 0 {
		out = append(out, []string{"qdisc", "add", "dev", iface, "handle", "ffff:", "ingress"})
		out = append(out, up...)
	}
	return out
}

// burst allows about 100 ms of traffic at once, and at least 32 KB. Uploads
// get five times that: they can only be dropped, not queued, and with a small
// burst a single upload would stay far below its limit.
func burst(kbps int) string {
	return fmt.Sprintf("%db", max(32*1024, kbps*1000/8/10))
}

func applyShaper(active []*User) error {
	if !ifaceUp() {
		return nil
	}
	run("tc", "qdisc", "del", "dev", iface, "root")
	run("tc", "qdisc", "del", "dev", iface, "ingress")
	for _, c := range shaperCommands(active) {
		if _, err := run("tc", c...); err != nil {
			return fmt.Errorf("could not set the speed limits: %w", err)
		}
	}
	return nil
}
