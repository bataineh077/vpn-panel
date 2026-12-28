package main

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var awgParamRe = regexp.MustCompile(`(?i)^(Jc|Jmin|Jmax|S[1-4]|H[1-4]|I[1-5]|J[1-3]|Itime)$`)

func isAWGParam(k string) bool { return awgParamRe.MatchString(k) }

// randomParams picks AmneziaWG masking values. They make the traffic of every
// server look different, which is what gets it past filters that know
// plain WireGuard.
func randomParams() []KV {
	s1 := randInt(15, 120)
	s2 := randInt(15, 120)
	for s1+56 == s2 || s1 == s2 {
		s2 = randInt(15, 120)
	}
	h := map[int64]bool{}
	for len(h) < 4 {
		h[randInt(5, 2147483000)] = true
	}
	p := []KV{{"Jc", "5"}, {"Jmin", "20"}, {"Jmax", "80"},
		{"S1", fmt.Sprint(s1)}, {"S2", fmt.Sprint(s2)}}
	i := 1
	for v := range h {
		p = append(p, KV{fmt.Sprintf("H%d", i), fmt.Sprint(v)})
		i++
	}
	return p
}

// renderAWG writes the server configuration. With quick set it includes the
// lines only awg-quick understands (addresses and hooks).
func renderAWG(c *Config, active []*User, quick bool) string {
	var b strings.Builder
	if quick {
		b.WriteString("# Written by vpn-panel. Changes made here are overwritten.\n")
	}
	b.WriteString("[Interface]\n")
	if quick {
		fmt.Fprintf(&b, "Address = %s\nMTU = %d\n", c.VPN.Address, c.VPN.MTU)
		b.WriteString("PostUp = /usr/local/bin/vpn-panel hook-up\nPreDown = /usr/local/bin/vpn-panel hook-down\n")
	}
	fmt.Fprintf(&b, "ListenPort = %d\nPrivateKey = %s\n", c.VPN.Port, c.VPN.PrivateKey)
	for _, kv := range c.VPN.Params {
		fmt.Fprintf(&b, "%s = %s\n", kv.K, kv.V)
	}
	for _, u := range active {
		if u.DeletedAt != 0 {
			continue
		}
		b.WriteString("\n")
		if quick {
			fmt.Fprintf(&b, "# %s\n", u.Name)
		}
		fmt.Fprintf(&b, "[Peer]\nPublicKey = %s\n", u.PublicKey)
		if u.PresharedKey != "" {
			fmt.Fprintf(&b, "PresharedKey = %s\n", u.PresharedKey)
		}
		fmt.Fprintf(&b, "AllowedIPs = %s/32\n", u.IP)
	}
	return b.String()
}

// clientConfig is what goes into the AmneziaWG app, as a file or QR code.
func clientConfig(c *Config, u *User) (string, error) {
	if u.PrivateKey == "" {
		return "", errors.New("this user was imported, so the panel does not have its private key. Create new keys to get a QR code")
	}
	dns := fallbackDNS
	if c.AdGuard.Installed {
		dns = c.gateway()
	}
	host := c.PublicHost
	if a, err := netip.ParseAddr(host); err == nil && a.Is6() {
		host = "[" + host + "]"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Interface]\nPrivateKey = %s\nAddress = %s/32\nDNS = %s\nMTU = %d\n", u.PrivateKey, u.IP, dns, c.VPN.MTU)
	for _, kv := range c.VPN.Params {
		fmt.Fprintf(&b, "%s = %s\n", kv.K, kv.V)
	}
	fmt.Fprintf(&b, "\n[Peer]\nPublicKey = %s\n", c.VPN.PublicKey)
	if u.PresharedKey != "" {
		fmt.Fprintf(&b, "PresharedKey = %s\n", u.PresharedKey)
	}
	fmt.Fprintf(&b, "Endpoint = %s:%d\nAllowedIPs = 0.0.0.0/0, ::/0\nPersistentKeepalive = 25\n", host, c.VPN.PublicPort)
	return b.String(), nil
}

// ---- reading an existing configuration ----

type confSection struct {
	name    string
	comment string
	kv      []KV
}

func (s confSection) get(k string) string {
	for _, kv := range s.kv {
		if strings.EqualFold(kv.K, k) {
			return kv.V
		}
	}
	return ""
}

func parseConf(text string) []confSection {
	var out []confSection
	comment := ""
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "":
			comment = ""
		case strings.HasPrefix(line, "#"):
			comment = strings.TrimSpace(strings.TrimLeft(line, "# "))
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			out = append(out, confSection{name: strings.ToLower(line[1 : len(line)-1]), comment: comment})
			comment = ""
		default:
			k, v, ok := strings.Cut(line, "=")
			if ok && len(out) > 0 {
				s := &out[len(out)-1]
				s.kv = append(s.kv, KV{strings.TrimSpace(k), strings.TrimSpace(v)})
			}
		}
	}
	return out
}

