package unidash

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// provTest is a server with a "prom" module (url, and a secret auth) and a provisioning folder.
func provTest(t *testing.T) (*Server, *provisioner, func(rel, content string)) {
	t.Helper()
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Logins[hashToken("admin")] = &Login{User: "admin"}
		st.Dashboards["mine"] = &Dashboard{Slug: "mine", Name: "Mine", Theme: map[string]string{}, Widgets: []*Widget{}}
		st.Instances["ui"] = &Instance{Module: "prom", Settings: map[string]string{"url": "http://ui"}}
		st.Recording = []RecordingRule{{Name: "ui", Query: "vector(1)", Every: 60}}
	})
	s.modules()["prom"] = &Module{ID: "prom", Manifest: Manifest{Blocked: "not in tests", Settings: []Setting{
		{Key: "url", Label: "URL", Required: true}, {Key: "auth", Label: "Authorization", Secret: true}}}}
	dir := t.TempDir()
	p := &provisioner{dir: dir, del: true, files: map[string]*provFile{}}
	n := 0
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(dir, rel)
		os.MkdirAll(filepath.Dir(path), 0o750)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		n++ // a new mtime each time, as quick rewrites can share one
		os.Chtimes(path, time.Now(), time.Now().Add(time.Duration(n)*time.Second))
	}
	return s, p, write
}

