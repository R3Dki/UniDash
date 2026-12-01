package unidash

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// lockedBuffer is what an engine prints, read while it runs.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedBuffer) messages(t *testing.T) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.b.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not JSON: %q", line)
		}
		out = append(out, m)
	}
	return out
}

func loadServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/login":
			fmt.Fprint(w, `{"token": "t-9"}`)
		case "/item":
			if r.Header.Get("Authorization") != "Bearer t-9" {
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, "item ok")
		case "/bad":
			w.WriteHeader(500)
		default:
			fmt.Fprint(w, "hello")
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestLoadRun(t *testing.T) {
	srv, _ := loadServer(t)
	sc, err := parseScenario(strings.ReplaceAll(`{"name": "shop", "think": 0.05,
		"stages": [{"duration": 1, "target": 4}, {"duration": 1, "target": 4}, {"duration": 0.5, "target": 0}],
		"requests": [
			{"name": "login", "method": "POST", "url": "URL/login", "extract": {"token": "json:token"}},
			{"url": "URL/item", "headers": {"Authorization": "Bearer ${token}"}, "match": "item ok"}],
		"thresholds": {"p95": 1, "errors": 0, "checks": 1, "rps": 5}}`, "URL", srv.URL), 10, 60)
	if err != nil {
		t.Fatal(err)
	}
	var out lockedBuffer
	e := &loadEngine{out: &out, maxUsers: 10, maxDur: 60}
	sum := e.execute(context.Background(), sc)
	if sum.State != "passed" || !sum.Passed || sum.Requests < 20 || sum.Errors != 0 || sum.Users != 4 || sum.Checks == nil || *sum.Checks != 1 ||
		sum.P95 <= 0 || sum.P95 > 1 || sum.Duration < 2.4 || len(sum.Thresholds) != 4 || sum.Table != "runs" {
		t.Fatalf("summary: %+v", sum)
	}
	msgs := out.messages(t)
	seconds := 0
	for _, m := range msgs[:len(msgs)-1] {
		if m["state"] != "running" || m["scenario"] != "shop" || m["planned"] != 2.5 {
			t.Errorf("a second: %v", m)
		}
		if m["users"].(float64) > 0 && m["rps"].(float64) > 0 && m["checks"] == 1.0 {
			seconds++
		}
	}
	if seconds < 2 || msgs[len(msgs)-1]["table"] != "runs" || msgs[len(msgs)-1]["state"] != "passed" {
		t.Errorf("messages: %v", msgs)
	}

	sc, _ = parseScenario(`{"vus": 2, "duration": 0.6, "think": 0.05, "requests": [{"name": "bad", "url": "`+srv.URL+`/bad"}], "thresholds": {"errors": 0.1, "p99": 5}}`, 10, 60)
	sum = e.execute(context.Background(), sc)
	if sum.State != "failed" || sum.ErrorShare != 1 || sum.Thresholds[0].Name != "errors" || sum.Thresholds[0].OK || !sum.Thresholds[1].OK ||
		!strings.Contains(sum.LastError, "bad: status 500, expected 200-399") || sum.Checks != nil {
		t.Errorf("a failing run: %+v", sum)
	}
}

func TestLoadControl(t *testing.T) {
	srv, hits := loadServer(t)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out lockedBuffer
	e := &loadEngine{out: &out, maxUsers: 10, maxDur: 60}
	if err := e.listen(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := tellLoad(dir, "stop", ""); err == nil || err.Error() != "no test is running" {
		t.Errorf("stop with nothing running: %v", err)
	}
	if _, err := tellLoad(dir, "start-plain", `{"vus": 11, "duration": 5, "requests": [{"url": "http://x"}]}`); err == nil || !strings.Contains(err.Error(), "this machine allows 10") {
		t.Errorf("too many users: %v", err)
	}
	reply, err := tellLoad(dir, "start-plain", `{"name": "long", "vus": 2, "duration": 30, "think": 0.05, "requests": [{"url": "`+srv.URL+`/"}]}`)
	if err != nil || reply != "Started long: up to 2 users for 30s" {
		t.Fatalf("start: %q %v", reply, err)
	}
	if _, err := tellLoad(dir, "start-plain", `{"vus": 1, "duration": 1, "requests": [{"url": "http://x"}]}`); err == nil || !strings.Contains(err.Error(), "stop it first") {
		t.Errorf("a second start: %v", err)
	}
	time.Sleep(1200 * time.Millisecond)
	if reply, err := tellLoad(dir, "stop", ""); err != nil || reply != "Stopping the test" {
		t.Fatalf("stop: %q %v", reply, err)
	}
	e.mu.Lock()
	done := e.done
	e.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the run didn't stop")
	}
	msgs := out.messages(t)
	last := msgs[len(msgs)-1]
	if last["state"] != "stopped" || last["requests"].(float64) < 10 || hits.Load() < 10 || last["duration"].(float64) > 3 {
		t.Errorf("summary of a stopped run: %v", last)
	}
	if _, err := tellLoad(dir, "dance", ""); err == nil || !strings.Contains(err.Error(), "use start or stop") {
		t.Errorf("an unknown command: %v", err)
	}
}

