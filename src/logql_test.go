package unidash

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// want "" means the input is already canonical.
var lqRoundTrips = []struct{ in, want string }{
	// stream selectors
	{`{feed="desk/logs"}`, ""},
	{`{feed="desk/logs", unit=~"nginx.*", level!="debug", agent!~"a|b"}`, ""},
	{"{ feed = \"x\" ,\n unit =~ `ng\\d+` }", "{feed=\"x\", unit=~`ng\\d+`}"},
	{`{a="b",}`, `{a="b"}`},
	{`{a="say \"hi\"\n"}`, ""},
	{`{a="\/x\u00e9"}`, `{a="/xé"}`},
	{`{__name__="x", a_1="y"}`, ""},
	{"{a=\"b\"} # pick the stream\n|= \"x\" # then filter\n", `{a="b"} |= "x"`},
	// line filters
	{`{a="b"} |= "x"`, ""},
	{`{a="b"} != "x"`, ""},
	{`{a="b"} |~ "(?i)err(or)?"`, ""},
	{`{a="b"} !~ "debug|trace"`, ""},
	{"{a=\"b\"} |~ `\\d{3} ms`", ""},
	{`{a="b"} |> "<_> level=error <_>"`, ""},
	{`{a="b"} !> "<_> GET /health <_>"`, ""},
	{`{a="b"} |= "a" or "b" != "c" or "d"`, ""},
	{`{a="b"}|="x"|="y"!="z"|~"w"`, `{a="b"} |= "x" |= "y" != "z" |~ "w"`},
	{`{a="b"} |= ""`, ""},
	// parsers
	{`{a="b"} | json`, ""},
	{`{a="b"} | json a="x.y", b="z[0]"`, ""},
	{`{a="b"} | json first="servers[0]", ua="request.headers[\"User-Agent\"]"`, "{a=\"b\"} | json first=\"servers[0]\", ua=`request.headers[\"User-Agent\"]`"},
	{`{a="b"} | json status, method`, ""},
	{`{a="b"} | json status="status"`, `{a="b"} | json status`},
	{`{a="b"} | logfmt`, ""},
	{`{a="b"} | logfmt --strict`, ""},
	{`{a="b"} | logfmt --keep-empty --strict host, lvl="level"`, `{a="b"} | logfmt --strict --keep-empty host, lvl="level"`},
	{`{a="b"} | regexp "(?P<method>\\w+) (?P<path>[^ ]+)"`, "{a=\"b\"} | regexp `(?P<method>\\w+) (?P<path>[^ ]+)`"},
	{`{a="b"} | pattern "<ip> - <_> <status>"`, ""},
	{`{a="b"} | unpack`, ""},
	{`{a="b"} | decolorize`, ""},
	// label filters
	{`{a="b"} | json | status >= 500`, ""},
	{`{a="b"} | logfmt | duration > 1.5s`, ""},
	{`{a="b"} | logfmt | size > 20KB`, ""},
	{`{a="b"} | json | level = "error"`, `{a="b"} | json | level="error"`},
	{`{a="b"} | json | user =~ "a.*"`, `{a="b"} | json | user=~"a.*"`},
	{`{a="b"} | json | user !~ "a.*" | x != "y"`, `{a="b"} | json | user!~"a.*" | x!="y"`},
	{`{a="b"} | json | status >= 500 and method != "GET"`, `{a="b"} | json | status >= 500 and method!="GET"`},
	{`{a="b"} | json | status >= 500, method = "GET"`, `{a="b"} | json | status >= 500 and method="GET"`},
	{`{a="b"} | json | (status >= 500 or status = 404) and method != "GET"`, `{a="b"} | json | (status >= 500 or status == 404) and method!="GET"`},
	{`{a="b"} | json | status >= 500 or status == 404 and method="GET"`, ""},
	{`{a="b"} | json | a="1" b="2"`, `{a="b"} | json | a="1" and b="2"`},
	{`{a="b"} | logfmt | latency <= 250ms | size < 1.5MiB | d >= 1h30m | t > 2d`, ""},
	{`{a="b"} | logfmt | x > -1 | y < 1e+06 | z != 0.5`, ""},
	{`{a="b"} | json | __error__ = ""`, `{a="b"} | json | __error__=""`},
	{`{a="b"} | json | status >= 500 != "health"`, ""},
	// formatting
	{`{a="b"} | json | line_format "{{.method}} {{.path}}"`, ""},
	{"{a=\"b\"} | json | line_format `{{ .msg | ToUpper }} {{ \"x\" }}`", ""},
	{`{a="b"} | logfmt | label_format new=old, x="{{.y}}"`, ""},
	{`{a="b"} | json | keep a, b="v"`, ""},
	{`{a="b"} | json | drop a, b=~"v.*", c!="x", __error__`, ""},
	// real-world log queries
	{`{agent="nas", unit=~"smb.*"} |= "denied" != "guest" | logfmt | status >= 400 | line_format "{{.user}} {{.path}}"`, ""},
	{`{job="mysql"} |= "error" != "timeout" | json | duration > 10s and throughput_mb < 500`, ""},
	{`{container="query-frontend", namespace="loki-dev"} |= "metrics.go" | logfmt | duration > 10s and throughput_mb < 500`, ""},
	{`{app="foo"} | json | line_format "{{.message}}" | json | level="error" | keep level, msg`, ""},
	// range aggregations
	{`count_over_time({a="b"}[5m])`, ""},
	{`rate({a="b"} |= "error" [1m])`, ""},
	{`bytes_over_time({a="b"}[1h])`, ""},
	{`bytes_rate({a="b"}[30s])`, ""},
	{`absent_over_time({a="b"}[10m])`, ""},
	{`present_over_time({a="b"}[10m])`, ""},
	{`rate({a="b"} | unwrap bytes [1m])`, ""},
	{`first_over_time({a="b"} | logfmt | unwrap v [5m])`, ""},
	{`last_over_time({a="b"} | logfmt | unwrap v [5m]) by (host)`, ""},
	{`sum_over_time({a="b"} | logfmt | unwrap bytes(size) [5m])`, ""},
	{`avg_over_time({feed="desk/system"} | unwrap cpu [10m])`, ""},
	{`min_over_time({a="b"} | json | unwrap duration(latency) [5m]) by (path)`, ""},
	{`max_over_time({a="b"} | json | unwrap duration_seconds(l) | __error__="" [5m]) without (pod, node)`, ""},
	{`stddev_over_time({a="b"} | unwrap x [5m])`, ""},
	{`stdvar_over_time({a="b"} | unwrap x [5m])`, ""},
	{`quantile_over_time(0.95, {feed="server/web"} | json | unwrap duration_ms [5m]) by (path)`, ""},
	{`count_over_time({a="b"}[5m] offset 1h)`, ""},
	{`count_over_time({a="b"}[5m] |= "x" | json)`, `count_over_time({a="b"} |= "x" | json [5m])`},
	{`count_over_time({a="b"}[90s])`, `count_over_time({a="b"}[1m30s])`},
	{`count_over_time({a="b"}[1d] offset 60m)`, `count_over_time({a="b"}[24h] offset 1h)`},
	{`count_over_time({a="b"} | json | keep a [5m])`, ""},
	// vector aggregations
	{`sum(count_over_time({a="b"}[5m]))`, ""},
	{`sum by (unit) (rate({module="logs"} | level="error" [5m]))`, ""},
	{`sum(rate({a="b"}[5m])) by (unit, host)`, `sum by (unit, host) (rate({a="b"}[5m]))`},
	{`avg without (pod) (rate({a="b"}[5m]))`, ""},
	{`min(rate({a="b"}[5m])) + max(rate({a="b"}[5m]))`, ""},
	{`count(rate({a="b"}[5m])) - stddev(rate({a="b"}[5m])) - stdvar(rate({a="b"}[5m]))`, ""},
	{`topk(3, sum by (agent) (count_over_time({module="logs"}[1h])))`, ""},
	{`bottomk by (a) (5, rate({a="b"}[5m]))`, ""},
	{`topk(5, rate({a="b"}[5m])) by (a)`, `topk by (a) (5, rate({a="b"}[5m]))`},
	{`sort(rate({a="b"}[5m]))`, ""},
	{`sort_desc(sum by (a) (rate({a="b"}[5m])))`, ""},
	{`sum by () (rate({a="b"}[5m]))`, ""},
	// binary operations
	{`sum(rate({a="b"}[5m])) * 100`, ""},
	{`sum(rate({a="b", level="error"}[5m])) / sum(rate({a="b"}[5m]))`, ""},
	{`sum by (unit) (rate({module="logs"} | level="error" [5m])) > 0.1`, ""},
	{`count_over_time({a="b"}[5m]) > bool 10`, ""},
	{`rate({a="b"}[5m]) and rate({c="d"}[5m])`, ""},
	{`rate({a="b"}[5m]) unless rate({c="d"}[5m])`, ""},
	{`sum(rate({a="b"}[1m])) or vector(0)`, ""},
	{`1 + 2 * 3`, ""},
	{`(1 + 2) * 3`, ""},
	{`2 ^ 3 ^ 2`, ""},
	{`(2 ^ 3) ^ 2`, ""},
	{`10 - 5 - 2`, ""},
	{`10 - (5 - 2)`, ""},
	{`((1))`, `1`},
	{`-1 + +2 - -3`, `-1 + 2 - -3`},
	{`7 % 3 / 2`, ""},
	{`1e3`, `1000`},
	{`1 == bool 1`, ""},
	{`sum by (x) (rate({a="b"}[5m])) / on (x) group_left (y) sum by (x, y) (rate({c="d"}[5m]))`, ""},
	{`rate({a="b"}[5m]) / ignoring(pod) group_right rate({c="d"}[5m])`, `rate({a="b"}[5m]) / ignoring (pod) group_right rate({c="d"}[5m])`},
	{`label_replace(rate({a="b"}[5m]), "dst", "$1", "src", "(.*)")`, ""},
	{`vector(1)`, ""},
	{"sum by (unit) (\n  rate({module=\"logs\"}  # all units\n    | level=\"error\" [5m])\n)", `sum by (unit) (rate({module="logs"} | level="error" [5m]))`},
}

