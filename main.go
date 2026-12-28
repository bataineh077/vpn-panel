// vpn-panel runs an AmneziaWG VPN, a Telegram proxy and AdGuard Home on one
// server, with a web panel to manage them.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"
)

var version = "dev"

const usageText = `vpn-panel %s

  vpn-panel info             show addresses and links
  vpn-panel reset-password   make a new panel password
  vpn-panel backup FILE      save all settings, users and keys to a file
  vpn-panel restore FILE     load a backup
  vpn-panel update [VERSION] install the newest release, or the given one
  vpn-panel version

Used by the installer and the services:
  serve, setup, hook-up, hook-down
`

func main() {
	log.SetFlags(0)
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "setup":
		err = setup(os.Args[2:])
	case "hook-up":
		err = hookUp()
	case "hook-down":
		firewallDown()
	case "info":
		err = info()
	case "reset-password":
		err = resetPassword()
	case "backup":
		err = backup(os.Args[2:])
	case "restore":
		err = restore(os.Args[2:])
	case "update":
		err = update(os.Args[2:])
	case "version":
		fmt.Println(version)
	default:
		fmt.Printf(usageText, version)
		if cmd != "" && cmd != "help" && cmd != "-h" && cmd != "--help" {
			os.Exit(2)
		}
	}
	if err != nil {
		log.Fatalf("error: %v", err)
	}
}

// hookUp runs when the VPN interface comes up.
func hookUp() error {
	c, err := loadConfig()
	if err != nil {
		return err
	}
	if err := firewallUp(c, true); err != nil {
		return err
	}
	a := newApp(c)
	if err := applyShaper(a.activeLocked(time.Now())); err != nil {
		log.Print(err) // no reason to keep the whole VPN down
	}
	return nil
}

