package unidash

// span.go: a trace's span as UniDash keeps it (docs/plans/traces.md). Spans are entries of the log store's span
// streams (labels __kind="span", feed, module, agent, service_name and the span labels setting): the entry's time is
// the span's start, its line the span's name, and its fields the rest, as JSON.

import (
	"encoding/json"
	"errors"
	"regexp"
)

type traceSpan struct {
	TraceID    string         `json:"trace_id"`              // 32 hex digits, lower case
	SpanID     string         `json:"span_id"`               // 16 hex digits
	ParentID   string         `json:"parent_id,omitempty"`   // "" for a trace's root
	TraceState string         `json:"trace_state,omitempty"` // W3C tracestate, as the sender had it
	Flags      uint32         `json:"flags,omitempty"`       // W3C trace flags (OTLP) or Jaeger's (1 sampled, 2 debug)
	Start      int64          `json:"-"`                     // unix ns: the entry's time
	Name       string         `json:"-"`                     // the entry's line
	Dur        int64          `json:"dur"`                   // ns, 0 or more
	Kind       string         `json:"kind,omitempty"`        // server, client, producer, consumer, internal; "" unspecified
	Status     string         `json:"status,omitempty"`      // ok, error; "" unset
	StatusMsg  string         `json:"status_message,omitempty"`
	Scope      string         `json:"scope_name,omitempty"`
	ScopeVer   string         `json:"scope_version,omitempty"`
	ScopeAttrs map[string]any `json:"scope_attrs,omitempty"` // the instrumentation scope's attributes (OTLP)
	Attrs      map[string]any `json:"span,omitempty"`        // span attributes by their dotted names: string, float64, bool or []any
	Resource   map[string]any `json:"resource,omitempty"`    // all of the resource's, service.name included
	Events     []spanEvent    `json:"events,omitempty"`
	Links      []spanLink     `json:"links,omitempty"`
}

type spanEvent struct {
	T     int64          `json:"t"` // unix ns
	Name  string         `json:"name"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

type spanLink struct {
	TraceID string         `json:"trace_id"`
	SpanID  string         `json:"span_id"`
	Attrs   map[string]any `json:"attrs,omitempty"`
}

var (
	traceIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	spanIDRe  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	spanKinds = map[string]bool{"": true, "server": true, "client": true, "producer": true, "consumer": true, "internal": true}
)

// service is the span's service.name, "" if it has none.
func (sp *traceSpan) service() string {
	s, _ := sp.Resource["service.name"].(string)
	return s
}

// check says what's wrong with a span a receiver made, if anything.
func (sp *traceSpan) check() error {
	switch {
	case !traceIDRe.MatchString(sp.TraceID) || sp.TraceID == "00000000000000000000000000000000":
		return errors.New("a span needs a trace id of 32 hex digits, not all zeros")
	case !spanIDRe.MatchString(sp.SpanID) || sp.SpanID == "0000000000000000":
		return errors.New("a span needs a span id of 16 hex digits, not all zeros")
	case sp.ParentID != "" && !spanIDRe.MatchString(sp.ParentID):
		return errors.New("a span's parent id is 16 hex digits")
	case sp.Dur < 0 || sp.Start <= 0:
		return errors.New("a span needs a start time and an end after it")
	case !spanKinds[sp.Kind]:
		return errors.New("a span's kind is server, client, producer, consumer or internal")
	case sp.Status != "" && sp.Status != "ok" && sp.Status != "error":
		return errors.New("a span's status is ok, error or unset")
	}
	return nil
}

// entry is the span as a log store entry.
func (sp *traceSpan) entry() (logEntry, error) {
	b, err := json.Marshal(sp)
	return logEntry{ts: sp.Start, line: sp.Name, fields: b}, err
}

// spanOf reads a span back from its entry.
func spanOf(e *logEntry) (*traceSpan, error) {
	sp := &traceSpan{}
	if err := json.Unmarshal(e.fields, sp); err != nil {
		return nil, err
	}
	sp.Start, sp.Name = e.ts, e.line
	return sp, nil
}
