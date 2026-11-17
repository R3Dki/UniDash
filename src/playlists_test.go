package unidash

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func orgUsers(st *State) {
	st.Users["admin"] = &User{Admin: true}
	st.Users["ann"] = &User{Edit: true, Modules: []string{"*"}, Dashboards: map[string]string{"*": "view"}}
	st.Users["bob"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"*": "view"}}
	st.Dashboards["pub"] = &Dashboard{Slug: "pub", Name: "Pub", Public: true}
	st.Dashboards["priv"] = &Dashboard{Slug: "priv", Name: "Priv"}
	st.Dashboards["anns"] = &Dashboard{Slug: "anns", Name: "Ann's", Owner: "ann"}
	st.Dashboards["carls"] = &Dashboard{Slug: "carls", Name: "Carl's", Owner: "carl"}
}

func TestPlaylists(t *testing.T) {
	s, call := orgRig(t, orgUsers)
	dashboards := func(who, slug string) (int, []string) {
		t.Helper()
		code, body := call("GET", "/api/playlists/"+slug, who, "")
		var p playlistView
		json.Unmarshal([]byte(body), &p)
		return code, p.Dashboards
	}

	if code, _ := call("POST", "/api/playlists", "bob", `{"name":"Wall","dashboards":["pub"],"seconds":30}`); code != http.StatusForbidden {
		t.Fatalf("a viewer made a playlist: %d", code)
	}
	for _, bad := range []string{`{"name":"","dashboards":["pub"],"seconds":30}`, `{"name":"W","dashboards":[],"seconds":30}`,
		`{"name":"W","dashboards":["pub"],"seconds":1}`, `{"name":"W","dashboards":["carls"],"seconds":30}`, `{"name":"W","dashboards":["nope"],"seconds":30}`} {
		if code, _ := call("POST", "/api/playlists", "ann", bad); code != http.StatusBadRequest {
			t.Errorf("made %s: %d", bad, code)
		}
	}
	code, body := call("POST", "/api/playlists", "ann", `{"name":"Ann's wall","dashboards":["anns","pub"],"seconds":30,"kiosk":true}`)
	var p Playlist
	if json.Unmarshal([]byte(body), &p); code != 200 || p.Slug != "ann-s-wall" || p.Owner != "ann" || !p.Kiosk {
		t.Fatalf("create: %d %s", code, body)
	}
	if code, _ := call("POST", "/api/playlists", "admin", `{"name":"Lobby","dashboards":["pub","priv","anns"],"seconds":10,"public":true}`); code != 200 {
		t.Fatalf("admin create: %d", code)
	}

	// Each viewer gets the dashboards they may see; guests only public playlists and dashboards.
	for _, c := range []struct {
		who, slug string
		code      int
		want      string
	}{
		{"", "lobby", 200, "pub"},
		{"bob", "lobby", 200, "pub priv"},
		{"ann", "lobby", 200, "pub priv anns"},
		{"", "ann-s-wall", http.StatusUnauthorized, ""},
		{"bob", "ann-s-wall", 200, "pub"},
		{"bob", "nope", http.StatusNotFound, ""},
	} {
		if code, got := dashboards(c.who, c.slug); code != c.code || strings.Join(got, " ") != c.want {
			t.Errorf("%q playing %s: %d %v", c.who, c.slug, code, got)
		}
	}
	_, body = call("GET", "/api/playlists", "", "")
	if !strings.Contains(body, `"lobby"`) || strings.Contains(body, "ann-s-wall") {
		t.Errorf("a guest's list: %s", body)
	}
	_, body = call("GET", "/api/playlists", "bob", "")
	if !strings.Contains(body, `"lobby"`) || !strings.Contains(body, "ann-s-wall") || strings.Contains(body, `"edit":true`) {
		t.Errorf("bob's list: %s", body)
	}

	// Only the maker or an admin changes one; an admin's, only admins.
	for _, c := range []struct {
		method, slug, who string
		code              int
	}{
		{"PUT", "lobby", "ann", http.StatusForbidden},
		{"PUT", "ann-s-wall", "bob", http.StatusForbidden},
		{"PUT", "ann-s-wall", "", http.StatusUnauthorized},
		{"PUT", "ann-s-wall", "ann", http.StatusNoContent},
		{"PUT", "ann-s-wall", "admin", http.StatusNoContent},
		{"DELETE", "lobby", "bob", http.StatusForbidden},
	} {
		if code, msg := call(c.method, "/api/playlists/"+c.slug, c.who, `{"name":"Renamed","dashboards":["pub"],"seconds":60}`); code != c.code {
			t.Errorf("%s %s as %q: %d %s", c.method, c.slug, c.who, code, msg)
		}
	}
	s.st.view(func(st *State) { p = *st.Playlists["ann-s-wall"] })
	if p.Name != "Renamed" || p.Seconds != 60 || p.Owner != "ann" || p.Slug != "ann-s-wall" {
		t.Errorf("after changes: %+v", p)
	}

	// A deleted dashboard leaves the playlists.
	if code, _ := call("DELETE", "/api/dashboards/priv", "admin", ""); code != http.StatusNoContent {
		t.Fatal("delete dashboard")
	}
	if _, got := dashboards("admin", "lobby"); strings.Join(got, " ") != "pub anns" {
		t.Errorf("after deleting priv: %v", got)
	}
	if code, _ := call("DELETE", "/api/playlists/ann-s-wall", "ann", ""); code != http.StatusNoContent {
		t.Error("ann couldn't delete her playlist")
	}
	s.st.view(func(st *State) {
		if st.Playlists["ann-s-wall"] != nil {
			t.Error("still there")
		}
	})
}

