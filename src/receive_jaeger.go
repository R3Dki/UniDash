package unidash

// Jaeger spans as traceSpans: jaeger.thrift Batches (HTTP POST /api/traces, and the agent's UDP emitBatch) and
// api_v2's protobuf PostSpansRequest (gRPC).

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
)

// jaegerThriftSpans decodes a jaeger.thrift Batch in Thrift's binary protocol, as clients POST to /api/traces.
// Spans that fail check() are left out, with a *droppedSpans error.
func jaegerThriftSpans(body []byte) ([]traceSpan, error) {
	r := thriftReader{b: body}
	b, err := r.structure()
	if err != nil {
		return nil, err
	}
	return jaegerBatch(b)
}

// jaegerAgentSpans decodes what Jaeger clients send the agent over UDP: a call of Agent.emitBatch(1: Batch), in
// Thrift's compact protocol (port 6831) or binary (6832).
func jaegerAgentSpans(pkt []byte, compact bool) ([]traceSpan, error) {
	r := thriftReader{b: pkt, compact: compact}
	name, err := r.message()
	if err != nil {
		return nil, err
	}
	if name != "emitBatch" {
		return nil, fmt.Errorf("Jaeger's %s isn't taken, only emitBatch", name)
	}
	args, err := r.structure()
	b, _ := args[1].(thriftStruct)
	if err == nil && b == nil {
		err = errors.New("emitBatch without a batch")
	}
	if err != nil {
		return nil, err
	}
	return jaegerBatch(b)
}

// jaegerBatch reads Batch{process=1: Process{serviceName=1, tags=2}, spans=2: list<Span{traceIdLow=1,
// traceIdHigh=2, spanId=3, parentSpanId=4, operationName=5, references=6: list<SpanRef{refType=1, traceIdLow=2,
// traceIdHigh=3, spanId=4}>, flags=7, startTime=8 µs, duration=9 µs, tags=10, logs=11: list<Log{timestamp=1 µs,
// fields=2}>}>}.
func jaegerBatch(b thriftStruct) ([]traceSpan, error) {
	proc, _ := b[1].(thriftStruct)
	res := thriftTags(proc[2])
	if name := thriftStr(proc[1]); name != "" {
		res["service.name"] = name
	}
	list, _ := b[2].([]any)
	if len(list) > rcvLim().Items {
		return nil, errRcvItems
	}
	ss := make([]traceSpan, 0, len(list))
	for _, x := range list {
		s, _ := x.(thriftStruct)
		sp := traceSpan{TraceID: fmt.Sprintf("%016x%016x", uint64(thriftInt(s[2])), uint64(thriftInt(s[1]))),
			SpanID: fmt.Sprintf("%016x", uint64(thriftInt(s[3]))), ParentID: spanParent(fmt.Sprintf("%016x", uint64(thriftInt(s[4])))),
			Name: thriftStr(s[5]), Flags: uint32(thriftInt(s[7])), Start: thriftInt(s[8]) * 1000, Dur: thriftInt(s[9]) * 1000,
			Attrs: thriftTags(s[10]), Resource: res}
		refs, _ := s[6].([]any)
		for _, y := range refs {
			ref, _ := y.(thriftStruct)
			jaegerRef(&sp, fmt.Sprintf("%016x%016x", uint64(thriftInt(ref[3])), uint64(thriftInt(ref[2]))),
				fmt.Sprintf("%016x", uint64(thriftInt(ref[4]))), thriftInt(ref[1]) == 1)
		}
		logs, _ := s[11].([]any)
		for _, y := range logs {
			l, _ := y.(thriftStruct)
			sp.Events = append(sp.Events, jaegerEvent(thriftInt(l[1])*1000, thriftTags(l[2])))
		}
		spanTags(&sp)
		ss = append(ss, sp)
	}
	return spansChecked(ss)
}

// jaegerRef makes a reference the span's parent (the first child-of one in its trace, if it has none) or a link.
func jaegerRef(sp *traceSpan, trace, span string, follows bool) {
	if !follows && trace == sp.TraceID && (sp.ParentID == "" || sp.ParentID == span) {
		sp.ParentID = span
		return
	}
	sp.Links = append(sp.Links, spanLink{TraceID: trace, SpanID: span})
}

// jaegerEvent is a span log as an event, named by its event field as OpenTracing has it.
func jaegerEvent(t int64, fields map[string]any) spanEvent {
	e := spanEvent{T: t, Name: "log", Attrs: fields}
	if s, ok := fields["event"].(string); ok {
		e.Name = s
		delete(fields, "event")
	}
	if len(fields) == 0 {
		e.Attrs = nil
	}
	return e
}

// thriftTags reads list<Tag{key=1, vType=2 (string, double, bool, long, binary), vStr=3, vDouble=4, vBool=5,
// vLong=6, vBinary=7}> as attributes; never nil.
func thriftTags(v any) map[string]any {
	list, _ := v.([]any)
	m := make(map[string]any, len(list))
	for _, x := range list {
		t, _ := x.(thriftStruct)
		switch thriftInt(t[2]) {
		case 0:
			m[thriftStr(t[1])] = thriftStr(t[3])
		case 1:
			f, _ := t[4].(float64)
			m[thriftStr(t[1])] = rcvFloat(f)
		case 2:
			b, _ := t[5].(bool)
			m[thriftStr(t[1])] = b
		case 3:
			m[thriftStr(t[1])] = float64(thriftInt(t[6]))
		case 4:
			b, _ := t[7].([]byte)
			m[thriftStr(t[1])] = base64.StdEncoding.EncodeToString(b)
		}
	}
	return m
}

