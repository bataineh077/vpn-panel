package main

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type Usage struct {
	TotalDown uint64               `json:"total_down"`
	TotalUp   uint64               `json:"total_up"`
	Month     string               `json:"month"` // the month MonthDown/MonthUp belong to
	MonthDown uint64               `json:"month_down"`
	MonthUp   uint64               `json:"month_up"`
	LastRx    uint64               `json:"last_rx"` // last counters read from the VPN
	LastTx    uint64               `json:"last_tx"`
	Handshake int64                `json:"handshake"`
	Endpoint  string               `json:"endpoint"`
	Days      map[string][2]uint64 `json:"days"` // date -> down, up

	downBps, upBps float64
}

type Event struct {
	Time int64  `json:"time"`
	Text string `json:"text"`
	IP   string `json:"ip,omitempty"`
}

type stateFile struct {
	Usage  map[string]*Usage `json:"usage"`
	Proxy  *Usage            `json:"proxy"`
	Events []Event           `json:"events"`
}

const keepDays = 62

type App struct {
	mu     sync.Mutex // guards cfg, usage, events and applied
	cfg    *Config
	usage  map[string]*Usage
	proxy  *Usage
	events []Event

	applied  string // which users are loaded into the VPN
	shaped   string // which speed limits are loaded
	dnsOK    bool
	dnsFails int
	missing  int
	proxyNow proxyStats
	lastTick time.Time

	applyMu sync.Mutex // one change to the running system at a time
	saveMu  sync.Mutex // serialize periodic and on-demand usage saves
	l2tpMu  sync.Mutex // serialize L2TP service actions and source IP edits
	metrics *Metrics
	agh     *adguard
	auth    *auth
}

func statePath() string { return filepath.Join(dataDir, "usage.json") }

func newApp(c *Config) *App {
	a := &App{cfg: c, usage: map[string]*Usage{}, proxy: &Usage{}, dnsOK: true, metrics: newMetrics(), auth: newAuth()}
	a.agh = &adguard{pass: c.AdGuard.Password}
	if b, err := os.ReadFile(statePath()); err == nil {
		var s stateFile
		if err := json.Unmarshal(b, &s); err != nil {
			log.Printf("usage history is unreadable and starts again: %v", err)
			os.Rename(statePath(), statePath()+".broken")
		} else {
			if s.Usage != nil {
				a.usage = s.Usage
			}
			if s.Proxy != nil {
				a.proxy = s.Proxy
			}
			a.events = s.Events
		}
	}
	return a
}

func (a *App) saveState() {
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	a.mu.Lock()
	b, err := json.Marshal(stateFile{a.usage, a.proxy, a.events})
	a.mu.Unlock()
	if err == nil {
		err = writeFile(statePath(), b, 0o600)
	}
	if err != nil {
		log.Printf("could not save usage: %v", err)
	}
	a.metrics.save()
}

func (a *App) event(ip, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.eventLocked(ip, text)
}

func (a *App) eventLocked(ip, text string) {
	a.events = append(a.events, Event{time.Now().Unix(), text, ip})
	if n := len(a.events) - 300; n > 0 {
		a.events = slices.Clone(a.events[n:])
	}
}

func (a *App) usageOf(id string) *Usage {
	u := a.usage[id]
	if u == nil {
		u = &Usage{}
		a.usage[id] = u
	}
	return u
}

// add books new counter values and returns how much was added.
func (u *Usage) add(rx, tx uint64, now time.Time) (up, down uint64) {
	up, down = rx, tx
	if rx >= u.LastRx && tx >= u.LastTx { // otherwise the counters restarted at zero
		up, down = rx-u.LastRx, tx-u.LastTx
	}
	u.LastRx, u.LastTx = rx, tx
	u.rollMonth(now)
	if up == 0 && down == 0 {
		return
	}
	u.TotalUp += up
	u.TotalDown += down
	u.MonthUp += up
	u.MonthDown += down
	if u.Days == nil {
		u.Days = map[string][2]uint64{}
	}
	day := now.Format("2006-01-02")
	d := u.Days[day]
	u.Days[day] = [2]uint64{d[0] + down, d[1] + up}
	if len(u.Days) > keepDays {
		oldest := now.AddDate(0, 0, -keepDays).Format("2006-01-02")
		for k := range u.Days {
			if k < oldest {
				delete(u.Days, k)
			}
		}
	}
	return
}

