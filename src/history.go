package unidash

// History: every message of a module with a table is saved as a row of it ("raw") for a while,
// then compressed in stages: each feed's int and real columns are averaged into one point per
// bucket of time (keeping the minimum and maximum too, so a spike isn't lost), and later
// averaged again into bigger buckets, until they're deleted. Text and bools have no average, so
// they (like log lines or "sunny") stay in the rows until the raw time is up, then go.
//
// Points are rows of the _points table (feed, field, seconds per point, bucket start, avg, min,
// max, count), so backups carry them along with the module tables.
//
// With organizations on (orgs.go), each can have settings of its own (Org.History); its feeds follow them, the
// others the server's.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const day = 24 * 3600

// HistorySettings say how long messages are kept, and how they're compressed meanwhile.
type HistorySettings struct {
	Raw    int64                  `json:"raw"`    // seconds messages are kept as they came
	Stages []HistoryStage         `json:"stages"` // then: from After seconds of age, one point per Every seconds
	Delete int64                  `json:"delete"` // seconds after which everything goes; 0 = never
	Logs   int64                  `json:"logs"`   // seconds log lines are kept (modules with logs); 0 = until the store is full
	Rules  map[string]HistoryRule `json:"rules"`  // by module ("system") or by feed ("desk/system"); the feed wins
	// Streams keeps the log lines of the streams a label rule picks for the rule's time instead of their feed's.
	Streams []StreamKeep `json:"streams,omitempty"`
	// Spans and profiles are kept in the log store too (spanstore.go), for these many seconds; 0 = until it's full.
	Traces      int64 `json:"traces"`
	RawProfiles int64 `json:"rawProfiles"` // profiles as they came, before they're merged per minute
	Profiles    int64 `json:"profiles"`

	noSignals bool // an organization's provisioned settings left those three out: they take the server's (putServer)
}

// signalTimesLeftOut says whether history settings as JSON (an organization's own, saved before spans and profiles,
// or a provisioning file's) leave out all three times for spans and profiles.
func signalTimesLeftOut(raw []byte) bool {
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil {
		return false
	}
	_, a := keys["traces"]
	_, b := keys["rawProfiles"]
	_, c := keys["profiles"]
	return !a && !b && !c
}

// withSignalTimes is h with the server's times for spans and profiles.
func (h HistorySettings) withSignalTimes(server *HistorySettings) *HistorySettings {
	h.Traces, h.RawProfiles, h.Profiles, h.noSignals = server.Traces, server.RawProfiles, server.Profiles, false
	return &h
}

type HistoryStage struct {
	After int64 `json:"after"`
	Every int64 `json:"every"`
}

// HistoryRule overrides the settings for a module or a feed. nil means as the settings say.
type HistoryRule struct {
	Raw    *int64 `json:"raw,omitempty"`
	Delete *int64 `json:"delete,omitempty"`
	Logs   *int64 `json:"logs,omitempty"`
	Off    bool   `json:"off,omitempty"` // not saved from now on

	Traces      *int64 `json:"traces,omitempty"`
	RawProfiles *int64 `json:"rawProfiles,omitempty"`
	Profiles    *int64 `json:"profiles,omitempty"`
}

// StreamKeep is a label rule: the log lines of the streams its selector matches (one noisy service of a machine's
// journal, say) are kept for Logs seconds, 0 = until the store is full. The first rule that matches a stream wins,
// over its feed's and module's times too.
type StreamKeep struct {
	Match string `json:"match"` // a stream selector, like {feed="desk/logs", unit="noisy.service"}
	Logs  int64  `json:"logs"`
}

// streamSelector parses a label rule's selector: matchers alone, no pipeline.
func streamSelector(q string) (*lqLogExpr, error) {
	if len(q) > 1000 {
		return nil, errors.New("selector too long")
	}
	e, err := parseLogQL(q)
	if err != nil {
		return nil, err
	}
	le, ok := e.(*lqLogExpr)
	if !ok || len(le.Pipeline) > 0 {
		return nil, errors.New(`use a stream selector alone, like {feed="desk/logs", unit="noisy.service"}`)
	}
	return le, nil
}

// streamKeep returns, for a stream's labels, the time the first label rule that matches it gives its log lines, and
// whether one does; nil without rules. Span and profile streams never match (selectorMatch), nor does the audit log,
// which keeps its own time (audit.go).
func (h *HistorySettings) streamKeep() func(labels map[string]string) (int64, bool) {
	type rule struct {
		match func(map[string]string) bool
		keep  int64
	}
	var rules []rule
	for _, r := range h.Streams {
		if le, err := streamSelector(r.Match); err == nil { // check() refused bad ones
			rules = append(rules, rule{selectorMatch(le.Matchers), r.Logs})
		}
	}
	if len(rules) == 0 {
		return nil
	}
	return func(labels map[string]string) (int64, bool) {
		if labels["feed"] == "server/"+auditModule {
			return 0, false
		}
		for _, r := range rules {
			if r.match(labels) {
				return r.keep, true
			}
		}
		return 0, false
	}
}

var defaultHistory = HistorySettings{Raw: 7 * day, Stages: []HistoryStage{{7 * day, 300}, {90 * day, 3600}}, Delete: 730 * day,
	Logs: 30 * day, Rules: map[string]HistoryRule{}, Traces: 7 * day, RawProfiles: day, Profiles: 30 * day}

// historyProfiles are the times for spans and profiles each Rules profile brings (Traces, RawProfiles, Profiles):
// picking the Small one keeps them shorter, as a Raspberry Pi has less disk.
var historyProfiles = map[string][3]int64{"small": {3 * day, 6 * 3600, 7 * day}, "server": {7 * day, day, 30 * day}, "cluster": {7 * day, day, 30 * day}}

