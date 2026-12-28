package main

import (
	"encoding/hex"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	cookieName  = "__Host-vpnpanel"
	sessionIdle = 24 * time.Hour
	maxFails    = 5
	lockTime    = 10 * time.Minute
)

type session struct{ seen time.Time }

type fail struct {
	n     int
	until time.Time
}

type auth struct {
	mu       sync.Mutex
	sessions map[string]*session
	fails    map[string]*fail
	slots    chan struct{} // password checks are slow on purpose, so few at once
}

func newAuth() *auth {
	return &auth{sessions: map[string]*session{}, fails: map[string]*fail{}, slots: make(chan struct{}, 2)}
}

func hashPassword(p string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(p), 11)
	return string(b), err
}

func checkPassword(hash, p string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(p)) == nil
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// take registers an attempt before the password is checked, so that many
// attempts sent at the same moment are counted too. ok is false while the
// address is locked out.
func (a *auth) take(ip string, now time.Time) (ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.fails) > 5000 {
		for k, f := range a.fails {
			if now.After(f.until) {
				delete(a.fails, k)
			}
		}
	}
	f := a.fails[ip]
	if f == nil || now.After(f.until) {
		f = &fail{}
		a.fails[ip] = f
	}
	if f.n >= maxFails {
		return false
	}
	f.n++
	f.until = now.Add(lockTime)
	return true
}

func (a *auth) clear(ip string) {
	a.mu.Lock()
	delete(a.fails, ip)
	a.mu.Unlock()
}

func (a *auth) login(w http.ResponseWriter) {
	token := hex.EncodeToString(randBytes(32))
	a.mu.Lock()
	for k, s := range a.sessions {
		if time.Since(s.seen) > sessionIdle {
			delete(a.sessions, k)
		}
	}
	a.sessions[token] = &session{time.Now()}
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int((7 * 24 * time.Hour).Seconds())})
}

func (a *auth) valid(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[c.Value]
	if s == nil || time.Since(s.seen) > sessionIdle {
		return false
	}
	s.seen = time.Now()
	return true
}

func (a *auth) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

// logoutAll ends every session, used after a password change.
func (a *auth) logoutAll() {
	a.mu.Lock()
	a.sessions = map[string]*session{}
	a.mu.Unlock()
}