func TestParseScenario(t *testing.T) {
	sc, err := parseScenario(`{"vus": 0, "stages": [{"duration": 10, "target": 10}, {"duration": 10, "target": 10}, {"duration": 5, "target": 0}],
		"think": 0, "requests": [{"url": "http://x/"}, {"url": "http://x/b", "think": 2}]}`, 10, 25)
	if err != nil {
		t.Fatal(err)
	}
	for at, want := range map[float64]int{0: 0, 5: 5, 15: 10, 22.5: 5, 30: 0} {
		if got := sc.usersAt(at); got != want {
			t.Errorf("users at %gs: %d, want %d", at, got, want)
		}
	}
	if *sc.Requests[0].Think != 0 || *sc.Requests[1].Think != 2 || sc.Timeout != 10 || sc.Requests[0].Method != "GET" {
		t.Errorf("defaults: %+v", sc)
	}
	if sc, _ := parseScenario(`{"vus": 3, "duration": 5, "requests": [{"url": "http://x/"}]}`, 10, 60); sc.usersAt(0) != 3 || sc.usersAt(4.9) != 3 || *sc.Requests[0].Think != 1 {
		t.Errorf("vus and duration: %+v", sc)
	}
	for text, want := range map[string]string{
		`{"vus": 11, "duration": 5, "requests": [{"url": "http://x"}]}`:                                                 "up to 11 users; this machine allows 10",
		`{"stages": [{"duration": 50, "target": 1}, {"duration": 11, "target": 0}], "requests": [{"url": "http://x"}]}`: "lasts 61s; this machine allows 60s",
		`{"vus": 1, "duration": 5, "requests": []}`:                                                                     "1 to 50 requests",
		`{"vus": 1, "requests": [{"url": "http://x"}]}`:                                                                 "give stages, or vus and duration",
		`{"stages": [{"duration": 0, "target": 1}], "requests": [{"url": "http://x"}]}`:                                 "stage 1: duration must be over 0",
		`{"stages": [{"duration": 5, "target": 0}], "requests": [{"url": "http://x"}]}`:                                 "no stage has any users",
		`{"vus": 1, "duration": 5, "requests": [{"url": "x"}]}`:                                                         "request 1: url must start",
		`{"vus": 1, "duration": 5, "requests": [{"url": "http://x"}], "thresholds": {"p42": 1}}`:                        `threshold "p42"`,
		`{"vus": 1, "duration": 5, "requests": [{"url": "http://x"}], "thresholds": {"checks": 0.9}}`:                   "needs requests with match",
		`{"vus": 1, "duration": 5, "requests": [{"url": "http://x", "think": 61}]}`:                                     "think is 0 to 60",
		`{"vus": 1, "duration": 5, "users": 3, "requests": [{"url": "http://x"}]}`:                                      `unknown field "users"`,
	} {
		if _, err := parseScenario(text, 10, 60); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", text, err, want)
		}
	}
}

func TestLoadHist(t *testing.T) {
	var h loadHist
	for i := 1; i <= 1000; i++ {
		h.add(float64(i) / 1000)
	}
	for q, want := range map[float64]float64{0.5: 0.5, 0.95: 0.95, 0.99: 0.99} {
		if got := h.quantile(q); got < want || got > want*1.05 {
			t.Errorf("quantile %g: %g, want %g to 5%% more", q, got, want)
		}
	}
	if h.quantile(1) != 1 || h.worst != 1 || h.count != 1000 || math.Abs(h.sum-500.5) > 1e-9 {
		t.Errorf("max %g, count %d, sum %g", h.quantile(1), h.count, h.sum)
	}
	var tiny loadHist
	tiny.add(0)
	tiny.add(1e9) // past the last bucket
	if tiny.quantile(0.5) != 0.0001 || tiny.quantile(1) != 1e9 {
		t.Errorf("edges: %g %g", tiny.quantile(0.5), tiny.quantile(1))
	}
}

