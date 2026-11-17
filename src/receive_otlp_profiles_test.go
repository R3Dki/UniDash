package unidash

import (
	"bufio"
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
)

// otlpProfilesProtoT is an ExportProfilesServiceRequest: one profile of host desk, whose samples are main;work
// seen three times (timestamps) in service api, and main twice (values) without a service.
func otlpProfilesProtoT() []byte {
	strs := []string{"", "samples", "count", "cpu", "nanoseconds", "main", "work", "main.go", "service.name", "api", "thread.name", "worker-1"}
	var dict []byte
	dict = append(dict, pbLenT(1, nil)...) // mapping 0, none
	dict = append(dict, pbLenT(1, catT(pbVarT(4, 7)))...)
	dict = append(dict, pbLenT(2, nil)...)                                                             // location 0
	dict = append(dict, pbLenT(2, catT(pbVarT(1, 1), pbLenT(3, catT(pbVarT(1, 1), pbVarT(2, 3)))))...) // main, line 3
	dict = append(dict, pbLenT(2, pbLenT(3, catT(pbVarT(1, 2), pbVarT(2, 10))))...)                    // work, line 10
	dict = append(dict, pbLenT(3, nil)...)                                                             // function 0
	dict = append(dict, pbLenT(3, catT(pbVarT(1, 5), pbVarT(3, 7)))...)
	dict = append(dict, pbLenT(3, catT(pbVarT(1, 6), pbVarT(3, 7)))...)
	for _, s := range strs {
		dict = append(dict, pbStrT(5, s)...)
	}
	dict = append(dict, pbLenT(6, nil)...) // attribute 0
	dict = append(dict, pbLenT(6, catT(pbVarT(1, 8), pbLenT(2, pbStrT(1, "api"))))...)
	dict = append(dict, pbLenT(6, catT(pbVarT(1, 10), pbLenT(2, pbStrT(1, "worker-1"))))...)
	dict = append(dict, pbLenT(7, nil)...)                     // stack 0
	dict = append(dict, pbLenT(7, pbLenT(1, []byte{2, 1}))...) // work, then main: leaf first, packed
	dict = append(dict, pbLenT(7, pbLenT(1, []byte{1}))...)

	ts := make([]byte, 0, 24)
	for i := range 3 {
		ts = append(ts, pbFixT(0, uint64(1_700_000_000e9+i))[1:]...)
	}
	profile := catT(
		pbLenT(1, catT(pbVarT(1, 1), pbVarT(2, 2))),
		pbLenT(2, catT(pbVarT(1, 1), pbLenT(3, []byte{1, 2}), pbLenT(5, ts))),
		pbLenT(2, catT(pbVarT(1, 2), pbLenT(2, []byte{2}))),
		pbFixT(3, 1_700_000_000e9), pbVarT(4, 10e9),
		pbLenT(5, catT(pbVarT(1, 3), pbVarT(2, 4))), pbVarT(6, 10_000_000),
	)
	resource := pbLenT(1, pbLenT(1, catT(pbStrT(1, "host.name"), pbLenT(2, pbStrT(1, "desk")))))
	return catT(pbLenT(1, catT(resource, pbLenT(2, pbLenT(2, profile)))), pbLenT(2, dict))
}

const otlpProfilesJSONT = `{"resourceProfiles":[{"resource":{"attributes":[{"key":"host.name","value":{"stringValue":"desk"}}]},
 "scopeProfiles":[{"scope":{},"profiles":[{"sampleType":{"typeStrindex":1,"unitStrindex":2},"periodType":{"typeStrindex":3,"unitStrindex":4},
 "period":"10000000","timeUnixNano":"1700000000000000000","durationNano":"10000000000",
 "samples":[{"stackIndex":1,"attributeIndices":[1,2],"timestampsUnixNano":["1700000000000000000","1700000000000000001","1700000000000000002"]},
  {"stackIndex":2,"values":["2"]}]}]}]}],
 "dictionary":{"mappingTable":[{},{"filenameStrindex":7}],"locationTable":[{},{"lines":[{"functionIndex":1,"line":"3"}]},{"lines":[{"functionIndex":2,"line":"10"}]}],
 "functionTable":[{},{"nameStrindex":5,"filenameStrindex":7},{"nameStrindex":6,"filenameStrindex":7}],
 "stringTable":["","samples","count","cpu","nanoseconds","main","work","main.go","service.name","api","thread.name","worker-1"],
 "attributeTable":[{},{"keyStrindex":8,"value":{"stringValue":"api"}},{"keyStrindex":10,"value":{"stringValue":"worker-1"}}],
 "stackTable":[{},{"locationIndices":[2,1]},{"locationIndices":[1]}]}}`

func TestOTLPProfiles(t *testing.T) {
	for _, tt := range []struct {
		name  string
		body  []byte
		proto bool
	}{{"protobuf", otlpProfilesProtoT(), true}, {"JSON", []byte(otlpProfilesJSONT), false}} {
		ms, err := otlpProfiles(tt.body, tt.proto, pprofRcvBytes)
		if err != nil || len(ms) != 2 {
			t.Fatalf("%s: %v, %d profiles", tt.name, err, len(ms))
		}
		api, rest := ms[0], ms[1]
		if api.Labels["service.name"] != "api" || api.Labels["host.name"] != "desk" || rest.Labels["service.name"] != "" || api.TS != "2023-11-14T22:13:20Z" {
			t.Errorf("%s: labels %v and %v at %s", tt.name, api.Labels, rest.Labels, api.TS)
		}
		if got := stacksOf(t, api.Pprof); len(got) != 1 || got["main;work"] != 3 {
			t.Errorf("%s: api's stacks %v", tt.name, got)
		}
		if got := stacksOf(t, rest.Pprof); got["main"] != 2 {
			t.Errorf("%s: the other stacks %v", tt.name, got)
		}
		p, _ := decodePprof(api.Pprof)
		if len(p.samples[0].labels) != 1 || p.strs[p.samples[0].labels[0].key] != "thread.name" || p.durationNanos != 10e9 {
			t.Errorf("%s: sample labels %v, duration %d", tt.name, p.samples[0].labels, p.durationNanos)
		}
		parts, _ := splitProfile(api.Pprof)
		if len(parts) != 1 || parts[0].typeID != "process_cpu:samples:count:cpu:nanoseconds" {
			t.Errorf("%s: type %+v", tt.name, parts)
		}
	}
	if _, err := otlpProfiles([]byte(strings.Replace(otlpProfilesJSONT, `"stackIndex":2`, `"stackIndex":9`, 1)), false, pprofRcvBytes); err == nil {
		t.Error("an index out of range passed")
	}

	var buf bytes.Buffer
	h := rcvHandler(rcvConfig{kind: "otlp"}, &rcvOut{w: bufio.NewWriter(&buf)})
	for _, path := range []string{"/v1development/profiles", "/v1/profiles"} {
		r := httptest.NewRequest("POST", path, bytes.NewReader(otlpProfilesProtoT()))
		r.Header.Set("Content-Type", "application/x-protobuf")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/x-protobuf" {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if n := strings.Count(buf.String(), `{"profiles":[`); n != 2 {
		t.Errorf("printed %d messages:\n%s", n, buf.String())
	}
}
