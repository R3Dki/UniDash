package unidash

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// profileEntries reads every profile entry of a type's streams, oldest first.
func profileEntries(t *testing.T, ls *logStore) (es []logEntry, total int64) {
	t.Helper()
	err := readProfiles(t.Context(), ls, profileStreams(ls, cpuType, nil, nil), 0, 1<<62, nil, func(_ *logStream, e *logEntry, p *pprofProfile) error {
		es = append(es, *e)
		total += p.total()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return es, total
}

func TestProfileCompaction(t *testing.T) {
	t.Parallel()
	s := newSpanTestServer(t)
	ls := s.hub.logs.Load()
	now := time.Now()
	old := now.Add(-48 * time.Hour).Truncate(time.Minute).UnixNano()
	var profs []profileEntry
	for i := range 9 { // six in one minute two days ago, three in the next
		ts := old + int64(i)*10e9
		profs = append(profs, profileEntry{ts: ts, labels: map[string]string{"service_name": "api"},
			pprof: testPprof(ts, map[string]int64{"main;work;spin": int64(10 + i), "main;idle": 5})})
	}
	save := func() {
		if _, err := ls.appendProfiles(1, "desk/otel", "otel", profs, &SignalSpec{}); err != nil {
			t.Fatal(err)
		}
		ls.sync()
		ls.flushDue(true)
		profs = nil
	}
	save()             // a chunk of their own, as they'd have been flushed then
	for i := range 2 { // and two of the last minutes, kept as they came
		ts := now.Add(-time.Duration(i+1) * time.Minute).UnixNano()
		profs = append(profs, profileEntry{ts: ts, labels: map[string]string{"service_name": "api"}, pprof: testPprof(ts, map[string]int64{"main;work": 7})})
	}
	save()
	before, total := profileEntries(t, ls)
	if len(before) != 11 {
		t.Fatalf("%d entries stored, want 11", len(before))
	}

	if err := compactLocalProfiles(t.Context(), ls, now.Unix(), func(int, string, string) int64 { return day }); err != nil {
		t.Fatal(err)
	}
	after, total2 := profileEntries(t, ls)
	if len(after) != 4 || total2 != total {
		t.Fatalf("after compaction: %d entries (want 4), total %d (want %d)", len(after), total2, total)
	}
	if after[0].ts != old || profilesIn(&after[0]) != 6 || after[1].ts != old+60e9 || profilesIn(&after[1]) != 3 || profilesIn(&after[2]) != 1 {
		t.Errorf("merged entries: %d at %d, %d at %d, then %d", profilesIn(&after[0]), after[0].ts, profilesIn(&after[1]), after[1].ts, profilesIn(&after[2]))
	}
	got := stacksOf(t, []byte(after[0].line))
	if got["main;work;spin"] != 10+11+12+13+14+15 || got["main;idle"] != 30 {
		t.Errorf("the first minute merged: %v", got)
	}
	p, _ := decodePprof([]byte(after[0].line))
	if p.timeNanos != old || p.durationNanos != 60e9 {
		t.Errorf("the first minute covers %d from %d", p.durationNanos, p.timeNanos)
	}

	// A second run finds nothing to read: the merged chunk holds no more profiles than minutes.
	var due int
	ls.sql.QueryRow("SELECT count(*) FROM chunks WHERE "+compactSQL, profileStreams(ls, cpuType, nil, nil)[0].id, profileCutoff(now.Unix(), day)).Scan(&due)
	if due != 0 {
		t.Errorf("%d chunks due again", due)
	}

	// Reading: merged, by step, and as a flame graph.
	streams := profileStreams(ls, cpuType, nil, nil)
	m, err := mergeProfilesIn(t.Context(), ls, streams, 0, 1<<62, nil)
	if err != nil || m.total() != total {
		t.Fatalf("merged: %v, total %d want %d", err, m.total(), total)
	}
	series, err := profileSeries(t.Context(), ls, streams, old, now.UnixNano(), 60e9, nil, false, nil)
	if err != nil || len(series) != 1 || len(series[0].Points) != 4 || series[0].Points[0].V != float64(stacksOf(t, []byte(after[0].line))["main;work;spin"]+30) {
		t.Fatalf("series: %v %+v", err, series)
	}
	avg, _ := profileSeries(t.Context(), ls, streams, old, now.UnixNano(), 60e9, nil, true, nil)
	if avg[0].Points[0].V != series[0].Points[0].V/6 {
		t.Errorf("average: %v, want %v", avg[0].Points[0].V, series[0].Points[0].V/6)
	}
}

func TestProfileMatch(t *testing.T) {
	for _, q := range []string{"", "{}", " { } "} {
		if m, err := profileMatch(q); m != nil || err != nil {
			t.Errorf("%q: %v", q, err)
		}
	}
	m, err := profileMatch(`{service_name="api", env=~"prod|stage"}`)
	if err != nil || !m(map[string]string{"service_name": "api", "env": "stage"}) || m(map[string]string{"service_name": "api", "env": "dev"}) {
		t.Errorf("a selector: %v", err)
	}
	for _, q := range []string{`service_name="api"`, `{service_name="api"} |= "x"`, `{service_name=}`} {
		if _, err := profileMatch(q); err == nil {
			t.Errorf("%q passed", q)
		}
	}
}

// profileRig is a server with the module otel and an admin (session sess), and how to call it.
func profileRig(t *testing.T) (*logStore, func(method, path, ctype, session string, body []byte) (int, []byte)) {
	s := newSpanTestServer(t)
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Logins[hashToken("sess")] = &Login{User: "admin"}
		return nil
	})
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)
	return s.hub.logs.Load(), func(method, path, ctype, session string, body []byte) (int, []byte) {
		req, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(body))
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		if session != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: session})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
}

