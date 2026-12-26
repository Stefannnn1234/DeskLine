package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"embed"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The server version's web page: HTTPS on the local network, behind a password.

//go:embed ui/login.html
var loginPage []byte

//go:embed ui/novnc
var novncFS embed.FS

const lanPort = 47616

func hashPassword(pw, salt string) string {
	k, err := pbkdf2.Key(sha256.New, pw, []byte(salt), 300000, 32)
	if err != nil {
		panic(err)
	}
	return hex.EncodeToString(k)
}

func (c *config) setPassword(pw string) error {
	c.WebSalt = token(16)
	c.WebHash = hashPassword(pw, c.WebSalt)
	return c.save()
}

type lanAuth struct {
	mu       sync.Mutex
	sessions map[string]time.Time
	fails    int
	until    time.Time
}

func (a *lanAuth) valid(r *http.Request) bool {
	c, err := r.Cookie("deskline")
	if err != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.sessions[c.Value]
	return ok && time.Now().Before(exp)
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	a := &s.auth
	a.mu.Lock()
	defer a.mu.Unlock() // one attempt at a time
	if time.Now().Before(a.until) {
		http.Error(w, "Too many tries. Wait a minute and try again.", http.StatusTooManyRequests)
		return
	}
	pw, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	var salt, want string
	s.e.ask(func() { salt, want = s.e.cfg.WebSalt, s.e.cfg.WebHash })
	if want == "" || subtle.ConstantTimeCompare([]byte(hashPassword(string(pw), salt)), []byte(want)) != 1 {
		if a.fails++; a.fails >= 8 {
			a.fails, a.until = 0, time.Now().Add(time.Minute)
		}
		http.Error(w, "Wrong password", http.StatusUnauthorized)
		return
	}
	a.fails = 0
	for k, exp := range a.sessions {
		if time.Now().After(exp) {
			delete(a.sessions, k)
		}
	}
	t := token(32)
	a.sessions[t] = time.Now().Add(30 * 24 * time.Hour)
	http.SetCookie(w, &http.Cookie{Name: "deskline", Value: t, Path: "/", MaxAge: 30 * 86400, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

func (s *server) lanHandler() http.Handler {
	mux := http.NewServeMux()
	s.routes(mux)
	novnc, _ := fs.Sub(novncFS, "ui/novnc")
	mux.Handle("GET /novnc/", http.StripPrefix("/novnc/", http.FileServerFS(novnc)))
	mux.HandleFunc("GET /screen", s.screen)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		if r.Method == "POST" && r.Header.Get("X-DeskLine") == "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method == "POST" && r.URL.Path == "/login" {
			s.login(w, r)
			return
		}
		// The companion has its own pairing, separate from the page's password.
		if r.Method == "POST" && r.URL.Path == "/pair" {
			s.pair(w, r)
			return
		}
		if r.Method == "GET" && r.URL.Path == "/pc" {
			s.pcLink(w, r)
			return
		}
		if !s.auth.valid(r) {
			if r.URL.Path == "/" {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Write(loginPage)
				return
			}
			http.Error(w, "sign in", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// screen carries the server browser's display to the web page.
func (s *server) screen(w http.ResponseWriter, r *http.Request) {
	if o, err := url.Parse(r.Header.Get("Origin")); err != nil || o.Host != r.Host {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	v, err := net.Dial("unix", filepath.Join(s.e.cfg.dir, "screen.sock"))
	if err != nil {
		http.Error(w, "The browser is still starting", http.StatusServiceUnavailable)
		return
	}
	defer v.Close()
	c, err := wsUpgrade(w, r)
	if err != nil {
		return
	}
	defer c.close()
	go func() {
		defer c.close()
		b := make([]byte, 32768)
		for {
			n, err := v.Read(b)
			if err != nil {
				return
			}
			c.write(2, b[:n])
		}
	}()
	for {
		_, b, err := c.read()
		if err != nil {
			return
		}
		if _, err := v.Write(b); err != nil {
			return
		}
	}
}

// certificate loads or creates the self-signed certificate for the web page.
func certificate(dir string) (tls.Certificate, error) {
	cf, kf := filepath.Join(dir, "web.crt"), filepath.Join(dir, "web.key")
	if c, err := tls.LoadX509KeyPair(cf, kf); err == nil {
		return c, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	host, _ := os.Hostname()
	sn, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	t := &x509.Certificate{SerialNumber: sn, Subject: pkix.Name{CommonName: "DeskLine on " + host}, NotBefore: time.Now().Add(-24 * time.Hour),
		NotAfter: time.Now().AddDate(10, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{host, "localhost"}}
	for _, ip := range lanIPs() {
		t.IPAddresses = append(t.IPAddresses, net.ParseIP(ip))
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	if err := os.WriteFile(kf, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(cf, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, err
	}
	return tls.LoadX509KeyPair(cf, kf)
}

func (s *server) serveLAN() error {
	cert, err := certificate(s.e.cfg.dir)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", lanPort))
	if err != nil {
		return err
	}
	// HTTP/1.1 only: the screen viewer needs plain WebSockets.
	tl := tls.NewListener(privateOnly{ln}, &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12})
	h := &http.Server{Handler: s.lanHandler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	return h.Serve(tl)
}

// privateOnly drops connections that don't come from the local network.
type privateOnly struct{ net.Listener }

func (p privateOnly) Accept() (net.Conn, error) {
	for {
		c, err := p.Listener.Accept()
		if err != nil {
			return nil, err
		}
		ip := c.RemoteAddr().(*net.TCPAddr).IP
		if trusted(ip) {
			return c, nil
		}
		c.Close()
	}
}

// trusted reports whether an address is on the local network, a private VPN
// such as Tailscale (100.64.0.0/10), or this computer itself.
func trusted(ip net.IP) bool {
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return true
	}
	if v := ip.To4(); v != nil && v[0] == 100 && v[1]&0xc0 == 64 {
		return true
	}
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}
