package unidash

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Modules that take pushes: meter makes each one a message, conv hands each one to its script, which wraps it in
// {"got": …}, once exits at its first start and then reads one each time, stuck never reads, lines is a log module
// taking messages.
var pushModulesT = map[string][2]string{
	"meter": {`{"name":"Meter","push":"message","keep":20,"interval":3600}`, "#!/bin/sh\nexit 0\n"},
	"conv":  {`{"name":"Conv","push":"stdin","keep":20}`, "#!/bin/sh\nwhile read -r line; do printf '{\"got\":%s}\\n' \"$line\"; done\n"},
	"once": {`{"name":"Once","push":"stdin","keep":20,"interval":3600}`, "#!/bin/sh\necho start >> \"$UNIDASH_STATE/starts\"\n" +
		"[ -f \"$UNIDASH_STATE/read\" ] || { touch \"$UNIDASH_STATE/read\"; exit 0; }\nread -r line && printf '{\"got\":%s}\\n' \"$line\"\n"},
	"stuck": {`{"name":"Stuck","push":"stdin"}`, "#!/bin/sh\nexec sleep 600\n"},
	"lines": {`{"name":"Lines","push":"message","logs":{"line":"msg"}}`, "#!/bin/sh\nexit 0\n"},
}

// pushRig is a rig (actions_test.go) with pushModulesT, and a source of each named after it, besides fill's.
func pushRig(t *testing.T, fill func(*State)) *rig {
	t.Helper()
	g := newRig(t, nil)
	for id, m := range pushModulesT {
		writeModule(t, g.mods, id, m[0])
		os.WriteFile(filepath.Join(g.mods, id, "run"), []byte(m[1]), 0o755)
	}
	g.s.setModules(loadModules(g.mods), nil)
	var insts map[string]*Instance
	g.s.st.update(func(st *State) error {
		for id := range pushModulesT {
			st.Instances[id] = &Instance{Module: id, Settings: map[string]string{}}
		}
		if fill != nil {
			fill(st)
		}
		insts = st.Instances
		return nil
	})
	for name, in := range insts {
		g.s.startRunner(name, in)
	}
	return g
}

