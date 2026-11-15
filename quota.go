package main

// Limits (quotas) per organization (Settings → Organizations) and per user (Settings → Users), 0 meaning none.
// They work with organizations off too, as organization 1's. Lines taken in are held to their rate where they
// come in: agents' and modules' lines wait, as for the feed limit (logstore.go), and pushes over it get 429.
// Streams are held where they're made (logstore.go, cluster_logs.go), stored bytes and retention by the log
// store's retention (retainOrgs, from the history loop), queries by orgGate and the query handlers (queryRange),
// and counts where things are made. A user's limits that make sense for one person apply to them: lines and
// bytes they push, queries, and dashboards they own.

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Limits struct {
	LinesPerSec   int64 `json:"linesPerSec,omitempty"` // log lines taken in a second
	BytesPerSec   int64 `json:"bytesPerSec,omitempty"`
	Streams       int   `json:"streams,omitempty"`     // log streams (label combinations)
	StoredBytes   int64 `json:"storedBytes,omitempty"` // log lines kept, compressed; the oldest go first
	Retention     int64 `json:"retention,omitempty"`   // seconds log lines are kept at most
	Queries       int   `json:"queries,omitempty"`     // log queries running at once
	QueriesPerMin int   `json:"queriesPerMin,omitempty"`
	QueryRange    int64 `json:"queryRange,omitempty"` // seconds a query may span
	Dashboards    int   `json:"dashboards,omitempty"` // a user's: those they own
	Users         int   `json:"users,omitempty"`      // members
	Agents        int   `json:"agents,omitempty"`
	AlertRules    int   `json:"alertRules,omitempty"` // the rules of its scheduler sources
}

func (l *Limits) check() error {
	if l.LinesPerSec < 0 || l.BytesPerSec < 0 || l.Streams < 0 || l.StoredBytes < 0 || l.Retention < 0 || l.Queries < 0 ||
		l.QueriesPerMin < 0 || l.QueryRange < 0 || l.Dashboards < 0 || l.Users < 0 || l.Agents < 0 || l.AlertRules < 0 {
		return errors.New("limits can't be negative; 0 is no limit")
	}
	return nil
}

// Usage is what an organization or a user uses of its limits.
type Usage struct {
	LinesPerSec   float64 `json:"linesPerSec"` // over the last minute
	BytesPerSec   float64 `json:"bytesPerSec"`
	Streams       int     `json:"streams"`
	StoredBytes   int64   `json:"storedBytes"`
	Queries       int     `json:"queries"`       // running now
	QueriesPerMin int     `json:"queriesPerMin"` // started in the last minute
	Dashboards    int     `json:"dashboards"`
	Users         int     `json:"users"`
	Agents        int     `json:"agents"`
	AlertRules    int     `json:"alertRules"`
}

// A quotaError is a limit that was hit; the API answers 429 with it.
type quotaError string

func (e quotaError) Error() string { return string(e) }

func overLimit(whose, what string, n int64) error {
	return quotaError(fmt.Sprintf("over %s limit of %d %s", whose, n, what))
}

// quotas is what limits are counted against, in memory: queries running and started, and lines taken in.
// shortcut: each instance of a cluster counts its own, so a limit holds per instance; count them in PostgreSQL or
// share them by gossip if clusters need one total.
type quotas struct {
	mu      sync.Mutex
	running map[string]int          // "org 2", "user ann" → its queries running now
	started map[string][]int64      // → when its queries of the last minute started, unix ns
	gates   map[string]*rateGate    // "lines org 2", "bytes user ann" → its rate
	meters  map[string]*minuteMeter // the same → what came, for usage
	limits  map[int]Limits          // each organization's, as last read from the state
	read    time.Time
}

// A minuteMeter counts what came in the current and the last minute.
type minuteMeter struct{ minute, cur, last int64 }

