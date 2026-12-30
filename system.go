package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Point struct {
	T    int64   `json:"t"`
	CPU  float64 `json:"cpu"`
	Mem  float64 `json:"mem"`
	Down float64 `json:"down"` // VPN, bits per second towards users
	Up   float64 `json:"up"`
	Net  float64 `json:"net"` // whole server, both directions
	Px   float64 `json:"px"`  // proxy connections
}

type SystemInfo struct {
	Hostname  string  `json:"hostname"`
	OS        string  `json:"os"`
	Kernel    string  `json:"kernel"`
	CPUs      int     `json:"cpus"`
	CPU       float64 `json:"cpu"`
	Load      string  `json:"load"`
	MemUsed   uint64  `json:"mem_used"`
	MemTotal  uint64  `json:"mem_total"`
	SwapUsed  uint64  `json:"swap_used"`
	SwapTotal uint64  `json:"swap_total"`
	DiskUsed  uint64  `json:"disk_used"`
	DiskTotal uint64  `json:"disk_total"`
	NetDown   float64 `json:"net_down"` // received by the server, bit/s
	NetUp     float64 `json:"net_up"`
	Uptime    int64   `json:"uptime"`
}

type series struct {
	Step   int64   `json:"step"`
	Max    int     `json:"max"`
	Points []Point `json:"points"`
	sum    Point
	n      float64
}

func (s *series) add(p Point) {
	slot := p.T - p.T%s.Step
	if s.n > 0 && s.sum.T != slot {
		k := s.n
		s.Points = append(s.Points, Point{s.sum.T, s.sum.CPU / k, s.sum.Mem / k, s.sum.Down / k, s.sum.Up / k, s.sum.Net / k, s.sum.Px / k})
		if n := len(s.Points) - s.Max; n > 0 {
			s.Points = append(s.Points[:0:0], s.Points[n:]...)
		}
		s.sum, s.n = Point{}, 0
	}
	s.sum.T = slot
	s.sum.CPU += p.CPU
	s.sum.Mem += p.Mem
	s.sum.Down += p.Down
	s.sum.Up += p.Up
	s.sum.Net += p.Net
	s.sum.Px += p.Px
	s.n++
}

type Metrics struct {
	mu               sync.Mutex
	Minute           *series `json:"minute"`  // last 24 hours
	Quarter          *series `json:"quarter"` // last 30 days
	now              SystemInfo
	cpuBusy, cpuAll  uint64
	netRx, netTx     uint64
	last             time.Time
	dev              string
	services         []Service
	servicesReadTime time.Time
}

func metricsPath() string { return filepath.Join(dataDir, "metrics.json") }

func newMetrics() *Metrics {
	m := &Metrics{}
	if b, err := os.ReadFile(metricsPath()); err == nil {
		if err := json.Unmarshal(b, m); err != nil {
			log.Printf("chart history is unreadable and starts again: %v", err)
		}
	}
	if m.Minute == nil {
		m.Minute = &series{}
	}
	if m.Quarter == nil {
		m.Quarter = &series{}
	}
	m.Minute.Step, m.Minute.Max = 60, 1440
	m.Quarter.Step, m.Quarter.Max = 900, 2880
	host, _ := os.Hostname()
	m.now = SystemInfo{Hostname: host, OS: osName(), Kernel: readTrim("/proc/sys/kernel/osrelease"), CPUs: runtime.NumCPU()}
	m.dev = defaultDev()
	return m
}

func (m *Metrics) save() {
	m.mu.Lock()
	b, err := json.Marshal(m)
	m.mu.Unlock()
	if err == nil {
		err = writeFile(metricsPath(), b, 0o600)
	}
	if err != nil {
		log.Printf("could not save charts: %v", err)
	}
}

func (m *Metrics) sample(now time.Time, vpnDown, vpnUp, px float64) {
	busy, all := cpuTimes()
	rx, tx := netCounters(m.dev)
	mem := memInfo()
	var fs syscall.Statfs_t
	syscall.Statfs("/", &fs)

	m.mu.Lock()
	defer m.mu.Unlock()
	s := &m.now
	first := m.last.IsZero()
	if secs := now.Sub(m.last).Seconds(); !first && secs > 0 {
		if all > m.cpuAll && busy >= m.cpuBusy {
			s.CPU = 100 * float64(busy-m.cpuBusy) / float64(all-m.cpuAll)
		}
		if rx >= m.netRx && tx >= m.netTx {
			s.NetDown, s.NetUp = float64(rx-m.netRx)*8/secs, float64(tx-m.netTx)*8/secs
		}
	}
	m.cpuBusy, m.cpuAll, m.netRx, m.netTx, m.last = busy, all, rx, tx, now
	s.MemTotal, s.MemUsed = mem["MemTotal"], mem["MemTotal"]-mem["MemAvailable"]
	s.SwapTotal, s.SwapUsed = mem["SwapTotal"], mem["SwapTotal"]-mem["SwapFree"]
	bs := uint64(fs.Bsize)
	s.DiskUsed = (fs.Blocks - fs.Bfree) * bs
	s.DiskTotal = s.DiskUsed + fs.Bavail*bs
	if f := strings.Fields(readTrim("/proc/loadavg")); len(f) > 2 {
		s.Load = strings.Join(f[:3], " ")
	}
	if f := strings.Fields(readTrim("/proc/uptime")); len(f) > 0 {
		v, _ := strconv.ParseFloat(f[0], 64)
		s.Uptime = int64(v)
	}
	if first {
		return // no rates yet
	}
	memPct := 0.0
	if s.MemTotal > 0 {
		memPct = 100 * float64(s.MemUsed) / float64(s.MemTotal)
	}
	p := Point{now.Unix(), s.CPU, memPct, vpnDown, vpnUp, s.NetDown + s.NetUp, px}
	m.Minute.add(p)
	m.Quarter.add(p)
}

