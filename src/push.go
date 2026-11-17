package unidash

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Logs pushed to UniDash's own port: Loki's push API (POST /loki/api/v1/push) and OpenTelemetry
// logs over HTTP (POST /v1/logs), with an API token whose user may see the push module. They go
// to the built-in log feed server/push, so Promtail, Alloy or an OpenTelemetry exporter can point
// straight at UniDash. (The loki and otlp modules do the same on a port of their own, with a key.)
// Spans and profiles pushed the same way go to server/push's span and profile streams (signalPush).

const pushModule = "push"

var pushManifest = Manifest{Name: "Pushed logs", Description: "Logs pushed to UniDash's own port with the Loki or OpenTelemetry API.",
	Keep: 500, Size: [2]int{6, 4}, Capabilities: []string{"read"},
	Logs: &LogSpec{Labels: map[string]string{"service_name": "", "job": "", "host": "", "container": "", "app": "", "namespace": ""}},
	// The pyroscope module's profile labels, and OpenTelemetry's that spans get by default.
	Profiles: &SignalSpec{Labels: map[string]string{"env": "", "region": "", "namespace": "", "instance": "",
		"service_namespace": "service.namespace", "deployment_environment": "deployment.environment"}}}

func init() {
	if err := pushManifest.check(pushModule); err != nil {
		panic(err)
	}
}

// pushHandler takes one kind of push ("loki" or "otlp").
func (s *Server) pushHandler(kind string) http.HandlerFunc {
	c := rcvConfig{kind: kind, labels: map[string]bool{}}
	for _, l := range strings.Split(rcvDefaults[kind][1], ",") {
		c.labels[l] = true
	}
	sem := newRcvSlots()
	return func(w http.ResponseWriter, r *http.Request) {
		name, u := s.who(r)
		if u == nil || !u.canSee(pushModule) {
			w.Header().Set("WWW-Authenticate", `Basic realm="unidash"`)
			http.Error(w, "send an API token (full access) of a user who may see pushed logs", http.StatusUnauthorized)
			return
		}
		release, err := sem.take(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusRequestTimeout)
			return
		}
		release = sync.OnceFunc(release) // freed before waiting for the disk, below
		defer release()
		body, status, err := rcvBody(w, r)
		proto := strings.Contains(r.Header.Get("Content-Type"), "protobuf")
		var es []rcvEntry
		if err == nil {
			decode := c.loki
			if kind == "otlp" {
				decode = c.otlp
			}
			if es, err = decode(body, proto); err != nil {
				status = http.StatusBadRequest
			}
		}
		if err != nil {
			http.Error(w, err.Error(), status)
			return
		}
		// Each entry's bytes as printed, labels and fields too, for the bytes quota: counted, not printed. The decoders
		// kept the configured labels already (keep), with this c.
		sizes, size, printed := make([]int, len(es)), 0, true
		for i := range es {
			var ok bool
			sizes[i], ok = es[i].jsonLen()
			printed = printed && ok
			size += sizes[i]
		}
		if err := s.pushQuota(u.inOrg(), name, u, len(es), size); err != nil { // quota.go
			http.Error(w, err.Error(), http.StatusTooManyRequests)
			return
		}
		f := s.hub.ensureIn(u.inOrg(), "server/"+pushModule, pushModule, false) // its organization's own (orgs.go)
		f.setKeep(pushManifest.Keep)
		// last is the seq to wait for: with "safe" durability a push is answered once its lines are on disk.
		var last int64
		for start := 0; start < len(es); { // messages under the size limit, as the receivers print them
			n, size := 0, 0
			for start+n < len(es) && (n == 0 || size < rcvBatch) {
				size += sizes[start+n]
				n++
			}
			var seq int64
			if ls := s.hub.logs.Load(); printed && ls != nil && ls.spec(pushModule) != nil {
				seq = s.hub.saveLines(ls, f, pushedLines(es[start:start+n], time.Now().UnixNano(), s.hub.rules.Load().MaxLogLine), len(es)-start-n)
			} else { // {"lines":[…]} of the entries printed: what json.Marshal of the map prints
				js := make([][]byte, n)
				for i := range js {
					es[start+i].dated()
					js[i], _ = json.Marshal(es[start+i])
				}
				seq = s.hub.publish(f, append(append([]byte(`{"lines":[`), bytes.Join(js, []byte(","))...), "]}"...))
			}
			last = max(last, seq)
			start += n
		}
		release() // waiting takes neither CPU nor memory, and pushes waiting together share a sync
		if ls := s.hub.logs.Load(); ls != nil {
			if err := ls.waitSaved(r.Context(), last); err != nil {
				http.Error(w, "the lines weren't saved: "+err.Error(), http.StatusServiceUnavailable)
				return
			}
		}
		if kind == "loki" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if proto {
			w.Header().Set("Content-Type", "application/x-protobuf")
			return
		}
		io.WriteString(w, "{}")
	}
}

