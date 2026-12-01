//go:build linux

package test

// Phase 11's operations features against real programs: a `unidash serve` process with built-in HTTPS and real
// `unidash agent` processes, the probe and load modules checking and loading real servers (Grafana and Jaeger's
// HotROD in containers named unidash-test-ops-*, and well-known sites on the internet), an SLO on the probe's
// `up`, a catalog cloned from the real UniDash-Modules repository, signed here and rolled out to an agent that then
// updates itself to another build and back, reports sent through the notify module to an SMTP sink and a fake
// ntfy server, and an alert paging an escalation chain and opening an incident. It needs Docker with the images
// grafana/grafana and jaegertracing/example-hotrod, git, curl (the notify module's), the internet, and
// UniDash-Modules beside this repo (or UNIDASH_TEST_MODULES).
// Run: UNIDASH_TEST_OPS=1 go test -p 1 -timeout 30m -run TestOpsReal ./test/

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/mail"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	opsOld = "2026.11.01" // the version the server and agents are built as
	opsNew = "2026.12.01" // the release bundle's, offered to agents
)

// ---- the API's types these tests use

type Rollout struct {
	ID      string                   `json:"id"`
	Kind    string                   `json:"kind"`
	Version string                   `json:"version"`
	State   string                   `json:"state"`
	Note    string                   `json:"note"`
	Status  map[string]*RolloutAgent `json:"status"`
}

type RolloutAgent struct {
	State   string `json:"state"`
	Error   string `json:"error"`
	From    string `json:"from"`
	FromSum string `json:"fromSum"`
}

type Catalog struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Key  string `json:"key,omitempty"`
}

type Page struct {
	ID     string   `json:"id"`
	Chain  string   `json:"chain"`
	Title  string   `json:"title"`
	State  string   `json:"state"`
	AckBy  string   `json:"ackBy"`
	People []string `json:"people"`
}

type Contact struct {
	Source  string `json:"source"`
	Channel string `json:"channel,omitempty"`
	To      string `json:"to,omitempty"`
}

type Chain struct {
	Steps  []ChainStep `json:"steps"`
	Repeat int         `json:"repeat,omitempty"`
}

type ChainStep struct {
	Users []string `json:"users,omitempty"`
	Wait  string   `json:"wait,omitempty"`
}

type Incident struct {
	ID         int               `json:"id"`
	Title      string            `json:"title"`
	Severity   string            `json:"severity"`
	Status     string            `json:"status"`
	Roles      map[string]string `json:"roles"`
	End        int64             `json:"end"`
	By         string            `json:"by"`
	Timeline   []IncidentEvent   `json:"timeline"`
	Annotation int64             `json:"annotation"`
}

type IncidentEvent struct {
	Kind  string `json:"kind"`
	State string `json:"state"`
}

type Report struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Dashboard string     `json:"dashboard"`
	Time      *TimeRange `json:"time,omitempty"`
	Formats   []string   `json:"formats"`
	Every     string     `json:"every,omitempty"`
	At        string     `json:"at,omitempty"`
	TZ        string     `json:"tz,omitempty"`
	Send      string     `json:"send,omitempty"`
	Channels  string     `json:"channels,omitempty"`
	Message   string     `json:"message,omitempty"`
}

type ReportRun struct {
	OK    bool     `json:"ok"`
	By    string   `json:"by"`
	Files []string `json:"files"`
}

// SLO is what a person sets of one.
type SLO struct {
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Target      float64    `json:"target"`
	Window      string     `json:"window"`
	Good        string     `json:"good,omitempty"`
	Total       string     `json:"total,omitempty"`
	GoodRule    string     `json:"goodRule,omitempty"`
	TotalRule   string     `json:"totalRule,omitempty"`
	Feed        string     `json:"feed,omitempty"`
	Field       string     `json:"field,omitempty"`
	Op          string     `json:"op,omitempty"`
	Value       *float64   `json:"value,omitempty"`
	Alerts      *SLOAlerts `json:"alerts,omitempty"`
}

type SLOAlerts struct {
	Source   string `json:"source"`
	Send     string `json:"send,omitempty"`
	Channels string `json:"channels,omitempty"`
	Incident bool   `json:"incident,omitempty"`
	Page     string `json:"page,omitempty"`
}

type sloStatus struct {
	SLI       *float64            `json:"sli"`
	Good      float64             `json:"good"`
	Total     float64             `json:"total"`
	Remaining float64             `json:"remaining"`
	Burn      map[string]*float64 `json:"burn"`
	Alerts    []struct {
		ID    string `json:"id"`
		State string `json:"state"`
	} `json:"alerts"`
	Fill *struct {
		Done bool `json:"done"`
	} `json:"fill"`
	Problem string `json:"problem"`
}

// sloEvery is how often an SLO is recorded (docs/slo.md): every 5 minutes, on the minute.
const sloEvery = 5 * time.Minute

type historyAnswer struct {
	Fields []string          `json:"fields"`
	Points []json.RawMessage `json:"points"`
}

type opsRig struct {
	t         *testing.T
	tmp, bin  string
	modDir    string // a copy of UniDash-Modules/modules: the server's root modules
	agentMods string // a1's modules: probe and load
	srv       *e2eServer
	gf, front string // Grafana's and HotROD's addresses
	gfPass    string
	smtp      *smtpSink
	ntfy      *fakeNtfy
	started   time.Time
	sloMade   time.Time
	outage    time.Time // when the on-call test paused Grafana
}

// newOpsRig builds UniDash, starts Grafana and HotROD, the server, and agent a1 with the probe module checking
// real targets every 2 seconds.
func newOpsRig(t *testing.T) *opsRig {
	if os.Getenv("UNIDASH_TEST_OPS") != "1" {
		t.Skip("set UNIDASH_TEST_OPS=1 to test probes, load tests, SLOs, catalogs, reports and on-call with real programs")
	}
	src := modulesDir()
	if _, err := os.Stat(filepath.Join(src, "probe", "module.json")); err != nil {
		t.Skipf("needs UniDash-Modules with the probe module (UNIDASH_TEST_MODULES): %v", err)
	}
	r := &opsRig{t: t, tmp: t.TempDir(), started: time.Now(), gfPass: rand.Text()}
	r.modDir = filepath.Join(r.tmp, "modules")
	if out, err := exec.Command("cp", "-r", src, r.modDir).CombinedOutput(); err != nil {
		t.Fatalf("copy the modules: %v %s", err, out)
	}
	r.bin = filepath.Join(r.tmp, "unidash")
	r.build(r.bin, opsOld)

	testContainer(t, "ops-grafana", grafanaImage, nil, []string{"-p", "127.0.0.1::3000", "-e", "GF_SECURITY_ADMIN_PASSWORD=" + r.gfPass,
		"-e", "GF_ANALYTICS_REPORTING_ENABLED=false", "-e", "GF_ANALYTICS_CHECK_FOR_UPDATES=false", "-e", "GF_PLUGINS_PREINSTALL_DISABLED=true"})
	testContainer(t, "ops-hotrod", hotrodImage, nil, []string{"-p", "127.0.0.1::8080", "-e", "OTEL_TRACES_EXPORTER=none"}, "frontend")
	r.gf, r.front = "http://"+hostPort(t, "ops-grafana", 3000), "http://"+hostPort(t, "ops-hotrod", 8080)

	r.smtp = startSMTPSink(t)
	r.ntfy = startFakeNtfy(t)
	r.startServer()
	r.startA1()
	r.do("PUT", "/api/instances/notify", Instance{Module: "notify", Settings: map[string]string{
		"channels": fmt.Sprintf("mail: smtp+plain://%s/?from=unidash@example.test&to=ops@example.test\nphone: ntfy+http://%s/alerts", r.smtp.addr, r.ntfy.url),
		"default":  "mail"}}, nil)
	r.do("PUT", "/api/instances/alerts", Instance{Module: "scheduler", Settings: map[string]string{"rules": "[]"}}, nil)
	one := 1.0
	r.do("PUT", "/api/slos/probes", SLO{Name: "Probes up", Target: 99.9, Window: "7d", Feed: "a1/probe", Field: "up", Op: "==", Value: &one,
		Alerts: &SLOAlerts{Source: "alerts", Incident: true}}, nil)
	r.sloMade = time.Now()
	for _, w := range []struct{ name, url string }{{"Grafana", r.gf + "/api/health"}, {"HotROD", r.front + "/"}} {
		waitFor(t, 90*time.Second, w.name+" answering", func() error {
			resp, err := http.Get(w.url)
			if err != nil {
				return err
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				return fmt.Errorf("%s", resp.Status)
			}
			return nil
		})
	}
	return r
}

