package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHistorySettings(t *testing.T) {
	a := stat{10, 10, 10, 1}
	a.add(stat{20, 15, 30, 3})
	if a != (stat{17.5, 10, 30, 4}) {
		t.Errorf("weighted average: %v", a)
	}
	h := defaultHistory
	raw30, never := int64(30*day), int64(0)
	h.Rules = map[string]HistoryRule{"logs": {Raw: &raw30}, "desk/logs": {Delete: &never, Off: true}}
	if raw, del, off := h.of("desk/logs", "logs"); raw != raw30 || del != 0 || !off {
		t.Errorf("the feed rule adds to the module rule: %v %v %v", raw, del, off)
	}
	if raw, del, off := h.of("pc/logs", "logs"); raw != raw30 || del != 730*day || off {
		t.Errorf("module rule only: %v %v %v", raw, del, off)
	}
	if e := h.stageFor(100 * day); e != 3600 {
		t.Errorf("100 days old is in the hourly stage: %d", e)
	}
	bad := HistorySettings{Raw: day, Stages: []HistoryStage{{7 * day, 3600}, {90 * day, 300}}}
	if bad.check() == nil {
		t.Error("stages must grow")
	}
}

func TestHistoryCompaction(t *testing.T) {
	s := newTestServer(t)
	raw30, del5 := int64(30*day), int64(5*day)
	s.st.update(func(st *State) error {
		st.History.Rules = map[string]HistoryRule{"logs": {Raw: &raw30}, "pc/system": {Delete: &del5}}
		return nil
	})
	s.openLogDB()
	defer s.closeLogDB()
	define(t, s, "system", Manifest{Table: Columns{"cpu": "real"}})
	define(t, s, "logs", Manifest{Table: Columns{"MESSAGE": "text"}})
	define(t, s, "weather", Manifest{Table: Columns{"temp": "int", "sky": "text"}, Tables: map[string]Columns{"daily": {"max": "real"}}})
	now := time.Now().Unix()
	now -= now % 300 // so readings a minute apart share a 5-minute bucket
	ten, one := int64(10*day), int64(day)
	insert(t, s, now, ten, "desk/system", "system", `{"cpu":10}`)
	insert(t, s, now, ten-60, "desk/system", "system", `{"cpu":30}`)
	insert(t, s, now, ten, "desk/logs", "logs", `{"MESSAGE":"kept 30 days"}`)
	insert(t, s, now, ten, "desk/weather", "weather", `{"temp":20,"sky":"sunny"}`) // text and a number
	insert(t, s, now, ten, "desk/weather", "weather", `{"table":"daily","max":24.5}`)
	insert(t, s, now, ten, "pc/system", "system", `{"cpu":99}`)
	insert(t, s, now, one, "desk/system", "system", `{"cpu":50}`)

	if err := s.compactHistory(now); err != nil {
		t.Fatal(err)
	}
	left := fmt.Sprint(count(t, s, "SELECT count(*) FROM logs"), count(t, s, "SELECT count(*) FROM weather"),
		count(t, s, `SELECT count(*) FROM "weather/daily"`), count(t, s, "SELECT count(*) FROM system WHERE cpu = 50"),
		count(t, s, "SELECT count(*) FROM system"))
	if left != "1 0 0 1 1" {
		t.Errorf("want only the log line kept 30 days and the day-old reading left (logs, weather, daily, cpu 50, system): %s", left)
	}
	points := func(where string, args ...any) map[string]stat {
		out := map[string]stat{}
		rows, err := s.hub.db.Load().hist.Query("SELECT feed, field, every, t, avg, min, max, n FROM _points WHERE "+where, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var feed, field string
			var every, at int64
			var v stat
			rows.Scan(&feed, &field, &every, &at, &v[0], &v[1], &v[2], &v[3])
			out[fmt.Sprintf("%s %s %d %d", feed, field, every, now-at)] = v
		}
		return out
	}
	want := map[string]stat{
		fmt.Sprintf("desk/system cpu 300 %d", ten):        {20, 10, 30, 2}, // average, min, max and count
		fmt.Sprintf("desk/weather temp 300 %d", ten):      {20, 20, 20, 1}, // the number of a mixed message; its text goes
		fmt.Sprintf("desk/weather daily/max 300 %d", ten): {24.5, 24.5, 24.5, 1},
	}
	if got := points("true"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("points:\n got %v\nwant %v", got, want)
	}

	// 100 days on, the points move to the hourly stage; past pc/system's 5 days, its points go.
	hundred := now - 100*day
	_, err := s.hub.db.Load().hist.Exec(`INSERT INTO _points VALUES ('desk/system', 'cpu', 300, ?1, 10, 5, 20, 4),
		('desk/system', 'cpu', 300, ?1 + 300, 30, 25, 40, 4), ('pc/system', 'cpu', 300, ?1, 1, 1, 1, 1)`, hundred)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.compactHistory(now); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "SELECT count(*) FROM _points WHERE t < ? AND (every = 300 OR feed = 'pc/system')", now-90*day); n != 0 {
		t.Errorf("%d points should have moved on or gone", n)
	}
	var n, avg float64
	s.hub.db.Load().hist.QueryRow("SELECT sum(n), sum(avg * n) / sum(n) FROM _points WHERE every = 3600 AND feed = 'desk/system'").Scan(&n, &avg)
	if n != 8 || avg != 20 {
		t.Errorf("hourly points should keep the readings' count and average: n %v avg %v", n, avg)
	}

	// The API: raw and compressed together, in buckets, only the fields asked for.
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Logins[hashToken("sess")] = &Login{User: "admin"}
		return nil
	})
	get := func(q string) (int, string) {
		req, _ := http.NewRequest("GET", ts.URL+"/api/history?"+q, nil)
		req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, body := get(fmt.Sprintf("feed=desk/system&from=%d&to=%d&points=2&fields=cpu", now-11*day, now))
	var h struct {
		Fields []string
		Points []point
	}
	json.Unmarshal([]byte(body), &h)
	if code != 200 || len(h.Fields) != 1 || len(h.Points) != 2 || h.Points[0].V["cpu"] != (stat{20, 10, 30, 2}) || h.Points[1].V["cpu"] != (stat{50, 50, 50, 1}) {
		t.Errorf("history: %d %s", code, body)
	}
	if code, _ := get("feed=*/system"); code != 400 {
		t.Errorf("history needs one feed: %d", code)
	}
}

