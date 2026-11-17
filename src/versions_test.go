package unidash

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// orgRig is a server with the log database open (for versions), users and dashboards, and a call function:
// call(method, path, user, body) with user "" for a guest.
func orgRig(t *testing.T, fill func(*State)) (*Server, func(method, path, who, body string) (int, string)) {
	t.Helper()
	s := newTestServer(t)
	s.openLogDB()
	t.Cleanup(s.closeLogDB)
	s.st.update(func(st *State) error {
		fill(st)
		for name := range st.Users {
			st.Logins[hashToken(name)] = &Login{User: name}
		}
		return nil
	})
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	return s, func(method, path, who, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if who != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: who})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
}

func TestDashboardVersions(t *testing.T) {
	s, call := orgRig(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ann"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"home": "edit"}}
		st.Users["bob"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"home": "view"}}
		st.Users["sys"] = &User{Modules: []string{"system"}, Dashboards: map[string]string{"home": "edit"}}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home", Theme: map[string]string{}, Widgets: []*Widget{}}
	})
	save := func(who, name string) {
		t.Helper()
		body := fmt.Sprintf(`{"name":%q,"widgets":[{"id":"a","feed":"desk/system","x":0,"y":0,"w":2,"h":2},{"id":"b","feed":"desk/weather","x":2,"y":0,"w":2,"h":2}]}`, name)
		if code, msg := call("PUT", "/api/dashboards/home", who, body); code != http.StatusNoContent {
			t.Fatalf("save %s: %d %s", name, code, msg)
		}
	}
	type version struct {
		N       int
		Time    int64
		User    string
		Name    string
		Widgets int
	}
	list := func(who string) []version {
		t.Helper()
		code, body := call("GET", "/api/dashboards/home/versions", who, "")
		var out []version
		if code != 200 || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("versions: %d %s", code, body)
		}
		return out
	}

	save("ann", "v1")
	if l := list("ann"); len(l) != 1 || l[0].N != 1 || l[0].Name != "Home" || l[0].User != "" || l[0].Widgets != 0 {
		t.Fatalf("the first save didn't keep the dashboard from before: %+v", l)
	}
	save("ann", "v1") // the same again: nothing new to keep
	if l := list("ann"); len(l) != 1 {
		t.Fatalf("a save without changes kept a version: %+v", l)
	}
	for i := 2; i <= 55; i++ {
		save("admin", fmt.Sprint("v", i))
	}
	l := list("admin")
	if len(l) != maxVersions || l[0].N != 55 || l[0].Name != "v54" || l[0].User != "admin" || l[0].Time == 0 || l[0].Widgets != 2 || l[49].N != 6 {
		t.Fatalf("not the newest 50: %d, first %+v, last %+v", len(l), l[0], l[len(l)-1])
	}
	if l[49].Name != "v5" { // version n keeps what save n replaced
		t.Fatalf("oldest kept: %+v", l[49])
	}

	for who, want := range map[string]int{"": http.StatusUnauthorized, "bob": http.StatusForbidden} {
		if code, _ := call("GET", "/api/dashboards/home/versions", who, ""); code != want {
			t.Errorf("%q listed versions: %d", who, code)
		}
		if code, _ := call("POST", "/api/dashboards/home/versions/10/restore", who, ""); code != want {
			t.Errorf("%q restored a version: %d", who, code)
		}
	}
	if code, _ := call("GET", "/api/dashboards/home/versions/3", "ann", ""); code != http.StatusNotFound {
		t.Errorf("a dropped version: %d", code)
	}

	// One version, without the widgets the editor may not see.
	code, body := call("GET", "/api/dashboards/home/versions/10", "sys", "")
	var v Dashboard
	if json.Unmarshal([]byte(body), &v); code != 200 || v.Name != "v9" || len(v.Widgets) != 1 || v.Widgets[0].Feed != "desk/system" {
		t.Fatalf("version 10: %d %s", code, body)
	}

	// Restoring keeps the current one as a version first, and keeps the owner.
	s.st.update(func(st *State) error {
		d := *st.Dashboards["home"]
		d.Owner = "ann"
		st.Dashboards["home"] = &d
		return nil
	})
	if code, msg := call("POST", "/api/dashboards/home/versions/10/restore", "ann", ""); code != http.StatusNoContent {
		t.Fatalf("restore: %d %s", code, msg)
	}
	var d *Dashboard
	s.st.view(func(st *State) { d = st.Dashboards["home"] })
	if d.Name != "v9" || d.Owner != "ann" || d.SavedBy != "ann" || len(d.Widgets) != 2 {
		t.Fatalf("restored: %+v", d)
	}
	if l := list("ann"); len(l) != maxVersions || l[0].N != 56 || l[0].Name != "v55" {
		t.Fatalf("the restored-over dashboard wasn't kept: %+v", l[0])
	}

	// Deleting the dashboard deletes its versions.
	if code, msg := call("DELETE", "/api/dashboards/home", "admin", ""); code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", code, msg)
	}
	db, _ := s.versionDB()
	var n int
	if db.QueryRow(`SELECT count(*) FROM _versions WHERE slug = 'home'`).Scan(&n); n != 0 {
		t.Fatalf("%d versions left after deleting the dashboard", n)
	}
}

