package main

// The audit log records what users do: logins, buttons pressed, settings changed. It's its own
// SQLite file, data/audit.sqlite, outside the log database, so restoring a backup never rolls it
// back; it keeps its newest 200,000 entries. The module log (the events table of the log database)
// records when a module starts failing and when it works again.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type auditEntry struct {
	T      int64  `json:"t"`
	User   string `json:"user"`             // "" for someone not logged in
	Via    string `json:"via,omitempty"`    // "source <name>" when a server source did it, as its Runs as user (or with full access: no user)
	Device string `json:"device,omitempty"` // browser and address
	What   string `json:"what"`
	Target string `json:"target,omitempty"` // "feed:<id>", "agent:<name>", "dashboard:<slug>", "user:<name>", "source:<name>"
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
}

const auditSchema = `
CREATE TABLE IF NOT EXISTS audit (t INTEGER NOT NULL, user TEXT NOT NULL, via TEXT NOT NULL, device TEXT NOT NULL,
	what TEXT NOT NULL, target TEXT NOT NULL, ok INTEGER NOT NULL, error TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS audit_user ON audit (user);
CREATE INDEX IF NOT EXISTS audit_target ON audit (target);
`

const auditKeep = 200000

func (s *Server) openAudit() {
	db, err := openSQLite(filepath.Join(s.st.dir, "audit.sqlite"), auditSchema)
	if err != nil {
		log.Printf("audit log: %v; it won't be saved", err)
		return
	}
	s.auditSQL = db
}

// auditEntries returns up to limit entries matching where (with args), newest first.
func (s *Server) auditEntries(limit int, where string, args ...any) []auditEntry {
	out := []auditEntry{}
	if s.auditSQL == nil {
		return out
	}
	rows, err := s.auditSQL.Query("SELECT t, user, via, device, what, target, ok, error FROM audit WHERE "+where+
		" ORDER BY rowid DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		log.Printf("audit log: %v", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var e auditEntry
		if rows.Scan(&e.T, &e.User, &e.Via, &e.Device, &e.What, &e.Target, &e.OK, &e.Error) == nil {
			out = append(out, e)
		}
	}
	return out
}

// logAudit adds an entry to the audit log, stamped now.
func (s *Server) logAudit(e auditEntry) {
	e.T = time.Now().Unix()
	e.User, e.What, e.Error = clip(e.User, 64), clip(e.What, 300), clip(e.Error, 300)
	if s.auditSQL == nil {
		return
	}
	res, err := s.auditSQL.Exec("INSERT INTO audit (t, user, via, device, what, target, ok, error) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		e.T, e.User, e.Via, e.Device, e.What, e.Target, e.OK, e.Error)
	if err != nil {
		log.Printf("audit log: %v", err)
		return
	}
	if id, _ := res.LastInsertId(); id%1000 == 0 {
		s.auditSQL.Exec("DELETE FROM audit WHERE rowid <= ?", id-auditKeep)
	}
}

// moduleStatus logs a feed's error when it changes: when the module starts failing, fails
// differently, or works again. An agent going offline clears the feed's error without that
// meaning it works, so that isn't logged.
func (s *Server) moduleStatus(f *feed, off bool, msg string) {
	s.lastErrMu.Lock()
	last := s.lastErr[f.id]
	changed := msg != last && (msg != "" || !off)
	if changed {
		s.lastErr[f.id] = msg
	}
	s.lastErrMu.Unlock()
	if !changed {
		return
	}
	if db := s.hub.db.Load(); db != nil {
		if _, err := db.sql.Exec("INSERT INTO _events (t, feed, error) VALUES (?, ?, ?)", time.Now().Unix(), f.id, clip(msg, 1000)); err != nil {
			log.Printf("module log: %v", err)
		}
	}
}

// statusRecorder notes a response's status and, for errors, the start of its text.
type statusRecorder struct {
	http.ResponseWriter
	status int
	text   []byte
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.status >= 400 && len(r.text) < 300 {
		r.text = append(r.text, b[:min(len(b), 300-len(r.text))]...)
	}
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// audited records every change a user makes through the API: anything but GET, except the
// agents' own API and the server's modules. Logins record themselves.
func (s *Server) audited(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if r.Method == http.MethodGet || r.Method == http.MethodHead || !strings.HasPrefix(p, "/api/") ||
			strings.HasPrefix(p, "/api/agent/") || p == "/api/login" || strings.HasSuffix(p, "/refresh") {
			next.ServeHTTP(w, r)
			return
		}
		src := s.sourceOf(r)
		if internal, agent := s.bearer(r); agent != "" || internal && src == "" { // agents, and the internal token
			next.ServeHTTP(w, r)
			return
		}
		name, _ := s.who(r)
		var body []byte // small JSON bodies some descriptions need; never passwords, which aren't read here
		if p == "/api/dashboards" || p == "/api/agents" || strings.Contains(p, "/actions/") || strings.HasSuffix(p, "/restore") {
			body, _ = io.ReadAll(io.LimitReader(r.Body, 64<<10))
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), r.Body))
		}
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		what, target := s.describe(r, body)
		if what == "" {
			return
		}
		e := auditEntry{User: name, Device: device(r), What: what, Target: target, OK: rec.status < 400}
		if src != "" {
			e.Via, e.Device = "source "+src, ""
		}
		if !e.OK {
			e.Error = strings.TrimSpace(string(rec.text))
			if e.Error == "" {
				e.Error = http.StatusText(rec.status)
			}
		}
		s.logAudit(e)
	})
}