func lqMust(t *testing.T, q string) lqExpr {
	t.Helper()
	e, err := parseLogQL(q)
	if err != nil {
		t.Fatalf("parse %q: %v", q, err)
	}
	return e
}

func TestLogQLRoundTrip(t *testing.T) {
	for _, c := range lqRoundTrips {
		e, err := parseLogQL(c.in)
		if err != nil {
			t.Errorf("parse %q: %v", c.in, err)
			continue
		}
		want := c.want
		if want == "" {
			want = c.in
		}
		got := e.String()
		if got != want {
			t.Errorf("parse %q:\n got %s\nwant %s", c.in, got, want)
			continue
		}
		e2, err := parseLogQL(got)
		if err != nil {
			t.Errorf("reparse %q: %v", got, err)
		} else if e2.String() != got {
			t.Errorf("not stable: %q -> %q", got, e2.String())
		}
	}
}

// lqTree prints operator nodes as s-expressions so tests can see how the parser grouped them.
func lqTree(n any) string {
	switch n := n.(type) {
	case *lqBinOp:
		return "(" + n.Op + " " + lqTree(n.L) + " " + lqTree(n.R) + ")"
	case *lqFilterOp:
		return "(" + n.Op + " " + lqTree(n.L) + " " + lqTree(n.R) + ")"
	case fmt.Stringer:
		return n.String()
	}
	return "?"
}