func (m *minuteMeter) add(n int64, now time.Time) {
	if t := now.Unix() / 60; t != m.minute {
		m.last = 0
		if t == m.minute+1 {
			m.last = m.cur
		}
		m.minute, m.cur = t, 0
	}
	m.cur += n
}

// perSec is the rate over the last 60 seconds, taking the last minute's as even.
func (m *minuteMeter) perSec(now time.Time) float64 {
	gone := float64(now.Unix()%60) / 60 // of this minute
	switch now.Unix() / 60 {
	case m.minute:
		return (float64(m.last)*(1-gone) + float64(m.cur)) / 60
	case m.minute + 1:
		return float64(m.cur) * (1 - gone) / 60
	}
	return 0
}

func (q *quotas) limitsChanged() {
	q.mu.Lock()
	q.read = time.Time{}
	q.mu.Unlock()
}

// orgLimits returns each organization's limits, read from the state again at most every 5 seconds, so another
// instance's change gets here too and lines coming in don't take the store's lock each time.
func (s *Server) orgLimits() map[int]Limits {
	q := &s.quota
	q.mu.Lock()
	lim, fresh := q.limits, time.Since(q.read) < 5*time.Second
	q.mu.Unlock()
	if fresh {
		return lim
	}
	lim = map[int]Limits{}
	s.st.view(func(st *State) {
		for _, id := range orgIDs(st) {
			lim[id] = orgByID(st, id).Limits
		}
	})
	q.mu.Lock()
	q.limits, q.read = lim, time.Now()
	q.mu.Unlock()
	return lim
}

// gate returns a rate gate and its meter, made on first use. The caller holds q.mu.
func (q *quotas) gate(key string) (*rateGate, *minuteMeter) {
	if q.gates == nil {
		q.gates, q.meters = map[string]*rateGate{}, map[string]*minuteMeter{}
	}
	if q.gates[key] == nil {
		q.gates[key], q.meters[key] = &rateGate{}, &minuteMeter{}
	}
	return q.gates[key], q.meters[key]
}

// take counts n against rate without waiting, refusing them while the gate is behind (0: no limit).
func (g *rateGate) take(n int64, rate int64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	if rate <= 0 {
		return true
	}
	if g.next.After(now) {
		return false
	}
	if g.next.Before(now.Add(-time.Second)) {
		g.next = now.Add(-time.Second) // as wait: a quiet while allows a burst of one second's worth
	}
	g.next = g.next.Add(time.Duration(float64(n) / float64(rate) * float64(time.Second)))
	return true
}

// intake holds lines a feed's module or agent sent to its organization's lines and bytes a second, by waiting,
// and counts them. The server's own feeds aren't held: pushes are, at the door (pushQuota).
func (s *Server) intake(f *feed, org int, lines, bytes int) {
	lim := s.orgLimits()[org]
	now := time.Now()
	s.quota.mu.Lock()
	lg, lm := s.quota.gate("lines org " + strconv.Itoa(org))
	bg, bm := s.quota.gate("bytes org " + strconv.Itoa(org))
	lm.add(int64(lines), now)
	bm.add(int64(bytes), now)
	s.quota.mu.Unlock()
	if !perOrgFeed(f.id) {
		lg.wait(lines, lim.LinesPerSec)
		bg.wait(bytes, lim.BytesPerSec)
	}
}

