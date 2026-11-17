package unidash

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"
)

// The parts of an OTLP ExportLogsServiceRequest UniDash keeps, as protojson spells them.
type (
	rcvOTLPReq struct {
		ResourceLogs []rcvOTLPResource `json:"resourceLogs"`
	}
	rcvOTLPResource struct {
		Resource  rcvOTLPAttrs   `json:"resource"`
		ScopeLogs []rcvOTLPScope `json:"scopeLogs"`
	}
	rcvOTLPAttrs struct {
		Attributes []rcvKV `json:"attributes"`
	}
	rcvOTLPScope struct {
		Scope struct {
			Name       string  `json:"name"`
			Version    string  `json:"version"`
			Attributes []rcvKV `json:"attributes"`
		} `json:"scope"`
		LogRecords []rcvOTLPRecord `json:"logRecords"`
	}
	rcvOTLPRecord struct {
		TimeUnixNano         rcvU64  `json:"timeUnixNano"`
		ObservedTimeUnixNano rcvU64  `json:"observedTimeUnixNano"`
		SeverityNumber       int     `json:"severityNumber"`
		SeverityText         string  `json:"severityText"`
		Body                 rcvAny  `json:"body"`
		Attributes           []rcvKV `json:"attributes"`
		TraceID              string  `json:"traceId"` // hex
		SpanID               string  `json:"spanId"`
	}
	rcvKV struct {
		Key   string `json:"key"`
		Value rcvAny `json:"value"`
	}
	rcvAny struct{ v any } // string, bool, int64, float64, []any or map[string]any
	rcvU64 uint64          // protojson writes 64-bit numbers as strings
)

func (u *rcvU64) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	n, err := strconv.ParseUint(strings.Trim(string(b), `"`), 10, 64)
	*u = rcvU64(n)
	return err
}

// UnmarshalJSON reads an AnyValue in one pass, nested at most 32 deep as in protobuf: decoding each level on its own
// would read what's below it again, for every level.
func (a *rcvAny) UnmarshalJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return err
	}
	var err error
	a.v, err = rcvAnyOf(v, 0)
	return err
}

// rcvAnyOf is a decoded protojson AnyValue's value.
func rcvAnyOf(x any, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("values nested too deep")
	}
	m, _ := x.(map[string]any)
	bad := func(k string) error { return fmt.Errorf("bad %s %v", k, m[k]) }
	num := func(k string) (string, bool) { // a number, or as protojson writes 64-bit ones, a string
		switch n := m[k].(type) {
		case json.Number:
			return string(n), true
		case string:
			return n, true
		}
		return "", false
	}
	list := func(k string) ([]any, error) { // {"values": [...]}
		o, ok := m[k].(map[string]any)
		l, ok2 := o["values"].([]any)
		if !ok || !ok2 && o["values"] != nil {
			return nil, bad(k)
		}
		return l, nil
	}
	switch {
	case m["stringValue"] != nil:
		s, ok := m["stringValue"].(string)
		if !ok {
			return nil, bad("stringValue")
		}
		return s, nil
	case m["boolValue"] != nil:
		v, ok := m["boolValue"].(bool)
		if !ok {
			return nil, bad("boolValue")
		}
		return v, nil
	case m["intValue"] != nil:
		s, ok := num("intValue")
		n, err := strconv.ParseInt(s, 10, 64)
		if !ok || err != nil {
			return n, bad("intValue")
		}
		return n, nil
	case m["doubleValue"] != nil:
		s, ok := num("doubleValue")
		f, err := strconv.ParseFloat(s, 64)
		if !ok || err != nil {
			return nil, bad("doubleValue")
		}
		return rcvFloat(f), nil
	case m["arrayValue"] != nil:
		l, err := list("arrayValue")
		arr := make([]any, len(l))
		for i, y := range l {
			if err == nil {
				arr[i], err = rcvAnyOf(y, depth+1)
			}
		}
		return arr, err
	case m["kvlistValue"] != nil:
		l, err := list("kvlistValue")
		out := map[string]any{}
		for _, y := range l {
			kv, _ := y.(map[string]any)
			k, _ := kv["key"].(string)
			if err == nil {
				out[k], err = rcvAnyOf(kv["value"], depth+1)
			}
		}
		return out, err
	case m["bytesValue"] != nil:
		s, ok := m["bytesValue"].(string) // base64, kept so
		if !ok {
			return nil, bad("bytesValue")
		}
		return s, nil
	}
	return nil, nil
}

// rcvFloat keeps NaN and infinities as text, which JSON can't hold as numbers.
func rcvFloat(f float64) any {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	return f
}

