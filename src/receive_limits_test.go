package unidash

// What one request to a receiver may cost: shared labels and resources, item and output caps, slow senders.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// otlpLogsT is an ExportLogsServiceRequest of one resource with attrs attributes of value v, and records records,
// each with own attributes of their own.
func otlpLogsT(attrs int, v string, records, own int) []byte {
	var res, recs []byte
	for i := range attrs {
		res = append(res, pbLenT(1, catT(pbStrT(1, fmt.Sprintf("k%04d", i)), pbLenT(2, pbStrT(1, v))))...)
	}
	rec := pbLenT(2, nil)
	if own > 0 {
		var a []byte
		for i := range own {
			a = append(a, pbLenT(6, catT(pbStrT(1, fmt.Sprintf("own%d", i)), pbLenT(2, pbStrT(1, "x"))))...)
		}
		rec = pbLenT(2, a)
	}
	recs = bytes.Repeat(rec, records)
	return pbLenT(1, catT(pbLenT(1, res), pbLenT(2, recs)))
}

func mapPtrT(m any) uintptr { return reflect.ValueOf(m).Pointer() }

// withLimitsT changes the push limits in effect for a test.
func withLimitsT(t *testing.T, set func(l *rcvLimits)) {
	l, was := *rcvLim(), rcvLimitsNow.Load()
	set(&l)
	rcvLimitsNow.Store(&l)
	t.Cleanup(func() { rcvLimitsNow.Store(was) })
}

func TestReceiveSharedLabels(t *testing.T) {
	c := rcvConfig{kind: "otlp", labels: rcvSetT("service_name")}
	body := otlpLogsT(100, "v", 20_000, 0)
	var es []rcvEntry
	var err error
	boundedT(t, "20000 records sharing 100 attributes", 32<<20, 5*time.Second, func() { es, err = c.otlp(body, true) })
	if err != nil || len(es) != 20_000 || len(es[0].Fields) != 100 || mapPtrT(es[0].Fields) != mapPtrT(es[19_999].Fields) {
		t.Fatalf("%d entries (%v): want them all sharing the resource's fields", len(es), err)
	}
	es, err = c.otlp(otlpLogsT(3, "v", 2, 2), true) // own attributes: a copy each, the resource's left as it was
	if err != nil || len(es) != 2 || len(es[0].Fields) != 5 || mapPtrT(es[0].Fields) == mapPtrT(es[1].Fields) {
		t.Fatalf("records with attributes of their own: %+v %v", es, err)
	}
	// 2000 attributes of 40 bytes printed with each of 1000 records is over 64 MB: refused, not printed.
	if _, err := c.otlp(otlpLogsT(2000, strings.Repeat("v", 40), 1000, 0), true); !errors.Is(err, errRcvOut) {
		t.Errorf("a resource printed 1000 times over: %v", err)
	}
	if _, err := c.otlp(otlpLogsT(1, "v", rcvLim().Items+1, 0), true); !errors.Is(err, errRcvItems) {
		t.Errorf("%d records: %v", rcvLim().Items+1, err)
	}
	if _, err := c.otlp(otlpLogsT(rcvLim().values()+1, "", 0, 0), true); !errors.Is(err, errRcvKVs) {
		t.Errorf("%d attributes: %v", rcvLim().values()+1, err)
	}
}

func TestReceiveLokiShared(t *testing.T) {
	stream := func(labels, values int) []byte {
		var sb strings.Builder
		sb.WriteString(`{"streams":[{"stream":{`)
		for i := range labels {
			fmt.Fprintf(&sb, `%s"label%04d":"%s"`, map[bool]string{true: ",", false: ""}[i > 0], i, strings.Repeat("v", 30))
		}
		sb.WriteString(`},"values":[`)
		for i := range values {
			sb.WriteString(map[bool]string{true: ",", false: ""}[i > 0] + `["1",""]`)
		}
		sb.WriteString(`]}]}`)
		return []byte(sb.String())
	}
	if _, err := lokiCfgT.loki(stream(2000, 10_000), false); !errors.Is(err, errRcvOut) {
		t.Errorf("2000 labels printed 10000 times: %v", err)
	}
	es, err := lokiCfgT.loki(stream(10, 10_000), false)
	if err != nil || len(es) != 10_000 || mapPtrT(es[0].Fields) != mapPtrT(es[9_999].Fields) {
		t.Errorf("10 labels, 10000 lines: %d %v", len(es), err)
	}
	en := pbLenT(2, catT(pbLenT(1, pbVarT(1, 1)), pbStrT(2, "")))
	pb := snappyLiteralT(pbLenT(1, catT(pbStrT(1, `{job="x"}`), bytes.Repeat(en, rcvLim().Items+1))))
	if _, err := lokiCfgT.loki(pb, true); !errors.Is(err, errRcvItems) {
		t.Errorf("%d entries over protobuf: %v", rcvLim().Items+1, err)
	}
}

