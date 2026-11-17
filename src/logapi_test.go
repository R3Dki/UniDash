package unidash

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// queryRig is a server with the logs module writing logs, an admin session "sess" and a user
// "ann" (session "ann") who may only see the system module.
func queryRig(t *testing.T) (*Server, func(path, session string) (int, string)) {
	t.Helper()
	s := newLogTestServer(t, t.TempDir())
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ann"] = &User{Modules: []string{"system"}}
		st.Logins[hashToken("sess")] = &Login{User: "admin"}
		st.Logins[hashToken("ann")] = &Login{User: "ann"}
		return nil
	})
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	return s, func(path, session string) (int, string) {
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: "session", Value: session})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
}

func TestQueryLabelsAndContext(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	f := s.hub.ensure("desk/logs", "logs", false)
	base := time.Now().Unix() - 100
	for i := range 10 {
		s.hub.publish(f, journal(base+int64(i), "6", []string{"ssh.service", "cron.service"}[i%2], fmt.Sprint("line ", i)))
	}
	s.hub.logs.Load().sync()
	if code, body := get("/api/query/labels", "sess"); code != 200 || body != `{"labels":["agent","feed","level","module","unit"]}`+"\n" {
		t.Errorf("labels: %d %s", code, body)
	}
	if _, body := get("/api/query/labels/unit/values", "sess"); body != `{"label":"unit","values":["cron.service","ssh.service"]}`+"\n" {
		t.Errorf("values: %s", body)
	}
	if _, body := get("/api/query/labels", "ann"); body != `{"labels":[]}`+"\n" {
		t.Errorf("ann may not see logs: %s", body)
	}
	var stream int64
	for _, st := range s.hub.logs.Load().streamsWhere(func(l map[string]string) bool { return l["unit"] == "ssh.service" }) {
		stream = st.id
	}
	code, body := get(fmt.Sprintf("/api/query/context?stream=%d&ts=%d&before=2&after=2", stream, (base+4)*1e9), "sess")
	if code != 200 || strings.Count(body, `"line"`) != 4 || !strings.Contains(body, `"line 0"`) || !strings.Contains(body, `"line 6"`) || strings.Contains(body, `"line 8"`) {
		t.Errorf("context: %d %s", code, body)
	}
	if code, _ := get(fmt.Sprintf("/api/query/context?stream=%d&ts=1", stream), "ann"); code != 404 {
		t.Errorf("ann got context: %d", code)
	}
}

func TestQueryAPI(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	f := s.hub.ensure("desk/logs", "logs", false)
	now := time.Now().Unix()
	base := now - 600 // ten minutes of web logs, one line every 10 s, from two units
	for i := range 60 {
		status := 200
		if i%10 == 0 {
			status = 503
		}
		unit := []string{"web.service", "api.service"}[i%2]
		msg := fmt.Sprintf(`level=info method=GET path=/item/%d status=%d took_ms=%d`, i, status, 10+i)
		s.hub.publish(f, journal(base+int64(i)*10, "6", unit, msg))
	}
	s.hub.logs.Load().sync()
	q := func(query string, extra string) (int, string) {
		return get(fmt.Sprintf("/api/query?q=%s&from=%d&to=%d%s", urlq(query), base-1, now+1, extra), "sess")
	}
	code, body := q(`{feed="desk/logs"} |= "status=503" | logfmt | took_ms > 30 | line_format "{{.method}} {{.path}} {{.status}}"`, "&limit=10")
	if code != 200 || !strings.Contains(body, `"kind":"lines"`) || strings.Count(body, `"line":"GET /item/`) != 3 || !strings.Contains(body, `"line":"GET /item/50 503"`) {
		t.Errorf("log query: %d %s", code, body)
	}
	_, body = q(`sum by (unit) (count_over_time({module="logs"}[10m]))`, "&step=600")
	if !strings.Contains(body, `"labels":{"unit":"api.service"},"points":[{"t":`) || !strings.Contains(body, `"v":30}`) {
		t.Errorf("count by unit: %s", body)
	}
	_, body = q(`avg_over_time({unit="web.service"} | logfmt | unwrap took_ms [10m]) by (unit)`, "&step=600")
	if !strings.Contains(body, `"labels":{"unit":"web.service"}`) || !strings.Contains(body, `"v":39}`) { // web lines are the even i: avg of 10+i
		t.Errorf("avg took_ms: %s", body)
	}
	_, body = q(`topk(1, sum by (unit) (count_over_time({module="logs"} |= "503" [10m])))`, "&step=600")
	if strings.Count(body, `"labels"`) != 1 || !strings.Contains(body, `"web.service"`) {
		t.Errorf("topk: %s", body)
	}
	_, body = q(`sum(rate({module="logs"}[10m])) * 60`, "&step=600")
	if !strings.Contains(body, `"v":6}`) { // 60 lines in 600 s, per minute
		t.Errorf("rate * 60: %s", body)
	}
	if code, body := q(`{feed="desk/logs"`, ""); code != 400 || !strings.Contains(body, "parse error") {
		t.Errorf("bad query: %d %s", code, body)
	}
	if _, body := get(fmt.Sprintf("/api/query?q=%s&from=%d&to=%d", urlq(`{module="logs"}`), base-1, now+1), "ann"); strings.Contains(body, `"line"`) {
		t.Errorf("ann read lines: %s", body)
	}
	_, body = get(fmt.Sprintf("/api/query/volume?q=%s&from=%d&to=%d&step=300", urlq(`{module="logs"}`), base-1, now+1), "sess")
	if !strings.Contains(body, `"labels":{"level":"info"}`) {
		t.Errorf("volume: %s", body)
	}
	_, body = get(fmt.Sprintf("/api/query/patterns?q=%s&from=%d&to=%d", urlq(`{module="logs"}`), base-1, now+1), "sess")
	want := strings.NewReplacer("<", `\u003c`, ">", `\u003e`).Replace(`"pattern":"level=info method=GET path=/item/<_> status=<_> took_ms=<_>"`)
	if !strings.Contains(body, want) || !strings.Contains(body, `"count":60`) {
		t.Errorf("patterns: %s", body)
	}
	_, body = get(fmt.Sprintf("/api/query/fields?q=%s&from=%d&to=%d", urlq(`{module="logs"}`), base-1, now+1), "sess")
	if !strings.Contains(body, `"name":"status","type":"int"`) || !strings.Contains(body, `"name":"took_ms"`) {
		t.Errorf("fields: %s", body)
	}
}

