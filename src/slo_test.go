package unidash

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// putRecorded publishes recording rules' values into server/recorded, as recordRule does: rule → value at t.
func putRecorded(s *Server, t time.Time, values map[string]float64) {
	var lines []rcvEntry
	for rule, v := range values {
		lines = append(lines, rcvEntry{TS: t.UTC().Format(time.RFC3339Nano), Line: fmt.Sprint(v), Level: "info", Labels: map[string]string{"rule": rule}, Fields: map[string]any{"value": v}})
	}
	msg, _ := json.Marshal(map[string]any{"lines": lines})
	f := s.hub.ensureIn(1, "server/"+recordedModule, recordedModule, false)
	f.setKeep(recordedManifest.Keep)
	s.hub.publish(f, msg)
}

func TestSLOStatusAndBurnRules(t *testing.T) {
	s, get := queryRig(t)
	o := &SLO{Name: "API", Target: 99.5, Window: "7d", Good: `sum(count_over_time({module="logs"} | level != "error" [5m]))`, Total: `sum(count_over_time({module="logs"}[5m]))`,
		Alerts: &SLOAlerts{Source: "alerts", Incident: true, Page: "platform"}}
	if err := o.check(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(sloEvery)
	for i := range 12 { // an hour of 99 good in 100
		putRecorded(s, now.Add(-time.Duration(i)*sloEvery), map[string]float64{"slo:api:good": 99, "slo:api:total": 100})
	}
	putRecorded(s, now.Add(-2*time.Hour), map[string]float64{"slo:api:total": 50}) // none good at all: all bad
	s.hub.logs.Load().sync()

	st := s.sloStatus(t.Context(), "api", o, now, true)
	near := func(p *float64, want float64) bool { return p != nil && *p > want-1e-6 && *p < want+1e-6 }
	if st.Good != 1188 || st.Total != 1250 || !near(st.SLI, 95.04) || st.Remaining > -8.9 || st.Remaining < -9 {
		t.Errorf("status: good %v total %v sli %v remaining %v (%s)", st.Good, st.Total, *st.SLI, st.Remaining, st.Problem)
	}
	if !near(st.Burn["1h"], 2) || st.Burn["3d"] == nil || *st.Burn["3d"] < 9 {
		t.Errorf("burn: 1h %v 3d %v", *st.Burn["1h"], st.Burn["3d"])
	}
	if len(st.Points) != 2 || st.Points[1].T != now.UnixMilli() || !near(st.Points[0].SLI, 0) || !near(&st.Points[0].Remaining, -199) || !near(&st.Points[1].Remaining, st.Remaining) {
		t.Errorf("points: %+v", st.Points)
	}
	if st.Problem != "alerts: there's no scheduler source alerts" {
		t.Errorf("problem: %q", st.Problem)
	}

	rules := o.alertRules("api")
	if len(rules) != 3 || rules[0].ID != "slo-api-fast" || rules[2].ID != "slo-api-slow" || rules[0].Do[0].Incident == nil || len(rules[2].Do) != 1 {
		t.Fatalf("rules: %+v", rules)
	}
	for _, d := range rules {
		if _, err := compile(d, time.Local); err != nil {
			t.Fatalf("%s: %v", d.ID, err)
		}
	}
	// The slow burn (3d and 6h over 1×) fires at 2× the budget's pace; the fast one (14.4×) doesn't. The query runs
	// as the scheduler runs it, through the API.
	ask := func(q string) string {
		_, body := get(fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&step=60", urlq(q), now.Unix()-300, now.Unix()), "sess")
		return body
	}
	if body := ask(rules[2].When.Query); !strings.Contains(body, `"labels":{"slo":"api"}`) {
		t.Errorf("slow burn: %s", body)
	}
	if body := ask(rules[0].When.Query); strings.Contains(body, `"slo"`) {
		t.Errorf("fast burn fired: %s", body)
	}
}

func TestSLOFeedRecording(t *testing.T) {
	t.Parallel()
	s, _ := queryRig(t)
	one := 1.0
	o := &SLO{Name: "Probe", Target: 99, Window: "7d", Feed: "server/recorded", Field: "up", Op: "==", Value: &one}
	if err := o.check(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f := s.hub.ensureIn(1, "server/"+recordedModule, recordedModule, false)
	var lines []rcvEntry
	for i, up := range []float64{1, 1, 0, 1} {
		lines = append(lines, rcvEntry{TS: now.Add(-time.Duration(i+1) * time.Second).UTC().Format(time.RFC3339Nano), Line: "check", Labels: map[string]string{"check": "web"}, Fields: map[string]any{"up": up}})
	}
	msg, _ := json.Marshal(map[string]any{"lines": lines})
	s.hub.publish(f, msg)
	s.hub.logs.Load().sync()
	for _, r := range o.recording("probe") {
		if err := s.recordRule(t.Context(), r, now); err != nil {
			t.Fatal(r.Query, err)
		}
	}
	s.hub.logs.Load().sync()
	st := s.sloStatus(t.Context(), "probe", o, now.Add(time.Second), false)
	if st.Good != 3 || st.Total != 4 {
		t.Errorf("good %v, total %v (%s)", st.Good, st.Total, st.Problem)
	}
}

func TestWithSLORules(t *testing.T) {
	extra := []ruleDef{{ID: "slo-x-fast"}}
	for in, want := range map[string]string{
		"":                                    `[{"id":"slo-x-fast"`,
		`[{"id":"r1"}]`:                       `[{"id":"r1"},{"id":"slo-x-fast"`,
		`{"rules":[{"id":"r1"}],"routes":[]}`: `{"routes":[],"rules":[{"id":"r1"},{"id":"slo-x-fast"`,
		`{"silences":[]}`:                     `{"rules":[{"id":"slo-x-fast"`,
	} {
		if got, err := withSLORules(in, extra); err != nil || !strings.HasPrefix(got, want) {
			t.Errorf("%s: %s %v", in, got, err)
		}
	}
	if _, err := withSLORules("every 30m: press server/x y", extra); err == nil {
		t.Error("took the old format")
	}
	if got, _ := withSLORules("every 30m: press server/x y", nil); got != "every 30m: press server/x y" {
		t.Error("changed rules without SLOs")
	}
}

func TestSLOAPI(t *testing.T) {
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ann"] = &User{}
		st.Logins[hashToken("sess")] = &Login{User: "admin"}
		st.Logins[hashToken("ann")] = &Login{User: "ann"}
		st.Instances["alerts"] = &Instance{Module: "scheduler", Settings: map[string]string{"rules": `[{"id":"r1","when":{"every":{"n":1,"unit":"day","at":["08:00"]}},"do":[{"wait":"1s"}]}]`}}
		st.Instances["old"] = &Instance{Module: "scheduler", Settings: map[string]string{"rules": "every 30m: press server/x y"}}
		st.Recording = []RecordingRule{{Name: "ok", Query: "vector(1)", Every: 60}, {Name: "all", Query: "vector(1)", Every: 60}}
	})
	h := s.handler()
	do := func(method, path, session, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session", Value: session})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	slo := `{"name": "API", "target": 99.9, "window": "28d", "goodRule": "ok", "totalRule": "all", "alerts": {"source": "alerts"}}`
	if code, body := do("PUT", "/api/slos/api", "ann", slo); code != 403 {
		t.Errorf("a member made one: %d %s", code, body)
	}
	for _, bad := range []string{`{"name": "x", "target": 100, "window": "28d", "goodRule": "ok", "totalRule": "all"}`,
		`{"name": "x", "target": 99, "window": "1d", "goodRule": "ok", "totalRule": "all"}`,
		`{"name": "x", "target": 99, "window": "7d", "goodRule": "ok", "totalRule": "nope"}`,
		`{"name": "x", "target": 99, "window": "7d", "goodRule": "ok", "totalRule": "all", "good": "vector(1)"}`,
		`{"name": "x", "target": 99, "window": "7d", "goodRule": "ok", "totalRule": "all", "alerts": {"source": "nope"}}`,
		`{"name": "x", "target": 99, "window": "7d", "goodRule": "ok", "totalRule": "all", "alerts": {"source": "old"}}`} {
		if code, _ := do("PUT", "/api/slos/x", "sess", bad); code != 400 {
			t.Errorf("took %s: %d", bad, code)
		}
	}
	before := alertRules(s.st.s, 1, nil)
	if code, body := do("PUT", "/api/slos/api", "sess", slo); code != 204 {
		t.Fatalf("put: %d %s", code, body)
	}
	// The scheduler source starts with the SLO's alert rules added, not saved in its settings.
	var in *Instance
	s.st.view(func(st *State) { in = st.Instances["alerts"] })
	set := s.sourceSettings("alerts", in)
	rules, err := parseRules(set["rules"], time.Local)
	if err != nil || len(rules) != 4 || rules[3].ID != "slo-api-slow" || rules[3].problem != "" || strings.Contains(in.Settings["rules"], "slo-") {
		t.Fatalf("rules: %v %d %q", err, len(rules), set["rules"])
	}
	if code, body := do("GET", "/api/slos", "ann", ""); code != 200 || !strings.Contains(body, `"id":"api"`) || !strings.Contains(body, `"remaining":1`) {
		t.Errorf("list: %d %s", code, body)
	}
	if code, body := do("GET", "/api/slos/api", "ann", ""); code != 200 || !strings.Contains(body, `"target":99.9`) {
		t.Errorf("get: %d %s", code, body)
	}
	if n := alertRules(s.st.s, 1, nil); n != before+3 {
		t.Errorf("alert rules counted: %d", n)
	}
	if code, _ := do("DELETE", "/api/slos/api", "sess", ""); code != 204 {
		t.Errorf("delete: %d", code)
	}
	if set := s.sourceSettings("alerts", in); strings.Contains(set["rules"], "slo-") {
		t.Errorf("rules after delete: %s", set["rules"])
	}
	if code, _ := do("GET", "/api/slos/api", "ann", ""); code != 404 {
		t.Errorf("gone: %d", code)
	}
}

func TestProvisionSLOs(t *testing.T) {
	s, p, write := provTest(t)
	write("slos/api.json", `[{"id": "api", "name": "API", "target": 99.9, "window": "30d", "goodRule": "ui", "totalRule": "ui"},
		{"id": "web", "name": "Web", "target": 99, "window": "7d", "good": "vector(1)", "total": "vector(1)", "editable": true}]`)
	write("slos/bad.json", `{"id": "Bad Id", "name": "x", "target": 99, "window": "7d", "good": "vector(1)", "total": "vector(1)"}`)
	p.pass(s, true)
	var api, web *SLO
	s.st.view(func(st *State) { api, web = st.SLOs["api"], st.SLOs["web"] })
	if api == nil || api.Provisioned != "slos/api.json" || api.Editable || web == nil || !web.Editable || len(s.st.s.SLOs) != 2 {
		t.Fatalf("provisioned: %+v %+v", api, web)
	}
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	if code, body := provCall(t, ts, "admin", 0, "DELETE", "/api/slos/api", ""); code != 409 {
		t.Errorf("deleted a provisioned SLO: %d %s", code, body)
	}
	if code, body := provCall(t, ts, "admin", 0, "PUT", "/api/slos/web", `{"name": "Web", "target": 98, "window": "7d", "good": "vector(1)", "total": "vector(1)"}`); code != 204 {
		t.Errorf("an editable one: %d %s", code, body)
	}
	write("slos/api.json", `[]`)
	p.pass(s, true)
	if s.st.view(func(st *State) { api = st.SLOs["api"] }); api != nil {
		t.Errorf("still there: %+v", api)
	}
}

// TestPGSLOsAndIncidents: SLOs and their fills are rows of the shared state, which another instance follows; the
// status, backfill and incident tests run with the state and tables in PostgreSQL.
func TestPGSLOsAndIncidents(t *testing.T) {
	u := pgURL(t)
	a, b := pgStore(t, t.TempDir(), u), pgStore(t, t.TempDir(), u)
	var mu sync.Mutex
	var seen []stateChange
	go b.listen(t.Context(), func(c []stateChange) {
		mu.Lock()
		seen = append(seen, c...)
		mu.Unlock()
	})
	saw := func(c stateChange) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			return slices.Contains(seen, c)
		}
	}
	a.update(func(st *State) error {
		st.SLOs = map[string]*SLO{"api": {Name: "API", Target: 99, Window: "7d", Good: "vector(1)", Total: "vector(1)", Alerts: &SLOAlerts{Source: "alerts"}}}
		st.SLOFills = map[string]*SLOFill{"api": {Of: "x", From: 1, Next: 2}}
		return nil
	})
	within(t, "the SLO", saw(stateChange{"slos", "api"}))
	within(t, "its fill", saw(stateChange{"sloFills", "api"}))
	b.view(func(st *State) {
		if o, f := st.SLOs["api"], st.SLOFills["api"]; o == nil || o.Alerts.Source != "alerts" || f == nil || f.Next != 2 {
			t.Errorf("b has %+v %+v", o, f)
		}
	})
	for name, test := range map[string]func(*testing.T){"status": TestSLOStatusAndBurnRules, "backfill": TestSLOBackfill,
		"incidents": TestIncidents, "moving incidents": TestIncidentsMoved, "incidents backup": TestIncidentsBackup} {
		t.Run(name, func(t *testing.T) {
			testPG = pgURL(t)
			defer func() { testPG = "" }()
			test(t)
		})
	}
}