func TestFavoritesAndHome(t *testing.T) {
	s, call := orgRig(t, orgUsers)
	for _, c := range []struct {
		path, who, body string
		code            int
	}{
		{"/api/me/favorites", "", `{"favorites":["pub"]}`, http.StatusUnauthorized},
		{"/api/me/favorites", "bob", `{"favorites":["carls"]}`, http.StatusBadRequest},
		{"/api/me/favorites", "bob", `{"favorites":["pub","priv","pub"]}`, http.StatusNoContent},
		{"/api/me/home", "bob", `{"home":"anns"}`, http.StatusBadRequest},
		{"/api/me/home", "bob", `{"home":"priv"}`, http.StatusNoContent},
		{"/api/me/home", "ann", `{"home":"anns"}`, http.StatusNoContent},
	} {
		if code, msg := call("PUT", c.path, c.who, c.body); code != c.code {
			t.Errorf("%s %s as %q: %d %s", c.path, c.body, c.who, code, msg)
		}
	}
	_, body := call("GET", "/api/dashboards", "bob", "")
	var list []struct {
		Slug           string
		Favorite, Home bool
	}
	json.Unmarshal([]byte(body), &list)
	var stars, home []string
	for _, d := range list {
		if d.Favorite {
			stars = append(stars, d.Slug)
		}
		if d.Home {
			home = append(home, d.Slug)
		}
	}
	slices.Sort(stars)
	if strings.Join(stars, " ") != "priv pub" || strings.Join(home, " ") != "priv" {
		t.Fatalf("bob's list: %s", body)
	}
	// Deleting a dashboard takes it out of favorites and home.
	call("DELETE", "/api/dashboards/priv", "admin", "")
	s.st.view(func(st *State) {
		if u := st.Users["bob"]; u.Home != "" || slices.Contains(u.Favorites, "priv") || !slices.Contains(u.Favorites, "pub") {
			t.Errorf("after deleting priv: %+v", u)
		}
	})
	if code, _ := call("PUT", "/api/me/home", "bob", `{"home":""}`); code != http.StatusNoContent {
		t.Error("couldn't clear home")
	}
}