func TestProvisioning(t *testing.T) {
	s, p, write := provTest(t)
	t.Setenv("PROV_TEST_AUTH", "Bearer s3cret")
	write("secret.txt", "http://prom:9090\n")
	write("dashboards/ops.json", `{"unidash":"dashboard","version":1,"name":"Ops","slug":"ops","public":true,
		"widgets":[{"id":"w1","feed":"server/prom","x":0,"y":0,"w":4,"h":3}]}`)
	write("sources/all.json", `[{"name":"prom","module":"prom","settings":{"url":"$__file{secret.txt}","auth":"${PROV_TEST_AUTH}"}},
		{"name":"alerts","module":"prom","settings":{"url":"http://a"},"editable":true}]`)
	write("recording/rules.json", `{"name":"errors","query":"vector(1)","every":60}`)
	write("dashboards/notes.txt", "not json, not read")
	p.pass(s, true)

	var st State
	view := func() {
		s.st.view(func(x *State) {
			st = *x
		})
	}
	view()
	d := st.Dashboards["ops"]
	if d == nil || d.Name != "Ops" || !d.Public || d.Provisioned != "dashboards/ops.json" || d.Editable || len(d.Widgets) != 1 {
		t.Fatalf("dashboard: %+v", d)
	}
	in := st.Instances["prom"]
	if in == nil || in.Settings["url"] != "http://prom:9090" || in.Settings["auth"] != "Bearer s3cret" || in.Provisioned != "sources/all.json" {
		t.Fatalf("source: %+v", in)
	}
	if a := st.Instances["alerts"]; a == nil || !a.Editable {
		t.Fatalf("editable source: %+v", a)
	}
	if len(st.Recording) != 2 || st.Recording[0].Name != "ui" || st.Recording[1].Provisioned != "recording/rules.json" {
		t.Fatalf("recording: %+v", st.Recording)
	}
	if st.Dashboards["mine"] == nil || st.Instances["ui"] == nil || st.Dashboards["mine"].Provisioned != "" {
		t.Fatal("items made in the UI were touched")
	}
	if e := s.auditEntries(10, "via = ?", "provisioning"); len(e) != 4 || !strings.Contains(e[0].What+e[1].What+e[2].What+e[3].What, "Added dashboard ops from dashboards/ops.json") {
		t.Fatalf("audit log: %+v", e)
	}

	// The API refuses changes to provisioned items, but not to editable ones or UI-made ones.
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	call := func(method, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session", Value: "admin"})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/api/dashboards/ops", `{"name":"Hacked","widgets":[]}`},
		{"DELETE", "/api/dashboards/ops", ""},
		{"PUT", "/api/instances/prom", `{"module":"prom","settings":{"url":"http://evil"}}`},
		{"DELETE", "/api/instances/prom", ""},
		{"PUT", "/api/recording", `{"rules":[{"name":"ui","query":"vector(1)","every":60}]}`},                                                  // drops errors
		{"PUT", "/api/recording", `{"rules":[{"name":"ui","query":"vector(1)","every":60},{"name":"errors","query":"vector(2)","every":60}]}`}, // changes it
	} {
		code, body := call(c.method, c.path, c.body)
		if code != http.StatusConflict || !strings.Contains(body, "provisioned from ") || !strings.Contains(body, "change the file instead") {
			t.Errorf("%s %s: %d %s", c.method, c.path, code, body)
		}
	}
	if code, body := call("PUT", "/api/recording", `{"rules":[{"name":"ui","query":"vector(3)","every":60},{"name":"errors","query":"vector(1)","every":60,"provisioned":""}]}`); code != http.StatusNoContent {
		t.Errorf("saving the rules with the provisioned one as it is: %d %s", code, body)
	}
	if code, body := call("PUT", "/api/instances/alerts", `{"module":"prom","settings":{"url":"http://changed"}}`); code != http.StatusNoContent {
		t.Errorf("editable source: %d %s", code, body)
	}
	if code, body := call("PUT", "/api/instances/ui", `{"module":"prom","settings":{"url":"http://ui2"},"provisioned":"x"}`); code != http.StatusNoContent {
		t.Errorf("UI source: %d %s", code, body)
	}
	if code, body := call("GET", "/api/instances", ""); strings.Contains(body, "s3cret") || !strings.Contains(body, `"provisioned":"sources/all.json"`) {
		t.Errorf("sources list: %d %s", code, body)
	}
	if code, body := call("GET", "/api/dashboards/ops", ""); !strings.Contains(body, `"edit":false`) || !strings.Contains(body, `"provisioned":"dashboards/ops.json"`) {
		t.Errorf("a provisioned dashboard offered editing: %d %s", code, body)
	}
	view()
	if st.Instances["ui"].Provisioned != "" || st.Instances["alerts"].Settings["url"] != "http://changed" || st.Instances["alerts"].Provisioned == "" {
		t.Fatalf("after the API: %+v %+v", st.Instances["ui"], st.Instances["alerts"])
	}

	// An unchanged folder changes nothing, so the editable source keeps its UI change.
	p.pass(s, true)
	view()
	if st.Instances["alerts"].Settings["url"] != "http://changed" {
		t.Fatal("an editable source was reset without its file changing")
	}

	// Changing a secret file reloads the source that reads it; changing its file resets the editable one.
	write("secret.txt", "http://prom2:9090")
	write("sources/all.json", `[{"name":"prom","module":"prom","settings":{"url":"$__file{secret.txt}","auth":"${PROV_TEST_AUTH}"}},
		{"name":"alerts","module":"prom","settings":{"url":"http://a"},"editable":true}]`)
	p.pass(s, true)
	view()
	if st.Instances["prom"].Settings["url"] != "http://prom2:9090" || st.Instances["alerts"].Settings["url"] != "http://a" {
		t.Fatalf("reload: %+v %+v", st.Instances["prom"], st.Instances["alerts"])
	}

	// A bad file keeps its last good version; the others still load.
	write("dashboards/ops.json", `{"unidash":"dashboard","version":1,"name":"Ops"`)
	write("sources/all.json", `[{"name":"prom","module":"prom","settings":{"url":"${PROV_TEST_UNSET}"}}]`)
	write("recording/rules.json", `{"name":"errors","query":"vector(5)","every":60}`)
	p.pass(s, true)
	view()
	if st.Dashboards["ops"] == nil || st.Instances["prom"].Settings["url"] != "http://prom2:9090" || st.Instances["alerts"] == nil {
		t.Fatal("a bad file's items weren't kept")
	}
	if st.Recording[1].Query != "vector(5)" {
		t.Fatalf("a good file next to bad ones wasn't loaded: %+v", st.Recording)
	}

	// After a restart with a bad file, its items stay too.
	p2 := &provisioner{dir: p.dir, del: true, files: map[string]*provFile{}}
	p2.pass(s, false)
	view()
	if st.Dashboards["ops"] == nil || st.Instances["prom"] == nil {
		t.Fatal("a file that was bad at start lost its items")
	}

	// A file name conflict: the first file by path keeps the item.
	write("dashboards/ops.json", `{"unidash":"dashboard","version":1,"name":"Ops","slug":"ops"}`)
	write("dashboards/z.json", `[{"unidash":"dashboard","version":1,"name":"Other","slug":"ops"},{"unidash":"dashboard","version":1,"name":"Mine 2","slug":"mine"}]`)
	p.pass(s, true)
	view()
	if st.Dashboards["ops"].Name != "Ops" || st.Dashboards["mine"].Name != "Mine 2" || st.Dashboards["mine"].Provisioned != "dashboards/z.json" {
		t.Fatalf("conflicts: %+v %+v", st.Dashboards["ops"], st.Dashboards["mine"])
	}

	// A missing folder changes nothing.
	dir := p.dir
	p.dir = filepath.Join(dir, "gone")
	p.pass(s, true)
	p.dir = dir
	view()
	if st.Dashboards["mine"] == nil || st.Dashboards["ops"] == nil || st.Instances["prom"] == nil {
		t.Fatal("a missing folder removed items")
	}

	// Removed files: their items go, unless another file has them; UI-made ones stay.
	os.Remove(filepath.Join(dir, "dashboards/ops.json"))
	os.Remove(filepath.Join(dir, "sources/all.json"))
	p.pass(s, true)
	view()
	if st.Instances["prom"] != nil || st.Instances["alerts"] != nil || st.Instances["ui"] == nil {
		t.Fatal("removed sources stayed, or a UI-made one went")
	}
	if d := st.Dashboards["ops"]; d == nil || d.Name != "Other" || d.Provisioned != "dashboards/z.json" {
		t.Fatalf("the dashboard should now come from the other file: %+v", d)
	}
	os.Remove(filepath.Join(dir, "dashboards/z.json"))
	p.pass(s, true)
	view()
	if st.Dashboards["ops"] != nil || st.Dashboards["mine"] != nil {
		t.Fatal("removed dashboards stayed")
	}

	// With deleteRemoved off they only lose the mark.
	p.del = false
	os.RemoveAll(filepath.Join(dir, "recording"))
	p.pass(s, true)
	view()
	if len(st.Recording) != 2 || st.Recording[1].Name != "errors" || st.Recording[1].Provisioned != "" {
		t.Fatalf("with deleteRemoved off, the rule should stay, unmarked: %+v", st.Recording)
	}
}

