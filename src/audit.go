package unidash

// The audit log records what users do: logins, buttons pressed, settings changed. It's its own
// SQLite file, data/audit.sqlite, outside the log database, so restoring a backup never rolls it
// back; it keeps its newest 200,000 entries. The module log (the events table of the log database)
// records when a module starts failing and when it works again.
//
// Each entry is also a line of the built-in log feed server/audit, labeled user, kind (login,
// action or change) and ok, with the rest as fields, so Explore searches it and query rules alert
// on it. Only admins see that feed, and it keeps its lines for as long as Server settings → Audit
// says (a year by default), apart from other logs. It can also be sent on to a SIEM: as RFC 5424
// syslog over UDP, TCP or TLS, or as JSON to a webhook.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	Org    int    `json:"org,omitempty"` // the organization it acted in (orgs.go); 0: the server's own, like a login
}

const auditSchema = `
CREATE TABLE IF NOT EXISTS audit (t INTEGER NOT NULL, user TEXT NOT NULL, via TEXT NOT NULL, device TEXT NOT NULL,
	what TEXT NOT NULL, target TEXT NOT NULL, ok INTEGER NOT NULL, error TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS audit_user ON audit (user);
CREATE INDEX IF NOT EXISTS audit_target ON audit (target);
`

const auditKeep = 200000

func (s *Server) openAudit() {
	s.auditFwd = &auditForwarder{q: make(chan auditItem, 1000)}
	db, err := openSQLite(filepath.Join(s.st.dir, "audit.sqlite"), auditSchema)
	if err == nil {
		var n int
		db.QueryRow("SELECT count(*) FROM pragma_table_info('audit') WHERE name = 'org'").Scan(&n)
		if n == 0 { // from before organizations
			if _, err = db.Exec("ALTER TABLE audit ADD COLUMN org INTEGER NOT NULL DEFAULT 0"); err != nil {
				db.Close()
			}
		}
	}
	if err != nil {
		log.Printf("audit log: %v; it won't be saved", err)
		return
	}
	s.auditSQL = db
}

const auditModule = "audit"

var auditManifest = Manifest{Name: "Audit", Description: "What users did: logins, buttons pressed and settings changed. Only admins see it.",
	Keep: 200, Size: [2]int{6, 4}, Logs: &LogSpec{Labels: map[string]string{"user": "", "kind": "", "ok": ""}}}

func init() {
	if err := auditManifest.check(auditModule); err != nil {
		panic(err)
	}
}

// AuditSettings are Server settings → Audit.
type AuditSettings struct {
	Keep    int64  `json:"keep"`           // seconds the server/audit feed keeps its lines; 0 = until the log store is full
	Forward string `json:"forward"`        // where entries go on to: udp://, tcp:// or tls://host:port (syslog), or an http(s):// webhook; "" = nowhere
	Auth    string `json:"auth,omitempty"` // the webhook's Authorization header, like "Bearer …"; never sent to browsers
}

// auditKind sorts an entry for the audit feed's kind label.
func auditKind(what string) string {
	switch {
	case strings.HasPrefix(what, "Logged ") || strings.HasPrefix(what, "Failed to log in"):
		return "login"
	case strings.HasPrefix(what, "Pressed "):
		return "action"
	}
	return "change"
}

// feedAudit adds an entry to the audit feed, and so to the log store.
func (s *Server) feedAudit(now time.Time, e auditEntry) {
	if s.hub.logs.Load() == nil {
		return // without the log store, the feed's lines would go to the history tables
	}
	line, level := e.What, "info"
	if !e.OK {
		line, level = line+": "+cmp.Or(e.Error, "failed"), "warning"
	}
	fields := map[string]any{}
	for k, v := range map[string]string{"via": e.Via, "device": e.Device, "target": e.Target, "error": e.Error} {
		if v != "" {
			fields[k] = v
		}
	}
	msg, _ := json.Marshal(rcvEntry{TS: now.UTC().Format(time.RFC3339Nano), Line: line, Level: level, Fields: fields,
		Labels: map[string]string{"user": e.User, "kind": auditKind(e.What), "ok": strconv.FormatBool(e.OK)}})
	var on bool
	s.st.view(func(st *State) { on = st.OrgsOn })
	if e.Org == 0 && on {
		return // the server's own, like logins, are for its admins: in Settings → Audit, not an organization's feed
	}
	f := s.hub.ensureIn(orgID(e.Org), "server/"+auditModule, auditModule, false)
	f.setKeep(auditManifest.Keep)
	s.hub.publish(f, msg)
}

