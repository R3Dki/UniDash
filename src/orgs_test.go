package unidash

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// orgsRig is a server with organizations on: 1 ("Main") and 2 ("Customers"), each with a dashboard, an agent, a
// source, a group, a token, a playlist, a library widget and a recording rule. admin administers the server; dave
// organization 1 only; bob organization 2 only (he isn't in 1); alice is a user of 1, carol of both (she may edit
// in 2). Sessions are named after them; tokens are udt_alice (1) and udt_bob, udt_carol2 (2).
func orgsRig(t *testing.T) (*Server, func(method, path, auth, body string, hdr ...string) (int, string)) {
	t.Helper()
	s := newLogTestServer(t, t.TempDir())
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	all := []string{"*"}
	s.st.update(func(st *State) error {
		st.OrgsOn = true
		st.Orgs = map[string]*Org{"2": {Name: "Customers"}}
		st.OrgModules = []string{"logs"} // organizations' server sources may use it (sourceOff)
		st.Users["admin"] = &User{Admin: true}
		st.Users["dave"] = &User{OrgAdmin: true, Modules: all, Actions: all, Dashboards: map[string]string{"*": "edit"}}
		st.Users["alice"] = &User{Edit: true, Modules: all, Dashboards: map[string]string{"*": "view"}}
		st.Users["bob"] = &User{NoMain: true, Orgs: map[int]*Membership{2: {Admin: true, Modules: all, Actions: all}}}
		st.Users["carol"] = &User{Modules: []string{"system"}, Dashboards: map[string]string{"*": "view"},
			Orgs: map[int]*Membership{2: {Edit: true, Modules: all, Dashboards: map[string]string{"*": "view"}}}}
		for _, n := range []string{"admin", "dave", "alice", "bob", "carol"} {
			st.Logins[hashToken(n)] = &Login{User: n}
		}
		st.Tokens[hashToken("udt_alice")] = &APIToken{ID: "t1", Name: "one", User: "alice", Scope: "full"}
		st.Tokens[hashToken("udt_bob")] = &APIToken{ID: "t2", Name: "two", User: "bob", Scope: "full", Org: 2}
		st.Tokens[hashToken("udt_carol2")] = &APIToken{ID: "t3", Name: "three", User: "carol", Scope: "full", Org: 2}
		st.Dashboards["one"] = &Dashboard{Slug: "one", Name: "One", Widgets: []*Widget{{ID: "w", Feed: "*/logs", W: 4, H: 3}}}
		st.Dashboards["two"] = &Dashboard{Slug: "two", Name: "Two", Org: 2, Widgets: []*Widget{{ID: "w", Feed: "*/logs", W: 4, H: 3}}}
		st.Agents["pc1"] = &AgentInfo{Token: hashToken("pc1"), Modules: []string{"logs"}}
		st.Agents["pc2"] = &AgentInfo{Token: hashToken("pc2"), Modules: []string{"logs"}, Org: 2}
		st.Instances["src1"] = &Instance{Module: "logs", Settings: map[string]string{}}
		st.Instances["src2"] = &Instance{Module: "logs", Settings: map[string]string{}, Org: 2}
		st.Groups["g1"] = &Group{}
		st.Groups["g2"] = &Group{Org: 2}
		st.Playlists = map[string]*Playlist{"p1": {Slug: "p1", Name: "P1", Dashboards: []string{"one"}, Seconds: 30},
			"p2": {Slug: "p2", Name: "P2", Dashboards: []string{"two"}, Seconds: 30, Org: 2}}
		st.Library = map[string]*LibraryWidget{"l1": {ID: "l1", Feed: "query", W: 2, H: 2}, "l2": {ID: "l2", Feed: "query", W: 2, H: 2, Org: 2}}
		st.Recording = []RecordingRule{{Name: "r1", Query: `sum(rate({module="logs"}[1m]))`, Every: 60},
			{Name: "r2", Query: `sum(rate({module="logs"}[1m]))`, Every: 60, Org: 2}}
		return nil
	})
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	return s, func(method, path, auth, body string, hdr ...string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if strings.HasPrefix(auth, "udt_") {
			req.Header.Set("Authorization", "Bearer "+auth)
		} else if auth != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: auth})
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			if hdr[i] == "Cookie" {
				req.AddCookie(&http.Cookie{Name: "org", Value: hdr[i+1]})
			} else {
				req.Header.Set(hdr[i], hdr[i+1])
			}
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

