package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// allocPprof is a Go-like allocations profile (cumulative alloc_space, a snapshot inuse_space) of one stack.
func allocPprof(alloc, inuse int64) []byte {
	b := newPprofBuilder(false)
	b.sampleType("alloc_space", "bytes")
	b.sampleType("inuse_space", "bytes")
	b.p.periodType = pprofType{b.str("space"), b.str("bytes")}
	b.p.timeNanos = 1_700_000_000e9
	f := b.function("main.alloc", "main.alloc", "main.go", 1)
	b.sample([]uint64{b.location(0, 0, []pprofLine{{function: f, line: 5}}, false)}, []int64{alloc, inuse}, nil)
	return gzipPprof(b.profile().encode())
}

func TestPyroscopeIngest(t *testing.T) {
	ingest := func(query, ctype string, body []byte) ([]profileMsg, error) {
		r := httptest.NewRequest("POST", "/ingest?"+query, bytes.NewReader(body))
		r.Header.Set("Content-Type", ctype)
		return pyroscopeIngest(r, "")
	}
	ms, err := ingest("name=app.cpu%7Benv%3Dprod%2Cregion%3Deu%7D&from=1700000000&until=1700000010&sampleRate=100&spyName=pyspy", "",
		[]byte("main;work;spin 10\nmain;idle 5\n"))
	if err != nil || len(ms) != 1 {
		t.Fatalf("folded: %v, %d", err, len(ms))
	}
	m := ms[0]
	if m.Labels["service_name"] != "app" || m.Labels["env"] != "prod" || m.Labels["region"] != "eu" || m.Labels["__name__"] != "process_cpu" || m.TS != "2023-11-14T22:13:20Z" {
		t.Errorf("folded: %+v", m)
	}
	got := stacksOf(t, m.Pprof)
	if got["main;work;spin"] != 10*1e7 || got["main;idle"] != 5*1e7 {
		t.Errorf("folded stacks: %v", got)
	}
	parts, _ := splitProfile(m.Pprof)
	if len(parts) != 1 || parts[0].typeID != cpuType {
		t.Errorf("folded's type: %+v", parts)
	}

	ms, err = ingest("name=app.mutex_count&format=folded", "text/plain", []byte("a;b 3"))
	if parts, _ := splitProfile(ms[0].Pprof); err != nil || profileTypeNamed(parts[0].typeID, ms[0].Labels["__name__"]) != "mutex:contentions:count:contentions:count" {
		t.Errorf("mutex: %v %+v", err, parts)
	}

	pp := testPprof(1_700_000_000e9, map[string]int64{"main;work": 4})
	ms, err = ingest("name=my.app&format=pprof", "application/octet-stream", gzipPprof(pp))
	if err != nil || len(ms) != 1 || ms[0].Labels["service_name"] != "my.app" || ms[0].Labels["__name__"] != "" || stacksOf(t, ms[0].Pprof)["main;work"] != 4 {
		t.Errorf("pprof: %v %+v", err, ms)
	}

	// Its time: from and until when given (as Pyroscope has it), else the pprof's own, else when it came.
	for _, tt := range []struct {
		query    string
		ts       string
		duration int64
	}{
		{"&from=1763200000&until=1763200015", "2025-11-15T09:46:40Z", 15e9},
		{"&from=1763200000000&until=1763200015000", "2025-11-15T09:46:40Z", 15e9}, // milliseconds
		{"&from=1763200000", "2025-11-15T09:46:40Z", 0},
		{"", "2023-11-14T22:13:20Z", 10e9}, // the pprof's
	} {
		ms, err := ingest("name=my.app&format=pprof"+tt.query, "", gzipPprof(pp))
		p, _ := decodePprof(ms[0].Pprof)
		if err != nil || ms[0].TS != tt.ts || p.durationNanos != tt.duration {
			t.Errorf("%q: %v, at %s for %d", tt.query, err, ms[0].TS, p.durationNanos)
		}
	}
	hourAgo := time.Now().Add(-time.Hour)
	ms, _ = ingest("name=my.app&format=pprof&from=now-1h&until=now", "", gzipPprof(testPprof(0, map[string]int64{"a": 1})))
	if at, _ := parseLogTime(ms[0].TS); at < hourAgo.Add(-time.Minute).UnixNano() || at > hourAgo.Add(time.Minute).UnixNano() {
		t.Errorf("now-1h: %s", ms[0].TS)
	}
	ms, _ = ingest("name=my.app&format=pprof", "", gzipPprof(testPprof(0, map[string]int64{"a": 1})))
	if at, _ := parseLogTime(ms[0].TS); time.Since(time.Unix(0, at)) > time.Minute {
		t.Errorf("without a time: %s", ms[0].TS)
	}

	var body bytes.Buffer // multipart, with the profile before as prev_profile
	mw := multipart.NewWriter(&body)
	for name, b := range map[string][]byte{"profile": allocPprof(100, 40), "prev_profile": allocPprof(70, 30),
		"sample_type_config": []byte(`{"alloc_space":{"units":"bytes","cumulative":true},"inuse_space":{"units":"lock_nanoseconds","aggregation":"average","display-name":"inuse_bytes"}}`)} {
		w, _ := mw.CreateFormFile(name, name)
		w.Write(b)
	}
	mw.Close()
	ms, err = ingest("name=app&from=1700000000", mw.FormDataContentType(), body.Bytes())
	if err != nil || len(ms) != 1 {
		t.Fatalf("multipart: %v", err)
	}
	p, _ := decodePprof(ms[0].Pprof)
	if v := p.samples[0].values; len(v) != 2 || v[0] != 30 || v[1] != 40 {
		t.Errorf("multipart's delta: %v", v)
	}
	parts, _ = splitProfile(ms[0].Pprof)
	if len(parts) != 2 || parts[1].typeID != "memory:inuse_bytes:nanoseconds:space:bytes" {
		t.Fatalf("sample_type_config's name and units: %+v", parts)
	}
	for i, want := range []bool{false, true} { // inuse is averaged, alloc added up
		if q, _ := decodePprof(parts[i].data); q.averaged() != want {
			t.Errorf("%s averaged: %v", parts[i].typeID, q.averaged())
		}
	}

	for _, tt := range []struct{ query, ctype, body, why string }{
		{"name=app&format=jfr", "", "x", "JFR"},
		{"name=app", "application/x-jfr", "x", "JFR"},
		{"name=app&format=trie", "", "x", "isn't read"},
		{"name=app", "", "no count here", "folded stacks"},
		{"from=1", "", "a 1", "name"},
		{"name=app&format=pprof", "", "garbage", "bad pprof"},
	} {
		if _, err := ingest(tt.query, tt.ctype, []byte(tt.body)); err == nil || !strings.Contains(err.Error(), tt.why) {
			t.Errorf("%s: %v, want %q", tt.query, err, tt.why)
		}
	}
}