// otlp decodes an ExportLogsServiceRequest, protobuf or JSON.
func (c *rcvConfig) otlp(body []byte, proto bool) ([]rcvEntry, error) {
	var req rcvOTLPReq
	var err error
	if proto {
		req, err = rcvOTLPProto(body)
	} else {
		err = rcvUnmarshal(body, &req)
	}
	if err != nil {
		return nil, err
	}
	var es []rcvEntry
	spent := 0 // bytes the entries print as, the labels and fields they share counted for each
	attrs := func(e *rcvEntry, kvs []rcvKV, sl *rcvOTLPScope) {
		for _, kv := range kvs {
			c.otlpAttr(e, kv.Key, kv.Value.v)
		}
		if sl.Scope.Name != "" { // named as Loki names them
			c.otlpAttr(e, "scope_name", sl.Scope.Name)
		}
		if sl.Scope.Version != "" {
			c.otlpAttr(e, "scope_version", sl.Scope.Version)
		}
	}
	for _, rl := range req.ResourceLogs {
		res := rcvEntry{Labels: map[string]string{}, Fields: map[string]any{}}
		for _, kv := range rl.Resource.Attributes {
			c.otlpAttr(&res, kv.Key, kv.Value.v)
		}
		resSize := rcvJSONLen(res)
		for _, sl := range rl.ScopeLogs {
			// The resource's and scope's labels and fields are made once and shared by the scope's records; a record
			// with attributes of its own gets a copy. Every copy and record counts their size.
			base, size := res, resSize
			if len(sl.Scope.Attributes) > 0 || sl.Scope.Name != "" || sl.Scope.Version != "" {
				if spent += resSize; spent > rcvLim().Out {
					return nil, errRcvOut
				}
				base = rcvEntry{Labels: maps.Clone(res.Labels), Fields: maps.Clone(res.Fields), Level: res.Level}
				attrs(&base, sl.Scope.Attributes, &sl)
				size = rcvJSONLen(base)
			}
			for _, r := range sl.LogRecords {
				e := base
				if len(r.Attributes) > 0 || r.TraceID != "" || r.SpanID != "" {
					e.Labels, e.Fields = maps.Clone(base.Labels), maps.Clone(base.Fields)
					attrs(&e, r.Attributes, &sl)
				}
				ts := r.TimeUnixNano
				if ts == 0 {
					ts = r.ObservedTimeUnixNano
				}
				e.TS = rcvNanos(int64(ts))
				switch b := r.Body.v.(type) {
				case nil:
				case string:
					e.Line = rcvCut(b)
				default:
					j, _ := json.Marshal(b)
					e.Line = rcvCut(string(j))
				}
				if n := r.SeverityNumber; n >= 1 && n <= 24 {
					e.Level = [...]string{"trace", "debug", "info", "warn", "error", "fatal"}[(n-1)/4]
				} else if r.SeverityText != "" {
					e.Level = r.SeverityText
				}
				if r.TraceID != "" {
					e.Fields["trace_id"] = r.TraceID
				}
				if r.SpanID != "" {
					e.Fields["span_id"] = r.SpanID
				}
				if err := rcvSpend(&spent, size+len(e.Line), len(es)); err != nil {
					return nil, err
				}
				es = append(es, e)
			}
		}
	}
	return es, nil
}

// rcvOTLPLabels are the attributes whose label isn't just the name with _ for dots.
var rcvOTLPLabels = map[string]string{"host.name": "host", "container.name": "container", "k8s.namespace.name": "namespace"}

// otlpAttr puts an attribute in a label, when -labels names it, or in a field; objects are
// flattened into dotted keys.
func (c *rcvConfig) otlpAttr(e *rcvEntry, key string, v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, y := range x {
			c.otlpAttr(e, key+"."+k, y)
		}
		return
	case string:
		name := rcvOTLPLabels[key]
		if name == "" {
			name = strings.ReplaceAll(key, ".", "_")
		}
		if x != "" && (name == "level" || name == "detected_level") {
			e.Level = x
			return
		}
		if x != "" && c.labels[name] {
			e.Labels[name] = x
			return
		}
	}
	e.Fields[key] = v
}

