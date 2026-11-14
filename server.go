package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

//go:embed web
var webFiles embed.FS

type Server struct {
	ctx      context.Context
	st       *store
	mods     map[string]*Module
	hub      *hub
	url      string  // where the server's own modules reach the API
	internal string  // API token for the server's own modules
	pin      string  // the TLS key pin agents check, or "" without built-in HTTPS
	restart  func()  // stops the server and starts it again, to load restored settings; nil in tests
	auditSQL *sql.DB // what users did, data/audit.sqlite; nil if it couldn't be opened

	lastErrMu sync.Mutex
	lastErr   map[string]string // feed → its error as last logged in events

	keyMu   sync.Mutex
	keys    map[string]string // sha256 of a server source's key → the source
	keyOf   map[string]string // source → its key
	rules   atomic.Pointer[Rules]
	loginMu sync.Mutex
	pending sync.Map // agent action id → chan []byte with the result
	wg      sync.WaitGroup

	mu      sync.Mutex // guards agents and runners; never held while taking st.mu
	agents  map[string]*agentConn
	runners map[string]*serverRunner
}

type serverRunner struct {
	*runner
	stop context.CancelFunc
}

func newServer(ctx context.Context, st *store, mods map[string]*Module, url string) *Server {
	s := &Server{ctx: ctx, st: st, mods: mods, url: url, internal: rand.Text(),
		agents: map[string]*agentConn{}, runners: map[string]*serverRunner{}}
	st.view(func(state *State) {
		r := state.Rules
		s.rules.Store(&r)
	})
	s.hub = newHub(&s.rules)
	s.hub.onStatus = s.moduleStatus
	s.openAudit()
	s.lastErr = map[string]string{}
	s.keys, s.keyOf = map[string]string{}, map[string]string{}
	return s
}

func (s *Server) rule() *Rules { return s.rules.Load() }

// start sets up a first dashboard on a fresh install and starts the server's modules.
func (s *Server) start() {
	s.st.update(func(st *State) error {
		if len(st.Dashboards) > 0 || len(st.Instances) > 0 || s.mods["system"] == nil {
			return errUnchanged
		}
		st.Instances["system"] = &Instance{Module: "system", Settings: map[string]string{}}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home", Theme: map[string]string{},
			Widgets: []*Widget{{ID: "system", Feed: "server/system", W: 4, H: 3}}}
		return nil
	})
	s.hub.noHistory.Store(noHistory(s.historySettings()))
	s.openLogDB()    // refills feeds with saved history before modules add more
	s.openLogStore() // and log feeds with their lines
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.selfLoop()
	}()
	if db := s.hub.db.Load(); db != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.historyLoop()
		}()
		// Each feed's last logged error, so errors still there after a restart aren't logged again.
		rows, err := db.sql.Query("SELECT feed, error FROM _events WHERE rowid IN (SELECT max(rowid) FROM _events GROUP BY feed)")
		if err == nil {
			s.lastErrMu.Lock()
			for rows.Next() {
				var f, e string
				rows.Scan(&f, &e)
				s.lastErr[f] = e
			}
			s.lastErrMu.Unlock()
			rows.Close()
		}
	}
	s.availabilityStart()
	insts := map[string]*Instance{}
	s.st.view(func(st *State) { maps.Copy(insts, st.Instances) })
	for name, inst := range insts {
		s.startRunner(name, inst)
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.backupLoop()
	}()
}

func (s *Server) startRunner(name string, inst *Instance) {
	s.stopRunner(name)
	m := s.mods[inst.Module]
	if m == nil {
		log.Printf("source %s: module %s is not installed", name, inst.Module)
		return
	}
	f := s.hub.ensure("server/"+name, m.ID, false)
	f.setKeep(m.Keep)
	s.hub.setStatus(f, false, m.Blocked)
	if m.Blocked != "" {
		log.Printf("source %s: module %s can't run: %s", name, m.ID, m.Blocked)
		return
	}
	r := newRunner(m, m.env(s.sourceEnv(name), inst.Settings), func() int { return s.rule().MaxMessage },
		func(line []byte) { s.hub.publish(f, line) },
		func(msg string) { s.hub.setStatus(f, false, msg) })
	ctx, stop := context.WithCancel(s.ctx)
	s.mu.Lock()
	s.runners[name] = &serverRunner{r, stop}
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		r.run(ctx)
	}()
}

func (s *Server) stopRunner(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runners[name]; r != nil {
		r.stop()
		delete(s.runners, name)
	}
}