// logsKeep is how long each feed keeps its log lines, in seconds (0 = until the store is full): the
// audit feed as its settings say, the others as the history settings do.
func (s *Server) logsKeep(set HistorySettings) func(feed, module string) int64 {
	var keep int64
	s.st.view(func(st *State) { keep = st.Audit.Keep })
	return func(feed, module string) int64 {
		if feed == "server/"+auditModule {
			return keep
		}
		return set.logsOf(feed, module)
	}
}

// An auditForwarder sends entries on to a SIEM from a queue, so a slow or unreachable one never
// holds up a request. When the queue is full, entries are dropped and counted.
type auditForwarder struct {
	q       chan auditItem
	once    sync.Once
	conn    net.Conn // tcp:// and tls:// stay connected; only run touches it
	connTo  string
	mu      sync.Mutex
	lastErr string
	dropped atomic.Int64
}

type auditItem struct {
	e   auditEntry
	set AuditSettings
}

func (s *Server) forwardAudit(e auditEntry) {
	var set AuditSettings
	s.st.view(func(st *State) { set = st.Audit })
	f := s.auditFwd
	if set.Forward == "" || f == nil {
		return
	}
	f.once.Do(func() { go f.run(s.ctx) })
	select {
	case f.q <- auditItem{e, set}:
	default:
		f.dropped.Add(1)
	}
}

func (f *auditForwarder) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			if f.conn != nil {
				f.conn.Close()
			}
			return
		case it := <-f.q:
			msg := ""
			if err := f.send(it); err != nil {
				msg = err.Error()
			}
			f.mu.Lock()
			if msg != "" && msg != f.lastErr {
				log.Printf("audit: sending to %s: %s", it.set.Forward, msg)
			}
			f.lastErr = msg
			f.mu.Unlock()
		}
	}
}

var (
	auditClient = &http.Client{Timeout: 10 * time.Second}
	hostname    = func() string { h, _ := os.Hostname(); return cmp.Or(strings.ReplaceAll(h, " ", "-"), "-") }()
)

// send sends one entry: JSON to a webhook, else RFC 5424 syslog, the entry as JSON its message.
func (f *auditForwarder) send(it auditItem) error {
	e, to := it.e, it.set.Forward
	u, err := url.Parse(to)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(struct {
		auditEntry
		Kind string `json:"kind"`
		Host string `json:"host"`
	}{e, auditKind(e.What), hostname})
	if u.Scheme == "http" || u.Scheme == "https" {
		req, err := http.NewRequest("POST", to, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if it.set.Auth != "" {
			req.Header.Set("Authorization", it.set.Auth)
		}
		resp, err := auditClient.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("%s answered %s", u.Host, resp.Status)
		}
		return nil
	}
	severity := 6 // informational; facility 13 is "log audit"
	if !e.OK {
		severity = 4 // warning
	}
	msg := fmt.Sprintf("<%d>1 %s %s unidash - %s - %s", 13*8+severity, time.Unix(e.T, 0).UTC().Format(time.RFC3339), hostname, auditKind(e.What), body)
	if u.Scheme == "udp" {
		c, err := net.DialTimeout("udp", u.Host, 5*time.Second)
		if err != nil {
			return err
		}
		defer c.Close()
		_, err = c.Write([]byte(msg))
		return err
	}
	frame := strconv.Itoa(len(msg)) + " " + msg // octet counting (RFC 6587 and 5425)
	// a kept connection may have died: once more on a new one
	for try := 0; ; try++ {
		if f.conn == nil || f.connTo != to {
			if f.conn != nil {
				f.conn.Close()
			}
			f.conn = nil
			d := &net.Dialer{Timeout: 5 * time.Second}
			var c net.Conn
			if u.Scheme == "tls" {
				c, err = tls.DialWithDialer(d, "tcp", u.Host, &tls.Config{MinVersion: tls.VersionTLS12})
			} else {
				c, err = d.Dial("tcp", u.Host)
			}
			if err != nil {
				return err
			}
			f.conn, f.connTo = c, to
		}
		f.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err = io.WriteString(f.conn, frame); err == nil || try == 1 {
			return err
		}
		f.conn.Close()
		f.conn = nil
	}
}

