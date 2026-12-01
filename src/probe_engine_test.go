package unidash

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var probeCheckColumns = map[string]string{"id": "text", "name": "text", "group": "text", "enabled": "bool", "every": "real", "timeout": "real",
	"http": "json", "steps": "json", "tcp": "json", "ping": "json", "dns": "json", "cert": "json"}

// testOwnAPI is module test's stand-in for the API, with a module's records tables and moved settings, and the way to
// it as an engine built into unidash has it.
func testOwnAPI(t *testing.T, id string, moved map[string]string, tables map[string]RecordTable) (*fakeAPI, ownAPI) {
	t.Helper()
	m := &Module{ID: id, Manifest: Manifest{Keep: 1, Records: tables}}
	for key, table := range moved {
		m.Settings = append(m.Settings, Setting{Key: key, Label: key, Moved: table})
	}
	a, err := startFakeAPI(m, "server/"+id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.close)
	return a, ownAPI{base: a.url, token: a.token, module: id}
}

// TestCheckRows: the old Checks setting, as lines or JSON, becomes rows of the checks table that run as it did.
func TestCheckRows(t *testing.T) {
	text := `[{"name": "site", "url": "https://example.com/", "match": "ok", "every": 30},
		{"name": "login", "steps": [{"url": "https://example.com/login", "extract": {"t": "json:token"}}, {"url": "https://example.com/me"}], "insecure": true},
		{"name": "redis", "type": "tcp", "host": "redis.lan:6379", "send": "PING\r\n", "expect": "PONG", "timeout": 3},
		{"name": "bad", "url": "https://example.com/", "regex": "("}, null]`
	rows, err := checkRows(text)
	if err != nil || len(rows) != 4 {
		t.Fatalf("%v %v", rows, err)
	}
	if r := rows[0]; r["id"] != "c1" || r["name"] != "site" || fmt.Sprint(r["every"]) != "30" || fmt.Sprint(r["http"]) != "map[match:ok url:https://example.com/]" || r["enabled"] != true {
		t.Errorf("an HTTP check: %v", r)
	}
	if r := rows[1]["steps"].(map[string]any); r["insecure"] != true || len(r["steps"].([]any)) != 2 || rows[1]["insecure"] != nil {
		t.Errorf("a steps check: %v", rows[1])
	}
	if r := rows[2]; fmt.Sprint(r["tcp"]) != "map[expect:PONG host:redis.lan:6379 send:PING\r\n]" || fmt.Sprint(r["timeout"]) != "3" {
		t.Errorf("a TCP check: %v", r)
	}
	b, _ := json.Marshal(rows)
	// through the records API and back, as the engine reads them
	var back []map[string]any
	json.Unmarshal(b, &back)
	back[0]["group"] = "web"
	defs := checkDefs(back, 60)
	old, err := parseChecks(text[:strings.Index(text, `,
		{"name": "bad"`)]+"]", 60) // the three that are right, as the setting ran them
	if err != nil || len(old) != 3 {
		t.Fatalf("%v %v", old, err)
	}
	for i, d := range defs[:3] {
		if d.c == nil || d.problem != "" || d.c.Name != old[i].Name || d.c.Type != old[i].Type || d.c.target() != old[i].target() || d.c.Every != old[i].Every || d.c.Timeout != old[i].Timeout {
			t.Errorf("check %d: %+v (%s), want %+v", i, d.c, d.problem, old[i])
		}
	}
	if defs[0].group != "web" || defs[1].c.Insecure != true || len(defs[1].c.Steps) != 2 || defs[2].c.Send != "PING\r\n" {
		t.Errorf("options: %+v %+v %+v", defs[0], defs[1].c, defs[2].c)
	}
	if defs[3].c != nil || !strings.Contains(defs[3].problem, "regex") {
		t.Errorf("a wrong check is a row that says why: %+v", defs[3])
	}
	if rows, err := checkRows("gw: ping 10.0.0.1\nmail: dns example.com MX @1.1.1.1"); err != nil || fmt.Sprint(rows[0]["ping"], rows[1]["dns"]) != "map[host:10.0.0.1] map[host:example.com record:MX server:1.1.1.1]" {
		t.Errorf("lines: %v %v", rows, err)
	}
	for text, want := range map[string]string{
		`[{"name": "a", "type": "smtp"}]`: `not "smtp"`,
		"what is this":                    "line 1: write it as name: target",
	} {
		if _, err := checkRows(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", text, err)
		}
	}
	// rows the form made: a kind, or none; one name twice; off
	defs = checkDefs([]map[string]any{
		{"id": "c1", "name": "a", "tcp": map[string]any{"host": "x:1"}},
		{"id": "c2", "name": "a", "ping": map[string]any{"host": "x"}},
		{"id": "c3", "name": "b"},
		{"id": "c4", "name": "c", "enabled": false, "cert": map[string]any{"host": "x", "tiemout": 1}},
		{"id": "c5", "dns": "x"},
	}, 0)
	for i, want := range []string{"", "another check is called a", "pick a kind", `unknown field "tiemout"`, "isn't an object"} {
		if d := defs[i]; !strings.Contains(d.problem, want) || (want == "") != (d.c != nil) {
			t.Errorf("row %d: %+v, want %q", i, d, want)
		}
	}
	if defs[3].on || defs[4].name != "c5" {
		t.Errorf("off, and a name from the key: %+v %+v", defs[3], defs[4])
	}
}