// spanT is a minimal valid OTLP span, numbered i.
func spanT(i int) []byte {
	return pbLenT(2, catT(pbLenT(1, bytes.Repeat([]byte{1}, 16)), pbLenT(2, be64T(uint64(i+1))), pbFixT(7, 1), pbFixT(8, 2)))
}

func TestSpanSharedResource(t *testing.T) {
	traces := func(values, size, spans int) []byte {
		var res, ss []byte
		for i := range values {
			res = append(res, pbLenT(1, catT(pbStrT(1, fmt.Sprintf("k%02d", i)), pbLenT(2, pbStrT(1, strings.Repeat("a", size)))))...)
		}
		for i := range spans {
			ss = append(ss, spanT(i)...)
		}
		return pbLenT(1, catT(pbLenT(1, res), pbLenT(2, ss)))
	}
	// A resource over the caps is cut once, and its spans share the cut one.
	body := traces(20, 40<<10, 400)
	var got []traceSpan
	var err error
	boundedT(t, "400 spans sharing a resource over the caps", 32<<20, 5*time.Second, func() { got, err = otlpTraces(body, true) })
	var d *droppedSpans
	if !errors.As(err, &d) || d.n != 0 || d.cut != 400 || len(got) != 400 {
		t.Fatalf("%d spans: %v", len(got), err)
	}
	if size := len(jsonT(t, got[0].Resource)); mapPtrT(got[0].Resource) != mapPtrT(got[399].Resource) || size > spanMaxBytes/4+1<<10 {
		t.Errorf("resource of %d bytes, shared %v", size, mapPtrT(got[0].Resource) == mapPtrT(got[399].Resource))
	}
	// One within them, printed with too many spans, refuses those past 64 MB.
	got, err = otlpTraces(traces(3, 32<<10, 1000), true)
	if !errors.As(err, &d) || !errors.Is(d.why, errRcvOut) || d.n == 0 || len(got)+d.n != 1000 || len(got) < 500 {
		t.Errorf("%d spans kept: %v", len(got), err)
	}
}