// pushQuota counts a push of lines (bytes) by user name in org against both's lines and bytes a second, or says
// which limit it's over.
func (s *Server) pushQuota(org int, name string, u *User, lines, bytes int) error {
	lim := s.orgLimits()[org]
	var ul Limits
	if u != nil && u.Limits != nil {
		ul = *u.Limits
	}
	q := &s.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	o := " org " + strconv.Itoa(org)
	olg, _ := q.gate("lines" + o)
	obg, _ := q.gate("bytes" + o)
	ulg, ulm := q.gate("lines user " + name)
	ubg, ubm := q.gate("bytes user " + name)
	switch { // taking nothing says whether a gate is behind; then all of them count the push
	case !olg.take(0, lim.LinesPerSec):
		return overLimit("the organization's", "lines a second", lim.LinesPerSec)
	case !obg.take(0, lim.BytesPerSec):
		return overLimit("the organization's", "bytes a second", lim.BytesPerSec)
	case !ulg.take(0, ul.LinesPerSec):
		return overLimit("your", "lines a second", ul.LinesPerSec)
	case !ubg.take(0, ul.BytesPerSec):
		return overLimit("your", "bytes a second", ul.BytesPerSec)
	}
	olg.take(int64(lines), lim.LinesPerSec)
	obg.take(int64(bytes), lim.BytesPerSec)
	ulg.take(int64(lines), ul.LinesPerSec)
	ubg.take(int64(bytes), ul.BytesPerSec)
	now := time.Now()
	ulm.add(int64(lines), now)
	ubm.add(int64(bytes), now)
	return nil
}

// countsAsQuery says whether a request runs a log query: those count against the queries limits. Label lists
// and tails don't.
func countsAsQuery(p string) bool {
	switch p {
	case "/api/query", "/api/query/volume", "/api/query/patterns", "/api/query/fields":
		return true
	}
	if rest, ok := strings.CutPrefix(p, "/loki/api/v1/"); ok {
		p = rest
	} else if rest, ok := strings.CutPrefix(p, "/api/v1/"); ok {
		p = rest
	} else {
		return false
	}
	return p == "query" || p == "query_range" || p == "index/volume_range"
}

// queryQuota counts a query against its organization's and its user's queries at once and a minute, or says
// which limit it's over. It returns what ends the query.
func (s *Server) queryQuota(r *http.Request) (func(), error) {
	if !countsAsQuery(r.URL.Path) || s.peerAuth(r) != "" {
		return func() {}, nil
	}
	org := s.orgOf(r)
	name, u := s.who(r)
	type limited struct {
		key, whose string
		lim        Limits
	}
	var list []limited
	if org > 0 {
		list = append(list, limited{"org " + strconv.Itoa(org), "the organization's", s.orgLimits()[org]})
	}
	if u != nil && u.Limits != nil && name != "" {
		list = append(list, limited{"user " + name, "your", *u.Limits})
	}
	q := &s.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.running == nil {
		q.running, q.started = map[string]int{}, map[string][]int64{}
	}
	now := time.Now().UnixNano()
	for _, l := range list {
		q.started[l.key] = slices.DeleteFunc(q.started[l.key], func(t int64) bool { return t <= now-int64(time.Minute) })
		switch {
		case l.lim.Queries > 0 && q.running[l.key] >= l.lim.Queries:
			return nil, overLimit(l.whose, "queries at once", int64(l.lim.Queries))
		case l.lim.QueriesPerMin > 0 && len(q.started[l.key]) >= l.lim.QueriesPerMin:
			return nil, overLimit(l.whose, "queries a minute", int64(l.lim.QueriesPerMin))
		}
	}
	for _, l := range list {
		q.running[l.key]++
		q.started[l.key] = append(q.started[l.key], now)
	}
	return func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		for _, l := range list {
			q.running[l.key]--
		}
	}, nil
}

// queryRange says whether a query from from to to (unix ns) may span that long, else answers 400 with the
// limit and returns false.
func (s *Server) queryRange(w http.ResponseWriter, r *http.Request, from, to int64) bool {
	org := s.orgOf(r)
	_, u := s.who(r)
	span := (to - from) / int64(time.Second)
	if lim := s.orgLimits()[org].QueryRange; org > 0 && lim > 0 && span > lim {
		http.Error(w, overLimit("the organization's", "seconds a query may span", lim).Error(), http.StatusBadRequest)
		return false
	}
	if u != nil && u.Limits != nil && u.Limits.QueryRange > 0 && span > u.Limits.QueryRange {
		http.Error(w, overLimit("your", "seconds a query may span", u.Limits.QueryRange).Error(), http.StatusBadRequest)
		return false
	}
	return true
}

