package unidash

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestEachLine(t *testing.T) {
	in := "a\r\nbb\n\n" + strings.Repeat("x", 100) + "\nlast"
	var got []string
	eachLine(bufio.NewReaderSize(strings.NewReader(in), 16), 50, func(line []byte, tooLong bool) bool {
		got = append(got, fmt.Sprintf("%d:%v", len(line), tooLong))
		return true
	})
	if want := "1:false 2:false 50:true 4:false"; strings.Join(got, " ") != want {
		t.Fatalf("got %v, want %s", got, want)
	}
}

func TestToJSON(t *testing.T) {
	for in, want := range map[string]string{`{"a":1}`: `{"a":1}`, `hello "you"`: `"hello \"you\""`, "{\"a\":\r1}": `{"a": 1}`} {
		if got := string(toJSON([]byte(in))); got != want {
			t.Errorf("toJSON(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestPassword(t *testing.T) {
	h := hashPassword("correct horse")
	if !checkPassword(h, "correct horse") || checkPassword(h, "wrong horse") || checkPassword("", "") {
		t.Fatal("password check is wrong")
	}
}

// modulesRepo is the modules folder of the UniDash-Modules repository: $UNIDASH_MODULES, or a
// checkout next to this one. Tests of the modules skip without it.
func modulesRepo(t *testing.T) string {
	dir := os.Getenv("UNIDASH_MODULES")
	if dir == "" {
		dir = "../../UniDash-Modules/modules"
	}
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("no modules at %s: set UNIDASH_MODULES to test them", dir)
	}
	return dir
}

// TestShippedModules loads the modules by a relative path, like the default -modules flag does.
func TestShippedModules(t *testing.T) {
	dir := modulesRepo(t)
	mods := loadModules(dir)
	if m := onlyFor(loadModules(dir), "agent"); m["scheduler"] != nil || m["system"] == nil {
		t.Error("the scheduler runs on the server only")
	}
	for _, id := range []string{"system", "weather", "power", "logs", "scheduler"} {
		m := mods[id]
		drawn := m != nil && (m.Widget || len(m.Layout) > 0 || slices.ContainsFunc(m.Widgets, func(w WidgetKind) bool { return len(w.Layout) > 0 }))
		if !drawn || !filepath.IsAbs(m.Dir) {
			t.Errorf("module %s didn't load with an absolute path and a widget: %+v", id, m)
		}
	}
}

func TestMagicPacket(t *testing.T) {
	mac, _ := net.ParseMAC("aa:bb:cc:dd:ee:ff")
	p := magicPacket(mac)
	if len(p) != 102 || p[0] != 0xff || p[6] != 0xaa || p[101] != 0xff {
		t.Fatalf("bad packet % x", p)
	}
}

// TestServerAndAgent runs a server and an agent with a small module and checks data, actions,
// refresh, permissions and the browser event stream.
func TestServerAndAgent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mods := filepath.Join(dir, "modules")
	os.MkdirAll(filepath.Join(mods, "tick"), 0o755)
	os.WriteFile(filepath.Join(mods, "tick", "module.json"), []byte(`{"name":"Tick","keep":3,
		"settings":[{"key":"who","label":"Who"}],"actions":[{"name":"hello","label":"Hello"}]}`), 0o644)
	os.WriteFile(filepath.Join(mods, "tick", "run"), []byte(`#!/bin/sh
if [ "$1" = hello ]; then echo "hi from ${SETTING_WHO:-agent}"; exit 0; fi
i=0
while :; do i=$((i+1)); echo "{\"n\":$i}"; echo "not json"; sleep 0.05; done
`), 0o755)

	st, err := openStore(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	token := "agent-token"
	st.update(func(s *State) error {
		s.Users["admin"] = &User{Password: hashPassword("password1"), Admin: true}
		s.Agents["pc"] = &AgentInfo{Token: hashToken(token)}
		s.Instances["tick"] = &Instance{Module: "tick", Settings: map[string]string{"who": "server"}}
		s.Dashboards["pub"] = &Dashboard{Slug: "pub", Name: "Pub", Public: true, SavedBy: "admin", Widgets: []*Widget{{ID: "a", Feed: "pc/tick", W: 4, H: 2}}}
		s.Dashboards["priv"] = &Dashboard{Slug: "priv", Name: "Priv"}
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	s := newServer(ctx, st, loadModules(mods), "")
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	s.url = ts.URL
	s.start()

	a := newAgent(ctx, ts.URL, token, loadModules(mods))
	go a.run()
	defer func() {
		cancel()
		s.wg.Wait()
	}()

	call := func(method, path, tok string) (int, string) {
		req, _ := http.NewRequest(method, ts.URL+path, nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	waitFeed := func(id string) {
		t.Helper()
		for start := time.Now(); time.Since(start) < 10*time.Second; time.Sleep(50 * time.Millisecond) {
			code, body := call("GET", "/api/feeds/"+id, s.internal)
			var f struct {
				Connected bool
				Data      []json.RawMessage
			}
			json.Unmarshal([]byte(body), &f)
			if code == 200 && f.Connected && len(f.Data) == 3 && strings.Contains(body, `"not json"`) && strings.Contains(body, `"n":`) {
				return
			}
		}
		t.Fatalf("feed %s never filled up", id)
	}
	waitFeed("pc/tick")
	waitFeed("server/tick")

	for _, c := range []struct {
		method, path, tok string
		code              int
		body              string
	}{
		{"POST", "/api/feeds/pc/tick/actions/hello", s.internal, 200, "hi from agent"},
		{"POST", "/api/feeds/server/tick/actions/hello", s.internal, 200, "hi from server"},
		{"POST", "/api/feeds/pc/tick/actions/nope", s.internal, 404, ""},
		{"POST", "/api/feeds/pc/tick/refresh", s.internal, 202, ""},
		{"GET", "/api/feeds/server/tick", token, 200, "connected"},           // agents may read, by default
		{"POST", "/api/feeds/pc/tick/actions/hello", token, 403, ""},         // but not run actions
		{"GET", "/api/feeds/pc/tick", "", 403, ""},                           // nor may strangers
		{"GET", "/api/dashboards/priv", "", 401, ""},                         // private dashboards need login
		{"GET", "/api/dashboards/pub", "", 200, `"module":"tick"`},           // public ones don't
		{"POST", "/api/dashboards/pub/widgets/a/actions/hello", "", 401, ""}, // and their buttons do
		{"GET", "/api/agents", "", 401, ""},
	} {
		code, body := call(c.method, c.path, c.tok)
		if code != c.code || !strings.Contains(body, c.body) {
			t.Errorf("%s %s: got %d %q, want %d containing %q", c.method, c.path, code, body, c.code, c.body)
		}
	}

	// A public dashboard's event stream starts with the kept messages, then keeps going.
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/dashboards/pub/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	frames := 0
	for frames < 10 && sc.Scan() {
		if strings.HasPrefix(sc.Text(), `data: {"f":"pc/tick","m":"tick","d":`) {
			frames++
		}
	}
	if frames < 10 {
		t.Fatalf("got %d data frames from the event stream", frames)
	}
}

// TestCheckDashboardGrid checks that widgets must fit the dashboard's own column count, and the theme's limits.
func TestWidgetKinds(t *testing.T) {
	m := &Manifest{Name: "Sys", Size: [2]int{4, 3}, Min: [2]int{2, 2}, Scale: "zoom"}
	if err := m.check("sys"); err != nil || len(m.Widgets) != 1 || !reflect.DeepEqual(m.Widgets[0], WidgetKind{Label: "Sys", Size: [2]int{4, 3}, Min: [2]int{2, 2}, Scale: "zoom"}) {
		t.Fatalf("one widget from size and min: %v %+v", err, m.Widgets)
	}
	if err := m.check("sys"); err != nil || len(m.Widgets) != 1 { // agents' manifests are checked twice
		t.Fatalf("checked again: %v %+v", err, m.Widgets)
	}
	m = &Manifest{Size: [2]int{4, 3}, Widgets: []WidgetKind{{Name: "overview"}, {Name: "chart", Size: [2]int{6, 2}, Min: [2]int{3, 4}}}}
	if err := m.check("sys"); err != nil {
		t.Fatal(err)
	}
	if a, b := m.Widgets[0], m.Widgets[1]; a.Size != [2]int{4, 3} || a.Min != [2]int{1, 1} || a.Label != "overview" || b.Size != [2]int{6, 4} || b.Min != [2]int{3, 4} {
		t.Fatalf("defaults and a size raised to its minimum: %+v", m.Widgets)
	}
	for _, bad := range [][]WidgetKind{{{Name: ""}, {Name: "b"}}, {{Name: "a"}, {Name: "a"}}, {{Name: "Big"}}, {{Name: "a-b"}}, {{Name: "a", Scale: "fit"}}} {
		if err := (&Manifest{Widgets: bad}).check("x"); err == nil {
			t.Errorf("accepted widgets %+v", bad)
		}
	}
	d := &Dashboard{Name: "t", Widgets: []*Widget{{ID: "a", Feed: "server/x", W: 1, H: 1, Kind: "Chart"}}}
	if checkDashboard(d) == nil {
		t.Error("accepted a bad widget kind")
	}
}

func TestCheckDashboardGrid(t *testing.T) {
	for _, c := range []struct {
		theme map[string]string
		x, w  int
		ok    bool
	}{
		{nil, 8, 4, true},
		{nil, 9, 4, false},
		{map[string]string{"cols": "16"}, 12, 4, true},
		{map[string]string{"cols": "16"}, 13, 4, false},
		{map[string]string{"cols": "8"}, 6, 4, false},
		{map[string]string{"cols": "3"}, 0, 1, false},
		{map[string]string{"cols": "twelve"}, 0, 1, false},
		{map[string]string{"shader": strings.Repeat("x", 5000)}, 0, 1, true},
		{map[string]string{"bg": strings.Repeat("x", 5000)}, 0, 1, false},
		{map[string]string{"nope": "1"}, 0, 1, false},
		{map[string]string{"sheet": strings.Repeat("x", 90_000), "sheetName": "Mine"}, 0, 1, true},
		{map[string]string{"sheet": strings.Repeat("x", 100_001)}, 0, 1, false},
	} {
		d := &Dashboard{Name: "t", Theme: c.theme, Widgets: []*Widget{{ID: "a", Feed: "server/x", X: c.x, W: c.w, H: 1}}}
		if err := checkDashboard(d); (err == nil) != c.ok {
			t.Errorf("theme %.40v, x %d w %d: got %v, want ok %v", c.theme, c.x, c.w, err, c.ok)
		}
	}
}

// TestCheckDashboardVariables checks the time range, variables, feeds made of them, query panels and options.
func TestCheckDashboardVariables(t *testing.T) {
	host := &Variable{Name: "host", Kind: "agent"}
	for _, c := range []struct {
		name string
		time *TimeRange
		vars []*Variable
		feed string
		opts string
		ok   bool
	}{
		{"plain", nil, nil, "server/x", "", true},
		{"relative time", &TimeRange{"now-6h", "now"}, nil, "server/x", "", true},
		{"absolute time", &TimeRange{"2026-11-14T10:00:00Z", "2026-11-14T12:00:00+01:00"}, nil, "server/x", "", true},
		{"absolute backwards", &TimeRange{"2026-11-14T10:00:00Z", "2026-11-14T10:30:00+01:00"}, nil, "server/x", "", false}, // 09:30 UTC
		{"mixed time", &TimeRange{"2026-11-14T10:00:00Z", "now"}, nil, "server/x", "", true},
		{"backwards", &TimeRange{"now", "now-1h"}, nil, "server/x", "", false},
		{"bad unit", &TimeRange{"now-6y", "now"}, nil, "server/x", "", false},
		{"variable feed", nil, []*Variable{host}, "$host/system", "", true},
		{"braces", nil, []*Variable{host}, "${host}/system", "", true},
		{"two variables", nil, []*Variable{host, {Name: "m_1", Kind: "custom", Values: []string{"a"}}}, "$host/$m_1", "", true},
		{"undefined variable", nil, []*Variable{host}, "$nope/system", "", false},
		{"variable but no slash", nil, []*Variable{host}, "$host", "", false},
		{"query panel", nil, nil, "query", "", true},
		{"bad name", nil, []*Variable{{Name: "Host", Kind: "agent"}}, "server/x", "", false},
		{"digit first", nil, []*Variable{{Name: "1h", Kind: "agent"}}, "server/x", "", false},
		{"repeated", nil, []*Variable{host, host}, "server/x", "", false},
		{"bad kind", nil, []*Variable{{Name: "a", Kind: "query"}}, "server/x", "", false},
		{"values without label", nil, []*Variable{{Name: "a", Kind: "values"}}, "server/x", "", false},
		{"values", nil, []*Variable{{Name: "unit", Kind: "values", LabelName: "unit", Query: `{module="logs"}`}}, "server/x", "", true},
		{"empty custom", nil, []*Variable{{Name: "a", Kind: "custom"}}, "server/x", "", false},
		{"text", nil, []*Variable{{Name: "q", Kind: "text", Default: "error"}}, "server/x", "", true},
		{"options", nil, nil, "server/x", `{"unit":"°C","n":[1,2]}`, true},
		{"options not an object", nil, nil, "server/x", `[1]`, false},
		{"options too big", nil, nil, "server/x", `{"a":"` + strings.Repeat("x", 16<<10) + `"}`, false},
	} {
		d := &Dashboard{Name: "t", Time: c.time, Variables: c.vars, Widgets: []*Widget{{ID: "a", Feed: c.feed, W: 1, H: 1}}}
		if c.opts != "" {
			d.Widgets[0].Options = json.RawMessage(c.opts)
		}
		if err := checkDashboard(d); (err == nil) != c.ok {
			t.Errorf("%s: got %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// TestDashboardVariables checks that the events stream, the dashboard and widget buttons replace a feed's
// $variables with the viewer's values, and still only show feeds the viewer may see.
func TestDashboardVariables(t *testing.T) {
	t.Parallel()
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["bob"] = &User{Modules: []string{"system"}, Dashboards: map[string]string{"*": "view"}}
		for _, u := range []string{"admin", "bob"} {
			st.Logins[hashToken(u)] = &Login{User: u}
		}
		st.Agents["pc"] = &AgentInfo{Modules: []string{"system"}}
		st.Agents["nas"] = &AgentInfo{Modules: []string{"system", "secret"}}
		st.Agents["vault"] = &AgentInfo{Modules: []string{"secret"}}
		st.Dashboards["vars"] = &Dashboard{Slug: "vars", Name: "Vars", Public: true, SavedBy: "admin", // visitors see what admin may
			Variables: []*Variable{{Name: "host", Kind: "agent", Default: "pc"}, {Name: "mod", Kind: "custom", Values: []string{"system", "secret"}, Default: "system"}},
			Widgets:   []*Widget{{ID: "a", Feed: "$host/system", W: 4, H: 2}, {ID: "b", Feed: "$host/$mod", W: 4, H: 2}, {ID: "q", Feed: "query", W: 4, H: 2}}}
	})
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	do := func(method, path, who string, timeout time.Duration) (*http.Response, context.CancelFunc) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		req, _ := http.NewRequestWithContext(ctx, method, ts.URL+path, nil)
		if who != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: who})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp, cancel
	}
	// feeds lists the feeds the events stream sends, from their first frames.
	feeds := func(query, who string) string {
		t.Helper()
		resp, cancel := do("GET", "/api/dashboards/vars/events"+query, who, 300*time.Millisecond)
		defer cancel()
		defer resp.Body.Close()
		got := []string{}
		for sc := bufio.NewScanner(resp.Body); sc.Scan(); {
			var m struct{ F string }
			if b, ok := strings.CutPrefix(sc.Text(), "data: "); ok && json.Unmarshal([]byte(b), &m) == nil && m.F != "" && !slices.Contains(got, m.F) {
				got = append(got, m.F)
			}
		}
		slices.Sort(got)
		return strings.Join(got, ",")
	}
	for _, c := range []struct{ query, who, want string }{
		{"", "admin", "pc/system"}, // the defaults
		{"?var-host=nas", "admin", "nas/system"},
		{"?var-host=nas&var-mod=secret", "admin", "nas/secret,nas/system"},
		{"?var-host=nas&var-mod=secret", "bob", "nas/system"}, // bob may not see the secret module
		{"?var-host=vault&var-mod=secret", "bob", "vault/system"},
		{"?var-host=*", "bob", "nas/system,pc/system,vault/system"},   // every machine's, as far as the hub knows them
		{"?var-host=nope&var-mod=nope", "", "pc/system"},              // a guest only gets the variables' own choices
		{"?var-host=nas&var-mod=secret", "", "nas/secret,nas/system"}, // which they are here
		{"?var-host=", "admin", ""},                                   // no value: nothing to show
		{"?var-host=../x", "admin", ""},
	} {
		if got := feeds(c.query, c.who); got != c.want {
			t.Errorf("events%s as %q: got feeds %q, want %q", c.query, c.who, got, c.want)
		}
	}

	// The dashboard: bob sees widget a (as nas's system module) and the query panel, not b, whose module
	// depends on $mod; a guest doesn't see the query panel.
	widgets := func(query, who string) string {
		t.Helper()
		resp, cancel := do("GET", "/api/dashboards/vars"+query, who, 5*time.Second)
		defer cancel()
		defer resp.Body.Close()
		var d struct {
			Widgets []Widget
			Agents  []string
		}
		json.NewDecoder(resp.Body).Decode(&d)
		var out []string
		for _, w := range d.Widgets {
			out = append(out, w.ID+":"+w.Module)
		}
		return strings.Join(out, ",") + " " + strings.Join(d.Agents, ",")
	}
	for _, c := range []struct{ query, who, want string }{
		{"?var-host=nas", "bob", "a:system,q: nas,pc"},
		{"?var-host=nas&var-mod=secret", "admin", "a:system,b:secret,q: nas,pc,vault"},
		{"?var-host=", "admin", "a:,b:,q: nas,pc,vault"},
		{"", "", "a:system,b:system nas,pc,vault"},
	} {
		if got := widgets(c.query, c.who); got != c.want {
			t.Errorf("dashboard%s as %q: got %q, want %q", c.query, c.who, got, c.want)
		}
	}

	// Buttons act on the feed the variables make: nas isn't connected, so it's offline (409), not missing.
	for _, c := range []struct {
		path string
		code int
	}{
		{"/api/dashboards/vars/widgets/a/refresh?var-host=nas", http.StatusConflict},
		{"/api/dashboards/vars/widgets/a/refresh?var-host=", http.StatusNotFound},
		{"/api/dashboards/vars/widgets/q/refresh", http.StatusNotFound},
	} {
		resp, cancel := do("POST", c.path, "admin", 5*time.Second)
		resp.Body.Close()
		cancel()
		if resp.StatusCode != c.code {
			t.Errorf("POST %s: got %d, want %d", c.path, resp.StatusCode, c.code)
		}
	}

	// bob saves the dashboard without b, which he wasn't sent: it stays.
	body := `{"name":"Vars","widgets":[{"id":"a","feed":"$host/system","w":4,"h":2},{"id":"q","feed":"query","w":4,"h":2,"options":{"q":"{module=\"logs\"}"}}],
		"variables":[{"name":"host","kind":"agent","default":"pc"},{"name":"mod","kind":"custom","values":["system","secret"]}],"time":{"from":"now-24h","to":"now"}}`
	s.st.update(func(st *State) error { st.Users["bob"].Dashboards["*"] = "edit"; return nil })
	req, _ := http.NewRequest("PUT", ts.URL+"/api/dashboards/vars", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "session", Value: "bob"})
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("save: %v %d %s", err, resp.StatusCode, b)
	}
	s.st.view(func(st *State) {
		d := st.Dashboards["vars"]
		if len(d.Widgets) != 3 || d.Time.From != "now-24h" || string(d.Widgets[1].Options) != `{"q":"{module=\"logs\"}"}` {
			t.Errorf("saved: %+v %+v", d.Widgets, d.Time)
		}
	})
}
