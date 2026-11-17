package unidash

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServerTLS(t *testing.T) {
	dir := t.TempDir()
	_, pin, err := serverTLS(dir)
	if err != nil || !strings.HasPrefix(pin, "sha256/") {
		t.Fatalf("pin %q, %v", pin, err)
	}
	certPath := filepath.Join(dir, "tls.crt")
	first, _ := os.ReadFile(certPath)
	if _, again, _ := serverTLS(dir); again != pin {
		t.Fatal("the pin should stay the same across starts")
	}
	if b, _ := os.ReadFile(certPath); !bytes.Equal(b, first) {
		t.Fatal("the certificate should only be reissued when names change")
	}

	// a certificate missing this machine's addresses is reissued for the same key
	b, _ := os.ReadFile(filepath.Join(dir, "tls.key"))
	blk, _ := pem.Decode(b)
	k, _ := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if _, err := issueCert(certPath, k.(*ecdsa.PrivateKey), []string{"old-name"}, nil); err != nil {
		t.Fatal(err)
	}
	cfg, again, err := serverTLS(dir)
	leaf := cfg.Certificates[0].Leaf
	if err != nil || again != pin || leaf.DNSNames[0] != "old-name" || len(leaf.IPAddresses) < 2 {
		t.Fatalf("reissue should keep the key and old names and add addresses: %v %v %v %v", err, again == pin, leaf.DNSNames, leaf.IPAddresses)
	}
}

func TestAgentOverTLS(t *testing.T) {
	g := newRigWith(t, nil, true)
	old := agentClient.Transport.(*http.Transport).TLSClientConfig
	t.Cleanup(func() { agentClient.Transport.(*http.Transport).TLSClientConfig = old })

	agentClient.Transport.(*http.Transport).TLSClientConfig = pinnedTLS("sha256/not-the-right-one")
	if _, err := agentClient.Get(g.url + "/api/me"); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("a wrong pin should refuse the server: %v", err)
	}
	agentClient.Transport.(*http.Transport).TLSClientConfig = pinnedTLS(g.pin)
	agentClient.Transport.(*http.Transport).CloseIdleConnections()
	a := g.agent()
	g.waitTLS(t, "pc/probe")

	// modules reach the server through the agent's plain-HTTP proxy on loopback
	var url string
	for _, e := range a.env {
		if v, ok := strings.CutPrefix(e, "UNIDASH_URL="); ok {
			url = v
		}
	}
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatalf("modules should get the local proxy, got %q", url)
	}
	req, _ := http.NewRequest("GET", url+"/api/feeds/pc/probe", nil)
	req.Header.Set("Authorization", "Bearer pc-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"role":"agent"`) {
		t.Fatalf("proxy: %s %s", resp.Status, body)
	}
}

// waitTLS waits for an agent feed's data, reading it with the pinned client.
func (g *rig) waitTLS(t *testing.T, id string) {
	t.Helper()
	for i := 0; i < 500; i++ {
		req, _ := http.NewRequest("GET", g.url+"/api/feeds/"+id, nil)
		req.Header.Set("Authorization", "Bearer "+g.s.internal)
		if resp, err := agentClient.Do(req); err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if strings.Contains(string(b), `"role":"agent"`) {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no data from %s over HTTPS", id)
}

func TestMoveToHTTPS(t *testing.T) {
	g := newRig(t, nil)
	cfg, pin, err := serverTLS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.s.pin = pin
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	srv := &http.Server{Handler: httpsOnly(g.s.handler()), TLSConfig: cfg}
	go srv.Serve(newMixedListener(ln, cfg))
	t.Cleanup(func() { srv.Close() })
	plain, secure := "http://"+ln.Addr().String(), "https://"+ln.Addr().String()

	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := noFollow.Get(plain + "/d/home"); err != nil || resp.StatusCode != 302 || resp.Header.Get("Location") != secure+"/d/home" {
		t.Fatalf("browsers on plain HTTP should be sent to HTTPS: %v %v", resp, err)
	}
	if resp, err := http.Post(plain+"/api/login", "application/json", strings.NewReader("{}")); err != nil || resp.StatusCode != 403 {
		t.Fatalf("plain HTTP should only serve agents: %v %v", resp, err)
	}
	pinned := &http.Client{Transport: &http.Transport{TLSClientConfig: pinnedTLS(pin)}}
	if resp, err := pinned.Get(secure + "/api/me"); err != nil || resp.StatusCode != 200 || resp.TLS == nil {
		t.Fatalf("HTTPS on the same port: %v %v", resp, err)
	}

	dir := t.TempDir()
	t.Setenv("STATE_DIRECTORY", dir)
	bad := newAgent(g.ctx, plain, "pc-token", nil)
	bad.restart = func() { t.Error("a wrong pin must not move the agent") }
	bad.moveToHTTPS("sha256/wrong")
	if _, err := os.Stat(filepath.Join(dir, "server.json")); err == nil {
		t.Fatal("a wrong pin must not be remembered")
	}

	a := newAgent(g.ctx, plain, "pc-token", loadModules(g.mods))
	moved := make(chan bool, 1)
	a.restart = func() { moved <- true }
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		a.run()
	}()
	select {
	case <-moved:
	case <-time.After(10 * time.Second):
		t.Fatal("an agent on plain HTTP should move to HTTPS")
	}
	if url, p := loadSavedServer(plain); url != secure || p != pin {
		t.Fatalf("saved %q %q", url, p)
	}
	if url, p := loadSavedServer("http://elsewhere:8080"); url != "http://elsewhere:8080" || p != "" {
		t.Fatalf("a different configured address should ignore the saved move: %q %q", url, p)
	}
}
