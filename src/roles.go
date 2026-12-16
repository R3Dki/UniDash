package unidash

// Roles (cluster mode, serve -roles): the kinds of work an instance does. A request for work this instance
// has no role for goes on to a live member that has it, signed and for the same user. Agents are sent to
// the ingesters instead, which they add to their server list.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

var roleNames = []string{"web", "ingest", "query", "rules", "compact"}

// parseRoles reads -roles: "all" (or nothing), or some of roleNames separated by commas.
func parseRoles(s string) ([]string, error) {
	if s = strings.TrimSpace(s); s == "" || s == "all" {
		return slices.Clone(roleNames), nil
	}
	var out []string
	for _, r := range strings.Split(s, ",") {
		r = strings.TrimSpace(r)
		if !slices.Contains(roleNames, r) {
			return nil, fmt.Errorf("-roles: %q isn't a role; use all, or some of %s", r, strings.Join(roleNames, ","))
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out, nil
}

// roleFor is the role that answers requests for path; "" means every instance does.
func roleFor(path string) string {
	switch {
	case strings.HasPrefix(path, "/api/cluster/"), strings.HasPrefix(path, "/api/push/"), // devpush.go: on to the source's instance
		path == "/ready": // each instance answers for itself, for load balancers (drain.go)
		return ""
	case strings.HasPrefix(path, "/api/agent/"), path == "/loki/api/v1/push", path == "/v1/logs", path == "/v1/traces", path == "/v1/profiles",
		path == "/v1development/profiles", path == "/api/v2/spans", path == "/api/v1/spans", path == "/api/traces", path == "/ingest",
		path == "/push.v1.PusherService/Push": // push.go
		return "ingest"
	case path == "/api/query", strings.HasPrefix(path, "/api/query/"), strings.HasPrefix(path, "/loki/api/"), strings.HasPrefix(path, "/api/v1/"),
		strings.HasPrefix(path, "/api/spans/"), strings.HasPrefix(path, "/api/profiles/"), tempoQueryPath(path),
		strings.HasPrefix(path, "/querier.v1.QuerierService/"), strings.HasPrefix(path, "/tempopb.StreamingQuerier/"):
		return "query"
	}
	return "web"
}

// tempoQueryPath says whether path is one of Tempo's query API's (tempoapi.go); POST /api/traces, Jaeger's push,
// isn't.
func tempoQueryPath(path string) bool {
	switch {
	case path == "/api/echo", path == "/api/status/buildinfo", path == "/api/search", strings.HasPrefix(path, "/api/search/"),
		strings.HasPrefix(path, "/api/v2/search/"), strings.HasPrefix(path, "/api/traces/"), strings.HasPrefix(path, "/api/v2/traces/"),
		strings.HasPrefix(path, "/api/metrics/"):
		return true
	}
	return false
}

// clustered checks requests signed by other instances, and sends requests that need a role this instance
// lacks on to a member with it. Outside cluster mode it's next itself.
func (s *Server) clustered(next http.Handler) http.Handler {
	c := s.cluster
	if c == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Unidash-Peer") != "" || r.Header.Get("X-Unidash-Sig") != "" {
			peer, err := c.verify(r)
			if err != nil {
				http.Error(w, "not signed by this cluster: "+err.Error(), http.StatusUnauthorized)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), peerKey{}, peer))
		}
		role := roleFor(r.URL.Path)
		if me := c.self(); role == "" || me.has(role) || s.peerAuth(r) != "" { // another instance chose this one
			next.ServeHTTP(w, r)
			return
		}
		ms := c.alive(role)
		if strings.HasPrefix(r.URL.Path, "/api/agent/") {
			type ingester struct {
				URL string `json:"url"`
				Pin string `json:"pin,omitempty"`
			}
			list := []ingester{}
			for _, m := range ms {
				list = append(list, ingester{m.Addr, m.Pin})
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]any{"error": "this UniDash instance doesn't take agents: connect to one of the ingesters", "ingesters": list})
			return
		}
		if len(ms) == 0 {
			http.Error(w, "no UniDash instance with the "+role+" role is up", http.StatusServiceUnavailable)
			return
		}
		s.forward(w, r, ms[mrand.IntN(len(ms))])
	})
}

