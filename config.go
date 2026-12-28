package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// File locations. They are variables so tests can point them elsewhere.
var (
	confDir     = "/etc/vpn-panel"
	dataDir     = "/var/lib/vpn-panel"
	awgConfPath = "/etc/amnezia/amneziawg/awg0.conf"
	mtgConfPath = "/etc/vpn-panel-proxy/mtg.toml" // the folder gives the proxy user read access
	aghDir      = "/var/lib/vpn-panel-adguard"
)

const (
	iface       = "awg0"
	aghWebAddr  = "127.0.0.1:3053"
	mtgStatAddr = "127.0.0.1:3129"
	fallbackDNS = "1.1.1.1"
)

// KV is one "Key = Value" line. AmneziaWG's masking settings are kept as
// written so that settings this program does not know about survive an import.
type KV struct{ K, V string }

type VPNConfig struct {
	Address    string `json:"address"` // server address with prefix, e.g. 10.66.66.1/24
	Port       int    `json:"port"`
	PublicPort int    `json:"public_port"`
	MTU        int    `json:"mtu"`
	PrivateKey string `json:"private_key"`
	PublicKey  string `json:"public_key"`
	Params     []KV   `json:"params"`
	ForceDNS   bool   `json:"force_dns"`
	Isolate    bool   `json:"isolate"`
}

type ProxyConfig struct {
	Installed  bool   `json:"installed"`
	Port       int    `json:"port"`
	PublicPort int    `json:"public_port"`
	Domain     string `json:"domain"`
	Secret     string `json:"secret"`
}

type WhatsAppConfig struct {
	Installed       bool `json:"installed"`
	ChatPort        int  `json:"chat_port"`
	MediaPort       int  `json:"media_port"`
	PublicChatPort  int  `json:"public_chat_port"`
	PublicMediaPort int  `json:"public_media_port"`
	MetricsPort     int  `json:"metrics_port"`
}

type AdGuardConfig struct {
	Installed bool   `json:"installed"`
	Password  string `json:"password"` // random, only used by the panel itself
}

type PanelConfig struct {
	Username     string `json:"username"`
	PasswordHash string `json:"password_hash"`
	Port         int    `json:"port"`
	PublicPort   int    `json:"public_port"` // 0 = not reachable from the internet
}

type User struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Note         string `json:"note"`
	IP           string `json:"ip"`
	PublicKey    string `json:"public_key"`
	PrivateKey   string `json:"private_key"` // empty for imported users
	PresharedKey string `json:"preshared_key"`
	Enabled      bool   `json:"enabled"`
	CreatedAt    int64  `json:"created_at"`
	DeletedAt    int64  `json:"deleted_at,omitempty"`
	ExpiresAt    int64  `json:"expires_at"` // 0 = never
	QuotaBytes   uint64 `json:"quota_bytes"`
	QuotaPeriod  string `json:"quota_period"` // "month" or "total"
	DownKbps     int    `json:"down_kbps"`    // 0 = unlimited
	UpKbps       int    `json:"up_kbps"`
}

type Config struct {
	Version    int            `json:"version"`
	PublicHost string         `json:"public_host"`
	VPN        VPNConfig      `json:"vpn"`
	Proxy      ProxyConfig    `json:"proxy"`
	WhatsApp   WhatsAppConfig `json:"whatsapp"`
	AdGuard    AdGuardConfig  `json:"adguard"`
	Panel      PanelConfig    `json:"panel"`
	Users      []*User        `json:"users"`
}

func configPath() string { return filepath.Join(confDir, "config.json") }

func loadConfig() (*Config, error) {
	b, err := os.ReadFile(configPath())
	if err != nil {
		return nil, err
	}
	return parseConfig(b)
}