func (u *Usage) rollMonth(now time.Time) {
	if m := now.Format("2006-01"); u.Month != m {
		u.Month, u.MonthDown, u.MonthUp = m, 0, 0
	}
}

func usedBytes(u *User, g *Usage) uint64 {
	if u.QuotaPeriod == "total" {
		return g.TotalDown + g.TotalUp
	}
	return g.MonthDown + g.MonthUp
}

func userStatus(u *User, g *Usage, now time.Time) string {
	switch {
	case u.DeletedAt != 0:
		return "deleted"
	case !u.Enabled:
		return "disabled"
	case u.ExpiresAt > 0 && now.Unix() >= u.ExpiresAt:
		return "expired"
	case u.QuotaBytes > 0 && usedBytes(u, g) >= u.QuotaBytes:
		return "over_limit"
	}
	return "active"
}

func (a *App) activeLocked(now time.Time) []*User {
	var out []*User
	for _, u := range a.cfg.Users {
		if userStatus(u, a.usageOf(u.ID), now) == "active" {
			c := *u
			out = append(out, &c)
		}
	}
	return out
}

func (a *App) snapshot() *Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.clone()
}

func (c *Config) clone() *Config {
	n := *c
	n.VPN.Params = slices.Clone(c.VPN.Params)
	n.Users = make([]*User, len(c.Users))
	for i, u := range c.Users {
		cu := *u
		n.Users[i] = &cu
	}
	return &n
}

// change edits a copy of the configuration, saves it, and only then uses it.
func (a *App) change(fn func(c *Config) error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := a.cfg.clone()
	if err := fn(n); err != nil {
		return err
	}
	if err := n.validate(); err != nil {
		return err
	}
	if err := n.save(); err != nil {
		return err
	}
	a.cfg = n
	return nil
}

// sync brings the running VPN in line with the configuration. It is cheap
// when nothing changed, so it runs after every tick as well.
func (a *App) sync() error {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()

	a.mu.Lock()
	c := a.cfg.clone()
	active := a.activeLocked(time.Now())
	wasApplied, wasShaped := a.applied, a.shaped
	a.mu.Unlock()

	want := renderAWG(c, active, true)
	if want != wasApplied {
		if err := applyVPN(c, active); err != nil {
			return err
		}
		a.mu.Lock()
		a.applied = want
		a.mu.Unlock()
	}
	var parts []string
	for _, cmd := range shaperCommands(active) {
		parts = append(parts, strings.Join(cmd, " "))
	}
	if shape := strings.Join(parts, "\n"); shape != wasShaped {
		if err := applyShaper(active); err != nil {
			return err
		}
		a.mu.Lock()
		a.shaped = shape
		a.mu.Unlock()
	}
	return nil
}

func (a *App) applyFirewall() error {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	a.mu.Lock()
	c, ok := a.cfg.clone(), a.dnsOK
	a.mu.Unlock()
	if !ifaceUp() {
		return nil
	}
	return firewallUp(c, ok)
}

// tick reads the counters and enforces limits.
func (a *App) tick(now time.Time) {
	peers, err := readPeers()
	var px proxyStats
	a.mu.Lock()
	hasProxy := a.cfg.Proxy.Installed
	a.mu.Unlock()
	if hasProxy {
		px = readProxyStats()
	}

	a.mu.Lock()
	secs := now.Sub(a.lastTick).Seconds()
	if a.lastTick.IsZero() || secs <= 0 {
		secs = 0
	}
	a.lastTick = now
	var vpnDown, vpnUp float64
	for _, u := range a.cfg.Users {
		g := a.usageOf(u.ID)
		if u.DeletedAt != 0 {
			continue // archived traffic history is frozen
		}
		before := userStatus(u, g, now)
		g.downBps, g.upBps = 0, 0
		if err == nil {
			p, ok := peers[u.PublicKey]
			if !ok {
				g.LastRx, g.LastTx = 0, 0
			} else {
				up, down := g.add(p.Rx, p.Tx, now)
				if secs > 0 {
					g.downBps, g.upBps = float64(down)*8/secs, float64(up)*8/secs
				}
				if p.Handshake > 0 {
					g.Handshake = p.Handshake
				}
				if p.Endpoint != "" {
					g.Endpoint = p.Endpoint
				}
			}
		}
		g.rollMonth(now)
		vpnDown += g.downBps
		vpnUp += g.upBps
		if after := userStatus(u, g, now); before == "active" && after == "over_limit" {
			a.eventLocked("", u.Name+" reached the data limit and was paused")
		}
	}
	if px.OK {
		up, down := a.proxy.add(px.Up, px.Down, now)
		if secs > 0 {
			a.proxy.downBps, a.proxy.upBps = float64(down)*8/secs, float64(up)*8/secs
		}
	}
	a.proxyNow = px
	a.mu.Unlock()

	a.metrics.sample(now, vpnDown, vpnUp, px.Connections)
	if err := a.sync(); err != nil {
		log.Printf("sync: %v", err)
	}
}