func (m *Metrics) current() SystemInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.now
}

// history returns the points of the last hours, thinned out to about 300.
func (m *Metrics) history(hours int) []Point {
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.Minute
	if hours > 24 {
		src = m.Quarter
	}
	from := time.Now().Unix() - int64(hours)*3600
	var pts []Point
	for _, p := range src.Points {
		if p.T >= from {
			pts = append(pts, p)
		}
	}
	step := src.Step
	for int64(hours)*3600/step > 300 {
		step *= 2
	}
	if step == src.Step {
		return pts
	}
	thin := series{Step: step, Max: 1000}
	for _, p := range pts {
		thin.add(p)
	}
	thin.add(Point{T: 1 << 40}) // flush the last slot
	return thin.Points
}

func readTrim(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

func osName() string {
	for _, l := range strings.Split(readTrim("/etc/os-release"), "\n") {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return "Linux"
}

func cpuTimes() (busy, all uint64) {
	line, _, _ := strings.Cut(readTrim("/proc/stat"), "\n")
	f := strings.Fields(line)
	for i := 1; i < len(f) && i <= 8; i++ { // guest time is already part of user time
		v, _ := strconv.ParseUint(f[i], 10, 64)
		all += v
		if i != 4 && i != 5 { // idle, iowait
			busy += v
		}
	}
	return
}

func memInfo() map[string]uint64 {
	out := map[string]uint64{}
	for _, l := range strings.Split(readTrim("/proc/meminfo"), "\n") {
		k, v, _ := strings.Cut(l, ":")
		if f := strings.Fields(v); len(f) > 0 {
			n, _ := strconv.ParseUint(f[0], 10, 64)
			out[k] = n * 1024
		}
	}
	return out
}

func defaultDev() string {
	for _, l := range strings.Split(readTrim("/proc/net/route"), "\n") {
		if f := strings.Fields(l); len(f) > 7 && f[1] == "00000000" && f[7] == "00000000" {
			return f[0]
		}
	}
	return "eth0"
}

func netCounters(dev string) (rx, tx uint64) {
	for _, l := range strings.Split(readTrim("/proc/net/dev"), "\n") {
		name, rest, ok := strings.Cut(strings.TrimSpace(l), ":")
		if f := strings.Fields(rest); ok && name == dev && len(f) > 8 {
			rx, _ = strconv.ParseUint(f[0], 10, 64)
			tx, _ = strconv.ParseUint(f[8], 10, 64)
		}
	}
	return
}

// ---- services ----

type Service struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	unit   string
	State  string `json:"state"`
	Since  string `json:"since"`
	Memory uint64 `json:"memory"`
}

func serviceList(c *Config) []Service {
	l := []Service{{ID: "vpn", Name: "AmneziaWG VPN", unit: "awg-quick@" + iface + ".service"}}
	if c.Proxy.Installed {
		l = append(l, Service{ID: "proxy", Name: "Telegram proxy", unit: "mtg.service"})
	}
	if c.WhatsApp.Installed {
		l = append(l, Service{ID: "whatsapp", Name: "WhatsApp proxy", unit: "vpn-panel-whatsapp.service"})
	}
	if _, err := readL2TPProfile(); err == nil {
		l = append(l, Service{ID: "l2tp", Name: "Home LAN (L2TP)", unit: l2tpUnit})
	}
	if c.AdGuard.Installed {
		l = append(l, Service{ID: "adguard", Name: "AdGuard Home", unit: "vpn-panel-adguard.service"})
	}
	return append(l, Service{ID: "panel", Name: "This panel", unit: "vpn-panel.service"})
}

func (m *Metrics) serviceStates(c *Config) []Service {
	m.mu.Lock()
	if m.services != nil && time.Since(m.servicesReadTime) < 4*time.Second {
		defer m.mu.Unlock()
		return m.services
	}
	m.mu.Unlock()

	l := serviceList(c)
	args := []string{"show", "-p", "Id,ActiveState,SubState,ActiveEnterTimestampMonotonic,MemoryCurrent"}
	for _, s := range l {
		args = append(args, s.unit)
	}
	out, _ := run("systemctl", args...)
	up, _ := strconv.ParseFloat(strings.Fields(readTrim("/proc/uptime") + " 0")[0], 64)
	for _, block := range strings.Split(out, "\n\n") {
		p := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			k, v, _ := strings.Cut(line, "=")
			p[k] = v
		}
		for i := range l {
			if l[i].unit != p["Id"] {
				continue
			}
			l[i].State = p["ActiveState"]
			if l[i].ID == "vpn" && l[i].State == "active" && !ifaceUp() {
				l[i].State = "failed"
			}
			if usec, _ := strconv.ParseFloat(p["ActiveEnterTimestampMonotonic"], 64); usec > 0 && l[i].State == "active" {
				l[i].Since = strconv.FormatInt(time.Now().Unix()-int64(up-usec/1e6), 10)
			}
			if v, err := strconv.ParseUint(p["MemoryCurrent"], 10, 64); l[i].ID != "whatsapp" && err == nil && v < 1<<60 {
				l[i].Memory = v
			}
		}
	}
	m.mu.Lock()
	m.services, m.servicesReadTime = l, time.Now()
	m.mu.Unlock()
	return l
}

func (m *Metrics) forgetServices() {
	m.mu.Lock()
	m.services = nil
	m.mu.Unlock()
}