// TestSLOBackfill: an SLO's past is filled in from the log lines there are, in place of what was recorded, once, and
// live recording takes over from the mark the fill ended on.
func TestSLOBackfill(t *testing.T) {
	s, _ := queryRig(t)
	now := time.Now()
	latest := now.Truncate(sloEvery)
	f := s.hub.ensure("desk/logs", "logs", false)
	good, total, after := 0, 0, 0
	for i := 1; i <= 90; i++ { // a line a minute for the last hour and a half, every fifth an error
		at, prio := now.Add(-time.Duration(i)*time.Minute), "6"
		if i%5 == 0 {
			prio = "3"
		}
		s.hub.publish(f, journal(at.Unix(), prio, "web.service", fmt.Sprint("request ", i)))
		switch {
		case at.Unix() > latest.Unix():
			after++
		case prio == "6":
			good, total = good+1, total+1
		default:
			total++
		}
	}
	putRecorded(s, latest.Add(-30*time.Minute), map[string]float64{"slo:web:good": 1000, "slo:web:total": 1000}) // from an older definition
	s.hub.logs.Load().sync()
	o := &SLO{Name: "Web", Target: 99, Window: "7d", Good: `sum(count_over_time({module="logs"} | level != "error" [5m]))`, Total: `sum(count_over_time({module="logs"}[5m]))`}
	s.st.update(func(st *State) error {
		st.SLOs = map[string]*SLO{"web": o}
		return nil
	})
	fill := func() *SLOFill {
		t.Helper()
		var fl *SLOFill
		for range 20 {
			s.fillSLOs(now)
			if s.st.view(func(st *State) { fl = st.SLOFills["web"] }); fl != nil && fl.Until != 0 {
				break
			}
		}
		if fl == nil || fl.Until != latest.UnixMilli() || fl.Problem != "" {
			t.Fatalf("fill: %+v", fl)
		}
		s.hub.logs.Load().sync()
		return fl
	}
	if st := s.sloStatus(t.Context(), "web", o, now, false); st.Fill == nil || st.Fill.Done {
		t.Errorf("before: %+v", st.Fill)
	}
	fill()
	st := s.sloStatus(t.Context(), "web", o, now, false)
	if int(st.Good) != good || int(st.Total) != total || st.Fill != nil {
		t.Errorf("filled: good %v total %v (want %d %d), fill %+v, %s", st.Good, st.Total, good, total, st.Fill, st.Problem)
	}
	s.st.update(func(st *State) error { // filled again: in place of what's there, not on top of it
		delete(st.SLOFills, "web")
		return nil
	})
	fill()
	if st := s.sloStatus(t.Context(), "web", o, now, false); int(st.Good) != good || int(st.Total) != total {
		t.Errorf("filled twice: good %v total %v", st.Good, st.Total)
	}
	s.recordSLOs(latest) // the fill took this mark
	s.recordSLOs(latest.Add(sloEvery))
	s.hub.logs.Load().sync()
	if st := s.sloStatus(t.Context(), "web", o, latest.Add(sloEvery), false); int(st.Total) != total+after {
		t.Errorf("recorded after the fill: total %v, want %d", st.Total, total+after)
	}
}