func TestPyroscopePush(t *testing.T) {
	push := func(labels map[string]string, raws ...[]byte) []byte {
		var b profPB
		b.msg(1, func(s *profPB) {
			for k, v := range labels {
				s.msg(1, func(l *profPB) { l.str(1, k); l.str(2, v) })
			}
			for _, raw := range raws {
				s.msg(2, func(r *profPB) { r.bytes(1, raw); r.str(2, "id") })
			}
		})
		return b
	}
	pp := testPprof(1_700_000_000e9, map[string]int64{"main;work": 4})
	ms, err := pyroscopePushBody(push(map[string]string{"__name__": "process_cpu", "service_name": "api", "__session_id__": "x"}, gzipPprof(pp), pp), true, "")
	if err != nil || len(ms) != 2 || ms[0].Labels["__name__"] != "process_cpu" || ms[0].Labels["__session_id__"] != "" || ms[0].Labels["service_name"] != "api" {
		t.Fatalf("push: %v %+v", err, ms)
	}
	if stacksOf(t, ms[1].Pprof)["main;work"] != 4 || ms[1].TS != "2023-11-14T22:13:20Z" {
		t.Errorf("push's second profile: %+v", ms[1])
	}

	// Sent whole (Alloy scraping Go's allocations): the first is the base, then each the difference.
	labels := map[string]string{"__name__": "memory", "service_name": "whole", "__delta__": "false"}
	if ms, err := pyroscopePushBody(push(labels, allocPprof(100, 40)), true, ""); err != nil || len(ms) != 0 {
		t.Fatalf("the first whole profile: %v %d", err, len(ms))
	}
	ms, err = pyroscopePushBody(push(labels, allocPprof(130, 20)), true, "")
	if err != nil || len(ms) != 1 {
		t.Fatalf("the second whole profile: %v", err)
	}
	p, _ := decodePprof(ms[0].Pprof)
	if v := p.samples[0].values; v[0] != 30 || v[1] != 20 {
		t.Errorf("delta of whole profiles: %v", v)
	}
	// Another organization's series of the same labels has bases of its own: its first only starts its count.
	if ms, err := pyroscopePushBody(push(labels, allocPprof(500, 40)), true, "org2"); err != nil || len(ms) != 0 {
		t.Errorf("another scope's first whole profile: %v %d", err, len(ms))
	}
	if ms, err = pyroscopePushBody(push(labels, allocPprof(150, 20)), true, ""); err != nil || len(ms) != 1 {
		t.Fatalf("the third whole profile: %v", err)
	}
	if p, _ := decodePprof(ms[0].Pprof); p.samples[0].values[0] != 20 {
		t.Errorf("delta after another scope's: %v", p.samples[0].values)
	}

	js, _ := json.Marshal(map[string]any{"series": []any{map[string]any{"labels": []any{map[string]string{"name": "service_name", "value": "js"}},
		"samples": []any{map[string]string{"rawProfile": base64.StdEncoding.EncodeToString(pp), "ID": "x"}}}}})
	if ms, err := pyroscopePushBody(js, false, ""); err != nil || len(ms) != 1 || ms[0].Labels["service_name"] != "js" {
		t.Errorf("push as JSON: %v %+v", err, ms)
	}
	if _, err := pyroscopePushBody([]byte{0x0a, 0x09}, true, ""); err == nil {
		t.Error("a broken push passed")
	}
}