func (s *Server) handler() http.Handler {
	static, _ := fs.Sub(webFiles, "web")
	index, _ := fs.ReadFile(static, "index.html")
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(index)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", page)
	mux.HandleFunc("GET /d/{slug}", page)
	mux.HandleFunc("GET /explore", page)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /modules/{name}/widget.js", s.widgetJS)

	mux.HandleFunc("GET /api/me", s.me)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("POST /api/password", s.password)
	mux.HandleFunc("GET /api/users", s.admin(s.listUsers))
	mux.HandleFunc("PUT /api/users/{name}", s.admin(s.putUser))
	mux.HandleFunc("DELETE /api/users/{name}", s.admin(s.deleteUser))
	mux.HandleFunc("GET /api/permissions", s.admin(s.listPermissions))
	mux.HandleFunc("GET /api/logins", s.admin(s.listLogins))
	mux.HandleFunc("DELETE /api/logins/{id}", s.admin(s.deleteLogin))
	mux.HandleFunc("GET /api/login-settings", s.admin(s.getLoginSettings))
	mux.HandleFunc("PUT /api/login-settings", s.admin(s.putLoginSettings))

	mux.HandleFunc("GET /api/dashboards", s.listDashboards)
	mux.HandleFunc("POST /api/dashboards", s.need(func(u *User) bool { return u.Admin || u.Edit }, s.createDashboard))
	mux.HandleFunc("POST /api/dashboards/import", s.need(func(u *User) bool { return u.Admin || u.Edit }, s.importDashboard))
	mux.HandleFunc("GET /api/dashboards/{slug}/export", s.exportDashboard)
	mux.HandleFunc("GET /api/dashboards/{slug}", s.getDashboard)
	mux.HandleFunc("PUT /api/dashboards/{slug}", s.putDashboard)
	mux.HandleFunc("DELETE /api/dashboards/{slug}", s.deleteDashboard)
	mux.HandleFunc("GET /api/dashboards/{slug}/background", s.getBackground)
	mux.HandleFunc("PUT /api/dashboards/{slug}/background", s.putBackground)
	mux.HandleFunc("GET /api/dashboards/{slug}/share", s.getShare)
	mux.HandleFunc("PUT /api/dashboards/{slug}/share", s.putShare)
	mux.HandleFunc("GET /api/dashboards/{slug}/events", s.events)
	mux.HandleFunc("POST /api/dashboards/{slug}/widgets/{id}/refresh", s.widgetOp)
	mux.HandleFunc("POST /api/dashboards/{slug}/widgets/{id}/actions/{action}", s.widgetOp)

	mux.HandleFunc("GET /api/feeds", s.listFeeds)
	mux.HandleFunc("GET /api/stream", s.stream)
	mux.HandleFunc("GET /api/feeds/{src}/{name}", s.getFeed)
	mux.HandleFunc("POST /api/feeds/{src}/{name}/refresh", s.refreshFeed)
	mux.HandleFunc("POST /api/feeds/{src}/{name}/actions/{action}", s.feedAction)

	mux.HandleFunc("GET /api/modules", s.admin(s.listModules))
	mux.HandleFunc("GET /api/instances", s.admin(s.listInstances))
	mux.HandleFunc("PUT /api/instances/{name}", s.admin(s.putInstance))
	mux.HandleFunc("DELETE /api/instances/{name}", s.admin(s.deleteInstance))
	mux.HandleFunc("GET /api/agents", s.admin(s.listAgents))
	mux.HandleFunc("POST /api/agents", s.admin(s.createAgent))
	mux.HandleFunc("DELETE /api/agents/{name}", s.admin(s.deleteAgent))
	mux.HandleFunc("GET /api/agents/{name}/config", s.admin(s.getAgentConfig))
	mux.HandleFunc("PUT /api/agents/{name}/config", s.admin(s.putAgentConfig))
	mux.HandleFunc("GET /api/agents/{name}/fields", s.admin(s.getAgentFields))
	mux.HandleFunc("PUT /api/agents/{name}/fields", s.admin(s.putAgentFields))
	mux.HandleFunc("POST /api/agents/{name}/info", s.postAgentInfo)
	mux.HandleFunc("GET /api/rules", s.admin(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.rule()) }))
	mux.HandleFunc("PUT /api/rules", s.admin(s.putRules))
	mux.HandleFunc("GET /api/tokens", s.admin(s.listTokens))
	mux.HandleFunc("POST /api/tokens", s.admin(s.createToken))
	mux.HandleFunc("DELETE /api/tokens/{id}", s.admin(s.deleteToken))
	mux.HandleFunc("GET /api/rules/profiles", s.admin(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, logProfiles) }))
	mux.HandleFunc("GET /api/backups", s.admin(s.listBackups))
	mux.HandleFunc("PUT /api/backups/settings", s.admin(s.putBackupSettings))
	mux.HandleFunc("POST /api/backups", s.admin(s.createBackup))
	mux.HandleFunc("POST /api/backups/{name}/restore", s.admin(s.restoreBackup))
	mux.HandleFunc("GET /api/availability", s.admin(s.getAvailability))
	mux.HandleFunc("GET /api/history", s.getHistory)
	mux.HandleFunc("GET /api/query/labels", s.getQueryLabels)
	mux.HandleFunc("GET /api/query/labels/{name}/values", s.getQueryLabelValues)
	mux.HandleFunc("GET /api/query/context", s.getQueryContext)
	mux.HandleFunc("GET /api/query", s.getQuery)
	mux.HandleFunc("GET /api/query/volume", s.getQueryVolume)
	mux.HandleFunc("GET /api/query/patterns", s.getQueryPatterns)
	mux.HandleFunc("GET /api/query/fields", s.getQueryFields)
	mux.HandleFunc("GET /api/query/tail", s.getQueryTail)
	s.lokiRoutes(mux)
	mux.HandleFunc("POST /loki/api/v1/push", s.pushHandler("loki"))
	mux.HandleFunc("POST /v1/logs", s.pushHandler("otlp"))
	mux.HandleFunc("POST /api/query/delete", s.admin(s.postQueryDelete))
	mux.HandleFunc("GET /api/history/settings", s.admin(s.getHistorySettings))
	mux.HandleFunc("PUT /api/history/settings", s.admin(s.putHistorySettings))
	mux.HandleFunc("GET /api/audit", s.admin(s.getAudit))
	mux.HandleFunc("GET /api/logs", s.admin(s.getLogs))

	mux.HandleFunc("POST /api/agent/connect", s.agentConnect)
	mux.HandleFunc("POST /api/agent/upload", s.agentUpload)
	mux.HandleFunc("POST /api/agent/bye", s.agentBye)

	return securityHeaders(http.NewCrossOriginProtection().Handler(s.audited(mux)))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src * data: blob:; media-src * blob:; style-src * 'unsafe-inline'; font-src * data:; frame-src http: https:; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-cache")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func httpError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, errOffline):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// ---- auth

