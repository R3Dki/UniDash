package unidash

import (
	"reflect"
	"testing"
)

func TestSpanEntry(t *testing.T) {
	sp := &traceSpan{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcdef", ParentID: "fedcba9876543210",
		TraceState: "vendor=x", Flags: 1, Start: 1_800_000_000_000_000_000, Name: "GET /api", Dur: 1500, Kind: "server",
		Status: "error", StatusMsg: "boom", ScopeAttrs: map[string]any{"lib.mode": "fast"},
		Attrs: map[string]any{"http.status_code": 500.0, "retry": true}, Resource: map[string]any{"service.name": "api"},
		Events: []spanEvent{{T: 1_800_000_000_000_000_100, Name: "exception", Attrs: map[string]any{"exception.type": "E"}}},
		Links:  []spanLink{{TraceID: "ffffffffffffffffffffffffffffffff", SpanID: "1111111111111111"}}}
	if err := sp.check(); err != nil {
		t.Fatal(err)
	}
	e, err := sp.entry()
	if err != nil || e.ts != sp.Start || e.line != "GET /api" {
		t.Fatalf("entry: %+v %v", e, err)
	}
	back, err := spanOf(&e)
	if err != nil || !reflect.DeepEqual(back, sp) || back.service() != "api" {
		t.Errorf("back: %+v %v", back, err)
	}
	for _, bad := range []traceSpan{
		{TraceID: "00000000000000000000000000000000", SpanID: "0123456789abcdef", Start: 1},
		{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123", Start: 1},
		{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcdef", Start: 1, Dur: -1},
		{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcdef", Start: 1, Kind: "weird"},
		{TraceID: "0123456789ABCDEF0123456789ABCDEF", SpanID: "0123456789abcdef", Start: 1},
	} {
		if bad.check() == nil {
			t.Errorf("should be refused: %+v", bad)
		}
	}
}