// startA1 starts agent a1 with the probe, load and system modules, checking opsChecks.
func (r *opsRig) startA1() {
	r.agentMods = filepath.Join(r.tmp, "a1-modules")
	os.MkdirAll(r.agentMods, 0o755)
	for _, id := range []string{"probe", "load", "system"} {
		if out, err := exec.Command("cp", "-r", filepath.Join(r.modDir, id), filepath.Join(r.agentMods, id)).CombinedOutput(); err != nil {
			r.t.Fatalf("%v %s", err, out)
		}
	}
	r.startAgent("a1", r.bin, r.agentMods, filepath.Join(r.tmp, "no-policy.json"))
	waitFor(r.t, 20*time.Second, "a1 online", func() error {
		as, err := r.srv.agents()
		if err != nil || !as["a1"].Online {
			return fmt.Errorf("agents %v %v", as, err)
		}
		return nil
	})
	r.do("PUT", "/api/agents/a1/config", map[string]any{"modules": map[string]any{
		"probe":  map[string]any{"settings": map[string]string{"secrets": "gfpass=" + r.gfPass}},
		"system": map[string]any{"settings": map[string]string{"every": "5"}},
	}}, nil)
	r.do("POST", "/api/feeds/a1/probe/records/checks", map[string]any{"upsert": opsCheckRows(r.opsChecks())}, nil)
}

// build builds UniDash as version ver into out.
func (r *opsRig) build(out, ver string) {
	r.t.Helper()
	if err := buildUnidash(out, ver); err != nil {
		r.t.Fatal(err)
	}
}

// startServer starts `unidash serve` with HTTPS, the release bundle of version opsNew, and logs in as admin.
func (r *opsRig) startServer() {
	t := r.t
	rel := filepath.Join(r.tmp, "release")
	os.MkdirAll(rel, 0o755)
	r.build(filepath.Join(rel, "unidash-amd64"), opsNew)
	os.WriteFile(filepath.Join(rel, "VERSION"), []byte(opsNew+"\n"), 0o644)
	data := filepath.Join(r.tmp, "data")
	password := rand.Text()
	pw := exec.Command(r.bin, "passwd", "-data", data, "-user", "admin")
	pw.Stdin = strings.NewReader(password + "\n")
	if out, err := pw.CombinedOutput(); err != nil {
		t.Fatalf("passwd: %v\n%s", err, out)
	}
	addr := "127.0.0.1:" + strconv.Itoa(freePorts(t, 1)[0])
	p := startProc(t, "server", r.bin, []string{"serve", "-addr", addr, "-data", data, "-modules", r.modDir,
		"-policy", filepath.Join(r.tmp, "no-policy.json"), "-release", rel}, []string{"TZ=UTC"})
	r.srv = &e2eServer{e2eProc: p, url: "https://" + addr}
	pinRe := regexp.MustCompile(`key pin for agents (sha256/\S+)`)
	waitFor(t, 30*time.Second, "the server's pin", func() error {
		if !p.running() {
			t.Fatalf("the server stopped:\n%s", p.out.String())
		}
		m := pinRe.FindStringSubmatch(p.out.String())
		if m == nil {
			return fmt.Errorf("no pin yet")
		}
		r.srv.pin = m[1]
		return nil
	})
	jar, _ := cookiejar.New(nil)
	r.srv.c = &http.Client{Jar: jar, Timeout: 60 * time.Second, Transport: &http.Transport{TLSClientConfig: pinnedTLS(r.srv.pin)}}
	waitFor(t, 10*time.Second, "logging in", func() error {
		return r.srv.do("POST", "/api/login", 0, map[string]any{"user": "admin", "password": password}, nil)
	})
	var ls map[string]any
	r.do("GET", "/api/login-settings", nil, &ls)
	ls["publicUrl"] = r.srv.url // so on-call links and report links point here
	r.do("PUT", "/api/login-settings", ls, nil)
}

// do calls the API as admin, failing the test on an error.
func (r *opsRig) do(method, path string, in, out any) {
	r.t.Helper()
	if err := r.srv.do(method, path, 0, in, out); err != nil {
		r.t.Fatal(err)
	}
}

// startAgent makes agent name on the server and runs `bin agent` for it with modules from mods, its state in a
// folder of its own, and env added.
func (r *opsRig) startAgent(name, bin, mods, policy string, env ...string) *e2eProc {
	r.t.Helper()
	var made struct{ Token string }
	r.do("POST", "/api/agents", map[string]string{"name": name}, &made)
	state := filepath.Join(r.tmp, name+"-state")
	os.MkdirAll(state, 0o700)
	return startProc(r.t, name, bin, []string{"agent", "-modules", mods, "-policy", policy},
		append([]string{"UNIDASH_SERVER=" + r.srv.url, "UNIDASH_TOKEN=" + made.Token, "UNIDASH_PIN=" + r.srv.pin, "STATE_DIRECTORY=" + state}, env...))
}

// feed is a feed's latest messages, oldest first, and whether its source is connected.
func (r *opsRig) feed(id string) ([]json.RawMessage, bool) {
	r.t.Helper()
	var f struct {
		Connected bool
		Data      []json.RawMessage
	}
	if err := r.srv.do("GET", "/api/feeds/"+id, 0, nil, &f); err != nil {
		return nil, false
	}
	return f.Data, f.Connected
}

// query runs a LogQL query over the last hour (or a metric query with step seconds).
func (r *opsRig) query(q string, step int) queryResult {
	r.t.Helper()
	now := time.Now()
	path := fmt.Sprintf("/api/query?limit=5000&q=%s&from=%d&to=%d", url.QueryEscape(q), now.Add(-time.Hour).Unix(), now.Unix()+1)
	if step > 0 {
		path += "&step=" + strconv.Itoa(step)
	}
	var res queryResult
	r.do("GET", path, nil, &res)
	return res
}

func TestOpsReal(t *testing.T) {
	r := newOpsRig(t)
	t.Run("probes", func(t *testing.T) { r.t = t; testOpsProbes(t, r) })
	t.Run("load", func(t *testing.T) { r.t = t; testOpsLoad(t, r) })
	t.Run("catalog", func(t *testing.T) { r.t = t; testOpsCatalog(t, r) })
	t.Run("oncall", func(t *testing.T) { r.t = t; testOpsOnCall(t, r) })
	t.Run("reports", func(t *testing.T) { r.t = t; testOpsReports(t, r) })
	t.Run("slo", func(t *testing.T) { r.t = t; testOpsSLO(t, r) })
}

// ---- probes

type opsProbeRun struct {
	Check, Type, Target, Error, Note  string
	Up                                *int
	Duration, DNS, Connect, TLS, TTFB float64
	Status                            int
	DaysLeft                          float64 `json:"days_left"`

	Loss    *float64
	Answers []string
	Steps   []struct {
		Name     string
		Status   int
		Duration float64
		Error    string
	}
	Down   *int
	Checks map[string]int
}

// opsCheckRows are checks written as the probe's old setting was, as rows of its checks table: name, every and
// timeout in their columns, the rest in its kind's, keyed by name.
func opsCheckRows(text string) []map[string]any {
	var list []map[string]any
	json.Unmarshal([]byte(text), &list)
	var rows []map[string]any
	for _, c := range list {
		kind, _ := c["type"].(string)
		if kind == "" {
			kind = map[bool]string{true: "steps", false: "http"}[c["steps"] != nil]
		}
		row, opts := map[string]any{"id": c["name"], "enabled": true}, map[string]any{}
		for k, v := range c {
			switch k {
			case "name", "every", "timeout":
				row[k] = v
			case "type":
			default:
				opts[k] = v
			}
		}
		row[kind] = opts
		rows = append(rows, row)
	}
	return rows
}