// TestLoadSecrets checks that the Secrets setting's values never show in last_error.
func TestLoadSecrets(t *testing.T) {
	var out lockedBuffer
	e := &loadEngine{out: &out, maxUsers: 10, maxDur: 60, vars: map[string]string{"token": "s3cretvalue"}}
	sc, err := parseScenario(`{"vus": 1, "duration": 0.3, "think": 0.1, "requests": [{"url": "http://${token}.invalid/"}]}`, 10, 60)
	if err != nil {
		t.Fatal(err)
	}
	if sum := e.execute(context.Background(), sc); sum.Errors == 0 || !strings.Contains(sum.LastError, "***") {
		t.Errorf("the run should fail on the host, with the secret hidden: %+v", sum)
	}
	if got := out.messages(t); strings.Contains(fmt.Sprint(got), "s3cret") {
		t.Errorf("a secret shows: %v", got)
	}
}

// TestLoadArgScenarioPlain: a scenario given with the press (start-plain) runs without the Secrets setting's values,
// as anyone who may press Start can write one; one of its own (start-row: here the old setting, without records) gets
// them.
func TestLoadArgScenarioPlain(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.Query().Get("k"))
		mu.Unlock()
	}))
	defer srv.Close()
	dir := t.TempDir()
	os.Chmod(dir, 0o700) // tellLoad wants the engine's folder private
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sc := `{"vus": 1, "duration": 0.3, "think": 1, "requests": [{"url": "` + srv.URL + `/?k=${token}"}]}`
	e := &loadEngine{out: &lockedBuffer{}, maxUsers: 10, maxDur: 60, vars: map[string]string{"token": "s3cretvalue"}, setting: sc}
	if err := e.listen(ctx, dir); err != nil {
		t.Fatal(err)
	}
	run := func(cmd string) []string {
		t.Helper()
		mu.Lock()
		got = nil
		mu.Unlock()
		if _, err := tellLoad(dir, cmd, map[string]string{"start-plain": sc}[cmd]); err != nil {
			t.Fatal(err)
		}
		e.mu.Lock()
		done := e.done
		e.mu.Unlock()
		<-done
		mu.Lock()
		defer mu.Unlock()
		return got
	}
	if g := run("start-plain"); len(g) == 0 || g[0] != "${token}" {
		t.Errorf("an argument's scenario got the secret: %q", g)
	}
	if g := run("start-row"); len(g) == 0 || g[0] != "s3cretvalue" {
		t.Errorf("the setting's scenario didn't get it: %q", g)
	}
}

var loadTables = map[string]RecordTable{
	"scenarios": {Key: "id", Write: "edit-scenarios", Columns: map[string]string{"id": "text", "name": "text", "note": "text", "vus": "int", "duration": "real",
		"stages": "json", "requests": "json", "think": "real", "timeout": "real", "insecure": "bool", "thresholds": "json"}},
	"results": {Key: "id", Columns: map[string]string{"id": "text", "run": "int", "scenario": "text", "scenario_id": "text", "state": "text", "passed": "bool",
		"duration": "real", "users": "int", "requests": "int", "errors": "int", "errors_pct": "real", "rps": "real", "p50": "real", "p95": "real", "p99": "real",
		"max": "real", "checks_pct": "real", "thresholds": "json", "last_error": "text"}},
}