func TestLogQLPrecedence(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`1 + 2 * 3`, `(+ 1 (* 2 3))`},
		{`1 * 2 + 3`, `(+ (* 1 2) 3)`},
		{`2 ^ 3 ^ 2`, `(^ 2 (^ 3 2))`},
		{`2 * 3 ^ 2`, `(* 2 (^ 3 2))`},
		{`10 - 5 - 2`, `(- (- 10 5) 2)`},
		{`8 / 4 % 3 * 2`, `(* (% (/ 8 4) 3) 2)`},
		{`(1 + 2) * 3`, `(* (+ 1 2) 3)`},
		{`1 + 2 > bool 2 * 1`, `(> (+ 1 2) (* 2 1))`},
		{`vector(1) or vector(2) and vector(3)`, `(or vector(1) (and vector(2) vector(3)))`},
		{`vector(1) and vector(2) > 1`, `(and vector(1) (> vector(2) 1))`},
		{`vector(1) unless vector(2) or vector(3)`, `(or (unless vector(1) vector(2)) vector(3))`},
		{`vector(1) + 1 > 2 or vector(3)`, `(or (> (+ vector(1) 1) 2) vector(3))`},
	} {
		if got := lqTree(lqMust(t, c.in)); got != c.want {
			t.Errorf("%s: got %s, want %s", c.in, got, c.want)
		}
	}
	for _, c := range []struct{ in, want string }{
		{`{a="b"} | x="1" or y="2" and z="3"`, `(or x="1" (and y="2" z="3"))`},
		{`{a="b"} | x="1", y="2" or z="3"`, `(or (and x="1" y="2") z="3")`},
		{`{a="b"} | (x="1" or y="2") z > 3`, `(and (or x="1" y="2") z > 3)`},
	} {
		if got := lqTree(lqMust(t, c.in).(*lqLogExpr).Pipeline[0]); got != c.want {
			t.Errorf("%s: got %s, want %s", c.in, got, c.want)
		}
	}
}