func TestHistoryOff(t *testing.T) {
	s := newTestServer(t)
	s.openLogDB()
	defer s.closeLogDB()
	s.st.update(func(st *State) error { st.History.Rules = map[string]HistoryRule{"chatty": {Off: true}}; return nil })
	s.hub.noHistory.Store(s.noHistory())
	define(t, s, "chatty", Manifest{Table: Columns{"n": "int"}})
	define(t, s, "system", Manifest{Table: Columns{"n": "int"}})
	f := s.hub.ensure("pc/chatty", "chatty", false)
	g := s.hub.ensure("pc/system", "system", false)
	s.hub.publish(f, []byte(`{"n":1}`))
	s.hub.publish(g, []byte(`{"n":2}`))
	s.hub.db.Load().flush()
	if count(t, s, "SELECT count(*) FROM chatty") != 0 || count(t, s, "SELECT count(*) FROM system") != 1 {
		t.Error("a module turned off isn't saved, others are")
	}
}

// TestHistoryOrgs: an organization's admins give it history settings of its own, which apply to its feeds only:
// keeping, compressing, deleting and not saving them.
func TestHistoryOrgs(t *testing.T) {
	s, do := orgsRig(t)
	d := int64(day)
	s.st.update(func(st *State) error {
		st.History.Rules = map[string]HistoryRule{"pc1/logs": {Logs: &d}, "weather": {Raw: &d}}
		return nil
	})
	if code, b := do("GET", "/api/org/history", "bob", ""); code != 200 || !strings.Contains(b, `"own":false`) ||
		!strings.Contains(b, `"weather"`) || strings.Contains(b, "pc1/logs") {
		t.Errorf("organization 2's settings before it has its own, without 1's feeds: %d %s", code, b)
	}
	own := `{"raw":86400,"stages":[{"after":86400,"every":300}],"delete":259200,"logs":86400,"rules":{%s}}`
	for _, c := range []struct {
		who, rules string
		want       int
	}{
		{"alice", ``, 403},
		{"bob", `"pc1/system":{"raw":0}`, 400}, // organization 1's feed
		{"bob", `"chatty":{"off":true},"pc2/system":{"raw":86400}`, 204},
	} {
		if code, b := do("PUT", "/api/org/history", c.who, fmt.Sprintf(own, c.rules)); code != c.want {
			t.Errorf("%s setting {%s}: %d %s, want %d", c.who, c.rules, code, b, c.want)
		}
	}
	do("PUT", "/api/orgs/2", "admin", `{"name":"Customers"}`) // editing the organization keeps them
	if _, b := do("GET", "/api/org/history", "bob", ""); !strings.Contains(b, `"own":true`) || !strings.Contains(b, "chatty") {
		t.Errorf("organization 2's own settings: %s", b)
	}
	if _, b := do("GET", "/api/org/history", "dave", ""); !strings.Contains(b, `"own":false`) || !strings.Contains(b, "pc1/logs") {
		t.Errorf("organization 1 keeps the server's: %s", b)
	}

	// Annotations go after their organization's Delete time: 3 days for organization 2, the server's 730 for 1.
	adb, err := s.annotationDB()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Unix()
	for _, org := range []any{nil, 2} {
		if _, err := adb.Exec(`INSERT INTO _annotations (t, text, tags, "user", org) VALUES (?, 'old', '[]', 'x', ?)`, (at-5*day)*1e9, org); err != nil {
			t.Fatal(err)
		}
	}
	s.pruneAnnotations(at)
	var left []string
	rows, _ := adb.Query(`SELECT coalesce(org, 1) FROM _annotations WHERE text = 'old'`)
	for rows.Next() {
		var o string
		rows.Scan(&o)
		left = append(left, o)
	}
	rows.Close()
	if strings.Join(left, ",") != "1" {
		t.Errorf("annotations left by organization: %v, want organization 1's only", left)
	}
	if _, b := do("GET", "/api/history/settings", "admin", ""); strings.Contains(b, "chatty") || !strings.Contains(b, `"raw":604800`) {
		t.Errorf("the server's settings stay: %s", b)
	}

	define(t, s, "system", Manifest{Table: Columns{"cpu": "real"}})
	now := time.Now().Unix()
	now -= now % 300
	insert(t, s, now, 2*day, "pc1/system", "system", `{"cpu":1}`) // the server's: as received for 7 days
	insert(t, s, now, 2*day, "pc2/system", "system", `{"cpu":2}`) // 2's: a point after a day
	insert(t, s, now, 5*day, "pc2/system", "system", `{"cpu":3}`) // and gone after 3
	if _, err := s.hub.db.Load().hist.Exec("INSERT INTO _points VALUES ('pc1/system', 'cpu', 300, ?, 1, 1, 1, 1)", now-100*day); err != nil {
		t.Fatal(err)
	}
	if err := s.compactHistory(now); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(count(t, s, "SELECT count(*) FROM system WHERE feed = 'pc1/system'"), count(t, s, "SELECT count(*) FROM system WHERE feed = 'pc2/system'"),
		count(t, s, "SELECT count(*) FROM _points WHERE feed = 'pc2/system' AND every = 300"), count(t, s, "SELECT count(*) FROM _points WHERE feed = 'pc1/system' AND every = 3600"))
	if got != "1 0 1 1" {
		t.Errorf("rows of 1 and 2, 2's points, 1's point in the server's hourly stage: %s, want 1 0 1 1", got)
	}

	define(t, s, "chatty", Manifest{Table: Columns{"n": "int"}})
	publish := func() string {
		for _, id := range []string{"pc1/chatty", "pc2/chatty"} {
			s.hub.publish(s.hub.ensure(id, "chatty", false), []byte(`{"n":1}`))
		}
		s.hub.db.Load().flush()
		return fmt.Sprint(count(t, s, "SELECT count(*) FROM chatty WHERE feed = 'pc1/chatty'"), count(t, s, "SELECT count(*) FROM chatty WHERE feed = 'pc2/chatty'"))
	}
	if got := publish(); got != "1 0" {
		t.Errorf("2 doesn't save chatty, 1 does: %s", got)
	}
	if code, _ := do("DELETE", "/api/org/history", "bob", ""); code != 204 {
		t.Errorf("back to the server's: %d", code)
	}
	if got := publish(); got != "2 1" {
		t.Errorf("following the server's again, 2 saves chatty: %s", got)
	}
}