func TestReceiveItemCaps(t *testing.T) {
	const most = 160 << 20 // for rcvLim().Items empty spans, the most expensive kind of item
	t.Run("zipkin json", func(t *testing.T) {
		body := []byte("[" + strings.Repeat("{},", rcvLim().values()) + "{}]")
		var err error
		boundedT(t, "zipkin", 16<<20, 5*time.Second, func() { _, err = zipkinSpans(body, "application/json") })
		if err == nil || !strings.Contains(err.Error(), "JSON objects") {
			t.Errorf("want refused, got %v", err)
		}
	})
	t.Run("otlp traces", func(t *testing.T) {
		body := pbLenT(1, pbLenT(2, bytes.Repeat(pbLenT(2, nil), rcvLim().Items+1)))
		var err error
		boundedT(t, "otlp traces", most, 10*time.Second, func() { _, err = otlpTraces(body, true) })
		if !errors.Is(err, errRcvItems) {
			t.Errorf("want refused, got %v", err)
		}
	})
	t.Run("zipkin proto", func(t *testing.T) {
		var err error
		boundedT(t, "zipkin proto", most, 10*time.Second, func() {
			_, err = zipkinSpans(bytes.Repeat(pbLenT(1, nil), rcvLim().Items+1), "application/x-protobuf")
		})
		if !errors.Is(err, errRcvItems) {
			t.Errorf("want refused, got %v", err)
		}
	})
	t.Run("jaeger proto", func(t *testing.T) {
		var err error
		boundedT(t, "jaeger proto", most, 10*time.Second, func() {
			_, err = jaegerProtoSpans(pbLenT(1, bytes.Repeat(pbLenT(1, nil), rcvLim().Items+1)))
		})
		if !errors.Is(err, errRcvItems) {
			t.Errorf("want refused, got %v", err)
		}
	})
	t.Run("jaeger events", func(t *testing.T) {
		sp := pbLenT(1, catT(pbLenT(1, bytes.Repeat([]byte{1}, 16)), pbLenT(2, be64T(1)), pbLenT(6, pbVarT(1, 1)), bytes.Repeat(pbLenT(9, nil), 100_000)))
		got, err := jaegerProtoSpans(pbLenT(1, sp))
		if len(got) != 1 || len(got[0].Events) != spanMaxItems {
			t.Errorf("events: %v", err)
		}
	})
	t.Run("thrift", func(t *testing.T) {
		n := 4 * rcvLim().values() // a list of n empty structs, a byte each
		b := binary.BigEndian.AppendUint32([]byte{thList, 0, 2, thStruct}, uint32(n))
		b = append(append(b, make([]byte, n)...), 0)
		var err error
		boundedT(t, "thrift structs", 96<<20, 10*time.Second, func() { _, err = jaegerThriftSpans(b) })
		if err == nil || !strings.Contains(err.Error(), "Thrift") {
			t.Errorf("want refused, got %v", err)
		}
		// A list claiming as many maps as there are bytes left: grown as they come, not made that big first.
		b = binary.BigEndian.AppendUint32([]byte{thList, 0, 2, thMap}, uint32(n))
		b = append(b, make([]byte, n)...)
		boundedT(t, "thrift maps", 48<<20, 10*time.Second, func() { _, err = jaegerThriftSpans(b) })
		if err == nil {
			t.Error("want refused")
		}
	})
}

func TestReceiveAnyDepth(t *testing.T) {
	nest := func(depth int, leaf string) []byte {
		v := strings.Repeat(`{"arrayValue":{"values":[`, depth) + `{"stringValue":"` + leaf + `"}` + strings.Repeat(`]}}`, depth)
		return []byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":` + v + `}]}]}]}`)
	}
	big := strings.Repeat("x", 1<<20)
	var err error
	body := nest(2000, big)
	boundedT(t, "a 1 MB value 2000 deep", 64<<20, 3*time.Second, func() { _, err = otlpCfgT.otlp(body, false) })
	if err == nil || !strings.Contains(err.Error(), "nested too deep") {
		t.Errorf("2000 deep: %v", err)
	}
	var es []rcvEntry
	body = nest(30, big)
	boundedT(t, "a 1 MB value 30 deep", 64<<20, 3*time.Second, func() { es, err = otlpCfgT.otlp(body, false) })
	if err != nil || len(es) != 1 || len(es[0].Line) != rcvMaxLine || !strings.HasPrefix(es[0].Line, strings.Repeat("[", 30)+`"x`) {
		t.Errorf("30 deep: %d %v", len(es), err)
	}
}

func TestReceiveSlowBodies(t *testing.T) { // not parallel: it times how soon a server gives up
	withLimitsT(t, func(l *rcvLimits) { l.BodyTime = 500 * time.Millisecond })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go receiveServe(ctx, otlpCfgT, ln, nil, io.Discard)
	addr := ln.Addr().String()
	var slow []net.Conn
	for range rcvLim().Decoding + 2 { // more than the decoding slots: they only hold reading ones
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "POST /v1/logs HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{")
		slow = append(slow, c)
	}
	time.Sleep(100 * time.Millisecond)
	cl := &http.Client{Timeout: 3 * time.Second}
	resp, err := cl.Post("http://"+addr+"/v1/logs", "application/json", strings.NewReader(`{}`))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("a push behind %d slow ones: %v %v", len(slow), resp, err)
	}
	resp.Body.Close()
	slow[0].SetReadDeadline(time.Now().Add(3 * time.Second))
	line, err := bufio.NewReader(slow[0]).ReadString('\n')
	if !strings.Contains(line, "408") {
		t.Errorf("a body that doesn't come: %q %v", line, err)
	}
}

