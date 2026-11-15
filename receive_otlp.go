package main

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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

func (a *rcvAny) UnmarshalJSON(b []byte) error {
	var v struct {
		String *string                    `json:"stringValue"`
		Bool   *bool                      `json:"boolValue"`
		Int    json.RawMessage            `json:"intValue"`
		Double json.RawMessage            `json:"doubleValue"`
		Array  *struct{ Values []rcvAny } `json:"arrayValue"`
		KVList *struct{ Values []rcvKV }  `json:"kvlistValue"`
		Bytes  *string                    `json:"bytesValue"` // base64, kept so
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch {
	case v.String != nil:
		a.v = *v.String
	case v.Bool != nil:
		a.v = *v.Bool
	case v.Int != nil:
		n, err := strconv.ParseInt(strings.Trim(string(v.Int), `"`), 10, 64)
		a.v = n
		return err
	case v.Double != nil:
		f, err := strconv.ParseFloat(strings.Trim(string(v.Double), `"`), 64)
		a.v = rcvFloat(f)
		return err
	case v.Array != nil:
		arr := make([]any, len(v.Array.Values))
		for i, x := range v.Array.Values {
			arr[i] = x.v
		}
		a.v = arr
	case v.KVList != nil:
		m := map[string]any{}
		for _, kv := range v.KVList.Values {
			m[kv.Key] = kv.Value.v
		}
		a.v = m
	case v.Bytes != nil:
		a.v = *v.Bytes
	}
	return nil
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
		err = json.Unmarshal(body, &req)
	}
	if err != nil {
		return nil, err
	}
	var es []rcvEntry
	for _, rl := range req.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			for _, r := range sl.LogRecords {
				e := rcvEntry{Labels: map[string]string{}, Fields: map[string]any{}}
				for _, attrs := range [][]rcvKV{rl.Resource.Attributes, sl.Scope.Attributes, r.Attributes} {
					for _, kv := range attrs {
						c.otlpAttr(&e, kv.Key, kv.Value.v)
					}
				}
				if sl.Scope.Name != "" { // named as Loki names them
					c.otlpAttr(&e, "scope_name", sl.Scope.Name)
				}
				if sl.Scope.Version != "" {
					c.otlpAttr(&e, "scope_version", sl.Scope.Version)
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
	err = rcvPB(b, func(num int, _ uint64, b []byte) error {
		if num != 1 {
			return nil
		}
		var rl rcvOTLPResource
		err := rcvPB(b, func(num int, _ uint64, b []byte) error {
			switch num {
			case 1:
				return rcvPBAttrs(b, 1, &rl.Resource.Attributes)
			case 2:
				var sl rcvOTLPScope
				err := rcvPB(b, func(num int, _ uint64, b []byte) error {
					switch num {
					case 1:
						if err := rcvPBAttrs(b, 3, &sl.Scope.Attributes); err != nil {
							return err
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

// rcvPBAttrs appends the KeyValues in field num of message b to attrs.
func rcvPBAttrs(b []byte, num int, attrs *[]rcvKV) error {
	return rcvPB(b, func(n int, _ uint64, b []byte) error {
		if n != num {
			return nil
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
