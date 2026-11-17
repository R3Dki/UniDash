package unidash

// OTLP traces (ExportTraceServiceRequest, protobuf or JSON) as traceSpans, and what the span decoders share.

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// droppedSpans is the error a span decoder returns with the spans it kept: keep those, and tell the sender how
// many were refused or cut to fit (OTLP's partial success), or log it.
type droppedSpans struct {
	n, of int
	why   error // the first refused one's
	cut   int   // kept, but cut down to the caps
}

func (d *droppedSpans) Error() string {
	var say []string
	if d.n > 0 {
		say = append(say, fmt.Sprintf("%d of %d spans refused: %v", d.n, d.of, d.why))
	}
	if d.cut > 0 {
		say = append(say, fmt.Sprintf("%d spans cut to fit: values over %d KB, over %d attributes, events or links, or over %d KB in all",
			d.cut, spanMaxValue>>10, spanMaxItems, spanMaxBytes>>10))
	}
	return strings.Join(say, "; ")
}

// spansChecked keeps the spans that pass check(), cut down to the caps, with a *droppedSpans error when some
// don't pass or were cut. The resource and scope attributes spans share are cut once, each to a quarter of a span's
// text, and stay shared; spans past the most a request holds, or prints as (what they share counted for each), are
// refused (rcvLimits).
func spansChecked(ss []traceSpan) ([]traceSpan, error) {
	kept, d := ss[:0], droppedSpans{of: len(ss)}
	type cut struct {
		m   map[string]any
		cut bool
	}
	shared := map[uintptr]cut{}
	once := func(m map[string]any) (map[string]any, bool) {
		if m == nil {
			return nil, false
		}
		p := reflect.ValueOf(m).Pointer() // every span is alive, so no other map has the address
		x, ok := shared[p]
		if !ok {
			c := spanCut{left: spanMaxBytes / 4}
			x = cut{c.attrs(m), c.cut}
			shared[p] = x
		}
		return x.m, x.cut
	}
	spent := 0
	for _, sp := range ss {
		err := sp.check()
		if err == nil && len(kept) == rcvLim().Items {
			err = errRcvItems
		} else if err == nil && spent > rcvLim().Out {
			err = errRcvOut
		}
		if err != nil {
			if d.n++; d.why == nil {
				d.why = err
			}
			continue
		}
		var rcut, scut bool
		sp.Resource, rcut = once(sp.Resource)
		sp.ScopeAttrs, scut = once(sp.ScopeAttrs)
		used, cut := spanCapped(&sp)
		if cut || rcut || scut {
			d.cut++
		}
		spent += used + 128
		kept = append(kept, sp)
	}
	if d.n > 0 || d.cut > 0 {
		return kept, &d
	}
	return kept, nil
}

// The caps on one span, so it always fits in a module message (4 MB at most), even if JSON escapes every character
// of its text as \u0000.
const (
	spanMaxValue = 32 << 10  // bytes of a name, status message, trace state, attribute name or text value
	spanMaxItems = 128       // attributes in each set, events, links, and values in a list
	spanMaxBytes = 512 << 10 // bytes of text in the whole span; past it, the rest of its attributes, events and links go
)

// spanCut cuts a span down to the caps, as spanCapped does.
type spanCut struct {
	left int  // bytes of text the span may still take
	cut  bool // something was cut
}

// spanCapped cuts sp down to the caps, saying how many bytes of text it kept and if it had to cut: text is cut with
// "…" at the end, attributes, events and links past the caps go. Maps and lists are copied before they're changed,
// as a resource's are shared; the resource and scope attributes come first, so ones spansChecked cut stay shared.
func spanCapped(sp *traceSpan) (int, bool) {
	c := spanCut{left: spanMaxBytes}
	sp.Resource, sp.ScopeAttrs = c.attrs(sp.Resource), c.attrs(sp.ScopeAttrs)
	for _, s := range []*string{&sp.Name, &sp.StatusMsg, &sp.TraceState, &sp.Scope, &sp.ScopeVer} {
		*s = c.str(*s)
	}
	sp.Attrs = c.attrs(sp.Attrs)
	if len(sp.Events) > spanMaxItems {
		sp.Events, c.cut = sp.Events[:spanMaxItems], true
	}
	for i := range sp.Events {
		if c.left -= 32; c.left <= 0 {
			sp.Events, c.cut = sp.Events[:i], true
			break
		}
		sp.Events[i].Name = c.str(sp.Events[i].Name)
		sp.Events[i].Attrs = c.attrs(sp.Events[i].Attrs)
	}
	if len(sp.Links) > spanMaxItems {
		sp.Links, c.cut = sp.Links[:spanMaxItems], true
	}
	for i := range sp.Links {
		if c.left -= 80; c.left <= 0 {
			sp.Links, c.cut = sp.Links[:i], true
			break
		}
		sp.Links[i].Attrs = c.attrs(sp.Links[i].Attrs)
	}
	return spanMaxBytes - c.left, c.cut
}