func TestPyroscopeReceiver(t *testing.T) {
	var buf bytes.Buffer
	out := &rcvOut{w: bufio.NewWriter(&buf)}
	h := rcvHandler(rcvConfig{kind: "pyroscope", key: "k"}, out)
	post := func(path, ctype string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, bytes.NewReader(body))
		r.Header.Set("Content-Type", ctype)
		r.Header.Set("Authorization", "Bearer k")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := post("/ingest?name=app.cpu", "", []byte("a;b 1")); w.Code != 200 {
		t.Errorf("ingest: %d %s", w.Code, w.Body)
	}
	js := `{"series":[{"labels":[{"name":"service_name","value":"x"}],"samples":[{"rawProfile":"` + base64.StdEncoding.EncodeToString(testPprof(1, map[string]int64{"a": 1})) + `"}]}]}`
	if w := post("/push.v1.PusherService/Push", "application/json", []byte(js)); w.Code != 200 || w.Body.String() != "{}\n" {
		t.Errorf("push: %d %q", w.Code, w.Body)
	}
	if w := post("/push.v1.PusherService/Push", "application/proto", nil); w.Code != 200 || w.Header().Get("Content-Type") != "application/proto" {
		t.Errorf("an empty push: %d %q", w.Code, w.Header())
	}
	if w := post("/push.v1.PusherService/Push", "application/json", []byte("{")); w.Code != 400 || !strings.Contains(w.Body.String(), `"code":"invalid_argument"`) {
		t.Errorf("a bad push: %d %s", w.Code, w.Body)
	}
	r := httptest.NewRequest("POST", "/ingest?name=app", strings.NewReader("a 1"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("without the key: %d", w.Code)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var msg struct{ Profiles []profileMsg }
	if len(lines) != 2 || json.Unmarshal([]byte(lines[0]), &msg) != nil || len(msg.Profiles) != 1 || msg.Profiles[0].Labels["service_name"] != "app" {
		t.Fatalf("printed:\n%s", buf.String())
	}
	if _, err := splitProfile(msg.Profiles[0].Pprof); err != nil {
		t.Errorf("the printed pprof: %v", err)
	}
}

func TestProfileBasesKept(t *testing.T) {
	file := t.TempDir() + "/profile-bases"
	useProfileBases(file)
	t.Cleanup(func() {
		profileBases.Lock()
		profileBases.file, profileBases.m, profileBases.bytes = "", map[string]profileBaseOf{}, 0
		profileBases.Unlock()
	})
	labels := map[string]string{"__name__": "memory", "service_name": "kept", "__delta__": "false"}
	p := func(alloc, inuse int64) *pprofProfile { q, _ := decodePprof(allocPprof(alloc, inuse)); return q }
	if profileBase(p(100, 40), labels, "") != nil {
		t.Fatal("the first whole profile was kept")
	}
	if err := saveProfileBases(); err != nil {
		t.Fatal(err)
	}
	profileBases.Lock() // as after a restart
	profileBases.m, profileBases.bytes = map[string]profileBaseOf{}, 0
	profileBases.Unlock()
	useProfileBases(file)
	d := profileBase(p(150, 10), labels, "")
	if d == nil || valueSum(d, 0) != 50 || valueSum(d, 1) != 10 {
		t.Fatalf("after a restart: %+v", d)
	}
	if d := profileBase(p(20, 5), labels, ""); d == nil || valueSum(d, 0) != 20 { // counts went down: the program restarted
		t.Errorf("after the program restarted: %+v", d)
	}
	profileBases.Lock()
	key := labelKey(labels)
	b := profileBases.m[key]
	b.t -= 2 * profileBaseGap
	profileBases.m[key] = b
	profileBases.Unlock()
	if d := profileBase(p(500, 5), labels, ""); d != nil {
		t.Errorf("after a long gap: %+v", d)
	}
}
