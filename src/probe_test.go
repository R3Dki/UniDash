package unidash

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func testProber() *prober {
	return newProber(context.Background(), io.Discard, map[string]string{"token": "s3cret"}, 0)
}

// probeOnce runs the single check in text once.
func probeOnce(t *testing.T, p *prober, text string) probeResult {
	t.Helper()
	checks, err := parseChecks(text, 0)
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return p.run(context.Background(), checks[0])
}

func TestProbeHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			fmt.Fprint(w, "all good, version 42")
		case "/post":
			body, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || r.Header.Get("X-Key") != "s3cret" || string(body) != "hi" {
				w.WriteHeader(400)
			}
			fmt.Fprint(w, "posted")
		case "/moved":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		default:
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	p := testProber()
	for _, c := range []struct {
		check  string
		up     int
		status int
		err    string
	}{
		{`{"name": "a", "url": "URL/ok", "match": "good", "regex": "version \\d+"}`, 1, 200, ""},
		{`{"name": "a", "url": "URL/ok", "match": "bad"}`, 0, 200, `doesn't contain "bad"`},
		{`{"name": "a", "url": "URL/ok", "regex": "^nope"}`, 0, 200, "doesn't match"},
		{`{"name": "a", "url": "URL/post", "method": "post", "body": "hi", "headers": {"X-Key": "${token}"}, "status": 200}`, 1, 200, ""},
		{`{"name": "a", "url": "URL/moved"}`, 1, 200, ""},
		{`{"name": "a", "url": "URL/moved", "redirects": 0, "status": "3xx"}`, 1, 302, ""},
		{`{"name": "a", "url": "URL/loop", "redirects": 2}`, 0, 0, "more than 2 redirects"},
		{`{"name": "a", "url": "URL/fail"}`, 0, 503, "status 503, expected 200-399"},
		{`{"name": "a", "url": "URL/fail", "status": "200,503"}`, 1, 503, ""},
		{`{"name": "a", "url": "http://127.0.0.1:1/"}`, 0, 0, "refused"},
	} {
		r := probeOnce(t, p, "["+strings.ReplaceAll(c.check, "URL", srv.URL)+"]")
		if r.Up != c.up || r.Status != c.status || !strings.Contains(r.Error, c.err) || c.err == "" && r.Error != "" {
			t.Errorf("%s: got up %d, status %d, error %q", c.check, r.Up, r.Status, r.Error)
		}
	}
	r := probeOnce(t, p, `site: `+srv.URL+`/ok`)
	if r.Up != 1 || r.Connect <= 0 || r.TTFB <= 0 || r.Duration < r.TTFB || r.TLS != 0 || r.DaysLeft != nil || r.Type != "http" || r.Target != srv.URL+"/ok" {
		t.Errorf("phases: %+v", r)
	}
	r = probeOnce(t, p, `site: http://unidash-probe.invalid/`)
	if r.Up != 0 || r.DNS <= 0 && !strings.Contains(r.Error, "no such host") {
		t.Errorf("an unknown host: %+v", r)
	}
}

func TestProbeTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer srv.Close()
	defer func() { probeRoots = nil }()
	host := srv.Listener.Addr().String()
	p := testProber()
	if r := probeOnce(t, p, `site: `+srv.URL); r.Up != 0 || !strings.Contains(r.Error, "certificate") {
		t.Errorf("an unknown authority passed: %+v", r)
	}
	if r := probeOnce(t, p, `[{"name": "site", "url": "`+srv.URL+`", "insecure": true}]`); r.Up != 1 || r.DaysLeft == nil || *r.DaysLeft < 365 || r.TLS <= 0 {
		t.Errorf("insecure: %+v", r)
	}
	if r := probeOnce(t, p, `cert: cert `+host); r.Up != 0 || r.DaysLeft == nil || !strings.Contains(r.Error, "certificate") {
		t.Errorf("cert with an unknown authority: %+v", r)
	}
	probeRoots = x509.NewCertPool()
	probeRoots.AddCert(srv.Certificate())
	if r := probeOnce(t, p, `site: `+srv.URL); r.Up != 1 || r.DaysLeft == nil || r.TLS <= 0 {
		t.Errorf("verified: %+v", r)
	}
	if r := probeOnce(t, p, `cert: cert `+host); r.Up != 1 || r.DaysLeft == nil || *r.DaysLeft < 365 {
		t.Errorf("cert: %+v", r)
	}
	if r := probeOnce(t, p, `[{"name": "cert", "type": "cert", "host": "`+host+`", "days": 1000000}]`); r.Up != 0 || !strings.Contains(r.Error, "fewer than 1e+06") {
		t.Errorf("cert expiring too soon passed: %+v", r)
	}
	_, port, _ := net.SplitHostPort(host)
	if r := probeOnce(t, p, `cert: cert localhost:`+port); r.Up != 0 || !strings.Contains(r.Error, "localhost") {
		t.Errorf("cert for another name passed: %+v", r) // httptest's is for 127.0.0.1 and example.com
	}
}