// checkDNS sends VPN users to a public DNS server while AdGuard Home is down.
func (a *App) checkDNS() {
	a.mu.Lock()
	installed, gw, was := a.cfg.AdGuard.Installed, a.cfg.gateway(), a.dnsOK
	a.mu.Unlock()
	if !installed || !ifaceUp() {
		return
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(gw, "53"), 2*time.Second)
	if err == nil {
		conn.Close()
		a.dnsFails = 0
	} else {
		a.dnsFails++
	}
	ok := a.dnsFails < 2
	if ok == was {
		return
	}
	a.mu.Lock()
	a.dnsOK = ok
	if ok {
		a.eventLocked("", "AdGuard Home is answering again")
	} else {
		a.eventLocked("", "AdGuard Home stopped answering, so VPN users temporarily use "+fallbackDNS)
	}
	a.mu.Unlock()
	if err := a.applyFirewall(); err != nil {
		log.Printf("firewall: %v", err)
	}
}

// checkVPN starts the VPN again if its process died. systemd does not notice,
// because the unit only runs a script that sets the interface up.
func (a *App) checkVPN() {
	if ifaceUp() {
		a.missing = 0
		return
	}
	unit := "awg-quick@" + iface + ".service"
	if out, _ := run("systemctl", "is-active", unit); strings.TrimSpace(out) != "active" {
		return // stopped on purpose, or busy starting
	}
	if a.missing++; a.missing != 2 && a.missing%60 != 0 {
		return
	}
	a.event("", "The VPN had stopped by itself and was started again")
	if _, err := run("systemctl", "restart", unit); err != nil {
		log.Print(err)
	}
	a.metrics.forgetServices()
}

func (a *App) loop(stop <-chan struct{}) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	if err := a.applyFirewall(); err != nil { // rules may differ after an update
		log.Printf("firewall: %v", err)
	}
	a.tick(time.Now())
	for n := 1; ; n++ {
		select {
		case <-stop:
			a.saveState()
			return
		case now := <-t.C:
			a.tick(now)
			if n%2 == 0 {
				a.checkVPN()
				a.checkDNS()
			}
			if n%12 == 0 {
				a.saveState()
			}
		}
	}
}

// cleanUser trims and checks the editable fields of a user.
func cleanUser(c *Config, u *User) error {
	u.Name = strings.TrimSpace(u.Name)
	if err := checkName(u.Name); err != nil {
		return err
	}
	if c.nameTaken(u.Name, u.ID) {
		return errors.New("another user already has this name")
	}
	if len([]rune(u.Note)) > 200 {
		return errors.New("the note is too long")
	}
	if u.QuotaPeriod != "month" && u.QuotaPeriod != "total" {
		return errors.New("the data limit must be per month or in total")
	}
	if u.DownKbps < 0 || u.UpKbps < 0 || u.DownKbps > 10_000_000 || u.UpKbps > 10_000_000 ||
		(u.DownKbps > 0 && u.DownKbps < 64) || (u.UpKbps > 0 && u.UpKbps < 64) {
		return errors.New("speed limits must be 0 (none) or between 0.064 and 10,000 Mbit/s")
	}
	if u.ExpiresAt < 0 {
		return errors.New("the end date is not valid")
	}
	return nil
}