// pushedLines is what pushManifest.Logs.parse makes of {"lines": es} printed as JSON, pushHandler's message, without
// printing and reading that JSON (a third of a busy push's work). Strings come out valid UTF-8, an invalid byte
// becoming U+FFFD, as json.Marshal makes them. A time the decoder left as a number (ns) is the time printing it and
// reading it back gives. TestPushedLines holds it to parse.
func pushedLines(es []rcvEntry, now int64, maxLine int) []parsedLine {
	sp := pushManifest.Logs // its labels' paths are "": each one is in the entry's labels
	out := make([]parsedLine, len(es))
	var same *rcvEntry // the entry whose labels made the line before's, when they made no fields
	for i := range es {
		e := &es[i]
		l := parsedLine{ts: now, line: jsonValid(e.Line)}
		ts, ok := e.ns, e.ns > 0
		if e.TS != "" {
			ts, ok = parseLogTime(e.TS)
		}
		if ok {
			l.ts = min(ts, now+int64(futureLog))
		}
		level := normLevel(jsonValid(e.Level))
		if level == "" {
			level = detectLevel(l.line)
		}
		var fields map[string]any // made when there are some
		field := func(k string, v any) {
			if fields == nil {
				fields = map[string]any{}
			}
			fields[k] = v
		}
		if same != nil && out[i-1].labels["level"] == level && (sameMap(e.Labels, same.Labels) || maps.Equal(e.Labels, same.Labels)) {
			l.labels = out[i-1].labels // a stream's lines share one map: what takes lines only reads their labels
		} else {
			l.labels, same = map[string]string{"level": level}, nil
			for name := range sp.Labels {
				if v, ok := e.Labels[name]; ok {
					if v = jsonValid(v); v != "" && len(v) <= 128 && !strings.ContainsRune(v, 0) {
						l.labels[name] = v
					} else if v != "" {
						field(name, v) // too long for a label, or with a character labels can't hold
					}
				}
			}
			for k, v := range e.Labels {
				if _, ok := sp.Labels[k]; !ok {
					field(k, jsonValid(v))
				}
			}
			if fields == nil {
				same = e
			}
		}
		for k, v := range e.Fields {
			field(k, v)
		}
		if len(fields) > 0 {
			l.fields, _ = json.Marshal(fields)
		}
		if maxLine > 0 && len(l.line) > maxLine {
			l.line = cutUTF8(l.line, maxLine) + "…"
		}
		out[i] = l
	}
	return out
}

// sameMap says whether a and b are one map, not only equal ones: the decoders give a stream's entries one.
func sameMap(a, b map[string]string) bool {
	return reflect.ValueOf(a).UnsafePointer() == reflect.ValueOf(b).UnsafePointer()
}

// jsonValid is s as json.Marshal prints it and json.Unmarshal reads it back: each invalid UTF-8 byte is U+FFFD.
func jsonValid(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	for _, r := range s { // an invalid byte comes as utf8.RuneError, one byte wide
		b.WriteRune(r)
	}
	return b.String()
}