// pushT sends a push: how is "bearer", "basic", "query" or "" (no key).
func pushT(t *testing.T, g *rig, method, source, how, key, ctype, body, query string) (int, http.Header, string) {
	t.Helper()
	q := url.Values{}
	if query != "" {
		q, _ = url.ParseQuery(query)
	}
	if how == "query" {
		q.Set("key", key)
	}
	u := g.url + "/api/push/" + source
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, _ := http.NewRequest(method, u, strings.NewReader(body))
	switch how {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+key)
	case "basic":
		req.SetBasicAuth("device", key)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func makeKeyT(t *testing.T, g *rig, source string) string {
	t.Helper()
	code, body := g.call("POST", "/api/instances/"+source+"/push-key", "sess", "")
	var out struct{ Key string }
	if json.Unmarshal([]byte(body), &out); code != http.StatusOK || !strings.HasPrefix(out.Key, "udk_") {
		t.Fatalf("making a push key for %s: %d %s", source, code, body)
	}
	return out.Key
}

func forgetTries(s *Server) {
	s.logins.mu.Lock()
	s.logins.fails = nil
	s.logins.mu.Unlock()
}

// lastMsg is a feed's newest message, waiting for one that has want in it.
func lastMsg(t *testing.T, g *rig, feed, want string) string {
	t.Helper()
	var got string
	g.wait(feed, "a message with "+want, func(f feedState) bool { got = f.last(); return strings.Contains(got, want) })
	return got
}

func TestDevicePushAuth(t *testing.T) {
	g := pushRig(t, func(st *State) {
		st.Instances["probe"] = &Instance{Module: "probe", Settings: map[string]string{}, PushKey: hashToken("udk_probe")}
	})
	key, other := makeKeyT(t, g, "meter"), makeKeyT(t, g, "conv")
	for i, how := range []string{"bearer", "basic", "query"} {
		if code, _, body := pushT(t, g, "POST", "meter", how, key, "application/json", `{"n":`+string(rune('1'+i))+`}`, ""); code != http.StatusNoContent {
			t.Errorf("key as %s: %d %s", how, code, body)
		}
		lastMsg(t, g, "server/meter", `{"n":`+string(rune('1'+i))+`}`)
	}
	for _, c := range []struct{ what, source, how, key string }{
		{"no key", "meter", "", ""},
		{"a wrong key", "meter", "bearer", "udk_WRONG"},
		{"another source's key", "meter", "bearer", other},
		{"a key of a source without one", "once", "bearer", key},
		{"an unknown source", "nope", "bearer", key},
	} {
		forgetTries(g.s)
		if code, h, body := pushT(t, g, "POST", c.source, c.how, c.key, "application/json", `{}`, ""); code != http.StatusUnauthorized || h.Get("WWW-Authenticate") == "" {
			t.Errorf("%s: %d %s", c.what, code, body)
		}
	}
	// Replaced, the old key stops working at once; removed, none does.
	newKey := makeKeyT(t, g, "meter")
	if code, _, _ := pushT(t, g, "POST", "meter", "bearer", key, "", `{}`, ""); code != http.StatusUnauthorized {
		t.Errorf("the replaced key: %d", code)
	}
	if code, _, _ := pushT(t, g, "POST", "meter", "bearer", newKey, "", `{}`, ""); code != http.StatusNoContent {
		t.Errorf("the new key: %d", code)
	}
	if code, body := g.call("DELETE", "/api/instances/meter/push-key", "sess", ""); code != http.StatusNoContent {
		t.Fatalf("removing the key: %d %s", code, body)
	}
	if code, _, _ := pushT(t, g, "POST", "meter", "bearer", newKey, "", `{}`, ""); code != http.StatusUnauthorized {
		t.Errorf("a removed key: %d", code)
	}
	// A key only for modules that take pushes; a source whose module doesn't (any more) answers 404.
	if code, body := g.call("POST", "/api/instances/probe/push-key", "sess", ""); code != http.StatusBadRequest {
		t.Errorf("a key for a module without pushes: %d %s", code, body)
	}
	if code, _, body := pushT(t, g, "POST", "probe", "bearer", "udk_probe", "", `{}`, ""); code != http.StatusNotFound {
		t.Errorf("a module without pushes: %d %s", code, body)
	}
	// Saving the source's settings keeps its key, and the list says it has one, never what it is.
	if code, body := g.call("PUT", "/api/instances/conv", "sess", `{"module":"conv","settings":{}}`); code != http.StatusNoContent {
		t.Fatalf("saving conv: %d %s", code, body)
	}
	if code, _, body := pushT(t, g, "POST", "conv", "bearer", other, "", `{}`, ""); code != http.StatusNoContent {
		t.Errorf("the key after saving the source: %d %s", code, body)
	}
	_, list := g.call("GET", "/api/instances", "sess", "")
	if !strings.Contains(list, `"name":"conv","module":"conv"`) || !strings.Contains(list, `"pushKey":true`) || strings.Contains(list, hashToken(other)) {
		t.Errorf("the sources list: %s", list)
	}
	// Making and removing keys is audited, without the key; pushes aren't.
	var all string
	for _, e := range g.s.auditEntries(100, "1 = 1") {
		all += e.What + " " + e.Error + "\n"
	}
	if !strings.Contains(all, "Made a new push key for source meter") || !strings.Contains(all, "Removed the push key of source meter") ||
		strings.Contains(all, key) || strings.Contains(all, "/api/push") {
		t.Errorf("audit log:\n%s", all)
	}
	// Wrong keys cost time: after 5 from an address, it waits, even with the right key.
	forgetTries(g.s)
	for range 5 {
		pushT(t, g, "POST", "conv", "bearer", "udk_guess", "", `{}`, "")
	}
	if code, h, _ := pushT(t, g, "POST", "conv", "bearer", other, "", `{}`, ""); code != http.StatusTooManyRequests || h.Get("Retry-After") == "" {
		t.Errorf("after 5 wrong keys: %d %v", code, h)
	}
}

func TestDevicePushMessage(t *testing.T) {
	g := pushRig(t, nil)
	key := makeKeyT(t, g, "meter")
	ok := func(method, ctype, body, query, want string) {
		t.Helper()
		if code, _, b := pushT(t, g, method, "meter", "query", key, ctype, body, query); code != http.StatusNoContent {
			t.Fatalf("%s %s: %d %s", method, query, code, b)
		}
		if got := lastMsg(t, g, "server/meter", want); got != want {
			t.Errorf("%s %s: %s, not %s", method, query, got, want)
		}
	}
	// A JSON body on one line, and fields with numbers as numbers.
	ok("POST", "application/json", "{\n  \"temp\": 21.5,\r\n  \"on\": true\n}\n", "", `{"temp":21.5,"on":true}`)
	ok("GET", "", "", "temp=21.5&power=-3&zip=007&big=12345678901234567890&name=desk&e=1e3&odd=1.",
		`{"big":12345678901234567890,"e":1e3,"name":"desk","odd":"1.","power":-3,"temp":21.5,"zip":"007"}`)
	ok("POST", "application/x-www-form-urlencoded", "w=5&state=on&key=x", "", `{"state":"on","w":5}`)
	// JSON as curl -d sends it, as a form; no body: the URL's fields.
	ok("POST", "application/x-www-form-urlencoded", `{"temp": 20}`, "", `{"temp":20}`)
	ok("POST", "", "", "volts=230", `{"volts":230}`)
	if code, _, body := pushT(t, g, "POST", "meter", "bearer", key, "text/plain", "not json", ""); code != http.StatusBadRequest {
		t.Errorf("a body that isn't JSON: %d %s", code, body)
	}
	r := *g.s.rule()
	r.MaxMessage = 1024
	g.s.rules.Store(&r)
	if code, _, body := pushT(t, g, "POST", "meter", "bearer", key, "", `{"pad":"`+strings.Repeat("x", 1100)+`"}`, ""); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over the largest message: %d %s", code, body)
	}
	if code, _, body := pushT(t, g, "GET", "meter", "bearer", key, "", "", "pad="+strings.Repeat("x", 1100)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("fields over the largest message: %d %s", code, body)
	}
	// Pushes a second per source: past them, 429 with Retry-After.
	r.SourcePushRate = 2
	g.s.rules.Store(&r)
	var refused http.Header
	for range 10 {
		if code, h, _ := pushT(t, g, "POST", "meter", "bearer", key, "", `{}`, ""); code == http.StatusTooManyRequests {
			refused = h
		}
	}
	if refused == nil || refused.Get("Retry-After") != "1" {
		t.Errorf("10 pushes at once at 2 a second: %v", refused)
	}
}

