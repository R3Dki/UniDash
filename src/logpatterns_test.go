package unidash

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestLogPatternsMask(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"42", "<_>"},
		{"-3.5", "<_>"},
		{"1,234", "<_>"},
		{"42.", "<_>."},
		{"10.0.0.1", "<_>"},
		{"10.0.0.1:8080", "<_>"},
		{"[::1]:8080", "[<_>]:<_>"},
		{"fe80::1ff:fe23:4567:890a", "<_>"},
		{"2001:db8::1", "<_>"},
		{"2026-11-14T10:00:00.123Z", "<_>"},
		{"2026-11-14T10:00:00+02:00", "<_>"},
		{"10:00:00,123", "<_>"},
		{"12ms", "<_>"},
		{"1.5s", "<_>"},
		{"1h2m3s", "<_>"},
		{"250µs", "<_>"},
		{"20KB", "<_>"},
		{"1.2MiB", "<_>"},
		{"50%", "<_>"},
		{"0x1f", "<_>"},
		{"deadbeef12", "<_>"},
		{"7f3a9c2e", "<_>"},
		{"550e8400-e29b-41d4-a716-446655440000", "<_>"},
		{"aa:bb:cc:dd:ee:01", "<_>"},
		{"id=42,", "id=<_>,"},
		{"/api/users/42/orders", "/api/users/<_>/orders"},
		{"pid:1234", "pid:<_>"},
		{"caller=server.go:88", "caller=server.go:<_>"},
		{"(uid=1000)", "(uid=<_>)"},
		{"[14/Nov/2026:10:00:01", "[<_>/Nov/<_>"},
		{"+0000]", "<_>]"},
		{"sshd[1234]:", "sshd[<_>]:"},
		{`"took":"12ms"}`, `"took":"<_>"}`},
		// not variables
		{"error", "error"},
		{"done.", "done."},
		{"deadbeef", "deadbeef"},
		{"facade", "facade"},
		{"ssh2", "ssh2"},
		{"sha256", "sha256"},
		{"x86_64", "x86_64"},
		{"-", "-"},
		{"--verbose", "--verbose"},
		{"utf-8", "utf-8"},
		{"2xx", "2xx"},
		{"v1.2.3", "v1.2.3"},
		{"Error:", "Error:"},
		{"std::io", "std::io"},
		{"<_>", "<_>"},
	} {
		if got := strings.ReplaceAll(string(patMask(nil, tc.in)), patParam, "<_>"); got != tc.want {
			t.Errorf("patMask(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLogPatterns(t *testing.T) {
	type want struct {
		pattern string
		count   int
	}
	long := "upload failed " + strings.Repeat("x", 3000) + " end"
	for _, tc := range []struct {
		name  string
		lines []string
		max   int
		want  []want
	}{
		{"brief", []string{
			"user 42 logged in from 10.0.0.1",
			"user 7 logged in from 10.0.0.9",
		}, 0, []want{{"user <_> logged in from <_>", 2}}},
		{"collapse", []string{
			"took 1 2 3 done",
			"took 4 5 done",
			"took 6 done",
		}, 0, []want{{"took <_> done", 3}}},
		{"nginx", []string{
			`10.0.0.1 - - [14/Nov/2026:10:00:01 +0000] "GET /api/users/42 HTTP/1.1" 200 512 "-" "curl/8.5.0"`,
			`192.168.1.20 - - [14/Nov/2026:10:00:02 +0000] "GET /api/users/7 HTTP/1.1" 200 1024 "-" "curl/8.5.0"`,
			`10.0.0.3 - - [14/Nov/2026:10:00:03 +0000] "POST /api/login HTTP/1.1" 401 12 "-" "curl/8.5.0"`,
			`10.0.0.4 - - [14/Nov/2026:10:00:04 +0000] "GET /health HTTP/1.1" 200 2 "-" "curl/8.5.0"`,
		}, 0, []want{{`<_> - - [<_>/Nov/<_>] "<_> /<_> HTTP/<_>" <_> "-" "curl/<_>"`, 4}}},
		{"journal", []string{
			"Accepted publickey for tony from 10.0.0.5 port 51234 ssh2: ED25519 SHA256:q3Zb9xYlT0",
			"Started Session 42 of User tony.",
			"Accepted publickey for root from 10.0.0.6 port 40022 ssh2: ED25519 SHA256:Rr8bNw1kPz",
			"Started Session 43 of User root.",
			"Failed password for invalid user admin from 203.0.113.9 port 40022 ssh2",
			"Started Session 44 of User git.",
		}, 0, []want{
			{"Started Session <_> of User <_>.", 3},
			{"Accepted publickey for <_> from <_> port <_> ssh2: ED25519 SHA256:<_>", 2},
			{"Failed password for invalid user admin from <_> port <_> ssh2", 1},
		}},
		{"logfmt", []string{
			`level=info ts=2026-11-14T10:00:00.123Z caller=server.go:88 msg="request served" method=GET path=/api/users status=200 took=1.2ms`,
			`level=info ts=2026-11-14T10:00:01.456Z caller=server.go:88 msg="request served" method=POST path=/api/login status=401 took=12ms`,
			`level=info ts=2026-11-14T10:00:02.789Z caller=server.go:88 msg="request served" method=GET path=/health status=200 took=80µs`,
			`level=warn ts=2026-11-14T10:00:03.000Z caller=pool.go:12 msg="pool exhausted" size=10`,
		}, 0, []want{
			{`level=info ts=<_> caller=server.go:<_> msg="request served" method=<_> path=/<_> status=<_> took=<_>`, 3},
			{`level=warn ts=<_> caller=pool.go:<_> msg="pool exhausted" size=<_>`, 1},
		}},
		{"json", []string{
			`{"level":"info","msg":"request served","status":200,"took":"12ms"}`,
			`{"level":"info","msg":"request served","status":404,"took":"3ms"}`,
			`{"level":"error","msg":"db down","err":"dial tcp 10.0.0.2:5432: connect: connection refused"}`,
		}, 0, []want{
			{`{"level":"info","msg":"request served","status":<_>,"took":"<_>"}`, 2},
			{`{"level":"error","msg":"db down","err":"dial tcp <_>: connect: connection refused"}`, 1},
		}},
		{"whitespace", []string{
			"Nov  4 10:00:00 desk cron[12]: job done",
			"Nov 14 10:00:00 desk cron[13]: job done",
			"\tat com.example.Foo.bar(Foo.java:12)",
			"\tat com.example.Foo.bar(Foo.java:30)",
			"pid 7    exited",
			"pid 1234 exited",
			"INFO  [main] started in 12ms",
			"ERROR [main] started in 40ms",
		}, 0, []want{
			{"Nov<_> desk cron[<_>]: job done", 2},
			{"\tat com.example.Foo.bar(Foo.java:<_>)", 2},
			{"pid <_>exited", 2},
			{"INFO  [main] started in <_>", 1}, // Drain keeps lines that start differently apart
			{"ERROR [main] started in <_>", 1},
		}},
		{"long lines are cut", []string{long, long + "!", "short line here"}, 0, []want{
			{"upload failed <_>", 2},
			{"short line here", 1},
		}},
		{"max", []string{"a 1", "b 2", "b 3", "c 4", "c 5", "c 6"}, 2, []want{{"c <_>", 3}, {"b <_>", 2}}},
		{"empty", []string{"", "   ", "\t"}, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pats := logPatterns(tc.lines, tc.max)
			var got []want
			for _, p := range pats {
				got = append(got, want{p.Pattern, p.Count})
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got\n%+v\nwant\n%+v", got, tc.want)
			}
			checkPatterns(t, tc.lines, pats)
		})
	}
}

func TestLogPatternsLines(t *testing.T) {
	lines := []string{"a 1", "b went x", "a 2", "", "a 3", "b went y"}
	pats := logPatterns(lines, 0)
	if len(pats) != 2 || !slices.Equal(pats[0].Lines, []int{0, 2, 4}) || pats[0].Sample != "a 1" ||
		!slices.Equal(pats[1].Lines, []int{1, 5}) || pats[1].Sample != "b went x" || pats[1].Pattern != "b went <_>" {
		t.Fatalf("got %+v", pats)
	}
}

func TestLogPatternsCorpus(t *testing.T) {
	lines, _ := patCorpus(5000)
	pats := logPatterns(lines, 0)
	n := 0
	for _, p := range pats {
		n += p.Count
	}
	if n != len(lines) {
		t.Errorf("patterns cover %d lines of %d", n, len(lines))
	}
	if len(pats) > 40 {
		t.Errorf("%d patterns for 4 kinds of line; first ones: %+v", len(pats), pats[:10])
	}
	checkPatterns(t, lines, pats)
}

// checkPatterns checks each pattern is a valid Loki pattern filter that matches its lines.
func checkPatterns(t *testing.T, lines []string, pats []logPattern) {
	t.Helper()
	for _, p := range pats {
		if strings.Contains(p.Pattern, "<_><_>") || p.Pattern == "" { // Loki refuses consecutive captures
			t.Errorf("pattern %q has consecutive <_>", p.Pattern)
		}
		if len(p.Lines) != p.Count {
			t.Errorf("pattern %q: %d lines for count %d", p.Pattern, len(p.Lines), p.Count)
		}
		for _, li := range p.Lines {
			if !lokiMatch(p.Pattern, lines[li]) {
				t.Errorf("pattern %q doesn't match its line %q", p.Pattern, lines[li])
				break
			}
		}
	}
}

// lokiMatch matches like Loki's pattern line filter: the first literal at the start, each next one
// at its leftmost place after the last.
func lokiMatch(pattern, line string) bool {
	parts := strings.Split(pattern, "<_>")
	if !strings.HasPrefix(line, parts[0]) {
		return false
	}
	line = line[len(parts[0]):]
	for _, lit := range parts[1:] {
		i := strings.Index(line, lit)
		if i < 0 {
			return false
		}
		line = line[i+len(lit):]
	}
	return true
}

func TestDetectFields(t *testing.T) {
	type f = detectedField
	many := make([]string, 1500)
	for i := range many {
		many[i] = fmt.Sprintf("id=%d level=info", i)
	}
	for _, tc := range []struct {
		name   string
		lines  []string
		fields []string
		want   []f
	}{
		{"json app logs", []string{
			`{"level":"info","msg":"request served","status":200,"took":"12ms","size":"20KB","ok":true,"latency":1,"http":{"method":"GET","path":"/a"}}`,
			`{"level":"info","msg":"request served","status":404,"took":"1.5s","size":"1.2MiB","ok":false,"latency":0.25,"http":{"method":"GET","path":"/b"}}`,
			` {"level":"error","msg":"db down","status":500,"took":"80µs","size":"512 B","ok":false,"latency":2e3,"tags":["a","b"],"user":null} `,
		}, nil, []f{
			{"latency", "float", 3, "json", []string{"0.25", "1", "2e3"}, 3},
			{"level", "string", 3, "json", []string{"info", "error"}, 2},
			{"msg", "string", 3, "json", []string{"request served", "db down"}, 2},
			{"ok", "bool", 3, "json", []string{"false", "true"}, 2},
			{"size", "bytes", 3, "json", []string{"1.2MiB", "20KB", "512 B"}, 3},
			{"status", "int", 3, "json", []string{"200", "404", "500"}, 3},
			{"took", "duration", 3, "json", []string{"1.5s", "12ms", "80µs"}, 3},
			{"http_method", "string", 2, "json", []string{"GET"}, 1},
			{"http_path", "string", 2, "json", []string{"/a", "/b"}, 2},
		}},
		{"logfmt from go", []string{
			`level=info ts=2026-11-14T10:00:00Z caller=main.go:42 msg="request done" http.method=GET dur=1.5s n=3`,
			`level=warn ts=2026-11-14T10:00:01Z caller=main.go:50 msg="slow \"query\"" http.method=POST dur=2m n=x`,
			`time="2026-11-14" level=error msg=oops dur=`,
		}, nil, []f{
			{"dur", "duration", 3, "logfmt", []string{"", "1.5s", "2m"}, 3},
			{"level", "string", 3, "logfmt", []string{"error", "info", "warn"}, 3},
			{"msg", "string", 3, "logfmt", []string{"oops", "request done", `slow "query"`}, 3},
			{"caller", "string", 2, "logfmt", []string{"main.go:42", "main.go:50"}, 2},
			{"http_method", "string", 2, "logfmt", []string{"GET", "POST"}, 2},
			{"n", "string", 2, "logfmt", []string{"3", "x"}, 2},
			{"ts", "string", 2, "logfmt", []string{"2026-11-14T10:00:00Z", "2026-11-14T10:00:01Z"}, 2},
			{"time", "string", 1, "logfmt", []string{"2026-11-14"}, 1},
		}},
		{"journal with fields", []string{
			"Accepted publickey for tony from 10.0.0.5 port 51234 ssh2",
			"pam_unix(sshd:session): session opened for user tony(uid=1000) by (uid=0)",
			"foo.service: Main process exited, code=exited, status=1/FAILURE",
		}, []string{
			`{"unit":"ssh.service","pid":1234}`,
			`{"unit":"ssh.service","pid":1235}`,
			`{"unit":"foo.service","pid":"77","boot":{"id":"x1"}}`,
		}, []f{
			{"pid", "int", 3, "fields", []string{"1234", "1235", "77"}, 3},
			{"unit", "string", 3, "fields", []string{"ssh.service", "foo.service"}, 2},
			{"boot_id", "string", 1, "fields", []string{"x1"}, 1},
			{"code", "string", 1, "logfmt", []string{"exited,"}, 1},
			{"status", "string", 1, "logfmt", []string{"1/FAILURE"}, 1},
		}},
		{"nginx has none", []string{
			`10.0.0.1 - - [14/Nov/2026:10:00:01 +0000] "GET /search?q=1&x=2 HTTP/1.1" 200 512 "https://a.example/?r=1" "curl/8.5.0"`,
		}, nil, nil},
		{"line and fields share a key", []string{`{"level":"info"}`, `level=warn`}, []string{`{"level":"info"}`, ``}, []f{
			{"level", "string", 2, "fields", []string{"info", "warn"}, 2},
		}},
		{"sanitized names", []string{`{"1st key":1,"a-b":2,"ü":3,"x":{"y.z":{"0":4}}}`}, nil, []f{
			{"_", "int", 1, "json", []string{"3"}, 1},
			{"_1st_key", "int", 1, "json", []string{"1"}, 1},
			{"a_b", "int", 1, "json", []string{"2"}, 1},
			{"x_y_z_0", "int", 1, "json", []string{"4"}, 1},
		}},
		{"malformed json falls back to logfmt", []string{`{"a":1`, `{"a":1} trailing b=2`, `{"a":"x\"}`, `{`, `"`, `=`, `a="unterminated`}, nil, []f{
			{"a", "string", 1, "logfmt", []string{"unterminated"}, 1},
			{"b", "int", 1, "logfmt", []string{"2"}, 1},
		}},
		{"cardinality is capped", many, nil, []f{
			{"id", "int", 1500, "logfmt", nil, 1000},
			{"level", "string", 1500, "logfmt", []string{"info"}, 1},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fields [][]byte
			for _, s := range tc.fields {
				fields = append(fields, []byte(s))
			}
			got := detectFields(tc.lines, fields)
			if !slices.EqualFunc(got, tc.want, func(a, b f) bool {
				return a.Name == b.Name && a.Type == b.Type && a.Count == b.Count && a.Parser == b.Parser &&
					slices.Equal(a.Values, b.Values) && a.Cardinality == b.Cardinality
			}) {
				t.Errorf("got\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestDetectFieldsTopValues(t *testing.T) {
	var lines []string
	for i, n := range []int{5, 1, 7, 3, 2, 9, 4} {
		for range n {
			lines = append(lines, fmt.Sprintf("v=%c", 'a'+i))
		}
	}
	got := detectFields(lines, nil)
	if len(got) != 1 || !slices.Equal(got[0].Values, []string{"f", "c", "a", "g", "d"}) || got[0].Cardinality != 7 {
		t.Fatalf("got %+v", got)
	}
}

func TestDetectFieldsKinds(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want uint8
	}{
		{"42", dfInt | dfFloat}, {"-7", dfInt | dfFloat}, {"0.5", dfFloat}, {"1e9", dfFloat}, {"1.", 0},
		{"true", dfBool}, {"FALSE", dfBool}, {"yes", 0},
		{"12ms", dfDuration}, {"1h2m3.5s", dfDuration}, {"-1.5s", dfDuration}, {"250µs", dfDuration}, {"5d", 0},
		{"20KB", dfBytes}, {"1.2MiB", dfBytes}, {"512 B", dfBytes}, {"3gb", dfBytes}, {"-2KB", 0},
		{"10.0.0.1", 0}, {"1.2.3", 0}, {"2026-11-14", 0}, {"-", 0}, {"5e", 0},
	} {
		if got := dfKinds(tc.v); got != tc.want {
			t.Errorf("dfKinds(%q) = %b, want %b", tc.v, got, tc.want)
		}
	}
}

func TestLogPatternsGarbage(t *testing.T) { // and detectFields: neither may panic on any input
	r := rand.New(rand.NewPCG(3, 4))
	const alphabet = "{}[]\":=,;/() \t\\0123456789abcdefxXTZ.-+<_>µ\xff"
	lines, fields := make([]string, 3000), make([][]byte, 3000)
	for i := range lines {
		b := make([]byte, r.IntN(40)+r.IntN(2)*r.IntN(3000))
		for j := range b {
			b[j] = alphabet[r.IntN(len(alphabet))]
		}
		lines[i], fields[i] = string(b), b
	}
	checkPatterns(t, lines, logPatterns(lines, 0))
	detectFields(lines, fields)
}

// patCorpus makes n lines of four kinds, with the fields a journal module would keep.
func patCorpus(n int) ([]string, [][]byte) {
	r := rand.New(rand.NewPCG(1, 2))
	ip := func() string { return fmt.Sprintf("%d.%d.%d.%d", r.IntN(256), r.IntN(256), r.IntN(256), r.IntN(256)) }
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	lines, fields := make([]string, n), make([][]byte, n)
	for i := range lines {
		switch i % 4 {
		case 0:
			lines[i] = fmt.Sprintf(`%s - - [14/Nov/2026:10:%02d:%02d +0000] "%s /api/%s/%d HTTP/1.1" %s %d "-" "%s"`,
				ip(), r.IntN(60), r.IntN(60), pick("GET", "GET", "POST", "DELETE"), pick("users", "orders", "items"),
				r.IntN(10000), pick("200", "200", "404", "500"), r.IntN(1<<20),
				pick("curl/8.5.0", "Mozilla/5.0 (X11; Linux x86_64; rv:132.0) Gecko/20100101 Firefox/132.0"))
		case 1:
			switch r.IntN(4) {
			case 0:
				lines[i] = fmt.Sprintf("Accepted publickey for %s from %s port %d ssh2: ED25519 SHA256:%x", pick("tony", "root", "git"), ip(), r.IntN(65536), r.Uint64())
			case 1:
				lines[i] = fmt.Sprintf("Started Session %d of User %s.", r.IntN(1000), pick("tony", "root"))
			case 2:
				lines[i] = fmt.Sprintf("pam_unix(sshd:session): session closed for user %s", pick("tony", "root"))
			default:
				lines[i] = fmt.Sprintf("Failed password for invalid user %s from %s port %d ssh2", pick("admin", "test", "oracle"), ip(), r.IntN(65536))
			}
			fields[i] = fmt.Appendf(nil, `{"unit":"%s","pid":%d,"host":"desk"}`, pick("ssh.service", "systemd-logind.service"), r.IntN(40000))
		case 2:
			lines[i] = fmt.Sprintf(`{"level":"%s","ts":"2026-11-14T10:00:%02d.%03dZ","msg":"%s","status":%s,"took":"%dms","user":{"id":%d,"name":"%s"},"tags":["a","b"]}`,
				pick("info", "info", "warn", "error"), r.IntN(60), r.IntN(1000), pick("request served", "cache miss", "retrying upstream"),
				pick("200", "404", "500"), r.IntN(900), r.IntN(1000), pick("tony", "ann"))
		default:
			lines[i] = fmt.Sprintf(`level=%s ts=2026-11-14T10:00:%02d.%03dZ caller=%s msg=%q method=%s path=/api/%s status=%s took=%d.%dms`,
				pick("info", "debug", "error"), r.IntN(60), r.IntN(1000), pick("server.go:88", "db.go:120"), pick("request served", "query done"),
				pick("GET", "POST"), pick("users", "orders"), pick("200", "201", "503"), r.IntN(100), r.IntN(10))
		}
	}
	return lines, fields
}

func BenchmarkLogPatterns(b *testing.B) {
	lines, _ := patCorpus(10000)
	b.ReportAllocs()
	for b.Loop() {
		logPatterns(lines, 50)
	}
}

func BenchmarkDetectFields(b *testing.B) {
	lines, fields := patCorpus(10000)
	b.ReportAllocs()
	for b.Loop() {
		detectFields(lines, fields)
	}
}
