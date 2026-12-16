package unidash

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T, fill func(*State)) *Server {
	t.Helper()
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.update(func(s *State) error { fill(s); return nil })
	return newServer(context.Background(), st, map[string]*Module{}, "")
}

func TestLegacyPassword(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"password":"pbkdf2-sha256$1$c2FsdA$a2V5"}`), 0o600)
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	u := st.s.Users["admin"]
	if u == nil || u.Password != "pbkdf2-sha256$1$c2FsdA$a2V5" || !u.Admin || !u.canRun("power", "off") || st.s.Password != "" {
		t.Fatalf("not migrated: %+v %q", u, st.s.Password)
	}
}

func TestLoginDisabled(t *testing.T) {
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Login.Disabled = true
	})
	req := httptest.NewRequest("GET", "http://192.168.1.5:8080/", nil) // an address of its own network (localName)
	check := func(want string) {
		t.Helper()
		if name, _ := s.who(req); name != want {
			t.Fatalf("who = %q, want %q", name, want)
		}
	}
	check("admin")
	s.st.update(func(st *State) error { st.Users["kid"] = &User{}; return nil })
	check("") // a second user turns login back on
	s.st.update(func(st *State) error {
		st.Logins[hashToken("tok")] = &Login{User: "kid", Expires: time.Now().Unix() + 60}
		st.Logins[hashToken("old")] = &Login{User: "kid", Expires: time.Now().Unix() - 1}
		return nil
	})
	req.AddCookie(&http.Cookie{Name: "session", Value: "tok"})
	check("kid")
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "old"})
	check("")
	s.st.update(func(st *State) error { delete(st.Users, "kid"); st.Users["admin"] = &User{}; return nil })
	check("") // only for an admin
}

func TestCanSeeCanRun(t *testing.T) {
	kid := &User{Modules: []string{"power", "logs"}, Actions: []string{"power/wake", "logs/*", "weather/refresh"}}
	all := &User{Modules: []string{"*"}, Actions: []string{"*"}}
	var nobody *User
	for _, c := range []struct {
		u           *User
		mod, action string
		see, run    bool
	}{
		{kid, "power", "wake", true, true},
		{kid, "power", "off", true, false},
		{kid, "logs", "clear", true, true},
		{kid, "weather", "refresh", false, false}, // may run it, but not see the module
		{all, "anything", "at-all", true, true},
		{&User{Admin: true}, "power", "off", true, true},
		{nobody, "power", "wake", false, false},
	} {
		if see, run := c.u.canSee(c.mod), c.u.canRun(c.mod, c.action); see != c.see || run != c.run {
			t.Errorf("%+v %s/%s: canSee %v canRun %v, want %v %v", c.u, c.mod, c.action, see, run, c.see, c.run)
		}
	}
}

func TestLogin(t *testing.T) {
	t.Parallel()
	s := testServer(t, func(st *State) {
		st.Users["kid"] = &User{Password: hashPassword("password1")}
		st.Logins["expired"] = &Login{User: "kid", Expires: 1}
		st.Logins["orphan"] = &Login{User: "gone"}
	})
	login := func(body string) (*httptest.ResponseRecorder, *Login) {
		req := httptest.NewRequest("POST", "/api/login", strings.NewReader(body))
		req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
		w := httptest.NewRecorder()
		s.login(w, req)
		var l *Login
		if c := w.Result().Cookies(); len(c) == 1 {
			s.st.view(func(st *State) { l = st.Logins[hashToken(c[0].Value)] })
		}
		return w, l
	}
	week := time.Now().Add(7 * 24 * time.Hour).Unix()

	w, l := login(`{"user":"kid","password":"password1","remember":true}`)
	if w.Code != 204 || l == nil || l.Expires != 0 || w.Result().Cookies()[0].MaxAge < 300*24*3600 || l.Device != "Firefox on Linux, 192.0.2.1" {
		t.Fatalf("remembered login: %d %+v %+v", w.Code, l, w.Result().Cookies())
	}
	s.st.view(func(st *State) {
		if st.Logins["expired"] != nil || st.Logins["orphan"] != nil {
			t.Error("old logins weren't pruned")
		}
	})
	w, l = login(`{"user":"kid","password":"password1"}`)
	if w.Code != 204 || l == nil || l.Expires < week-5 || l.Expires > week+5 || w.Result().Cookies()[0].MaxAge != 0 {
		t.Fatalf("session login: %d %+v %+v", w.Code, l, w.Result().Cookies())
	}
	s.st.update(func(st *State) error { st.Login.AutoLogin = false; return nil })
	if _, l = login(`{"user":"kid","password":"password1","remember":true}`); l == nil || l.Expires == 0 {
		t.Fatalf("remember was honoured without autoLogin: %+v", l)
	}
	for _, body := range []string{`{"user":"kid","password":"password2"}`, `{"user":"nobody","password":"password1"}`} {
		if w, _ := login(body); w.Code != 401 || !strings.Contains(w.Body.String(), "wrong user name or password") {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}

// TestPermissionsHTTP checks what a restricted user, an anonymous viewer and an admin may do.
func TestPermissionsHTTP(t *testing.T) {
	dir := t.TempDir()
	for name, manifest := range map[string]string{
		"tick":  `{"name":"Tick","actions":[{"name":"hello","label":"Hello"},{"name":"bye","label":"Bye"}]}`,
		"other": `{"name":"Other","actions":[{"name":"poke","label":"Poke"}]}`,
	} {
		os.MkdirAll(filepath.Join(dir, name), 0o755)
		os.WriteFile(filepath.Join(dir, name, "module.json"), []byte(manifest), 0o644)
		os.WriteFile(filepath.Join(dir, name, "run"), []byte("#!/bin/sh\necho \"did $1\"\n"), 0o755)
	}
	hash := hashPassword("password1")
	widgets := []*Widget{{ID: "a", Feed: "server/tick", W: 4, H: 2}, {ID: "b", Feed: "server/other", W: 4, H: 2}}
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Password: hash, Admin: true}
		st.Users["kid"] = &User{Password: hash, Modules: []string{"tick"}, Actions: []string{"tick/hello"}, Dashboards: map[string]string{"*": "view"}}
		st.Instances["tick"] = &Instance{Module: "tick"}
		st.Instances["other"] = &Instance{Module: "other"}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home", Widgets: widgets}
		st.Dashboards["pub"] = &Dashboard{Slug: "pub", Name: "Pub", Public: true, SavedBy: "admin", Widgets: append(slices.Clone(widgets), // guests get the query widgets that query nothing
			&Widget{ID: "text", Feed: "query", Kind: "text", Options: json.RawMessage(`{"viz":"text","text":"hi"}`)},
			&Widget{ID: "list", Feed: "query", Kind: "dashboards"},
			&Widget{ID: "q", Feed: "query", Kind: "text", Options: json.RawMessage(`{"viz":"logs","query":"{module=\"x\"}"}`)})}
	})
	s.setModules(loadModules(dir), nil)
	ts := httptest.NewServer(s.handler())
	defer ts.Close()

	call := func(method, path, session, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if session != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: session})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		for _, c := range resp.Cookies() {
			if c.Name == "session" {
				return resp.StatusCode, c.Value
			}
		}
		return resp.StatusCode, string(b)
	}
	_, kid := call("POST", "/api/login", "", `{"user":"kid","password":"password1"}`)
	_, admin := call("POST", "/api/login", "", `{"user":"admin","password":"password1"}`)
	type board struct {
		Widgets          []Widget
		Modules          map[string]*Manifest
		Admin, Edit      bool
		CanControl       bool `json:"canControl"`
		widgets, actions string
	}
	getBoard := func(slug, session string) board {
		t.Helper()
		_, body := call("GET", "/api/dashboards/"+slug, session, "")
		var b board
		json.Unmarshal([]byte(body), &b)
		var ids, acts []string
		for _, w := range b.Widgets {
			ids = append(ids, w.ID)
		}
		for id, m := range b.Modules {
			for _, a := range m.Actions {
				acts = append(acts, id+"/"+a.Name)
			}
		}
		slices.Sort(acts)
		b.widgets, b.actions = strings.Join(ids, ","), strings.Join(acts, ",")
		return b
	}

	if b := getBoard("home", kid); b.widgets != "a" || b.actions != "tick/hello" || b.Edit || b.Admin || !b.CanControl {
		t.Errorf("restricted user's dashboard: %+v", b)
	}
	if b := getBoard("pub", ""); b.widgets != "a,b,text,list" || b.actions != "" || b.CanControl {
		t.Errorf("anonymous viewer's dashboard: %+v", b)
	}
	if b := getBoard("home", admin); b.widgets != "a,b" || b.actions != "other/poke,tick/bye,tick/hello" || !b.Edit || !b.Admin {
		t.Errorf("admin's dashboard: %+v", b)
	}

	for _, c := range []struct {
		method, path, session, body string
		code                        int
		want                        string
	}{
		{"GET", "/api/me", kid, "", 200, `"user":"kid"`},
		{"POST", "/api/dashboards/home/widgets/a/actions/hello", kid, "", 200, "did hello"},
		{"POST", "/api/dashboards/home/widgets/a/actions/bye", kid, "", 403, ""},
		{"POST", "/api/dashboards/home/widgets/b/actions/poke", kid, "", 403, ""},
		{"POST", "/api/dashboards/home/widgets/b/refresh", kid, "", 403, ""},
		{"POST", "/api/feeds/server/tick/actions/hello", kid, "", 200, "did hello"},
		{"POST", "/api/feeds/server/tick/actions/bye", kid, "", 403, ""},
		{"GET", "/api/feeds/server/other", kid, "", 403, ""},
		{"GET", "/api/feeds", kid, "", 200, `"server/tick"`},
		{"PUT", "/api/dashboards/home", kid, `{"name":"Home"}`, 403, ""},
		{"GET", "/api/users", kid, "", 403, ""},
		{"POST", "/api/dashboards/pub/widgets/a/actions/hello", "", "", 401, ""},
		{"GET", "/api/dashboards/home", "", "", 401, ""},
		{"GET", "/api/users", "", "", 401, ""},

		{"PUT", "/api/users/admin", admin, `{"admin":false}`, 400, "at least one admin"},
		{"DELETE", "/api/users/admin", admin, "", 400, "at least one admin"},
		{"PUT", "/api/users/new", admin, `{}`, 400, "needs a password"},
		{"PUT", "/api/users/new", admin, `{"password":"short"}`, 400, "8 characters"},
		{"PUT", "/api/users/new", admin, `{"password":"password2","actions":["tick/x y"]}`, 400, "bad action"},
		{"PUT", "/api/users/Bad", admin, `{"password":"password2"}`, 400, "name"},
		{"PUT", "/api/users/kid", admin, `{"edit":true,"modules":["tick"],"actions":["tick/hello"],"dashboards":{"*":"edit","gone":"view"}}`, 204, ""},
		{"GET", "/api/users", admin, "", 200, `{"name":"kid","admin":false,"edit":true,"modules":["tick"],"actions":["tick/hello"],"dashboards":{"*":"edit"},"groups":[],"password":true,"twoFactor":false,"require2fa":false}`},
		{"PUT", "/api/users/new", admin, `{"password":"password2","dashboards":{"home":"own"}}`, 400, "view or edit"},
		{"GET", "/api/permissions", admin, "", 200, `"other":{"name":"Other","actions":[{"name":"poke","label":"Poke"}]}`},
		{"GET", "/api/logins", admin, "", 200, `"current":true`},
		{"PUT", "/api/login-settings", admin, `{"disabled":true,"autoLogin":true}`, 400, "only user"},
		{"GET", "/api/login-settings", admin, "", 200, `"onlyAdmin":false,"hasSecret":false`},

		// Now an editor: kid still only sees tick, and saving the dashboard keeps the widget kid can't see.
		{"GET", "/api/feeds", kid, "", 200, `"server/tick"`},
		{"PUT", "/api/dashboards/home", kid, `{"name":"Home","widgets":[{"id":"c","feed":"server/tick","w":2,"h":2}]}`, 204, ""},
	} {
		code, body := call(c.method, c.path, c.session, c.body)
		if code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s %s: got %d %q, want %d containing %q", c.method, c.path, code, body, c.code, c.want)
		}
	}
	if _, body := call("GET", "/api/feeds", kid, ""); strings.Contains(body, "other") {
		t.Errorf("a user sees feeds of a module they may not see: %s", body)
	}
	if b := getBoard("home", admin); b.widgets != "c,b" {
		t.Errorf("after a restricted editor saved: widgets %s, want c,b", b.widgets)
	}
	if code, _ := call("DELETE", "/api/users/kid", admin, ""); code != 204 {
		t.Fatalf("delete user: %d", code)
	}
	if _, body := call("GET", "/api/me", kid, ""); !strings.Contains(body, `"user":""`) {
		t.Errorf("a deleted user is still logged in: %s", body)
	}
}
