package unidash

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// netJSON is a module with records: a map's elements, which users who may press edit may change, and views, which
// only the module writes.
const netJSON = `{"api": 1, "name": "Net",
	"actions": [{"name": "edit", "label": "Edit the map", "hidden": true}],
	"records": {
		"elements": {"key": "id", "write": "edit", "columns": {"id": "text", "kind": "text", "name": "text", "ip": "text", "info": "json", "hidden": "bool", "first": "int", "x": "real"}},
		"views": {"key": "id", "columns": {"id": "text", "x": "real"}}
	},
	"layout": [{"element": "table", "rows": "records:elements", "columns": [{"key": "name", "label": "Name"}]}]}`

// recordsRig is a server with the net module: sources home and other (organization 1) and away (2), the agent pc
// with it, and the users admin, viewer (sees net), editor (may press edit), outsider (sees nothing) and bob (only
// in organization 2), logged in under their names. The agent's token is pc-token.
func recordsRig(t *testing.T) (*Server, func(method, path, auth, body string) (int, string)) {
	t.Helper()
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.lock.Close() })
	usePGForTest(t, st)
	var m Manifest
	if err := json.Unmarshal([]byte(netJSON), &m); err != nil {
		t.Fatal(err)
	}
	if err := m.check("net"); err != nil {
		t.Fatal(err)
	}
	s := newServer(t.Context(), st, map[string]*Module{"net": {ID: "net", Manifest: m}}, "")
	s.openLogDB()
	t.Cleanup(s.closeLogDB)
	s.st.update(func(st *State) error {
		st.OrgsOn = true
		st.Orgs = map[string]*Org{"2": {Name: "Customers"}}
		st.Users["admin"] = &User{Admin: true}
		st.Users["viewer"] = &User{Modules: []string{"net"}, Dashboards: map[string]string{"*": "view"}}
		st.Users["editor"] = &User{Modules: []string{"net"}, Actions: []string{"net/edit"}, Dashboards: map[string]string{"*": "view"}}
		st.Users["outsider"] = &User{Dashboards: map[string]string{"*": "view"}}
		st.Users["bob"] = &User{NoMain: true, Orgs: map[int]*Membership{2: {Modules: []string{"*"}, Actions: []string{"*"}}}}
		for n := range st.Users {
			st.Logins[hashToken(n)] = &Login{User: n}
		}
		st.Instances["home"] = &Instance{Module: "net", Settings: map[string]string{}}
		st.Instances["other"] = &Instance{Module: "net", Settings: map[string]string{}}
		st.Instances["away"] = &Instance{Module: "net", Settings: map[string]string{}, Org: 2}
		st.Agents["pc"] = &AgentInfo{Token: hashToken("pc-token"), Modules: []string{"net"}}
		st.Dashboards["map"] = &Dashboard{Slug: "map", Name: "Map", Widgets: []*Widget{{ID: "m", Feed: "server/home", W: 6, H: 4}}}
		return nil
	})
	h := s.handler()
	return s, func(method, path, auth, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if tok, ok := strings.CutPrefix(auth, "Bearer "); ok {
			req.Header.Set("Authorization", "Bearer "+tok)
		} else if auth != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: auth})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, strings.TrimSpace(rec.Body.String())
	}
}

