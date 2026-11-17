package unidash

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIncidents(t *testing.T) {
	s := newLogTestServer(t, t.TempDir()) // incidents are in the log database, or PostgreSQL
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ann"] = &User{}
		st.Logins[hashToken("sess")] = &Login{User: "admin"}
		st.Logins[hashToken("ann")] = &Login{User: "ann"}
		st.Instances["alerts"] = &Instance{Module: "scheduler", Settings: map[string]string{}}
		return nil
	})
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	do := func(method, path, session, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session", Value: session})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	read := func(id int) *incidentView {
		t.Helper()
		var v incidentView
		if code, body := do("GET", fmt.Sprintf("/api/incidents/%d", id), "sess", ""); code != 200 || json.Unmarshal([]byte(body), &v) != nil {
			t.Fatalf("get %d: %d %s", id, code, body)
		}
		return &v
	}
	kinds := func(v *incidentView) (out []string) {
		for _, e := range v.Timeline {
			out = append(out, e.Kind)
		}
		return out
	}

	// A scheduler rule's incident step opens one, and joins it again while it's open.
	rules, err := parseRules(`[{"id": "errors", "name": "Errors", "when": {"query": "vector(1)", "op": ">", "value": 0},
		"do": [{"incident": {"title": "Errors on {{.labels.unit}}", "severity": "major", "page": "platform"}}]}]`, time.UTC)
	if err != nil || rules[0].problem != "" {
		t.Fatal(err, rules[0].problem)
	}
	r := rules[0]
	if !strings.Contains(r.sentence, "open an incident") {
		t.Errorf("sentence: %s", r.sentence)
	}
	sch := newScheduler(ts.URL, s.sourceKey("alerts"), "[]", time.UTC, io.Discard)
	vars := r.vars()
	vars["labels"], vars["value"], vars["state"] = map[string]string{"unit": "nginx"}, 3.0, "firing"
	for _, want := range []string{"opened incident 1", "joined incident 1"} {
		if res, ok := sch.incident(t.Context(), r, r.Do[0], vars); !ok || res != want {
			t.Fatalf("step: %q %v, want %q", res, ok, want)
		}
	}
	vars["state"] = "resolved"
	if _, ok := sch.incident(t.Context(), r, r.Do[0], vars); !ok {
		t.Error("a resolution failed")
	}
	v := read(1)
	if v.Title != "Errors on nginx" || v.Severity != "major" || v.By != "source alerts" || v.Page != "platform" ||
		strings.Join(kinds(v), " ") != "opened alert page" {
		t.Fatalf("opened: %+v %v", v.Incident, kinds(v))
	}

	// Its alert's later resolution and firing join its timeline, from the scheduler's messages.
	f := s.hub.ensureIn(1, "server/alerts", "scheduler", false)
	f.setKeep(1)
	since := time.Now().Add(time.Second).UTC() // firings after it opened
	tell := func(state string, at time.Time) {
		s.hub.publish(f, []byte(fmt.Sprintf(`{"rules":[{"id":"errors","name":"Errors","alerts":[{"labels":{"unit":"nginx"},"state":%q,"since":%q,"value":3}]}]}`, state, at.Format(time.RFC3339Nano))))
		s.joinAlerts()
	}
	tell("firing", since) // the firing it joined with
	tell("resolved", since.Add(10*time.Second))
	tell("resolved", since.Add(10*time.Second))
	tell("firing", since.Add(20*time.Second))
	if got := strings.Join(kinds(read(1)), " "); got != "opened alert page alert alert" {
		t.Errorf("alerts joined: %s", got)
	}

	// People work on it: roles, status, notes; resolving closes it, another status opens it again.
	if code, _ := do("PUT", "/api/incidents/1", "", `{"status": "identified"}`); code != 401 {
		t.Errorf("a guest changed it: %d", code)
	}
	for _, bad := range []string{`{"status": "fixed"}`, `{"severity": "huge"}`, `{"roles": {"commander": "nobody"}}`, `{"roles": {"Bad Role!": "ann"}}`, `{"title": ""}`} {
		if code, _ := do("PUT", "/api/incidents/1", "ann", bad); code != 400 {
			t.Errorf("took %s: %d", bad, code)
		}
	}
	if code, body := do("PUT", "/api/incidents/1", "ann", `{"status": "identified", "roles": {"commander": "ann", "scribe": "admin"}}`); code != 204 {
		t.Fatalf("put: %d %s", code, body)
	}
	if code, _ := do("POST", "/api/incidents/1/notes", "ann", `{"text": "nginx | restarted\nall good"}`); code != 204 {
		t.Errorf("note: %d", code)
	}
	s.logAudit(auditEntry{User: "ann", What: "Pressed Restart on server/web", Target: "feed:server/web", OK: true, Org: 1})
	if code, _ := do("PUT", "/api/incidents/1", "ann", `{"status": "resolved", "summary": "nginx ran out of workers."}`); code != 204 {
		t.Errorf("resolve: %d", code)
	}
	v = read(1)
	if v.End == 0 || v.Status != "resolved" || v.Roles["commander"] != "ann" || !strings.Contains(strings.Join(kinds(v), " "), "action") {
		t.Errorf("resolved: %+v %v", v.Incident, kinds(v))
	}
	code, md := do("GET", "/api/incidents/1/summary", "ann", "")
	for _, want := range []string{"# Incident 1: Errors on nginx", "- **Commander:** ann", "## Summary\n\nnginx ran out of workers.", `Note: nginx \| restarted<br>all good`, "| Resolved |"} {
		if code != 200 || !strings.Contains(md, want) {
			t.Errorf("summary lacks %q: %s", want, md)
		}
	}
	if code, body := do("GET", "/api/incidents?status=open", "ann", ""); body != "[]\n" {
		t.Errorf("open: %d %s", code, body)
	}
	if _, body := do("GET", "/api/incidents?q=WORKERS", "ann", ""); !strings.Contains(body, `"id":1`) || strings.Contains(body, "timeline") {
		t.Errorf("search: %s", body)
	}
	if code, _ := do("PUT", "/api/incidents/1", "ann", `{"status": "monitoring"}`); code != 204 || read(1).End != 0 {
		t.Errorf("opened again: %d", code)
	}

	// From an alert, by hand: a new one, then the same alert joins it.
	alert := `{"alert": {"source": "alerts", "rule": "disk", "name": "Disk full", "labels": {"host": "nas"}, "value": 97}, "commander": "ann"}`
	for _, want := range []string{`{"id":2,"joined":false}`, `{"id":2,"joined":true}`} {
		if code, body := do("POST", "/api/incidents", "ann", alert); code != 200 || strings.TrimSpace(body) != want {
			t.Errorf("from an alert: %d %s, want %s", code, body, want)
		}
	}
	if v := read(2); v.Title != "Disk full" || v.Roles["commander"] != "ann" || v.Alerts[`alerts/disk {host="nas"}`] != "firing" {
		t.Errorf("from an alert: %+v", v.Incident)
	}
	if code, _ := do("POST", "/api/incidents", "ann", `{"alert": {"source": "nope", "rule": "x"}}`); code != 400 {
		t.Errorf("an alert of no source: %d", code)
	}
	if code, _ := do("DELETE", "/api/incidents/2", "ann", ""); code != 403 {
		t.Errorf("a member deleted one: %d", code)
	}
	if code, _ := do("DELETE", "/api/incidents/2", "sess", ""); code != 204 {
		t.Errorf("delete: %d", code)
	}
	var what []string
	for _, e := range s.auditEntries(50, "target LIKE 'incident:%'") {
		what = append(what, e.What)
	}
	if !strings.Contains(strings.Join(what, ";"), "Added a note to incident 1") || !strings.Contains(strings.Join(what, ";"), "Deleted incident 2") {
		t.Errorf("audit: %v", what)
	}
}

