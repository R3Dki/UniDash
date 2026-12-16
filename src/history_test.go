package unidash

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
	define(t, s, "weather", Manifest{Table: Columns{"temp": "int", "sky": "text"}, Tables: map[string]TableSpec{"daily": {Columns: Columns{"max": "real"}}}})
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
	t.Parallel()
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
	if _, err := retainLogs(ls, time.Now().Unix(), s.logsKeepIn(), nil); err != nil {
		t.Fatal(err)
	}
	if chunks(1) == 0 || chunks(2) != 0 {
		t.Errorf("2 keeps lines a day, 1 the server's 30: %d in 1, %d in 2 left", chunks(1), chunks(2))
	}
}

// TestLogRetentionByLabel: label rules keep some streams of a feed shorter or longer than the feed, for the
// organizations that follow those settings; one with settings of its own doesn't get the server's rules.
func TestLogRetentionByLabel(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	put := func(streams string) (int, string) {
		return do("PUT", "/api/history/settings", "admin", `{"raw":86400,"stages":[],"delete":0,"logs":86400,"rules":{},`+
			`"traces":604800,"rawProfiles":86400,"profiles":2592000,"streams":`+streams+`}`)
	}
	for _, bad := range []string{`[{"match":"{app=\"a\"} |= \"x\"","logs":3600}]`, `[{"match":"app=a","logs":3600}]`,
		`[{"match":"{app=\"a\"}","logs":-1}]`, `[{"match":"{app=~\".*\"}","logs":3600}]`} {
		if code, _ := put(bad); code != 400 {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	if code, b := put(`[{"match":"{feed=\"server/push\", app=\"short\"}","logs":3600},{"match":"{app=~\"long|short\"}","logs":0}]`); code != 204 {
		t.Fatalf("label rules: %d %s", code, b)
	}
	if code, b := do("PUT", "/api/org/history", "bob", `{"raw":86400,"stages":[],"delete":0,"logs":86400,"rules":{}}`); code != 204 {
		t.Fatalf("organization 2's own settings: %d %s", code, b)
	}
	twoDays, twoHours := time.Now().Add(-48*time.Hour).UnixNano(), time.Now().Add(-2*time.Hour).UnixNano()
	for _, token := range []string{"udt_alice", "udt_bob"} {
		var streams []string
		for _, l := range []struct {
			unit string
			at   int64
		}{{"short", twoHours}, {"long", twoDays}, {"plain", twoDays}, {"recent", twoHours}} {
			streams = append(streams, fmt.Sprintf(`{"stream":{"job":"x","app":%q},"values":[["%d","a line"]]}`, l.unit, l.at))
		}
		body := `{"streams":[` + strings.Join(streams, ",") + `]}`
		if code, b := do("POST", "/loki/api/v1/push", token, body, "Content-Type", "application/json"); code != 204 {
			t.Fatalf("push with %s: %d %s", token, code, b)
		}
	}
	ls := s.hub.logs.Load()
	ls.sync()
	ls.flushDue(true)
	left := func(org int) string {
		var out []string
		for _, unit := range []string{"short", "long", "plain", "recent"} {
			var n int
			ls.sql.QueryRow(`SELECT count(*) FROM chunks c JOIN streams s ON s.id = c.stream WHERE s.org = ? AND s.labels LIKE ?`,
				org, `%"app":"`+unit+`"%`).Scan(&n)
			if n > 0 {
				out = append(out, unit)
			}
		}
		return strings.Join(out, " ")
	}
	if got := left(1) + " / " + left(2); got != "short long plain recent / short long plain recent" {
		t.Fatalf("before: %s", got)
	}
	shortest, err := retainLogs(ls, time.Now().Unix(), s.logsKeepIn(), s.logsKeepStreams())
	if err != nil {
		t.Fatal(err)
	}
	// 1 follows the server's: short goes after an hour (the first rule wins), long stays (forever), plain goes after
	// the feed's day. 2 has its own settings, without rules: only plain and long go, after its day.
	if got := left(1) + " / " + left(2); got != "long recent / short recent" {
		t.Errorf("after: %s", got)
	}
	if shortest["server/push"] != 3600 {
		t.Errorf("shortest time for the results cache: %d", shortest["server/push"])
	}
}

// TestHistoryKeys checks a module's history keys: each check's points stay apart as rows are averaged and as points
// move on to bigger stages, so charts and queries per check go on past the raw time, while the history API still
// averages them all as it does the rows. And the load module's runs, a table of their own, stay out of its
// per-second fields.
func TestHistoryKeys(t *testing.T) {
	s, get := queryRig(t)
	if err := (&Manifest{Table: Columns{"up": "int"}, History: &HistorySpec{Key: []string{"up"}}}).check("x"); err == nil {
		t.Error("a number as a history key passed")
	}
	define(t, s, "probe", Manifest{Table: Columns{"check": "text", "up": "int", "duration": "real"}, History: &HistorySpec{Key: []string{"check"}}})
	define(t, s, "load", Manifest{Table: Columns{"state": "text", "rps": "real"}, Tables: map[string]TableSpec{"runs": {Columns: Columns{"scenario": "text", "rps": "real"}}},
		History: &HistorySpec{Key: []string{"scenario"}}})
	define(t, s, "probe", Manifest{Table: Columns{"check": "text", "up": "int", "duration": "real"}}) // an older version: the keys stay
	now := time.Now().Unix()
	now -= now % 3600
	ten := int64(10 * day)
	for _, m := range []struct {
		age       int64
		feed, msg string
	}{
		{ten, "desk/probe", `{"check":"site","up":1,"duration":0.25}`},
		{ten - 60, "desk/probe", `{"check":"site","up":1,"duration":0.75}`},
		{ten, "desk/probe", `{"check":"nas","up":0,"duration":2}`},
		{ten, "desk/probe", `{"up":1,"duration":1}`}, // no check: a point without a key
		{ten, "desk/load", `{"state":"running","rps":10}`},
		{ten - 60, "desk/load", `{"table":"runs","scenario":"shop","rps":99}`},
	} {
		insert(t, s, now, m.age, m.feed, strings.Split(m.feed, "/")[1], m.msg)
	}
	points := func(every int64) string {
		rows, err := s.hub.db.Load().hist.Query("SELECT field, avg, n FROM _points WHERE every = ? ORDER BY feed, field", every)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var field string
			var avg, n float64
			rows.Scan(&field, &avg, &n)
			out = append(out, fmt.Sprintf("%s=%g/%g", field, avg, n))
		}
		return strings.Join(out, " ")
	}
	if err := s.compactHistory(now); err != nil {
		t.Fatal(err)
	}
	want := `rps=10/1 runs/rps{"runs/scenario":"shop"}=99/1 duration=1/1 duration{"check":"nas"}=2/1 duration{"check":"site"}=0.5/2 ` +
		`up=1/1 up{"check":"nas"}=0/1 up{"check":"site"}=1/2`
	if got := points(300); got != want {
		t.Errorf("5-minute points:\n got %s\nwant %s", got, want)
	}
	if err := s.compactHistory(now + 95*day); err != nil { // 105 days old: the hourly stage
		t.Fatal(err)
	}
	if got := points(3600); got != want || points(300) != "" {
		t.Errorf("hourly points should keep the keys apart:\n got %s\nwant %s", got, want)
	}

	from, to := now-ten-1800, now-ten+1800
	code, body := get(fmt.Sprintf("/api/history?feed=desk/probe&fields=duration&from=%d&to=%d&points=1", from, to), "sess")
	var h historyAnswer
	json.Unmarshal([]byte(body), &h)
	if code != 200 || strings.Join(h.Fields, ",") != "duration,up" || len(h.Points) != 1 || h.Points[0].V["duration"] != (stat{1, 0.25, 2, 4}) {
		t.Errorf("the history API averages every check: %d %s", code, body)
	}
	q := func(query string) string {
		_, body := get(fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&step=3600", urlq(query), from, to), "sess")
		return body
	}
	if body := q(`avg_over_time({feed="desk/probe"} | check="site" | unwrap duration [1h])`); !strings.Contains(body, `"v":0.5}`) || strings.Contains(body, `"v":2}`) {
		t.Errorf("one check, averaged: %s", body)
	}
	if body := q(`max_over_time({feed="desk/probe"} | check!="" | unwrap duration [1h]) by (check)`); !strings.Contains(body, `"labels":{"check":"nas"}`) || !strings.Contains(body, `"v":2}`) {
		t.Errorf("by check, averaged: %s", body)
	}
	if body := q(`sum by (check) (count_over_time({feed="desk/probe"} | check!="" [1h]))`); !strings.Contains(body, `"labels":{"check":"nas"}`) || !strings.Contains(body, `"labels":{"check":"site"}`) {
		t.Errorf("an aggregation by check around an ungrouped range: %s", body)
	}
	if body := q(`max_over_time({feed="desk/load"} | unwrap rps [1h])`); !strings.Contains(body, `"v":10}`) || strings.Contains(body, `"v":99}`) {
		t.Errorf("per-second rps should leave the runs out: %s", body)
	}
	if body := q(`max_over_time({feed="desk/load"} | unwrap runs_rps [1h]) by (runs_scenario)`); !strings.Contains(body, `"runs_scenario":"shop"`) || !strings.Contains(body, `"v":99}`) {
		t.Errorf("the runs, by scenario: %s", body)
	}
	_, body = get(fmt.Sprintf("/api/history?feed=desk/load&fields=rps&from=%d&to=%d&points=1", from, to), "sess")
	if json.Unmarshal([]byte(body), &h); len(h.Points) != 1 || h.Points[0].V["rps"] != (stat{10, 10, 10, 1}) {
		t.Errorf("the history API's rps should leave the runs out: %s", body)
	}
}

// TestHistoryFromArrays: a table from an array saves a row per element, its key keeps each value's history apart as
// it's compressed, and /api/history with keys gives it split by them, as layouts' where and each read it.
func TestHistoryFromArrays(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	m := Manifest{Table: Columns{"cpu": "real"}, Tables: map[string]TableSpec{"filesystems": {From: "filesystems", Columns: Columns{"mount": "text", "used": "int"}}},
		History: &HistorySpec{Key: []string{"filesystems/mount"}}}
	if err := m.check("system"); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(m.Tables); string(b) != `{"filesystems":{"from":"filesystems","columns":{"mount":"text","used":"int"}}}` {
		t.Errorf("a table from an array, as JSON: %s", b)
	}
	define(t, s, "system", m)
	now := time.Now().Unix()
	now -= now % 3600
	ten := int64(10 * day)
	insert(t, s, now, ten, "desk/system", "system", `{"cpu":10,"filesystems":[{"mount":"/","used":5},{"mount":"/home","used":7}]}`)
	insert(t, s, now, ten-60, "desk/system", "system", `{"cpu":30,"filesystems":[{"mount":"/","used":6}]}`)
	insert(t, s, now, ten-3*day, "desk/system", "system", `{"cpu":50,"filesystems":[{"mount":"/","used":9},{"mount":"/boot","used":1}]}`)
	if n := count(t, s, `SELECT count(*) FROM "system/filesystems"`); n != 5 {
		t.Errorf("%d rows of filesystems, want one per element: 5", n)
	}
	if _, err := s.hub.db.Load().rows("system", []byte(`{"cpu":1,"filesystems":[{"mount":"/","used":"lots"}]}`)); err == nil || err.Error() != `filesystems.0.used must be int, not "lots"` {
		t.Errorf("an element of the wrong type: %v", err)
	}
	many := `{"filesystems":[` + strings.Repeat(`{"mount":"x","used":1},`, maxRowsPerTable) + `{"mount":"y","used":1}]}`
	if recs, _ := s.hub.db.Load().rows("system", []byte(many)); len(recs) != maxRowsPerTable { // none of the main table's columns: no row there
		t.Errorf("%d rows of a message with %d elements, want %d", len(recs), maxRowsPerTable+1, maxRowsPerTable)
	}
	if err := s.compactHistory(now - 5*day); err != nil { // the first two are compressed, the last stays raw
		t.Fatal(err)
	}
	from, to := now-ten-1800, now
	code, body := get(fmt.Sprintf("/api/history?feed=desk/system&keys=filesystems/mount&fields=filesystems/used&from=%d&to=%d&points=1", from, to), "ann")
	var h historyAnswer
	json.Unmarshal([]byte(body), &h)
	key := func(mount string) string { return `filesystems/used{"filesystems/mount":"` + mount + `"}` }
	if code != 200 || len(h.Points) != 1 || h.Points[0].V[key("/")] != (stat{20.0 / 3, 5, 9, 3}) || h.Points[0].V[key("/home")] != (stat{7, 7, 7, 1}) ||
		h.Points[0].V[key("/boot")] != (stat{1, 1, 1, 1}) || len(h.Points[0].V) != 3 || fmt.Sprint(h.Keys) != "map[filesystems/mount:[/ /boot /home]]" {
		t.Errorf("by mount, raw and compressed: %d %s", code, body)
	}
	_, body = get(fmt.Sprintf("/api/history?feed=desk/system&keys=filesystems/mount&from=%d&to=%d", from, to), "ann")
	if h = (historyAnswer{}); json.Unmarshal([]byte(body), &h) != nil || len(h.Points) != 0 || len(h.Keys["filesystems/mount"]) != 3 {
		t.Errorf("without fields, only the values: %s", body)
	}
	_, body = get(fmt.Sprintf("/api/history?feed=desk/system&fields=filesystems/used&from=%d&to=%d&points=1", from, to), "ann")
	if h = (historyAnswer{}); json.Unmarshal([]byte(body), &h) != nil || len(h.Points) != 1 || h.Points[0].V["filesystems/used"] != (stat{28.0 / 5, 1, 9, 5}) {
		t.Errorf("without keys, every mount averaged: %s", body)
	}
	if code, _ := get("/api/history?feed=desk/system&keys=a,b,c,d,e", "ann"); code != 400 {
		t.Errorf("up to 4 keys: %d", code)
	}

	// what a layout draws from it, in reports and on dashboards (the conformance cases hold the details)
	_, body = get(fmt.Sprintf("/api/history?feed=desk/system&keys=filesystems/mount&fields=filesystems/used&from=%d&to=%d&points=300", from, to), "ann")
	md := newModData(nil, []byte(body), from*1000, to*1000, false)
	md.setOpts([]WidgetOption{{Key: "disk", From: "history:filesystems/mount"}}, map[string]any{"disk": "/home"})
	els := moduleElems([]map[string]any{{"element": "chart", "series": []any{map[string]any{"key": "filesystems/used", "each": "mount"},
		map[string]any{"key": "filesystems/used", "where": map[string]any{"mount": "{opt.disk}"}, "label": "{opt.disk}"}}}}, md)
	var names []string
	for _, s := range els[0].series {
		names = append(names, fmt.Sprintf("%s:%d", s.name, len(s.pts)))
	}
	if got := strings.Join(names, " "); got != "/:2 /boot:1 /home:1 /home:1" {
		t.Errorf("a series per mount, then /home's: %s", got)
	}
}

// TestHistoryFromArraysReplay: rows from arrays are parts of messages, so a restart doesn't make messages of them,
// even before the module is defined again.
func TestHistoryFromArraysReplay(t *testing.T) {
	s := newTestServer(t)
	s.openLogDB()
	define(t, s, "sysx", Manifest{Table: Columns{"cpu": "real"}, Tables: map[string]TableSpec{"disks": {From: "disks", Columns: Columns{"name": "text"}}}})
	f := s.hub.ensure("pc/sysx", "sysx", false)
	s.hub.publish(f, []byte(`{"cpu":1,"disks":[{"name":"a"}]}`))
	s.hub.publish(f, []byte(`{"cpu":2,"disks":[{"name":"b"},{"name":"c"}]}`))
	s.closeLogDB()

	s2 := newServer(t.Context(), s.st, s.modules(), "")
	sharedForTest(t, s2)
	s2.hub.ensure("pc/sysx", "sysx", false).setKeep(3) // as its agent would say, had it connected
	s2.openLogDB()
	defer s2.closeLogDB()
	if got, want := kept(s2, "pc/sysx"), `{"cpu":1} {"cpu":2}`; got != want {
		t.Errorf("pc/sysx: got %s, want %s", got, want)
	}
}

// TestHistoryFieldsOfShapes: a feed whose rows fill different columns, like the probe's checks, lists every field
// its recent rows have, not only the newest row's.
func TestHistoryFieldsOfShapes(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	define(t, s, "probe", Manifest{Table: Columns{"check": "text", "up": "int", "connect": "real", "days_left": "real"}})
	now := time.Now().Unix()
	insert(t, s, now, 120, "desk/probe", "probe", `{"check":"site","up":1,"days_left":40}`)
	insert(t, s, now, 60, "desk/probe", "probe", `{"check":"nas","up":1,"connect":0.01}`)
	code, body := get(fmt.Sprintf("/api/history?feed=desk/probe&from=%d&to=%d", now-600, now+1), "sess")
	var h historyAnswer
	json.Unmarshal([]byte(body), &h)
	if code != 200 || strings.Join(h.Fields, ",") != "connect,days_left,up" {
		t.Errorf("fields: %d %s", code, body)
	}
}

// TestHistoryKeysPerTable: the limit of 4 key columns is each table's, so a module with many tables from arrays can key
// each of them.
func TestHistoryKeysPerTable(t *testing.T) {
	tables := map[string]TableSpec{}
	var keys []string
	for _, n := range []string{"fs", "drives", "net", "gpus", "batteries"} {
		tables[n] = TableSpec{From: n, Columns: Columns{"name": "text", "v": "real"}}
		keys = append(keys, n+"/name")
	}
	m := Manifest{Table: Columns{"cpu": "real"}, Tables: tables, History: &HistorySpec{Key: keys}}
	if err := m.check("x"); err != nil {
		t.Fatalf("one key in each of 5 tables: %v", err)
	}
	tables["fs"] = TableSpec{From: "fs", Columns: Columns{"a": "text", "b": "text", "c": "text", "d": "text", "e": "text"}}
	m.History.Key = []string{"fs/a", "fs/b", "fs/c", "fs/d", "fs/e"}
	if err := m.check("x"); err == nil {
		t.Fatal("5 keys in one table passed")
	}
}

// TestHistoryNewFeed: a feed whose rows began two minutes ago, asked for 6 hours in 300 points, gets its two minutes
// spread over many points rather than one or two of the range's last buckets, so its chart fills the card.
func TestHistoryNewFeed(t *testing.T) {
	s := newTestServer(t)
	s.openLogDB()
	defer s.closeLogDB()
	define(t, s, "system", Manifest{Table: Columns{"cpu": "real"}})
	now := time.Now().Unix()
	for ago := int64(0); ago < 120; ago += 5 {
		insert(t, s, now, ago, "desk/system", "system", fmt.Sprintf(`{"cpu":%d}`, ago))
	}
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Logins[hashToken("sess")] = &Login{User: "admin"}
		return nil
	})
	req, _ := http.NewRequest("GET", ts.URL+fmt.Sprintf("/api/history?feed=desk/system&fields=cpu&from=%d&to=%d&points=300", now-6*3600, now+1), nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var h struct{ Points []point }
	json.NewDecoder(resp.Body).Decode(&h)
	if len(h.Points) < 20 || h.Points[0].T < now-130 {
		t.Errorf("%d points, the first at %d s ago", len(h.Points), now-h.Points[0].T)
	}
}