// opsChecks are a1's checks: well-known sites, DNS through 1.1.1.1 and the machine's resolver, a TCP port, ping
// (ICMP where this user may, else TCP), a certificate, and three steps against Grafana's API carrying its user's id.
func (r *opsRig) opsChecks() string {
	gfHost := strings.TrimPrefix(r.gf, "http://")
	b, _ := json.Marshal([]map[string]any{
		{"name": "example", "url": "https://example.com/", "match": "Example Domain", "every": 5},
		{"name": "github", "url": "https://github.com/", "every": 5},
		{"name": "google", "url": "https://www.google.com/", "every": 5},
		{"name": "dns-cf", "type": "dns", "host": "one.one.one.one", "record": "A", "answers": []string{"1.1.1.1"}, "server": "1.1.1.1", "every": 5},
		{"name": "dns-sys", "type": "dns", "host": "github.com", "every": 5},
		{"name": "mx", "type": "dns", "host": "gmail.com", "record": "MX", "answers": []string{"gmail-smtp-in.l.google.com"}, "server": "1.1.1.1:53", "every": 5},
		{"name": "grafana-tcp", "type": "tcp", "host": gfHost, "send": "GET /api/health HTTP/1.0\r\n\r\n", "expect": "200 OK", "every": 2, "timeout": 3},
		{"name": "loopback", "type": "ping", "host": "127.0.0.1", "count": 2, "every": 5},
		{"name": "cloudflare", "type": "ping", "host": "1.1.1.1", "count": 2, "every": 5},
		{"name": "cert-gh", "type": "cert", "host": "github.com", "days": 7, "every": 10},
		{"name": "grafana", "type": "steps", "every": 2, "timeout": 3, "steps": []map[string]any{
			{"name": "sign in", "method": "POST", "url": r.gf + "/login", "headers": map[string]string{"Content-Type": "application/json"},
				"body": `{"user": "admin", "password": "${gfpass}"}`, "match": "Logged in"},
			{"name": "me", "url": r.gf + "/api/user", "match": `"login":"admin"`, "extract": map[string]string{"uid": "json:id", "org": "json:orgId"}},
			{"name": "user", "url": r.gf + "/api/users/${uid}", "regex": `"id":\s*1\b`},
			{"name": "org", "url": r.gf + "/api/orgs/${org}", "match": `"name":"Main Org."`},
		}},
	})
	return string(b)
}