// signalPush takes one kind of span or profile push to UniDash's own port, with an API token as pushHandler's, into
// server/push's span and profile streams (spanstore.go): decode reads the request, whose body it's given (nil
// without readBody: it reads it itself), and reply answers once they're saved, with the spans the decoder refused.
// fail answers errors (nil: http.Error).
func (s *Server) signalPush(readBody bool, decode func(r *http.Request, body []byte) ([]traceSpan, []profileEntry, error), reply func(w http.ResponseWriter, r *http.Request, d *droppedSpans),
	fail func(w http.ResponseWriter, msg string, status int)) http.HandlerFunc {
	if fail == nil {
		fail = http.Error
	}
	sem := newRcvSlots()
	return func(w http.ResponseWriter, r *http.Request) {
		name, u := s.who(r)
		if u == nil || !u.canSee(pushModule) {
			w.Header().Set("WWW-Authenticate", `Basic realm="unidash"`)
			fail(w, "send an API token (full access) of a user who may see pushed logs", http.StatusUnauthorized)
			return
		}
		ls := s.hub.logs.Load()
		if ls == nil {
			fail(w, "the log store isn't open", http.StatusServiceUnavailable)
			return
		}
		release, err := sem.take(w, r)
		if err != nil {
			fail(w, err.Error(), http.StatusRequestTimeout)
			return
		}
		release = sync.OnceFunc(release) // freed before waiting for the disk, below
		defer release()
		var body []byte
		var status int
		if readBody {
			body, status, err = rcvBody(w, r)
		}
		var spans []traceSpan
		var profs []profileEntry
		var d *droppedSpans
		if err == nil {
			if spans, profs, err = decode(r, body); errors.As(err, &d) {
				err = nil // the spans it kept go on
			} else if err != nil {
				status = http.StatusBadRequest
			}
		}
		if err != nil {
			fail(w, err.Error(), status)
			return
		}
		size := 0
		for _, p := range profs {
			size += len(p.pprof)
		}
		org, counts := u.inOrg(), []rateCount{{"spans", len(spans)}, {"profilebytes", size}}
		if err := s.pushQuotaOf(org, name, u, counts); err != nil { // quota.go
			fail(w, err.Error(), http.StatusTooManyRequests)
			return
		}
		f := s.hub.ensureIn(org, "server/"+pushModule, pushModule, false) // its organization's own (orgs.go)
		f.setKeep(pushManifest.Keep)
		s.intakeAll(f, org, counts) // counted; not held, as the push was at the door
		if !s.hub.unsaved(f) {
			seq1, err1 := ls.appendSpans(org, f.id, pushModule, spans, nil)
			seq2, err2 := ls.appendProfiles(org, f.id, pushModule, profs, pushManifest.Profiles)
			err = errors.Join(err1, err2)
			release()
			if werr := ls.waitSaved(r.Context(), max(seq1, seq2)); werr != nil { // with "safe" durability, answered once on disk
				err = werr
			}
			s.hub.saved(f, err)
		}
		var part partlySaved
		var bad refusal
		switch {
		case errors.As(err, &bad) && !errors.As(err, &part):
			fail(w, err.Error(), http.StatusBadRequest)
		case err != nil && !errors.As(err, &part):
			fail(w, err.Error(), http.StatusServiceUnavailable)
		default:
			reply(w, r, d)
		}
	}
}

