package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewerRelease(t *testing.T) {
	for _, x := range []struct {
		current, latest string
		want            bool
	}{
		{"v0.1.0", "v0.2.0", true}, {"v0.2.0", "v0.2.0", false}, {"v0.10.0", "v0.9.9", false},
		{"v0.9.9", "v0.10.0", true}, {"v1.0.0", "v0.9.0", false}, {"dev", "v0.1.0", false},
		{"panel-update-20261228-2", baseRelease, true}, {"panel-update-20261228-2", "v9.0.0", true},
		{"v0.1.0", "", false}, {"v0.1.0", "v0.2.0;id", false}, {"v0.1.0", "v0.2.0-rc1", false}, {"v0.1.0", "../v0.2.0", false},
	} {
		if got := newerRelease(x.current, x.latest); got != x.want {
			t.Errorf("%s -> %s: %v", x.current, x.latest, got)
		}
	}
}

func TestLatestRelease(t *testing.T) {
	target := "/releases/tag/v1.2.3"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", target)
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	old := releasesURL
	defer func() { releasesURL = old }()
	releasesURL = srv.URL + "/releases"
	if tag, err := latestRelease(context.Background()); err != nil || tag != "v1.2.3" {
		t.Fatal(tag, err)
	}
	for _, target = range []string{"/releases", "/releases/tag/nightly", "/releases/tag/v1.2.3/../x"} {
		if tag, err := latestRelease(context.Background()); err == nil {
			t.Errorf("%s was accepted as %q", target, tag)
		}
	}
}

func TestUpdateAPI(t *testing.T) {
	offlineVPN(t)
	a := newApp(testConfig(t))
	oldVersion, oldActive, oldStart := version, updateActive, startUpdate
	t.Cleanup(func() { version, updateActive, startUpdate = oldVersion, oldActive, oldStart })
	version = "v0.2.0"
	active, started, startErr := false, "", error(nil)
	updateActive = func() bool { return active }
	startUpdate = func(tag string) error { started = tag; return startErr }
	h := a.routes()
	for _, p := range [][2]string{{"GET", "/api/update"}, {"POST", "/api/update"}, {"POST", "/api/update/check"}} {
		if w := req(h, p[0], p[1], "{}", nil); w.Code != 401 {
			t.Errorf("%s without login: %d", p[1], w.Code)
		}
	}
	ck := req(h, "POST", "/api/login", `{"username":"admin","password":"correct horse"}`, nil).Result().Cookies()[0]

	post := func(v string) int { return req(h, "POST", "/api/update", `{"version":"`+v+`"}`, ck).Code }
	if post("v0.3.0") != 409 {
		t.Fatal("updated although nothing newer is known")
	}
	a.updates.latest, a.updates.checked = "v0.3.0", time.Now()
	if post("v0.4.0") != 409 || post("v0.1.0") != 409 || started != "" {
		t.Fatal("the browser could choose the version")
	}
	active = true
	if post("v0.3.0") != 409 || started != "" {
		t.Fatal("two updates at once")
	}
	active = false
	if post("v0.3.0") != 200 || started != "v0.3.0" {
		t.Fatal("update did not start", started)
	}
	if s := readUpdateStatus(); s == nil || s.State != "running" || s.To != "v0.3.0" || s.From != "v0.2.0" {
		t.Fatalf("%+v", s)
	}
	active = true
	if b := req(h, "GET", "/api/update", "", ck).Body.String(); !strings.Contains(b, `"state":"running"`) || !strings.Contains(b, `"available":"v0.3.0"`) {
		t.Fatal(b)
	}
	active = false // it died without a word
	if b := req(h, "GET", "/api/update", "", ck).Body.String(); !strings.Contains(b, `"state":"failed"`) {
		t.Fatal(b)
	}
	startErr = errors.New("no")
	if post("v0.3.0") != 500 || readUpdateStatus().State != "failed" {
		t.Fatal("a failed start is not reported")
	}
}

func TestUpdatePutBack(t *testing.T) {
	d := t.TempDir()
	same, changed := filepath.Join(d, "same"), filepath.Join(d, "changed")
	os.WriteFile(same, []byte("a"), 0o600)
	os.WriteFile(changed, []byte("new"), 0o600)
	if did, err := (saved{same: []byte("a")}).putBack(); did || err != nil {
		t.Fatal("nothing changed, but files were written", err)
	}
	if did, err := (saved{same: []byte("a"), changed: []byte("old")}).putBack(); !did || err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(changed); string(b) != "old" {
		t.Fatal(string(b))
	}
}

func TestTail(t *testing.T) {
	var x tail
	x.Write([]byte(strings.Repeat("a", tailSize)))
	x.Write([]byte("\x1b[31mError:\x1b[0m end\n"))
	if s := x.String(); len(s) > tailSize || !strings.HasSuffix(s, "aError: end") {
		t.Fatal(s[len(s)-40:])
	}
}

func TestKeepFlags(t *testing.T) {
	c := testConfig(t)
	c.Proxy.Installed, c.AdGuard.Installed = false, true
	if f := strings.Join(keepFlags(c), " "); f != "--no-proxy" {
		t.Fatal(f)
	}
}
