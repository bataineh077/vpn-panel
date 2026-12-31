package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const l2tpUnit = "vpn-panel-l2tp.service"
const l2tpIface = "vpnl2tp0"

// The profile is installed by the independently provisioned LAN-only L2TP
// service. It is not part of the normal panel configuration or backup.
type L2TPProfile struct {
	Host           string `json:"host"`
	Hostname       string `json:"hostname"`
	TunnelPassword string `json:"tunnel_password"`
	Username       string `json:"username"`
	Password       string `json:"password"`
	LocalIP        string `json:"local_ip"`
	PeerIP         string `json:"peer_ip"`
	HomeLAN        string `json:"home_lan"`
	AllowedSource  string `json:"allowed_source"`
}

var l2tpName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var l2tpSecret = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

// A single publicly routable IPv4 address, never an address range, wildcard,
// shared carrier address, or private/reserved address. Keep this conservative
// so the installed Python helper will accept the saved source on service start.
func validL2TPSource(value string) bool {
	a, err := netip.ParseAddr(value)
	if err != nil || !a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, reserved := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
		if netip.MustParsePrefix(reserved).Contains(a) {
			return false
		}
	}
	return true
}

func (p L2TPProfile) validate() error {
	invalid := errors.New("invalid L2TP profile")
	if !validHost(p.Host) || !l2tpName.MatchString(p.Hostname) || !l2tpName.MatchString(p.Username) || !l2tpSecret.MatchString(p.TunnelPassword) || !l2tpSecret.MatchString(p.Password) || p.Password == p.TunnelPassword {
		return invalid
	}
	local, le := netip.ParseAddr(p.LocalIP)
	peer, pe := netip.ParseAddr(p.PeerIP)
	lan, ne := netip.ParsePrefix(p.HomeLAN)
	if le != nil || pe != nil || ne != nil || !local.Is4() || !peer.Is4() || !lan.Addr().Is4() || !local.IsPrivate() || !peer.IsPrivate() || !lan.Addr().IsPrivate() || !validL2TPSource(p.AllowedSource) || lan != lan.Masked() || lan.Bits() < 16 || local == peer || lan.Contains(local) || lan.Contains(peer) {
		return invalid
	}
	return nil
}

func readL2TPProfile() (L2TPProfile, error) {
	var p L2TPProfile
	f, err := os.Open(filepath.Join(confDir, "l2tp-profile.json"))
	if err != nil {
		return p, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 8192 {
		return p, errors.New("L2TP profile must be a private regular file")
	}
	d := json.NewDecoder(io.LimitReader(f, 8192))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return L2TPProfile{}, errors.New("invalid L2TP profile")
	}
	if d.Decode(new(any)) != io.EOF {
		return L2TPProfile{}, errors.New("invalid L2TP profile")
	}
	return p, p.validate()
}

func l2tpConnected(p L2TPProfile) bool {
	i, err := net.InterfaceByName(l2tpIface)
	if err != nil || i.Flags&net.FlagUp == 0 || i.Flags&net.FlagPointToPoint == 0 {
		return false
	}
	addrs, err := i.Addrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if prefix, err := netip.ParsePrefix(addr.String()); err == nil && prefix.Addr().String() == p.LocalIP {
			return true
		}
	}
	return false
}

func (a *App) apiL2TP(w http.ResponseWriter, r *http.Request) (any, error) {
	p, err := readL2TPProfile()
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{"installed": false}, nil
	}
	if err != nil {
		return map[string]any{"installed": false, "invalid": true}, nil
	}
	state := "unknown"
	for _, svc := range a.metrics.serviceStates(a.snapshot()) {
		if svc.ID == "l2tp" && svc.State != "" {
			state = svc.State
			break
		}
	}
	return map[string]any{
		"installed": true, "state": state, "connected": state == "active" && l2tpConnected(p),
		"host": p.Host, "hostname": p.Hostname, "username": p.Username,
		"local_ip": p.LocalIP, "peer_ip": p.PeerIP, "home_lan": p.HomeLAN, "allowed_source": p.AllowedSource,
	}, nil
}

func (a *App) apiL2TPCredentials(w http.ResponseWriter, r *http.Request) (any, error) {
	p, err := readL2TPProfile()
	if err != nil {
		return nil, httpError{http.StatusNotFound, "L2TP profile is not configured"}
	}
	return map[string]string{"tunnel_password": p.TunnelPassword, "password": p.Password}, nil
}

// Editing while the daemon is stopped means its next start installs the new
// firewall guard before listening. Never remove or widen a running guard.
func (a *App) apiL2TPAllowedSource(w http.ResponseWriter, r *http.Request) (any, error) {
	var input struct {
		AllowedSource string `json:"allowed_source"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	source := strings.TrimSpace(input.AllowedSource)
	if !validL2TPSource(source) {
		return nil, httpError{http.StatusBadRequest, "enter a single public IPv4 address"}
	}
	a.l2tpMu.Lock()
	defer a.l2tpMu.Unlock()
	p, err := readL2TPProfile()
	if err != nil {
		return nil, httpError{http.StatusNotFound, "L2TP profile is not configured"}
	}
	if p.AllowedSource == source {
		return done, nil
	}
	state, err := run("systemctl", "show", "--property=ActiveState", "--value", l2tpUnit)
	if err != nil {
		return nil, httpError{http.StatusConflict, "could not verify L2TP service is stopped"}
	}
	if state = strings.TrimSpace(state); state != "inactive" && state != "failed" {
		return nil, httpError{http.StatusConflict, "stop L2TP before changing its allowed source IP"}
	}
	p.AllowedSource = source
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFile(filepath.Join(confDir, "l2tp-profile.json"), append(data, '\n'), 0600); err != nil {
		return nil, err
	}
	a.event(clientIP(r), "Updated L2TP allowed source IP")
	return done, nil
}