// room is how long the next text may be.
func (c *spanCut) room() int { return max(min(spanMaxValue, c.left), 0) }

func (c *spanCut) str(s string) string {
	if n := c.room(); len(s) > n {
		// The cut one, "…" and all, fits too: cutting it again leaves it as it is.
		n = max(n-len("…"), 0)
		for n > 0 && !utf8.RuneStart(s[n]) { // not in the middle of a character
			n--
		}
		s, c.cut = s[:n]+"…", true
	}
	c.left -= len(s)
	return s
}

// attrs gives m within the caps: m itself if it is, else a copy.
func (c *spanCut) attrs(m map[string]any) map[string]any {
	out, copied, kept := m, false, 0
	change := func(k string, v any, drop bool) {
		if !copied {
			out, copied = maps.Clone(m), true
		}
		if drop {
			delete(out, k)
		} else {
			out[k] = v
		}
		c.cut = true
	}
	for k, v := range m {
		if kept == spanMaxItems || len(k) > c.room() {
			change(k, nil, true)
			continue
		}
		kept++
		c.left -= len(k) + 8
		if v2, changed := c.value(v); changed {
			change(k, v2, false)
		}
	}
	return out
}

// value gives v within the caps, and whether it had to change.
func (c *spanCut) value(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		if len(x) <= c.room() {
			c.left -= len(x)
			return x, false
		}
		return c.str(x), true
	case []any:
		out, changed := x, false
		if len(out) > spanMaxItems {
			out, changed = out[:spanMaxItems], true
		}
		var cp []any
		for i, y := range out {
			if c.left -= 8; c.left <= 0 {
				out, changed = out[:i], true
				break
			}
			if y2, ch := c.value(y); ch {
				if cp == nil {
					cp = slices.Clone(out)
				}
				cp[i], changed = y2, true
			}
		}
		if cp != nil {
			out = cp[:len(out)]
		}
		return out, changed
	}
	c.left -= 8
	return v, false
}

// spanHex is an id as n lower-case hex digits: from hex, left-padded when short (Zipkin's 64-bit trace ids), or
// from base64, as protojson writes bytes. Anything else comes back as it is, for check() to refuse.
func spanHex(s string, n int) string {
	low := strings.ToLower(s)
	if strings.Trim(low, "0123456789abcdef") == "" {
		if len(low) > 0 && len(low) < n {
			low = strings.Repeat("0", n-len(low)) + low
		}
		return low
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return spanHex(hex.EncodeToString(b), n)
	}
	return s
}

// spanParent is a parent span id, "" for a root (all zeros, as some senders write it).
func spanParent(s string) string {
	if s = spanHex(s, 16); strings.Trim(s, "0") == "" {
		return ""
	}
	return s
}

// spanAttrs are OTLP attributes as a span's: numbers as float64, objects flattened into dotted names.
func spanAttrs(kvs []rcvKV) map[string]any {
	if len(kvs) == 0 {
		return nil
	}
	m := make(map[string]any, len(kvs))
	for _, kv := range kvs {
		spanAttr(m, kv.Key, kv.Value.v)
	}
	return m
}

func spanAttr(m map[string]any, k string, v any) {
	if o, ok := v.(map[string]any); ok {
		for k2, v2 := range o {
			spanAttr(m, k+"."+k2, v2)
		}
		return
	}
	m[k] = spanValue(v)
}

// spanValue is v as an attribute's value: string, float64, bool or []any of them (an object in a list as JSON).
func spanValue(v any) any {
	switch x := v.(type) {
	case int64:
		return float64(x)
	case []any:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = spanValue(y)
		}
		return out
	case map[string]any:
		b, _ := json.Marshal(x)
		return string(b)
	}
	return v
}