func testOpsProbes(t *testing.T, r *opsRig) {
	// every check passes, with what its kind reports
	latest := map[string]opsProbeRun{}
	waitFor(t, 60*time.Second, "every check reported and up", func() error {
		data, _ := r.feed("a1/probe")
		for _, m := range data {
			var p opsProbeRun
			if json.Unmarshal(m, &p) == nil && p.Check != "" {
				latest[p.Check] = p
			}
		}
		var missing []string
		for _, c := range []string{"example", "github", "google", "dns-cf", "dns-sys", "mx", "grafana-tcp", "loopback", "cloudflare", "cert-gh", "grafana"} {
			p, ok := latest[c]
			if !ok || p.Up == nil || *p.Up != 1 {
				missing = append(missing, fmt.Sprintf("%s %+v", c, p))
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("not up: %s", strings.Join(missing, "; "))
		}
		return nil
	})
	for _, c := range []string{"example", "github", "google"} {
		p := latest[c]
		if p.Status != 200 || p.DNS <= 0 || p.Connect <= 0 || p.TLS <= 0 || p.TTFB < p.TLS || p.Duration < p.TTFB || p.DaysLeft < 1 || p.DaysLeft > 400 {
			t.Errorf("%s: phases, status or days left wrong: %+v", c, p)
		}
	}
	if p := latest["cert-gh"]; p.TLS <= 0 || p.DaysLeft < 7 || p.Type != "cert" {
		t.Errorf("cert: %+v", p)
	}
	if p := latest["dns-cf"]; !slices.Contains(p.Answers, "1.1.1.1") || p.Target != "A one.one.one.one" {
		t.Errorf("dns through 1.1.1.1: %+v", p)
	}
	if p := latest["dns-sys"]; len(p.Answers) == 0 {
		t.Errorf("dns through the system's resolver: %+v", p)
	}
	if p := latest["grafana-tcp"]; p.Connect <= 0 || p.DNS != 0 {
		t.Errorf("tcp: %+v", p)
	}
	for _, c := range []string{"loopback", "cloudflare"} {
		if p := latest[c]; p.Loss == nil || *p.Loss != 0 || p.Duration <= 0 {
			t.Errorf("ping %s: %+v", c, p)
		} else if p.Note != "" {
			t.Logf("ping %s went over TCP: %s", c, p.Note)
		}
	}
	if p := latest["grafana"]; len(p.Steps) != 4 || p.Status != 200 || p.Steps[3].Name != "org" || p.Steps[2].Error != "" {
		t.Errorf("Grafana's steps: %+v", p)
	}
	if strings.Contains(string(mustJSON(latest)), r.gfPass) {
		t.Error("the secret shows in a run")
	}

	// a failing check says why, and down counts it; the secret stays hidden in the error
	bad := strings.Replace(r.opsChecks(), `"Logged in"`, `"Logged out"`, 1)
	r.do("POST", "/api/feeds/a1/probe/records/checks", map[string]any{"upsert": opsCheckRows(bad)}, nil) // read live, without a restart
	waitFor(t, 30*time.Second, "the failing step", func() error {
		data, _ := r.feed("a1/probe")
		for _, m := range slices.Backward(data) {
			var p opsProbeRun
			if json.Unmarshal(m, &p) == nil && p.Check == "grafana" {
				if p.Up == nil || *p.Up != 0 || !strings.Contains(p.Error, "sign in") || p.Down == nil || *p.Down < 1 || p.Checks["grafana"] != 0 {
					return fmt.Errorf("%+v", p)
				}
				if strings.Contains(string(m), r.gfPass) {
					t.Errorf("the secret shows: %s", m)
				}
				return nil
			}
		}
		return fmt.Errorf("no run of grafana")
	})
	r.do("POST", "/api/feeds/a1/probe/records/checks", map[string]any{"upsert": opsCheckRows(r.opsChecks())}, nil)

	// history: each run is a row with its check as a label, and the history key keeps checks apart
	waitFor(t, 20*time.Second, "the history by check", func() error {
		res := r.query(`sum by (check, type) (count_over_time({feed="a1/probe"} | check="github" [5m]))`, 60)
		if len(res.Series) != 1 || res.Series[0].Labels["check"] != "github" || res.Series[0].Labels["type"] != "http" {
			return fmt.Errorf("github's runs: %+v", res.Series)
		}
		m := r.query(`max by (check) (max_over_time({feed="a1/probe"} | type="http" | unwrap ttfb [1m]))`, 60)
		if len(m.Series) != 3 {
			return fmt.Errorf("ttfb by check: %d series %+v", len(m.Series), m.Series)
		}
		if d := r.query(`min(min_over_time({feed="a1/probe"} | type="cert" | unwrap days_left [5m]))`, 60); len(d.Series) != 1 {
			return fmt.Errorf("days left: %+v", d.Series)
		}
		return nil
	})
	var hist historyAnswer
	r.do("GET", fmt.Sprintf("/api/history?feed=a1/probe&from=%d&fields=up,ttfb", time.Now().Add(-10*time.Minute).Unix()), nil, &hist)
	if len(hist.Points) == 0 || !slices.Contains(hist.Fields, "days_left") {
		t.Errorf("history: %+v", hist)
	}
}

// ---- load tests

type loadMsg struct {
	Table, State, Scenario  string
	LastError               string `json:"last_error"`
	Run                     int64
	Elapsed, Planned        float64
	Dur                     float64 `json:"duration"` // a summary's
	Users, Requests, Errors int
	RPS, P50, P95, P99      float64
	Checks                  float64
	ErrorShare              float64 `json:"error_share"`
	Passed                  *bool
	Thresholds              []struct {
		Name         string
		Limit, Value float64
		OK           bool
	}
}

// loadRun presses Start on feed with scenario and waits for its summary, returning the seconds' messages too.
func (r *opsRig) loadRun(feed string, scenario map[string]any, within time.Duration, during func()) (secs []loadMsg, sum loadMsg) {
	r.t.Helper()
	sc, _ := json.Marshal(scenario)
	var answer string
	r.do("POST", "/api/feeds/"+feed+"/actions/start", map[string]any{"args": map[string]string{"scenario": string(sc)}}, &answer)
	if !strings.Contains(answer, "Started "+scenario["name"].(string)) {
		r.t.Fatalf("start answered %q", answer)
	}
	if during != nil {
		during()
	}
	waitFor(r.t, within, scenario["name"].(string)+"'s summary", func() error {
		data, _ := r.feed(feed)
		secs = secs[:0]
		for _, m := range data {
			var l loadMsg
			json.Unmarshal(m, &l)
			if l.Scenario != scenario["name"] {
				continue
			}
			if l.Table == "runs" {
				sum = l
			} else if l.State == "running" {
				secs = append(secs, l)
			}
		}
		if sum.Table == "" {
			return fmt.Errorf("no summary yet, %d seconds", len(secs))
		}
		return nil
	})
	return secs, sum
}

func testOpsLoad(t *testing.T, r *opsRig) {
	r.do("PUT", "/api/instances/load", Instance{Module: "load", Settings: map[string]string{"max_users": "10", "max_duration": "30"}}, nil)
	waitFor(t, 20*time.Second, "the load source idle", func() error {
		if data, ok := r.feed("server/load"); !ok || len(data) == 0 {
			return fmt.Errorf("connected %v, %d messages", ok, len(data))
		}
		return nil
	})
	requests := []map[string]any{
		{"name": "home", "url": r.front + "/", "match": "HotROD - Rides On Demand"},
		{"name": "health", "url": r.gf + "/api/health", "extract": map[string]string{"commit": "json:commit"}},
		{"name": "config", "url": r.front + "/config?nonse=${commit}", "regex": `"jaeger":\s*"http`},
	}

	// a ramp to 5 users and down, passing its thresholds
	secs, sum := r.loadRun("server/load", map[string]any{"name": "ramp", "think": 0.1, "requests": requests,
		"stages":     []map[string]any{{"duration": 4, "target": 5}, {"duration": 4, "target": 5}, {"duration": 2, "target": 0}},
		"thresholds": map[string]float64{"p95": 2, "errors": 0, "checks": 1, "rps": 5}}, 40*time.Second, nil)
	peak := 0
	for _, s := range secs {
		peak = max(peak, s.Users)
	}
	if len(secs) < 6 || peak != 5 || secs[len(secs)-1].Planned != 10 {
		t.Errorf("the seconds: %d of them, at most %d users: %+v", len(secs), peak, secs)
	}
	if sum.State != "passed" || sum.Passed == nil || !*sum.Passed || sum.Users != 5 || sum.Requests < 50 || sum.Errors != 0 || sum.Checks != 1 ||
		len(sum.Thresholds) != 4 || sum.P95 <= 0 || sum.P95 > 2 {
		t.Errorf("the ramp's summary: %+v", sum)
	}
	for _, th := range sum.Thresholds {
		if !th.OK {
			t.Errorf("threshold failed: %+v", th)
		}
	}

	// failing ones: a page that isn't there, and an impossible p95
	_, sum = r.loadRun("server/load", map[string]any{"name": "broken", "vus": 3, "duration": 3, "think": 0.2,
		"requests":   append(slices.Clone(requests), map[string]any{"name": "missing", "url": r.front + "/nope"}),
		"thresholds": map[string]float64{"errors": 0.01, "p95": 0.000001}}, 30*time.Second, nil)
	if sum.State != "failed" || sum.Passed == nil || *sum.Passed || sum.Errors == 0 || sum.ErrorShare < 0.2 || !strings.Contains(sum.LastError, "404") {
		t.Errorf("the failing run: %+v", sum)
	}
	for _, th := range sum.Thresholds {
		if th.OK {
			t.Errorf("threshold passed: %+v", th)
		}
	}

	// stopped mid-run; Start while it runs says so
	_, sum = r.loadRun("server/load", map[string]any{"name": "long", "vus": 4, "duration": 25, "think": 0.1, "requests": requests[:1]}, 20*time.Second, func() {
		time.Sleep(3 * time.Second)
		err := r.srv.do("POST", "/api/feeds/server/load/actions/start", 0, map[string]any{"args": map[string]string{"scenario": `{"vus":1,"duration":1,"requests":[{"url":"http://127.0.0.1:1/"}]}`}}, nil)
		if err == nil || !strings.Contains(err.Error(), "a test is running") {
			t.Errorf("a second start: %v", err)
		}
		var answer string
		r.do("POST", "/api/feeds/server/load/actions/stop", map[string]any{}, &answer)
		if !strings.Contains(answer, "Stopping") {
			t.Errorf("stop answered %q", answer)
		}
	})
	if sum.State != "stopped" || sum.Requests == 0 || sum.Dur > 10 {
		t.Errorf("the stopped run: %+v", sum)
	}

	// past the limits: refused before it starts, saying which
	for sc, want := range map[string]string{
		`{"vus": 50, "duration": 5, "requests": [{"url": "` + r.front + `/"}]}`: "this machine allows 10",
		`{"vus": 2, "duration": 60, "requests": [{"url": "` + r.front + `/"}]}`: "this machine allows 30s",
	} {
		err := r.srv.do("POST", "/api/feeds/server/load/actions/start", 0, map[string]any{"args": map[string]string{"scenario": sc}}, nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", sc, err)
		}
	}

	// the same from the agent, and the summaries in the runs table
	_, sum = r.loadRun("a1/load", map[string]any{"name": "from-a1", "vus": 2, "duration": 3, "think": 0.2, "requests": requests[:2]}, 30*time.Second, nil)
	if sum.State != "passed" || sum.Requests == 0 {
		t.Errorf("a1's run: %+v", sum)
	}
	waitFor(t, 20*time.Second, "the runs in history", func() error {
		res := r.query(`sum by (runs_scenario) (count_over_time({feed="server/load"} | runs_state != "" [10m]))`, 60)
		got := map[string]bool{}
		for _, s := range res.Series {
			got[s.Labels["runs_scenario"]] = true
		}
		if !got["ramp"] || !got["broken"] || !got["long"] {
			return fmt.Errorf("runs by scenario: %+v", res.Series)
		}
		secs := map[string]bool{}
		for _, s := range r.query(`max by (scenario) (max_over_time({feed="server/load"} | state="running" | unwrap p95 [10m]))`, 60).Series {
			secs[s.Labels["scenario"]] = true
		}
		if !secs["ramp"] || !secs["broken"] || !secs["long"] {
			return fmt.Errorf("the seconds' p95 by scenario: %v", secs)
		}
		return nil
	})
}

// ---- a catalog from the real UniDash-Modules repository, and the fleet

// git runs git in dir, failing the test on an error.
func (r *opsRig) git(dir string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=UniDash test", "-c", "user.email=test@unidash.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// signedCatalog clones the UniDash-Modules repository into dir, puts its working tree's modules over the clone (they
// may have changes not committed yet), makes a publisher key, names it in catalog.json, signs every module with
// `unidash catalog sign` and commits; it returns the public key.
func (r *opsRig) signedCatalog(dir, publisher string) string {
	r.t.Helper()
	repo := filepath.Dir(modulesDir())
	r.git(r.tmp, "clone", "--quiet", repo, dir)
	files := strings.Fields(r.git(repo, "ls-files", "--cached", "--others", "--exclude-standard", "modules"))
	for _, f := range files { // what git has or would have, so no build leftovers get signed
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if out, err := exec.Command("cp", "-p", filepath.Join(repo, f), filepath.Join(dir, f)).CombinedOutput(); err != nil {
			r.t.Fatalf("%v %s", err, out)
		}
	}
	keyFile := filepath.Join(r.tmp, publisher+".key")
	out, err := exec.Command(r.bin, "catalog", "keygen", "-out", keyFile).CombinedOutput()
	if err != nil {
		r.t.Fatalf("keygen: %v %s", err, out)
	}
	lines := strings.Fields(strings.TrimSpace(string(out)))
	pub := lines[len(lines)-1]
	os.WriteFile(filepath.Join(dir, "catalog.json"), fmt.Appendf(nil, `{"publisher": %q, "key": %q, "modules": "modules"}`+"\n", publisher, pub), 0o644)
	if out, err := exec.Command(r.bin, "catalog", "sign", "-key", keyFile, dir).CombinedOutput(); err != nil || !strings.Contains(string(out), "Signed probe 2.0.0.") {
		r.t.Fatalf("sign: %v %s", err, out)
	}
	r.git(dir, "add", "-A")
	r.git(dir, "commit", "--quiet", "-m", "signed by "+publisher)
	return pub
}

type opsCatalogs struct {
	Git      bool
	Catalogs []struct {
		Name, Publisher, Commit, Error string
		Modules                        []struct {
			ID, Version, Signature, SigError, Signer, Installed string
		}
	}
}

func (r *opsRig) rollout(id string) Rollout {
	r.t.Helper()
	var fleet struct{ Rollouts []Rollout }
	r.do("GET", "/api/fleet", nil, &fleet)
	for _, ro := range fleet.Rollouts {
		if ro.ID == id {
			return ro
		}
	}
	r.t.Fatalf("no roll-out %s", id)
	return Rollout{}
}

// waitRollout waits for agent's state in roll-out id.
func (r *opsRig) waitRollout(id, agent, want string, within time.Duration) RolloutAgent {
	r.t.Helper()
	var st RolloutAgent
	waitFor(r.t, within, "roll-out "+id+" "+want+" on "+agent, func() error {
		ro := r.rollout(id)
		if s := ro.Status[agent]; s != nil {
			st = *s
		}
		if st.State != want {
			return fmt.Errorf("%s: %+v (roll-out %s: %s)", agent, st, ro.State, ro.Note)
		}
		return nil
	})
	return st
}

func testOpsCatalog(t *testing.T, r *opsRig) {
	mainDir, otherDir := filepath.Join(r.tmp, "catalog-main"), filepath.Join(r.tmp, "catalog-other")
	pub := r.signedCatalog(mainDir, "Tony")
	otherPub := r.signedCatalog(otherDir, "Mallory")
	// a module changed after it was signed
	os.WriteFile(filepath.Join(otherDir, "modules", "weather", "run"), []byte("#!/bin/sh\necho '{\"place\":\"nowhere\"}'\n"), 0o755)
	r.git(otherDir, "commit", "--quiet", "-am", "weather, changed")

	// the main catalog pinned to its key; the other pinned to the main one's too, so its modules have the wrong key
	r.do("PUT", "/api/catalogs", []Catalog{{Name: "main", URL: "file://" + mainDir, Key: pub}, {Name: "other", URL: "file://" + otherDir, Key: pub}}, nil)
	for _, c := range []string{"main", "other"} {
		r.do("POST", "/api/catalogs/"+c+"/pull", nil, nil)
	}
	var cats opsCatalogs
	r.do("GET", "/api/catalogs", nil, &cats)
	if !cats.Git || len(cats.Catalogs) != 2 {
		t.Fatalf("catalogs: %+v", cats)
	}
	for _, c := range cats.Catalogs {
		if c.Error != "" || c.Commit == "" || len(c.Modules) < 15 {
			t.Errorf("catalog %s: %+v", c.Name, c)
		}
		for _, m := range c.Modules {
			want := map[string]string{"main": "valid", "other": "wrong key"}[c.Name]
			if c.Name == "other" && m.ID == "weather" {
				want = "invalid"
			}
			if m.Signature != want {
				t.Errorf("%s/%s: %s (%s), want %s", c.Name, m.ID, m.Signature, m.SigError, want)
			}
		}
	}

	// installed on the server: the main catalog's probe, and the other's power, whose key isn't the pinned one, only
	// when asked to anyway (installing isn't running anywhere)
	if err := r.srv.do("POST", "/api/catalogs/other/modules/power/install", 0, nil, nil); err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("installed a module with the wrong key: %v", err)
	}
	for _, path := range []string{"main/modules/probe/install", "other/modules/power/install?anyway=1"} {
		var got struct {
			Version    string
			Restarting bool
			Why        string
		}
		r.do("POST", "/api/catalogs/"+path, nil, &got)
		if got.Version == "" || got.Restarting {
			t.Errorf("install %s: %+v", path, got)
		}
	}

	// a2: an agent whose policy is enforced and trusts only the main catalog's key, and takes agent versions from
	// the server, running from a binary it may write
	a2 := filepath.Join(r.tmp, "a2")
	exe := filepath.Join(a2, "bin", "unidash")
	os.MkdirAll(filepath.Join(a2, "bin"), 0o755)
	os.MkdirAll(filepath.Join(a2, "modules"), 0o755)
	if out, err := exec.Command("cp", r.bin, exe).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	pol := filepath.Join(a2, "policy.json")
	os.WriteFile(pol, fmt.Appendf(nil, `{"enforce": true, "modules": {}, "trust": [{"publisher": "Tony", "key": %q}], "updates": "server"}`, pub), 0o644)
	agent := r.startAgent("a2", exe, filepath.Join(a2, "modules"), pol)
	pid := agent.cmd.Process.Pid
	online := func(want ...string) func() error {
		return func() error {
			var list []struct {
				Name    string
				Online  bool
				Modules []string
			}
			if err := r.srv.do("GET", "/api/agents", 0, nil, &list); err != nil {
				return err
			}
			for _, a := range list {
				if a.Name == "a2" && a.Online && slices.Equal(a.Modules, want) {
					return nil
				}
			}
			return fmt.Errorf("a2 isn't online with %v: %+v", want, list)
		}
	}
	waitFor(t, 20*time.Second, "a2 online", online("agent"))

	// the trusted publisher's module: installed, and a2 restarts (in place) and runs it
	var ro Rollout
	r.do("POST", "/api/fleet/rollouts", map[string]any{"kind": "module", "module": "probe", "agents": []string{"a2"}}, &ro)
	r.waitRollout(ro.ID, "a2", "installed", 60*time.Second)
	waitFor(t, 20*time.Second, "a2 running the probe", func() error {
		data, _ := r.feed("a2/probe")
		if len(data) == 0 || !strings.Contains(string(data[len(data)-1]), `"total":0`) { // no checks yet
			return fmt.Errorf("a2/probe: %s", data)
		}
		return nil
	})
	if sig, err := os.ReadFile(filepath.Join(r.tmp, "a2-state", "installed", "probe", "module.sig")); err != nil || !strings.Contains(string(sig), pub) {
		t.Errorf("a2's installed probe isn't the signed one: %v %s", err, sig)
	}
	if !agent.running() || agent.cmd.Process.Pid != pid {
		t.Fatal("a2 isn't the same process: it should restart by re-executing itself")
	}

	// another publisher's module: refused by a2's own policy, and the roll-out pauses
	var bad Rollout
	r.do("POST", "/api/fleet/rollouts", map[string]any{"kind": "module", "module": "power", "agents": []string{"a2"}}, &bad)
	if st := r.waitRollout(bad.ID, "a2", "refused", 30*time.Second); !strings.Contains(st.Error, "Mallory") {
		t.Errorf("refused for another reason: %+v", st)
	}
	if ro := r.rollout(bad.ID); ro.State != "paused" {
		t.Errorf("the refused roll-out: %+v", ro)
	}
	if _, err := os.Stat(filepath.Join(r.tmp, "a2-state", "installed", "power")); err == nil {
		t.Error("the refused module is on a2")
	}
	_ = otherPub

	// rolled back: a2 restarts without it
	r.do("POST", "/api/fleet/rollouts/"+ro.ID+"/rollback", nil, nil)
	waitFor(t, 60*time.Second, "the roll-back", func() error {
		if ro := r.rollout(ro.ID); ro.State != "rolled back" {
			return fmt.Errorf("%s %+v", ro.State, ro.Status["a2"])
		}
		return nil
	})
	waitFor(t, 20*time.Second, "a2 back without the probe", online("agent"))
	if _, err := os.Stat(filepath.Join(r.tmp, "a2-state", "installed", "probe")); err == nil {
		t.Error("the probe is still on a2 after the roll-back")
	}

	// a new agent version: fetched over the pinned connection, checked, swapped in, and run by re-executing
	oldSum, _ := fileSHA256(exe)
	newSum, _ := fileSHA256(filepath.Join(r.tmp, "release", "unidash-amd64"))
	var up Rollout
	r.do("POST", "/api/fleet/rollouts", map[string]any{"kind": "agent", "agents": []string{"a2"}}, &up)
	if up.Version != opsNew {
		t.Fatalf("agent roll-out: %+v", up)
	}
	if st := r.waitRollout(up.ID, "a2", "installed", 90*time.Second); st.From != opsOld || st.FromSum != oldSum {
		t.Errorf("what a2 came from: %+v", st)
	}
	if sum, _ := fileSHA256(exe); sum != newSum {
		t.Error("a2's binary isn't the release's")
	}
	if sum, _ := fileSHA256(exe + ".old"); sum != oldSum {
		t.Error("a2 didn't keep its old binary")
	}
	if out, _ := exec.Command(exe, "version").Output(); strings.TrimSpace(string(out)) != opsNew {
		t.Errorf("a2's binary says %q", out)
	}
	waitFor(t, 30*time.Second, "a2 at the new version", func() error {
		if !strings.Contains(agent.out.String(), "updated to version "+opsNew) {
			return fmt.Errorf("not yet")
		}
		return nil
	})

	// rolled back: to the binary it kept, checked against the sha256 it had
	r.do("POST", "/api/fleet/rollouts/"+up.ID+"/rollback", nil, nil)
	r.waitRollout(up.ID, "a2", "rolled back", 90*time.Second)
	if sum, _ := fileSHA256(exe); sum != oldSum {
		t.Error("a2's binary isn't the old one after the roll-back")
	}
	if out, _ := exec.Command(exe, "version").Output(); strings.TrimSpace(string(out)) != opsOld {
		t.Errorf("a2's binary says %q", out)
	}
	if !agent.running() || agent.cmd.Process.Pid != pid {
		t.Fatal("a2 died on the way")
	}
	waitFor(t, 20*time.Second, "a2 online after it all", online("agent"))

	// a version that answers `unidash version` but crashes once it starts as the agent: started again three times
	// (here by the test, as systemd would), it goes back to the binary it had and tells the server why
	src, err := os.ReadFile("../src/agent.go")
	if err != nil {
		t.Fatal(err)
	}
	const mark = "startPending(exe, execAgent) // first: a new binary that keeps crashing goes back here\n"
	if !bytes.Contains(src, []byte(mark)) {
		t.Fatal("agentCmd no longer counts its starts first")
	}
	crashy := filepath.Join(r.tmp, "crashy-agent.go")
	os.WriteFile(crashy, bytes.Replace(src, []byte(mark), []byte(mark+"\tpanic(\"crash test: this build fails right after starting\")\n"), 1), 0o644)
	here, _ := filepath.Abs("../src/agent.go")
	overlay := filepath.Join(r.tmp, "overlay.json")
	os.WriteFile(overlay, mustJSON(map[string]any{"Replace": map[string]string{here: crashy}}), 0o644)
	const crashVer = "2026.12.02"
	if err := buildUnidash(filepath.Join(r.tmp, "release", "unidash-amd64"), crashVer, "-overlay", overlay); err != nil {
		t.Fatalf("build the crashing version: %v", err)
	}
	os.WriteFile(filepath.Join(r.tmp, "release", "VERSION"), []byte(crashVer+"\n"), 0o644)
	var crash Rollout
	r.do("POST", "/api/fleet/rollouts", map[string]any{"kind": "agent", "agents": []string{"a2"}}, &crash)
	if crash.Version != crashVer {
		t.Fatalf("the crashing roll-out: %+v", crash)
	}
	restarts := 0
	var st RolloutAgent
	waitFor(t, 2*time.Minute, "a2 back on its own binary, saying why", func() error {
		if !agent.running() {
			restarts++
			agent.start(t)
		}
		if s := r.rollout(crash.ID).Status["a2"]; s != nil {
			st = *s
		}
		if st.State != "failed" {
			return fmt.Errorf("%+v after %d restarts", st, restarts)
		}
		return nil
	})
	if !strings.Contains(st.Error, "started 3 times without connecting") || restarts != 2 {
		t.Errorf("why: %q, after %d restarts", st.Error, restarts)
	}
	if sum, _ := fileSHA256(exe); sum != oldSum {
		t.Error("a2's binary isn't the one it had")
	}
	if _, err := os.Stat(exe + ".pending"); err == nil { // where it counts its starts
		t.Error("the pending file stayed")
	}
	waitFor(t, 20*time.Second, "a2 online at its own version", online("agent"))
	if ro := r.rollout(crash.ID); ro.State != "paused" {
		t.Errorf("the roll-out: %s", ro.State)
	}
}

// ---- on-call and incidents

type opsOnCall struct {
	Pages []Page
}

func (r *opsRig) page(title string) *Page {
	r.t.Helper()
	var oc opsOnCall
	r.do("GET", "/api/oncall", nil, &oc)
	for _, p := range oc.Pages {
		if strings.Contains(p.Title, title) {
			return &p
		}
	}
	return nil
}

func (r *opsRig) incident(title string) *Incident {
	r.t.Helper()
	var list []struct {
		ID    int
		Title string
	}
	r.do("GET", "/api/incidents?limit=100", nil, &list)
	for _, in := range list {
		if strings.Contains(in.Title, title) {
			var full Incident
			r.do("GET", "/api/incidents/"+strconv.Itoa(in.ID), nil, &full)
			return &full
		}
	}
	return nil
}

func testOpsOnCall(t *testing.T, r *opsRig) {
	r.do("PUT", "/api/oncall/contacts/admin", []Contact{{Source: "notify", Channel: "phone", To: "admin-pager"}}, nil)
	var tested any
	r.do("POST", "/api/oncall/contacts/admin/test", nil, &tested)
	waitFor(t, 20*time.Second, "the contact route's test", func() error {
		for _, m := range r.ntfy.all() {
			if m.Topic == "admin-pager" && m.Header.Get("Title") == "UniDash on-call test" && strings.Contains(string(m.Body), "page admin") {
				return nil
			}
		}
		var got []string
		for _, m := range r.ntfy.all() {
			got = append(got, fmt.Sprintf("%s /%s %v %q", m.Method, m.Topic, m.Header, m.Body))
		}
		return fmt.Errorf("ntfy got %v; the test said %v", got, tested)
	})
	waitFor(t, 2*time.Minute, "Grafana's sign-in passing for a minute", func() error {
		res := r.query(`min(min_over_time({feed="a1/probe"} | check="grafana" | unwrap up [1m]))`, 15)
		if len(res.Series) != 1 || len(res.Series[0].Points) == 0 || res.Series[0].Points[len(res.Series[0].Points)-1].V != 1 {
			return fmt.Errorf("%+v", res.Series)
		}
		return nil
	})
	r.do("PUT", "/api/oncall/chains/platform", Chain{Steps: []ChainStep{{Users: []string{"admin"}, Wait: "1m"}}, Repeat: 1}, nil)
	rules, _ := json.Marshal(map[string]any{
		"rules": []map[string]any{{"id": "grafana-down", "name": "Grafana down",
			"when": map[string]any{"query": `min(min_over_time({feed="a1/probe"} | check="grafana" | unwrap up [20s]))`, "op": "<", "value": 1, "every": "15s", "resolved": true},
			"do": []map[string]any{
				{"incident": map[string]any{"title": "Grafana down (up {{.value}})", "severity": "major"}},
				{"notify": "Signing in to Grafana fails", "tone": "bad", "send": "route"},
			}}},
		"routes": []map[string]any{{"match": map[string]string{"severity": "critical"}, "chain": "platform"}},
	})
	r.do("PUT", "/api/instances/alerts", Instance{Module: "scheduler", Settings: map[string]string{"rules": string(rules)}}, nil)
	time.Sleep(20 * time.Second) // a run or two while Grafana answers: nothing fires
	if p := r.page("Grafana down"); p != nil {
		res := r.query(`min(min_over_time({feed="a1/probe"} | check="grafana" | unwrap up [20s]))`, 15)
		runs := r.query(`sum by (up) (count_over_time({feed="a1/probe"} | check="grafana" [15s]))`, 15)
		alerts, _ := r.feed("server/alerts")
		t.Fatalf("paged before anything broke: %+v\nquery %+v\nruns %+v\nalerts %.3000s", p, res.Series, runs.Series, alerts)
	}

	// Grafana stops answering: the probe fails, the rule fires, opens an incident and pages the chain through ntfy
	if out, err := exec.Command("docker", "pause", "unidash-test-ops-grafana").CombinedOutput(); err != nil {
		t.Fatalf("docker pause: %v %s", err, out)
	}
	r.outage = time.Now()
	unpaused := false
	defer func() {
		if !unpaused {
			exec.Command("docker", "unpause", "unidash-test-ops-grafana").Run()
		}
	}()
	var msg ntfyMsg
	waitFor(t, 90*time.Second, "the page on ntfy", func() error {
		for _, m := range r.ntfy.all() {
			if m.Topic == "admin-pager" && strings.Contains(m.Header.Get("Title"), "Grafana down") {
				msg = m
				return nil
			}
		}
		return fmt.Errorf("%d messages", len(r.ntfy.all()))
	})
	acts := regexp.MustCompile(`http, Acknowledge, (\S+), method=POST, clear=true; http, Resolve, (\S+), method=POST`).FindStringSubmatch(msg.Header.Get("Actions"))
	if acts == nil || !strings.HasPrefix(acts[1], r.srv.url+"/api/oncall/ack/") || msg.Header.Get("Priority") != "5" ||
		!strings.HasPrefix(msg.Header.Get("Click"), r.srv.url+"/oncall/p/") || !strings.Contains(string(msg.Body), "Signing in to Grafana fails") {
		t.Fatalf("the page's notification: %v %s", msg.Header, msg.Body)
	}
	p := r.page("Grafana down")
	if p == nil || p.State != "triggered" || p.Chain != "platform" || !slices.Contains(p.People, "admin") {
		t.Fatalf("the page: %+v", p)
	}
	var in *Incident
	waitFor(t, 30*time.Second, "the incident with the alert", func() error {
		in = r.incident("Grafana down")
		if in == nil || in.Status != "investigating" || in.Severity != "major" || in.By != "source alerts" ||
			!slices.ContainsFunc(in.Timeline, func(e IncidentEvent) bool { return e.Kind == "alert" && e.State == "firing" }) {
			return fmt.Errorf("%+v", in)
		}
		return nil
	})
	if !strings.Contains(in.Title, "up 0") {
		t.Errorf("the title's template: %q", in.Title)
	}

	// acknowledged from the notification's button, with the link's own right: no login
	plain := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: pinnedTLS(r.srv.pin)}}
	resp, err := plain.Post(acts[1], "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("ack: %s %s", resp.Status, b)
	}
	if p := r.page("Grafana down"); p.State != "acknowledged" || p.AckBy != "admin" {
		t.Fatalf("after the ack: %+v", p)
	}
	if resp, err := plain.Post(r.srv.url+"/api/oncall/ack/not-a-token", "text/plain", nil); err != nil || resp.StatusCode < 400 {
		t.Errorf("a made-up link: %v %v", err, resp)
	}
	// the link opens the page in UniDash
	token := strings.TrimPrefix(msg.Header.Get("Click"), r.srv.url+"/oncall/p/")
	var link struct {
		Page *Page
		For  string
	}
	r.do("GET", "/api/oncall/link/"+token, nil, &link)
	if link.Page == nil || link.Page.ID != p.ID || link.For != "admin" {
		t.Errorf("the link: %+v", link)
	}

	// Grafana answers again: the alert resolves, which resolves its page and goes on the incident's timeline
	if out, err := exec.Command("docker", "unpause", "unidash-test-ops-grafana").CombinedOutput(); err != nil {
		t.Fatalf("docker unpause: %v %s", err, out)
	}
	unpaused = true
	waitFor(t, 90*time.Second, "the alert resolved", func() error {
		p := r.page("Grafana down")
		in = r.incident("Grafana down")
		if p.State != "resolved" || !slices.ContainsFunc(in.Timeline, func(e IncidentEvent) bool { return e.Kind == "alert" && e.State == "resolved" }) {
			return fmt.Errorf("page %s, timeline %+v", p.State, in.Timeline)
		}
		return nil
	})

	// a note, the incident resolved, its summary
	r.do("POST", fmt.Sprintf("/api/incidents/%d/notes", in.ID), map[string]string{"text": "Grafana's container was paused by the test"}, nil)
	r.do("PUT", fmt.Sprintf("/api/incidents/%d", in.ID), map[string]any{"status": "resolved", "summary": "Paused on purpose.", "roles": map[string]string{"commander": "admin"}}, nil)
	in = r.incident("Grafana down")
	if in.End == 0 || in.Annotation == 0 || in.Roles["commander"] != "admin" {
		t.Errorf("resolved: %+v", in)
	}
	var md string
	r.do("GET", fmt.Sprintf("/api/incidents/%d/summary", in.ID), nil, &md)
	for _, want := range []string{"Grafana down", "Paused on purpose.", "paused by the test", "resolved", "admin"} {
		if !strings.Contains(md, want) {
			t.Errorf("the summary lacks %q:\n%s", want, md)
		}
	}
}