// checkForward says what's wrong with where audit entries are to go, if anything.
func checkForward(to string) error {
	if to == "" {
		return nil
	}
	u, err := url.Parse(to)
	if err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https" ||
		(u.Scheme == "udp" || u.Scheme == "tcp" || u.Scheme == "tls") && u.Port() != "") {
		return nil
	}
	return errors.New("send audit entries to udp://, tcp:// or tls://host:port for syslog, or to an http(s):// webhook")
}

func (s *Server) getAuditSettings(w http.ResponseWriter, r *http.Request) {
	var set AuditSettings
	s.st.view(func(st *State) { set = st.Audit })
	f := s.auditFwd
	f.mu.Lock()
	lastErr := f.lastErr
	f.mu.Unlock()
	writeJSON(w, map[string]any{"keep": set.Keep, "forward": hideURLPassword(set.Forward), "hasAuth": set.Auth != "", "error": lastErr, "dropped": f.dropped.Load()})
}

func (s *Server) putAuditSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Keep    int64   `json:"keep"`
		Forward string  `json:"forward"`
		Auth    *string `json:"auth"` // left out: unchanged
	}
	if !readJSON(w, r, &in) {
		return
	}
	err := checkForward(in.Forward)
	if err == nil && in.Keep < 0 {
		err = errors.New("keep can't be negative")
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.st.update(func(st *State) error {
		auth := st.Audit.Auth
		in.Forward = keepURLPassword(in.Forward, st.Audit.Forward)
		if in.Auth != nil {
			auth = *in.Auth
		} else if in.Forward != st.Audit.Forward {
			auth = "" // the header doesn't follow the entries to another address: it's given again with it
		}
		if in.Forward == "" {
			auth = ""
		}
		st.Audit = AuditSettings{Keep: in.Keep, Forward: in.Forward, Auth: auth}
		return nil
	}); err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// auditEntries returns up to limit entries matching where (with args), newest first.
func (s *Server) auditEntries(limit int, where string, args ...any) []auditEntry {
	out := []auditEntry{}
	if s.auditSQL == nil {
		return out
	}
	rows, err := s.auditSQL.Query("SELECT t, user, via, device, what, target, ok, error, org FROM audit WHERE "+where+
		" ORDER BY rowid DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		log.Printf("audit log: %v", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var e auditEntry
		if rows.Scan(&e.T, &e.User, &e.Via, &e.Device, &e.What, &e.Target, &e.OK, &e.Error, &e.Org) == nil {
			out = append(out, e)
		}
	}
	return out
}

// logAudit adds an entry to the audit log, stamped now.
func (s *Server) logAudit(e auditEntry) {
	now := time.Now()
	e.T = now.Unix()
	e.User, e.What, e.Error = clip(e.User, 64), clip(e.What, 300), clip(e.Error, 300)
	s.feedAudit(now, e)
	s.forwardAudit(e)
	if s.auditSQL == nil {
		return
	}
	res, err := s.auditSQL.Exec("INSERT INTO audit (t, user, via, device, what, target, ok, error, org) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		e.T, e.User, e.Via, e.Device, e.What, e.Target, e.OK, e.Error, e.Org)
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
			strings.HasPrefix(p, "/api/agent/") || strings.HasPrefix(p, "/api/push/") || p == "/api/login" || // devices' pushes (devpush.go)
			s.peerAuth(r) != "" && (r.Header.Get("X-Unidash-As") == "" || r.Header.Get("X-Unidash-Forwarded") != "") { // instances of a cluster talking among themselves, or passing on what they audited
			next.ServeHTTP(w, r)
			return
		}
		src := s.sourceOf(r)
		if internal, agent := s.bearer(r); agent != "" || internal && src == "" { // agents, and the internal token
			next.ServeHTTP(w, r)
			return
		}
		name, _ := s.who(r)
		if strings.Contains(p, "/records/") { // what a write of module records did, as feedRecords says (records.go)
			r = r.WithContext(context.WithValue(r.Context(), recordsNoteKey{}, new(string)))
		}
		var body []byte // small JSON bodies some descriptions need; never passwords, which aren't read here
		if p == "/api/dashboards" || p == "/api/agents" || p == "/api/org/invites" || strings.HasPrefix(p, "/api/me/invites/") || strings.Contains(p, "/actions/") || strings.HasSuffix(p, "/restore") {
			body, _ = io.ReadAll(io.LimitReader(r.Body, 64<<10))
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), r.Body))
		}
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		what, target := s.describe(r, body)
		if what == "" {
			return
		}
		e := auditEntry{User: name, Device: device(r), What: what, Target: target, OK: rec.status < 400, Org: max(s.orgOf(r), 1)}
		if src != "" {
			e.Via, e.Device = "source "+src, ""
		} else if t := s.tokenOf(r); t != nil {
			e.Via = "token " + t.Name + " (" + t.ID + ")" // tokens.go: which program it was, not only whose
		}
		if via, _ := r.Context().Value(viaKey{}).(string); via != "" { // the assistant's proposal, approved by the user (assistant.go)
			e.Via = via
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
		User     string
		Settings bool
		Accept   bool
		Args     map[string]string
	}
	json.Unmarshal(body, &in)
	switch r.Pattern {
	case "POST /api/logout":
		return "Logged out", ""
	case "POST /api/query/delete":
		return "Deleted log lines" + s.deleteScope(r), "" // logapi.go
	case "POST /api/annotations":
		return "Added an annotation", ""
	case "DELETE /api/annotations/{id}":
		return "Deleted annotation " + v("id"), ""
	case "PUT /api/recording":
		return "Changed the recording rules", ""
	case "PUT /api/cluster/settings":
		return "Changed the cluster settings", ""
	case "POST /api/cluster/key":
		return "Made a new cluster key", ""
	case "POST /api/cluster/drain":
		return "Drained cluster instance " + cmp.Or(r.URL.Query().Get("name"), s.cluster.name), ""
	case "PUT /api/logs/objectstore":
		return "Changed the object storage settings", ""
	case "POST /api/logs/objectstore/test":
		return "Tested the object storage settings", ""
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
	case "DELETE /api/users/{name}/2fa": // totp.go
		return "Reset the two-factor login of user " + v("name"), "user:" + v("name")
	case "POST /api/me/2fa/setup":
		return "", "" // nothing changes until a code confirms it
	case "POST /api/me/2fa/confirm":
		return "Turned on two-factor login", ""
	case "POST /api/me/2fa/off":
		return "Turned off two-factor login", ""
	case "POST /api/me/2fa/recovery":
		return "Made new two-factor recovery codes", ""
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
	case "POST /api/dashboards/{slug}/versions/{n}/restore":
		return "Restored dashboard " + v("slug") + " to version " + v("n"), "dashboard:" + v("slug")
	case "PUT /api/me/favorites", "PUT /api/me/home":
		return "", "" // personal choices, not changes to anything shared
	case "POST /api/dashboards/{slug}/widgets/{id}/refresh", "POST /api/feeds/{src}/{name}/refresh":
		return "", "" // runs a module now instead of later; by the route, so a user or dashboard named refresh is audited
	case "POST /api/org/invites": // orgs.go
		return "Invited " + clip(in.User, 64) + " to the organization", "user:" + clip(in.User, 64)
	case "DELETE /api/org/invites/{name}":
		return "Took back the invitation of " + v("name"), "user:" + v("name")
	case "POST /api/me/invites/{org}":
		if in.Accept {
			return "Accepted the invitation to organization " + v("org"), ""
		}
		return "Declined the invitation to organization " + v("org"), ""
	case "PUT /api/users/{name}/sso": // auth.go
		return "Changed how user " + v("name") + " links to single sign-on", "user:" + v("name")
	case "PUT /api/orgs/modules":
		return "Changed the modules organizations' server sources may use", ""
	case "POST /api/playlists":
		return "Created a playlist", ""
	case "PUT /api/playlists/{slug}":
		return "Changed playlist " + v("slug"), "playlist:" + v("slug")
	case "DELETE /api/playlists/{slug}":
		return "Deleted playlist " + v("slug"), "playlist:" + v("slug")
	case "POST /api/reports": // reports.go; each run logs itself too, as "Sent report …"
		return "Made report " + in.Name, ""
	case "PUT /api/reports/{id}":
		return "Changed report " + v("id"), "report:" + v("id")
	case "DELETE /api/reports/{id}":
		return "Deleted report " + v("id"), "report:" + v("id")
	case "POST /api/reports/{id}/run":
		return "Pressed Report now on report " + v("id"), "report:" + v("id")
	case "POST /api/reports/preview":
		return "Previewed a report", ""
	case "POST /api/library":
		return "Added a widget to the library", ""
	case "PUT /api/library/{id}":
		return "Changed library widget " + v("id"), "library:" + v("id")
	case "DELETE /api/library/{id}":
		return "Deleted library widget " + v("id"), "library:" + v("id")
	case "POST /api/dashboards/{slug}/snapshots":
		return "Took a snapshot of dashboard " + v("slug"), "dashboard:" + v("slug")
	case "DELETE /api/dashboards/{slug}/snapshots/{id}":
		return "Deleted snapshot " + v("id") + " of dashboard " + v("slug"), "dashboard:" + v("slug")
	case "PUT /api/groups/{name}":
		return "Saved group " + v("name"), "group:" + v("name")
	case "DELETE /api/groups/{name}":
		return "Removed group " + v("name"), "group:" + v("name")
	case "POST /api/dashboards/{slug}/widgets/{id}/actions/{action}":
		var feed string
		s.st.view(func(st *State) {
			if d := st.Dashboards[v("slug")]; d != nil {
				if i := slices.IndexFunc(d.Widgets, func(w *Widget) bool { return w.ID == v("id") }); i >= 0 {
					feed = d.Widgets[i].Feed
				}
			}
		})
		if to := r.URL.Query().Get("feed"); to != "" { // a table row's button
			feed = to
		}
		if s.cacheFor(feed, v("action")) > 0 {
			return "", "" // a query (it declares cache: it only reads), run on every refresh of a panel
		}
		return s.pressed(feed, v("action"), in.Args), "feed:" + feed
	case "POST /api/feeds/{src}/{name}/actions/{action}":
		feed := v("src") + "/" + v("name")
		if s.cacheFor(feed, v("action")) > 0 {
			return "", ""
		}
		return s.pressed(feed, v("action"), in.Args), "feed:" + feed
	case "POST /api/feeds/{src}/{name}/terminal/{action}", "POST /api/feeds/{src}/{name}/terminal/{action}/{id}":
		return "", "" // terminal.go records opening and closing one itself, never what's typed
	case "PUT /api/feeds/{src}/{name}/records/{table}/{key}", "DELETE /api/feeds/{src}/{name}/records/{table}/{key}", "POST /api/feeds/{src}/{name}/records/{table}":
		if note, _ := r.Context().Value(recordsNoteKey{}).(*string); note != nil && *note != "" {
			return "Edited records of " + v("src") + "/" + v("name") + ": " + *note, "feed:" + v("src") + "/" + v("name")
		}
		return "", "" // the module's own: its source's key
	case "PUT /api/instances/{name}":
		return "Saved source " + v("name"), "feed:server/" + v("name")
	case "DELETE /api/instances/{name}":
		return "Removed source " + v("name"), "feed:server/" + v("name")
	case "POST /api/instances/{name}/push-key": // devpush.go
		return "Made a new push key for source " + v("name"), "feed:server/" + v("name")
	case "DELETE /api/instances/{name}/push-key":
		return "Removed the push key of source " + v("name"), "feed:server/" + v("name")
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
	case "PUT /api/audit/settings":
		return "Changed the audit settings", ""
	case "PUT /api/assistant/settings":
		return "Changed the assistant settings", ""
	case "POST /api/assistant/chat", "POST /api/assistant/proposals/{id}", "DELETE /api/assistant/conversations/{id}":
		return "", "" // asking changes nothing, and a chat is one's own; an approved proposal's request is audited itself
	case "PUT /api/backups/settings":
		return "Changed the backup settings", ""
	case "PUT /api/history/settings":
		return "Changed how long history is kept", ""
	case "POST /api/backups":
		return "Made a backup", ""
	case "DELETE /api/backups/{name}":
		return "Deleted backup " + v("name"), ""
	case "POST /api/backups/upload":
		return "Uploaded a backup", ""
	case "PUT /api/backups/encryption":
		return "Changed backup encryption", ""
	case "PUT /api/backups/offsite":
		return "Changed the off-site backup settings", ""
	case "POST /api/backups/offsite/{file}/import":
		return "Copied off-site backup " + v("file") + " here", ""
	case "POST /api/backups/{name}/restore":
		if in.Settings {
			return "Restored backup " + v("name") + " with its settings", ""
		}
		return "Restored backup " + v("name"), ""
	}
	if what, target, ok := describeOnCall(r); ok { // oncall.go
		return what, target
	}
	if what, target, ok := describeOps(r); ok { // incidents.go: SLOs and incidents
		return what, target
	}
	if what, target, ok := describeFleet(r); ok { // fleet.go: catalogs and roll-outs
		return what, target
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
	if _, u := s.who(r); !u.isServerAdmin() { // an organization's admin: its entries only (orgs.go)
		org := u.inOrg()
		if user == "" {
			writeJSON(w, s.auditEntries(limit, "org = ?", org))
		} else {
			writeJSON(w, s.auditEntries(limit, "user = ? AND org = ?", user, org))
		}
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
	if !sameOrg(s.orgOf(r), s.feedOrg(cmp.Or(feed, agent+"/agent"))) { // another organization's (orgs.go)
		http.NotFound(w, r)
		return
	}
	// The feeds this log covers, as a range of names: one feed, or every feed of the agent.
	lo, hi := feed, feed+"\x00"
	if agent != "" {
		lo, hi = agent+"/", agent+"0" // '0' comes right after '/'
	}
	out, err := s.moduleEvents(lo, hi, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out = append(out, s.peerEvents(r.Context(), lo, hi, limit)...) // cluster_history.go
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
		events, _ := s.allAvail(r.Context(), agent, limit)
		for _, e := range events {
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

// moduleEvents reads this instance's log of module errors and recoveries for the feeds from lo up
// to hi, newest first.
func (s *Server) moduleEvents(lo, hi string, limit int) ([]logLine, error) {
	out := []logLine{}
	db := s.hub.db.Load()
	if db == nil {
		return out, nil
	}
	rows, err := db.sql.Query("SELECT t, feed, error FROM _events WHERE feed >= ? AND feed < ? ORDER BY t DESC, rowid DESC LIMIT ?", lo, hi, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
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
	return out, rows.Err()
}
