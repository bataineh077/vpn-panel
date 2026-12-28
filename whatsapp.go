package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
)

func validateWhatsApp(c *Config) error {
	w := c.WhatsApp
	if !w.Installed {
		return nil
	}
	local := []int{w.ChatPort, w.MediaPort, w.MetricsPort, c.Panel.Port}
	public := []int{w.PublicChatPort, w.PublicMediaPort}
	if c.Panel.PublicPort != 0 {
		public = append(public, c.Panel.PublicPort)
	}
	if c.Proxy.Installed {
		local = append(local, c.Proxy.Port)
		public = append(public, c.Proxy.PublicPort)
	}
	for _, ports := range [][]int{local, public} {
		seen := map[int]bool{}
		for _, p := range ports {
			if !validPort(p) || seen[p] {
				return bad(errors.New("the WhatsApp ports must be valid and cannot conflict with each other, Telegram or the panel"))
			}
			seen[p] = true
		}
	}
	return nil
}

func writeWhatsAppEnv(c *Config) error {
	w := c.WhatsApp
	content := fmt.Sprintf("WA_CHAT=%d\nWA_MEDIA=%d\nWA_METRICS=%d\n", w.ChatPort, w.MediaPort, w.MetricsPort)
	return writeFile(filepath.Join(confDir, "whatsapp.env"), []byte(content), 0600)
}

// HAProxy's OpenMetrics endpoint is bound to loopback only. Metrics may not
// be available while the container is starting; never report missing data as zero.
func whatsAppSessions(r io.Reader) *float64 {
	var total float64
	found := false
	s := bufio.NewScanner(io.LimitReader(r, 4<<20))
	for s.Scan() {
		line := s.Text()
		// The "stats" frontend is this very request, not somebody using WhatsApp.
		if !strings.HasPrefix(line, "haproxy_frontend_current_sessions{") || strings.Contains(line, `proxy="stats"`) {
			continue
		}
		i := strings.LastIndexByte(line, ' ')
		if i < 0 {
			continue
		}
		n, err := strconv.ParseFloat(line[i+1:], 64)
		if err == nil && n >= 0 && !math.IsInf(n, 0) {
			total += n
			found = true
		}
	}
	if !found || s.Err() != nil {
		return nil
	}
	return &total
}

func (a *App) apiWhatsApp(w http.ResponseWriter, r *http.Request) (any, error) {
	c := a.snapshot()
	if !c.WhatsApp.Installed {
		return map[string]any{"installed": false}, nil
	}
	state := "unknown"
	for _, svc := range a.metrics.serviceStates(c) {
		if svc.ID == "whatsapp" {
			state = svc.State
			break
		}
	}
	var sessions *float64
	if state == "active" {
		resp, err := statClient.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", c.WhatsApp.MetricsPort))
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				sessions = whatsAppSessions(resp.Body)
			}
		}
	}
	return map[string]any{
		"installed": true, "state": state, "host": c.PublicHost,
		"chat_port": c.WhatsApp.PublicChatPort, "media_port": c.WhatsApp.PublicMediaPort,
		"connections": sessions,
	}, nil
}