// ---- reports

func testOpsReports(t *testing.T, r *opsRig) {
	r.do("PUT", "/api/instances/weather", Instance{Module: "weather", Settings: map[string]string{"city": "Rome"}}, nil)
	var board Dashboard
	r.do("POST", "/api/dashboards", map[string]string{"name": "Ops report"}, &board)
	q := func(id, title, viz, query string, x, y, w, h int) *Widget {
		o, _ := json.Marshal(map[string]any{"viz": viz, "query": query, "unit": map[bool]string{true: "s"}[viz == "timeseries"]})
		return &Widget{ID: id, Feed: "query", Title: title, X: x, Y: y, W: w, H: h, Options: o}
	}
	builtin := func(id, kind, opts string, x, y int) *Widget {
		return &Widget{ID: id, Feed: "query", Kind: kind, Title: id, X: x, Y: y, W: 6, H: 3, Options: json.RawMessage(opts)}
	}
	board.Widgets = []*Widget{
		q("ttfb", "Time to first byte", "timeseries", `max by (check) (max_over_time({feed="a1/probe"} | type="http" | unwrap ttfb [1m]))`, 0, 0, 8, 4),
		q("fails", "Failed checks", "stat", `sum(count_over_time({feed="a1/probe"} | up == 0 [1h]))`, 8, 0, 4, 2),
		{ID: "probe", Feed: "a1/probe", Title: "Probe from a1", X: 0, Y: 4, W: 6, H: 4},
		{ID: "system", Feed: "a1/system", Title: "a1 system", X: 6, Y: 4, W: 6, H: 4},
		{ID: "weather", Feed: "server/weather", Title: "Weather in Rome", X: 0, Y: 8, W: 4, H: 3},
		{ID: "load", Feed: "server/load", Title: "Load tests", X: 4, Y: 8, W: 8, H: 5},
		builtin("slo", "slo", `{"slo":"probes"}`, 0, 13),
		builtin("incidents", "incidents", `{"all":true}`, 6, 13),
	}
	r.do("PUT", "/api/dashboards/"+board.Slug, board, nil)
	waitFor(t, 60*time.Second, "the weather", func() error {
		if data, _ := r.feed("server/weather"); len(data) == 0 || !strings.Contains(string(data[len(data)-1]), "temperature_2m") {
			return fmt.Errorf("weather: %.300s", data)
		}
		return nil
	})

	// scheduled for the next minute, through notify to the mail sink and ntfy
	at := time.Now().UTC().Add(time.Minute).Truncate(time.Minute)
	if time.Until(at) < 20*time.Second {
		at = at.Add(time.Minute)
	}
	var rp Report
	r.do("POST", "/api/reports", Report{Name: "Ops daily", Dashboard: board.Slug, Time: &TimeRange{From: "now-1h", To: "now"}, Formats: []string{"pdf", "png"},
		Every: "daily", At: at.Format("15:04"), TZ: "UTC", Send: "server/notify", Channels: "mail,phone", Message: "Good morning from the test"}, &rp)
	mailsBefore := len(r.smtp.all())
	var mail smtpMail
	waitFor(t, time.Until(at)+90*time.Second, "the scheduled report's mail", func() error {
		if m := r.smtp.all(); len(m) > mailsBefore {
			mail = m[len(m)-1]
			return nil
		}
		return fmt.Errorf("no mail yet")
	})
	var reports []struct {
		ID  string
		Run *ReportRun
	}
	waitFor(t, 30*time.Second, "the report's run to be saved", func() error { // saved once notify has answered, just after the mail
		r.do("GET", "/api/reports", nil, &reports)
		if len(reports) != 1 || reports[0].Run == nil {
			return fmt.Errorf("the run: %+v", reports)
		}
		return nil
	})
	if run := reports[0].Run; !run.OK || run.By != "schedule" || len(run.Files) != 2 {
		t.Errorf("the run: %+v", run)
	}
	subject, text, files := attachments(t, mail.Data)
	if !strings.Contains(subject, "Ops daily") || !strings.Contains(text, "Good morning from the test") || !slices.Contains(mail.To, "ops@example.test") {
		t.Errorf("the mail: %q %q %v", subject, text, mail.To)
	}
	var pdf, img []byte
	for name, b := range files {
		switch {
		case strings.HasSuffix(name, ".pdf"):
			pdf = b
		case strings.HasSuffix(name, ".png"):
			img = b
		}
	}
	if pdf == nil || img == nil {
		t.Fatalf("attachments: %v", slices.Collect(mapsKeys(files)))
	}
	r.checkReportPDF(pdf)
	im, err := png.Decode(bytes.NewReader(img))
	if err != nil || im.Bounds().Dx() != 1200 || im.Bounds().Dy() < 800 {
		t.Errorf("the PNG: %v %v", err, im.Bounds())
	}

	// ntfy: the message, then the files
	waitFor(t, 30*time.Second, "the report on ntfy", func() error {
		var msg bool
		names := map[string]int{}
		for _, m := range r.ntfy.all() {
			if m.Topic != "alerts" {
				continue
			}
			if m.Method == "POST" && strings.Contains(m.Header.Get("Title"), "Ops daily") {
				msg = true
			}
			if fn := m.Header.Get("Filename"); m.Method == "PUT" && fn != "" {
				names[filepath.Ext(fn)] = len(m.Body)
			}
		}
		if !msg || names[".pdf"] != len(pdf) || names[".png"] != len(img) {
			return fmt.Errorf("message %v, files %v (pdf %d, png %d bytes)", msg, names, len(pdf), len(img))
		}
		return nil
	})

	// Report now: made and sent at once
	var run ReportRun
	r.do("POST", "/api/reports/"+rp.ID+"/run", nil, &run)
	if !run.OK || run.By != "admin" {
		t.Errorf("report now: %+v", run)
	}
	waitFor(t, 30*time.Second, "report now's mail", func() error {
		if len(r.smtp.all()) < mailsBefore+2 {
			return fmt.Errorf("%d mails", len(r.smtp.all()))
		}
		return nil
	})
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// checkReportPDF opens a report's PDF with poppler's pdfinfo and pdftotext and with Ghostscript, as far as they're on
// the machine, and looks for what the dashboard shows.
func (r *opsRig) checkReportPDF(pdf []byte) {
	t := r.t
	t.Helper()
	if !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		t.Fatalf("not a PDF: %.40q", pdf)
	}
	f := filepath.Join(t.TempDir(), "report.pdf")
	os.WriteFile(f, pdf, 0o644)
	if _, err := exec.LookPath("pdfinfo"); err == nil {
		out, err := exec.Command("pdfinfo", f).CombinedOutput()
		if err != nil || bytes.Contains(out, []byte("Error")) || !regexp.MustCompile(`Pages:\s+[1-9]`).Match(out) {
			t.Errorf("pdfinfo: %v\n%s", err, out)
		}
	}
	if _, err := exec.LookPath("pdftotext"); err == nil {
		var stderr bytes.Buffer
		cmd := exec.Command("pdftotext", "-layout", f, "-")
		cmd.Stderr = &stderr
		text, err := cmd.Output()
		if err != nil || stderr.Len() > 0 {
			t.Errorf("pdftotext: %v\n%s", err, stderr.Bytes())
		}
		for _, want := range []string{"Ops daily", "Time to first byte", "Failed checks", "Probe from a1", "a1 system", "Weather in Rome",
			"Load tests", "Requests/s", "Probes up", "Grafana down", "github", "Checks failing"} {
			if !bytes.Contains(bytes.ToLower(text), []byte(strings.ToLower(want))) { // widget titles are drawn in capitals
				t.Errorf("pdftotext doesn't find %q in:\n%s", want, text)
			}
		}
	}
	if _, err := exec.LookPath("gs"); err == nil {
		out, err := exec.Command("gs", "-q", "-dNOPAUSE", "-dBATCH", "-dSAFER", "-sDEVICE=nullpage", f).CombinedOutput()
		if err != nil || len(bytes.TrimSpace(out)) > 0 {
			t.Errorf("ghostscript: %v\n%s", err, out)
		}
	}
}