func parseConfig(b []byte) (*Config, error) {
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("config is not valid JSON: %w", err)
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validate() error {
	if c.Version != 1 {
		return fmt.Errorf("unsupported config version %d", c.Version)
	}
	p, err := netip.ParsePrefix(c.VPN.Address)
	if err != nil || !p.Addr().Is4() {
		return errors.New("vpn.address must be an IPv4 address with prefix")
	}
	if !validKey(c.VPN.PrivateKey) {
		return errors.New("vpn.private_key is not a valid key")
	}
	if !validHost(c.PublicHost) {
		return errors.New("public_host must be an IP address or host name")
	}
	if err := validateWhatsApp(c); err != nil {
		return err
	}
	for _, kv := range c.VPN.Params {
		if !isAWGParam(kv.K) || strings.ContainsAny(kv.V, "\r\n") {
			return fmt.Errorf("unexpected VPN setting %q", kv.K)
		}
	}
	seen := map[string]bool{}
	for _, u := range c.Users {
		a, err := netip.ParseAddr(u.IP)
		if err != nil || !p.Contains(a) || a == p.Addr() || (u.DeletedAt == 0 && seen[u.IP]) {
			return fmt.Errorf("user %q has a bad or duplicate address %q", u.Name, u.IP)
		}
		if u.DeletedAt == 0 {
			seen[u.IP] = true
		}
		if !validKey(u.PublicKey) || (u.PresharedKey != "" && !validKey(u.PresharedKey)) || (u.PrivateKey != "" && !validKey(u.PrivateKey)) {
			return fmt.Errorf("user %q has an invalid key", u.Name)
		}
		if err := checkName(u.Name); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) save() error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(configPath(), b, 0o600)
}

// writeFile replaces a file in one step, so a crash or a full disk never
// leaves half a file behind.
func writeFile(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (c *Config) gateway() string {
	return netip.MustParsePrefix(c.VPN.Address).Addr().String()
}

func (c *Config) subnet() string {
	return netip.MustParsePrefix(c.VPN.Address).Masked().String()
}

func (c *Config) user(id string) *User {
	for _, u := range c.Users {
		if u.ID == id && u.DeletedAt == 0 {
			return u
		}
	}
	return nil
}

func (c *Config) nextIP() (string, error) {
	p := netip.MustParsePrefix(c.VPN.Address).Masked()
	used := map[string]bool{c.gateway(): true}
	for _, u := range c.Users {
		if u.DeletedAt == 0 {
			used[u.IP] = true
		}
	}
	for a := p.Addr().Next(); p.Contains(a); a = a.Next() {
		last := !p.Contains(a.Next()) // broadcast address
		if !last && !used[a.String()] {
			return a.String(), nil
		}
	}
	return "", errors.New("no free addresses left in the VPN network")
}

func checkName(s string) error {
	if s == "" || len([]rune(s)) > 40 || strings.TrimSpace(s) != s {
		return errors.New("name must be 1 to 40 characters")
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return errors.New("name contains characters that are not allowed")
		}
	}
	return nil
}

func (c *Config) nameTaken(name, exceptID string) bool {
	for _, u := range c.Users {
		if u.DeletedAt == 0 && u.ID != exceptID && strings.EqualFold(u.Name, name) {
			return true
		}
	}
	return false
}

func validHost(h string) bool {
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	return validDomain(h)
}

func validDomain(h string) bool {
	if len(h) < 3 || len(h) > 200 || !strings.Contains(h, ".") {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func validPort(p int) bool { return p > 0 && p < 65536 }

// ---- keys and random values ----

func newKeyPair() (priv, pub string) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(k.Bytes()), base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
}

func publicFrom(priv string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(priv)
	if err != nil {
		return "", err
	}
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

func validKey(s string) bool {
	b, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(b) == 32
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func randInt(min, max int64) int64 {
	n, err := rand.Int(rand.Reader, big.NewInt(max-min+1))
	if err != nil {
		panic(err)
	}
	return min + n.Int64()
}

func randPassword(n int) string {
	const chars = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = chars[randInt(0, int64(len(chars)-1))]
	}
	return string(b)
}

func newUser(name, ip string) *User {
	priv, pub := newKeyPair()
	return &User{
		ID: hex.EncodeToString(randBytes(6)), Name: name, IP: ip,
		PrivateKey: priv, PublicKey: pub,
		PresharedKey: base64.StdEncoding.EncodeToString(randBytes(32)),
		Enabled:      true, CreatedAt: time.Now().Unix(), QuotaPeriod: "month",
	}
}

func (c *Config) inSubnet(ip string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && netip.MustParsePrefix(c.VPN.Address).Contains(a)
}