// bearer identifies an API token: full access (the internal token, or a server source's key
// without Runs as), or an agent (and its modules). A source key with Runs as is that user: see who.
func (s *Server) bearer(r *http.Request) (internal bool, agent string) {
	t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || t == "" {
		return false, ""
	}
	if subtle.ConstantTimeCompare([]byte(t), []byte(s.internal)) == 1 {
		return true, ""
	}
	h := hashToken(t)
	if src, ok := s.keyOwner(h); ok {
		var runAs string
		s.st.view(func(st *State) {
			if in := st.Instances[src]; in != nil {
				runAs, ok = in.RunAs, true
			} else {
				ok = false // removed meanwhile
			}
		})
		return ok && runAs == "", ""
	}
	s.st.view(func(st *State) {
		for name, a := range st.Agents {
			if subtle.ConstantTimeCompare([]byte(a.Token), []byte(h)) == 1 {
				agent = name
			}
		}
	})
	return false, agent
}

// ---- dashboards

var (
	idRe      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
	themeKeys = map[string]bool{"bg": true, "accent": true, "text": true, "cardColor": true, "cardOpacity": true,
		"blur": true, "radius": true, "gap": true, "row": true, "font": true,
		"preset": true, "base": true, "good": true, "warn": true, "bad": true, "cols": true, "showGrid": true,
		"bgType": true, "bgShape": true, "bgA": true, "bgB": true, "bgPos": true, "shader": true, "video": true,
		"sheet": true, "sheetName": true} // an imported theme: its stylesheet and name
	backgroundTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true,
		"video/mp4": true, "video/webm": true}
)

// board returns the dashboard if r may see it, or writes an error and returns nil. u is who is
// looking: the logged-in user, or on a public dashboard someone without access, as a guest who
// sees every widget and may use the buttons when OpenControls is on. access is "edit" or "view".
func (s *Server) board(w http.ResponseWriter, r *http.Request) (d *Dashboard, u *User, guest bool, access string) {
	name, u := s.who(r)
	s.st.view(func(st *State) { d = st.Dashboards[r.PathValue("slug")] })
	if d != nil {
		access = u.access(name, d)
	}
	switch {
	case d == nil:
		http.Error(w, "no such dashboard", http.StatusNotFound)
	case access != "":
	case !d.Public && u != nil:
		http.Error(w, "not allowed", http.StatusForbidden)
		d = nil
	case !d.Public:
		http.Error(w, "login required", http.StatusUnauthorized)
		d = nil
	default:
		u, guest, access = &User{Modules: []string{"*"}}, true, "view"
		if d.OpenControls {
			u.Actions = []string{"*"}
		}
	}
	return d, u, guest, access
}

// editable returns the dashboard if r may change it, or writes an error and returns nil.
func (s *Server) editable(w http.ResponseWriter, r *http.Request) (*Dashboard, *User) {
	d, u, guest, access := s.board(w, r)
	switch {
	case d == nil:
		return nil, nil
	case guest:
		http.Error(w, "login required", http.StatusUnauthorized)
		return nil, nil
	case access != "edit":
		http.Error(w, "not allowed", http.StatusForbidden)
		return nil, nil
	}
	return d, u
}

func (s *Server) listDashboards(w http.ResponseWriter, r *http.Request) {
	type item struct {
		Slug   string `json:"slug"`
		Name   string `json:"name"`
		Public bool   `json:"public"`
		Owner  string `json:"owner,omitempty"`
		Edit   bool   `json:"edit"`
	}
	name, u := s.who(r)
	out := []item{}
	s.st.view(func(st *State) {
		for _, d := range st.Dashboards {
			if a := u.access(name, d); d.Public || a != "" {
				out = append(out, item{d.Slug, d.Name, d.Public, d.Owner, a == "edit"})
			}
		}
	})
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	writeJSON(w, out)
}

func (s *Server) createDashboard(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name string }
	if !readJSON(w, r, &in) {
		return
	}
	d := &Dashboard{Name: strings.TrimSpace(in.Name), Theme: map[string]string{}, Widgets: []*Widget{}}
	if name, u := s.who(r); !u.Admin {
		d.Owner = name // an admin's dashboards are shared; anyone else's are theirs
	}
	if err := checkDashboard(d); err != nil {
		httpError(w, err)
		return
	}
	s.st.update(func(st *State) error {
		base := slugify(d.Name)
		d.Slug = base
		for i := 2; st.Dashboards[d.Slug] != nil; i++ {
			d.Slug = fmt.Sprintf("%s-%d", base, i)
		}
		st.Dashboards[d.Slug] = d
		return nil
	})
	writeJSON(w, d)
}

func slugify(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		} else {
			dash = true
		}
	}
	s := b.String()
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	if s == "" {
		s = "dashboard"
	}
	return s
}

func checkDashboard(d *Dashboard) error {
	d.Name = strings.TrimSpace(d.Name)
	if d.Name == "" || len(d.Name) > 100 {
		return errors.New("the name must be 1 to 100 characters")
	}
	if len(d.CSS) > 100_000 {
		return errors.New("the custom CSS is too long")
	}
	if d.Theme == nil {
		d.Theme = map[string]string{}
	}
	for k, v := range d.Theme {
		limit := map[string]int{"shader": 20_000, "sheet": 100_000}[k]
		if !themeKeys[k] || len(v) > max(limit, 500) {
			return fmt.Errorf("bad theme setting %q", k)
		}
	}
	cols := 12
	if c := d.Theme["cols"]; c != "" {
		if n, err := strconv.Atoi(c); err != nil || n < 4 || n > 48 {
			return errors.New("the grid needs 4 to 48 columns")
		} else {
			cols = n
		}
	}
	if len(d.Widgets) > 200 {
		return errors.New("too many widgets")
	}
	ids := map[string]bool{}
	for _, wd := range d.Widgets {
		if wd == nil || !idRe.MatchString(wd.ID) || ids[wd.ID] {
			return errors.New("bad or repeated widget id")
		}
		ids[wd.ID] = true
		wd.Module = ""
		if !validFeed(wd.Feed) {
			return fmt.Errorf("bad feed %q", wd.Feed)
		}
		if len(wd.Title) > 100 {
			return errors.New("widget title too long")
		}
		if wd.Kind != "" && !kindRe.MatchString(wd.Kind) {
			return fmt.Errorf("widget %s has a bad kind", wd.ID)
		}
		if wd.X < 0 || wd.W < 1 || wd.X+wd.W > cols || wd.Y < 0 || wd.Y > 1000 || wd.H < 1 || wd.H > 50 {
			return fmt.Errorf("widget %s is outside the grid", wd.ID)
		}
	}
	return nil
}

