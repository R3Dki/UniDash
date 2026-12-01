package unidash

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- helpers: a protobuf encoder and a literal-only snappy encoder

func pbKeyT(num, wire int) []byte { return binary.AppendUvarint(nil, uint64(num<<3|wire)) }
func pbLenT(num int, b []byte) []byte {
	return append(binary.AppendUvarint(pbKeyT(num, 2), uint64(len(b))), b...)
}
func pbStrT(num int, s string) []byte { return pbLenT(num, []byte(s)) }
func pbVarT(num int, v uint64) []byte { return binary.AppendUvarint(pbKeyT(num, 0), v) }
func pbFixT(num int, v uint64) []byte { return binary.LittleEndian.AppendUint64(pbKeyT(num, 1), v) }
func catT(bs ...[]byte) []byte        { return bytes.Join(bs, nil) }
func rcvSetT(ls ...string) map[string]bool {
	m := map[string]bool{}
	for _, l := range ls {
		m[l] = true
	}
	return m
}

func snappyLiteralT(b []byte) []byte {
	out := binary.AppendUvarint(nil, uint64(len(b)))
	for len(b) > 0 {
		n := min(len(b), 65536)
		out = append(append(out, 61<<2, byte(n-1), byte((n-1)>>8)), b[:n]...)
		b = b[n:]
	}
	return out
}

func gzipT(b []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(b)
	zw.Close()
	return buf.Bytes()
}