// TestOrgLogRetention: each organization's log lines, its pushed ones too, go when the settings it follows say.
func TestOrgLogRetention(t *testing.T) {
	s, do := orgsRig(t)
	if code, b := do("PUT", "/api/org/history", "bob", `{"raw":86400,"stages":[],"delete":0,"logs":86400,"rules":{}}`); code != 204 {
		t.Fatalf("organization 2's settings: %d %s", code, b)
	}
	old := time.Now().Add(-48 * time.Hour).UnixNano()
	for _, token := range []string{"udt_alice", "udt_bob"} {
		body := fmt.Sprintf(`{"streams":[{"stream":{"job":"x"},"values":[["%d","two days old"]]}]}`, old)
		if code, b := do("POST", "/loki/api/v1/push", token, body, "Content-Type", "application/json"); code != 204 {
			t.Fatalf("push with %s: %d %s", token, code, b)
		}
	}
	ls := s.hub.logs.Load()
	ls.sync()
	ls.flushDue(true)
	chunks := func(org int) (n int) {
		ls.sql.QueryRow("SELECT count(*) FROM chunks c JOIN streams s ON s.id = c.stream WHERE s.org = ? AND s.feed = 'server/push'", org).Scan(&n)
		return n
	}
	if chunks(1) == 0 || chunks(2) == 0 {
		t.Fatalf("chunks: %d in 1, %d in 2", chunks(1), chunks(2))
	}
	if _, err := retainLogs(ls, time.Now().Unix(), s.logsKeepIn()); err != nil {
		t.Fatal(err)
	}
	if chunks(1) == 0 || chunks(2) != 0 {
		t.Errorf("2 keeps lines a day, 1 the server's 30: %d in 1, %d in 2 left", chunks(1), chunks(2))
	}
}