func validFeed(id string) bool {
	src, name, ok := strings.Cut(id, "/")
	return ok && (src == "*" || nameRe.MatchString(src)) && nameRe.MatchString(name)
}

func (s *Server) getDashboard(w http.ResponseWriter, r *http.Request) {
	d, u, guest, access := s.board(w, r)
	if d == nil {
		return
	}
	name, _ := s.who(r)
	v := struct {
		*Dashboard
		Widgets    []Widget             `json:"widgets"`
		Admin      bool                 `json:"admin"`
		Edit       bool                 `json:"edit"`
		Share      bool                 `json:"share"` // may choose who sees it: its owner and admins
		CanControl bool                 `json:"canControl"`
		Modules    map[string]*Manifest `json:"modules"`
	}{Dashboard: d, Widgets: []Widget{}, Admin: u.Admin, Edit: access == "edit", Share: !guest && (u.Admin || d.Owner == name),
		CanControl: !guest || d.OpenControls, Modules: map[string]*Manifest{}}
	for _, wd := range d.Widgets {
		c := *wd
		c.Module = s.moduleOf(c.Feed)
		if !u.canSee(c.Module) {
			continue
		}
		if m := s.manifest(c.Module); m != nil {
			mc := *m // shared, so filter a copy
			mc.Actions = slices.DeleteFunc(slices.Clone(m.Actions), func(a Action) bool { return a.Hidden || !u.canRun(c.Module, a.Name) })
			v.Modules[c.Module] = &mc
		}
		v.Widgets = append(v.Widgets, c)
	}
	writeJSON(w, v)
}