func TestProbeSteps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login" && r.Method == "POST":
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "abc"})
			fmt.Fprint(w, `{"data": {"token": "t-1", "items": [{"id": 7}]}}`)
		case r.URL.Path == "/me":
			if c, err := r.Cookie("sid"); err != nil || c.Value != "abc" || r.Header.Get("Authorization") != "Bearer t-1" {
				w.WriteHeader(401)
				return
			}
			w.Header().Set("X-User", "tony")
			fmt.Fprint(w, "id 7")
		case r.URL.Path == "/user/tony":
			fmt.Fprint(w, "hello tony")
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	steps := `[{"name": "flow", "steps": [
		{"name": "login", "method": "POST", "url": "URL/login", "extract": {"token": "json:data.token", "id": "$.data.items[0].id"}},
		{"name": "me", "url": "URL/me", "headers": {"Authorization": "Bearer ${token}"}, "match": "id ${id}", "extract": {"user": "header:X-User"}},
		{"url": "URL/user/${user}", "match": "hello tony"}]}]`
	steps = strings.ReplaceAll(steps, "URL", srv.URL)
	if _, err := parseChecks(steps, 0); err == nil || !strings.Contains(err.Error(), "json:path") {
		t.Errorf("an extraction without its kind passed: %v", err)
	}
	steps = strings.Replace(steps, `"$.data`, `"json:$.data`, 1)
	p := testProber()
	r := probeOnce(t, p, steps)
	if r.Up != 1 || r.Type != "steps" || len(r.Steps) != 3 || r.Steps[2].Name != "GET "+srv.URL+"/user/${user}" || r.Status != 200 {
		t.Fatalf("steps: %+v", r)
	}
	r = probeOnce(t, p, strings.Replace(steps, "hello tony", "hello bob", 1))
	if r.Up != 0 || len(r.Steps) != 3 || !strings.HasPrefix(r.Error, "step 3 (GET ") || !strings.Contains(r.Error, "hello bob") {
		t.Errorf("a failing step: %+v", r)
	}
	r = probeOnce(t, p, strings.Replace(steps, "data.token", "data.nope", 1))
	if r.Up != 0 || len(r.Steps) != 1 || !strings.Contains(r.Error, "step 1 (login): extract token: nothing found") {
		t.Errorf("a missing value: %+v", r)
	}
}

func TestProbeTCP(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if line, _ := bufio.NewReader(c).ReadString('\n'); line == "PING\r\n" {
					io.WriteString(c, "+PONG\r\n")
				}
				io.Copy(io.Discard, c) // stays open, as servers do
			}()
		}
	}()
	addr := ln.Addr().String()
	p := testProber()
	if r := probeOnce(t, p, `[{"name": "redis", "type": "tcp", "host": "`+addr+`", "send": "PING\r\n", "expect": "PONG"}]`); r.Up != 1 || r.Connect <= 0 {
		t.Errorf("tcp: %+v", r)
	}
	if r := probeOnce(t, p, `[{"name": "redis", "type": "tcp", "host": "`+addr+`", "send": "PING\r\n", "expect": "NOPE", "timeout": 0.3}]`); r.Up != 0 || !strings.Contains(r.Error, `got "+PONG`) {
		t.Errorf("tcp with the wrong answer: %+v", r)
	}
	if r := probeOnce(t, p, `x: tcp 127.0.0.1:1`); r.Up != 0 || !strings.Contains(r.Error, "refused") {
		t.Errorf("tcp to a closed port: %+v", r)
	}
}