// TestLoadScenarios: the old Scenario setting moves into the records once; Start finds a scenario by its key or name,
// or the only one, and asks which when there are several; one the setting can't be is kept, saying why.
func TestLoadScenarios(t *testing.T) {
	a, own := testOwnAPI(t, "load", map[string]string{"scenario": "scenarios"}, loadTables)
	ctx := context.Background()
	e := &loadEngine{out: &lockedBuffer{}, maxUsers: 10, maxDur: 60, own: &own,
		setting: `{"vus": 2, "duration": 5, "requests": [{"url": "http://x/"}], "thresholds": {"p95": 0.5}}`}
	e.moveScenario(ctx, nil)
	if n, _ := a.rows("scenarios"); n != 1 || !a.wasDeleted("scenario") || e.setting != "" || e.problem != "" {
		t.Fatalf("moved: %d rows, deleted %v, %q", n, a.wasDeleted("scenario"), e.problem)
	}
	text, id, err := e.scenario(ctx, "")
	if err != nil || id != "s1" || !strings.Contains(text, `"name":"Scenario"`) || strings.Contains(text, `"id"`) {
		t.Fatalf("the only one: %s %s %v", text, id, err)
	}
	if _, err := parseScenario(text, 10, 60); err != nil {
		t.Errorf("a row isn't a scenario: %v", err)
	}
	own.batch(ctx, "scenarios", []map[string]any{{"id": "s2", "name": "shop", "note": "the basket", "vus": 1, "duration": 1, "requests": []any{map[string]any{"url": "http://x/"}}}}, nil)
	if _, id, err := e.scenario(ctx, "shop"); err != nil || id != "s2" {
		t.Errorf("by name: %s %v", id, err)
	}
	if _, _, err := e.scenario(ctx, ""); err == nil || err.Error() != "which scenario? Say its name: Scenario, shop" {
		t.Errorf("several: %v", err)
	}
	if _, _, err := e.scenario(ctx, "nope"); err == nil || !strings.Contains(err.Error(), `no scenario called "nope"`) {
		t.Errorf("unknown: %v", err)
	}
	e.setting = "ten users for a minute"
	e.moveScenario(ctx, nil)
	if n, _ := a.rows("scenarios"); n != 2 || !strings.Contains(e.problem, "stays as it was") || e.setting == "" {
		t.Errorf("a setting it can't read: %d rows, %q", n, e.problem)
	}
}

// TestLoadResults: each run's summary is kept in the results records, the newest first, the last loadKeepRuns of them.
func TestLoadResults(t *testing.T) {
	a, own := testOwnAPI(t, "load", nil, loadTables)
	e := &loadEngine{own: &own}
	share := 0.5
	for i := range loadKeepRuns + 2 {
		e.keepResult(loadSummary{Run: 1763200000000 + int64(i)*1000, Scenario: "shop", State: "passed", Passed: true, ErrorShare: 0.0123, Checks: &share,
			Thresholds: []loadThreshold{{Name: "p95", Must: "at most", Limit: 0.5, Value: 0.1, OK: true}}})
	}
	rows, _, err := own.records(context.Background(), "results")
	if n, _ := a.rows("results"); err != nil || n != loadKeepRuns || len(rows) != loadKeepRuns {
		t.Fatalf("%d rows kept: %v", n, err)
	}
	if r := rows[0]; r["run"] != 1763200051000.0 || r["errors_pct"] != 1.23 || r["checks_pct"] != 50.0 || fmt.Sprint(r["thresholds"]) != "[map[limit:0.5 must:at most name:p95 ok:true value:0.1]]" {
		t.Errorf("the newest first: %v", r)
	}
}

// TestLoadTimeline: a run's seconds fit in 120 points however long it lasts, each two merged into one as it fills.
func TestLoadTimeline(t *testing.T) {
	var tl loadTimeline
	for i := 1; i <= 1000; i++ {
		tl.add(loadPoint{T: float64(i), Users: i % 7, RPS: 10, P50: 0.1, P95: float64(i % 5), Errors: 1})
	}
	ps := tl.points()
	errs := 0
	for _, p := range ps {
		errs += p.Errors
	}
	if len(ps) > 121 || len(ps) < 61 || ps[len(ps)-1].T != 1000 || errs != 1000 || ps[1].RPS != 10 || ps[1].P95 != 4 || ps[1].Users != 6 {
		t.Errorf("%d points, last at %g, %d errors, first after the start %+v", len(ps), ps[len(ps)-1].T, errs, ps[1])
	}
	if s := ps[0]; s.T != 0 || s.Users != ps[1].Users || s.RPS != 0 || s.P95 != 0 || s.Errors != 0 {
		t.Errorf("the run starts at 0 with its users and nothing answered: %+v", s)
	}
	if (&loadTimeline{}).points() == nil {
		t.Error("an empty run's timeline should be a list")
	}
}
