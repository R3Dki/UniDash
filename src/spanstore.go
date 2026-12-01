package unidash

// spanstore.go: spans and profiles in the log store (docs/plans/traces.md, Spans and Profiles in the store). They're
// entries of streams of their own, labelled __kind="span" or __kind="profile", which LogQL never matches
// (selectorMatch), so replication, shared storage, object storage, retention, the size limit, quotas, backups,
// organizations and deletes work for them as they do for log lines. A span chunk's filter column holds a Bloom filter
// of its trace ids (traceFilter), so finding a trace reads only the chunks that may hold it; a log chunk's holds its
// lines' tokens (logtokens.go).

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SignalSpec is "traces" or "profiles" in module.json: the module may print {"spans": [...]} or {"profiles": [...]}.
// Labels names what else labels their streams, besides service_name: label → for spans, an attribute (the
// resource's, else the span's; "" is the label with _ as .), for profiles a label the sender gives ("" is the label
// itself; dots may be _). Without any, service_namespace and deployment_environment.
type SignalSpec struct {
	Labels map[string]string `json:"labels,omitempty"`
}

var defaultSignalLabels = map[string]string{"service_namespace": "service.namespace", "deployment_environment": "deployment.environment"}

func (sp *SignalSpec) check(what string) error {
	if len(sp.Labels) > 15 {
		return fmt.Errorf("%s: at most 15 labels", what)
	}
	for name, path := range sp.Labels {
		if !labelRe.MatchString(name) || strings.HasPrefix(name, "__") || slices.Contains(builtinLabels, name) || name == "service_name" {
			return fmt.Errorf("%s: label %q: use lowercase letters, digits and _, not starting with __, and not service_name or %s",
				what, name, strings.Join(builtinLabels, ", "))
		}
		if len(path) > 128 {
			return fmt.Errorf("%s: label %q: path too long", what, name)
		}
	}
	return nil
}

// labels is the label → attribute map in effect.
func (sp *SignalSpec) labels() map[string]string {
	if sp == nil || len(sp.Labels) == 0 {
		return defaultSignalLabels
	}
	return sp.Labels
}

// streamKinds are what streams hold: log lines (no __kind label), spans and profiles.
var streamKinds = []string{"", "span", "profile"}

// kindWhere is an SQL condition on a stream's labels column (JSON, as json.Marshal writes it, in logs.sqlite and in
// shared storage's _log_streams) that holds for the streams of a kind, and the argument it takes.
func kindWhere(kind string) (cond, arg string) {
	if kind == "" {
		return "labels NOT LIKE ? ESCAPE '!'", `%"!_!_kind":%`
	}
	return "labels LIKE ? ESCAPE '!'", `%"!_!_kind":"` + kind + `"%`
}

// okLabel says whether a value can be a label's: not empty, at most 128 bytes, no NUL.
func okLabel(v string) bool { return v != "" && len(v) <= 128 && !strings.ContainsRune(v, 0) }

// ---- the trace id filter

const filterHashes = 7 // with 10 bits an id, about 1 % false positives

// traceFilter is a Bloom filter of trace ids: the number of hashes, then about 10 bits an id.
func traceFilter(ids map[string]bool) []byte {
	f := make([]byte, 1+(max(64, 10*len(ids))+7)/8)
	f[0] = filterHashes
	n := uint64(len(f)-1) * 8
	for id := range ids {
		h1, h2 := traceHash(id)
		for i := uint64(0); i < filterHashes; i++ {
			p := (h1 + i*h2) % n
			f[1+p/8] |= 1 << (p % 8)
		}
	}
	return f
}

