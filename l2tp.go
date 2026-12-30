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

func (p L2TPProfile) validate() error {
	invalid := errors.New("invalid L2TP profile")
	if !validHost(p.Host) || !l2tpName.MatchString(p.Hostname) || !l2tpName.MatchString(p.Username) || !l2tpSecret.MatchString(p.TunnelPassword) || !l2tpSecret.MatchString(p.Password) || p.Password == p.TunnelPassword {
		return invalid
	}
	local, le := netip.ParseAddr(p.LocalIP)
	peer, pe := netip.ParseAddr(p.PeerIP)
	source, se := netip.ParseAddr(p.AllowedSource)
	lan, ne := netip.ParsePrefix(p.HomeLAN)
	if le != nil || pe != nil || se != nil || ne != nil || !local.Is4() || !peer.Is4() || !source.Is4() || !lan.Addr().Is4() || !local.IsPrivate() || !peer.IsPrivate() || !lan.Addr().IsPrivate() || !source.IsGlobalUnicast() || source.IsPrivate() || lan != lan.Masked() || lan.Bits() < 16 || local == peer || lan.Contains(local) || lan.Contains(peer) {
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
