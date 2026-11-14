package main

// History: every message of a module with a table is saved as a row of it ("raw") for a while,
// then compressed in stages: each feed's int and real columns are averaged into one point per
// bucket of time (keeping the minimum and maximum too, so a spike isn't lost), and later
// averaged again into bigger buckets, until they're deleted. Text and bools have no average, so
// they (like log lines or "sunny") stay in the rows until the raw time is up, then go.
//
// Points are rows of the _points table (feed, field, seconds per point, bucket start, avg, min,
// max, count), so backups carry them along with the module tables.

import (
	"database/sql"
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
}

var defaultHistory = HistorySettings{Raw: 7 * day, Stages: []HistoryStage{{7 * day, 300}, {90 * day, 3600}}, Delete: 730 * day,
	Logs: 30 * day, Rules: map[string]HistoryRule{}}

// logsOf returns how many seconds a feed's log lines are kept (0 = until the store is full).
func (h *HistorySettings) logsOf(feed, module string) int64 {
	keep := h.Logs
	for _, key := range []string{module, feed} {
		if r, ok := h.Rules[key]; ok && r.Logs != nil {
			keep = *r.Logs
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
	if h.Raw < 0 || h.Delete < 0 || h.Logs < 0 {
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
		if r.Raw != nil && *r.Raw < 0 || r.Delete != nil && *r.Delete < 0 || r.Logs != nil && *r.Logs < 0 {
			return fmt.Errorf("exception %q: times can't be negative", key)
		}
	}
	if h.Rules == nil {
		h.Rules = map[string]HistoryRule{}
	}
	return nil
}

// noHistory lists the feeds and modules whose rule says not to save them, for publish.
func noHistory(h HistorySettings) *map[string]bool {
	m := map[string]bool{}
	for k, r := range h.Rules {
		if r.Off {
			m[k] = true
		}
	}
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

// bucketKey identifies a point being built: which stage, which feed, which bucket.
type bucketKey struct {
	every int64
	feed  string
	t     int64
}

// ---- compaction

// historySettings returns the current settings.
func (s *Server) historySettings() (h HistorySettings) {
	s.st.view(func(st *State) { h = st.History })
	return h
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
		if ls := s.hub.logs.Load(); ls != nil {
			keep := s.logsKeep(s.historySettings())
			if err := ls.retain(time.Now().Unix(), keep); err != nil {
				log.Printf("log store: %v", err)
			}
			ls.cacheRetained(time.Now().Unix(), keep)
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
	set := s.historySettings()
	rows, err := db.sql.Query("SELECT feed, module FROM _feeds")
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
		raw, del, _ := set.of(f[0], f[1])
		if del > 0 {
			_, err := db.sql.Exec("DELETE FROM _points WHERE feed = ? AND t < ?", f[0], now-del)
			errs = append(errs, err)
		}
		for _, td := range db.tablesOf(f[1]) {
			if del > 0 {
				_, err := db.sql.Exec("DELETE FROM "+quote(td.name)+" WHERE feed = ? AND t < ?", f[0], (now-del)*1e9)
				errs = append(errs, err)
			}
			errs = append(errs, db.compress(td, &set, now, "feed = ? AND t < ?", f[0], (now-raw)*1e9))
		}
	}
	if limit := db.rules.Load().MaxLogDB; limit > 0 {
		// Over the limit: compress the oldest rows of all tables until 90% of it is used.
		// shortcut: SQLite joins at most 500 tables in one query, so past 500 module tables this fails.
		tabs := db.allTables()
		var union, counts []string
		for _, td := range tabs {
			union = append(union, "SELECT t FROM "+quote(td.name))
			counts = append(counts, "(SELECT count(*) FROM "+quote(td.name)+")")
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
				errs = append(errs, db.compress(td, &set, now, "t <= ?", cut))
			}
		}
	}
	for i := 1; i < len(set.Stages); i++ { // points old enough for a bigger stage move on to it
		st := set.Stages[i]
		_, err := db.sql.Exec(`INSERT INTO _points (feed, field, every, t, avg, min, max, n)
			SELECT feed, field, ?1, t - t % ?1, sum(avg * n) / sum(n), min(min), max(max), sum(n) FROM _points
			WHERE every < ?1 AND t < ?2 GROUP BY feed, field, t - t % ?1
			ON CONFLICT DO UPDATE SET avg = (avg * n + excluded.avg * excluded.n) / (n + excluded.n),
				min = min(min, excluded.min), max = max(max, excluded.max), n = n + excluded.n`, st.Every, now-st.After)
		if err == nil {
			_, err = db.sql.Exec("DELETE FROM _points WHERE every < ? AND t < ?", st.Every, now-st.After)
		}
		errs = append(errs, err)
	}
	// The module log and availability log keep their newest 100,000 entries.
	for _, table := range []string{"_events", "_availability"} {
		_, err := db.sql.Exec("DELETE FROM " + table + " WHERE rowid <= (SELECT max(rowid) FROM " + table + ") - 100000")
		errs = append(errs, err)
	}
	var pages, free int64
	db.sql.QueryRow("PRAGMA page_count").Scan(&pages)
	db.sql.QueryRow("PRAGMA freelist_count").Scan(&free)
	if free > pages/4 { // a lot was deleted: give the space back to the disk
		_, err := db.sql.Exec("PRAGMA incremental_vacuum")
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// compress turns the rows of td matching where (with args) into points of their int and real
// columns, then deletes them, 5000 at a time so new messages never wait long.
func (db *logDB) compress(td *tableDef, set *HistorySettings, now int64, where string, args ...any) error {
	var nums []int // which columns get averaged
	cols := "rowid, t, feed"
	for i, c := range td.cols {
		if td.numeric(i) {
			nums = append(nums, i)
			cols += ", " + quote(c)
		}
	}
	for {
		rows, err := db.sql.Query("SELECT "+cols+" FROM "+quote(td.name)+" WHERE "+where+" LIMIT 5000", args...)
		if err != nil {
			return err
		}
		points := map[bucketKey]*point{}
		var ids []any
		for rows.Next() {
			var id, t int64
			var feed string
			vals := make([]sql.NullFloat64, len(nums))
			ptrs := []any{&id, &t, &feed}
			for i := range vals {
				ptrs = append(ptrs, &vals[i])
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
			t /= 1e9
			every := set.stageFor(now - t)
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
			k := bucketKey{every, feed, t - t%every}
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
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	up, err := tx.Prepare(`INSERT INTO _points (feed, field, every, t, avg, min, max, n) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET avg = (avg * n + excluded.avg * excluded.n) / (n + excluded.n),
			min = min(min, excluded.min), max = max(max, excluded.max), n = n + excluded.n`)
	if err != nil {
		return err
	}
	for k, p := range points {
		for field, v := range p.V {
			if _, err := up.Exec(k.feed, field, k.every, k.t, v[0], v[1], v[2], int64(v[3])); err != nil {
				return err
			}
		}
	}
	for len(ids) > 0 {
		n := min(len(ids), 500)
		if _, err := tx.Exec("DELETE FROM "+quote(td.name)+" WHERE rowid IN (?"+strings.Repeat(",?", n-1)+")", ids[:n]...); err != nil {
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
	out := struct {
		Fields []string `json:"fields"`
		Points []*point `json:"points"`
	}{[]string{}, []*point{}}
	db := s.hub.db.Load()
	if db == nil {
		writeJSON(w, out)
		return
	}
	db.flush()
	fields, err := db.fields(feed)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out.Fields = fields
	want := fields
	if f := q.Get("fields"); f != "" {
		want = strings.Split(f, ",")
	}
	buckets, err := db.history(feed, from, to, max((to-from+n-1)/n, 1), want)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, t := range slices.Sorted(maps.Keys(buckets)) {
		out.Points = append(out.Points, buckets[t])
	}
	writeJSON(w, out)
}

// module returns the module whose tables a feed is saved in, or "" if it has nothing saved.
func (db *logDB) module(feed string) string {
	var m string
	db.sql.QueryRow("SELECT module FROM _feeds WHERE feed = ?", feed).Scan(&m)
	return m
}

// fields lists the numbers a feed has: the int and real columns filled in its newest row of each
// of its module's tables, and those in its points.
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
		vals := make([]any, len(cols))
		ptrs := make([]any, len(vals))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		err := db.sql.QueryRow("SELECT "+strings.Join(cols, ", ")+" FROM "+quote(td.name)+" WHERE feed = ? ORDER BY t DESC LIMIT 1", feed).Scan(ptrs...)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for i, v := range vals {
			if v != nil {
				set[td.field(td.cols[idx[i]])] = true
			}
		}
	}
	rows, err := db.sql.Query("SELECT DISTINCT field FROM _points WHERE feed = ?", feed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f string
		rows.Scan(&f)
		set[f] = true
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
			rows, err := db.sql.Query("SELECT (t / 1000000000 - ?1) / ?2 AS b"+sel.String()+" FROM "+quote(td.name)+
				" WHERE feed = ?3 AND t >= ?4 AND t < ?5 GROUP BY b", from, width, feed, from*1e9, to*1e9)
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
	if len(fields) > 0 {
		in = " AND field IN (?" + strings.Repeat(",?", len(fields)-1) + ")"
		for _, f := range fields {
			args = append(args, f)
		}
	}
	rows, err := db.sql.Query(`SELECT field, (t - ?1) / ?2 AS b, sum(avg * n) / sum(n), min(min), max(max), sum(n)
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
		add(b, field, v)
	}
	return buckets, rows.Err()
}

// ---- settings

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
	s.hub.noHistory.Store(noHistory(in))
	w.WriteHeader(http.StatusNoContent)
}