func TestLogQLAST(t *testing.T) {
	le := lqMust(t, `{unit=~"nginx.*"} | logfmt | d > 1.5s | s > 20KB | m >= 1.5MiB | n == -2 | lvl="x"`).(*lqLogExpr)
	if m := le.Matchers[0]; !m.Matches("nginx-1") || m.Matches("my-nginx") {
		t.Error("selector regexps must be fully anchored")
	}
	for i, w := range []struct {
		kind string
		num  float64
	}{{"duration", 1.5}, {"bytes", 20000}, {"bytes", 1.5 * 1024 * 1024}, {"number", -2}, {"string", 0}} {
		if c := le.Pipeline[i+1].(*lqFilterCmp); c.Kind != w.kind || c.Num != w.num {
			t.Errorf("filter %d: got %s %v, want %s %v", i, c.Kind, c.Num, w.kind, w.num)
		}
	}

	r := lqMust(t, `quantile_over_time(0.95, {a="b"} | json | unwrap duration(lat) | __error__="" [5m] offset 1h) by (path)`).(*lqRangeAgg)
	if r.Param != 0.95 || r.Range != 5*time.Minute || r.Offset != time.Hour || r.Unwrap.Conv != "duration" ||
		r.Unwrap.Label != "lat" || len(r.Unwrap.Filters) != 1 || r.Grouping.Without || r.Grouping.Labels[0] != "path" {
		t.Errorf("range aggregation fields: %+v", r)
	}

	js := lqMust(t, `{a="b"} | json ua="request.headers[\"User-Agent\"]", s="servers[0].name"`).(*lqLogExpr).Pipeline[0].(*lqParserStage)
	if got := fmt.Sprint(js.Params[0].Path, js.Params[1].Path); got != "[request headers User-Agent] [servers 0 name]" {
		t.Errorf("json paths: %s", got)
	}

	pat := lqMust(t, `{a="b"} | pattern "<ip> - <_> <status> <rest>"`).(*lqLogExpr).Pipeline[0].(*lqParserStage).Re
	m := pat.FindStringSubmatch("1.2.3.4 - frank 200 12 ms extra")
	if m == nil || m[pat.SubexpIndex("ip")] != "1.2.3.4" || m[pat.SubexpIndex("status")] != "200" || m[pat.SubexpIndex("rest")] != "12 ms extra" {
		t.Errorf("pattern captures: %q", m)
	}

	lf := lqMust(t, `{a="b"} |~ "err" or "warn" |> "<_> GET <_>"`).(*lqLogExpr).Pipeline
	if f := lf[0].(*lqLineFilter); len(f.Res) != 2 || !f.Res[1].MatchString("a warning") {
		t.Errorf("or-ed line filter: %+v", f)
	}
	if f := lf[1].(*lqLineFilter); !f.Res[0].MatchString("x GET /") || f.Res[0].MatchString("x POST /") {
		t.Error("pattern line filter")
	}

	if v := lqMust(t, `topk(3, rate({a="b"}[5m]))`).(*lqVectorAgg); v.Param != 3 {
		t.Errorf("topk k: %v", v.Param)
	}
}