func TestProbePing(t *testing.T) {
	p := testProber()
	if c, _, err := pingSocket(false); err != nil {
		t.Logf("no ICMP socket here (%v): only the fallback is tested", err)
	} else {
		c.Close()
		if r := probeOnce(t, p, `lo: ping 127.0.0.1`); r.Up != 1 || r.Loss == nil || *r.Loss != 0 || r.Duration <= 0 || r.Note != "" {
			t.Errorf("ping: %+v", r)
		}
	}
	old := pingSocket
	defer func() { pingSocket = old }()
	pingSocket = func(bool) (net.PacketConn, bool, error) { return nil, false, errors.New("not allowed") }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	if r := probeOnce(t, p, `[{"name": "lo", "type": "ping", "host": "127.0.0.1", "port": `+port+`}]`); r.Up != 1 || !strings.Contains(r.Note, "TCP connection to port "+port) {
		t.Errorf("ping's fallback: %+v", r)
	}
	if r := probeOnce(t, p, `[{"name": "lo", "type": "ping", "host": "127.0.0.1", "port": 1}]`); r.Up != 1 {
		t.Errorf("a refused connection is an answer too: %+v", r)
	}
}

func TestICMPChecksum(t *testing.T) {
	pkt := []byte{8, 0, 0, 0, 0x12, 0x34, 0, 1, 'a', 'b', 'c'}
	binary.BigEndian.PutUint16(pkt[2:], icmpChecksum(pkt))
	if icmpChecksum(pkt) != 0 {
		t.Errorf("a packet with its checksum should sum to 0: % x", pkt)
	}
}

// testDNS answers A, MX and TXT questions for probe.test, and NXDOMAIN for anything else.
func testDNS(t *testing.T) string {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	encode := func(name string) (b []byte) {
		for _, l := range strings.Split(name, ".") {
			b = append(append(b, byte(len(l))), l...)
		}
		return append(b, 0)
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			q, i := buf[:n], 12
			var labels []string
			for i < n && q[i] != 0 {
				labels = append(labels, string(q[i+1:i+1+int(q[i])]))
				i += 1 + int(q[i])
			}
			qtype := binary.BigEndian.Uint16(q[i+1:])
			var answers [][]byte
			rr := func(typ uint16, data []byte) {
				a := binary.BigEndian.AppendUint16([]byte{0xc0, 12}, typ)
				a = append(a, 0, 1, 0, 0, 0, 60)
				answers = append(answers, append(binary.BigEndian.AppendUint16(a, uint16(len(data))), data...))
			}
			name := strings.ToLower(strings.Join(labels, "."))
			switch {
			case name == "probe.test" && qtype == 1:
				rr(1, []byte{10, 1, 2, 3})
			case name == "probe.test" && qtype == 15:
				rr(15, append([]byte{0, 10}, encode("mail.probe.test")...))
			case name == "probe.test" && qtype == 16:
				rr(16, append([]byte{11}, "hello world"...))
			}
			flags := byte(0x80)
			if name != "probe.test" {
				flags = 0x83 // NXDOMAIN
			}
			resp := append([]byte{q[0], q[1], 0x81, flags, 0, 1}, binary.BigEndian.AppendUint16(nil, uint16(len(answers)))...)
			resp = append(append(resp, 0, 0, 0, 0), q[12:i+5]...)
			for _, a := range answers {
				resp = append(resp, a...)
			}
			pc.WriteTo(resp, addr)
		}
	}()
	return pc.LocalAddr().String()
}

func TestProbeDNS(t *testing.T) {
	server := testDNS(t)
	p := testProber()
	for _, c := range []struct {
		check, answer, err string
		up                 int
	}{
		{`"record": "A", "answers": ["10.1.2.3"]`, "10.1.2.3", "", 1},
		{`"record": "mx", "answers": ["MAIL.probe.test."]`, "mail.probe.test", "", 1},
		{`"record": "TXT", "answers": ["hello world"]`, "hello world", "", 1},
		{`"record": "A", "answers": ["10.9.9.9"]`, "10.1.2.3", "10.9.9.9 isn't among the answers (10.1.2.3)", 0},
		{`"record": "NS"`, "", "", 0},
	} {
		r := probeOnce(t, p, `[{"name": "dns", "type": "dns", "host": "probe.test", "server": "`+server+`", `+c.check+`}]`)
		if r.Up != c.up || c.answer != "" && (len(r.Answers) != 1 || r.Answers[0] != c.answer) || !strings.Contains(r.Error, c.err) {
			t.Errorf("%s: %+v", c.check, r)
		}
	}
	host, port, _ := net.SplitHostPort(server)
	if r := probeOnce(t, p, `dns: dns nope.probe.test A @`+host+`:`+port); r.Up != 0 || r.Error == "" {
		t.Errorf("an unknown name: %+v", r)
	}
}

