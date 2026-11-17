package unidash

// Regression tests for the security review of authentication and authorization (auth C1, H1, H2, M1, M3, M4,
// L1–L7) and the same issues seen from the web UI and outbound requests.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestOrgAdminNotServerAdmin: an organization's admin can't tie a token, a source's Runs as or a report to a server
// admin, nor see server admins who aren't members; a credential made in an organization the server admin isn't in
// acts as that organization's admin only (auth C1, L5).
func TestOrgAdminNotServerAdmin(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	if _, b := do("GET", "/api/org/members", "bob", "", "X-Unidash-Org", "2"); strings.Contains(b, `"name":"admin"`) {
		t.Errorf("organization 2's members name the server admin: %s", b)
	}
	if _, b := do("GET", "/api/users", "bob", "", "X-Unidash-Org", "2"); strings.Contains(b, `"name":"admin"`) {
		t.Errorf("organization 2's users name the server admin: %s", b)
	}
	for who, org := range map[string]string{"bob": "2", "dave": "1"} { // organization 2's admin, and 1's (not the server's)
		if code, b := do("POST", "/api/tokens", who, `{"name":"x","user":"admin","scope":"full"}`, "X-Unidash-Org", org); code != 400 {
			t.Errorf("%s makes a token for the server admin: %d %s", who, code, b)
		}
		if code, b := do("PUT", "/api/instances/evil"+org, who, `{"module":"logs","settings":{},"runAs":"admin"}`, "X-Unidash-Org", org); code != 400 {
			t.Errorf("%s makes a source run as the server admin: %d %s", who, code, b)
		}
	}
	if code, b := do("POST", "/api/tokens", "bob", `{"name":"x","user":"carol","scope":"read"}`, "X-Unidash-Org", "2"); code != 200 {
		t.Errorf("bob makes a token for a member: %d %s", code, b)
	}

	// A server admin still makes server admins' tokens, and they act as the server admin.
	code, b := do("POST", "/api/tokens", "admin", `{"name":"x","user":"admin","scope":"full"}`)
	var tok struct{ Token string }
	json.Unmarshal([]byte(b), &tok)
	if code != 200 {
		t.Fatalf("the server admin's own token: %d %s", code, b)
	}
	if code, _ := do("GET", "/api/logins", tok.Token, ""); code != 200 {
		t.Errorf("the server admin's token isn't one: %d", code)
	}
	// One made in organization 2 (before this check) acts there as its admin, not as the server's.
	s.st.update(func(st *State) error {
		st.Tokens[hashToken("udt_old")] = &APIToken{ID: "t9", Name: "old", User: "admin", Scope: "full", Org: 2}
		st.Reports = map[string]*Report{"r": {ID: "r", Name: "R", Dashboard: "two", Formats: []string{"pdf"}, Owner: "bob", Org: 2}}
		return nil
	})
	if code, _ := do("GET", "/api/logins", "udt_old", ""); code != 403 {
		t.Errorf("a token made in organization 2 for the server admin reads the server's logins: %d", code)
	}
	if code, b := do("GET", "/api/instances", "udt_old", ""); code != 200 || !strings.Contains(b, "src2") {
		t.Errorf("it's organization 2's admin there: %d %s", code, b)
	}

	// Reports are handed only to members, never by an organization's admin to a server admin.
	if code, b := do("PUT", "/api/reports/r", "bob", `{"name":"R","dashboard":"two","formats":["pdf"],"owner":"admin"}`, "X-Unidash-Org", "2"); code != 400 {
		t.Errorf("bob hands his report to the server admin: %d %s", code, b)
	}
	s.st.view(func(st *State) {
		if st.Reports["r"].Owner != "bob" {
			t.Errorf("owner: %s", st.Reports["r"].Owner)
		}
	})
}

