package main

import "testing"

func TestL2TPProfileValidation(t *testing.T) {
	p := L2TPProfile{
		Host: "vpn.example.org", Hostname: "home-router", Username: "home-router",
		TunnelPassword: "test-tunnel-secret-123", Password: "test-ppp-secret-456",
		LocalIP: "10.254.73.1", PeerIP: "10.254.73.2", HomeLAN: "192.168.8.0/24", AllowedSource: "203.0.113.8",
	}
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*L2TPProfile){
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