func TestProfileAPI(t *testing.T) {
	t.Parallel()
	ls, do := profileRig(t)
	now := time.Now()
	ts := now.Add(-10 * time.Minute).UnixNano()
	var profs []profileEntry
	for i, svc := range []string{"api", "api", "web"} {
		profs = append(profs, profileEntry{ts: ts + int64(i)*1e9, labels: map[string]string{"service_name": svc},
			pprof: testPprof(ts, map[string]int64{"main;work;spin": 10, "main;" + svc: 5})})
	}
	if _, err := ls.appendProfiles(1, "desk/otel", "otel", profs, &SignalSpec{}); err != nil {
		t.Fatal(err)
	}
	ls.sync()
	get := func(path string) string {
		code, b := do("GET", path, "", "sess", nil)
		if code != 200 {
			t.Fatalf("%s: %d %s", path, code, b)
		}
		return string(b)
	}
	sel := "&q=" + url.QueryEscape(`{service_name="api"}`)
	if b := get("/api/profiles/types"); !strings.Contains(b, `"id":"`+cpuType+`"`) || !strings.Contains(b, `"sampleUnit":"nanoseconds"`) {
		t.Errorf("types: %s", b)
	}
	if b := get("/api/profiles/labels"); !strings.Contains(b, `"service_name"`) || strings.Contains(b, "__") {
		t.Errorf("labels: %s", b)
	}
	if b := get("/api/profiles/labels/service_name/values"); !strings.Contains(b, `"values":["api","web"]`) {
		t.Errorf("values: %s", b)
	}
	var tree struct {
		Names    []string
		Nodes    [][]int64
		Total    int64
		Profiles int
		Unit     string
	}
	json.Unmarshal([]byte(get("/api/profiles/merge?type="+cpuType+sel)), &tree)
	if tree.Total != 30 || tree.Profiles != 2 || tree.Unit != "nanoseconds" || len(tree.Nodes) != 5 {
		t.Errorf("merge: %+v", tree)
	}
	code, b := do("GET", "/api/profiles/merge?format=pprof&type="+cpuType, "", "sess", nil)
	if p, err := decodePprof(b); code != 200 || err != nil || p.total() != 45 {
		t.Errorf("merge as pprof: %d %v", code, err)
	}
	if b := get("/api/profiles/series?step=1h&by=service_name&type=" + cpuType); !strings.Contains(b, `"kind":"series"`) || strings.Count(b, `"service_name"`) != 2 {
		t.Errorf("series: %s", b)
	}
	from2 := url.QueryEscape(now.Add(-2 * time.Hour).Format(time.RFC3339))
	to2 := url.QueryEscape(now.Add(-time.Hour).Format(time.RFC3339))
	if b := get("/api/profiles/diff?type=" + cpuType + sel + "&from2=" + from2 + "&to2=" + to2); !strings.Contains(b, `"diff":true`) || !strings.Contains(b, `"total2":0`) {
		t.Errorf("diff: %s", b)
	}
	if code, _ := do("GET", "/api/profiles/merge?type="+cpuType, "", "", nil); code != 401 {
		t.Errorf("without logging in: %d", code)
	}
	if code, _ := do("GET", "/api/profiles/merge", "", "sess", nil); code != 400 {
		t.Errorf("without a type: %d", code)
	}

	// Pyroscope's API, as Grafana calls it: protobuf, and JSON.
	call := func(method, ctype string, body []byte) []byte {
		code, b := do("POST", "/querier.v1.QuerierService/"+method, ctype, "sess", body)
		if code != 200 {
			t.Fatalf("%s: %d %s", method, code, b)
		}
		return b
	}
	if b := call("ProfileTypes", "application/json", []byte(`{}`)); !strings.Contains(string(b), `"ID":"`+cpuType+`"`) {
		t.Errorf("ProfileTypes: %s", b)
	}
	if b := call("LabelValues", "application/json", []byte(`{"name":"service_name","matchers":["{__profile_type__=\"`+cpuType+`\"}"]}`)); string(b) != `{"names":["api","web"]}`+"\n" {
		t.Errorf("LabelValues: %s", b)
	}
	if b := call("LabelNames", "application/json", []byte(`{}`)); !strings.Contains(string(b), `"__profile_type__"`) || strings.Contains(string(b), `"__kind"`) {
		t.Errorf("LabelNames: %s", b)
	}
	var req profPB
	req.str(1, cpuType)
	req.str(2, `{service_name="api"}`)
	req.int(3, now.Add(-time.Hour).UnixMilli())
	req.int(4, now.UnixMilli())
	b = call("SelectMergeStacktraces", "application/proto", req)
	var names []string
	var levels int
	var total int64
	rcvPB(b, func(num int, _ uint64, fg []byte) error {
		return rcvPB(fg, func(num int, v uint64, f []byte) error {
			switch num {
			case 1:
				names = append(names, string(f))
			case 2:
				levels++
			case 3:
				total = int64(v)
			}
			return nil
		})
	})
	if total != 30 || levels != 4 || names[0] != "total" || !strings.Contains(strings.Join(names, ","), "spin") {
		t.Errorf("SelectMergeStacktraces: total %d, %d levels, names %v", total, levels, names)
	}
	if b := call("SelectSeries", "application/json", []byte(`{"profileTypeID":"`+cpuType+`","labelSelector":"{}","groupBy":["service_name"],"step":3600}`)); strings.Count(string(b), `"service_name"`) != 2 {
		t.Errorf("SelectSeries: %s", b)
	}
	b = call("SelectMergeProfile", "application/proto", req)
	if p, err := decodePprof(b); err != nil || p.total() != 30 {
		t.Errorf("SelectMergeProfile: %v", err)
	}
	if b := call("Diff", "application/json", []byte(`{"left":{"profileTypeID":"`+cpuType+`","labelSelector":"{}"},"right":{"profileTypeID":"`+cpuType+`","labelSelector":"{service_name=\"web\"}"}}`)); !strings.Contains(string(b), `"leftTicks":45`) || !strings.Contains(string(b), `"rightTicks":15`) {
		t.Errorf("Diff: %s", b)
	}
	if code, b := do("POST", "/querier.v1.QuerierService/ProfileTypes", "application/json", "", []byte(`{}`)); code != 401 || !strings.Contains(string(b), "unauthenticated") {
		t.Errorf("Pyroscope's API without logging in: %d %s", code, b)
	}
}