// TestSLOLateRefill: a result an agent sends late lands in a 5 minutes already recorded; the SLO fills its marks in
// again from there, so the result counts once, in its own 5 minutes.
func TestSLOLateRefill(t *testing.T) {
	s, _ := queryRig(t)
	now := time.Now()
	latest := now.Truncate(sloEvery)
	f := s.hub.ensure("desk/logs", "logs", false)
	for i := 10; i <= 60; i += 10 { // six good lines in the last hour, before the mark
		s.hub.publish(f, journal(latest.Add(-time.Duration(i)*time.Minute).Unix(), "6", "web.service", fmt.Sprint("ok ", i)))
	}
	s.hub.logs.Load().sync()
	o := &SLO{Name: "Web", Target: 99, Window: "7d", Good: `sum(count_over_time({module="logs"} | level != "error" [5m]))`, Total: `sum(count_over_time({module="logs"}[5m]))`}
	s.st.update(func(st *State) error {
		st.SLOs = map[string]*SLO{"web": o}
		return nil
	})
	fill := func() {
		t.Helper()
		var fl *SLOFill
		for range 20 {
			s.fillSLOs(now)
			if s.st.view(func(st *State) { fl = st.SLOFills["web"] }); fl != nil && fl.Until != 0 {
				break
			}
		}
		if fl == nil || fl.Until != latest.UnixMilli() {
			t.Fatalf("fill: %+v", fl)
		}
		s.hub.logs.Load().sync()
	}
	fill()
	if st := s.sloStatus(t.Context(), "web", o, now, false); st.Good != 6 || st.Total != 6 {
		t.Fatalf("before: good %v total %v", st.Good, st.Total)
	}
	at := latest.Add(-23 * time.Minute) // a bad one from while the agent was away
	s.hub.publishAt(f, journal(at.Unix(), "3", "web.service", "late"), at.UnixNano())
	s.hub.logs.Load().sync()
	s.rewindFills(latest)
	var fl *SLOFill
	if s.st.view(func(st *State) { fl = st.SLOFills["web"] }); fl == nil || fl.Until != 0 || fl.Next > at.Truncate(sloEvery).UnixMilli() {
		t.Fatalf("not rewound: %+v", fl)
	}
	s.slo.mu.Lock()
	late := s.slo.late
	s.slo.mu.Unlock()
	if late != 0 {
		t.Error("the late time is still noted after the rewind")
	}
	fill()
	if st := s.sloStatus(t.Context(), "web", o, now, false); st.Good != 6 || st.Total != 7 {
		t.Errorf("after: good %v total %v, want 6 and 7", st.Good, st.Total)
	}
	s.rewindFills(latest) // nothing late any more: nothing to do
	if s.st.view(func(st *State) { fl = st.SLOFills["web"] }); fl.Until == 0 {
		t.Error("rewound with nothing late")
	}
}