// importServer fills in the VPN part of the config from an awg-quick file.
func importServer(c *Config, text string) error {
	secs := parseConf(text)
	if len(secs) == 0 || secs[0].name != "interface" {
		return errors.New("no [Interface] section found")
	}
	in := secs[0]
	addr := ""
	for _, a := range strings.Split(in.get("Address"), ",") {
		if p, err := netip.ParsePrefix(strings.TrimSpace(a)); err == nil && p.Addr().Is4() {
			addr = p.String()
			break
		}
	}
	if addr == "" {
		return errors.New("the existing VPN has no IPv4 network")
	}
	port, _ := strconv.Atoi(in.get("ListenPort"))
	if !validPort(port) {
		return errors.New("the existing VPN has no ListenPort")
	}
	pub, err := publicFrom(in.get("PrivateKey"))
	if err != nil {
		return errors.New("the existing VPN has no usable PrivateKey")
	}
	mtu, _ := strconv.Atoi(in.get("MTU"))
	if mtu == 0 {
		mtu = 1280
	}
	c.VPN.Address, c.VPN.Port, c.VPN.MTU = addr, port, mtu
	c.VPN.PrivateKey, c.VPN.PublicKey = in.get("PrivateKey"), pub
	c.VPN.Params = nil
	for _, kv := range in.kv {
		if isAWGParam(kv.K) {
			c.VPN.Params = append(c.VPN.Params, kv)
		}
	}
	c.Users = nil
	for _, s := range secs[1:] {
		if s.name != "peer" {
			continue
		}
		p, err := netip.ParsePrefix(strings.TrimSpace(strings.Split(s.get("AllowedIPs"), ",")[0]))
		if err != nil || !p.IsSingleIP() {
			return fmt.Errorf("cannot import peer %s: it is not a single-address client", s.get("PublicKey"))
		}
		u := newUser("", p.Addr().String())
		u.PublicKey, u.PresharedKey, u.PrivateKey = s.get("PublicKey"), s.get("PresharedKey"), ""
		u.Name = s.comment
		if checkName(u.Name) != nil || c.nameTaken(u.Name, "") {
			u.Name = fmt.Sprintf("Imported %d", len(c.Users)+1)
		}
		c.Users = append(c.Users, u)
	}
	return nil
}

// attachClient gives an imported user its private key back, taken from the
// client's own configuration file.
func attachClient(c *Config, text, name string) error {
	secs := parseConf(text)
	if len(secs) == 0 {
		return errors.New("not a client configuration")
	}
	priv := secs[0].get("PrivateKey")
	pub, err := publicFrom(priv)
	if err != nil {
		return errors.New("no usable PrivateKey in the client configuration")
	}
	for _, u := range c.Users {
		if u.DeletedAt == 0 && u.PublicKey == pub {
			u.PrivateKey = priv
			if name != "" && checkName(name) == nil && !c.nameTaken(name, u.ID) {
				u.Name = name
			}
			return nil
		}
	}
	return errors.New("no VPN user has this key")
}

// ---- talking to the running VPN ----

func run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.WaitDelay = 2 * time.Second
	t := time.AfterFunc(20*time.Second, func() {
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
	})
	defer t.Stop()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Tests override this probe to avoid touching a real VPN during updates.
var ifaceUp = func() bool {
	_, err := net.InterfaceByName(iface)
	return err == nil
}

type peerStat struct {
	Endpoint  string
	Handshake int64
	Rx, Tx    uint64 // as seen by the server: Rx is the user's upload
}

func readPeers() (map[string]peerStat, error) {
	out, err := run("awg", "show", iface, "dump")
	if err != nil {
		return nil, err
	}
	return parseDump(out), nil
}

func parseDump(out string) map[string]peerStat {
	peers := map[string]peerStat{}
	for i, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\t")
		if i == 0 || len(f) < 8 {
			continue
		}
		hs, _ := strconv.ParseInt(f[4], 10, 64)
		rx, _ := strconv.ParseUint(f[5], 10, 64)
		tx, _ := strconv.ParseUint(f[6], 10, 64)
		ep := f[2]
		if ep == "(none)" {
			ep = ""
		}
		peers[f[0]] = peerStat{Endpoint: ep, Handshake: hs, Rx: rx, Tx: tx}
	}
	return peers
}

// applyVPN saves the server configuration and loads it into the running VPN
// without disconnecting anyone.
func applyVPN(c *Config, active []*User) error {
	if err := writeFile(awgConfPath, []byte(renderAWG(c, active, true)), 0o600); err != nil {
		return err
	}
	if !ifaceUp() {
		return nil // the service reads the file when it starts
	}
	tmp := filepath.Join(confDir, ".sync.conf")
	if err := writeFile(tmp, []byte(renderAWG(c, active, false)), 0o600); err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, err := run("awg", "syncconf", iface, tmp)
	return err
}
