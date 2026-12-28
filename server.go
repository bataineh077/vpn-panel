package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func certPaths() (cert, key string) {
	return filepath.Join(confDir, "tls.crt"), filepath.Join(confDir, "tls.key")
}

// ensureCert makes a self-signed certificate if there is none. Certificates
// that somebody else put there are left alone.
func ensureCert(c *Config) error {
	certFile, keyFile := certPaths()
	if pair, err := tls.LoadX509KeyPair(certFile, keyFile); err == nil {
		leaf := pair.Leaf
		ours := len(leaf.Subject.Organization) == 1 && leaf.Subject.Organization[0] == "vpn-panel self-signed"
		if !ours || time.Until(leaf.NotAfter) > 30*24*time.Hour {
			return nil
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	t := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "VPN panel", Organization: []string{"vpn-panel self-signed"}},
		NotBefore:    time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(0, 0, 820),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP(c.gateway())},
	}
	if ip := net.ParseIP(c.PublicHost); ip != nil {
		t.IPAddresses = append(t.IPAddresses, ip)
	} else {
		t.DNSNames = append(t.DNSNames, c.PublicHost)
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err := writeFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return err
	}
	return writeFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

func certFingerprint() string {
	f, _ := certPaths()
	b, err := os.ReadFile(f)
	if err != nil {
		return ""
	}
	p, _ := pem.Decode(b)
	if p == nil {
		return ""
	}
	return fmt.Sprintf("%X", sha256.Sum256(p.Bytes))
}

// sniffListener lets people type the address without "https://": a plain
// HTTP request gets a redirect and not a confusing error.
type sniffListener struct{ net.Listener }

func (l sniffListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &sniffConn{Conn: c}, nil
}

type sniffConn struct {
	net.Conn
	checked bool
}

func (c *sniffConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if c.checked || n == 0 {
		return n, err
	}
	c.checked = true
	if b[0] < 'A' || b[0] > 'Z' { // a TLS connection starts with byte 0x16
		return n, err
	}
	c.Conn.SetDeadline(time.Now().Add(5 * time.Second))
	r, perr := http.ReadRequest(bufio.NewReader(io.LimitReader(io.MultiReader(bytes.NewReader(bytes.Clone(b[:n])), c.Conn), 8192)))
	if perr == nil && r.Host != "" {
		resp := &http.Response{StatusCode: http.StatusTemporaryRedirect, ProtoMajor: 1, ProtoMinor: 1, Close: true,
			Header: http.Header{"Location": {"https://" + r.Host + r.URL.RequestURI()}}}
		resp.Write(c.Conn)
	}
	c.Conn.Close()
	return 0, io.EOF
}

func serve() error {
	c, err := loadConfig()
	if err != nil {
		return err
	}
	if err := ensureCert(c); err != nil {
		return err
	}
	a := newApp(c)
	certFile, keyFile := certPaths()
	srv := &http.Server{
		Handler:           a.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    32 << 10,
		ErrorLog:          log.New(io.Discard, "", 0), // mostly scanners failing the handshake
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", c.Panel.Port))
	if err != nil {
		return err
	}
	stop, finished := make(chan struct{}), make(chan struct{})
	go func() { a.loop(stop); close(finished) }()
	go a.updates.loop(stop)
	if c.AdGuard.Installed {
		go func() {
			for range 12 { // AdGuard Home may still be starting
				a.applyMu.Lock()
				err := a.agh.syncNames(a.snapshot())
				a.applyMu.Unlock()
				if err == nil {
					return
				}
				time.Sleep(5 * time.Second)
			}
		}()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- srv.ServeTLS(sniffListener{ln}, certFile, keyFile) }()
	log.Printf("panel %s listening on port %d", version, c.Panel.Port)
	select {
	case err = <-errc:
	case <-ctx.Done():
		sc, done := context.WithTimeout(context.Background(), 5*time.Second)
		srv.Shutdown(sc)
		done()
		err = nil
	}
	close(stop)
	<-finished
	return err
}