// signalRoutes registers the span and profile pushes on UniDash's own port, with the receivers' decoders
// (receive_*.go).
func (s *Server) signalRoutes(mux *http.ServeMux) {
	ctype := func(r *http.Request) string { return r.Header.Get("Content-Type") }
	limit := func() int { return cmp.Or(s.rule().MaxProfile, pprofMaxBytes) } // what a pprof may unzip to: Longest profile
	spans := func(decode func(r *http.Request, body []byte) ([]traceSpan, error), code int) http.HandlerFunc {
		return s.signalPush(true, func(r *http.Request, body []byte) ([]traceSpan, []profileEntry, error) {
			ss, err := decode(r, body)
			return ss, nil, err
		}, func(w http.ResponseWriter, r *http.Request, d *droppedSpans) {
			if code == 0 { // OTLP's answer, with its partial success
				otlpReply(w, strings.Contains(ctype(r), "protobuf"), d)
				return
			}
			w.WriteHeader(code)
		}, nil)
	}
	mux.HandleFunc("POST /v1/traces", spans(func(r *http.Request, b []byte) ([]traceSpan, error) {
		return otlpTraces(b, strings.Contains(ctype(r), "protobuf"))
	}, 0))
	zipkin := spans(func(r *http.Request, b []byte) ([]traceSpan, error) { return zipkinSpans(b, ctype(r)) }, http.StatusAccepted)
	mux.HandleFunc("POST /api/v2/spans", zipkin)
	mux.HandleFunc("POST /api/v1/spans", zipkin) // v1 JSON: the decoder tells them apart
	mux.HandleFunc("POST /api/traces", spans(func(_ *http.Request, b []byte) ([]traceSpan, error) { return jaegerThriftSpans(b) }, http.StatusAccepted))
	profiles := func(readBody bool, decode func(r *http.Request, body []byte) ([]profileMsg, error), reply func(w http.ResponseWriter, r *http.Request),
		fail func(w http.ResponseWriter, msg string, status int)) http.HandlerFunc {
		return s.signalPush(readBody, func(r *http.Request, body []byte) ([]traceSpan, []profileEntry, error) {
			ms, err := decode(r, body)
			now := time.Now().UnixNano()
			out := make([]profileEntry, len(ms))
			for i, m := range ms {
				ts, ok := parseLogTime(m.TS)
				if !ok {
					ts = now
				}
				out[i] = profileEntry{ts, m.Labels, m.Pprof}
			}
			return nil, out, err
		}, func(w http.ResponseWriter, r *http.Request, _ *droppedSpans) { reply(w, r) }, fail)
	}
	otlp := profiles(true, func(r *http.Request, b []byte) ([]profileMsg, error) {
		return otlpProfiles(b, strings.Contains(ctype(r), "protobuf"), limit())
	},
		func(w http.ResponseWriter, r *http.Request) {
			otlpReply(w, strings.Contains(ctype(r), "protobuf"), nil)
		}, nil)
	mux.HandleFunc("POST /v1/profiles", otlp)
	mux.HandleFunc("POST /v1development/profiles", otlp)
	mux.HandleFunc("POST /ingest", profiles(false, func(r *http.Request, _ []byte) ([]profileMsg, error) {
		return pyroscopeIngest(r, s.profileBaser(r), limit())
	},
		func(w http.ResponseWriter, r *http.Request) {}, nil))
	// Connect unary, protobuf or JSON, as Grafana Alloy's pyroscope.write sends.
	// shortcut: no gRPC on the main port (Alloy uses Connect by default); the pyroscope module takes gRPC pushes.
	mux.HandleFunc("POST /push.v1.PusherService/Push", profiles(true, func(r *http.Request, b []byte) ([]profileMsg, error) {
		return pyroscopePushBody(b, connectProto(r), s.profileBaser(r), limit())
	}, func(w http.ResponseWriter, r *http.Request) { connectReply(w, r, nil, struct{}{}) }, func(w http.ResponseWriter, msg string, status int) {
		code := map[int]string{http.StatusBadRequest: "invalid_argument", http.StatusUnauthorized: "unauthenticated",
			http.StatusTooManyRequests: "resource_exhausted", http.StatusRequestEntityTooLarge: "resource_exhausted"}[status]
		connectFail(w, status, cmp.Or(code, "unavailable"), msg)
	}))
}
