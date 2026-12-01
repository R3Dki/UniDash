package unidash

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// snapshotServer has the logs module (with history) and the log store, users who may change "home" with different
// modules, and "home" with a widget of each module, a query panel and a $host variable.
func snapshotServer(t *testing.T) (*Server, func(method, path, who, body string) (int, string, http.Header)) {
	s := newTestServer(t)
	s.openLogDB()
	s.openLogStore()
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	snapRate.Lock()
	clear(snapRate.times)
	snapRate.Unlock()
	return s, shareRig(t, s, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ann"] = &User{Modules: []string{"logs"}, Dashboards: map[string]string{"home": "edit"}}
		st.Users["ed"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"home": "edit"}}
		st.Users["bob"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"home": "view"}}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home", Theme: map[string]string{}, Widgets: []*Widget{
			{ID: "a", Feed: "$host/logs", X: 0, Y: 0, W: 2, H: 2},
			{ID: "b", Feed: "desk/weather", X: 2, Y: 0, W: 2, H: 2},
			{ID: "c", Feed: "query", X: 4, Y: 0, W: 4, H: 2, Options: json.RawMessage(`{"query":"sum(count_over_time({feed=\"$host/logs\"}[1m]))"}`)},
		}, Variables: []*Variable{{Name: "host", Kind: "custom", Values: []string{"desk", "nas"}}}}
	})
}

type snapJSON struct {
	Name, By  string
	Expires   int64
	From, To  int64
	Dashboard struct {
		Slug       string
		Edit       bool
		CanControl bool
		Widgets    []Widget
	}
	Frames  []map[string]json.RawMessage
	History map[string]struct{ Points []json.RawMessage }
	Queries map[string]answer
}

func takeSnap(t *testing.T, call func(method, path, who, body string) (int, string, http.Header), who string, expires int) (key string, id int64) {
	t.Helper()
	now := time.Now().UnixMilli()
	body := fmt.Sprintf(`{"from":%d,"to":%d,"vars":{"host":["desk"]},"expires":%d}`, now-3600_000, now, expires)
	code, out, _ := call("POST", "/api/dashboards/home/snapshots", who, body)
	var res struct {
		ID  int64
		Key string
		URL string
	}
	if code != 200 || json.Unmarshal([]byte(out), &res) != nil || len(res.Key) < 26 || res.URL != "/s/"+res.Key {
		t.Fatalf("snapshot by %s: %d %s", who, code, out)
	}
	return res.Key, res.ID
}

func TestSnapshotData(t *testing.T) {
	s, call := snapshotServer(t)
	now := time.Now().Unix()
	logs, weather := s.hub.ensure("desk/logs", "logs", false), s.hub.ensure("desk/weather", "weather", false)
	for i := range 3 {
		s.hub.publish(logs, fmt.Appendf(nil, `{"n":"line %d","i":%d}`, i, 10+i))
	}
	s.hub.publish(weather, []byte(`{"temp":21,"secret":"weather data"}`))

	if code, _, _ := call("POST", "/api/dashboards/home/snapshots", "bob", `{"from":1,"to":2}`); code != http.StatusForbidden {
		t.Errorf("a viewer took a snapshot: %d", code)
	}
	if code, _, _ := call("POST", "/api/dashboards/home/snapshots", "", `{"from":1,"to":2}`); code != http.StatusUnauthorized {
		t.Errorf("a guest took a snapshot: %d", code)
	}
	if code, msg, _ := call("POST", "/api/dashboards/home/snapshots", "ann", `{"from":1,"to":2,"expires":123}`); code != http.StatusBadRequest {
		t.Errorf("a made-up expiry was taken: %d %s", code, msg)
	}

	key, _ := takeSnap(t, call, "ann", 3600)
	// A guest opens it: the page, then its data, without logging in.
	code, page, h := call("GET", "/s/"+key, "", "")
	if code != 200 || !strings.Contains(page, "/static/app.js") || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'self'") || h.Get("X-Robots-Tag") != "noindex" {
		t.Fatalf("snapshot page: %d %v %s", code, h, page)
	}
	code, body, _ := call("GET", "/api/snapshots/"+key, "", "")
	var sn snapJSON
	if code != 200 || json.Unmarshal([]byte(body), &sn) != nil {
		t.Fatalf("snapshot data: %d %s", code, body)
	}
	// Who took it isn't told to anyone with the link (security review, web L5).
	if sn.By != "" || sn.Name != "Home" || sn.Expires < now+3500 || sn.Dashboard.Slug != "home" || sn.Dashboard.Edit || sn.Dashboard.CanControl {
		t.Errorf("snapshot header: %+v", sn)
	}
	// Only what ann may see: no weather widget, frames or history.
	if strings.Contains(body, "weather") {
		t.Errorf("the snapshot holds what its maker may not see: %s", body)
	}
	var ids []string
	for _, w := range sn.Dashboard.Widgets {
		ids = append(ids, w.ID)
	}
	if strings.Join(ids, ",") != "a,c" {
		t.Errorf("widgets: %v", ids)
	}
	var msgs []string
	for _, f := range sn.Frames {
		if string(f["f"]) == `"desk/logs"` && f["d"] != nil {
			msgs = append(msgs, string(f["d"]))
		}
	}
	if len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1], `"line 2"`) {
		t.Errorf("the latest message isn't in the frames: %v", sn.Frames)
	}
	if h := sn.History["desk/logs"]; len(h.Points) == 0 {
		t.Errorf("no history for desk/logs: %+v", sn.History)
	}
	var a answer
	for k, v := range sn.Queries { // its key ends with the step and limit it was asked with
		if strings.HasPrefix(k, "q:sum(count_over_time({feed=\"desk/logs\"}[1m]))\n") && strings.HasSuffix(k, "\n100") {
			a = v
		}
	}
	if a.Data == nil {
		t.Errorf("the query panel's answer (with $host put in) isn't there: %+v", sn.Queries)
	}

	// The same snapshot by someone who sees every module holds the weather widget, so the data follows its maker.
	key2, _ := takeSnap(t, call, "ed", 0)
	if _, body, _ := call("GET", "/api/snapshots/"+key2, "", ""); !strings.Contains(body, "weather data") {
		t.Errorf("ed's snapshot lacks what ed sees: %s", body)
	}
	// The dashboard itself still needs a login.
	if code, _, _ := call("GET", "/api/dashboards/home", "", ""); code != http.StatusUnauthorized {
		t.Errorf("the dashboard opened without login: %d", code)
	}
	if code, _, _ := call("GET", "/api/snapshots/NOSUCHKEY", "", ""); code != http.StatusNotFound {
		t.Errorf("a wrong key: %d", code)
	}
}