// useProfile sets the times for spans and profiles to those of a Rules profile.
func (h *HistorySettings) useProfile(profile string) {
	if p, ok := historyProfiles[profile]; ok {
		h.Traces, h.RawProfiles, h.Profiles = p[0], p[1], p[2]
	}
}

// logsOf returns how many seconds a feed's log lines are kept (0 = until the store is full).
func (h *HistorySettings) logsOf(feed, module string) int64 { return h.keepOf(feed, module, "") }

// keepOf returns how many seconds a feed keeps its entries of a kind (spanstore.go): log lines (""), spans ("span"),
// profiles ("profile"), or profiles as they came ("rawprofile"). 0 = until the store is full.
func (h *HistorySettings) keepOf(feed, module, kind string) int64 {
	pick := func(logs, traces, raw, profiles *int64) *int64 {
		return map[string]*int64{"": logs, "span": traces, "rawprofile": raw, "profile": profiles}[kind]
	}
	keep := *pick(&h.Logs, &h.Traces, &h.RawProfiles, &h.Profiles)
	for _, key := range []string{module, feed} {
		if r, ok := h.Rules[key]; ok {
			if v := pick(r.Logs, r.Traces, r.RawProfiles, r.Profiles); v != nil {
				keep = *v
			}
		}
	}
	return keep
}

// of returns the rule for a feed: raw and delete in seconds, and whether it's saved at all.
func (h *HistorySettings) of(feed, module string) (raw, del int64, off bool) {
	raw, del = h.Raw, h.Delete
	for _, key := range []string{module, feed} { // the feed's rule overrides the module's
		if r, ok := h.Rules[key]; ok {
			if r.Raw != nil {
				raw = *r.Raw
			}
			if r.Delete != nil {
				del = *r.Delete
			}
			off = r.Off
		}
	}
	return raw, del, off
}

// stageFor returns how many seconds one point covers for data this old: the last stage it has
// reached, or the first one for data that had to leave raw storage early.
func (h *HistorySettings) stageFor(age int64) int64 {
	if len(h.Stages) == 0 {
		return 0 // no compression: data leaving raw storage is deleted
	}
	every := h.Stages[0].Every
	for _, st := range h.Stages {
		if age >= st.After {
			every = st.Every
		}
	}
	return every
}

func (h *HistorySettings) check() error {
	if h.Raw < 0 || h.Delete < 0 || h.Logs < 0 || h.Traces < 0 || h.RawProfiles < 0 || h.Profiles < 0 {
		return errors.New("times can't be negative")
	}
	if len(h.Stages) > 10 || len(h.Rules) > 1000 {
		return errors.New("too many stages or exceptions")
	}
	for i, st := range h.Stages {
		if st.Every < 1 || st.After < 0 || i > 0 && (st.After <= h.Stages[i-1].After || st.Every <= h.Stages[i-1].Every) {
			return errors.New("each stage must start later and use bigger points than the one before")
		}
	}
	for key, r := range h.Rules {
		if !nameRe.MatchString(key) && !validFeed(key) || strings.HasPrefix(key, "*/") {
			return fmt.Errorf("exception %q: use a module like system or a feed like desk/system", key)
		}
		if slices.ContainsFunc([]*int64{r.Raw, r.Delete, r.Logs, r.Traces, r.RawProfiles, r.Profiles}, func(v *int64) bool { return v != nil && *v < 0 }) {
			return fmt.Errorf("exception %q: times can't be negative", key)
		}
	}
	if len(h.Streams) > 100 {
		return errors.New("too many label rules (at most 100)")
	}
	for _, r := range h.Streams {
		if r.Logs < 0 {
			return fmt.Errorf("label rule %s: times can't be negative", r.Match)
		}
		if _, err := streamSelector(r.Match); err != nil {
			return fmt.Errorf("label rule %s: %v", r.Match, err)
		}
	}
	if h.Rules == nil {
		h.Rules = map[string]HistoryRule{}
	}
	return nil
}

// ownHistory is an organization's own history settings while organizations are on, nil when it follows the
// server's. The caller holds the store's lock; what it returns is never changed, so it may keep it.
func ownHistory(st *State, org int) *HistorySettings {
	if o := st.Orgs[strconv.Itoa(orgID(org))]; st.OrgsOn && o != nil {
		return o.History
	}
	return nil
}

// ruleFor says whether an organization may have a history exception: one for a module, or for one of its feeds.
func ruleFor(st *State, key string, org int) bool {
	return !strings.Contains(key, "/") || sameOrg(org, feedOrgIn(st, key))
}

// noHistory lists what the history settings say not to save, for publish: "<organization> <feed or module>", each
// organization as the settings it follows say.
func (s *Server) noHistory() *map[string]bool {
	m := map[string]bool{}
	s.st.view(func(st *State) {
		for _, org := range orgIDs(st) {
			set := ownHistory(st, org)
			if set == nil {
				set = &st.History
			}
			for k, r := range set.Rules {
				if r.Off {
					m[strconv.Itoa(org)+" "+k] = true
				}
			}
		}
	})
	return &m
}

// stat is one field of a point: average, minimum, maximum and how many readings.
type stat [4]float64

func (a *stat) add(b stat) {
	if a[3] == 0 {
		*a = b
		return
	}
	n := a[3] + b[3]
	a[0] = (a[0]*a[3] + b[0]*b[3]) / n
	a[1], a[2], a[3] = math.Min(a[1], b[1]), math.Max(a[2], b[2]), n
}

type point struct {
	F string          `json:"f,omitempty"`
	T int64           `json:"t"`
	V map[string]stat `json:"v"`
}

