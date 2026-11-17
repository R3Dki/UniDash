package unidash

// Zipkin spans as traceSpans: v2 JSON and protobuf (ListOfSpans), and v1 JSON.

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"strings"
)

// The parts of a Zipkin span UniDash keeps: v2's, and v1's annotations with endpoints and binaryAnnotations.
type (
	zipkinSpan struct {
		TraceID     string             `json:"traceId"`
		ID          string             `json:"id"`
		ParentID    string             `json:"parentId"`
		Name        string             `json:"name"`
		Kind        string             `json:"kind"`
		Timestamp   int64              `json:"timestamp"` // µs
		Duration    int64              `json:"duration"`
		Local       *zipkinEndpoint    `json:"localEndpoint"`
		Remote      *zipkinEndpoint    `json:"remoteEndpoint"`
		Annotations []zipkinAnnotation `json:"annotations"`
		Tags        map[string]string  `json:"tags"`
		Shared      bool               `json:"shared"`
		Binary      []struct {         // v1
			Key      string          `json:"key"`
			Value    any             `json:"value"`
			Endpoint *zipkinEndpoint `json:"endpoint"`
		} `json:"binaryAnnotations"`
	}
	zipkinEndpoint struct {
		ServiceName string `json:"serviceName"`
		IPv4        string `json:"ipv4"`
		IPv6        string `json:"ipv6"`
		Port        int    `json:"port"`
	}
	zipkinAnnotation struct {
		Timestamp int64           `json:"timestamp"`
		Value     string          `json:"value"`
		Endpoint  *zipkinEndpoint `json:"endpoint"` // v1
	}
)

// zipkinSpans decodes a Zipkin POST /api/v2/spans or /api/v1/spans body: protobuf when contentType says so, else JSON
// (v1 and v2 alike). Spans that fail check() are left out, with a *droppedSpans error.
func zipkinSpans(body []byte, contentType string) ([]traceSpan, error) {
	var zs []zipkinSpan
	var err error
	switch {
	case strings.Contains(contentType, "thrift"):
		return nil, errors.New("Zipkin's Thrift isn't taken; send JSON or protobuf")
	case strings.Contains(contentType, "protobuf"):
		zs, err = zipkinProto(body)
	default:
		err = rcvUnmarshal(body, &zs)
	}
	if err != nil {
		return nil, err
	}
	if len(zs) > rcvLim().Items {
		return nil, errRcvItems
	}
	ss := make([]traceSpan, len(zs))
	type key struct{ trace, id, service string }
	moved := map[key]string{}
	for i := range zs {
		z := &zs[i]
		z.v1()
		sp := &ss[i]
		*sp = traceSpan{TraceID: spanHex(z.TraceID, 32), SpanID: spanHex(z.ID, 16), ParentID: spanParent(z.ParentID),
			Start: z.Timestamp * 1000, Name: z.Name, Dur: z.Duration * 1000, Attrs: map[string]any{}}
		if k := strings.ToLower(z.Kind); spanKinds[k] {
			sp.Kind = k
		}
		for k, v := range z.Tags {
			sp.Attrs[k] = v
		}
		if e := z.Local; e != nil {
			if e.ServiceName != "" {
				sp.Resource = map[string]any{"service.name": e.ServiceName}
			}
			e.attrs(sp.Attrs, "network.local")
		}
		if e := z.Remote; e != nil {
			if e.ServiceName != "" {
				sp.Attrs["peer.service"] = e.ServiceName
			}
			e.attrs(sp.Attrs, "network.peer")
		}
		for _, a := range z.Annotations {
			sp.Events = append(sp.Events, spanEvent{T: a.Timestamp * 1000, Name: a.Value})
		}
		spanTags(sp)
		// A shared span is a server's half of a span whose id its client made: it gets an id of its own, child of
		// the client's half, so the trace stays a tree.
		if z.Shared {
			h := fnv.New64a()
			h.Write([]byte(sp.TraceID + sp.SpanID))
			moved[key{sp.TraceID, sp.SpanID, sp.service()}] = fmt.Sprintf("%016x", h.Sum64())
			sp.ParentID, sp.SpanID = sp.SpanID, fmt.Sprintf("%016x", h.Sum64())
		}
	}
	// shortcut: the server's own children follow its new id only when they come in the same batch, as they
	// usually do; re-parenting at read time (as Tempo's deduper does) if traces from Zipkin look wrong.
	for i := range ss {
		if id, ok := moved[key{ss[i].TraceID, ss[i].ParentID, ss[i].service()}]; ok && !zs[i].Shared {
			ss[i].ParentID = id
		}
	}
	return spansChecked(ss)
}

// attrs puts an endpoint's address and port in attributes named prefix.address and prefix.port.
func (e *zipkinEndpoint) attrs(a map[string]any, prefix string) {
	if ip := cmp.Or(e.IPv4, e.IPv6); ip != "" {
		a[prefix+".address"] = ip
	}
	if e.Port != 0 {
		a[prefix+".port"] = float64(e.Port)
	}
}

