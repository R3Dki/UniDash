package unidash

// Draining (docs/cluster.md, "Draining"): on SIGTERM, or POST /api/cluster/drain, an instance stops taking work
// before it stops. GET /ready answers 503 at once, so load balancers send it nothing new; in a cluster it gives up
// the floating address and its leases and leaves, so the others stop sending it requests and take its work over.
// After a while for load balancers to notice, its live streams and agents' sessions end, so browsers, programs and
// agents reconnect elsewhere; serveCmd then waits a bounded time for the requests left, and exits.

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type drainState struct {
	on   atomic.Bool
	once sync.Once
	end  chan struct{} // closed when live streams should end: draining got that far, or the server stopped
	ask  chan struct{} // an admin asked for a drain; serveCmd takes it
}

func (d *drainState) init(ctx context.Context) {
	d.end, d.ask = make(chan struct{}), make(chan struct{}, 1)
	context.AfterFunc(ctx, d.close)
}

func (d *drainState) close() { d.once.Do(func() { close(d.end) }) }

// ending is closed when live streams and agents' sessions should end.
func (s *Server) ending() <-chan struct{} { return s.drain.end }

// drainNow starts a drain, if none has: not ready, out of the cluster, and after lbWait, streams ended. It frees
// every lease but the server sources', which place (cluster_live.go) hands over or release frees at the stop.
func (s *Server) drainNow(lbWait time.Duration) {
	if !s.drain.on.CompareAndSwap(false, true) {
		return
	}
	log.Printf("draining: /ready answers 503; live streams and agents move on in %s", lbWait)
	if c := s.cluster; c != nil {
		if c.vip != nil {
			c.vip.release("this instance is draining") // before leaving, so the next takes it the moment it hears
		}
		c.mu.Lock()
		wanted := slices.Clone(c.wanted)
		c.mu.Unlock()
		for _, l := range wanted {
			if !strings.HasPrefix(l, "module:") { // rules, compact, offsite…; server sources move as place decides
				c.drop(l)
			}
		}
		c.leave() // the others stop passing it requests, and its server sources move to their next choice
	}
	select {
	case <-time.After(lbWait):
	case <-s.ctx.Done():
	}
	s.drain.close()
}

// drainWait is how much of a drain is for load balancers to notice /ready: a third, in a cluster; none without
// one, where there's nowhere else to go.
func (s *Server) drainWait(total time.Duration) time.Duration {
	if s.cluster == nil {
		return 0
	}
	return total / 3
}

// postDrain drains an instance of the cluster (?name=, this one by default), which then stops.
func (s *Server) postDrain(w http.ResponseWriter, r *http.Request) {
	c := s.cluster
	if name := r.URL.Query().Get("name"); name != "" && name != c.name {
		ms := c.alive("")
		i := slices.IndexFunc(ms, func(m member) bool { return m.Name == name })
		if i < 0 {
			http.Error(w, "no live instance called "+name, http.StatusNotFound)
			return
		}
		s.forward(w, r.WithContext(context.WithValue(r.Context(), heldKey{}, true)), ms[i]) // audited here
		return
	}
	select {
	case s.drain.ask <- struct{}{}:
	default: // already asked
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]string{"name": c.name})
}
