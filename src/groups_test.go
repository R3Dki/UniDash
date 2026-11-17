package unidash

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestGroupsUnion(t *testing.T) {
	st := &State{
		Groups: map[string]*Group{
			"ops":  {Edit: true, Modules: []string{"logs"}, Actions: []string{"logs/*"}, Dashboards: map[string]string{"*": "edit", "bobs": "view"}},
			"kids": {Modules: []string{"tv"}},
		},
		Dashboards: map[string]*Dashboard{"x": {Slug: "x"}, "y": {Slug: "y"}, "bobs": {Slug: "bobs", Owner: "bob"}, "pri": {Slug: "pri", Owner: "bob"}},
	}
	own := &User{Modules: []string{"power"}, Actions: []string{"power/wake"}, Dashboards: map[string]string{"*": "view", "x": "view"},
		Groups: []string{"ops", "gone"}}
	u := withGroups(st, own)
	for _, c := range []struct {
		mod, act string
		see, run bool
	}{{"power", "wake", true, true}, {"power", "off", true, false}, {"logs", "clear", true, true}, {"tv", "on", false, false}} {
		if u.canSee(c.mod) != c.see || u.canRun(c.mod, c.act) != c.run {
			t.Errorf("%s/%s: see %v run %v", c.mod, c.act, u.canSee(c.mod), u.canRun(c.mod, c.act))
		}
	}
	if !u.Edit || u.Admin {
		t.Errorf("edit %v admin %v", u.Edit, u.Admin)
	}
	// The user's own "x: view" limits only their own access; the group's "*: edit" still counts.
	for slug, want := range map[string]string{"x": "edit", "y": "edit", "bobs": "view", "pri": ""} {
		if got := u.access("amy", st.Dashboards[slug]); got != want {
			t.Errorf("access %s = %q, want %q", slug, got, want)
		}
	}
	if own.Edit || len(own.Modules) != 1 || own.Dashboards["x"] != "view" {
		t.Errorf("the user itself changed: %+v", own)
	}
	if plain := (&User{}); withGroups(st, plain) != plain {
		t.Error("a user without groups should come back as it is")
	}
}

func TestGroupHandlers(t *testing.T) {
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["amy"] = &User{Modules: []string{}, Favorites: []string{"home"}}
		st.Users["ben"] = &User{Groups: []string{"ops"}}
		st.Groups["ops"] = &Group{}
		st.Logins[hashToken("amy")] = &Login{User: "amy"}
	})
	call := func(h http.HandlerFunc, method, name, body string) int {
		req := httptest.NewRequest(method, "/", strings.NewReader(body))
		req.SetPathValue("name", name)
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec.Code
	}
	if c := call(s.putGroup, "PUT", "tv", `{"modules":["tv"],"members":["amy"]}`); c != 204 {
		t.Fatal(c)
	}
	if c := call(s.putGroup, "PUT", "bad", `{"members":["nobody"]}`); c != 400 {
		t.Fatalf("unknown member: %d", c)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "amy"})
	if _, u := s.who(req); !u.canSee("tv") {
		t.Fatal("amy should see tv through her group")
	}
	if c := call(s.putUser, "PUT", "amy", `{"modules":[],"groups":["tv","ops"]}`); c != 204 {
		t.Fatal(c)
	}
	if c := call(s.putUser, "PUT", "amy", `{"groups":["nope"]}`); c != 400 {
		t.Fatalf("unknown group: %d", c)
	}
	if c := call(s.deleteGroup, "DELETE", "ops", ""); c != 204 {
		t.Fatal(c)
	}
	s.st.view(func(st *State) {
		if a, b := st.Users["amy"], st.Users["ben"]; !slices.Equal(a.Groups, []string{"tv"}) || len(b.Groups) != 0 || !slices.Equal(a.Favorites, []string{"home"}) {
			t.Errorf("amy %+v ben %+v", a, b)
		}
	})
	if _, u := s.who(req); u.canSee("logs") || !u.canSee("tv") {
		t.Error("deleted group still counts")
	}
}
