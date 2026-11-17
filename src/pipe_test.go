package unidash

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var pipeNow = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

// pipeOnce runs in through the stages in cfg to its end, at pipeNow.
func pipeOnce(t *testing.T, cfg, in string) string {
	t.Helper()
	stages, err := parsePipeConfig([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := pipeRun(context.Background(), stages, strings.NewReader(in), &out, func() time.Time { return pipeNow }); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// pipeLive runs cfg over a pipe the test writes to, with a clock it moves.
func pipeLive(t *testing.T, cfg string) (in *io.PipeWriter, out *syncBuf, clock *atomic.Int64, done chan error) {
	t.Helper()
	old := pipeTick
	pipeTick = 2 * time.Millisecond
	t.Cleanup(func() { pipeTick = old })
	stages, err := parsePipeConfig([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	r, w := io.Pipe()
	out, clock, done = &syncBuf{}, &atomic.Int64{}, make(chan error, 1)
	clock.Store(pipeNow.UnixNano())
	go func() {
		done <- pipeRun(context.Background(), stages, r, out, func() time.Time { return time.Unix(0, clock.Load()) })
	}()
	t.Cleanup(func() { w.Close() })
	return w, out, clock, done
}

func TestPipeStages(t *testing.T) {
	long := strings.Repeat("a", 129)
	for _, c := range []struct{ name, cfg, in, want string }{
		{"json all", `[{"json":{}}]`, `{"line":"{\"a\":1,\"b\":{\"c\":\"x\"},\"d\":[1]}"}`,
			`{"fields":{"a":"1","b_c":"x"},"line":"{\"a\":1,\"b\":{\"c\":\"x\"},\"d\":[1]}"}`},
		{"json some", `[{"json":{"fields":["b.c"]}}]`, `{"line":"{\"a\":1,\"b\":{\"c\":\"x\"}}"}`,
			`{"fields":{"b_c":"x"},"line":"{\"a\":1,\"b\":{\"c\":\"x\"}}"}`},
		{"json object without line", `[{"json":{}}]`, `{"msg":"hi","level":"info"}`,
			`{"fields":{"level":"info","msg":"hi"},"line":"{\"msg\":\"hi\",\"level\":\"info\"}"}`},
		{"logfmt", `[{"logfmt":{}}]`, `level=info msg="hello world" status=200`,
			`{"fields":{"level":"info","msg":"hello world","status":"200"},"line":"level=info msg=\"hello world\" status=200"}`},
		{"regex", `[{"regex":"(?P<status>\\d{3}) (?P<path>\\S+)"}]`, `GET 404 /missing`,
			`{"fields":{"path":"/missing","status":"404"},"line":"GET 404 /missing"}`},
		{"level from field", `[{"logfmt":{}},{"level":"lvl"}]`, `lvl=WARNING x=1`,
			`{"fields":{"lvl":"WARNING","x":"1"},"level":"warn","line":"lvl=WARNING x=1"}`},
		{"level detected", `[{"level":"severity"}]`, `ERROR disk full`, `{"level":"error","line":"ERROR disk full"}`},
		{"level kept", `[{"level":"severity"}]`, `{"line":"ERROR x","level":"info"}`, `{"line":"ERROR x","level":"info"}`},
		{"time unixms", `[{"logfmt":{}},{"time":{"field":"t","format":"unixms"}}]`, `t=1700000000123`,
			`{"fields":{"t":"1700000000123"},"line":"t=1700000000123","ts":"2023-11-14T22:13:20.123Z"}`},
		{"time unix", `[{"time":{"field":"t","format":"unix"}}]`, `{"line":"a","fields":{"t":1700000000.5}}`,
			`{"fields":{"t":1700000000.5},"line":"a","ts":"2023-11-14T22:13:20.5Z"}`},
		{"time rfc3339", `[{"time":{"field":"t","format":"rfc3339"}}]`, `{"line":"a","fields":{"t":"2026-11-14T12:00:00+01:00"}}`,
			`{"fields":{"t":"2026-11-14T12:00:00+01:00"},"line":"a","ts":"2026-11-14T11:00:00Z"}`},
		{"time layout", `[{"regex":"^(?P<when>\\S+ \\S+)"},{"time":{"field":"when","format":"2006-01-02 15:04:05"}}]`, `2026-11-14 10:00:00 up`,
			`{"fields":{"when":"2026-11-14 10:00:00"},"line":"2026-11-14 10:00:00 up","ts":"2026-11-14T10:00:00Z"}`},
		{"time unreadable", `[{"time":{"field":"t"}}]`, `{"line":"a","fields":{"t":"soon"}}`, `{"line":"a","fields":{"t":"soon"}}`},
		{"labels", `[{"logfmt":{}},{"labels":["status","service","big","none"]}]`, `status=200 service=web x=1 big=` + long,
			`{"fields":{"big":"` + long + `","x":"1"},"labels":{"service":"web","status":"200"},"line":"status=200 service=web x=1 big=` + long + `"}`},
		{"drop line", `[{"drop":{"line":"healthz"}}]`, "GET /healthz\nGET /api\n", "GET /api"},
		{"drop level", `[{"drop":{"field":{"level":"debug|trace"}}}]`, "DEBUG noisy\n{\"line\":\"x\",\"level\":\"trace\"}\nINFO kept\n", "INFO kept"},
		{"keep", `[{"keep":{"line":"^GET","field":{"labels.service":"web"}}}]`,
			"{\"line\":\"GET /\",\"labels\":{\"service\":\"web\"}}\n{\"line\":\"GET /\",\"labels\":{\"service\":\"db\"}}\n{\"line\":\"PUT /\",\"labels\":{\"service\":\"web\"}}\nGET plain\n",
			`{"line":"GET /","labels":{"service":"web"}}`},
		{"template", `[{"logfmt":{}},{"template":"{{.fields.method}} {{.fields.path}} {{.fields.nope}}{{.labels.x}}<{{.level}}>"}]`, `method=GET path=/x`,
			`{"fields":{"method":"GET","path":"/x"},"line":"GET /x <unknown>"}`},
		{"redact", `[{"redact":{"patterns":["(?i)bearer [a-z0-9._-]+"],"replace":"[x]"}}]`, "auth Bearer abc.def ok\n{\"line\":\"a\",\"fields\":{\"q\":\"Bearer zzz\",\"n\":5}}",
			"{\"line\":\"auth [x] ok\"}\n{\"fields\":{\"n\":5,\"q\":\"[x]\"},\"line\":\"a\"}"},
	} {
		if got := strings.TrimSpace(pipeOnce(t, c.cfg, c.in)); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestPipePassThrough(t *testing.T) {
	noop := `[{"drop":{"line":"nomatch"}},{"sample":{"rate":1}},{"redact":{"builtin":true}},{"logfmt":{"fields":["zzz"]}},{"labels":["zzz"]}]`
	in := `{"ts":"2026-11-14T10:00:00Z","line":"hello","labels":{"b":"1","a":"2"},"x":1}` + "\nplain text line\n" +
		`{"lines":[{"line":"a"},"b"]}` + "\n42\n"
	for _, cfg := range []string{"", noop} {
		if got := pipeOnce(t, cfg, in); got != in {
			t.Errorf("config %q changed the lines:\n%s", cfg, got)
		}
	}
	batch := `{"lines":[{"line":"keep"},{"line":"drop me"},"keep2"]}` + "\n" + `{"lines":["drop all"]}` + "\n"
	if got := pipeOnce(t, `[{"drop":{"line":"drop"}}]`, batch); got != `{"lines":[{"line":"keep"},"keep2"]}`+"\n" {
		t.Errorf("batch: %s", got)
	}
	if got := pipeOnce(t, `[{"level":""}]`, `{"lines":[{"line":"WARN a"},"b"]}`); got != `{"lines":[{"level":"warn","line":"WARN a"},{"level":"unknown","line":"b"}]}`+"\n" {
		t.Errorf("changed batch: %s", got)
	}

	// a line in is a line out, without waiting for more input
	w, out, _, _ := pipeLive(t, `[{"level":""}]`)
	fmt.Fprintln(w, "ERROR one")
	waitForT(t, "the first line", func() bool { return out.String() == `{"level":"error","line":"ERROR one"}`+"\n" })
}

func TestPipeCombined(t *testing.T) {
	cfg := `[{"logfmt":{}},{"labels":["service"]},{"drop":{"field":{"level":"debug"}}},{"redact":{"builtin":true}},{"limit":{"rate":1,"burst":2,"by":"labels.service"}}]`
	in := `level=debug service=web msg=noise
level=info service=web msg="login ok" password=hunter2
level=info service=web msg=two
level=info service=web msg=three
level=info service=db msg=one
`
	want := `{"fields":{"level":"info","msg":"login ok","password":"***"},"labels":{"service":"web"},"line":"level=info service=web msg=\"login ok\" password=***"}
{"fields":{"level":"info","msg":"two"},"labels":{"service":"web"},"line":"level=info service=web msg=two"}
{"fields":{"level":"info","msg":"one"},"labels":{"service":"db"},"line":"level=info service=db msg=one"}
{"labels":{"source":"pipe"},"level":"warn","line":"pipe: dropped 1 lines over the limit","ts":"2026-11-14T12:00:00Z"}
`
	if got := pipeOnce(t, cfg, in); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestPipeRedactBuiltin(t *testing.T) {
	stages, err := parsePipeConfig([]byte(`[{"redact":{"builtin":true}}]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ in, want string }{
		{"login password=hunter2 ok", "login password=*** ok"},
		{"db_password: s3cret", "db_password: ***"},
		{`{"user":"bob","api_key":"abc123"}`, `{"user":"bob","api_key":"***"}`},
		{`passwd='a b' x`, `passwd='***' x`},
		{"GET /cb?token=abc123&x=1", "GET /cb?token=***&x=1"},
		{"client_secret=xyz", "client_secret=***"},
		{"Authorization: Bearer eyJhbGciOi.xyz", "Authorization: Bearer ***"},
		{"authorization=Basic dXNlcjpwYXNz", "authorization=Basic ***"},
		{"sent bearer abc123def", "sent bearer ***"},
		{"key AKIAIOSFODNN7EXAMPLE used", "key *** used"},
		{"https://bob:pa55@example.com/x", "https://bob:***@example.com/x"},
		{"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc-_x", "jwt ***"},
		{"gh ghp_" + strings.Repeat("a1", 18) + " pushed", "gh *** pushed"},
		{"-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY----- done", "*** done"},
		{"card 4111 1111 1111 1111 paid", "card *** paid"},
		{"card 4111-1111-1111-1111", "card ***"},
		{"order 4111 1111 1111 1112 paid", "order 4111 1111 1111 1112 paid"}, // fails Luhn
		{"user bob logged in from 10.0.0.1 in 1234 ms, order 1234567890123456, the token was refreshed, " +
			"password reset mail sent to bob@example.com, bypass=1, max_tokens=100, PWD=/home/bob, ts 1731150000123456789, " +
			"bearer of bad news, Secrets are fun", ""},
	} {
		want := c.want
		if want == "" {
			want = c.in
		}
		if got, _ := redact(c.in, builtinRedact, "***"); got != want {
			t.Errorf("redact %q\n got %q\nwant %q", c.in, got, want)
		}
	}
	if got, _ := redact("mail bob@example.com", []redactRule{{re: emailRe}}, "***"); got != "mail ***" {
		t.Errorf("emails: %q", got)
	}
	var out bytes.Buffer
	pipeRun(context.Background(), stages, strings.NewReader(`{"line":"x","fields":{"password":"hunter2","token":"","note":"fine"}}`), &out, time.Now)
	if got := strings.TrimSpace(out.String()); got != `{"fields":{"note":"fine","password":"***","token":""},"line":"x"}` {
		t.Errorf("fields: %s", got)
	}
	if !luhn("4111111111111111") || luhn("4111111111111112") || luhn("") {
		t.Error("luhn")
	}
}

func TestPipeSample(t *testing.T) {
	var in strings.Builder
	for i := range 10000 {
		fmt.Fprintf(&in, "line %d\n", i)
	}
	cfg := `[{"sample":{"rate":0.1}}]`
	a := pipeOnce(t, cfg, in.String())
	if n := strings.Count(a, "\n"); n < 800 || n > 1200 {
		t.Errorf("kept %d of 10000 at 10%%", n)
	}
	if b := pipeOnce(t, cfg, in.String()); a != b {
		t.Error("sampling isn't the same twice")
	}
	same := strings.Repeat("the same line\n", 50)
	if got := pipeOnce(t, cfg, same); got != "" && got != same {
		t.Error("the same line got different answers")
	}
	got := pipeOnce(t, `[{"sample":{"rate":0,"match":{"field":{"level":"debug"}}}}]`, "DEBUG a\nINFO b\nDEBUG c\n")
	if got != "INFO b\n" {
		t.Errorf("sample with match: %q", got)
	}
}

func TestPipeLimitSummary(t *testing.T) {
	w, out, clock, done := pipeLive(t, `[{"limit":{"rate":10,"burst":2}}]`)
	fmt.Fprintln(w, `{"lines":["line 0","line 1","line 2","line 3","line 4"]}`) // one message, so all five are in before the clock moves
	two := `{"lines":["line 0","line 1"]}` + "\n"
	waitForT(t, "two lines", func() bool { return out.String() == two })
	clock.Add(int64(30 * time.Second))
	time.Sleep(30 * time.Millisecond)
	if strings.Contains(out.String(), "dropped") {
		t.Fatal("summary before a minute")
	}
	clock.Add(int64(31 * time.Second))
	summary := `{"labels":{"source":"pipe"},"level":"warn","line":"pipe: dropped 3 lines over the limit","ts":"2026-11-14T12:01:01Z"}` + "\n"
	waitForT(t, "the summary", func() bool { return out.String() == two+summary })
	fmt.Fprintln(w, "later") // the bucket filled up again
	w.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != two+summary+"later\n" {
		t.Errorf("got %q", got)
	}
}

func TestPipeMultiline(t *testing.T) {
	w, out, clock, done := pipeLive(t, `[{"multiline":{"start":"^\\d{4}-","wait":"2s"}},{"drop":{"line":"skip"}}]`)
	fmt.Fprint(w, "2026-11-14 boom\n  at foo\n  at bar\n")
	time.Sleep(30 * time.Millisecond)
	if out.String() != "" {
		t.Fatalf("let go too early: %q", out.String())
	}
	fmt.Fprintln(w, "2026-11-14 next")
	first := `{"line":"2026-11-14 boom\n  at foo\n  at bar"}` + "\n"
	waitForT(t, "the joined entry", func() bool { return out.String() == first })
	clock.Add(int64(time.Second))
	fmt.Fprintln(w, "  more")
	time.Sleep(30 * time.Millisecond)         // read at this time, before the clock moves on
	clock.Add(int64(1500 * time.Millisecond)) // 2.5 s after it started, 1.5 s after its last line
	time.Sleep(30 * time.Millisecond)
	if out.String() != first {
		t.Fatalf("let go before 2 s idle: %q", out.String())
	}
	clock.Add(int64(600 * time.Millisecond))
	second := `{"line":"2026-11-14 next\n  more"}` + "\n"
	waitForT(t, "the idle entry", func() bool { return out.String() == first+second })
	fmt.Fprintln(w, "2026-11-14 skip this\n2026-11-14 last")
	w.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != first+second+"2026-11-14 last\n" {
		t.Errorf("at the end: %q", got)
	}

	// each stream is joined on its own
	got := pipeOnce(t, `[{"multiline":{"start":"^\\d{4}"}}]`, `{"line":"2026 a","labels":{"c":"1"}}
{"line":"2026 b","labels":{"c":"2"}}
{"line":"  more a","labels":{"c":"1"}}
`)
	if want := `{"labels":{"c":"1"},"line":"2026 a\n  more a"}` + "\n" + `{"line":"2026 b","labels":{"c":"2"}}` + "\n"; got != want {
		t.Errorf("streams:\n%s", got)
	}
}

func TestPipeConfigErrors(t *testing.T) {
	for _, c := range []struct{ cfg, want string }{
		{`{`, "stages: a JSON list"},
		{`{"logfmt":{}}`, "stages: a JSON list"},
		{`[{"logfmt":{},"json":{}}]`, "stage 1: one kind per stage"},
		{`[{}]`, "stage 1: one kind per stage"},
		{`[{"logfmt":{}},{"regex":"(\\d+)"}]`, "stage 2 (regex): no named group"},
		{`[{"regex":"(?P<x>"}]`, "stage 1 (regex): error parsing"},
		{`[{"bogus":{}}]`, "stage 1 (bogus): unknown stage"},
		{`[{"json":{"feilds":["a"]}}]`, `stage 1 (json): json: unknown field "feilds"`},
		{`[{"level":3}]`, "stage 1 (level)"},
		{`[{"time":{"format":"unix"}}]`, "stage 1 (time): say which field"},
		{`[{"time":{"field":"t","format":"yyyy"}}]`, `stage 1 (time): format "yyyy"`},
		{`[{"labels":["Bad-Name"]}]`, `stage 1 (labels): label "Bad-Name"`},
		{`[{"labels":["level"]}]`, `stage 1 (labels): label "level"`},
		{`[{"drop":{}}]`, "stage 1 (drop): say what to match"},
		{`[{"keep":{"field":{"level":"("}}}]`, "stage 1 (keep): field level"},
		{`[{"sample":{"rate":2}}]`, "stage 1 (sample): rate"},
		{`[{"sample":{}}]`, "stage 1 (sample): rate"},
		{`[{"redact":{}}]`, "stage 1 (redact): nothing to redact"},
		{`[{"redact":{"patterns":["("]}}]`, `stage 1 (redact): pattern "("`},
		{`[{"limit":{"rate":0}}]`, "stage 1 (limit): rate"},
		{`[{"limit":{"rate":5,"bursts":1}}]`, `unknown field "bursts"`},
		{`[{"template":"{{.line"}]`, "stage 1 (template)"},
		{`[{"multiline":{}}]`, "stage 1 (multiline): start"},
		{`[{"multiline":{"start":"^x","wait":"soon"}}]`, "stage 1 (multiline): wait"},
	} {
		_, err := parsePipeConfig([]byte(c.cfg))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.cfg, err, c.want)
		}
	}
	if s, err := parsePipeConfig([]byte("  ")); err != nil || s != nil {
		t.Errorf("empty config: %v %v", s, err)
	}
}