func TestSyslogIdle(t *testing.T) {
	withLimitsT(t, func(l *rcvLimits) { l.Idle = 300 * time.Millisecond })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	buf := &rcvSyncBufT{}
	go rcvTCP(ctx, ln, syslogCfgT, &rcvOut{w: bufio.NewWriter(buf)})
	dial := func() net.Conn {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	closed := func(c net.Conn, within time.Duration) bool {
		c.SetReadDeadline(time.Now().Add(within))
		_, err := c.Read(make([]byte, 1))
		return errors.Is(err, io.EOF) || err != nil && !errors.Is(err, context.DeadlineExceeded) && !strings.Contains(err.Error(), "timeout")
	}
	idle := dial()
	idle.Write([]byte("999999 <")) // a message that never ends
	if !closed(idle, 2*time.Second) {
		t.Error("an idle sender wasn't let go")
	}
	var conns []net.Conn
	for range rcvLim().HostConns {
		conns = append(conns, dial())
	}
	if over := dial(); !closed(over, time.Second) {
		t.Errorf("connection %d from one address wasn't refused", rcvLim().HostConns+1)
	}
	conns[0].Write([]byte("<13>Nov 17 10:00:00 host app: hello\n"))
	waitForT(t, "a line from one of them", func() bool { return strings.Contains(buf.String(), "hello") })
}

func TestPushQuotaCountsFields(t *testing.T) {
	_, do := orgsRig(t)
	setLimits(t, do, 2, "Customers", `{"bytesPerSec":1000}`)
	push := func() int {
		code, _ := do("POST", "/loki/api/v1/push", "udt_bob", fmt.Sprintf(`{"streams":[{"stream":{"job":"x"},"values":[["%d","",{"blob":"%s"}]]}]}`,
			time.Now().UnixNano(), strings.Repeat("a", 100_000)), "Content-Type", "application/json")
		return code
	}
	if code := push(); code != 204 {
		t.Fatalf("first push: %d", code)
	}
	if code := push(); code != 429 { // its 100 KB of metadata count, though the line is empty
		t.Errorf("pushing on past 1000 bytes a second: %d", code)
	}
}

func TestPushLimitsSettings(t *testing.T) {
	small, server, cluster := logProfiles["small"], logProfiles["server"], logProfiles["cluster"]
	if server.push() != rcvDefaultLimits || defaultRules.push() != rcvDefaultLimits {
		t.Errorf("the server profile's push limits are %+v, receivers' %+v", server.push(), rcvDefaultLimits)
	}
	for _, r := range []Rules{small, server, cluster} {
		if l := r.push(); l.check() != nil {
			t.Errorf("%+v: %v", l, l.check())
		}
	}
	if !(small.PushItems < server.PushItems && server.PushItems < cluster.PushItems && small.PushOutput < server.PushOutput &&
		server.PushOutput < cluster.PushOutput && small.PushReading < server.PushReading && server.PushReading < cluster.PushReading &&
		small.PushDecoding < server.PushDecoding && server.PushDecoding < cluster.PushDecoding) {
		t.Error("push limits should grow from small to server to cluster")
	}
	for _, bad := range []func(r *Rules){func(r *Rules) { r.PushItems = 0 }, func(r *Rules) { r.PushDecoding = r.PushReading + 1 },
		func(r *Rules) { r.PushOutput = 1000 }, func(r *Rules) { r.PushBodyTime = 0 }} {
		r := defaultRules
		if bad(&r); r.check() == nil {
			t.Errorf("%+v: want refused", r.push())
		}
	}
	// Saved rules are in effect at once for the server's own port.
	was := rcvLimitsNow.Load()
	t.Cleanup(func() { rcvLimitsNow.Store(was) })
	_, do := orgsRig(t)
	if code, b := do("PUT", "/api/rules", "admin", `{"pushItems":10,"pushReading":2,"pushDecoding":1}`); code != 204 {
		t.Fatalf("rules: %d %s", code, b)
	}
	if l := rcvLim(); l.Items != 10 || l.Reading != 2 || l.Decoding != 1 {
		t.Errorf("limits in effect: %+v", l)
	}
	push := func(lines int) (int, string) {
		vals := strings.TrimSuffix(strings.Repeat(fmt.Sprintf(`["%d","x"],`, time.Now().UnixNano()), lines), ",")
		return do("POST", "/loki/api/v1/push", "udt_bob", `{"streams":[{"stream":{"job":"x"},"values":[`+vals+`]}]}`, "Content-Type", "application/json")
	}
	if code, b := push(11); code != 400 || !strings.Contains(b, "over 10 lines") {
		t.Errorf("11 lines: %d %s", code, b)
	}
	if code, b := push(10); code != 204 {
		t.Errorf("10 lines: %d %s", code, b)
	}
}

func TestReceiveLimitFlags(t *testing.T) {
	parse := func(args ...string) (rcvLimits, error) {
		fs := flag.NewFlagSet("receive", flag.ContinueOnError)
		limits := rcvLimitFlags(fs)
		if err := fs.Parse(args); err != nil {
			return rcvLimits{}, err
		}
		return limits()
	}
	if l, err := parse(); err != nil || l != rcvDefaultLimits {
		t.Errorf("defaults: %+v %v", l, err)
	}
	l, err := parse("-max-items", "10", "-max-output", "2", "-reading", "3", "-decoding", "2", "-body-time", "5s", "-idle", "1m", "-host-conns", "4")
	if want := (rcvLimits{10, 2 << 20, 3, 2, 5 * time.Second, time.Minute, 4}); err != nil || l != want {
		t.Errorf("flags: %+v %v", l, err)
	}
	for _, bad := range [][]string{{"-max-items", "0"}, {"-reading", "2", "-decoding", "3"}, {"-max-output", "0"}, {"-body-time", "1ms"}, {"-host-conns", "0"}} {
		if _, err := parse(bad...); err == nil {
			t.Errorf("%v: want refused", bad)
		}
	}
}

// TestReceiveGRPCBodyTime: gRPC over HTTP/2, without TLS and with it, is held to the body time too.
func TestReceiveGRPCBodyTime(t *testing.T) {
	withLimitsT(t, func(l *rcvLimits) { l.BodyTime = 300 * time.Millisecond })
	dir := t.TempDir()
	if _, _, err := serverTLS(dir); err != nil {
		t.Fatal(err)
	}
	tc, err := rcvTLS(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var addrs []string
	for _, secure := range []bool{false, true} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addrs = append(addrs, map[bool]string{false: "http://", true: "https://"}[secure]+ln.Addr().String())
		if secure {
			ln = tls.NewListener(ln, tc)
		}
		go receiveServe(ctx, otlpCfgT, ln, nil, io.Discard)
	}
	for _, addr := range addrs {
		tr := &http.Transport{Protocols: new(http.Protocols), TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
		tr.Protocols.SetUnencryptedHTTP2(true)
		tr.Protocols.SetHTTP2(true)
		body, w := io.Pipe()
		req, _ := http.NewRequest("POST", addr+"/opentelemetry.proto.collector.trace.v1.TraceService/Export", body)
		req.Header.Set("Content-Type", "application/grpc")
		go w.Write([]byte{0, 0, 0, 0, 100, 1}) // a message of 100 bytes, of which one comes
		start := time.Now()
		resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		io.ReadAll(resp.Body)
		resp.Body.Close()
		status := cmp.Or(resp.Header.Get("Grpc-Status"), resp.Trailer.Get("Grpc-Status"))
		if took := time.Since(start); resp.ProtoMajor != 2 || status != "3" || took < 250*time.Millisecond || took > 3*time.Second {
			t.Errorf("%s: HTTP/%d, grpc-status %q (%s) after %v", addr, resp.ProtoMajor, status, resp.Header.Get("Grpc-Message"), took)
		}
		w.Close()
		tr.CloseIdleConnections()
	}
}