func TestIncidentTimelineCap(t *testing.T) {
	inc := &Incident{}
	for i := range maxTimeline - 1 {
		inc.add(IncidentEvent{T: int64(i), Kind: map[bool]string{true: "alert", false: "note"}[i%2 == 0]})
	}
	if !inc.add(IncidentEvent{Kind: "note"}) || !inc.add(IncidentEvent{Kind: "note"}) || len(inc.Timeline) != maxTimeline || inc.Timeline[0].Kind != "note" {
		t.Fatalf("cap: %d %v", len(inc.Timeline), inc.Timeline[0])
	}
	full := &Incident{Timeline: make([]IncidentEvent, maxTimeline)}
	if full.add(IncidentEvent{Kind: "note"}) {
		t.Error("took one past the cap without alerts to drop")
	}
}

// TestIncidentsMoved: incidents the state kept, from before they had a table, move into it with their ids.
func TestIncidentsMoved(t *testing.T) {
	s := newLogTestServer(t, t.TempDir())
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	s.st.update(func(st *State) error {
		st.Incidents = map[string]*Incident{"7": {ID: 7, Title: "Old one", Severity: "minor", Status: "resolved", Start: 1000, End: 2000,
			Timeline: []IncidentEvent{{T: 1000, Kind: "opened", Text: "Opened, minor"}}}}
		return nil
	})
	inc, err := s.loadIncident(1, 7)
	if err != nil || inc.Title != "Old one" || inc.End != 2000 || len(inc.Timeline) != 1 {
		t.Fatalf("moved: %+v %v", inc, err)
	}
	if s.st.view(func(st *State) { err = fmt.Errorf("%d left", len(st.Incidents)) }); err.Error() != "0 left" {
		t.Error(err)
	}
	db, _ := s.incidentDB()
	var id int
	if err := db.QueryRow(`INSERT INTO _incidents (org, start, "end", doc) VALUES (1, 3000, 0, '{}') RETURNING id`).Scan(&id); err != nil || id != 8 {
		t.Errorf("the next id: %d %v", id, err)
	}
	if _, err := s.loadIncident(2, 7); err != errNotFound {
		t.Errorf("another organization's: %v", err)
	}
}

