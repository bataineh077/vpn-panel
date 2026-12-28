package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rsc.io/qr"
)

//go:embed web
var webFiles embed.FS

type httpError struct {
	code int
	msg  string
}

func (e httpError) Error() string { return e.msg }

func bad(err error) error { return httpError{http.StatusBadRequest, err.Error()} }

var errNoUser = httpError{http.StatusNotFound, "this user does not exist any more"}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

type handler func(w http.ResponseWriter, r *http.Request) (any, error)

func wrap(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := h(w, r)
		if err != nil {
			code := http.StatusInternalServerError
			var he httpError
			if errors.As(err, &he) {
				code = he.code
			} else {
				log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		if v != nil {
			reply(w, v)
		}
	}
}

func readJSON(r *http.Request, v any) error {
	d := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return bad(fmt.Errorf("the request could not be read: %w", err))
	}
	return nil
}

var done = map[string]bool{"ok": true}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	web, _ := fs.Sub(webFiles, "web")
	mux.Handle("/", http.FileServerFS(web))
	mux.HandleFunc("POST /api/login", wrap(a.apiLogin))
	mux.HandleFunc("POST /api/logout", wrap(func(w http.ResponseWriter, r *http.Request) (any, error) {
		a.auth.logout(w, r)
		return done, nil
	}))

	private := func(pattern string, h handler) { mux.Handle(pattern, a.needLogin(wrap(h))) }
	private("GET /api/overview", a.apiOverview)
	private("GET /api/history", a.apiHistory)
	private("GET /api/events", a.apiEvents)
	private("GET /api/users", a.apiUsers)
	private("POST /api/users", a.apiUserCreate)
	private("PUT /api/users/{id}", a.apiUserUpdate)
	private("DELETE /api/users/{id}", a.apiUserDelete)
	private("POST /api/users/{id}/enabled", a.apiUserEnabled)
	private("POST /api/users/{id}/reset", a.apiUserReset)
	private("POST /api/users/{id}/keys", a.apiUserKeys)
	private("GET /api/users/{id}/config", a.apiUserConfig)
	private("GET /api/users/{id}/qr", a.apiUserQR)
	private("GET /api/proxy", a.apiProxy)
	private("GET /api/proxy/qr", a.apiProxyQR)
	private("POST /api/proxy/secret", a.apiProxySecret)
	private("GET /api/whatsapp", a.apiWhatsApp)
	private("GET /api/adguard", a.apiAdGuard)
	private("POST /api/adguard/protection", a.apiAdGuardProtection)
	private("POST /api/adguard/rule", a.apiAdGuardRule)
	private("POST /api/adguard/services", a.apiAdGuardServices)
	private("POST /api/services/{id}/{action}", a.apiServiceAction)
	private("GET /api/services/{id}/logs", a.apiServiceLogs)
	private("GET /api/update", a.apiUpdate)
	private("POST /api/update", a.apiUpdateStart)
	private("POST /api/update/check", a.apiUpdateCheck)
	private("GET /api/settings", a.apiSettings)
	private("PUT /api/settings", a.apiSettingsSave)
	private("POST /api/password", a.apiPassword)
	private("GET /api/backup", a.apiBackup)
	mux.Handle("/adguard/", a.needLogin(a.agh.proxyHandler()))

	// Refuse state-changing requests that come from other web sites.
	guard := http.NewCrossOriginProtection()
	return headers(guard.Handler(mux))
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex")
		if !strings.HasPrefix(r.URL.Path, "/adguard/") {
			h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
			h.Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) needLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.auth.valid(r) {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/adguard/") {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		wrap(func(http.ResponseWriter, *http.Request) (any, error) {
			return nil, httpError{http.StatusUnauthorized, "please sign in"}
		})(w, r)
	})
}

func (a *App) apiLogin(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Username, Password string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	ip := clientIP(r)
	if !a.auth.take(ip, time.Now()) {
		return nil, httpError{http.StatusTooManyRequests, "too many wrong attempts. Try again in 10 minutes"}
	}
	a.auth.slots <- struct{}{}
	p := a.snapshot().Panel
	ok := checkPassword(p.PasswordHash, in.Password) && in.Username == p.Username
	<-a.auth.slots
	if !ok {
		a.event(ip, "Failed sign-in to the panel")
		return nil, httpError{http.StatusForbidden, "wrong user name or password"}
	}
	a.auth.clear(ip)
	a.auth.login(w)
	a.event(ip, "Signed in to the panel")
	return done, nil
}

