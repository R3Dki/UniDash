package unidash

// Annotations are events marked on time charts: a deploy, a reboot, a rule firing, a note. They
// live in the log database's _annotations table (so backups carry them; with -db, in PostgreSQL), created on first use:
// t and end are unix nanoseconds there, milliseconds in the API, as in JavaScript.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

type annotation struct {
	ID        int64    `json:"id"`
	Time      int64    `json:"time"`          // unix milliseconds
	End       int64    `json:"end,omitempty"` // for a range; 0 for a moment
	Text      string   `json:"text"`
	Tags      []string `json:"tags"`
	Dashboard string   `json:"dashboard,omitempty"` // only on that dashboard; "" everywhere
	Feed      string   `json:"feed,omitempty"`      // about that feed: only who may read it sees it
	User      string   `json:"user,omitempty"`      // who added it; "" for the server itself
	Tone      string   `json:"tone,omitempty"`      // accent, good, warn, bad, neutral or off
	Org       int      `json:"-"`                   // its organization (orgs.go); NULL in the table is 1
}

const annotationSchema = `
CREATE TABLE IF NOT EXISTS _annotations (id INTEGER PRIMARY KEY, t INTEGER NOT NULL, "end" INTEGER, text TEXT NOT NULL,
	tags TEXT NOT NULL, dashboard TEXT, feed TEXT, "user" TEXT, tone TEXT, org INTEGER);
CREATE INDEX IF NOT EXISTS _annotations_t ON _annotations (t);
`

var annotationTones = []string{"", "accent", "good", "warn", "bad", "neutral", "off"}

// annotatedDB is the log database whose _annotations table is known to exist; a restore opens a new one.
var annotatedDB atomic.Pointer[logDB]

// annotatedPG is the PostgreSQL database whose _annotations table is known to have its org column.
var annotatedPG atomic.Pointer[sql.DB]

// annotationDB returns the log database with its _annotations table, or nil if it isn't open.
func (s *Server) annotationDB() (*sqlDB, error) {
	if s.pg != nil {
		db := &sqlDB{DB: s.pg, pg: true}
		if annotatedPG.Load() != s.pg { // tables from before organizations lack it
			if _, err := db.Exec(`ALTER TABLE _annotations ADD COLUMN IF NOT EXISTS org INTEGER`); err != nil {
				return nil, err
			}
			annotatedPG.Store(s.pg)
		}
		return db, nil
	}
	db := s.hub.db.Load()
	if db == nil {
		return nil, errors.New("the log database isn't open")
	}
	if annotatedDB.Load() != db {
		if _, err := db.sql.Exec(annotationSchema); err != nil {
			return nil, err
		}
		var n int
		db.sql.QueryRow("SELECT count(*) FROM pragma_table_info('_annotations') WHERE name = 'org'").Scan(&n)
		if n == 0 { // a table from before organizations
			if _, err := db.sql.Exec("ALTER TABLE _annotations ADD COLUMN org INTEGER"); err != nil {
				return nil, err
			}
		}
		annotatedDB.Store(db)
	}
	return &sqlDB{DB: db.sql}, nil
}

// addAnnotation checks and saves one, returning its id. Rule steps can call it too.
func (s *Server) addAnnotation(a annotation) (int64, error) {
	a.Text = strings.TrimSpace(a.Text)
	switch {
	case a.Text == "" || len(a.Text) > 2048 || !utf8.ValidString(a.Text):
		return 0, errors.New("text is 1 to 2048 bytes")
	case len(a.Tags) > 10:
		return 0, errors.New("at most 10 tags")
	case a.Time <= 0 || a.End != 0 && a.End < a.Time:
		return 0, errors.New("time is a time, and end (if any) not before it")
	case !slices.Contains(annotationTones, a.Tone):
		return 0, errors.New("tone is accent, good, warn, bad, neutral or off")
	case len(a.Feed) > 256 || len(a.Dashboard) > 256 || len(a.User) > 256:
		return 0, errors.New("feed or dashboard too long")
	}
	for _, t := range a.Tags {
		if t == "" || len(t) > 64 || strings.ContainsAny(t, ",\n") || !utf8.ValidString(t) {
			return 0, errors.New("tags are 1 to 64 bytes, without commas")
		}
	}
	db, err := s.annotationDB()
	if err != nil {
		return 0, err
	}
	tags, _ := json.Marshal(append([]string{}, a.Tags...)) // [] rather than null
	var id int64
	err = db.QueryRow(`INSERT INTO _annotations (t, "end", text, tags, dashboard, feed, "user", tone, org)
		VALUES (?, ?, ?, ?, nullif(?, ''), nullif(?, ''), nullif(?, ''), nullif(?, ''), ?) RETURNING id`,
		a.Time*1e6, sql.NullInt64{Int64: a.End * 1e6, Valid: a.End != 0}, a.Text, string(tags), a.Dashboard, a.Feed, a.User, a.Tone, orgID(a.Org)).Scan(&id)
	return id, err
}