// TestSnapshotOps: a snapshot keeps what the SLO and Incidents widgets asked the API for, as they ask it.
func TestSnapshotOps(t *testing.T) {
	t.Parallel()
	s, call := snapshotServer(t)
	s.st.update(func(st *State) error {
		st.SLOs = map[string]*SLO{"api": {Name: "API", Target: 99, Window: "7d", Good: "vector(1)", Total: "vector(1)"}}
		d := *st.Dashboards["home"]
		d.Widgets = append(slices.Clone(d.Widgets), &Widget{ID: "s", Feed: "query", Kind: "slo", Options: json.RawMessage(`{"slo":"api"}`), X: 0, Y: 2, W: 3, H: 3},
			&Widget{ID: "i", Feed: "query", Kind: "incidents", X: 3, Y: 2, W: 4, H: 3})
		st.Dashboards["home"] = &d
		return nil
	})
	if code, body, _ := call("POST", "/api/incidents", "ann", `{"title": "Disk full"}`); code != 200 {
		t.Fatalf("incident: %d %s", code, body)
	}
	key, _ := takeSnap(t, call, "ann", 3600)
	_, body, _ := call("GET", "/api/snapshots/"+key, "", "")
	var sn struct{ APIs map[string]answer }
	json.Unmarshal([]byte(body), &sn)
	if a := sn.APIs["/api/slos/api"]; !strings.Contains(string(a.Data), `"name":"API"`) {
		t.Errorf("SLO: %+v", a)
	}
	if a := sn.APIs["/api/incidents?limit=50&status=open"]; !strings.Contains(string(a.Data), `"title":"Disk full"`) {
		t.Errorf("incidents: %+v (%v)", a, sn.APIs)
	}
}