func TestDevicePushStdin(t *testing.T) {
	g := pushRig(t, nil)
	key := makeKeyT(t, g, "conv")
	if code, _, body := pushT(t, g, "POST", "conv", "bearer", key, "application/json", `{"w": 5}`, "id=plug-1"); code != http.StatusNoContent {
		t.Fatalf("push: %d %s", code, body)
	}
	var got struct {
		Got struct {
			Method, Type, From string
			Query              map[string]string
			Body               json.RawMessage
			Base64             []byte
			Time               int64
		}
	}
	json.Unmarshal([]byte(lastMsg(t, g, "server/conv", `"got"`)), &got)
	p := got.Got
	if p.Method != "POST" || p.Type != "application/json" || p.From != "127.0.0.1" || !reflect.DeepEqual(p.Query, map[string]string{"id": "plug-1"}) ||
		string(p.Body) != `{"w":5}` || p.Base64 != nil || time.Since(time.UnixMilli(p.Time)) > time.Minute {
		t.Errorf("the line the script read: %+v", p)
	}
	pushT(t, g, "GET", "conv", "query", key, "", "", "temp=21.5")
	if m := lastMsg(t, g, "server/conv", `"GET"`); !strings.Contains(m, `"query":{"temp":"21.5"}`) || strings.Contains(m, key) {
		t.Errorf("a GET: %s", m)
	}
	pushT(t, g, "POST", "conv", "bearer", key, "text/plain", "hello there", "")
	if m := lastMsg(t, g, "server/conv", "hello"); !strings.Contains(m, `"body":"hello there"`) {
		t.Errorf("text: %s", m)
	}
	pushT(t, g, "POST", "conv", "bearer", key, "application/octet-stream", "\xff\x00\x01", "")
	if m := lastMsg(t, g, "server/conv", "base64"); !strings.Contains(m, `"base64":"/wAB"`) {
		t.Errorf("binary: %s", m)
	}

	// A script that exited is started again for a push, not after its interval.
	once := makeKeyT(t, g, "once")
	g.s.mu.Lock()
	sr := g.s.runners["once"]
	g.s.mu.Unlock()
	for i, n := range []string{"1", "2"} {
		waitForT(t, "the script to exit", func() bool { st, _, _ := sr.state(); return st == "idle" })
		if code, _, body := pushT(t, g, "POST", "once", "bearer", once, "", `{"n":`+n+`}`, ""); code != http.StatusNoContent {
			t.Fatalf("a push to a script that exited: %d %s", code, body)
		}
		lastMsg(t, g, "server/once", `{"n":`+n+`}`)
		if b, _ := os.ReadFile(filepath.Join(g.s.stateDir("once"), "starts")); strings.Count(string(b), "start\n") != i+2 {
			t.Errorf("starts after push %s: %q", n, b)
		}
	}

	// A script that doesn't read: pushes queue up to a limit, then get 503, not more memory.
	stuck := makeKeyT(t, g, "stuck")
	big := `{"pad":"` + strings.Repeat("x", 2<<20) + `"}`
	refused := 0
	for range 12 {
		if code, h, _ := pushT(t, g, "POST", "stuck", "bearer", stuck, "", big, ""); code == http.StatusServiceUnavailable && h.Get("Retry-After") != "" {
			refused++
		}
	}
	if refused == 0 || refused > 5 {
		t.Errorf("%d of 12 pushes of 2 MB to a script that doesn't read were refused", refused)
	}
	// One that doesn't run takes none.
	g.s.stopRunner("conv")
	if code, _, body := pushT(t, g, "POST", "conv", "bearer", key, "", `{}`, ""); code != http.StatusServiceUnavailable {
		t.Errorf("a stopped script: %d %s", code, body)
	}
}