// names lists the "name" (or slug, id) of each item of a JSON list, or of its key's list.
func names(t *testing.T, body, key string) []string {
	t.Helper()
	var list []map[string]any
	if key != "" {
		var m map[string]json.RawMessage
		json.Unmarshal([]byte(body), &m)
		body = string(m[key])
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	var out []string
	for _, x := range list {
		for _, k := range []string{"slug", "name", "id"} {
			if v, ok := x[k].(string); ok {
				out = append(out, v)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}

func TestOrgIsolation(t *testing.T) {
	_, do := orgsRig(t)
	lists := []struct{ path, key, one, two string }{
		{"/api/dashboards", "", "one", "two"},
		{"/api/agents", "", "pc1", "pc2"},
		{"/api/instances", "", "src1", "src2"},
		{"/api/groups", "", "g1", "g2"},
		{"/api/tokens", "tokens", "one", "two"},
		{"/api/playlists", "", "p1", "p2"},
		{"/api/library", "", "l1", "l2"},
		{"/api/recording", "rules", "r1", "r2"},
	}
	for _, l := range lists {
		if _, b := do("GET", l.path, "dave", ""); !slices.Contains(names(t, b, l.key), l.one) || slices.Contains(names(t, b, l.key), l.two) {
			t.Errorf("%s for organization 1: %s", l.path, b)
		}
		if _, b := do("GET", l.path, "bob", ""); !slices.Contains(names(t, b, l.key), l.two) || slices.Contains(names(t, b, l.key), l.one) {
			t.Errorf("%s for organization 2: %s", l.path, b)
		}
	}
	// Another organization's item is 404 (or, to make one of its name, a name that's taken), from both sides.
	for _, c := range []struct {
		method, path, who, body string
		want                    int
	}{
		{"GET", "/api/dashboards/one", "bob", "", 404},
		{"GET", "/api/dashboards/two", "alice", "", 404},
		{"PUT", "/api/dashboards/one", "bob", `{"name":"x"}`, 404},
		{"DELETE", "/api/dashboards/one", "bob", "", 404},
		{"GET", "/api/dashboards/one/export", "bob", "", 404},
		{"GET", "/api/dashboards/one/versions", "bob", "", 404},
		{"GET", "/api/dashboards/one/events", "bob", "", 404},
		{"GET", "/api/dashboards/one/snapshots", "bob", "", 404},
		{"DELETE", "/api/agents/pc1", "bob", "", 404},
		{"GET", "/api/agents/pc2/config", "dave", "", 404},
		{"PUT", "/api/agents/pc1/fields", "bob", `{"every":30}`, 404},
		{"DELETE", "/api/instances/src2", "dave", "", 404},
		{"DELETE", "/api/groups/g1", "bob", "", 404},
		{"DELETE", "/api/tokens/t1", "bob", "", 404},
		{"GET", "/api/playlists/p1", "bob", "", 404},
		{"PUT", "/api/playlists/p1", "bob", `{"name":"x","dashboards":["two"],"seconds":30}`, 404},
		{"PUT", "/api/library/l1", "bob", `{"feed":"query","w":2,"h":2}`, 404},
		{"DELETE", "/api/library/l2", "dave", "", 404},
		{"GET", "/api/feeds/pc1/logs", "bob", "", 404},
		{"GET", "/api/logs?agent=pc1", "bob", "", 404},
	} {
		if code, b := do(c.method, c.path, c.who, c.body); code != c.want {
			t.Errorf("%s %s as %s: %d %s, want %d", c.method, c.path, c.who, code, b, c.want)
		}
	}
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/api/instances/src1", `{"module":"logs","settings":{}}`},
		{"PUT", "/api/groups/g1", `{"modules":[]}`},
		{"POST", "/api/agents", `{"name":"pc1"}`},
	} {
		if code, b := do(c.method, c.path, "bob", c.body); code != 400 || b != "that name is taken" {
			t.Errorf("%s %s as bob: %d %s", c.method, c.path, code, b)
		}
	}
	// What an organization makes is its own.
	if code, b := do("POST", "/api/dashboards", "bob", `{"name":"Mine"}`); code != 200 {
		t.Fatalf("bob makes a dashboard: %d %s", code, b)
	}
	if _, b := do("GET", "/api/dashboards", "alice", ""); strings.Contains(b, "mine") {
		t.Errorf("organization 2's new dashboard listed in 1: %s", b)
	}
	if code, b := do("PUT", "/api/recording", "bob", `{"rules":[{"name":"r9","query":"sum(rate({module=\"logs\"}[1m]))","every":60}]}`); code != 204 {
		t.Fatalf("bob's recording rules: %d %s", code, b)
	}
	if _, b := do("GET", "/api/recording", "dave", ""); !strings.Contains(b, `"r1"`) || strings.Contains(b, "r9") {
		t.Errorf("organization 1's rules after 2 saved its own: %s", b)
	}
	// Annotations: a note in 2 isn't in 1, and 1's admin can't delete it.
	code, b := do("POST", "/api/annotations", "bob", `{"text":"deploy"}`)
	var a struct{ ID int64 }
	json.Unmarshal([]byte(b), &a)
	if code != 200 || a.ID == 0 {
		t.Fatalf("bob's annotation: %d %s", code, b)
	}
	now := time.Now().UnixMilli()
	q := fmt.Sprintf("/api/annotations?from=%d&to=%d", now-60_000, now+60_000)
	if _, b := do("GET", q, "alice", ""); strings.Contains(b, "deploy") {
		t.Errorf("organization 2's annotation in 1: %s", b)
	}
	if _, b := do("GET", q, "carol", "", "Cookie", "2"); !strings.Contains(b, "deploy") {
		t.Errorf("organization 2's annotation for carol in 2: %s", b)
	}
	if code, _ := do("DELETE", fmt.Sprint("/api/annotations/", a.ID), "dave", ""); code != 404 {
		t.Errorf("organization 1's admin deletes 2's annotation: %d", code)
	}
	// Sharing a dashboard lists its organization's members and groups only.
	if _, b := do("GET", "/api/dashboards/two/share", "bob", ""); !strings.Contains(b, `"carol"`) || strings.Contains(b, "alice") || strings.Contains(b, "g1") {
		t.Errorf("share list of organization 2's dashboard: %s", b)
	}
	if code, _ := do("PUT", "/api/dashboards/two/share", "bob", `{"users":{"alice":"view"}}`); code != 400 {
		t.Errorf("sharing with a user of another organization: %d", code)
	}
	if code, _ := do("PUT", "/api/dashboards/two/share", "bob", `{"users":{"carol":"edit"}}`); code != 204 {
		t.Errorf("sharing with carol in 2: %d", code)
	}
	if _, b := do("GET", "/api/dashboards/one", "carol", ""); strings.Contains(b, `"edit":true`) {
		t.Errorf("carol's access in 2 reached 1: %s", b)
	}
}

func TestEffectiveUser(t *testing.T) {
	t.Parallel()
	s, _ := orgsRig(t)
	who := func(session, org string) *User {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: session})
		if org != "" {
			r.AddCookie(&http.Cookie{Name: "org", Value: org})
		}
		_, u := s.who(r)
		return u
	}
	if u := who("carol", ""); u == nil || u.inOrg() != 1 || u.Edit || !slices.Equal(u.Modules, []string{"system"}) {
		t.Errorf("carol in 1: %+v", u)
	}
	if u := who("carol", "2"); u == nil || u.inOrg() != 2 || !u.Edit || !slices.Equal(u.Modules, []string{"*"}) || u.Admin {
		t.Errorf("carol in 2: %+v", u)
	}
	if u := who("bob", ""); u == nil || u.inOrg() != 2 || !u.Admin || u.isServerAdmin() {
		t.Errorf("bob, who's only in 2, acts there as its admin: %+v", u)
	}
	if u := who("alice", "2"); u == nil || u.inOrg() != 1 {
		t.Errorf("alice's cookie for an organization she isn't in falls back to hers: %+v", u)
	}
	if u := who("dave", ""); u == nil || !u.Admin || u.isServerAdmin() {
		t.Errorf("dave administers organization 1, not the server: %+v", u)
	}
	if u := who("admin", "2"); u == nil || u.inOrg() != 2 || !u.Admin || !u.isServerAdmin() {
		t.Errorf("a server admin in 2: %+v", u)
	}
	// Off, who is the stored user, as before organizations.
	s.st.update(func(st *State) error {
		st.OrgsOn = false
		return nil
	})
	var stored *User
	s.st.view(func(st *State) { stored = st.Users["alice"] })
	if u := who("alice", "2"); u != stored {
		t.Errorf("with organizations off, alice is %+v", u)
	}
	if u := who("dave", ""); u == nil || u.Admin {
		t.Errorf("with organizations off, an organization admin is a user: %+v", u)
	}
}

// TestServerAdminOnly: an organization's admin (dave) can't use what's the whole server's, but can use what's the
// organization's; a server admin can use both.
func TestServerAdminOnly(t *testing.T) {
	t.Parallel()
	_, do := orgsRig(t)
	server := []struct{ method, path, body string }{
		{"PUT", "/api/users/zed", `{"password":"12345678"}`},
		{"DELETE", "/api/users/alice", ""},
		{"GET", "/api/logins", ""},
		{"DELETE", "/api/logins/x", ""},
		{"GET", "/api/login-settings", ""},
		{"PUT", "/api/login-settings", `{}`},
		{"GET", "/api/rules", ""},
		{"PUT", "/api/rules", `{}`},
		{"GET", "/api/rules/profiles", ""},
		{"GET", "/api/backups", ""},
		{"PUT", "/api/backups/settings", `{}`},
		{"POST", "/api/backups", ""},
		{"POST", "/api/backups/x/restore", ""},
		{"GET", "/api/history/settings", ""},
		{"PUT", "/api/history/settings", `{}`},
		{"GET", "/api/audit/settings", ""},
		{"PUT", "/api/audit/settings", `{}`},
		{"GET", "/api/logs/objectstore", ""},
		{"PUT", "/api/logs/objectstore", `{}`},
		{"POST", "/api/logs/objectstore/test", `{}`},
		{"GET", "/api/orgs", ""},
		{"POST", "/api/orgs", `{"name":"x"}`},
		{"PUT", "/api/orgs/settings", `{"on":false}`},
		{"PUT", "/api/orgs/2", `{"name":"x"}`},
		{"DELETE", "/api/orgs/2", ""},
		{"GET", "/api/users/alice/limits", ""},
		{"PUT", "/api/users/alice/limits", `{}`},
	}
	for _, c := range server {
		for _, who := range []string{"dave", "bob", "alice"} {
			if code, b := do(c.method, c.path, who, c.body); code != 403 {
				t.Errorf("%s %s as %s: %d %s, want 403", c.method, c.path, who, code, b)
			}
		}
	}
	for _, path := range []string{"/api/logins", "/api/login-settings", "/api/rules", "/api/rules/profiles", "/api/backups",
		"/api/history/settings", "/api/audit/settings", "/api/logs/objectstore", "/api/orgs", "/api/users/alice/limits"} {
		if code, b := do("GET", path, "admin", ""); code != 200 {
			t.Errorf("GET %s as the server's admin: %d %s", path, code, b)
		}
	}
	org := []string{"/api/users", "/api/permissions", "/api/modules", "/api/instances", "/api/agents", "/api/availability",
		"/api/audit", "/api/tokens", "/api/recording", "/api/groups", "/api/org", "/api/org/members"}
	for _, path := range org {
		for _, who := range []string{"dave", "bob", "admin"} {
			if code, b := do("GET", path, who, ""); code != 200 {
				t.Errorf("GET %s as %s: %d %s", path, who, code, b)
			}
		}
		if code, _ := do("GET", path, "alice", ""); code != 403 {
			t.Errorf("GET %s as a plain user: %d", path, code)
		}
	}
	// An organization's admin sees its members only, as they are there, and not the server's admins who aren't members.
	if _, b := do("GET", "/api/users", "bob", ""); !slices.Equal(names(t, b, ""), []string{"bob", "carol"}) {
		t.Errorf("users for organization 2's admin: %s", b)
	}
}

func TestOrgSelection(t *testing.T) {
	_, do := orgsRig(t)
	org := func(body string) any {
		var me map[string]any
		json.Unmarshal([]byte(body), &me)
		return me["org"]
	}
	for _, c := range []struct {
		auth string
		hdr  []string
		code int
		want any
	}{
		{"carol", nil, 200, 1.0},
		{"carol", []string{"Cookie", "2"}, 200, 2.0},
		{"carol", []string{"X-Unidash-Org", "2"}, 200, 2.0},
		{"carol", []string{"X-Scope-OrgID", "Customers"}, 200, 2.0},
		{"carol", []string{"X-Scope-OrgID", "2"}, 200, 2.0},
		{"alice", []string{"X-Unidash-Org", "2"}, 403, nil},
		{"alice", []string{"X-Scope-OrgID", "nope"}, 403, nil},
		{"alice", []string{"Cookie", "2"}, 200, 1.0},
		{"udt_bob", nil, 200, 2.0},
		{"udt_bob", []string{"X-Unidash-Org", "1"}, 403, nil},
		{"udt_carol2", []string{"X-Scope-OrgID", "Customers"}, 200, 2.0},
	} {
		code, b := do("GET", "/api/me", c.auth, "", c.hdr...)
		if code != c.code || code == 200 && org(b) != c.want {
			t.Errorf("%s %v: %d %s", c.auth, c.hdr, code, b)
		}
	}
	if _, b := do("GET", "/api/dashboards", "udt_bob", ""); !slices.Equal(names(t, b, ""), []string{"two"}) {
		t.Errorf("bob's token sees organization 2's dashboards: %s", b)
	}
	if code, b := do("GET", "/loki/api/v1/labels", "udt_alice", "", "X-Scope-OrgID", "Customers"); code != 403 {
		t.Errorf("Grafana's tenant header for another organization: %d %s", code, b)
	}
	// The switcher: a cookie, and the last organization switched to on a device without it.
	if code, b := do("POST", "/api/me/org", "carol", `{"org":2}`); code != 204 {
		t.Fatalf("carol switches to 2: %d %s", code, b)
	}
	if _, b := do("GET", "/api/me", "carol", ""); org(b) != 2.0 || !strings.Contains(b, `"orgName":"Customers"`) {
		t.Errorf("carol, last in 2: %s", b)
	}
	if code, _ := do("POST", "/api/me/org", "alice", `{"org":2}`); code != 400 {
		t.Errorf("alice switches to an organization she isn't in: %d", code)
	}
	if _, b := do("GET", "/api/me", "alice", ""); !strings.Contains(b, `"orgs":[{"id":1,"name":"Main"}]`) {
		t.Errorf("alice's organizations: %s", b)
	}
}

// sse reads a server-sent event stream for a while.
func sse(t *testing.T, url, session string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: session})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestOrgLogsAndFeeds(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	now := time.Now().Unix()
	for _, a := range []string{"pc1", "pc2"} {
		f := s.hub.ensure(a+"/logs", "logs", false)
		f.setKeep(10)
		s.hub.publish(f, journal(now, "6", "app.service", "from "+a))
	}
	for _, c := range []struct{ token, line string }{{"udt_alice", "pushed in 1"}, {"udt_bob", "pushed in 2"}} {
		body := fmt.Sprintf(`{"streams":[{"stream":{"job":"x"},"values":[["%d","%s"]]}]}`, time.Now().UnixNano(), c.line)
		if code, b := do("POST", "/loki/api/v1/push", c.token, body, "Content-Type", "application/json"); code != 204 {
			t.Fatalf("push with %s: %d %s", c.token, code, b)
		}
	}
	s.hub.logs.Load().sync()
	q := func(who, query string, hdr ...string) string {
		_, b := do("GET", fmt.Sprintf("/api/query?q=%s&from=%d&to=%d", url.QueryEscape(query), now-60, now+60), who, "", hdr...)
		return b
	}
	for _, c := range []struct {
		who, query, has, hasnt string
		hdr                    []string
	}{
		{"alice", `{module="logs"}`, "from pc1", "from pc2", nil},
		{"bob", `{module="logs"}`, "from pc2", "from pc1", nil},
		{"alice", `{feed="server/push"}`, "pushed in 1", "pushed in 2", nil},
		{"bob", `{feed="server/push"}`, "pushed in 2", "pushed in 1", nil},
		{"carol", `{feed="server/push"}`, "pushed in 2", "pushed in 1", []string{"Cookie", "2"}},
		{"admin", `{feed="server/push"}`, "pushed in 1", "pushed in 2", nil},
	} {
		if b := q(c.who, c.query, c.hdr...); !strings.Contains(b, c.has) || strings.Contains(b, c.hasnt) {
			t.Errorf("%s: %s %v: %s", c.who, c.query, c.hdr, b)
		}
	}
	if _, b := do("GET", "/api/query/labels/agent/values", "bob", ""); !strings.Contains(b, "pc2") || strings.Contains(b, "pc1") {
		t.Errorf("label values for 2: %s", b)
	}
	if _, b := do("GET", "/loki/api/v1/label/agent/values", "udt_carol2", "", "X-Scope-OrgID", "Customers"); !strings.Contains(b, "pc2") || strings.Contains(b, "pc1") {
		t.Errorf("Loki's label values for Grafana in 2: %s", b)
	}
	// Live: a dashboard's "*/logs" widget gets its organization's feeds; each organization its own pushed feed.
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	if b := sse(t, srv.URL+"/api/dashboards/two/events", "bob"); !strings.Contains(b, "from pc2") || strings.Contains(b, "from pc1") {
		t.Errorf("organization 2's live feeds: %s", b)
	}
	if b := sse(t, srv.URL+"/api/dashboards/one/events", "alice"); !strings.Contains(b, "from pc1") || strings.Contains(b, "from pc2") {
		t.Errorf("organization 1's live feeds: %s", b)
	}
	if _, b := do("GET", "/api/feeds/server/push", "bob", ""); !strings.Contains(b, "pushed in 2") || strings.Contains(b, "pushed in 1") {
		t.Errorf("organization 2's pushed feed: %s", b)
	}
	if _, b := do("GET", "/api/feeds", "bob", ""); strings.Contains(b, "pc1") || !strings.Contains(b, "pc2") {
		t.Errorf("feeds listed for 2: %s", b)
	}
}

