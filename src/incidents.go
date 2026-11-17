package unidash

// Incidents (the Incidents page /incidents, docs/incidents.md): something going wrong that people work on together.
// One is opened by hand (the page, the API), by a scheduler rule's incident step, or from an alert (its Incident
// button). It has a title, a severity, a status (investigating, identified, monitoring, resolved), roles (commander
// and any others, each a user) and a timeline: notes, changes of status, roles and severity, pages, and the alerts that
// joined it, whose later firings and resolutions join it too while it's open (joinAlerts reads their scheduler's
// messages). The annotations in its time and the buttons pressed meanwhile (the audit log) are added when it's read.
// Resolving it closes it and writes an annotation over its time; its summary is Markdown, for a postmortem. Each
// organization has its own. They live in the log database's _incidents table (with -db, in PostgreSQL, so a cluster
// shares them; backups carry them), each row its organization, start, end and the incident as JSON.

import (
	"bytes"
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// An Incident is a row of _incidents; its id and organization are the row's.
type Incident struct {
	ID         int               `json:"id"`
	Title      string            `json:"title"`
	Severity   string            `json:"severity"`         // critical, major or minor
	Status     string            `json:"status"`           // investigating, identified, monitoring or resolved
	Roles      map[string]string `json:"roles,omitempty"`  // role → user: commander, and any others
	Start      int64             `json:"start"`            // unix milliseconds
	End        int64             `json:"end,omitempty"`    // when it was resolved; 0 while open
	By         string            `json:"by,omitempty"`     // who opened it: a user, or "source <name>" for a rule
	Page       string            `json:"page,omitempty"`   // the escalation chain it paged
	PageID     string            `json:"pageId,omitempty"` // that page (oncall.go), resolved with the incident
	Summary    string            `json:"summary,omitempty"`
	Alerts     map[string]string `json:"alerts,omitempty"` // "<source>/<rule> <labels>" of alerts that joined → "<state> <since ms>" as last seen
	Timeline   []IncidentEvent   `json:"timeline"`
	Annotation int64             `json:"annotation,omitempty"` // the one resolving it wrote
	Org        int               `json:"org,omitempty"`        // 0 = 1
}

// An IncidentEvent is a line of an incident's timeline.
type IncidentEvent struct {
	T      int64             `json:"t"`    // unix milliseconds
	Kind   string            `json:"kind"` // opened, note, status, severity, role, title, summary, alert, page; read: annotation, action
	By     string            `json:"by,omitempty"`
	Text   string            `json:"text"`
	Labels map[string]string `json:"labels,omitempty"` // alert: its series' labels
	State  string            `json:"state,omitempty"`  // alert: firing or resolved
}

var (
	incidentStatuses   = []string{"investigating", "identified", "monitoring", "resolved"}
	incidentSeverities = []string{"critical", "major", "minor"}
	roleRe             = regexp.MustCompile(`^[a-z][a-z0-9 -]{0,39}$`)
)

// maxTimeline is the most events an incident keeps; past it, its oldest alert events make room.
const maxTimeline = 2000

// clone copies an incident to change: the state's are replaced, never changed in place.
func (inc *Incident) clone() *Incident {
	n := *inc
	n.Roles, n.Alerts, n.Timeline = maps.Clone(inc.Roles), maps.Clone(inc.Alerts), slices.Clone(inc.Timeline)
	return &n
}

// add puts an event on the timeline, making room by dropping the oldest alert event; false if it's full of others.
func (inc *Incident) add(ev IncidentEvent) bool {
	if len(inc.Timeline) >= maxTimeline {
		i := slices.IndexFunc(inc.Timeline, func(e IncidentEvent) bool { return e.Kind == "alert" })
		if i < 0 {
			return false
		}
		inc.Timeline = slices.Delete(inc.Timeline, i, i+1)
	}
	inc.Timeline = append(inc.Timeline, ev)
	return true
}

var errTimelineFull = errors.New("the timeline is full: open a follow-up incident")

// incidentText checks a text from the API: trimmed, up to n bytes, UTF-8.
func incidentText(v, what string, n int) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > n || !utf8.ValidString(v) {
		return "", fmt.Errorf("%s: 1 to %d characters", what, n)
	}
	return v, nil
}

// incidentActor is who a request acts as on incidents: a user, or a server source (a rule's incident step).
func (s *Server) incidentActor(r *http.Request) (string, bool) {
	if src := s.sourceOf(r); src != "" {
		return "source " + src, true
	}
	name, u := s.who(r)
	return name, u != nil
}

// alertKey names an alert of a scheduler source: its rule and series' labels.
func alertKey(source, rule string, labels map[string]string) string {
	return source + "/" + rule + " " + labelsText(labels)
}

// ---- the table