func TestDevicePushOrgs(t *testing.T) {
	g := pushRig(t, func(st *State) {
		st.OrgsOn = true
		st.Orgs = map[string]*Org{"2": {Name: "Two", Limits: Limits{LinesPerSec: 1}}}
		st.OrgModules = []string{"meter", "lines"}
		st.Instances["meter2"] = &Instance{Module: "meter", Settings: map[string]string{}, Org: 2, PushKey: hashToken("udk_two")}
		st.Instances["lines2"] = &Instance{Module: "lines", Settings: map[string]string{}, Org: 2, PushKey: hashToken("udk_lines")}
		st.Instances["conv2"] = &Instance{Module: "conv", Settings: map[string]string{}, Org: 2, PushKey: hashToken("udk_conv")}
	})
	key := makeKeyT(t, g, "meter")
	if code, body := g.call("POST", "/api/instances/meter2/push-key", "sess", ""); code != http.StatusNotFound {
		t.Errorf("a key for another organization's source: %d %s", code, body)
	}
	if code, _, _ := pushT(t, g, "POST", "meter", "bearer", "udk_two", "", `{}`, ""); code != http.StatusUnauthorized {
		t.Errorf("another organization's key: %d", code)
	}
	if code, _, _ := pushT(t, g, "POST", "meter2", "bearer", key, "", `{}`, ""); code != http.StatusUnauthorized {
		t.Errorf("a key of organization 1 to organization 2's source: %d", code)
	}
	if code, _, body := pushT(t, g, "POST", "meter2", "bearer", "udk_two", "", `{"x":1}`, ""); code != http.StatusNoContent {
		t.Fatalf("organization 2's own key: %d %s", code, body)
	}
	if f := g.s.hub.lookup("server/meter2"); f == nil || f.org() != 2 {
		t.Errorf("the feed isn't organization 2's")
	}
	// Its module isn't allowed for organizations: the source doesn't run, and takes nothing.
	if code, _, body := pushT(t, g, "POST", "conv2", "bearer", "udk_conv", "", `{}`, ""); code != http.StatusServiceUnavailable || !strings.Contains(body, "doesn't run") {
		t.Errorf("a source that doesn't run: %d %s", code, body)
	}
	// The organization's log lines a second: a log module's lines count, and once they're used up (here, by others),
	// a push is refused at the door rather than held.
	if code, _, body := pushT(t, g, "POST", "lines2", "bearer", "udk_lines", "", `{"msg":"hi"}`, ""); code != http.StatusNoContent {
		t.Fatalf("a line: %d %s", code, body)
	}
	g.s.quota.mu.Lock()
	lines, _ := g.s.quota.gate("lines org 2")
	g.s.quota.mu.Unlock()
	lines.take(5, 1)
	if code, _, body := pushT(t, g, "POST", "lines2", "bearer", "udk_lines", "", `{"msg":"hi"}`, ""); code != http.StatusTooManyRequests ||
		!strings.Contains(body, "over the organization's limit of 1 lines a second") {
		t.Errorf("lines over the organization's: %d %s", code, body)
	}
}