func setup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	host := fs.String("host", "", "public address of the server")
	vpnPort := fs.Int("vpn-port", 0, "UDP port of the VPN")
	proxyPort := fs.Int("proxy-port", 0, "TCP port of the Telegram proxy")
	panelPort := fs.Int("panel-port", 0, "TCP port of the panel")
	pubVPN := fs.Int("public-vpn-port", 0, "public UDP port of the VPN, if forwarded")
	pubProxy := fs.Int("public-proxy-port", 0, "public TCP port of the proxy, if forwarded")
	pubPanel := fs.Int("public-panel-port", -1, "public TCP port of the panel, 0 if not reachable")
	domain := fs.String("proxy-domain", "www.cloudflare.com", "site the proxy pretends to be")
	noProxy := fs.Bool("no-proxy", false, "leave out the Telegram proxy")
	withWA := fs.Bool("with-whatsapp", false, "install WhatsApp proxy")
	noWA := fs.Bool("no-whatsapp", false, "leave out WhatsApp proxy")
	waChat := fs.Int("whatsapp-chat-port", 0, "local TCP chat port")
	waMedia := fs.Int("whatsapp-media-port", 0, "local TCP media port")
	waMetrics := fs.Int("whatsapp-metrics-port", 0, "loopback metrics port")
	pubWAChat := fs.Int("public-whatsapp-chat-port", 0, "forwarded public chat port")
	pubWAMedia := fs.Int("public-whatsapp-media-port", 0, "forwarded public media port")
	noAGH := fs.Bool("no-adguard", false, "leave out AdGuard Home")
	importConf := fs.String("import-awg", "", "take over this AmneziaWG server config")
	importClient := fs.String("import-client", "", "client config of an imported user")
	clientName := fs.String("import-client-name", "", "name for that user")
	importMTG := fs.String("import-mtg", "", "take over the secret and port from this mtg config")
	fs.Parse(args)
	var waPortError error
	fs.Visit(func(f *flag.Flag) {
		if strings.Contains(f.Name, "whatsapp") && strings.HasSuffix(f.Name, "-port") {
			for _, p := range []struct {
				name  string
				value int
			}{
				{"whatsapp-chat-port", *waChat},
				{"whatsapp-media-port", *waMedia},
				{"whatsapp-metrics-port", *waMetrics},
				{"public-whatsapp-chat-port", *pubWAChat},
				{"public-whatsapp-media-port", *pubWAMedia},
			} {
				if f.Name == p.name && !validPort(p.value) {
					waPortError = fmt.Errorf("%s must be between 1 and 65535", p.name)
				}
			}
		}
	})
	if waPortError != nil {
		return waPortError
	}

	c, err := loadConfig()
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !fresh {
		return err
	}
	password := ""
	if fresh {
		c = &Config{Version: 1}
		c.VPN = VPNConfig{Address: freeSubnet(), Port: 51443, MTU: 1280, Params: randomParams(), ForceDNS: true, Isolate: true}
		c.VPN.PrivateKey, c.VPN.PublicKey = newKeyPair()
		c.Panel = PanelConfig{Username: "admin", Port: 8443}
		c.Proxy.Port = 443
		if *importConf != "" {
			b, err := os.ReadFile(*importConf)
			if err != nil {
				return err
			}
			if err := importServer(c, string(b)); err != nil {
				return err
			}
			if *importClient != "" {
				b, err := os.ReadFile(*importClient)
				if err == nil {
					err = attachClient(c, string(b), *clientName)
				}
				if err != nil {
					log.Printf("note: %s was not used: %v", *importClient, err)
				}
			}
		} else {
			c.Users = []*User{newUser("My phone", "")}
			c.Users[0].IP, _ = c.nextIP()
		}
		password = randPassword(16)
		if c.Panel.PasswordHash, err = hashPassword(password); err != nil {
			return err
		}
	}
	c.Proxy.Installed = !*noProxy
	c.AdGuard.Installed = !*noAGH
	if c.Proxy.Installed && c.Proxy.Secret == "" {
		if *importMTG != "" {
			if err := importProxy(c, *importMTG); err != nil {
				return err
			}
		} else {
			if !validDomain(*domain) {
				return errors.New("proxy-domain is not a valid site name")
			}
			c.Proxy.Domain, c.Proxy.Secret = *domain, newProxySecret(*domain)
		}
	}
	if c.AdGuard.Password == "" {
		c.AdGuard.Password = randPassword(32)
	}
	set := func(dst *int, v int) {
		if v > 0 {
			*dst = v
		}
	}
	// A changed inside port moves the public port along, unless that one is given too.
	pair := func(port, public *int, newPort, newPublic int) {
		same := *port == *public || *public == 0
		set(port, newPort)
		if same {
			*public = *port
		}
		set(public, newPublic)
	}
	pair(&c.VPN.Port, &c.VPN.PublicPort, *vpnPort, *pubVPN)
	pair(&c.Proxy.Port, &c.Proxy.PublicPort, *proxyPort, *pubProxy)
	if *withWA && *noWA {
		return errors.New("choose either --with-whatsapp or --no-whatsapp")
	}
	if *withWA {
		c.WhatsApp.Installed = true
	}
	if *noWA {
		c.WhatsApp.Installed = false
	}
	if c.WhatsApp.Installed {
		if c.WhatsApp.ChatPort == 0 {
			c.WhatsApp.ChatPort = 9444
		}
		if c.WhatsApp.MediaPort == 0 {
			c.WhatsApp.MediaPort = 587
		}
		if c.WhatsApp.MetricsPort == 0 {
			c.WhatsApp.MetricsPort = 8199
		}
		pair(&c.WhatsApp.ChatPort, &c.WhatsApp.PublicChatPort, *waChat, *pubWAChat)
		pair(&c.WhatsApp.MediaPort, &c.WhatsApp.PublicMediaPort, *waMedia, *pubWAMedia)
		set(&c.WhatsApp.MetricsPort, *waMetrics)
	}
	set(&c.Panel.Port, *panelPort)
	if fresh {
		c.Panel.PublicPort = c.Panel.Port
	}
	if *pubPanel >= 0 {
		c.Panel.PublicPort = *pubPanel
	}
	if *host != "" {
		c.PublicHost = *host
	}
	if c.PublicHost == "" {
		if c.PublicHost, err = publicIP(); err != nil {
			return err
		}
	}
	if err := c.validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	if err := c.save(); err != nil {
		return err
	}
	if c.WhatsApp.Installed {
		if err := writeWhatsAppEnv(c); err != nil {
			return err
		}
	}
	if err := ensureCert(c); err != nil {
		return err
	}
	a := newApp(c)
	if err := writeFile(awgConfPath, []byte(renderAWG(c, a.activeLocked(time.Now()), true)), 0o600); err != nil {
		return err
	}
	if c.Proxy.Installed {
		if err := writeFile(mtgConfPath, []byte(renderMTG(c.Proxy)), 0o640); err != nil {
			return err
		}
	}
	if c.AdGuard.Installed {
		if err := setupAdGuard(c); err != nil {
			return err
		}
	}
	if password != "" {
		// The installer shows this once and deletes the file.
		return writeFile(confDir+"/first-password", []byte(password+"\n"), 0o600)
	}
	return nil
}

func setupAdGuard(c *Config) error {
	path := aghDir + "/AdGuardHome.yaml"
	if _, err := os.Stat(path); err == nil {
		return nil // keep the filters and rules that are there
	}
	y, err := renderAdGuard(c)
	if err != nil {
		return err
	}
	return writeFile(path, []byte(y), 0o600)
}

// freeSubnet picks a VPN network the server is not already part of.
func freeSubnet() string {
	addrs, _ := net.InterfaceAddrs()
	for _, s := range []string{"10.66.66.1/24", "10.77.77.1/24", "10.88.88.1/24", "172.29.66.1/24"} {
		p := netip.MustParsePrefix(s)
		taken := false
		for _, a := range addrs {
			if q, err := netip.ParsePrefix(a.String()); err == nil && q.Overlaps(p) {
				taken = true
			}
		}
		if !taken {
			return s
		}
	}
	return "192.168.166.1/24"
}