func TestParseChecks(t *testing.T) {
	checks, err := parseChecks(`
# my checks
site: https://example.com/health
nas: tcp nas.lan:445
gw: ping 192.168.1.1
mail: dns example.com MX @1.1.1.1
shop: cert shop.example.com`, 30)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range checks {
		got = append(got, fmt.Sprintf("%s %s %s %s %s %g", c.Name, c.Type, c.target(), c.Record, c.Server, c.Every))
	}
	want := []string{"site http https://example.com/health   30", "nas tcp nas.lan:445   30", "gw ping 192.168.1.1   30",
		"mail dns MX example.com MX 1.1.1.1:53 30", "shop cert shop.example.com:443   30"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q", got)
	}
	if checks[2].Count != 3 || checks[2].Port != 80 || checks[0].Method != "GET" || checks[0].Timeout != 10 {
		t.Errorf("defaults: %+v %+v", checks[2], checks[0])
	}
	for text, want := range map[string]string{
		`[{"name": "a", "url": "http://x", "tiemout": 3}]`:                     `unknown field "tiemout"`,
		`[{"name": "a", "url": "http://x"}, {"name": "a", "url": "http://y"}]`: "two checks are called a",
		`[{"name": "a.b", "url": "http://x"}]`:                                 `bad name "a.b"`,
		`[{"name": "a", "url": "ftp://x"}]`:                                    "url must start with http",
		`[{"name": "a", "url": "http://x", "status": "abc"}]`:                  "status: write codes",
		`[{"name": "a", "url": "http://x", "regex": "("}]`:                     "regex:",
		`[{"name": "a", "type": "tcp", "host": "nas.lan"}]`:                    "host must be host:port",
		`[{"name": "a", "type": "dns", "host": "x", "record": "PTR"}]`:         "record is A, AAAA",
		`[{"name": "a", "type": "smtp", "host": "x"}]`:                         `type must be http, steps, tcp, ping, dns or cert, not "smtp"`,
		`[{"name": "a", "url": "http://x", "every": 0.5}]`:                     "every is at least 1 second",
		`[{"name": "a", "steps": []}]`:                                         "url must start with http", // no steps: an HTTP check without a URL
		"site https://example.com":                                             "line 1: write it as name: target",
		"x: dns example.com A B":                                               `line 1: what's "B"?`,
		"[":                                                                    "aren't a valid JSON list",
	} {
		if _, err := parseChecks(text, 0); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", text, err, want)
		}
	}
	if vars, err := parseSecrets("token = abc=d\n# no\n\napi=1"); err != nil || vars["token"] != "abc=d" || vars["api"] != "1" || len(vars) != 2 {
		t.Errorf("secrets: %v %v", vars, err)
	}
	if _, err := parseSecrets("just text"); err == nil {
		t.Error("a secret without = passed")
	}
}

func TestProbeReport(t *testing.T) {
	var out bytes.Buffer
	p := testProber()
	p.out = &out
	p.report("c1", probeResult{Check: "a", Type: "http", Up: 1, Duration: 0.2314})
	p.report("c2", probeResult{Check: "b", Type: "tcp", Up: 0, Error: "refused", Duration: 1.5})
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var last struct {
		probeResult
		List []map[string]any `json:"list"`
	}
	if len(lines) != 2 || json.Unmarshal([]byte(lines[1]), &last) != nil {
		t.Fatalf("got %q", out.String())
	}
	if last.Down != 1 || fmt.Sprint(last.Checks) != "map[a:1 b:0]" || last.Error != "refused" || last.Check != "b" || last.Uptime != 0 ||
		last.Total != 2 || last.Passing != 1 {
		t.Errorf("got %+v", last)
	}
	if a, b := last.List[0], last.List[1]; a["state"] != "up" || a["took"] != "231 ms" || b["state"] != "down" || b["took"] != "1.50 s" ||
		b["last_error"] != "refused" || b["failed_at"] == nil || b["since"] == nil {
		t.Errorf("the list: %v", last.List)
	}
}