// ---- counts, where things are made. Each runs in a store update.

func countOrg[T any](items map[string]T, org int, of func(T) int) (n int) {
	for _, x := range items {
		if orgID(of(x)) == org {
			n++
		}
	}
	return n
}

// dashboardsQuota says whether name (u) may make another dashboard in org.
func dashboardsQuota(st *State, org int, name string, u *User) error {
	if lim := orgByID(st, org).Limits.Dashboards; lim > 0 && countOrg(st.Dashboards, org, func(d *Dashboard) int { return d.Org }) >= lim {
		return overLimit("the organization's", "dashboards", int64(lim))
	}
	if raw := st.Users[name]; raw != nil && raw.Limits != nil && raw.Limits.Dashboards > 0 && !u.Admin {
		n := 0
		for _, d := range st.Dashboards {
			if d.Owner == name {
				n++
			}
		}
		if n >= raw.Limits.Dashboards {
			return overLimit("your", "dashboards", int64(raw.Limits.Dashboards))
		}
	}
	return nil
}

func agentsQuota(st *State, org int) error {
	if lim := orgByID(st, org).Limits.Agents; lim > 0 && countOrg(st.Agents, org, func(a *AgentInfo) int { return a.Org }) >= lim {
		return overLimit("the organization's", "agents", int64(lim))
	}
	return nil
}

// usersQuota says whether org may have another member.
func usersQuota(st *State, org int) error {
	n := 0
	for _, u := range st.Users {
		if membershipOf(u, org) != nil {
			n++
		}
	}
	if lim := orgByID(st, org).Limits.Users; lim > 0 && n >= lim {
		return overLimit("the organization's", "users", int64(lim))
	}
	return nil
}

// alertRules counts the rules of an organization's scheduler sources.
func alertRules(st *State, org int) (n int) {
	for _, in := range st.Instances {
		if in.Module == "scheduler" && orgID(in.Org) == org {
			if rules, err := parseRules(in.Settings["rules"], time.UTC); err == nil {
				n += len(rules)
			}
		}
	}
	return n
}

// alertRulesQuota says whether org may have its scheduler sources' rules with in as source name, in place of
// what that source has now.
func alertRulesQuota(st *State, org int, name string, in *Instance) error {
	lim := orgByID(st, org).Limits.AlertRules
	if lim <= 0 || in.Module != "scheduler" {
		return nil
	}
	rules, _ := parseRules(in.Settings["rules"], time.UTC)
	n := alertRules(st, org) + len(rules)
	if old := st.Instances[name]; old != nil && orgID(old.Org) == org && old.Module == "scheduler" {
		was, _ := parseRules(old.Settings["rules"], time.UTC)
		n -= len(was)
	}
	if n > lim && len(rules) > 0 {
		return overLimit("the organization's", "alert rules", int64(lim))
	}
	return nil
}

// ---- usage

func (s *Server) orgUsage(org int) Usage {
	var u Usage
	s.st.view(func(st *State) {
		u.Dashboards = countOrg(st.Dashboards, org, func(d *Dashboard) int { return d.Org })
		u.Agents = countOrg(st.Agents, org, func(a *AgentInfo) int { return a.Org })
		u.AlertRules = alertRules(st, org)
		for _, x := range st.Users {
			if membershipOf(x, org) != nil {
				u.Users++
			}
		}
	})
	s.meterUsage(&u, "org "+strconv.Itoa(org))
	if ls := s.hub.logs.Load(); ls != nil {
		ls.mu.Lock()
		u.Streams = ls.perOrg[org]
		ls.mu.Unlock()
		// shortcut: in a cluster, the streams and bytes are this instance's; ask the ingesters if that matters.
		ls.sql.QueryRow("SELECT coalesce(sum(c.bytes), 0) FROM chunks c JOIN streams s ON s.id = c.stream WHERE s.org = ?", org).Scan(&u.StoredBytes)
	}
	return u
}