func TestLogQLErrors(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{feed="x"`, `at 1:10: expected "}" or ",", got end of query`},
		{`{feed="desk/logs" unit="x"}`, `at 1:19: expected "}" or ","`},
		{`{feed="x", unit=~"("}`, `at 1:18: invalid regexp "("`},
		{`{}`, `needs at least one matcher`},
		{`{a=~".*", b!="x"}`, `cannot match an empty value`},
		{`{a=b}`, `expected a string, got "b"`},
		{`{a=="b"}`, `expected "=" or "!=" or "=~" or "!~", got "=="`},
		{`{1="b"}`, `expected a label name`},
		{`foo_over_time({a="b"}[5m])`, `unknown function "foo_over_time"`},
		{`rate({a="b"})`, `rate needs a range like [5m]`},
		{`count_over_time({a="b"} |= "x")`, `count_over_time needs a range`},
		{`avg_over_time({a="b"}[5m])`, `avg_over_time needs | unwrap <label>`},
		{`quantile_over_time(0.9, {a="b"} | json [5m])`, `needs | unwrap`},
		{`count_over_time({a="b"} | unwrap x [5m])`, `count_over_time does not take unwrap`},
		{`{a="b"} | unwrap x`, `unwrap is only allowed inside a range aggregation`},
		{`sum_over_time({a="b"} | unwrap x | json [5m])`, `only label filters can follow unwrap`},
		{`sum_over_time({a="b"} | unwrap x |= "y" [5m])`, `only label filters can follow unwrap`},
		{`sum_over_time({a="b"} | unwrap kb(x) [5m])`, `unknown unwrap conversion kb()`},
		{`rate({a="b"}[5m]) by (x)`, `by/without after rate is only allowed with unwrap`},
		{`count_over_time({a="b"}[0s])`, `range must be longer than 0`},
		{`count_over_time({a="b"}[5])`, `expected a duration like 5m, got "5"`},
		{`count_over_time({a="b"}[5x])`, `invalid number or unit "5x"`},
		{`{a="b"}[5m]`, `only goes inside a range aggregation`},
		{`{a="b"} + 1`, `binary operations need metric expressions`},
		{`1 + {a="b"}`, `binary operations need metric expressions`},
		{`sum({a="b"})`, `sum needs a metric expression, not a log query`},
		{`sum(1)`, `sum needs a metric expression, not a number`},
		{`sum(rate({a="b"}[5m])`, `expected ")", got end of query`},
		{`sum by (a) (rate({a="b"}[5m])) by (b)`, `already has by/without`},
		{`topk(rate({a="b"}[5m]))`, `expected a number, got "rate"`},
		{`topk(1.5, rate({a="b"}[5m]))`, `topk needs a positive whole number`},
		{`1 > 2`, `comparing two numbers needs bool`},
		{`1 and 2`, `and needs metric expressions on both sides`},
		{`rate({a="b"}[5m]) + bool 1`, `bool is only allowed with comparison operators`},
		{`rate({a="b"}[5m]) and on (x) group_left rate({c="d"}[5m])`, `group_left is not allowed with and`},
		{`{a="b"} | regexp "(\\d+)"`, `regexp needs at least one named capture`},
		{`{a="b"} | regexp "(?P<1x>a)"`, `not a valid label name`},
		{`{a="b"} | pattern "<a><b>"`, `two captures in a row`},
		{`{a="b"} | pattern "<_> foo"`, `pattern needs at least one named capture`},
		{`{a="b"} |~ "a("`, `invalid regexp`},
		{`{a="b"} | line_format "{{.a"`, `invalid template`},
		{`{a="b"} | label_format x="{{end}}"`, `invalid template`},
		{`{a="b"} | label_format a=b, a=c`, `label_format sets "a" more than once`},
		{`{a="b"} | json x="a..b"`, `invalid json expression`},
		{`{a="b"} | x > "5"`, `> needs a number, duration or bytes value, not a string`},
		{`{a="b"} | x =~ 5`, `=~ needs a string`},
		{`{a="b"} | x >`, `expected a string, number, duration or bytes value, got end of query`},
		{`{a="b"} | foo`, `unknown stage "foo"`},
		{`{a="b"} |= "x`, `unterminated string`},
		{"{a=`b}", `unterminated raw string`},
		{`{a="b\q"}`, `invalid escape`},
		{`{a="b"} | logfmt --fast`, `unknown logfmt flag --fast`},
		{`{a="b"} @`, `unexpected character '@'`},
		{`{a="b"} |= "x" foo`, `expected end of query, got "foo"`},
		{"{a=\"b\"}\n| json\n| x >", `at 3:6:`},
		{``, `expected a stream selector`},
		{`label_replace(rate({a="b"}[5m]), "1bad", "", "src", ".*")`, `invalid label name "1bad"`},
		{strings.Repeat("(", 300) + "1" + strings.Repeat(")", 300), `nested too deeply`},
	} {
		_, err := parseLogQL(c.in)
		if err == nil {
			t.Errorf("%q: expected an error containing %q", c.in, c.want)
		} else if !strings.HasPrefix(err.Error(), "parse error at ") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q:\n got %v\nwant %q", c.in, err, c.want)
		}
	}
}