// spanTags moves the tags Jaeger and Zipkin senders use for what a span has fields for out of its attributes: the
// kind (span.kind), the status (error, otel.status_code, otel.status_description), the trace state
// (w3c.tracestate) and the scope (otel.scope.*, and the older otel.library.*).
func spanTags(sp *traceSpan) {
	a := sp.Attrs
	take := func(k string) (string, bool) {
		s, ok := a[k].(string)
		if ok {
			delete(a, k)
		}
		return s, ok
	}
	if k, ok := a["span.kind"].(string); ok && sp.Kind == "" && spanKinds[strings.ToLower(k)] {
		sp.Kind = strings.ToLower(k)
		delete(a, "span.kind")
	}
	switch e := a["error"].(type) { // Jaeger's is a bool; Zipkin's a string, often the message
	case bool:
		if e {
			sp.Status = "error"
		}
		delete(a, "error")
	case string:
		if e != "false" {
			sp.Status = "error"
			if e != "true" {
				sp.StatusMsg = e
			}
		}
		delete(a, "error")
	}
	if s, ok := take("otel.status_code"); ok {
		switch strings.ToUpper(s) {
		case "OK":
			sp.Status = "ok"
		case "ERROR":
			sp.Status = "error"
		}
	}
	if s, ok := take("otel.status_description"); ok {
		sp.StatusMsg = s
	}
	if s, ok := take("w3c.tracestate"); ok { // where OpenTelemetry's Jaeger exporter put it
		sp.TraceState = s
	}
	for _, k := range []string{"otel.library.name", "otel.scope.name"} {
		if s, ok := take(k); ok {
			sp.Scope = s
		}
	}
	for _, k := range []string{"otel.library.version", "otel.scope.version"} {
		if s, ok := take(k); ok {
			sp.ScopeVer = s
		}
	}
	if len(a) == 0 {
		sp.Attrs = nil
	}
}

// ---- OTLP

// The parts of an OTLP ExportTraceServiceRequest UniDash keeps, as protojson spells them.
type (
	otlpTraceReq struct {
		ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
	}
	otlpResourceSpans struct {
		Resource   rcvOTLPAttrs     `json:"resource"`
		ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
	}
	otlpScopeSpans struct {
		Scope struct {
			Name       string  `json:"name"`
			Version    string  `json:"version"`
			Attributes []rcvKV `json:"attributes"`
		} `json:"scope"`
		Spans []otlpSpan `json:"spans"`
	}
	otlpSpan struct {
		TraceID      string      `json:"traceId"` // hex
		SpanID       string      `json:"spanId"`
		ParentSpanID string      `json:"parentSpanId"`
		TraceState   string      `json:"traceState"`
		Flags        uint32      `json:"flags"`
		Name         string      `json:"name"`
		Kind         otlpEnum    `json:"kind"`
		Start        rcvU64      `json:"startTimeUnixNano"`
		End          rcvU64      `json:"endTimeUnixNano"`
		Attributes   []rcvKV     `json:"attributes"`
		Events       []otlpEvent `json:"events"`
		Links        []otlpLink  `json:"links"`
		Status       struct {
			Message string   `json:"message"`
			Code    otlpEnum `json:"code"`
		} `json:"status"`
	}
	otlpEvent struct {
		Time       rcvU64  `json:"timeUnixNano"`
		Name       string  `json:"name"`
		Attributes []rcvKV `json:"attributes"`
	}
	otlpLink struct {
		TraceID    string  `json:"traceId"`
		SpanID     string  `json:"spanId"`
		Attributes []rcvKV `json:"attributes"`
	}
	otlpEnum int // a number, or in protojson perhaps a name like SPAN_KIND_SERVER
)

var (
	otlpEnums  = map[string]otlpEnum{"SPAN_KIND_INTERNAL": 1, "SPAN_KIND_SERVER": 2, "SPAN_KIND_CLIENT": 3, "SPAN_KIND_PRODUCER": 4, "SPAN_KIND_CONSUMER": 5, "STATUS_CODE_OK": 1, "STATUS_CODE_ERROR": 2}
	otlpKinds  = []string{"", "internal", "server", "client", "producer", "consumer"}
	otlpStatus = []string{"", "ok", "error"}
)