func (p *point) add(v map[string]stat) {
	if p.V == nil {
		p.V = map[string]stat{}
	}
	for k, s := range v {
		x := p.V[k]
		x.add(s)
		p.V[k] = x
	}
}

func single(nums map[string]float64) map[string]stat {
	v := make(map[string]stat, len(nums))
	for k, x := range nums {
		v[k] = stat{x, x, x, 1}
	}
	return v
}

// bucketKey identifies a point being built: which stage, which feed, which key's values, which bucket.
type bucketKey struct {
	every int64
	feed  string
	key   string
	t     int64
}

// A keyed point's field carries its key's values after its name, as JSON: duration{"check":"site"}. So the stages,
// backups and a move to shared storage keep them apart with nothing more, and field names never have a {.

// keyCols are the columns of td that are among the module's history keys: its text and bool columns named there.
func (td *tableDef) keyCols(keys []string) (out []int) {
	for i, c := range td.cols {
		if !td.numeric(i) && historyKey(keys, td.extra, c) {
			out = append(out, i)
		}
	}
	return out
}

// pointKey is how a row's key values (cols are their columns) ride along its fields' names in _points; "" for none.
func (td *tableDef) pointKey(cols []int, vals []sql.NullString) string {
	key := map[string]string{}
	for j, i := range cols {
		if vals[j].Valid {
			key[td.field(td.cols[i])] = vals[j].String
		}
	}
	if len(key) == 0 {
		return ""
	}
	b, _ := json.Marshal(key) // sorted keys: the same values always make the same field
	return string(b)
}

// pointField splits a field of _points into its name and its key's values (nil for none).
func pointField(f string) (string, map[string]string) {
	name, rest, ok := strings.Cut(f, "{")
	if !ok {
		return f, nil
	}
	var key map[string]string
	json.Unmarshal([]byte("{"+rest), &key)
	return name, key
}

var likeEscape = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ---- compaction

// historySettings returns the server's settings, which organizations without their own follow.
func (s *Server) historySettings() (h HistorySettings) {
	s.st.view(func(st *State) { h = st.History })
	return h
}

// historyByFeed returns the settings each feed follows: its organization's own, else the server's, each read once.
// For one goroutine.
func (s *Server) historyByFeed() func(feed string) *HistorySettings {
	server := s.historySettings()
	byFeed := map[string]*HistorySettings{}
	return func(feed string) *HistorySettings {
		h, ok := byFeed[feed]
		if !ok {
			s.st.view(func(st *State) { h = ownHistory(st, feedOrgIn(st, feed)) })
			if h == nil {
				h = &server
			}
			byFeed[feed] = h
		}
		return h
	}
}

// logsKeepIn is logsKeep (audit.go) for each organization: how many seconds its feed keeps its log lines, spans
// or profiles (kind, as keepOf), as the settings it follows say.
func (s *Server) logsKeepIn() func(org int, feed, module, kind string) int64 {
	server, own := s.historyByOrg()
	keep := map[int]func(feed, module string) int64{0: s.logsKeep(server)}
	sets := map[int]*HistorySettings{0: &server}
	for id, h := range own {
		keep[id], sets[id] = s.logsKeep(*h), h
	}
	return func(org int, feed, module, kind string) int64 {
		id := orgID(org)
		if keep[id] == nil {
			id = 0 // it follows the server's
		}
		if kind != "" {
			return sets[id].keepOf(feed, module, kind)
		}
		return keep[id](feed, module)
	}
}

// historyByOrg returns the server's history settings and each organization's own, read once.
func (s *Server) historyByOrg() (server HistorySettings, own map[int]*HistorySettings) {
	own = map[int]*HistorySettings{}
	s.st.view(func(st *State) {
		server = st.History
		for _, id := range orgIDs(st) {
			if h := ownHistory(st, id); h != nil {
				own[id] = h
			}
		}
	})
	return server, own
}

// logsKeepStreams is streamKeep for each organization: the time a label rule of the settings a stream's organization
// follows gives its log lines, and whether one does. nil when no settings have label rules.
func (s *Server) logsKeepStreams() func(org int, labels map[string]string) (int64, bool) {
	server, own := s.historyByOrg()
	pick := map[int]func(map[string]string) (int64, bool){0: server.streamKeep()}
	some := pick[0] != nil
	for id, h := range own {
		pick[id] = h.streamKeep() // nil for one without rules: it doesn't follow the server's
		some = some || pick[id] != nil
	}
	if !some {
		return nil
	}
	return func(org int, labels map[string]string) (int64, bool) {
		f, ok := pick[orgID(org)]
		if !ok {
			f = pick[0]
		}
		if f == nil {
			return 0, false
		}
		return f(labels)
	}
}

// pickedStreams are the log streams a label rule picks (byLabels, as logsKeepStreams): by organization and feed,
// their ids, which their feed's time doesn't apply to; and by the rule's time, their ids.
type pickedStreams struct {
	byFeed map[orgFeed][]int64
	byKeep map[int64][]int64
}

func pickStreams(streams map[int64]streamInfo, byLabels func(org int, labels map[string]string) (int64, bool)) pickedStreams {
	p := pickedStreams{map[orgFeed][]int64{}, map[int64][]int64{}}
	if byLabels == nil {
		return p
	}
	for id, st := range streams {
		if st.labels["__kind"] != "" {
			continue
		}
		if k, ok := byLabels(st.org, st.labels); ok {
			of := orgFeed{orgID(st.org), st.feed}
			p.byFeed[of] = append(p.byFeed[of], id)
			p.byKeep[k] = append(p.byKeep[k], id)
		}
	}
	return p
}

// streamInfo is what label rules look at: a stream's organization, feed and labels.
type streamInfo struct {
	org    int
	feed   string
	labels map[string]string
}

