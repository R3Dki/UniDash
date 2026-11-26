package unidash

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// schedJSON is the scheduler module's records, as its module.json declares them.
const schedJSON = `{"api": 1, "name": "Scheduler", "runs": ["server"],
	"actions": [{"name": "run", "label": "Run now"}, {"name": "edit-rules", "label": "Edit rules", "hidden": true},
		{"name": "edit-alerting", "label": "Edit alerting", "hidden": true}, {"name": "silence", "label": "Silence", "hidden": true}],
	"records": {
		"rules": {"key": "id", "write": "edit-rules", "columns": {"id": "text", "order": "real", "name": "text", "enabled": "bool", "when": "json", "if": "json", "do": "json", "cooldown": "text", "catch_up": "text"}},
		"routes": {"key": "id", "write": "edit-alerting", "columns": {"id": "text", "order": "real", "match": "json", "send": "text", "chain": "text", "channels": "text", "continue": "bool", "group_by": "json", "group_wait": "text", "group_interval": "text", "repeat": "text"}},
		"silences": {"key": "id", "write": "silence", "columns": {"id": "text", "match": "json", "until": "text", "comment": "text", "by": "text"}},
		"quiet": {"key": "id", "write": "edit-alerting", "columns": {"id": "text", "from": "text", "to": "text", "days": "json", "except": "json"}}
	},
	"forms": {"silence": {"table": "silences", "fields": [{"key": "match", "type": "matchers"}, {"key": "until", "type": "datetime"}]}}}`

const schedSettingText = `{"rules": [
	{"id": "lights", "name": "Lights off", "when": {"week": {"mon": ["23:30"]}}, "do": [{"press": "server/lights", "button": "off"}], "catchUp": "1h"},
	{"name": "Errors", "when": {"query": "sum(rate({module=\"logs\"}[5m]))", "op": ">", "value": 1}, "do": [{"notify": "{{.value}} errors", "send": "route", "tone": "bad"}]}],
	"routes": [{"match": {"severity": "critical"}, "send": "server/pager", "continue": true}, {"send": "server/mail", "groupBy": ["unit"], "groupWait": "30s"}],
	"silences": [{"id": "s1", "match": {"unit": "nginx"}, "until": "2026-11-20T08:00", "by": "tony"}],
	"quiet": [{"from": "22:00", "to": "07:00", "except": {"severity": "critical"}}]}`