// In a cluster with local storage each holder merges its own copy: one that missed a profile merges into another
// entry, and a query counts the fuller copy only, not both.
func TestProfileReplicas(t *testing.T) {
	t.Parallel()
	fastGossip(t)
	noStreamCache(t)
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
	c := logNode(t, "c", nodeOpts{peers: []string{a.host()}})
	clusterUp(t, a, b, c)
	now := time.Now()
	old := now.Add(-48 * time.Hour).Truncate(time.Minute).UnixNano()
	var profs []profileEntry
	var want int64
	for i := range 6 {
		ts := old + int64(i)*10e9
		profs = append(profs, profileEntry{ts: ts, labels: map[string]string{"service_name": "api"}, pprof: testPprof(ts, map[string]int64{"main;work": int64(1 + i)})})
		want += int64(1 + i)
	}
	if _, err := a.s.hub.logs.Load().appendProfiles(1, "desk/otel", "otel", profs, &SignalSpec{}); err != nil {
		t.Fatal(err)
	}
	total := func() (n int64) {
		ls := c.s.hub.logs.Load()
		err := readProfiles(t.Context(), ls, profileStreams(ls, cpuType, nil, nil), 0, 1<<62, nil, func(_ *logStream, _ *logEntry, p *pprofProfile) error {
			n += p.total()
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	waitForT(t, "both holders to keep the profiles", func() bool { return total() == want })
	if st := profileStreams(c.s.hub.logs.Load(), cpuType, nil, nil); len(st) != 1 || st[0].oldest != old || st[0].newest != old+50e9 {
		t.Errorf("the cluster's stream's times: %+v", st)
	}
	var holders []*logStore
	for _, n := range []*node{a, b, c} {
		ls := n.s.hub.logs.Load()
		if len(ls.localStreams(func(l map[string]string) bool { return l["__kind"] == "profile" })) > 0 {
			holders = append(holders, ls)
		}
	}
	if len(holders) != 2 {
		t.Fatalf("%d holders, want 2", len(holders))
	}
	for i, ls := range holders {
		ls.sync()
		ls.flushDue(true)
		if i == 1 { // this one missed the last profile
			local := ls.localStreams(func(l map[string]string) bool { return l["__kind"] == "profile" })
			if n, err := ls.deleteLines(t.Context(), local, old+50e9, old+51e9, nil); n != 1 || err != nil {
				t.Fatalf("deleting a profile: %d %v", n, err)
			}
		}
		if err := compactLocalProfiles(t.Context(), ls, now.Unix(), func(int, string, string) int64 { return day }); err != nil {
			t.Fatal(err)
		}
	}
	if got := total(); got != want {
		t.Errorf("after compaction: total %d, want %d", got, want)
	}
}

// With shared storage, the compact lease holder merges the bucket's chunks: a new object, the old one gone.
func TestProfileCompactionShared(t *testing.T) {
	u, pg, f := sharedSetup(t)
	a := sharedLogNode(t, "a", u, f, "shared", nodeOpts{})
	b := sharedLogNode(t, "b", u, f, "shared", nodeOpts{peers: []string{a.host()}, roles: "web,query,rules,compact"})
	sharedUp(t, a, b)
	ls := a.s.hub.logs.Load()
	now := time.Now()
	old := now.Add(-48 * time.Hour).Truncate(time.Minute).UnixNano()
	var profs []profileEntry
	for i := range 6 {
		ts := old + int64(i)*10e9
		profs = append(profs, profileEntry{ts: ts, labels: map[string]string{"service_name": "api"}, pprof: testPprof(ts, map[string]int64{"main;work": 2})})
	}
	seq, err := ls.appendProfiles(1, "desk/otel", "otel", profs, &SignalSpec{})
	if err != nil {
		t.Fatal(err)
	}
	waitForT(t, "the profiles to be saved", func() bool { c, failed := ls.saved(); return c >= seq && (failed == nil || !failed(seq)) })
	for _, n := range []*node{a, b} {
		n.s.hub.logs.Load().sync()
		n.s.hub.logs.Load().flushDue(true)
	}
	settle(t, a, b)
	if n := indexCount(t, pg, "SELECT coalesce(sum(lines), 0) FROM _log_chunks"); n != 6 {
		t.Fatalf("%d profiles in the bucket, want 6", n)
	}
	if n := indexCount(t, pg, "SELECT first FROM _log_streams"); n != old {
		t.Errorf("the index's first %d, want %d", n, old)
	}
	holder, _ := compactHolder(t, a, b)
	hls := holder.s.hub.logs.Load()
	if err := hls.cluster.compactSharedProfiles(hls, now.Unix(), func(int, string, string) int64 { return day }); err != nil {
		t.Fatal(err)
	}
	if n := indexCount(t, pg, "SELECT coalesce(sum(lines), 0) FROM _log_chunks"); n != 1 {
		t.Errorf("%d entries in the bucket after compaction, want 1", n)
	}
	if n := indexCount(t, pg, "SELECT count(*) FROM _log_gone"); n != 1 {
		t.Errorf("%d objects to delete, want the old chunk's", n)
	}
	if err := hls.cluster.retainShared(now.Unix()); err != nil { // which refreshes first and last
		t.Fatal(err)
	}
	if n := indexCount(t, pg, "SELECT last FROM _log_streams"); n != old {
		t.Errorf("the index's last %d after merging, want the minute's start %d", n, old)
	}
	if st := profileStreams(ls, cpuType, nil, nil); len(st) != 1 || st[0].oldest != old || len(profileStreamsIn(ls, st, old+60e9, old+120e9)) != 0 {
		t.Errorf("the stream's times: %+v", st)
	}
	var total int64
	readProfiles(t.Context(), ls, profileStreams(ls, cpuType, nil, nil), 0, 1<<62, nil, func(_ *logStream, e *logEntry, p *pprofProfile) error {
		total += p.total()
		return nil
	})
	if total != 12 {
		t.Errorf("total %d after compaction, want 12", total)
	}
}

// spanPprof is a CPU profile whose samples carry span ids (as Pyroscope's SDKs label them): stack → span → value.
func spanPprof(t0 int64, samples map[string]map[string]int64) []byte {
	b := newPprofBuilder(true)
	b.sampleType("cpu", "nanoseconds")
	b.p.periodType = pprofType{b.str("cpu"), b.str("nanoseconds")}
	b.p.timeNanos = t0
	for _, st := range slices.Sorted(maps.Keys(samples)) {
		frames := strings.Split(st, ";")
		var locs []uint64
		for i := len(frames) - 1; i >= 0; i-- {
			f := b.function(frames[i], frames[i], "main.go", 1)
			locs = append(locs, b.location(0, 0, []pprofLine{{f, int64(10 + i), 0}}, false))
		}
		for span, v := range samples[st] {
			var labels []pprofLabel
			if span != "" {
				labels = []pprofLabel{{key: b.str("span_id"), str: b.str(span)}, {key: b.str("span_name"), str: b.str("GET /x")}}
			}
			b.sample(locs, []int64{v}, labels)
		}
	}
	return b.profile().encode()
}

func TestProfileFilter(t *testing.T) {
	p, _ := decodePprof(spanPprof(1, map[string]map[string]int64{"main;work;spin": {"00F067AA0BA902B7": 10, "": 5}, "main;idle": {"aaaaaaaaaaaaaaaa": 3}}))
	sum := func(f *profileFilter) map[string]int64 { return stacksOf(t, f.apply(p).encode()) }
	if got := sum(&profileFilter{spans: map[string]bool{"00f067aa0ba902b7": true}}); len(got) != 1 || got["main;work;spin"] != 10 {
		t.Errorf("a span: %v", got)
	}
	if got := sum(&profileFilter{callSite: []string{"main", "work"}}); len(got) != 1 || got["main;work;spin"] != 15 {
		t.Errorf("a call site: %v", got)
	}
	if got := sum(&profileFilter{callSite: []string{"main", "work", "spin", "deeper"}}); len(got) != 0 {
		t.Errorf("a call site deeper than any stack: %v", got)
	}
	got := sum(&profileFilter{keepLocs: 1, aggregate: true})
	if len(got) != 2 || got["spin"] != 15 || got["idle"] != 3 {
		t.Errorf("Go PGO: %v", got)
	}
	q := (&profileFilter{keepLocs: 1, aggregate: true}).apply(p)
	if l := q.locations[q.locAt[q.samples[0].locs[0]]]; l.lines[0].line != 0 {
		t.Errorf("aggregated callees keep line %d", l.lines[0].line)
	}
	if (*profileFilter)(nil).apply(p) != p {
		t.Error("no filter copied the profile")
	}
}

func TestProfileSpansAndMore(t *testing.T) {
	t.Parallel()
	ls, do := profileRig(t)
	now := time.Now()
	ts := now.Add(-10 * time.Minute).UnixNano()
	profs := []profileEntry{
		{ts: ts, labels: map[string]string{"service_name": "shop"}, pprof: spanPprof(ts, map[string]map[string]int64{
			"main;work;spin": {"00f067aa0ba902b7": 10, "": 5}, "main;idle": {"aaaaaaaaaaaaaaaa": 3}})},
	}
	// Two in-use snapshots sent to be averaged (aggregationType=average): they count as their average.
	for i, v := range []string{"10", "30"} {
		r := httptest.NewRequest("POST", "/ingest?name=cache.inuse_space&aggregationType=average&from="+strconv.FormatInt(ts/1e9+int64(i), 10), strings.NewReader("main;fill "+v))
		ms, err := pyroscopeIngest(r, newProfileBases().baser(), pprofRcvBytes)
		if err != nil {
			t.Fatal(err)
		}
		at, _ := parseLogTime(ms[0].TS)
		profs = append(profs, profileEntry{ts: at, labels: ms[0].Labels, pprof: ms[0].Pprof})
	}
	if _, err := ls.appendProfiles(1, "desk/otel", "otel", profs, &SignalSpec{}); err != nil {
		t.Fatal(err)
	}
	ls.sync()
	get := func(path string) string {
		code, b := do("GET", path, "", "sess", nil)
		if code != 200 {
			t.Fatalf("%s: %d %s", path, code, b)
		}
		return string(b)
	}
	if b := get("/api/profiles/merge?spans=00F067AA0BA902B7"); !strings.Contains(b, `"total":10`) || !strings.Contains(b, `"type":"`+cpuType+`"`) {
		t.Errorf("a span's profile: %s", b)
	}
	inuse := "memory:inuse_space:bytes:space:bytes"
	if b := get("/api/profiles/merge?type=" + inuse); !strings.Contains(b, `"total":20`) || !strings.Contains(b, `"profiles":2`) {
		t.Errorf("averaged: %s", b)
	}
	if b := get("/api/profiles/series?step=1h&type=" + inuse); !strings.Contains(b, `"v":20`) {
		t.Errorf("averaged series: %s", b)
	}
	past := "?from=" + strconv.FormatInt(now.Add(-48*time.Hour).Unix(), 10) + "&to=" + strconv.FormatInt(now.Add(-47*time.Hour).Unix(), 10)
	if b := get("/api/profiles/types" + past); b != `{"types":[]}`+"\n" {
		t.Errorf("types two days ago: %s", b)
	}
	if b := get("/api/profiles/labels/service_name/values"); !strings.Contains(b, `["cache","shop"]`) {
		t.Errorf("label values: %s", b)
	}

	call := func(method, ctype string, body []byte) []byte {
		code, b := do("POST", "/querier.v1.QuerierService/"+method, ctype, "sess", body)
		if code != 200 {
			t.Fatalf("%s: %d %s", method, code, b)
		}
		return b
	}
	sel := `"profileTypeID":"` + cpuType + `","labelSelector":"{service_name=\"shop\"}"`
	if b := call("SelectMergeSpanProfile", "application/json", []byte(`{`+sel+`,"spanSelector":["00f067aa0ba902b7"]}`)); !strings.Contains(string(b), `"total":10`) {
		t.Errorf("SelectMergeSpanProfile: %s", b)
	}
	if b := call("SelectMergeProfile", "application/json", []byte(`{`+sel+`,"stackTraceSelector":{"callSite":[{"name":"main"},{"name":"idle"}]}}`)); !strings.Contains(string(b), `"value":["3"]`) || strings.Contains(string(b), `"value":["15"]`) {
		t.Errorf("SelectMergeProfile at a call site: %s", b)
	}
	b := call("SelectMergeStacktraces", "application/json", []byte(`{`+sel+`,"format":"PROFILE_FORMAT_TREE"}`))
	var tree struct{ Tree []byte }
	json.Unmarshal(b, &tree)
	r := &jfrReader{b: tree.Tree} // the root: no name, no self, one child (main)
	if r.varint() != 0 || r.varint() != 0 || r.varint() != 1 || r.varint() != 4 || string(r.raw(4)) != "main" || r.varint() != 0 || r.varint() != 2 {
		t.Errorf("tree: %q", tree.Tree)
	}
	var stats struct {
		DataIngested                         bool
		OldestProfileTime, NewestProfileTime int64
	}
	json.Unmarshal(call("GetProfileStats", "application/json", []byte(`{}`)), &stats)
	if !stats.DataIngested || stats.OldestProfileTime != ts/1e9*1000 || stats.NewestProfileTime < stats.OldestProfileTime {
		t.Errorf("GetProfileStats: %+v", stats)
	}
	if b := call("ProfileTypes", "application/json", []byte(`{"start":"`+strconv.FormatInt(now.Add(-48*time.Hour).UnixMilli(), 10)+`","end":"`+strconv.FormatInt(now.Add(-47*time.Hour).UnixMilli(), 10)+`"}`)); string(b) != `{"profileTypes":[]}`+"\n" {
		t.Errorf("ProfileTypes two days ago: %s", b)
	}
}

// A stream's first and last follow its lines, and come back from its chunks after retention.
func TestStreamTimes(t *testing.T) {
	t.Parallel()
	s := newSpanTestServer(t)
	ls := s.hub.logs.Load()
	now := time.Now()
	old, recent := now.Add(-48*time.Hour).UnixNano(), now.Add(-10*time.Minute).UnixNano()
	for _, ts := range []int64{old, recent} {
		if _, err := ls.appendProfiles(1, "desk/otel", "otel", []profileEntry{{ts: ts, labels: map[string]string{"service_name": "api"}, pprof: testPprof(ts, map[string]int64{"a": 1})}}, &SignalSpec{}); err != nil {
			t.Fatal(err)
		}
		ls.sync()
		ls.flushDue(true) // a chunk each
	}
	st := profileStreams(ls, cpuType, nil, nil)
	day2 := [2]int64{old - 1e9, old + 1e9}
	if st[0].oldest != old || st[0].newest != recent || len(profileStreamsIn(ls, st, day2[0], day2[1])) != 1 {
		t.Fatalf("times %d %d", st[0].oldest, st[0].newest)
	}
	if _, err := ls.sql.Exec("DELETE FROM chunks WHERE t1 < ?", now.Add(-24*time.Hour).UnixNano()); err != nil { // as retention does
		t.Fatal(err)
	}
	if err := ls.refreshTimes(); err != nil {
		t.Fatal(err)
	}
	var first int64
	ls.sql.QueryRow("SELECT first FROM streams WHERE id = ?", st[0].id).Scan(&first)
	if st[0].oldest != recent || first != recent || len(profileStreamsIn(ls, st, day2[0], day2[1])) != 0 {
		t.Errorf("after retention: oldest %d, first %d, want %d", st[0].oldest, first, recent)
	}
	ls.appendProfiles(1, "desk/otel", "otel", []profileEntry{{ts: now.UnixNano(), labels: map[string]string{"service_name": "api"}, pprof: testPprof(1, map[string]int64{"a": 2})}}, &SignalSpec{})
	ls.sync()
	ls.refreshTimes() // a line still in the head counts
	if st[0].newest != now.UnixNano() {
		t.Errorf("newest %d, want the head's %d", st[0].newest, now.UnixNano())
	}
}