// TestOrgSourceModules: organizations' server sources run only modules a server admin allowed for them; their admins
// (and organization 1's, who aren't the server's) set up only those (auth H2, outbound H2).
func TestOrgSourceModules(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	s.st.update(func(st *State) error {
		st.OrgModules = nil
		st.Instances["prov2"] = &Instance{Module: "logs", Org: 2, Settings: map[string]string{}, Prov: Prov{Provisioned: "sources/x.json"}}
		return nil
	})
	body := `{"module":"logs","settings":{}}`
	if code, b := do("PUT", "/api/instances/x2", "bob", body, "X-Unidash-Org", "2"); code != 400 || !strings.Contains(b, "isn't allowed") {
		t.Errorf("organization 2's admin sets up a logs source: %d %s", code, b)
	}
	if code, b := do("PUT", "/api/instances/src1", "dave", body); code != 400 {
		t.Errorf("organization 1's admin changes a server source: %d %s", code, b)
	}
	if code, b := do("PUT", "/api/instances/src1", "admin", body); code != 204 {
		t.Errorf("the server admin, in organization 1: %d %s", code, b)
	}
	if code, b := do("PUT", "/api/instances/x2", "admin", body, "Cookie", "2"); code != 400 {
		t.Errorf("a server admin puts it in organization 2 anyway: %d %s", code, b)
	}
	if _, err := s.act(context.Background(), "server/src2", "show", nil); err == nil || !strings.Contains(err.Error(), "isn't allowed") {
		t.Errorf("organization 2's source still runs actions: %v", err)
	}
	s.st.view(func(st *State) {
		if sourceOff(st, st.Instances["src2"]) == "" || sourceOff(st, st.Instances["src1"]) != "" || sourceOff(st, st.Instances["prov2"]) != "" {
			t.Error("organization 2's source should stop; organization 1's and a provisioning file's locked one run")
		}
	})
	if _, b := do("GET", "/api/modules", "bob", "", "X-Unidash-Org", "2"); !strings.Contains(b, "isn't allowed") {
		t.Errorf("the module list doesn't say why: %s", b)
	}

	// A server admin allows it.
	if code, _ := do("PUT", "/api/orgs/modules", "bob", `{"modules":["logs"]}`, "X-Unidash-Org", "2"); code != 403 {
		t.Errorf("an organization's admin allows modules: %d", code)
	}
	if code, b := do("PUT", "/api/orgs/modules", "admin", `{"modules":["logs","../x"]}`); code != 400 {
		t.Errorf("a bad name: %d %s", code, b)
	}
	if code, b := do("PUT", "/api/orgs/modules", "admin", `{"modules":["logs"]}`); code != 204 {
		t.Fatalf("allow logs: %d %s", code, b)
	}
	if _, b := do("GET", "/api/orgs", "admin", ""); !strings.Contains(b, `"modules":["logs"]`) {
		t.Errorf("not listed: %s", b)
	}
	if code, b := do("PUT", "/api/instances/x2", "bob", body, "X-Unidash-Org", "2"); code != 204 {
		t.Errorf("once allowed: %d %s", code, b)
	}
	s.st.view(func(st *State) {
		if sourceOff(st, st.Instances["src2"]) != "" {
			t.Error("still off once allowed")
		}
	})
}

func sessionCall(t *testing.T, base, method, path, session, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "session", Value: session})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