// TestProberApply: checks change while it runs: one that didn't change carries on, a changed one starts again, a
// removed one stops, and off or broken ones don't run but show.
func TestProberApply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out lockedBuffer
	p := newProber(ctx, &out, nil, 3600)
	rows := []map[string]any{
		{"id": "c1", "name": "closed", "group": "lan", "tcp": map[string]any{"host": "127.0.0.1:1"}},
		{"id": "c2", "name": "resting", "enabled": false, "tcp": map[string]any{"host": "127.0.0.1:1"}},
		{"id": "c3", "name": "broken", "tcp": map[string]any{"host": "nowhere"}},
	}
	p.apply(checkDefs(rows, 3600))
	waitFor(t, func() bool { return strings.Contains(out.String(), `"check":"closed"`) })
	p.mu.Lock()
	first, states := p.tasks["c1"], fmt.Sprint(p.info["c1"].State, p.info["c2"].State, p.info["c3"].State, len(p.tasks))
	p.mu.Unlock()
	if first == nil || states != "downoffbroken1" {
		t.Fatalf("tasks and states: %s", states)
	}
	rows[0]["group"] = "office" // not what it runs: it carries on
	p.apply(checkDefs(rows, 3600))
	p.mu.Lock()
	same, group := p.tasks["c1"] == first, p.info["c1"].Group
	p.mu.Unlock()
	if !same || group != "office" {
		t.Errorf("a new group started it again (%v) or didn't show (%s)", !same, group)
	}
	rows[0]["timeout"], rows[1]["enabled"] = 2, true
	p.apply(checkDefs(rows, 3600))
	p.mu.Lock()
	changed, n := p.tasks["c1"] != first, len(p.tasks)
	p.mu.Unlock()
	if !changed || n != 2 || first.ctx.Err() == nil {
		t.Errorf("a changed check didn't start again, or one turned on didn't start: %v %d", changed, n)
	}
	p.apply(checkDefs(rows[2:], 3600))
	p.mu.Lock()
	n, list := len(p.tasks), len(p.info)
	_, kept := p.state["closed"]
	p.mu.Unlock()
	if n != 0 || list != 1 || kept {
		t.Errorf("removed checks still run (%d), show (%d) or count (%v)", n, list, kept)
	}
}

// lockedView is the widget's view while checks may be running.
func lockedView(p *prober) probeView {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.viewLocked()
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out")
		}
	}
}

// TestProbeView: the widget's lists, by group and name, and the certificates by days left.
func TestProbeView(t *testing.T) {
	var out lockedBuffer
	p := newProber(context.Background(), &out, nil, 0)
	for _, st := range []*checkState{
		{ID: "c1", Name: "web2", Group: "web.eu", State: "waiting"},
		{ID: "c2", Name: "web10", Group: "web.eu", State: "waiting"},
		{ID: "c3", Name: "nas", State: "broken", Error: "host must be host:port"},
		{ID: "c4", Name: "gw", Group: "Lan", State: "off"},
	} {
		p.info[st.ID] = st
	}
	days := 12.7
	p.report("c1", probeResult{Check: "web2", Type: "http", Up: 1, Duration: 0.1, DaysLeft: &days})
	v := p.viewLocked()
	var names []string
	for _, c := range v.List {
		names = append(names, c.Name+":"+c.State)
	}
	if strings.Join(names, " ") != "nas:broken gw:off web2:up web10:waiting" || v.Passing != 1 || v.Total != 4 {
		t.Errorf("list: %v, %d passing", names, v.Passing)
	}
	if len(v.Certs) != 1 || *v.Certs[0].Days != 12 || v.Down != 0 {
		t.Errorf("certs %v", v.Certs)
	}
}

