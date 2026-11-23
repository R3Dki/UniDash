package unidash

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// probe prints its role and settings, and with an action also its arguments.
const probeJSON = `{"name":"Probe","settings":[{"key":"mode","label":"Mode","options":["fast","slow"]},{"key":"pass","label":"Pass","secret":true}],
	"actions":[{"name":"show","label":"Show"},{"name":"peek","label":"Peek","hidden":true},
	{"name":"data","label":"Data","hidden":true,"returns":"json"},{"name":"bad","label":"Bad","hidden":true,"returns":"json"},{"name":"big","label":"Big","hidden":true,"returns":"json"},{"name":"fail","label":"Fail","hidden":true,"returns":"json"},{"name":"now","label":"Now","hidden":true,"returns":"json","cache":60}]}`

const probeRun = `#!/bin/sh
if [ "$1" = data ]; then echo "{\"mac\":\"$ARG_MAC\",\"role\":\"$UNIDASH_ROLE\"}"; exit 0; fi
if [ "$1" = bad ]; then echo "not json"; exit 0; fi
if [ "$1" = fail ]; then echo '{"error": "no such table: x"}'; exit 2; fi
if [ "$1" = now ]; then echo "{\"n\": \"$(date +%s%N)\", \"q\": \"$ARG_Q\"}"; exit 0; fi
if [ "$1" = big ]; then printf '{"pad":"%05000d"}\n' 0; echo "noise on stderr" >&2; exit 0; fi
if [ -n "$1" ]; then echo "$1 role=$UNIDASH_ROLE mode=$SETTING_MODE pass=$SETTING_PASS mac=$ARG_MAC ip=$ARG_IP"; exit 0; fi
while :; do echo "{\"role\":\"$UNIDASH_ROLE\",\"mode\":\"$SETTING_MODE\",\"pass\":\"$SETTING_PASS\"}"; sleep 0.05; done
`

// rig is a server with the probe module, an admin logged in with the cookie "sess", and the agent
// "pc" (token "pc-token"), which agent() starts.
type rig struct {
	t    *testing.T
	s    *Server
	url  string
	mods string
	ctx  context.Context
	wg   sync.WaitGroup
	pin  string
}

type feedState struct {
	Connected bool
	Error     string
	Age       float64
	Data      []json.RawMessage
}

func (f feedState) last() string {
	if len(f.Data) == 0 {
		return ""
	}
	return string(f.Data[len(f.Data)-1])
}

func newRig(t *testing.T, fill func(*State)) *rig { return newRigWith(t, fill, false) }

