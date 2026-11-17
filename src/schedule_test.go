package unidash

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata" // Europe/Rome, wherever the tests run
)

func rome(t *testing.T) *time.Location {
	loc, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// oneRule compiles a single JSON rule, failing the test if it's wrong.
func oneRule(t *testing.T, js string, loc *time.Location) *rule {
	t.Helper()
	rules, err := parseRules("["+js+"]", loc)
	if err != nil || len(rules) != 1 {
		t.Fatalf("%s: %v", js, err)
	}
	if rules[0].problem != "" {
		t.Fatalf("%s: %s", js, rules[0].problem)
	}
	return rules[0]
}

func TestParseRulesText(t *testing.T) {
	rules, err := parseRules(`
# notes are fine
every 90m: press server/desk-power wake
at 23:30 mon-fri: press server/desk-power shutdown
at 7:05: press server/lights on level=40 room=hall
when desk/system temps.cpu >= 95.5 for 3, wait 1h: press server/desk-power shutdown
when pc/power online = false: press server/pc-power wake
every 2h: press server/x y`, time.UTC)
	if err != nil || len(rules) != 6 {
		t.Fatal(rules, err)
	}
	for _, r := range rules {
		if r.problem != "" {
			t.Fatalf("%s: %s", r.sentence, r.problem)
		}
	}
	e0, e1, e2 := rules[0].When.Every, rules[1].When.Every, rules[2].When.Every
	if e0.N != 90 || e0.Unit != "minute" || e1.Unit != "day" || e1.At[0] != "23:30" || strings.Join(e1.Days, ",") != "mon,tue,wed,thu,fri" ||
		e2.At[0] != "07:05" || e2.Days != nil || rules[2].Do[0].Args["level"] != "40" || rules[2].Do[0].Args["room"] != "hall" ||
		rules[5].When.Every.N != 2 || rules[5].When.Every.Unit != "hour" {
		t.Fatalf("time rules read wrong: %+v %+v %+v", e0, e1, e2)
	}
	r3, r4 := rules[3], rules[4]
	if r3.kind != "data" || r3.When.Data != "desk/system" || r3.readings != 3 || r3.cooldown != time.Hour ||
		r3.If.AtLeast == nil || *r3.If.AtLeast != 95.5 || strings.Join(r3.If.path, ".") != "temps.cpu" || r4.If.Is != "false" {
		t.Fatalf("data rules read wrong: %+v %+v", r3, r4.If)
	}
	// The editor turns old rules into JSON from what the engine read; that must read back the same.
	for _, r := range rules {
		b, _ := json.Marshal(r.ruleDef)
		back, err := parseRules("["+string(b)+"]", time.UTC)
		if err != nil || back[0].problem != "" || back[0].sentence != r.sentence {
			t.Errorf("%s doesn't read back: %v %+v", b, err, back)
		}
	}
	if rules[0].ID == rules[1].ID || !strings.HasPrefix(rules[0].ID, "t") {
		t.Errorf("old rules get ids from their text: %s %s", rules[0].ID, rules[1].ID)
	}
	if got := rules[1].sentence; got != "Every weekday at 23:30, press server/desk-power → shutdown" {
		t.Errorf("sentence: %q", got)
	}
	if got := r3.sentence; got != "When desk/system temps.cpu is at least 95.5 for 3 readings in a row, press server/desk-power → shutdown (at most once every 1 hour)" {
		t.Errorf("sentence: %q", got)
	}
	for _, bad := range []string{
		"every: press server/x y", "every 0s: press server/x y", "every 1h press server/x y", "every 1h: press desk/power wake",
		"at 25:00: press server/x y", "at 9:00 funday: press server/x y", "when */system cpu > 1: press server/x y",
		"when desk/system cpu > hot: press server/x y", "sometimes: press server/x y",
	} {
		rules, err := parseRules(bad, time.UTC)
		if err != nil || len(rules) != 1 || rules[0].problem == "" || rules[0].sentence != bad {
			t.Errorf("%q should come back with a problem: %+v %v", bad, rules, err)
		}
	}
	if rules, err := parseRules("", time.UTC); err != nil || len(rules) != 0 {
		t.Errorf("no rules is fine: %v %v", rules, err)
	}
	if d, err := parseDuration("1d12h"); err != nil || d != 36*time.Hour {
		t.Errorf("1d12h: %v %v", d, err)
	}
}

func TestParseRulesJSON(t *testing.T) {
	rules, err := parseRules(`[
	{"id": "night", "name": "Shut down desk at night",
	 "when": {"every": {"n": 1, "unit": "day", "at": ["23:30"], "days": ["mon", "tue", "wed", "thu", "fri"]}},
	 "if": {"all": [{"value": "desk/system cpu", "below": 10}, {"value": "nas/backup running", "isNot": true}]},
	 "do": [{"press": "server/desk-power", "button": "shutdown", "args": {"mode": "soft"}, "retry": 2}, {"notify": "Desk shut down", "tone": "warn"}],
	 "cooldown": "1h", "catchUp": "1h"},
	{"enabled": false, "when": {"data": "desk/system", "for": "5m", "again": "15m"},
	 "if": {"any": [{"value": "desk/system temps.cpu", "above": 90}, {"stale": "desk/system", "for": "5m"}]},
	 "do": [{"wait": "30s"}, {"notify": "Hot"}]},
	{"id": "x", "when": {"week": {"mon": ["07:00", "18:30"], "sat": ["9:00"]}}, "do": [{"notify": "hi"}]},
	{"id": "x", "when": {"once": "2026-11-20T08:00"}, "do": [{"notify": "hi"}]},
	{"id": "typo", "when": {"evrey": {"n": 1}}, "do": [{"notify": "hi"}]},
	{"when": {"once": "2026-11-20T08:00", "data": "a/b"}, "do": [{"notify": "hi"}]},
	{"when": {"every": {"n": 1, "unit": "fortnight"}}, "do": [{"notify": "hi"}]},
	{"when": {"every": {"n": 1, "unit": "year"}}, "do": [{"notify": "hi"}]},
	{"when": {"every": {"n": 1, "unit": "day", "count": 3}}, "do": [{"notify": "hi"}]},
	{"when": {"every": {"n": 1, "unit": "day"}}, "do": [{"press": "desk/power", "button": "off"}]},
	{"when": {"every": {"n": 1, "unit": "day"}}, "do": []},
	{"when": {"every": {"n": 1, "unit": "day"}}, "if": {"value": "desk/system cpu"}, "do": [{"notify": "hi"}]},
	{"when": {"every": {"n": 1, "unit": "day"}}, "if": {"all": []}, "do": [{"notify": "hi"}]},
	{"when": {"every": {"n": 1, "unit": "hour", "at": ["07:15"]}}, "do": [{"notify": "hi"}]},
	{"when": {"every": {"n": 1, "unit": "week", "monthDays": [1]}}, "do": [{"notify": "hi"}]},
	{"when": {"data": "*/logs"}, "do": [{"notify": "hi"}]}
	]`, time.UTC)
	if err != nil || len(rules) != 16 {
		t.Fatal(len(rules), err)
	}
	night, hot, week := rules[0], rules[1], rules[2]
	if night.problem != "" || hot.problem != "" || week.problem != "" {
		t.Fatal(night.problem, hot.problem, week.problem)
	}
	if want := "Every weekday at 23:30, if desk/system cpu is below 10 and nas/backup running is not true, press server/desk-power → shutdown (mode=soft), then notify “Desk shut down” (at most once every 1 hour)"; night.sentence != want {
		t.Errorf("sentence:\n%s\nwant\n%s", night.sentence, want)
	}
	if hot.ID != "r2" || hot.enabled || hot.kind != "data" || hot.holdFor != 5*time.Minute || hot.again != 15*time.Minute ||
		strings.Join(hot.feeds, ",") != "desk/system" {
		t.Errorf("data rule: %+v", hot)
	}
	if want := "When desk/system temps.cpu is above 90 or desk/system has sent nothing for 5 minutes for 5 minutes, again every 15 minutes while it lasts, wait 30 seconds, then notify “Hot”"; hot.sentence != want {
		t.Errorf("sentence:\n%s\nwant\n%s", hot.sentence, want)
	}
	if want := "Every Mon at 07:00 and 18:30, Sat at 09:00, notify “hi”"; week.sentence != want {
		t.Errorf("sentence: %q", week.sentence)
	}
	for _, r := range rules[:4] {
		b, _ := json.Marshal(r.ruleDef)
		if back, _ := parseRules("["+string(b)+"]", time.UTC); back[0].sentence != r.sentence {
			t.Errorf("%s doesn't read back: %+v", b, back[0])
		}
	}
	for i, want := range []string{"another rule has the id", "unknown field", "one of once, every", "unknown unit", "needs from",
		"need from", "server source", "1 to 20 actions", "needs a comparison", "1 to 50", "minutes past", "monthDays", "bad feed"} {
		if p := rules[i+3].problem; !strings.Contains(p, want) {
			t.Errorf("rule %d: problem %q, want %q", i+4, p, want)
		}
	}
	if rules[4].ID != "typo" {
		t.Errorf("a rule that doesn't read keeps its id: %q", rules[4].ID)
	}
	if _, err := parseRules("[{", time.UTC); err == nil {
		t.Error("bad JSON is refused")
	}
}

// runs lists a rule's next n runs after the time given, in Rome's time.
func runs(r *rule, after time.Time, n int) (out []string) {
	for t := after; len(out) < n; {
		if t = r.sched.next(t); t.IsZero() {
			return append(out, "none")
		}
		out = append(out, t.In(r.sched.loc).Format("2006-01-02 15:04 MST"))
	}
	return out
}

func TestNextRuns(t *testing.T) {
	loc := rome(t)
	at := func(s string) time.Time {
		day, c, _, err := localParts(s)
		if err != nil {
			t.Fatal(err)
		}
		return wall(day, c, loc)
	}
	for _, tc := range []struct {
		name, when, after string
		want              []string
	}{
		{"every 30 minutes", `{"every": {"n": 30, "unit": "minute"}}`, "2026-11-13T10:07",
			[]string{"2026-11-13 10:30 CET", "2026-11-13 11:00 CET", "2026-11-13 11:30 CET"}},
		{"every 2 hours at :15", `{"every": {"n": 2, "unit": "hour", "at": [":15"]}}`, "2026-11-13T10:07",
			[]string{"2026-11-13 10:15 CET", "2026-11-13 12:15 CET", "2026-11-13 14:15 CET"}},
		{"weekdays", `{"every": {"n": 1, "unit": "day", "at": ["07:00"], "days": ["mon", "tue", "wed", "thu", "fri"]}}`, "2026-11-13T10:07",
			[]string{"2026-11-16 07:00 CET", "2026-11-17 07:00 CET"}},
		{"every 2 weeks on two days", `{"every": {"n": 2, "unit": "week", "days": ["mon", "thu"], "at": ["08:00"], "from": "2026-11-02"}}`, "2026-11-01T00:00",
			[]string{"2026-11-02 08:00 CET", "2026-11-05 08:00 CET", "2026-11-16 08:00 CET", "2026-11-19 08:00 CET", "2026-11-30 08:00 CET"}},
		{"every week on from's day", `{"every": {"n": 1, "unit": "week", "from": "2026-11-12T18:00"}}`, "2026-11-13T00:00",
			[]string{"2026-11-19 18:00 CET", "2026-11-26 18:00 CET"}},
		{"the 31st", `{"every": {"n": 1, "unit": "month", "monthDays": [31], "at": ["09:00"]}}`, "2026-11-01T00:00",
			[]string{"2026-12-31 09:00 CET", "2027-01-31 09:00 CET", "2027-03-31 09:00 CEST", "2027-05-31 09:00 CEST"}},
		{"the last day", `{"every": {"n": 1, "unit": "month", "monthDays": ["last", 15], "at": ["09:00"]}}`, "2026-11-13T00:00",
			[]string{"2026-11-15 09:00 CET", "2026-11-30 09:00 CET", "2026-12-15 09:00 CET", "2026-12-31 09:00 CET", "2027-01-15 09:00 CET", "2027-01-31 09:00 CET", "2027-02-15 09:00 CET", "2027-02-28 09:00 CET"}},
		{"every 3 months from the 31st", `{"every": {"n": 3, "unit": "month", "from": "2026-01-31T08:00"}}`, "2026-01-01T00:00",
			[]string{"2026-01-31 08:00 CET", "2026-07-31 08:00 CEST", "2026-10-31 08:00 CET", "2027-01-31 08:00 CET"}},
		{"every 2 years for 6 years", `{"every": {"n": 2, "unit": "year", "from": "2026-03-01", "at": ["09:00"], "for": {"n": 6, "unit": "year"}}}`, "2026-01-01T00:00",
			[]string{"2026-03-01 09:00 CET", "2028-03-01 09:00 CET", "2030-03-01 09:00 CET", "none"}},
		{"every leap day", `{"every": {"n": 1, "unit": "year", "from": "2028-02-29T12:00"}}`, "2026-01-01T00:00",
			[]string{"2028-02-29 12:00 CET", "2032-02-29 12:00 CET"}},
		{"count", `{"every": {"n": 1, "unit": "day", "at": ["08:00"], "from": "2026-11-10", "count": 3}}`, "2026-11-01T00:00",
			[]string{"2026-11-10 08:00 CET", "2026-11-11 08:00 CET", "2026-11-12 08:00 CET", "none"}},
		{"count of minutes", `{"every": {"n": 10, "unit": "minute", "from": "2026-11-10T08:00", "count": 2}}`, "2026-11-01T00:00",
			[]string{"2026-11-10 08:00 CET", "2026-11-10 08:10 CET", "none"}},
		{"until", `{"every": {"n": 1, "unit": "day", "at": ["08:00"], "until": "2026-11-12"}}`, "2026-11-11T00:00",
			[]string{"2026-11-11 08:00 CET", "2026-11-12 08:00 CET", "none"}},
		{"once", `{"once": "2026-11-20T08:00"}`, "2026-11-13T10:00", []string{"2026-11-20 08:00 CET", "none"}},
		{"once, past", `{"once": "2026-11-20T08:00"}`, "2026-11-21T10:00", []string{"none"}},
		{"once a day for a period", `{"once": {"from": "2026-12-31", "to": "2027-01-01", "at": ["20:00", "08:00"]}}`, "2026-11-13T10:00",
			[]string{"2026-12-31 08:00 CET", "2026-12-31 20:00 CET", "2027-01-01 08:00 CET", "2027-01-01 20:00 CET", "none"}},
		{"weekly plan", `{"week": {"mon": ["07:00", "18:30"], "sat": ["09:00"]}}`, "2026-11-13T10:00",
			[]string{"2026-11-14 09:00 CET", "2026-11-16 07:00 CET", "2026-11-16 18:30 CET", "2026-11-21 09:00 CET"}},
		{"spring forward", `{"every": {"n": 1, "unit": "day", "at": ["02:30"]}}`, "2026-03-28T00:00",
			[]string{"2026-03-28 02:30 CET", "2026-03-29 03:00 CEST", "2026-03-30 02:30 CEST"}},
		{"spring forward onto another run", `{"every": {"n": 1, "unit": "day", "at": ["02:30", "03:00"]}}`, "2026-03-29T00:00",
			[]string{"2026-03-29 03:00 CEST", "2026-03-30 02:30 CEST"}},
		{"once in the skipped hour", `{"once": "2026-03-29T02:30"}`, "2026-03-01T00:00", []string{"2026-03-29 03:00 CEST", "none"}},
		{"real minutes through spring", `{"every": {"n": 30, "unit": "minute"}}`, "2026-03-29T01:10",
			[]string{"2026-03-29 01:30 CET", "2026-03-29 03:00 CEST", "2026-03-29 03:30 CEST"}},
		{"hours through spring", `{"every": {"n": 1, "unit": "hour"}}`, "2026-03-29T00:30",
			[]string{"2026-03-29 01:00 CET", "2026-03-29 03:00 CEST", "2026-03-29 04:00 CEST"}},
		{"fall back", `{"every": {"n": 1, "unit": "day", "at": ["02:30"]}}`, "2026-10-24T12:00",
			[]string{"2026-10-25 02:30 CET", "2026-10-26 02:30 CET"}},
		{"days of minutes", `{"every": {"n": 15, "unit": "minute", "days": ["sat"]}}`, "2026-11-13T23:50",
			[]string{"2026-11-14 00:00 CET", "2026-11-14 00:15 CET"}},
		{"days of minutes, end of day", `{"every": {"n": 15, "unit": "minute", "days": ["sat"]}}`, "2026-11-14T23:50",
			[]string{"2026-11-21 00:00 CET"}},
	} {
		r := oneRule(t, `{"when": `+tc.when+`, "do": [{"notify": "x"}]}`, loc)
		if got := runs(r, at(tc.after), len(tc.want)); strings.Join(got, ", ") != strings.Join(tc.want, ", ") {
			t.Errorf("%s:\n got %v\nwant %v", tc.name, got, tc.want)
		}
	}

	// The repeated hour on the autumn day: a run in it happens once.
	r := oneRule(t, `{"when": {"every": {"n": 1, "unit": "day", "at": ["02:30"]}}, "do": [{"notify": "x"}]}`, loc)
	n := 0
	for t := at("2026-10-25T00:00"); ; {
		t = r.sched.next(t)
		if t.In(loc).Day() != 25 {
			break
		}
		n++
	}
	if n != 1 {
		t.Errorf("the repeated 02:30 ran %d times", n)
	}

	// last finds the run to make up.
	if p := r.sched.last(at("2026-11-13T03:00"), time.Hour); !p.Equal(at("2026-11-13T02:30")) {
		t.Errorf("last: %v", p)
	}
	if p := r.sched.last(at("2026-11-13T04:00"), time.Hour); !p.IsZero() {
		t.Errorf("last outside the window: %v", p)
	}
}

// testScheduler has no API: its runs happen at once, and only notify works.
func testScheduler(t *testing.T, rules string) *scheduler {
	s := newScheduler("", "", rules, rome(t), io.Discard)
	if s.problem != "" {
		t.Fatal(s.problem)
	}
	for _, r := range s.rules {
		if r.problem != "" {
			t.Fatalf("%s: %s", r.ID, r.problem)
		}
	}
	s.launch = func(run func()) { run() }
	s.live = true
	return s
}

// msg gives a feed a new message.
func (s *scheduler) msg(feed string, m map[string]any, at time.Time) {
	f := s.data[feed]
	if f == nil {
		f = &feedData{}
		s.data[feed] = f
	}
	f.prev, f.msg, f.seen = f.msg, m, at
}

func TestConditions(t *testing.T) {
	s := testScheduler(t, "[]")
	loc := rome(t)
	now := time.Date(2026, 11, 14, 23, 0, 0, 0, loc) // a Saturday
	s.started = now
	s.msg("a/b", map[string]any{"cpu": 40.0, "state": "idle", "on": false, "disks": []any{map[string]any{"used": "93"}}}, now)
	s.msg("a/b", map[string]any{"cpu": 50.0, "state": "idle", "on": false, "disks": []any{map[string]any{"used": "93"}}}, now)
	s.msg("c/d", map[string]any{"n": 1.0}, now.Add(-10*time.Minute))
	for _, tc := range []struct {
		cond string
		want bool
	}{
		{`{"value": "a/b cpu", "above": 45}`, true},
		{`{"value": "a/b cpu", "above": 50}`, false},
		{`{"value": "a/b cpu", "atLeast": 50}`, true},
		{`{"value": "a/b cpu", "below": 50}`, false},
		{`{"value": "a/b cpu", "atMost": 50}`, true},
		{`{"value": "a/b cpu", "between": [50, 60]}`, true},
		{`{"value": "a/b cpu", "above": 10, "below": 20}`, false},
		{`{"value": "a/b cpu", "changed": true}`, true},
		{`{"value": "a/b state", "changed": true}`, false},
		{`{"value": "a/b state", "is": "idle"}`, true},
		{`{"value": "a/b state", "isNot": "idle"}`, false},
		{`{"value": "a/b on", "is": false}`, true},
		{`{"value": "a/b on", "is": "false"}`, true},
		{`{"value": "a/b disks.0.used", "above": 90}`, true},
		{`{"value": "a/b missing", "isNot": 1}`, false},
		{`{"value": "x/y cpu", "below": 100}`, false},
		{`{"value": "a/b state", "above": 1}`, false},
		{`{"stale": "c/d", "for": "5m"}`, true},
		{`{"stale": "a/b", "for": "5m"}`, false},
		{`{"stale": "never/seen", "for": "5m"}`, false}, // the engine just started
		{`{"time": {"from": "22:00", "to": "06:00"}}`, true},
		{`{"time": {"from": "06:00", "to": "22:00"}}`, false},
		{`{"time": {"from": "22:00", "to": "23:00"}}`, false},
		{`{"days": ["sat", "sun"]}`, true},
		{`{"days": ["mon"]}`, false},
		{`{"dates": {"from": "2026-11-14", "to": "2026-11-14"}}`, true},
		{`{"dates": {"from": "2026-12-21", "to": "2027-01-06"}}`, false},
		{`{"not": {"days": ["mon"]}}`, true},
		{`{"all": [{"days": ["sat"]}, {"any": [{"value": "a/b cpu", "above": 90}, {"not": {"value": "a/b state", "is": "busy"}}]}]}`, true},
		{`{"all": [{"days": ["sat"]}, {"any": [{"value": "a/b cpu", "above": 90}, {"value": "a/b state", "is": "busy"}]}]}`, false},
		{`{"any": [{"all": [{"days": ["sun"]}, {"time": {"from": "00:00", "to": "23:59"}}]}, {"not": {"not": {"stale": "c/d", "for": "1m"}}}]}`, true},
	} {
		r := oneRule(t, `{"when": {"once": "2027-01-01T00:00"}, "if": `+tc.cond+`, "do": [{"notify": "x"}]}`, loc)
		if got := s.eval(r.If, now); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.cond, got, tc.want)
		}
	}
	s.live = false
	r := oneRule(t, `{"when": {"once": "2027-01-01T00:00"}, "if": {"stale": "c/d", "for": "5m"}, "do": [{"notify": "x"}]}`, loc)
	if s.eval(r.If, now) {
		t.Error("without live data, nothing is stale")
	}
	r = oneRule(t, `{"when": {"once": "2027-01-01T00:00"}, "if": {"stale": "never/seen", "for": "5m"}, "do": [{"notify": "x"}]}`, loc)
	s.live, s.started = true, now.Add(-time.Hour)
	if !s.eval(r.If, now) {
		t.Error("a feed that never sent anything since the engine started an hour ago is stale")
	}
	if got := r.sentence; got != "Once on Fri 1 Jan 2027 at 00:00, if never/seen has sent nothing for 5 minutes, notify “x”" {
		t.Errorf("sentence: %q", got)
	}
}