func TestExpandSecrets(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "pw"), []byte("hunter2\n"), 0o600)
	t.Setenv("PROV_USER", "ann")
	var deps []string
	got, err := expandSecrets("ntfy://${PROV_USER}:$__file{pw}@ntfy.example.com/alerts $5 ${lower_ok}x", dir, &deps)
	if err == nil {
		t.Fatal("an unset variable wasn't an error")
	}
	got, err = expandSecrets("ntfy://${PROV_USER}:$__file{pw}@ntfy.example.com/alerts $5", dir, &deps)
	if err != nil || got != "ntfy://ann:hunter2@ntfy.example.com/alerts $5" || len(deps) != 2 || deps[1] != filepath.Join(dir, "pw") {
		t.Fatalf("%q %v %v", got, err, deps)
	}
	if _, err := expandSecrets("$__file{/nonexistent/x}", dir, &deps); err == nil {
		t.Fatal("a missing file wasn't an error")
	}
}

// provCall makes an API request as the user whose session cookie is user, in organization org (0: their default).
func provCall(t *testing.T, ts *httptest.Server, user string, org int, method, path, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "session", Value: user})
	if org > 0 {
		req.Header.Set("X-Unidash-Org", strconv.Itoa(org))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestProvisionServer(t *testing.T) {
	s, p, write := provTest(t)
	const bobHash = "pbkdf2-sha256$1$c2FsdA$a2V5"
	t.Setenv("PROV_ANN_PW", "ann-secret-1")
	t.Setenv("PROV_DESK_TOKEN", "desk-token-0123456789")
	t.Setenv("PROV_OIDC_SECRET", "oidc-s3cret")
	s.st.update(func(st *State) error {
		st.Library = map[string]*LibraryWidget{"lib1": {ID: "lib1", Feed: "*/system", Title: "CPU", W: 4, H: 3, Org: 2}}
		st.Logins[hashToken("ann")] = &Login{User: "ann"}
		st.Logins[hashToken("bob")] = &Login{User: "bob"}
		return nil
	})
	write("orgs/teams.json", `[{"id":2,"name":"Customers","limits":{"agents":5},"history":{"raw":86400}},{"id":3,"name":"Empty"}]`)
	write("groups/g.json", `[{"name":"ops","org":2,"modules":["*"],"dashboards":{"*":"view"}},{"name":"viewers","modules":["system"]}]`)
	write("users/u.json", `[{"name":"ann","password":"${PROV_ANN_PW}","edit":true,"modules":["*"],"groups":["viewers"],
		"orgs":{"2":{"admin":true,"groups":["ops"]}},"limits":{"queries":3}},
		{"name":"bob","passwordHash":"`+bobHash+`","admin":true},{"name":"sso"}]`)
	write("agents/a.json", `{"name":"desk","org":2,"token":"${PROV_DESK_TOKEN}","modules":{"system":{"settings":{"x":"1"}}},"fields":["name","status"],"every":60}`)
	write("settings/s.json", `{"rules":{"profile":"small","maxRate":1000},"backup":{"enabled":true,"every":"weekly"},"orgsOn":true,
		"login":{"oidc":{"enabled":true,"issuer":"https://auth.example.com","clientId":"ud","clientSecret":"${PROV_OIDC_SECRET}"}}}`)
	write("dashboards/lib.json", `{"unidash":"dashboard","version":1,"name":"Lib","slug":"lib","org":2,
		"widgets":[{"id":"w1","lib":"CPU","x":0,"y":0,"w":4,"h":3},{"id":"w2","lib":"lib1","x":4,"y":0,"w":4,"h":3}]}`)
	p.pass(s, true)

	var st State
	view := func() { s.st.view(func(x *State) { st = *x }) }
	view()
	if o := st.Orgs["2"]; o == nil || o.Name != "Customers" || o.Limits.Agents != 5 || o.History == nil || o.History.Raw != 86400 ||
		len(o.History.Stages) != 2 || o.Provisioned != "orgs/teams.json" || st.OrgSeq < 3 {
		t.Fatalf("organization: %+v, seq %d", o, st.OrgSeq)
	}
	if g := st.Groups["ops"]; g == nil || g.Org != 2 || g.Provisioned != "groups/g.json" || g.Dashboards["*"] != "view" {
		t.Fatalf("group: %+v", g)
	}
	ann := st.Users["ann"]
	if ann == nil || !checkPassword(ann.Password, "ann-secret-1") || !ann.Edit || len(ann.Groups) != 1 || ann.Orgs[2] == nil || !ann.Orgs[2].Admin ||
		ann.Orgs[2].Groups[0] != "ops" || ann.Limits == nil || ann.Limits.Queries != 3 || ann.Provisioned != "users/u.json" {
		t.Fatalf("user: %+v", ann)
	}
	if b, sso := st.Users["bob"], st.Users["sso"]; b == nil || b.Password != bobHash || !b.Admin || sso == nil || sso.Password != "" {
		t.Fatalf("users: %+v %+v", b, sso)
	}
	if a := st.Agents["desk"]; a == nil || a.Token != hashToken("desk-token-0123456789") || a.Org != 2 || a.Config["system"].Settings["x"] != "1" ||
		a.Setup.Every != 60 || len(a.Setup.Fields) != 2 || a.Provisioned != "agents/a.json" {
		t.Fatalf("agent: %+v", a)
	}
	r := st.Rules
	if r.Profile != "small" || r.MaxLogStore != logProfiles["small"].MaxLogStore || r.PushItems != logProfiles["small"].PushItems || r.MaxRate != 1000 || r.MaxMessage != defaultRules.MaxMessage ||
		!st.Backup.Enabled || st.Backup.Every != "weekly" || st.Backup.Limit != 7 || st.Login.OIDC.ClientSecret != "oidc-s3cret" || !st.Login.AutoLogin ||
		!st.OrgsOn || len(st.ProvSettings) != 4 || st.ProvSettings["login"].Provisioned != "settings/s.json" {
		t.Fatalf("settings: %+v %+v %+v %v", r, st.Backup, st.Login, st.ProvSettings)
	}
	if d := st.Dashboards["lib"]; d == nil || d.Widgets[0].Lib != "lib1" || d.Widgets[0].Feed != "*/system" || d.Widgets[0].Title != "CPU" || d.Widgets[1].Lib != "lib1" {
		t.Fatalf("library links: %+v", d)
	}
	if e := s.auditEntries(50, "via = ?", "provisioning"); !strings.Contains(fmt.Sprint(e), "Added user ann from users/u.json") {
		t.Fatalf("audit log: %+v", e)
	}

	// A library widget's change reaches the provisioned dashboard, which stays linked.
	s.st.update(func(st *State) error {
		st.Library["lib1"] = &LibraryWidget{ID: "lib1", Feed: "*/system", Title: "CPU load", W: 4, H: 3, Org: 2}
		_, err := relink(st, "lib1", "test")
		return err
	})
	view()
	if w := st.Dashboards["lib"].Widgets[0]; w.Title != "CPU load" || w.Lib != "lib1" {
		t.Fatalf("relinked: %+v", w)
	}

	// The API refuses changes to them, but only to those who could make them, in the item's organization.
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	for _, c := range []struct {
		user         string
		org          int
		method, path string
		body         string
	}{
		{"admin", 0, "PUT", "/api/users/ann", `{"modules":["*"]}`},
		{"admin", 0, "DELETE", "/api/users/bob", ""},
		{"admin", 0, "PUT", "/api/users/ann/limits", `{}`},
		{"admin", 0, "PUT", "/api/org/members/ann", `{}`},
		{"ann", 0, "POST", "/api/password", `{"old":"ann-secret-1","new":"another-one"}`},
		{"admin", 0, "PUT", "/api/groups/viewers", `{}`},
		{"admin", 2, "DELETE", "/api/groups/ops", ""},
		{"admin", 2, "PUT", "/api/agents/desk/config", `{"modules":{}}`},
		{"admin", 2, "DELETE", "/api/agents/desk", ""},
		{"admin", 0, "DELETE", "/api/orgs/2", ""},
		{"admin", 0, "PUT", "/api/orgs/2", `{"name":"Renamed"}`},
		{"admin", 2, "PUT", "/api/org/history", `{}`},
		{"admin", 0, "PUT", "/api/rules", `{}`},
		{"admin", 0, "PUT", "/api/backups/settings", `{"every":"daily"}`},
		{"admin", 0, "PUT", "/api/login-settings", `{}`},
		{"admin", 0, "PUT", "/api/orgs/settings", `{"on":false}`},
	} {
		if code, body := provCall(t, ts, c.user, c.org, c.method, c.path, c.body); code != http.StatusConflict || !strings.Contains(body, "provisioned from ") {
			t.Errorf("%s %s: %d %s", c.method, c.path, code, body)
		}
	}
	if code, body := provCall(t, ts, "admin", 0, "PUT", "/api/agents/desk/config", `{"modules":{}}`); code != http.StatusNotFound {
		t.Errorf("another organization's agent: %d %s", code, body)
	}
	if code, body := provCall(t, ts, "nobody", 0, "PUT", "/api/rules", `{}`); code != http.StatusUnauthorized {
		t.Errorf("not logged in: %d %s", code, body)
	}
	if code, body := provCall(t, ts, "admin", 0, "PUT", "/api/history/settings", `{"raw":3600,"stages":[],"delete":0,"logs":0}`); code != http.StatusNoContent {
		t.Errorf("a setting no file sets: %d %s", code, body)
	}
	if _, body := provCall(t, ts, "admin", 0, "GET", "/api/provisioning", ""); !strings.Contains(body, `"rules":{"provisioned":"settings/s.json"}`) ||
		!strings.Contains(body, `"2":{"provisioned":"orgs/teams.json"}`) || strings.Contains(body, "s3cret") {
		t.Errorf("provisioning: %s", body)
	}
	if _, body := provCall(t, ts, "admin", 0, "GET", "/api/users", ""); !strings.Contains(body, `"provisioned":"users/u.json"`) {
		t.Errorf("users: %s", body)
	}
	if _, body := provCall(t, ts, "admin", 0, "GET", "/api/login-settings", ""); strings.Contains(body, "s3cret") {
		t.Errorf("the client secret was sent: %s", body)
	}

	// Reading the users file again keeps ann's hash, so she isn't logged out.
	hash := st.Users["ann"].Password
	write("users/u.json", `[{"name":"ann","password":"${PROV_ANN_PW}","edit":true,"modules":["*"],"groups":["viewers"],
		"orgs":{"2":{"admin":true,"groups":["ops"]}},"limits":{"queries":3}},
		{"name":"bob","passwordHash":"`+bobHash+`","admin":true},{"name":"sso","modules":["system"]}]`)
	p.pass(s, true)
	view()
	if st.Users["ann"].Password != hash || st.Logins[hashToken("ann")] == nil || st.Users["sso"].Modules[0] != "system" {
		t.Fatalf("reload: %+v, logins %v", st.Users["ann"], st.Logins)
	}

	// A file that leaves no server admin is refused: taking over admin as a user, and bob no longer an admin.
	write("users/u.json", `[{"name":"admin","modules":["*"]},{"name":"bob","passwordHash":"`+bobHash+`"}]`)
	p.pass(s, true)
	view()
	if !st.Users["admin"].Admin || st.Users["admin"].Provisioned != "" || !st.Users["bob"].Admin || st.Users["ann"] == nil || !p.files["users/u.json"].bad {
		t.Fatalf("the last admin was demoted: %+v %+v", st.Users["admin"], st.Users["bob"])
	}
	write("users/u.json", `[{"name":"admin","modules":["*"]},{"name":"bob","passwordHash":"`+bobHash+`","admin":true}]`)
	p.pass(s, true)
	view()
	if st.Users["admin"].Admin || st.Users["admin"].Provisioned != "users/u.json" || st.Users["ann"] != nil || st.Users["sso"] != nil {
		t.Fatalf("taking over admin: %+v %+v", st.Users["admin"], st.Users["ann"])
	}

	// A bad file is read again once a file it needs is added.
	write("users/late.json", `{"name":"carl","groups":["late"]}`)
	p.pass(s, true)
	view()
	if st.Users["carl"] != nil || !p.files["users/late.json"].bad {
		t.Fatal("a user in a group that doesn't exist was added")
	}
	write("groups/late.json", `{"name":"late"}`)
	p.pass(s, true)
	view()
	if c := st.Users["carl"]; c == nil || len(c.Groups) != 1 {
		t.Fatalf("the bad file wasn't read again: %+v", c)
	}

	// An editable setting can be changed in the UI; an unknown one makes the file bad.
	write("settings/s.json", `{"rules":{"profile":"small","maxRate":1000},"editable":true}`)
	write("settings/z.json", `{"rulez":{}}`)
	p.pass(s, true)
	if code, body := provCall(t, ts, "bob", 0, "PUT", "/api/rules", `{"maxRate":5}`); code != http.StatusNoContent {
		t.Errorf("an editable setting: %d %s", code, body)
	}
	view()
	if !p.files["settings/z.json"].bad || st.ProvSettings["backup"].Provisioned != "" || !st.ProvSettings["rules"].Editable || !st.Backup.Enabled ||
		st.Rules.MaxRate != 5 {
		t.Fatalf("settings: %v %+v", st.ProvSettings, st.Backup)
	}

	// Removed: the last admin stays, unmarked; an organization with something in it stays, an empty one goes.
	for _, f := range []string{"users/u.json", "users/late.json", "agents/a.json", "groups/g.json", "groups/late.json", "orgs/teams.json", "settings/s.json", "settings/z.json"} {
		os.Remove(filepath.Join(p.dir, f))
	}
	p.pass(s, true)
	view()
	if b := st.Users["bob"]; b == nil || !b.Admin || b.Provisioned != "" || st.Users["admin"] != nil || st.Users["carl"] != nil {
		t.Fatalf("users after removal: %+v %+v", b, st.Users["admin"])
	}
	if st.Agents["desk"] != nil || st.Groups["ops"] != nil || st.Groups["late"] != nil {
		t.Fatal("removed agent or groups stayed")
	}
	if o := st.Orgs["2"]; o == nil || o.Provisioned != "" || st.Orgs["3"] != nil {
		t.Fatalf("organizations after removal: %+v %+v", o, st.Orgs["3"])
	}
	if len(st.ProvSettings) != 0 || st.Rules.Profile != "small" {
		t.Fatalf("settings after removal: %v %+v", st.ProvSettings, st.Rules)
	}
}

func TestProvisionAuditObjectStore(t *testing.T) {
	s, p, write := provTest(t)
	t.Setenv("PROV_SIEM", "Bearer siem-s3cret")
	t.Setenv("PROV_S3_ACCESS", "AKIDs3cret")
	write("s3-secret", "s3-very-s3cret\n")
	write("settings/s.json", `{"audit":{"keep":86400,"forward":"https://siem.example.com/hook","auth":"${PROV_SIEM}"},
		"objectStore":{"enabled":true,"endpoint":"http://nas:9000","bucket":"logs","pathStyle":true,"accessKey":"${PROV_S3_ACCESS}","secretKey":"$__file{s3-secret}"}}`)
	p.pass(s, true)
	var st State
	s.st.view(func(x *State) { st = *x })
	if a := st.Audit; a.Keep != 86400 || a.Forward != "https://siem.example.com/hook" || a.Auth != "Bearer siem-s3cret" {
		t.Fatalf("audit: %+v", a)
	}
	if o := st.ObjStore; !o.Enabled || o.Bucket != "logs" || o.AccessKey != "AKIDs3cret" || o.SecretKey != "s3-very-s3cret" || o.After != defaultObjectStore.After {
		t.Fatalf("object storage: %+v", o)
	}
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	for _, path := range []string{"/api/audit/settings", "/api/logs/objectstore", "/api/provisioning"} {
		if code, body := provCall(t, ts, "admin", 0, "GET", path, ""); code != http.StatusOK || strings.Contains(body, "s3cret") {
			t.Errorf("GET %s sent a secret: %d %s", path, code, body)
		}
	}
	for _, path := range []string{"/api/audit/settings", "/api/logs/objectstore"} {
		if code, body := provCall(t, ts, "admin", 0, "PUT", path, `{}`); code != http.StatusConflict {
			t.Errorf("PUT %s: %d %s", path, code, body)
		}
	}

	// Without a forward there's no secret to keep; a bad object storage setting makes the file bad.
	write("settings/s.json", `{"audit":{"keep":0,"auth":"${PROV_SIEM}"}}`)
	write("settings/z.json", `{"objectStore":{"enabled":true,"endpoint":"http://nas:9000"}}`)
	p.pass(s, true)
	s.st.view(func(x *State) { st = *x })
	if st.Audit.Auth != "" || st.Audit.Keep != 0 || !p.files["settings/z.json"].bad || st.ProvSettings["objectStore"].Provisioned != "" || !st.ObjStore.Enabled {
		t.Fatalf("audit %+v, object storage %+v, %v", st.Audit, st.ObjStore, st.ProvSettings)
	}
}

// TestProvisionOrgHistory: an organization's own history settings from orgs/ apply to compaction and to what isn't
// saved, and its members and history show it's provisioned.
func TestProvisionOrgHistory(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	dir := t.TempDir()
	for rel, content := range map[string]string{
		"orgs/o.json":  `{"id":2,"name":"Customers","history":{"raw":86400,"stages":[{"after":86400,"every":300}],"delete":259200,"rules":{"chatty":{"off":true}}}}`,
		"users/u.json": `{"name":"bob","noMain":true,"orgs":{"2":{"admin":true,"modules":["*"],"actions":["*"]}}}`,
	} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(rel)), 0o750)
		os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o600)
	}
	s.st.update(func(st *State) error { st.History.Traces = 5 * day; return nil })
	p := &provisioner{dir: dir, del: true, files: map[string]*provFile{}}
	p.pass(s, true)
	s.st.view(func(st *State) {
		if h := st.Orgs["2"].History; h == nil || h.Traces != 5*day || h.Profiles != 30*day {
			t.Errorf("the file left out the times for spans and profiles: they're the server's: %+v", h)
		}
	})

	if code, b := do("GET", "/api/org/history", "bob", ""); code != 200 || !strings.Contains(b, `"own":true`) || !strings.Contains(b, `"provisioned":"orgs/o.json"`) {
		t.Errorf("organization 2's history: %d %s", code, b)
	}
	for _, m := range []string{"PUT", "DELETE"} {
		if code, b := do(m, "/api/org/history", "bob", `{"raw":1}`); code != http.StatusConflict {
			t.Errorf("%s its history: %d %s", m, code, b)
		}
	}
	if code, b := do("GET", "/api/org/members", "bob", ""); code != 200 || !strings.Contains(b, `"provisioned":"users/u.json"`) {
		t.Errorf("members: %d %s", code, b)
	}
	if code, b := do("PUT", "/api/org/members/bob", "bob", `{"modules":[]}`); code != http.StatusConflict {
		t.Errorf("changing a provisioned member: %d %s", code, b)
	}

	define(t, s, "system", Manifest{Table: Columns{"cpu": "real"}})
	now := time.Now().Unix()
	now -= now % 300
	insert(t, s, now, 2*day, "pc1/system", "system", `{"cpu":1}`) // the server's: as received for 7 days
	insert(t, s, now, 2*day, "pc2/system", "system", `{"cpu":2}`) // 2's, from the file: a point after a day
	insert(t, s, now, 5*day, "pc2/system", "system", `{"cpu":3}`) // and gone after 3
	if err := s.compactHistory(now); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(count(t, s, "SELECT count(*) FROM system WHERE feed = 'pc1/system'"), count(t, s, "SELECT count(*) FROM system WHERE feed = 'pc2/system'"),
		count(t, s, "SELECT count(*) FROM _points WHERE feed = 'pc2/system' AND every = 300"))
	if got != "1 0 1" {
		t.Errorf("rows of 1 and 2, 2's points: %s, want 1 0 1", got)
	}
	define(t, s, "chatty", Manifest{Table: Columns{"n": "int"}})
	for _, id := range []string{"pc1/chatty", "pc2/chatty"} {
		s.hub.publish(s.hub.ensure(id, "chatty", false), []byte(`{"n":1}`))
	}
	s.hub.db.Load().flush()
	if got := fmt.Sprint(count(t, s, "SELECT count(*) FROM chatty WHERE feed = 'pc1/chatty'"), count(t, s, "SELECT count(*) FROM chatty WHERE feed = 'pc2/chatty'")); got != "1 0" {
		t.Errorf("2's file says not to save chatty, 1 saves it: %s", got)
	}
}