// newRigWith serves HTTPS with the server's own certificate when useTLS is set; rig.pin is its key pin.
func newRigWith(t *testing.T, fill func(*State), useTLS bool) *rig {
	dir := t.TempDir()
	mods := filepath.Join(dir, "modules")
	os.MkdirAll(filepath.Join(mods, "probe"), 0o755)
	os.WriteFile(filepath.Join(mods, "probe", "module.json"), []byte(probeJSON), 0o644)
	os.WriteFile(filepath.Join(mods, "probe", "run"), []byte(probeRun), 0o755)
	st, err := openStore(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	st.update(func(s *State) error {
		s.Users["admin"] = &User{Admin: true}
		s.Logins[hashToken("sess")] = &Login{User: "admin"}
		s.Agents["pc"] = &AgentInfo{Token: hashToken("pc-token")}
		if fill != nil {
			fill(s)
		}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	g := &rig{t: t, s: newServer(ctx, st, loadModules(mods), ""), mods: mods, ctx: ctx}
	ts := httptest.NewUnstartedServer(g.s.handler())
	if useTLS {
		var err error
		if ts.TLS, g.pin, err = serverTLS(filepath.Join(dir, "data")); err != nil {
			t.Fatal(err)
		}
		ts.StartTLS()
	} else {
		ts.Start()
	}
	g.url, g.s.url = ts.URL, ts.URL
	g.s.start()
	t.Cleanup(func() {
		cancel()
		g.wg.Wait()
		ts.Close()
		g.s.wg.Wait()
		g.s.closeLogStore() // its writer would otherwise outlive the test, into the next one
	})
	return g
}

func (g *rig) agent() *agent {
	a := newAgent(g.ctx, g.url, "pc-token", loadModules(g.mods))
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		a.run()
	}()
	return a
}

// call makes a request; auth "sess" sends the admin's cookie, anything else is a bearer token.
func (g *rig) call(method, path, auth, body string) (int, string) {
	g.t.Helper()
	req, _ := http.NewRequest(method, g.url+path, strings.NewReader(body))
	switch {
	case auth == "sess":
		req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
	case auth != "":
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (g *rig) wait(id, what string, ok func(feedState) bool) {
	g.t.Helper()
	var f feedState
	for start := time.Now(); time.Since(start) < 10*time.Second; time.Sleep(20 * time.Millisecond) {
		_, body := g.call("GET", "/api/feeds/"+id, g.s.internal, "")
		f = feedState{}
		json.Unmarshal([]byte(body), &f)
		if ok(f) {
			return
		}
	}
	g.t.Fatalf("feed %s never %s: %+v %s", id, what, f, f.last())
}

func TestActionArgsAndRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(s *State) {
		s.Instances["p"] = &Instance{Module: "probe", Settings: map[string]string{"mode": "fast"}}
		s.Dashboards["d"] = &Dashboard{Slug: "d", Name: "D", Widgets: []*Widget{{ID: "a", Feed: "pc/probe", W: 4, H: 2}}}
	})
	g.agent()
	g.wait("server/p", "ran as the server", func(f feedState) bool { return strings.Contains(f.last(), `"role":"server","mode":"fast"`) })
	g.wait("pc/probe", "ran as an agent", func(f feedState) bool { return f.Connected && strings.Contains(f.last(), `"role":"agent"`) })

	args := `{"args":{"mac":"aa:bb:cc:dd:ee:ff","ip":"192.168.1.20"}}`
	var many []string
	for i := range 17 {
		many = append(many, fmt.Sprintf(`"k%d":"v"`, i))
	}
	for _, c := range []struct {
		path, auth, body string
		code             int
		want             string
	}{
		{"server/p/actions/show", g.s.internal, args, 200, "show role=server mode=fast pass= mac=aa:bb:cc:dd:ee:ff ip=192.168.1.20"},
		{"pc/probe/actions/show", g.s.internal, args, 200, "show role=agent mode= pass= mac=aa:bb:cc:dd:ee:ff ip=192.168.1.20"},
		{"pc/probe/actions/show", g.s.internal, "", 200, "show role=agent mode= pass= mac= ip="},
		{"pc/probe/actions/peek", g.s.internal, `{"args":{}}`, 200, "peek role=agent"}, // hidden, but callable
		{"pc/probe/actions/peek", "sess", "", 200, "peek role=agent"},
		{"pc/probe/actions/peek", "pc-token", "", 403, ""},
		{"server/p/actions/show", g.s.internal, `{"args":{"Mac":"x"}}`, 400, "bad argument"},
		{"pc/probe/actions/show", g.s.internal, `{"args":{"mac":"a\nb"}}`, 200, "mac=a"}, // line breaks are fine
		{"pc/probe/actions/show", g.s.internal, `{"args":{"mac":"a\rb"}}`, 400, "bad argument"},
		{"pc/probe/actions/show", g.s.internal, `{"args":{"mac":"a\u0000b"}}`, 400, "bad argument"},
		{"pc/probe/actions/show", g.s.internal, `{"args":{"mac":"` + strings.Repeat("a", 4097) + `"}}`, 400, "bad argument"},
		{"pc/probe/actions/show", g.s.internal, `{"args":{` + strings.Join(many, ",") + `}}`, 400, "at most 16"},
		{"pc/probe/actions/show", g.s.internal, `{"args":"x"}`, 400, "bad request"},
		{"server/p/actions/data", g.s.internal, args, 200, `{"mac":"aa:bb:cc:dd:ee:ff","role":"server"}`}, // returns: json
		{"server/p/actions/bad", g.s.internal, "", 502, "isn't JSON"},
		{"server/p/actions/big", g.s.internal, "", 200, `00000000000000000000"}`}, // over the old 2 KB, stderr kept apart
		{"server/p/actions/fail", g.s.internal, "", 502, "no such table: x"},
	} {
		code, body := g.call("POST", "/api/feeds/"+c.path, c.auth, c.body)
		if code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s %.40s: got %d %q, want %d containing %q", c.path, c.body, code, body, c.code, c.want)
		}
	}

	if _, body := g.call("POST", "/api/feeds/server/p/actions/fail", g.s.internal, ""); strings.TrimSpace(body) != "no such table: x" {
		t.Errorf("a data action's error should be its own reason: %q", body)
	}

	// An action with cache answers the same arguments from the cache, and other arguments afresh.
	_, a1 := g.call("POST", "/api/feeds/server/p/actions/now", g.s.internal, `{"args":{"q":"x","from":"1"}}`)
	_, a2 := g.call("POST", "/api/feeds/server/p/actions/now", g.s.internal, `{"args":{"from":"1","q":"x"}}`)
	_, a3 := g.call("POST", "/api/feeds/server/p/actions/now", g.s.internal, `{"args":{"q":"y","from":"1"}}`)
	if !strings.Contains(a1, `"q": "x"`) || a1 != a2 || a1 == a3 {
		t.Errorf("cached answers: %q %q %q", a1, a2, a3)
	}

	// A widget's action takes arguments too, and data comes back as JSON.
	if code, body := g.call("POST", "/api/dashboards/d/widgets/a/actions/data", "sess", args); code != 200 || strings.TrimSpace(body) != `{"mac":"aa:bb:cc:dd:ee:ff","role":"agent"}` {
		t.Errorf("widget action with data: %d %q", code, body)
	}

	// A table row's button presses on another feed of the widget's module (?feed=), audited there; never another
	// module's.
	if code, body := g.call("POST", "/api/dashboards/d/widgets/a/actions/show?feed=server/p", "sess", args); code != 200 || !strings.Contains(body, "show role=server") {
		t.Errorf("widget action on another feed of its module: %d %q", code, body)
	}
	if code, _ := g.call("POST", "/api/dashboards/d/widgets/a/actions/show?feed=pc/agent", "sess", args); code != 404 {
		t.Errorf("widget action on another module's feed: %d", code)
	}
	if e := g.s.auditEntries(10, "1"); !slices.ContainsFunc(e, func(e auditEntry) bool { return e.OK && strings.HasPrefix(e.What, "Pressed Show on server/p") }) {
		t.Errorf("the press on the row's feed isn't in the audit log: %+v", e)
	}

	// A visitor of a public dashboard with its buttons open presses its widgets' own, never a row's other feed.
	g.s.st.update(func(st *State) error {
		st.Dashboards["d"].Public, st.Dashboards["d"].OpenControls = true, true
		return nil
	})
	if code, _ := g.call("POST", "/api/dashboards/d/widgets/a/actions/show?feed=server/p", "", ""); code != 404 {
		t.Errorf("a visitor pressed a row's button on another feed: %d", code)
	}
	if code, body := g.call("GET", "/api/dashboards/d", "", ""); code != 200 || !strings.Contains(body, `"guest":true`) {
		t.Errorf("a visitor's dashboard doesn't say so: %d %.200s", code, body)
	}

	// The agent checks arguments again, whatever the server sends.
	g.s.mu.Lock()
	c := g.s.agents["pc"]
	g.s.mu.Unlock()
	if _, err := g.s.agentAction(context.Background(), c, "probe", "show", map[string]string{"x": "a\rb"}); err == nil || !strings.Contains(err.Error(), "bad argument") {
		t.Errorf("the agent ran an action with a bad argument: %v", err)
	}

	// Hidden actions get no button and aren't offered as permissions.
	for _, path := range []string{"/api/dashboards/d", "/api/permissions"} {
		if code, body := g.call("GET", path, "sess", ""); code != 200 || !strings.Contains(body, `"name":"show"`) || strings.Contains(body, "peek") {
			t.Errorf("GET %s: %d %s", path, code, body)
		}
	}
}

func TestFeedListTokens(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(s *State) { s.Instances["p"] = &Instance{Module: "probe", Settings: map[string]string{}} })
	g.agent()
	g.wait("pc/probe", "connected", func(f feedState) bool { return f.Connected })
	list := func(auth string, code int) {
		t.Helper()
		got, body := g.call("GET", "/api/feeds", auth, "")
		var feeds []feedView
		json.Unmarshal([]byte(body), &feeds)
		if len(feeds) > 0 && feeds[0].ID == "server/audit" && auth != "pc-token" { // the server and admins see the audit feed, agents don't
			feeds = feeds[1:]
		}
		if got != code || code == 200 && (len(feeds) != 6 || feeds[0].ID != "server/push" || feeds[1].ID != "server/recorded" || feeds[2].ID != "server/unidash" ||
			feeds[3].ID != "server/p" || feeds[4].ID != "pc/agent" || feeds[5].ID != "pc/probe" || !feeds[5].Online || feeds[5].Manifest == nil) {
			t.Errorf("GET /api/feeds as %.8s: got %d %s, want %d", auth, got, body, code)
		}
	}
	list(g.s.internal, 200)
	list("pc-token", 200)
	list("sess", 200)
	list("", 401)
	list("wrong", 401)
	r := *g.s.rule()
	r.AgentRead = false
	g.s.rules.Store(&r)
	list("pc-token", 403)
	list(g.s.internal, 200)
}