// TestSnapshotKeyedHistory: a snapshot holds the history split by the keys its module widgets read (each, where,
// lists from history:), and the report drawn from it shows a series of each value.
func TestSnapshotKeyedHistory(t *testing.T) {
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.lock.Close() })
	usePGForTest(t, st)
	sys := &Module{ID: "sys", Manifest: Manifest{Keep: 1, Table: Columns{"cpu": "real"},
		Tables:  map[string]TableSpec{"fs": {From: "fs", Columns: Columns{"mount": "text", "used": "int"}}},
		History: &HistorySpec{Key: []string{"fs/mount"}},
		Layout:  []map[string]any{{"element": "chart", "series": []any{map[string]any{"key": "fs/used", "each": "mount"}}}}}}
	if err := sys.Manifest.check("sys"); err != nil {
		t.Fatal(err)
	}
	s := newServer(t.Context(), st, map[string]*Module{"sys": sys}, "")
	sharedForTest(t, s)
	s.openLogDB()
	t.Cleanup(s.closeLogDB)
	snapRate.Lock()
	clear(snapRate.times)
	snapRate.Unlock()
	call := shareRig(t, s, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home", Theme: map[string]string{}, Widgets: []*Widget{{ID: "a", Feed: "desk/sys", W: 4, H: 3}}}
	})
	s.hub.publish(s.hub.ensure("desk/sys", "sys", false), []byte(`{"cpu":1,"fs":[{"mount":"/","used":5},{"mount":"/home","used":7}]}`))
	s.hub.db.Load().flush()
	key, _ := takeSnap(t, call, "admin", 0)
	_, body, _ := call("GET", "/api/snapshots/"+key, "", "")
	var sn snapshot
	if json.Unmarshal([]byte(body), &sn) != nil || !strings.Contains(string(sn.History["desk/sys"]), `fs/used{\"fs/mount\":\"/home\"}`) ||
		!strings.Contains(string(sn.History["desk/sys"]), `"keys":{"fs/mount":["/","/home"]}`) {
		t.Fatalf("the snapshot's history of desk/sys: %s", sn.History["desk/sys"])
	}
	var bv boardView
	json.Unmarshal(sn.Dashboard, &bv)
	els := moduleCard(&sn, &bv, bv.Widgets[0], map[string]string{}, map[string][]any{})
	if len(els) != 1 || len(els[0].series) != 2 || els[0].series[0].name != "/" || els[0].series[1].name != "/home" {
		t.Errorf("the report's chart: %+v", els)
	}
}

