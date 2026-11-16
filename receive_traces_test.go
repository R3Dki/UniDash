package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func hexT(s string) []byte  { b, _ := hex.DecodeString(s); return b }
func be64T(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }

func spansJSONT(t *testing.T, ss []traceSpan) string {
	t.Helper()
	ms := make([]rcvSpan, len(ss))
	for i, sp := range ss {
		ms[i] = rcvSpan{sp.Start, sp.Name, sp}
	}
	return jsonT(t, ms)
}

// printedSpansT reads the {"spans":[...]} messages a receiver printed.
func printedSpansT(t *testing.T, out string) []traceSpan {
	t.Helper()
	var ss []traceSpan
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var m struct{ Spans []rcvSpan }
		if err := json.Unmarshal([]byte(l), &m); err != nil || len(m.Spans) == 0 {
			t.Fatalf("printed %s (%v)", l, err)
		}
		for _, s := range m.Spans {
			s.traceSpan.Start, s.traceSpan.Name = s.Start, s.Name
			ss = append(ss, s.traceSpan)
		}
	}
	return ss
}

// wantDroppedT checks that err says one span of three was refused.
func wantDroppedT(t *testing.T, what string, err error) {
	t.Helper()
	var d *droppedSpans
	if !errors.As(err, &d) || d.n != 1 || d.of != 3 {
		t.Errorf("%s: want 1 of 3 spans refused, got %v", what, err)
	}
}

// ---- OTLP

const otlpTraceJSONT = `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}},
	{"key":"host.name","value":{"stringValue":"web1"}}]},
 "scopeSpans":[{"scope":{"name":"io.opentelemetry.http","version":"1.2","attributes":[{"key":"lib.mode","value":{"stringValue":"fast"}}]},"spans":[
  {"traceId":"5B8EFFF798038103D269B633813FC60C","spanId":"eee19b7ec3c1b174","name":"GET /cart","kind":2,"traceState":"rojo=00f067aa0ba902b7","flags":769,
   "startTimeUnixNano":"1700000000000000000","endTimeUnixNano":"1700000000250000000","droppedAttributesCount":3,
   "attributes":[{"key":"http.status_code","value":{"intValue":"500"}},
    {"key":"http","value":{"kvlistValue":{"values":[{"key":"route","value":{"stringValue":"/cart"}}]}}}],
   "status":{"code":2,"message":"boom"}},
  {"traceId":"5b8efff798038103d269b633813fc60c","spanId":"1111111111111111","parentSpanId":"eee19b7ec3c1b174","name":"SELECT",
   "kind":"SPAN_KIND_CLIENT","startTimeUnixNano":1700000000010000000,"endTimeUnixNano":"1700000000020000000",
   "events":[{"timeUnixNano":"1700000000015000000","name":"retry","attributes":[{"key":"n","value":{"intValue":"2"}}]}],
   "links":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","attributes":[{"key":"why","value":{"stringValue":"batch"}}]}],
   "status":{"code":"STATUS_CODE_OK"}},
  {"traceId":"00000000000000000000000000000000","spanId":"2222222222222222","name":"bad","startTimeUnixNano":"1","endTimeUnixNano":"2"}]}]}]}`

func otlpTraceProtoT() []byte {
	kvS := func(k, v string) []byte { return catT(pbStrT(1, k), pbLenT(2, pbStrT(1, v))) }
	kvI := func(k string, v int64) []byte { return catT(pbStrT(1, k), pbLenT(2, pbVarT(3, uint64(v)))) }
	trace := hexT("5b8efff798038103d269b633813fc60c")
	res := pbLenT(1, catT(pbLenT(1, kvS("service.name", "shop")), pbLenT(1, kvS("host.name", "web1"))))
	scope := pbLenT(1, catT(pbStrT(1, "io.opentelemetry.http"), pbStrT(2, "1.2"), pbLenT(3, kvS("lib.mode", "fast"))))
	s1 := pbLenT(2, catT(pbLenT(1, trace), pbLenT(2, hexT("eee19b7ec3c1b174")), pbStrT(3, "rojo=00f067aa0ba902b7"),
		binary.LittleEndian.AppendUint32(pbKeyT(16, 5), 769), pbStrT(5, "GET /cart"), pbVarT(6, 2),
		pbFixT(7, 1700000000000000000), pbFixT(8, 1700000000250000000), pbVarT(10, 3),
		pbLenT(9, kvI("http.status_code", 500)), pbLenT(9, catT(pbStrT(1, "http"), pbLenT(2, pbLenT(6, pbLenT(1, kvS("route", "/cart")))))),
		pbLenT(15, catT(pbStrT(2, "boom"), pbVarT(3, 2)))))
	s2 := pbLenT(2, catT(pbLenT(1, trace), pbLenT(2, hexT("1111111111111111")), pbLenT(4, hexT("eee19b7ec3c1b174")), pbStrT(5, "SELECT"),
		pbVarT(6, 3), pbFixT(7, 1700000000010000000), pbFixT(8, 1700000000020000000),
		pbLenT(11, catT(pbFixT(1, 1700000000015000000), pbStrT(2, "retry"), pbLenT(3, kvI("n", 2)))),
		pbLenT(13, catT(pbLenT(1, hexT("0102030405060708090a0b0c0d0e0f10")), pbLenT(2, hexT("0102030405060708")), pbLenT(4, kvS("why", "batch")))),
		pbLenT(15, pbVarT(3, 1))))
	s3 := pbLenT(2, catT(pbLenT(1, make([]byte, 16)), pbLenT(2, hexT("2222222222222222")), pbStrT(5, "bad"), pbFixT(7, 1), pbFixT(8, 2)))
	return pbLenT(1, catT(res, pbLenT(2, catT(scope, s1, s2, s3))))
}

