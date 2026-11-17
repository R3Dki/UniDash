package unidash

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// want "" means the input is already canonical.
var tqRoundTrips = []struct{ in, want string }{
	{`{}`, ""},
	{`{ }`, `{}`},
	{`{ name = "GET /" }`, ""},
	{`{name="GET /"}`, `{ name = "GET /" }`},
	{`{ span.http.status_code >= 500 }`, ""},
	{`{ resource.service.name = "api" && status = error }`, ""},
	{`{ .http.method = "GET" || kind = server }`, ""},
	{`{ (.a = 1 || .b = 2) && duration > 1.5s }`, ""},
	{`{ !(.a = 1 || .b = 2) }`, ""},
	{`{ !span.cached = true }`, ""},
	{`{ span.x != nil && resource.y = nil }`, ""},
	{`{ name =~ "GET .*" && statusMessage !~ "timeout|refused" }`, ""},
	{"{ name =~ `\\d+` }", ""},
	{`{ duration > 500ms && traceDuration < 1m30s }`, ""},
	{`{ rootName = "x" && rootServiceName = "y" && trace:id = "abc" && span:id = "def" }`, ""},
	{`{ span:name = "x" && span:duration > 1s && trace:rootService = "y" && trace:duration > 2s }`, `{ name = "x" && duration > 1s && rootServiceName = "y" && traceDuration > 2s }`},
	{`{ span.x > -1.5 && span.y = true && kind != unspecified && status = unset }`, ""},
	{`{ span."with space" = 1 && resource."a=b" = "c" }`, ""},
	{`{ span.http.request.header.x-id = "1" }`, ""},
	{`{ true }`, ""},
	{`{ .a = 1 } && { .b = 2 }`, ""},
	{`{ .a = 1 } || { .b = 2 } && { .c = 3 }`, `{ .a = 1 } || ({ .b = 2 } && { .c = 3 })`},
	{`{ .a = 1 } > { .b = 2 } >> { .c = 3 }`, `({ .a = 1 } > { .b = 2 }) >> { .c = 3 }`},
	{`{ .a = 1 } < { .b = 2 }`, ""},
	{`{ .a = 1 } << { .b = 2 }`, ""},
	{`{ .a = 1 } ~ { .b = 2 }`, ""},
	{`({ .a = 1 } && { .b = 2 }) > { .c = 3 }`, ""},
	{`{ .a = 1 } | count() > 2`, ""},
	{`{ .a = 1 } | avg(duration) > 1s | max(span.bytes) <= 100`, ""},
	{`{ .a = 1 } | select(span.x, resource.y, name)`, ""},
	{`{ .a = 1 } | by(resource.service.name) | count() > 1`, ""},
	{`{ .a = 1 } | { .b = 2 } | coalesce()`, ""},
	{`({ .a = 1 } | count() > 1) && { .b = 2 }`, ""},
	{`{} | rate()`, ""},
	{`{ status = error } | rate() by (resource.service.name)`, ""},
	{`{} | count_over_time() by (name, span.http.method)`, ""},
	{`{} | quantile_over_time(duration, 0.5, 0.99) by (resource.service.name)`, ""},
	{`{} | histogram_over_time(duration)`, ""},
	{`{} | avg_over_time(span.bytes) | `, "error"},
	// arithmetic, fields on both sides, events, links, scopes, negated structure, compare, topk, hints
	{`{ span.a + span.b > 10 }`, ""},
	{`{ duration / 2 > 30ms }`, ""},
	{`{ span.a * (span.b + 1) >= 2 ^ 3 ^ 2 }`, ""},
	{`{ (span.a - span.b) % 3 = 1 && name = "x" }`, ""},
	{`{ span.a = span.b && 500 <= span.c }`, ""},
	{`{ -span.a < 0 }`, `{ 0 - span.a < 0 }`},
	{`{ (2 ^ 3) ^ 2 = 64 }`, ""},
	{`{ event:name = "exception" && event.exception.type = "Timeout" && event:timeSinceStart > 1ms }`, ""},
	{`{ link:traceID = "x" && link:spanID = "y" && link.kind = "follows" }`, ""},
	{`{ instrumentation:name = "io.x" && instrumentation:version = "1" && instrumentation.mode = "fast" }`, ""},
	{`{ .a = 1 } !> { .b = 2 }`, ""},
	{`{ .a = 1 } !>> { .b = 2 } !< { .c = 3 }`, `({ .a = 1 } !>> { .b = 2 }) !< { .c = 3 }`},
	{`{ .a = 1 } !<< { .b = 2 }`, ""},
	{`{ .a = 1 } !~ { .b = 2 }`, ""},
	{`{ .a = 1 } &> { .b = 2 } &>> { .c = 3 }`, `({ .a = 1 } &> { .b = 2 }) &>> { .c = 3 }`},
	{`{ .a = 1 } &< { .b = 2 } || { .a = 1 } &<< { .b = 2 } || { .a = 1 } &~ { .b = 2 }`, `(({ .a = 1 } &< { .b = 2 }) || ({ .a = 1 } &<< { .b = 2 })) || ({ .a = 1 } &~ { .b = 2 })`},
	{`{ span:parentID = nil || span:parentID = "x" && span:childCount > 1 }`, ""},
	{`{} | avg(span:childCount) > 1 | rate() by (span:parentID)`, ""},
	{`{} | compare({ status = error })`, `{} | compare({ status = error }, 10)`},
	{`{} | compare({ status = error }, 5, 1000, 2000)`, ""},
	{`{} | rate() by (resource.service.name) | topk(5)`, ""},
	{`{} | rate() | bottomk(2)`, ""},
	{`{} | rate() with (sample=true)`, ""},
	{`{ .a = 1 } with(sample=0.1, most_recent=true)`, `{ .a = 1 } with (most_recent=true, sample=0.1)`},
}