const incidentSchema = `CREATE TABLE IF NOT EXISTS _incidents (id INTEGER PRIMARY KEY, org INTEGER NOT NULL, start INTEGER NOT NULL,
	"end" INTEGER NOT NULL, doc TEXT NOT NULL, akey TEXT);
CREATE INDEX IF NOT EXISTS _incidents_open ON _incidents (org, "end");
`

// incidentAlertIndex lets one open incident at most have an alert (akey, the alert that opened it) in an
// organization, so instances taking the same alert at once open one between them: the others join it. It's made
// after the akey column, which tables from before it lack.
const incidentAlertIndex = `CREATE UNIQUE INDEX IF NOT EXISTS _incidents_alert ON _incidents (org, akey) WHERE "end" = 0 AND akey IS NOT NULL`

// incidentsDB and incidentsPG are the databases whose _incidents table is known to exist, with the state's incidents
// moved into it; a restore opens a new log database.
var (
	incidentsDB atomic.Pointer[logDB]
	incidentsPG atomic.Pointer[sql.DB]
)

// incidentDB returns the database incidents are kept in.
func (s *Server) incidentDB() (*sqlDB, error) {
	if s.pg != nil { // its table is made with the others (pgstate.go)
		db := &sqlDB{DB: s.pg, pg: true}
		if incidentsPG.Load() != s.pg {
			if _, err := db.Exec(`ALTER TABLE _incidents ADD COLUMN IF NOT EXISTS akey TEXT`); err != nil {
				return nil, err
			}
			if _, err := db.Exec(incidentAlertIndex); err != nil {
				return nil, err
			}
			if err := s.moveIncidents(db); err != nil {
				return nil, err
			}
			incidentsPG.Store(s.pg)
		}
		return db, nil
	}
	ldb := s.hub.db.Load()
	if ldb == nil {
		return nil, errors.New("the log database isn't open, so there are no incidents")
	}
	db := &sqlDB{DB: ldb.sql}
	if incidentsDB.Load() != ldb {
		if _, err := ldb.sql.Exec(incidentSchema); err != nil {
			return nil, err
		}
		var n int
		ldb.sql.QueryRow("SELECT count(*) FROM pragma_table_info('_incidents') WHERE name = 'akey'").Scan(&n)
		if n == 0 { // a table from before it
			if _, err := ldb.sql.Exec("ALTER TABLE _incidents ADD COLUMN akey TEXT"); err != nil {
				return nil, err
			}
		}
		if _, err := ldb.sql.Exec(incidentAlertIndex); err != nil {
			return nil, err
		}
		if err := s.moveIncidents(db); err != nil {
			return nil, err
		}
		incidentsDB.Store(ldb)
	}
	return db, nil
}