// filterHas says whether a chunk with filter f may hold trace id; without a filter it may hold any, as may a log chunk
// with a token filter (logtokens.go).
func filterHas(f []byte, id string) bool {
	if len(f) < 2 || f[0]&tokenFilterMark != 0 {
		return true
	}
	n := uint64(len(f)-1) * 8
	h1, h2 := traceHash(id)
	for i := uint64(0); i < uint64(f[0]); i++ {
		if p := (h1 + i*h2) % n; f[1+p/8]&(1<<(p%8)) == 0 {
			return false
		}
	}
	return true
}

// traceHash is two hashes of a trace id, the same on every instance and in every version (the filters are kept).
// Ids are often random, but not always (64-bit ones padded with zeros), so they're hashed, and mixed.
func traceHash(id string) (uint64, uint64) {
	h := fnv.New128a()
	h.Write([]byte(id))
	s := h.Sum(nil)
	return mix64(binary.LittleEndian.Uint64(s[:8])), mix64(binary.LittleEndian.Uint64(s[8:])) | 1
}

// mix64 is splitmix64's finalizer: every bit of x moves every bit of the result.
func mix64(x uint64) uint64 {
	x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
	x = (x ^ x>>27) * 0x94d049bb133111eb
	return x ^ x>>31
}

// chunkFilter is the filter of a chunk of a stream with these labels: its trace ids for a span stream, its lines'
// tokens for a log stream (logtokens.go), else none.
func chunkFilter(labels map[string]string, entries []logEntry) []byte {
	switch labels["__kind"] {
	case "":
		return tokenFilter(entries)
	case "span":
	default:
		return nil
	}
	ids := map[string]bool{}
	for i := range entries {
		var sp struct {
			TraceID string `json:"trace_id"`
		}
		if json.Unmarshal(entries[i].fields, &sp) == nil && sp.TraceID != "" {
			ids[sp.TraceID] = true
		}
	}
	return traceFilter(ids)
}

// ---- writing

// A refusal is an error for spans or profiles refused for what they are, not for the store: a push answers 400.
type refusal string

func (e refusal) Error() string { return string(e) }

// spanLines turns spans into lines of their streams, with what tail sampling decides their traces by; those check
// refuses are left out, counted, with the first one's reason.
func spanLines(spans []traceSpan, spec *SignalSpec, maxLine int) (lines []parsedLine, metas []spanMeta, bad int, why error) {
	for i := range spans {
		sp := &spans[i]
		e, err := sp.entry()
		if err == nil {
			err = sp.check()
		}
		if err != nil {
			if bad++; why == nil {
				why = err
			}
			continue
		}
		labels := map[string]string{"__kind": "span"}
		if svc := sp.service(); okLabel(svc) {
			labels["service_name"] = svc
		}
		for name, path := range spec.labels() {
			if path == "" {
				path = strings.ReplaceAll(name, "_", ".")
			}
			v, ok := sp.Resource[path]
			if !ok {
				v = sp.Attrs[path]
			}
			if s := text(v); okLabel(s) {
				labels[name] = s
			}
		}
		if maxLine > 0 && len(e.line) > maxLine {
			e.line = cutUTF8(e.line, maxLine) + "…"
		}
		lines = append(lines, parsedLine{labels: labels, ts: e.ts, line: e.line, fields: e.fields})
		metas = append(metas, spanMeta{sp.TraceID, sp.ParentID == "", sp.Status == "error", sp.Start, sp.Start + sp.Dur, labels["service_name"]})
	}
	return lines, metas, bad, why
}