func otlpTraceWantT() []traceSpan {
	res, scope := map[string]any{"service.name": "shop", "host.name": "web1"}, map[string]any{"lib.mode": "fast"}
	return []traceSpan{
		{TraceID: "5b8efff798038103d269b633813fc60c", SpanID: "eee19b7ec3c1b174", TraceState: "rojo=00f067aa0ba902b7", Flags: 769,
			Start: 1700000000000000000, Name: "GET /cart", Dur: 250000000, Kind: "server", Status: "error", StatusMsg: "boom",
			Scope: "io.opentelemetry.http", ScopeVer: "1.2", ScopeAttrs: scope,
			Attrs: map[string]any{"http.status_code": 500.0, "http.route": "/cart"}, Resource: res},
		{TraceID: "5b8efff798038103d269b633813fc60c", SpanID: "1111111111111111", ParentID: "eee19b7ec3c1b174", Start: 1700000000010000000,
			Name: "SELECT", Dur: 10000000, Kind: "client", Status: "ok", Scope: "io.opentelemetry.http", ScopeVer: "1.2", ScopeAttrs: scope, Resource: res,
			Events: []spanEvent{{T: 1700000000015000000, Name: "retry", Attrs: map[string]any{"n": 2.0}}},
			Links:  []spanLink{{TraceID: "0102030405060708090a0b0c0d0e0f10", SpanID: "0102030405060708", Attrs: map[string]any{"why": "batch"}}}},
	}
}