func TestDataTrigger(t *testing.T) {
	now := time.Now()
	type step struct {
		cpu   float64 // 0: no message, only the clock
		after time.Duration
		fire  bool
	}
	for _, tc := range []struct {
		name, when string
		steps      []step
	}{
		{"edge", `{"data": "a/b"}`, []step{{95, 0, true}, {96, 0, false}, {97, time.Hour, false}, {50, 0, false}, {95, 0, true}}},
		{"readings", `{"data": "a/b", "for": {"readings": 2}}`, []step{{95, 0, false}, {96, 0, true}, {97, 0, false}, {50, 0, false}, {95, 0, false}, {95, 0, true}}},
		{"for a while", `{"data": "a/b", "for": "5m"}`, []step{{95, 0, false}, {0, 4 * time.Minute, false}, {0, 5 * time.Minute, true}, {96, 6 * time.Minute, false},
			{50, 7 * time.Minute, false}, {95, 8 * time.Minute, false}, {0, 13 * time.Minute, true}}},
		{"again", `{"data": "a/b", "again": "15m"}`, []step{{95, 0, true}, {0, 10 * time.Minute, false}, {96, 15 * time.Minute, true}, {0, 20 * time.Minute, false},
			{0, 30 * time.Minute, true}, {50, 31 * time.Minute, false}, {95, 32 * time.Minute, true}}},
	} {
		s := testScheduler(t, `[{"when": `+tc.when+`, "if": {"value": "a/b cpu", "above": 90}, "do": [{"notify": "hot"}]}]`)
		r := s.rules[0]
		for i, st := range tc.steps {
			at := now.Add(st.after)
			if st.cpu != 0 {
				s.msg("a/b", map[string]any{"cpu": st.cpu}, at)
			}
			if got := s.checkData(r, at, st.cpu != 0); got != st.fire {
				t.Fatalf("%s, step %d (cpu %v at +%v): fired %v, want %v", tc.name, i, st.cpu, st.after, got, st.fire)
			}
			if st.fire {
				r.st.Last = at
			}
		}
	}

	// Without a condition, every message fires it, and the clock doesn't.
	s := testScheduler(t, `[{"when": {"data": "a/b"}, "do": [{"notify": "data"}]}]`)
	if !s.checkData(s.rules[0], now, true) || !s.checkData(s.rules[0], now, true) || s.checkData(s.rules[0], now, false) {
		t.Error("a data rule without a condition fires on each message")
	}
	if s.rules[0].sentence != "Whenever a/b sends data, notify “data”" {
		t.Errorf("sentence: %q", s.rules[0].sentence)
	}

	// Through receive: once on the edge, paused, and skipped once.
	s = testScheduler(t, `[{"id": "hot", "when": {"data": "a/b"}, "if": {"value": "a/b cpu", "above": 90}, "do": [{"notify": "hot"}]}]`)
	send := func(cpu float64) {
		s.receive("a/b", []byte(`{"cpu":`+strconv.FormatFloat(cpu, 'f', -1, 64)+`}`), time.Now(), false)
	}
	send(95)
	send(96)
	if len(s.notices) != 1 || s.notices[0].Text != "hot" || len(s.history) != 1 || s.history[0].Why != "a/b cpu is above 90" || !s.history[0].OK {
		t.Fatalf("one run on the edge: %+v %+v", s.notices, s.history)
	}
	s.rules[0].st.Paused = true
	send(50)
	send(95)
	s.rules[0].st.Paused, s.rules[0].st.SkipOnce = false, true
	send(50)
	send(95)
	if len(s.history) != 1 || s.rules[0].st.SkipOnce || !strings.HasPrefix(s.rules[0].st.Result, "skipped once") {
		t.Fatalf("paused and skipped: %+v %+v", s.history, s.rules[0].st)
	}
	s.receive("a/b", []byte(`{"cpu":50}`), time.Now(), false)
	s.receive("a/b", []byte(`{"cpu":95}`), time.Now(), false)
	s.receive("a/b", []byte(`{"cpu":95}`), time.Now(), true) // what the feed kept, seen already
	if len(s.history) != 2 || s.rules[0].seen != 1 {
		t.Fatalf("again after the skip, and a kept message isn't counted twice: %d runs, %d readings", len(s.history), s.rules[0].seen)
	}
}