// idList is ids as a JSON array, for json_each (SQLite) and jsonb_array_elements_text (PostgreSQL).
func idList(ids []int64) string {
	b, _ := json.Marshal(ids)
	return string(b)
}

// retainLogs deletes the lines, spans and profiles in ls past the time their organization's feed keeps them (keep,
// 0 = forever), or a label rule keeps a stream's lines (byLabels, may be nil), and returns, by feed, the shortest time
// any organization keeps its log lines, for the results cache.
func retainLogs(ls *logStore, now int64, keep func(org int, feed, module, kind string) int64, byLabels func(org int, labels map[string]string) (int64, bool)) (map[string]int64, error) {
	shortest := map[string]int64{}
	note := func(feed string, k int64) {
		if s, ok := shortest[feed]; k > 0 && (!ok || k < s) {
			shortest[feed] = k
		}
	}
	streams := map[int64]streamInfo{}
	if byLabels != nil {
		for _, st := range ls.localStreams(func(map[string]string) bool { return true }) {
			streams[st.id] = streamInfo{st.org, st.feed, st.labels}
		}
	}
	picked := pickStreams(streams, byLabels)
	var errs []error
	for of, module := range ls.orgFeeds() {
		for _, kind := range streamKinds {
			k := keep(of.org, of.feed, module, kind)
			if k <= 0 {
				continue
			}
			if kind == "" {
				note(of.feed, k)
			}
			cond, like := kindWhere(kind) // spanstore.go
			args := []any{(now - k) * 1e9, orgID(of.org), of.feed, like}
			if ids := picked.byFeed[orgFeed{orgID(of.org), of.feed}]; kind == "" && len(ids) > 0 {
				cond += " AND id NOT IN (SELECT value FROM json_each(?))"
				args = append(args, idList(ids))
			}
			_, err := ls.sql.Exec("DELETE FROM chunks WHERE t1 < ? AND stream IN (SELECT id FROM streams WHERE org = ? AND feed = ? AND "+cond+")", args...)
			errs = append(errs, err)
		}
	}
	for k, ids := range picked.byKeep {
		if k <= 0 {
			continue
		}
		for _, id := range ids {
			note(streams[id].feed, k)
		}
		_, err := ls.sql.Exec("DELETE FROM chunks WHERE t1 < ? AND stream IN (SELECT value FROM json_each(?))", (now-k)*1e9, idList(ids))
		errs = append(errs, err)
	}
	return shortest, errors.Join(errs...)
}

// historyLoop compacts the database every 10 minutes, and right away when it's over its size limit.
func (s *Server) historyLoop() {
	tick := time.NewTicker(10 * time.Minute)
	defer tick.Stop()
	for {
		var over chan struct{}
		if db := s.hub.db.Load(); db != nil {
			over = db.compact
		}
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		case <-over:
		}
		backupMu.Lock() // not while a backup copies or a restore swaps the database
		if err := s.compactHistory(time.Now().Unix()); err != nil {
			log.Printf("history: %v", err)
		}
		s.pruneAnnotations(time.Now().Unix())
		s.pruneAssistant(time.Now().Unix()) // assistant.go
		if ls := s.hub.logs.Load(); ls != nil {
			now := time.Now().Unix()
			shortest, err := retainLogs(ls, now, s.logsKeepIn(), s.logsKeepStreams())
			err = errors.Join(err, ls.retain(now, func(string, string) int64 { return 0 })) // the size limit, and streams left empty
			if err != nil {
				log.Printf("log store: %v", err)
			}
			s.retainOrgs(ls, now) // quota.go: organizations' retention and stored bytes
			// profiles.go: profiles past Raw profiles merged per stream and minute
			s.compactProfiles(ls, now)
			// chunkcodec.go: LZ4 chunks a day old become deflate
			s.recompactChunks(ls, time.Now())
			if err := ls.refreshTimes(); err != nil { // streams' first and last after the deletes and rewrites above
				log.Printf("log store: %v", err)
			}
			ls.cacheRetained(now, func(feed, _ string) int64 { return shortest[feed] })
		}
		backupMu.Unlock()
	}
}

