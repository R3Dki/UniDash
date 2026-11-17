package unidash

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// shareRig serves s for the library and snapshot tests.
// call(method, path, user, body) with user "" for a guest; it answers the status, the body and the headers.
func shareRig(t *testing.T, s *Server, fill func(*State)) func(method, path, who, body string) (int, string, http.Header) {
	t.Helper()
	s.st.update(func(st *State) error {
		fill(st)
		for name := range st.Users {
			st.Logins[hashToken(name)] = &Login{User: name}
		}
		return nil
	})
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	return func(method, path, who, body string) (int, string, http.Header) {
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
		return resp.StatusCode, strings.TrimSpace(string(b)), resp.Header
	}
}

func libraryServer(t *testing.T) (*Server, func(method, path, who, body string) (int, string, http.Header)) {
	s := newTestServer(t)
	s.openLogDB()
	t.Cleanup(s.closeLogDB)
	return s, shareRig(t, s, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ed"] = &User{Edit: true, Modules: []string{"*"}, Dashboards: map[string]string{"*": "edit"}} // may create dashboards
		st.Users["ann"] = &User{Modules: []string{"logs"}, Dashboards: map[string]string{"home": "edit"}}      // changes one
		st.Users["bob"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"*": "view"}}            // only views
		st.Users["sys"] = &User{Edit: true, Modules: []string{"system"}, Dashboards: map[string]string{"*": "view"}}
		for _, slug := range []string{"home", "other"} {
			st.Dashboards[slug] = &Dashboard{Slug: slug, Name: slug, Theme: map[string]string{}, Widgets: []*Widget{},
				Variables: []*Variable{{Name: "host", Kind: "custom", Values: []string{"desk"}}}}
		}
	})
}

type libItem struct {
	LibraryWidget
	Module string
	Uses   int
	Edit   bool
}

func TestLibraryPermissions(t *testing.T) {
	_, call := libraryServer(t)
	add := `{"feed":"desk/logs","title":"Logs","options":{"n":1},"w":4,"h":3}`
	if code, msg, _ := call("POST", "/api/library", "bob", add); code != http.StatusForbidden {
		t.Fatalf("a viewer added to the library: %d %s", code, msg)
	}
	if code, msg, _ := call("POST", "/api/library", "", add); code != http.StatusUnauthorized {
		t.Fatalf("a guest added to the library: %d %s", code, msg)
	}
	if code, msg, _ := call("POST", "/api/library", "ann", `{"feed":"bad feed","w":4,"h":3}`); code != http.StatusBadRequest {
		t.Fatalf("a bad feed was taken: %d %s", code, msg)
	}
	code, body, _ := call("POST", "/api/library", "ann", add) // she may change a dashboard
	var it LibraryWidget
	if code != 200 || json.Unmarshal([]byte(body), &it) != nil || it.ID == "" || it.Owner != "ann" {
		t.Fatalf("ann's add: %d %s", code, body)
	}
	list := func(who string) []libItem {
		t.Helper()
		code, body, _ := call("GET", "/api/library", who, "")
		var out []libItem
		if code != 200 || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("list as %s: %d %s", who, code, body)
		}
		return out
	}
	if l := list("sys"); len(l) != 0 {
		t.Errorf("sys can't see the logs module, yet was listed its widget: %+v", l)
	}
	if l := list("bob"); len(l) != 1 || l[0].Edit || l[0].Module != "logs" {
		t.Errorf("bob should see it but not change it: %+v", l)
	}
	for _, who := range []string{"ann", "ed", "admin"} {
		if l := list(who); len(l) != 1 || !l[0].Edit {
			t.Errorf("%s may change it (maker, may create dashboards, admin): %+v", who, l)
		}
	}
	put := `{"feed":"desk/logs","title":"Renamed"}`
	for who, want := range map[string]int{"sys": http.StatusNotFound, "bob": http.StatusForbidden, "": http.StatusUnauthorized, "ed": http.StatusNoContent} {
		if code, msg, _ := call("PUT", "/api/library/"+it.ID, who, put); code != want {
			t.Errorf("PUT as %q: %d %s, want %d", who, code, msg, want)
		}
	}
	if l := list("ann"); l[0].Title != "Renamed" || l[0].W != 4 || l[0].SavedBy != "ed" {
		t.Errorf("the change didn't keep the size or note who made it: %+v", l[0])
	}
	if code, msg, _ := call("DELETE", "/api/library/"+it.ID, "bob", ""); code != http.StatusForbidden {
		t.Errorf("bob deleted it: %d %s", code, msg)
	}
	if code, msg, _ := call("DELETE", "/api/library/"+it.ID, "ann", ""); code != http.StatusNoContent {
		t.Errorf("ann couldn't delete an unused item: %d %s", code, msg)
	}
}