// annotationTime reads a time from JSON: unix seconds, milliseconds or nanoseconds, or RFC 3339; as milliseconds.
func annotationTime(raw json.RawMessage, def int64) (int64, bool) {
	v := strings.Trim(string(raw), `"`)
	if v == "" || v == "null" {
		return def, true
	}
	ns, ok := parseLogTime(v)
	return ns / 1e6, ok
}

// getAnnotations lists the annotations between from and to (a range counts if it overlaps) that r
// may see: all tags given, on the dashboard given or everywhere, about the feed given or none.
func (s *Server) getAnnotations(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	internal, _ := s.bearer(r)
	if u == nil && !internal {
		http.Error(w, "log in to see annotations", http.StatusUnauthorized)
		return
	}
	from, to, ok := queryWindow(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	feed, board := q.Get("feed"), q.Get("dashboard")
	if feed != "" && !s.allowed(r, feed, "") {
		http.Error(w, "not allowed", http.StatusForbidden)
		return
	}
	db, err := s.annotationDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	each := "json_each(tags)"
	if db.pg {
		each = "jsonb_array_elements_text(tags::jsonb)"
	}
	where := `t <= ?1 AND coalesce("end", t) >= ?2 AND (?3 = '' OR dashboard = ?3 OR dashboard IS NULL) AND (?4 = '' OR feed = ?4 OR feed IS NULL)
		AND (?5 = 0 OR coalesce(org, 1) = ?5)` // its organization's (orgs.go)
	args := []any{to, from, board, feed, s.orgOf(r)}
	for _, tag := range strings.Split(q.Get("tags"), ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			args = append(args, tag)
			where += " AND EXISTS (SELECT 1 FROM " + each + " WHERE value = ?" + strconv.Itoa(len(args)) + ")"
		}
	}
	// shortcut: the newest 5000 in the range, filtered by access afterwards; page if charts ever need more.
	rows, err := db.Query(`SELECT id, t / 1000000, coalesce("end", 0) / 1000000, text, tags, coalesce(dashboard, ''),
		coalesce(feed, ''), coalesce("user", ''), coalesce(tone, '') FROM _annotations WHERE `+where+` ORDER BY t DESC, id DESC LIMIT 5000`, args...)
	if err != nil {
		httpError(w, err)
		return
	}
	defer rows.Close()
	seen := map[string]bool{}
	may := func(key string, check func() bool) bool {
		ok, known := seen[key]
		if !known {
			ok = check()
			seen[key] = ok
		}
		return ok
	}
	out := []annotation{}
	for rows.Next() {
		var a annotation
		var tags string
		if err := rows.Scan(&a.ID, &a.Time, &a.End, &a.Text, &tags, &a.Dashboard, &a.Feed, &a.User, &a.Tone); err != nil {
			continue
		}
		if a.Feed != "" && !may("f"+a.Feed, func() bool { return s.allowed(r, a.Feed, "") }) ||
			a.Dashboard != "" && !may("d"+a.Dashboard, func() bool { return internal || s.seesBoard(name, u, a.Dashboard) }) {
			continue
		}
		json.Unmarshal([]byte(tags), &a.Tags)
		out = append(out, a)
	}
	slices.Reverse(out)
	writeJSON(w, out)
}

// seesBoard says whether the user may see a dashboard: its own access, or it's public.
func (s *Server) seesBoard(name string, u *User, slug string) (ok bool) {
	s.st.view(func(st *State) {
		d := st.Dashboards[slug]
		ok = d != nil && (d.Public || u.access(name, d) != "") || d == nil && u != nil && u.Admin
	})
	return ok
}