// compactHistory does what is due at time now (unix seconds): rows whose raw time is up become
// points (their numbers) or go; when the database is over its size limit, the oldest rows do so
// early; points move on to bigger buckets as they age, and go when their time is up. The caller
// holds backupMu.
func (s *Server) compactHistory(now int64) error {
	db := s.hub.db.Load()
	if db == nil {
		return nil
	}
	// In shared storage, one instance compacts everyone's history; one that loses the lease stops, so two never
	// count the same rows.
	// shortcut: the lease is checked between feeds, so one feed's compaction can outlast it; fine while one takes seconds.
	lost := func() bool { return db.hist.pg && !s.holds("rules") }
	if lost() {
		return db.trimLocal()
	}
	setOf := s.historyByFeed()
	rows, err := db.hist.Query("SELECT feed, module FROM _feeds")
	if err != nil {
		return err
	}
	var feeds [][2]string
	for rows.Next() {
		var f [2]string
		rows.Scan(&f[0], &f[1])
		feeds = append(feeds, f)
	}
	rows.Close()
	var errs []error
	for _, f := range feeds {
		if lost() {
			return errors.Join(append(errs, db.trimLocal())...)
		}
		set := setOf(f[0])
		raw, del, _ := set.of(f[0], f[1])
		if del > 0 {
			_, err := db.hist.Exec("DELETE FROM _points WHERE feed = ? AND t < ?", f[0], now-del)
			errs = append(errs, err)
		}
		for _, td := range db.tablesOf(f[1]) {
			if del > 0 {
				_, err := db.hist.Exec("DELETE FROM "+td.table+" WHERE feed = ? AND t < ?", f[0], (now-del)*1e9)
				errs = append(errs, err)
			}
			errs = append(errs, db.compress(td, setOf, now, "feed = ? AND t < ?", f[0], (now-raw)*1e9))
		}
		for i := 1; i < len(set.Stages); i++ { // points old enough for a bigger stage move on to it
			st := set.Stages[i]
			_, err := db.hist.Exec(`INSERT INTO _points (feed, field, every, t, avg, min, max, n)
				SELECT feed, field, ?1, t - t % ?1, sum(avg * n) / sum(n), min(min), max(max), sum(n) FROM _points
				WHERE feed = ?3 AND every < ?1 AND t < ?2 GROUP BY feed, field, t - t % ?1`+addPoint, st.Every, now-st.After, f[0])
			if err == nil {
				_, err = db.hist.Exec("DELETE FROM _points WHERE feed = ? AND every < ? AND t < ?", f[0], st.Every, now-st.After)
			}
			errs = append(errs, err)
		}
	}
	if limit := db.rules.Load().MaxLogDB; limit > 0 && !db.hist.pg { // the limit is logdb.sqlite's
		// Over the limit: compress the oldest rows of all tables until 90% of it is used.
		// shortcut: SQLite joins at most 500 tables in one query, so past 500 module tables this fails.
		tabs := db.allTables()
		var union, counts []string
		for _, td := range tabs {
			union = append(union, "SELECT t FROM "+td.table)
			counts = append(counts, "(SELECT count(*) FROM "+td.table+")")
		}
		for i := 0; i < 100 && len(tabs) > 0; i++ {
			used, total := db.used(), int64(0)
			db.sql.QueryRow("SELECT " + strings.Join(counts, " + ")).Scan(&total)
			if used <= limit*9/10 || total == 0 {
				break
			}
			// As many of the oldest rows as take the space over, if rows take most of it.
			n := min(total, max(100, (used-limit*9/10)*total/used+1))
			var cut int64
			if err := db.sql.QueryRow(strings.Join(union, " UNION ALL ")+" ORDER BY t LIMIT 1 OFFSET ?", n-1).Scan(&cut); err != nil {
				errs = append(errs, err)
				break
			}
			for _, td := range tabs {
				errs = append(errs, db.compress(td, setOf, now, "t <= ?", cut))
			}
		}
	}
	return errors.Join(append(errs, db.trimLocal())...)
}

// addPoint ends an insert into _points: a point already there is merged with the new one.
const addPoint = ` ON CONFLICT (feed, field, every, t) DO UPDATE SET
	avg = (_points.avg * _points.n + excluded.avg * excluded.n) / (_points.n + excluded.n),
	min = CASE WHEN excluded.min < _points.min THEN excluded.min ELSE _points.min END,
	max = CASE WHEN excluded.max > _points.max THEN excluded.max ELSE _points.max END, n = _points.n + excluded.n`