func TestSnapshotListExpiryAndLimits(t *testing.T) {
	s, call := snapshotServer(t)
	key, id := takeSnap(t, call, "ann", 3600)
	list := func(who string) []struct {
		ID  int64
		Key string
		By  string
	} {
		t.Helper()
		code, body, _ := call("GET", "/api/dashboards/home/snapshots", who, "")
		var out []struct {
			ID  int64
			Key string
			By  string
		}
		if code != 200 || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("list as %s: %d %s", who, code, body)
		}
		return out
	}
	// The link is only shown to its maker and admins: it holds what the maker could see.
	if l := list("ann"); len(l) != 1 || l[0].Key != key || l[0].By != "ann" {
		t.Errorf("ann's list: %+v", l)
	}
	if l := list("admin"); len(l) != 1 || l[0].Key != key {
		t.Errorf("admin's list: %+v", l)
	}
	if l := list("ed"); len(l) != 1 || l[0].Key != "" {
		t.Errorf("ed was shown ann's link: %+v", l)
	}
	if code, _, _ := call("GET", "/api/dashboards/home/snapshots", "bob", ""); code != http.StatusForbidden {
		t.Errorf("a viewer listed snapshots: %d", code)
	}

	// Expired: not served, and gone from the list.
	db, _ := s.snapshotDB()
	db.Exec(`UPDATE _snapshots SET expires = ? WHERE id = ?`, time.Now().Unix()-1, id)
	if code, _, _ := call("GET", "/api/snapshots/"+key, "", ""); code != http.StatusNotFound {
		t.Errorf("an expired snapshot was served: %d", code)
	}
	if l := list("ann"); len(l) != 0 {
		t.Errorf("an expired snapshot is still listed: %+v", l)
	}

	// Deleting one breaks its link.
	key, id = takeSnap(t, call, "ann", 0)
	if code, _, _ := call("DELETE", fmt.Sprintf("/api/dashboards/home/snapshots/%d", id), "bob", ""); code != http.StatusForbidden {
		t.Errorf("a viewer deleted a snapshot: %d", code)
	}
	if code, msg, _ := call("DELETE", fmt.Sprintf("/api/dashboards/home/snapshots/%d", id), "ed", ""); code != http.StatusNoContent {
		t.Errorf("delete: %d %s", code, msg)
	}
	if code, _, _ := call("GET", "/api/snapshots/"+key, "", ""); code != http.StatusNotFound {
		t.Errorf("a deleted snapshot was served: %d", code)
	}

	// Taking many in a minute is slowed down.
	for i := 0; ; i++ {
		code, _, _ := call("POST", "/api/dashboards/home/snapshots", "ann", fmt.Sprintf(`{"from":1,"to":%d}`, 2+i))
		if code == http.StatusTooManyRequests {
			if i+2 != snapPerMinute { // two were taken above
				t.Errorf("slowed down after %d, want %d", i+2, snapPerMinute)
			}
			break
		}
		if code != 200 || i > snapPerMinute {
			t.Fatalf("snapshot %d: %d", i, code)
		}
	}

	// Deleting the dashboard deletes its snapshots.
	key, _ = takeSnap(t, call, "ed", 0)
	if code, _, _ := call("DELETE", "/api/dashboards/home", "admin", ""); code != http.StatusNoContent {
		t.Fatalf("delete dashboard: %d", code)
	}
	if code, _, _ := call("GET", "/api/snapshots/"+key, "", ""); code != http.StatusNotFound {
		t.Errorf("a deleted dashboard's snapshot was served: %d", code)
	}
}

// A snapshot over its size cap is refused before it's all recorded.
func TestSnapshotCap(t *testing.T) {
	t.Parallel()
	s, _ := snapshotServer(t)
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "ann"})
	c := &capture{r: req, ctx: context.Background(), budget: 50}
	if _, err := c.run(s.getDashboard, "GET", "/api/dashboards/home", nil, "slug", "home"); err != errTooBig {
		t.Errorf("a response over the budget: %v", err)
	}
}