func TestRecordsManifest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ records, want string }{
		{`{"t": {"key": "id", "columns": {"id": "text", "n": "int", "on": "bool", "x": "real", "j": "json"}}}`, ""},
		{`{"t": {"key": "id", "write": "edit", "columns": {"id": "text"}}}`, ""},
		{`{"t": {"key": "key", "columns": {"key": "text"}}}`, ""},
		{`{"T": {"key": "id", "columns": {"id": "text"}}}`, "bad table name"},
		{`{"t": {"key": "id", "columns": {}}}`, "1 to 32 columns"},
		{`{"t": {"key": "id", "columns": {"id": "text", "n": "number"}}}`, "type must be text, int, real, bool or json"},
		{`{"t": {"key": "id", "columns": {"id": "int"}}}`, `"id" isn't a text column`},
		{`{"t": {"key": "id", "columns": {"name": "text"}}}`, `"id" isn't a text column`},
		{`{"t": {"key": "id", "columns": {"id": "text", "feed": "text"}}}`, "bad column name"},
		{`{"t": {"key": "id", "columns": {"id": "text", "key": "text"}}}`, "bad column name"},
		{`{"t": {"key": "id", "columns": {"id": "text", "Name": "text"}}}`, "bad column name"},
		{`{"t": {"key": "id", "write": "nope", "columns": {"id": "text"}}}`, `"nope" isn't one of the module's actions`},
	} {
		var m Manifest
		if err := json.Unmarshal([]byte(`{"actions": [{"name": "edit", "label": "Edit"}], "records": `+c.records+`}`), &m); err != nil {
			t.Fatal(err)
		}
		err := m.check("net")
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", c.records, err, c.want)
		}
	}
	var m Manifest
	cols := map[string]string{"id": "text"}
	for i := range 32 {
		cols[fmt.Sprint("c", i)] = "int"
	}
	m.Records = map[string]RecordTable{"t": {Key: "id", Columns: cols}}
	if err := m.check("net"); err == nil || !strings.Contains(err.Error(), "1 to 32 columns") {
		t.Errorf("33 columns: %v", err)
	}
	m.Records = map[string]RecordTable{}
	for i := range 11 {
		m.Records[fmt.Sprint("t", i)] = RecordTable{Key: "id", Columns: map[string]string{"id": "text"}}
	}
	if err := m.check("net"); err == nil || !strings.Contains(err.Error(), "more than 10 tables") {
		t.Errorf("11 tables: %v", err)
	}
}

// TestRecordsRule: the rows each feed keeps come with the rules' profile, also for rules saved before records.
func TestRecordsRule(t *testing.T) {
	t.Parallel()
	for b, want := range map[string]int{`{"rules": {"profile": "small", "maxRate": 1}}`: 5_000, `{"rules": {"profile": "cluster", "maxRecords": 7}}`: 7, `{}`: 50_000} {
		st, err := parseState([]byte(b))
		if err != nil || st.Rules.MaxRecords != want {
			t.Errorf("%s: %d %v, want %d", b, st.Rules.MaxRecords, err, want)
		}
	}
	r := defaultRules
	for n, ok := range map[int]bool{0: false, 1: true, 10_000_000: true, 10_000_001: false} {
		if r.MaxRecords = n; (r.check() == nil) != ok {
			t.Errorf("maxRecords %d: %v", n, r.check())
		}
	}
}

func TestRecordValues(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		v        any
		typ, out string
		bad      string
	}{
		{"a<b", "text", `"a<b"`, ""},
		{json.Number("12"), "int", "12", ""},
		{json.Number("12.0"), "int", "12", ""},
		{json.Number("12.5"), "int", "", "must be int"},
		{json.Number("1.50"), "real", "1.5", ""},
		{json.Number("NaN"), "real", "", "finite"},
		{true, "bool", "true", ""},
		{"true", "bool", "", "must be bool"},
		{map[string]any{"b": json.Number("1.50"), "a": "x"}, "json", `{"a":"x","b":1.50}`, ""},
		{strings.Repeat("x", 1025), "text", "", "over 1 KB"},
		{strings.Repeat("x", 9000), "json", "", "over 8 KB"},
		{json.Number("3"), "text", "", "must be text"},
	} {
		got, err := recordValue(c.v, c.typ)
		if c.bad != "" {
			if err == nil || !strings.Contains(err.Error(), c.bad) {
				t.Errorf("%v as %s: got %v %v, want an error with %q", c.v, c.typ, got, err, c.bad)
			}
			continue
		}
		if err != nil || got != c.out {
			t.Errorf("%v as %s: got %v %v, want %s", c.v, c.typ, got, err, c.out)
		}
	}
	if v, err := recordValue(nil, "json"); v != nil || err != nil {
		t.Errorf("null clears: %v %v", v, err)
	}
	// A column whose type changed reads only the values that fit the new one.
	for _, c := range []struct {
		raw, typ string
		ok       bool
	}{{"5", "real", true}, {"5", "int", true}, {"1.5", "int", false}, {"-2e3", "int", false}, {`"5"`, "int", false},
		{"5", "text", false}, {"true", "bool", true}, {"1", "bool", false}, {`{"a":1}`, "json", true}} {
		if fits(c.raw, c.typ) != c.ok {
			t.Errorf("fits(%s, %s) != %v", c.raw, c.typ, c.ok)
		}
	}
	if recordTable(true, strings.Repeat("m", 64), strings.Repeat("t", 64)) == recordTable(true, strings.Repeat("m", 64), strings.Repeat("t", 63)+"u") ||
		len(recordTable(true, strings.Repeat("m", 64), strings.Repeat("t", 64))) > 63 || recordTable(false, "net", "elements") != "_rec/net/elements" {
		t.Error("records tables' names are cut to 63 bytes, apart")
	}
}

