package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const aghUser = "panel"

type adguard struct{ pass string }

var aghClient = &http.Client{Timeout: 10 * time.Second}

func renderAdGuard(c *Config) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(c.AdGuard.Password), 10)
	if err != nil {
		return "", err
	}
	// The rate limit is off because all VPN users share one small network and
	// AdGuard Home would count them as a single client.
	return fmt.Sprintf(`http:
  address: %s
users:
  - name: %s
    password: %s
dns:
  bind_hosts:
    - %s
  port: 53
  ratelimit: 0
  upstream_dns:
    - https://cloudflare-dns.com/dns-query
    - https://dns.google/dns-query
  bootstrap_dns:
    - 1.1.1.1
    - 8.8.8.8
  fallback_dns:
    - 1.1.1.1
    - 8.8.8.8
querylog:
  interval: 24h
  enabled: true
statistics:
  interval: 168h
  enabled: true
schema_version: 28
`, aghWebAddr, aghUser, h, c.gateway()), nil
}

func (g *adguard) call(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://"+aghWebAddr+"/control/"+path, body)
	if err != nil {
		return err
	}
	req.SetBasicAuth(aghUser, g.pass)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	r, err := aghClient.Do(req)
	if err != nil {
		return fmt.Errorf("AdGuard Home is not answering")
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		return err
	}
	if r.StatusCode < 200 || r.StatusCode >= 300 {
		return fmt.Errorf("AdGuard Home said: %s", strings.TrimSpace(string(b[:min(len(b), 200)])))
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// setBlockedService applies a permanent global service choice, verifies it,
// and clears old DNS answers. AdGuard schedules specify UNBLOCKED periods.
func (g *adguard) setBlockedService(id string, blocked bool, c *Config) error {
	type serviceID struct {
		ID string `json:"id"`
	}
	var all struct {
		Services []serviceID `json:"blocked_services"`
	}
	if err := g.call("GET", "blocked_services/all", nil, &all); err != nil {
		return err
	}
	if !slices.ContainsFunc(all.Services, func(s serviceID) bool { return s.ID == id }) {
		return httpError{http.StatusBadRequest, "unknown app"}
	}
	var cur struct {
		IDs      []string        `json:"ids"`
		Schedule json.RawMessage `json:"schedule"`
	}
	if err := g.call("GET", "blocked_services/get", nil, &cur); err != nil {
		return err
	}
	cur.IDs = slices.DeleteFunc(nonNil(cur.IDs), func(s string) bool { return s == id })
	if blocked {
		cur.IDs = append(cur.IDs, id)
		// The panel's app buttons are always-on, not scheduled.
		cur.Schedule = json.RawMessage(`{"time_zone":"UTC"}`)
		if err := g.call("POST", "protection", map[string]any{"enabled": true}, nil); err != nil {
			return err
		}
	}
	if len(cur.Schedule) == 0 || string(cur.Schedule) == "null" {
		cur.Schedule = json.RawMessage(`{"time_zone":"UTC"}`)
	}
	if err := g.call("PUT", "blocked_services/update", cur, nil); err != nil {
		return err
	}
	if err := g.inheritBlockedServices(c); err != nil {
		return fmt.Errorf("app list saved, but VPN client policy could not be applied: %w", err)
	}
	if err := g.call("POST", "cache_clear", nil, nil); err != nil {
		return fmt.Errorf("app list saved, but DNS cache could not be cleared: %w", err)
	}
	var saved struct {
		IDs []string `json:"ids"`
	}
	if err := g.call("GET", "blocked_services/get", nil, &saved); err != nil {
		return err
	}
	if slices.Contains(saved.IDs, id) != blocked {
		return fmt.Errorf("AdGuard Home did not save the app blocking change")
	}
	return nil
}

// Repair existing VPN clients that override global service blocking.
// Preserve their other settings and leave unrelated clients alone.
func (g *adguard) inheritBlockedServices(c *Config) error {
	var have struct {
		Clients []map[string]any `json:"clients"`
	}
	if err := g.call("GET", "clients", nil, &have); err != nil {
		return err
	}
	want := map[string]string{}
	for _, u := range c.Users {
		if u.DeletedAt == 0 {
			want[u.IP] = u.Name
		}
	}
	for _, h := range have.Clients {
		ids, _ := h["ids"].([]any)
		name, _ := h["name"].(string)
		if len(ids) != 1 || name == "" {
			continue
		}
		ip, _ := ids[0].(string)
		if _, isVPNUser := want[ip]; !isVPNUser || h["use_global_blocked_services"] == true {
			continue
		}
		h["use_global_blocked_services"] = true
		if err := g.call("POST", "clients/update", map[string]any{"name": name, "data": h}, nil); err != nil {
			return err
		}
	}
	return nil
}

type aghClientEntry struct {
	Name string   `json:"name"`
	IDs  []string `json:"ids"`
}

// syncNames tells AdGuard Home the names of VPN users, so its log shows
// "Sara's phone" and not an address. Entries made by hand are left alone.
func (g *adguard) syncNames(c *Config) error {
	var have struct {
		Clients []aghClientEntry `json:"clients"`
	}
	if err := g.call("GET", "clients", nil, &have); err != nil {
		return err
	}
	want := map[string]string{}
	for _, u := range c.Users {
		if u.DeletedAt == 0 {
			want[u.IP] = u.Name
		}
	}
	ours := func(ip string) bool { return c.inSubnet(ip) }
	for _, h := range have.Clients {
		if len(h.IDs) != 1 || !ours(h.IDs[0]) {
			continue
		}
		if want[h.IDs[0]] == h.Name {
			delete(want, h.IDs[0])
			continue
		}
		if err := g.call("POST", "clients/delete", map[string]string{"name": h.Name}, nil); err != nil {
			return err
		}
	}
	for ip, name := range want {
		err := g.call("POST", "clients/add", map[string]any{
			"name": name, "ids": []string{ip}, "tags": []string{}, "upstreams": []string{}, "blocked_services": []string{},
			"use_global_settings": true, "use_global_blocked_services": true, "filtering_enabled": true,
		}, nil)
		if err != nil {
			return err
		}
	}
	return nil
}

// proxyHandler shows AdGuard Home's own pages inside the panel. The panel's
// login protects it; AdGuard Home itself only listens on this machine.
func (g *adguard) proxyHandler() http.Handler {
	target := &url.URL{Scheme: "http", Host: aghWebAddr}
	p := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = target.Host
			r.Out.Header.Del("Cookie") // the panel's session is none of its business
			r.Out.Header.Del("Origin")
			r.Out.SetBasicAuth(aghUser, g.pass)
		},
		ModifyResponse: func(r *http.Response) error {
			r.Header.Del("Set-Cookie")
			if l := r.Header.Get("Location"); strings.HasPrefix(l, "/") {
				r.Header.Set("Location", "/adguard"+l)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "AdGuard Home is not answering. Check it on the Server page.", http.StatusBadGateway)
		},
	}
	return http.StripPrefix("/adguard", p)
}
