package unidash

// Limits (quotas) per organization (Settings → Organizations) and per user (Settings → Users), 0 meaning none.
// They work with organizations off too, as organization 1's. Lines taken in are held to their rate where they
// come in: agents' and modules' lines wait, as for the feed limit (logstore.go), and pushes over it get 429.
// Streams are held where they're made (logstore.go, cluster_logs.go), stored bytes and retention by the log
// store's retention (retainOrgs, from the history loop), queries by orgGate and the query handlers (queryRange),
// and counts where things are made. A user's limits that make sense for one person apply to them: lines and
// bytes they push, queries, and dashboards they own.
//
// In a cluster, the rates and queries are counted by each instance and shared in the gossip (report), and the
// streams and stored bytes are asked of the ingesters or read from shared storage's index (orgKept), so the limits
// hold for the cluster as a whole.

import (
	"context"
	"encoding/json"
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

	SpansPerSec        int64 `json:"spansPerSec,omitempty"`        // spans taken in a second (spanstore.go)
	ProfileBytesPerSec int64 `json:"profileBytesPerSec,omitempty"` // bytes of profiles, uncompressed

	AssistantTokens int64 `json:"assistantTokens,omitempty"` // tokens the assistant may use a day (assistant.go); 0: its own setting
}

func (l *Limits) check() error {
	if l.LinesPerSec < 0 || l.BytesPerSec < 0 || l.Streams < 0 || l.StoredBytes < 0 || l.Retention < 0 || l.Queries < 0 ||
		l.QueriesPerMin < 0 || l.QueryRange < 0 || l.Dashboards < 0 || l.Users < 0 || l.Agents < 0 || l.AlertRules < 0 ||
		l.SpansPerSec < 0 || l.ProfileBytesPerSec < 0 || l.AssistantTokens < 0 {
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

	SpansPerSec        float64 `json:"spansPerSec"`
	ProfileBytesPerSec float64 `json:"profileBytesPerSec"`

	AssistantTokens int64 `json:"assistantTokens"` // today
}

// A quotaError is a limit that was hit; the API answers 429 with it.
type quotaError string

func (e quotaError) Error() string { return string(e) }

func overLimit(whose, what string, n int64) error {
	return quotaError(fmt.Sprintf("over %s limit of %d %s", whose, n, what))
}

// quotas is what limits are counted against, in memory: queries running and started, and lines taken in. In a
// cluster, each instance gossips its counts every second (report) and adds the other live members' to its own
// (others), so a limit may be overshot by about a second's traffic.
type quotas struct {
	mu       sync.Mutex
	running  map[string]int          // "org 2", "user ann" → its queries running now
	started  map[string][]int64      // → when its queries of the last minute started, unix ns
	gates    map[string]*rateGate    // "lines org 2", "bytes user ann" → its rate
	meters   map[string]*minuteMeter // the same → what came, for usage
	limits   map[int]Limits          // each organization's, as last read from the state
	read     time.Time
	reported time.Time // when report last ran

	kmu    sync.Mutex       // held while asking the other ingesters what they keep
	kept   map[int][2]int64 // what they keep of each organization, [streams, stored bytes], added up
	keptAt time.Time

	smu       sync.Mutex  // the cluster's streams of each organization with a limit on them (orgStreamsNow)
	streams   map[int]int // as last counted
	streamsAt time.Time
	counting  bool
}

// A minuteMeter counts what came in the current and the last minute, and since the last report.
type minuteMeter struct{ minute, cur, last, fresh int64 }

func (m *minuteMeter) add(n int64, now time.Time) {
	m.fresh += n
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

// report is this instance's counts, for the other members of a cluster (cluster.go's round, every second): each
// key's [now, over the last minute], as lines or bytes a second ("lines org 2") or queries running and started
// ("org 2"), for the keys with any.
func (q *quotas) report(now time.Time) map[string][2]float64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	secs := max(now.Sub(q.reported), time.Millisecond).Seconds() // since the last report; long at the first, which says 0
	q.reported = now
	out := map[string][2]float64{}
	add := func(key string, i int, v float64) {
		if v > 0 {
			x := out[key]
			x[i] = v
			out[key] = x
		}
	}
	for k, m := range q.meters {
		add(k, 0, float64(m.fresh)/secs)
		add(k, 1, m.perSec(now))
		m.fresh = 0
	}
	for k, n := range q.running {
		add(k, 0, float64(n))
	}
	cut := now.Add(-time.Minute).UnixNano()
	for k, ts := range q.started {
		n := 0
		for _, t := range ts {
			if t > cut {
				n++
			}
		}
		add(k, 1, float64(n))
	}
	return out
}

var alone = &clusterUse{members: 1}

// others is what the other live members of a cluster last said of their counts, added up (cluster.go); outside
// cluster mode, nothing.
func (s *Server) others() *clusterUse {
	if s.cluster != nil {
		if u := s.cluster.use.Load(); u != nil {
			return u
		}
	}
	return alone
}

// share is how much of rate, a limit a second (0: none), key ("lines org 2") may take here now: what the other live
// members of a cluster leave of it, and at least an equal share, so a busy instance can't hold the others up.
func (s *Server) share(key string, rate int64) int64 {
	if rate <= 0 {
		return rate
	}
	o := s.others()
	return max(rate-int64(o.sum[key][0]), rate/int64(o.members), 1)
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

// A rateCount is an amount taken in against a rate limit: its key ("lines", "bytes", "spans", "profilebytes", as
// gates and the gossip name them, with " org 2" or " user ann") and how many.
type rateCount struct {
	key string
	n   int
}

// rateLimits are the limits a second each key is held to, and what they're called.
var rateLimits = map[string]struct {
	what string
	of   func(l Limits) int64
}{
	"lines":        {"lines a second", func(l Limits) int64 { return l.LinesPerSec }},
	"bytes":        {"bytes a second", func(l Limits) int64 { return l.BytesPerSec }},
	"spans":        {"spans a second", func(l Limits) int64 { return l.SpansPerSec }},
	"profilebytes": {"profile bytes a second", func(l Limits) int64 { return l.ProfileBytesPerSec }},
}

// intake holds lines a feed's module or agent sent to its organization's lines and bytes a second, by waiting,
// and counts them. The server's own feeds aren't held: pushes are, at the door (pushQuota).
func (s *Server) intake(f *feed, org int, lines, bytes int) {
	s.intakeAll(f, org, []rateCount{{"lines", lines}, {"bytes", bytes}})
}

// intakeAll is intake for any amounts: spans and profile bytes too (spanstore.go).
func (s *Server) intakeAll(f *feed, org int, counts []rateCount) {
	lim := s.orgLimits()[org]
	now := time.Now()
	o := " org " + strconv.Itoa(org)
	gates := make([]*rateGate, len(counts))
	s.quota.mu.Lock()
	for i, c := range counts {
		g, m := s.quota.gate(c.key + o)
		m.add(int64(c.n), now)
		gates[i] = g
	}
	s.quota.mu.Unlock()
	if !perOrgFeed(f.id) {
		for i, c := range counts {
			gates[i].wait(c.n, s.share(c.key+o, rateLimits[c.key].of(lim)))
		}
	}
}

// pushQuota counts a push of lines (bytes) by user name in org against both's lines and bytes a second, or says
// which limit it's over.
func (s *Server) pushQuota(org int, name string, u *User, lines, bytes int) error {
	return s.pushQuotaOf(org, name, u, []rateCount{{"lines", lines}, {"bytes", bytes}})
}

// pushQuotaOf is pushQuota for any amounts: spans and profile bytes too (spanstore.go).
func (s *Server) pushQuotaOf(org int, name string, u *User, counts []rateCount) error {
	var ul Limits
	if u != nil && u.Limits != nil {
		ul = *u.Limits
	}
	type scope struct {
		key, whose string
		lim        Limits
	}
	scopes := []scope{{" org " + strconv.Itoa(org), "the organization's", s.orgLimits()[org]}, {" user " + name, "your", ul}}
	rates := make([][]int64, len(scopes))
	for i, sc := range scopes {
		for _, c := range counts {
			rates[i] = append(rates[i], s.share(c.key+sc.key, rateLimits[c.key].of(sc.lim)))
		}
	}
	q := &s.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, sc := range scopes { // taking nothing says whether a gate is behind; then all of them count the push
		for j, c := range counts {
			if g, _ := q.gate(c.key + sc.key); !g.take(0, rates[i][j]) {
				return overLimit(sc.whose, rateLimits[c.key].what, rateLimits[c.key].of(sc.lim))
			}
		}
	}
	now := time.Now()
	for i, sc := range scopes {
		for j, c := range counts {
			g, m := q.gate(c.key + sc.key)
			g.take(int64(c.n), rates[i][j])
			if i > 0 { // the organization's are counted where the lines are taken in (intake)
				m.add(int64(c.n), now)
			}
		}
	}
	return nil
}

// countsAsQuery says whether a request runs a log, trace or profile query: those count against the queries limits.
// Label lists and tails don't.
func countsAsQuery(p string) bool {
	switch p {
	case "/api/query", "/api/query/volume", "/api/query/patterns", "/api/query/fields",
		"/api/spans/search", "/api/spans/query", "/api/spans/servicegraph", "/api/search", "/api/metrics/query_range", "/api/metrics/query",
		"/tempopb.StreamingQuerier/Search", "/tempopb.StreamingQuerier/MetricsQueryRange", "/tempopb.StreamingQuerier/MetricsQueryInstant",
		"/api/profiles/merge", "/api/profiles/series", "/api/profiles/diff",
		"/querier.v1.QuerierService/SelectMergeStacktraces", "/querier.v1.QuerierService/SelectMergeProfile",
		"/querier.v1.QuerierService/SelectMergeSpanProfile", "/querier.v1.QuerierService/SelectSeries", "/querier.v1.QuerierService/Diff":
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

// queryQuota counts a query against its organization's and its user's queries at once and a minute, with the
// cluster's other live members' counts, or says which limit it's over. It returns what ends the query.
func (s *Server) queryQuota(r *http.Request) (func(), error) {
	// A query another instance passed on for a user counts here: roles.go's forward sends it before orgGate counts.
	if !countsAsQuery(r.URL.Path) || s.peerAuth(r) != "" && s.actingAs(r) == "" {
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
	o := s.others().sum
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
		case l.lim.Queries > 0 && q.running[l.key]+int(o[l.key][0]) >= l.lim.Queries:
			return nil, overLimit(l.whose, "queries at once", int64(l.lim.Queries))
		case l.lim.QueriesPerMin > 0 && len(q.started[l.key])+int(o[l.key][1]) >= l.lim.QueriesPerMin:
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

// alertRules counts the rules of an organization's scheduler sources: those in a rules setting, and the rows of its
// records' rules table, which rows counts for a source's feed (Server.schedRuleRows; nil counts none).
func alertRules(st *State, org int, rows func(feed string) int) (n int) {
	for name, in := range st.Instances {
		if in.Module == "scheduler" && orgID(in.Org) == org {
			if rules, err := parseRules(in.Settings["rules"], time.UTC); err == nil {
				n += len(rules)
			}
			if rows != nil {
				n += rows("server/" + name)
			}
		}
	}
	return n + sloAlertRules(st, org) // slo.go: SLOs' burn-rate alerts
}

// alertRulesQuota says whether org may have its scheduler sources' rules with in as source name, in place of
// what that source has now.
func alertRulesQuota(st *State, org int, name string, in *Instance, rows func(string) int) error {
	lim := orgByID(st, org).Limits.AlertRules
	if lim <= 0 || in.Module != "scheduler" {
		return nil
	}
	rules, _ := parseRules(in.Settings["rules"], time.UTC)
	n := alertRules(st, org, rows) + len(rules)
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
		u.AlertRules = alertRules(st, org, s.schedRuleRows)
		for _, x := range st.Users {
			if membershipOf(x, org) != nil {
				u.Users++
			}
		}
	})
	s.meterUsage(&u, "org "+strconv.Itoa(org))
	u.AssistantTokens = s.tokensToday("org " + strconv.Itoa(org)) // assistant.go: saved, and counted here since
	if ls := s.hub.logs.Load(); ls != nil {
		u.Streams, u.StoredBytes = s.orgKept(ls, org)
	}
	return u
}

// meterUsage fills in the rates and queries of key ("org 2", "user ann"), with the cluster's other live members'.
func (s *Server) meterUsage(u *Usage, key string) {
	now := time.Now()
	o := s.others().sum
	u.LinesPerSec, u.BytesPerSec = o["lines "+key][1], o["bytes "+key][1]
	u.SpansPerSec, u.ProfileBytesPerSec = o["spans "+key][1], o["profilebytes "+key][1]
	u.Queries, u.QueriesPerMin = int(o[key][0]), int(o[key][1])
	q := &s.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	if m := q.meters["lines "+key]; m != nil {
		u.LinesPerSec += m.perSec(now)
	}
	if m := q.meters["bytes "+key]; m != nil {
		u.BytesPerSec += m.perSec(now)
	}
	if m := q.meters["spans "+key]; m != nil {
		u.SpansPerSec += m.perSec(now)
	}
	if m := q.meters["profilebytes "+key]; m != nil {
		u.ProfileBytesPerSec += m.perSec(now)
	}
	u.Queries += q.running[key]
	for _, t := range q.started[key] {
		if t > now.Add(-time.Minute).UnixNano() {
			u.QueriesPerMin++
		}
	}
}

// orgKept is org's log streams and stored bytes. Alone, the log store's. In a cluster's local storage, every
// ingester's, added up and divided by the copies kept of each stream: right while each has all its copies. In
// shared storage, the index's.
func (s *Server) orgKept(ls *logStore, org int) (streams int, bytes int64) {
	c := ls.cluster
	if c != nil && c.shared() {
		if c.tables() == nil {
			c.pgRow(s.ctx, `SELECT (SELECT count(*) FROM _log_streams WHERE org = ?1), (SELECT coalesce(sum(c.bytes), 0)
				FROM _log_chunks c JOIN _log_streams s ON s.id = c.stream WHERE s.org = ?1)`, org).Scan(&streams, &bytes)
		}
		return streams, bytes
	}
	ls.mu.Lock()
	streams = ls.perOrg[org]
	ls.mu.Unlock()
	bytes, _, _ = ownBytes(ls, org)
	if c == nil {
		return streams, bytes
	}
	k, n := s.keptElsewhere()[org], s.logCopies(c)
	return int((int64(streams) + k[0]) / n), (bytes + k[1]) / n
}

// logCopies is how many copies a cluster keeps of each log line: its replicas, at most as many as there are ingesters.
func (s *Server) logCopies(c *logCluster) int64 {
	return int64(max(len(s.cluster.owners("", c.replicas())), 1))
}

// ownBytes is what org's chunks in this instance's log store hold, and how many there are.
func ownBytes(ls *logStore, org int) (bytes, n int64, err error) {
	err = ls.sql.QueryRow("SELECT coalesce(sum(c.bytes), 0), count(*) FROM chunks c JOIN streams s ON s.id = c.stream WHERE s.org = ?", org).Scan(&bytes, &n)
	return bytes, n, err
}

// keptElsewhere is what the cluster's other live ingesters keep of each organization, [streams, stored bytes], added
// up, as they said at most 5 seconds ago. One that doesn't answer in time is left out.
func (s *Server) keptElsewhere() map[int][2]int64 {
	q := &s.quota
	q.kmu.Lock()
	defer q.kmu.Unlock()
	if time.Since(q.keptAt) < 5*time.Second {
		return q.kept
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sum := map[int][2]int64{}
	for _, m := range s.cluster.alive("ingest") {
		if m.Name == s.cluster.name {
			continue
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
			defer cancel()
			resp, err := s.cluster.call(ctx, m, "GET", "/api/cluster/kept", nil)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			var kept map[int][2]int64
			if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&kept) != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for org, k := range kept {
				x := sum[org]
				sum[org] = [2]int64{x[0] + k[0], x[1] + k[1]}
			}
		})
	}
	wg.Wait()
	q.kept, q.keptAt = sum, time.Now()
	return sum
}

// getKept answers another instance (keptElsewhere) with what this one's log store keeps of each organization:
// [streams, stored bytes].
func (s *Server) getKept(w http.ResponseWriter, r *http.Request) {
	if s.peerAuth(r) == "" {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	out := map[int][2]int64{}
	if ls := s.hub.logs.Load(); ls != nil {
		ls.mu.Lock()
		for org, n := range ls.perOrg {
			out[org] = [2]int64{int64(n), 0}
		}
		ls.mu.Unlock()
		rows, err := ls.sql.Query("SELECT s.org, sum(c.bytes) FROM chunks c JOIN streams s ON s.id = c.stream GROUP BY s.org")
		if err != nil {
			httpError(w, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var org int
			var b int64
			if err := rows.Scan(&org, &b); err != nil {
				httpError(w, err)
				return
			}
			out[org] = [2]int64{out[org][0], b}
		}
	}
	writeJSON(w, out)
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
	u.AssistantTokens = s.tokensToday("user " + name)
	writeJSON(w, map[string]any{"limits": lim, "usage": u})
}

// putUserLimits sets a user's limits: lines, bytes, spans and profile bytes a second, queries at once and a minute,
// the longest query range, dashboards and assistant tokens a day; the rest are organizations' only.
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
			QueryRange: in.QueryRange, Dashboards: in.Dashboards, SpansPerSec: in.SpansPerSec, ProfileBytesPerSec: in.ProfileBytesPerSec,
			AssistantTokens: in.AssistantTokens}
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
// while they keep more than their stored bytes. The history loop runs it after the log store's own retention. In a
// cluster's local storage, each ingester applies them to what it keeps, holding its part of the stored bytes: what it
// has, scaled down as far as the cluster's total is over. In shared storage, the holder of the compact lease applies
// them to the chunks in the bucket, and the chunks an ingester keeps until they're there are left alone.
func (s *Server) retainOrgs(ls *logStore, now int64) {
	c := ls.cluster
	if c != nil && c.shared() {
		if !s.holds("compact") {
			return
		}
		if err := s.retainOrgsShared(c, now); err != nil {
			log.Printf("log store: organizations' limits in shared storage: %v", err)
		}
		return
	}
	for org, lim := range s.orgLimits() {
		if lim.Retention > 0 {
			if _, err := ls.sql.Exec("DELETE FROM chunks WHERE t1 < ? AND stream IN (SELECT id FROM streams WHERE org = ?)", (now-lim.Retention)*1e9, org); err != nil {
				log.Printf("log store: organization %d's retention: %v", org, err)
			}
		}
		if lim.StoredBytes <= 0 {
			continue
		}
		keep := lim.StoredBytes
		if c != nil {
			own, _, _ := ownBytes(ls, org)
			keep = own
			if _, total := s.orgKept(ls, org); total > lim.StoredBytes {
				keep = int64(float64(own) * float64(lim.StoredBytes) / float64(total))
			}
		}
		err := trimOldest(keep, func() (int64, int64, error) { return ownBytes(ls, org) }, func(n int64) error {
			_, err := ls.sql.Exec("DELETE FROM chunks WHERE id IN (SELECT c.id FROM chunks c JOIN streams s ON s.id = c.stream WHERE s.org = ? ORDER BY c.t1 LIMIT ?)", org, n)
			return err
		})
		if err != nil {
			log.Printf("log store: organization %d's stored bytes: %v", org, err)
		}
	}
}

// retainOrgsShared applies organizations' retention and stored bytes to the chunks in shared storage: their rows go,
// and their objects to _log_gone, for the compact holder's next round (compactShared) to delete.
func (s *Server) retainOrgsShared(c *logCluster, now int64) error {
	if err := c.tables(); err != nil {
		return err
	}
	ctx := s.ctx
	del := func(chunks string, args ...any) error {
		_, err := c.pgExec(ctx, `WITH d AS (DELETE FROM _log_chunks WHERE id IN (`+chunks+`) RETURNING key)
			INSERT INTO _log_gone (key) SELECT DISTINCT key FROM d ON CONFLICT DO NOTHING`, args...)
		return err
	}
	const ofOrg = "SELECT c.id FROM _log_chunks c JOIN _log_streams s ON s.id = c.stream WHERE s.org = ?1"
	for org, lim := range s.orgLimits() {
		if lim.Retention > 0 {
			if err := del(ofOrg+" AND c.t1 < ?2", org, (now-lim.Retention)*1e9); err != nil {
				return err
			}
		}
		if lim.StoredBytes <= 0 {
			continue
		}
		err := trimOldest(lim.StoredBytes, func() (b, n int64, err error) {
			err = c.pgRow(ctx, "SELECT coalesce(sum(c.bytes), 0), count(*) FROM _log_chunks c JOIN _log_streams s ON s.id = c.stream WHERE s.org = ?", org).Scan(&b, &n)
			return b, n, err
		}, func(n int64) error { return del(ofOrg+" ORDER BY c.t1 LIMIT ?2", org, n) })
		if err != nil {
			return err
		}
	}
	return nil
}

// trimOldest deletes the oldest chunks, the n oldest with del(n), while used says they hold more than keep bytes.
func trimOldest(keep int64, used func() (bytes, n int64, err error), del func(n int64) error) error {
	for range 100 {
		b, n, err := used()
		if err != nil || b <= keep || n == 0 {
			return err
		}
		if err := del(max(1, (b-keep)*n/b+1)); err != nil {
			return err
		}
	}
	return nil
}

// orgStreamsNow is org's streams in the whole cluster as last counted, at most about 5 seconds ago, without waiting:
// a stale count is refreshed in the background. Only organizations with a streams limit are counted.
func (s *Server) orgStreamsNow(org int) int {
	q := &s.quota
	q.smu.Lock()
	defer q.smu.Unlock()
	if time.Since(q.streamsAt) > 5*time.Second && !q.counting {
		q.counting = true
		go func() {
			n := map[int]int{}
			if ls := s.hub.logs.Load(); ls != nil {
				for id, lim := range s.orgLimits() {
					if lim.Streams > 0 {
						n[id], _ = s.orgKept(ls, id)
					}
				}
			}
			q.smu.Lock()
			q.streams, q.streamsAt, q.counting = n, time.Now(), false
			q.smu.Unlock()
		}()
	}
	return q.streams[org]
}

// orgStreams is the most streams org may have (0: no limit), for the log store.
func (s *Server) orgStreams(org int) int { return s.orgLimits()[org].Streams }