// TestOrgLogDeletes: an organization's admins delete its log lines only, its pushed ones too; the server's admins
// delete everywhere; the audit says whose.
func TestOrgLogDeletes(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	now := time.Now().Unix()
	for _, a := range []string{"pc1", "pc2"} {
		f := s.hub.ensure(a+"/logs", "logs", false)
		f.setKeep(10)
		s.hub.publish(f, journal(now, "6", "app.service", "one from "+a))
		s.hub.publish(f, journal(now, "6", "app.service", "two from "+a))
	}
	for _, c := range []struct{ token, line string }{{"udt_alice", "one pushed in 1"}, {"udt_bob", "one pushed in 2"}} {
		body := fmt.Sprintf(`{"streams":[{"stream":{"job":"x"},"values":[["%d","%s"]]}]}`, time.Now().UnixNano(), c.line)
		if code, b := do("POST", "/loki/api/v1/push", c.token, body, "Content-Type", "application/json"); code != 204 {
			t.Fatalf("push with %s: %d %s", c.token, code, b)
		}
	}
	s.hub.logs.Load().sync()
	del := func(who, word string) (int, string) {
		return do("POST", "/api/query/delete", who, fmt.Sprintf(`{"query":"{feed=~\".+\"} |= \"%s\"","from":%d,"to":%d}`, word, now-60, now+60))
	}
	lines := func(who string) string {
		_, b := do("GET", fmt.Sprintf("/api/query?q=%s&from=%d&to=%d", url.QueryEscape(`{feed=~".+"}`), now-60, now+60), who, "")
		return b
	}
	if code, b := del("alice", "one"); code != 403 {
		t.Errorf("a user deleting: %d %s", code, b)
	}
	if code, b := del("bob", "one"); code != 200 || b != `{"deleted":2}` {
		t.Errorf("organization 2's admin deleting: %d %s", code, b)
	}
	if b := lines("alice"); !strings.Contains(b, "one from pc1") || !strings.Contains(b, "one pushed in 1") {
		t.Errorf("organization 1's lines stay: %s", b)
	}
	if b := lines("bob"); strings.Contains(b, "one ") || !strings.Contains(b, "two from pc2") {
		t.Errorf("organization 2's lines after its delete: %s", b)
	}
	if code, b := del("dave", "one"); code != 200 || b != `{"deleted":2}` {
		t.Errorf("organization 1's admin deleting: %d %s", code, b)
	}
	if code, b := del("admin", "two"); code != 200 || b != `{"deleted":2}` {
		t.Errorf("the server's admin deleting in both: %d %s", code, b)
	}
	for who, want := range map[string]string{"bob": "Deleted log lines in organization Customers", "admin": "Deleted log lines in every organization"} {
		within(t, who+"'s audit entry", func() bool { _, b := do("GET", "/api/audit", who, ""); return strings.Contains(b, want) })
	}
}

