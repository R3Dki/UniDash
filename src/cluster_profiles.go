package unidash

// cluster_profiles.go: the bases of profiles sent whole (profileBases, receive_pyroscope.go) on UniDash's own port.
// Each organization's series are apart. In a cluster a load balancer may send a series' pushes to any instance, so
// each series' base is kept on one, its owner: the first live ingest member of profile:<key> on the ring. The
// instance a push comes in on sends the profile there over the signed cluster API and stores what comes back, the
// difference; if the owner doesn't answer, the next one takes it (and starts the series' count again).

import (
	"context"
	"io"
	"net/http"
	"strconv"
)

// clusterBase is a profile for its series' owner; clusterBaseKept the owner's answer.
type clusterBase struct {
	Key    string
	Labels map[string]string
	Pprof  []byte // uncompressed
}

type clusterBaseKept struct {
	Kept  bool   // false: the profile only starts its series' count
	Pprof []byte // what to keep
}

// profileBaser is the main port's: r's organization's series, their bases on their owners in a cluster.
func (s *Server) profileBaser(r *http.Request) profileBaser {
	org := 1
	if _, u := s.who(r); u != nil {
		org = u.inOrg()
	}
	scope := "org" + strconv.Itoa(org)
	return func(p *pprofProfile, labels map[string]string) *pprofProfile {
		key := scope + "\x00" + labelKey(labels)
		if s.cluster != nil && profileCumulativeTypes(p, labels) != nil {
			if kept, ok := s.ownerBase(key, p, labels); ok {
				return kept
			}
		}
		return s.bases.base(p, labels, key)
	}
}

// ownerBase has the owner of key's series keep its base and returns what to keep, unless this instance is the
// owner or none answers (ok false).
func (s *Server) ownerBase(key string, p *pprofProfile, labels map[string]string) (kept *pprofProfile, ok bool) {
	c, ls := s.cluster, s.hub.logs.Load()
	if ls == nil || ls.cluster == nil {
		return nil, false
	}
	alive := map[string]member{}
	for _, m := range c.alive("ingest") {
		alive[m.Name] = m
	}
	in := clusterBase{key, labels, p.encode()}
	for _, o := range c.owners("profile:"+key, len(alive)+1) { // the ring holds suspect members too: those are passed over
		if o == c.name {
			return nil, false
		}
		m, live := alive[o]
		if !live {
			continue
		}
		var out clusterBaseKept
		ctx, cancel := context.WithTimeout(s.ctx, pushTimeout)
		err := ls.cluster.post(ctx, m, "", "/api/cluster/profilebase", in, &out)
		cancel()
		if err == nil && out.Kept {
			kept, err = decodePprof(out.Pprof)
		}
		if err != nil {
			ls.cluster.complain("a profile's base went to the next owner: %s: %v", o, err)
			continue
		}
		return kept, true
	}
	return nil, false
}

// postClusterProfileBase keeps the base of a series another instance sent a profile of, as its owner.
func (s *Server) postClusterProfileBase(w http.ResponseWriter, r *http.Request) {
	if s.peerAuth(r) == "" {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	if me := s.cluster.self(); !me.has("ingest") {
		http.Error(w, "this instance doesn't take profiles", http.StatusServiceUnavailable)
		return
	}
	var in clusterBase
	if !readGob(w, io.LimitReader(r.Body, maxPeerBody), &in) {
		return
	}
	p, err := decodePprof(in.Pprof)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var out clusterBaseKept
	if kept := s.bases.base(p, in.Labels, in.Key); kept != nil {
		out = clusterBaseKept{true, kept.encode()}
	}
	writeGob(w, out)
}