// trimLocal keeps the newest 100,000 entries of the module log and the availability log, which
// each instance keeps in its logdb.sqlite, and gives the file's space back to the disk after big
// deletions.
func (db *logDB) trimLocal() error {
	var errs []error
	for _, table := range []string{"_events", "_availability"} {
		_, err := db.sql.Exec("DELETE FROM " + table + " WHERE rowid <= (SELECT max(rowid) FROM " + table + ") - 100000")
		errs = append(errs, err)
	}
	var pages, free int64
	db.sql.QueryRow("PRAGMA page_count").Scan(&pages)
	db.sql.QueryRow("PRAGMA freelist_count").Scan(&free)
	if free > pages/4 {
		_, err := db.sql.Exec("PRAGMA incremental_vacuum")
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// compress turns the rows of td matching where (with args) into points of their int and real
// columns, in the stages their feed's settings (setOf) say, then deletes them, 5000 at a time so new messages
// never wait long.
func (db *logDB) compress(td *tableDef, setOf func(feed string) *HistorySettings, now int64, where string, args ...any) error {
	var nums, keys []int // which columns get averaged, and which keep points apart (Manifest.History)
	cols := "rowid, t, feed"
	for i, c := range td.cols {
		if td.numeric(i) {
			nums = append(nums, i)
			cols += ", " + quote(c)
		}
	}
	for _, i := range td.keyCols(db.keysOf(td.module)) {
		keys = append(keys, i)
		cols += ", " + quote(td.cols[i])
	}
	for {
		rows, err := db.hist.Query("SELECT "+cols+" FROM "+td.table+" WHERE "+where+" LIMIT 5000", args...)
		if err != nil {
			return err
		}
		points := map[bucketKey]*point{}
		var ids []any
		for rows.Next() {
			var id, t int64
			var feed string
			vals := make([]sql.NullFloat64, len(nums))
			kv := make([]sql.NullString, len(keys))
			ptrs := []any{&id, &t, &feed}
			for i := range vals {
				ptrs = append(ptrs, &vals[i])
			}
			for i := range kv {
				ptrs = append(ptrs, &kv[i])
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
			t /= 1e9
			every := setOf(feed).stageFor(now - t)
			if every == 0 {
				continue
			}
			v := map[string]float64{}
			for i, x := range vals {
				if x.Valid {
					v[td.field(td.cols[nums[i]])] = x.Float64
				}
			}
			if len(v) == 0 {
				continue
			}
			k := bucketKey{every: every, feed: feed, key: td.pointKey(keys, kv), t: t - t%every}
			p := points[k]
			if p == nil {
				p = &point{F: feed, T: k.t}
				points[k] = p
			}
			p.add(single(v))
		}
		rows.Close()
		if len(ids) == 0 {
			return nil
		}
		if err := db.savePoints(td, points, ids); err != nil {
			return err
		}
		if len(ids) < 5000 {
			return nil
		}
	}
}

// savePoints adds points (merged into any already there) and deletes the rows of td they came
// from, in one transaction.
func (db *logDB) savePoints(td *tableDef, points map[bucketKey]*point, ids []any) error {
	tx, err := db.hist.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	up, err := tx.Prepare(db.hist.q(`INSERT INTO _points (feed, field, every, t, avg, min, max, n) VALUES (?, ?, ?, ?, ?, ?, ?, ?)` + addPoint))
	if err != nil {
		return err
	}
	for k, p := range points {
		for field, v := range p.V {
			if _, err := up.Exec(k.feed, field+k.key, k.every, k.t, v[0], v[1], v[2], int64(v[3])); err != nil {
				return err
			}
		}
	}
	for len(ids) > 0 {
		n := min(len(ids), 500)
		if _, err := tx.Exec(db.hist.q("DELETE FROM "+td.table+" WHERE rowid IN (?"+strings.Repeat(",?", n-1)+")"), ids[:n]...); err != nil {
			return err
		}
		ids = ids[n:]
	}
	return tx.Commit()
}

// ---- reading

// getHistory returns a feed's history between from and to (unix seconds; default the last day)
// in about ?points= buckets: {"fields":[...], "points":[{"t":..,"v":{"cpu":[avg,min,max,count]}}]}.
// ?fields= picks fields (comma separated); without it, every number the feed has.
func (s *Server) getHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	feed := q.Get("feed")
	if !validFeed(feed) || strings.HasPrefix(feed, "*/") {
		http.Error(w, "give feed=<source>/<name>", http.StatusBadRequest)
		return
	}
	if !s.allowed(r, feed, "") {
		http.Error(w, "not allowed", http.StatusForbidden)
		return
	}
	now := time.Now().Unix()
	num := func(k string, def int64) int64 {
		if v, err := strconv.ParseInt(q.Get(k), 10, 64); err == nil {
			return v
		}
		return def
	}
	to := num("to", now)
	from := num("from", to-day)
	n := min(max(num("points", 300), 1), 5000)
	if from >= to {
		http.Error(w, "from must be before to", http.StatusBadRequest)
		return
	}
	var want, keys []string
	if f := q.Get("fields"); f != "" {
		want = strings.Split(f, ",")
	}
	if k := q.Get("keys"); k != "" {
		if keys = strings.Split(k, ","); len(keys) > 4 || len(want) > 100 {
			http.Error(w, "up to 4 keys and 100 fields", http.StatusBadRequest)
			return
		}
	}
	fields, buckets, values, err := s.historyOver(r.Context(), peerHistoryAsk{feed, from, to, max((to-from+n-1)/n, 1), want, keys}, n)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := historyAnswer{fields, []*point{}, values}
	for _, t := range slices.Sorted(maps.Keys(buckets)) {
		out.Points = append(out.Points, buckets[t])
	}
	writeJSON(w, out)
}

// historyOver is feedHistory (cluster_history.go) in about n points. When the rows start well inside the range (a
// source added a few minutes ago, on a chart of the last 6 hours) it asks again over just the part with rows, so their
// points spread across the chart instead of filling one or two of its last buckets.
func (s *Server) historyOver(ctx context.Context, ask peerHistoryAsk, n int64) ([]string, map[int64]*point, map[string][]string, error) {
	fields, buckets, values, err := s.feedHistory(ctx, ask)
	if err != nil || len(buckets) == 0 {
		return fields, buckets, values, err
	}
	first := slices.Min(slices.Collect(maps.Keys(buckets))) // the start of the first bucket with rows
	if first-ask.From < (ask.To-ask.From)/10 {
		return fields, buckets, values, err
	}
	ask.From, ask.Width = first, max((ask.To-first+n-1)/n, 1)
	if f, b, v, err := s.feedHistory(ctx, ask); err == nil && len(b) > 0 {
		return f, b, v, nil
	}
	return fields, buckets, values, err
}

// feedHistory reads a feed's numbers (fields) and its history of the fields asked for (all of them
// when none are) in buckets width seconds wide, from this instance's database; with keys, split by
// their values (keyed) instead.
func (db *logDB) feedHistory(in peerHistoryAsk) ([]string, map[int64]*point, map[string][]string, error) {
	db.flush()
	if len(in.Keys) > 0 {
		buckets, values, err := db.keyed(in.Feed, in.From, in.To, in.Width, in.Fields, in.Keys)
		return []string{}, buckets, values, err
	}
	fields, err := db.fields(in.Feed)
	if err != nil {
		return nil, nil, nil, err
	}
	want := in.Fields
	if len(want) == 0 {
		want = fields
	}
	buckets, err := db.history(in.Feed, in.From, in.To, in.Width, want)
	return fields, buckets, nil, err
}

// maxKeyValues is how many values of each key a keyed history gives.
const maxKeyValues = 256

// keyed reads a feed's history split by the values of history keys (keys: their fields, like filesystems/mount):
// each field asked for of the tables with one of those keys, a value's points named like name{"filesystems/mount":"/"}
// as _points names them, and every value each key had, up to maxKeyValues. Without fields, only the values.
func (db *logDB) keyed(feed string, from, to, width int64, fields, keys []string) (map[int64]*point, map[string][]string, error) {
	module := db.module(feed)
	declared := db.keysOf(module)
	buckets, values := map[int64]*point{}, map[string][]string{}
	// known adds a key's values, and says whether all of them are among those given (maxKeyValues per key)
	known := func(kv map[string]string) bool {
		ok := true
		for k, v := range kv {
			switch {
			case !slices.Contains(keys, k) || slices.Contains(values[k], v):
			case len(values[k]) < maxKeyValues:
				values[k] = append(values[k], v)
			default:
				ok = false
			}
		}
		return ok
	}
	add := func(b int64, field string, v stat) {
		if v[3] == 0 {
			return
		}
		p := buckets[from+b*width]
		if p == nil {
			p = &point{T: from + b*width}
			buckets[p.T] = p
		}
		p.add(map[string]stat{field: v})
	}
	for _, td := range db.tablesOf(module) {
		kc := td.keyCols(declared)
		if !slices.ContainsFunc(kc, func(i int) bool { return slices.Contains(keys, td.field(td.cols[i])) }) {
			continue
		}
		var names []string // only columns of the table go in SQL
		sel, group := "", "1"
		for j, i := range kc {
			sel += ", " + quote(td.cols[i])
			group += fmt.Sprintf(", %d", j+2)
		}
		for i, c := range td.cols {
			if td.numeric(i) && slices.Contains(fields, td.field(c)) && len(names) < 50 {
				names = append(names, td.field(c))
				sel += fmt.Sprintf(", avg(%s), min(%s), max(%s), count(%s)", quote(c), quote(c), quote(c), quote(c))
			}
		}
		w := width
		if len(names) == 0 { // only the values: one bucket
			w = to - from + 1
		}
		rows, err := db.hist.Query("SELECT (t / 1000000000 - ?1) / ?2 AS b"+sel+" FROM "+td.table+
			" WHERE feed = ?3 AND t >= ?4 AND t < ?5 GROUP BY "+group, from, w, feed, from*1e9, to*1e9)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var b int64
			kv := make([]sql.NullString, len(kc))
			vals := make([]sql.NullFloat64, 4*len(names))
			ptrs := []any{&b}
			for i := range kv {
				ptrs = append(ptrs, &kv[i])
			}
			for i := range vals {
				ptrs = append(ptrs, &vals[i])
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return nil, nil, err
			}
			key := td.pointKey(kc, kv)
			var m map[string]string
			if key == "" || json.Unmarshal([]byte(key), &m) != nil || !known(m) {
				continue
			}
			for i, f := range names {
				c := vals[4*i : 4*i+4]
				add(b, f+key, stat{c[0].Float64, c[1].Float64, c[2].Float64, c[3].Float64})
			}
		}
		rows.Close()
	}
	args, or := []any{from, width, feed, from, to}, []string{}
	for _, f := range fields {
		or = append(or, `field LIKE ? ESCAPE '\'`)
		args = append(args, likeEscape.Replace(f)+"{%")
	}
	if len(or) == 0 {
		or = append(or, "field LIKE '%{%'")
	}
	rows, err := db.hist.Query(`SELECT field, (t - ?1) / ?2 AS b, sum(avg * n) / sum(n), min(min), max(max), sum(n)
		FROM _points WHERE feed = ?3 AND t >= ?4 AND t < ?5 AND (`+strings.Join(or, " OR ")+`) GROUP BY field, b`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var field string
		var b int64
		var v stat
		if err := rows.Scan(&field, &b, &v[0], &v[1], &v[2], &v[3]); err != nil {
			return nil, nil, err
		}
		name, kv := pointField(field)
		if kv != nil && slices.ContainsFunc(keys, func(k string) bool { _, ok := kv[k]; return ok }) && known(kv) && slices.Contains(fields, name) {
			add(b, field, v)
		}
	}
	for _, list := range values {
		slices.Sort(list)
	}
	return buckets, values, rows.Err()
}

// module returns the module whose tables a feed is saved in, or "" if it has nothing saved.
func (db *logDB) module(feed string) string {
	var m string
	db.hist.QueryRow("SELECT module FROM _feeds WHERE feed = ?", feed).Scan(&m)
	return m
}

// fields lists the numbers a feed has: the int and real columns filled in any of its newest rows of
// each of its module's tables (rows of several shapes, like the probe's checks, fill different
// ones), and those in its points.
func (db *logDB) fields(feed string) ([]string, error) {
	set := map[string]bool{}
	for _, td := range db.tablesOf(db.module(feed)) {
		var idx []int
		var cols []string
		for i, c := range td.cols {
			if td.numeric(i) {
				idx = append(idx, i)
				cols = append(cols, quote(c))
			}
		}
		if len(cols) == 0 {
			continue
		}
		counts := make([]string, len(cols))
		for i, c := range cols {
			counts[i] = "count(" + c + ")"
		}
		vals := make([]int64, len(cols))
		ptrs := make([]any, len(vals))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		err := db.hist.QueryRow("SELECT "+strings.Join(counts, ", ")+" FROM (SELECT "+strings.Join(cols, ", ")+" FROM "+td.table+
			" WHERE feed = ? ORDER BY t DESC LIMIT 500) AS recent", feed).Scan(ptrs...)
		if err != nil {
			return nil, err
		}
		for i, n := range vals {
			if n > 0 {
				set[td.field(td.cols[idx[i]])] = true
			}
		}
	}
	rows, err := db.hist.Query("SELECT DISTINCT field FROM _points WHERE feed = ?", feed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f string
		rows.Scan(&f)
		name, _ := pointField(f)
		set[name] = true
	}
	return slices.Sorted(maps.Keys(set)), rows.Err()
}

// history sums the feed's rows and points in [from, to) into buckets width seconds wide, for the
// given fields. The database does the averaging, so this stays quick over weeks of data.
func (db *logDB) history(feed string, from, to, width int64, fields []string) (map[int64]*point, error) {
	buckets := map[int64]*point{}
	add := func(b int64, field string, v stat) {
		if v[3] == 0 {
			return
		}
		p := buckets[from+b*width]
		if p == nil {
			p = &point{T: from + b*width}
			buckets[p.T] = p
		}
		p.add(map[string]stat{field: v})
	}
	for _, td := range db.tablesOf(db.module(feed)) {
		var names, cols []string // only columns of the table: fields asked for are never put in SQL
		for i, c := range td.cols {
			if td.numeric(i) && slices.Contains(fields, td.field(c)) {
				names = append(names, td.field(c))
				cols = append(cols, quote(c))
			}
		}
		for start := 0; start < len(cols); start += 50 { // a bounded number of columns per query
			end := min(start+50, len(cols))
			var sel strings.Builder
			for _, c := range cols[start:end] {
				fmt.Fprintf(&sel, ", avg(%s), min(%s), max(%s), count(%s)", c, c, c, c)
			}
			rows, err := db.hist.Query("SELECT (t / 1000000000 - ?1) / ?2 AS b"+sel.String()+" FROM "+td.table+
				" WHERE feed = ?3 AND t >= ?4 AND t < ?5 GROUP BY 1", from, width, feed, from*1e9, to*1e9) // 1, not b: a column may be called b
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				vals := make([]sql.NullFloat64, 1+4*(end-start))
				ptrs := make([]any, len(vals))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if err := rows.Scan(ptrs...); err != nil {
					rows.Close()
					return nil, err
				}
				b := int64(vals[0].Float64)
				for i, f := range names[start:end] {
					c := vals[1+4*i : 5+4*i]
					add(b, f, stat{c[0].Float64, c[1].Float64, c[2].Float64, c[3].Float64})
				}
			}
			rows.Close()
		}
	}
	args := []any{from, width, feed, from, to}
	in := ""
	if len(fields) > 0 { // each field, and its keyed points: those of every key's values, averaged together here
		var or []string
		for _, f := range fields {
			or = append(or, "field = ?", `field LIKE ? ESCAPE '\'`)
			args = append(args, f, likeEscape.Replace(f)+"{%")
		}
		in = " AND (" + strings.Join(or, " OR ") + ")"
	}
	rows, err := db.hist.Query(`SELECT field, (t - ?1) / ?2 AS b, sum(avg * n) / sum(n), min(min), max(max), sum(n)
		FROM _points WHERE feed = ?3 AND t >= ?4 AND t < ?5`+in+` GROUP BY field, b`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var field string
		var b int64
		var v stat
		if err := rows.Scan(&field, &b, &v[0], &v[1], &v[2], &v[3]); err != nil {
			return nil, err
		}
		if name, _ := pointField(field); len(fields) == 0 || slices.Contains(fields, name) { // LIKE ignores case in SQLite
			add(b, name, v)
		}
	}
	return buckets, rows.Err()
}