func TestSchedRowsAndBack(t *testing.T) {
	t.Parallel()
	rows, err := schedRows(schedSettingText)
	if err != nil {
		t.Fatal(err)
	}
	if r := rows["rules"]; len(r) != 2 || r[0]["id"] != "lights" || r[1]["id"] != "r2" || r[0]["catch_up"] != "1h" || r[1]["order"] != json.Number("2") {
		t.Fatalf("rules: %v", r)
	}
	if r := rows["routes"]; len(r) != 2 || r[1]["group_by"] == nil || r[1]["group_wait"] != "30s" || r[0]["id"] != "route1" {
		t.Errorf("routes: %v", r)
	}
	if rows["quiet"][0]["id"] != "q1" || rows["silences"][0]["id"] != "s1" {
		t.Errorf("ids: %v %v", rows["quiet"], rows["silences"])
	}
	// as the API gives them back, in key order; a route made later, without an order, goes last
	rows["routes"] = append([]map[string]any{{"id": "a-new", "send": "server/late"}}, rows["routes"]...)
	slices.Reverse(rows["rules"])
	rules, al, err := parseSetting(schedSetting(rows), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 || rules[0].ID != "lights" || rules[0].problem != "" || rules[1].problem != "" || rules[0].catchUp != time.Hour {
		t.Fatalf("rules back: %+v / %+v", rules[0], rules[1])
	}
	if len(al.routes) != 3 || al.routes[0].Send != "server/pager" || al.routes[2].Send != "server/late" || len(al.problems) > 0 {
		t.Errorf("routes back: %+v %q", al.routes, al.problems)
	}
	if len(al.silences) != 1 || len(al.quiet) != 1 {
		t.Errorf("silences and quiet back: %+v %+v", al.silences, al.quiet)
	}

	old, err := schedRows("every 30m: press server/desk wake\nnonsense here")
	if err != nil || len(old["rules"]) != 2 || old["rules"][1]["name"] != "nonsense here" || old["rules"][0]["when"] == nil {
		t.Errorf("the old format: %v %v", old, err)
	}
	if _, err := schedRows(`{"rules": 3}`); err == nil {
		t.Error(`"rules" that isn't a list`)
	}
}

func TestNaturalCompare(t *testing.T) {
	t.Parallel()
	list := []string{"r10", "r2", "rmhx1", "r1", "a", "r02"}
	slices.SortFunc(list, naturalCompare)
	if want := []string{"a", "r1", "r2", "r02", "r10", "rmhx1"}; !slices.Equal(list, want) && !slices.Equal(list, []string{"a", "r1", "r02", "r2", "r10", "rmhx1"}) {
		t.Errorf("got %v", list)
	}
}

func TestStaleSilences(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	rows := []map[string]any{{"id": "old", "until": "2026-11-18T08:00"}, {"id": "day", "until": "2026-11-19"}, {"id": "recent", "until": "2026-11-20T08:00"}, {"id": "bad", "until": "soon"}}
	if got := staleSilences(rows, now, time.UTC); !slices.Equal(got, []string{"old"}) {
		t.Errorf("got %v", got)
	}
}

// TestApplyRules: rules read again keep what didn't change as it was, a changed one keeps its state, a new one makes
// up no missed run, and routes change with them.
func TestApplyRules(t *testing.T) {
	t.Parallel()
	s := newScheduler("", "", "", time.UTC, &strings.Builder{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // nothing to follow live here
	s.ctx = ctx
	first := `{"rules": [{"id": "a", "when": {"every": {"n": 1, "unit": "hour"}}, "do": [{"wait": "1s"}]},
		{"id": "b", "when": {"every": {"n": 1, "unit": "day", "at": ["08:00"]}}, "do": [{"wait": "1s"}]}], "routes": [{"send": "server/a"}]}`
	s.applyRules(first, true)
	a, b := s.byID["a"], s.byID["b"]
	a.st.Paused, b.st.Paused = true, true
	second := `{"rules": [{"id": "a", "when": {"every": {"n": 1, "unit": "hour"}}, "do": [{"wait": "1s"}]},
		{"id": "b", "when": {"every": {"n": 2, "unit": "day", "at": ["08:00"]}}, "do": [{"wait": "1s"}]},
		{"id": "c", "when": {"every": {"n": 1, "unit": "day"}}, "do": [{"wait": "1s"}]}], "routes": [{"send": "server/b"}, {"send": "server/c"}]}`
	s.applyRules(second, false)
	switch {
	case s.byID["a"] != a:
		t.Error("an unchanged rule is made again")
	case s.byID["b"] == b || !s.byID["b"].st.Paused || s.byID["b"].sched == nil || s.byID["b"].next.IsZero():
		t.Errorf("a changed rule: %+v", s.byID["b"])
	case !s.byID["c"].caughtUp || s.byID["c"].from != "records":
		t.Errorf("a new rule: %+v", s.byID["c"])
	case len(s.alerting().routes) != 2 || s.alerting().routes[0].Send != "server/b":
		t.Errorf("routes: %+v", s.alerting().routes)
	}
	s.setting = `[{"id": "slo-x-fast", "when": {"query": "sum(rate({a=\"b\"}[5m]))", "op": ">", "value": 1}, "do": [{"notify": "x"}]}, {"id": "a", "when": {"once": "2030-01-01T00:00"}, "do": [{"wait": "1s"}]}]`
	s.applyRules(second, false)
	if r := s.byID["slo-x-fast"]; r == nil || r.from != "slo" {
		t.Errorf("an SLO's rule: %+v", r)
	}
	if n := slices.IndexFunc(s.rules, func(r *rule) bool { return r.ID == "a" && r.from == "setting" }); n < 0 || !strings.Contains(s.rules[n].problem, "another rule has the id") {
		t.Errorf("the setting's rule with a records rule's id: %v", n)
	}
}

func TestFlatAlerts(t *testing.T) {
	t.Parallel()
	a := &alert{Labels: map[string]string{"unit": "nginx"}, State: "firing", Value: 2}
	nd := &alert{Labels: map[string]string{}, State: "firing", NoData: true}
	out := flatAlerts([]ruleView{{ID: "r1", Name: "Errors", Severity: "critical", From: "records", Alerts: []alertView{{alert: a, Silenced: "s1"}, {alert: nd}}}})
	if len(out) != 2 || out[0]["severity"] != "critical" || out[0]["silenced"] != "s1" || out[1]["value"] != "no data" {
		t.Fatalf("got %v", out)
	}
	if m := out[0]["match"].(map[string]string); m["rule"] != "r1" || m["unit"] != "nginx" {
		t.Errorf("match: %v", m)
	}
	if alertID(a) == alertID(nd) || alertID(a) != out[0]["id"] || len(alertID(a)) != 12 {
		t.Errorf("ids: %s %s", alertID(a), alertID(nd))
	}
}

// schedRig is a server with the scheduler's records: source sched in organization 1, whose limit of alert rules is 2.
func schedRig(t *testing.T) (*Server, *Module, func(method, path, body string) int) {
	t.Helper()
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.lock.Close() })
	usePGForTest(t, st)
	var m Manifest
	if err := json.Unmarshal([]byte(schedJSON), &m); err != nil {
		t.Fatal(err)
	}
	if err := m.check("scheduler"); err != nil {
		t.Fatal(err)
	}
	mod := &Module{ID: "scheduler", Manifest: m}
	s := newServer(t.Context(), st, map[string]*Module{"scheduler": mod}, "")
	s.openLogDB()
	t.Cleanup(s.closeLogDB)
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Logins[hashToken("admin")] = &Login{User: "admin"}
		st.Instances["sched"] = &Instance{Module: "scheduler", Settings: map[string]string{"rules": schedSettingText}}
		st.Orgs = map[string]*Org{"1": {Name: "Main"}}
		st.Orgs["1"].Limits.AlertRules = 2
		return nil
	})
	h := s.handler()
	return s, mod, func(method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session", Value: "admin"})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
}

