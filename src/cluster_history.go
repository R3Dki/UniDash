package unidash

// Chart history in a cluster (docs/cluster.md, Storage modes). The storage setting (State.Cluster.Storage) says
// where it is:
//
//   - local: each instance records the feeds whose messages it takes in, in its own logdb.sqlite. Reading it (the
//     history API, its fields, LogQL over history) asks every other live member too, with signed POSTs to
//     /api/cluster/history…, and merges the answers: points by time bucket, which add up right however a feed's
//     rows are split among members, as after an agent moved. Each instance compacts its own.
//   - shared: the history tables (module tables, _points, _feeds) are in PostgreSQL, so any instance reads them all.
//     The rules lease holder compacts them. The first switch to shared copies an instance's history there.
//
// The module log (_events) and the availability log stay in each instance's logdb.sqlite in both modes, as they
// say what that instance saw; listing them asks the others the same way. Members answer any signed request in
// full: the instance a user called checks what they may see.

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// pgColTypes are the PostgreSQL types of module columns. Bools are 1 or 0, as SQLite keeps them.
var pgColTypes = map[string]string{"int": "BIGINT", "real": "DOUBLE PRECISION", "text": "TEXT", "bool": "SMALLINT"}

// pgHistorySchema makes the history tables in PostgreSQL, under the lock instances changing them take.
var pgHistorySchema = `SELECT pg_advisory_xact_lock(hashtext('unidash_history'));` + pgSchema(historySchema) +
	`CREATE TABLE IF NOT EXISTS unidash_history_moved (instance TEXT PRIMARY KEY, t BIGINT NOT NULL);`

// historyPG is the database the history is in instead of logdb.sqlite: PostgreSQL in a cluster whose storage is
// shared, else nil.
func (s *Server) historyPG() *sql.DB {
	var shared bool
	s.st.view(func(st *State) { shared = st.Cluster.Storage == "shared" })
	if s.cluster == nil || !shared {
		return nil
	}
	return s.pg
}

// historyOnPeers says whether other members keep history of their own: in a cluster with local storage.
func (s *Server) historyOnPeers(db *logDB) bool {
	return s.cluster != nil && (db == nil || !db.hist.pg)
}

// applyHistoryStorage moves the history where the storage setting now says: it reopens the log database with the
// history in PostgreSQL or in logdb.sqlite. Messages arriving meanwhile are lost, as during a restore.
func (s *Server) applyHistoryStorage() {
	backupMu.Lock() // not while compacting, backing up or restoring
	defer backupMu.Unlock()
	old, pg := s.hub.db.Load(), s.historyPG()
	if old == nil || old.hist.pg == (pg != nil) {
		return
	}
	old.close()
	db, err := newLogDB(old.path, old.rules, pg)
	if err != nil {
		log.Printf("history: %v; it stays in logdb.sqlite", err)
		db, err = newLogDB(old.path, old.rules, nil)
	}
	if err != nil {
		log.Printf("log database: %v; history won't be saved", err)
		s.hub.db.Store(nil)
		return
	}
	s.hub.db.Store(db)
	s.defineTables(db)
	if db.hist.pg {
		log.Print("history: now saved in PostgreSQL")
		s.moveHistory(db)
	} else {
		log.Print("history: now saved in logdb.sqlite; what was saved in PostgreSQL stays there")
	}
}

const movedQuery = `SELECT EXISTS (SELECT 1 FROM unidash_history_moved WHERE instance = $1)`

// moveHistory copies this instance's history from logdb.sqlite into PostgreSQL (db's history), once: a row of
// unidash_history_moved says it's done. Instances copying at once take turns. The copy stays in logdb.sqlite.
func (s *Server) moveHistory(db *logDB) {
	name := s.cluster.name
	var done bool
	err := s.pg.QueryRow(movedQuery, name).Scan(&done)
	if err == nil && !done {
		var n int
		if n, err = copyHistory(db, name); err == nil && n >= 0 {
			log.Printf("history: copied this instance's history into PostgreSQL: %d rows", n)
		}
	}
	if err != nil {
		log.Printf("history: copying this instance's history into PostgreSQL: %v; it's tried again on the next start", err)
	}
}