// TestVisitorButtons: visitors of a public dashboard see and press only what whoever saved it last may, only its
// visible buttons, without arguments of their own, and don't learn account names; editors can't add a feed they
// may not see (auth H1, M1; web H1, L5; outbound H1).
func TestVisitorButtons(t *testing.T) {
	g := newRig(t, func(s *State) {
		s.Instances["p"] = &Instance{Module: "probe"}
		s.Users["eve"] = &User{Edit: true, Modules: []string{}, Actions: []string{}, Dashboards: map[string]string{}}
		s.Users["kid"] = &User{Modules: []string{"probe"}, Actions: []string{}, Dashboards: map[string]string{}}
		s.Logins[hashToken("eve-sess")] = &Login{User: "eve"}
		for slug, by := range map[string]string{"adm": "admin", "kid": "kid", "eve": "eve", "gone": "nobody"} {
			s.Dashboards[slug] = &Dashboard{Slug: slug, Name: slug, Public: true, OpenControls: true, SavedBy: by, Owner: "eve",
				Theme: map[string]string{}, Widgets: []*Widget{{ID: "a", Feed: "server/p", W: 4, H: 2}}}
		}
	})
	g.wait("server/p", "ran", func(f feedState) bool { return f.last() != "" })
	press := func(slug, action, body string) (int, string) {
		return g.call("POST", "/api/dashboards/"+slug+"/widgets/a/actions/"+action, "", body)
	}
	if code, b := press("adm", "show", `{"args":{"mac":"ATTACKER"}}`); code != 200 || strings.Contains(b, "ATTACKER") || !strings.Contains(b, "show") {
		t.Errorf("a visitor presses an admin's button with their own arguments: %d %s", code, b)
	}
	if code, b := press("adm", "data", `{"args":{"mac":"x"}}`); code != 401 {
		t.Errorf("a visitor runs a hidden action: %d %s", code, b)
	}
	for _, slug := range []string{"kid", "eve", "gone"} {
		if code, b := press(slug, "show", ""); code != 401 {
			t.Errorf("%s: a visitor presses what its last saver may not: %d %s", slug, code, b)
		}
	}
	if _, b := g.call("GET", "/api/dashboards/kid", "", ""); !strings.Contains(b, `"server/p"`) || strings.Contains(b, `"show"`) {
		t.Errorf("kid may see the probe but press nothing: %s", b)
	}
	if _, b := g.call("GET", "/api/dashboards/eve", "", ""); strings.Contains(b, `"server/p"`) {
		t.Errorf("eve may not see the probe, so neither may her visitors: %s", b)
	}
	if _, b := g.call("GET", "/api/dashboards/adm", "", ""); strings.Contains(b, "savedBy") || strings.Contains(b, `"owner"`) || !strings.Contains(b, `"show"`) {
		t.Errorf("a visitor's view: %s", b)
	}

	// An editor can't put a feed they may not see on a dashboard, saving or importing it.
	if code, b := sessionCall(t, g.url, "POST", "/api/dashboards", "eve-sess", `{"name":"Mine"}`); code != 200 {
		t.Fatalf("eve makes a dashboard: %d %s", code, b)
	}
	w := `"widgets":[{"id":"a","feed":"server/p","w":4,"h":2}]`
	if code, b := sessionCall(t, g.url, "PUT", "/api/dashboards/mine", "eve-sess", `{"name":"Mine","public":true,"openControls":true,`+w+`}`); code != 400 {
		t.Errorf("eve adds the probe: %d %s", code, b)
	}
	if code, b := sessionCall(t, g.url, "PUT", "/api/dashboards/mine", "eve-sess", `{"name":"Mine","public":true,"openControls":true,"widgets":[]}`); code != 204 {
		t.Errorf("eve's own dashboard, public: %d %s", code, b)
	}
	if code, b := sessionCall(t, g.url, "POST", "/api/dashboards/import", "eve-sess", `{"unidash":"dashboard","version":1,"name":"Imp",`+w+`}`); code != 400 {
		t.Errorf("eve imports the probe: %d %s", code, b)
	}
}

// TestAuditRefreshName: only the refresh routes skip the audit, not anything named refresh (auth M3).
func TestAuditRefreshName(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	do("PUT", "/api/users/refresh", "admin", `{"admin":true,"password":"longenough1"}`)
	do("POST", "/api/feeds/server/src1/refresh", "admin", "")
	var saved bool
	for start := time.Now(); !saved && time.Since(start) < 3*time.Second; time.Sleep(20 * time.Millisecond) {
		for _, e := range s.auditEntries(50, "1") {
			saved = saved || e.What == "Saved user refresh"
			if strings.HasSuffix(e.What, "/refresh") {
				t.Fatalf("a refresh was audited: %+v", e)
			}
		}
	}
	if !saved {
		t.Error("the user called refresh wasn't audited")
	}
}

