package main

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
		dir = "../UniDash-Modules/modules"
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
		if m == nil || !m.Widget || !filepath.IsAbs(m.Dir) {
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
		s.Dashboards["pub"] = &Dashboard{Slug: "pub", Name: "Pub", Public: true, Widgets: []*Widget{{ID: "a", Feed: "pc/tick", W: 4, H: 2}}}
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
	if err := m.check("sys"); err != nil || len(m.Widgets) != 1 || m.Widgets[0] != (WidgetKind{Label: "Sys", Size: [2]int{4, 3}, Min: [2]int{2, 2}, Scale: "zoom"}) {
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