// moveIncidents moves the incidents the state still has, from before they had a table, into db, with their ids.
func (s *Server) moveIncidents(db *sqlDB) error {
	var old map[string]*Incident
	s.st.view(func(st *State) { old = maps.Clone(st.Incidents) })
	if len(old) == 0 {
		return nil
	}
	for _, inc := range old {
		var akey any // the alert it opened with: in the state, each had one at most
		for k := range inc.Alerts {
			akey = k
		}
		if _, err := db.Exec(`INSERT INTO _incidents (id, org, start, "end", akey, doc) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			inc.ID, orgID(inc.Org), inc.Start, inc.End, akey, incidentDoc(inc)); err != nil {
			return err
		}
	}
	if db.pg { // ids made later go on after the moved ones
		if _, err := db.Exec(`SELECT setval(pg_get_serial_sequence('unidash_incidents', 'id'), max(id)) FROM _incidents`); err != nil {
			return err
		}
	}
	log.Printf("incidents: moved %d from the state into the database", len(old))
	return s.st.update(func(st *State) error {
		for k := range old {
			delete(st.Incidents, k)
		}
		if len(st.Incidents) == 0 {
			st.Incidents = nil
		}
		return nil
	})
}

// incidentDoc is an incident as its row keeps it: JSON, with <, > and & as they are, for searching.
func incidentDoc(inc *Incident) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(inc)
	return strings.TrimSpace(b.String())
}

// readIncidents reads the incidents of rows matching where (on the table's columns), in its order.
func readIncidents(db *sqlDB, where string, args ...any) ([]*Incident, error) {
	rows, err := db.Query(`SELECT id, org, doc FROM _incidents WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Incident
	for rows.Next() {
		var id, org int
		var doc string
		if err := rows.Scan(&id, &org, &doc); err != nil {
			return nil, err
		}
		inc := &Incident{}
		if json.Unmarshal([]byte(doc), inc) == nil {
			inc.ID, inc.Org = id, orgTag(org)
			out = append(out, inc)
		}
	}
	return out, rows.Err()
}

// loadIncident reads one incident of an organization; errNotFound if there's none.
func (s *Server) loadIncident(org, id int) (*Incident, error) {
	db, err := s.incidentDB()
	if err != nil {
		return nil, err
	}
	list, err := readIncidents(db, "id = ? AND org = ?", id, org)
	if err == nil && len(list) == 0 {
		err = errNotFound
	}
	if err != nil {
		return nil, err
	}
	return list[0], nil
}

// ---- API

func (s *Server) incidentRoutes(mux *http.ServeMux, page http.HandlerFunc) {
	member := func(*User) bool { return true }
	mux.HandleFunc("GET /incidents", page)
	mux.HandleFunc("GET /incidents/{id}", page)
	mux.HandleFunc("GET /api/incidents", s.need(member, s.listIncidents))
	mux.HandleFunc("POST /api/incidents", s.postIncident) // users, and sources' incident steps
	mux.HandleFunc("GET /api/incidents/{id}", s.need(member, s.getIncident))
	mux.HandleFunc("PUT /api/incidents/{id}", s.need(member, s.putIncident))
	mux.HandleFunc("DELETE /api/incidents/{id}", s.admin(s.deleteIncident))
	mux.HandleFunc("POST /api/incidents/{id}/notes", s.need(member, s.postIncidentNote))
	mux.HandleFunc("POST /api/incidents/{id}/page", s.need(member, s.postIncidentPage))
	mux.HandleFunc("GET /api/incidents/{id}/summary", s.need(member, s.incidentSummary))
}

// incidentItem is an incident on the list: without its timeline.
type incidentItem struct {
	*Incident
	Timeline []IncidentEvent `json:"timeline,omitempty"`
	Events   int             `json:"events"`
	Alerts   int             `json:"alerts"`
}

// listIncidents lists the organization's incidents, open ones first, then the newest: status=open or closed,
// q (words in the title, summary or notes), limit (default 100).
func (s *Server) listIncidents(w http.ResponseWriter, r *http.Request) {
	org, q := max(s.orgOf(r), 1), r.URL.Query()
	status, words := q.Get("status"), strings.Fields(strings.ToLower(q.Get("q")))
	limit, err := strconv.Atoi(cmp.Or(q.Get("limit"), "100"))
	if err != nil || limit < 1 || limit > 10000 {
		http.Error(w, "limit is 1 to 10000", http.StatusBadRequest)
		return
	}
	db, err := s.incidentDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	where, args := "org = ?", []any{org}
	switch status {
	case "open":
		where += ` AND "end" = 0`
	case "closed":
		where += ` AND "end" <> 0`
	}
	for _, w := range words {
		if isASCII(w) { // rows without the word go at once; SQLite lowers only ASCII
			where, args = where+" AND lower(doc) LIKE ?", append(args, "%"+w+"%")
		}
	}
	where += ` ORDER BY ("end" = 0) DESC, start DESC, id DESC`
	if len(words) == 0 {
		where, args = where+" LIMIT ?", append(args, limit)
	}
	list, err := readIncidents(db, where, args...)
	if err != nil {
		httpError(w, err)
		return
	}
	out := []incidentItem{}
	for _, inc := range list {
		text := strings.ToLower(inc.Title + "\n" + inc.Summary)
		for _, e := range inc.Timeline {
			if e.Kind == "note" {
				text += "\n" + strings.ToLower(e.Text)
			}
		}
		if len(out) < limit && !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) }) {
			out = append(out, incidentItem{Incident: inc, Events: len(inc.Timeline), Alerts: len(inc.Alerts)})
		}
	}
	writeJSON(w, out)
}