// TestLoginThrottle: wrong passwords slow down their user name and their address, not everyone (auth M4).
func TestLoginThrottle(t *testing.T) {
	t.Parallel()
	var th loginThrottle
	now := time.Now()
	for i := range loginFree {
		if w := th.try(now, loginKeys("a", "1")); w != 0 {
			t.Fatalf("try %d waits %v", i, w)
		}
	}
	if th.try(now, loginKeys("a", "2")) == 0 {
		t.Error("a guessed name isn't slowed from another address")
	}
	if th.try(now, loginKeys("b", "1")) == 0 {
		t.Error("a guessing address isn't slowed for another name")
	}
	if w := th.try(now, loginKeys("b", "2")); w != 0 {
		t.Errorf("others wait %v", w)
	}
	if w := th.try(now.Add(1100*time.Millisecond), loginKeys("a", "3")); w != 0 {
		t.Errorf("after a second: %v", w)
	}
	if w := th.try(now.Add(1200*time.Millisecond), loginKeys("a", "4")); w < time.Second {
		t.Errorf("the next waits longer: %v", w)
	}
	// Guessed from many addresses, a name waits at most 30 seconds, so its owner isn't kept out for long; from one
	// address (that name there, or that address) up to 15 minutes.
	th.fails["user z"] = loginFails{1000, now}
	th.fails[loginKeys("z", "9")[0].key] = loginFails{1000, now}
	if w := th.try(now, loginKeys("z", "8")); w > 30*time.Second || w < 29*time.Second {
		t.Errorf("a name guessed from everywhere waits %v, not 30 s", w)
	}
	if w := th.try(now, loginKeys("z", "9")); w < 14*time.Minute || w > 15*time.Minute {
		t.Errorf("a name guessed from one address waits %v, not 15 minutes", w)
	}
	if w := th.try(now.Add(31*time.Second), loginKeys("z", "8")); w != 0 {
		t.Errorf("the owner from their own address after 30 s: %v", w)
	}
	if w := th.try(now.Add(2*time.Hour), loginKeys("z", "9")); w != 0 {
		t.Errorf("not forgotten after an hour: %v", w)
	}
	var fresh loginThrottle
	for range loginFree {
		fresh.try(now, loginKeys("c", "1"))
	}
	fresh.right(loginKeys("c", "1"))
	if w := fresh.try(now, loginKeys("c", "1")); w != 0 {
		t.Errorf("a right password doesn't start over: %v", w)
	}
	rec := httptest.NewRecorder()
	if tooMany(rec, 15*time.Minute-time.Millisecond); !strings.Contains(rec.Body.String(), "try again in 15 minutes\n") {
		t.Errorf("the wait isn't in words: %q", rec.Body)
	}

	// Over HTTP: a guess in progress holds up nobody else, and a guessed name waits from any address.
	s, do := orgsRig(t)
	done := make(chan int)
	go func() {
		code, _ := do("POST", "/api/login", "", `{"user":"admin","password":"wrong-guess"}`)
		done <- code
	}()
	if code, b := do("POST", "/api/login", "", `{"user":"alice","password":"whatever"}`); code == http.StatusTooManyRequests {
		t.Errorf("one login held up another: %s", b)
	}
	<-done
	s.st.update(func(st *State) error { st.Login.Proxy.Trusted = []string{"127.0.0.1"}; return nil })
	for i := range loginFree {
		do("POST", "/api/login", "", `{"user":"admin","password":"wrong"}`, "X-Forwarded-For", fmt.Sprintf("10.0.0.%d", i))
	}
	if code, _ := do("POST", "/api/login", "", `{"user":"admin","password":"wrong"}`, "X-Forwarded-For", "10.0.0.99"); code != http.StatusTooManyRequests {
		t.Errorf("a guessed name isn't slowed: %d", code)
	}
	if code, _ := do("POST", "/api/login", "", `{"user":"alice","password":"wrong"}`, "X-Forwarded-For", "10.0.0.98"); code == http.StatusTooManyRequests {
		t.Error("another name from another address is slowed")
	}
}

// TestLocalPathControl: ?next= after single sign-on stays on this server, tabs and backslashes too (auth L1).
func TestLocalPathControl(t *testing.T) {
	for p, want := range map[string]string{"/d/home": "/d/home", "/\t/evil.example": "/", "/\\evil.example": "/", "/x/\\y": "/",
		"/a\nb": "/", "//evil.example": "/", "https://evil.example": "/", "/\x7f/evil.example": "/"} {
		if got := localPath(p); got != want {
			t.Errorf("%q: %q, want %q", p, got, want)
		}
	}
}