// v1 turns a v1 span's core annotations (cs, sr, ss, cr, ms, mr) into v2's kind, local endpoint and times, and
// its binary annotations into tags and the remote endpoint. A server's half without a timestamp of its own (the
// client made the span) is shared.
func (z *zipkinSpan) v1() {
	if len(z.Binary) == 0 && !z.hasEndpoints() {
		return
	}
	kinds := map[string]string{"cs": "CLIENT", "cr": "CLIENT", "sr": "SERVER", "ss": "SERVER", "ms": "PRODUCER", "mr": "CONSUMER"}
	var first, last int64
	var rest []zipkinAnnotation
	var seen *zipkinEndpoint // any endpoint, for a span without core annotations
	for _, a := range z.Annotations {
		if seen == nil {
			seen = a.Endpoint
		}
		k := kinds[a.Value]
		if k == "" {
			rest = append(rest, zipkinAnnotation{Timestamp: a.Timestamp, Value: a.Value})
			continue
		}
		// shortcut: a v1 span holding both halves (cs and sr) becomes a client span; split it in two if a
		// sender of merged v1 spans shows up.
		if z.Kind == "" || k == "CLIENT" {
			z.Kind = k
		}
		if z.Local == nil || k == "CLIENT" {
			z.Local = a.Endpoint
		}
		if first == 0 || a.Timestamp < first {
			first = a.Timestamp
		}
		last = max(last, a.Timestamp)
	}
	z.Annotations = rest
	if z.Kind == "SERVER" && z.Timestamp == 0 {
		z.Shared = true
	}
	if z.Timestamp == 0 {
		z.Timestamp, z.Duration = first, last-first
	}
	for _, b := range z.Binary {
		if seen == nil {
			seen = b.Endpoint
		}
		switch b.Key {
		case "ca", "sa", "ma": // the other side's address
			z.Remote = b.Endpoint
			continue
		}
		if z.Tags == nil {
			z.Tags = map[string]string{}
		}
		if s, ok := b.Value.(string); ok {
			z.Tags[b.Key] = s
		} else {
			j, _ := json.Marshal(b.Value)
			z.Tags[b.Key] = string(j)
		}
	}
	if z.Local == nil {
		z.Local = seen
	}
}

func (z *zipkinSpan) hasEndpoints() bool {
	for _, a := range z.Annotations {
		if a.Endpoint != nil {
			return true
		}
	}
	return false
}

// zipkinProto decodes ListOfSpans{spans=1: Span{trace_id=1, parent_id=2, id=3, kind=4, name=5, timestamp=6
// fixed64, duration=7, local_endpoint=8, remote_endpoint=9, annotations=10: {timestamp=1 fixed64, value=2},
// tags=11: map entry {key=1, value=2}, shared=13}}.
func zipkinProto(b []byte) ([]zipkinSpan, error) {
	var zs []zipkinSpan
	err := rcvPB(b, func(num int, _ uint64, b []byte) error {
		if num != 1 {
			return nil
		}
		if len(zs) == rcvLim().Items {
			return errRcvItems
		}
		var z zipkinSpan
		err := rcvPB(b, func(num int, v uint64, b []byte) error {
			var err error
			switch num {
			case 1:
				z.TraceID = hex.EncodeToString(b)
			case 2:
				z.ParentID = hex.EncodeToString(b)
			case 3:
				z.ID = hex.EncodeToString(b)
			case 4:
				z.Kind = map[uint64]string{1: "CLIENT", 2: "SERVER", 3: "PRODUCER", 4: "CONSUMER"}[v]
			case 5:
				z.Name = string(b)
			case 6:
				z.Timestamp = int64(v)
			case 7:
				z.Duration = int64(v)
			case 8:
				z.Local, err = zipkinProtoEndpoint(b)
			case 9:
				z.Remote, err = zipkinProtoEndpoint(b)
			case 10:
				if len(z.Annotations) > spanMaxItems { // one past, for spanCapped to cut and say so
					return nil
				}
				var a zipkinAnnotation
				err = rcvPB(b, func(num int, v uint64, b []byte) error {
					switch num {
					case 1:
						a.Timestamp = int64(v)
					case 2:
						a.Value = string(b)
					}
					return nil
				})
				z.Annotations = append(z.Annotations, a)
			case 11:
				var k, val string
				err = rcvPB(b, func(num int, _ uint64, b []byte) error {
					switch num {
					case 1:
						k = string(b)
					case 2:
						val = string(b)
					}
					return nil
				})
				if z.Tags == nil {
					z.Tags = map[string]string{}
				}
				z.Tags[k] = val
			case 13:
				z.Shared = v != 0
			}
			return err
		})
		zs = append(zs, z)
		return err
	})
	return zs, err
}

// zipkinProtoEndpoint decodes Endpoint{service_name=1, ipv4=2, ipv6=3, port=4}.
func zipkinProtoEndpoint(b []byte) (*zipkinEndpoint, error) {
	e := &zipkinEndpoint{}
	return e, rcvPB(b, func(num int, v uint64, b []byte) error {
		switch num {
		case 1:
			e.ServiceName = string(b)
		case 2:
			if len(b) == 4 {
				e.IPv4 = net.IP(b).String()
			}
		case 3:
			if len(b) == 16 {
				e.IPv6 = net.IP(b).String()
			}
		case 4:
			e.Port = int(v)
		}
		return nil
	})
}