// ---- overview ----

func (a *App) apiOverview(w http.ResponseWriter, r *http.Request) (any, error) {
	c := a.snapshot()
	services := a.metrics.serviceStates(c)
	now := time.Now()
	day := now.Format("2006-01-02")

	a.mu.Lock()
	defer a.mu.Unlock()
	var users, online, paused int
	var down, up float64
	var today, month [2]uint64
	for _, u := range a.cfg.Users {
		g := a.usageOf(u.ID)
		// Keep historical totals even when the associated account is deleted.
		today[0] += g.Days[day][0]
		today[1] += g.Days[day][1]
		if g.Month == now.Format("2006-01") {
			month[0] += g.MonthDown
			month[1] += g.MonthUp
		}
		if u.DeletedAt != 0 {
			continue
		}
		users++
		if userStatus(u, g, now) == "active" && isOnline(g, now) {
			online++
		}
		if userStatus(u, g, now) != "active" {
			paused++
		}
		down += g.downBps
		up += g.upBps
	}
	return map[string]any{
		"version": version, "system": a.metrics.current(), "services": services,
		"users": users, "online": online, "paused": paused,
		"down_bps": down, "up_bps": up, "today": today, "month": month,
		"proxy_connections": a.proxyNow.Connections, "proxy": a.cfg.Proxy.Installed, "adguard": a.cfg.AdGuard.Installed,
	}, nil
}

func isOnline(g *Usage, now time.Time) bool {
	return g.Handshake > 0 && now.Unix()-g.Handshake < 180
}

func (a *App) apiHistory(w http.ResponseWriter, r *http.Request) (any, error) {
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if !slices.Contains([]int{1, 6, 24, 168, 720}, hours) {
		hours = 24
	}
	pts := a.metrics.history(hours)
	if pts == nil {
		pts = []Point{}
	}
	return pts, nil
}

func (a *App) apiEvents(w http.ResponseWriter, r *http.Request) (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := slices.Clone(a.events)
	slices.Reverse(out)
	if out == nil {
		out = []Event{}
	}
	return out, nil
}

// ---- VPN users ----

type userView struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Note        string      `json:"note"`
	IP          string      `json:"ip"`
	Enabled     bool        `json:"enabled"`
	Status      string      `json:"status"`
	Online      bool        `json:"online"`
	HasConfig   bool        `json:"has_config"`
	CreatedAt   int64       `json:"created_at"`
	DeletedAt   int64       `json:"deleted_at"`
	ExpiresAt   int64       `json:"expires_at"`
	QuotaBytes  uint64      `json:"quota_bytes"`
	QuotaPeriod string      `json:"quota_period"`
	UsedBytes   uint64      `json:"used_bytes"`
	DownKbps    int         `json:"down_kbps"`
	UpKbps      int         `json:"up_kbps"`
	DownBps     float64     `json:"down_bps"`
	UpBps       float64     `json:"up_bps"`
	Handshake   int64       `json:"handshake"`
	Endpoint    string      `json:"endpoint"`
	TotalDown   uint64      `json:"total_down"`
	TotalUp     uint64      `json:"total_up"`
	MonthDown   uint64      `json:"month_down"`
	MonthUp     uint64      `json:"month_up"`
	Days        [][2]uint64 `json:"days"` // last 30 days, oldest first
}