func TestCooldownAndLoopGuard(t *testing.T) {
	s := testScheduler(t, `[{"id": "a", "when": {"data": "a/b"}, "do": [{"notify": "x"}], "cooldown": "1h"},
		{"id": "b", "when": {"data": "a/b"}, "do": [{"notify": "y"}]}]`)
	a, b := s.rules[0], s.rules[1]
	if err := s.start(a, "test", false); err != nil {
		t.Fatal(err)
	}
	if err := s.start(a, "test", false); err == nil || !strings.Contains(err.Error(), "less than 1 hour") {
		t.Errorf("cooling down: %v", err)
	}
	if err := s.start(a, "run now", true); err != nil {
		t.Errorf("run now doesn't wait for the cooldown: %v", err)
	}
	a.st.Last = time.Now().Add(-2 * time.Hour)
	if err := s.start(a, "test", false); err != nil {
		t.Errorf("cooled down: %v", err)
	}
	for i := range maxRunsPerMinute {
		if err := s.start(b, "test", false); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	if err := s.start(b, "test", false); err == nil || !strings.Contains(err.Error(), "looping") {
		t.Errorf("the loop guard holds it back: %v", err)
	}
	s.start(b, "test", false)
	held := 0
	for _, h := range s.history {
		if len(h.Steps) == 1 && h.Steps[0].Step == "held back" {
			held++
		}
	}
	if held != 1 || len(s.history) != 3+maxRunsPerMinute+1 {
		t.Errorf("one history entry for being held back: %d of %d", held, len(s.history))
	}
	b.recent[0] = time.Now().Add(-61 * time.Second)
	if err := s.start(b, "test", false); err != nil {
		t.Errorf("a minute later it may run again: %v", err)
	}
}

func TestTickAndCatchUp(t *testing.T) {
	loc := rome(t)
	at := func(h, m int) time.Time { return time.Date(2026, 11, 13, h, m, 0, 0, loc) }
	rules := `[{"id": "up", "when": {"every": {"n": 1, "unit": "day", "at": ["08:00"]}}, "do": [{"notify": "morning"}], "catchUp": "1h"},
		{"id": "no", "when": {"every": {"n": 1, "unit": "day", "at": ["08:00"]}}, "do": [{"notify": "no catch-up"}]},
		{"id": "if", "when": {"every": {"n": 1, "unit": "day", "at": ["09:00"]}}, "if": {"value": "a/b cpu", "below": 10}, "do": [{"notify": "idle"}]}]`
	ran := func(s *scheduler) (ids []string) {
		for _, h := range s.history {
			ids = append(ids, h.Rule)
		}
		return ids
	}

	// Started at 08:30, the engine before stopped at 07:50: the 08:00 run is made up, once.
	s := testScheduler(t, rules)
	s.alive = at(7, 50)
	s.tick(at(8, 30))
	s.tick(at(8, 31))
	if got := ran(s); strings.Join(got, ",") != "up" || !strings.HasPrefix(s.history[0].Why, "making up the run of Fri 13 Nov 08:00") {
		t.Errorf("made up: %v %+v", got, s.history)
	}
	for _, tc := range []struct {
		name  string
		alive time.Time
		last  time.Time
		now   time.Time
	}{
		{"it was running at 08:00", at(8, 10), time.Time{}, at(8, 30)},
		{"it ran already", at(7, 50), at(8, 0), at(8, 30)},
		{"too late", at(7, 50), time.Time{}, at(9, 5)},
		{"nothing kept", time.Time{}, time.Time{}, at(8, 30)},
	} {
		s := testScheduler(t, rules)
		s.alive, s.rules[0].st.Last = tc.alive, tc.last
		s.tick(tc.now)
		if got := ran(s); len(got) != 0 {
			t.Errorf("%s: ran %v", tc.name, got)
		}
	}

	// Due runs: on time, skipped, paused, with a condition, and missed while asleep.
	s = testScheduler(t, rules)
	for _, r := range s.rules {
		r.next = r.sched.next(at(7, 0))
	}
	s.rules[1].st.Skip = at(8, 0)
	s.tick(at(8, 0))
	if got := ran(s); strings.Join(got, ",") != "up" || !s.rules[1].st.Skip.IsZero() || !strings.Contains(s.rules[1].st.Result, "as asked") {
		t.Errorf("on time, and skipped: %v %+v", got, s.rules[1].st)
	}
	if !s.rules[0].next.Equal(time.Date(2026, 11, 14, 8, 0, 0, 0, loc)) {
		t.Errorf("next: %v", s.rules[0].next)
	}
	s.msg("a/b", map[string]any{"cpu": 50.0}, at(8, 59))
	s.tick(at(9, 0))
	if len(s.history) != 1 || !strings.Contains(s.rules[2].st.Result, "condition wasn't met") {
		t.Errorf("condition: %+v", s.rules[2].st)
	}
	s.msg("a/b", map[string]any{"cpu": 5.0}, at(9, 0))
	s.rules[0].next, s.rules[1].next = time.Time{}, time.Time{} // only the one with the condition now
	s.rules[2].next = at(9, 0).AddDate(0, 0, 1)
	s.tick(at(9, 0).AddDate(0, 0, 1))
	if got := ran(s); strings.Join(got, ",") != "if,up" || !s.history[0].OK {
		t.Errorf("condition met: %v", got)
	}

	// Paused, then asleep through a run: the missed run is noted, not done hours late.
	s = testScheduler(t, rules)
	s.rules[0].st.Paused = true
	s.rules[0].next, s.rules[1].next = at(8, 0), at(8, 0)
	s.tick(at(8, 0))
	if got := ran(s); strings.Join(got, ",") != "no" {
		t.Errorf("paused: %v", got)
	}
	s.rules[0].st.Paused = false
	s.tick(at(10, 0).AddDate(0, 0, 1))
	if got := ran(s); strings.Join(got, ",") != "no,up,no" || len(s.notices) != 1 ||
		!strings.HasPrefix(s.history[0].Why, "missed the run of Sat 14 Nov 08:00") || !strings.HasPrefix(s.history[1].Why, "missed the run of Sat 14 Nov 08:00") {
		t.Errorf("missed: %v %+v", got, s.history)
	}
}

func TestSavedState(t *testing.T) {
	dir := t.TempDir()
	rules := `[{"id": "a", "when": {"every": {"n": 1, "unit": "day", "at": ["08:00"]}}, "do": [{"notify": "x"}]}]`
	s := testScheduler(t, rules)
	s.dir, s.keep = dir, dir
	s.start(s.rules[0], "test", true)
	s.rules[0].st.Paused = true
	s.report()

	s2 := testScheduler(t, rules)
	s2.dir, s2.keep = dir, dir
	s2.load()
	if r := s2.rules[0]; !r.st.Paused || r.st.Last.IsZero() || len(s2.history) != 1 || len(s2.notices) != 1 || time.Since(s2.alive) > time.Minute {
		t.Errorf("not kept: %+v %+v", r.st, s2.history)
	}
	var st savedState
	b, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	if json.Unmarshal(b, &st) != nil || st.Rules["a"].Last.IsZero() {
		t.Errorf("state.json: %s", b)
	}
}

func TestControl(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out syncBuf
	s := testScheduler(t, `[{"id": "t", "name": "Morning", "when": {"every": {"n": 1, "unit": "day", "at": ["08:00"]}}, "do": [{"notify": "x"}]},
		{"id": "d", "when": {"data": "a/b"}, "do": [{"notify": "y"}]}]`)
	s.out, s.dir = &out, t.TempDir()
	s.keep = s.dir
	if err := s.listen(ctx); err != nil {
		t.Fatal(err)
	}
	tr := s.rules[0]
	tr.next = tr.sched.next(time.Now())
	for _, tc := range []struct{ cmd, id, reply, err string }{
		{"pause", "t", "Paused Morning", ""},
		{"skip", "t", "It will skip the run of", ""},
		{"skip", "t", "", "already skips"},
		{"skip", "d", "It will skip the next time it fires", ""},
		{"run", "t", "Running Morning", ""},
		{"resume", "t", "Resumed Morning", ""},
		{"jump", "t", "", "unknown command"},
		{"run", "zz", "", "no rule"},
		{"run", "", "", "needs the rule's id"},
	} {
		reply, err := tellEngine(s.dir, tc.cmd, tc.id)
		if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) || tc.err == "" && (err != nil || !strings.HasPrefix(reply, tc.reply)) {
			t.Errorf("%s %s: %q %v", tc.cmd, tc.id, reply, err)
		}
	}
	if tr.st.Paused || !tr.st.Skip.IsZero() || !s.rules[1].st.SkipOnce || len(s.notices) != 1 {
		t.Errorf("after the commands: %+v %+v", tr.st, s.notices)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var state struct {
		Rules []ruleView
	}
	json.Unmarshal([]byte(lines[len(lines)-1]), &state)
	if len(state.Rules) != 2 || state.Rules[0].State != "waiting" || state.Rules[0].Next.IsZero() || state.Rules[1].State != "watching" {
		t.Errorf("state: %+v", state.Rules)
	}
	if _, err := tellEngine(t.TempDir(), "run", "t"); err == nil || !strings.Contains(err.Error(), "isn't running") {
		t.Errorf("no engine: %v", err)
	}
}

// syncBuf is a bytes.Buffer safe to write from the scheduler while the test reads it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestSchedulerRun(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(st *State) {
		st.Instances["p"] = &Instance{Module: "probe", Settings: map[string]string{"mode": "fast"}}
		st.Instances["sched"] = &Instance{Module: "scheduler", RunAs: "kid"}
		st.Users["kid"] = &User{Modules: []string{"probe"}, Actions: []string{"probe/show"}, Dashboards: map[string]string{}}
	})
	var out syncBuf
	ctx, cancel := context.WithCancel(g.ctx)
	s := newScheduler(g.url, g.s.sourceKey("sched"), "when server/p mode = fast for 2: press server/p show\nevery 1s: press server/p peek\nwhen server/gone x > 1: press server/p show", time.Local, &out)
	s.client, s.dir = http.DefaultClient, t.TempDir()
	s.keep = s.dir
	done := make(chan bool)
	go func() { s.run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	var state struct{ Rules []map[string]any }
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		json.Unmarshal([]byte(lines[len(lines)-1]), &state)
		if len(state.Rules) == 3 && state.Rules[0]["ok"] == true && strings.Contains(fmt.Sprint(state.Rules[1]["result"]), "failed") {
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("the rules never ran: %s", out.String())
		}
	}
	if r := state.Rules[0]["result"].(string); !strings.HasPrefix(r, "pressed show: show role=server") || state.Rules[0]["state"] != "met" {
		t.Errorf("when rule: %v", state.Rules[0])
	}
	if r := state.Rules[1]["result"].(string); !strings.Contains(r, "403") {
		t.Errorf("kid may not press peek, so the scheduler may not either: %v", state.Rules[1])
	}
	if p, _ := state.Rules[2]["problem"].(string); !strings.Contains(p, "server/gone isn't a feed it may read") {
		t.Errorf("a removed source only stops the rules that read it: %v", state.Rules[2])
	}
	time.Sleep(300 * time.Millisecond) // the condition stays true: it must not press again
	presses := g.s.auditEntries(100, "what = ?", "Pressed Show on server/p")
	if len(presses) != 1 || presses[0].User != "kid" || presses[0].Via != "source sched" {
		t.Errorf("want one press, by kid through the scheduler: %+v", presses)
	}

	// Run now, through the control socket as the widget's action does it.
	if reply, err := tellEngine(s.dir, "run", state.Rules[0]["id"].(string)); err != nil || !strings.HasPrefix(reply, "Running") {
		t.Fatal(reply, err)
	}
	for start := time.Now(); len(g.s.auditEntries(100, "what = ?", "Pressed Show on server/p")) != 2; time.Sleep(50 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatal("run now didn't press")
		}
	}
}

