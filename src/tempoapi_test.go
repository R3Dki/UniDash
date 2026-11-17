package unidash

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTempoAPI(t *testing.T) {
	t.Parallel()
	_, do, starts, _ := spanRig(t)
	rng := fmt.Sprintf("&start=%d&end=%d", time.Now().Unix()-600, time.Now().Unix()+1)
	if code, body := do("/api/echo", ""); code != 200 || body != "echo" {
		t.Errorf("echo: %d %s", code, body)
	}
	if _, body := do("/api/status/buildinfo", ""); !strings.Contains(body, `"version":"2.7.0"`) {
		t.Errorf("buildinfo: %s", body)
	}
	if code, _ := do("/api/search?q="+urlq(`{}`)+rng, ""); code != 401 {
		t.Errorf("no login: %d", code)
	}

	type search struct {
		Traces []struct {
			TraceID, RootServiceName, RootTraceName, StartTimeUnixNano string
			DurationMs                                                 int
			SpanSets                                                   []struct {
				Spans []struct {
					SpanID, Name, StartTimeUnixNano, DurationNanos string
					Attributes                                     []map[string]any
				}
				Matched    int
				Attributes []map[string]any
			}
			SpanSet      map[string]any
			ServiceStats map[string]map[string]int
		}
		Metrics map[string]any
	}
	get := func(path string) (search, string) {
		code, body := do(path+rng, "sess")
		var s search
		if code != 200 || json.Unmarshal([]byte(body), &s) != nil {
			t.Errorf("%s: %d %s", path, code, body)
		}
		return s, body
	}
	s, body := get("/api/search?q=" + urlq(`{ status = error && span.db.system = "postgres" }`))
	if len(s.Traces) != 4 {
		t.Fatalf("search: %s", body)
	}
	tr := s.Traces[0]
	sp := tr.SpanSets[0].Spans[0]
	if tr.TraceID != traceIDOf(starts[0]) || tr.RootServiceName != "frontend" || tr.RootTraceName != "GET /" || tr.StartTimeUnixNano != fmt.Sprint(starts[0]) ||
		tr.DurationMs != 100 || tr.SpanSets[0].Matched != 1 || tr.SpanSet == nil || tr.ServiceStats["api"]["spanCount"] != 3 || tr.ServiceStats["api"]["errorCount"] != 1 ||
		sp.SpanID != "000000000000000d" || sp.Name != "SELECT" || sp.DurationNanos != "50000000" || sp.StartTimeUnixNano != fmt.Sprint(starts[0]+20e6) {
		t.Errorf("trace: %s", body)
	}
	if b, _ := json.Marshal(sp.Attributes); string(b) != `[{"key":"status","value":{"stringValue":"error"}},{"key":"db.system","value":{"stringValue":"postgres"}}]` {
		t.Errorf("attributes: %s", b)
	}
	if s, body := get("/api/search?q=" + urlq(`{} | by(resource.service.name)`) + "&limit=1&spss=2"); len(s.Traces) != 1 || len(s.Traces[0].SpanSets) != 2 ||
		len(s.Traces[0].SpanSets[1].Spans) != 2 || fmt.Sprint(s.Traces[0].SpanSets[1].Attributes) != "[map[key:by(resource.service.name) value:map[stringValue:api]]]" {
		t.Errorf("by: %s", body)
	}
	for _, c := range []struct {
		q    string
		want int
	}{
		{`tags=` + urlq(`service.name="api"`) + `&minDuration=50ms&limit=1`, 1},
		{`tags=http.status_code=500`, 4},
		{`tags=` + urlq(`status.code=error name="SELECT"`), 4},
		{`tags=http.status_code=404`, 0},
		{`maxDuration=1s`, 4},
		{`minDuration=1s`, 0},
	} {
		if s, body := get("/api/search?" + c.q); len(s.Traces) != c.want {
			t.Errorf("%s: %s", c.q, body)
		}
	}
	if code, _ := do("/api/search?minDuration=soon"+rng, "sess"); code != 400 {
		t.Errorf("bad duration: %d", code)
	}

	for _, c := range []struct{ path, want string }{
		{"/api/search/tags?", `"tagNames":["cache.hit","db.system","deployment.environment","http.method","http.status_code","service.name"]`},
		{"/api/v2/search/tags?scope=resource", `{"scopes":[{"name":"resource","tags":["deployment.environment","service.name"]}]}`},
		{"/api/search/tag/service.name/values?", `{"tagValues":["api","frontend"]}`},
		{"/api/v2/search/tag/resource.service.name/values?", `{"tagValues":[{"type":"string","value":"api"},{"type":"string","value":"frontend"}]}`},
		{"/api/v2/search/tag/name/values?q=" + urlq(`{ resource.service.name = "frontend" }`), `{"tagValues":[{"type":"string","value":"GET /"},{"type":"string","value":"GET /api"}]}`},
		{"/api/v2/search/tag/kind/values?", `{"tagValues":[{"type":"keyword","value":"client"},{"type":"keyword","value":"internal"},{"type":"keyword","value":"server"}]}`},
	} {
		if _, body := do(c.path+rng, "sess"); !strings.Contains(body, c.want) {
			t.Errorf("%s: %s", c.path, body)
		}
	}
	if _, body := do("/api/v2/search/tags?"+rng, "sess"); !strings.Contains(body, `{"name":"intrinsic","tags":["duration","event:name","event:timeSinceStart","instrumentation:name"`) {
		t.Errorf("intrinsics: %s", body)
	}

	// A trace by id: OTLP JSON, by resource; protobuf when asked.
	id := traceIDOf(starts[1])
	code, body := do("/api/traces/"+id, "sess")
	var v1 struct {
		Batches []struct {
			Resource struct {
				Attributes []map[string]any
			}
			ScopeSpans []struct {
				Spans []map[string]any
			}
		}
	}
	if code != 200 || json.Unmarshal([]byte(body), &v1) != nil || len(v1.Batches) != 2 || len(v1.Batches[0].ScopeSpans[0].Spans) != 2 || len(v1.Batches[1].ScopeSpans[0].Spans) != 3 {
		t.Fatalf("trace: %d %s", code, body)
	}
	if !strings.Contains(body, `{"key":"service.name","value":{"stringValue":"api"}}`) || !strings.Contains(body, `"kind":"SPAN_KIND_SERVER"`) ||
		!strings.Contains(body, `"status":{"code":"STATUS_CODE_ERROR","message":"connection refused"}`) || !strings.Contains(body, `"traceId":"`+id+`"`) ||
		!strings.Contains(body, `{"key":"http.status_code","value":{"intValue":"500"}}`) || !strings.Contains(body, `{"key":"cache.hit","value":{"boolValue":true}}`) ||
		!strings.Contains(body, fmt.Sprintf(`"startTimeUnixNano":"%d"`, starts[1])) || !strings.Contains(body, `"parentSpanId":"000000000000000a"`) {
		t.Errorf("trace JSON: %s", body)
	}
	if _, body := do("/api/v2/traces/"+id, "sess"); !strings.HasPrefix(body, `{"trace":{"resourceSpans":[{"resource"`) {
		t.Errorf("v2 trace: %s", body)
	}
	if code, _ := do("/api/traces/"+strings.Repeat("e", 32), "sess"); code != 404 {
		t.Errorf("missing trace: %d", code)
	}
	_, pb := do("/api/traces/"+id, "sess", "Accept", "application/protobuf")
	raw, _ := hex.DecodeString(id)
	if pb == "" || pb[0] != 0x0a || !strings.Contains(pb, "SELECT") || !strings.Contains(pb, string(raw)) || !strings.Contains(pb, "connection refused") {
		t.Errorf("protobuf: %q", pb)
	}
	_, pb2 := do("/api/v2/traces/"+id, "sess", "Accept", "application/protobuf")
	if n, w := binary.Uvarint([]byte(pb2[1:])); pb2[0] != 0x0a || int(n) != len(pb) || pb2[1+w:] != pb {
		t.Errorf("v2 protobuf wraps the trace: %q", pb2)
	}

	// Metrics: a range of samples, or one value.
	code, body = do("/api/metrics/query_range?q="+urlq(`{ kind = server } | count_over_time() by (resource.service.name)`)+rng+"&step=600", "sess")
	if code != 200 || !strings.Contains(body, `"labels":[{"key":"resource.service.name","value":{"stringValue":"api"}}]`) ||
		!strings.Contains(body, `"promLabels":"{resource.service.name=\"api\"}"`) || !strings.Contains(body, `"timestampMs":"`) || !strings.Contains(body, `"value":4}`) ||
		!strings.Contains(body, `"exemplars":[{"labels":[{"key":"trace:id","value":{"stringValue":"`) || !strings.Contains(body, `{"key":"span:id","value":{"stringValue":"`) {
		t.Errorf("query_range: %d %s", code, body)
	}
	code, body = do("/api/metrics/query?q="+urlq(`{ kind = server } | quantile_over_time(duration, 0.5) by (resource.service.name)`)+rng, "sess")
	if code != 200 || !strings.Contains(body, `{"labels":[{"key":"p","value":{"doubleValue":0.5}},{"key":"resource.service.name","value":{"stringValue":"frontend"}}],"promLabels":"{p=\"0.5\", resource.service.name=\"frontend\"}","value":0.1}`) {
		t.Errorf("instant: %d %s", code, body)
	}
	if code, _ := do("/api/metrics/query_range?q="+urlq(`{ kind = server }`)+rng, "sess"); code != 400 {
		t.Errorf("a search isn't a metrics query: %d", code)
	}
}