// TestProvisionOrgHistoryFeeds: an organization's file keeps exceptions for its own feeds only, as the UI does: its
// agents' and sources', also those a later file adds; another organization's feeds and unknown ones are left out.
func TestProvisionOrgHistoryFeeds(t *testing.T) {
	s, _ := orgsRig(t)
	dir := t.TempDir()
	for rel, content := range map[string]string{
		"orgs/o.json": `{"id":2,"name":"Customers","history":{"raw":86400,"rules":{"chatty":{"off":true},"pc1/system":{"raw":1},
			"pc2/system":{"raw":2},"server/src1":{"raw":3},"server/src2":{"raw":4},"lab/system":{"raw":5},"ghost/system":{"raw":6}}}}`,
		"agents/a.json": `{"name":"lab","org":2,"token":"0123456789abcdef0123"}`,
	} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(rel)), 0o750)
		os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o600)
	}
	p := &provisioner{dir: dir, del: true, files: map[string]*provFile{}}
	p.pass(s, true)
	var got []string
	s.st.view(func(st *State) {
		if h := st.Orgs["2"].History; h != nil {
			got = slices.Sorted(maps.Keys(h.Rules))
		}
	})
	if want := []string{"chatty", "lab/system", "pc2/system", "server/src2"}; !slices.Equal(got, want) {
		t.Errorf("organization 2's exceptions: %v, want %v", got, want)
	}
}