func jsonT(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type rcvSyncBufT struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *rcvSyncBufT) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *rcvSyncBufT) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func waitForT(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

var syslogCfgT = rcvConfig{kind: "syslog", labels: rcvSetT("host", "app", "facility")}

// ---- syslog

func TestReceiveSyslogParse(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.Local)
	local := func(y int, m time.Month, d, h, min, s, ns int) string {
		return time.Date(y, m, d, h, min, s, ns, time.Local).Format(time.RFC3339Nano)
	}
	type L = map[string]string
	type F = map[string]any
	tests := []struct {
		name, msg string
		now       time.Time
		want      rcvEntry
	}{
		{"5424 from the RFC", "<34>1 2003-10-11T22:14:15.003Z mymachine.example.com su - ID47 - \ufeff'su root' failed for lonvick on /dev/pts/8", now,
			rcvEntry{TS: "2003-10-11T22:14:15.003Z", Line: "'su root' failed for lonvick on /dev/pts/8", Level: "crit",
				Labels: L{"host": "mymachine.example.com", "app": "su", "facility": "auth"}, Fields: F{"msgid": "ID47"}}},
		{"5424 structured data", `<165>1 2003-10-11T22:14:15.003-07:00 mymachine.example.com evntslog - ID47 [exampleSDID@32473 iut="3" eventSource="Application" eventID="1011"][examplePriority@32473 class="high"] An application event log entry...`, now,
			rcvEntry{TS: "2003-10-11T22:14:15.003-07:00", Line: "An application event log entry...", Level: "notice",
				Labels: L{"host": "mymachine.example.com", "app": "evntslog", "facility": "local4"},
				Fields: F{"msgid": "ID47", "sd.exampleSDID@32473.iut": "3", "sd.exampleSDID@32473.eventSource": "Application",
					"sd.exampleSDID@32473.eventID": "1011", "sd.examplePriority@32473.class": "high"}}},
		{"5424 escapes, no message", `<14>1 2026-11-14T10:00:00Z nas backupd 4242 - [job@1 name="say \"hi\" \\ [x\]"]`, now,
			rcvEntry{TS: "2026-11-14T10:00:00Z", Level: "info", Labels: L{"host": "nas", "app": "backupd", "facility": "user"},
				Fields: F{"pid": "4242", "sd.job@1.name": `say "hi" \ [x]`}}},
		{"5424 from a BSD message, forwarded by rsyslog", "<38>1 2026-11-14T10:00:00+01:00 nas sshd 77 - -  Failed password", now,
			rcvEntry{TS: "2026-11-14T10:00:00+01:00", Line: "Failed password", Level: "info", Labels: L{"host": "nas", "app": "sshd", "facility": "auth"},
				Fields: F{"pid": "77"}}},
		{"5424 nil host and time", "<11>1 - - - - - - disk failing", now,
			rcvEntry{Line: "disk failing", Level: "err", Labels: L{"host": "10.0.0.9", "facility": "user"}}},
		{"3164 from the RFC", "<34>Oct 11 22:14:15 mymachine su: 'su root' failed for lonvick on /dev/pts/8", now,
			rcvEntry{TS: local(2026, 10, 11, 22, 14, 15, 0), Line: "'su root' failed for lonvick on /dev/pts/8", Level: "crit",
				Labels: L{"host": "mymachine", "app": "su", "facility": "auth"}}},
		{"3164 pid, padded day", "<78>Nov  4 09:05:01 nas01 CRON[12345]: (root) CMD (run-parts /etc/cron.hourly)", now,
			rcvEntry{TS: local(2026, 11, 4, 9, 5, 1, 0), Line: "(root) CMD (run-parts /etc/cron.hourly)", Level: "info",
				Labels: L{"host": "nas01", "app": "CRON", "facility": "cron"}, Fields: F{"pid": "12345"}}},
		{"3164 pfSense, no hostname", "<134>Nov 14 10:00:00 filterlog[54321]: 5,,,1000000103,igb0,match,block,in,4", now,
			rcvEntry{TS: local(2026, 11, 14, 10, 0, 0, 0), Line: "5,,,1000000103,igb0,match,block,in,4", Level: "info",
				Labels: L{"host": "10.0.0.9", "app": "filterlog", "facility": "local0"}, Fields: F{"pid": "54321"}}},
		{"3164 MikroTik topics", "<30>Nov 14 10:00:00 MikroTik dhcp,info dhcp-client on ether1 got IP address 192.168.88.10", now,
			rcvEntry{TS: local(2026, 11, 14, 10, 0, 0, 0), Line: "dhcp,info dhcp-client on ether1 got IP address 192.168.88.10", Level: "info",
				Labels: L{"host": "MikroTik", "facility": "daemon"}}},
		{"3164 kernel", "<6>Nov 14 10:00:00.250 router kernel: [12.345] eth0: link up", now,
			rcvEntry{TS: local(2026, 11, 14, 10, 0, 0, 250e6), Line: "[12.345] eth0: link up", Level: "info",
				Labels: L{"host": "router", "app": "kernel", "facility": "kern"}}},
		{"3164 Cisco ASA, year", "<166>Nov 14 2025 10:00:00: %ASA-6-302013: Built outbound TCP connection 1 for outside", now,
			rcvEntry{TS: local(2025, 11, 14, 10, 0, 0, 0), Line: "Built outbound TCP connection 1 for outside", Level: "info",
				Labels: L{"host": "10.0.0.9", "app": "%ASA-6-302013", "facility": "local4"}}},
		{"3164 RFC 3339 time", "<30>2026-11-14T10:00:00.123+01:00 nas systemd[1]: Started backup.", now,
			rcvEntry{TS: "2026-11-14T10:00:00.123+01:00", Line: "Started backup.", Level: "info",
				Labels: L{"host": "nas", "app": "systemd", "facility": "daemon"}, Fields: F{"pid": "1"}}},
		{"3164 last year", "<14>Dec 31 23:59:59 router1 kernel: link down", time.Date(2026, 1, 1, 0, 0, 10, 0, time.Local),
			rcvEntry{TS: local(2025, 12, 31, 23, 59, 59, 0), Line: "link down", Level: "info",
				Labels: L{"host": "router1", "app": "kernel", "facility": "user"}}},
		{"3164 Cisco IOS, unreadable time", "<189>123: *Mar  1 00:00:00.000: %SYS-5-CONFIG_I: Configured", now,
			rcvEntry{Line: "123: *Mar  1 00:00:00.000: %SYS-5-CONFIG_I: Configured", Level: "notice",
				Labels: L{"host": "10.0.0.9", "facility": "local7"}}},
		{"no PRI", "just some text", now, rcvEntry{Line: "just some text", Labels: L{"host": "10.0.0.9"}}},
		{"bad PRI", "<999>x", now, rcvEntry{Line: "<999>x", Labels: L{"host": "10.0.0.9"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := syslogCfgT.syslog(tt.msg, "10.0.0.9", tt.now)
			if g, w := jsonT(t, got), jsonT(t, tt.want); g != w {
				t.Errorf("\n got %s\nwant %s", g, w)
			}
		})
	}
	c := rcvConfig{kind: "syslog", labels: rcvSetT("host")}
	if got := jsonT(t, c.syslog("<34>Oct 11 22:14:15 m su: x", "h", now)); !strings.Contains(got, `"fields":{"app":"su","facility":"auth"}`) {
		t.Errorf("labels left out of -labels should be fields: %s", got)
	}
}

func TestReceiveSyslogFrames(t *testing.T) {
	m1, m2 := "<34>1 - h a - - - first\nwith a newline", "<13>Nov 14 10:00:00 h a: second"
	stream := fmt.Sprintf("%d %s%d %s\n<13>third\n2026 starts with a digit\n\n<13>last, no newline", len(m1), m1, len(m2), m2)
	br := bufio.NewReader(strings.NewReader(stream))
	var got []string
	for {
		msg, err := rcvFrame(br)
		if len(msg) > 0 {
			got = append(got, string(msg))
		}
		if err != nil {
			break
		}
	}
	want := []string{m1, m2, "<13>third", "2026 starts with a digit", "<13>last, no newline"}
	if jsonT(t, got) != jsonT(t, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	long := strings.Repeat("x", rcvMaxLine+100) + "\nnext\n"
	br = bufio.NewReader(strings.NewReader(long))
	if msg, _ := rcvFrame(br); len(msg) != rcvMaxLine {
		t.Errorf("long line kept %d bytes, want %d", len(msg), rcvMaxLine)
	}
	if msg, _ := rcvFrame(br); string(msg) != "next" {
		t.Errorf("after a long line got %q", msg)
	}
	if _, err := rcvFrame(bufio.NewReader(strings.NewReader("99999999 <1>x"))); err == nil {
		t.Error("an octet count over the longest line should fail")
	}
}

// ---- loki

var lokiCfgT = rcvConfig{kind: "loki", labels: rcvSetT("service_name", "job", "host", "container", "app", "namespace", "level")}

const lokiJSONT = `{"streams":[{"stream":{"job":"nginx","filename":"/var/log/x.log","level":"warn","empty":""},
	"values":[["1700000000000000005","hello",{"trace_id":"abc"}],["1700000001000000000","world"]]}]}`

var lokiWantT = []rcvEntry{
	{TS: "2023-11-14T22:13:20.000000005Z", Line: "hello", Level: "warn", Labels: map[string]string{"job": "nginx"},
		Fields: map[string]any{"filename": "/var/log/x.log", "trace_id": "abc"}},
	{TS: "2023-11-14T22:13:21Z", Line: "world", Level: "warn", Labels: map[string]string{"job": "nginx"},
		Fields: map[string]any{"filename": "/var/log/x.log"}},
}

// datedT is es as receivers print them: their times made from ns.
func datedT(es []rcvEntry) []rcvEntry {
	for i := range es {
		es[i].dated()
	}
	return es
}

func lokiProtoT() []byte {
	e1 := catT(pbLenT(1, catT(pbVarT(1, 1700000000), pbVarT(2, 5))), pbStrT(2, "hello"), pbLenT(3, catT(pbStrT(1, "trace_id"), pbStrT(2, "abc"))))
	e2 := catT(pbLenT(1, pbVarT(1, 1700000001)), pbStrT(2, "world"))
	stream := catT(pbStrT(1, `{job="nginx", filename="/var/log/x.log", level="warn"}`), pbLenT(2, e1), pbLenT(2, e2), pbVarT(3, 12345))
	return snappyLiteralT(pbLenT(1, stream))
}

func TestReceiveLoki(t *testing.T) {
	for _, tt := range []struct {
		name  string
		body  []byte
		proto bool
	}{{"json", []byte(lokiJSONT), false}, {"protobuf", lokiProtoT(), true}} {
		got, err := lokiCfgT.loki(tt.body, tt.proto)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if g, w := jsonT(t, datedT(got)), jsonT(t, lokiWantT); g != w {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, g, w)
		}
	}
	for _, bad := range []string{`{"streams":[{"stream":{},"values":[["x","y"]]}]}`, `{"streams":[{"stream":{},"values":[[1]]}]}`, `nope`} {
		if _, err := lokiCfgT.loki([]byte(bad), false); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
	if _, err := lokiCfgT.loki([]byte("garbage"), true); err == nil {
		t.Error("bad snappy: want an error")
	}
}

func TestReceiveParseLabels(t *testing.T) {
	got, err := rcvParseLabels(`{a="b", c="d \"q\" \\ e",x_y="",  z="1"}`)
	if err != nil || jsonT(t, got) != `{"a":"b","c":"d \"q\" \\ e","x_y":"","z":"1"}` {
		t.Errorf("got %v, %v", got, err)
	}
	if got, err := rcvParseLabels("{}"); err != nil || len(got) != 0 {
		t.Errorf("empty: %v %v", got, err)
	}
	for _, bad := range []string{``, `a="b"`, `{a=b}`, `{a="b}`, `{="b"}`} {
		if _, err := rcvParseLabels(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestReceiveSnappy(t *testing.T) {
	// "abc" as a literal, then a copy of 6 bytes from 3 back (overlapping), then a 2-byte-offset copy.
	got, err := rcvSnappy([]byte{12, 2 << 2, 'a', 'b', 'c', 1 | 2<<2, 3, 2 | 2<<2, 9, 0}, 100)
	if err != nil || string(got) != "abcabcabcabc" {
		t.Errorf("got %q, %v", got, err)
	}
	big := bytes.Repeat([]byte("0123456789"), 20000)
	if got, err := rcvSnappy(snappyLiteralT(big), 1<<20); err != nil || !bytes.Equal(got, big) {
		t.Errorf("long literals: %v", err)
	}
	for _, bad := range [][]byte{{}, {5, 0}, {3, 2 << 2, 'a'}, {4, 0, 'a', 1, 9}, {200, 200, 200, 200, 1}} {
		if _, err := rcvSnappy(bad, 100); err == nil {
			t.Errorf("%v: want an error", bad)
		}
	}
}

// ---- otlp

var otlpCfgT = rcvConfig{kind: "otlp", labels: rcvSetT("service_name", "job", "host", "container", "app", "namespace", "level")}

const otlpJSONT = `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}},
	{"key":"host.name","value":{"stringValue":"web1"}},{"key":"k8s.pod.name","value":{"stringValue":"shop-1"}}]},
 "scopeLogs":[{"scope":{"name":"lib","version":"1.0","attributes":[{"key":"lib.ver","value":{"intValue":"3"}}]},
  "logRecords":[{"timeUnixNano":"1700000000000000005","severityNumber":17,"severityText":"ERROR","body":{"stringValue":"payment failed"},
   "attributes":[{"key":"http","value":{"kvlistValue":{"values":[{"key":"status","value":{"intValue":502}}]}}},
    {"key":"retry","value":{"boolValue":true}},{"key":"ratio","value":{"doubleValue":0.5}},
    {"key":"tags","value":{"arrayValue":{"values":[{"stringValue":"a"},{"intValue":"1"}]}}}],
   "traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174"},
   {"observedTimeUnixNano":"1700000001000000000","severityText":"Warning","body":{"kvlistValue":{"values":[
    {"key":"msg","value":{"stringValue":"slow"}},{"key":"ms","value":{"intValue":"1200"}}]}}}]}]}]}`

var otlpWantT = []rcvEntry{
	{TS: "2023-11-14T22:13:20.000000005Z", Line: "payment failed", Level: "error",
		Labels: map[string]string{"service_name": "shop", "host": "web1"},
		Fields: map[string]any{"k8s.pod.name": "shop-1", "lib.ver": 3, "scope_name": "lib", "scope_version": "1.0", "http.status": 502, "retry": true, "ratio": 0.5,
			"tags": []any{"a", 1}, "trace_id": "5b8efff798038103d269b633813fc60c", "span_id": "eee19b7ec3c1b174"}},
	{TS: "2023-11-14T22:13:21Z", Line: `{"ms":1200,"msg":"slow"}`, Level: "Warning",
		Labels: map[string]string{"service_name": "shop", "host": "web1"},
		Fields: map[string]any{"k8s.pod.name": "shop-1", "lib.ver": 3, "scope_name": "lib", "scope_version": "1.0"}},
}

func otlpProtoT() []byte {
	kvS := func(k, v string) []byte { return catT(pbStrT(1, k), pbLenT(2, pbStrT(1, v))) }
	kvI := func(k string, v int64) []byte { return catT(pbStrT(1, k), pbLenT(2, pbVarT(3, uint64(v)))) }
	trace, _ := hex.DecodeString("5b8efff798038103d269b633813fc60c")
	span, _ := hex.DecodeString("eee19b7ec3c1b174")
	res := pbLenT(1, catT(pbLenT(1, kvS("service.name", "shop")), pbLenT(1, kvS("host.name", "web1")), pbLenT(1, kvS("k8s.pod.name", "shop-1"))))
	scope := pbLenT(1, catT(pbStrT(1, "lib"), pbStrT(2, "1.0"), pbLenT(3, kvI("lib.ver", 3))))
	rec1 := pbLenT(2, catT(pbFixT(1, 1700000000000000005), pbVarT(2, 17), pbStrT(3, "ERROR"), pbLenT(5, pbStrT(1, "payment failed")),
		pbLenT(6, catT(pbStrT(1, "http"), pbLenT(2, pbLenT(6, pbLenT(1, kvI("status", 502)))))),
		pbLenT(6, catT(pbStrT(1, "retry"), pbLenT(2, pbVarT(2, 1)))),
		pbLenT(6, catT(pbStrT(1, "ratio"), pbLenT(2, pbFixT(4, math.Float64bits(0.5))))),
		pbLenT(6, catT(pbStrT(1, "tags"), pbLenT(2, pbLenT(5, catT(pbLenT(1, pbStrT(1, "a")), pbLenT(1, pbVarT(3, 1))))))),
		pbLenT(9, trace), pbLenT(10, span), pbFixT(8, 0)))
	rec2 := pbLenT(2, catT(pbFixT(11, 1700000001000000000), pbStrT(3, "Warning"),
		pbLenT(5, pbLenT(6, catT(pbLenT(1, kvS("msg", "slow")), pbLenT(1, kvI("ms", 1200)))))))
	return pbLenT(1, catT(res, pbLenT(2, catT(scope, rec1, rec2))))
}

func TestReceiveOTLP(t *testing.T) {
	for _, tt := range []struct {
		name  string
		body  []byte
		proto bool
	}{{"json", []byte(otlpJSONT), false}, {"protobuf", otlpProtoT(), true}} {
		got, err := otlpCfgT.otlp(tt.body, tt.proto)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if g, w := jsonT(t, datedT(got)), jsonT(t, otlpWantT); g != w {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, g, w)
		}
	}
	if _, err := otlpCfgT.otlp([]byte{0x0a, 0x05, 1}, true); err == nil {
		t.Error("truncated protobuf: want an error")
	}
	deep := pbStrT(1, "x")
	for range 40 {
		deep = pbLenT(5, pbLenT(1, deep))
	}
	if _, err := rcvPBAny(deep, 0); err == nil {
		t.Error("deep nesting: want an error")
	}
}

// ---- HTTP: auth, gzip, replies

func TestReceiveHTTP(t *testing.T) {
	var buf bytes.Buffer
	out := &rcvOut{w: bufio.NewWriter(&buf)}
	c := lokiCfgT
	c.key = "s3cret"
	loki := rcvHandler(c, out)
	post := func(h http.Handler, path, ctype, enc string, body []byte, auth func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, bytes.NewReader(body))
		r.Header.Set("Content-Type", ctype)
		if enc != "" {
			r.Header.Set("Content-Encoding", enc)
		}
		if auth != nil {
			auth(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	bearer := func(k string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+k) }
	}
	basic := func(k string) func(*http.Request) { return func(r *http.Request) { r.SetBasicAuth("promtail", k) } }
	for _, tt := range []struct {
		name string
		auth func(*http.Request)
		code int
	}{{"none", nil, 401}, {"wrong bearer", bearer("nope"), 401}, {"wrong basic", basic("nope"), 401},
		{"bearer", bearer("s3cret"), 204}, {"basic", basic("s3cret"), 204}} {
		if w := post(loki, "/loki/api/v1/push", "application/json", "", []byte(lokiJSONT), tt.auth); w.Code != tt.code {
			t.Errorf("%s: got %d, want %d", tt.name, w.Code, tt.code)
		}
	}
	if w := post(loki, "/loki/api/v1/push", "application/json", "gzip", gzipT([]byte(lokiJSONT)), bearer("s3cret")); w.Code != 204 {
		t.Errorf("gzip: got %d %s", w.Code, w.Body)
	}
	if w := post(loki, "/loki/api/v1/push", "application/x-protobuf", "", lokiProtoT(), bearer("s3cret")); w.Code != 204 {
		t.Errorf("protobuf: got %d %s", w.Code, w.Body)
	}
	if w := post(loki, "/loki/api/v1/push", "application/x-protobuf", "snappy", lokiProtoT(), bearer("s3cret")); w.Code != 204 { // as Vector sends it
		t.Errorf("protobuf saying snappy: got %d %s", w.Code, w.Body)
	}
	if w := post(loki, "/loki/api/v1/push", "application/json", "", []byte("{"), bearer("s3cret")); w.Code != 400 {
		t.Errorf("bad json: got %d", w.Code)
	}
	if w := post(loki, "/loki/api/v1/push", "application/json", "br", []byte("x"), bearer("s3cret")); w.Code != 415 {
		t.Errorf("unknown encoding: got %d", w.Code)
	}
	if w := post(loki, "/loki/api/v1/push", "application/json", "gzip", gzipT(make([]byte, rcvMaxBody+10)), bearer("s3cret")); w.Code != 413 {
		t.Errorf("gzip bomb: got %d", w.Code)
	}
	r := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()
	loki.ServeHTTP(w, r)
	if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "ready") {
		t.Errorf("ready: %d %q", w.Code, w.Body)
	}
	// the good pushes of 2 lines each, as {"lines":[...]} messages
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 5 { // bearer, basic, gzip, protobuf, protobuf saying snappy
		t.Fatalf("printed %d messages, want 5:\n%s", len(lines), buf.String())
	}
	var m struct{ Lines []rcvEntry }
	if err := json.Unmarshal([]byte(lines[3]), &m); err != nil || jsonT(t, m.Lines) != jsonT(t, lokiWantT) {
		t.Errorf("printed %s (%v)", lines[3], err)
	}

	buf.Reset()
	otlp := rcvHandler(otlpCfgT, out)
	w = post(otlp, "/v1/logs", "application/x-protobuf", "gzip", gzipT(otlpProtoT()), nil)
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "application/x-protobuf" {
		t.Errorf("otlp protobuf: %d %q %q", w.Code, w.Body, w.Header().Get("Content-Type"))
	}
	w = post(otlp, "/v1/logs", "application/json", "", []byte(otlpJSONT), nil)
	if w.Code != 200 || w.Body.String() != "{}" {
		t.Errorf("otlp json: %d %q", w.Code, w.Body)
	}
	if w = post(otlp, "/v1/logs", "application/x-protobuf", "snappy", snappyLiteralT(otlpProtoT()), nil); w.Code != 200 {
		t.Errorf("otlp snappy: %d %q", w.Code, w.Body)
	}
	if n := strings.Count(buf.String(), `"payment failed"`); n != 3 {
		t.Errorf("otlp printed %d lines, want 3:\n%s", n, buf.String())
	}
}

func TestReceiveBatch(t *testing.T) {
	var buf bytes.Buffer
	es := make([]rcvEntry, 3000)
	for i := range es {
		es[i] = rcvEntry{Line: strings.Repeat("x", 1000)}
	}
	(&rcvOut{w: bufio.NewWriter(&buf)}).emit(es)
	n := 0
	for _, msg := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m struct{ Lines []rcvEntry }
		if err := json.Unmarshal([]byte(msg), &m); err != nil || len(msg) > rcvBatch+2048 {
			t.Fatalf("message of %d bytes: %v", len(msg), err)
		}
		n += len(m.Lines)
	}
	if n != len(es) {
		t.Errorf("printed %d lines, want %d", n, len(es))
	}
}

// ---- end to end: the receiver loop on real sockets

func TestReceiveEndToEnd(t *testing.T) {
	serve := func(c rcvConfig, udp bool) (net.Listener, net.PacketConn, *rcvSyncBufT, func()) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		var pc net.PacketConn
		if udp {
			if pc, err = net.ListenPacket("udp", "127.0.0.1:0"); err != nil {
				t.Fatal(err)
			}
		}
		out := &rcvSyncBufT{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- receiveServe(ctx, c, ln, pc, out) }()
		return ln, pc, out, func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("receiveServe: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Error("receiveServe didn't stop")
			}
		}
	}

	t.Run("syslog", func(t *testing.T) {
		ln, pc, out, stop := serve(syslogCfgT, true)
		defer stop()
		u, err := net.Dial("udp", pc.LocalAddr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer u.Close()
		u.Write([]byte("<13>Nov 14 10:00:00 r1 app1: over udp\n"))
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close() // stop closes it from the server side first
		m := "<165>1 2026-11-14T10:00:00Z nas app2 - - - over tcp, counted"
		fmt.Fprintf(conn, "%d %s<14>Nov 14 10:00:01 nas app3: over tcp, newline\n", len(m), m)
		waitForT(t, "three lines", func() bool { return strings.Count(out.String(), "\n") >= 3 })
		for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			var e rcvEntry
			if err := json.Unmarshal([]byte(l), &e); err != nil || !strings.HasPrefix(e.Line, "over ") || e.Labels["app"] == "" {
				t.Errorf("printed %s (%v)", l, err)
			}
		}
	})

	t.Run("loki", func(t *testing.T) {
		c := lokiCfgT
		c.key = "k"
		ln, _, out, stop := serve(c, false)
		defer stop()
		base := "http://" + ln.Addr().String()
		resp, err := http.Get(base + "/ready")
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("ready: %v %v", resp, err)
		}
		resp.Body.Close()
		req, _ := http.NewRequest("POST", base+"/loki/api/v1/push", bytes.NewReader(lokiProtoT()))
		req.Header.Set("Content-Type", "application/x-protobuf")
		req.SetBasicAuth("alloy", "k")
		resp, err = http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 204 {
			t.Fatalf("push: %v %v", resp, err)
		}
		resp.Body.Close()
		waitForT(t, "the batch", func() bool { return strings.Contains(out.String(), "\n") })
		var m struct{ Lines []rcvEntry }
		if err := json.Unmarshal([]byte(out.String()), &m); err != nil || jsonT(t, m.Lines) != jsonT(t, lokiWantT) {
			t.Errorf("printed %s (%v)", out.String(), err)
		}
	})

	t.Run("otlp", func(t *testing.T) {
		ln, _, out, stop := serve(otlpCfgT, false)
		defer stop()
		resp, err := http.Post("http://"+ln.Addr().String()+"/v1/logs", "application/json", strings.NewReader(otlpJSONT))
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("push: %v %v", resp, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "{}" {
			t.Errorf("reply %q", b)
		}
		waitForT(t, "the batch", func() bool { return strings.Contains(out.String(), "\n") })
		var m struct{ Lines []rcvEntry }
		if err := json.Unmarshal([]byte(out.String()), &m); err != nil || jsonT(t, m.Lines) != jsonT(t, otlpWantT) {
			t.Errorf("printed %s (%v)", out.String(), err)
		}
	})
}

