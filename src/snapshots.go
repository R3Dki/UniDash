package unidash

// Snapshots: a dashboard frozen with its data for a time range, at an unguessable link (/s/<key>) that anyone can
// open without logging in. The data is recorded as its maker gets it, by running the same handlers as them: the
// dashboard, what its event stream sends first (each feed's latest messages), each feed's history for the range, each
// query panel's answer and the annotations for the range. So a snapshot never holds more than its maker may see. Its
// page draws the dashboard from that alone; nothing on it asks the server for data.
//
// They live in the log database's _snapshots table (compressed; with -db, in PostgreSQL), so backups carry them, and go when they expire or
// their dashboard is deleted. Those who may change a dashboard take, list and delete its snapshots; only the maker and
// admins are shown a snapshot's link, since it holds what its maker could see.

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxSnapshot   = 16 << 20 // bytes a snapshot may hold, background included; shortcut: fixed, make it a rule if 16 MB is ever too little
	snapPerMinute = 6        // snapshots one user may take a minute
)

// snapshotExpiry are the lifetimes a snapshot may have, in seconds: never, an hour, a day, 7 days, 30 days.
var snapshotExpiry = []int64{0, 3600, 86400, 7 * 86400, 30 * 86400}

const snapshotSchema = `CREATE TABLE IF NOT EXISTS _snapshots (id INTEGER PRIMARY KEY, key TEXT NOT NULL UNIQUE, slug TEXT NOT NULL,
	t INTEGER NOT NULL, expires INTEGER NOT NULL, "user" TEXT NOT NULL, name TEXT NOT NULL, range_from INTEGER NOT NULL,
	range_to INTEGER NOT NULL, size INTEGER NOT NULL, data BLOB NOT NULL, background BLOB);
CREATE INDEX IF NOT EXISTS _snapshots_slug ON _snapshots (slug);`

// snappedDB is the log database whose _snapshots table is known to exist; a restore opens a new one.
var snappedDB atomic.Pointer[logDB]

func (s *Server) snapshotDB() (*sqlDB, error) {
	db := &sqlDB{DB: s.pg, pg: true}
	if s.pg == nil {
		ldb := s.hub.db.Load()
		if ldb == nil {
			return nil, errors.New("the log database isn't open, so there are no snapshots")
		}
		if snappedDB.Load() != ldb {
			if _, err := ldb.sql.Exec(snapshotSchema); err != nil {
				return nil, err
			}
			snappedDB.Store(ldb)
		}
		db = &sqlDB{DB: ldb.sql}
	}
	// Expired ones go whenever snapshots are used; they're never served meanwhile.
	_, err := db.Exec(`DELETE FROM _snapshots WHERE expires > 0 AND expires <= ?`, time.Now().Unix())
	return db, err
}

func (s *Server) snapshotRoutes(mux *http.ServeMux) {
	index, _ := fs.ReadFile(webFiles, "web/index.html")
	mux.HandleFunc("GET /s/{key}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Robots-Tag", "noindex")
		w.Write(index)
	})
	mux.HandleFunc("GET /api/snapshots/{key}", s.getSnapshot) // no login: the key is the permission
	mux.HandleFunc("GET /api/snapshots/{key}/background", s.getSnapshotBackground)
	mux.HandleFunc("GET /api/dashboards/{slug}/snapshots", s.listSnapshots)
	mux.HandleFunc("POST /api/dashboards/{slug}/snapshots", s.createSnapshot)
	mux.HandleFunc("DELETE /api/dashboards/{slug}/snapshots/{id}", s.deleteSnapshot)
}

// snapshot is what a snapshot's page gets.
type snapshot struct {
	Name       string                                `json:"name"`
	By         string                                `json:"by"`
	Created    int64                                 `json:"created"`
	Expires    int64                                 `json:"expires"` // unix seconds; 0 = never
	From       int64                                 `json:"from"`    // the time range, unix ms
	To         int64                                 `json:"to"`
	Vars       map[string][]string                   `json:"vars"`
	Dashboard  json.RawMessage                       `json:"dashboard"`            // GET /api/dashboards/{slug}, as its maker got it but read-only
	Frames     []json.RawMessage                     `json:"frames"`               // what the event stream sent first
	History    map[string]json.RawMessage            `json:"history"`              // feed → GET /api/history for the range
	Records    map[string]map[string]json.RawMessage `json:"records,omitempty"`    // feed → table → the rows its cards' layouts read (records.go)
	Queries    map[string]answer                     `json:"queries"`              // query panel answers, by "q:<query>" or "s:<source> <query>"
	APIs       map[string]answer                     `json:"apis,omitempty"`       // other built-in widgets' API answers, by path and query (incidents.go)
	Notes      []annotation                          `json:"annotations"`          // GET /api/annotations for the range and the dashboard, about its feeds or none
	Background string                                `json:"background,omitempty"` // its uploaded background's type, at /api/snapshots/{key}/background
}