// TestProvisionRestore: restoring a backup's settings puts back what provisioning had then; the files are applied
// again right after.
func TestProvisionRestore(t *testing.T) {
	t.Parallel()
	s, p, write := provTest(t)
	s.openLogDB()
	defer s.closeLogDB()
	s.restart = func() {}
	const hash = "pbkdf2-sha256$1$c2FsdA$a2V5"
	write("users/u.json", `{"name":"bob","passwordHash":"`+hash+`","admin":true}`)
	write("dashboards/ops.json", `{"unidash":"dashboard","version":1,"name":"Ops","slug":"ops"}`)
	write("settings/s.json", `{"rules":{"maxRate":1000}}`)
	p.pass(s, true)
	old, err := s.backup("manual")
	if err != nil {
		t.Fatal(err)
	}
	write("users/u.json", `[{"name":"bob","passwordHash":"`+hash+`","admin":true,"modules":["system"]},{"name":"carl"}]`)
	write("dashboards/ops.json", `{"unidash":"dashboard","version":1,"name":"Ops 2","slug":"ops"}`)
	write("settings/s.json", `{"rules":{"maxRate":2000}}`)
	p.pass(s, true)

	var st State
	restore := func() {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/backups/x/restore", strings.NewReader(`{"settings":true}`))
		r.SetPathValue("name", old.Name)
		s.restoreBackup(w, r)
		if w.Code != http.StatusAccepted {
			t.Fatalf("restore: %d %s", w.Code, w.Body)
		}
		s.st.view(func(x *State) { st = *x })
	}
	restore() // without provisioning (as before): the backup's versions
	if st.Users["carl"] != nil || st.Dashboards["ops"].Name != "Ops" || st.Rules.MaxRate != 1000 {
		t.Fatalf("the backup wasn't restored: %+v %+v %d", st.Users["carl"], st.Dashboards["ops"], st.Rules.MaxRate)
	}
	s.reprovision = func() { p.reapply(s) } // as startProvisioning sets it
	restore()
	if c, b := st.Users["carl"], st.Users["bob"]; c == nil || c.Provisioned != "users/u.json" || len(b.Modules) != 1 ||
		st.Dashboards["ops"].Name != "Ops 2" || st.Rules.MaxRate != 2000 || st.ProvSettings["rules"].Provisioned != "settings/s.json" {
		t.Fatalf("not as the files say after the restore: %+v %+v %+v %d", c, b, st.Dashboards["ops"], st.Rules.MaxRate)
	}
}

// TestProvisionDropsSnapshots: a provisioned dashboard removed from its file takes its snapshots with it, else the
// next dashboard with its slug, in any organization, would list them (security review, cluster L7).
func TestProvisionDropsSnapshots(t *testing.T) {
	s, p, write := provTest(t)
	s.openLogDB()
	defer s.closeLogDB()
	write("dashboards/ops.json", `{"unidash":"dashboard","version":1,"name":"Ops","slug":"ops","widgets":[]}`)
	p.pass(s, true)
	snaps, err := s.snapshotDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snaps.Exec(`INSERT INTO _snapshots (key, slug, t, expires, "user", name, range_from, range_to, size, data) VALUES ('k', 'ops', 0, 0, 'admin', 'x', 0, 0, 0, '')`); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(p.dir, "dashboards/ops.json"))
	p.pass(s, true)
	var left int
	snaps.QueryRow(`SELECT count(*) FROM _snapshots WHERE slug = 'ops'`).Scan(&left)
	if left != 0 {
		t.Errorf("a removed dashboard's snapshots stayed: %d", left)
	}
}