// The syslog and loki modules' Send a test line reaches a receiver, with the push key.
func TestReceiveTestLine(t *testing.T) {
	for kind, send := range map[string]func(addr, key string) error{"syslog": rcvTestSyslog, "loki": rcvTestLoki} {
		t.Run(kind, func(t *testing.T) {
			c := map[string]rcvConfig{"syslog": syslogCfgT, "loki": lokiCfgT}[kind]
			c.key = map[string]string{"loki": "k"}[kind]
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			out := &rcvSyncBufT{}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- receiveServe(ctx, c, ln, nil, out) }()
			defer func() { cancel(); <-done }()
			if kind == "loki" {
				if err := send(ln.Addr().String(), "wrong"); err == nil || !strings.Contains(err.Error(), "401") {
					t.Errorf("a wrong key: %v", err)
				}
			}
			if err := send(ln.Addr().String(), c.key); err != nil {
				t.Fatal(err)
			}
			waitForT(t, "the test line", func() bool { return strings.Contains(out.String(), rcvTestLine) })
			if !strings.Contains(out.String(), `"unidash"`) {
				t.Errorf("printed %s", out.String())
			}
		})
	}
	for in, want := range map[string]string{":5514": "127.0.0.1:5514", "0.0.0.0:1": "127.0.0.1:1", "[::]:2": "[::1]:2", "10.0.0.5:3": "10.0.0.5:3"} {
		if got, err := rcvLocal(in); got != want || err != nil {
			t.Errorf("rcvLocal(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}