func (a *App) apiUsers(w http.ResponseWriter, r *http.Request) (any, error) {
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []userView{}
	deleted := r.URL.Query().Get("deleted") == "true"
	for _, u := range a.cfg.Users {
		if (u.DeletedAt != 0) != deleted {
			continue
		}
		g := a.usageOf(u.ID)
		end := now
		if deleted {
			end = time.Unix(u.DeletedAt, 0)
		}
		days := make([][2]uint64, 30)
		for i := range days {
			days[i] = g.Days[end.AddDate(0, 0, i-29).Format("2006-01-02")]
		}
		st := userStatus(u, g, now)
		out = append(out, userView{
			ID: u.ID, Name: u.Name, Note: u.Note, IP: u.IP, Enabled: u.Enabled, Status: st,
			Online: st == "active" && isOnline(g, now), HasConfig: !deleted && u.PrivateKey != "",
			CreatedAt: u.CreatedAt, DeletedAt: u.DeletedAt, ExpiresAt: u.ExpiresAt, QuotaBytes: u.QuotaBytes, QuotaPeriod: u.QuotaPeriod,
			UsedBytes: usedBytes(u, g), DownKbps: u.DownKbps, UpKbps: u.UpKbps,
			DownBps: g.downBps, UpBps: g.upBps, Handshake: g.Handshake, Endpoint: g.Endpoint,
			TotalDown: g.TotalDown, TotalUp: g.TotalUp, MonthDown: g.MonthDown, MonthUp: g.MonthUp, Days: days,
		})
	}
	return out, nil
}

type userInput struct {
	Name        string `json:"name"`
	Note        string `json:"note"`
	ExpiresAt   int64  `json:"expires_at"`
	QuotaBytes  uint64 `json:"quota_bytes"`
	QuotaPeriod string `json:"quota_period"`
	DownKbps    int    `json:"down_kbps"`
	UpKbps      int    `json:"up_kbps"`
}

func (in userInput) into(u *User) {
	u.Name, u.Note, u.ExpiresAt = in.Name, strings.TrimSpace(in.Note), in.ExpiresAt
	u.QuotaBytes, u.QuotaPeriod, u.DownKbps, u.UpKbps = in.QuotaBytes, in.QuotaPeriod, in.DownKbps, in.UpKbps
}

// after applies a saved change to the VPN and to AdGuard Home's name list.
func (a *App) after() error {
	if err := a.sync(); err != nil {
		return fmt.Errorf("saved, but the VPN did not accept it: %w", err)
	}
	if c := a.snapshot(); c.AdGuard.Installed {
		go func() {
			a.applyMu.Lock()
			defer a.applyMu.Unlock()
			if err := a.agh.syncNames(a.snapshot()); err != nil {
				log.Printf("AdGuard Home names: %v", err)
			}
		}()
	}
	return nil
}