// TestDeletedUserLeavesNothing: a deleted user's tokens, reports, own dashboards and conversations go, so a new user
// of that name gets none of them (auth L2).
func TestDeletedUserLeavesNothing(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	s.st.update(func(st *State) error {
		st.Dashboards["mine"] = &Dashboard{Slug: "mine", Name: "Mine", Owner: "alice", Widgets: []*Widget{}}
		st.Reports = map[string]*Report{"r": {ID: "r", Name: "R", Dashboard: "one", Formats: []string{"pdf"}, Owner: "alice"}}
		st.Instances["src1"] = &Instance{Module: "logs", Settings: map[string]string{}, RunAs: "alice"}
		st.Playlists["p1"].Owner = "alice"
		return nil
	})
	db, err := s.assistantDB()
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(`INSERT INTO _assistant (id, "user", org, setup, title, t, busy, msgs) VALUES ('c1', 'alice', 1, '', 'x', 1, 0, '[]')`)
	if code, b := do("DELETE", "/api/users/alice", "admin", ""); code != 204 {
		t.Fatalf("delete alice: %d %s", code, b)
	}
	s.st.view(func(st *State) {
		if st.Tokens[hashToken("udt_alice")] != nil || st.Dashboards["mine"] != nil || st.Dashboards["one"] == nil || st.Playlists["p1"].Owner != "" {
			t.Error("alice's token, dashboard or playlist is left hers, or a shared dashboard went")
		}
		// What ran as her runs as nobody: stopped, until an admin picks someone.
		if st.Reports["r"].Owner != "deleted:alice" || st.Instances["src1"].RunAs != "deleted:alice" || !strings.Contains(sourceOff(st, st.Instances["src1"]), "deleted user") {
			t.Errorf("report owner %q, source runs as %q", st.Reports["r"].Owner, st.Instances["src1"].RunAs)
		}
	})
	var rp Report
	s.st.view(func(st *State) { rp = *st.Reports["r"] })
	if err := s.checkMaker(&rp); err == nil || !strings.Contains(err.Error(), "deleted user") {
		t.Errorf("the report still runs: %v", err)
	}
	if _, err := s.act(context.Background(), "server/src1", "x", nil); err == nil || !strings.Contains(err.Error(), "deleted user") {
		t.Errorf("the source's buttons still work: %v", err)
	}
	if code, b := do("PUT", "/api/instances/src1", "admin", `{"module":"logs","settings":{},"runAs":"deleted:alice"}`); code != 204 {
		t.Errorf("its settings can still be saved, stopped: %d %s", code, b)
	}
	if _, b := do("GET", "/api/me", "admin", ""); strings.Contains(b, `"cluster"`) { // no /api/cluster/status to ask for
		t.Errorf("a single instance says it's a cluster: %s", b)
	}
	if _, b := do("GET", "/api/instances", "admin", ""); !strings.Contains(b, `"off":"it runs as a deleted user (alice)`) {
		t.Errorf("Server sources doesn't say why it's stopped: %s", b)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM _assistant WHERE "user" = 'alice'`).Scan(&n)
	if n != 0 {
		t.Errorf("%d conversations left", n)
	}
	do("PUT", "/api/users/alice", "admin", `{"password":"longenough1","modules":["*"]}`)
	if _, b := do("GET", "/api/me", "udt_alice", ""); !strings.Contains(b, `"user":""`) {
		t.Errorf("the old token works for the new alice: %s", b)
	}
	if _, b := do("GET", "/api/me", "", "", "Authorization", "Bearer "+s.sourceKey("src1")); !strings.Contains(b, `"user":""`) {
		t.Errorf("the source's key acts as the new alice: %s", b)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+s.sourceKey("src1"))
	if internal, _ := s.bearer(req); internal {
		t.Error("a source that ran as a deleted user has full access")
	}
}

// TestOIDCIdentity: an email counts only when the provider says it's verified (a string too), and an account is
// tied to the identity it first logged in with (auth L3).
func TestOIDCIdentity(t *testing.T) {
	f := newFakeIdP(t)
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Login.OIDC = OIDCSettings{Enabled: true, Issuer: f.URL + "/", ClientID: "unidash", ClientSecret: "s3cret"}
		st.Login.CreateUsers = true
	})
	for v, ok := range map[any]bool{"false": false, nil: false, "true": true, true: true} {
		f.tweak = func(h, c map[string]any) {
			delete(c, "preferred_username")
			c["email"] = "eve@x.org"
			if v != nil {
				c["email_verified"] = v
			}
		}
		if rec := f.login(t, s, nil); (rec.Code == 302) != ok {
			t.Errorf("email_verified %v: %d %s", v, rec.Code, rec.Body)
		}
	}
	f.tweak = nil
	if rec := f.login(t, s, nil); rec.Code != 302 {
		t.Fatalf("alice: %d %s", rec.Code, rec.Body)
	}
	f.tweak = func(h, c map[string]any) { c["sub"] = "2" }
	if rec := f.login(t, s, nil); rec.Code != 401 || !strings.Contains(rec.Body.String(), "another identity") {
		t.Errorf("another identity with alice's name: %d %s", rec.Code, rec.Body)
	}
}

// TestLoginOffHost: while login is off, only requests naming this server as its own network does are the admin, so a
// page elsewhere can't rebind a name of its own to it (auth L4); API answers aren't cached (web L4).
func TestLoginOffHost(t *testing.T) {
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Login.Disabled, st.Login.PublicURL = true, "https://dash.example.com"
	})
	h := s.handler()
	for host, admin := range map[string]bool{"192.168.1.5:8080": true, "[::1]:8080": true, "localhost": true, "nas": true, "nas.lan": true,
		"pi.local:8080": true, "dash.example.com": true, "evil.example": false, "rebind.attacker.com:8080": false} {
		req := httptest.NewRequest("GET", "/api/me", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := strings.Contains(rec.Body.String(), `"user":"admin"`); got != admin {
			t.Errorf("%s: admin %v, want %v: %s", host, got, admin, rec.Body)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("API answer cacheable: %q", cc)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("the page: %q", cc)
	}
}

// TestOnCallLinkOtherOrg: someone logged in to another organization acts on a page's link by its own right, as the
// person it was sent to, not as themselves (auth L6).
func TestOnCallLinkOtherOrg(t *testing.T) {
	s, sent := onCallRig(t)
	s.st.update(func(st *State) error {
		st.OrgsOn, st.Orgs = true, map[string]*Org{"2": {Name: "Two"}}
		st.Users["amy"] = setMember(st.Users["amy"], 2, &Membership{})
		st.Instances["notify2"] = &Instance{Module: "notify", Org: 2}
		st.Contacts["amy"] = map[int][]Contact{2: {{Source: "notify2"}}}
		st.Schedules = map[string]*OnCallSchedule{"two": {Org: 2, Layers: []Layer{{People: []string{"amy"}, Start: "2026-01-01", Days: 7}}}}
		st.Chains = map[string]*Chain{"two": {Org: 2, Steps: []ChainStep{{Schedule: "two"}}}}
		return nil
	})
	id, err := s.page(2, "two", Page{Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	s.escalate(s.pageOf(id).Next)
	tok := strings.TrimPrefix(sent()[0].args["link"], "/oncall/p/")
	if code, b := onCallCall(t, s.handler(), "ben", "POST", "/api/oncall/ack/"+tok, ""); code != 200 {
		t.Fatalf("ack: %d %s", code, b)
	}
	if p := s.pageOf(id); p.AckBy != "amy" {
		t.Errorf("acknowledged by %q, not by the person it was sent to", p.AckBy)
	}
}

// TestSSOUsersLimit: users single sign-on makes, and memberships its groups give, count against the users limits
// (auth L7).
func TestSSOUsersLimit(t *testing.T) {
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["bob"] = &User{NoMain: true, Orgs: map[int]*Membership{2: {}}}
		st.Login.CreateUsers, st.OrgsOn = true, true
		st.Orgs = map[string]*Org{"1": {Name: "Main", Limits: Limits{Users: 2}}, "2": {Name: "Two", Limits: Limits{Users: 1}}}
		st.Groups["two"] = &Group{Org: 2}
	})
	req := httptest.NewRequest("GET", "/", nil)
	if _, u, err := s.ssoAccount(req, "newbie", []string{"two"}, true, "test", "", false); err != nil || u.Orgs[2] != nil {
		t.Errorf("newbie: %v, in full organization 2: %v", err, u != nil && u.Orgs[2] != nil)
	}
	if _, _, err := s.ssoAccount(req, "another", nil, false, "test", "", false); err == nil {
		t.Error("made a user over organization 1's limit")
	}
}

// TestExportAndNames: an export has only the widgets its viewer is shown; guests don't learn playlists' owners, nor
// snapshots' takers (web L5, L6).
func TestExportAndNames(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	if _, b := do("GET", "/api/dashboards/one/export", "carol", ""); strings.Contains(b, "*/logs") {
		t.Errorf("carol may not see logs, yet exports its widget: %s", b)
	}
	if _, b := do("GET", "/api/dashboards/one/export", "alice", ""); !strings.Contains(b, "*/logs") {
		t.Errorf("alice's export: %s", b)
	}
	s.st.update(func(st *State) error {
		st.Dashboards["pub"] = &Dashboard{Slug: "pub", Name: "Pub", Public: true, SavedBy: "admin", Widgets: []*Widget{}}
		st.Playlists["p3"] = &Playlist{Slug: "p3", Name: "P3", Public: true, Owner: "alice", Dashboards: []string{"pub"}, Seconds: 30}
		return nil
	})
	if _, b := do("GET", "/api/playlists", "", ""); !strings.Contains(b, "p3") || strings.Contains(b, "alice") {
		t.Errorf("a guest's playlists: %s", b)
	}
	now := time.Now().UnixMilli()
	code, b := do("POST", "/api/dashboards/pub/snapshots", "admin", fmt.Sprintf(`{"from":%d,"to":%d,"expires":3600}`, now-3600_000, now))
	var sn struct{ Key string }
	if json.Unmarshal([]byte(b), &sn); code != 200 || sn.Key == "" {
		t.Fatalf("snapshot: %d %s", code, b)
	}
	if _, b := do("GET", "/api/snapshots/"+sn.Key, "", ""); !strings.Contains(b, `"by":""`) || strings.Contains(b, "savedBy") {
		t.Errorf("the snapshot names its taker: %.300s", b)
	}
}

// linkLogin goes through single sign-on from Your account's Link button: oidcStart with ?link=1 and the session.
func linkLogin(t *testing.T, f *fakeIdP, s *Server, session string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "http://dash.test/login/oidc?link=1&next=/", nil)
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "session", Value: session})
	}
	s.oidcStart(rec, req)
	if rec.Code != 302 {
		return rec
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	ar := loc.Query()
	var c *http.Cookie
	for _, x := range rec.Result().Cookies() {
		if x.Name == oidcCookie {
			c = x
		}
	}
	code := rand.Text()
	f.mu.Lock()
	f.codes[code] = ar
	f.mu.Unlock()
	req = httptest.NewRequest("GET", "http://dash.test/login/oidc/callback?"+url.Values{"code": {code}, "state": {ar.Get("state")}}.Encode(), nil)
	req.AddCookie(c)
	rec = httptest.NewRecorder()
	s.oidcCallback(rec, req)
	return rec
}

// TestSSOLinking: single sign-on logs into an account with a password only once it's linked, by an admin or by its
// user logged in; a link request can't be forged (auth L3).
func TestSSOLinking(t *testing.T) {
	f := newFakeIdP(t)
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["alice"] = &User{Password: hashPassword("alice-pass"), Modules: []string{}}
		st.Users["bob"] = &User{Password: hashPassword("bob-pass1"), Modules: []string{}}
		for _, n := range []string{"admin", "alice", "bob"} {
			st.Logins[hashToken(n)] = &Login{User: n}
		}
		st.Login.OIDC = OIDCSettings{Enabled: true, Issuer: f.URL + "/", ClientID: "unidash", ClientSecret: "s3cret"}
		st.Login.CreateUsers = true
	})
	h := s.handler()
	linked := func() (v string) { s.st.view(func(st *State) { v = st.Users["alice"].SSO }); return }
	if rec := f.login(t, s, nil); rec.Code != 401 || !strings.Contains(rec.Body.String(), "isn't linked") ||
		!strings.Contains(rec.Body.String(), `href="/?login"`) || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("an unlinked password account gets a page with the reason and the way back: %d %s", rec.Code, rec.Body)
	}
	// An admin lets its next single sign-on link it, and unlinks it.
	if code, b := onCallCall(t, h, "admin", "PUT", "/api/users/alice/sso", `{"link":true}`); code != 204 {
		t.Fatalf("admin links: %d %s", code, b)
	}
	if rec := f.login(t, s, nil); rec.Code != 302 || !strings.HasSuffix(linked(), " 1") {
		t.Fatalf("after an admin's link: %d %s, %q", rec.Code, rec.Body, linked())
	}
	if code, _ := onCallCall(t, h, "admin", "PUT", "/api/users/alice/sso", `{"link":false}`); code != 204 || linked() != "" {
		t.Fatalf("unlink: %d %q", code, linked())
	}
	if code, _ := onCallCall(t, h, "alice", "PUT", "/api/users/alice/sso", `{"link":true}`); code != 403 {
		t.Errorf("a user links themselves without single sign-on: %d", code)
	}
	// The user links it themselves, logged in; not logged in, or as someone else, it doesn't.
	if rec := linkLogin(t, f, s, ""); rec.Code != 401 {
		t.Errorf("linking without a login: %d", rec.Code)
	}
	if rec := linkLogin(t, f, s, "bob"); rec.Code != 401 || !strings.Contains(rec.Body.String(), "not bob") || !strings.Contains(rec.Body.String(), `href="/?account"`) {
		t.Errorf("bob links alice's identity: %d %s", rec.Code, rec.Body)
	}
	if rec := f.login(t, s, func(q url.Values, c *http.Cookie) {
		c.Value += "." + base64.RawURLEncoding.EncodeToString([]byte("alice~forged"))
	}); rec.Code != 401 || linked() != "" {
		t.Errorf("a forged link request: %d %s, %q", rec.Code, rec.Body, linked())
	}
	if rec := linkLogin(t, f, s, "alice"); rec.Code != 200 || linked() == "" || !strings.Contains(rec.Body.String(), "Single sign-on is linked") {
		t.Fatalf("alice links, and is told so: %d %s", rec.Code, rec.Body)
	}
	if rec := f.login(t, s, nil); rec.Code != 302 {
		t.Errorf("once linked: %d %s", rec.Code, rec.Body)
	}
	if _, b := onCallCall(t, h, "admin", "GET", "/api/users", ""); !strings.Contains(b, `"sso":"linked"`) {
		t.Errorf("the users list doesn't say: %s", b)
	}
}

// TestInvitations: an organization's admin invites, and only an accepted invitation makes a member; inviting and
// adding say the same whether or not the name exists; server admins still add directly (auth L5).
func TestInvitations(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	org2 := []string{"X-Unidash-Org", "2"}
	member := func(name string) (ok bool) {
		s.st.view(func(st *State) { ok = st.Users[name] != nil && membershipOf(st.Users[name], 2) != nil })
		return
	}
	c1, b1 := do("POST", "/api/org/invites", "bob", `{"user":"alice","modules":["*"]}`, org2...)
	c2, b2 := do("POST", "/api/org/invites", "bob", `{"user":"nobody","modules":["*"]}`, org2...)
	if c1 != 204 || c1 != c2 || b1 != b2 {
		t.Errorf("inviting tells which names exist: %d %q, %d %q", c1, b1, c2, b2)
	}
	c1, b1 = do("PUT", "/api/org/members/alice", "bob", `{"modules":["*"]}`, org2...)
	c2, b2 = do("PUT", "/api/org/members/nobody", "bob", `{"modules":["*"]}`, org2...)
	if c1 != 400 || c1 != c2 || b1 != b2 || member("alice") {
		t.Errorf("an organization's admin adds a user, or learns names: %d %q, %d %q", c1, b1, c2, b2)
	}
	if _, b := do("GET", "/api/org/invites", "bob", "", org2...); !strings.Contains(b, `"user":"alice"`) || !strings.Contains(b, `"user":"nobody"`) {
		t.Errorf("open invitations: %s", b)
	}
	if _, b := do("GET", "/api/me", "alice", ""); !strings.Contains(b, `"invites":1`) {
		t.Errorf("alice isn't told: %s", b)
	}
	if _, b := do("GET", "/api/me/invites", "alice", ""); !strings.Contains(b, `"orgName":"Customers"`) {
		t.Errorf("alice's invitations: %s", b)
	}
	// Declining, accepting.
	do("POST", "/api/org/invites", "bob", `{"user":"dave"}`, org2...)
	if code, b := do("POST", "/api/me/invites/2", "dave", `{"accept":false}`); code != 204 || member("dave") {
		t.Errorf("dave declines: %d %s", code, b)
	}
	if code, b := do("POST", "/api/me/invites/2", "alice", `{"accept":true}`); code != 204 || !member("alice") {
		t.Fatalf("alice accepts: %d %s", code, b)
	}
	if code, _ := do("POST", "/api/me/invites/2", "alice", `{"accept":true}`); code != 404 {
		t.Errorf("answered twice: %d", code)
	}
	// A server admin adds directly.
	if code, b := do("PUT", "/api/org/members/dave", "admin", `{"modules":[]}`, "Cookie", "2"); code != 204 || !member("dave") {
		t.Errorf("a server admin adds dave: %d %s", code, b)
	}
	// A name invited before it was a user sees it once it is, and the users limit holds when accepting.
	do("PUT", "/api/users/nobody", "admin", `{"password":"longenough1"}`)
	s.st.update(func(st *State) error { st.Logins[hashToken("nobody")] = &Login{User: "nobody"}; return nil })
	setLimits(t, do, 2, "Customers", `{"users":4}`) // bob, carol, alice, dave
	if code, b := do("POST", "/api/me/invites/2", "nobody", `{"accept":true}`); code != 429 || member("nobody") {
		t.Errorf("over the users limit: %d %s", code, b)
	}
	// Deleting a user drops their invitations, so a new user of the name doesn't get them.
	do("POST", "/api/org/invites", "bob", `{"user":"nobody"}`, org2...)
	do("DELETE", "/api/users/nobody", "admin", "")
	s.st.view(func(st *State) {
		if st.Invites[inviteKey(2, "nobody")] != nil {
			t.Error("a deleted user's invitation is left")
		}
	})
}