func (s *Server) putDashboard(w http.ResponseWriter, r *http.Request) {
	cur, u := s.editable(w, r)
	if cur == nil {
		return
	}
	var in Dashboard
	if !readJSON(w, r, &in) {
		return
	}
	if !u.Admin {
		in.Owner = cur.Owner // only admins hand a dashboard over
	} else if in.Owner != "" && !s.isUser(in.Owner) {
		http.Error(w, "the owner must be a user", http.StatusBadRequest)
		return
	}
	// The editor wasn't sent the widgets they can't see, so keep those as they are.
	s.st.view(func(st *State) {
		if old := st.Dashboards[r.PathValue("slug")]; old != nil {
			for _, wd := range old.Widgets {
				if !u.canSee(moduleIn(st, wd.Feed)) {
					c := *wd
					in.Widgets = append(in.Widgets, &c)
				}
			}
		}
	})
	if err := checkDashboard(&in); err != nil {
		httpError(w, err)
		return
	}
	slug := r.PathValue("slug")
	err := s.st.update(func(st *State) error {
		old := st.Dashboards[slug]
		if old == nil {
			return errNotFound
		}
		in.Slug, in.Background = slug, old.Background
		st.Dashboards[slug] = &in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.hub.reload(slug)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteDashboard(w http.ResponseWriter, r *http.Request) {
	d, _ := s.editable(w, r)
	if d == nil {
		return
	}
	if name, u := s.who(r); !u.Admin && d.Owner != name {
		http.Error(w, "only its owner or an admin can delete it", http.StatusForbidden)
		return
	}
	slug := d.Slug
	err := s.st.update(func(st *State) error {
		if st.Dashboards[slug] == nil {
			return errNotFound
		}
		delete(st.Dashboards, slug)
		for name, u := range st.Users {
			if _, ok := u.Dashboards[slug]; ok {
				nu := *u
				nu.Dashboards = maps.Clone(u.Dashboards)
				delete(nu.Dashboards, slug)
				st.Users[name] = &nu
			}
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	os.Remove(s.backgroundPath(slug))
	s.hub.reload(slug)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) backgroundPath(slug string) string {
	return filepath.Join(s.st.dir, "backgrounds", slug) // slugs are generated by slugify, so they are safe in a path
}

func (s *Server) getBackground(w http.ResponseWriter, r *http.Request) {
	d, _, _, _ := s.board(w, r)
	if d == nil {
		return
	}
	if d.Background == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", d.Background)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, s.backgroundPath(d.Slug))
}

func (s *Server) putBackground(w http.ResponseWriter, r *http.Request) {
	if d, _ := s.editable(w, r); d == nil {
		return
	}
	slug := r.PathValue("slug")
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 20<<20))
	if err != nil {
		http.Error(w, "the image is too large (20 MB at most)", http.StatusRequestEntityTooLarge)
		return
	}
	ct := http.DetectContentType(b)
	if !backgroundTypes[ct] {
		http.Error(w, "use a PNG, JPEG, GIF or WebP image, or an MP4 or WebM video", http.StatusBadRequest)
		return
	}
	err = s.st.update(func(st *State) error {
		d := st.Dashboards[slug]
		if d == nil {
			return errNotFound
		}
		if err := writeAtomic(s.backgroundPath(slug), b); err != nil {
			return err
		}
		nd := *d
		nd.Background = ct
		st.Dashboards[slug] = &nd
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) isUser(name string) (ok bool) {
	s.st.view(func(st *State) { ok = st.Users[name] != nil })
	return ok
}

// sharer returns the dashboard if r may choose who sees it: its owner or an admin.
func (s *Server) sharer(w http.ResponseWriter, r *http.Request) *Dashboard {
	d, _, guest, _ := s.board(w, r)
	if d == nil {
		return nil
	}
	if name, u := s.who(r); guest || !u.Admin && d.Owner != name {
		http.Error(w, "only its owner or an admin can share it", http.StatusForbidden)
		return nil
	}
	return d
}

// getShare lists the other users who aren't admins, with their access to the dashboard: "edit",
// "view" or "", and whether that comes from their access to every shared dashboard.
func (s *Server) getShare(w http.ResponseWriter, r *http.Request) {
	d := s.sharer(w, r)
	if d == nil {
		return
	}
	type view struct {
		Name   string `json:"name"`
		Access string `json:"access"`
		All    bool   `json:"all"` // from "*", not this dashboard
	}
	out := []view{}
	s.st.view(func(st *State) {
		for name, u := range st.Users {
			if !u.Admin && name != d.Owner {
				out = append(out, view{name, u.Dashboards[d.Slug], d.Owner == "" && u.Dashboards[d.Slug] == "" && u.Dashboards["*"] != ""})
			}
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, out)
}

// putShare sets users' access to the dashboard: {"users": {"kid": "view", "guest": ""}}.
func (s *Server) putShare(w http.ResponseWriter, r *http.Request) {
	d := s.sharer(w, r)
	if d == nil {
		return
	}
	var in struct{ Users map[string]string }
	if !readJSON(w, r, &in) {
		return
	}
	err := s.st.update(func(st *State) error {
		for name, a := range in.Users {
			u := st.Users[name]
			switch {
			case u == nil || u.Admin || name == d.Owner:
				return fmt.Errorf("%s is not a user it can be shared with", name)
			case a != "" && a != "view" && a != "edit":
				return errors.New("access must be view, edit or empty")
			}
		}
		for name, a := range in.Users {
			nu := *st.Users[name]
			nu.Dashboards = maps.Clone(nu.Dashboards)
			if a == "" {
				delete(nu.Dashboards, d.Slug)
			} else {
				nu.Dashboards[d.Slug] = a
			}
			st.Users[name] = &nu
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// events streams a dashboard's feeds to the browser as server-sent events.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	d, u, _, _ := s.board(w, r)
	if d == nil {
		return
	}
	widgets := slices.DeleteFunc(slices.Clone(d.Widgets), func(wd *Widget) bool { return !u.canSee(s.moduleOf(wd.Feed)) })
	var modules []string
	for _, wd := range widgets {
		if src, name, _ := strings.Cut(wd.Feed, "/"); src == "*" && !slices.Contains(modules, name) {
			modules = append(modules, name)
		}
	}
	var feeds []*feed
	for _, wd := range widgets {
		src, _, _ := strings.Cut(wd.Feed, "/")
		mod := s.moduleOf(wd.Feed)
		if src == "*" || mod == "" || slices.Contains(modules, mod) {
			continue // a "*/<module>" widget already gets this feed
		}
		f := s.hub.ensure(wd.Feed, mod, src != "server")
		if !slices.Contains(feeds, f) {
			feeds = append(feeds, f)
		}
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // tells nginx not to buffer the stream
	c := newClient(max(16<<20, 2*s.rule().MaxMessage))
	s.hub.subscribe(c, d.Slug, feeds, modules)
	defer s.hub.unsubscribe(c)

	rc := http.NewResponseController(w)
	bw := bufio.NewWriterSize(w, 64<<10)
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	w.WriteHeader(http.StatusOK)
	for {
		rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		frames, dropped := c.take()
		for _, b := range frames {
			bw.Write(b)
		}
		if dropped > 0 {
			fmt.Fprintf(bw, "data: {\"dropped\":%d}\n\n", dropped)
		}
		if bw.Flush() != nil || rc.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case <-c.wake:
		case <-ping.C:
			bw.WriteString(": ping\n\n")
		}
	}
}

func (s *Server) widgetOp(w http.ResponseWriter, r *http.Request) {
	d, u, guest, _ := s.board(w, r)
	if d == nil {
		return
	}
	i := slices.IndexFunc(d.Widgets, func(wd *Widget) bool { return wd.ID == r.PathValue("id") })
	if i < 0 || strings.HasPrefix(d.Widgets[i].Feed, "*/") {
		http.NotFound(w, r)
		return
	}
	mod, action := s.moduleOf(d.Widgets[i].Feed), r.PathValue("action")
	ok := u.canSee(mod) && (!guest || d.OpenControls) // to refresh
	if action != "" {
		ok = u.canRun(mod, action)
	}
	if !ok {
		if guest {
			http.Error(w, "login required", http.StatusUnauthorized)
		} else {
			http.Error(w, "not allowed", http.StatusForbidden)
		}
		return
	}
	if action != "" {
		s.respondAction(w, r, d.Widgets[i].Feed, action, nil)
	} else if err := s.refresh(d.Widgets[i].Feed); err != nil {
		httpError(w, err)
	} else {
		w.WriteHeader(http.StatusAccepted)
	}
}

// ---- feeds API, for users, for modules (with $UNIDASH_TOKEN) and for anything else with a token

// moduleOf returns which module produces a feed, or "" if unknown.
func (s *Server) moduleOf(id string) (mod string) {
	s.st.view(func(st *State) { mod = moduleIn(st, id) })
	return mod
}

func moduleIn(st *State, id string) string {
	src, name, _ := strings.Cut(id, "/")
	if src != "server" {
		return name // agents' feeds and "*/<module>" are named after the module
	}
	if in := st.Instances[name]; in != nil {
		return in.Module
	}
	if name == selfModule || name == pushModule {
		return name
	}
	return ""
}

// manifest returns a module's manifest from this server, or else from an agent that has it.
func (s *Server) manifest(mod string) *Manifest {
	if m := s.mods[mod]; m != nil {
		return &m.Manifest
	}
	switch mod {
	case selfModule:
		return &selfManifest
	case pushModule:
		return &pushManifest
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.agents {
		if m := a.mods[mod]; m != nil {
			return m
		}
	}
	return nil
}

// feedAccess lets in users who may see the feed's module (and run the action, if any), the
// server's own modules, and agents' modules when the rules allow it, except for actions.
func (s *Server) feedAccess(w http.ResponseWriter, r *http.Request, action string) bool {
	if s.allowed(r, r.PathValue("src")+"/"+r.PathValue("name"), action) {
		return true
	}
	http.Error(w, "not allowed", http.StatusForbidden)
	return false
}

// allowed says whether r may read a feed (action "") or run one of its actions; see feedAccess.
func (s *Server) allowed(r *http.Request, id, action string) bool {
	if _, u := s.who(r); u != nil {
		mod := s.moduleOf(id)
		if action == "" && u.canSee(mod) || action != "" && u.canRun(mod, action) {
			return true
		}
	}
	internal, agent := s.bearer(r)
	return internal || agent != "" && action == "" && s.rule().AgentRead
}

func (s *Server) getFeed(w http.ResponseWriter, r *http.Request) {
	if !s.feedAccess(w, r, "") {
		return
	}
	f := s.hub.lookup(r.PathValue("src") + "/" + r.PathValue("name"))
	if f == nil {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	data := make([]json.RawMessage, len(f.msgs))
	for i, m := range f.msgs {
		data[i] = f.payload(m)
	}
	out := map[string]any{"connected": !f.off, "error": f.err, "age": nil, "data": data}
	if !f.last.IsZero() {
		out["age"] = time.Since(f.last).Seconds()
	}
	f.mu.Unlock()
	writeJSON(w, out)
}

func (s *Server) refreshFeed(w http.ResponseWriter, r *http.Request) {
	if !s.feedAccess(w, r, "") {
		return
	}
	if err := s.refresh(r.PathValue("src") + "/" + r.PathValue("name")); err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// feedAction runs an action with the optional arguments in the body: {"args":{"mac":"..."}}.
func (s *Server) feedAction(w http.ResponseWriter, r *http.Request) {
	if !s.feedAccess(w, r, r.PathValue("action")) {
		return
	}
	var in struct{ Args map[string]string }
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in)
	if err == io.EOF {
		err = nil // no body, no arguments
	}
	if err == nil {
		err = checkArgs(in.Args)
	}
	if err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	s.respondAction(w, r, r.PathValue("src")+"/"+r.PathValue("name"), r.PathValue("action"), in.Args)
}

func (s *Server) respondAction(w http.ResponseWriter, r *http.Request, feedID, action string, args map[string]string) {
	out, err := s.act(r.Context(), feedID, action, args)
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, errOffline):
		httpError(w, err)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadGateway)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, out)
	}
}

// refresh makes a feed's module run now instead of waiting for its next run.
func (s *Server) refresh(id string) error {
	src, name, _ := strings.Cut(id, "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	if src == "server" {
		r := s.runners[name]
		if r == nil {
			return errNotFound
		}
		r.wake()
		return nil
	}
	a := s.agents[src]
	if a == nil {
		return errOffline
	}
	if a.mods[name] == nil {
		return errNotFound
	}
	return a.send(agentCommand{Module: name, Refresh: true})
}

// act runs one of a feed's module actions, on this server or on the agent.
func (s *Server) act(ctx context.Context, id, action string, args map[string]string) (string, error) {
	src, name, _ := strings.Cut(id, "/")
	if src == "server" {
		var inst *Instance
		s.st.view(func(st *State) { inst = st.Instances[name] })
		if inst == nil || s.mods[inst.Module] == nil {
			return "", errNotFound
		}
		m := s.mods[inst.Module]
		return m.act(ctx, m.env(s.sourceEnv(name), inst.Settings), action, args)
	}
	s.mu.Lock()
	a := s.agents[src]
	s.mu.Unlock()
	if a == nil {
		return "", errOffline
	}
	if m := a.mods[name]; m == nil || !m.hasAction(action) {
		return "", errNotFound
	}
	return s.agentAction(ctx, a, name, action, args)
}

// listFeeds lists every feed for the server's own modules ($UNIDASH_TOKEN) and, while the rules
// allow it, for agents' modules; users get the feeds of the modules they may see.
func (s *Server) listFeeds(w http.ResponseWriter, r *http.Request) {
	internal, agent := s.bearer(r)
	switch {
	case internal || agent != "" && s.rule().AgentRead:
		writeJSON(w, s.feeds(func(string) bool { return true }))
	case agent != "":
		http.Error(w, "not allowed", http.StatusForbidden)
	default:
		s.need(func(*User) bool { return true }, func(w http.ResponseWriter, r *http.Request) { // for adding widgets
			_, u := s.who(r)
			writeJSON(w, s.feeds(u.canSee))
		})(w, r)
	}
}

type feedView struct {
	ID       string    `json:"id"`
	Label    string    `json:"label"`
	Module   string    `json:"module"`
	Online   bool      `json:"online"`
	Manifest *Manifest `json:"manifest"`
}

// feeds lists the feeds of the modules that pass see.
func (s *Server) feeds(see func(module string) bool) []feedView {
	out := []feedView{}
	agents := map[string]*AgentInfo{}
	s.st.view(func(st *State) {
		for name, in := range st.Instances {
			out = append(out, feedView{ID: "server/" + name, Label: "Server · " + name, Module: in.Module, Online: true})
		}
		out = append(out, feedView{ID: "server/" + selfModule, Label: "Server · " + selfModule, Module: selfModule, Online: true},
			feedView{ID: "server/" + pushModule, Label: "Server · " + pushModule, Module: pushModule, Online: true})
		maps.Copy(agents, st.Agents)
	})
	s.mu.Lock()
	for name, a := range agents {
		_, online := s.agents[name]
		for _, mod := range a.Modules {
			out = append(out, feedView{ID: name + "/" + mod, Label: name + " · " + mod, Module: mod, Online: online && !disabled(a.Config, mod)})
		}
	}
	s.mu.Unlock()
	seen := map[string]bool{}
	for i := range out {
		out[i].Manifest = s.manifest(out[i].Module)
		if m := out[i].Manifest; m != nil {
			out[i].Label = strings.Replace(out[i].Label, " · "+out[i].Module, " · "+m.Name, 1)
			if m.Keep > 1 && !seen[out[i].Module] && out[i].Module != pushModule { // pushed logs come only to the server
				seen[out[i].Module] = true
				out = append(out, feedView{ID: "*/" + out[i].Module, Label: "All machines · " + m.Name, Module: out[i].Module, Online: true, Manifest: m})
			}
		}
	}
	out = slices.DeleteFunc(out, func(v feedView) bool { return !see(v.Module) })
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

// ---- server sources

func (s *Server) listModules(w http.ResponseWriter, r *http.Request) {
	out := map[string]*Manifest{}
	for id, m := range s.mods {
		out[id] = &m.Manifest
	}
	writeJSON(w, out)
}

func (s *Server) listInstances(w http.ResponseWriter, r *http.Request) {
	type view struct {
		Name     string            `json:"name"`
		Module   string            `json:"module"`
		Settings map[string]string `json:"settings"` // secrets left out
		RunAs    string            `json:"runAs"`
	}
	out := []view{}
	s.st.view(func(st *State) {
		for name, in := range st.Instances {
			v := view{name, in.Module, map[string]string{}, in.RunAs}
			for k, val := range in.Settings {
				if m := s.mods[in.Module]; m == nil || !m.secret(k) {
					v.Settings[k] = val
				}
			}
			out = append(out, v)
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, out)
}

func (s *Server) putInstance(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var in Instance
	if !readJSON(w, r, &in) {
		return
	}
	m := s.mods[in.Module]
	if !nameRe.MatchString(name) || m == nil || name == selfModule || name == pushModule {
		http.Error(w, "use lowercase letters, digits and dashes for the name (not unidash or push, the server's own), and an installed module", http.StatusBadRequest)
		return
	}
	var inst *Instance
	err := s.st.update(func(st *State) error {
		old := st.Instances[name]
		if old != nil && old.Module != in.Module {
			return errors.New("a source with that name already exists")
		}
		var saved map[string]string
		if old != nil {
			saved = old.Settings
		}
		set, err := checkSettings(&m.Manifest, in.Settings, saved, "server")
		if err != nil {
			return err
		}
		if in.RunAs != "" && st.Users[in.RunAs] == nil {
			return errors.New("runs as: no such user")
		}
		inst = &Instance{Module: in.Module, Settings: set, RunAs: in.RunAs}
		st.Instances[name] = inst
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.startRunner(name, inst)
	w.WriteHeader(http.StatusNoContent)
}

// sourceEnv is a server source's environment: the API with the source's key, and UNIDASH_STATE, a private folder of
// its own in the data directory for what it keeps between runs. It lasts through restarts of the source and the server.
func (s *Server) sourceEnv(name string) []string {
	env := baseEnv(s.url, s.sourceKey(name), "server")
	if dir := s.stateDir(name); nameRe.MatchString(name) && os.MkdirAll(dir, 0o700) == nil {
		env = append(env, "UNIDASH_STATE="+dir)
	}
	return env
}

// stateDir is a server source's folder, absolute: scripts run in their module's folder, so a
// relative data folder (the default "data") would point elsewhere for them.
func (s *Server) stateDir(name string) string {
	dir, err := filepath.Abs(filepath.Join(s.st.dir, "modules", name))
	if err != nil {
		return filepath.Join(s.st.dir, "modules", name)
	}
	return dir
}

func (s *Server) deleteInstance(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.st.update(func(st *State) error {
		delete(st.Instances, name)
		return nil
	})
	s.stopRunner(name)
	s.dropKey(name)
	if nameRe.MatchString(name) { // what it kept goes with it, also what it saves while stopping
		gone := func() {
			var back bool // a source with the same name was added again meanwhile
			s.st.view(func(st *State) { back = st.Instances[name] != nil })
			if !back {
				os.RemoveAll(s.stateDir(name))
			}
		}
		gone()
		time.AfterFunc(6*time.Second, gone)
	}
	if f := s.hub.lookup("server/" + name); f != nil {
		s.hub.setStatus(f, true, "removed")
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- agents and rules

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	type view struct {
		Name     string          `json:"name"`
		Online   bool            `json:"online"`
		Modules  []string        `json:"modules"`
		Received int64           `json:"received"`        // bytes since the server started
		Address  string          `json:"address"`         // of its current connection
		Info     json.RawMessage `json:"info"`            // the latest message of its built-in agent module
		Since    int64           `json:"since,omitempty"` // offline: since when, and why
		Note     string          `json:"note,omitempty"`
	}
	out := []view{}
	s.st.view(func(st *State) {
		for name, a := range st.Agents {
			out = append(out, view{Name: name, Modules: a.Modules})
		}
	})
	s.mu.Lock()
	for i := range out {
		if c := s.agents[out[i].Name]; c != nil {
			out[i].Online, out[i].Received, out[i].Address = true, c.rx.Load(), c.addr
		}
	}
	s.mu.Unlock()
	last := s.lastAvail()
	for i := range out {
		if f := s.hub.lookup(out[i].Name + "/agent"); f != nil {
			out[i].Info = f.latest()
		}
		if e, ok := last[out[i].Name]; ok && !out[i].Online {
			out[i].Since, out[i].Note = e.T, e.Note
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, out)
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name string }
	if !readJSON(w, r, &in) {
		return
	}
	if !nameRe.MatchString(in.Name) || in.Name == "server" {
		http.Error(w, "use lowercase letters, digits and dashes (and not \"server\")", http.StatusBadRequest)
		return
	}
	tok := rand.Text()
	err := s.st.update(func(st *State) error {
		if st.Agents[in.Name] != nil {
			return errors.New("an agent with that name already exists")
		}
		st.Agents[in.Name] = &AgentInfo{Token: hashToken(tok), Modules: []string{}}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, map[string]string{"name": in.Name, "token": tok, "pin": s.pin})
}

func (s *Server) deleteAgent(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.st.update(func(st *State) error {
		delete(st.Agents, name)
		return nil
	})
	s.mu.Lock()
	c := s.agents[name]
	s.mu.Unlock()
	if c != nil {
		c.kick()
	}
	w.WriteHeader(http.StatusNoContent)
}

// getAgentConfig shows an agent's module settings: its reported modules and any configured ones,
// each with its manifest when known (from the agent, else this server's module of that id).
func (s *Server) getAgentConfig(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var a *AgentInfo
	s.st.view(func(st *State) { a = st.Agents[name] })
	if a == nil {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	c := s.agents[name]
	s.mu.Unlock()
	type view struct {
		Manifest *Manifest         `json:"manifest"`
		Disabled bool              `json:"disabled"`
		Settings map[string]string `json:"settings"` // secrets left out
		Fields   []string          `json:"fields"`
	}
	out := map[string]view{}
	for _, id := range slices.Concat(a.Modules, slices.Collect(maps.Keys(a.Config))) {
		v := view{Manifest: s.agentManifest(c, id), Settings: map[string]string{}, Fields: []string{}}
		if mc := a.Config[id]; mc != nil {
			v.Disabled = mc.Disabled
			if mc.Fields != nil {
				v.Fields = mc.Fields
			}
			for k, val := range mc.Settings {
				if v.Manifest == nil || !v.Manifest.secret(k) {
					v.Settings[k] = val
				}
			}
		}
		out[id] = v
	}
	writeJSON(w, map[string]any{"online": c != nil, "modules": out})
}

// agentManifest returns a module's manifest from the connected agent c (nil when offline), else
// from this server's module of the same id.
func (s *Server) agentManifest(c *agentConn, id string) *Manifest {
	if c != nil && c.mods[id] != nil {
		return c.mods[id]
	}
	if m := s.mods[id]; m != nil {
		return &m.Manifest
	}
	return nil
}

// checkKeys validates the message keys an agent's module keeps.
func checkKeys(keys []string) error {
	if len(keys) > 50 {
		return errors.New("at most 50 fields")
	}
	for _, k := range keys {
		if k == "" || len(k) > 64 || strings.ContainsFunc(k, unicode.IsControl) {
			return fmt.Errorf("bad field %q", k)
		}
	}
	return nil
}

func disabled(cfg map[string]*AgentModule, id string) bool { return cfg[id] != nil && cfg[id].Disabled }

// showTurnedOff shows an agent's feed offline while its module is turned off, and online when on.
func (s *Server) showTurnedOff(f *feed, off bool) {
	if off {
		s.hub.setStatus(f, true, errTurnedOff.Error())
	} else {
		s.hub.setStatus(f, false, "")
	}
}

// putAgentConfig saves an agent's module settings and passes them on to the agent if it's online.
func (s *Server) putAgentConfig(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var in struct{ Modules map[string]*AgentModule }
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Modules) > 200 {
		http.Error(w, "too many modules", http.StatusBadRequest)
		return
	}
	var c *agentConn
	var was, cfg map[string]*AgentModule
	err := s.st.update(func(st *State) error {
		a := st.Agents[name]
		if a == nil {
			return errNotFound
		}
		s.mu.Lock() // the store's lock first is the allowed order
		c = s.agents[name]
		s.mu.Unlock()
		was, cfg = a.Config, map[string]*AgentModule{}
		for id, m := range in.Modules {
			if !nameRe.MatchString(id) || m == nil {
				return fmt.Errorf("bad module %q", id)
			}
			var old map[string]string
			if o := was[id]; o != nil {
				old = o.Settings
			}
			set, err := checkSettings(s.agentManifest(c, id), m.Settings, old, "agent")
			if err == nil {
				err = checkKeys(m.Fields)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
			cfg[id] = &AgentModule{Disabled: m.Disabled, Settings: set, Fields: m.Fields}
		}
		na := *a
		na.Config = cfg
		st.Agents[name] = &na
		if c != nil {
			c.sendConfig(cfg) // under the store's lock, so the agent gets changes in the order they're saved
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	if c != nil {
		for id, f := range c.feeds {
			if off := disabled(cfg, id); off != disabled(was, id) {
				s.showTurnedOff(f, off)
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) putRules(w http.ResponseWriter, r *http.Request) {
	in := *s.rule() // limits left out stay as they are
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.st.update(func(st *State) error { st.Rules = in; return nil }); err != nil {
		httpError(w, err)
		return
	}
	s.rules.Store(&in)
	s.mu.Lock() // agents learn their new spool limit
	conns := slices.Collect(maps.Values(s.agents))
	s.mu.Unlock()
	s.st.view(func(st *State) { // under the store's lock, so it can't overtake a newer setup
		for _, c := range conns {
			c.sendSetup(st.Agents[c.name])
		}
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) widgetJS(w http.ResponseWriter, r *http.Request) {
	m := s.mods[r.PathValue("name")]
	if m == nil || !m.Widget {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	http.ServeFile(w, r, filepath.Join(m.Dir, "widget.js"))
}