// appendSpans saves an organization's feed's spans in its span streams, held to the feed's spans a second
// (Rules.MaxSpanRate) by waiting. Spans check() refuses are left out: the error says how many (partlySaved), or
// is a plain one when none were kept. It returns the seq to wait for, as appendLines does (0: nothing to wait for).
// With tail sampling on, the spans wait to be decided instead (tailsample.go), and there's nothing to wait for.
func (ls *logStore) appendSpans(org int, feed, module string, spans []traceSpan, spec *SignalSpec) (int64, error) {
	r := ls.rules.Load()
	lines, metas, bad, why := spanLines(spans, spec, r.MaxLogLine)
	if len(lines) == 0 {
		if bad > 0 {
			return 0, refusal(fmt.Sprintf("%d spans refused: %v", bad, why))
		}
		return 0, nil
	}
	ls.rateGate("spans", org, feed).wait(len(lines), r.MaxSpanRate) // as they come in: what waits is held to it too
	var last int64
	var err error
	if t := ls.sampler; t != nil && t.on() {
		err = t.take(ls, org, feed, module, lines, metas)
	} else {
		last, err = ls.appendLines(org, feed, module, lines, false)
	}
	if err == nil && bad > 0 {
		err = partlySaved(fmt.Sprintf("%d of %d spans refused: %v", bad, len(spans), why))
	}
	return last, err
}

// A profileEntry is a profile as it comes in, for appendProfiles.
type profileEntry struct {
	ts     int64             // unix ns
	labels map[string]string // the sender's: service_name, __name__ and whatever else it gives
	pprof  []byte            // gzipped or not
}

// appendProfiles saves an organization's feed's profiles in its profile streams: each pprof split into one entry
// per sample type (splitProfile, pprof.go), uncompressed, labelled with its type (__type__). A profile over
// Rules.MaxProfile, one that isn't a pprof, or those past what one push may come to unzipped and split (pprofPush),
// are refused; the error says so as appendSpans' does.
func (ls *logStore) appendProfiles(org int, feed, module string, profs []profileEntry, spec *SignalSpec) (int64, error) {
	size := 0
	for _, p := range profs {
		size += len(p.pprof)
	}
	q := newPprofPush(cmp.Or(ls.rules.Load().MaxProfile, pprofMaxBytes), size)
	var lines []parsedLine
	bad := 0
	var why error
	for _, p := range profs {
		raw, err := q.gunzip(p.pprof)
		var parts []profilePart
		if err == nil {
			parts, err = splitProfile(raw)
		}
		for _, pt := range parts {
			if err == nil {
				err = q.take(len(pt.data))
			}
		}
		if err != nil {
			if bad++; why == nil {
				why = err
			}
			continue
		}
		for _, pt := range parts {
			labels := map[string]string{"__kind": "profile", "__type__": profileTypeNamed(pt.typeID, p.labels["__name__"])}
			if svc := cmp.Or(p.labels["service_name"], p.labels["service.name"]); okLabel(svc) {
				labels["service_name"] = svc
			}
			for name, path := range spec.labels() {
				v, ok := p.labels[cmp.Or(path, name)]
				if !ok {
					v = p.labels[strings.ReplaceAll(cmp.Or(path, name), ".", "_")]
				}
				if okLabel(v) {
					labels[name] = v
				}
			}
			lines = append(lines, parsedLine{labels: labels, ts: p.ts, line: string(pt.data)})
		}
	}
	if len(lines) == 0 {
		if bad > 0 {
			return 0, refusal(fmt.Sprintf("%d profiles refused: %v", bad, why))
		}
		return 0, nil
	}
	last, err := ls.appendLines(org, feed, module, lines, false)
	if err == nil && bad > 0 {
		err = partlySaved(fmt.Sprintf("%d of %d profiles refused: %v", bad, len(profs), why))
	}
	return last, err
}

// signalSpecs returns a module's traces and profiles specs, nil for what it doesn't write.
func (ls *logStore) signalSpecs(module string) (traces, profiles *SignalSpec) {
	ls.smu.RLock()
	defer ls.smu.RUnlock()
	s := ls.sigs[module]
	return s[0], s[1]
}

// publishSignals saves a module's {"spans": [...]} or {"profiles": [...]} message, if it's one and the module
// declares it (hub.publish asks first), held to its organization's spans and profile bytes a second. Like log lines,
// they return the seq agents wait for, and the feed shows why some weren't saved. Viewers of the feed don't get them.
// countsKept says whether a feed keeps how many spans or profiles came as messages: not a log module's (otlp's),
// whose kept messages are its lines, and whose widgets read their counts from records (receive_stats.go).
func (s *Server) countsKept(f *feed) bool {
	m := s.manifest(f.module)
	return m == nil || m.Logs == nil
}