// ---- the SLO on the probe's up

func testOpsSLO(t *testing.T, r *opsRig) {
	type sloView struct {
		SLO
		Status sloStatus
	}
	get := func() sloView {
		var v sloView
		r.do("GET", "/api/slos/probes", nil, &v)
		return v
	}
	// its burn-rate alerts are the scheduler's rules
	waitFor(t, 30*time.Second, "the burn-rate rules in the scheduler", func() error {
		v := get()
		var ids []string
		for _, a := range v.Status.Alerts {
			ids = append(ids, a.ID)
		}
		if !slices.Equal(ids, []string{"slo-probes-fast", "slo-probes-medium", "slo-probes-slow"}) {
			return fmt.Errorf("alerts %+v", v.Status.Alerts)
		}
		return nil
	})
	// recorded live at a 5-minute mark since it was made
	mark := r.sloMade.Truncate(sloEvery).Add(sloEvery)
	var live sloView
	waitFor(t, time.Until(mark)+90*time.Second, "a recording", func() error {
		live = get()
		if live.Status.Fill != nil && !live.Status.Fill.Done || live.Status.Total == 0 || live.Status.SLI == nil {
			return fmt.Errorf("status %+v", live.Status)
		}
		return nil
	})
	t.Logf("live: %g good of %g, SLI %g%%, budget left %g, burn %v", live.Status.Good, live.Status.Total, *live.Status.SLI, live.Status.Remaining, live.Status.Burn)

	// once Grafana's outage is in a recorded 5 minutes, the fast burn fires and opens an incident
	if !r.outage.IsZero() {
		after := r.outage.Truncate(sloEvery).Add(sloEvery)
		waitFor(t, time.Until(after)+3*time.Minute, "the fast burn firing", func() error {
			v := get()
			for _, a := range v.Status.Alerts {
				if a.ID == "slo-probes-fast" && a.State == "firing" {
					return nil
				}
			}
			return fmt.Errorf("good %g of %g, burn %v, alerts %+v", v.Status.Good, v.Status.Total, v.Status.Burn, v.Status.Alerts)
		})
		waitFor(t, 30*time.Second, "the fast burn's incident", func() error {
			if in := r.incident("fast burn"); in == nil || in.Severity != "critical" {
				return fmt.Errorf("%+v", in)
			}
			return nil
		})
		live = get()
		if live.Status.Good >= live.Status.Total || live.Status.Remaining >= 1 {
			t.Errorf("the outage doesn't show: %+v", live.Status)
		}
	}

	// a longer window fills its past in again from the probe's history: the same counts
	v := get()
	v.Window = "30d"
	r.do("PUT", "/api/slos/probes", v.SLO, nil)
	var filled sloView
	waitFor(t, 45*time.Second, "the fill", func() error { // days with little in them go one after another
		filled = get()
		if filled.Status.Fill != nil || filled.Window != "30d" {
			return fmt.Errorf("window %s, fill %+v", filled.Window, filled.Status.Fill)
		}
		return nil
	})
	if filled.Status.Problem != "" || filled.Status.Total < v.Status.Total*0.95 || filled.Status.Total > v.Status.Total*1.05+20 ||
		(filled.Status.Total-filled.Status.Good) < (v.Status.Total-v.Status.Good)*0.9 {
		t.Errorf("filled in: %g good of %g; recorded live: %g of %g", filled.Status.Good, filled.Status.Total, v.Status.Good, v.Status.Total)
	}
}