// TestProbeMoveChecks: the old Checks setting moves into the records once, also when a move was cut short, and is
// taken away; one it can't read stays and says so; a row added later runs without a restart.
func TestProbeMoveChecks(t *testing.T) {
	a, own := testOwnAPI(t, "probe", map[string]string{"checks": "checks"}, map[string]RecordTable{"checks": {Key: "id", Write: "edit-checks", Columns: probeCheckColumns}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out lockedBuffer
	p := newProber(ctx, &out, nil, 3600)
	if err := a.seed(map[string][]map[string]any{"checks": {{"id": "c1", "name": "edited", "tcp": map[string]any{"host": "127.0.0.1:1"}}}}); err != nil {
		t.Fatal(err)
	}
	p.setting = "one: tcp 127.0.0.1:1\ntwo: tcp 127.0.0.1:2"
	rows, _, err := own.records(ctx, "checks")
	p.load(ctx, own, rows, err)
	if n, _ := a.rows("checks"); n != 2 || !a.wasDeleted("checks") || p.setting != "" || p.moveErr != "" {
		t.Errorf("moved: %d rows, deleted %v, %q", n, a.wasDeleted("checks"), p.moveErr)
	}
	p.mu.Lock()
	name := p.info["c1"].Name
	p.mu.Unlock()
	if name != "edited" {
		t.Errorf("a row there already was written over: %s", name)
	}
	own.batch(ctx, "checks", []map[string]any{{"id": "c9", "name": "new", "ping": map[string]any{"host": "127.0.0.1"}}}, nil)
	rows, _, err = own.records(ctx, "checks")
	p.load(ctx, own, rows, err)
	p.mu.Lock()
	n := len(p.tasks)
	p.mu.Unlock()
	if n != 3 {
		t.Errorf("a new row isn't running: %d tasks", n)
	}

	p2 := newProber(ctx, &lockedBuffer{}, nil, 0)
	p2.setting = "not a check"
	p2.load(ctx, own, rows, nil)
	if v := lockedView(p2); !strings.Contains(v.Problem, "stays as it was") || !strings.Contains(v.Problem, "line 1") {
		t.Errorf("a setting it can't read: %q", v.Problem)
	}
	p2.load(ctx, own, nil, fmt.Errorf("503"))
	if v := lockedView(p2); !strings.Contains(v.Problem, "Can't read its checks: 503") || len(v.List) != 3 {
		t.Errorf("records it can't read: %q, %d checks kept", v.Problem, len(v.List))
	}
}

// TestProbeKeptChecks: on an agent the probe keeps the checks it read, privately; when it starts while the server can't
// be reached it runs those, and once the server is back it runs the server's instead, and keeps them. Not on a server.
func TestProbeKeptChecks(t *testing.T) {
	state := t.TempDir()
	t.Setenv("UNIDASH_ROLE", "agent")
	t.Setenv("UNIDASH_STATE", state)
	a, own := testOwnAPI(t, "probe", nil, map[string]RecordTable{"checks": {Key: "id", Write: "edit-checks", Columns: probeCheckColumns}})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer site.Close()
	if err := a.seed(map[string][]map[string]any{"checks": {{"id": "c1", "name": "site", "http": map[string]any{"url": site.URL}}}}); err != nil {
		t.Fatal(err)
	}
	server := &tcpFront{to: strings.TrimPrefix(a.url, "http://")} // the server, which goes away and comes back
	server.start(t)
	defer server.stop()
	live := own
	own.base = "http://" + server.addr
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, _, err := own.recordsKept(ctx, "checks"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(state, "records.checks.json")
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("kept: %v %v", fi, err)
	}

	server.stop()
	var out lockedBuffer
	p := newProber(ctx, &out, nil, 3600)
	defer p.wg.Wait()
	defer cancel()
	rows, has, err := own.recordsKept(ctx, "checks")
	if !has || err == nil || len(rows) != 1 {
		t.Fatalf("while the server can't be reached: %v %v %v", rows, has, err)
	}
	p.follow(ctx, own, rows, err)
	waitFor(t, func() bool { return strings.Contains(out.String(), `"check":"site"`) })
	if v := lockedView(p); v.Passing != 1 || !strings.Contains(v.Problem, "runs those it read last") {
		t.Errorf("the kept check: %d passing, %q", v.Passing, v.Problem)
	}

	if err := live.batch(ctx, "checks", []map[string]any{{"id": "c2", "name": "closed", "tcp": map[string]any{"host": "127.0.0.1:1"}}}, []string{"c1"}); err != nil {
		t.Fatal(err)
	}
	server.start(t) // the follow tries again within 2 s
	waitFor(t, func() bool {
		b, _ := os.ReadFile(file)
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.info["c2"] != nil && p.info["c1"] == nil && p.recErr == "" && strings.Contains(string(b), "closed") && !strings.Contains(string(b), "site")
	})

	t.Setenv("UNIDASH_ROLE", "server")
	t.Setenv("UNIDASH_STATE", t.TempDir())
	if _, _, err := live.recordsKept(ctx, "checks"); err != nil {
		t.Fatal(err)
	}
	if list, _ := os.ReadDir(os.Getenv("UNIDASH_STATE")); len(list) != 0 {
		t.Errorf("a server source keeps its rows: %v", list)
	}
}

// tcpFront passes connections on to the address to, from its own address, which stays the same as it stops and starts.
type tcpFront struct {
	addr, to string
	mu       sync.Mutex
	ln       net.Listener
	conns    []net.Conn
}

func (f *tcpFront) start(t *testing.T) {
	ln, err := net.Listen("tcp", cmp.Or(f.addr, "127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.ln, f.addr = ln, ln.Addr().String()
	f.mu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			d, err := net.Dial("tcp", f.to)
			if err != nil {
				c.Close()
				continue
			}
			f.mu.Lock()
			f.conns = append(f.conns, c, d)
			f.mu.Unlock()
			go io.Copy(d, c)
			go io.Copy(c, d)
		}
	}()
}

func (f *tcpFront) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ln.Close()
	for _, c := range f.conns {
		c.Close()
	}
	f.conns = nil
}

// TestProbeRunNow: Run now runs a check at once and says how it came out, or all of them; an off or unknown one is an
// error.
func TestProbeRunNow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out lockedBuffer
	p := newProber(ctx, &out, nil, 3600)
	p.apply(checkDefs([]map[string]any{
		{"id": "c1", "name": "site", "http": map[string]any{"url": srv.URL}},
		{"id": "c2", "name": "closed", "tcp": map[string]any{"host": "127.0.0.1:1"}},
		{"id": "c3", "name": "resting", "enabled": false, "tcp": map[string]any{"host": "127.0.0.1:1"}},
	}, 3600))
	before := strings.Count(out.String(), `"check":"site"`)
	if reply, err := p.runNow("site", 5*time.Second); err != nil || !strings.HasPrefix(reply, "site is up: ") || strings.Count(out.String(), `"check":"site"`) <= before {
		t.Errorf("run site: %q %v", reply, err)
	}
	if reply, err := p.runNow("c2", 5*time.Second); err != nil || !strings.HasPrefix(reply, "closed is down: ") {
		t.Errorf("run closed by its key: %q %v", reply, err)
	}
	if reply, err := p.runNow("", 5*time.Second); err != nil || reply != "1 of 2 checks up; down: closed" {
		t.Errorf("run all: %q %v", reply, err)
	}
	for name, want := range map[string]string{"resting": "resting is off", "nope": `no check called "nope"`} {
		if _, err := p.runNow(name, time.Second); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	dir := t.TempDir()
	if err := serveSocket(ctx, dir, 5*time.Second, func(cmd, arg string) (string, error) { return p.runNow(arg, 5*time.Second) }); err != nil {
		t.Fatal(err)
	}
	if reply, err := tellSocket(dir, "the probe", "run site", 5*time.Second); err != nil || !strings.HasPrefix(reply, "site is up") {
		t.Errorf("through the socket: %q %v", reply, err)
	}
}