func (e *otlpEnum) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if n, err := strconv.Atoi(s); err == nil {
		*e = otlpEnum(n)
	} else {
		*e = otlpEnums[s] // unknown names are unspecified
	}
	return nil
}

func (e otlpEnum) of(names []string) string {
	if e >= 0 && int(e) < len(names) {
		return names[e]
	}
	return ""
}

// otlpTraces decodes an ExportTraceServiceRequest, protobuf or JSON. Spans that fail check() are left out, with a
// *droppedSpans error.
func otlpTraces(body []byte, proto bool) ([]traceSpan, error) {
	var req otlpTraceReq
	var err error
	if proto {
		req, err = otlpTraceProto(body)
	} else {
		err = rcvUnmarshal(body, &req)
	}
	if err != nil {
		return nil, err
	}
	var ss []traceSpan
	for _, rs := range req.ResourceSpans {
		res := spanAttrs(rs.Resource.Attributes)
		for _, sc := range rs.ScopeSpans {
			scope := spanAttrs(sc.Scope.Attributes)
			for _, s := range sc.Spans {
				sp := traceSpan{TraceID: spanHex(s.TraceID, 32), SpanID: spanHex(s.SpanID, 16), ParentID: spanParent(s.ParentSpanID),
					TraceState: s.TraceState, Flags: s.Flags, Start: int64(s.Start), Name: s.Name, Dur: int64(s.End) - int64(s.Start),
					Kind: s.Kind.of(otlpKinds), Status: s.Status.Code.of(otlpStatus), StatusMsg: s.Status.Message, Scope: sc.Scope.Name,
					ScopeVer: sc.Scope.Version, ScopeAttrs: scope, Attrs: spanAttrs(s.Attributes), Resource: res}
				for _, e := range s.Events {
					sp.Events = append(sp.Events, spanEvent{T: int64(e.Time), Name: e.Name, Attrs: spanAttrs(e.Attributes)})
				}
				for _, l := range s.Links {
					sp.Links = append(sp.Links, spanLink{TraceID: spanHex(l.TraceID, 32), SpanID: spanHex(l.SpanID, 16), Attrs: spanAttrs(l.Attributes)})
				}
				ss = append(ss, sp)
			}
		}
	}
	return spansChecked(ss)
}

// otlpTraceProto decodes ExportTraceServiceRequest{resource_spans=1: ResourceSpans{resource=1: Resource{
// attributes=1}, scope_spans=2: ScopeSpans{scope=1: InstrumentationScope{name=1, version=2, attributes=3},
// spans=2: Span}}}.
func otlpTraceProto(b []byte) (req otlpTraceReq, err error) {
	spans, kvs := 0, 0 // in all, held to the limits (rcvLimits)
	err = rcvPB(b, func(num int, _ uint64, b []byte) error {
		if num != 1 {
			return nil
		}
		var rs otlpResourceSpans
		err := rcvPB(b, func(num int, _ uint64, b []byte) error {
			switch num {
			case 1:
				err := rcvPBAttrs(b, 1, &rs.Resource.Attributes)
				if kvs += len(rs.Resource.Attributes); err == nil && kvs > rcvLim().values() {
					err = errRcvKVs
				}
				return err
			case 2:
				var sc otlpScopeSpans
				err := rcvPB(b, func(num int, _ uint64, b []byte) error {
					switch num {
					case 1:
						return rcvPB(b, func(num int, _ uint64, b []byte) error {
							switch num {
							case 1:
								sc.Scope.Name = string(b)
							case 2:
								sc.Scope.Version = string(b)
							case 3:
								return rcvPBKVTo(b, &sc.Scope.Attributes)
							}
							return nil
						})
					case 2:
						s, err := otlpSpanProto(b)
						sc.Spans = append(sc.Spans, s)
						spans, kvs = spans+1, kvs+len(s.Attributes)+len(s.Events)+len(s.Links)
						for _, e := range s.Events {
							kvs += len(e.Attributes)
						}
						for _, l := range s.Links {
							kvs += len(l.Attributes)
						}
						if err == nil && spans > rcvLim().Items {
							err = errRcvItems
						} else if err == nil && kvs > rcvLim().values() {
							err = errRcvKVs
						}
						return err
					}
					return nil
				})
				rs.ScopeSpans = append(rs.ScopeSpans, sc)
				return err
			}
			return nil
		})
		req.ResourceSpans = append(req.ResourceSpans, rs)
		return err
	})
	return req, err
}

