package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// probe prints its role and settings, and with an action also its arguments.
const probeJSON = `{"name":"Probe","settings":[{"key":"mode","label":"Mode","options":["fast","slow"]},{"key":"pass","label":"Pass","secret":true}],
	"actions":[{"name":"show","label":"Show"},{"name":"peek","label":"Peek","hidden":true}]}`

const probeRun = `#!/bin/sh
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
		{"pc/probe/actions/show", g.s.internal, `{"args":{"mac":"a\nb"}}`, 400, "bad argument"},
		{"pc/probe/actions/show", g.s.internal, `{"args":{"mac":"a\u0000b"}}`, 400, "bad argument"},
		{"pc/probe/actions/show", g.s.internal, `{"args":{"mac":"` + strings.Repeat("a", 1025) + `"}}`, 400, "bad argument"},
		{"pc/probe/actions/show", g.s.internal, `{"args":{` + strings.Join(many, ",") + `}}`, 400, "at most 16"},
		{"pc/probe/actions/show", g.s.internal, `{"args":"x"}`, 400, "bad request"},
	} {
		code, body := g.call("POST", "/api/feeds/"+c.path, c.auth, c.body)
		if code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s %.40s: got %d %q, want %d containing %q", c.path, c.body, code, body, c.code, c.want)
		}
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
	g := newRig(t, func(s *State) { s.Instances["p"] = &Instance{Module: "probe", Settings: map[string]string{}} })
	g.agent()
	g.wait("pc/probe", "connected", func(f feedState) bool { return f.Connected })
	list := func(auth string, code int) {
		t.Helper()
		got, body := g.call("GET", "/api/feeds", auth, "")
		var feeds []feedView
		json.Unmarshal([]byte(body), &feeds)
		if got != code || code == 200 && (len(feeds) != 5 || feeds[0].ID != "server/push" || feeds[1].ID != "server/unidash" || feeds[2].ID != "server/p" ||
			feeds[3].ID != "pc/agent" || feeds[4].ID != "pc/probe" || !feeds[4].Online || feeds[4].Manifest == nil) {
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
	set, err := checkSettings(m, map[string]string{"mode": " b ", "pw": "", "other": "x"}, map[string]string{"pw": "old"}, "server")
	if err != nil || len(set) != 2 || set["mode"] != "b" || set["pw"] != "old" {
		t.Errorf("checkSettings: %v %v", set, err)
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
}