func TestSettingOptions(t *testing.T) {
	g := newRig(t, nil)
	for body, code := range map[string]int{
		`{"module":"probe","settings":{"mode":"medium"}}`: 400,
		`{"module":"probe","settings":{"mode":"slow"}}`:   204,
		`{"module":"probe","settings":{"mode":""}}`:       204,
	} {
		if got, msg := g.call("PUT", "/api/instances/q", "sess", body); got != code {
			t.Errorf("PUT %s: got %d %s, want %d", body, got, msg, code)
		}
	}
	m := &Manifest{Settings: []Setting{{Key: "mode", Label: "Mode", Options: []string{"a", "b"}, Required: true}, {Key: "pw", Label: "PW", Secret: true}}}
	set, err := checkSettings(m, map[string]string{"mode": " b ", "pw": "", "other": "x"}, map[string]string{"mode": "b", "pw": "old"}, "server")
	if err != nil || len(set) != 2 || set["mode"] != "b" || set["pw"] != "old" {
		t.Errorf("checkSettings: %v %v", set, err)
	}
	// another setting changed (it may say where the secret goes): a blank secret no longer keeps the saved one
	if _, err := checkSettings(m, map[string]string{"mode": "a"}, map[string]string{"mode": "b", "pw": "old"}, "server"); err == nil || !strings.Contains(err.Error(), "give PW again") {
		t.Errorf("the saved secret followed a changed setting: %v", err)
	}
	if set, err := checkSettings(m, map[string]string{"mode": "a", "pw": "new"}, map[string]string{"mode": "b", "pw": "old"}, "server"); err != nil || set["pw"] != "new" {
		t.Errorf("given again: %v %v", set, err)
	}
	m.Settings[1].Independent = true
	if set, err := checkSettings(m, map[string]string{"mode": "a"}, map[string]string{"mode": "b", "pw": "old"}, "server"); err != nil || set["pw"] != "old" {
		t.Errorf("an independent secret: %v %v", set, err)
	}
	if _, err := checkSettings(m, map[string]string{"mode": "c"}, nil, "server"); err == nil {
		t.Error("an option that isn't offered passed")
	}
	if set, err := checkSettings(nil, map[string]string{"any": "x", "blank": ""}, nil, "server"); err != nil || len(set) != 1 {
		t.Errorf("without a manifest: %v %v", set, err)
	}
	if _, err := checkSettings(nil, map[string]string{"Bad": "x"}, nil, "server"); err == nil {
		t.Error("a bad key passed without a manifest")
	}
	bad := Manifest{Settings: []Setting{{Key: "k", Options: []string{strings.Repeat("o", 101)}}}}
	if bad.check("x") == nil {
		t.Error("an over-long option passed")
	}
}

