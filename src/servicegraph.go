package unidash

import (
	"cmp"
	"context"
	"math"
	"slices"
)

// The service graph (docs/traces.md): services, and the calls between them, from the spans of a range, computed
// when asked. A call is a client span and its server child in another service, or a producer and its consumer, or
// any span under another service's (as Jaeger's dependencies have it). A client or producer span without a server or
// consumer child calls a virtual node, named by its peer attributes, as Tempo's are.

// peerAttrs name what a call without a server span went to, the first one a span has: the semantic conventions'
// older names and the newer ones current SDKs send (service.peer.name, db.namespace, db.system.name).
var peerAttrs = []string{"peer.service", "service.peer.name", "db.name", "db.namespace", "db.system", "db.system.name",
	"server.address", "net.peer.name"}

type graphNode struct {
	ID         string  `json:"id"`                // the service's name
	Virtual    bool    `json:"virtual,omitempty"` // it sends no spans: named by its callers' (a database, an outside API)
	Rate       float64 `json:"rate"`              // requests a second it served: its server and consumer spans, and roots
	ErrorShare float64 `json:"errorShare"`        // of those, the share with status error
	P50        float64 `json:"p50"`               // their duration, seconds
	P95        float64 `json:"p95"`
}

type graphEdge struct {
	Source string  `json:"source"`
	Target string  `json:"target"`
	Rate   float64 `json:"rate"`   // calls a second
	Errors float64 `json:"errors"` // calls a second where either side's status is error
	P95    float64 `json:"p95"`    // seconds, as the caller saw them
}

type serviceGraph struct {
	Nodes   []graphNode `json:"nodes"`
	Edges   []graphEdge `json:"edges"`
	Spans   int         `json:"spans"`   // spans it was computed from
	Sampled float64     `json:"sampled"` // the share of the range's traces they're from: 1 unless over Spans read
}

// serviceGraph computes the graph from the range's spans: at most Spans read of them; past that, from a share of the
// traces picked by trace id, halved as often as needed, so both spans of a call are kept or dropped together.
func (q *tqRun) serviceGraph(ctx context.Context) (*serviceGraph, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	type gspan struct {
		trace, id, parent, svc, kind string
		peer                         string // a client's or producer's peer attribute
		dur                          int64
		err                          bool
	}
	limit := q.maxSpans
	q.maxSpans = math.MaxInt // what's kept is limited, not what's read
	var kept []gspan
	shift := 0
	keep := func(trace string) bool { h, _ := traceHash(trace); return h&(1<<shift-1) == 0 }
	err := q.spans(ctx, q.spanStreams(nil), q.from, q.to, false, "", func(e *logEntry) bool {
		if !keep(spanTraceID(e)) {
			return true
		}
		sp, err := spanOf(e)
		if err != nil {
			return true
		}
		g := gspan{sp.TraceID, sp.SpanID, sp.ParentID, sp.service(), sp.Kind, "", sp.Dur, sp.Status == "error"}
		for _, a := range peerAttrs {
			if v, ok := sp.Attrs[a].(string); ok && v != "" && (g.kind == "client" || g.kind == "producer") {
				g.peer = v
				break
			}
		}
		kept = append(kept, g)
		for len(kept) > limit && shift < 63 {
			shift++
			kept = slices.DeleteFunc(kept, func(g gspan) bool { return !keep(g.trace) })
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	byID := map[[2]string]*gspan{} // trace and span id → span
	for i, g := range kept {
		byID[[2]string{g.trace, g.id}] = &kept[i]
	}
	type acc struct {
		n, errs int
		durs    []float64
	}
	nodes, virtual, edges := map[string]*acc{}, map[string]*acc{}, map[[2]string]*acc{}
	answered := map[*gspan]bool{}
	add := func(a *acc, err bool, dur int64) {
		a.n++
		if err {
			a.errs++
		}
		a.durs = append(a.durs, float64(dur)/1e9)
	}
	node := func(svc string) *acc {
		if nodes[svc] == nil {
			nodes[svc] = &acc{}
		}
		return nodes[svc]
	}
	for _, g := range kept {
		p := byID[[2]string{g.trace, g.parent}]
		called := p != nil && p.svc != g.svc // under another service's span: called by it, client span or not
		if g.kind == "server" || g.kind == "consumer" || g.parent == "" || called {
			add(node(g.svc), g.err, g.dur)
		}
		pair := p != nil && (g.kind == "server" && p.kind == "client" || g.kind == "consumer" && p.kind == "producer")
		if pair {
			answered[p] = true
		}
		if !called {
			continue
		}
		dur, failed := g.dur, g.err // without a client span, what the callee saw
		if pair {
			dur, failed = p.dur, p.err || g.err
		}
		key := [2]string{p.svc, g.svc}
		if edges[key] == nil {
			edges[key] = &acc{}
		}
		add(edges[key], failed, dur)
		node(p.svc) // a caller that serves nothing is a node too
	}
	for i := range kept {
		c := &kept[i]
		if c.kind != "client" && c.kind != "producer" || answered[c] || c.peer == "" || c.peer == c.svc {
			continue
		}
		key := [2]string{c.svc, c.peer}
		if edges[key] == nil {
			edges[key] = &acc{}
		}
		add(edges[key], c.err, c.dur)
		if virtual[c.peer] == nil {
			virtual[c.peer] = &acc{}
		}
		add(virtual[c.peer], c.err, c.dur) // what its callers saw is all there is of it
		node(c.svc)
	}
	sampled := math.Exp2(-float64(shift))
	perSec := 1 / sampled / (float64(q.to-q.from) / 1e9)
	quant := func(a *acc, phi float64) float64 {
		if len(a.durs) == 0 {
			return 0
		}
		return quantile(phi, a.durs)
	}
	g := &serviceGraph{Nodes: []graphNode{}, Edges: []graphEdge{}, Spans: len(kept), Sampled: sampled}
	for svc, a := range virtual {
		if nodes[svc] == nil { // a service that sends spans, whose server spans weren't seen, isn't virtual
			nodes[svc] = a
		} else {
			delete(virtual, svc)
		}
	}
	for svc, a := range nodes {
		n := graphNode{ID: svc, Virtual: virtual[svc] != nil, Rate: float64(a.n) * perSec, P50: quant(a, 0.5), P95: quant(a, 0.95)}
		if a.n > 0 {
			n.ErrorShare = float64(a.errs) / float64(a.n)
		}
		g.Nodes = append(g.Nodes, n)
	}
	for k, a := range edges {
		g.Edges = append(g.Edges, graphEdge{k[0], k[1], float64(a.n) * perSec, float64(a.errs) * perSec, quant(a, 0.95)})
	}
	slices.SortFunc(g.Nodes, func(a, b graphNode) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(g.Edges, func(a, b graphEdge) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Target, b.Target))
	})
	return g, nil
}