func TestRuleQueryParse(t *testing.T) {
	q := `"query": "sum by (unit) (rate({module=\"logs\"} | level=\"error\" [5m]))"`
	rules, err := parseRules(`[
	{"id": "err", "when": {`+q+`, "op": ">", "value": 0.1, "for": "5m", "every": "30s", "again": "1h", "noData": "10m", "resolved": true},
	 "do": [{"notify": "Errors on {{.labels.unit}}: {{.value}}/s", "tone": "bad", "send": "server/alerts", "channels": "phone, mail", "title": "{{.rule}}"},
	        {"press": "server/desk-power", "button": "restart", "args": {"unit": "{{.labels.unit}}"}}]},
	{"when": {"query": "count_over_time({feed=\"desk/app\"}[10m])", "noData": "10m"}, "do": [{"notify": "desk/app went quiet"}]},
	{"when": {`+q+`}, "do": [{"notify": "x"}]},
	{"when": {`+q+`, "op": "=>", "value": 1}, "do": [{"notify": "x"}]},
	{"when": {`+q+`, "op": ">"}, "do": [{"notify": "x"}]},
	{"when": {`+q+`, "op": ">", "value": 1, "every": "5s"}, "do": [{"notify": "x"}]},
	{"when": {`+q+`, "op": ">", "value": 1, "every": {"n": 1, "unit": "minute"}}, "do": [{"notify": "x"}]},
	{"when": {`+q+`, "op": ">", "value": 1, "for": {"readings": 3}}, "do": [{"notify": "x"}]},
	{"when": {"every": {"n": 1, "unit": "day"}, "noData": "5m"}, "do": [{"notify": "x"}]},
	{"when": {"every": "1m"}, "do": [{"notify": "x"}]},
	{"when": {`+q+`, "op": ">", "value": 1}, "do": [{"notify": "x"}], "catchUp": "1h"},
	{"when": {`+q+`, "op": ">", "value": 1}, "do": [{"notify": "x", "send": "alerts"}]},
	{"when": {`+q+`, "op": ">", "value": 1}, "do": [{"notify": "x", "channels": "phone"}]},
	{"when": {`+q+`, "op": ">", "value": 1}, "do": [{"notify": "x", "send": "server/alerts", "channels": "phone;mail"}]},
	{"when": {`+q+`, "op": ">", "value": 1}, "do": [{"notify": "Errors on {{.labels.unit", "send": "server/alerts"}]},
	{"when": {`+q+`, "op": ">", "value": 1}, "do": [{"press": "server/x", "button": "y", "title": "t"}]},
	{"when": {`+q+`, "op": ">", "value": 1}, "do": [{"press": "server/x", "button": "y", "args": {"a": "{{end}}"}}]}
	]`, time.UTC)
	if err != nil || len(rules) != 17 {
		t.Fatal(len(rules), err)
	}
	r, quiet := rules[0], rules[1]
	if r.problem != "" || quiet.problem != "" {
		t.Fatal(r.problem, quiet.problem)
	}
	if r.kind != "query" || r.queryEvery != 30*time.Second || r.holdFor != 5*time.Minute || r.again != time.Hour || r.noData != 10*time.Minute || quiet.queryEvery != time.Minute {
		t.Errorf("query rule: %+v", r)
	}
	if want := `When sum by (unit) (rate({module="logs"} | level="error" [5m])) > 0.1 for 5 minutes, or it returns nothing for 10 minutes (checked every 30 seconds), again every 1 hour while it fires, and when it's resolved, notify server/alerts “Errors on {{.labels.unit}}: {{.value}}/s” (phone, mail), then press server/desk-power → restart (unit={{.labels.unit}})`; r.sentence != want {
		t.Errorf("sentence:\n%s\nwant\n%s", r.sentence, want)
	}
	if want := `When count_over_time({feed="desk/app"}[10m]) returns nothing for 10 minutes (checked every 1 minute), notify “desk/app went quiet”`; quiet.sentence != want {
		t.Errorf("sentence: %q", quiet.sentence)
	}
	for _, r := range rules[:2] { // the editor gets the rule as JSON and saves it back
		b, _ := json.Marshal(r.ruleDef)
		if back, _ := parseRules("["+string(b)+"]", time.UTC); back[0].problem != "" || back[0].sentence != r.sentence {
			t.Errorf("%s doesn't read back: %+v", b, back[0].problem)
		}
	}
	for i, want := range []string{"needs op and value", "op is >", "value: the number", "from 15s", "one of once, every, week, data or query",
		"for (for a query) is a time", "go with query", "one of once, every, week, data or query", "catchUp is for rules",
		"send is a server source", "channels and title go with send", "channels are names", "the template doesn't read",
		"send, channels and title go with notify", "args.a: the template doesn't read"} {
		if p := rules[i+2].problem; !strings.Contains(p, want) {
			t.Errorf("rule %d: problem %q, want %q", i+3, p, want)
		}
	}
}

