package unidash

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// serverTLS loads the server's key and self-signed certificate from dir, creating them on first
// start. When the machine gains a name or address the certificate is reissued with the same key,
// so agents, which pin the key, keep trusting it. It returns the pin for agents.
func serverTLS(dir string) (*tls.Config, string, error) {
	keyPath, certPath := filepath.Join(dir, "tls.key"), filepath.Join(dir, "tls.crt")
	var key *ecdsa.PrivateKey
	if b, err := os.ReadFile(keyPath); err == nil {
		blk, _ := pem.Decode(b)
		if blk == nil {
			return nil, "", fmt.Errorf("%s: not a PEM key", keyPath)
		}
		k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
		if key, _ = k.(*ecdsa.PrivateKey); err != nil || key == nil {
			return nil, "", fmt.Errorf("%s: not an ECDSA key: %v", keyPath, err)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return nil, "", err
		}
		der, _ := x509.MarshalPKCS8PrivateKey(key)
		if err := writeAtomic(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
			return nil, "", err
		}
		os.Remove(certPath) // belonged to another key
	} else {
		return nil, "", err
	}

	names, ips := localNames()
	var cert *x509.Certificate
	if b, err := os.ReadFile(certPath); err == nil {
		if blk, _ := pem.Decode(b); blk != nil {
			cert, _ = x509.ParseCertificate(blk.Bytes)
		}
	}
	if cert != nil {
		if pub, ok := cert.PublicKey.(*ecdsa.PublicKey); !ok || !pub.Equal(&key.PublicKey) {
			cert = nil
		}
	}
	if cert != nil { // keep old names, so an address that comes and goes doesn't reissue it every time
		names, ips = addNames(cert.DNSNames, cert.IPAddresses, names, ips)
	}
	if cert == nil || len(names) > len(cert.DNSNames) || len(ips) > len(cert.IPAddresses) {
		var err error
		if cert, err = issueCert(certPath, key, names, ips); err != nil {
			return nil, "", err
		}
	}
	tc := tls.Certificate{Certificate: [][]byte{cert.Raw}, PrivateKey: key, Leaf: cert}
	return &tls.Config{Certificates: []tls.Certificate{tc}, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}, keyPin(cert), nil
}

func issueCert(path string, key *ecdsa.PrivateKey, names []string, ips []net.IP) (*x509.Certificate, error) {
	host, _ := os.Hostname()
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "UniDash on " + host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     names,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// addNames returns the old names and addresses followed by the new ones they lack.
func addNames(names []string, ips []net.IP, newNames []string, newIPs []net.IP) ([]string, []net.IP) {
	names, ips = slices.Clone(names), slices.Clone(ips)
	for _, n := range newNames {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	for _, ip := range newIPs {
		if !slices.ContainsFunc(ips, ip.Equal) {
			ips = append(ips, ip)
		}
	}
	return names, ips
}

// localNames returns the names and addresses this machine can be reached by.
func localNames() ([]string, []net.IP) {
	names := []string{"localhost"}
	if host, err := os.Hostname(); err == nil && host != "" {
		names = append(names, host)
		if !strings.Contains(host, ".") {
			names = append(names, host+".local")
		}
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			ips = append(ips, n.IP)
		}
	}
	return names, ips
}

// keyPin identifies a certificate's public key: "sha256/" and the base64 SHA-256 of the key.
func keyPin(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return "sha256/" + base64.StdEncoding.EncodeToString(sum[:])
}

// pinnedTLS trusts only a server whose key matches pin, whatever its certificate says.
func pinnedTLS(pin string) *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, // the server's certificate is self-signed: the pin check below replaces the usual one
		MinVersion:         tls.VersionTLS12,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) > 0 && keyPin(cs.PeerCertificates[0]) == pin {
				return nil
			}
			return errors.New("the server's key doesn't match the pinned one (UNIDASH_PIN): this may not be your server")
		},
	}
}

// moduleProxy gives an agent's modules a plain-HTTP address on this machine that forwards to the
// HTTPS server over the agent's checked connection, so their scripts don't need the certificate.
// With several server addresses, it forwards to the one the agent uses at the time.
func (a *agent) moduleProxy() (string, error) {
	for _, t := range a.targets {
		if _, err := url.Parse(t.url); err != nil {
			return "", err
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			u, _ := url.Parse(a.target().url)
			r.SetURL(u)
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) { return a.target().client.Transport.RoundTrip(r) }),
	}}
	go srv.Serve(ln)
	go func() {
		<-a.ctx.Done()
		srv.Close()
	}()
	return "http://" + ln.Addr().String(), nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// mixedListener serves HTTPS and, on the same port, plain HTTP for agents installed before the
// server had HTTPS: the server sends them its pin and they move over (see agent.moveToHTTPS).
type mixedListener struct {
	net.Listener
	cfg   *tls.Config
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
	err   error // why accepting stopped, set before done closes
}

func newMixedListener(ln net.Listener, cfg *tls.Config) *mixedListener {
	l := &mixedListener{Listener: ln, cfg: cfg, conns: make(chan net.Conn), done: make(chan struct{})}
	go l.loop()
	return l
}

func (l *mixedListener) loop() {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			l.stop(err)
			return
		}
		go func() { // the first byte of a TLS connection is 0x16, a handshake record
			c.SetReadDeadline(time.Now().Add(10 * time.Second))
			br := bufio.NewReader(c)
			first, err := br.Peek(1)
			c.SetReadDeadline(time.Time{})
			if err != nil {
				c.Close()
				return
			}
			var conn net.Conn = &peekedConn{c, br}
			if first[0] == 0x16 {
				conn = tls.Server(conn, l.cfg)
			}
			select {
			case l.conns <- conn:
			case <-l.done:
				c.Close()
			}
		}()
	}
}

func (l *mixedListener) stop(err error) {
	l.once.Do(func() {
		l.err = err
		close(l.done)
	})
}

func (l *mixedListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, l.err
	}
}

func (l *mixedListener) Close() error {
	l.stop(net.ErrClosed)
	return l.Listener.Close()
}

// peekedConn reads first what was peeked at.
type peekedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *peekedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// httpsOnly lets plain-HTTP requests through only for the agent API, and sends browsers to HTTPS.
func httpsOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.TLS != nil || strings.HasPrefix(r.URL.Path, "/api/agent/"):
			next.ServeHTTP(w, r)
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusFound)
		default:
			http.Error(w, "use https://", http.StatusForbidden)
		}
	})
}