// answer is a query panel's answer: its data, or why there is none.
type answer struct {
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
}

var errTooBig = fmt.Errorf("a snapshot holds up to %d MB: pick a shorter time range or fewer widgets", maxSnapshot>>20)

// snapRate is when each user took their latest snapshots, to slow down anyone taking many.
var snapRate = struct {
	sync.Mutex
	times map[string][]int64
}{times: map[string][]int64{}}

func snapAllowed(user string, now int64) bool {
	snapRate.Lock()
	defer snapRate.Unlock()
	t := slices.DeleteFunc(snapRate.times[user], func(x int64) bool { return x <= now-60 })
	if len(t) >= snapPerMinute {
		snapRate.times[user] = t
		return false
	}
	snapRate.times[user] = append(t, now)
	return true
}

// createSnapshot takes a snapshot: {"name", "from" and "to" (unix ms), "vars" ({"host": ["desk"]}), "expires"
// (seconds, one of snapshotExpiry)}. It answers {"id", "key", "url", "expires"}.
func (s *Server) createSnapshot(w http.ResponseWriter, r *http.Request) {
	d, _ := s.editable(w, r)
	if d == nil {
		return
	}
	var in struct {
		Name     string
		From, To int64
		Vars     map[string][]string
		Expires  int64
	}
	if !readJSON(w, r, &in) {
		return
	}
	name, _ := s.who(r)
	now := time.Now()
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.From <= 0 || in.From >= in.To:
		http.Error(w, "from and to are unix milliseconds, from before to", http.StatusBadRequest)
		return
	case !slices.Contains(snapshotExpiry, in.Expires):
		http.Error(w, "expires is 0 (never), 3600, 86400, 604800 or 2592000 seconds", http.StatusBadRequest)
		return
	case len(in.Name) > 100:
		http.Error(w, "the name is up to 100 characters", http.StatusBadRequest)
		return
	case !snapAllowed(name, now.Unix()):
		http.Error(w, "too many snapshots: try again in a minute", http.StatusTooManyRequests)
		return
	}
	db, err := s.snapshotDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	key := rand.Text() // 130 random bits
	sn, bg, err := s.takeSnapshot(r, d, key, in.From, in.To, in.Vars)
	if errors.Is(err, errTooBig) {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		httpError(w, err)
		return
	}
	sn.Name, sn.By, sn.Created = cmp.Or(in.Name, d.Name), name, now.Unix()
	if in.Expires > 0 {
		sn.Expires = now.Unix() + in.Expires
	}
	id, err := storeSnapshot(db, key, d.Slug, sn, bg)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"id": id, "key": key, "url": "/s/" + key, "expires": sn.Expires})
}