// TestVersionsAtOnce: saves of one dashboard at the same moment each keep their version, numbered in turn; with
// UNIDASH_TEST_PG (TestPGVersionsAtOnce), from two instances on one PostgreSQL database.
func TestVersionsAtOnce(t *testing.T) {
	a := newTestServer(t)
	a.openLogDB()
	t.Cleanup(a.closeLogDB)
	servers := []*Server{a}
	if testPG != "" {
		servers = append(servers, newTestServer(t))
	}
	var wg sync.WaitGroup
	for i := range 20 {
		s := servers[i%len(servers)]
		wg.Go(func() { s.keepVersion(&Dashboard{Slug: "home", Name: fmt.Sprint("v", i), Widgets: []*Widget{}}) })
	}
	wg.Wait()
	db, _ := a.versionDB()
	var n, top int
	if err := db.QueryRow(`SELECT count(*), max(n) FROM _versions WHERE slug = 'home'`).Scan(&n, &top); err != nil || n != 20 || top != 20 {
		t.Errorf("%d versions kept of 20, the newest %d: %v", n, top, err)
	}
}

func TestPGVersionsAtOnce(t *testing.T) {
	testPG = pgURL(t)
	defer func() { testPG = "" }()
	TestVersionsAtOnce(t)
}

func TestCheckDashboardFolderTags(t *testing.T) {
	ok := &Dashboard{Name: "x", Folder: "  Home  ", Tags: []string{" power ", "lab"}}
	if err := checkDashboard(ok); err != nil || ok.Folder != "Home" || ok.Tags[0] != "power" {
		t.Fatalf("%v %+v", err, ok)
	}
	for _, d := range []*Dashboard{
		{Name: "x", Folder: strings.Repeat("f", 101)},
		{Name: "x", Folder: "a\nb"},
		{Name: "x", Tags: strings.Split("a b c d e f g h i j k", " ")},
		{Name: "x", Tags: []string{"a,b"}},
		{Name: "x", Tags: []string{""}},
		{Name: "x", Tags: []string{"a", " a"}},
		{Name: "x", Tags: []string{strings.Repeat("t", 41)}},
	} {
		if checkDashboard(d) == nil {
			t.Errorf("accepted folder %q, tags %q", d.Folder, d.Tags)
		}
	}
}

func TestDashboardFileFolderTags(t *testing.T) {
	_, call := orgRig(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home", Folder: "House", Tags: []string{"lab"}, Widgets: []*Widget{}}
	})
	_, file := call("GET", "/api/dashboards/home/export", "admin", "")
	code, body := call("POST", "/api/dashboards/import", "admin", file)
	var d Dashboard
	if json.Unmarshal([]byte(body), &d); code != 200 || d.Folder != "House" || len(d.Tags) != 1 || d.Tags[0] != "lab" || d.SavedBy != "admin" {
		t.Fatalf("import: %d %s", code, body)
	}
}