// ---- settings

// getHistorySettings and putHistorySettings are the server's settings, for its admins.
func (s *Server) getHistorySettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.historySettings())
}

func (s *Server) putHistorySettings(w http.ResponseWriter, r *http.Request) {
	var in HistorySettings
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.check(); err != nil {
		httpError(w, err)
		return
	}
	if err := s.st.update(func(st *State) error { st.History = in; return nil }); err != nil {
		httpError(w, err)
		return
	}
	s.hub.noHistory.Store(s.noHistory())
	w.WriteHeader(http.StatusNoContent)
}

// getOrgHistory is the settings the organization r acts in follows: {"own": true, "settings": …} once it has its
// own, else the server's, without exceptions for other organizations' feeds.
func (s *Server) getOrgHistory(w http.ResponseWriter, r *http.Request) {
	org := max(s.orgOf(r), 1)
	var out struct {
		Own      bool             `json:"own"`
		Settings *HistorySettings `json:"settings"`
		Prov                      // the organization's, from a provisioning file (provision_server.go)
	}
	s.st.view(func(st *State) {
		out.Prov = orgByID(st, org).Prov
		out.Settings = ownHistory(st, org)
		if out.Own = out.Settings != nil; !out.Own {
			h := st.History
			h.Rules = maps.Clone(h.Rules)
			maps.DeleteFunc(h.Rules, func(k string, _ HistoryRule) bool { return !ruleFor(st, k, org) })
			out.Settings = &h
		}
	})
	writeJSON(w, out)
}