// storeSnapshot keeps a snapshot of dashboard slug, compressed, under key; reports keep theirs too (reports.go).
func storeSnapshot(db *sqlDB, key, slug string, sn *snapshot, bg []byte) (int64, error) {
	pub := *sn
	pub.By = "" // its link needs no login, so who took it stays in the list for those who may see the dashboard
	data, _ := json.Marshal(pub)
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	zw.Write(data)
	zw.Close()
	var id int64
	err := db.QueryRow(`INSERT INTO _snapshots (key, slug, t, expires, "user", name, range_from, range_to, size, data, background)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, key, slug, sn.Created, sn.Expires, sn.By, sn.Name, sn.From, sn.To,
		len(data)+len(bg), z.Bytes(), bg).Scan(&id)
	return id, err
}

// takeSnapshot records dashboard d and its data for [from, to) (unix ms) as r's user gets them, and its background.
func (s *Server) takeSnapshot(r *http.Request, d *Dashboard, key string, from, to int64, vars map[string][]string) (*snapshot, []byte, error) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	c := &capture{r: r, ctx: ctx, budget: maxSnapshot}
	q := url.Values{}
	for k, vs := range vars {
		for _, v := range vs {
			q.Add("var-"+k, v)
		}
	}
	sn := &snapshot{From: from, To: to, Vars: vars, Frames: []json.RawMessage{}, History: map[string]json.RawMessage{}, Queries: map[string]answer{}, Notes: []annotation{}}
	if sn.Vars == nil {
		sn.Vars = map[string][]string{}
	}

	t, err := c.run(s.getDashboard, "GET", "/api/dashboards/"+d.Slug+"?"+q.Encode(), nil, "slug", d.Slug)
	if err != nil {
		return nil, nil, err
	}
	if t.code != http.StatusOK {
		return nil, nil, errors.New(strings.TrimSpace(t.body.String()))
	}
	var view map[string]json.RawMessage
	if err := json.Unmarshal(t.body.Bytes(), &view); err != nil {
		return nil, nil, err
	}
	var widgets []Widget
	json.Unmarshal(view["widgets"], &widgets)
	for _, k := range []string{"edit", "admin", "share", "canControl"} { // read-only: no buttons, no editing
		view[k] = json.RawMessage("false")
	}
	for _, k := range []string{"owner", "savedBy", "provisioned", "editable", "writes"} { // anyone with the link: no account names, nor records to write
		delete(view, k)
	}
	sn.Dashboard, _ = json.Marshal(view)
	sn.Dashboard = bytes.ReplaceAll(sn.Dashboard, []byte("/api/dashboards/"+d.Slug+"/background"), []byte("/api/snapshots/"+key+"/background"))

	// The event stream's first frames: each feed's kept messages and its status. The stream ends at its first flush.
	t, err = c.run(s.events, "GET", "/api/dashboards/"+d.Slug+"/events?"+q.Encode(), nil, "slug", d.Slug)
	if err != nil {
		return nil, nil, err
	}
	var feeds []string
	msgs, mod := map[string][]any{}, map[string]string{}
	for _, fr := range strings.Split(t.body.String(), "\n\n") {
		data, ok := strings.CutPrefix(fr, "data: ")
		var m struct {
			F, M string
			D    any
		}
		if !ok || json.Unmarshal([]byte(data), &m) != nil || m.F == "" {
			continue // pings, and {"dropped": n}
		}
		sn.Frames = append(sn.Frames, json.RawMessage(data))
		if !slices.Contains(feeds, m.F) {
			feeds = append(feeds, m.F)
		}
		msgs[m.F], mod[m.F] = append(msgs[m.F], m.D), m.M
	}

	var mods map[string]*Manifest
	json.Unmarshal(view["modules"], &mods)
	for _, f := range feeds {
		hq := url.Values{"feed": {f}, "from": {strconv.FormatInt(from/1000, 10)}, "to": {strconv.FormatInt((to+999)/1000, 10)}, "points": {"300"}}
		t, err := c.run(s.getHistory, "GET", "/api/history?"+hq.Encode(), nil)
		if err != nil {
			return nil, nil, err
		}
		var h historyAnswer
		if t.code == http.StatusOK && json.Unmarshal(t.body.Bytes(), &h) == nil && len(h.Points) > 0 {
			sn.History[f] = t.body.Bytes()
		}
		// and split by the history keys its module's cards read so (where, each, lists from history:), in the same answer
		var keys, fields, tables []string
		for _, w := range widgets {
			m := mods[w.Module]
			if w.Module != mod[f] || m == nil {
				continue
			}
			if k := widgetKind(m, w.Kind); k != nil {
				md := newModData(msgs[f], nil, from, to, false)
				var values map[string]any
				json.Unmarshal(w.Options, &values)
				md.setOpts(append(slices.Clone(k.Options), k.Choices...), values)
				layout := k.Layout
				if len(layout) == 0 {
					layout = m.Layout
				}
				ks, fs := md.historyKeys(layout)
				keys, fields, tables = append(keys, ks...), append(fields, fs...), append(tables, md.recordTables(layout)...)
			}
		}
		slices.Sort(tables)
		for _, tb := range slices.Compact(tables) { // shortcut: the first page of each, 5,000 rows; page on if layouts ever read more
			src, name, _ := strings.Cut(f, "/")
			t, err := c.run(s.feedRecords, "GET", "/api/feeds/"+f+"/records/"+tb+"?limit=5000", nil, "src", src, "name", name, "table", tb)
			if err != nil {
				return nil, nil, err
			}
			var page struct{ Rows json.RawMessage }
			if t.code == http.StatusOK && json.Unmarshal(t.body.Bytes(), &page) == nil {
				if sn.Records == nil {
					sn.Records = map[string]map[string]json.RawMessage{}
				}
				if sn.Records[f] == nil {
					sn.Records[f] = map[string]json.RawMessage{}
				}
				sn.Records[f][tb] = page.Rows
			}
		}
		slices.Sort(keys)
		slices.Sort(fields)
		if keys, fields = slices.Compact(keys), slices.Compact(fields); len(keys) == 0 {
			continue
		}
		hq.Set("keys", strings.Join(keys[:min(len(keys), 4)], ","))
		if len(fields) > 0 {
			hq.Set("fields", strings.Join(fields[:min(len(fields), 100)], ","))
		}
		if t, err = c.run(s.getHistory, "GET", "/api/history?"+hq.Encode(), nil); err != nil {
			return nil, nil, err
		}
		var k historyAnswer
		if t.code == http.StatusOK && json.Unmarshal(t.body.Bytes(), &k) == nil && (len(k.Points) > 0 || len(k.Keys) > 0) {
			h.Points, h.Keys = append(h.Points, k.Points...), k.Keys
			if h.Fields == nil {
				h.Fields = []string{}
			}
			sn.History[f], _ = json.Marshal(h)
		}
	}

	for _, wd := range widgets {
		if wd.Feed == "query" {
			if err := s.recordPanel(c, sn, wd.Options); err != nil {
				return nil, nil, err
			}
			if err := s.recordOps(c, sn, wd); err != nil { // incidents.go: the SLO and Incidents widgets
				return nil, nil, err
			}
		}
	}

	// Log cards read the log store over the range, as on the dashboard (ui-layout.js loadLogs): their newest lines and
	// counts by level, as its maker may read them, by the keys moduleCard and snapshot.js find them by.
	var bv boardView
	json.Unmarshal(sn.Dashboard, &bv)
	cardVars := boardVars(&bv, sn)
	lfrom, lto := strconv.FormatFloat(float64(from)/1000, 'f', 3, 64), strconv.FormatFloat(float64(to)/1000, 'f', 3, 64)
	for _, w := range bv.Widgets {
		if m := bv.Modules[w.Module]; m == nil || m.Logs == nil {
			continue
		}
		_, _, asks := cardData(sn, &bv, w, cardVars, msgs)
		for _, a := range asks {
			lq := url.Values{"q": {a.query}, "from": {lfrom}, "to": {lto}, "limit": {strconv.FormatInt(a.limit, 10)}}
			if err := c.record(sn, a.linesKey(), s.getQuery, "/api/query?"+lq.Encode()); err != nil {
				return nil, nil, err
			}
			vq := url.Values{"q": {a.query}, "from": {lfrom}, "to": {lto}, "step": {strconv.FormatInt(a.step, 10)}}
			if !a.counts {
				continue
			}
			if err := c.record(sn, a.volumeKey(), s.getQueryVolume, "/api/query/volume?"+vq.Encode()); err != nil {
				return nil, nil, err
			}
		}
	}

	// The annotations its charts may ask for (ui.annotations): this dashboard's and everyone's, as its maker may see
	// them, leaving out those about feeds it doesn't show, since the link is public.
	aq := url.Values{"from": {strconv.FormatInt(from, 10)}, "to": {strconv.FormatInt(to, 10)}, "dashboard": {d.Slug}}
	if t, err = c.run(s.getAnnotations, "GET", "/api/annotations?"+aq.Encode(), nil); err != nil {
		return nil, nil, err
	}
	if t.code == http.StatusOK && json.Unmarshal(t.body.Bytes(), &sn.Notes) == nil { // else none: the log database may be closed
		sn.Notes = slices.DeleteFunc(sn.Notes, func(a annotation) bool { return a.Feed != "" && !slices.Contains(feeds, a.Feed) })
		for i := range sn.Notes {
			sn.Notes[i].User = "" // charts don't show who added it
		}
		kept, _ := json.Marshal(sn.Notes)
		c.budget += int64(t.body.Len() - len(kept)) // only what's kept counts
	}

	var bg []byte
	if d.Background != "" {
		if bg, _ = os.ReadFile(s.backgroundPath(d.Slug)); len(bg) > 0 {
			if c.budget -= int64(len(bg)); c.budget < 0 {
				return nil, nil, errTooBig
			}
			sn.Background = d.Background
		}
	}
	return sn, bg, nil
}

var panelVar = regexp.MustCompile(`\$\{(\w+)\}|\$(\w+)`)

// recordPanel records a query panel's answer for the snapshot's range, asked as panel.js asks it. Its key is what
// the page's panel asks with: the query with the variables put in, and for a data source the source too.
func (s *Server) recordPanel(c *capture, sn *snapshot, options json.RawMessage) error {
	var o struct {
		Query, Source, Viz string
		Step, Limit        float64
	}
	json.Unmarshal(options, &o) // a field of another type is left out, as panel.js would mostly do
	q := strings.TrimSpace(panelVar.ReplaceAllStringFunc(o.Query, func(m string) string {
		sub := panelVar.FindStringSubmatch(m)
		if v, ok := sn.Vars[sub[1]+sub[2]]; ok {
			return strings.Join(v, "|")
		}
		return m
	}))
	if q == "" {
		return nil
	}
	from, to := float64(sn.From)/1000, float64(sn.To)/1000
	step := o.Step
	if step <= 0 { // as panel.js picks it for a wide panel: up to 250 points, or status cells of 16 pixels
		step = max(1, float64(int64((to-from)/map[bool]float64{false: 250, true: 62}[o.Viz == "status"]+0.999)))
	}
	limit := "100"
	if o.Limit > 0 {
		limit = strconv.Itoa(int(o.Limit))
	}
	// the key has the step and limit too, so panels asking the same query differently each get theirs; the page
	// takes the nearest step (snapshot.js)
	steps := strconv.FormatFloat(step, 'f', -1, 64)
	var t *tape
	var err error
	key := "q:" + q + "\n" + steps + "\n" + limit
	if o.Source == "" {
		if _, done := sn.Queries[key]; done {
			return nil
		}
		pq := url.Values{"q": {q}, "from": {strconv.FormatFloat(from, 'f', 3, 64)}, "to": {strconv.FormatFloat(to, 'f', 3, 64)},
			"step": {steps}, "limit": {limit}}
		t, err = c.run(s.getQuery, "GET", "/api/query?"+pq.Encode(), nil)
	} else {
		key = "s:" + o.Source + " " + q + "\n" + steps
		src, name, _ := strings.Cut(o.Source, "/")
		if _, done := sn.Queries[key]; done || !validFeed(o.Source) || src == "*" {
			return nil
		}
		body, _ := json.Marshal(map[string]any{"args": map[string]string{"q": q, "from": strconv.FormatInt(sn.From/1000, 10),
			"to": strconv.FormatInt((sn.To+999)/1000, 10), "step": steps}})
		t, err = c.run(s.feedAction, "POST", "/api/feeds/"+o.Source+"/actions/query", body, "src", src, "name", name, "action", "query")
	}
	if err != nil {
		return err
	}
	if b := bytes.TrimSpace(t.body.Bytes()); t.code == http.StatusOK && json.Valid(b) {
		sn.Queries[key] = answer{Data: b}
	} else {
		sn.Queries[key] = answer{Error: clip(string(b), 300)}
	}
	return nil
}

// record keeps a GET's answer in sn's queries under key, unless one is there; without one (no log store, say) the
// page reads what it has without it.
func (c *capture) record(sn *snapshot, key string, h http.HandlerFunc, target string) error {
	if _, done := sn.Queries[key]; done {
		return nil
	}
	t, err := c.run(h, "GET", target, nil)
	if err != nil {
		return err
	}
	if b := bytes.TrimSpace(t.body.Bytes()); t.code == http.StatusOK && json.Valid(b) {
		sn.Queries[key] = answer{Data: b}
	}
	return nil
}

// A capture runs handlers as the request's user, within the snapshot's budget of bytes.
type capture struct {
	r      *http.Request
	ctx    context.Context
	budget int64
}

// run calls h with a copy of the request (so as its user) for method and target, with path values given as pairs.
func (c *capture) run(h http.HandlerFunc, method, target string, body []byte, pathValues ...string) (*tape, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(c.ctx)
	defer stop()
	req := c.r.Clone(ctx)
	req.Method, req.URL, req.RequestURI = method, u, target
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	for i := 0; i+1 < len(pathValues); i += 2 {
		req.SetPathValue(pathValues[i], pathValues[i+1])
	}
	t := &tape{header: http.Header{}, budget: &c.budget, stop: stop}
	h(t, req)
	if c.budget < 0 {
		return nil, errTooBig
	}
	if c.ctx.Err() != nil {
		return nil, errors.New("the snapshot took over a minute: pick a shorter time range or fewer widgets")
	}
	return t, nil
}

// tape records a response within the budget. Its first Flush ends the request, so an event stream sends what a
// new viewer gets first, then stops.
type tape struct {
	header http.Header
	code   int
	body   bytes.Buffer
	budget *int64
	stop   context.CancelFunc
}

func (t *tape) Header() http.Header { return t.header }

func (t *tape) WriteHeader(code int) {
	if t.code == 0 {
		t.code = code
	}
}

func (t *tape) Write(b []byte) (int, error) {
	t.WriteHeader(http.StatusOK)
	if *t.budget -= int64(len(b)); *t.budget < 0 {
		return 0, errTooBig
	}
	return t.body.Write(b)
}

func (t *tape) Flush() { t.stop() }

// getSnapshot sends a snapshot to anyone with its key.
func (s *Server) getSnapshot(w http.ResponseWriter, r *http.Request) {
	data, _, ok := s.snapshotData(w, r, "data")
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Vary", "Accept-Encoding")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") { // as it's kept
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(data)
		return
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	io.Copy(w, zr)
}

// getSnapshotBackground sends a snapshot's copy of its dashboard's uploaded background.
func (s *Server) getSnapshotBackground(w http.ResponseWriter, r *http.Request) {
	bg, t, ok := s.snapshotData(w, r, "background")
	if !ok {
		return
	}
	if len(bg) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, "", time.Unix(t, 0), bytes.NewReader(bg)) // ranges, for a video; the type is sniffed
}

// snapshotData reads column col ("data" or "background") of the snapshot with r's key, and when it was taken.
func (s *Server) snapshotData(w http.ResponseWriter, r *http.Request, col string) (b []byte, t int64, ok bool) {
	db, err := s.snapshotDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return nil, 0, false
	}
	err = db.QueryRow(`SELECT `+col+`, t FROM _snapshots WHERE key = ? AND (expires = 0 OR expires > ?)`,
		r.PathValue("key"), time.Now().Unix()).Scan(&b, &t)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "no such snapshot: it may have expired or been deleted", http.StatusNotFound)
		return nil, 0, false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return nil, 0, false
	}
	return b, t, true
}

// listSnapshots lists a dashboard's snapshots, newest first, for those who may change it.
func (s *Server) listSnapshots(w http.ResponseWriter, r *http.Request) {
	d, u := s.editable(w, r)
	if d == nil {
		return
	}
	db, err := s.snapshotDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	rows, err := db.Query(`SELECT id, key, t, expires, "user", name, range_from, range_to, size FROM _snapshots WHERE slug = ? ORDER BY id DESC`, d.Slug)
	if err != nil {
		httpError(w, err)
		return
	}
	defer rows.Close()
	type item struct {
		ID      int64  `json:"id"`
		Key     string `json:"key,omitempty"` // only for its maker and admins
		Created int64  `json:"created"`
		Expires int64  `json:"expires"`
		By      string `json:"by"`
		Name    string `json:"name"`
		From    int64  `json:"from"`
		To      int64  `json:"to"`
		Size    int64  `json:"size"`
	}
	name, _ := s.who(r)
	out := []item{}
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.ID, &it.Key, &it.Created, &it.Expires, &it.By, &it.Name, &it.From, &it.To, &it.Size); err != nil {
			httpError(w, err)
			return
		}
		if it.By != name && !u.Admin {
			it.Key = ""
		}
		out = append(out, it)
	}
	writeJSON(w, out)
}

// deleteSnapshot deletes one of a dashboard's snapshots: its link stops working.
func (s *Server) deleteSnapshot(w http.ResponseWriter, r *http.Request) {
	d, _ := s.editable(w, r)
	if d == nil {
		return
	}
	db, err := s.snapshotDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	res, err := db.Exec(`DELETE FROM _snapshots WHERE id = ? AND slug = ?`, id, d.Slug)
	if err == nil {
		if n, _ := res.RowsAffected(); n == 0 {
			err = errNotFound
		}
	}
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// dropSnapshots deletes a deleted dashboard's snapshots.
func (s *Server) dropSnapshots(slug string) {
	if db, err := s.snapshotDB(); err == nil {
		db.Exec(`DELETE FROM _snapshots WHERE slug = ?`, slug)
	}
}