func thriftStr(v any) string { b, _ := v.([]byte); return string(b) }
func thriftInt(v any) int64  { n, _ := v.(int64); return n }

// jaegerProtoSpans decodes api_v2's PostSpansRequest{batch=1: Batch{spans=1: Span, process=2}}, as Jaeger agents
// and the OpenTelemetry Collector send it over gRPC. Spans that fail check() are left out, with a *droppedSpans
// error.
func jaegerProtoSpans(body []byte) ([]traceSpan, error) {
	var ss []traceSpan
	var own []map[string]any // each span's own process, if it has one
	var res map[string]any   // the batch's
	err := rcvPB(body, func(num int, _ uint64, b []byte) error {
		if num != 1 {
			return nil
		}
		return rcvPB(b, func(num int, _ uint64, b []byte) error {
			switch num {
			case 1:
				if len(ss) == rcvLim().Items {
					return errRcvItems
				}
				sp, proc, err := jaegerProtoSpan(b)
				ss, own = append(ss, sp), append(own, proc)
				return err
			case 2:
				var err error
				res, err = jaegerProtoProcess(b)
				return err
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	for i := range ss {
		if ss[i].Resource = res; own[i] != nil {
			ss[i].Resource = own[i]
		}
	}
	return spansChecked(ss)
}

// jaegerProtoSpan decodes Span{trace_id=1 (16 bytes), span_id=2, operation_name=3, references=4: SpanRef{
// trace_id=1, span_id=2, ref_type=3 (child of, follows from)}, flags=5, start_time=6: Timestamp, duration=7: Duration,
// tags=8, logs=9: Log{timestamp=1, fields=2}, process=10}, and its process if it has one.
func jaegerProtoSpan(b []byte) (sp traceSpan, proc map[string]any, err error) {
	type ref struct {
		trace, span string
		follows     bool
	}
	var refs []ref
	err = rcvPB(b, func(num int, v uint64, b []byte) error {
		var err error
		switch num {
		case 1:
			sp.TraceID = spanHex(hex.EncodeToString(b), 32)
		case 5:
			sp.Flags = uint32(v)
		case 2:
			sp.SpanID = spanHex(hex.EncodeToString(b), 16)
		case 3:
			sp.Name = string(b)
		case 4:
			if len(refs) > spanMaxItems { // one past, for spanCapped to cut and say so
				return nil
			}
			var r ref
			err = rcvPB(b, func(num int, v uint64, b []byte) error {
				switch num {
				case 1:
					r.trace = spanHex(hex.EncodeToString(b), 32)
				case 2:
					r.span = spanHex(hex.EncodeToString(b), 16)
				case 3:
					r.follows = v == 1
				}
				return nil
			})
			refs = append(refs, r)
		case 6:
			sp.Start, err = pbTime(b)
		case 7:
			sp.Dur, err = pbTime(b)
		case 8:
			if sp.Attrs == nil {
				sp.Attrs = map[string]any{}
			}
			err = jaegerProtoKV(b, sp.Attrs)
		case 9:
			if len(sp.Events) > spanMaxItems {
				return nil
			}
			var t int64
			fields := map[string]any{}
			err = rcvPB(b, func(num int, _ uint64, b []byte) error {
				var err error
				switch num {
				case 1:
					t, err = pbTime(b)
				case 2:
					err = jaegerProtoKV(b, fields)
				}
				return err
			})
			sp.Events = append(sp.Events, jaegerEvent(t, fields))
		case 10:
			proc, err = jaegerProtoProcess(b)
		}
		return err
	})
	for _, r := range refs { // after the trace id, whatever the order
		jaegerRef(&sp, r.trace, r.span, r.follows)
	}
	spanTags(&sp)
	return sp, proc, err
}

// jaegerProtoProcess decodes Process{service_name=1, tags=2} as resource attributes.
func jaegerProtoProcess(b []byte) (map[string]any, error) {
	m := map[string]any{}
	err := rcvPB(b, func(num int, _ uint64, b []byte) error {
		switch num {
		case 1:
			m["service.name"] = string(b)
		case 2:
			return jaegerProtoKV(b, m)
		}
		return nil
	})
	return m, err
}

// jaegerProtoKV decodes KeyValue{key=1, v_type=2 (string, bool, int64, float64, binary), v_str=3, v_bool=4,
// v_int64=5, v_float64=6 double, v_binary=7} into m.
func jaegerProtoKV(b []byte, m map[string]any) error {
	var k, str string
	var typ, n, f uint64
	var bin []byte
	err := rcvPB(b, func(num int, v uint64, b []byte) error {
		switch num {
		case 1:
			k = string(b)
		case 2:
			typ = v
		case 3:
			str = string(b)
		case 4, 5:
			n = v
		case 6:
			f = v
		case 7:
			bin = b
		}
		return nil
	})
	switch typ { // proto3 leaves zeros out, so a missing value is one
	case 0:
		m[k] = str
	case 1:
		m[k] = n != 0
	case 2:
		m[k] = float64(int64(n))
	case 3:
		m[k] = rcvFloat(math.Float64frombits(f))
	case 4:
		m[k] = base64.StdEncoding.EncodeToString(bin)
	}
	return err
}

// pbTime decodes a google.protobuf Timestamp or Duration{seconds=1, nanos=2} as nanoseconds.
func pbTime(b []byte) (int64, error) {
	var s, ns int64
	err := rcvPB(b, func(num int, v uint64, _ []byte) error {
		switch num {
		case 1:
			s = int64(v)
		case 2:
			ns = int64(int32(v))
		}
		return nil
	})
	return s*1e9 + ns, err
}