// TestSLOFillFast: days of the past with little in them are filled in one after another in one tick of the loop;
// slow ones go one a tick.
func TestSLOFillFast(t *testing.T) {
	s, _ := queryRig(t)
	now := time.Now()
	o := &SLO{Name: "Web", Target: 99, Window: "30d", Good: `sum(count_over_time({module="logs"} | level != "error" [5m]))`, Total: `sum(count_over_time({module="logs"}[5m]))`}
	s.st.update(func(st *State) error { st.SLOs = map[string]*SLO{"web": o, "api": o}; return nil })
	fills := func() (done int, next []int64) {
		s.st.view(func(st *State) {
			for _, f := range st.SLOFills {
				if f.Until != 0 {
					done++
				}
				next = append(next, f.Next)
			}
		})
		return done, next
	}
	defer func(c, n time.Duration) { sloFillCheap, sloFillTick = c, n }(sloFillCheap, sloFillTick)
	sloFillTick = time.Minute
	sloFillCheap = 0 // every part counts as slow: one a tick
	s.fillTick(now)
	if done, next := fills(); done != 0 || len(next) != 1 {
		t.Fatalf("slow parts: %d done, %d started", done, len(next))
	}
	sloFillCheap = time.Minute
	s.fillTick(now)
	if done, _ := fills(); done != 2 {
		t.Fatalf("cheap parts: %d of 2 SLOs filled in one tick", done)
	}
}