// fakeQuery answers a query rule's queries from series, set by the test.
type fakeQuery struct {
	series []seriesValue
	err    error
	asked  []string
}

func (f *fakeQuery) run(_ context.Context, q string, from, to time.Time, step time.Duration) ([]seriesValue, error) {
	f.asked = append(f.asked, fmt.Sprintf("%s %s %s", q, to.Sub(from), step))
	return f.series, f.err
}

func unitSeries(kv ...any) (out []seriesValue) {
	for i := 0; i < len(kv); i += 2 {
		out = append(out, seriesValue{map[string]string{"unit": kv[i].(string)}, kv[i+1].(float64)})
	}
	return out
}

func noticeTexts(s *scheduler) (out []string) {
	for _, n := range s.notices {
		out = append([]string{n.Text}, out...) // oldest first
	}
	return out
}

func alertStates(s *scheduler, r *rule) string {
	var out []string
	for _, a := range s.view(r).Alerts {
		out = append(out, a.Labels["unit"]+":"+a.State)
	}
	return strings.Join(out, " ")
}

func TestRuleQueryAlerts(t *testing.T) {
	s := testScheduler(t, `[{"id": "e", "name": "Errors", "when": {"query": "rate({a=\"b\"}[5m])", "op": ">", "value": 1, "for": "5m", "again": "1h", "resolved": true},
		"do": [{"notify": "{{.state}} {{.labels.unit}} {{.value}} {{.labels.missing}}{{.rule}}"}]}]`)
	f := &fakeQuery{}
	s.query = f.run
	r := s.rules[0]
	t0 := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	for i, st := range []struct {
		at      time.Duration
		series  []seriesValue
		alerts  string
		state   string
		notices string
	}{
		{0, unitSeries("a", 2.0, "b", 0.5), "a:pending", "pending", ""},
		{4 * time.Minute, unitSeries("a", 2.0, "b", 0.5), "a:pending", "pending", ""},
		{5 * time.Minute, unitSeries("a", 3.0, "b", 2.0), "a:firing b:pending", "firing", "firing a 3 Errors"},
		{10 * time.Minute, unitSeries("a", 3.0, "b", 2.0), "a:firing b:firing", "firing", "firing a 3 Errors|firing b 2 Errors"},
		{64 * time.Minute, unitSeries("a", 3.0, "b", 2.0), "a:firing b:firing", "firing", "firing a 3 Errors|firing b 2 Errors"},
		{65 * time.Minute, unitSeries("a", 4.0, "b", 2.0), "a:firing b:firing", "firing", "firing a 3 Errors|firing b 2 Errors|firing a 4 Errors"},
		{70 * time.Minute, unitSeries("b", 0.5), "a:resolved b:resolved", "watching", "firing a 3 Errors|firing b 2 Errors|firing a 4 Errors|resolved b 0.5 Errors|resolved a 4 Errors"},
		{71 * time.Minute, unitSeries("b", 0.5, "c", 1.0), "a:resolved b:resolved", "watching", ""},
		{3 * time.Hour, unitSeries("b", 0.5), "", "watching", ""},
	} {
		f.series = st.series
		s.tick(t0.Add(st.at))
		if got := alertStates(s, r); got != st.alerts {
			t.Errorf("step %d: alerts %q, want %q", i, got, st.alerts)
		}
		if v := s.view(r); v.State != st.state {
			t.Errorf("step %d: state %q, want %q", i, v.State, st.state)
		}
		if got := strings.Join(noticeTexts(s), "|"); st.notices != "" && got != st.notices {
			t.Errorf("step %d: notices\n%s\nwant\n%s", i, got, st.notices)
		}
	}
	if f.asked[0] != `rate({a="b"}[5m]) 5m0s 1m0s` {
		t.Errorf("asked %q", f.asked[0])
	}
	s.tick(t0.Add(3*time.Hour + 30*time.Second))
	if len(f.asked) != 9 {
		t.Errorf("it runs every minute, not every second: %d queries", len(f.asked))
	}
	var whys []string
	for _, h := range s.history {
		whys = append([]string{h.Why}, whys...)
	}
	if want := `firing: {unit="a"} = 3|firing: {unit="b"} = 2|still firing: {unit="a"} = 4|resolved: {unit="b"} = 0.5|resolved: {unit="a"} = 4`; strings.Join(whys, "|") != want {
		t.Errorf("history:\n%s\nwant\n%s", strings.Join(whys, "|"), want)
	}

	// A query that fails is the rule's problem, and changes no alert.
	f.series = unitSeries("a", 5.0)
	s.tick(t0.Add(4 * time.Hour))
	f.err = errors.New("400 Bad Request: parse error at 3")
	s.tick(t0.Add(4*time.Hour + 5*time.Minute))
	if v := s.view(r); v.Problem != "the query failed: 400 Bad Request: parse error at 3" || alertStates(s, r) != "a:pending" {
		t.Errorf("failed query: %q %q", v.Problem, alertStates(s, r))
	}
	f.err = nil
	s.tick(t0.Add(4*time.Hour + 6*time.Minute))
	if v := s.view(r); v.Problem != "" || v.State != "firing" {
		t.Errorf("tried again: %+v", v)
	}

	// Paused: alerts move on and go in the history, but nothing runs. Skip once leaves out the next.
	n := len(s.notices)
	r.st.Paused = true
	f.series = unitSeries("a", 5.0, "z", 9.0)
	s.tick(t0.Add(4*time.Hour + 11*time.Minute))
	s.tick(t0.Add(4*time.Hour + 16*time.Minute))
	if len(s.notices) != n || s.history[0].Why != `firing: {unit="z"} = 9, while paused` {
		t.Errorf("paused: %d notices, %q", len(s.notices), s.history[0].Why)
	}
	r.st.Paused, r.st.SkipOnce = false, true
	f.series = unitSeries("a", 5.0, "z", 9.0, "y", 9.0)
	s.tick(t0.Add(4*time.Hour + 17*time.Minute))
	s.tick(t0.Add(4*time.Hour + 22*time.Minute))
	if len(s.notices) != n || r.st.SkipOnce || !strings.HasSuffix(s.history[0].Why, "skipped once, as asked") {
		t.Errorf("skipped once: %d notices, %+v", len(s.notices), s.history[0])
	}
	f.series = unitSeries("a", 5.0, "z", 9.0, "y", 9.0, "x", 9.0)
	s.tick(t0.Add(4*time.Hour + 23*time.Minute))
	s.tick(t0.Add(4*time.Hour + 28*time.Minute))
	if len(s.notices) != n+1 || s.notices[0].Text != "firing x 9 Errors" {
		t.Errorf("after the skip: %v", noticeTexts(s))
	}
}

