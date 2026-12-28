package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func offlineVPN(t *testing.T) {
	t.Helper()
	old := ifaceUp
	ifaceUp = func() bool { return false }
	t.Cleanup(func() { ifaceUp = old })
}

func TestSoftDeletedUser(t *testing.T) {
	offlineVPN(t)
	c := testConfig(t)
	c.AdGuard.Installed = false // no live AdGuard or network needed
	a := newApp(c)
	u := c.Users[0]
	id, ip, key := u.ID, u.IP, u.PublicKey
	now := time.Now()
	g := a.usageOf(id)
	g.add(123, 456, now)
	g.Handshake, g.Endpoint = now.Unix(), "192.0.2.10:1234"
	h := a.routes()
	login := req(h, "POST", "/api/login", `{"username":"admin","password":"correct horse"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatal(login.Body.String())
	}
	ck := login.Result().Cookies()[0]
	if w := req(h, "GET", "/api/users?deleted=true", "", nil); w.Code != 401 {
		t.Fatal("archive must require login", w.Code)
	}
	if w := req(h, "DELETE", "/api/users/"+id, "", ck); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if a.cfg.user(id) != nil || a.cfg.Users[0].DeletedAt == 0 || a.cfg.Users[0].Enabled {
		t.Fatal("deleted record remains active")
	}
	if d := a.cfg.Users[0]; d.PrivateKey != "" || d.PresharedKey != "" {
		t.Fatal("secret keys of a deleted user are kept")
	}
	if strings.Contains(renderAWG(a.cfg, a.activeLocked(now), true), key) {
		t.Fatal("deleted peer remains in server configuration")
	}
	if w := req(h, "GET", "/api/users", "", ck); w.Code != 200 || strings.Contains(w.Body.String(), id) {
		t.Fatal("deleted user appears in active list")
	}
	w := req(h, "GET", "/api/users?deleted=true", "", ck)
	var archived []userView
	if err := json.Unmarshal(w.Body.Bytes(), &archived); err != nil || len(archived) != 1 {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	v := archived[0]
	if v.ID != id || v.Status != "deleted" || v.Online || v.HasConfig || v.DeletedAt == 0 || v.TotalDown != 456 || v.TotalUp != 123 || v.Days[29] != [2]uint64{456, 123} || v.Endpoint != g.Endpoint {
		t.Fatalf("archive lost saved data: %+v", v)
	}
	for _, tc := range []struct{ method, suffix, body string }{
		{"GET", "/config", ""}, {"GET", "/qr", ""}, {"POST", "/enabled", `{"enabled":true}`},
		{"POST", "/reset", ""}, {"POST", "/keys", ""}, {"PUT", "", `{"name":"Changed","quota_period":"month"}`}, {"DELETE", "", ""},
	} {
		if w := req(h, tc.method, "/api/users/"+id+tc.suffix, tc.body, ck); w.Code != 404 {
			t.Errorf("deleted user %s %s returned %d", tc.method, tc.suffix, w.Code)
		}
	}
	if next, err := a.cfg.nextIP(); err != nil || next != ip || a.cfg.nameTaken(u.Name, "") {
		t.Fatal("deleted account still reserves name or IP", next, err)
	}
	if w := req(h, "POST", "/api/users", `{"name":"Ann","quota_period":"month"}`, ck); w.Code != 200 {
		t.Fatal("cannot reuse deleted name and IP", w.Code, w.Body.String())
	}
	reloaded, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	saved := newApp(reloaded).usage[id]
	if reloaded.Users[0].DeletedAt == 0 || saved == nil || saved.TotalDown != 456 {
		t.Fatal("archive not persisted")
	}
}

type adguardTestTransport func(*http.Request) (*http.Response, error)

func (f adguardTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAdGuardAppBlocking(t *testing.T) {
	offlineVPN(t)
	c := testConfig(t)
	c.VPN.ForceDNS = false
	a := newApp(c)
	ids := []string{"youtube"}
	schedule := json.RawMessage(`{"time_zone":"UTC","mon":{"start":0,"end":86400000}}`)
	protected, updatedClient, cleared := false, false, 0
	oldClient := aghClient
	t.Cleanup(func() { aghClient = oldClient })
	aghClient = &http.Client{Transport: adguardTestTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.Method + " " + r.URL.Path {
		case "GET /control/blocked_services/all":
			w.WriteString(`{"blocked_services":[{"id":"facebook"},{"id":"youtube"}]}`)
		case "GET /control/blocked_services/get":
			json.NewEncoder(w).Encode(map[string]any{"ids": ids, "schedule": schedule})
		case "POST /control/protection":
			var in struct {
				Enabled bool
			}
			json.NewDecoder(r.Body).Decode(&in)
			protected = in.Enabled
		case "PUT /control/blocked_services/update":
			var in struct {
				IDs      []string
				Schedule json.RawMessage
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Fatal(err)
			}
			ids, schedule = in.IDs, in.Schedule
		case "GET /control/clients":
			json.NewEncoder(w).Encode(map[string]any{"clients": []map[string]any{
				{"name": "Ann", "ids": []string{"10.66.66.2"}, "use_global_blocked_services": updatedClient, "upstreams": []string{"1.1.1.1"}},
				{"name": "Other", "ids": []string{"192.0.2.10"}, "use_global_blocked_services": false},
			}})
		case "POST /control/clients/update":
			var in struct {
				Name string
				Data map[string]any
			}
			json.NewDecoder(r.Body).Decode(&in)
			if in.Name != "Ann" || in.Data["use_global_blocked_services"] != true || len(in.Data["upstreams"].([]any)) != 1 {
				t.Fatal("unexpected client change", in)
			}
			updatedClient = true
		case "POST /control/cache_clear":
			cleared++
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected AdGuard request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})}
	call := func(body string) error {
		_, err := a.apiAdGuardServices(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/adguard/services", strings.NewReader(body)))
		return err
	}
	if err := call(`{"id":"facebook","blocked":true}`); err != nil {
		t.Fatal(err)
	}
	if !protected || !updatedClient || !a.cfg.VPN.ForceDNS || cleared != 1 || !slices.Equal(ids, []string{"youtube", "facebook"}) || strings.Contains(string(schedule), "mon") {
		t.Fatal("app policy did not apply", ids, string(schedule), protected, updatedClient, cleared)
	}
	if err := call(`{"id":"facebook","blocked":false}`); err != nil {
		t.Fatal(err)
	}
	if cleared != 2 || !slices.Equal(ids, []string{"youtube"}) {
		t.Fatal("app policy did not unblock", ids, cleared)
	}
	if err := call(`{"id":"unknown","blocked":true}`); err == nil {
		t.Fatal("unknown app was accepted")
	}
	for _, proto := range []string{"tcp", "udp"} {
		want := "-i awg0 -p " + proto + " --dport 853 -j REJECT"
		for _, ok := range []bool{true, false} {
			got := slices.ContainsFunc(firewallRules(a.cfg, ok), func(r fwRule) bool { return r.rule == want })
			if got != ok {
				t.Fatal("encrypted DNS enforcement mismatch", proto, ok)
			}
		}
	}
}
