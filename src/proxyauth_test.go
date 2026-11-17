package unidash

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestProxyAuth(t *testing.T) {
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["amy"] = &User{}
		st.Groups["ops"] = &Group{Modules: []string{"logs"}}
		st.Logins[hashToken("amy")] = &Login{User: "amy"}
		st.Login.Proxy = ProxySettings{Header: "Remote-User", GroupsHeader: "Remote-Groups", Trusted: []string{"10.0.0.0/8", "::1"}}
	})
	req := func(from, user, groups string, session bool) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = from + ":4000"
		if user != "" {
			r.Header.Set("Remote-User", user)
		}
		if groups != "" {
			r.Header.Set("Remote-Groups", groups)
		}
		if session {
			r.AddCookie(&http.Cookie{Name: "session", Value: "amy"})
		}
		return r
	}
	check := func(r *http.Request, want string) *User {
		t.Helper()
		name, u := s.who(r)
		if name != want {
			t.Fatalf("who = %q, want %q", name, want)
		}
		return u
	}
	if u := check(req("10.1.2.3", "Bob", "Other|ops, x", false), "bob"); !u.canSee("logs") || u.Admin {
		t.Fatalf("bob: %+v", u)
	}
	s.st.view(func(st *State) {
		if b := st.Users["bob"]; b == nil || !slices.Equal(b.Groups, []string{"ops"}) || b.Password != "" {
			t.Fatalf("bob made as %+v", b)
		}
	})
	if u := check(req("10.1.2.3", "bob", "", false), "bob"); u.canSee("logs") {
		t.Fatal("groups follow the header: none now")
	}
	check(req("[::1]", "amy", "", false), "amy")
	check(req("192.168.1.5", "admin", "", false), "")   // not a trusted proxy: the header means nothing
	check(req("192.168.1.5", "admin", "", true), "amy") // only the session counts
	check(req("10.0.0.1", "", "", true), "amy")         // the proxy sent no user: the session counts
	check(req("10.0.0.1", "bad name!", "", true), "")   // fails closed
	s.st.update(func(st *State) error { st.Login.CreateUsers = false; return nil })
	check(req("10.0.0.1", "eve", "", true), "")

	// The redirect address: a trusted proxy's forwarded host, else the request's, unless the public address is set.
	set := LoginSettings{Proxy: ProxySettings{Trusted: []string{"10.0.0.0/8"}}}
	r := req("10.0.0.1", "", "", false)
	r.Host = "internal:8080"
	r.Header.Set("X-Forwarded-Host", "dash.example.com")
	r.Header.Set("X-Forwarded-Proto", "https")
	if got := baseURL(r, set); got != "https://dash.example.com" {
		t.Error(got)
	}
	r.RemoteAddr = "192.168.1.5:1"
	if got := baseURL(r, set); got != "http://internal:8080" {
		t.Error(got)
	}
	set.PublicURL = "https://pub.example.com/"
	if got := baseURL(r, set); got != "https://pub.example.com" {
		t.Error(got)
	}
}
