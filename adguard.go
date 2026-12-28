package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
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
	if r.StatusCode != http.StatusOK {
		return fmt.Errorf("AdGuard Home said: %s", strings.TrimSpace(string(b[:min(len(b), 200)])))
	}
	if out != nil {
		return json.Unmarshal(b, out)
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
		want[u.IP] = u.Name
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