// TestSchedMigrate: a rules setting becomes rows of the source's records, the setting goes, and the rows count
// against the organization's limit of alert rules, as a write past it is refused.
func TestSchedMigrate(t *testing.T) {
	t.Parallel()
	s, mod, call := schedRig(t)
	var settings map[string]string
	s.st.view(func(st *State) { settings = st.Instances["sched"].Settings })
	left := s.schedMigrate("sched", settings, mod)
	if _, ok := left["rules"]; ok {
		t.Error("the setting is still given")
	}
	s.st.view(func(st *State) {
		if _, ok := st.Instances["sched"].Settings["rules"]; ok {
			t.Error("the setting is still kept")
		}
	})
	if n := s.schedRuleRows("server/sched"); n != 2 {
		t.Fatalf("%d rules rows", n)
	}
	q, err := openRecords(s.recordsDB(), schedModule, "routes", "server/sched", mod.Records["routes"], 100)
	if err != nil {
		t.Fatal(err)
	}
	if rows, _, err := q.list(10, "", nil); err != nil || len(rows) != 2 {
		t.Errorf("routes: %v %v", rows, err)
	}
	if again := s.schedMigrate("sched", map[string]string{"rules": "{not json"}, mod); again["rules"] != "{not json" {
		t.Error("a setting it can't read must stay")
	}
	var used int
	s.st.view(func(st *State) { used = alertRules(st, 1, s.schedRuleRows) })
	if used != 2 {
		t.Errorf("counted %d alert rules", used)
	}
	if code := call("PUT", "/api/feeds/server/sched/records/rules/third", `{"name": "one too many"}`); code != http.StatusConflict {
		t.Errorf("a third rule past the limit of 2: %d", code)
	}
	if code := call("PUT", "/api/feeds/server/sched/records/rules/lights", `{"name": "Lights off now"}`); code != http.StatusOK {
		t.Errorf("changing a rule it has: %d", code)
	}
	if code := call("POST", "/api/feeds/server/sched/records/rules", `{"upsert": [{"id": "lights", "enabled": false}, {"id": "new", "name": "x"}]}`); code != http.StatusConflict {
		t.Errorf("a batch adding one past the limit: %d", code)
	}
	if code := call("PUT", "/api/feeds/server/sched/records/silences/s9", `{"match": {"unit": "x"}, "until": "2030-01-01T00:00"}`); code != http.StatusOK {
		t.Errorf("silences don't count: %d", code)
	}
}

func TestCheckForm(t *testing.T) {
	t.Parallel()
	var m Manifest
	if err := json.Unmarshal([]byte(schedJSON), &m); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ form, want string }{
		{`{"table": "silences", "fields": [{"key": "match", "type": "matchers"}]}`, ""},
		{`{"table": "nope", "fields": [{"key": "match", "type": "matchers"}]}`, `"nope" isn't one of the module's records tables`},
		{`{"table": "silences", "fields": [{"key": "colour", "type": "text"}]}`, `"colour" isn't a column of silences`},
		{`{"table": "silences", "fields": [{"key": "id", "type": "text"}]}`, `"id" isn't a column of silences it may write`},
		{`{"table": "silences", "fields": [{"key": "match", "type": "slider"}]}`, `"slider" isn't a kind of field`},
		{`{"table": "silences", "fields": [{"type": "text"}]}`, "a text field needs a key"},
		{`{"table": "silences", "fields": [{"key": "match", "type": "ref", "ref": "x"}]}`, `"x" isn't one of the form's defs`},
		{`{"table": "silences", "fields": [{"key": "until", "type": "choice", "variants": []}]}`, "a choice needs variants"},
		{`{"table": "silences", "fields": [{"type": "choice", "variants": [{"key": "by", "label": "By"}, {"key": "nope"}]}]}`, `"nope" isn't a column`},
		{`{"table": "silences", "fields": [{"key": "match", "type": "select", "from": "everything"}]}`, "feeds, actions or chains"},
	} {
		mm := m
		var f Form
		if err := json.Unmarshal([]byte(c.form), &f); err != nil {
			t.Fatal(err)
		}
		mm.Forms = map[string]Form{"f": f}
		err := mm.check("scheduler")
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", c.form, err, c.want)
		}
	}
}