func TestTraceQLRoundTrip(t *testing.T) {
	for _, c := range tqRoundTrips {
		q, err := parseTraceQL(c.in)
		if c.want == "error" {
			if err == nil {
				t.Errorf("%s: should fail", c.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		want := c.want
		if want == "" {
			want = c.in
		}
		if got := q.String(); got != want {
			t.Errorf("%s:\n got %s\nwant %s", c.in, got, want)
			continue
		}
		if again, err := parseTraceQL(q.String()); err != nil || again.String() != want {
			t.Errorf("%s: printed form doesn't parse back the same: %v", c.in, err)
		}
	}
}

func TestTraceQLErrors(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{``, `parse error at 1:1: expected a spanset like { name = "GET /" }, or "(", got end of query`},
		{`{ name = "x" `, `parse error at 1:14: expected "&&", "||" or "}", got end of query`},
		{`{ foo = 1 }`, `parse error at 1:3: unknown field "foo": attributes need a scope, like span.foo, resource.foo or .foo`},
		{`{ trace:nope = 1 }`, `parse error at 1:3: unknown field "trace:nope"`},
		{`{ status = "error" }`, `parse error at 1:12: status compares with ok, error or unset`},
		{`{ status > error }`, `parse error at 1:12: status only goes with = and !=`},
		{`{ kind = client2 }`, `parse error at 1:10: expected a value: a string, number, duration, true, false, nil, a status or a kind, got "client2"`},
		{`{ kind = error }`, `parse error at 1:10: kind compares with server, client, producer, consumer, internal or unspecified`},
		{`{ duration > 5 }`, `parse error at 1:14: duration compares with a duration, like 100ms or 1.5s`},
		{`{ name = 5 }`, `parse error at 1:10: name compares with a string`},
		{`{ name =~ "(" }`, `parse error at 1:11: invalid regexp "(": error parsing regexp: missing closing )`},
		{`{ span.x =~ 5 }`, `parse error at 1:13: =~ needs a string (a regular expression)`},
		{`{ duration =~ "1" }`, `parse error at 1:3: duration compares with duration values, not a regular expression`},
		{`{ span.x > nil }`, `parse error at 1:12: nil only goes with = and !=`},
		{`{ name = nil }`, `parse error at 1:10: name is never nil`},
		{`{ span.x = error }`, `parse error at 1:12: span.x compares with a string, a number, true, false or nil`},
		{`{ span.x = 1s }`, `parse error at 1:12: span.x compares with a string, a number, true, false or nil`},
		{`{ span. = 1 }`, `parse error at 1:8: an attribute needs a name after the dot, like span.http.method`},
		{`{ name = "x }`, `parse error at 1:10: unterminated string`},
		{`{} | count() > 1s`, `parse error at 1:16: count() compares with a number`},
		{`{} | avg(duration) > 1`, `parse error at 1:22: avg() compares with a duration`},
		{`{} | avg(name) > 1`, `parse error at 1:10: name isn't a number: use duration, traceDuration, span:childCount or an attribute`},
		{`{} | rate() | count() > 1`, `parse error at 1:13: rate() ends the query`},
		{`({} | rate())`, `parse error at 1:7: rate() goes at the end of the query, outside parentheses`},
		{`{} | quantile_over_time(duration)`, `parse error at 1:33: expected "," and a quantile, like quantile_over_time(duration, 0.99), got ")"`},
		{`{} | quantile_over_time(duration, 2)`, `parse error at 1:35: a quantile is between 0 and 1, like 0.99`},
		{`{} | nope()`, `parse error at 1:6: expected a pipeline stage: { … }, count(), avg(…), min(…), max(…), sum(…), select(…), by(…), coalesce() or a metrics function like rate(), got "nope"`},
		{`{} {}`, `parse error at 1:4: expected end of query, got "{"`},
		{`{ name = "x" } | by()`, `parse error at 1:21: expected a field, got ")"`},
		{`{ span.x = 1 } $`, `parse error at 1:16: unexpected character '$'`},
		{strings.Repeat("(", 300) + "{}" + strings.Repeat(")", 300), "query is nested too deeply"},
		{`{ span:childCount = "x" }`, `parse error at 1:21: span:childCount compares with a number`},
		{`{ span:id = nil }`, `parse error at 1:13: span:id is never nil`},
		{`{ name + 1 > 2 }`, `parse error at 1:8: name isn't a number: arithmetic takes numbers, durations and attributes`},
		{`{ span.a + 1 =~ "x" }`, `parse error at 1:17: =~ needs a field on the left and a string on the right`},
		{`{ span.a + 1 = nil }`, `parse error at 1:16: nil compares with a field, like span.x = nil`},
		{`{} | rate() with (sample=2)`, `parse error at 1:26: sample is true, false or a share between 0 and 1, like 0.1`},
		{`{} | compare({}, 0)`, `parse error at 1:18: compare keeps at least 1 value per attribute`},
		{`{} | compare({}) by (name)`, `parse error at 1:18: compare() splits by every attribute already`},
		{`{} | rate() | topk(0)`, `parse error at 1:20: topk needs a positive whole number, like topk(5)`},
	} {
		_, err := parseTraceQL(c.in)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s:\n got %v\nwant %s", c.in, err, c.want)
		}
	}
}

func TestAsTraceQL(t *testing.T) {
	for _, c := range []struct {
		q       string
		tq      bool
		errLike string
	}{
		{`sum by (unit) (rate({module="logs"}[5m]))`, false, ""},
		{`{ kind = server } | rate() by (resource.service.name)`, true, ""},
		{`{feed="x" | json`, false, `expected "}" or ",", got "|"`}, // LogQL got further
		{`{ kind = server } | rate() by (nope)`, false, `unknown field "nope"`},
	} {
		_, lqErr := parseLogQL(c.q)
		tq, err := asTraceQL(c.q, lqErr)
		if (tq != nil) != c.tq || c.errLike == "" && err != nil || c.errLike != "" && (err == nil || !strings.Contains(err.Error(), c.errLike)) {
			t.Errorf("%s: %v %v", c.q, tq, err)
		}
	}
}

// testTrace is a small trace: a frontend's server span calling the api (client span, then the api's server span),
// which has two children, a db call that failed and a cache lookup.
//
//	root  frontend server  "GET /"         0..100ms
//	call  frontend client  "GET /api"      10..90ms
//	api   api      server  "GET /api"      12..88ms  http.status_code 500
//	db    api      client  "SELECT"        20..70ms  error, db.system postgres
//	cache api      internal "cache"        15..18ms  cache.hit true
func testTrace(start int64) []*traceSpan {
	id := fmt.Sprintf("%032x", start)
	ms := int64(time.Millisecond)
	mk := func(span, parent, svc, kind, name string, from, to int64, attrs map[string]any) *traceSpan {
		return &traceSpan{TraceID: id, SpanID: span, ParentID: parent, Start: start + from*ms, Dur: (to - from) * ms, Name: name,
			Kind: kind, Attrs: attrs, Resource: map[string]any{"service.name": svc, "deployment.environment": "prod"}}
	}
	db := mk("000000000000000d", "000000000000000a", "api", "client", "SELECT", 20, 70, map[string]any{"db.system": "postgres"})
	db.Status, db.StatusMsg = "error", "connection refused"
	return []*traceSpan{
		mk("0000000000000001", "", "frontend", "server", "GET /", 0, 100, map[string]any{"http.method": "GET"}),
		mk("000000000000000c", "0000000000000001", "frontend", "client", "GET /api", 10, 90, nil),
		mk("000000000000000a", "000000000000000c", "api", "server", "GET /api", 12, 88, map[string]any{"http.status_code": 500.0, "http.method": "GET"}),
		db,
		mk("000000000000000e", "000000000000000a", "api", "internal", "cache", 15, 18, map[string]any{"cache.hit": true}),
	}
}

func TestTraceQLEval(t *testing.T) {
	spans := testTrace(1_800_000_000_000_000_000)
	a, db, cache := spans[2], spans[3], spans[4]
	a.Attrs["req.bytes"], a.Attrs["resp.bytes"], a.Attrs["tags"] = 300.0, 1200.0, []any{"x", "y"}
	db.Events = []spanEvent{{T: db.Start + 5e6, Name: "exception", Attrs: map[string]any{"exception.type": "Timeout"}},
		{T: db.Start + 10e6, Name: "retry", Attrs: map[string]any{"attempt": 2.0}}}
	db.Links = []spanLink{{TraceID: strings.Repeat("f", 32), SpanID: strings.Repeat("1", 16), Attrs: map[string]any{"kind": "follows"}}}
	cache.Scope, cache.ScopeVer, cache.ScopeAttrs = "cachelib", "2", map[string]any{"mode": "fast"}
	tr := newTQTrace(spans)
	names := func(q string) string {
		tq, err := parseTraceQL(q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		var out []string
		for _, ss := range tr.eval(tq.Set) {
			var ns []string
			for _, sp := range ss.spans {
				ns = append(ns, sp.SpanID[15:])
			}
			for _, kv := range ss.by {
				ns = append(ns, fmt.Sprint(kv.key, "=", kv.val))
			}
			out = append(out, strings.Join(ns, ","))
		}
		return strings.Join(out, " | ")
	}
	for _, c := range []struct{ q, want string }{
		{`{}`, "1,c,a,d,e"},
		{`{ resource.service.name = "api" }`, "a,d,e"},
		{`{ .service.name = "api" }`, "a,d,e"}, // the resource's, as the span has none
		{`{ .http.method = "GET" }`, "1,a"},
		{`{ span.http.status_code >= 500 }`, "a"},
		{`{ span.http.status_code = "500" }`, ""}, // a number isn't a string
		{`{ span.http.status_code != 200 }`, "a"}, // missing matches nothing, != included
		{`{ span.http.status_code = nil }`, "1,c,d,e"},
		{`{ span.cache.hit = true }`, "e"},
		{`{ status = error }`, "d"},
		{`{ status = unset }`, "1,c,a,e"},
		{`{ statusMessage =~ "conn.*" }`, "d"},
		{`{ statusMessage =~ "conn" }`, ""}, // fully anchored
		{`{ kind = client }`, "c,d"},
		{`{ duration > 70ms }`, "1,c,a"},
		{`{ duration >= 50ms && duration < 80ms }`, "a,d"},
		{`{ name = "GET /api" && !(kind = client) }`, "a"},
		{`{ rootName = "GET /" && kind = internal }`, "e"},
		{`{ rootServiceName = "api" }`, ""},
		{`{ traceDuration = 100ms }`, "1,c,a,d,e"},
		{`{ trace:id = "` + tr.spans[0].TraceID + `" && span:id = "000000000000000d" }`, "d"},
		{`{ resource.deployment.environment = "prod" && name = "cache" }`, "e"},
		{`{ false }`, ""},
		{`{ status = error } && { kind = server }`, "1,a,d"},
		{`{ status = error } && { name = "nope" }`, ""},
		{`{ name = "nope" } || { kind = internal }`, "e"},
		{`{ kind = server } > { kind = client }`, "c,d"},
		{`{ name = "GET /" } > { resource.service.name = "api" }`, ""},
		{`{ name = "GET /" } >> { resource.service.name = "api" }`, "a,d,e"},
		{`{ status = error } < {}`, "a"},
		{`{ status = error } << {}`, "1,c,a"},
		{`{ status = error } ~ {}`, "e"},
		{`{} ~ { kind = internal }`, "e"},
		{`{ kind = internal } ~ { kind = internal }`, ""},
		{`({ kind = server } > { kind = client }) > { status = error }`, ""},
		{`({ kind = server } >> { kind = client }) && { status = error }`, "c,d"},
		{`{} | count() > 4`, "1,c,a,d,e"},
		{`{} | count() > 5`, ""},
		{`{ kind = server } | avg(duration) > 80ms`, "1,a"},
		{`{ kind = server } | avg(duration) > 90ms`, ""},
		{`{} | max(span.http.status_code) = 500`, "1,c,a,d,e"},
		{`{} | by(resource.service.name)`, "1,c,resource.service.name=frontend | a,d,e,resource.service.name=api"},
		{`{} | by(resource.service.name) | count() > 2`, "a,d,e,resource.service.name=api"},
		{`{} | by(kind) | coalesce()`, "1,c,a,d,e"},
		{`{} | { kind = client } | select(span.db.system)`, "c,d"},
		{`{ span.resp.bytes / span.req.bytes > 3 }`, "a"},
		{`{ span.resp.bytes / span.req.bytes > 4 }`, ""},
		{`{ span.resp.bytes - span.req.bytes = 900 && span.req.bytes % 7 = 6 }`, "a"},
		{`{ span.req.bytes < span.resp.bytes }`, "a"},
		{`{ span.req.bytes / 0 > 1 }`, ""},
		{`{ duration / 2 > 40ms }`, "1"},
		{`{ (duration - 10ms) * 2 > 120ms }`, "1,c,a"},
		{`{ 2 ^ 3 ^ 2 = 512 && name = "cache" }`, "e"},
		{`{ span.tags = "x" }`, "a"},
		{`{ span.tags = "z" }`, ""},
		{`{ span.tags != "z" }`, "a"},
		{`{ span.tags != "x" }`, ""},
		{`{ span.tags =~ "y|z" }`, "a"},
		{`{ span.tags !~ "x" }`, ""},
		{`{ event:name = "exception" }`, "d"},
		{`{ event:name = "exception" && event.exception.type = "Timeout" }`, "d"},
		{`{ event:name = "retry" && event.exception.type = "Timeout" }`, ""}, // the same event
		{`{ event.attempt > 1 && event:timeSinceStart > 7ms }`, "d"},
		{`{ event:name = "exception" || name = "cache" }`, "d,e"},
		{`{ link:traceID = "` + strings.Repeat("f", 32) + `" && link.kind = "follows" && link:spanID = "1111111111111111" }`, "d"},
		{`{ instrumentation:name = "cachelib" && instrumentation:version = "2" && instrumentation.mode = "fast" }`, "e"},
		{`{ kind = server } !> {}`, "1,a"},
		{`{ name = "GET /" } !>> {}`, "1"},
		{`{ status = error } !< {}`, "1,c,d,e"},
		{`{ status = error } !<< {}`, "d,e"},
		{`{ status = error } !~ {}`, "1,c,a,d"},
		{`{ name = "nope" } !> { kind = client }`, "c,d"},
		{`{ kind = server } &> { kind = client }`, "1,c,a,d"},
		{`{ status = error } &< {}`, "a,d"},
		{`{ name = "GET /" } &>> { name = "cache" }`, "1,e"},
		{`{ status = error } &<< {}`, "1,c,a,d"},
		{`{ status = error } &~ {}`, "d,e"},
		{`{ name = "nope" } &> {}`, ""},
		{`{ span:parentID = nil }`, "1"},
		{`{ span:parentID = "000000000000000a" }`, "d,e"},
		{`{ span:childCount = 2 }`, "a"},
		{`{ span:childCount > 0 }`, "1,c,a"},
		{`{} | max(span:childCount) = 2`, "1,c,a,d,e"},
	} {
		if got := names(c.q); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.q, got, c.want)
		}
	}
}