// TestOrgPeerOrg: another instance passing on a user's request says the organization it acts in, and is believed.
func TestOrgPeerOrg(t *testing.T) {
	t.Parallel()
	s, _ := orgsRig(t)
	peer := func(as, org string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-Unidash-As", as)
		r.Header.Set("X-Unidash-Org", org)
		return r.WithContext(context.WithValue(r.Context(), peerKey{}, "b"))
	}
	if _, u := s.who(peer("carol", "2")); u == nil || u.inOrg() != 2 || !u.Edit {
		t.Errorf("carol, passed on in 2: %+v", u)
	}
	if _, u := s.who(peer("alice", "2")); u != nil {
		t.Errorf("alice, passed on in an organization she isn't in: %+v", u)
	}
	if org := s.orgOf(peer("*", "2")); org != 2 {
		t.Errorf("another instance's own request for 2: %d", org)
	}
	if org := s.orgOf(peer("*", "")); org != 0 {
		t.Errorf("another instance's own request: %d", org)
	}
}

// TestClusterForwardKeepsOrg: a request one instance passes on to another (its role) keeps its organization.
func TestClusterForwardKeepsOrg(t *testing.T) {
	fastGossip(t)
	a := newNode(t, "a", nodeOpts{roles: "query"})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}, roles: "web"})
	waitForT(t, "a and b to know each other", func() bool { return a.state("b") == "alive" && b.state("a") == "alive" })
	for _, n := range []*node{a, b} {
		n.s.st.update(func(st *State) error {
			st.OrgsOn = true
			st.Orgs = map[string]*Org{"2": {Name: "Customers"}}
			st.Users["carol"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"*": "view"},
				Orgs: map[int]*Membership{2: {Modules: []string{"*"}, Dashboards: map[string]string{"*": "view"}}}}
			st.Logins[hashToken("carol")] = &Login{User: "carol"}
			st.Dashboards["one"] = &Dashboard{Slug: "one", Name: "One"}
			st.Dashboards["two"] = &Dashboard{Slug: "two", Name: "Two", Org: 2}
			return nil
		})
	}
	for _, c := range []struct{ org, want string }{{"2", "two"}, {"1", "one"}} {
		code, body := a.get(t, "/api/dashboards", map[string]string{"Cookie": "session=carol", "X-Unidash-Org": c.org})
		if code != 200 || !slices.Equal(names(t, body, ""), []string{c.want}) {
			t.Errorf("carol in %s, through a: %d %s", c.org, code, body)
		}
	}
}