func publicIP() (string, error) {
	client := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{
		DialContext: (&net.Dialer{Timeout: 5 * time.Second, FallbackDelay: -1}).DialContext,
	}}
	for _, u := range []string{"https://api.ipify.org", "https://ipv4.icanhazip.com", "https://checkip.amazonaws.com"} {
		r, err := client.Get(u)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(r.Body, 100))
		r.Body.Close()
		if ip, err := netip.ParseAddr(strings.TrimSpace(string(b))); err == nil && r.StatusCode == 200 {
			return ip.String(), nil
		}
	}
	return "", errors.New("could not find out the public address. Run the installer with --host YOUR.SERVER.IP")
}

func info() error {
	c, err := loadConfig()
	if err != nil {
		return err
	}
	fmt.Printf("Panel user name:        %s\n", c.Panel.Username)
	if c.Panel.PublicPort != 0 {
		fmt.Printf("Panel:                  https://%s:%d\n", c.PublicHost, c.Panel.PublicPort)
	}
	fmt.Printf("Panel, through the VPN: https://%s:%d\n", c.gateway(), c.Panel.Port)
	fmt.Printf("VPN port:               %d/udp", c.VPN.PublicPort)
	if c.VPN.PublicPort != c.VPN.Port {
		fmt.Printf(" (forwarded to %d)", c.VPN.Port)
	}
	fmt.Println()
	if c.Proxy.Installed {
		fmt.Printf("Telegram proxy:         %s\n", proxyLink(c))
		fmt.Printf("Android proxy link:     %s\n", proxyAndroidLink(c))
		fmt.Printf("Proxy type:             MTProto\n")
		fmt.Printf("Proxy server:           %s\n", c.PublicHost)
		fmt.Printf("Proxy port:             %d\n", c.Proxy.PublicPort)
		fmt.Printf("Proxy secret:           %s\n", c.Proxy.Secret)
	}
	if c.WhatsApp.Installed {
		fmt.Printf("WhatsApp proxy host:    %s\n", c.PublicHost)
		fmt.Printf("WhatsApp chat port:     %d\n", c.WhatsApp.PublicChatPort)
		fmt.Printf("WhatsApp media port:    %d\n", c.WhatsApp.PublicMediaPort)
		fmt.Printf("WhatsApp metrics:       127.0.0.1:%d\n", c.WhatsApp.MetricsPort)
	}
	if fp := certFingerprint(); fp != "" {
		fmt.Printf("Certificate SHA-256:    %s\n", fp)
	}
	return nil
}

func restartPanel() {
	if _, err := run("systemctl", "restart", "vpn-panel.service"); err != nil {
		log.Printf("restart the panel by hand: %v", err)
	}
}

func resetPassword() error {
	c, err := loadConfig()
	if err != nil {
		return err
	}
	p := randPassword(16)
	if c.Panel.PasswordHash, err = hashPassword(p); err != nil {
		return err
	}
	if err := c.save(); err != nil {
		return err
	}
	restartPanel()
	fmt.Printf("User name: %s\nNew password: %s\n", c.Panel.Username, p)
	return nil
}

func backup(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: vpn-panel backup FILE")
	}
	c, err := loadConfig()
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	if err := os.WriteFile(args[0], b, 0o600); err != nil {
		return err
	}
	fmt.Println("Saved. The file contains private keys, so keep it safe.")
	return nil
}

func restore(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: vpn-panel restore FILE")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	c, err := parseConfig(b)
	if err != nil {
		return err
	}
	old, err := loadConfig()
	if err != nil {
		return fmt.Errorf("install vpn-panel first: %w", err)
	}
	// What is installed on this machine does not change, and AdGuard Home
	// keeps the password it was set up with.
	c.Proxy.Installed, c.AdGuard = old.Proxy.Installed, old.AdGuard
	// Preserve the container's local and forwarded ports on this server.
	c.WhatsApp = old.WhatsApp
	if err := c.validate(); err != nil {
		return err
	}
	if c.gateway() != old.gateway() && old.AdGuard.Installed {
		return fmt.Errorf("the backup uses the VPN network %s but this server uses %s; reinstall without AdGuard Home first", c.subnet(), old.subnet())
	}
	if err := c.save(); err != nil {
		return err
	}
	a := newApp(c)
	if err := writeFile(awgConfPath, []byte(renderAWG(c, a.activeLocked(time.Now()), true)), 0o600); err != nil {
		return err
	}
	units := []string{"restart", "awg-quick@" + iface + ".service", "vpn-panel.service"}
	if c.Proxy.Installed {
		if c.Proxy.Secret == "" {
			c.Proxy.Domain, c.Proxy.Secret = "www.cloudflare.com", newProxySecret("www.cloudflare.com")
			if err := c.save(); err != nil {
				return err
			}
		}
		if err := writeFile(mtgConfPath, []byte(renderMTG(c.Proxy)), 0o640); err != nil {
			return err
		}
		units = append(units, "mtg.service")
	}
	if _, err := run("systemctl", units...); err != nil {
		return err
	}
	fmt.Println("Restored.")
	return info()
}