func TestRecordsAPI(t *testing.T) {
	s, call := recordsRig(t)
	home := "Bearer " + s.sourceKey("home")
	want := func(method, path, auth, body string, code int, has string) string {
		t.Helper()
		got, b := call(method, "/api/feeds/"+path, auth, body)
		if got != code || !strings.Contains(b, has) {
			t.Errorf("%s %s as %.20s %.60s: got %d %s, want %d with %q", method, path, auth, body, got, b, code, has)
		}
		return b
	}

	// The module itself writes its own feed's records, merging what it sends into what's there.
	want("PUT", "server/home/records/elements/sw1", home, `{"kind": "switch", "name": "Core", "ip": "10.0.0.2", "info": {"ports": 24}, "hidden": false, "first": 3, "x": 1.5}`, 200,
		`"first":3,"hidden":false,"id":"sw1","info":{"ports":24},"ip":"10.0.0.2","kind":"switch","name":"Core","x":1.5`)
	want("PUT", "server/home/records/elements/sw1", home, `{"id": "sw1", "name": "Core switch", "ip": null}`, 200, `"name":"Core switch"`)
	b := want("GET", "server/home/records/elements/sw1", home, "", 200, `"kind":"switch"`)
	if strings.Contains(b, `"ip"`) {
		t.Errorf("null didn't clear ip: %s", b)
	}
	for _, c := range []struct{ body, has string }{
		{`{"x": "far"}`, `x must be real, not "far"`},
		{`{"first": 1.5}`, "first must be int"},
		{`{"colour": "red"}`, `unknown column "colour": the table has first, hidden, id, info, ip, kind, name, x`},
		{`{"id": "sw2"}`, "id is the key"},
		{`{"name": "` + strings.Repeat("x", 1025) + `"}`, "name is over 1 KB"},
		{`{"info": "` + strings.Repeat("x", 9000) + `"}`, "info is over 8 KB as JSON"},
		{`[1]`, "bad request"},
		{`{} {}`, "one JSON value only"},
	} {
		want("PUT", "server/home/records/elements/sw1", home, c.body, 400, c.has)
	}
	want("PUT", "server/home/records/elements/a%2Fb", home, `{}`, 200, `"id":"a/b"`) // a key with a slash, escaped in the path
	want("GET", "self/net/records/elements/a%2Fb", home, "", 200, `"id":"a/b"`)      // its own feed, as a run script names it
	want("GET", "self/probe/records/elements/a%2Fb", home, "", 404, "")
	want("PUT", "server/home/records/elements/a%00b", home, `{}`, 400, "without \\u0000")
	want("PUT", "server/home/records/elements/"+strings.Repeat("k", 1025), home, `{}`, 400, "a key is 1 to 1024 bytes")
	want("GET", "server/home/records/elements/nope", home, "", 404, `no record "nope"`)
	want("GET", "server/home/records/rooms", home, "", 404, `server/home has no records table "rooms"`)
	want("GET", "server/gone/records/elements", "admin", "", 404, "not found")

	// A batch: all of it or none.
	want("POST", "server/home/records/elements", home, `{"upsert": [{"id": "r1", "x": 1}, {"id": "r2", "x": "bad"}]}`, 400, "upsert[1]: x must be real")
	want("GET", "server/home/records/elements/r1", home, "", 404, "")
	want("POST", "server/home/records/elements", home, `{"upsert": [{"id": "r1", "kind": "ap", "x": 1}, {"id": "r2", "kind": "ap"}, {"id": "r3", "kind": "pc"}, {"name": "keyless"}]}`, 400, "upsert[3]: a row needs its key, id")
	want("POST", "server/home/records/elements", home, `{"upsert": [{"id": "r1", "kind": "ap", "x": 1}, {"id": "r2", "kind": "ap"}, {"id": "r3", "kind": "pc"}], "delete": ["a/b", "never"]}`, 200, `{"deleted":1,"upserted":3}`)
	want("POST", "server/home/records/elements", home, `{"upsert": [], "remove": ["x"]}`, 400, "unknown field")
	many := strings.Repeat(`"k",`, 1000)
	want("POST", "server/home/records/elements", home, `{"delete": [`+many+`"k"]}`, 400, "up to 1000 upserts and deletes")

	// Lists: in key order, page by page, filtered by columns' values.
	b = want("GET", "server/home/records/elements?limit=2", home, "", 200, `"next":"r2"`)
	var page struct {
		Rows []map[string]any
		Next *string
	}
	json.Unmarshal([]byte(b), &page)
	if len(page.Rows) != 2 || page.Rows[0]["id"] != "r1" || page.Rows[1]["id"] != "r2" {
		t.Errorf("first page: %s", b)
	}
	want("GET", "server/home/records/elements?limit=2&after=r2", home, "", 200, `"next":null`)
	b = want("GET", "server/home/records/elements?where=kind:ap", home, "", 200, `"next":null`)
	if json.Unmarshal([]byte(b), &page); len(page.Rows) != 2 {
		t.Errorf("where kind=ap: %s", b)
	}
	b = want("GET", "server/home/records/elements?where=kind:ap&where=x:1.0", home, "", 200, `"id":"r1"`)
	if json.Unmarshal([]byte(b), &page); len(page.Rows) != 1 {
		t.Errorf("where kind=ap and x=1: %s", b)
	}
	want("GET", "server/home/records/elements?where=id:r3", home, "", 200, `"kind":"pc"`)
	want("GET", "server/home/records/elements?where=info:{\"ports\":24}", home, "", 200, `"id":"sw1"`)
	want("GET", "server/home/records/elements?where=colour:red", home, "", 400, "where is column:value")
	want("GET", "server/home/records/elements?where=x:far", home, "", 400, `x must be real, not "far"`)
	want("GET", "server/home/records/elements?where=hidden:yes", home, "", 400, `hidden must be bool, not "yes"`)
	want("GET", "server/home/records/elements?after=a%00b", home, "", 400, "after is a key")
	want("GET", "server/home/records/elements?where=id:", home, "", 400, "a key is 1 to")
	want("GET", "server/home/records/elements?limit=5001", home, "", 400, "limit is 1 to 5000")
	want("GET", "server/home/records/elements?"+strings.Repeat("where=kind:a&", 9), home, "", 400, "up to 8 where")

	want("DELETE", "server/home/records/elements/r3", home, "", 204, "")
	want("DELETE", "server/home/records/elements/r3", home, "", 204, "")
	want("GET", "server/home/records/elements/r3", home, "", 404, "")

	// Who may: a source's key only its own feed; an agent's token its own copies; users as they may read the feed,
	// and write it with its table's write action; another organization's feed isn't there.
	other := "Bearer " + s.sourceKey("other")
	want("GET", "server/home/records/elements", other, "", 403, "not allowed")
	want("PUT", "server/home/records/elements/x", other, `{}`, 403, "not allowed")
	want("PUT", "pc/net/records/views/v1", "Bearer pc-token", `{"x": 2}`, 200, `"x":2`)
	want("GET", "self/net/records/views/v1", "Bearer pc-token", "", 200, `"x":2`)
	want("GET", "self/net/records/views/v1", "admin", "", 404, "")
	want("GET", "server/home/records/elements", "Bearer pc-token", "", 403, "")
	want("PUT", "server/home/records/views/v1", "Bearer "+s.internal, `{"x": 3}`, 200, `"x":3`)
	want("GET", "server/home/records/elements", "viewer", "", 200, `"id":"sw1"`)
	want("PUT", "server/home/records/elements/sw1", "viewer", `{"name": "mine"}`, 403, "not allowed to change these records")
	want("GET", "server/home/records/elements", "outsider", "", 403, "not allowed")
	want("PUT", "server/home/records/elements/sw1", "editor", `{"name": "Edge", "info": {"note": "`+strings.Repeat("n", 50)+`"}}`, 200, `"name":"Edge"`)
	want("PUT", "server/home/records/views/v2", "editor", `{"x": 1}`, 403, "not allowed to change") // views have no write action
	want("DELETE", "server/home/records/elements/sw1", "viewer", "", 403, "")
	want("GET", "server/home/records/elements", "bob", "", 404, "not found")
	want("PUT", "server/away/records/elements/e1", "bob", `{"name": "theirs"}`, 200, `"name":"theirs"`)
	want("GET", "server/away/records/elements", "editor", "", 404, "not found")
	want("PUT", "pc/net/records/elements/e1", "editor", `{"name": "pc's"}`, 200, `"name":"pc's"`)
	want("GET", "pc/other/records/elements", "admin", "", 404, "no records table") // a module the agent hasn't

	// Users' writes are audited, saying what changed (short values only); the module's own aren't.
	var whats []string
	for _, e := range s.auditEntries(20, "target = ?", "feed:server/home") {
		whats = append(whats, fmt.Sprintf("%s %v %s", e.User, e.OK, e.What))
	}
	got := strings.Join(whats, "\n")
	for _, w := range []string{
		"editor true Edited records of server/home: elements/sw1 (info changed, name=\"Edge\")",
		"editor false Edited records of server/home: views/v2",
		"viewer false Edited records of server/home: elements/sw1",
		"viewer false Edited records of server/home: deleted elements/sw1",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("the audit log lacks %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, "r1") || strings.Contains(got, "Core") || len(whats) != 4 {
		t.Errorf("the module's own writes were audited, or more:\n%s", got)
	}

	// The limit of rows per feed and table: new rows past it are refused, changes to rows there aren't.
	r := *s.rule()
	r.MaxRecords = 3
	s.rules.Store(&r)
	want("PUT", "server/home/records/elements/new", home, `{}`, 409, "over the limit of 3 records")
	want("POST", "server/home/records/elements", home, `{"upsert": [{"id": "n1"}], "delete": ["r1"]}`, 409, "over the limit")
	want("PUT", "server/home/records/elements/r1", home, `{"name": "still"}`, 200, `"name":"still"`)
	want("PUT", "server/other/records/elements/o1", other, `{}`, 200, "") // each feed has its own
	r.MaxRecords = 50_000
	s.rules.Store(&r)
}

func TestRecordsLive(t *testing.T) {
	s, call := recordsRig(t)
	home := "Bearer " + s.sourceKey("home")
	c := newClient(1 << 20)
	s.hub.subscribe(c, "\x00test", []*feed{s.hub.ensure("server/home", "net", false)}, nil)
	defer s.hub.unsubscribe(c)
	frames := func() string {
		q, _ := c.take()
		var out []string
		for _, f := range q {
			if strings.Contains(string(f), `"records"`) {
				out = append(out, strings.TrimSpace(string(f)))
			}
		}
		return strings.Join(out, " ")
	}
	frames()
	call("PUT", "/api/feeds/server/home/records/elements/sw1", home, `{"name": "a"}`)
	if got := frames(); got != `data: {"f":"server/home","m":"net","records":"elements"}` {
		t.Errorf("after a write: %q", got)
	}
	call("GET", "/api/feeds/server/home/records/elements", home, "")
	call("DELETE", "/api/feeds/server/home/records/elements/nope", home, "")
	call("PUT", "/api/feeds/server/home/records/elements/sw1", home, `{"x": "bad"}`)
	if got := frames(); got != "" {
		t.Errorf("reads, deleting nothing and failed writes changed nothing, but: %q", got)
	}
	if kept(s, "server/home") != "" {
		t.Errorf("the change was kept as a message: %s", kept(s, "server/home"))
	}

	// Another instance passing one on.
	rec := httptest.NewRecorder()
	s.postPeerRecords(rec, httptest.NewRequest("POST", "/api/cluster/records", strings.NewReader(`{"f": "server/home", "m": "net", "records": "views"}`)))
	if got := frames(); rec.Code != 200 || got != `data: {"f":"server/home","m":"net","records":"views"}` {
		t.Errorf("from a peer: %d %q", rec.Code, got)
	}
	s.postPeerRecords(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/cluster/records", strings.NewReader(`{"f": "server/home", "m": "net", "records": "a\"b"}`)))
	if got := frames(); got != "" {
		t.Errorf("a bad one from a peer: %q", got)
	}
}

func TestRecordsGone(t *testing.T) {
	s, call := recordsRig(t)
	put := func(feed, auth string) {
		t.Helper()
		if code, b := call("PUT", "/api/feeds/"+feed+"/records/elements/e1", auth, `{"name": "x"}`); code != 200 {
			t.Fatalf("%s: %d %s", feed, code, b)
		}
	}
	has := func(feed string) bool {
		code, b := call("GET", "/api/feeds/"+feed+"/records/elements", "Bearer "+s.internal, "")
		return code == 200 && strings.Contains(b, `"e1"`)
	}
	put("server/home", "Bearer "+s.internal)
	put("server/other", "Bearer "+s.internal)
	put("pc/net", "Bearer pc-token")
	if code, b := call("DELETE", "/api/instances/home", "admin", ""); code != 204 {
		t.Fatalf("removing home: %d %s", code, b)
	}
	s.st.update(func(st *State) error {
		st.Instances["home"] = &Instance{Module: "net", Settings: map[string]string{}}
		return nil
	})
	if has("server/home") || !has("server/other") {
		t.Error("removing a source removes its records, only its")
	}
	if code, b := call("DELETE", "/api/agents/pc", "admin", ""); code != 204 {
		t.Fatalf("removing pc: %d %s", code, b)
	}
	s.st.update(func(st *State) error {
		st.Agents["pc"] = &AgentInfo{Token: hashToken("pc-token"), Modules: []string{"net"}}
		return nil
	})
	if has("pc/net") || !has("server/other") {
		t.Error("removing an agent removes its records")
	}
	// Deleted by a provisioning file, or on another instance of a cluster.
	put("pc/net", "Bearer pc-token")
	s.st.update(func(st *State) error { delete(st.Agents, "pc"); return nil })
	s.stateChanged([]stateChange{{"agents", "pc"}})
	s.st.update(func(st *State) error {
		st.Agents["pc"] = &AgentInfo{Token: hashToken("pc-token"), Modules: []string{"net"}}
		return nil
	})
	if has("pc/net") {
		t.Error("an agent deleted elsewhere keeps its records")
	}
}

// TestRecordsAgentModuleGone: an agent that connects without a module it had loses that module's records.
func TestRecordsAgentModuleGone(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(s *State) { s.Agents["pc"].Modules = []string{"gone", "probe"} })
	db := g.s.recordsDB()
	rt := RecordTable{Key: "id", Columns: map[string]string{"id": "text"}}
	for _, feed := range []string{"pc/gone", "pc/probe"} {
		q, err := openRecords(db, "gone", "t", feed, rt, 10)
		if err == nil {
			_, err = q.batch([]recordUpsert{{"k", map[string]any{}}}, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	g.agent()
	g.wait("pc/probe", "connected", func(f feedState) bool { return f.Connected })
	within(t, "the agent's modules", func() bool {
		var mods []string
		g.s.st.view(func(st *State) { mods = st.Agents["pc"].Modules })
		return strings.Join(mods, ",") == "agent,probe"
	})
	var feeds []string
	rows, _ := db.Query(`SELECT feed FROM "_rec/gone/t" ORDER BY feed`)
	for rows.Next() {
		var f string
		rows.Scan(&f)
		feeds = append(feeds, f)
	}
	rows.Close()
	if strings.Join(feeds, ",") != "pc/probe" {
		t.Errorf("left: %v", feeds)
	}
}

func TestRecordsDashboard(t *testing.T) {
	s, call := recordsRig(t)
	call("PUT", "/api/feeds/server/home/records/elements/sw1", "Bearer "+s.internal, `{"name": "Core switch"}`)
	for user, want := range map[string]string{"editor": `"writes":{"net":["elements"]}`, "viewer": "", "admin": `"writes":{"net":["elements"]}`} {
		_, b := call("GET", "/api/dashboards/map", user, "")
		if want != "" && !strings.Contains(b, want) || want == "" && strings.Contains(b, `"writes"`) {
			t.Errorf("%s: %s", user, b)
		}
	}
	// A snapshot holds the rows its cards' layouts read, and nothing to write.
	code, b := call("POST", "/api/dashboards/map/snapshots", "admin", `{"from": 1, "to": 2}`)
	var made struct{ Key string }
	if code != 200 || json.Unmarshal([]byte(b), &made) != nil {
		t.Fatalf("snapshot: %d %s", code, b)
	}
	_, b = call("GET", "/api/snapshots/"+made.Key, "", "")
	var sn snapshot
	json.Unmarshal([]byte(b), &sn)
	if got := string(sn.Records["server/home"]["elements"]); !strings.Contains(got, `"name":"Core switch"`) || strings.Contains(b, `"writes"`) {
		t.Errorf("snapshot records %q in %s", got, b)
	}
	// and so does a report drawn from it.
	var bv boardView
	json.Unmarshal(sn.Dashboard, &bv)
	els := moduleCard(&sn, &bv, bv.Widgets[0], nil, nil)
	if len(els) != 1 || els[0].kind != "table" || !strings.Contains(fmt.Sprint(elemTree(els[0])), "Core switch") {
		t.Errorf("report card: %v", elemTree(els[0]))
	}
}

// TestRecordsBackup: a backup holds the records, and restoring it brings them back, also from PostgreSQL.
func TestRecordsBackup(t *testing.T) {
	s, rig := recordsRig(t)
	call := func(method, path, _, body string) (int, string) { return rig(method, path, "Bearer "+s.internal, body) }
	call("PUT", "/api/feeds/server/home/records/elements/sw1", s.internal, `{"name": "kept", "info": {"a": [1, 2]}}`)
	call("PUT", "/api/feeds/server/home/records/views/v1", s.internal, `{"x": 1}`)
	bk, err := s.backup("manual")
	if err != nil {
		t.Fatal(err)
	}
	call("PUT", "/api/feeds/server/home/records/elements/sw1", s.internal, `{"name": "changed"}`)
	call("PUT", "/api/feeds/server/home/records/elements/sw2", s.internal, `{"name": "new"}`)
	call("DELETE", "/api/feeds/server/home/records/views/v1", s.internal, "")
	if err := s.restore(filepath.Join(s.backupDir(), bk.Name), false); err != nil {
		t.Fatal(err)
	}
	_, b := call("GET", "/api/feeds/server/home/records/elements", s.internal, "")
	if !strings.Contains(b, `"info":{"a":[1,2]}`) || !strings.Contains(b, `"name":"kept"`) || strings.Contains(b, "sw2") {
		t.Errorf("restored elements: %s", b)
	}
	if _, b = call("GET", "/api/feeds/server/home/records/views/v1", s.internal, ""); !strings.Contains(b, `"x":1`) {
		t.Errorf("restored views: %s", b)
	}
}

func TestPGRecords(t *testing.T) {
	for name, test := range map[string]func(*testing.T){"api": TestRecordsAPI, "live": TestRecordsLive, "gone": TestRecordsGone,
		"dashboard": TestRecordsDashboard, "backup": TestRecordsBackup} {
		t.Run(name, func(t *testing.T) {
			testPG = pgURL(t)
			defer func() { testPG = "" }()
			test(t)
		})
	}
}

// TestRecordsModuleTest: unidash module test answers a module's records calls, for its own feed.
func TestRecordsModuleTest(t *testing.T) {
	t.Parallel()
	var m Manifest
	json.Unmarshal([]byte(netJSON), &m)
	m.check("net")
	a, err := startFakeAPI(&Module{ID: "net", Manifest: m}, "server/net")
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	for _, c := range []struct {
		method, path, body string
		code               int
		has                string
	}{
		{"PUT", "/api/feeds/server/net/records/elements/sw1", `{"name": "Core"}`, 200, `"name":"Core"`},
		{"POST", "/api/feeds/server/net/records/views", `{"upsert": [{"id": "v", "x": 1}]}`, 200, `"upserted":1`},
		{"GET", "/api/feeds/server/net/records/elements", "", 200, `"rows":[{"id":"sw1","name":"Core"}]`},
		{"GET", "/api/feeds/self/net/records/elements/sw1", "", 200, `"name":"Core"`},
		{"GET", "/api/feeds/server/net/records/rooms", "", 404, "no records table"},
		{"GET", "/api/feeds/desk/net/records/elements", "", 404, "only this module's own feed"},
	} {
		req, _ := http.NewRequest(c.method, a.url+c.path, strings.NewReader(c.body))
		req.Header.Set("Authorization", "Bearer "+a.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.code || !strings.Contains(string(b), c.has) {
			t.Errorf("%s %s: %d %s", c.method, c.path, resp.StatusCode, b)
		}
	}
}

// TestRecordsModuleCheck: module check says which records spec is wrong, and warns about a layout reading a table
// the module doesn't declare.
func TestRecordsModuleCheck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	good := writeModule(t, dir, "net", strings.Replace(netJSON, `"layout": [`, `"capabilities": ["control"], "version": "1", "layout": [{"element": "list", "rows": "records:views", "item": {"label": "{id}"}},`, 1))
	if _, issues := checkModule(good, true); len(issues) > 0 {
		t.Errorf("a good module: %v", issues)
	}
	bad := writeModule(t, dir, "bad", `{"api": 1, "records": {"t": {"key": "id", "write": "edit", "columns": {"id": "text", "n": "number"}}},
		"layout": [{"element": "table", "rows": "records:rooms", "columns": [{"key": "id"}]}]}`)
	_, issues := checkModule(bad, true)
	for _, want := range []struct {
		key, what string
		warn      bool
	}{
		{"records.t.columns.n", "type must be text, int, real, bool or json", false},
		{"records.t.write", `"edit" isn't one of the module's actions`, false},
		{"layout[0]", "reads records:rooms, which isn't one of the module's records tables", true},
	} {
		if !has(issues, "module.json", want.key, want.what, want.warn) {
			t.Errorf("no %s %q (warn %v) in:\n%v", want.key, want.what, want.warn, issues)
		}
	}
}

// TestClusterRecordsChanged: a change of records taken on one instance reaches the feed's followers on the others.
func TestClusterRecordsChanged(t *testing.T) {
	fastGossip(t)
	a := newNode(t, "a", nodeOpts{})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}})
	meet(t, a, b)
	c := newClient(1 << 20)
	b.s.hub.subscribe(c, "\x00test", []*feed{b.s.hub.ensure("server/home", "net", false)}, nil)
	defer b.s.hub.unsubscribe(c)
	a.s.recordsChanged("server/home", "net", "elements")
	waitForT(t, "b's follower to hear of it", func() bool {
		q, _ := c.take()
		for _, f := range q {
			if strings.Contains(string(f), `{"f":"server/home","m":"net","records":"elements"}`) {
				return true
			}
		}
		return false
	})
}