func TestDevicePushManifest(t *testing.T) {
	for _, c := range []struct {
		push string
		runs []string
		bad  bool
	}{{"", nil, false}, {"message", nil, false}, {"stdin", []string{"server"}, false}, {"body", nil, true}, {"message", []string{"agent"}, true}} {
		m := Manifest{Name: "x", Push: c.push, Runs: c.runs}
		if err := m.check("x"); (err != nil) != c.bad || err != nil && !strings.Contains(err.Error(), "push") {
			t.Errorf("push %q, runs %v: %v", c.push, c.runs, err)
		}
	}
	unknownKeys([]byte(`{"name":"x","push":"stdin"}`), reflect.TypeOf(Manifest{}), "", func(key string) {
		t.Errorf("module check calls %s unknown", key)
	})
	if roleFor("/api/push/meter") != "" {
		t.Error("pushes aren't for every instance, which passes them on to the source's")
	}
}

func TestDevicePushProvisioned(t *testing.T) {
	s, p, write := provTest(t)
	write("sources/s.json", `[{"name":"dev","module":"prom","settings":{"url":"http://a"}}]`)
	p.pass(s, true)
	s.st.update(func(st *State) error {
		c := *st.Instances["dev"]
		c.PushKey = "hash"
		st.Instances["dev"] = &c
		return nil
	})
	write("sources/s.json", `[{"name":"dev","module":"prom","settings":{"url":"http://b"}}]`)
	p.pass(s, true)
	s.st.view(func(st *State) {
		if in := st.Instances["dev"]; in.Settings["url"] != "http://b" || in.PushKey != "hash" {
			t.Errorf("the source changed by its file: %+v", in)
		}
	})
}

