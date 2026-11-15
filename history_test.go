package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	off := map[string]bool{"chatty": true}
	s.hub.noHistory.Store(&off)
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