func TestRuleQueryNoData(t *testing.T) {
	s := testScheduler(t, `[{"when": {"query": "count_over_time({feed=\"desk/app\"}[10m])", "noData": "10m"}, "do": [{"notify": "{{.state}} {{.noData}}"}]}]`)
	f := &fakeQuery{}
	s.query = f.run
	r := s.rules[0]
	t0 := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	s.tick(t0)
	if v := s.view(r); v.State != "pending" || len(v.Alerts) != 1 || !v.Alerts[0].NoData {
		t.Fatalf("no data yet: %+v", v)
	}
	s.tick(t0.Add(10 * time.Minute))
	if v := s.view(r); v.State != "firing" || len(s.notices) != 1 || s.notices[0].Text != "firing true" || s.history[0].Why != "firing: no data for 10 minutes" {
		t.Fatalf("no data for 10 minutes: %+v %+v", v, s.notices)
	}
	f.series = []seriesValue{{map[string]string{}, 3}}
	s.tick(t0.Add(11 * time.Minute))
	if v := s.view(r); v.State != "watching" || len(s.notices) != 1 || s.history[0].Why != "resolved: data again" || len(s.history[0].Steps) != 0 {
		t.Errorf("data again, without resolved: recorded, nothing run: %+v %+v", v, s.history[0])
	}

	// A rule that's busy (waiting, say) runs the alerts that came meanwhile after.
	r.running = true
	ev := s.alertEvent(r, &alert{State: "firing", Labels: map[string]string{}}, "firing")
	if err := s.start(r, ev.why, false, ev); err != nil || len(r.queued) != 1 {
		t.Fatalf("queued: %v %d", err, len(r.queued))
	}
	s.execute(context.Background(), r, time.Now(), []alertEvent{ev})
	if len(s.notices) != 3 || r.running || len(r.queued) != 0 {
		t.Errorf("both ran: %d notices", len(s.notices))
	}
}