func TestReceiveOTLPTraces(t *testing.T) {
	for _, tt := range []struct {
		name  string
		body  []byte
		proto bool
	}{{"json", []byte(otlpTraceJSONT), false}, {"protobuf", otlpTraceProtoT(), true}} {
		got, err := otlpTraces(tt.body, tt.proto)
		wantDroppedT(t, tt.name, err)
		if g, w := spansJSONT(t, got), spansJSONT(t, otlpTraceWantT()); g != w {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, g, w)
		}
	}
	if _, err := otlpTraces([]byte{0x0a, 0x05, 1}, true); err == nil {
		t.Error("truncated protobuf: want an error")
	}
	// base64 ids, as protojson writes bytes; an all-zero parent is a root
	got, err := otlpTraces([]byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"W47/95gDgQPSabYzgT/GDA==","spanId":"7uGbfsPBsXQ=",
		"parentSpanId":"0000000000000000","startTimeUnixNano":"5","endTimeUnixNano":"5"}]}]}]}`), false)
	if err != nil || len(got) != 1 || got[0].TraceID != "5b8efff798038103d269b633813fc60c" || got[0].SpanID != "eee19b7ec3c1b174" || got[0].ParentID != "" {
		t.Errorf("base64 ids: %+v %v", got, err)
	}
}

// ---- Zipkin

const zipkinV2T = `[
 {"traceId":"463ac35c9f6413ad","id":"a2fb4a1d1a96d312","name":"get /api","kind":"CLIENT","timestamp":1700000000000000,"duration":20000,
  "localEndpoint":{"serviceName":"frontend","ipv4":"10.0.0.1"},"remoteEndpoint":{"serviceName":"backend","ipv4":"10.0.0.2","port":8080},
  "tags":{"http.method":"GET","otel.scope.name":"brave"},"annotations":[{"timestamp":1700000000001000,"value":"wire send"}]},
 {"traceId":"463ac35c9f6413ad","id":"a2fb4a1d1a96d312","name":"get /api","kind":"SERVER","shared":true,"timestamp":1700000000002000,
  "duration":15000,"localEndpoint":{"serviceName":"backend","ipv4":"10.0.0.2","port":8080},"tags":{"error":"db down"}},
 {"traceId":"463ac35c9f6413ad","parentId":"a2fb4a1d1a96d312","id":"b3fb4a1d1a96d313","name":"query","timestamp":1700000000003000,
  "duration":5000,"localEndpoint":{"serviceName":"backend"}},
 {"traceId":"463ac35c9f6413ad","id":"c3fb4a1d1a96d314","name":"no time"}]`

func zipkinProtoT() []byte {
	ep := func(svc string, ip []byte, port uint64) []byte {
		b := catT(pbStrT(1, svc), pbLenT(2, ip))
		if port != 0 {
			b = catT(b, pbVarT(4, port))
		}
		return b
	}
	tag := func(k, v string) []byte { return pbLenT(11, catT(pbStrT(1, k), pbStrT(2, v))) }
	trace, id := pbLenT(1, hexT("463ac35c9f6413ad")), hexT("a2fb4a1d1a96d312")
	z1 := pbLenT(1, catT(trace, pbLenT(3, id), pbVarT(4, 1), pbStrT(5, "get /api"), pbFixT(6, 1700000000000000), pbVarT(7, 20000),
		pbLenT(8, ep("frontend", []byte{10, 0, 0, 1}, 0)), pbLenT(9, ep("backend", []byte{10, 0, 0, 2}, 8080)),
		pbLenT(10, catT(pbFixT(1, 1700000000001000), pbStrT(2, "wire send"))), tag("http.method", "GET"), tag("otel.scope.name", "brave")))
	z2 := pbLenT(1, catT(trace, pbLenT(3, id), pbVarT(4, 2), pbStrT(5, "get /api"), pbFixT(6, 1700000000002000), pbVarT(7, 15000),
		pbLenT(8, ep("backend", []byte{10, 0, 0, 2}, 8080)), tag("error", "db down"), pbVarT(13, 1)))
	z3 := pbLenT(1, catT(trace, pbLenT(2, id), pbLenT(3, hexT("b3fb4a1d1a96d313")), pbStrT(5, "query"), pbFixT(6, 1700000000003000),
		pbVarT(7, 5000), pbLenT(8, pbStrT(1, "backend"))))
	z4 := pbLenT(1, catT(trace, pbLenT(3, hexT("c3fb4a1d1a96d314")), pbStrT(5, "no time")))
	return catT(z1, z2, z3, z4)
}

func sharedIDT(trace, id string) string {
	h := fnv.New64a()
	h.Write([]byte(trace + id))
	return fmt.Sprintf("%016x", h.Sum64())
}

func zipkinWantT() []traceSpan {
	trace := "0000000000000000463ac35c9f6413ad"
	moved := sharedIDT(trace, "a2fb4a1d1a96d312")
	backend := map[string]any{"service.name": "backend"}
	return []traceSpan{
		{TraceID: trace, SpanID: "a2fb4a1d1a96d312", Start: 1700000000000000000, Name: "get /api", Dur: 20000000, Kind: "client", Scope: "brave",
			Attrs: map[string]any{"http.method": "GET", "network.local.address": "10.0.0.1", "peer.service": "backend",
				"network.peer.address": "10.0.0.2", "network.peer.port": 8080.0},
			Resource: map[string]any{"service.name": "frontend"}, Events: []spanEvent{{T: 1700000000001000000, Name: "wire send"}}},
		{TraceID: trace, SpanID: moved, ParentID: "a2fb4a1d1a96d312", Start: 1700000000002000000, Name: "get /api", Dur: 15000000,
			Kind: "server", Status: "error", StatusMsg: "db down", Resource: backend,
			Attrs: map[string]any{"network.local.address": "10.0.0.2", "network.local.port": 8080.0}},
		{TraceID: trace, SpanID: "b3fb4a1d1a96d313", ParentID: moved, Start: 1700000000003000000, Name: "query", Dur: 5000000, Resource: backend},
	}
}

const zipkinV1T = `[
 {"traceId":"463ac35c9f6413ad48485a3953bb6124","id":"48485a3953bb6124","name":"get","timestamp":1700000000000000,"duration":30000,
  "annotations":[{"timestamp":1700000000000000,"value":"cs","endpoint":{"serviceName":"web","ipv4":"10.0.0.1"}},
   {"timestamp":1700000000030000,"value":"cr","endpoint":{"serviceName":"web","ipv4":"10.0.0.1"}},
   {"timestamp":1700000000010000,"value":"cache miss","endpoint":{"serviceName":"web","ipv4":"10.0.0.1"}}],
  "binaryAnnotations":[{"key":"http.path","value":"/a","endpoint":{"serviceName":"web"}},
   {"key":"sa","value":true,"endpoint":{"serviceName":"db","ipv4":"10.0.0.3","port":5432}},{"key":"retries","value":2}]},
 {"traceId":"463ac35c9f6413ad48485a3953bb6124","id":"48485a3953bb6124","name":"get",
  "annotations":[{"timestamp":1700000000005000,"value":"sr","endpoint":{"serviceName":"api"}},
   {"timestamp":1700000000025000,"value":"ss","endpoint":{"serviceName":"api"}}]}]`

func TestReceiveZipkin(t *testing.T) {
	for _, tt := range []struct {
		name, ctype string
		body        []byte
	}{{"v2 json", "application/json", []byte(zipkinV2T)}, {"v2 protobuf", "application/x-protobuf", zipkinProtoT()}} {
		got, err := zipkinSpans(tt.body, tt.ctype)
		var d *droppedSpans
		if !errors.As(err, &d) || d.n != 1 || d.of != 4 {
			t.Errorf("%s: want 1 of 4 spans refused (no timestamp), got %v", tt.name, err)
		}
		if g, w := spansJSONT(t, got), spansJSONT(t, zipkinWantT()); g != w {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, g, w)
		}
	}

	trace := "463ac35c9f6413ad48485a3953bb6124"
	want := []traceSpan{
		{TraceID: trace, SpanID: "48485a3953bb6124", Start: 1700000000000000000, Name: "get", Dur: 30000000, Kind: "client",
			Attrs: map[string]any{"network.local.address": "10.0.0.1", "http.path": "/a", "retries": "2", "peer.service": "db",
				"network.peer.address": "10.0.0.3", "network.peer.port": 5432.0},
			Resource: map[string]any{"service.name": "web"}, Events: []spanEvent{{T: 1700000000010000000, Name: "cache miss"}}},
		{TraceID: trace, SpanID: sharedIDT(trace, "48485a3953bb6124"), ParentID: "48485a3953bb6124", Start: 1700000000005000000,
			Name: "get", Dur: 20000000, Kind: "server", Resource: map[string]any{"service.name": "api"}},
	}
	got, err := zipkinSpans([]byte(zipkinV1T), "application/json")
	if err != nil {
		t.Fatal(err)
	}
	if g, w := spansJSONT(t, got), spansJSONT(t, want); g != w {
		t.Errorf("v1:\n got %s\nwant %s", g, w)
	}
	for _, bad := range []struct{ body, ctype string }{{"{", "application/json"}, {"\x0a\x05", "application/x-protobuf"}, {"x", "application/x-thrift"}} {
		if _, err := zipkinSpans([]byte(bad.body), bad.ctype); err == nil {
			t.Errorf("%q as %s: want an error", bad.body, bad.ctype)
		}
	}
}

// ---- Thrift and Jaeger

type (
	thFT struct { // a struct's field: id, binary protocol type, value
		id int16
		t  byte
		v  any
	}
	thLT struct { // a list: element type, values
		t  byte
		vs []any
	}
)

var thCompactIDsT = map[byte]byte{thBool: 1, thByte: 3, thI16: 4, thI32: 5, thI64: 6, thDouble: 7, thString: 8, thList: 9, thSet: 10, thMap: 11, thStruct: 12}

// thEncT encodes v, of binary protocol type t, in Thrift's binary or compact protocol.
func thEncT(compact bool, t byte, v any) []byte {
	var out []byte
	switch t {
	case thBool: // compact's false is 2, as Java writes it
		if v.(bool) {
			return []byte{1}
		}
		if compact {
			return []byte{2}
		}
		return []byte{0}
	case thI16, thI32, thI64:
		n := v.(int64)
		if compact {
			return binary.AppendUvarint(nil, uint64(n<<1^n>>63))
		}
		return be64T(uint64(n))[8-map[byte]int{thI16: 2, thI32: 4, thI64: 8}[t]:]
	case thDouble:
		if compact {
			return binary.LittleEndian.AppendUint64(nil, math.Float64bits(v.(float64)))
		}
		return be64T(math.Float64bits(v.(float64)))
	case thString:
		s := v.(string)
		if compact {
			return append(binary.AppendUvarint(nil, uint64(len(s))), s...)
		}
		return append(binary.BigEndian.AppendUint32(nil, uint32(len(s))), s...)
	case thList:
		l := v.(thLT)
		switch {
		case !compact:
			out = binary.BigEndian.AppendUint32([]byte{l.t}, uint32(len(l.vs)))
		case len(l.vs) < 15:
			out = []byte{byte(len(l.vs))<<4 | thCompactIDsT[l.t]}
		default:
			out = binary.AppendUvarint([]byte{0xf0 | thCompactIDsT[l.t]}, uint64(len(l.vs)))
		}
		for _, x := range l.vs {
			out = append(out, thEncT(compact, l.t, x)...)
		}
	case thStruct:
		var last int16
		for _, f := range v.([]thFT) {
			if !compact {
				out = binary.BigEndian.AppendUint16(append(out, f.t), uint16(f.id))
				out = append(out, thEncT(compact, f.t, f.v)...)
				continue
			}
			ct := thCompactIDsT[f.t]
			if f.t == thBool && !f.v.(bool) {
				ct = 2
			}
			if d := f.id - last; d > 0 && d <= 15 {
				out = append(out, byte(d)<<4|ct)
			} else {
				out = binary.AppendUvarint(append(out, ct), uint64(int64(f.id)<<1^int64(f.id)>>63))
			}
			last = f.id
			if f.t != thBool {
				out = append(out, thEncT(compact, f.t, f.v)...)
			}
		}
		out = append(out, 0)
	}
	return out
}

func jaegerBatchT() []thFT {
	tag := func(k string, typ int64, id int16, t byte, v any) any {
		return []thFT{{1, thString, k}, {2, thI32, typ}, {id, t, v}}
	}
	tagS := func(k, v string) any { return tag(k, 0, 3, thString, v) }
	structs := func(vs ...any) thLT { return thLT{thStruct, vs} }
	const hi, lo = int64(0x0102030405060708), int64(-0x1122334455667788)
	a := []thFT{{1, thI64, lo}, {2, thI64, hi}, {3, thI64, int64(0xa1)}, {4, thI64, int64(0)}, {5, thString, "HTTP GET"},
		{7, thI32, int64(1)}, {8, thI64, int64(1700000000000000)}, {9, thI64, int64(1000)},
		{10, thList, structs(tagS("span.kind", "server"), tag("error", 2, 5, thBool, true), tag("http.status_code", 3, 6, thI64, int64(500)),
			tag("ratio", 1, 4, thDouble, 0.25), tag("blob", 4, 7, thString, "hi"), tag("cached", 2, 5, thBool, false))},
		{11, thList, structs([]thFT{{1, thI64, int64(1700000000000500)}, {2, thList, structs(tagS("event", "error"), tagS("message", "boom"))}})},
		{100, thString, "a field from the future"}}
	b := []thFT{{1, thI64, lo}, {2, thI64, hi}, {3, thI64, int64(-2)}, {4, thI64, int64(0)}, {5, thString, "db"},
		{6, thList, structs([]thFT{{1, thI32, int64(0)}, {2, thI64, lo}, {3, thI64, hi}, {4, thI64, int64(0xa1)}},
			[]thFT{{1, thI32, int64(1)}, {2, thI64, int64(0x99)}, {3, thI64, int64(0)}, {4, thI64, int64(0xc3)}})},
		{9, thI64, int64(500)}, {8, thI64, int64(1700000000000100)}, // out of order: compact's long field form
		{10, thList, structs(tagS("span.kind", "client"), tagS("otel.status_code", "OK"), tagS("db.system", "postgresql"), tagS("otel.scope.name", "pgx"),
			tagS("w3c.tracestate", "rojo=1"))}}
	bad := []thFT{{3, thI64, int64(5)}, {8, thI64, int64(1)}}
	proc := []thFT{{1, thString, "checkout"}, {2, thList, structs(tagS("hostname", "box1"), tagS("jaeger.version", "Go-2.30.0"))}}
	return []thFT{{1, thStruct, proc}, {2, thList, structs(a, b, bad)}, {3, thI64, int64(7)}}
}

func jaegerWantT() []traceSpan {
	trace := "0102030405060708eeddccbbaa998878"
	res := map[string]any{"service.name": "checkout", "hostname": "box1", "jaeger.version": "Go-2.30.0"}
	return []traceSpan{
		{TraceID: trace, SpanID: "00000000000000a1", Flags: 1, Name: "HTTP GET", Start: 1700000000000000000, Dur: 1000000, Kind: "server", Status: "error",
			Attrs: map[string]any{"http.status_code": 500.0, "ratio": 0.25, "blob": "aGk=", "cached": false}, Resource: res,
			Events: []spanEvent{{T: 1700000000000500000, Name: "error", Attrs: map[string]any{"message": "boom"}}}},
		{TraceID: trace, SpanID: "fffffffffffffffe", ParentID: "00000000000000a1", Name: "db", Start: 1700000000000100000, Dur: 500000,
			Kind: "client", Status: "ok", Scope: "pgx", TraceState: "rojo=1", Attrs: map[string]any{"db.system": "postgresql"}, Resource: res,
			Links: []spanLink{{TraceID: "00000000000000000000000000000099", SpanID: "00000000000000c3"}}},
	}
}

// jaegerAgentT is an Agent.emitBatch call, as clients send it over UDP.
func jaegerAgentT(compact bool) []byte {
	args := thEncT(compact, thStruct, []thFT{{1, thStruct, jaegerBatchT()}})
	if compact { // protocol id, version 1 and type oneway, sequence id, name
		return catT([]byte{0x82, 4<<5 | 1, 9}, thEncT(true, thString, "emitBatch"), args)
	}
	return catT(binary.BigEndian.AppendUint32(nil, 0x80010004), thEncT(false, thString, "emitBatch"), binary.BigEndian.AppendUint32(nil, 9), args)
}

func jaegerProtoT() []byte {
	kvS := func(k, v string) []byte { return catT(pbStrT(1, k), pbStrT(3, v)) }
	kv := func(k string, typ uint64, v []byte) []byte { return catT(pbStrT(1, k), pbVarT(2, typ), v) }
	ts := func(us int64) []byte { return catT(pbVarT(1, uint64(us/1e6)), pbVarT(2, uint64(us%1e6*1000))) }
	trace := catT(be64T(0x0102030405060708), be64T(0xeeddccbbaa998878))
	a := pbLenT(1, catT(pbLenT(1, trace), pbLenT(2, be64T(0xa1)), pbStrT(3, "HTTP GET"), pbVarT(5, 1), pbLenT(6, ts(1700000000000000)), pbLenT(7, ts(1000)),
		pbLenT(8, kvS("span.kind", "server")), pbLenT(8, kv("error", 1, pbVarT(4, 1))), pbLenT(8, kv("http.status_code", 2, pbVarT(5, 500))),
		pbLenT(8, kv("ratio", 3, pbFixT(6, math.Float64bits(0.25)))), pbLenT(8, kv("blob", 4, pbStrT(7, "hi"))), pbLenT(8, kv("cached", 1, nil)),
		pbLenT(9, catT(pbLenT(1, ts(1700000000000500)), pbLenT(2, kvS("event", "error")), pbLenT(2, kvS("message", "boom"))))))
	b := pbLenT(1, catT(pbLenT(4, catT(pbLenT(1, trace), pbLenT(2, be64T(0xa1)))), // a reference before the trace id
		pbLenT(1, trace), pbLenT(2, be64T(0xfffffffffffffffe)), pbStrT(3, "db"),
		pbLenT(4, catT(pbLenT(1, catT(be64T(0), be64T(0x99))), pbLenT(2, be64T(0xc3)), pbVarT(3, 1))),
		pbLenT(6, ts(1700000000000100)), pbLenT(7, ts(500)),
		pbLenT(8, kvS("span.kind", "client")), pbLenT(8, kvS("otel.status_code", "OK")), pbLenT(8, kvS("db.system", "postgresql")),
		pbLenT(8, kvS("otel.scope.name", "pgx")), pbLenT(8, kvS("w3c.tracestate", "rojo=1")), pbLenT(10, pbStrT(1, "checkout-db"))))
	bad := pbLenT(1, catT(pbLenT(1, make([]byte, 16)), pbLenT(2, be64T(5)), pbLenT(6, ts(1))))
	proc := pbLenT(2, catT(pbStrT(1, "checkout"), pbLenT(2, kvS("hostname", "box1")), pbLenT(2, kvS("jaeger.version", "Go-2.30.0"))))
	return pbLenT(1, catT(a, b, bad, proc))
}

func TestReceiveJaeger(t *testing.T) {
	want := spansJSONT(t, jaegerWantT())
	for _, tt := range []struct {
		name   string
		decode func() ([]traceSpan, error)
	}{
		{"http binary", func() ([]traceSpan, error) { return jaegerThriftSpans(thEncT(false, thStruct, jaegerBatchT())) }},
		{"agent compact", func() ([]traceSpan, error) { return jaegerAgentSpans(jaegerAgentT(true), true) }},
		{"agent binary", func() ([]traceSpan, error) { return jaegerAgentSpans(jaegerAgentT(false), false) }},
	} {
		got, err := tt.decode()
		wantDroppedT(t, tt.name, err)
		if g := spansJSONT(t, got); g != want {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, g, want)
		}
	}

	got, err := jaegerProtoSpans(jaegerProtoT())
	wantDroppedT(t, "protobuf", err)
	w := jaegerWantT()
	w[1].Resource = map[string]any{"service.name": "checkout-db"} // its own process
	if g, w := spansJSONT(t, got), spansJSONT(t, w); g != w {
		t.Errorf("protobuf:\n got %s\nwant %s", g, w)
	}

	zipkinCall := catT([]byte{0x82, 4<<5 | 1, 1}, thEncT(true, thString, "emitZipkinBatch"), []byte{0})
	if _, err := jaegerAgentSpans(zipkinCall, true); err == nil || !strings.Contains(err.Error(), "emitZipkinBatch") {
		t.Errorf("emitZipkinBatch: %v", err)
	}
	pkt := jaegerAgentT(true)
	for _, bad := range [][]byte{nil, {0x82}, pkt[:len(pkt)/2], jaegerAgentT(false)} {
		if _, err := jaegerAgentSpans(bad, true); err == nil {
			t.Errorf("%x: want an error", bad)
		}
	}
}

func TestThrift(t *testing.T) {
	// a list claiming more elements than there are bytes, in both protocols
	for _, tt := range []struct {
		b       []byte
		compact bool
	}{{[]byte{thList, 0, 1, thI64, 0x7f, 0xff, 0xff, 0xff}, false}, {[]byte{0x19, 0xf6, 0xff, 0xff, 0xff, 0xff, 0x0f}, true}} {
		r := thriftReader{b: tt.b, compact: tt.compact}
		if _, err := r.structure(); err == nil {
			t.Errorf("%x (compact %v): want an error", tt.b, tt.compact)
		}
	}
	deep := []thFT{{1, thString, "x"}}
	for range 40 {
		deep = []thFT{{1, thStruct, deep}}
	}
	for _, compact := range []bool{false, true} {
		r := thriftReader{b: thEncT(compact, thStruct, deep), compact: compact}
		if _, err := r.structure(); err == nil {
			t.Errorf("deep nesting (compact %v): want an error", compact)
		}
	}
	// a long list (compact's size after the header) and bools in a list
	long := make([]any, 20)
	for i := range long {
		long[i] = int64(i - 10)
	}
	for _, compact := range []bool{false, true} {
		b := thEncT(compact, thStruct, []thFT{{1, thList, thLT{thI32, long}}, {2, thList, thLT{thBool, []any{true, false}}}})
		r := thriftReader{b: b, compact: compact}
		s, err := r.structure()
		if err != nil || jsonT(t, s[1]) != jsonT(t, long) || jsonT(t, s[2]) != `[true,false]` {
			t.Errorf("compact %v: %v %v", compact, s, err)
		}
	}
	r := thriftReader{b: []byte{0x1b, 0x01, 0x85, 0x01, 'a', 0x02, 0}, compact: true} // map<string,i32>{"a": 1}
	if s, err := r.structure(); err != nil || jsonT(t, s[1]) != `["YQ==",1]` {
		t.Errorf("compact map: %v %v", s, err)
	}
}

// ---- gRPC and the receivers on real sockets

// serveTracesT runs a receiver on random ports: HTTP, gRPC and Jaeger's UDP ports, until the test ends.
func serveTracesT(t *testing.T, c rcvConfig) (httpAddr, grpcAddr string, udp [2]net.Addr, out *rcvSyncBufT) {
	t.Helper()
	listen := func() net.Listener {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return ln
	}
	ln, g := listen(), listen()
	c.more = []net.Listener{g}
	if c.kind == "jaeger" {
		for i := range c.jaegerUDP {
			pc, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			c.jaegerUDP[i], udp[i] = pc, pc.LocalAddr()
		}
	}
	out = &rcvSyncBufT{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- receiveServe(ctx, c, ln, nil, out) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("receiveServe: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("receiveServe didn't stop")
		}
	})
	return ln.Addr().String(), g.Addr().String(), udp, out
}

// grpcCallT makes a unary gRPC call over HTTP/2, without TLS unless addr starts with https://, compressing the
// message when enc says so, and gives the grpc-status and the reply's message.
func grpcCallT(t *testing.T, addr, method, key, enc string, msg []byte) (string, []byte) {
	t.Helper()
	tr := &http.Transport{Protocols: new(http.Protocols), TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	tr.Protocols.SetUnencryptedHTTP2(true)
	tr.Protocols.SetHTTP2(true)
	defer tr.CloseIdleConnections()
	if !strings.HasPrefix(addr, "https://") {
		addr = "http://" + addr
	}
	flag := byte(0)
	if enc != "" {
		flag = 1
		if enc == "gzip" {
			msg = gzipT(msg)
		}
	}
	req, _ := http.NewRequest("POST", addr+method, bytes.NewReader(catT(binary.BigEndian.AppendUint32([]byte{flag}, uint32(len(msg))), msg)))
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	if enc != "" {
		req.Header.Set("Grpc-Encoding", enc)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.ProtoMajor != 2 || resp.Header.Get("Content-Type") != "application/grpc" {
		t.Errorf("%s: HTTP/%d, %s", method, resp.ProtoMajor, resp.Header.Get("Content-Type"))
	}
	status := resp.Header.Get("Grpc-Status") // a trailers-only reply
	if status == "" {
		status = resp.Trailer.Get("Grpc-Status")
	}
	if len(b) < 5 || int(binary.BigEndian.Uint32(b[1:])) != len(b)-5 {
		return status, nil
	}
	return status, b[5:]
}

func TestReceiveOTLPTracesServe(t *testing.T) {
	c := otlpCfgT
	c.key = "k"
	httpAddr, grpcAddr, _, out := serveTracesT(t, c)
	const traces, logs = "/opentelemetry.proto.collector.trace.v1.TraceService/Export", "/opentelemetry.proto.collector.logs.v1.LogsService/Export"

	status, reply := grpcCallT(t, grpcAddr, traces, "k", "gzip", otlpTraceProtoT())
	var rejected uint64
	rcvPB(reply, func(num int, _ uint64, b []byte) error {
		return rcvPB(b, func(num int, v uint64, _ []byte) error {
			if num == 1 {
				rejected = v
			}
			return nil
		})
	})
	if status != "0" || rejected != 1 {
		t.Errorf("traces over gRPC: status %q, %d rejected (%x)", status, rejected, reply)
	}
	if status, _ := grpcCallT(t, httpAddr, logs, "k", "", otlpProtoT()); status != "0" { // either port takes either
		t.Errorf("logs over gRPC: status %q", status)
	}
	for _, tt := range []struct {
		name, key, enc string
		msg            []byte
		want           string
	}{{"no key", "", "", otlpTraceProtoT(), "16"}, {"wrong key", "nope", "", otlpTraceProtoT(), "16"},
		{"bad message", "k", "", []byte{0x0a, 0x05, 1}, "3"}, {"zstd", "k", "zstd", otlpTraceProtoT(), "12"}} {
		if status, _ := grpcCallT(t, grpcAddr, traces, tt.key, tt.enc, tt.msg); status != tt.want {
			t.Errorf("%s: status %q, want %s", tt.name, status, tt.want)
		}
	}

	req, _ := http.NewRequest("POST", "http://"+httpAddr+"/v1/traces", strings.NewReader(otlpTraceJSONT))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer k")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"rejectedSpans":"1"`) {
		t.Errorf("traces over HTTP: %d %s", resp.StatusCode, b)
	}

	waitForT(t, "three messages", func() bool { return strings.Count(out.String(), "\n") >= 3 })
	msgs := strings.Split(strings.TrimSpace(out.String()), "\n")
	var spans, lines string
	for _, m := range msgs {
		if strings.HasPrefix(m, `{"lines":`) {
			lines = m
		} else {
			spans += m + "\n"
		}
	}
	want := spansJSONT(t, otlpTraceWantT())
	if got := printedSpansT(t, spans); spansJSONT(t, got) != spansJSONT(t, append(otlpTraceWantT(), otlpTraceWantT()...)) {
		t.Errorf("printed spans:\n%s\nwant twice %s", spans, want)
	}
	if !strings.Contains(lines, `"payment failed"`) {
		t.Errorf("printed lines %s", lines)
	}
}