// TestTempoStreaming calls Tempo's streaming gRPC methods as Grafana's Tempo data source does: HTTP/2 (here without
// TLS), framed protobuf, the status in the trailers.
func TestTempoStreaming(t *testing.T) {
	t.Parallel()
	s, _, starts, _ := spanRig(t)
	ts := httptest.NewUnstartedServer(s.handler())
	ts.Config.Protocols = new(http.Protocols)
	ts.Config.Protocols.SetHTTP1(true)
	ts.Config.Protocols.SetUnencryptedHTTP2(true)
	ts.Start()
	t.Cleanup(ts.Close)
	tr := &http.Transport{Protocols: new(http.Protocols)}
	tr.Protocols.SetUnencryptedHTTP2(true)
	client := &http.Client{Transport: tr}
	call := func(method, session string, msg []byte) (string, []byte) {
		body := append(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(msg))), msg...)
		req, _ := http.NewRequest("POST", ts.URL+"/tempopb.StreamingQuerier/"+method, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/grpc")
		req.Header.Set("Te", "trailers")
		if session != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: session})
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.ProtoMajor != 2 {
			t.Errorf("%s over HTTP/%d", method, resp.ProtoMajor)
		}
		status := cmp.Or(resp.Header.Get("Grpc-Status"), resp.Trailer.Get("Grpc-Status"))
		if len(b) < 5 {
			return status, nil
		}
		return status, b[5 : 5+binary.BigEndian.Uint32(b[1:5])]
	}
	now := time.Now()
	window := append(pbVarT(5, uint64(now.Unix()-600)), pbVarT(6, uint64(now.Unix()+1))...)

	type trace struct {
		id, root string
		ms       uint64
		matched  []uint64
		spans    []string
	}
	traces := func(reply []byte) (out []trace) {
		rcvPB(reply, func(f int, _ uint64, b []byte) error {
			if f != 1 {
				return nil
			}
			var tr trace
			rcvPB(b, func(f int, v uint64, b []byte) error {
				switch f {
				case 1:
					tr.id = string(b)
				case 2:
					tr.root = string(b)
				case 5:
					tr.ms = v
				case 7:
					rcvPB(b, func(f int, v uint64, b []byte) error {
						if f == 2 {
							tr.matched = append(tr.matched, v)
						} else if f == 1 {
							rcvPB(b, func(f int, _ uint64, b []byte) error {
								if f == 1 {
									tr.spans = append(tr.spans, string(b))
								}
								return nil
							})
						}
						return nil
					})
				}
				return nil
			})
			out = append(out, tr)
			return nil
		})
		return out
	}
	status, reply := call("Search", "sess", append(append(pbStrT(8, `{ status = error }`), pbVarT(4, 2)...), window...))
	got := traces(reply)
	if status != "0" || len(got) != 2 || got[0].id != traceIDOf(starts[0]) || got[0].root != "frontend" || got[0].ms != 100 ||
		fmt.Sprint(got[0].matched) != "[1]" || fmt.Sprint(got[0].spans) != "[000000000000000d]" {
		t.Errorf("search: %s %+v", status, got)
	}
	tags := pbLenT(1, append(pbStrT(1, "service.name"), pbStrT(2, "api")...))
	if status, reply := call("Search", "sess", append(append(tags, pbVarT(2, 50)...), window...)); status != "0" || len(traces(reply)) != 4 {
		t.Errorf("search by tags: %s %+v", status, traces(reply))
	}
	if status, _ := call("Search", "", window); status != "16" {
		t.Errorf("no login: %s", status)
	}
	if status, _ := call("Search", "sess", pbStrT(8, `{ nope }`)); status != "3" {
		t.Errorf("bad query: %s", status)
	}
	if status, _ := call("SearchTagsV2", "sess", nil); status != "12" {
		t.Errorf("tags: %s", status)
	}

	// Metrics: series of samples, and an instant query's values.
	type series struct {
		labels    map[string]string
		values    []float64
		exemplars int
	}
	decode := func(reply []byte, sampleField int) (out []series) {
		rcvPB(reply, func(f int, _ uint64, b []byte) error {
			if f != 1 {
				return nil
			}
			sr := series{labels: map[string]string{}}
			rcvPB(b, func(f int, v uint64, b []byte) error {
				switch {
				case f == 1:
					var k, val string
					rcvPB(b, func(f int, _ uint64, b []byte) error {
						if f == 1 {
							k = string(b)
						} else {
							rcvPB(b, func(f int, v uint64, b []byte) error {
								val = fmt.Sprint(f, ":", string(b), math.Float64frombits(v)) // which AnyValue field, and its value
								return nil
							})
						}
						return nil
					})
					sr.labels[k] = val
				case f == 2 && sampleField == 2: // Sample{value=1 double, timestamp_ms=2}
					rcvPB(b, func(f int, v uint64, _ []byte) error {
						if f == 1 {
							sr.values = append(sr.values, math.Float64frombits(v))
						} else if f == 2 && (v < uint64(now.Add(-11*time.Minute).UnixMilli()) || v > uint64(now.UnixMilli())) {
							t.Errorf("a sample's timestamp_ms %d", v)
						}
						return nil
					})
				case f == 2:
					sr.values = append(sr.values, math.Float64frombits(v))
				case f == 4:
					sr.exemplars++
				}
				return nil
			})
			out = append(out, sr)
			return nil
		})
		return out
	}
	ns := append(pbVarT(2, uint64(now.Add(-10*time.Minute).UnixNano())), pbVarT(3, uint64(now.UnixNano()))...)
	status, reply = call("MetricsQueryRange", "sess", append(append(pbStrT(1, `{ kind = server } | count_over_time() by (resource.service.name)`), ns...), pbVarT(4, 600e9)...))
	ss := decode(reply, 2)
	if status != "0" || len(ss) != 2 || ss[0].labels["resource.service.name"] != "1:api0" || ss[0].values[len(ss[0].values)-1] != 4 || ss[0].exemplars == 0 {
		t.Errorf("query range: %s %+v", status, ss)
	}
	status, reply = call("MetricsQueryInstant", "sess", append(pbStrT(1, `{ kind = server } | quantile_over_time(duration, 0.5) by (resource.service.name)`), ns...))
	ss = decode(reply, 0)
	if status != "0" || len(ss) != 2 || ss[1].labels["resource.service.name"] != "1:frontend0" || ss[1].labels["p"] != "4:0.5" || ss[1].values[0] != 0.1 {
		t.Errorf("instant: %s %+v", status, ss)
	}
}
