// "unidash pipe" is an edge pipeline for log modules: it reads log entries on stdin, runs them
// through stages (parse, relabel, drop, sample, redact, rate-limit…) and prints what's left on
// stdout, so lines are shaped and cleaned before they leave the machine.
package unidash

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"maps"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"
)

// pipeTick is how often held entries (multiline) and limit summaries are looked at.
var pipeTick = 200 * time.Millisecond

func pipeCmd(args []string) {
	flags := flag.NewFlagSet("pipe", flag.ExitOnError)
	file := flags.String("config", "", "a JSON file with the list of stages")
	inline := flags.String("stages", "", "the list of stages as JSON (default $SETTING_PIPELINE)")
	flags.Parse(args)
	if flags.NArg() > 0 || *file != "" && *inline != "" {
		fmt.Fprintln(os.Stderr, "usage: unidash pipe [-config FILE | -stages JSON]   (default: $SETTING_PIPELINE; empty passes lines through)")
		os.Exit(2)
	}
	cfg := []byte(*inline)
	if *file != "" {
		var err error
		if cfg, err = os.ReadFile(*file); err != nil {
			log.Fatalf("pipe: %v", err)
		}
	} else if *inline == "" {
		cfg = []byte(os.Getenv("SETTING_PIPELINE"))
	}
	stages, err := parsePipeConfig(cfg)
	if err != nil {
		log.Fatalf("pipe: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := pipeRun(ctx, stages, os.Stdin, os.Stdout, time.Now); err != nil {
		log.Fatalf("pipe: %v", err)
	}
}

// ---- entries

// A pipeEntry is one log entry on its way through: the object as it came ({"ts", "line", "level",
// "labels", "fields"} and anything else), and its bytes, written out again while nothing changed it.
type pipeEntry struct {
	raw   []byte
	m     map[string]any // plain text is {"line": text}
	dirty bool
}

// newPipeEntry reads one entry: an object with a "line", or anything else as the line itself
// (an object without "line" is kept whole as the line, as the log store does).
func newPipeEntry(v any, raw []byte) *pipeEntry {
	if m, ok := v.(map[string]any); ok {
		if _, ok := m["line"]; ok {
			return &pipeEntry{raw: raw, m: m}
		}
		return &pipeEntry{raw: raw, m: map[string]any{"line": string(raw)}}
	}
	if s, ok := v.(string); ok {
		return &pipeEntry{raw: raw, m: map[string]any{"line": s}}
	}
	return &pipeEntry{raw: raw, m: map[string]any{"line": text(v)}}
}

func (e *pipeEntry) line() string { return text(e.m["line"]) }

func (e *pipeEntry) setLine(s string) { e.m["line"], e.dirty = s, true }

func (e *pipeEntry) level() string {
	if lv := normLevel(text(e.m["level"])); lv != "" {
		return lv
	}
	return detectLevel(e.line())
}

// sub is the entry's labels or fields; create makes it when missing.
func (e *pipeEntry) sub(key string, create bool) map[string]any {
	m, ok := e.m[key].(map[string]any)
	if !ok && create {
		m = map[string]any{}
		e.m[key] = m
	}
	return m
}

func (e *pipeEntry) setField(k string, v any) { e.sub("fields", true)[k], e.dirty = v, true }

// get finds a value by name: level, labels.x, fields.x, or a bare name in the fields, the labels,
// then the entry itself.
func (e *pipeEntry) get(name string) (string, bool) {
	if name == "level" {
		return e.level(), true
	}
	return e.lookup(name)
}

// lookup is get without level's special case.
func (e *pipeEntry) lookup(name string) (string, bool) {
	var v any
	var ok bool
	if k, isLabel := strings.CutPrefix(name, "labels."); isLabel {
		v, ok = e.sub("labels", false)[k]
	} else if k, isField := strings.CutPrefix(name, "fields."); isField {
		v, ok = e.sub("fields", false)[k]
	} else {
		for _, m := range []map[string]any{e.sub("fields", false), e.sub("labels", false), e.m} {
			if v, ok = m[name]; ok {
				break
			}
		}
	}
	return text(v), ok
}

func (e *pipeEntry) encode() []byte {
	if !e.dirty {
		return e.raw
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(e.m)
	return bytes.TrimRight(b.Bytes(), "\n")
}

// ---- running

// A pipeStage changes, drops or holds entries. do returns false to drop the entry; hold
// (multiline) takes the entry and gives back one it let go of, if any; tick is called every
// pipeTick, and at the end with end set, and returns entries let go of by hold (which carry on
// through the stages after it) or new ones to print as they are (limit's summaries).
type pipeStage struct {
	do   func(e *pipeEntry, now time.Time) bool
	hold func(e *pipeEntry, now time.Time) *pipeEntry
	tick func(now time.Time, end bool) []*pipeEntry
}

type pipeline struct {
	stages []pipeStage
	w      *bufio.Writer
	outs   []*pipeEntry
}

// pipeRun reads entries from r, one per line (entries, {"lines": […]} batches, or text), runs them
// through stages and writes what's left to w, flushing whenever nothing more is waiting.
func pipeRun(ctx context.Context, stages []pipeStage, r io.Reader, w io.Writer, clock func() time.Time) error {
	p := &pipeline{stages: stages, w: bufio.NewWriterSize(w, 64<<10)}
	lines := make(chan []byte, 256)
	go func() {
		defer close(lines)
		br := bufio.NewReaderSize(r, 64<<10)
		for {
			buf, n, err := readLine(br, nil) // lines over maxTailLine are cut
			if n > 0 {
				select {
				case lines <- bytes.TrimRight(buf, "\r\n"):
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	var tick <-chan time.Time
	if slices.ContainsFunc(stages, func(s pipeStage) bool { return s.tick != nil }) {
		t := time.NewTicker(pipeTick)
		defer t.Stop()
		tick = t.C
	}
	for {
		select {
		case <-ctx.Done():
			p.tick(clock(), true)
			return p.w.Flush()
		case b, ok := <-lines:
			if !ok {
				p.tick(clock(), true)
				return p.w.Flush()
			}
			p.message(b, clock())
			if len(lines) > 0 {
				continue
			}
		case <-tick:
			p.tick(clock(), false)
		}
		if err := p.w.Flush(); err != nil {
			return err // standard output is gone
		}
	}
}

// message runs one input line's entries through the stages and writes the ones left: a batch as a
// batch, as it came if nothing changed.
func (p *pipeline) message(b []byte, now time.Time) {
	if len(bytes.TrimSpace(b)) == 0 {
		return
	}
	var v any = string(b)
	if json.Valid(b) {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		dec.Decode(&v)
	}
	p.outs = p.outs[:0]
	m, _ := v.(map[string]any)
	items, isBatch := m["lines"].([]any)
	if !isBatch || len(m) != 1 {
		p.run(0, newPipeEntry(v, b), now)
		for _, e := range p.outs {
			p.write(e.encode())
		}
		return
	}
	var raws []json.RawMessage
	json.Unmarshal(b, &struct {
		Lines *[]json.RawMessage `json:"lines"`
	}{&raws})
	in := make([]*pipeEntry, len(items))
	for i, it := range items {
		in[i] = newPipeEntry(it, raws[i])
		p.run(0, in[i], now)
	}
	if len(p.outs) == 0 {
		return
	}
	if slices.Equal(p.outs, in) && !slices.ContainsFunc(in, func(e *pipeEntry) bool { return e.dirty }) {
		p.write(b)
		return
	}
	parts := make([][]byte, len(p.outs))
	for i, e := range p.outs {
		parts[i] = e.encode()
	}
	p.write(slices.Concat([]byte(`{"lines":[`), bytes.Join(parts, []byte(",")), []byte(`]}`)))
}

// run takes e through the stages from the i'th, adding what comes out to p.outs.
func (p *pipeline) run(i int, e *pipeEntry, now time.Time) {
	for ; i < len(p.stages); i++ {
		s := p.stages[i]
		if s.hold != nil {
			if e = s.hold(e, now); e == nil {
				return
			}
		} else if !s.do(e, now) {
			return
		}
	}
	p.outs = append(p.outs, e)
}

func (p *pipeline) tick(now time.Time, end bool) {
	for i, s := range p.stages {
		if s.tick == nil {
			continue
		}
		for _, e := range s.tick(now, end) {
			p.outs = p.outs[:0]
			if s.hold != nil {
				p.run(i+1, e, now)
			} else {
				p.outs = append(p.outs, e)
			}
			for _, o := range p.outs {
				p.write(o.encode())
			}
		}
	}
}

func (p *pipeline) write(b []byte) {
	p.w.Write(b)
	p.w.WriteByte('\n')
}

// ---- configuration

// parsePipeConfig reads the stages, a JSON list like [{"logfmt": {}}, {"labels": ["service"]}].
// Empty means none: lines pass through.
func parsePipeConfig(b []byte) ([]pipeStage, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, nil
	}
	var list []map[string]json.RawMessage
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf(`stages: a JSON list, like [{"logfmt": {}}, {"labels": ["service"]}]: %v`, err)
	}
	stages := make([]pipeStage, 0, len(list))
	for i, m := range list {
		if len(m) != 1 {
			return nil, fmt.Errorf(`stage %d: one kind per stage, like {"logfmt": {}}`, i+1)
		}
		for kind, raw := range m {
			s, err := newPipeStage(kind, raw)
			if err != nil {
				return nil, fmt.Errorf("stage %d (%s): %v", i+1, kind, err)
			}
			stages = append(stages, s)
		}
	}
	return stages, nil
}

// strictJSON decodes a stage's settings, refusing keys it doesn't know (most likely typos).
func strictJSON(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// pipeMatch is when a drop, keep or sample stage applies: the line matches a regular expression,
// and each field named matches its own (the whole value: "debug|trace").
type pipeMatch struct {
	Line  string            `json:"line"`
	Field map[string]string `json:"field"`

	line   *regexp.Regexp
	fields map[string]*regexp.Regexp
}

func (m *pipeMatch) compile() (err error) {
	if m.Line != "" {
		if m.line, err = regexp.Compile(m.Line); err != nil {
			return err
		}
	}
	m.fields = map[string]*regexp.Regexp{}
	for k, v := range m.Field {
		if m.fields[k], err = regexp.Compile("^(?:" + v + ")$"); err != nil {
			return fmt.Errorf("field %s: %v", k, err)
		}
	}
	return nil
}

func (m *pipeMatch) ok(e *pipeEntry) bool {
	if m.line != nil && !m.line.MatchString(e.line()) {
		return false
	}
	for k, re := range m.fields {
		if v, ok := e.get(k); !ok || !re.MatchString(v) {
			return false
		}
	}
	return true
}

func newPipeStage(kind string, raw json.RawMessage) (pipeStage, error) {
	switch kind {
	case "json", "logfmt":
		var c struct {
			Fields []string `json:"fields"`
		}
		if err := strictJSON(raw, &c); err != nil {
			return pipeStage{}, err
		}
		names := map[string]bool{}
		for _, f := range c.Fields {
			parts := strings.Split(f, ".")
			for i := range parts {
				parts[i] = labelName(parts[i])
			}
			names[strings.Join(parts, "_")] = true
		}
		return pipeStage{do: func(e *pipeEntry, _ time.Time) bool {
			got := map[string]string{}
			if kind == "json" {
				extractJSON(e.line(), got)
			} else {
				extractLogfmt(e.line(), got, false)
			}
			for k, v := range got {
				if len(names) == 0 || names[k] {
					e.setField(k, v)
				}
			}
			return true
		}}, nil

	case "regex":
		var s string
		if err := strictJSON(raw, &s); err != nil {
			return pipeStage{}, err
		}
		re, err := regexp.Compile(s)
		if err != nil {
			return pipeStage{}, err
		}
		names := re.SubexpNames()
		if !slices.ContainsFunc(names, func(n string) bool { return n != "" }) {
			return pipeStage{}, errors.New(`no named group, like (?P<status>\d{3})`)
		}
		return pipeStage{do: func(e *pipeEntry, _ time.Time) bool {
			line := e.line()
			idx := re.FindStringSubmatchIndex(line)
			for i := 1; idx != nil && i < len(names); i++ {
				if names[i] != "" && idx[2*i] >= 0 {
					e.setField(names[i], line[idx[2*i]:idx[2*i+1]])
				}
			}
			return true
		}}, nil

	case "level":
		var field string
		if err := strictJSON(raw, &field); err != nil {
			return pipeStage{}, err
		}
		return pipeStage{do: func(e *pipeEntry, _ time.Time) bool {
			if v, ok := e.lookup(field); ok && field != "" && v != "" {
				e.m["level"], e.dirty = normLevel(v), true
			} else if _, has := e.m["level"]; !has {
				e.m["level"], e.dirty = detectLevel(e.line()), true
			}
			return true
		}}, nil

	case "time":
		var c struct {
			Field  string `json:"field"`
			Format string `json:"format"`
		}
		if err := strictJSON(raw, &c); err != nil {
			return pipeStage{}, err
		}
		if c.Field == "" {
			return pipeStage{}, errors.New(`say which field holds the time: {"field": "time"}`)
		}
		ref := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
		switch c.Format {
		case "", "rfc3339", "unix", "unixms", "unixus", "unixns":
		default:
			if ref.Format(c.Format) == c.Format {
				return pipeStage{}, fmt.Errorf("format %q: rfc3339, unix, unixms, unixus, unixns or a Go layout like 2006-01-02 15:04:05", c.Format)
			}
		}
		return pipeStage{do: func(e *pipeEntry, _ time.Time) bool {
			if v, ok := e.get(c.Field); ok {
				if t, ok := parsePipeTime(c.Format, v); ok {
					e.m["ts"], e.dirty = t.UTC().Format(time.RFC3339Nano), true
				}
			}
			return true
		}}, nil

	case "labels":
		var names []string
		if err := strictJSON(raw, &names); err != nil {
			return pipeStage{}, err
		}
		for _, n := range names {
			if !labelRe.MatchString(n) || slices.Contains(builtinLabels, n) {
				return pipeStage{}, fmt.Errorf("label %q: use lowercase letters, digits and _, and not %s", n, strings.Join(builtinLabels, ", "))
			}
		}
		return pipeStage{do: func(e *pipeEntry, _ time.Time) bool {
			fields := e.sub("fields", false)
			for _, n := range names {
				v, ok := fields[n]
				s := text(v)
				if !ok || s == "" || len(s) > 128 || strings.ContainsRune(s, 0) {
					continue // too long for a label: stays a field
				}
				e.sub("labels", true)[n] = s
				delete(fields, n)
				e.dirty = true
			}
			if fields != nil && len(fields) == 0 {
				delete(e.m, "fields")
			}
			return true
		}}, nil

	case "drop", "keep":
		var m pipeMatch
		if err := strictJSON(raw, &m); err != nil {
			return pipeStage{}, err
		}
		if m.Line == "" && len(m.Field) == 0 {
			return pipeStage{}, errors.New(`say what to match: {"line": "regex"} and/or {"field": {"level": "debug"}}`)
		}
		if err := m.compile(); err != nil {
			return pipeStage{}, err
		}
		keep := kind == "keep"
		return pipeStage{do: func(e *pipeEntry, _ time.Time) bool { return m.ok(e) == keep }}, nil

	case "sample":
		var c struct {
			Rate  *float64  `json:"rate"`
			Match pipeMatch `json:"match"`
		}
		if err := strictJSON(raw, &c); err != nil {
			return pipeStage{}, err
		}
		if c.Rate == nil || *c.Rate < 0 || *c.Rate > 1 {
			return pipeStage{}, errors.New(`rate: the share of lines kept, from 0 to 1 (0.1 keeps about 10 %)`)
		}
		if err := c.Match.compile(); err != nil {
			return pipeStage{}, err
		}
		rate := *c.Rate
		return pipeStage{do: func(e *pipeEntry, _ time.Time) bool {
			if rate >= 1 || !c.Match.ok(e) {
				return true
			}
			h := fnv.New64a() // the same line always gets the same answer
			io.WriteString(h, e.line())
			return float64(h.Sum64()>>11)/(1<<53) < rate
		}}, nil

	case "redact":
		var c struct {
			Patterns []string `json:"patterns"`
			Replace  *string  `json:"replace"`
			Builtin  bool     `json:"builtin"`
			Emails   bool     `json:"emails"`
		}
		if err := strictJSON(raw, &c); err != nil {
			return pipeStage{}, err
		}
		var rules []redactRule
		for _, p := range c.Patterns {
			re, err := regexp.Compile(p)
			if err != nil {
				return pipeStage{}, fmt.Errorf("pattern %q: %v", p, err)
			}
			rules = append(rules, redactRule{re: re})
		}
		if c.Builtin {
			rules = append(rules, builtinRedact...)
		}
		if c.Emails {
			rules = append(rules, redactRule{re: emailRe})
		}
		if len(rules) == 0 {
			return pipeStage{}, errors.New(`nothing to redact: give "patterns", or "builtin": true`)
		}
		repl := "***"
		if c.Replace != nil {
			repl = *c.Replace
		}
		return pipeStage{do: func(e *pipeEntry, _ time.Time) bool {
			if s, ok := redact(e.line(), rules, repl); ok {
				e.setLine(s)
			}
			for k, v := range e.sub("fields", false) {
				if str, isStr := v.(string); isStr {
					if c.Builtin && secretKeyRe.MatchString(k) && str != "" && str != repl {
						e.setField(k, repl) // password=x parsed into a field: the value alone has no key to match
					} else if s, ok := redact(str, rules, repl); ok {
						e.setField(k, s)
					}
				}
			}
			return true
		}}, nil

	case "limit":
		var c struct {
			Rate  float64 `json:"rate"`
			Burst float64 `json:"burst"`
			By    string  `json:"by"`
		}
		if err := strictJSON(raw, &c); err != nil {
			return pipeStage{}, err
		}
		if c.Rate <= 0 || c.Burst < 0 {
			return pipeStage{}, errors.New(`rate: lines a second, more than 0 (burst: how many at once, default the rate)`)
		}
		if c.Burst == 0 {
			c.Burst = max(c.Rate, 1)
		}
		return newLimitStage(c.Rate, c.Burst, c.By), nil

	case "template":
		var s string
		if err := strictJSON(raw, &s); err != nil {
			return pipeStage{}, err
		}
		tpl, err := template.New("line").Option("missingkey=zero").Parse(s)
		if err != nil {
			return pipeStage{}, err
		}
		return pipeStage{do: func(e *pipeEntry, _ time.Time) bool {
			data := maps.Clone(e.m)
			data["level"] = e.level()
			for _, k := range []string{"labels", "fields"} {
				m := e.sub(k, false)
				if m == nil {
					m = map[string]any{}
				}
				data[k] = m
			}
			var b strings.Builder
			if tpl.Execute(&b, data) == nil {
				// shortcut: missing keys print as "<no value>" with any-maps, so they're cut here; a literal "<no value>" goes too
				e.setLine(strings.ReplaceAll(b.String(), "<no value>", ""))
			}
			return true
		}}, nil

	case "multiline":
		var c struct {
			Start string `json:"start"`
			Wait  string `json:"wait"`
		}
		if err := strictJSON(raw, &c); err != nil {
			return pipeStage{}, err
		}
		if c.Start == "" {
			return pipeStage{}, errors.New(`start: a regular expression matching the first line of an entry, like ^\d{4}-`)
		}
		start, err := regexp.Compile(c.Start)
		if err != nil {
			return pipeStage{}, err
		}
		wait := 2 * time.Second
		if c.Wait != "" {
			if wait, err = parseLokiDuration(c.Wait); err != nil || wait <= 0 {
				return pipeStage{}, fmt.Errorf("wait: a duration like 2s")
			}
		}
		return newMultilineStage(start, wait), nil
	}
	return pipeStage{}, errors.New("unknown stage: use json, logfmt, regex, level, time, labels, drop, keep, sample, redact, limit, template or multiline")
}

func parsePipeTime(format, s string) (time.Time, bool) {
	switch format {
	case "":
		ns, ok := parseLogTime(s)
		return time.Unix(0, ns), ok
	case "rfc3339":
		t, err := time.Parse(time.RFC3339Nano, s)
		return t, err == nil
	case "unix", "unixms", "unixus", "unixns":
		mult := map[string]int64{"unix": 1e9, "unixms": 1e6, "unixus": 1e3, "unixns": 1}[format]
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return time.Unix(0, n*mult), true
		}
		f, err := strconv.ParseFloat(s, 64)
		return time.Unix(0, int64(f*float64(mult))), err == nil
	}
	t, err := time.Parse(format, s) // a Go layout; times without a zone are UTC
	return t, err == nil
}

// newLimitStage lets through rate lines a second (burst at once) per value of by, dropping the
// rest, and prints how many it dropped once a minute.
func newLimitStage(rate, burst float64, by string) pipeStage {
	type bucket struct {
		tokens float64
		at     time.Time
	}
	buckets := map[string]*bucket{}
	var dropped int
	var last time.Time
	return pipeStage{
		do: func(e *pipeEntry, now time.Time) bool {
			if last.IsZero() {
				last = now
			}
			key, _ := e.get(by)
			b := buckets[key]
			if b == nil {
				b = &bucket{tokens: burst, at: now}
				buckets[key] = b
			}
			b.tokens = min(burst, b.tokens+now.Sub(b.at).Seconds()*rate)
			b.at = now
			if b.tokens < 1 {
				dropped++
				return false
			}
			b.tokens--
			return true
		},
		tick: func(now time.Time, end bool) []*pipeEntry {
			if last.IsZero() || !end && now.Sub(last) < time.Minute {
				return nil
			}
			last = now
			for k, b := range buckets { // full again: forget it
				if b.tokens+now.Sub(b.at).Seconds()*rate >= burst {
					delete(buckets, k)
				}
			}
			if dropped == 0 {
				return nil
			}
			e := &pipeEntry{dirty: true, m: map[string]any{"ts": now.UTC().Format(time.RFC3339Nano),
				"line": fmt.Sprintf("pipe: dropped %d lines over the limit", dropped), "level": "warn",
				"labels": map[string]any{"source": "pipe"}}}
			dropped = 0
			return []*pipeEntry{e}
		},
	}
}

// newMultilineStage joins lines that don't match start to the entry before them, per stream (set
// of labels), letting an entry go when the next one starts or after wait with nothing added.
func newMultilineStage(start *regexp.Regexp, wait time.Duration) pipeStage {
	type held struct {
		e  *pipeEntry
		at time.Time
	}
	streams := map[string]*held{}
	return pipeStage{
		hold: func(e *pipeEntry, now time.Time) *pipeEntry {
			key, _ := json.Marshal(e.m["labels"])
			h := streams[string(key)]
			if h != nil && !start.MatchString(e.line()) {
				if l := h.e.line(); len(l) < maxTailLine {
					h.e.setLine(cutUTF8(l+"\n"+e.line(), maxTailLine))
				}
				h.at = now
				return nil
			}
			streams[string(key)] = &held{e, now}
			if h != nil {
				return h.e
			}
			return nil
		},
		tick: func(now time.Time, end bool) []*pipeEntry {
			var out []*pipeEntry
			for _, k := range slices.Sorted(maps.Keys(streams)) {
				if h := streams[k]; end || now.Sub(h.at) >= wait {
					out = append(out, h.e)
					delete(streams, k)
				}
			}
			return out
		},
	}
}

// ---- redaction

// A redactRule replaces what re matches, or only its named groups when it has some, and only
// when check (if any) agrees.
type redactRule struct {
	re    *regexp.Regexp
	check func(string) bool
}

var (
	emailRe       = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	secretKeyRe   = regexp.MustCompile(`(?i)(?:password|passwd|secret|api[_-]?key|access[_-]?key|token|authorization)$`)
	builtinRedact = []redactRule{
		// key=value, key: value and "key": "value", for keys ending in password, secret, token…
		{re: regexp.MustCompile(`(?i)[\w.-]*?(?:password|passwd|secret|api[_-]?key|access[_-]?key|token)["']?\s*[=:]\s*(?:"(?P<a>[^"]*)"|'(?P<b>[^']*)'|(?P<c>[^\s"'&,;]+))`)},
		{re: regexp.MustCompile(`(?i)\b(?:proxy-)?authorization["']?\s*[=:]\s*["']?(?:(?:bearer|basic|token|digest|negotiate)\s+)?(?P<a>[^\s"',;]+)`)},
		{re: regexp.MustCompile(`(?i)\bbearer\s+(?P<a>[a-z0-9._~+/-]*[0-9][a-z0-9._~+/=-]*)`)},
		{re: regexp.MustCompile(`://[^/\s:@]+:(?P<a>[^/\s@]+)@`)}, // https://user:password@host
		{re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
		{re: regexp.MustCompile(`\beyJ[\w-]+\.eyJ[\w-]+\.[\w-]+`)}, // JSON web tokens
		{re: regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36}\b`)},
		{re: regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)},
		{re: regexp.MustCompile(`\b\d{4}[ -]?\d{4}[ -]?\d{4}[ -]?\d{4}\b`), check: luhn},
	}
)

// luhn says whether a card-like number's digits pass the Luhn check.
func luhn(s string) bool {
	sum, n := 0, 0
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] < '0' || s[i] > '9' {
			continue
		}
		d := int(s[i] - '0')
		if n%2 == 1 {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum, n = sum+d, n+1
	}
	return n > 0 && sum%10 == 0
}

// redact replaces each rule's matches in s with repl, and says whether anything changed.
func redact(s string, rules []redactRule, repl string) (string, bool) {
	changed := false
	for _, r := range rules {
		matches := r.re.FindAllStringSubmatchIndex(s, -1)
		if matches == nil {
			continue
		}
		names := r.re.SubexpNames()
		var b strings.Builder
		at := 0
		for _, m := range matches {
			if r.check != nil && !r.check(s[m[0]:m[1]]) {
				continue
			}
			spans := [][2]int{{m[0], m[1]}}
			if slices.ContainsFunc(names, func(n string) bool { return n != "" }) {
				spans = spans[:0]
				for i, n := range names {
					if n != "" && m[2*i] >= 0 {
						spans = append(spans, [2]int{m[2*i], m[2*i+1]})
					}
				}
			}
			for _, sp := range spans {
				b.WriteString(s[at:sp[0]])
				b.WriteString(repl)
				at = sp[1]
			}
			changed = changed || len(spans) > 0
		}
		b.WriteString(s[at:])
		s = b.String()
	}
	return s, changed
}
