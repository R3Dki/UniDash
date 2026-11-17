package unidash

// Fuzz tests for what receivers take from anyone who can reach them: each input must decode and print in bounded
// memory and time for its size, not only without a panic. Run one with
// go test -run=^$ -fuzz=FuzzOTLPLogs -fuzztime=60s ./src/

import (
	"bufio"
	"bytes"
	"io"
	"net/http/httptest"
	"testing"
	"time"
)

// rcvFuzzMost is how much decoding and printing n bytes may allocate: a few hundred bytes for each (an empty record
// or span is two bytes, decoded and printed a few hundred), and what the caps allow a small input.
func rcvFuzzMost(n int) uint64 { return 32<<20 + 2048*uint64(n) }

const rcvFuzzTime = 5 * time.Second // generous: fuzzing runs a worker on every core

func rcvFuzzOut() *rcvOut { return &rcvOut{w: bufio.NewWriter(io.Discard)} }

func FuzzOTLPLogs(f *testing.F) {
	f.Add(otlpProtoT(), true)
	f.Add([]byte(otlpJSONT), false)
	f.Add(otlpLogsT(3, "v", 4, 2), true)
	f.Add([]byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"arrayValue":{"values":[{"kvlistValue":{"values":[{"key":"a","value":{"intValue":1}}]}}]}}}]}]}]}`), false)
	f.Fuzz(func(t *testing.T, b []byte, proto bool) {
		boundedT(t, "otlp logs", rcvFuzzMost(len(b)), rcvFuzzTime, func() {
			if es, err := otlpCfgT.otlp(b, proto); err == nil {
				rcvFuzzOut().emit(es)
			}
		})
	})
}

func FuzzOTLPTraces(f *testing.F) {
	f.Add(otlpTraceProtoT(), true)
	f.Add(catT(pbLenT(1, catT(pbLenT(1, pbLenT(1, catT(pbStrT(1, "k"), pbLenT(2, pbStrT(1, "v"))))), pbLenT(2, catT(spanT(0), spanT(1)))))), true)
	f.Add([]byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"a"}}]},"scopeSpans":[{"spans":[`+
		`{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","startTimeUnixNano":"1","endTimeUnixNano":"2","kind":"SPAN_KIND_SERVER",`+
		`"events":[{"name":"e"}],"links":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060709"}]}]}]}]}`), false)
	f.Fuzz(func(t *testing.T, b []byte, proto bool) {
		boundedT(t, "otlp traces", rcvFuzzMost(len(b)), rcvFuzzTime, func() { rcvFuzzOut().took(otlpTraces(b, proto)) })
	})
}

func FuzzZipkin(f *testing.F) {
	f.Add(zipkinProtoT(), true)
	f.Add([]byte(`[{"traceId":"0102030405060708","id":"0102030405060708","name":"get","timestamp":1,"duration":2,"kind":"SERVER",`+
		`"localEndpoint":{"serviceName":"a","ipv4":"10.0.0.1","port":80},"tags":{"k":"v"},"annotations":[{"timestamp":1,"value":"x"}]}]`), false)
	f.Add([]byte(`[{"traceId":"0102030405060708","id":"0102030405060708","name":"get","annotations":[{"timestamp":1,"value":"sr","endpoint":{"serviceName":"b"}},`+
		`{"timestamp":3,"value":"ss"}],"binaryAnnotations":[{"key":"ca","value":true,"endpoint":{"serviceName":"c"}},{"key":"n","value":3}]}]`), false)
	f.Fuzz(func(t *testing.T, b []byte, proto bool) {
		ctype := "application/json"
		if proto {
			ctype = "application/x-protobuf"
		}
		boundedT(t, "zipkin", rcvFuzzMost(len(b)), rcvFuzzTime, func() { rcvFuzzOut().took(zipkinSpans(b, ctype)) })
	})
}

func FuzzJaeger(f *testing.F) {
	f.Add(thEncT(false, thStruct, jaegerBatchT()), uint8(0))
	f.Add(jaegerAgentT(true), uint8(1))
	f.Add(jaegerAgentT(false), uint8(2))
	f.Add(jaegerProtoT(), uint8(3))
	f.Fuzz(func(t *testing.T, b []byte, mode uint8) {
		boundedT(t, "jaeger", rcvFuzzMost(len(b)), rcvFuzzTime, func() {
			switch mode % 4 {
			case 0:
				rcvFuzzOut().took(jaegerThriftSpans(b))
			case 1, 2:
				rcvFuzzOut().took(jaegerAgentSpans(b, mode%4 == 1))
			case 3:
				rcvFuzzOut().took(jaegerProtoSpans(b))
			}
		})
	})
}

func FuzzLoki(f *testing.F) {
	raw, _ := rcvSnappy(lokiProtoT(), 1<<20)
	f.Add([]byte(lokiJSONT), uint8(0))
	f.Add(raw, uint8(1))          // protobuf, snappied here: the fuzzer works on the protobuf
	f.Add(lokiProtoT(), uint8(2)) // snappy as it comes
	f.Fuzz(func(t *testing.T, b []byte, mode uint8) {
		boundedT(t, "loki", rcvFuzzMost(len(b)), rcvFuzzTime, func() {
			body := b
			if mode%3 == 1 {
				body = snappyLiteralT(b)
			}
			if es, err := lokiCfgT.loki(body, mode%3 != 0); err == nil {
				rcvFuzzOut().emit(es)
			}
		})
	})
}

func FuzzSyslog(f *testing.F) {
	for _, s := range []string{"<34>1 2023-11-14T22:13:20.003Z host app 12 ID47 [ex@1 a=\"b\\\"c\"][y z=\"1\"] hello\n",
		"57 <13>Nov  4 10:00:00 web1 sshd[123]: accepted\n<13>Nov 17 10:00:00 host app: hello\n", "12 <1>no newline", "<191>*Mar  1 2024 10:00:00.123: %SYS-5: x\n"} {
		f.Add([]byte(s))
	}
	now := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, b []byte) {
		boundedT(t, "syslog", rcvFuzzMost(len(b)), rcvFuzzTime, func() {
			out := rcvFuzzOut()
			out.emit([]rcvEntry{syslogCfgT.syslog(string(b), "h", now)}) // a UDP packet
			br := bufio.NewReader(bytes.NewReader(b))                    // a TCP stream
			for {
				msg, err := rcvFrame(br)
				if len(msg) > 0 {
					out.emit([]rcvEntry{syslogCfgT.syslog(string(msg), "h", now)})
				}
				if err != nil {
					return
				}
			}
		})
	})
}

func FuzzGRPCRead(f *testing.F) {
	f.Add(append([]byte{0, 0, 0, 0, 3}, "abc"...), false)
	gz := gzipT(bytes.Repeat([]byte("x"), 1000))
	f.Add(append([]byte{1, 0, 0, 0, byte(len(gz))}, gz...), true)
	f.Add([]byte{0, 0xff, 0xff, 0xff, 0xff}, false)
	f.Fuzz(func(t *testing.T, b []byte, gzip bool) {
		// a gzipped message may unzip to rcvMaxBody: that much, read as it grows, is allowed whatever the input
		boundedT(t, "grpc", 4*rcvMaxBody+rcvFuzzMost(len(b)), rcvFuzzTime, func() {
			r := httptest.NewRequest("POST", "/x", bytes.NewReader(b))
			if gzip {
				r.Header.Set("Grpc-Encoding", "gzip")
			}
			msg, err := grpcRead(httptest.NewRecorder(), r)
			if err == nil && len(msg) > rcvMaxBody {
				t.Errorf("a message of %d bytes", len(msg))
			}
		})
	})
}