func TestTraceQLStreams(t *testing.T) {
	pick := func(q string, labels map[string]string) bool {
		tq, err := parseTraceQL(q)
		if err != nil {
			t.Fatal(err)
		}
		labelOf := func(_ map[string]string, attr string) string {
			return map[string]string{"service.name": "service_name"}[attr]
		}
		return streamMatch(tq.Set, labelOf)(labels)
	}
	api := map[string]string{"__kind": "span", "service_name": "api"}
	bare := map[string]string{"__kind": "span"}
	logs := map[string]string{"feed": "x", "service_name": "api"}
	for _, c := range []struct {
		q      string
		labels map[string]string
		want   bool
	}{
		{`{}`, api, true},
		{`{}`, logs, false},
		{`{ resource.service.name = "api" }`, api, true},
		{`{ resource.service.name = "web" }`, api, false},
		{`{ resource.service.name = "web" }`, bare, true}, // no label: its spans may still be the web's
		{`{ resource.service.name =~ "a.*" && name = "x" }`, api, true},
		{`{ resource.service.name = "web" || name = "x" }`, api, true},
		{`{ .service.name = "web" }`, api, true}, // could be a span attribute
		{`{ resource.service.name = "web" } || { resource.service.name = "api" }`, api, true},
		{`{ resource.service.name = "web" } && { resource.service.name = "db" }`, api, false},
	} {
		if got := pick(c.q, c.labels); got != c.want {
			t.Errorf("%s on %v: %v", c.q, c.labels, got)
		}
	}
	tq, _ := parseTraceQL(`{ status = error } > { rootName = "x" }`)
	if may := loose(tq.Set); !may(&traceSpan{}) {
		t.Error("a leaf about whole traces takes every span")
	}
	tq, _ = parseTraceQL(`{ status = error } || { kind = client }`)
	if may := loose(tq.Set); may(&traceSpan{Kind: "server"}) || !may(&traceSpan{Kind: "client"}) {
		t.Error("loose")
	}
	if tq, _ := parseTraceQL(`{ status = error } | rate()`); !tq.spanLevel() {
		t.Error("one filter is span level")
	}
	for _, q := range []string{`{ rootName = "x" } | rate()`, `{} | rate() by (rootServiceName)`, `{} && {} | rate()`} {
		if tq, _ := parseTraceQL(q); tq.spanLevel() {
			t.Errorf("%s isn't span level", q)
		}
	}
	tq, _ = parseTraceQL(`{ span.a = 1 && name = "x" } | select(resource.b) | rate() by (span.a)`)
	if got := tq.fields(); !slices.Equal(got, []tqField{{"span", "a"}, {"", "name"}, {"resource", "b"}}) {
		t.Errorf("fields: %v", got)
	}
}