// putOrgHistory gives the organization r acts in settings of its own. Its exceptions for feeds name its own.
func (s *Server) putOrgHistory(w http.ResponseWriter, r *http.Request) {
	var in HistorySettings
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.check(); err != nil {
		httpError(w, err)
		return
	}
	s.setOrgHistory(w, r, &in)
}

// deleteOrgHistory makes the organization r acts in follow the server's settings again.
func (s *Server) deleteOrgHistory(w http.ResponseWriter, r *http.Request) { s.setOrgHistory(w, r, nil) }

func (s *Server) setOrgHistory(w http.ResponseWriter, r *http.Request, h *HistorySettings) {
	org := max(s.orgOf(r), 1)
	err := s.st.update(func(st *State) error {
		if !st.OrgsOn {
			return errors.New("organizations are off: the server's history settings apply")
		}
		if h != nil {
			for k := range h.Rules {
				if !ruleFor(st, k, org) {
					return fmt.Errorf("exception %q: not a feed of this organization", k)
				}
			}
		}
		old := orgByID(st, org)
		if old == nil {
			return errNotFound
		}
		o := *old
		o.History = h
		if st.Orgs == nil {
			st.Orgs = map[string]*Org{}
		}
		st.Orgs[strconv.Itoa(org)] = &o
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.hub.noHistory.Store(s.noHistory())
	w.WriteHeader(http.StatusNoContent)
}
