package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func testConfig(t *testing.T) *Config {
	t.Helper()
	confDir, dataDir = t.TempDir(), t.TempDir()
	awgConfPath, mtgConfPath = confDir+"/awg0.conf", confDir+"/mtg.toml"
	c := &Config{Version: 1, PublicHost: "203.0.113.7"}
	c.VPN = VPNConfig{Address: "10.66.66.1/24", Port: 51443, PublicPort: 20001, MTU: 1280, Params: randomParams(), ForceDNS: true, Isolate: true}
	c.VPN.PrivateKey, c.VPN.PublicKey = newKeyPair()
	c.Proxy = ProxyConfig{Installed: true, Port: 443, PublicPort: 20002, Domain: "www.example.com", Secret: newProxySecret("www.example.com")}
	c.AdGuard = AdGuardConfig{Installed: true, Password: "x"}
	c.Panel = PanelConfig{Username: "admin", Port: 8443, PublicPort: 8443}
	c.Panel.PasswordHash, _ = hashPassword("correct horse")
	c.Users = []*User{newUser("Ann", "10.66.66.2"), newUser("Bob", "10.66.66.3")}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestImportRoundTrip(t *testing.T) {
	c := testConfig(t)
	client, err := clientConfig(c, c.Users[0])
	if err != nil {
		t.Fatal(err)
	}
	got := &Config{Version: 1, PublicHost: c.PublicHost}
	if err := importServer(got, renderAWG(c, c.Users, true)); err != nil {
		t.Fatal(err)
	}
	if got.VPN.PublicKey != c.VPN.PublicKey || got.VPN.Address != c.VPN.Address || !slices.Equal(got.VPN.Params, c.VPN.Params) {
		t.Fatalf("server settings changed: %+v", got.VPN)
	}
	if len(got.Users) != 2 || got.Users[1].Name != "Bob" || got.Users[1].PresharedKey != c.Users[1].PresharedKey {
		t.Fatalf("users changed")
	}
	if _, err := clientConfig(got, got.Users[0]); err == nil {
		t.Fatal("an imported user without a private key must not get a config")
	}
	if err := attachClient(got, client, "Ann's phone"); err != nil {
		t.Fatal(err)
	}
	if again, err := clientConfig(got, got.Users[0]); err == nil && got.Users[0].Name == "Ann's phone" {
		// ports are set by setup, not by the import
		if !strings.Contains(again, c.Users[0].PrivateKey) {
			t.Fatal("private key not attached")
		}
	} else {
		t.Fatal(err, got.Users[0].Name)
	}
}

func TestImportUnnamedPeersAndForeignHooks(t *testing.T) {
	c := testConfig(t)
	text := "[Interface]\nAddress = 192.168.42.1/24\nListenPort = 20001\nPrivateKey = " + c.VPN.PrivateKey +
		"\nJc = 5\nI1 = <b 0xc0><r 12>\nPostUp = rm -rf /\n\n[Peer]\nPublicKey = " + c.Users[0].PublicKey + "\nAllowedIPs = 192.168.42.2/32\n"
	got := &Config{Version: 1, PublicHost: "203.0.113.7"}
	if err := importServer(got, text); err != nil {
		t.Fatal(err)
	}
	out := renderAWG(got, got.Users, true)
	if strings.Contains(out, "rm -rf") || !strings.Contains(out, "I1 = <b 0xc0><r 12>") || got.Users[0].Name != "Imported 1" {
		t.Fatal(out)
	}
}

func TestUsageCounting(t *testing.T) {
	now := time.Date(2026, 1, 31, 23, 0, 0, 0, time.UTC)
	g := &Usage{}
	g.add(100, 1000, now)
	g.add(150, 1500, now)
	g.add(10, 20, now) // the VPN restarted, counters began again at zero
	if g.TotalUp != 160 || g.TotalDown != 1520 {
		t.Fatalf("total %d %d", g.TotalUp, g.TotalDown)
	}
	next := now.Add(2 * time.Hour)
	g.add(15, 30, next)
	if g.MonthUp != 5 || g.MonthDown != 10 || g.TotalDown != 1530 {
		t.Fatalf("month %d %d", g.MonthUp, g.MonthDown)
	}
	if g.Days["2026-01-31"] != [2]uint64{1520, 160} || g.Days["2026-02-01"] != [2]uint64{10, 5} {
		t.Fatalf("days %v", g.Days)
	}
}

func TestStatus(t *testing.T) {
	now := time.Now()
	g := &Usage{MonthDown: 60, MonthUp: 40, TotalDown: 500}
	for _, tc := range []struct {
		u    User
		want string
	}{
		{User{Enabled: true}, "active"},
		{User{}, "disabled"},
		{User{Enabled: true, ExpiresAt: now.Unix() - 1}, "expired"},
		{User{Enabled: true, ExpiresAt: now.Unix() + 60}, "active"},
		{User{Enabled: true, QuotaBytes: 100, QuotaPeriod: "month"}, "over_limit"},
		{User{Enabled: true, QuotaBytes: 101, QuotaPeriod: "month"}, "active"},
		{User{Enabled: true, QuotaBytes: 101, QuotaPeriod: "total"}, "over_limit"},
	} {
		if got := userStatus(&tc.u, g, now); got != tc.want {
			t.Errorf("%+v: got %s, want %s", tc.u, got, tc.want)
		}
	}
}

func TestNextIP(t *testing.T) {
	c := testConfig(t)
	c.VPN.Address = "10.66.66.1/29"
	for _, want := range []string{"10.66.66.4", "10.66.66.5", "10.66.66.6"} {
		ip, err := c.nextIP()
		if err != nil || ip != want {
			t.Fatal(ip, err)
		}
		c.Users = append(c.Users, newUser(want, ip))
	}
	if ip, err := c.nextIP(); err == nil {
		t.Fatal("gave out", ip)
	}
}

func TestParseDump(t *testing.T) {
	d := parseDump("priv\tpub\t51443\t5\t20\t80\toff\nKEY1\t(none)\t1.2.3.4:5\t10.0.0.2/32\t1700000000\t11\t22\t25\nKEY2\tpsk\t(none)\t10.0.0.3/32\t0\t0\t0\toff\n")
	if len(d) != 2 || d["KEY1"] != (peerStat{"1.2.3.4:5", 1700000000, 11, 22}) || d["KEY2"].Endpoint != "" {
		t.Fatalf("%+v", d)
	}
}

func TestFirewallRules(t *testing.T) {
	c := testConfig(t)
	text := func(ok bool) string {
		var s string
		for _, r := range firewallRules(c, ok) {
			s += r.table + " " + r.chain + " " + r.rule + "\n"
		}
		return s
	}
	up := text(true)
	for _, want := range []string{
		"! -d 10.66.66.1 -p udp --dport 53 -j DNAT --to-destination 10.66.66.1:53",
		"-d 203.0.113.7 -p tcp --dport 20002 -j REDIRECT --to-ports 443",
		"-i awg0 -o awg0 -j DROP", "-s 10.66.66.0/24 ! -o awg0 -j MASQUERADE",
	} {
		if !strings.Contains(up, want) {
			t.Errorf("missing %q in\n%s", want, up)
		}
	}
	if down := text(false); !strings.Contains(down, "-d 10.66.66.1 -p udp --dport 53 -j DNAT --to-destination 1.1.1.1:53") || strings.Contains(down, "! -d") {
		t.Error("no public DNS while AdGuard Home is down:\n" + down)
	}
}

func TestProxyLinks(t *testing.T) {
	c := testConfig(t)
	for _, tc := range []struct {
		link, scheme, host, path string
	}{
		{proxyLink(c), "https", "t.me", "/proxy"},
		{proxyAndroidLink(c), "tg", "proxy", ""},
	} {
		u, err := url.Parse(tc.link)
		if err != nil {
			t.Fatal(err)
		}
		if u.Scheme != tc.scheme || u.Host != tc.host || u.Path != tc.path {
			t.Fatalf("unexpected link: %s", tc.link)
		}
		q := u.Query()
		if q.Get("server") != c.PublicHost || q.Get("port") != "20002" || q.Get("secret") != c.Proxy.Secret {
			t.Fatalf("wrong proxy parameters: %s", tc.link)
		}
	}
}

func TestWhatsAppConfig(t *testing.T) {
	c := testConfig(t)
	c.WhatsApp = WhatsAppConfig{
		Installed: true, ChatPort: 9444, MediaPort: 587, MetricsPort: 8199,
		PublicChatPort: 30001, PublicMediaPort: 30002,
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(serviceList(c), func(s Service) bool {
		return s.ID == "whatsapp" && s.unit == "vpn-panel-whatsapp.service"
	}) {
		t.Fatal("WhatsApp service is missing")
	}
	c.WhatsApp.ChatPort = c.Proxy.Port
	if err := c.validate(); err == nil {
		t.Fatal("Telegram port collision accepted")
	}
	c.WhatsApp.ChatPort = 9444
	c.WhatsApp.PublicMediaPort = c.Proxy.PublicPort
	if err := c.validate(); err == nil {
		t.Fatal("public port collision accepted")
	}
	c.WhatsApp.Installed = false
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestWhatsAppSessions(t *testing.T) {
	p := whatsAppSessions(strings.NewReader("# HELP x\nhaproxy_frontend_current_sessions{proxy=\"stats\"} 1\nhaproxy_frontend_current_sessions{proxy=\"chat\"} 3\nhaproxy_frontend_current_sessions{proxy=\"media\"} 2\n"))
	if p == nil || *p != 5 {
		t.Fatal("expected five sessions")
	}
	if p := whatsAppSessions(strings.NewReader("unavailable")); p != nil {
		t.Fatal("missing metrics should be unavailable")
	}
}

func TestProxySecretAndStats(t *testing.T) {
	s := newProxySecret("www.example.com")
	if d, err := secretDomain(s); err != nil || d != "www.example.com" || len(s) != 64 {
		t.Fatal(d, err, s)
	}
	st := parseProxyStats(strings.NewReader("# HELP\nmtg_client_connections{ip_family=\"ipv4\"} 3\nmtg_client_connections{ip_family=\"ipv6\"} 1\nmtg_telegram_traffic{dc=\"2\",direction=\"to_client\"} 1.5e+06\nmtg_telegram_traffic{dc=\"2\",direction=\"from_client\"} 700\n"))
	if st.Connections != 4 || st.Down != 1500000 || st.Up != 700 {
		t.Fatalf("%+v", st)
	}
}

func TestSeries(t *testing.T) {
	s := series{Step: 60, Max: 3}
	for i := range int64(10 * 12) {
		s.add(Point{T: 600 + i*5, CPU: float64(i / 12)})
	}
	if len(s.Points) != 3 || s.Points[2].T != 600+8*60 || s.Points[2].CPU != 8 {
		t.Fatalf("%+v", s.Points)
	}
}

func req(h http.Handler, method, path, body string, cookie *http.Cookie, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://203.0.113.7:8443"+path, strings.NewReader(body))
	if cookie != nil {
		r.AddCookie(cookie)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAccess(t *testing.T) {
	a := newApp(testConfig(t))
	h := a.routes()
	id := a.cfg.Users[0].ID
	for _, p := range []string{"/api/overview", "/api/users", "/api/users/" + id + "/config", "/api/users/" + id + "/qr", "/api/proxy", "/api/whatsapp", "/api/settings", "/api/backup", "/api/events", "/api/services/vpn/logs"} {
		if w := req(h, "GET", p, "", nil); w.Code != 401 {
			t.Errorf("%s without login: %d", p, w.Code)
		}
	}
	if w := req(h, "GET", "/adguard/control/status", "", nil); w.Code != 303 {
		t.Errorf("AdGuard without login: %d", w.Code)
	}
	good := `{"username":"admin","password":"correct horse"}`
	w := req(h, "POST", "/api/login", good, nil)
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatal(w.Code, w.Body)
	}
	ck := w.Result().Cookies()[0]
	if !ck.Secure || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode {
		t.Error("weak cookie", ck)
	}
	if w := req(h, "GET", "/api/users", "", ck); w.Code != 200 || strings.Contains(w.Body.String(), a.cfg.Users[0].PrivateKey) {
		t.Error("user list", w.Code)
	}
	if w := req(h, "GET", "/api/users/"+id+"/qr", "", ck); w.Code != 200 || !strings.HasPrefix(w.Body.String(), "\x89PNG") {
		t.Error("qr", w.Code)
	}
	if w := req(h, "POST", "/api/users/"+id+"/enabled", `{"enabled":false}`, ck, "Origin", "https://evil.example"); w.Code != 403 {
		t.Error("cross-site request accepted", w.Code)
	}
	if w := req(h, "PUT", "/api/users/"+id, `{"name":"bob","quota_period":"month"}`, ck); w.Code != 400 {
		t.Error("duplicate name accepted", w.Code)
	}
	if w := req(h, "POST", "/api/logout", "", ck); w.Code != 200 {
		t.Error(w.Code)
	}
	if w := req(h, "GET", "/api/users", "", ck); w.Code != 401 {
		t.Error("session survived logout", w.Code)
	}
	for range maxFails {
		req(h, "POST", "/api/login", `{"username":"admin","password":"no"}`, nil)
	}
	if w := req(h, "POST", "/api/login", good, nil); w.Code != 429 {
		t.Error("no lock-out", w.Code)
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{"Sara's phone": "Saras-phone", "هاتف": "vpn", "a very long name of a user": "a-very-long-nam"} {
		if got := fileName(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	if checkName("a\n[Peer]") == nil {
		t.Error("line break accepted")
	}
}