// postAnnotation adds one: {"time", "end", "text", "tags", "dashboard", "feed", "tone"}, time
// defaulting to now. Anyone logged in (or a token of full access) may; on a dashboard, only who may
// edit it; about a feed, only who may read it.
func (s *Server) postAnnotation(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	internal, _ := s.bearer(r)
	if u == nil && !internal {
		http.Error(w, "log in to add annotations", http.StatusUnauthorized)
		return
	}
	var in struct {
		Time, End       json.RawMessage
		Text            string
		Tags            []string
		Dashboard, Feed string
		Tone            string
	}
	if !readJSON(w, r, &in) {
		return
	}
	t, ok1 := annotationTime(in.Time, time.Now().UnixMilli())
	end, ok2 := annotationTime(in.End, 0)
	if !ok1 || !ok2 {
		http.Error(w, "time and end are unix seconds, milliseconds, nanoseconds or RFC 3339 times", http.StatusBadRequest)
		return
	}
	if in.Feed != "" && !s.allowed(r, in.Feed, "") {
		http.Error(w, "not allowed to annotate that feed", http.StatusForbidden)
		return
	}
	org := max(s.orgOf(r), 1)
	if in.Dashboard != "" {
		var d *Dashboard
		s.st.view(func(st *State) { d = st.Dashboards[in.Dashboard] })
		switch {
		case d == nil || orgID(d.Org) != org:
			http.Error(w, "no such dashboard", http.StatusNotFound)
			return
		case !internal && u.access(name, d) != "edit":
			http.Error(w, "only who may edit the dashboard may annotate it", http.StatusForbidden)
			return
		}
	}
	id, err := s.addAnnotation(annotation{Time: t, End: end, Text: in.Text, Tags: in.Tags, Dashboard: in.Dashboard,
		Feed: in.Feed, User: name, Tone: in.Tone, Org: org})
	if err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, map[string]int64{"id": id})
}

// deleteAnnotation removes one: its author's or, for anyone's, an admin's.
func (s *Server) deleteAnnotation(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	internal, _ := s.bearer(r)
	if u == nil && !internal {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "no such annotation", http.StatusNotFound)
		return
	}
	db, err := s.annotationDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	var by string
	var org int
	if db.QueryRow(`SELECT coalesce("user", ''), coalesce(org, 1) FROM _annotations WHERE id = ?`, id).Scan(&by, &org) != nil || !sameOrg(s.orgOf(r), org) {
		http.Error(w, "no such annotation", http.StatusNotFound)
		return
	}
	if !internal && !u.Admin && (by == "" || by != name) {
		http.Error(w, "only its author or an admin may delete it", http.StatusForbidden)
		return
	}
	if _, err := db.Exec("DELETE FROM _annotations WHERE id = ?", id); err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// pruneAnnotations deletes annotations that ended longer ago than the history's Delete setting of their
// organization (its own, else the server's), at now (unix seconds). The history loop calls it while compacting.
func (s *Server) pruneAnnotations(now int64) {
	if s.hub.db.Load() == nil {
		return
	}
	server := s.historySettings().Delete
	own := map[int]int64{}
	s.st.view(func(st *State) {
		for _, id := range orgIDs(st) {
			if h := ownHistory(st, id); h != nil {
				own[id] = h.Delete
			}
		}
	})
	db, err := s.annotationDB()
	if err != nil {
		log.Printf("annotations: %v", err)
		return
	}
	rest, args := "", []any{}
	for id, del := range own {
		rest += "," + strconv.Itoa(id) // the others follow the server's
		if del > 0 {
			if _, err := db.Exec(`DELETE FROM _annotations WHERE coalesce(org, 1) = ? AND coalesce("end", t) < ?`, id, (now-del)*1e9); err != nil {
				log.Printf("annotations: %v", err)
			}
		}
	}
	if server <= 0 {
		return
	}
	q := `DELETE FROM _annotations WHERE coalesce("end", t) < ?`
	args = append(args, (now-server)*1e9)
	if rest != "" {
		q += " AND coalesce(org, 1) NOT IN (" + rest[1:] + ")"
	}
	if _, err := db.Exec(q, args...); err != nil {
		log.Printf("annotations: %v", err)
	}
}