// TestProbeSecrets checks that the Secrets setting's values never show in what a run prints, wherever they're used.
func TestProbeSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "hello") }))
	defer srv.Close()
	var out bytes.Buffer
	p := newProber(context.Background(), &out, map[string]string{"token": "s3cret+value", "pin": "42"}, 0)
	checks, err := parseChecks(`[{"name": "host", "url": "http://${token}.invalid/"},
		{"name": "match", "url": "`+srv.URL+`/?k=${token}", "headers": {"X-Key": "${token}"}, "match": "${token}"},
		{"name": "flow", "steps": [{"url": "`+srv.URL+`/"}, {"url": "http://127.0.0.1:1/${token}", "match": "${pin}"}]}]`, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range checks {
		p.report(c.Name, p.run(context.Background(), c))
	}
	if got := out.String(); strings.Contains(got, "s3cret") || strings.Contains(got, "s3cret%2Bvalue") || strings.Count(got, "***") < 2 {
		t.Errorf("a secret shows: %s", got)
	}
}

// TestShippedProbeAndLoad loads the probe and load modules of UniDash-Modules.
func TestShippedProbeAndLoad(t *testing.T) {
	mods := loadModules(modulesRepo(t))
	for _, id := range []string{"probe", "load"} {
		if m := mods[id]; m == nil || len(m.Layout) == 0 || m.Blocked != "" || len(m.Table) == 0 || len(m.Records) == 0 || len(m.Forms) == 0 {
			t.Errorf("module %s didn't load with a layout, a table, records and forms: %+v", id, m)
		}
	}
	if m := mods["load"]; m != nil && (!m.hasAction("start") || !m.hasAction("stop") || len(m.Tables["runs"].Columns) == 0) {
		t.Errorf("load needs start, stop and a runs table: %+v", m.Manifest)
	}
	// the seconds and the runs both carry their scenario, so queries pick one and history keeps them apart
	if m := mods["load"]; m != nil && (m.Table["scenario"] != "text" || m.Tables["runs"].Columns["scenario"] != "text" || m.History == nil || !slices.Contains(m.History.Key, "scenario")) {
		t.Errorf("load's tables don't both carry the scenario as a history key: %+v %+v", m.Table, m.History)
	}
}

// TestProbeOutboundRestricted: with UNIDASH_OUTBOUND=restricted, every kind of check refuses loopback, this machine's
// own and link-local (cloud metadata) addresses, also when a redirect leads there; others still go.
func TestProbeOutboundRestricted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer srv.Close()
	outboundRestricted = true
	defer func() { outboundRestricted = false }()
	p := testProber()
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, check := range []string{
		`[{"name": "a", "url": "` + srv.URL + `/"}]`,
		`[{"name": "a", "type": "steps", "steps": [{"url": "http://[::1]:9/"}]}]`,
		`x: tcp ` + host,
		`x: cert ` + host,
		`[{"name": "a", "type": "dns", "host": "example.com", "server": "127.0.0.1:53", "timeout": 1}]`,
		`[{"name": "a", "type": "ping", "host": "169.254.169.254"}]`,
	} {
		if r := probeOnce(t, p, check); r.Up != 0 || !strings.Contains(r.Error+r.Note, "internal to the server") {
			t.Errorf("%s: %+v", check, r)
		}
	}
	for _, ip := range []string{"169.254.169.254", "fd00:ec2::254", "::ffff:127.0.0.1", "0.0.0.0", "fe80::1"} {
		if outboundCheck(netip.MustParseAddr(ip)) == nil {
			t.Errorf("%s allowed", ip)
		}
	}
	if err := outboundCheck(netip.MustParseAddr("93.184.216.34")); err != nil {
		t.Errorf("a public address refused: %v", err)
	}
	outboundRestricted = false
	if r := probeOnce(t, p, `x: tcp `+host); r.Up != 1 {
		t.Errorf("unrestricted, loopback is fine: %+v", r)
	}
}