func (a *App) apiUserCreate(w http.ResponseWriter, r *http.Request) (any, error) {
	var in userInput
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	var id string
	err := a.change(func(c *Config) error {
		ip, err := c.nextIP()
		if err != nil {
			return bad(err)
		}
		u := newUser("", ip)
		in.into(u)
		if err := cleanUser(c, u); err != nil {
			return bad(err)
		}
		id = u.ID
		c.Users = append(c.Users, u)
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.event(clientIP(r), "Added user "+strings.TrimSpace(in.Name))
	return map[string]string{"id": id}, a.after()
}

func (a *App) editUser(id string, fn func(c *Config, u *User) error) (name string, err error) {
	err = a.change(func(c *Config) error {
		u := c.user(id)
		if u == nil {
			return errNoUser
		}
		if err := fn(c, u); err != nil {
			return err
		}
		name = u.Name
		return nil
	})
	return
}

func (a *App) apiUserUpdate(w http.ResponseWriter, r *http.Request) (any, error) {
	var in userInput
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	name, err := a.editUser(r.PathValue("id"), func(c *Config, u *User) error {
		in.into(u)
		if err := cleanUser(c, u); err != nil {
			return bad(err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.event(clientIP(r), "Changed user "+name)
	return done, a.after()
}

func (a *App) apiUserEnabled(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Enabled bool }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	name, err := a.editUser(r.PathValue("id"), func(_ *Config, u *User) error { u.Enabled = in.Enabled; return nil })
	if err != nil {
		return nil, err
	}
	verb := "Paused"
	if in.Enabled {
		verb = "Enabled"
	}
	a.event(clientIP(r), verb+" user "+name)
	return done, a.after()
}

func (a *App) apiUserReset(w http.ResponseWriter, r *http.Request) (any, error) {
	a.mu.Lock()
	u := a.cfg.user(r.PathValue("id"))
	if u == nil {
		a.mu.Unlock()
		return nil, errNoUser
	}
	g := a.usageOf(u.ID)
	g.TotalDown, g.TotalUp, g.MonthDown, g.MonthUp = 0, 0, 0, 0
	a.eventLocked(clientIP(r), "Reset the data counter of "+u.Name)
	a.mu.Unlock()
	return done, a.after()
}

func (a *App) apiUserKeys(w http.ResponseWriter, r *http.Request) (any, error) {
	name, err := a.editUser(r.PathValue("id"), func(_ *Config, u *User) error {
		n := newUser("", u.IP)
		u.PrivateKey, u.PublicKey, u.PresharedKey = n.PrivateKey, n.PublicKey, n.PresharedKey
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.event(clientIP(r), "Made new keys for "+name)
	return done, a.after()
}

func (a *App) apiUserDelete(w http.ResponseWriter, r *http.Request) (any, error) {
	id, name := r.PathValue("id"), ""
	err := a.change(func(c *Config) error {
		u := c.user(id)
		if u == nil {
			return errNoUser
		}
		name = u.Name
		u.DeletedAt, u.Enabled = time.Now().Unix(), false
		u.PrivateKey, u.PresharedKey = "", "" // of no use any more, only a risk
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	g := a.usageOf(id)
	g.downBps, g.upBps = 0, 0
	g.rollMonth(time.Now())
	a.mu.Unlock()
	a.event(clientIP(r), "Deleted user "+name)
	a.saveState()
	return done, a.after()
}

func (a *App) userConfig(id string) (name, text string, err error) {
	c := a.snapshot()
	u := c.user(id)
	if u == nil {
		return "", "", errNoUser
	}
	text, err = clientConfig(c, u)
	if err != nil {
		err = httpError{http.StatusConflict, err.Error()}
	}
	return u.Name, text, err
}

// fileName makes a tunnel name every AmneziaWG app accepts.
func fileName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteByte('-')
		}
		if b.Len() == 15 {
			break
		}
	}
	if b.Len() == 0 {
		return "vpn"
	}
	return b.String()
}

func (a *App) apiUserConfig(w http.ResponseWriter, r *http.Request) (any, error) {
	name, text, err := a.userConfig(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="`+fileName(name)+`.conf"`)
	io.WriteString(w, text)
	return nil, nil
}

func writeQR(w http.ResponseWriter, text string) error {
	code, err := qr.Encode(text, qr.L)
	if err != nil {
		return err
	}
	code.Scale = 6
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(code.PNG())
	return nil
}

func (a *App) apiUserQR(w http.ResponseWriter, r *http.Request) (any, error) {
	_, text, err := a.userConfig(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, writeQR(w, text)
}

// ---- Telegram proxy ----

func (a *App) proxyConfig() (*Config, error) {
	c := a.snapshot()
	if !c.Proxy.Installed {
		return nil, httpError{http.StatusNotFound, "the Telegram proxy is not installed"}
	}
	return c, nil
}

func (a *App) apiProxy(w http.ResponseWriter, r *http.Request) (any, error) {
	c, err := a.proxyConfig()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	g := a.proxy
	days := make([][2]uint64, 30)
	for i := range days {
		days[i] = g.Days[now.AddDate(0, 0, i-29).Format("2006-01-02")]
	}
	return map[string]any{
		"link": proxyLink(c), "android_link": proxyAndroidLink(c), "server": c.PublicHost, "port": c.Proxy.PublicPort, "secret": c.Proxy.Secret, "domain": c.Proxy.Domain,
		"running": a.proxyNow.OK, "connections": a.proxyNow.Connections,
		"down_bps": g.downBps, "up_bps": g.upBps, "total_down": g.TotalDown, "total_up": g.TotalUp,
		"month_down": g.MonthDown, "month_up": g.MonthUp, "days": days,
	}, nil
}

func (a *App) apiProxyQR(w http.ResponseWriter, r *http.Request) (any, error) {
	c, err := a.proxyConfig()
	if err != nil {
		return nil, err
	}
	return nil, writeQR(w, proxyLink(c))
}

func (a *App) apiProxySecret(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Domain string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Domain = strings.ToLower(strings.TrimSpace(in.Domain))
	if !validDomain(in.Domain) {
		return nil, httpError{http.StatusBadRequest, "enter a site name such as www.cloudflare.com"}
	}
	if _, err := a.proxyConfig(); err != nil {
		return nil, err
	}
	err := a.change(func(c *Config) error {
		c.Proxy.Domain, c.Proxy.Secret = in.Domain, newProxySecret(in.Domain)
		return writeFile(mtgConfPath, []byte(renderMTG(c.Proxy)), 0o640)
	})
	if err != nil {
		return nil, err
	}
	a.event(clientIP(r), "Made a new Telegram proxy link")
	_, err = run("systemctl", "restart", "mtg.service")
	return done, err
}

// ---- AdGuard Home ----

func (a *App) needAdGuard() error {
	if !a.snapshot().AdGuard.Installed {
		return httpError{http.StatusNotFound, "AdGuard Home is not installed"}
	}
	return nil
}

func (a *App) apiAdGuard(w http.ResponseWriter, r *http.Request) (any, error) {
	if err := a.needAdGuard(); err != nil {
		return nil, err
	}
	var status struct {
		Version           string `json:"version"`
		ProtectionEnabled bool   `json:"protection_enabled"`
	}
	var stats struct {
		Queries    int64              `json:"num_dns_queries"`
		Blocked    int64              `json:"num_blocked_filtering"`
		AvgTime    float64            `json:"avg_processing_time"`
		PerUnit    []int64            `json:"dns_queries"`
		BlockedPer []int64            `json:"blocked_filtering"`
		TimeUnits  string             `json:"time_units"`
		TopBlocked []map[string]int64 `json:"top_blocked_domains"`
		TopQueried []map[string]int64 `json:"top_queried_domains"`
		TopClients []map[string]int64 `json:"top_clients"`
	}
	var filt struct {
		Filters []struct {
			Name    string `json:"name"`
			Enabled bool   `json:"enabled"`
			Rules   int    `json:"rules_count"`
		} `json:"filters"`
		Rules []string `json:"user_rules"`
	}
	var all struct {
		Services []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"blocked_services"`
	}
	var blocked struct {
		IDs []string `json:"ids"`
	}
	for path, out := range map[string]any{"status": &status, "stats": &stats, "filtering/status": &filt, "blocked_services/all": &all, "blocked_services/get": &blocked} {
		if err := a.agh.call("GET", path, nil, out); err != nil {
			return nil, httpError{http.StatusBadGateway, err.Error()}
		}
	}
	a.mu.Lock()
	c, dnsOK := a.cfg.clone(), a.dnsOK
	a.mu.Unlock()
	names := map[string]string{}
	for _, u := range c.Users {
		if u.DeletedAt == 0 {
			names[u.IP] = u.Name
		}
	}
	return map[string]any{"status": status, "stats": stats, "filters": filt.Filters, "rules": nonNil(filt.Rules),
		"services": all.Services, "blocked_services": nonNil(blocked.IDs), "names": names,
		"dns_ok": dnsOK, "force_dns": c.VPN.ForceDNS}, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (a *App) apiAdGuardProtection(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Enabled bool }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if err := a.needAdGuard(); err != nil {
		return nil, err
	}
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	if err := a.agh.call("POST", "protection", map[string]any{"enabled": in.Enabled}, nil); err != nil {
		return nil, err
	}
	a.event(clientIP(r), map[bool]string{true: "Turned ad blocking on", false: "Turned ad blocking off"}[in.Enabled])
	return done, nil
}

// apiAdGuardRule blocks or allows one web site, or removes such a rule.
func (a *App) apiAdGuardRule(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Domain, Action, Rule string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if err := a.needAdGuard(); err != nil {
		return nil, err
	}
	var cur struct {
		Rules []string `json:"user_rules"`
	}
	a.applyMu.Lock() // read, change and write back without another request in between
	defer a.applyMu.Unlock()
	if err := a.agh.call("GET", "filtering/status", nil, &cur); err != nil {
		return nil, err
	}
	rules := nonNil(cur.Rules)
	what := ""
	if in.Action == "remove" {
		rules = slices.DeleteFunc(rules, func(x string) bool { return x == in.Rule })
		what = "Removed the site rule " + in.Rule
	} else {
		d := strings.ToLower(strings.TrimSpace(in.Domain))
		d = strings.TrimPrefix(strings.TrimPrefix(d, "https://"), "http://")
		d, _, _ = strings.Cut(d, "/")
		d = strings.TrimPrefix(d, "www.")
		if !validDomain(d) {
			return nil, httpError{http.StatusBadRequest, "enter a site name such as example.com"}
		}
		block, allow := "||"+d+"^", "@@||"+d+"^"
		rules = slices.DeleteFunc(rules, func(x string) bool { return x == block || x == allow })
		switch in.Action {
		case "block":
			rules, what = append(rules, block), "Blocked the site "+d
		case "allow":
			rules, what = append(rules, allow), "Always allowed the site "+d
		default:
			return nil, httpError{http.StatusBadRequest, "unknown action"}
		}
	}
	if err := a.agh.call("POST", "filtering/set_rules", map[string]any{"rules": rules}, nil); err != nil {
		return nil, err
	}
	a.event(clientIP(r), what)
	return done, nil
}

func (a *App) apiAdGuardServices(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		ID      string
		Blocked bool
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if err := a.needAdGuard(); err != nil {
		return nil, err
	}
	// Serialize changes to AdGuard and its firewall with the VPN's other updates.
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	if err := a.agh.setBlockedService(in.ID, in.Blocked, a.snapshot()); err != nil {
		return nil, err
	}
	if in.Blocked {
		if err := a.change(func(c *Config) error { c.VPN.ForceDNS = true; return nil }); err != nil {
			return nil, fmt.Errorf("app list saved, but DNS enforcement could not be saved: %w", err)
		}
		a.mu.Lock()
		c, dnsOK := a.cfg.clone(), a.dnsOK
		a.mu.Unlock()
		if !dnsOK {
			return nil, fmt.Errorf("app list saved, but AdGuard DNS is unavailable; blocking will resume when it recovers")
		}
		if ifaceUp() {
			if err := firewallUp(c, dnsOK); err != nil {
				return nil, fmt.Errorf("app list saved, but DNS enforcement failed: %w", err)
			}
		}
	}
	a.event(clientIP(r), map[bool]string{true: "Blocked the app ", false: "Unblocked the app "}[in.Blocked]+in.ID)
	return done, nil
}

// ---- services ----

func (a *App) service(id string) (Service, error) {
	for _, s := range serviceList(a.snapshot()) {
		if s.ID == id {
			return s, nil
		}
	}
	return Service{}, httpError{http.StatusNotFound, "unknown service"}
}

func (a *App) apiServiceAction(w http.ResponseWriter, r *http.Request) (any, error) {
	s, err := a.service(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	action := r.PathValue("action")
	if !slices.Contains([]string{"start", "stop", "restart"}, action) || (s.ID == "panel" && action != "restart") {
		return nil, httpError{http.StatusBadRequest, "this is not possible"}
	}
	a.event(clientIP(r), map[string]string{"start": "Started ", "stop": "Stopped ", "restart": "Restarted "}[action]+s.Name)
	a.metrics.forgetServices()
	if s.ID == "panel" {
		a.saveState()
		_, err := run("systemctl", "--no-block", "restart", s.unit)
		return done, err
	}
	if _, err := run("systemctl", action, s.unit); err != nil {
		return nil, err
	}
	a.metrics.forgetServices()
	return done, nil
}

func (a *App) apiServiceLogs(w http.ResponseWriter, r *http.Request) (any, error) {
	s, err := a.service(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	out, err := run("journalctl", "-u", s.unit, "-n", "200", "--no-pager", "-o", "short-iso", "--no-hostname")
	if err != nil {
		return nil, err
	}
	return map[string]string{"text": out}, nil
}

// ---- settings ----

type settings struct {
	PublicHost      string `json:"public_host"`
	VPNPublicPort   int    `json:"vpn_public_port"`
	ProxyPublicPort int    `json:"proxy_public_port"`
	PanelPublicPort int    `json:"panel_public_port"`
	ForceDNS        bool   `json:"force_dns"`
	Isolate         bool   `json:"isolate"`
	WAChatPort      int    `json:"wa_chat_public_port,omitempty"`
	WAMediaPort     int    `json:"wa_media_public_port,omitempty"`
}

func (a *App) apiSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	c := a.snapshot()
	return map[string]any{
		"settings":   settings{c.PublicHost, c.VPN.PublicPort, c.Proxy.PublicPort, c.Panel.PublicPort, c.VPN.ForceDNS, c.VPN.Isolate, c.WhatsApp.PublicChatPort, c.WhatsApp.PublicMediaPort},
		"vpn_port":   c.VPN.Port,
		"proxy_port": c.Proxy.Port,
		"panel_port": c.Panel.Port,
		"gateway":    c.gateway(),
		"username":   c.Panel.Username,
		"proxy":      c.Proxy.Installed,
		"adguard":    c.AdGuard.Installed,
		"whatsapp":   c.WhatsApp.Installed,
		"wa_chat":    c.WhatsApp.ChatPort,
		"wa_media":   c.WhatsApp.MediaPort,
		"version":    version,
	}, nil
}

func (a *App) apiSettingsSave(w http.ResponseWriter, r *http.Request) (any, error) {
	var in settings
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.PublicHost = strings.TrimSpace(in.PublicHost)
	if !validHost(in.PublicHost) {
		return nil, httpError{http.StatusBadRequest, "the server address must be an IP address or a domain name"}
	}
	err := a.change(func(c *Config) error {
		if !validPort(in.VPNPublicPort) || (c.Proxy.Installed && !validPort(in.ProxyPublicPort)) || (in.PanelPublicPort != 0 && !validPort(in.PanelPublicPort)) {
			return httpError{http.StatusBadRequest, "ports must be between 1 and 65535"}
		}
		c.PublicHost, c.VPN.PublicPort, c.Panel.PublicPort = in.PublicHost, in.VPNPublicPort, in.PanelPublicPort
		if c.Proxy.Installed {
			c.Proxy.PublicPort = in.ProxyPublicPort
		}
		if c.WhatsApp.Installed && in.WAChatPort != 0 && in.WAMediaPort != 0 {
			c.WhatsApp.PublicChatPort, c.WhatsApp.PublicMediaPort = in.WAChatPort, in.WAMediaPort
		}
		c.VPN.ForceDNS, c.VPN.Isolate = in.ForceDNS, in.Isolate
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.event(clientIP(r), "Changed the settings")
	if err := a.applyFirewall(); err != nil {
		return nil, fmt.Errorf("saved, but the firewall did not accept it: %w", err)
	}
	return done, nil
}

func (a *App) apiPassword(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Current, New string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	ip := clientIP(r)
	if !a.auth.take(ip, time.Now()) {
		return nil, httpError{http.StatusTooManyRequests, "too many wrong attempts. Try again in 10 minutes"}
	}
	if !checkPassword(a.snapshot().Panel.PasswordHash, in.Current) {
		return nil, httpError{http.StatusForbidden, "the current password is wrong"}
	}
	a.auth.clear(ip)
	if len(in.New) < 10 || len(in.New) > 72 {
		return nil, httpError{http.StatusBadRequest, "the new password must be 10 to 72 characters long"}
	}
	h, err := hashPassword(in.New)
	if err != nil {
		return nil, err
	}
	if err := a.change(func(c *Config) error { c.Panel.PasswordHash = h; return nil }); err != nil {
		return nil, err
	}
	a.auth.logoutAll()
	a.auth.login(w)
	a.event(ip, "Changed the panel password")
	return done, nil
}

func (a *App) apiBackup(w http.ResponseWriter, r *http.Request) (any, error) {
	b, err := json.MarshalIndent(a.snapshot(), "", "  ")
	if err != nil {
		return nil, err
	}
	a.event(clientIP(r), "Downloaded a backup")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="vpn-panel-backup-`+time.Now().Format("2006-01-02")+`.json"`)
	w.Write(b)
	return nil, nil
}