// otlpSpanProto decodes Span{trace_id=1, span_id=2, trace_state=3, parent_span_id=4, name=5, kind=6,
// start_time_unix_nano=7 fixed64, end_time_unix_nano=8 fixed64, attributes=9, events=11: Event{time_unix_nano=1
// fixed64, name=2, attributes=3}, links=13: Link{trace_id=1, span_id=2, attributes=4}, status=15: Status{message=2,
// code=3}, flags=16 fixed32}.
func otlpSpanProto(b []byte) (s otlpSpan, err error) {
	err = rcvPB(b, func(num int, v uint64, b []byte) error {
		switch num {
		case 1:
			s.TraceID = hex.EncodeToString(b)
		case 2:
			s.SpanID = hex.EncodeToString(b)
		case 3:
			s.TraceState = string(b)
		case 4:
			s.ParentSpanID = hex.EncodeToString(b)
		case 16:
			s.Flags = uint32(v)
		case 5:
			s.Name = string(b)
		case 6:
			s.Kind = otlpEnum(v)
		case 7:
			s.Start = rcvU64(v)
		case 8:
			s.End = rcvU64(v)
		case 9:
			return rcvPBKVTo(b, &s.Attributes)
		case 11:
			if len(s.Events) > spanMaxItems { // one past, for spanCapped to cut and say so
				return nil
			}
			var e otlpEvent
			err := rcvPB(b, func(num int, v uint64, b []byte) error {
				switch num {
				case 1:
					e.Time = rcvU64(v)
				case 2:
					e.Name = string(b)
				case 3:
					return rcvPBKVTo(b, &e.Attributes)
				}
				return nil
			})
			s.Events = append(s.Events, e)
			return err
		case 13:
			if len(s.Links) > spanMaxItems {
				return nil
			}
			var l otlpLink
			err := rcvPB(b, func(num int, _ uint64, b []byte) error {
				switch num {
				case 1:
					l.TraceID = hex.EncodeToString(b)
				case 2:
					l.SpanID = hex.EncodeToString(b)
				case 4:
					return rcvPBKVTo(b, &l.Attributes)
				}
				return nil
			})
			s.Links = append(s.Links, l)
			return err
		case 15:
			return rcvPB(b, func(num int, v uint64, b []byte) error {
				switch num {
				case 2:
					s.Status.Message = string(b)
				case 3:
					s.Status.Code = otlpEnum(v)
				}
				return nil
			})
		}
		return nil
	})
	return s, err
}

// rcvPBKVTo appends the KeyValue b to a span's attrs, unless it has one past spanMaxItems already: spanCapped cuts
// them to that.
func rcvPBKVTo(b []byte, attrs *[]rcvKV) error {
	if len(*attrs) > spanMaxItems {
		return nil
	}
	var kv rcvKV
	var err error
	kv.Key, kv.Value.v, err = rcvPBKV(b, 0)
	*attrs = append(*attrs, kv)
	return err
}

// otlpPartial is an Export*ServiceResponse, protobuf: empty, or partial_success=1: {rejected=1, error_message=2}
// when spans were refused.
func otlpPartial(d *droppedSpans) []byte {
	if d == nil {
		return nil
	}
	msg := d.Error()
	in := binary.AppendUvarint([]byte{1<<3 | 0}, uint64(d.n))
	in = append(binary.AppendUvarint(append(in, 2<<3|2), uint64(len(msg))), msg...)
	return append(binary.AppendUvarint([]byte{1<<3 | 2}, uint64(len(in))), in...)
}

// otlpReply answers an OTLP/HTTP export, protobuf or JSON, saying how many spans were refused if any.
func otlpReply(w http.ResponseWriter, proto bool, d *droppedSpans) {
	if proto {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.Write(otlpPartial(d))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if d == nil {
		io.WriteString(w, "{}")
		return
	}
	b, _ := json.Marshal(map[string]any{"partialSuccess": map[string]any{"rejectedSpans": strconv.Itoa(d.n), "errorMessage": d.Error()}})
	w.Write(b)
}
