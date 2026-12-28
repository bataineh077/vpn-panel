package main

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type proxyStats struct {
	OK          bool
	Connections float64
	Up, Down    uint64
}

// newProxySecret makes a "fake TLS" secret: the proxy then looks like an
// ordinary HTTPS site to anyone watching the connection.
func newProxySecret(domain string) string {
	return "ee" + hex.EncodeToString(randBytes(16)) + hex.EncodeToString([]byte(domain))
}

func secretDomain(secret string) (string, error) {
	b, err := hex.DecodeString(secret)
	if err != nil || len(b) < 20 || b[0] != 0xee || !validDomain(string(b[17:])) {
		return "", errors.New("not a fake-TLS proxy secret")
	}
	return string(b[17:]), nil
}

func renderMTG(p ProxyConfig) string {
	return fmt.Sprintf(`# Written by vpn-panel. Changes made here are overwritten.
secret = "%s"
bind-to = "0.0.0.0:%d"
prefer-ip = "prefer-ipv4"
concurrency = 1024

[defense.blocklist]
enabled = false

[stats.prometheus]
enabled = true
bind-to = "%s"
http-path = "/"
metric-prefix = "mtg"
`, p.Secret, p.Port, mtgStatAddr)
}

func proxyLink(c *Config) string {
	return "https://t.me/proxy?" + proxyQuery(c)
}

func proxyAndroidLink(c *Config) string {
	return "tg://proxy?" + proxyQuery(c)
}

func proxyQuery(c *Config) string {
	q := url.Values{"server": {c.PublicHost}, "port": {strconv.Itoa(c.Proxy.PublicPort)}, "secret": {c.Proxy.Secret}}
	return q.Encode()
}

var (
	tomlSecret = regexp.MustCompile(`(?m)^\s*secret\s*=\s*"([^"]+)"`)
	tomlBind   = regexp.MustCompile(`(?m)^\s*bind-to\s*=\s*"[^"]*:(\d+)"`)
)

// importProxy takes the secret and port from an existing mtg config, so that
// links people already use keep working.
func importProxy(c *Config, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	s, p := tomlSecret.FindSubmatch(b), tomlBind.FindSubmatch(b)
	if s == nil || p == nil {
		return errors.New("no secret or port found in " + path)
	}
	domain, err := secretDomain(string(s[1]))
	if err != nil {
		return err
	}
	c.Proxy.Secret, c.Proxy.Domain = string(s[1]), domain
	c.Proxy.Port, _ = strconv.Atoi(string(p[1]))
	return nil
}

var statClient = &http.Client{Timeout: 2 * time.Second}

func readProxyStats() proxyStats {
	r, err := statClient.Get("http://" + mtgStatAddr + "/")
	if err != nil {
		return proxyStats{}
	}
	defer r.Body.Close()
	return parseProxyStats(io.LimitReader(r.Body, 4<<20))
}

func parseProxyStats(r io.Reader) proxyStats {
	s := proxyStats{OK: true}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		l := sc.Text()
		i := strings.LastIndexByte(l, ' ')
		if i < 0 || strings.HasPrefix(l, "#") {
			continue
		}
		v, err := strconv.ParseFloat(l[i+1:], 64)
		if err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(l, "mtg_client_connections"):
			s.Connections += v
		case strings.HasPrefix(l, "mtg_telegram_traffic") && strings.Contains(l, `"to_client"`):
			s.Down += uint64(v)
		case strings.HasPrefix(l, "mtg_telegram_traffic") && strings.Contains(l, `"from_client"`):
			s.Up += uint64(v)
		}
	}
	return s
}