// rcvOTLPProto decodes ExportLogsServiceRequest{resource_logs=1: ResourceLogs{resource=1:
// Resource{attributes=1}, scope_logs=2: ScopeLogs{scope=1: InstrumentationScope{name=1, version=2,
// attributes=3}, log_records=2: LogRecord}}}.
func rcvOTLPProto(b []byte) (req rcvOTLPReq, err error) {
	records, kvs := 0, 0 // in all, held to the limits (rcvLimits)
	err = rcvPB(b, func(num int, _ uint64, b []byte) error {
		if num != 1 {
			return nil
		}
		var rl rcvOTLPResource
		err := rcvPB(b, func(num int, _ uint64, b []byte) error {
			switch num {
			case 1:
				err := rcvPBAttrs(b, 1, &rl.Resource.Attributes)
				if kvs += len(rl.Resource.Attributes); err == nil && kvs > rcvLim().values() {
					err = errRcvKVs
				}
				return err
			case 2:
				var sl rcvOTLPScope
				err := rcvPB(b, func(num int, _ uint64, b []byte) error {
					switch num {
					case 1:
						if err := rcvPBAttrs(b, 3, &sl.Scope.Attributes); err != nil {
							return err
						}
						if kvs += len(sl.Scope.Attributes); kvs > rcvLim().values() {
							return errRcvKVs
						}
						return rcvPB(b, func(num int, _ uint64, b []byte) error {
							switch num {
							case 1:
								sl.Scope.Name = string(b)
							case 2:
								sl.Scope.Version = string(b)
							}
							return nil
						})
					case 2:
						r, err := rcvPBRecord(b)
						sl.LogRecords = append(sl.LogRecords, r)
						if records, kvs = records+1, kvs+len(r.Attributes); err == nil && records > rcvLim().Items {
							err = errRcvItems
						} else if err == nil && kvs > rcvLim().values() {
							err = errRcvKVs
						}
						return err
					}
					return nil
				})
				rl.ScopeLogs = append(rl.ScopeLogs, sl)
				return err
			}
			return nil
		})
		req.ResourceLogs = append(req.ResourceLogs, rl)
		return err
	})
	return req, err
}

// rcvPBRecord decodes LogRecord{time_unix_nano=1 fixed64, severity_number=2, severity_text=3,
// body=5, attributes=6, trace_id=9, span_id=10, observed_time_unix_nano=11 fixed64}.
func rcvPBRecord(b []byte) (r rcvOTLPRecord, err error) {
	err = rcvPB(b, func(num int, v uint64, b []byte) error {
		var err error
		switch num {
		case 1:
			r.TimeUnixNano = rcvU64(v)
		case 11:
			r.ObservedTimeUnixNano = rcvU64(v)
		case 2:
			r.SeverityNumber = int(v)
		case 3:
			r.SeverityText = string(b)
		case 5:
			r.Body.v, err = rcvPBAny(b, 0)
		case 6:
			if len(r.Attributes) == rcvLim().values() {
				return errRcvKVs
			}
			var kv rcvKV
			kv.Key, kv.Value.v, err = rcvPBKV(b, 0)
			r.Attributes = append(r.Attributes, kv)
		case 9:
			r.TraceID = hex.EncodeToString(b)
		case 10:
			r.SpanID = hex.EncodeToString(b)
		}
		return err
	})
	return r, err
}

// rcvPBAttrs appends the KeyValues in field num of message b to attrs, as many as a request may hold.
func rcvPBAttrs(b []byte, num int, attrs *[]rcvKV) error {
	return rcvPB(b, func(n int, _ uint64, b []byte) error {
		if n != num {
			return nil
		}
		if len(*attrs) == rcvLim().values() {
			return errRcvKVs
		}
		var kv rcvKV
		var err error
		kv.Key, kv.Value.v, err = rcvPBKV(b, 0)
		*attrs = append(*attrs, kv)
		return err
	})
}

// rcvPBKV decodes KeyValue{key=1, value=2: AnyValue}.
func rcvPBKV(b []byte, depth int) (k string, v any, err error) {
	err = rcvPB(b, func(num int, _ uint64, b []byte) error {
		var err error
		switch num {
		case 1:
			k = string(b)
		case 2:
			v, err = rcvPBAny(b, depth+1)
		}
		return err
	})
	return k, v, err
}

// rcvPBAny decodes AnyValue{string=1, bool=2, int=3, double=4 fixed64, array=5: {values=1},
// kvlist=6: {values=1: KeyValue}, bytes=7}, nested at most 32 deep.
func rcvPBAny(b []byte, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("values nested too deep")
	}
	var out any
	err := rcvPB(b, func(num int, v uint64, b []byte) error {
		switch num {
		case 1:
			out = string(b)
		case 2:
			out = v != 0
		case 3:
			out = int64(v)
		case 4:
			out = rcvFloat(math.Float64frombits(v))
		case 5:
			arr := []any{}
			err := rcvPB(b, func(num int, _ uint64, b []byte) error {
				if num == 1 {
					x, err := rcvPBAny(b, depth+1)
					arr = append(arr, x)
					return err
				}
				return nil
			})
			out = arr
			return err
		case 6:
			m := map[string]any{}
			err := rcvPB(b, func(num int, _ uint64, b []byte) error {
				if num == 1 {
					k, x, err := rcvPBKV(b, depth+1)
					m[k] = x
					return err
				}
				return nil
			})
			out = m
			return err
		case 7:
			out = base64.StdEncoding.EncodeToString(b)
		}
		return nil
	})
	return out, err
}