// describe says in words what a request did, and to what. "" means it isn't worth recording.
func (s *Server) describe(r *http.Request, body []byte) (what, target string) {
	v := r.PathValue
	var in struct {
		Name     string
		Settings bool
		Args     map[string]string
	}
	json.Unmarshal(body, &in)
	switch r.Pattern {
	case "POST /api/logout":
		return "Logged out", ""
	case "POST /api/query/delete":
		return "Deleted log lines", ""
	case "POST /api/tokens":
		return "Created an API token", ""
	case "DELETE /api/tokens/{id}":
		return "Deleted API token " + v("id"), ""
	case "POST /api/password":
		return "Changed their password", ""
	case "PUT /api/users/{name}":
		return "Saved user " + v("name"), "user:" + v("name")
	case "DELETE /api/users/{name}":
		return "Removed user " + v("name"), "user:" + v("name")
	case "DELETE /api/logins/{id}":
		return "Signed out a device", ""
	case "PUT /api/login-settings":
		return "Changed the login settings", ""
	case "POST /api/dashboards":
		return fmt.Sprintf("Created dashboard %q", in.Name), ""
	case "PUT /api/dashboards/{slug}":
		return "Changed dashboard " + v("slug"), "dashboard:" + v("slug")
	case "DELETE /api/dashboards/{slug}":
		return "Deleted dashboard " + v("slug"), "dashboard:" + v("slug")
	case "PUT /api/dashboards/{slug}/background":
		return "Changed the background of dashboard " + v("slug"), "dashboard:" + v("slug")
	case "PUT /api/dashboards/{slug}/share":
		return "Changed who can see dashboard " + v("slug"), "dashboard:" + v("slug")
	case "POST /api/dashboards/{slug}/widgets/{id}/actions/{action}":
		var feed string
		s.st.view(func(st *State) {
			if d := st.Dashboards[v("slug")]; d != nil {
				if i := slices.IndexFunc(d.Widgets, func(w *Widget) bool { return w.ID == v("id") }); i >= 0 {
					feed = d.Widgets[i].Feed
				}
			}
		})
		return s.pressed(feed, v("action"), in.Args), "feed:" + feed
	case "POST /api/feeds/{src}/{name}/actions/{action}":
		feed := v("src") + "/" + v("name")
		return s.pressed(feed, v("action"), in.Args), "feed:" + feed
	case "PUT /api/instances/{name}":
		return "Saved source " + v("name"), "feed:server/" + v("name")
	case "DELETE /api/instances/{name}":
		return "Removed source " + v("name"), "feed:server/" + v("name")
	case "POST /api/agents":
		return "Added agent " + in.Name, "agent:" + in.Name
	case "DELETE /api/agents/{name}":
		return "Removed agent " + v("name"), "agent:" + v("name")
	case "PUT /api/agents/{name}/config":
		return "Changed the modules of agent " + v("name"), "agent:" + v("name")
	case "PUT /api/agents/{name}/fields":
		return "Changed what agent " + v("name") + " sends", "agent:" + v("name")
	case "POST /api/agents/{name}/info":
		return "", "" // only reads
	case "PUT /api/rules":
		return "Changed the rules", ""
	case "PUT /api/backups/settings":
		return "Changed the backup settings", ""
	case "PUT /api/history/settings":
		return "Changed how long history is kept", ""
	case "POST /api/backups":
		return "Made a backup", ""
	case "POST /api/backups/{name}/restore":
		if in.Settings {
			return "Restored backup " + v("name") + " with its settings", ""
		}
		return "Restored backup " + v("name"), ""
	}
	return r.Method + " " + r.URL.Path, ""
}