// copyHistory does moveHistory's work, returning how many rows it copied, or -1 if another start already did.
func copyHistory(db *logDB, name string) (int, error) {
	local, err := sqliteTables(db.sql)
	if err != nil {
		return 0, err
	}
	// The tables first, each with its columns here and there; PostgreSQL's types win, so nothing there is dropped.
	mods := map[string]*Manifest{}
	for table, cols := range local {
		module, extra, _ := strings.Cut(table, "/")
		want := maps.Clone(Columns(cols))
		for _, td := range db.tablesOf(module) {
			if td.extra == extra {
				for i, c := range td.cols {
					want[c] = td.types[i]
				}
			}
		}
		m := mods[module]
		if m == nil {
			m = &Manifest{Tables: map[string]TableSpec{}}
			mods[module] = m
		}
		if extra == "" {
			m.Table = want
		} else {
			m.Tables[extra] = TableSpec{Columns: want}
		}
	}
	for module, m := range mods {
		if err := db.define(module, m); err != nil {
			return 0, err
		}
	}
	tx, err := db.hist.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var done bool
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('unidash_history_moved'))`); err == nil {
		err = tx.QueryRow(movedQuery, name).Scan(&done)
	}
	if err != nil || done {
		return -1, err
	}
	n, err := copyRows(db.sql, tx, "_feeds", "_feeds", []string{"feed", "module"}, " ON CONFLICT DO NOTHING")
	total := n
	if err == nil {
		n, err = copyRows(db.sql, tx, "_points", "_points", []string{"feed", "field", "every", "t", "avg", "min", "max", "n"}, addPoint)
		total += n
	}
	if err == nil { // the key columns too, where PostgreSQL has none yet (defines there may have set newer ones)
		n, err = copyRows(db.sql, tx, "_histkeys", "_histkeys", []string{"module", "keys"}, " ON CONFLICT DO NOTHING")
		total += n
	}
	if err == nil {
		n, err = copyRows(db.sql, tx, "_histfrom", "_histfrom", []string{"name", "path"}, " ON CONFLICT DO NOTHING")
		total += n
	}
	for table, cols := range local {
		if err != nil {
			break
		}
		module, extra, _ := strings.Cut(table, "/")
		i := slices.IndexFunc(db.tablesOf(module), func(td *tableDef) bool { return td.extra == extra })
		if i < 0 {
			return 0, fmt.Errorf("table %s wasn't made in PostgreSQL", table)
		}
		td := db.tablesOf(module)[i]
		same := []string{"t", "feed"} // a column whose type differs there keeps PostgreSQL's values only
		for j, c := range td.cols {
			if cols[c] == td.types[j] {
				same = append(same, c)
			}
		}
		n, err = copyRows(db.sql, tx, quote(table), td.table, same, "")
		total += n
	}
	if err == nil {
		_, err = tx.Exec(`INSERT INTO unidash_history_moved (instance, t) VALUES ($1, $2)`, name, time.Now().Unix())
	}
	if err == nil {
		err = tx.Commit()
	}
	return total, err
}

// copyRows inserts the columns cols of the rows of table from in src, an SQLite database, into table to in
// PostgreSQL, in tx, ending each insert with conflict (like " ON CONFLICT DO NOTHING"). It returns how many it
// copied.
// shortcut: one insert per row, a few thousand rows a second; use COPY if big histories take too long to move.
func copyRows(src *sql.DB, tx *sql.Tx, from, to string, cols []string, conflict string) (int, error) {
	list := `"` + strings.Join(cols, `", "`) + `"`
	rows, err := src.Query("SELECT " + list + " FROM " + from)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	ins, err := tx.Prepare(pgQuery("INSERT INTO " + to + " (" + list + ") VALUES (?" + strings.Repeat(", ?", len(cols)-1) + ")" + conflict))
	if err != nil {
		return 0, err
	}
	defer ins.Close()
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	n := 0
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return n, err
		}
		if _, err := ins.Exec(vals...); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// pgHistoryTables reads the module tables of the history in PostgreSQL, like sqliteTables: all of them, or only
// the one named.
func pgHistoryTables(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, only string) (map[string]map[string]string, error) {
	rows, err := q.Query(`SELECT substr(table_name, 9), column_name, data_type FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name LIKE 'unidash/%' AND ($1 = '' OR table_name = 'unidash/' || $1)`, only)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	back := map[string]string{}
	for typ, pgType := range pgColTypes {
		back[strings.ToLower(pgType)] = typ
	}
	found := map[string]map[string]string{}
	for rows.Next() {
		var table, col, typ string
		if err := rows.Scan(&table, &col, &typ); err != nil {
			return nil, err
		}
		if found[table] == nil {
			found[table] = map[string]string{}
		}
		if col != "rowid" && col != "t" && col != "feed" {
			found[table][col] = back[typ]
		}
	}
	return found, rows.Err()
}

// pgLockTable waits for other instances changing the history's tables, then reads the table named as it is now:
// nil if there's none yet. The lock lasts until tx ends.
func pgLockTable(tx *sql.Tx, name string) (*tableDef, error) {
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('unidash_history'))`); err != nil {
		return nil, err
	}
	found, err := pgHistoryTables(tx, name)
	if err != nil || found[name] == nil {
		return nil, err
	}
	return newTableDef(name, found[name], true), nil
}