// A snapshot holds the annotations its charts may show for its range, as its maker may see them, and no more.
func TestSnapshotAnnotations(t *testing.T) {
	t.Parallel()
	s, call := snapshotServer(t)
	s.hub.ensure("desk/logs", "logs", false)
	s.hub.ensure("desk/weather", "weather", false)
	now := time.Now().UnixMilli()
	for _, a := range []annotation{
		{Time: now - 60_000, Text: "everywhere", User: "ed"},
		{Time: now - 120_000, End: now - 90_000, Text: "on home", Dashboard: "home", Tone: "warn"},
		{Time: now - 60_000, Text: "on another dashboard", Dashboard: "other"},
		{Time: now - 60_000, Text: "about logs", Feed: "desk/logs", Tags: []string{"deploy"}},
		{Time: now - 60_000, Text: "about weather", Feed: "desk/weather"},
		{Time: now - 60_000, Text: "about a feed it doesn't show", Feed: "desk/system"},
		{Time: now - 2*3600_000, Text: "before the range"},
	} {
		if _, err := s.addAnnotation(a); err != nil {
			t.Fatal(err)
		}
	}
	notes := func(who string) string {
		t.Helper()
		key, _ := takeSnap(t, call, who, 0)
		_, body, _ := call("GET", "/api/snapshots/"+key, "", "")
		var sn struct{ Annotations []annotation }
		if json.Unmarshal([]byte(body), &sn) != nil {
			t.Fatalf("snapshot by %s: %s", who, body)
		}
		var got []string
		for _, a := range sn.Annotations {
			if a.User != "" {
				t.Errorf("%q names who added it: %q", a.Text, a.User)
			}
			got = append(got, a.Text)
		}
		return strings.Join(got, ", ")
	}
	// ann may not see the weather module, so neither its widget nor its annotation is in hers.
	if got := notes("ann"); got != "on home, everywhere, about logs" {
		t.Errorf("ann's snapshot: %s", got)
	}
	if got := notes("ed"); got != "on home, everywhere, about logs, about weather" {
		t.Errorf("ed's snapshot: %s", got)
	}
}

// TestSnapshotLogStore: a log card's snapshot and report hold the log store's newest lines and counts over the range,
// as the dashboard's card reads them, though its feed keeps fewer; the feed's kept ones aren't shown twice.
func TestSnapshotLogStore(t *testing.T) {
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.lock.Close() })
	usePGForTest(t, st)
	j := &Module{ID: "j", Manifest: Manifest{Keep: 3, Logs: journalSpec, Layout: []map[string]any{{"element": "logs", "style": "both", "limit": 20.0}}}}
	s := newServer(t.Context(), st, map[string]*Module{"j": j}, "")
	sharedForTest(t, s)
	s.openLogDB()
	s.openLogStore()
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	snapRate.Lock()
	clear(snapRate.times)
	snapRate.Unlock()
	call := shareRig(t, s, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ann"] = &User{Modules: []string{"other"}, Dashboards: map[string]string{"home": "edit"}}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home", Theme: map[string]string{}, Widgets: []*Widget{{ID: "a", Feed: "desk/j", W: 4, H: 3}}}
	})
	f := s.hub.ensure("desk/j", "j", false)
	f.setKeep(3)
	now := time.Now().Unix()
	for i := range 30 { // every fifth an error
		s.hub.publish(f, journal(now-100+int64(i), map[bool]string{true: "3", false: "6"}[i%5 == 0], "a.service", fmt.Sprint("line ", i)))
	}
	s.hub.logs.Load().sync()

	key, _ := takeSnap(t, call, "admin", 0)
	_, body, _ := call("GET", "/api/snapshots/"+key, "", "")
	var sn snapshot
	if err := json.Unmarshal([]byte(body), &sn); err != nil {
		t.Fatal(err)
	}
	a := logAsk{query: `{feed="desk/j"}`, limit: 20, step: 60} // an hour in 60 bars of a minute
	if !strings.Contains(string(sn.Queries[a.linesKey()].Data), `"line 10"`) || strings.Contains(string(sn.Queries[a.linesKey()].Data), `"line 9"`) ||
		!strings.Contains(string(sn.Queries[a.volumeKey()].Data), `"series"`) {
		t.Fatalf("the snapshot's log store answers: %v", sn.Queries)
	}

	var bv boardView
	json.Unmarshal(sn.Dashboard, &bv)
	msgs := map[string][]any{}
	for _, fr := range sn.Frames {
		var m struct {
			F string
			D any
		}
		if json.Unmarshal(fr, &m) == nil && m.D != nil {
			msgs[m.F] = append(msgs[m.F], m.D)
		}
	}
	if len(msgs["desk/j"]) != 3 {
		t.Fatalf("the feed keeps %d lines", len(msgs["desk/j"]))
	}
	els := moduleCard(&sn, &bv, bv.Widgets[0], map[string]string{}, msgs)
	if len(els) != 1 || len(els[0].lines) != 20 || els[0].lines[0].text != "line 10" || els[0].lines[19].text != "line 29" || els[0].lines[18].text != "line 28" {
		t.Fatalf("the report's lines: %+v", els)
	}
	counts := map[string]float64{}
	for _, se := range els[0].series {
		for _, p := range se.pts {
			counts[se.labels["level"]] += p[1]
		}
	}
	if counts["error"] != 6 || counts["info"] != 24 {
		t.Errorf("the report's counts are the store's: %v", counts)
	}

	// Taken by someone who may not read the module, it holds none of its lines.
	key, _ = takeSnap(t, call, "ann", 0)
	if _, body, _ := call("GET", "/api/snapshots/"+key, "", ""); strings.Contains(body, "line ") {
		t.Errorf("ann's snapshot holds lines ann may not read: %s", body)
	}
}