func TestSettingRoles(t *testing.T) {
	m := &Manifest{Settings: []Setting{{Key: "both"}, {Key: "srv", Role: "server", Required: true}, {Key: "agt", Role: "agent"}}}
	if err := m.check("x"); err != nil {
		t.Fatal(err)
	}
	set, err := checkSettings(m, map[string]string{"both": "1", "agt": "2"}, nil, "agent")
	if err != nil || len(set) != 2 || set["agt"] != "2" {
		t.Fatalf("agent: %v %v", set, err)
	}
	if _, err := checkSettings(m, map[string]string{"both": "1"}, nil, "server"); err == nil {
		t.Fatal("a required server setting was not enforced on the server")
	}
	set, _ = checkSettings(m, map[string]string{"srv": "s", "agt": "a"}, nil, "server")
	if set["agt"] != "" || set["srv"] != "s" {
		t.Fatalf("server kept an agent-only setting: %v", set)
	}
	if err := (&Manifest{Settings: []Setting{{Key: "k", Role: "both"}}}).check("x"); err == nil {
		t.Fatal("a bad role was accepted")
	}
	for _, a := range []Action{{Name: "q", Cache: 10}, {Name: "q", Returns: "json", Cache: 3601}, {Name: "q", Returns: "json", Cache: -1}} {
		if (&Manifest{Actions: []Action{a}}).check("x") == nil {
			t.Errorf("accepted %+v: cache is only for data actions, up to an hour", a)
		}
	}
}