func (s *Server) publishSignals(f *feed, msg []byte) (seq int64, ok bool) {
	ls := s.hub.logs.Load()
	if ls == nil || !bytes.Contains(msg, []byte(`"spans"`)) && !bytes.Contains(msg, []byte(`"profiles"`)) {
		return 0, false
	}
	tr, pr := ls.signalSpecs(f.module)
	var m struct {
		Spans    []json.RawMessage `json:"spans"`
		Profiles []json.RawMessage `json:"profiles"`
	}
	if tr == nil && pr == nil || json.Unmarshal(msg, &m) != nil || (tr == nil || m.Spans == nil) && (pr == nil || m.Profiles == nil) {
		return 0, false
	}
	if s.hub.unsaved(f) {
		return 0, true
	}
	org := f.org()
	var errs []error
	if tr != nil && m.Spans != nil {
		spans, bad := moduleSpans(m.Spans)
		s.intakeAll(f, org, []rateCount{{"spans", len(spans)}}) // quota.go
		n, err := ls.appendSpans(org, f.id, f.module, spans, tr)
		seq = max(seq, n)
		if s.countsKept(f) {
			s.hub.add(f, fmt.Appendf(nil, `{"spans":%d,"t":%d}`, len(spans), time.Now().UnixMilli())) // viewers get how many came, not the spans: widgets count them
		}
		if bad > 0 && err == nil {
			err = partlySaved(fmt.Sprintf("%d spans weren't spans", bad))
		}
		errs = append(errs, err)
	}
	if pr != nil && m.Profiles != nil {
		profs, size, err := moduleProfiles(m.Profiles)
		errs = append(errs, err)
		s.intakeAll(f, org, []rateCount{{"profilebytes", size}})
		n, err := ls.appendProfiles(org, f.id, f.module, profs, pr)
		seq = max(seq, n)
		if s.countsKept(f) {
			s.hub.add(f, fmt.Appendf(nil, `{"profiles":%d,"t":%d}`, len(profs), time.Now().UnixMilli()))
		}
		errs = append(errs, err)
	}
	s.hub.saved(f, errors.Join(errs...))
	return seq, true
}

// moduleSpans reads a module's spans: traceSpan's JSON with "start" (unix ns, or RFC 3339) and "name". It returns
// those it could read, and how many it couldn't; appendSpans checks the rest.
func moduleSpans(raws []json.RawMessage) (out []traceSpan, bad int) {
	for _, raw := range raws {
		var in struct {
			traceSpan
			Start json.RawMessage `json:"start"`
			Name  string          `json:"name"`
		}
		if json.Unmarshal(raw, &in) != nil {
			bad++
			continue
		}
		sp := in.traceSpan
		sp.Start, _ = parseLogTime(unquote(in.Start))
		sp.Name = in.Name
		out = append(out, sp)
	}
	return out, bad
}

// unquote is a JSON value as text: a string's content, else the value as written (a number keeps its digits).
func unquote(raw json.RawMessage) string {
	if s, err := strconv.Unquote(string(raw)); err == nil {
		return s
	}
	return string(raw)
}