// ---- asking the other members

func (s *Server) clusterHistoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/cluster/history", s.fromPeer(s.postPeerHistory))
	mux.HandleFunc("POST /api/cluster/history/lines", s.fromPeer(s.postPeerHistoryLines))
	mux.HandleFunc("POST /api/cluster/history/events", s.fromPeer(s.postPeerEvents))
	mux.HandleFunc("POST /api/cluster/history/availability", s.fromPeer(s.postPeerAvail))
}

// fromPeer lets only the cluster's other instances call h.
func (s *Server) fromPeer(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.peerAuth(r) == "" {
			http.Error(w, "not signed", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

var errEnough = errors.New("enough")

// askPeers posts body as JSON to path on every other live member at once, and gives got each answer, one at a
// time. got returns errEnough to stop. Members that fail are left out, and logged.
func (s *Server) askPeers(ctx context.Context, path string, body any, got func(r io.Reader) error) {
	c := s.cluster
	if c == nil {
		return
	}
	b, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	stopped := false
	for _, m := range c.alive("") {
		if m.Name == c.name {
			continue
		}
		wg.Go(func() {
			resp, err := c.call(ctx, m, "POST", path, b)
			if err == nil {
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					msg, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
					err = fmt.Errorf("%s: %s", resp.Status, msg)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if err == nil && !stopped {
				err = got(resp.Body)
			}
			if errors.Is(err, errEnough) {
				stopped = true
				cancel()
			} else if err != nil && !stopped {
				log.Printf("cluster: %s from %s: %v", path, m.Name, err)
			}
		})
	}
	wg.Wait()
}

type peerHistoryAsk struct {
	Feed            string
	From, To, Width int64
	Fields          []string
	Keys            []string // split by these history keys' values (logDB.keyed)
}

type historyAnswer struct {
	Fields []string            `json:"fields"`
	Points []*point            `json:"points"`
	Keys   map[string][]string `json:"keys,omitempty"` // asked with keys: every value each had
}

// feedHistory is db.feedHistory for the whole cluster: in local storage, every live member's answer is added in,
// bucket by bucket.
func (s *Server) feedHistory(ctx context.Context, ask peerHistoryAsk) ([]string, map[int64]*point, map[string][]string, error) {
	have, buckets, values := map[string]bool{}, map[int64]*point{}, map[string][]string{}
	if ask.From = max(ask.From, s.historySince(ask.Feed)); ask.From >= ask.To { // orgs.go: an agent of that name in another organization left it
		return []string{}, buckets, nil, nil
	}
	merge := func(fields []string, vals map[string][]string) {
		for _, f := range fields {
			have[f] = true
		}
		for k, vs := range vals {
			for _, v := range vs {
				if !slices.Contains(values[k], v) && len(values[k]) < maxKeyValues {
					values[k] = append(values[k], v)
				}
			}
		}
	}
	db := s.hub.db.Load()
	if db != nil {
		fields, b, vals, err := db.feedHistory(ask)
		if err != nil {
			return nil, nil, nil, err
		}
		merge(fields, vals)
		buckets = b
	}
	if s.historyOnPeers(db) {
		s.askPeers(ctx, "/api/cluster/history", ask, func(r io.Reader) error {
			var in historyAnswer
			if err := json.NewDecoder(r).Decode(&in); err != nil {
				return err
			}
			merge(in.Fields, in.Keys)
			for _, p := range in.Points {
				if mine := buckets[p.T]; mine != nil {
					mine.add(p.V)
				} else {
					buckets[p.T] = p
				}
			}
			return nil
		})
	}
	if len(ask.Keys) == 0 {
		values = nil
	}
	for _, list := range values {
		slices.Sort(list)
	}
	return append([]string{}, slices.Sorted(maps.Keys(have))...), buckets, values, nil
}

func (s *Server) postPeerHistory(w http.ResponseWriter, r *http.Request) {
	var in peerHistoryAsk
	if !readJSON(w, r, &in) {
		return
	}
	if !validFeed(in.Feed) || in.From >= in.To || in.Width < 1 {
		http.Error(w, "give a feed, from before to, and a width", http.StatusBadRequest)
		return
	}
	out := historyAnswer{Fields: []string{}, Points: []*point{}}
	if db := s.hub.db.Load(); db != nil {
		fields, buckets, values, err := db.feedHistory(in)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out.Fields, out.Points, out.Keys = fields, slices.AppendSeq(out.Points, maps.Values(buckets)), values
	}
	writeJSON(w, out)
}

type peerLinesAsk struct {
	Selector string
	From, To int64
}

// A peerLine is a lineCtx between instances.
type peerLine struct {
	TS     int64             `json:"ts"`
	Line   string            `json:"line"`
	Labels map[string]string `json:"labels"`
	Fields []string          `json:"fields,omitempty"`
}

// peerHistoryLines emits the history the other members keep, in local storage, of the feeds matching ms that see
// allows, until emit says stop.
func (s *Server) peerHistoryLines(ctx context.Context, ms []lqMatcher, from, to int64, see func(feed string) bool, emit func(c *lineCtx) bool) error {
	if !s.historyOnPeers(s.hub.db.Load()) {
		return nil
	}
	ask := peerLinesAsk{(&lqLogExpr{Matchers: ms}).String(), from, to}
	s.askPeers(ctx, "/api/cluster/history/lines", ask, func(r io.Reader) error {
		dec := json.NewDecoder(r)
		for {
			var l peerLine
			if err := dec.Decode(&l); err == io.EOF {
				return nil
			} else if err != nil {
				return err
			}
			if l.Labels["feed"] == "" || !see(l.Labels["feed"]) {
				continue
			}
			if !emit(&lineCtx{ts: l.TS, line: l.Line, labels: l.Labels, fields: l.Fields}) {
				return errEnough
			}
		}
	})
	return nil
}

// postPeerHistoryLines answers with this instance's history lines, one JSON object a line.
func (s *Server) postPeerHistoryLines(w http.ResponseWriter, r *http.Request) {
	var in peerLinesAsk
	if !readJSON(w, r, &in) {
		return
	}
	expr, err := parseLogQL(in.Selector)
	le, ok := expr.(*lqLogExpr)
	if err != nil || !ok {
		http.Error(w, "give a stream selector", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w)
	err = s.localHistoryLines(le.Matchers, in.From, in.To, nil, func(c *lineCtx) bool {
		return enc.Encode(peerLine{c.ts, c.line, c.labels, c.fields}) == nil
	})
	if err != nil { // before any line
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

type peerEventsAsk struct {
	Lo, Hi string
	Limit  int
}

// peerEvents is the module log the other members keep of the feeds from lo up to hi.
func (s *Server) peerEvents(ctx context.Context, lo, hi string, limit int) []logLine {
	var out []logLine
	s.askPeers(ctx, "/api/cluster/history/events", peerEventsAsk{lo, hi, limit}, func(r io.Reader) error {
		var in []logLine
		err := json.NewDecoder(r).Decode(&in)
		out = append(out, in...)
		return err
	})
	return out
}

func (s *Server) postPeerEvents(w http.ResponseWriter, r *http.Request) {
	var in peerEventsAsk
	if !readJSON(w, r, &in) {
		return
	}
	out, err := s.moduleEvents(in.Lo, in.Hi, min(in.Limit, 5000))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, out)
}

type peerAvailAsk struct {
	Who   string
	Limit int
}

type availAnswer struct {
	Events []availEvent          `json:"events"`
	Last   map[string]availEvent `json:"last"`
}

// allAvail is the availability log of this instance and, in a cluster, the other members': up to limit events of
// who ("" for every machine; "server" is this instance only), newest first, and each machine's last event. Other
// instances' own events are those of "server <name>".
func (s *Server) allAvail(ctx context.Context, who string, limit int) ([]availEvent, map[string]availEvent) {
	events, last := s.availEvents(who, limit), s.lastAvail()
	if s.cluster == nil {
		return events, last
	}
	s.askPeers(ctx, "/api/cluster/history/availability", peerAvailAsk{who, limit}, func(r io.Reader) error {
		var in availAnswer
		if err := json.NewDecoder(r).Decode(&in); err != nil {
			return err
		}
		events = append(events, in.Events...)
		for k, e := range in.Last {
			if e.T >= last[k].T {
				last[k] = e
			}
		}
		return nil
	})
	slices.SortStableFunc(events, func(a, b availEvent) int { return cmp.Compare(b.T, a.T) })
	return events[:min(len(events), limit)], last
}

func (s *Server) postPeerAvail(w http.ResponseWriter, r *http.Request) {
	var in peerAvailAsk
	if !readJSON(w, r, &in) {
		return
	}
	out := availAnswer{Events: []availEvent{}, Last: s.lastAvail()}
	if in.Who != "server" { // the asking instance's own
		out.Events = s.availEvents(in.Who, min(in.Limit, 5000))
	}
	me := "server " + s.cluster.name
	for i := range out.Events {
		if out.Events[i].Who == "server" {
			out.Events[i].Who = me
		}
	}
	if e, ok := out.Last["server"]; ok {
		delete(out.Last, "server")
		e.Who = me
		out.Last[me] = e
	}
	writeJSON(w, out)
}