func TestReceiveGRPCTLS(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := serverTLS(dir); err != nil {
		t.Fatal(err)
	}
	tc, err := rcvTLS(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go receiveServe(ctx, otlpCfgT, tls.NewListener(ln, tc), nil, io.Discard)
	if status, _ := grpcCallT(t, "https://"+ln.Addr().String(), "/opentelemetry.proto.collector.trace.v1.TraceService/Export", "", "", otlpTraceProtoT()); status != "0" {
		t.Errorf("over TLS: status %q", status)
	}
}

func TestReceiveZipkinServe(t *testing.T) {
	c := rcvConfig{kind: "zipkin", key: "k"}
	httpAddr, _, _, out := serveTracesT(t, c)
	post := func(path, ctype, enc string, body []byte, auth bool) int {
		req, _ := http.NewRequest("POST", "http://"+httpAddr+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", ctype)
		if enc != "" {
			req.Header.Set("Content-Encoding", enc)
		}
		if auth {
			req.SetBasicAuth("zipkin", "k")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post("/api/v2/spans", "application/json", "", []byte(zipkinV2T), false); code != 401 {
		t.Errorf("no key: %d", code)
	}
	if code := post("/api/v2/spans", "application/json", "gzip", gzipT([]byte(zipkinV2T)), true); code != 202 {
		t.Errorf("v2 json: %d", code)
	}
	if code := post("/api/v2/spans", "application/x-protobuf", "", zipkinProtoT(), true); code != 202 {
		t.Errorf("v2 protobuf: %d", code)
	}
	if code := post("/api/v1/spans", "application/json", "", []byte(zipkinV1T), true); code != 202 {
		t.Errorf("v1 json: %d", code)
	}
	if code := post("/api/v2/spans", "application/json", "", []byte("["), true); code != 400 {
		t.Errorf("bad json: %d", code)
	}
	waitForT(t, "three messages", func() bool { return strings.Count(out.String(), "\n") >= 3 })
	if got := printedSpansT(t, out.String()); len(got) != 8 {
		t.Errorf("printed %d spans, want 8:\n%s", len(got), out)
	}
}

func TestReceiveJaegerServe(t *testing.T) {
	c := rcvConfig{kind: "jaeger", key: "k"}
	httpAddr, grpcAddr, udp, out := serveTracesT(t, c)
	for i, compact := range []bool{true, false} {
		conn, err := net.Dial("udp", udp[i].String())
		if err != nil {
			t.Fatal(err)
		}
		conn.Write(jaegerAgentT(compact))
		conn.Close()
	}
	req, _ := http.NewRequest("POST", "http://"+httpAddr+"/api/traces", bytes.NewReader(thEncT(false, thStruct, jaegerBatchT())))
	req.Header.Set("Content-Type", "application/x-thrift")
	req.SetBasicAuth("jaeger", "k")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 202 {
		t.Fatalf("thrift over HTTP: %v %v", resp, err)
	}
	resp.Body.Close()
	if status, _ := grpcCallT(t, grpcAddr, "/jaeger.api_v2.CollectorService/PostSpans", "k", "", jaegerProtoT()); status != "0" {
		t.Errorf("PostSpans: status %q", status)
	}
	if status, _ := grpcCallT(t, grpcAddr, "/jaeger.api_v2.CollectorService/PostSpans", "", "", jaegerProtoT()); status != "16" {
		t.Errorf("PostSpans without the key: status %q", status)
	}
	waitForT(t, "four messages", func() bool { return strings.Count(out.String(), "\n") >= 4 })
	got := printedSpansT(t, out.String())
	if len(got) != 8 {
		t.Fatalf("printed %d spans, want 8:\n%s", len(got), out)
	}
	for _, sp := range got {
		if sp.Start != 1700000000000000000 && sp.Start != 1700000000000100000 || sp.TraceID != "0102030405060708eeddccbbaa998878" {
			t.Errorf("printed %+v", sp)
		}
	}
}

func TestReceiveBusyPorts(t *testing.T) {
	busyTCP, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busyTCP.Close()
	busyUDP, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busyUDP.Close()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	c := rcvConfig{kind: "jaeger"}
	c.openMore(map[string]string{"grpc": busyTCP.Addr().String(), "compact": busyUDP.LocalAddr().String(), "binary": "127.0.0.1:0"}, nil)
	if len(c.more) != 0 || c.jaegerUDP[0] != nil || c.jaegerUDP[1] == nil {
		t.Errorf("opened %v %v", c.more, c.jaegerUDP)
	}
	c.jaegerUDP[1].Close()
	for _, want := range []string{"port " + busyTCP.Addr().String() + " (-grpc) can't be used", "port " + busyUDP.LocalAddr().String() + " (-compact)", "Set it to off"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("logged %q, want %q in it", logged.String(), want)
		}
	}
	logged.Reset()
	c = rcvConfig{kind: "otlp"}
	if c.openMore(map[string]string{"grpc": "off"}, nil); len(c.more) != 0 || logged.Len() != 0 {
		t.Errorf("off: %v, logged %q", c.more, logged.String())
	}
}

func TestSpanCaps(t *testing.T) {
	big := func(n int) map[string]any {
		m := map[string]any{}
		for i := range n {
			m[fmt.Sprintf("k%03d", i)] = strings.Repeat("v", 32<<10)
		}
		return m
	}
	shared := big(200)
	base := traceSpan{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcdef", Start: 1, Name: "ok", Resource: map[string]any{"service.name": "a"}}
	small := base
	huge := base
	huge.Name = strings.Repeat("é", 20<<10) // 40 KB, cut between characters
	huge.Attrs = map[string]any{"long": strings.Repeat("x", 100<<10), "list": make([]any, 300)}
	huge.Resource = shared
	for range 200 {
		huge.Events = append(huge.Events, spanEvent{T: 1, Name: "e", Attrs: map[string]any{"a": 1.0}})
		huge.Links = append(huge.Links, spanLink{TraceID: base.TraceID, SpanID: base.SpanID})
	}
	got, err := spansChecked([]traceSpan{small, huge})
	var d *droppedSpans
	if !errors.As(err, &d) || d.n != 0 || d.cut != 1 || !strings.Contains(err.Error(), "1 spans cut to fit") {
		t.Fatalf("want one span cut, got %v", err)
	}
	if len(got) != 2 || fmt.Sprintf("%p", got[0].Resource) != fmt.Sprintf("%p", small.Resource) {
		t.Error("a span within the caps should be left as it is")
	}
	h := got[1]
	if len(h.Name) > spanMaxValue+3 || !strings.HasSuffix(h.Name, "…") || !utf8.ValidString(h.Name) {
		t.Errorf("name cut to %d bytes, valid %v", len(h.Name), utf8.ValidString(h.Name))
	}
	if s, _ := h.Attrs["long"].(string); len(s) != spanMaxValue+len("…") {
		t.Errorf("long value cut to %d bytes", len(s))
	}
	if l, _ := h.Attrs["list"].([]any); len(l) != spanMaxItems {
		t.Errorf("list cut to %d", len(l))
	}
	if len(h.Resource) > spanMaxItems || len(shared) != 200 {
		t.Errorf("resource cut to %d, shared one changed to %d", len(h.Resource), len(shared))
	}
	if len(h.Events) > spanMaxItems || len(h.Links) > spanMaxItems {
		t.Errorf("%d events, %d links", len(h.Events), len(h.Links))
	}
	b, _ := json.Marshal(rcvSpan{h.Start, h.Name, h})
	if len(b) > spanMaxBytes+64<<10 {
		t.Errorf("a cut span is %d bytes of JSON", len(b))
	}
}
