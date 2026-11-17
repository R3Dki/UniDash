package unidash

// cluster_traces.go: tail sampling in a cluster (tailsample.go). A trace is decided by one instance, its owner: the
// first live ingest member of trace:<id> on the ring. The instance spans come in on sends them there over the signed
// cluster API, gob as log pushes, and answers its sender once the owner has them waiting, journaled (on disk with
// "safe" durability); if the owner doesn't answer, the next owner takes them. A trace split by that (or by a member joining) may be decided twice, a part on
// each.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/gob"
	"fmt"
	"io"
	"net/http"
	"sync"
)

const tailSends = 8 // owners a batch of spans is sent to at once

// tailPush is spans for their traces' owner, as they came from an organization's feed.
type tailPush struct {
	Org          int
	Feed, Module string
	Lines        []pushLine
	Spans        []spanMeta // of each line
}

// route hands spans to their traces' owners at once, tailSends at a time, waiting here for this instance's, and
// returns once each owner took its share. Spans no live owner took are counted in the error.
func (t *tailSampler) route(ls *logStore, org int, feed, module string, lines []parsedLine, metas []spanMeta) error {
	c := t.s.cluster
	alive := map[string]member{}
	for _, m := range c.alive("ingest") {
		alive[m.Name] = m
	}
	failed := map[string]bool{}
	owner := map[string]string{} // trace id → its owner, while none failed
	ownerOf := func(id string) string {
		if o, ok := owner[id]; ok {
			return o
		}
		o := ""
		for n := 1; o == ""; n++ { // the ring holds suspect members too: those are passed over
			os := c.owners("trace:"+id, n)
			if len(os) < n {
				break
			}
			if m := os[n-1]; !failed[m] && (m == c.name || alive[m].Name != "") {
				o = m
			}
		}
		owner[id] = o
		return o
	}
	left := make([]int, len(lines))
	for i := range left {
		left[i] = i
	}
	lost := 0
	var why error
	for len(left) > 0 {
		groups := map[string][]int{}
		for _, i := range left {
			if o := ownerOf(metas[i].Trace); o != "" {
				groups[o] = append(groups[o], i)
			} else {
				lost++
			}
		}
		left = nil
		var wg sync.WaitGroup
		var mu sync.Mutex
		sem := make(chan struct{}, tailSends)
		for name, idx := range groups {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				var err error
				if name == c.name {
					err = t.add(org, feed, module, pick(lines, idx), pick(metas, idx))
				} else {
					err = t.send(ls, alive[name], tailPush{org, feed, module, pushLines(pick(lines, idx)), pick(metas, idx)})
				}
				if err != nil {
					t.complain("spans for %s went to the next owner: %v", name, err)
					mu.Lock()
					failed[name], why = true, err
					left = append(left, idx...)
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		clear(owner) // a failed owner is passed over from now on
	}
	if lost > 0 {
		return fmt.Errorf("%d spans weren't taken: no instance with the ingest role answered (%v)", lost, why)
	}
	return nil
}

func pick[T any](s []T, idx []int) []T {
	out := make([]T, len(idx))
	for j, i := range idx {
		out[j] = s[i]
	}
	return out
}

// send posts spans to their owner m, gzipped gob, and returns once they're waiting there.
func (t *tailSampler) send(ls *logStore, m member, p tailPush) error {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if err := gob.NewEncoder(zw).Encode(p); err != nil {
		return err
	}
	zw.Close()
	ctx, cancel := context.WithTimeout(t.s.ctx, pushTimeout)
	defer cancel()
	resp, err := ls.cluster.send(ctx, m, "", "/api/cluster/traces", b.Bytes()) // cluster_logs.go
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// postClusterTraces takes spans another instance sent this one as their traces' owner.
func (s *Server) postClusterTraces(w http.ResponseWriter, r *http.Request) {
	if s.peerAuth(r) == "" {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	ls, me := s.hub.logs.Load(), s.cluster.self()
	if ls == nil || ls.sampler == nil || !me.has("ingest") {
		http.Error(w, "this instance doesn't take spans", http.StatusServiceUnavailable)
		return
	}
	zr, err := gzip.NewReader(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var p tailPush
	if !readGob(w, io.LimitReader(zr, 4*maxPeerBody), &p) {
		return
	}
	if len(p.Lines) != len(p.Spans) {
		http.Error(w, "a span for each line", http.StatusBadRequest)
		return
	}
	if err := ls.sampler.add(p.Org, p.Feed, p.Module, parsedLines(p.Lines), p.Spans); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