// forward sends r on to member m, signed and for the same user, and passes its answer back.
func (s *Server) forward(w http.ResponseWriter, r *http.Request, m member) {
	c := s.cluster
	as, org := "", strconv.Itoa(s.orgOf(r)) // the organization it acts in goes along (orgs.go)
	internal, agent := s.bearer(r)
	if name, u := s.who(r); u != nil {
		as = name
	} else if internal { // this instance's own modules
		as = "*"
	}
	limit, done := int64(maxPeerBody), func() {}
	if as == "" && agent == "" && r.ContentLength != 0 && r.Context().Value(pushChecked{}) == nil { // a device's push: its key checked, its body read (devpush.go)
		// Without credentials: a few bodies of up to 1 MB at once, each sent within 10 s, so strangers can't fill the memory.
		select {
		case c.strangers <- struct{}{}:
		default:
			http.Error(w, "too many requests without a login at once: try again", http.StatusServiceUnavailable)
			return
		}
		limit = strangerMax
		rc := http.NewResponseController(w)
		rc.SetReadDeadline(time.Now().Add(10 * time.Second))
		done = func() {
			rc.SetReadDeadline(time.Time{})
			<-c.strangers
		}
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	done()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if int64(len(b)) > limit {
		http.Error(w, "the request is too large to pass on", http.StatusRequestEntityTooLarge)
		return
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
	target, err := url.Parse(m.Addr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	var login ProxySettings
	s.st.view(func(st *State) { login = st.Login.Proxy })
	client := remoteHost(r) // a signed request's says where it came from in turn
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host // the address the browser used, for its origin checks
			for k := range pr.Out.Header {
				if strings.HasPrefix(k, "X-Unidash-") {
					delete(pr.Out.Header, k) // only this instance may say these
				}
			}
			// Proxy login was judged here, from the client's address (as); m would judge it from this instance's.
			pr.Out.Header.Del(login.Header)
			pr.Out.Header.Del(login.GroupsHeader)
			if as != "" {
				pr.Out.Header.Set("X-Unidash-As", as)
				pr.Out.Header.Set("X-Unidash-Org", org)
			}
			if pr.In.Context().Value(heldKey{}) != nil { // sent to a feed's holder, audited here (cluster_live.go)
				pr.Out.Header.Set("X-Unidash-Forwarded", "1")
			}
			pr.Out.Header.Set("X-Unidash-Client", client)
			pr.Out.Header.Set("X-Unidash-To", m.Name)
			c.sign(pr.Out.Header, pr.Out.Method, pr.Out.URL.RequestURI(), b)
		},
		Transport:     c.client(m.Pin).Transport,
		FlushInterval: -1, // live streams pass straight through
	}
	proxy.ServeHTTP(w, r)
}

// takesAgents says whether address i didn't send the agent elsewhere.
func (a *agent) takesAgents(i int32) bool {
	a.tmu.RLock()
	defer a.tmu.RUnlock()
	return !a.targets[i].noAgents
}

// addTargets takes the ingesters a cluster instance sent the agent to (its 503 to /api/agent/connect) and
// adds those it lacks to its addresses. It says whether body was such a list. The instance that sent it
// isn't checked again to move back to.
func (a *agent) addTargets(body []byte) bool {
	var in struct {
		Ingesters []struct{ URL, Pin string } `json:"ingesters"`
	}
	if json.Unmarshal(body, &in) != nil || in.Ingesters == nil {
		return false
	}
	a.tmu.Lock()
	defer a.tmu.Unlock()
	cur := &a.targets[a.cur.Load()]
	cur.noAgents = true
	// An agent on HTTPS doesn't move to plain HTTP, and one that checks a pin doesn't move to an address without one:
	// either would hand its token, and its commands, to whoever is on the way.
	secure, pinned := strings.HasPrefix(cur.url, "https://"), cur.client != agentClient
	for _, g := range in.Ingesters {
		u := strings.TrimRight(g.URL, "/")
		if !strings.HasPrefix(u, "https://") && (secure || !strings.HasPrefix(u, "http://")) || pinned && g.Pin == "" ||
			slices.ContainsFunc(a.targets, func(t agentTarget) bool { return t.url == u || t.from == u }) {
			continue
		}
		client := agentClient
		if g.Pin != "" {
			t := agentClient.Transport.(*http.Transport).Clone()
			t.TLSClientConfig = pinnedTLS(g.Pin)
			client = &http.Client{Transport: t}
		}
		a.targets = append(a.targets, agentTarget{from: u, url: u, client: client})
	}
	return true
}