// pressed describes running an action: "Pressed Shut down on desk/power (mac=...)".
func (s *Server) pressed(feed, action string, args map[string]string) string {
	label := action
	if m := s.manifest(s.moduleOf(feed)); m != nil {
		if i := slices.IndexFunc(m.Actions, func(a Action) bool { return a.Name == action }); i >= 0 && m.Actions[i].Label != "" {
			label = m.Actions[i].Label
		}
	}
	what := "Pressed " + label + " on " + feed
	if len(args) > 0 {
		var kv []string
		for k, val := range args {
			kv = append(kv, k+"="+val)
		}
		sort.Strings(kv)
		what += " (" + strings.Join(kv, ", ") + ")"
	}
	return what
}

// getAudit lists the audit log, newest first: ?user= one user's entries, ?limit= how many.
func (s *Server) getAudit(w http.ResponseWriter, r *http.Request) {
	user := r.URL.Query().Get("user")
	limit, ok := queryLimit(w, r)
	if !ok {
		return
	}
	if user == "" {
		writeJSON(w, s.auditEntries(limit, "1"))
		return
	}
	writeJSON(w, s.auditEntries(limit, "user = ?", user))
}

func queryLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			http.Error(w, "limit must be a positive number", http.StatusBadRequest)
			return 0, false
		}
		limit = min(n, 5000)
	}
	return limit, true
}

// logLine is one line of a module's or agent's log, whatever it came from.
type logLine struct {
	T    int64  `json:"t"`
	Kind string `json:"kind"` // "error", "ok" (working again), "off" (turned off), "action" or "change" (by a user), "online", "offline"
	Feed string `json:"feed,omitempty"`
	Text string `json:"text"`
	User string `json:"user,omitempty"`
	Via  string `json:"via,omitempty"`
}

// getLogs is the log of one feed (?feed=desk/power) or one agent (?agent=desk): its module
// errors and recoveries, what users did to it, and for an agent when it came and went.
func (s *Server) getLogs(w http.ResponseWriter, r *http.Request) {
	feed, agent := r.URL.Query().Get("feed"), r.URL.Query().Get("agent")
	limit, ok := queryLimit(w, r)
	if !ok {
		return
	}
	if (feed == "") == (agent == "") || feed != "" && !validFeed(feed) || agent != "" && !nameRe.MatchString(agent) {
		http.Error(w, "give either feed=<source>/<name> or agent=<name>", http.StatusBadRequest)
		return
	}
	// The feeds this log covers, as a range of names: one feed, or every feed of the agent.
	lo, hi := feed, feed+"\x00"
	if agent != "" {
		lo, hi = agent+"/", agent+"0" // '0' comes right after '/'
	}
	out := []logLine{}
	if db := s.hub.db.Load(); db != nil {
		rows, err := db.sql.Query("SELECT t, feed, error FROM _events WHERE feed >= ? AND feed < ? ORDER BY t DESC, rowid DESC LIMIT ?", lo, hi, limit)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		for rows.Next() {
			l := logLine{Kind: "error"}
			rows.Scan(&l.T, &l.Feed, &l.Text)
			switch l.Text {
			case "":
				l.Kind, l.Text = "ok", "Working again"
			case errTurnedOff.Error():
				l.Kind, l.Text = "off", "Turned off in settings"
			}
			out = append(out, l)
		}
		rows.Close()
	}
	for _, e := range s.auditEntries(limit, "target >= ? AND target < ? OR target = ?", "feed:"+lo, "feed:"+hi, "agent:"+cmp.Or(agent, "\x00")) {
		l := logLine{T: e.T, Kind: "change", Text: e.What, User: e.User, Via: e.Via}
		if strings.HasPrefix(e.What, "Pressed ") {
			l.Kind = "action"
		}
		if !e.OK {
			l.Text += ": failed, " + e.Error
		}
		out = append(out, l)
	}
	if agent != "" {
		for _, e := range s.availEvents(agent, limit) {
			l := logLine{T: e.T, Kind: "offline", Text: cmp.Or(e.Note, "offline")}
			if e.Up {
				l.Kind, l.Text = "online", "connected"
			}
			out = append(out, l)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].T > out[j].T })
	writeJSON(w, out[:min(len(out), limit)])
}