// ---- a fake ntfy server and an SMTP sink

type ntfyMsg struct {
	Method, Topic string
	Header        http.Header
	Body          []byte
}

type fakeNtfy struct {
	url  string
	mu   sync.Mutex
	msgs []ntfyMsg
}

func startFakeNtfy(t *testing.T) *fakeNtfy {
	f := &fakeNtfy{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(req.Body, 32<<20))
		f.mu.Lock()
		f.msgs = append(f.msgs, ntfyMsg{req.Method, strings.TrimPrefix(req.URL.Path, "/"), req.Header.Clone(), b})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"x%d","event":"message"}`, time.Now().UnixNano())
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	f.url = ln.Addr().String()
	return f
}

func (f *fakeNtfy) all() []ntfyMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.msgs)
}

type smtpMail struct {
	From string
	To   []string
	Data []byte
}

type smtpSink struct {
	addr string
	mu   sync.Mutex
	mail []smtpMail
}

// startSMTPSink answers SMTP enough for curl to send mail, and keeps what it gets.
func startSMTPSink(t *testing.T) *smtpSink {
	s := &smtpSink{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s.addr = ln.Addr().String()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *smtpSink) serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Minute))
	rd := bufio.NewReader(c)
	say := func(l string) { fmt.Fprintf(c, "%s\r\n", l) }
	say("220 sink ESMTP")
	var m smtpMail
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"):
			say("250-sink")
			say("250-8BITMIME")
			say("250 SIZE 52428800")
		case strings.HasPrefix(cmd, "HELO"):
			say("250 sink")
		case strings.HasPrefix(cmd, "MAIL FROM:"):
			m = smtpMail{From: strings.Trim(strings.TrimSpace(line)[10:], "<> ")}
			say("250 ok")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			m.To = append(m.To, strings.Trim(strings.TrimSpace(line)[8:], "<> "))
			say("250 ok")
		case cmd == "DATA":
			say("354 go on")
			var data bytes.Buffer
			for {
				l, err := rd.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" || l == ".\n" {
					break
				}
				data.WriteString(strings.TrimPrefix(l, "."))
			}
			m.Data = data.Bytes()
			s.mu.Lock()
			s.mail = append(s.mail, m)
			s.mu.Unlock()
			say("250 queued")
		case cmd == "QUIT":
			say("221 bye")
			return
		case cmd == "RSET" || cmd == "NOOP":
			say("250 ok")
		default:
			say("502 not here")
		}
	}
}

func (s *smtpSink) all() []smtpMail {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.mail)
}

// attachments are a mail's parts with a file name, decoded, by name.
func attachments(t *testing.T, data []byte) (subject string, text string, files map[string][]byte) {
	t.Helper()
	msg, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("not a mail: %v\n%.2000s", err, data)
	}
	dec := new(mime.WordDecoder)
	subject, _ = dec.DecodeHeader(msg.Header.Get("Subject"))
	files = map[string][]byte{}
	var walk func(h textproto, body io.Reader)
	walk = func(h textproto, body io.Reader) {
		mt, params, _ := mime.ParseMediaType(h.Get("Content-Type"))
		if strings.HasPrefix(mt, "multipart/") {
			mr := multipart.NewReader(body, params["boundary"])
			for {
				p, err := mr.NextRawPart()
				if err != nil {
					return
				}
				walk(textproto(p.Header), p)
			}
		}
		b, _ := io.ReadAll(body)
		if strings.EqualFold(h.Get("Content-Transfer-Encoding"), "base64") {
			b, _ = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(b)), ""))
		}
		_, dp, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
		if name := cmp.Or(dp["filename"], params["name"]); name != "" {
			files[name] = b
		} else if strings.HasPrefix(mt, "text/") || mt == "" {
			text += string(b)
		}
	}
	walk(textproto(msg.Header), msg.Body)
	return subject, text, files
}

type textproto map[string][]string

func (h textproto) Get(k string) string { return http.Header(h).Get(k) }

var _ = png.Decode
