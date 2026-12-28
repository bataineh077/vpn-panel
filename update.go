package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Where releases come from. Test builds replace these with -ldflags -X; there
// is no setting for it, because an update runs as root.
var (
	releasesURL = "https://github.com/bataineh077/vpn-panel/releases"
	sourceURL   = "https://raw.githubusercontent.com/bataineh077/vpn-panel"
)

const (
	updateUnit  = "vpn-panel-update.service"
	updateEvery = 12 * time.Hour
	updateLimit = 15 * time.Minute
)

var releaseTag = regexp.MustCompile(`^v(\d{1,5})\.(\d{1,5})\.(\d{1,5})$`)

func parseTag(s string) (n [3]int, ok bool) {
	m := releaseTag.FindStringSubmatch(s)
	if m == nil {
		return n, false
	}
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	return n, true
}

// baseRelease is the release this source leads to. Raise it with every release.
const baseRelease = "v0.2.0"

// newerRelease says whether latest should be offered to someone who runs
// current. Builds without a release number are only offered releases that are
// at least as new as their source, so an update never goes backwards.
func newerRelease(current, latest string) bool {
	l, ok := parseTag(latest)
	if !ok {
		return false
	}
	c, ok := parseTag(current)
	if !ok {
		if latest == baseRelease {
			return true
		}
		c, _ = parseTag(baseRelease)
	}
	for i := range l {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

// latestRelease asks GitHub for the newest release. It reads the redirect of
// the "latest" page and not the API, because the API allows only 60 requests
// per hour and address, and servers behind a shared address use those up.
func latestRelease(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, "HEAD", releasesURL+"/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "vpn-panel")
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := client.Do(req)
	if err != nil {
		return "", errors.New("GitHub could not be reached")
	}
	r.Body.Close()
	_, tag, _ := strings.Cut(r.Header.Get("Location"), "/releases/tag/")
	if _, ok := parseTag(tag); !ok {
		return "", errors.New("GitHub did not name a newest version")
	}
	return tag, nil
}

// updateStatus is shared through a file, because the update replaces and
// restarts the panel that started it.
type updateStatus struct {
	State    string `json:"state"` // "running", "done" or "failed"
	From     string `json:"from"`
	To       string `json:"to"`
	Started  int64  `json:"started"`
	Finished int64  `json:"finished"`
	Log      string `json:"log,omitempty"` // end of the output, after a failure
}

func updateStatusPath() string { return filepath.Join(dataDir, "update.json") }

func readUpdateStatus() *updateStatus {
	b, err := os.ReadFile(updateStatusPath())
	if err != nil {
		return nil
	}
	var s updateStatus
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	return &s
}

func (s updateStatus) save() error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFile(updateStatusPath(), b, 0o600)
}

// ---- in the panel ----

type updates struct {
	mu      sync.Mutex
	latest  string
	checked time.Time
	err     string
	startMu sync.Mutex
}

func (u *updates) check(ctx context.Context) {
	tag, err := latestRelease(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.checked, u.err = time.Now(), ""
	if err != nil {
		u.err = err.Error() // keep the version found earlier
		return
	}
	u.latest = tag
}

func (u *updates) loop(stop <-chan struct{}) {
	wait := 20 * time.Second // let the VPN and the network settle first
	for {
		t := time.NewTimer(wait)
		select {
		case <-stop:
			t.Stop()
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		u.check(ctx)
		cancel()
		wait = updateEvery
	}
}

// available returns the newer release, or "".
func (u *updates) available() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if newerRelease(version, u.latest) {
		return u.latest
	}
	return ""
}

// Tests replace these two, so that they never start a real update.
var (
	updateActive = func() bool {
		out, _ := run("systemctl", "show", "-p", "ActiveState", "--value", updateUnit)
		s := strings.TrimSpace(out)
		return s == "active" || s == "activating"
	}
	// The update gets its own unit. As a child of the panel it would be
	// stopped together with the panel, halfway through.
	startUpdate = func(tag string) error {
		_, err := run("systemd-run", "--quiet", "--collect", "--unit="+updateUnit, "--description=VPN panel update",
			"--property=RuntimeMaxSec="+strconv.Itoa(int(updateLimit.Seconds())), "/usr/local/bin/vpn-panel", "update", tag)
		return err
	}
)

func (a *App) apiUpdate(w http.ResponseWriter, r *http.Request) (any, error) {
	u := a.updates
	u.mu.Lock()
	latest, checked, problem := u.latest, u.checked, u.err
	u.mu.Unlock()
	var at int64
	if !checked.IsZero() {
		at = checked.Unix()
	}
	st := readUpdateStatus()
	if st != nil && st.State == "running" && !updateActive() {
		// Read again: it may have finished between the two checks.
		if st = readUpdateStatus(); st != nil && st.State == "running" {
			st.State, st.Log = "failed", "The update was interrupted."
		}
	}
	return map[string]any{"current": version, "latest": latest, "available": a.updates.available(), "checked_at": at,
		"error": problem, "last": st, "notes": releasesURL}, nil
}

func (a *App) apiUpdateCheck(w http.ResponseWriter, r *http.Request) (any, error) {
	a.updates.check(r.Context())
	return a.apiUpdate(w, r)
}

func (a *App) apiUpdateStart(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Version string `json:"version"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	a.updates.startMu.Lock()
	defer a.updates.startMu.Unlock()
	// Only the version the panel found itself, never one the browser made up.
	if tag := a.updates.available(); tag == "" || in.Version != tag {
		return nil, httpError{http.StatusConflict, "this version is not available any more. Check for updates again"}
	}
	if updateActive() {
		return nil, httpError{http.StatusConflict, "an update is already running"}
	}
	st := updateStatus{State: "running", From: version, To: in.Version, Started: time.Now().Unix()}
	if err := st.save(); err != nil {
		return nil, err
	}
	a.event(clientIP(r), "Started the update to "+in.Version)
	a.saveState()
	if err := startUpdate(in.Version); err != nil {
		st.State, st.Finished, st.Log = "failed", time.Now().Unix(), err.Error()
		st.save()
		return nil, fmt.Errorf("the update could not be started: %w", err)
	}
	return done, nil
}

// ---- vpn-panel update ----

// tail keeps the end of what is written to it.
type tail struct {
	mu sync.Mutex
	b  []byte
}

const tailSize = 6000

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if n := len(t.b) - tailSize; n > 0 {
		t.b = bytes.Clone(t.b[n:])
	}
	return len(p), nil
}

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(strings.ToValidUTF8(ansi.ReplaceAllString(string(t.b), ""), ""))
}

// keepFlags leaves out what this server was installed without. The installer
// would add those parts otherwise.
func keepFlags(c *Config) []string {
	var f []string
	if !c.Proxy.Installed {
		f = append(f, "--no-proxy")
	}
	if !c.AdGuard.Installed {
		f = append(f, "--no-adguard")
	}
	return f
}

// saved holds the files that are put back if an update fails.
type saved map[string][]byte

var updateFiles = map[string]os.FileMode{
	"/usr/local/bin/vpn-panel":              0o755,
	"/etc/systemd/system/vpn-panel.service": 0o644,
}

func saveFiles() (saved, error) {
	s := saved{}
	for f := range updateFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		s[f] = b
	}
	b, err := os.ReadFile(configPath())
	s[configPath()] = b
	return s, err
}

// putBack restores what changed and says whether anything did.
func (s saved) putBack() (bool, error) {
	changed := false
	for f, old := range s {
		if now, err := os.ReadFile(f); err == nil && bytes.Equal(now, old) {
			continue
		}
		mode, ok := updateFiles[f]
		if !ok {
			mode = 0o600
		}
		if err := writeFile(f, old, mode); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

func download(ctx context.Context, url string, w io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "vpn-panel")
	r, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, r.Status)
	}
	_, err = io.Copy(w, io.LimitReader(r.Body, 4<<20))
	return err
}

// update installs a release with the installer that belongs to it.
func update(args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("run this as root")
	}
	c, err := loadConfig()
	if err != nil {
		return fmt.Errorf("install vpn-panel first: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), updateLimit)
	defer cancel()
	var tag string
	switch len(args) {
	case 0:
		if tag, err = latestRelease(ctx); err != nil {
			return err
		}
		if !newerRelease(version, tag) {
			fmt.Printf("%s is already the newest version.\n", version)
			return nil
		}
	case 1:
		if tag = args[0]; !releaseTag.MatchString(tag) {
			return errors.New("the version must look like v1.2.3")
		}
	default:
		return errors.New("usage: vpn-panel update [VERSION]")
	}

	st := updateStatus{State: "running", From: version, To: tag, Started: time.Now().Unix()}
	if err := st.save(); err != nil {
		return err
	}
	var out tail
	err = runUpdate(ctx, tag, keepFlags(c), io.MultiWriter(os.Stdout, &out))
	st.State, st.Finished = "done", time.Now().Unix()
	if err != nil {
		st.State, st.Log = "failed", strings.TrimSpace(out.String()+"\n"+err.Error())
	}
	if serr := st.save(); serr != nil {
		log.Print(serr)
	}
	return err
}

func runUpdate(ctx context.Context, tag string, flags []string, out io.Writer) error {
	old, err := saveFiles()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "vpn-panel-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	script := filepath.Join(dir, "install.sh")
	f, err := os.OpenFile(script, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = download(ctx, sourceURL+"/"+tag+"/install.sh", f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("the installer could not be downloaded: %w", err)
	}

	cmd := exec.CommandContext(ctx, "bash", append([]string{script, "--version", tag}, flags...)...)
	cmd.Stdout, cmd.Stderr = out, out
	err = cmd.Run()
	if err == nil {
		return nil
	}
	changed, perr := old.putBack()
	if perr != nil {
		return fmt.Errorf("the update failed (%w) and the previous version could not be put back: %v", err, perr)
	}
	if !changed {
		return errors.New("the update failed before anything was changed")
	}
	run("systemctl", "daemon-reload")
	restartPanel()
	return errors.New("the update failed, so the previous panel was put back")
}