// TestDevicePushCluster: a push that reaches an instance not running the source goes on to the one that does, bigger
// than requests without a login are passed on, and lands in its feed; one through its script too.
func TestDevicePushCluster(t *testing.T) {
	u := pgURL(t)
	oldFor, oldEvery := leaseFor, leaseEvery
	leaseFor, leaseEvery = time.Second, 100*time.Millisecond
	t.Cleanup(func() { leaseFor, leaseEvery = oldFor, oldEvery })
	fastGossip(t)
	liveTimings(t)
	mods := t.TempDir()
	for _, id := range []string{"meter", "conv"} {
		writeModule(t, mods, id, pushModulesT[id][0])
		os.WriteFile(filepath.Join(mods, id, "run"), []byte(pushModulesT[id][1]), 0o755)
	}
	pushNode := func(name string, peers ...string) *node {
		db, err := sql.Open("pgx", u)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		n := newNode(t, name, nodeOpts{pg: db, peers: peers, mods: loadModules(mods)})
		n.s.st.update(func(st *State) error {
			for _, id := range []string{"meter", "conv"} {
				st.Instances[id] = &Instance{Module: id, Settings: map[string]string{}, PushKey: hashToken("udk_" + id)}
			}
			return nil
		})
		return n
	}
	a := pushNode("a")
	b := pushNode("b", a.host())
	meet(t, a, b)
	startLive(a, b)
	runs := func(n *node, name string) bool { return n.s.runsHere(name) }
	waitForT(t, "one instance to run each source", func() bool {
		return runs(a, "meter") != runs(b, "meter") && runs(a, "conv") != runs(b, "conv")
	})
	other := func(name string) (*node, *node) {
		if runs(a, name) {
			return a, b
		}
		return b, a
	}
	push := func(n *node, source, body string) {
		t.Helper()
		req, _ := http.NewRequest("POST", n.url+"/api/push/"+source, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer udk_"+source)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("a push to %s through the other instance: %d %s", source, resp.StatusCode, b)
		}
	}
	last := func(n *node, feed string) string {
		f := n.s.hub.lookup(feed)
		if f == nil {
			return ""
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.msgs) == 0 {
			return ""
		}
		return string(f.payload(f.msgs[len(f.msgs)-1]))
	}
	holder, through := other("meter")
	big := `{"pad":"` + strings.Repeat("x", 3<<19) + `"}` // 1.5 MB
	push(through, "meter", big)
	waitForT(t, "the push in the holder's feed", func() bool { return last(holder, "server/meter") == big })
	holder, through = other("conv")
	push(through, "conv", `{"w":5}`)
	waitForT(t, "the push through the holder's script", func() bool { return strings.Contains(last(holder, "server/conv"), `"body":{"w":5}`) })
}

// TestPushHeaders: a stdin script sees a push's headers, but not its key, cookies or what instances add.
func TestPushHeaders(t *testing.T) {
	r := httptest.NewRequest("POST", "/api/push/x", nil)
	r.Header.Set("Authorization", "Bearer udk_secret")
	r.Header.Set("Cookie", "s=1")
	r.Header.Set("X-Unidash-As", "*")
	r.Header.Set("X-Device", "plug-1")
	r.Header.Set("Content-Type", "application/json")
	h := stdinLine(r, nil, "127.0.0.1", time.Now()).Headers
	if !reflect.DeepEqual(h, map[string]string{"X-Device": "plug-1"}) {
		t.Errorf("headers: %v", h)
	}
}

// TestModuleTestPushes: test.json's pushes reach a "stdin" module's script, and are a "message" module's messages.
func TestModuleTestPushes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "conv")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "module.json"), []byte(`{"api": 1, "name": "Conv", "version": "0.1.0", "capabilities": ["read"],
  "runs": ["server"], "push": "stdin", "table": {"w": "real"}, "layout": [{"element": "stat", "label": "Watts", "value": "w"}]}`), 0o644)
	os.WriteFile(filepath.Join(dir, "run"), []byte("#!/bin/sh\nwhile read -r line; do\n\tw=${line#*\\\"w\\\":}\n\tprintf '{\"w\":%s}\\n' \"${w%%\\}*}\"\ndone\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "test.json"), []byte(`{"cases": [{"name": "converts", "for": "3s", "pushes": [{"body": {"w": 5}}],
  "expect": {"values": {"w": 5}}}]}`), 0o644)
	var report strings.Builder
	if !testModule(&report, dir, testOpts{dur: time.Second, preview: ""}) {
		t.Fatalf("module test:\n%s", report.String())
	}
	if !strings.Contains(report.String(), "converts") {
		t.Errorf("the case didn't run:\n%s", report.String())
	}
}

// TestModuleDevPush: unidash module dev gives a push module a key and prints how to push with it.
func TestModuleDevPush(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sensor")
	if err := newModule(dir, "push"); err != nil {
		t.Fatal(err)
	}
	out := &lockedBuf{}
	d, err := startDev(dir, 0, nil, "", out)
	if err != nil {
		t.Fatal(err)
	}
	defer d.stop()
	if d.pushKey == "" || !strings.Contains(out.String(), "Bearer "+d.pushKey) {
		t.Fatalf("printed %q", out.String())
	}
	req, _ := http.NewRequest("POST", d.URL+"/api/push/sensor", strings.NewReader(`{"temp": 21.5, "hum": 40}`))
	req.Header.Set("Authorization", "Bearer "+d.pushKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("push: %s", resp.Status)
	}
}