func TestRuleNotifySend(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		got = append(got, req.Method+" "+req.URL.Path+" "+req.Header.Get("Authorization")+" "+string(b))
		if strings.Contains(string(b), "boom") {
			http.Error(w, "no channel phone", http.StatusBadGateway)
			return
		}
		io.WriteString(w, "sent to 2 channels")
	}))
	defer srv.Close()
	s := testScheduler(t, `[{"id": "e", "name": "Errors", "when": {"query": "rate({a=\"b c\"}[5m])", "op": ">", "value": 1},
		"do": [{"notify": "Errors on {{.labels.unit}}: {{printf \"%.1f\" .value}}/s\nnow", "tone": "bad", "send": "server/alerts", "channels": "phone,mail", "title": "{{.labels.unit}} errors"},
		       {"press": "server/desk-power", "button": "restart", "args": {"unit": "{{.labels.unit}}", "mode": "soft"}}]},
		{"id": "p", "when": {"every": {"n": 1, "unit": "day"}}, "do": [{"notify": "boom", "send": "server/alerts", "tone": "warn"}]}]`)
	s.base, s.token, s.client = srv.URL, "tok", srv.Client()
	s.query = (&fakeQuery{series: unitSeries("nginx", 2.25)}).run
	s.tick(time.Now())
	q := url.QueryEscape(`rate({a="b c"}[5m])`)
	want := []string{
		`POST /api/feeds/server/alerts/actions/send Bearer tok {"args":{"channels":"phone,mail","link":"` + srv.URL + `/explore?q=` + q + `","severity":"critical","text":"Errors on nginx: 2.2/s\nnow","title":"nginx errors"}}`,
		`POST /api/feeds/server/desk-power/actions/restart Bearer tok {"args":{"mode":"soft","unit":"nginx"}}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("sent:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	t.Setenv("UNIDASH_PUBLIC_URL", "https://dash.example.com/")
	if p := newScheduler("", "", "", time.UTC, io.Discard).public; p != "https://dash.example.com" {
		t.Errorf("public address for links: %q", p)
	}
	if h := s.history[0]; !h.OK || h.Steps[0].Result != "sent to server/alerts: sent to 2 channels" {
		t.Errorf("run: %+v", h)
	}
	got = nil
	s.start(s.rules[1], "run now", true)
	if len(got) != 1 || !strings.Contains(got[0], `"severity":"warning","text":"boom","title":"Every day, notify server/alerts “boom”"`) ||
		s.rules[1].st.OK || !strings.Contains(s.rules[1].st.Result, "no channel phone") || strings.Contains(got[0], "link") {
		t.Errorf("failed send: %v %+v", got, s.rules[1].st)
	}
}

func TestRuleQueryAPI(t *testing.T) {
	var asked url.Values
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		asked = req.URL.Query()
		if strings.HasPrefix(answer, "!") {
			http.Error(w, answer[1:], http.StatusBadRequest)
			return
		}
		io.WriteString(w, answer)
	}))
	defer srv.Close()
	s := testScheduler(t, "[]")
	s.base, s.client = srv.URL, srv.Client()
	to := time.Unix(1_800_000_000, 0)
	run := func(a string) ([]seriesValue, error) {
		answer = a
		return s.runQuery(context.Background(), `sum(rate({a="b"}[5m]))`, to.Add(-5*time.Minute), to, 30*time.Second)
	}
	out, err := run(`{"kind":"series","series":[{"labels":{"unit":"a"},"points":[{"t":1,"v":1},{"t":2,"v":7.5}]},{"labels":{"unit":"b"},"points":[]},{"points":[{"t":1,"v":3}]}],"stats":{}}`)
	if err != nil || len(out) != 2 || out[0].labels["unit"] != "a" || out[0].value != 7.5 || out[1].labels == nil || out[1].value != 3 {
		t.Errorf("series: %+v %v", out, err)
	}
	if asked.Get("q") != `sum(rate({a="b"}[5m]))` || asked.Get("from") != "1799999700000000000" || asked.Get("to") != "1800000000000000000" || asked.Get("step") != "30" {
		t.Errorf("asked %v", asked)
	}
	if out, err := run(`{"kind":"scalar","value":4}`); err != nil || len(out) != 1 || out[0].value != 4 {
		t.Errorf("scalar: %+v %v", out, err)
	}
	if _, err := run(`{"kind":"lines","lines":[]}`); err == nil || !strings.Contains(err.Error(), "count them") {
		t.Errorf("lines: %v", err)
	}
	if _, err := run(`!parse error: unexpected }`); err == nil || !strings.Contains(err.Error(), "parse error: unexpected }") {
		t.Errorf("error: %v", err)
	}
}

func TestRuleSettingParse(t *testing.T) {
	loc := rome(t)
	q := `"query": "rate({a=\"b\"}[5m])", "op": ">", "value": 1`
	rules, al, err := parseSetting(`{"rules": [{"id": "e", "when": {`+q+`}, "do": [{"notify": "x", "send": "route"}]},
		{"when": {`+q+`}, "do": [{"notify": "x", "send": "route", "channels": "phone"}]}],
	 "routes": [{"match": {"severity": "critical"}, "send": "server/pager", "channels": "phone"},
		{"match": {"unit": "=~nginx.*"}, "send": "server/alerts", "continue": true, "groupBy": ["host"], "repeat": "4h"},
		{"send": "server/mail", "groupWait": "1m", "groupInterval": "10m"},
		{"send": "alerts"}, {"match": {"unit": "=~("}, "send": "server/x"}, {"send": "server/x", "groupInterval": "5m"}, {"send": "server/x", "colour": "red"}],
	 "silences": [{"id": "s1", "match": {"unit": "a"}, "until": "2026-11-20T08:00", "comment": "fixing it", "by": "tony"},
		{"id": "s2", "match": {}, "until": "2026-11-20"}, {"id": "s3", "match": {"unit": "a"}, "until": "soon"}, {"id": "s4", "match": {"unit": "a"}, "until": "2026-11-20"}],
	 "quiet": [{"from": "22:00", "to": "07:00", "days": ["fri"], "except": {"severity": "critical"}}, {"from": "22:00", "to": "22:00"}]}`, loc)
	if err != nil || len(rules) != 2 {
		t.Fatal(rules, err)
	}
	if rules[0].problem != "" || !strings.Contains(rules[1].problem, "routes choose their own") || rules[0].sentence != `When rate({a="b"}[5m]) > 1 (checked every 1 minute), notify through the routes “x”` {
		t.Errorf("rules: %q %q %q", rules[0].problem, rules[1].problem, rules[0].sentence)
	}
	if len(al.routes) != 3 || len(al.silences) != 2 || len(al.quiet) != 1 {
		t.Fatalf("kept %d routes, %d silences, %d quiet times: %q", len(al.routes), len(al.silences), len(al.quiet), al.problems)
	}
	if d := al.routes[1].dest; !d.Group || d.Wait != 30*time.Second || d.Interval != 5*time.Minute || d.Repeat != 4*time.Hour || !al.routes[1].Continue {
		t.Errorf("route 2: %+v", d)
	}
	if d := al.routes[2].dest; d.Wait != time.Minute || d.Interval != 10*time.Minute || al.routes[0].dest.Group {
		t.Errorf("route 3: %+v", d)
	}
	if u := al.silences[0].until; !u.Equal(time.Date(2026, 11, 20, 8, 0, 0, 0, loc)) || !al.silences[1].until.Equal(endOfDay(time.Date(2026, 11, 20, 0, 0, 0, 0, loc), loc)) {
		t.Errorf("until: %v %v", u, al.silences[1].until)
	}
	want := []string{"route 4: send is", "route 5: match: unit", "route 6: groupInterval goes with", `route 7: json: unknown field "colour"`,
		"silence 2: match needs a label", "silence 3: until:", "quiet time 2: quiet hours need"}
	if strings.Join(al.problems, "|") == "" || len(al.problems) != len(want) {
		t.Fatalf("problems: %q", al.problems)
	}
	for i, w := range want {
		if !strings.HasPrefix(al.problems[i], w) {
			t.Errorf("problem %d: %q, want %q", i+1, al.problems[i], w)
		}
	}
	for _, bad := range []string{`{"rulez": []}`, `{"rules": {}}`, `{"rules": [`} {
		if _, _, err := parseSetting(bad, loc); err == nil {
			t.Errorf("%s should be refused", bad)
		}
	}
	if s := newScheduler("", "", `{"rules": [], "routes": [{"send": "x"}]}`, loc, io.Discard); !strings.HasPrefix(s.problem, "route 1: send is") {
		t.Errorf("the engine shows what's left out: %q", s.problem)
	}

	labels := map[string]string{"unit": "nginx.service", "severity": "critical"}
	for _, tc := range []struct {
		match map[string]string
		want  bool
	}{
		{map[string]string{"unit": "nginx.service"}, true},
		{map[string]string{"unit": "=nginx.service"}, true},
		{map[string]string{"unit": "!=nginx.service"}, false},
		{map[string]string{"unit": "=~nginx.*"}, true},
		{map[string]string{"unit": "=~nginx"}, false}, // the whole value, as in LogQL
		{map[string]string{"unit": "!~ssh.*"}, true},
		{map[string]string{"host": ""}, true}, // missing is empty
		{map[string]string{"host": "!=x"}, true},
		{map[string]string{"host": "=~.+"}, false},
		{map[string]string{"unit": "=~nginx.*", "severity": "warning"}, false},
		{map[string]string{}, true},
	} {
		ms, err := parseMatchers(tc.match)
		if err != nil || matchAll(ms, labels) != tc.want {
			t.Errorf("%v: %v %v", tc.match, !tc.want, err)
		}
	}

	q1 := al.quiet[0]                                                                  // 22:00 to 07:00, starting on Fridays
	day := func(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, loc) } // 13 Nov 2026 is a Friday
	for _, tc := range []struct {
		t    time.Time
		want bool
	}{{day(13, 23), true}, {day(14, 3), true}, {day(14, 7), false}, {day(14, 23), false}, {day(13, 3), false}, {day(13, 21), false}} {
		if q1.active(tc.t) != tc.want {
			t.Errorf("quiet at %v: %v", tc.t, !tc.want)
		}
	}
}

// sendServer stands in for notify sources: it keeps what each was sent.
type sent struct {
	to   string
	args map[string]string
}

func sendServer(t *testing.T, s *scheduler) *[]sent {
	var got []sent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in struct{ Args map[string]string }
		json.NewDecoder(req.Body).Decode(&in)
		got = append(got, sent{strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/api/feeds/"), "/actions/send"), in.Args})
		io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	s.base, s.client = srv.URL, srv.Client()
	return &got
}

func sv(v float64, kv ...string) seriesValue {
	l := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		l[kv[i]] = kv[i+1]
	}
	return seriesValue{l, v}
}

// fakeClock makes the engine's time t0 plus what at is given, and ticks then.
func fakeClock(s *scheduler, t0 time.Time) (at func(d time.Duration)) {
	now := t0
	s.clock = func() time.Time { return now }
	return func(d time.Duration) {
		now = t0.Add(d)
		s.tick(now)
	}
}

func sentList(got []sent) string {
	var out []string
	for _, x := range got {
		out = append(out, x.to+" "+x.args["channels"]+" "+x.args["title"]+": "+x.args["text"])
	}
	return strings.Join(out, "\n")
}

func TestRuleRoutes(t *testing.T) {
	s := testScheduler(t, `{"rules": [{"id": "e", "name": "Errors", "when": {"query": "q", "op": ">", "value": 1},
		"do": [{"notify": "{{.labels.unit}} at {{.value}}", "tone": "bad", "send": "route"}, {"notify": "{{.labels.unit}} fyi", "send": "route"}]}],
	 "routes": [{"match": {"severity": "critical", "unit": "=~nginx.*"}, "send": "server/pager", "continue": true},
		{"match": {"severity": "critical"}, "send": "server/alerts", "channels": "phone"},
		{"match": {"unit": "!~nginx.*"}, "send": "server/mail"}]}`)
	got := sendServer(t, s)
	s.query = (&fakeQuery{series: []seriesValue{sv(2, "unit", "nginx.service"), sv(3, "unit", "ssh.service")}}).run
	s.tick(time.Now())
	want := `  Errors: nginx.service at 2
server/alerts phone Errors: nginx.service at 2
server/alerts phone Errors: ssh.service at 3
server/mail  Errors: ssh.service fyi`
	if got := sentList(*got); got != "server/pager"+want {
		t.Errorf("sent:\n%s\nwant\nserver/pager%s", got, want)
	}
	if h := s.history[1]; h.OK || h.Steps[1].Result != `no route matches {rule="e", severity="info", unit="nginx.service"}` || !s.history[0].OK {
		t.Errorf("nginx's info notice has no route: %+v", h)
	}
}

func TestRuleGrouping(t *testing.T) {
	s := testScheduler(t, `{"rules": [{"id": "e", "name": "Errors", "when": {"query": "q", "op": ">", "value": 1},
		"do": [{"notify": "{{.labels.unit}} at {{.value}}", "send": "route"}]}],
	 "routes": [{"send": "server/alerts", "groupBy": ["host"], "groupWait": "30s", "groupInterval": "5m"}]}`)
	got := sendServer(t, s)
	f := &fakeQuery{series: []seriesValue{sv(2, "host", "h1", "unit", "a"), sv(2, "host", "h1", "unit", "b"), sv(2, "host", "h2", "unit", "c")}}
	s.query = f.run
	at := fakeClock(s, time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC))
	at(0)
	at(29 * time.Second)
	if len(*got) != 0 || s.history[0].Steps[0].Result != "grouped for server/alerts" {
		t.Fatalf("waits for the group: %s %+v", sentList(*got), s.history[0])
	}
	at(30 * time.Second)
	if want := "server/alerts  2 alerts: Errors: a at 2\nb at 2\nserver/alerts  Errors: c at 2"; sentList(*got) != want {
		t.Errorf("sent:\n%s\nwant\n%s", sentList(*got), want)
	}
	if h := s.history[0]; h.Name != "Notifications" || h.Why != "1 notification for server/alerts" || !h.OK {
		t.Errorf("history: %+v", h)
	}
	f.series = append(f.series, sv(5, "host", "h1", "unit", "d"))
	at(time.Minute)
	at(5 * time.Minute)
	if len(*got) != 2 {
		t.Fatalf("a later alert waits for the group's interval: %s", sentList(*got))
	}
	at(5*time.Minute + 30*time.Second)
	if len(*got) != 3 || (*got)[2].args["text"] != "d at 5" {
		t.Errorf("next batch: %s", sentList(*got))
	}
	at(20 * time.Minute)
	if len(s.box.Groups) != 0 {
		t.Errorf("idle groups go: %v", s.box.Groups)
	}
}

func TestRuleRepeat(t *testing.T) {
	s := testScheduler(t, `{"rules": [{"id": "e", "name": "Errors", "when": {"query": "q", "op": ">", "value": 1, "again": "1h"},
		"do": [{"notify": "{{.labels.unit}}", "send": "route"}, {"notify": "again {{.labels.unit}}"}]}],
	 "routes": [{"send": "server/alerts", "repeat": "4h"}]}`)
	got := sendServer(t, s)
	f := &fakeQuery{series: []seriesValue{sv(2, "unit", "a")}}
	s.query = f.run
	at := fakeClock(s, time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC))
	at(0)
	at(time.Hour)
	if len(*got) != 1 || len(s.notices) != 2 || s.history[0].Steps[0].Result != "its route repeats it every 4 hours" {
		t.Fatalf("again runs the rule, but the route repeats it itself: %s %d %+v", sentList(*got), len(s.notices), s.history[0])
	}
	at(4 * time.Hour)
	if len(*got) != 2 || (*got)[1].args["title"] != "Errors (still firing)" {
		t.Fatalf("repeated: %s", sentList(*got))
	}
	f.series = nil
	at(4*time.Hour + time.Minute)
	at(9 * time.Hour)
	if len(*got) != 2 || len(s.box.Repeats) != 0 {
		t.Errorf("resolved: no more repeats: %s %v", sentList(*got), s.box.Repeats)
	}
}

func TestRuleSilences(t *testing.T) {
	loc := rome(t)
	s := testScheduler(t, `{"rules": [{"id": "e", "name": "Errors", "when": {"query": "q", "op": ">", "value": 1},
		"do": [{"notify": "{{.labels.unit}}"}, {"notify": "{{.labels.unit}}", "send": "server/alerts", "tone": "bad"}]}],
	 "silences": [{"id": "s1", "match": {"unit": "a"}, "until": "2026-11-14T11:00", "by": "tony"}]}`)
	got := sendServer(t, s)
	f := &fakeQuery{series: []seriesValue{sv(2, "unit", "a"), sv(2, "unit", "b")}}
	s.query = f.run
	at := fakeClock(s, time.Date(2026, 11, 14, 10, 0, 0, 0, loc))
	var out bytes.Buffer
	s.out = &out
	at(0)
	if sentList(*got) != "server/alerts  Errors: b" || len(s.notices) != 1 || s.notices[0].Text != "b" {
		t.Fatalf("a is silenced: %s %+v", sentList(*got), s.notices)
	}
	if h := s.history[1]; h.Why != `firing: {unit="a"} = 2` || !h.OK || h.Steps[0].Result != "silenced by s1" || h.Steps[1].Result != "silenced by s1" {
		t.Errorf("history: %+v", h)
	}
	if v := s.view(s.rules[0]); v.Alerts[0].Silenced != "s1" || v.Alerts[1].Silenced != "" {
		t.Errorf("view: %+v %+v", v.Alerts[0], v.Alerts[1])
	}
	if !strings.Contains(out.String(), `"silences":[{"id":"s1","match":{"unit":"a"},"until":"2026-11-14T11:00","by":"tony","ends":"2026-11-14T11:00:00+01:00","active":true}]`) {
		t.Errorf("state: %s", out.String())
	}
	f.series = append(f.series, sv(2, "unit", "a", "host", "x"))
	at(2 * time.Hour)
	if len(*got) != 2 || len(s.notices) != 2 {
		t.Errorf("after the silence ends: %s %+v", sentList(*got), s.notices)
	}
}

func TestRuleQuietHours(t *testing.T) {
	loc := rome(t)
	rules := `{"rules": [{"id": "e", "name": "Errors", "when": {"query": "q", "op": ">", "value": 1, "resolved": true},
		"do": [{"notify": "warn {{.state}} {{.labels.unit}}", "tone": "warn", "send": "server/alerts"}, {"notify": "bad {{.state}} {{.labels.unit}}", "tone": "bad", "send": "server/alerts"}]}],
	 "quiet": [{"from": "22:00", "to": "07:00", "except": {"severity": "critical"}}]}`
	s := testScheduler(t, rules)
	s.keep = t.TempDir()
	got := sendServer(t, s)
	f := &fakeQuery{series: []seriesValue{sv(2, "unit", "a")}}
	s.query = f.run
	at := fakeClock(s, time.Date(2026, 11, 14, 23, 0, 0, 0, loc))
	at(0)
	f.series = append(f.series, sv(2, "unit", "b"))
	at(10 * time.Minute)
	f.series = f.series[:1]
	at(20 * time.Minute)
	if want := "server/alerts  Errors: bad firing a\nserver/alerts  Errors: bad firing b\nserver/alerts  Errors: bad resolved b"; sentList(*got) != want {
		t.Fatalf("critical goes out: \n%s\nwant\n%s", sentList(*got), want)
	}
	if len(s.box.Held) != 1 || s.box.Held[0].Text != "warn firing a" || s.history[0].Steps[0].Result != "held for the end of quiet hours" {
		t.Fatalf("held, and b dropped as it was resolved: %+v", s.box.Held)
	}
	if v := s.view(s.rules[0]); !v.Alerts[0].Held {
		t.Errorf("view: %+v", v.Alerts[0])
	}
	s.report() // what's held lasts through the engine restarting
	s2 := testScheduler(t, rules)
	s2.keep = s.keep
	s2.load()
	if len(s2.box.Held) != 1 {
		t.Errorf("not kept: %+v", s2.box)
	}
	at(7*time.Hour + 59*time.Minute)
	if len(*got) != 3 {
		t.Fatalf("still quiet: %s", sentList(*got))
	}
	at(8 * time.Hour)
	if last := (*got)[len(*got)-1]; len(*got) != 4 || last.args["title"] != "Errors (held during quiet hours)" || last.args["text"] != "warn firing a" || last.args["severity"] != "warning" {
		t.Errorf("summary: %s", sentList(*got))
	}
	if len(s.box.Held) != 0 || s.history[0].Why != "1 notification for server/alerts, held during quiet hours" {
		t.Errorf("after: %+v %+v", s.box.Held, s.history[0])
	}
}