func TestLibraryShared(t *testing.T) {
	s, call := libraryServer(t)
	_, body, _ := call("POST", "/api/library", "ed", `{"feed":"desk/logs","title":"Logs","options":{"n":1},"w":4,"h":3}`)
	var it LibraryWidget
	json.Unmarshal([]byte(body), &it)
	// Each dashboard places it its own way; what the browser sends for the rest doesn't count.
	for i, slug := range []string{"home", "other"} {
		w := fmt.Sprintf(`{"name":%q,"variables":[{"name":"host","kind":"custom","values":["desk"]}],"widgets":[{"id":"w","lib":%q,"feed":"stale/x","title":"stale","x":%d,"y":1,"w":%d,"h":2}]}`, slug, it.ID, i, 3+i)
		if code, msg, _ := call("PUT", "/api/dashboards/"+slug, "ed", w); code != http.StatusNoContent {
			t.Fatalf("save %s: %d %s", slug, code, msg)
		}
	}
	widget := func(slug string) Widget {
		var w Widget
		s.st.view(func(st *State) { w = *st.Dashboards[slug].Widgets[0] })
		return w
	}
	if w := widget("other"); w.Lib != it.ID || w.Feed != "desk/logs" || w.Title != "Logs" || string(w.Options) != `{"n":1}` || w.X != 1 || w.W != 4 {
		t.Fatalf("the dashboard widget didn't take the item's feed, title and options with its own place: %+v", w)
	}

	// Changing it changes it everywhere, keeping each dashboard's place and a version from before.
	if code, msg, _ := call("PUT", "/api/library/"+it.ID, "ed", `{"feed":"$host/logs","title":"Logs of $host","options":{"n":2}}`); code != http.StatusNoContent {
		t.Fatalf("change: %d %s", code, msg)
	}
	for _, slug := range []string{"home", "other"} {
		if w := widget(slug); w.Feed != "$host/logs" || w.Title != "Logs of $host" || string(w.Options) != `{"n":2}` || w.Y != 1 {
			t.Errorf("%s didn't change with the library: %+v", slug, w)
		}
	}
	if code, body, _ := call("GET", "/api/dashboards/other/versions", "ed", ""); code != 200 || !strings.Contains(body, `"n":2`) {
		t.Errorf("the library change didn't keep a version: %d %s", code, body)
	}
	// A dashboard without the variable can't take a feed that uses it, so the change is refused as a whole.
	s.st.update(func(st *State) error {
		d := *st.Dashboards["other"]
		d.Variables = nil
		d.Widgets = []*Widget{{ID: "w", Lib: it.ID, Feed: "desk/logs", X: 0, Y: 0, W: 2, H: 2}}
		st.Dashboards["other"] = &d
		return nil
	})
	if code, _, _ := call("PUT", "/api/library/"+it.ID, "ed", `{"feed":"$host/logs","title":"Changed","options":{"n":3}}`); code != http.StatusBadRequest {
		t.Errorf("a feed with a variable 'other' lacks was taken: %d", code)
	}
	if w := widget("home"); w.Title != "Logs of $host" {
		t.Errorf("a refused change still changed home: %+v", w)
	}
	call("PUT", "/api/library/"+it.ID, "ed", `{"feed":"desk/logs","title":"Logs","options":{"n":2}}`)

	// Viewers only get it if they may see its feed.
	if _, body, _ := call("GET", "/api/dashboards/home", "sys", ""); strings.Contains(body, `"lib"`) {
		t.Errorf("sys can't see logs but got the library widget: %s", body)
	}
	if _, body, _ := call("GET", "/api/dashboards/home", "bob", ""); !strings.Contains(body, `"lib":"`+it.ID+`"`) {
		t.Errorf("bob should get the library widget: %s", body)
	}

	// An export inlines it, and an import of that doesn't link to anything.
	code, file, _ := call("GET", "/api/dashboards/home/export", "ed", "")
	if code != 200 || strings.Contains(file, `"lib"`) || !strings.Contains(file, `"title": "Logs"`) {
		t.Fatalf("export: %d %s", code, file)
	}
	code, body, _ = call("POST", "/api/dashboards/import", "ed", file)
	var imp Dashboard
	if code != 200 || json.Unmarshal([]byte(body), &imp) != nil || imp.Widgets[0].Lib != "" || imp.Widgets[0].Feed != "desk/logs" {
		t.Fatalf("import: %d %s", code, body)
	}

	// Restoring a version from before a change (#3 has "Logs of $host") shows the item as it is now.
	if code, msg, _ := call("POST", "/api/dashboards/home/versions/3/restore", "ed", ""); code != http.StatusNoContent {
		t.Fatalf("restore: %d %s", code, msg)
	}
	if w := widget("home"); w.Title != "Logs" || w.Feed != "desk/logs" || w.Lib != it.ID {
		t.Errorf("the restored widget isn't the item as it is now: %+v", w)
	}

	// Deleting it while in use asks first; then the dashboards keep their copy, unlinked.
	if code, msg, _ := call("DELETE", "/api/library/"+it.ID, "ed", ""); code != http.StatusConflict || !strings.Contains(msg, "2 dashboards") {
		t.Errorf("deleting an item in use didn't ask: %d %s", code, msg)
	}
	if code, msg, _ := call("DELETE", "/api/library/"+it.ID+"?unlink=1", "ed", ""); code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", code, msg)
	}
	for _, slug := range []string{"home", "other"} {
		if w := widget(slug); w.Lib != "" || w.Feed != "desk/logs" || w.Title != "Logs" {
			t.Errorf("%s lost its copy: %+v", slug, w)
		}
	}
	// A dashboard saved with a link to an item that's gone keeps what it has.
	call("PUT", "/api/dashboards/home", "ed", `{"name":"home","widgets":[{"id":"w","lib":"gone","feed":"desk/logs","title":"Mine","x":0,"y":0,"w":2,"h":2}]}`)
	if w := widget("home"); w.Lib != "" || w.Title != "Mine" {
		t.Errorf("a link to a missing item stayed: %+v", w)
	}
}