func urlq(s string) string { return url.QueryEscape(s) }

func TestQueryTailAndDelete(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	f := s.hub.ensure("desk/logs", "logs", false)
	req, _ := http.NewRequest("GET", ts.URL+"/api/query/tail?q="+urlq(`{module="logs"} |= "boom" | line_format "!{{.unit}}"`), nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 64)
	resp.Body.Read(buf) // ": tailing", once the tail is listening
	now := time.Now().Unix()
	s.hub.publish(f, journal(now, "3", "a.service", "boom one"))
	s.hub.publish(f, journal(now, "6", "a.service", "quiet"))
	s.hub.publish(f, journal(now+1, "3", "b.service", "boom two password=x"))
	got := ""
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && strings.Count(got, "data: ") < 2 {
		b := make([]byte, 4096)
		n, _ := resp.Body.Read(b)
		got += string(b[:n])
	}
	if !strings.Contains(got, `"line":"!a.service"`) || !strings.Contains(got, `"line":"!b.service"`) || strings.Contains(got, "quiet") {
		t.Errorf("tail: %s", got)
	}
	del := func(session, body string) (int, string) {
		req, _ := http.NewRequest("POST", ts.URL+"/api/query/delete", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session", Value: session})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	body := fmt.Sprintf(`{"query":"{module=\"logs\"} |= \"password=\"","from":%d,"to":%d}`, now-10, now+10)
	if code, _ := del("ann", body); code != 403 {
		t.Errorf("ann deleted: %d", code)
	}
	if code, out := del("sess", body); code != 200 || out != `{"deleted":1}`+"\n" {
		t.Errorf("delete: %d %s", code, out)
	}
	if code, _ := del("sess", fmt.Sprintf(`{"query":"{module=\"logs\"} | logfmt","from":%d,"to":%d}`, now-10, now+10)); code != 400 {
		t.Errorf("a parser in a delete query: %d", code)
	}
	if _, out := get(fmt.Sprintf("/api/query?q=%s&from=%d&to=%d", urlq(`{module="logs"}`), now-10, now+10), "sess"); strings.Contains(out, "password") || strings.Count(out, `"line"`) != 2 {
		t.Errorf("after deleting: %s", out)
	}
}

func TestLokiAPIAndTokens(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	f := s.hub.ensure("desk/logs", "logs", false)
	now := time.Now().Unix()
	for i := range 6 {
		s.hub.publish(f, journal(now-int64(60-i), "6", []string{"a.service", "b.service"}[i%2], fmt.Sprint("hello ", i)))
	}
	s.hub.logs.Load().sync()
	call := func(method, path, auth, body string) (int, string) {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		switch {
		case strings.HasPrefix(auth, "basic:"):
			req.SetBasicAuth("grafana", strings.TrimPrefix(auth, "basic:"))
		case auth != "":
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// An admin makes a read-only token for ann (who may only see system) and one for the admin.
	mk := func(user, scope string) string {
		req, _ := http.NewRequest("POST", ts.URL+"/api/tokens", strings.NewReader(fmt.Sprintf(`{"name":"grafana","user":%q,"scope":%q}`, user, scope)))
		req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct{ Token string }
		json.NewDecoder(resp.Body).Decode(&out)
		if !strings.HasPrefix(out.Token, "udt_") {
			t.Fatalf("no token: %d", resp.StatusCode)
		}
		return out.Token
	}
	admin, ann := mk("admin", "read"), mk("ann", "full")
	range_ := fmt.Sprintf("&start=%d&end=%d", (now-120)*1e9, (now+1)*1e9)
	code, body := call("GET", "/loki/api/v1/query_range?query="+urlq(`{module="logs"} |= "hello"`)+range_+"&limit=4", "basic:"+admin, "")
	if code != 200 || !strings.Contains(body, `"resultType":"streams"`) || strings.Count(body, `"hello `) != 4 || !strings.Contains(body, `"stream":{"agent":"desk"`) {
		t.Errorf("query_range: %d %s", code, body)
	}
	_, body = call("GET", "/loki/api/v1/query_range?query="+urlq(`sum by (unit) (count_over_time({module="logs"}[2m]))`)+range_+"&step=60", admin, "")
	if !strings.Contains(body, `"resultType":"matrix"`) || !strings.Contains(body, `"metric":{"unit":"a.service"}`) {
		t.Errorf("matrix: %s", body)
	}
	_, body = call("GET", "/loki/api/v1/query?query="+urlq(`vector(1)+vector(1)`), admin, "") // Grafana's check
	if !strings.Contains(body, `"resultType":"vector"`) || !strings.Contains(body, `"2"]`) {
		t.Errorf("vector(1)+vector(1): %s", body)
	}
	if _, body := call("GET", "/loki/api/v1/labels", admin, ""); !strings.Contains(body, `"data":["agent","feed","kind","level","module","ok","unit","user"]`) { // the audit feed's too
		t.Errorf("labels: %s", body)
	}
	if _, body := call("GET", "/loki/api/v1/label/unit/values", admin, ""); !strings.Contains(body, `"data":["a.service","b.service"]`) {
		t.Errorf("values: %s", body)
	}
	if _, body := call("GET", "/loki/api/v1/series?match[]="+urlq(`{unit="a.service"}`), admin, ""); strings.Count(body, `"unit":"a.service"`) != 1 {
		t.Errorf("series: %s", body)
	}
	if _, body := call("GET", "/loki/api/v1/labels", ann, ""); !strings.Contains(body, `"data":[]`) {
		t.Errorf("ann's token sees logs: %s", body)
	}
	if code, _ := call("GET", "/loki/api/v1/labels", "udt_wrong", ""); code != 401 {
		t.Errorf("a wrong token: %d", code)
	}
	if code, _ := call("POST", "/api/dashboards", admin, `{"name":"x"}`); code < 400 {
		t.Errorf("a read-only token changed something: %d", code)
	}
	if _, body := get("/api/tokens", "sess"); strings.Contains(body, "udt_") || strings.Count(body, `"scope"`) != 2 {
		t.Errorf("listing shows secrets or misses tokens: %s", body)
	}
}

func TestQueryHistory(t *testing.T) {
	s, get := queryRig(t)
	define(t, s, "system", Manifest{Table: Columns{"cpu": "real", "temps.cpu": "real", "host": "text"}})
	now := time.Now().Unix()
	for i, cpu := range []float64{10, 20, 30, 40} {
		insert(t, s, now, int64(300-i*60), "desk/system", "system", fmt.Sprintf(`{"cpu":%v,"temps":{"cpu":%v},"host":"desk"}`, cpu, 40+cpu))
	}
	q := func(query, session string) string {
		_, body := get(fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&step=600", urlq(query), now-600, now), session)
		return body
	}
	if body := q(`avg_over_time({feed="desk/system"} | unwrap cpu [10m])`, "sess"); !strings.Contains(body, `"v":25}`) || !strings.Contains(body, `"feed":"desk/system"`) {
		t.Errorf("avg cpu: %s", body)
	}
	if body := q(`max_over_time({module="system"} | temps_cpu > 55 | unwrap temps_cpu [10m]) by (agent)`, "sess"); !strings.Contains(body, `"labels":{"agent":"desk"}`) || !strings.Contains(body, `"v":80}`) {
		t.Errorf("max temps over 55 by agent: %s", body)
	}
	if body := q(`avg_over_time({feed="desk/system"} | unwrap cpu [10m])`, "ann"); !strings.Contains(body, `"v":25}`) {
		t.Errorf("ann may see system: %s", body)
	}
	s.st.update(func(st *State) error { st.Users["ann"] = &User{Modules: []string{"weather"}}; return nil })
	if body := q(`avg_over_time({feed="desk/system"} | unwrap cpu [10m])`, "ann"); strings.Contains(body, `"v":`) {
		t.Errorf("ann may no longer see system: %s", body)
	}
}

func TestPushToServer(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	s.st.update(func(st *State) error {
		st.Tokens[hashToken("udt_push")] = &APIToken{ID: "p", Name: "promtail", User: "admin", Scope: "full"}
		st.Tokens[hashToken("udt_read")] = &APIToken{ID: "r", Name: "grafana", User: "admin", Scope: "read"}
		return nil
	})
	post := func(path, auth, ctype, body string) int {
		req, _ := http.NewRequest("POST", ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", ctype)
		if auth != "" {
			req.SetBasicAuth("x", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	now := time.Now().UnixNano()
	loki := fmt.Sprintf(`{"streams":[{"stream":{"job":"nginx","host":"web1","env":"prod"},"values":[["%d","GET / 200"],["%d","GET /x 500"]]}]}`, now-2e9, now-1e9)
	if code := post("/loki/api/v1/push", "udt_read", "application/json", loki); code != 401 {
		t.Errorf("a read token pushed: %d", code)
	}
	// Pyroscope's queries are POSTs (Connect) that only read, as Grafana's data source sends them with a read token.
	if code := post("/querier.v1.QuerierService/ProfileTypes", "udt_read", "application/json", "{}"); code != 200 {
		t.Errorf("a read token's Pyroscope query: %d", code)
	}
	if code := post("/push.v1.PusherService/Push", "udt_read", "application/json", "{}"); code != 401 {
		t.Errorf("a read token pushed a profile: %d", code)
	}
	// A profile keeps the pyroscope module's labels, and OpenTelemetry's deployment.environment.
	labels := `[{"name":"service_name","value":"shop"},{"name":"env","value":"prod"},{"name":"instance","value":"i1"},` +
		`{"name":"deployment.environment","value":"staging"},{"name":"other","value":"x"}]`
	raw, _ := json.Marshal(testPprof(time.Now().UnixNano(), map[string]int64{"main;work": 5}))
	if code := post("/push.v1.PusherService/Push", "udt_push", "application/json", `{"series":[{"labels":`+labels+`,"samples":[{"rawProfile":`+string(raw)+`}]}]}`); code != 200 {
		t.Errorf("a profile push: %d", code)
	}
	s.hub.logs.Load().sync()
	if _, body := get("/api/profiles/labels", "sess"); body != `{"labels":["deployment_environment","env","feed","instance","module","service_name"]}`+"\n" {
		t.Errorf("a pushed profile's labels: %s", body)
	}
	if code := post("/loki/api/v1/push", "udt_push", "application/json", loki); code != 204 {
		t.Errorf("loki push: %d", code)
	}
	otlp := fmt.Sprintf(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"api"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"%d","severityText":"ERROR","body":{"stringValue":"db down"}}]}]}]}`, now)
	if code := post("/v1/logs", "udt_push", "application/json", otlp); code != 200 {
		t.Errorf("otlp push: %d", code)
	}
	s.hub.logs.Load().sync()
	_, body := get(fmt.Sprintf("/api/query?q=%s&from=%d&to=%d", urlq(`{feed="server/push"}`), now/1e9-60, now/1e9+60), "sess")
	if !strings.Contains(body, `"line":"GET /x 500"`) || !strings.Contains(body, `"job":"nginx"`) || !strings.Contains(body, `"env":"prod"`) ||
		!strings.Contains(body, `"line":"db down"`) || !strings.Contains(body, `"service_name":"api"`) || !strings.Contains(body, `"level":"error"`) {
		t.Errorf("pushed lines: %s", body)
	}
}

func TestQueryNeedsLogin(t *testing.T) {
	t.Parallel()
	_, get := queryRig(t)
	for _, p := range []string{"/api/query?q=" + urlq(`{module="logs"}`), "/api/query/labels", "/api/query/tail?q=" + urlq(`{module="logs"}`)} {
		if code, _ := get(p, "nobody"); code != 401 {
			t.Errorf("%s as a guest: %d", p, code)
		}
	}
}

func TestRecordingRules(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	f := s.hub.ensure("desk/logs", "logs", false)
	now := time.Now()
	for i := range 6 {
		s.hub.publish(f, journal(now.Unix()-int64(30-i), "3", []string{"a.service", "b.service", "a.service"}[i%3], fmt.Sprint("err ", i)))
	}
	s.hub.logs.Load().sync()
	if err := checkRecording([]RecordingRule{{Name: "x", Query: `{module="logs"}`, Every: 60}}); err == nil {
		t.Error("took a log query")
	}
	if err := checkRecording([]RecordingRule{{Name: "bad name", Query: `vector(1)`, Every: 60}}); err == nil {
		t.Error("took a bad name")
	}
	r := RecordingRule{Name: "errors", Query: `sum by (unit) (count_over_time({module="logs"}[1m]))`, Every: 60}
	if err := checkRecording([]RecordingRule{r}); err != nil {
		t.Fatal(err)
	}
	if err := s.recordRule(t.Context(), r, now); err != nil {
		t.Fatal(err)
	}
	s.hub.logs.Load().sync()
	_, body := get(fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&step=60", urlq(`last_over_time({feed="server/recorded", rule="errors"} | unwrap value [5m]) by (unit)`),
		now.Unix()-60, now.Unix()+60), "sess")
	if !strings.Contains(body, `"labels":{"unit":"a.service"}`) || !strings.Contains(body, `"v":4}`) || !strings.Contains(body, `"v":2}`) {
		t.Errorf("recorded: %s", body)
	}
}

// A sum by of counts or rates over more streams than a query may have series counts them by group, so it answers
// (and Grafana's log volume, which is one); other aggregations still refuse that many series.
func TestQuerySumByManyStreams(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	f := s.hub.ensure("desk/logs", "logs", false)
	now := time.Now().Unix()
	for i := range maxQuerySeries + 100 {
		unit := fmt.Sprintf("u%d.service", i)
		s.hub.publish(f, journal(now-600, "6", unit, "started"))
		s.hub.publish(f, journal(now-300, []string{"6", "3"}[i%2], unit, fmt.Sprint("line ", i)))
	}
	s.hub.logs.Load().sync()
	n := maxQuerySeries + 100
	for q, want := range map[string]map[string]float64{
		`sum by (level) (count_over_time({feed="desk/logs"}[1h]))`:            {"info": float64(n + n/2), "error": float64(n / 2)},
		`sum by (level) (rate({feed="desk/logs"}[1h]))`:                       {"info": float64(n+n/2) / 3600, "error": float64(n/2) / 3600},
		`sum by (level) (count_over_time({feed="desk/logs"} |= "line" [1h]))`: {"info": float64(n / 2), "error": float64(n / 2)},
		`sum(count_over_time({feed="desk/logs"}[1h]))`:                        {"": float64(2 * n)},
	} {
		code, body := get("/loki/api/v1/query?time="+fmt.Sprint(now)+"&query="+url.QueryEscape(q), "sess")
		var out struct {
			Data struct {
				Result []struct {
					Metric map[string]string
					Value  [2]any
				}
			}
		}
		json.Unmarshal([]byte(body), &out)
		got := map[string]float64{}
		for _, r := range out.Data.Result {
			var v float64
			fmt.Sscan(r.Value[1].(string), &v)
			got[r.Metric["level"]] = v
		}
		if code != 200 || len(got) != len(want) {
			t.Errorf("%s: %d %.300s", q, code, body)
			continue
		}
		for lv, w := range want {
			if math.Abs(got[lv]-w) > 1e-9*w {
				t.Errorf("%s: %s = %v, want %v", q, lv, got[lv], w)
			}
		}
	}
	if code, body := get("/loki/api/v1/query?time="+fmt.Sprint(now)+"&query="+url.QueryEscape(`max by (level) (count_over_time({feed="desk/logs"}[1h]))`), "sess"); code != 400 || !strings.Contains(body, "series") {
		t.Errorf("max by over too many series: %d %.200s", code, body)
	}
}
