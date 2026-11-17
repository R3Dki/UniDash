package unidash

// Agents across the cluster: the agents list, the agent config page and the feed list show every agent connected to
// any live member, asking each with GET /api/cluster/agents. Outside cluster mode only this instance's agents count.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"
)

// agentHere is what the instance an agent is connected to knows of it.
type agentHere struct {
	Received int64                `json:"received"`           // bytes since that instance started
	Address  string               `json:"address"`            // of its connection
	Instance string               `json:"instance,omitempty"` // the instance, in cluster mode
	Info     json.RawMessage      `json:"info,omitempty"`     // from another instance: the latest message of its agent feed
	Modules  map[string]*Manifest `json:"modules,omitempty"`  // and its modules' manifests
}

// agentsHere is the agents connected to this instance; with full, also their latest info and manifests, for others.
func (s *Server) agentsHere(full bool) map[string]agentHere {
	out := map[string]agentHere{}
	s.mu.Lock()
	for name, c := range s.agents {
		a := agentHere{Received: c.rx.Load(), Address: c.addr}
		if full {
			a.Modules = c.mods
		}
		out[name] = a
	}
	s.mu.Unlock()
	if !full {
		return out
	}
	for name, a := range out {
		if f := s.hub.lookup(name + "/agent"); f != nil {
			a.Info = f.latest()
			out[name] = a
		}
	}
	return out
}

// connectedAgents is every agent connected to this instance and, in cluster mode, to the other live members, with
// the instance it's on. One connected to two at once, while it moves, shows on this one or the first by name. A
// member that doesn't answer within 2 s leaves its agents out.
func (s *Server) connectedAgents(ctx context.Context) map[string]agentHere {
	out := s.agentsHere(false)
	c := s.cluster
	if c == nil {
		return out
	}
	for name, a := range out {
		a.Instance = c.name
		out[name] = a
	}
	// shortcut: every agents or feed list asks every member; gossip each member's agent count and ask only those
	// with agents if clusters grow to dozens of members.
	others := slices.DeleteFunc(c.alive(""), func(m member) bool { return m.Name == c.name })
	answers := make([]map[string]agentHere, len(others))
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, m := range others {
		wg.Go(func() {
			resp, err := c.call(ctx, m, "GET", "/api/cluster/agents", nil)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			var got map[string]agentHere
			if resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&got) == nil {
				for name, a := range got {
					a.Instance = m.Name
					got[name] = a
				}
				answers[i] = got
			}
		})
	}
	wg.Wait()
	for _, got := range answers {
		for name, a := range got {
			if _, ok := out[name]; !ok {
				out[name] = a
			}
		}
	}
	return out
}

// clusterAgents answers another member with the agents connected here.
func (s *Server) clusterAgents(w http.ResponseWriter, r *http.Request) {
	if s.peerAuth(r) == "" {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	writeJSON(w, s.agentsHere(true))
}