// orgsOnNode gives a cluster instance organization 2 with its agent pc2, carol, who's in both, and bob, its admin.
func orgsOnNode(n *node) {
	n.s.st.update(func(st *State) error {
		st.OrgsOn = true
		st.Orgs = map[string]*Org{"2": {Name: "Customers"}}
		st.Agents["pc2"] = &AgentInfo{Token: hashToken("pc2"), Org: 2}
		st.Users["carol"] = &User{Modules: []string{"*"}, Orgs: map[int]*Membership{2: {Modules: []string{"*"}}}}
		st.Users["bob"] = &User{NoMain: true, Orgs: map[int]*Membership{2: {Admin: true, Modules: []string{"*"}}}}
		st.Logins[hashToken("carol")] = &Login{User: "carol"}
		st.Logins[hashToken("bob")] = &Login{User: "bob"}
		return nil
	})
}

// deleteAs posts a delete of every logs line of the last hour to n, as session.
func deleteAs(t *testing.T, n *node, session string) (int, string) {
	t.Helper()
	body := fmt.Sprintf(`{"query":"{module=\"logs\"}","from":%d,"to":%d}`, time.Now().Unix()-3600, time.Now().Unix()+60)
	req, _ := http.NewRequest("POST", n.url+"/api/query/delete", strings.NewReader(body))
	req.Header.Set("Cookie", "session="+session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestClusterOrgLogs: log lines keep their organization on the ingesters they go to, in shared storage too, and
// queriers keep organizations apart.
func TestClusterOrgLogs(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, n *node) {
		t.Helper()
		for _, c := range []struct{ session, has, hasnt string }{
			{"carol; org=2", "in 2", "in 1"}, {"carol; org=1", "in 1", "in 2"}, {"sess", "in 1", "in 2"},
		} {
			got := strings.Join(lineTexts(query(t, n, c.session, `{module="logs"}`).Lines), "|")
			if !strings.Contains(got, c.has) || strings.Contains(got, c.hasnt) {
				t.Errorf("%s on %s: %s", c.session, n.s.cluster.name, got)
			}
		}
	}
	send := func(t *testing.T, n *node) {
		now := time.Now().Unix()
		sendLogs(t, n, "pc2/logs", journal(now-20, "6", "app", "in 2"))
		sendLogs(t, n, "desk/logs", journal(now-10, "6", "app", "in 1"))
	}
	t.Run("replicated", func(t *testing.T) {
		fastGossip(t)
		noStreamCache(t)
		a := logNode(t, "a", nodeOpts{})
		b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
		orgsOnNode(a)
		orgsOnNode(b)
		clusterUp(t, a, b)
		send(t, a)
		check(t, b)
		// Organization 2's admin deletes its lines on every ingester, and no others.
		if code, body := deleteAs(t, b, "bob"); code != 200 || body == `{"deleted":0}`+"\n" {
			t.Errorf("bob's delete: %d %s", code, body)
		}
		for _, n := range []*node{a, b} {
			if got := strings.Join(lineTexts(query(t, n, "carol; org=1", `{module="logs"}`).Lines), "|"); !strings.Contains(got, "in 1") {
				t.Errorf("organization 1's lines on %s: %s", n.s.cluster.name, got)
			}
			if got := query(t, n, "carol; org=2", `{module="logs"}`).Lines; len(got) != 0 {
				t.Errorf("organization 2's lines on %s: %v", n.s.cluster.name, lineTexts(got))
			}
		}
	})
	t.Run("shared", func(t *testing.T) {
		u, pg, f := sharedSetup(t)
		a := sharedLogNode(t, "a", u, f, "shared", nodeOpts{})
		b := sharedLogNode(t, "b", u, f, "shared", nodeOpts{peers: []string{a.host()}, roles: "web,query,rules,compact"})
		orgsOnNode(a)
		orgsOnNode(b)
		clusterUp(t, a, b)
		send(t, a)
		a.s.hub.logs.Load().flushDue(true)
		settle(t, a)
		check(t, b)
		// Organization 2's admin deletes its lines in the bucket, and no others.
		if code, body := deleteAs(t, b, "bob"); code != 200 {
			t.Errorf("bob's delete in shared storage: %d %s", code, body)
		}
		if n := indexCount(t, pg, "SELECT count(*) FROM _log_deletes WHERE org <> 2"); n != 0 {
			t.Errorf("bob's delete reaches %d other organizations", n)
		}
		a.stop() // b answers from shared storage alone
		waitForT(t, "a to be gone", func() bool { return b.state("a") != "alive" })
		if got := strings.Join(lineTexts(query(t, b, "carol; org=1", `{module="logs"}`).Lines), "|"); got != "in 1" {
			t.Errorf("organization 1's lines: %s", got)
		}
		if got := query(t, b, "carol; org=2", `{module="logs"}`).Lines; len(got) != 0 {
			t.Errorf("organization 2's lines: %v", lineTexts(got))
		}
	})
}

// TestPGOrgs runs the organization and limit tests with the state in PostgreSQL.
func TestPGOrgs(t *testing.T) {
	for name, test := range map[string]func(*testing.T){"isolation": TestOrgIsolation, "selection": TestOrgSelection, "counts": TestQuotaCounts,
		"history": TestHistoryOrgs} {
		t.Run(name, func(t *testing.T) {
			testPG = pgURL(t)
			defer func() { testPG = "" }()
			test(t)
		})
	}
}

// TestOrgDeletedFeedHistory: a deleted agent's or source's history doesn't become organization 1's (security review,
// cluster M4).
func TestOrgDeletedFeedHistory(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	define(t, s, "system", Manifest{Table: Columns{"cpu": "real"}})
	now := time.Now().Unix()
	for _, f := range []string{"pc2/system", "server/src2"} {
		insert(t, s, now, 60, f, "system", `{"cpu":42}`)
	}
	for f, del := range map[string]string{"pc2/system": "/api/agents/pc2", "server/src2": "/api/instances/src2"} {
		q := fmt.Sprintf("/api/history?feed=%s&from=%d&to=%d", f, now-3600, now+60)
		if code, b := do("GET", q, "bob", ""); code != 200 || !strings.Contains(b, "[42,") {
			t.Fatalf("bob reads %s: %d %s", f, code, b)
		}
		if code, b := do("DELETE", del, "bob", ""); code != 204 {
			t.Fatalf("bob deletes %s: %d %s", del, code, b)
		}
		if code, b := do("GET", q, "alice", ""); code == 200 && strings.Contains(b, "[42,") {
			t.Errorf("organization 1 reads deleted %s: %s", f, b)
		}
	}
}

// TestOrgRecreatedAgentHistory: an agent made again under a deleted one's name keeps its history in the same
// organization, but in another one sees nothing from before: not in the history API, LogQL over history, its log
// lines or the messages its feed kept (security review, cluster M4).
func TestOrgRecreatedAgentHistory(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	define(t, s, "system", Manifest{Table: Columns{"cpu": "real"}})
	now := time.Now().Unix()
	insert(t, s, now, 600, "pc1/system", "system", `{"cpu":41}`)
	insert(t, s, now, 600, "pc2/system", "system", `{"cpu":42}`)
	f := s.hub.ensure("pc2/logs", "logs", false)
	f.setKeep(10)
	s.hub.publish(f, journal(now-600, "6", "app.service", "secret of 2"))
	s.hub.logs.Load().sync()
	for who, agent := range map[string]string{"dave": "pc1", "bob": "pc2"} {
		if code, b := do("DELETE", "/api/agents/"+agent, who, ""); code != 204 {
			t.Fatalf("%s deletes %s: %d %s", who, agent, code, b)
		}
		if code, b := do("POST", "/api/agents", "dave", `{"name":"`+agent+`"}`); code != 200 { // both again in organization 1
			t.Fatalf("dave makes %s again: %d %s", agent, code, b)
		}
	}
	insert(t, s, now+2, 0, "pc2/system", "system", `{"cpu":7}`) // the new pc2's own
	hist := func(feed string) string {
		_, b := do("GET", fmt.Sprintf("/api/history?feed=%s&from=%d&to=%d&points=10", feed, now-3600, now+60), "alice", "")
		return b
	}
	if b := hist("pc1/system"); !strings.Contains(b, "[41,") {
		t.Errorf("pc1, made again in its organization, lost its history: %s", b)
	}
	if b := hist("pc2/system"); strings.Contains(b, "[42,") || !strings.Contains(b, "[7,7,7,1]") {
		t.Errorf("pc2, made again in another organization: %s", b)
	}
	q := func(query string) string {
		_, b := do("GET", fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&step=3600", url.QueryEscape(query), now-3600, now+60), "alice", "")
		return b
	}
	if b := q(`max_over_time({feed="pc2/system"} | unwrap cpu [1h])`); strings.Contains(b, `"v":42`) {
		t.Errorf("LogQL over pc2's history: %s", b)
	}
	if b := q(`max_over_time({feed="pc1/system"} | unwrap cpu [1h])`); !strings.Contains(b, `"v":41`) {
		t.Errorf("LogQL over pc1's history: %s", b)
	}
	if b := q(`{feed="pc2/logs"}`); strings.Contains(b, "secret of 2") {
		t.Errorf("organization 2's log lines of pc2: %s", b)
	}
	if code, b := do("GET", "/api/feeds/pc2/logs", "alice", ""); code != 200 || strings.Contains(b, "secret of 2") {
		t.Errorf("the messages pc2's feed kept: %d %s", code, b)
	}

	// A server source the same way.
	insert(t, s, now, 600, "server/src2", "system", `{"cpu":43}`)
	s.st.update(func(st *State) error {
		st.OrgModules = []string{"logs"}
		return nil
	})
	if code, b := do("DELETE", "/api/instances/src2", "bob", ""); code != 204 {
		t.Fatalf("bob deletes src2: %d %s", code, b)
	}
	if code, b := do("PUT", "/api/instances/src2", "dave", `{"module":"logs","settings":{}}`); code != 204 {
		t.Fatalf("dave makes src2 again: %d %s", code, b)
	}
	if b := hist("server/src2"); strings.Contains(b, "[43,") {
		t.Errorf("src2, made again in another organization: %s", b)
	}
}