// TestIncidentsBackup: a backup carries the incidents, and restoring it brings them back (in PostgreSQL with -db,
// else as part of the log database).
func TestIncidentsBackup(t *testing.T) {
	s := newLogTestServer(t, t.TempDir())
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	db, err := s.incidentDB()
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(`INSERT INTO _incidents (org, start, "end", doc) VALUES (1, 1000, 0, '{"title":"Kept"}')`)
	bk, err := s.backup("manual")
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(`DELETE FROM _incidents`)
	if err := s.restore(filepath.Join(s.backupDir(), bk.Name), true); err != nil {
		t.Fatal(err)
	}
	if db, err = s.incidentDB(); err != nil {
		t.Fatal(err)
	}
	if list, err := readIncidents(db, "org = 1"); err != nil || len(list) != 1 || list[0].Title != "Kept" {
		t.Errorf("restored: %+v %v", list, err)
	}
}

// TestPGIncidentRace: two instances on one PostgreSQL taking the same alert at once open one incident between them;
// every other call joins it.
func TestPGIncidentRace(t *testing.T) {
	testPG = pgURL(t)
	defer func() { testPG = "" }()
	a := newLogTestServer(t, t.TempDir())
	t.Cleanup(func() { a.closeLogStore(); a.closeLogDB() })
	a.st.update(func(st *State) error {
		st.Users["ann"] = &User{}
		st.Logins[hashToken("ann")] = &Login{User: "ann"}
		st.Instances["alerts"] = &Instance{Module: "scheduler", Settings: map[string]string{}}
		return nil
	})
	b := newLogTestServer(t, t.TempDir()) // reads the state a saved
	t.Cleanup(func() { b.closeLogStore(); b.closeLogDB() })
	for _, s := range []*Server{a, b} {
		if _, err := s.incidentDB(); err != nil {
			t.Fatal(err)
		}
	}
	handlers := []http.Handler{a.handler(), b.handler()}
	body := `{"alert": {"source": "alerts", "rule": "disk", "name": "Disk full", "labels": {"host": "nas"}}}`
	var wg sync.WaitGroup
	start := make(chan struct{})
	answers := make([]string, 20)
	for i := range answers {
		wg.Go(func() {
			<-start
			req := httptest.NewRequest("POST", "/api/incidents", strings.NewReader(body))
			req.AddCookie(&http.Cookie{Name: "session", Value: "ann"})
			rec := httptest.NewRecorder()
			handlers[i%2].ServeHTTP(rec, req)
			answers[i] = fmt.Sprint(rec.Code, " ", strings.TrimSpace(rec.Body.String()))
		})
	}
	close(start)
	wg.Wait()
	opened, joined, id := 0, 0, ""
	for _, ans := range answers {
		switch {
		case strings.HasSuffix(ans, `"joined":false}`):
			opened++
		case strings.HasSuffix(ans, `"joined":true}`):
			joined++
		}
		if this, _, _ := strings.Cut(ans, ","); !strings.HasPrefix(ans, `200 {"id":`) || id != "" && this != id {
			t.Errorf("an answer: %s", ans)
		} else {
			id = this
		}
	}
	db, _ := a.incidentDB()
	var n int
	db.QueryRow(`SELECT count(*) FROM _incidents WHERE "end" = 0`).Scan(&n)
	if opened != 1 || joined != 19 || n != 1 {
		t.Errorf("opened %d, joined %d, open incidents %d", opened, joined, n)
	}

	// Resolved, the alert opens a new one; the old one can't open again while that one is open.
	first, _ := strconv.Atoi(strings.TrimPrefix(id, `200 {"id":`))
	if _, err := a.changeIncident(1, first, func(inc *Incident) error { inc.End, inc.Status = 1, "resolved"; return nil }); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/incidents", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "session", Value: "ann"})
	handlers[1].ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"joined":false`) {
		t.Errorf("after it was resolved: %s", rec.Body.String())
	}
	if _, err := b.changeIncident(1, first, func(inc *Incident) error { inc.End, inc.Status = 0, "investigating"; return nil }); err == nil || !strings.Contains(err.Error(), "another open incident") {
		t.Errorf("opened again beside the new one: %v", err)
	}
}