// meterUsage fills in the rates and queries of key ("org 2", "user ann").
func (s *Server) meterUsage(u *Usage, key string) {
	now := time.Now()
	q := &s.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	if m := q.meters["lines "+key]; m != nil {
		u.LinesPerSec = m.perSec(now)
	}
	if m := q.meters["bytes "+key]; m != nil {
		u.BytesPerSec = m.perSec(now)
	}
	u.Queries = q.running[key]
	for _, t := range q.started[key] {
		if t > now.Add(-time.Minute).UnixNano() {
			u.QueriesPerMin++
		}
	}
}

func (s *Server) getUserLimits(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var lim Limits
	var u Usage
	found := false
	s.st.view(func(st *State) {
		if x := st.Users[name]; x != nil {
			found = true
			if x.Limits != nil {
				lim = *x.Limits
			}
			for _, d := range st.Dashboards {
				if d.Owner == name {
					u.Dashboards++
				}
			}
		}
	})
	if !found {
		http.NotFound(w, r)
		return
	}
	s.meterUsage(&u, "user "+name)
	writeJSON(w, map[string]any{"limits": lim, "usage": u})
}

// putUserLimits sets a user's limits: lines and bytes a second, queries at once and a minute, the longest query
// range and dashboards; the rest are organizations' only.
func (s *Server) putUserLimits(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var in Limits
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.check(); err != nil {
		httpError(w, err)
		return
	}
	err := s.st.update(func(st *State) error {
		u := st.Users[name]
		if u == nil {
			return errNotFound
		}
		nu := *u
		nu.Limits = &Limits{LinesPerSec: in.LinesPerSec, BytesPerSec: in.BytesPerSec, Queries: in.Queries, QueriesPerMin: in.QueriesPerMin,
			QueryRange: in.QueryRange, Dashboards: in.Dashboards}
		if *nu.Limits == (Limits{}) {
			nu.Limits = nil
		}
		st.Users[name] = &nu
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- the log store

// retainOrgs deletes what organizations' limits say is due: lines older than their retention, then their oldest
// while they keep more than their stored bytes. The history loop runs it after the log store's own retention.
// shortcut: it sees this instance's store, so in a cluster the stored bytes hold per ingester, and chunks already in
// shared storage keep to its own retention (cluster_logs_shared.go); apply the limits there if clusters need them.
func (s *Server) retainOrgs(ls *logStore, now int64) {
	for org, lim := range s.orgLimits() {
		if lim.Retention > 0 {
			if _, err := ls.sql.Exec("DELETE FROM chunks WHERE t1 < ? AND stream IN (SELECT id FROM streams WHERE org = ?)", (now-lim.Retention)*1e9, org); err != nil {
				log.Printf("log store: organization %d's retention: %v", org, err)
			}
		}
		for i := 0; lim.StoredBytes > 0 && i < 100; i++ {
			var used, n int64
			ls.sql.QueryRow("SELECT coalesce(sum(c.bytes), 0), count(*) FROM chunks c JOIN streams s ON s.id = c.stream WHERE s.org = ?", org).Scan(&used, &n)
			if used <= lim.StoredBytes || n == 0 {
				break
			}
			_, err := ls.sql.Exec("DELETE FROM chunks WHERE id IN (SELECT c.id FROM chunks c JOIN streams s ON s.id = c.stream WHERE s.org = ? ORDER BY c.t1 LIMIT ?)",
				org, max(1, (used-lim.StoredBytes)*n/used+1))
			if err != nil {
				log.Printf("log store: organization %d's stored bytes: %v", org, err)
				break
			}
		}
	}
}

// orgStreams is the most streams org may have (0: no limit), for the log store.
func (s *Server) orgStreams(org int) int { return s.orgLimits()[org].Streams }
