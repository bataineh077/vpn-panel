package main

import "testing"

func TestL2TPProfileValidation(t *testing.T) {
	p := L2TPProfile{
		Host: "vpn.example.org", Hostname: "home-router", Username: "home-router",
		TunnelPassword: "test-tunnel-secret-123", Password: "test-ppp-secret-456",
		LocalIP: "10.254.73.1", PeerIP: "10.254.73.2", HomeLAN: "192.168.8.0/24", AllowedSource: "8.8.8.8",
	}
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	dynamic := p
	dynamic.AllowedSource = "any"
	if err := dynamic.validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*L2TPProfile){
		func(p *L2TPProfile) { p.AllowedSource = "" },
		func(p *L2TPProfile) { p.AllowedSource = "0.0.0.0" },
		func(p *L2TPProfile) { p.AllowedSource = "192.168.8.1" },
		func(p *L2TPProfile) { p.HomeLAN = "0.0.0.0/0" },
		func(p *L2TPProfile) { p.HomeLAN = "10.254.73.0/24" },
		func(p *L2TPProfile) { p.PeerIP = p.LocalIP },
		func(p *L2TPProfile) { p.Password = p.TunnelPassword },
		func(p *L2TPProfile) { p.Username = "router\n*" },
	} {
		bad := p
		change(&bad)
		if bad.validate() == nil {
			t.Fatal("accepted an invalid L2TP profile")
		}
	}
}

func TestL2TPAllowedSource(t *testing.T) {
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "any"} {
		if !validL2TPSource(s) {
			t.Errorf("rejected public IPv4 %q", s)
		}
	}
	for _, s := range []string{"", "*", "0.0.0.0", "0.0.0.0/0", "8.8.8.8/24", "192.168.8.1", "100.64.0.1", "127.0.0.1", "169.254.5.1", "203.0.113.12", "224.0.0.1", "255.255.255.255", "::1", "::ffff:8.8.8.8", "1.1.1.1\n*"} {
		if validL2TPSource(s) {
			t.Errorf("accepted invalid source %q", s)
		}
	}
}
