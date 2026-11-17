package unidash

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDashboardAccess(t *testing.T) {
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ann"] = &User{Edit: true, Modules: []string{"*"}, Dashboards: map[string]string{"*": "view"}}
		st.Users["bob"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"*": "view"}}
		st.Users["cy"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"shared": "edit"}}
		st.Users["dee"] = &User{Modules: []string{"*"}, Groups: []string{"tv"}}
		st.Groups["tv"] = &Group{}
		for _, u := range []string{"admin", "ann", "bob", "cy", "dee"} {
			st.Logins[hashToken(u)] = &Login{User: u}
		}
		st.Dashboards["shared"] = &Dashboard{Slug: "shared", Name: "Shared"}
		st.Dashboards["other"] = &Dashboard{Slug: "other", Name: "Other"}
	})
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	call := func(method, path, who, body string) (int, string) {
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
		return resp.StatusCode, string(b)
	}
	list := func(who string) string {
		t.Helper()
		_, body := call("GET", "/api/dashboards", who, "")
		var items []struct {
			Slug string
			Edit bool
		}
		json.Unmarshal([]byte(body), &items)
		var out []string
		for _, i := range items {
			if i.Edit {
				i.Slug += "*"
			}
			out = append(out, i.Slug)
		}
		slices.Sort(out)
		return strings.Join(out, ",")
	}

	// ann creates a dashboard: it's hers, and nobody else but admins sees it.
	code, body := call("POST", "/api/dashboards", "ann", `{"name":"Mine"}`)
	if code != 200 || !strings.Contains(body, `"owner":"ann"`) {
		t.Fatalf("create: %d %s", code, body)
	}
	if code, _ := call("POST", "/api/dashboards", "bob", `{"name":"Nope"}`); code != 403 {
		t.Errorf("bob may not create dashboards: %d", code)
	}
	for who, want := range map[string]string{"admin": "mine*,other*,shared*", "ann": "mine*,other,shared", "bob": "other,shared", "cy": "shared*"} {
		if got := list(who); got != want {
			t.Errorf("%s sees %s, want %s", who, got, want)
		}
	}
	for _, c := range []struct {
		method, path, who, body string
		code                    int
	}{
		{"GET", "/api/dashboards/mine", "bob", "", 403},
		{"GET", "/api/dashboards/mine/events", "bob", "", 403},
		{"GET", "/api/dashboards/other", "cy", "", 403},
		{"PUT", "/api/dashboards/shared", "bob", `{"name":"x"}`, 403},
		{"PUT", "/api/dashboards/shared", "cy", `{"name":"Shared by cy"}`, 204},
		{"DELETE", "/api/dashboards/shared", "cy", "", 403}, // changing isn't deleting
		{"PUT", "/api/dashboards/mine", "ann", `{"name":"Mine","owner":"bob"}`, 204},
		{"GET", "/api/dashboards/mine/share", "bob", "", 403},
		{"PUT", "/api/dashboards/mine/share", "ann", `{"users":{"admin":"view"}}`, 400},
		{"PUT", "/api/dashboards/mine/share", "ann", `{"users":{"bob":"edit"}}`, 204},
		{"PUT", "/api/dashboards/shared/share", "ann", `{"users":{"bob":"edit"}}`, 403}, // not hers
		{"PUT", "/api/dashboards/other", "admin", `{"name":"Other","owner":"nobody"}`, 400},
		{"PUT", "/api/dashboards/other", "admin", `{"name":"Other","owner":"cy"}`, 204},
	} {
		if code, body := call(c.method, c.path, c.who, c.body); code != c.code {
			t.Errorf("%s %s as %s: got %d %s, want %d", c.method, c.path, c.who, code, body, c.code)
		}
	}
	// ann couldn't hand her dashboard to bob, but shared it with him; the admin gave "other" to cy.
	s.st.view(func(st *State) {
		if o := st.Dashboards["mine"].Owner; o != "ann" {
			t.Errorf("only admins may change the owner, now %q", o)
		}
		if o := st.Dashboards["other"].Owner; o != "cy" {
			t.Errorf("the admin should have given other to cy, owner %q", o)
		}
	})
	if got := list("bob"); got != "mine*,shared" {
		t.Errorf("after sharing, bob sees %s", got)
	}
	if got := list("cy"); got != "other*,shared*" {
		t.Errorf("cy owns other now, sees %s", got)
	}
	if _, body := call("GET", "/api/dashboards/mine/share", "ann", ""); !strings.Contains(body, `{"name":"bob","access":"edit","all":false}`) || strings.Contains(body, "admin") {
		t.Errorf("share list: %s", body)
	}
	// Groups are shared with the same way, listed after the users.
	if code, _ := call("PUT", "/api/dashboards/mine/share", "ann", `{"groups":{"nope":"view"}}`); code != 400 {
		t.Errorf("sharing with a missing group: %d", code)
	}
	if code, _ := call("PUT", "/api/dashboards/mine/share", "ann", `{"groups":{"tv":"view"}}`); code != 204 {
		t.Errorf("sharing with a group: %d", code)
	}
	if got := list("dee"); got != "mine" {
		t.Errorf("dee sees it through her group, sees %q", got)
	}
	if _, body := call("GET", "/api/dashboards/mine/share", "ann", ""); !strings.HasSuffix(strings.TrimSpace(body), `{"name":"tv","access":"view","all":false,"group":true}]`) {
		t.Errorf("share list with groups: %s", body)
	}
	if code, _ := call("DELETE", "/api/dashboards/mine", "bob", ""); code != 403 {
		t.Errorf("bob can change mine but not delete it: %d", code)
	}
	if code, _ := call("DELETE", "/api/dashboards/mine", "ann", ""); code != 204 {
		t.Errorf("the owner may delete: %d", code)
	}
	s.st.view(func(st *State) {
		if _, ok := st.Groups["tv"].Dashboards["mine"]; ok {
			t.Error("a deleted dashboard stays in its group")
		}
	})
	s.st.view(func(st *State) {
		if _, ok := st.Users["bob"].Dashboards["mine"]; ok {
			t.Error("a deleted dashboard should drop out of users' access")
		}
	})
}

func TestDashboardAccessMigration(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"users":{"ed":{"edit":true},"vi":{}}}`), 0o600)
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.lock.Close()
	if a, b := st.s.Users["ed"].Dashboards["*"], st.s.Users["vi"].Dashboards["*"]; a != "edit" || b != "view" {
		t.Errorf("old users should keep what they could do: editor %q, viewer %q", a, b)
	}
}