// moduleProfiles reads a module's profiles: {"ts", "labels", "pprof"}, the pprof gzipped and base64. It returns
// those it could read, their bytes (as they came) and why some couldn't be.
func moduleProfiles(raws []json.RawMessage) (out []profileEntry, size int, err error) {
	now := time.Now().UnixNano()
	bad := 0
	for _, raw := range raws {
		var in struct {
			TS     json.RawMessage `json:"ts"`
			Labels map[string]any  `json:"labels"`
			Pprof  string          `json:"pprof"`
		}
		var b []byte
		e := json.Unmarshal(raw, &in)
		if e == nil {
			b, e = base64.StdEncoding.DecodeString(in.Pprof)
		}
		if e != nil {
			bad++
			continue
		}
		p := profileEntry{ts: now, labels: map[string]string{}, pprof: b}
		if t, ok := parseLogTime(unquote(in.TS)); ok {
			p.ts = t
		}
		for k, v := range in.Labels {
			p.labels[k] = text(v)
		}
		out = append(out, p)
		size += len(b)
	}
	if bad > 0 {
		err = partlySaved(fmt.Sprintf("%d profiles weren't {\"ts\", \"labels\", \"pprof\"} with the pprof in base64", bad))
	}
	return out, size, err
}

// ---- reading

// spanStreams returns an organization's span streams (0: every organization's) whose labels match (nil: all of
// them); in a cluster, every source's. The caller applies permissions (Server.visibleStreams).
func (ls *logStore) spanStreams(org int, match func(labels map[string]string) bool) []*logStream {
	return slices.DeleteFunc(ls.streamsWhere(func(l map[string]string) bool { return l["__kind"] == "span" && (match == nil || match(l)) }),
		func(s *logStream) bool { return !sameOrg(org, orgID(s.org)) })
}

// readSpans calls fn with each span of the streams in [from, to) (unix ns), oldest first or with backward newest
// first, until fn returns false or ctx ends. Entries that aren't spans are skipped. Searches hold themselves to
// Rules.MaxSpansRead.
func (ls *logStore) readSpans(ctx context.Context, streams []*logStream, from, to int64, backward bool, fn func(s *logStream, sp *traceSpan) bool) error {
	return ls.lines(ctx, streams, from, to, backward, func(s *logStream, e *logEntry) bool {
		sp, err := spanOf(e)
		return err != nil || fn(s, sp)
	})
}

// normTraceID is a trace id as spans keep it: 32 lower-case hex digits, shorter ones (64-bit ids) padded with zeros.
func normTraceID(id string) (string, bool) {
	id = strings.ToLower(id)
	if len(id) < 32 {
		id = strings.Repeat("0", 32-len(id)) + id
	}
	return id, traceIDRe.MatchString(id)
}

// traceSpans returns an organization's spans of a trace (0: every organization's) that started in [from, to),
// oldest first. Only heads, and the chunks whose trace id filter may hold it, are read.
func (ls *logStore) traceSpans(ctx context.Context, org int, traceID string, from, to int64) ([]*traceSpan, error) {
	return ls.traceSpansIn(ctx, ls.spanStreams(org, nil), traceID, from, to)
}

// traceSpansIn is traceSpans in these span streams, as spanStreams returns them (with the caller's permissions
// applied, say). Reading more than Rules.MaxSpansRead spans is an error.
func (ls *logStore) traceSpansIn(ctx context.Context, streams []*logStream, traceID string, from, to int64) ([]*traceSpan, error) {
	id, ok := normTraceID(traceID)
	if !ok {
		return nil, errors.New("a trace id is up to 32 hex digits")
	}
	needle := []byte(`"trace_id":"` + id + `"`) // as entry's json.Marshal writes it: most spans are skipped undecoded
	limit := ls.rules.Load().MaxSpansRead
	var out []*traceSpan
	var read int64
	err := ls.linesOf(ctx, streams, from, to, false, id, func(s *logStream, e *logEntry) bool {
		if read++; limit > 0 && read > limit {
			return false
		}
		if bytes.Contains(e.fields, needle) {
			if sp, err := spanOf(e); err == nil && sp.TraceID == id {
				out = append(out, sp)
			}
		}
		return true
	})
	if err == nil && limit > 0 && read > limit {
		err = fmt.Errorf("over %d spans read (Spans read, under Rules): give a shorter time range", limit)
	}
	return out, err
}