// postIncident opens an incident: {title, severity, page, commander, text, alert: {source, rule, name, labels, value,
// state}}. An alert that joined an open incident joins it again instead ({"id", "joined": true}). A source's
// incident step sends its alert, its source being the source.
func (s *Server) postIncident(w http.ResponseWriter, r *http.Request) {
	by, ok := s.incidentActor(r)
	if !ok {
		http.Error(w, "log in to open incidents", http.StatusUnauthorized)
		return
	}
	var in struct {
		Title, Severity, Page, Commander, Text string
		Alert                                  *struct {
			Source, Rule, Name, State string
			Labels                    map[string]string
			Value                     *float64
		}
	}
	if !readJSON(w, r, &in) {
		return
	}
	org := max(s.orgOf(r), 1)
	key := ""
	if a := in.Alert; a != nil {
		if src := s.sourceOf(r); src != "" {
			a.Source = src
		}
		in.Title = cmp.Or(strings.TrimSpace(in.Title), a.Name, a.Rule)
		switch {
		case !nameRe.MatchString(a.Source) || !idRuleRe.MatchString(a.Rule):
			http.Error(w, "alert: give its scheduler source and rule", http.StatusBadRequest)
			return
		case len(a.Labels) > 50 || len(labelsText(a.Labels)) > 4096:
			http.Error(w, "alert: too many labels", http.StatusBadRequest)
			return
		}
		key = alertKey(a.Source, a.Rule, a.Labels)
	}
	title, err := incidentText(in.Title, "title", 200)
	in.Severity = cmp.Or(in.Severity, "critical")
	switch {
	case err != nil:
	case !slices.Contains(incidentSeverities, in.Severity):
		err = errors.New("severity is critical, major or minor")
	case in.Page != "" && !nameRe.MatchString(in.Page):
		err = errors.New(`page is an escalation chain's name, like "platform"`)
	case in.Text != "":
		in.Text, err = incidentText(in.Text, "text", 5000)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if in.Page != "" && !s.mayPage(r) { // oncall.go
		http.Error(w, "you may not page escalation chains", http.StatusForbidden)
		return
	}
	db, err := s.incidentDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	s.st.view(func(st *State) {
		if key != "" {
			if src := st.Instances[in.Alert.Source]; src == nil || src.Module != "scheduler" || orgID(src.Org) != org {
				err = fmt.Errorf("alert: there's no scheduler source %s", in.Alert.Source)
			}
		}
		if in.Commander != "" && (st.Users[in.Commander] == nil || !isMember(st.Users[in.Commander], org)) {
			err = fmt.Errorf("commander: there's no user %s here", in.Commander)
		}
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	now := time.Now().UnixMilli()
	inc := &Incident{Title: title, Severity: in.Severity, Status: "investigating", Start: now, By: by, Page: in.Page, Org: orgTag(org)}
	inc.add(IncidentEvent{T: now, Kind: "opened", By: by, Text: "Opened, " + in.Severity})
	if in.Commander != "" {
		inc.Roles = map[string]string{"commander": in.Commander}
		inc.add(IncidentEvent{T: now, Kind: "role", By: by, Text: in.Commander + " is commander"})
	}
	if key != "" {
		a := in.Alert
		inc.Alerts = map[string]string{key: cmp.Or(a.State, "firing")} // the since is filled in when it's next seen
		text := cmp.Or(a.Name, a.Rule) + " " + cmp.Or(a.State, "firing") + ": " + labelsText(a.Labels)
		if a.Value != nil {
			text += " = " + strconv.FormatFloat(*a.Value, 'g', 4, 64)
		}
		inc.add(IncidentEvent{T: now, Kind: "alert", Text: text, Labels: a.Labels, State: cmp.Or(a.State, "firing")})
	}
	if in.Text != "" {
		inc.add(IncidentEvent{T: now, Kind: "note", By: by, Text: in.Text})
	}
	// The unique index on open incidents' alerts decides between instances taking the same alert at once: the one
	// whose row goes in opens it, the others join it. Its later firings join it by themselves (joinAlerts).
	var akey any
	if key != "" {
		akey = key
	}
	joined := key != "" && db.QueryRow(`SELECT id FROM _incidents WHERE org = ? AND akey = ? AND "end" = 0`, org, key).Scan(&inc.ID) == nil
	if !joined { // a conflicting insert takes an id from PostgreSQL's sequence all the same: ids can skip
		err = db.QueryRow(`INSERT INTO _incidents (org, start, "end", akey, doc) VALUES (?, ?, 0, ?, ?)
			ON CONFLICT (org, akey) WHERE "end" = 0 AND akey IS NOT NULL DO NOTHING RETURNING id`, org, now, akey, incidentDoc(inc)).Scan(&inc.ID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		joined = true
		err = db.QueryRow(`SELECT id FROM _incidents WHERE org = ? AND akey = ? AND "end" = 0`, org, key).Scan(&inc.ID)
	}
	if err != nil {
		httpError(w, err)
		return
	}
	if !joined && inc.Page != "" {
		s.pageIncident(org, inc.ID, inc.Page, by)
	}
	writeJSON(w, map[string]any{"id": inc.ID, "joined": joined})
}

// changeIncident changes the organization's incident id with fn, one change at a time: in a transaction that, in
// PostgreSQL, holds its row, and on this instance under a lock.
func (s *Server) changeIncident(org, id int, fn func(inc *Incident) error) (*Incident, error) {
	db, err := s.incidentDB()
	if err != nil {
		return nil, err
	}
	s.slo.incMu.Lock()
	defer s.slo.incMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	lock := ""
	if db.pg {
		lock = " FOR UPDATE"
	}
	var doc string
	if err := tx.QueryRow(db.q(`SELECT doc FROM _incidents WHERE id = ? AND org = ?`+lock), id, orgID(org)).Scan(&doc); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = errNotFound
		}
		return nil, err
	}
	inc := &Incident{}
	if err := json.Unmarshal([]byte(doc), inc); err != nil {
		return nil, err
	}
	inc.ID, inc.Org = id, orgTag(orgID(org))
	if err := fn(inc); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(db.q(`UPDATE _incidents SET start = ?, "end" = ?, doc = ? WHERE id = ?`), inc.Start, inc.End, incidentDoc(inc), id); err != nil {
		if inc.End == 0 && strings.Contains(strings.ToLower(err.Error()), "unique") { // opened again: _incidents_alert
			return nil, errors.New("another open incident has the alert this one opened with: resolve that one first")
		}
		return nil, err
	}
	return inc, tx.Commit()
}

// incidentOf reads the {id} of a request's path.
func incidentOf(w http.ResponseWriter, r *http.Request) (int, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 1 {
		http.Error(w, "no such incident", http.StatusNotFound)
	}
	return id, err == nil && id >= 1
}

// putIncident changes what's given of {title, severity, status, summary, roles: {role: user or "" to clear}}, each
// change going on the timeline. Status resolved closes it, with an annotation over its time; another status opens it
// again.
func (s *Server) putIncident(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentOf(w, r)
	if !ok {
		return
	}
	var in struct {
		Title, Severity, Status, Summary *string
		Roles                            map[string]string
	}
	if !readJSON(w, r, &in) {
		return
	}
	by, _ := s.who(r)
	org, now := max(s.orgOf(r), 1), time.Now().UnixMilli()
	var dropNote int64
	var users map[string]*User
	s.st.view(func(st *State) { users = maps.Clone(st.Users) })
	inc, err := s.changeIncident(org, id, func(inc *Incident) error {
		full := false
		ev := func(kind, text string) {
			full = !inc.add(IncidentEvent{T: now, Kind: kind, By: by, Text: text}) || full
		}
		if in.Title != nil && strings.TrimSpace(*in.Title) != inc.Title {
			var err error
			if inc.Title, err = incidentText(*in.Title, "title", 200); err != nil {
				return err
			}
			ev("title", "Renamed to "+inc.Title)
		}
		if in.Severity != nil && *in.Severity != inc.Severity {
			if !slices.Contains(incidentSeverities, *in.Severity) {
				return errors.New("severity is critical, major or minor")
			}
			inc.Severity = *in.Severity
			ev("severity", "Severity "+inc.Severity)
		}
		if in.Status != nil && *in.Status != inc.Status {
			if !slices.Contains(incidentStatuses, *in.Status) {
				return errors.New("status is investigating, identified, monitoring or resolved")
			}
			switch {
			case *in.Status == "resolved":
				inc.End = now
				ev("status", "Resolved")
			case inc.Status == "resolved":
				inc.End, dropNote, inc.Annotation = 0, inc.Annotation, 0 // open again: its annotation would show it over
				ev("status", "Opened again, "+*in.Status)
			default:
				ev("status", upper(*in.Status))
			}
			inc.Status = *in.Status
		}
		if in.Summary != nil && strings.TrimSpace(*in.Summary) != inc.Summary {
			if inc.Summary = strings.TrimSpace(*in.Summary); len(inc.Summary) > 20000 || !utf8.ValidString(inc.Summary) {
				return errors.New("the summary is at most 20000 characters")
			}
			ev("summary", "Changed the summary")
		}
		for _, role := range slices.Sorted(maps.Keys(in.Roles)) {
			user := in.Roles[role]
			switch {
			case !roleRe.MatchString(role):
				return errors.New("a role is lowercase letters, digits, spaces and dashes, like commander")
			case user == inc.Roles[role]:
			case user == "":
				ev("role", inc.Roles[role]+" is no longer "+role)
				delete(inc.Roles, role)
			case users[user] == nil || !isMember(users[user], org):
				return fmt.Errorf("%s: there's no user %s here", role, user)
			default:
				if inc.Roles == nil {
					inc.Roles = map[string]string{}
				}
				inc.Roles[role] = user
				ev("role", user+" is "+role)
			}
		}
		if len(inc.Roles) > 20 {
			return errors.New("at most 20 roles")
		}
		if full {
			return errTimelineFull
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	if dropNote != 0 {
		if db, err := s.annotationDB(); err == nil {
			db.Exec("DELETE FROM _annotations WHERE id = ?", dropNote)
		}
	}
	if inc.End != 0 && inc.Annotation == 0 {
		s.annotateIncident(inc, by)
		if inc.PageID != "" {
			s.resolvePage(inc.PageID, by, fmt.Sprintf("incident %d resolved", id)) // escalation stops
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// annotateIncident marks a resolved incident's time on charts, and keeps the annotation's id.
func (s *Server) annotateIncident(inc *Incident, by string) {
	note, err := s.addAnnotation(annotation{Time: inc.Start, End: max(inc.End, inc.Start), Text: fmt.Sprintf("Incident %d: %s (%s)", inc.ID, inc.Title, inc.Severity),
		Tags: []string{"incident"}, User: by, Tone: "bad", Org: orgID(inc.Org)})
	if err != nil {
		return // the log database isn't open: the incident is closed all the same
	}
	s.changeIncident(orgID(inc.Org), inc.ID, func(n *Incident) error {
		n.Annotation = note
		return nil
	})
}

func (s *Server) postIncidentNote(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentOf(w, r)
	if !ok {
		return
	}
	var in struct{ Text string }
	if !readJSON(w, r, &in) {
		return
	}
	text, err := incidentText(in.Text, "text", 5000)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	by, _ := s.who(r)
	_, err = s.changeIncident(max(s.orgOf(r), 1), id, func(inc *Incident) error {
		if !inc.add(IncidentEvent{T: time.Now().UnixMilli(), Kind: "note", By: by, Text: text}) {
			return errTimelineFull
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// postIncidentPage pages an escalation chain about an incident: {"chain": "platform"}.
func (s *Server) postIncidentPage(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentOf(w, r)
	if !ok {
		return
	}
	var in struct{ Chain string }
	if !readJSON(w, r, &in) {
		return
	}
	if !nameRe.MatchString(in.Chain) {
		http.Error(w, `chain is an escalation chain's name, like "platform"`, http.StatusBadRequest)
		return
	}
	if !s.mayPage(r) { // oncall.go
		http.Error(w, "you may not page escalation chains", http.StatusForbidden)
		return
	}
	chain := in.Chain
	by, _ := s.who(r)
	org := max(s.orgOf(r), 1)
	if _, err := s.changeIncident(org, id, func(inc *Incident) error { inc.Page = chain; return nil }); err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, map[string]string{"result": s.pageIncident(org, id, chain, by)})
}

// pageIncident pages an escalation chain about an incident through on-call (oncall.go), and puts what happened on its
// timeline. A chain already paged about it takes the call again.
func (s *Server) pageIncident(org, id int, chain, by string) string {
	inc, err := s.loadIncident(org, id)
	if err != nil {
		return ""
	}
	sev := map[string]string{"critical": "critical", "major": "critical", "minor": "warning"}[inc.Severity]
	pid, err := s.page(org, chain, Page{Title: fmt.Sprintf("Incident %d: %s", id, inc.Title), Severity: sev,
		Link: s.publicBase() + "/incidents/" + strconv.Itoa(id), Key: "incident:" + strconv.Itoa(id)})
	text := "Paged " + chain
	if err != nil {
		text = "Paging " + chain + " failed: " + err.Error()
	}
	s.changeIncident(org, id, func(inc *Incident) error {
		if err == nil {
			inc.PageID = pid
		}
		inc.add(IncidentEvent{T: time.Now().UnixMilli(), Kind: "page", By: by, Text: clip(text, 1000)})
		return nil
	})
	return text
}

func (s *Server) deleteIncident(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentOf(w, r)
	if !ok {
		return
	}
	org := max(s.orgOf(r), 1)
	inc, err := s.loadIncident(org, id)
	if err == nil {
		var db *sqlDB
		if db, err = s.incidentDB(); err == nil {
			_, err = db.Exec("DELETE FROM _incidents WHERE id = ? AND org = ?", id, org)
		}
	}
	if err != nil {
		httpError(w, err)
		return
	}
	if db, err := s.annotationDB(); err == nil && inc.Annotation != 0 {
		db.Exec("DELETE FROM _annotations WHERE id = ?", inc.Annotation)
	}
	w.WriteHeader(http.StatusNoContent)
}

// incidentView is an incident as shown: its timeline with the annotations and actions of its time, and its page.
type incidentView struct {
	*Incident
	Paged *Page `json:"paged,omitempty"` // state, ackBy, people (who it notified)…
}

// readIncident gives the organization's incident id as r may see it, nil if there's none.
func (s *Server) readIncident(r *http.Request, id int) *incidentView {
	inc, err := s.loadIncident(max(s.orgOf(r), 1), id)
	if err != nil {
		return nil
	}
	v := &incidentView{Incident: inc.clone()}
	to := cmp.Or(inc.End, time.Now().UnixMilli())
	v.Timeline = append(v.Timeline, s.incidentNotes(r, inc, to)...)
	v.Timeline = append(v.Timeline, s.incidentActions(r, inc, to)...)
	slices.SortStableFunc(v.Timeline, func(a, b IncidentEvent) int { return cmp.Compare(a.T, b.T) })
	if inc.PageID != "" {
		v.Paged = s.pageOf(inc.PageID)
	}
	return v
}

// incidentNotes are the annotations in an incident's time that r may see, but its own.
func (s *Server) incidentNotes(r *http.Request, inc *Incident, to int64) (out []IncidentEvent) {
	db, err := s.annotationDB()
	if err != nil {
		return nil
	}
	rows, err := db.Query(`SELECT id, t / 1000000, text, coalesce(dashboard, ''), coalesce(feed, ''), coalesce("user", '') FROM _annotations
		WHERE coalesce(org, 1) = ? AND t <= ? AND coalesce("end", t) >= ? ORDER BY t LIMIT 500`, orgID(inc.Org), to*1e6, inc.Start*1e6)
	if err != nil {
		return nil
	}
	defer rows.Close()
	name, u := s.who(r)
	for rows.Next() {
		var id int64
		var e IncidentEvent
		var board, feed string
		if rows.Scan(&id, &e.T, &e.Text, &board, &feed, &e.By) != nil || id == inc.Annotation ||
			feed != "" && !s.allowed(r, feed, "") || board != "" && !s.seesBoard(name, u, board) {
			continue
		}
		e.Kind = "annotation"
		out = append(out, e)
	}
	return out
}

// incidentActions are the buttons pressed in an incident's time, from the audit log, on feeds r may read.
func (s *Server) incidentActions(r *http.Request, inc *Incident, to int64) (out []IncidentEvent) {
	for _, e := range s.auditEntries(500, "org = ? AND t >= ? AND t <= ? AND what LIKE 'Pressed %'", orgID(inc.Org), inc.Start/1000, to/1000) {
		if feed, ok := strings.CutPrefix(e.Target, "feed:"); ok && !s.allowed(r, feed, "") {
			continue
		}
		text := e.What
		if !e.OK {
			text += ": " + cmp.Or(e.Error, "failed")
		}
		out = append(out, IncidentEvent{T: e.T * 1000, Kind: "action", By: cmp.Or(e.User, e.Via), Text: text})
	}
	return out
}

func (s *Server) getIncident(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentOf(w, r)
	if !ok {
		return
	}
	v := s.readIncident(r, id)
	if v == nil {
		http.Error(w, "no such incident", http.StatusNotFound)
		return
	}
	writeJSON(w, v)
}

// incidentSummary is an incident as Markdown, for a postmortem: what it was, its summary and its timeline.
func (s *Server) incidentSummary(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentOf(w, r)
	if !ok {
		return
	}
	v := s.readIncident(r, id)
	if v == nil {
		http.Error(w, "no such incident", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Write([]byte(incidentMarkdown(v, time.Local)))
}

// incidentMarkdown writes an incident as Markdown, its times in loc.
func incidentMarkdown(v *incidentView, loc *time.Location) string {
	at := func(ms int64) string { return time.UnixMilli(ms).In(loc).Format("2006-01-02 15:04 MST") }
	cell := func(t string) string {
		return strings.NewReplacer("|", `\|`, "\r", "", "\n", "<br>").Replace(t)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Incident %d: %s\n\n", v.ID, v.Title)
	fmt.Fprintf(&b, "- **Severity:** %s\n- **Status:** %s\n- **Started:** %s\n", v.Severity, v.Status, at(v.Start))
	if v.End != 0 {
		fmt.Fprintf(&b, "- **Resolved:** %s (after %s)\n", at(v.End), human(time.Duration(v.End-v.Start)*time.Millisecond))
	}
	for _, role := range slices.Sorted(maps.Keys(v.Roles)) {
		fmt.Fprintf(&b, "- **%s:** %s\n", upper(role), v.Roles[role])
	}
	if v.By != "" {
		fmt.Fprintf(&b, "- **Opened by:** %s\n", v.By)
	}
	if v.Page != "" {
		fmt.Fprintf(&b, "- **Paged:** %s\n", v.Page)
	}
	if v.Summary != "" {
		fmt.Fprintf(&b, "\n## Summary\n\n%s\n", v.Summary)
	}
	b.WriteString("\n## Timeline\n\n| Time | Who | What |\n|---|---|---|\n")
	for _, e := range v.Timeline {
		what := e.Text
		if e.Kind == "note" || e.Kind == "annotation" || e.Kind == "action" {
			what = upper(e.Kind) + ": " + what
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", at(e.T), cell(e.By), cell(what))
	}
	return b.String()
}

// ---- alerts joining

// joinAlerts puts the firings and resolutions of the alerts that joined open incidents on their timelines, from
// their scheduler sources' latest messages. sloLoop calls it every 10 seconds on the rules lease.
func (s *Server) joinAlerts() {
	db, err := s.incidentDB()
	if err != nil {
		return
	}
	open, err := readIncidents(db, `"end" = 0`)
	if err != nil {
		return
	}
	sources := map[string]bool{}
	for _, inc := range open {
		for key := range inc.Alerts {
			src, _, _ := strings.Cut(key, "/")
			sources[src] = true
		}
	}
	type seen struct {
		name, state string
		since       time.Time
		value       float64
		labels      map[string]string
	}
	now := map[string]seen{}
	for src := range sources {
		f := s.hub.lookup("server/" + src)
		if f == nil {
			continue
		}
		var msg struct {
			Rules []struct {
				ID, Name, Sentence string
				Alerts             []struct {
					Labels map[string]string
					State  string
					Since  time.Time
					Value  float64
					NoData bool
				}
			}
		}
		json.Unmarshal(f.latest(), &msg)
		for _, r := range msg.Rules {
			for _, a := range r.Alerts {
				if a.State == "firing" || a.State == "resolved" {
					now[alertKey(src, r.ID, a.Labels)] = seen{cmp.Or(r.Name, r.ID), a.State, a.Since, a.Value, a.Labels}
				}
			}
		}
	}
	// join puts the alerts' news on inc, and says whether there was any.
	join := func(inc *Incident) (changed bool) {
		for _, key := range slices.Sorted(maps.Keys(inc.Alerts)) {
			a, ok := now[key]
			mark := a.state + " " + strconv.FormatInt(a.since.UnixMilli(), 10)
			was := inc.Alerts[key]
			src, _, _ := strings.Cut(key, "/")
			var in *Instance
			s.st.view(func(st *State) { in = st.Instances[src] })
			if !ok || was == mark || in == nil || orgID(in.Org) != orgID(inc.Org) {
				continue
			}
			inc.Alerts[key], changed = mark, true
			if was != a.state { // "firing" alone: it joined firing, and this is that firing
				inc.add(IncidentEvent{T: a.since.UnixMilli(), Kind: "alert", Text: a.name + " " + a.state + ": " + labelsText(a.labels) + " = " + strconv.FormatFloat(a.value, 'g', 4, 64),
					Labels: a.labels, State: a.state})
			}
		}
		return changed
	}
	for _, inc := range open {
		if len(now) > 0 && join(inc.clone()) { // again on the row as it is now
			s.changeIncident(orgID(inc.Org), inc.ID, func(n *Incident) error {
				if !join(n) {
					return errUnchanged
				}
				return nil
			})
		}
	}
}

// isASCII says whether s is ASCII only.
func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf })
}

// recordOps records what an SLO or Incidents widget asks the API for, as it asks it, for a snapshot (snapshots.go).
func (s *Server) recordOps(c *capture, sn *snapshot, wd Widget) error {
	var o struct {
		SLO string
		All bool
	}
	json.Unmarshal(wd.Options, &o)
	var t *tape
	var err error
	key := ""
	switch {
	case wd.Kind == "slo" && sloIDRe.MatchString(o.SLO):
		key = "/api/slos/" + o.SLO
		t, err = c.run(s.getSLO, "GET", key, nil, "id", o.SLO)
	case wd.Kind == "incidents":
		key = "/api/incidents?limit=50" + map[bool]string{false: "&status=open", true: ""}[o.All]
		t, err = c.run(s.listIncidents, "GET", key, nil)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	if sn.APIs == nil {
		sn.APIs = map[string]answer{}
	}
	if t.code == http.StatusOK || t.code == 0 {
		sn.APIs[key] = answer{Data: bytes.Clone(t.body.Bytes())}
	} else {
		sn.APIs[key] = answer{Error: strings.TrimSpace(t.body.String())}
	}
	return nil
}

// describeOps says in words what a request to the SLO and incident API did, for the audit log (audit.go).
func describeOps(r *http.Request) (what, target string, ok bool) {
	v := r.PathValue
	switch r.Pattern {
	case "PUT /api/slos/{id}":
		return "Saved SLO " + v("id"), "slo:" + v("id"), true
	case "DELETE /api/slos/{id}":
		return "Deleted SLO " + v("id"), "slo:" + v("id"), true
	case "POST /api/incidents":
		return "Opened an incident", "", true
	case "PUT /api/incidents/{id}":
		return "Changed incident " + v("id"), "incident:" + v("id"), true
	case "DELETE /api/incidents/{id}":
		return "Deleted incident " + v("id"), "incident:" + v("id"), true
	case "POST /api/incidents/{id}/notes":
		return "Added a note to incident " + v("id"), "incident:" + v("id"), true
	case "POST /api/incidents/{id}/page":
		return "Paged an escalation chain about incident " + v("id"), "incident:" + v("id"), true
	}
	return "", "", false
}
