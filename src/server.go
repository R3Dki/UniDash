package unidash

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
	"net/url"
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
	answers  actionCache // actioncache.go: data actions' recent answers
	ctx      context.Context
	st       *store
	mods     atomic.Pointer[modSet] // catalog.go: the modules on this server; read through modules() and mod()
	hub      *hub
	url      string  // where the server's own modules reach the API
	internal string  // API token for the server's own modules
	pin      string  // the TLS key pin agents check, or "" without built-in HTTPS
	restart  func()  // stops the server and starts it again, to load restored settings; nil in tests
	auditSQL *sql.DB // what users did, data/audit.sqlite; nil if it couldn't be opened
	pg       *sql.DB // PostgreSQL when -db is set (pgstate.go); nil otherwise

	reprovision func() // reads and applies every provisioning file again (provision.go); nil without a folder

	auditFwd *auditForwarder // sends audit entries on to a SIEM (audit.go)
	cluster  *cluster        // cluster mode (-peers, cluster.go); nil otherwise
	quota    quotas          // what limits count against (quota.go)
	bases    *profileBases   // the main port's pushes of whole profiles keep their bases here (cluster_profiles.go)
	assist   assistant       // the assistant's conversations, and the handler its tools go through (assistant.go)
	drain    drainState      // drain.go: stopping gracefully
	offsite  offsiteState    // how copying backups off-site goes (backup_offsite.go)

	lastErrMu sync.Mutex
	lastErr   map[string]string // feed → its error as last logged in events

	keyMu   sync.Mutex
	keys    map[string]string // sha256 of a server source's key → the source
	keyOf   map[string]string // source → its key
	rules   atomic.Pointer[Rules]
	logins  loginThrottle // auth.go: failed logins by user name and address
	pending sync.Map      // agent action id → chan []byte with the result
	wg      sync.WaitGroup

	mu      sync.Mutex // guards agents and runners; never held while taking st.mu
	agents  map[string]*agentConn
	runners map[string]*serverRunner

	slo sloRuntime // slo.go: the SLO alert rules each scheduler source was started with

	oncallMu   sync.Mutex    // one escalation pass at a time (oncall.go)
	oncallWake chan struct{} // makes the escalation loop look now

	modDir  string         // root's modules folder (-modules), for catalog.go and fleet.go
	policy  string         // the local policy file (-policy)
	release string         // the release bundle's binaries, offered to agents (-release, selfupdate.go)
	cat     catalogRuntime // catalog.go: how the catalogs' pulls went
	fleet   fleetRuntime   // fleet.go: requests to agents on their way

	mux     *http.ServeMux // handler's routes, unwrapped: openapi_test.go checks them against openapi.json
	places  placesDB       // places.go: where IP addresses are, when it's turned on
	started time.Time      // for GET /api/info (apiinfo.go)
}

type serverRunner struct {
	*runner
	stop context.CancelFunc
	done chan struct{} // closed once its module has stopped
}

func newServer(ctx context.Context, st *store, mods map[string]*Module, url string) *Server {
	s := &Server{ctx: ctx, st: st, url: url, internal: rand.Text(), started: time.Now(),
		agents: map[string]*agentConn{}, runners: map[string]*serverRunner{}, oncallWake: make(chan struct{}, 1)}
	s.setModules(mods, nil)
	s.drain.init(ctx)
	st.view(func(state *State) {
		r := state.Rules
		s.rules.Store(&r)
		r.usePush()
	})
	s.hub = newHub(&s.rules)
	s.hub.onStatus = s.moduleStatus
	s.openAudit()
	s.lastErr = map[string]string{}
	s.keys, s.keyOf = map[string]string{}, map[string]string{}
	s.bases = newProfileBases()
	s.bases.use(filepath.Join(st.dir, "profile-bases"))
	s.hub.orgOf, s.hub.intake = s.feedOrg, s.intake // orgs.go, quota.go
	s.hub.signals = s.publishSignals                // spanstore.go
	s.hub.late = s.lateArrived                      // slo.go
	s.hub.backfill = s.publishBackfill              // backfill.go
	if st.pg != nil {                               // follow other instances' changes (pgstate.go)
		s.pg = st.pg.db
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			st.listen(ctx, s.stateChanged)
		}()
	}
	return s
}

func (s *Server) rule() *Rules { return s.rules.Load() }

// start sets up a first dashboard on a fresh install and starts the server's modules.
func (s *Server) start() {
	s.st.update(func(st *State) error {
		if len(st.Dashboards) > 0 || len(st.Instances) > 0 || s.mod("system") == nil {
			return errUnchanged
		}
		st.Instances["system"] = &Instance{Module: "system", Settings: map[string]string{}}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home", Theme: map[string]string{},
			Widgets: []*Widget{{ID: "system", Feed: "server/system", W: 4, H: 3}}}
		return nil
	})
	s.hub.noHistory.Store(s.noHistory())
	s.openLogDB()    // refills feeds with saved history before modules add more
	s.openLogStore() // and log feeds with their lines
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.selfLoop()
	}()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.recordingLoop()
	}()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.sloLoop() // slo.go: SLOs' good and total; alerts joining incidents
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
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.reportLoop() // reports.go: scheduled reports
	}()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.oncallLoop() // oncall.go: escalation steps
	}()
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		s.catalogLoop() // catalog.go: pulls the module catalogs
	}()
	go func() {
		defer s.wg.Done()
		s.fleetLoop() // fleet.go: roll-outs to agents
	}()
	s.wg.Go(s.placesLoop) // places.go: the IP places database, when it's on

	s.startLive() // cluster_live.go: feeds from the other instances, and where server sources run
}

func (s *Server) startRunner(name string, inst *Instance) {
	s.stopRunner(name)
	m := s.mod(inst.Module)
	if m == nil {
		log.Printf("source %s: module %s is not installed", name, inst.Module)
		return
	}
	f := s.hub.ensureIn(orgID(inst.Org), "server/"+name, m.ID, false)
	f.setKeep(m.Keep)
	if !s.runsHere(name) { // in a cluster, it runs on the holder of its lease (cluster_live.go)
		return
	}
	why := m.Blocked
	if why == "" {
		s.st.view(func(st *State) { why = sourceOff(st, inst) }) // orgs.go
	}
	s.hub.setStatus(f, false, why)
	if why != "" {
		log.Printf("source %s: module %s can't run: %s", name, m.ID, why)
		return
	}
	if inst.Module == schedModule && inst.Settings["rules"] != "" { // its rules are records now (schedule_records.go)
		c := *inst
		c.Settings = s.schedMigrate(name, inst.Settings, m)
		inst = &c
	}
	r := newRunner(m, m.env(s.sourceEnv(name), s.sourceSettings(name, inst)), func() int { return s.rule().MaxMessage },
		func(line []byte) { s.hub.publish(f, line) },
		func(msg string) { s.hub.setStatus(f, false, msg) })
	if m.Push == "stdin" {
		r.in = make(chan []byte, 64) // pushes from devices (devpush.go)
	}
	ctx, stop := context.WithCancel(s.ctx)
	sr := &serverRunner{r, stop, make(chan struct{})}
	s.mu.Lock()
	s.runners[name] = sr
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(sr.done)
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
	mux.HandleFunc("GET /dashboards", page)
	mux.HandleFunc("GET /play/{slug}", page)
	mux.HandleFunc("GET /oncall", page)
	mux.HandleFunc("GET /oncall/p/{token}", page) // a notification's link (oncall.go)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /modules/{name}/widget.js", s.widgetJS)
	mux.HandleFunc("GET /modules/{name}/elements.js", s.widgetJS)

	s.placesRoutes(mux) // places.go
	mux.HandleFunc("GET /api/me", s.me)
	mux.HandleFunc("GET /api/info", s.loggedIn(s.info)) // apiinfo.go: version, uptime, what this instance is
	mux.HandleFunc("GET /api/openapi.json", s.openAPI)  // apiinfo.go: this API, described (no login)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("POST /api/password", s.password)
	// admin: of the request's organization (orgs.go), which is every admin while organizations are off;
	// serverAdmin: of the whole server.
	mux.HandleFunc("GET /api/users", s.admin(s.listUsers)) // an organization's admin gets its members
	mux.HandleFunc("PUT /api/users/{name}", s.serverAdmin(s.putUser))
	mux.HandleFunc("DELETE /api/users/{name}", s.serverAdmin(s.deleteUser))
	mux.HandleFunc("PUT /api/users/{name}/sso", s.serverAdmin(s.putUserSSO))  // auth.go: single sign-on may link it
	mux.HandleFunc("DELETE /api/users/{name}/2fa", s.serverAdmin(s.reset2FA)) // totp.go: an admin resets their two-factor login
	mux.HandleFunc("GET /api/permissions", s.admin(s.listPermissions))
	mux.HandleFunc("GET /api/logins", s.serverAdmin(s.listLogins))
	mux.HandleFunc("DELETE /api/logins/{id}", s.serverAdmin(s.deleteLogin))
	mux.HandleFunc("GET /api/login-settings", s.serverAdmin(s.getLoginSettings))
	mux.HandleFunc("PUT /api/login-settings", s.serverAdmin(s.putLoginSettings))
	s.orgRoutes(mux) // orgs.go: organizations, their members and limits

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
	mux.HandleFunc("GET /api/dashboards/{slug}/versions", s.listVersions) // versions.go
	mux.HandleFunc("GET /api/dashboards/{slug}/versions/{n}", s.getVersion)
	mux.HandleFunc("POST /api/dashboards/{slug}/versions/{n}/restore", s.restoreVersion)
	mux.HandleFunc("PUT /api/me/favorites", s.putFavorites) // playlists.go
	mux.HandleFunc("PUT /api/me/home", s.putHome)
	mux.HandleFunc("GET /api/me/2fa", s.get2FA) // totp.go: the user's own two-factor login
	mux.HandleFunc("POST /api/me/2fa/setup", s.setup2FA)
	mux.HandleFunc("POST /api/me/2fa/confirm", s.confirm2FA)
	mux.HandleFunc("POST /api/me/2fa/off", s.off2FA)
	mux.HandleFunc("POST /api/me/2fa/recovery", s.recovery2FA)
	mux.HandleFunc("GET /api/playlists", s.listPlaylists)
	mux.HandleFunc("POST /api/playlists", s.need(func(u *User) bool { return u.Admin || u.Edit }, s.createPlaylist))
	mux.HandleFunc("GET /api/playlists/{slug}", s.getPlaylist)
	mux.HandleFunc("PUT /api/playlists/{slug}", s.putPlaylist)
	mux.HandleFunc("DELETE /api/playlists/{slug}", s.deletePlaylist)

	mux.HandleFunc("GET /api/feeds", s.listFeeds)
	mux.HandleFunc("GET /api/stream", s.stream)
	mux.HandleFunc("GET /api/feeds/{src}/{name}", s.getFeed)
	mux.HandleFunc("POST /api/feeds/{src}/{name}/refresh", s.refreshFeed)
	mux.HandleFunc("POST /api/feeds/{src}/{name}/actions/{action}", s.feedAction)
	mux.HandleFunc("GET /api/feeds/{src}/{name}/records/{table}", s.feedRecords) // records.go
	mux.HandleFunc("POST /api/feeds/{src}/{name}/records/{table}", s.feedRecords)
	mux.HandleFunc("GET /api/feeds/{src}/{name}/records/{table}/{key}", s.feedRecords)
	mux.HandleFunc("PUT /api/feeds/{src}/{name}/records/{table}/{key}", s.feedRecords)
	mux.HandleFunc("DELETE /api/feeds/{src}/{name}/records/{table}/{key}", s.feedRecords)
	mux.HandleFunc("DELETE /api/feeds/{src}/{name}/settings/{key}", s.deleteMovedSetting) // settings.go
	s.terminalRoutes(mux)                                                                 // terminal.go: terminal actions, typed into from the browser

	mux.HandleFunc("GET /api/modules", s.admin(s.listModules))
	mux.HandleFunc("GET /api/instances", s.admin(s.listInstances))
	mux.HandleFunc("PUT /api/instances/{name}", s.admin(s.putInstance))
	mux.HandleFunc("DELETE /api/instances/{name}", s.admin(s.own(sourceOrg, s.deleteInstance)))
	s.devicePushRoutes(mux) // devpush.go: pushes from devices to server sources, and their keys
	mux.HandleFunc("GET /api/agents", s.admin(s.listAgents))
	mux.HandleFunc("POST /api/agents", s.admin(s.createAgent))
	mux.HandleFunc("DELETE /api/agents/{name}", s.admin(s.own(agentOrg, s.deleteAgent)))
	mux.HandleFunc("GET /api/agents/{name}/config", s.admin(s.own(agentOrg, s.getAgentConfig)))
	mux.HandleFunc("PUT /api/agents/{name}/config", s.admin(s.own(agentOrg, s.putAgentConfig)))
	mux.HandleFunc("GET /api/agents/{name}/fields", s.admin(s.own(agentOrg, s.getAgentFields)))
	mux.HandleFunc("PUT /api/agents/{name}/fields", s.admin(s.own(agentOrg, s.putAgentFields)))
	mux.HandleFunc("POST /api/agents/{name}/info", s.own(agentOrg, s.postAgentInfo))
	mux.HandleFunc("GET /api/rules", s.serverAdmin(func(w http.ResponseWriter, r *http.Request) {
		rules := *s.rule()
		rules.QueryCacheURL = hideURLPassword(rules.QueryCacheURL)
		writeJSON(w, rules)
	}))
	mux.HandleFunc("PUT /api/rules", s.serverAdmin(s.putRules))
	mux.HandleFunc("GET /api/backups", s.serverAdmin(s.listBackups))
	mux.HandleFunc("PUT /api/backups/settings", s.serverAdmin(s.putBackupSettings))
	mux.HandleFunc("POST /api/backups", s.serverAdmin(s.createBackup))
	mux.HandleFunc("POST /api/backups/{name}/restore", s.serverAdmin(s.restoreBackup))
	mux.HandleFunc("DELETE /api/backups/{name}", s.serverAdmin(s.deleteBackup))
	mux.HandleFunc("GET /api/backups/{name}/download", s.serverAdmin(s.downloadBackup)) // backup_archive.go
	mux.HandleFunc("POST /api/backups/upload", s.serverAdmin(s.uploadBackup))
	mux.HandleFunc("PUT /api/backups/encryption", s.serverAdmin(s.putBackupEncryption))
	mux.HandleFunc("GET /api/backups/offsite", s.serverAdmin(s.listOffsite)) // backup_offsite.go
	mux.HandleFunc("PUT /api/backups/offsite", s.serverAdmin(s.putOffsite))
	mux.HandleFunc("POST /api/backups/offsite/test", s.serverAdmin(s.testOffsite))
	mux.HandleFunc("POST /api/backups/offsite/{file}/import", s.serverAdmin(s.importOffsite))
	mux.HandleFunc("GET /api/availability", s.admin(s.getAvailability))
	mux.HandleFunc("GET /api/history", s.getHistory)
	s.logRoutes(mux)       // logroutes.go: queries, Loki, pushes, tokens, recording
	s.accessRoutes(mux)    // groups.go: groups and single sign-on (/api/groups, /login/oidc, /login/oidc/callback)
	s.libraryRoutes(mux)   // library.go: widgets shared by dashboards (/api/library)
	s.snapshotRoutes(mux)  // snapshots.go: frozen dashboards at /s/<key> (/api/snapshots, /api/dashboards/{slug}/snapshots)
	s.reportRoutes(mux)    // reports.go: dashboards as PDF and PNG, on a schedule (/reports, /api/reports)
	s.clusterRoutes(mux)   // cluster.go: gossip between instances, Settings → Cluster (/api/cluster)
	s.tailRoutes(mux)      // tailsample.go: Settings → Traces (/api/sampling), spans to their trace's owner
	s.oncallRoutes(mux)    // oncall.go: schedules, escalation chains, contact routes, pages (/api/oncall)
	s.assistantRoutes(mux) // assistant.go: the chat, its proposals, Settings → Assistant (/api/assistant)
	// slo.go and incidents.go: SLOs (/slo, /api/slos) and incidents (/incidents, /api/incidents)
	s.sloRoutes(mux, page)
	s.incidentRoutes(mux, page)
	// fleet.go and catalog.go: the fleet page, roll-outs and catalogs (/fleet, /api/fleet, /api/catalogs, /api/agent/fleet)
	s.fleetRoutes(mux, page)
	mux.HandleFunc("GET /api/history/settings", s.serverAdmin(s.getHistorySettings))
	mux.HandleFunc("PUT /api/history/settings", s.serverAdmin(s.putHistorySettings))
	mux.HandleFunc("GET /api/audit", s.admin(s.getAudit)) // an organization's admin gets its entries
	mux.HandleFunc("GET /api/audit/settings", s.serverAdmin(s.getAuditSettings))
	mux.HandleFunc("PUT /api/audit/settings", s.serverAdmin(s.putAuditSettings))
	mux.HandleFunc("GET /api/logs", s.admin(s.getLogs))

	mux.HandleFunc("POST /api/agent/connect", s.agentConnect)
	mux.HandleFunc("POST /api/agent/upload", s.agentUpload)
	mux.HandleFunc("POST /api/agent/bye", s.agentBye)

	s.mux = mux
	h := s.clustered(securityHeaders(http.NewCrossOriginProtection().Handler(s.audited(s.orgGate(s.provGuard(mux)))))) // roles.go, orgs.go, provision_server.go
	s.assist.api = h                                                                                                   // the assistant's tools send the viewer's requests through all of it
	return h
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src * data: blob:; media-src * blob:; style-src * 'unsafe-inline'; font-src * data:; frame-src http: https:; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-cache")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store") // answers stay out of the browser's cache, for the next person at a shared screen
		}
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
	case errors.Is(err, errOffline), errors.As(err, new(provisionedError)):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.As(err, new(quotaError)):
		http.Error(w, err.Error(), http.StatusTooManyRequests)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// ---- auth

// bearer identifies an API token: full access (the internal token, or a server source's key
// without Runs as), or an agent (and its modules). A source key with Runs as is that user: see who.
func (s *Server) bearer(r *http.Request) (internal bool, agent string) {
	if s.peerAuth(r) != "" && r.Header.Get("X-Unidash-As") == "*" { // another instance, for its own modules (cluster.go)
		return true, ""
	}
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
		"preset": true, "base": true, "good": true, "warn": true, "bad": true, "cols": true, "showGrid": true, "cards": true,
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
	case d == nil || !d.Public && u != nil && orgID(d.Org) != u.inOrg(): // another organization's: orgs.go
		http.Error(w, "no such dashboard", http.StatusNotFound)
		d = nil
	case access != "":
	case !d.Public && u != nil:
		http.Error(w, "not allowed", http.StatusForbidden)
		d = nil
	case !d.Public:
		http.Error(w, "login required", http.StatusUnauthorized)
		d = nil
	default:
		u, guest, access = s.visitor(d), true, "view"
	}
	return d, u, guest, access
}

// visitor is who someone without access is on public dashboard d: they see the modules whoever saved it last may
// see (never the audit log), and with open controls they may press what that person may press, so nobody can give
// visitors more than they have themselves. widgetOp also keeps them to visible buttons, without arguments.
func (s *Server) visitor(d *Dashboard) *User {
	v := &User{Modules: []string{}, Actions: []string{}, org: orgID(d.Org)}
	s.st.view(func(st *State) {
		by := userIn(st, d.SavedBy, v.org) // orgs.go
		if d.SavedBy == "provisioning" && d.Provisioned != "" {
			by = &User{Admin: true} // a provisioning file is the server admin's
		}
		switch {
		case by == nil:
		case by.Admin:
			v.Modules, v.Actions = []string{"*"}, []string{"*"}
		default:
			v.Modules, v.Actions = slices.Clone(by.Modules), slices.Clone(by.Actions)
		}
	})
	if !d.OpenControls {
		v.Actions = []string{}
	}
	return v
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
		Slug   string   `json:"slug"`
		Name   string   `json:"name"`
		Public bool     `json:"public"`
		Owner  string   `json:"owner,omitempty"`
		Edit   bool     `json:"edit"`
		Folder string   `json:"folder,omitempty"`
		Tags   []string `json:"tags,omitempty"`
		Star   bool     `json:"favorite,omitempty"` // the viewer's favorites and home
		Home   bool     `json:"home,omitempty"`
		Prov   string   `json:"provisioned,omitempty"`
	}
	name, u := s.who(r)
	org := 1 // without a login: organization 1's public dashboards; others' open by link only
	if u != nil {
		org = u.inOrg()
	}
	out := []item{}
	s.st.view(func(st *State) {
		for _, d := range st.Dashboards {
			if a := u.access(name, d); orgID(d.Org) == org && (d.Public || a != "") {
				out = append(out, item{d.Slug, d.Name, d.Public, d.Owner, a == "edit" && d.locked() == nil, d.Folder, d.Tags,
					u != nil && slices.Contains(u.Favorites, d.Slug), u != nil && u.Home == d.Slug, d.Provisioned})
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
	name, u := s.who(r)
	d := &Dashboard{Name: strings.TrimSpace(in.Name), Theme: map[string]string{}, Widgets: []*Widget{}, Saved: time.Now().Unix(), SavedBy: name, Org: orgTag(u.inOrg())}
	if !u.Admin {
		d.Owner = name // an admin's dashboards are shared; anyone else's are theirs
	}
	if err := checkDashboard(d); err != nil {
		httpError(w, err)
		return
	}
	err := s.st.update(func(st *State) error {
		if err := dashboardsQuota(st, orgID(d.Org), name, u); err != nil { // quota.go
			return err
		}
		base := slugify(d.Name)
		d.Slug = base
		for i := 2; st.Dashboards[d.Slug] != nil; i++ {
			d.Slug = fmt.Sprintf("%s-%d", base, i)
		}
		st.Dashboards[d.Slug] = d
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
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
	if d.Folder = strings.TrimSpace(d.Folder); len(d.Folder) > 100 || strings.ContainsFunc(d.Folder, unicode.IsControl) {
		return errors.New("the folder name is up to 100 characters")
	}
	if len(d.Tags) > 10 {
		return errors.New("a dashboard has up to 10 tags")
	}
	for i, tag := range d.Tags {
		d.Tags[i] = strings.TrimSpace(tag)
		if d.Tags[i] == "" || len(d.Tags[i]) > 40 || strings.ContainsFunc(d.Tags[i], func(r rune) bool { return r == ',' || unicode.IsControl(r) }) ||
			slices.Contains(d.Tags[:i], d.Tags[i]) {
			return errors.New("tags are 1 to 40 characters, without commas, each used once")
		}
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
	if t := d.Time; t != nil {
		now := time.Now()
		from, ok1 := rangeTime(t.From, now)
		to, ok2 := rangeTime(t.To, now)
		if !ok1 || !ok2 || !from.Before(to) {
			return errors.New(`the time range is "now", "now-6h" (s, m, h, d or w) or an RFC 3339 time each, from before to`)
		}
	}
	if len(d.Variables) > 50 {
		return errors.New("too many variables")
	}
	vars := map[string]bool{}
	for _, v := range d.Variables {
		switch {
		case v == nil || !varRe.MatchString(v.Name) || vars[v.Name]:
			return errors.New("variable names are lowercase letters, digits and _, not starting with a digit, and each used once")
		case len(v.Label) > 100 || len(v.Default) > 200 || len(v.Query) > 2000 || len(v.Values) > 500:
			return fmt.Errorf("variable %s is too long", v.Name)
		case v.Kind == "values" && !anyLabelRe.MatchString(v.LabelName):
			return fmt.Errorf("variable %s needs the name of a label", v.Name)
		case v.Kind == "custom" && len(v.Values) == 0:
			return fmt.Errorf("variable %s needs values to pick from", v.Name)
		case v.Kind != "agent" && v.Kind != "values" && v.Kind != "custom" && v.Kind != "text":
			return fmt.Errorf(`variable %s: the kind is "agent", "values", "custom" or "text"`, v.Name)
		}
		for _, x := range v.Values {
			if len(x) > 200 {
				return fmt.Errorf("variable %s has a value that's too long", v.Name)
			}
		}
		vars[v.Name] = true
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
		if wd.Feed != "query" && !validFeed(resolveFeed(wd.Feed, func(name string) (string, bool) { return "x", vars[name] })) {
			return fmt.Errorf("bad feed %q", wd.Feed)
		}
		if len(wd.Options) > 16<<10 || len(wd.Options) > 0 && (wd.Options[0] != '{' || !json.Valid(wd.Options)) {
			return fmt.Errorf("widget %s: options must be a JSON object of up to 16 KB", wd.ID)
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

var (
	varRe      = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,39}$`)
	anyLabelRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)
	varUse     = regexp.MustCompile(`\$(?:\{([a-z0-9_]+)\}|([a-z_][a-z0-9_]*))`)
	rangeUnits = map[byte]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}
)

// rangeTime reads one end of a dashboard's time range: "now", "now-<n><unit>" or an RFC 3339 time.
func rangeTime(s string, now time.Time) (time.Time, bool) {
	if s == "now" {
		return now, true
	}
	if rest, ok := strings.CutPrefix(s, "now-"); ok && len(rest) > 1 && rangeUnits[rest[len(rest)-1]] > 0 {
		n, err := strconv.Atoi(rest[:len(rest)-1])
		return now.Add(-time.Duration(n) * rangeUnits[rest[len(rest)-1]]), err == nil && n > 0 && n <= 100_000
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

// resolveFeed replaces the $variables in a widget's feed with their values; "" if one has none.
func resolveFeed(feed string, value func(name string) (string, bool)) string {
	ok := true
	out := varUse.ReplaceAllStringFunc(feed, func(m string) string {
		sub := varUse.FindStringSubmatch(m)
		v, has := value(sub[1] + sub[2])
		ok = ok && has && v != ""
		return v
	})
	if !ok {
		return ""
	}
	return out
}

// varValues are the values of a dashboard's variables for a request: ?var-<name>=<value>, else the default.
// A guest on a public dashboard only gets the variable's own choices (custom values, agents' names) or its
// default, so a $variable never shows them a feed the dashboard doesn't offer.
func (s *Server) varValues(d *Dashboard, q url.Values, guest bool) func(string) (string, bool) {
	vals := map[string]string{}
	s.st.view(func(st *State) {
		for _, v := range d.Variables {
			val := q.Get("var-" + v.Name)
			if !q.Has("var-"+v.Name) || guest && val != v.Default && !(v.Kind == "custom" && slices.Contains(v.Values, val) || v.Kind == "agent" && st.Agents[val] != nil) {
				val = v.Default
			}
			vals[v.Name] = val
		}
	})
	return func(name string) (string, bool) { v, ok := vals[name]; return v, ok }
}

// sees says whether u is shown a dashboard widget at all, to change it: a query panel to anyone logged in, a
// module's widget (even one whose $variables make it another feed) to whoever may see that module.
func sees(st *State, u *User, guest bool, feed string) bool {
	if feed == "query" {
		return u != nil && !guest
	}
	// Another organization's feed is nothing; one with $variables is checked once they have values (events).
	return u.canSee(moduleIn(st, feed)) && (strings.Contains(feed, "$") || sameOrg(u.inOrg(), feedOrgIn(st, feed)))
}

// mayAddWidgets refuses widgets u may not see (sees), but for those kept as they were: an editor can't put a feed they
// may not see on a dashboard, where viewers, visitors and reports would get it.
func mayAddWidgets(st *State, u *User, ws []*Widget, kept map[string]bool) error {
	for _, wd := range ws {
		if wd != nil && !kept[wd.ID] && !sees(st, u, false, wd.Feed) {
			return fmt.Errorf("widget %s: you may not see %s, so you can't add it", wd.ID, wd.Feed)
		}
	}
	return nil
}

// queriesNothing is a query widget that shows no data of its own, so guests on a public dashboard get it too: text,
// or the dashboard list (it lists only what its viewer may open). The viz decides, since a text widget can be
// switched to a query.
func queriesNothing(w *Widget) bool {
	var o struct{ Viz string }
	json.Unmarshal(w.Options, &o)
	return w.Feed == "query" && (w.Kind == "dashboards" || o.Viz == "text")
}

func (s *Server) getDashboard(w http.ResponseWriter, r *http.Request) {
	d, u, guest, access := s.board(w, r)
	if d == nil {
		return
	}
	if guest { // visitors don't learn who made and saved it, nor its file
		c := *d
		c.Owner, c.SavedBy, c.Prov = "", "", Prov{}
		d = &c
	}
	name, _ := s.who(r)
	v := struct {
		*Dashboard
		Widgets    []Widget             `json:"widgets"`
		Admin      bool                 `json:"admin"`
		Edit       bool                 `json:"edit"`
		Share      bool                 `json:"share"` // may choose who sees it: its owner and admins
		CanControl bool                 `json:"canControl"`
		Guest      bool                 `json:"guest,omitempty"` // a visitor of a public dashboard: buttons on its widgets' own feeds only
		Modules    map[string]*Manifest `json:"modules"`
		Writes     map[string][]string  `json:"writes,omitempty"` // module → its records tables this viewer may write (records.go)
		Agents     []string             `json:"agents,omitempty"` // the choices of "agent" variables
	}{Dashboard: d, Widgets: []Widget{}, Admin: u.Admin, Edit: access == "edit" && d.locked() == nil, Share: !guest && (u.Admin || d.Owner == name),
		CanControl: !guest || d.OpenControls, Guest: guest, Modules: map[string]*Manifest{}, Writes: map[string][]string{}}
	vals := s.varValues(d, r.URL.Query(), guest)
	s.st.view(func(st *State) {
		if !slices.ContainsFunc(d.Variables, func(v *Variable) bool { return v.Kind == "agent" }) {
			return
		}
		for name, a := range st.Agents {
			if orgID(a.Org) == orgID(d.Org) && (slices.ContainsFunc(a.Modules, u.canSee) || u.Admin) {
				v.Agents = append(v.Agents, name)
			}
		}
		slices.Sort(v.Agents)
	})
	for _, wd := range d.Widgets {
		c := *wd
		var see bool
		s.st.view(func(st *State) { see = sees(st, u, guest, c.Feed) || queriesNothing(&c) })
		if !see {
			continue
		}
		// The module of the feed its $variables make, if this viewer may see it; else it shows nothing.
		id := resolveFeed(c.Feed, vals)
		if c.Module = s.moduleOf(id); !u.canSee(c.Module) || !sameOrg(orgID(d.Org), s.feedOrg(id)) {
			c.Module = ""
		}
		if m := s.manifest(c.Module); c.Module != "" && m != nil {
			mc := *m // shared, so filter a copy
			mc.Actions = slices.DeleteFunc(slices.Clone(m.Actions), func(a Action) bool { return a.Hidden || !u.canRun(c.Module, a.Name) })
			v.Modules[c.Module] = &mc
			for _, t := range slices.Sorted(maps.Keys(m.Records)) { // a write action is often hidden, so it's said apart
				if w := m.Records[t].Write; !guest && w != "" && u.canRun(c.Module, w) && !slices.Contains(v.Writes[c.Module], t) {
					v.Writes[c.Module] = append(v.Writes[c.Module], t)
				}
			}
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
	// The editor wasn't sent the widgets they can't see, so keep those as they are; they may not add any.
	kept := map[string]bool{}
	s.st.view(func(st *State) {
		if old := st.Dashboards[r.PathValue("slug")]; old != nil {
			for _, wd := range old.Widgets {
				if !sees(st, u, false, wd.Feed) {
					c := *wd
					in.Widgets = append(in.Widgets, &c)
					kept[wd.ID] = true
				}
			}
		}
	})
	if err := checkDashboard(&in); err != nil {
		httpError(w, err)
		return
	}
	slug := r.PathValue("slug")
	name, _ := s.who(r)
	in.Saved, in.SavedBy = time.Now().Unix(), name
	var old *Dashboard
	err := s.st.update(func(st *State) error {
		if old = st.Dashboards[slug]; old == nil {
			return errNotFound
		}
		if err := old.locked(); err != nil {
			return err
		}
		in.Slug, in.Background, in.Prov, in.Org = slug, old.Background, old.Prov, old.Org
		linkLibrary(st, &in) // library.go: library widgets show their item
		if err := mayAddWidgets(st, u, in.Widgets, kept); err != nil {
			return err
		}
		if sameDashboard(old, &in) {
			old = nil // no new version for a save that changes nothing
			return errUnchanged
		}
		st.Dashboards[slug] = &in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	if old != nil {
		s.keepVersion(old)
		s.hub.reload(slug)
	}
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
		if err := st.Dashboards[slug].locked(); err != nil {
			return err
		}
		delete(st.Dashboards, slug)
		forgetDashboard(st, slug) // playlists.go: users' access, favorites and home, and playlists
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.st.putFile("backgrounds/"+slug, nil)
	s.dropVersions(slug)
	s.dropSnapshots(slug) // snapshots.go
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
		if err := d.locked(); err != nil {
			return err
		}
		if err := s.st.putFile("backgrounds/"+slug, b); err != nil {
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
		All    bool   `json:"all"`             // from "*", not this dashboard
		Group  bool   `json:"group,omitempty"` // a group, after the users
	}
	out := []view{}
	all := func(m map[string]string) bool { return d.Owner == "" && m[d.Slug] == "" && m["*"] != "" }
	org := orgID(d.Org) // its organization's members and groups (orgs.go), as they are there
	s.st.view(func(st *State) {
		for name, u := range st.Users {
			if m := membershipOf(u, org); m != nil && !u.Admin && !m.Admin && name != d.Owner {
				out = append(out, view{name, m.Dashboards[d.Slug], all(m.Dashboards), false})
			}
		}
		for name, g := range st.Groups {
			if orgID(g.Org) == org {
				out = append(out, view{name, g.Dashboards[d.Slug], all(g.Dashboards), true})
			}
		}
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[j].Group
		}
		return out[i].Name < out[j].Name
	})
	writeJSON(w, out)
}

// putShare sets users' and groups' access to the dashboard: {"users": {"kid": "view", "guest": ""}, "groups": {"tv": "view"}}.
func (s *Server) putShare(w http.ResponseWriter, r *http.Request) {
	d := s.sharer(w, r)
	if d == nil {
		return
	}
	var in struct{ Users, Groups map[string]string }
	if !readJSON(w, r, &in) {
		return
	}
	org := orgID(d.Org)
	err := s.st.update(func(st *State) error {
		for name, a := range in.Users {
			u := st.Users[name]
			switch {
			case u == nil || u.Admin || membershipOf(u, org) == nil || membershipOf(u, org).Admin || name == d.Owner:
				return fmt.Errorf("%s is not a user it can be shared with", name)
			case a != "" && a != "view" && a != "edit":
				return errors.New("access must be view, edit or empty")
			}
		}
		for name, a := range in.Groups {
			switch {
			case st.Groups[name] == nil || orgID(st.Groups[name].Org) != org:
				return fmt.Errorf("there is no group %s", name)
			case a != "" && a != "view" && a != "edit":
				return errors.New("access must be view, edit or empty")
			}
		}
		for name, a := range in.Groups {
			ng := *st.Groups[name]
			ng.Dashboards = maps.Clone(ng.Dashboards)
			if ng.Dashboards == nil {
				ng.Dashboards = map[string]string{}
			}
			if a == "" {
				delete(ng.Dashboards, d.Slug)
			} else {
				ng.Dashboards[d.Slug] = a
			}
			st.Groups[name] = &ng
		}
		for name, a := range in.Users {
			m := *membershipOf(st.Users[name], org)
			m.Dashboards = maps.Clone(m.Dashboards)
			if m.Dashboards == nil {
				m.Dashboards = map[string]string{}
			}
			if a == "" {
				delete(m.Dashboards, d.Slug)
			} else {
				m.Dashboards[d.Slug] = a
			}
			st.Users[name] = setMember(st.Users[name], org, &m)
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
	d, u, guest, _ := s.board(w, r)
	if d == nil {
		return
	}
	// The feeds the widgets show, their $variables replaced, that this viewer may see: the dashboard's
	// organization's (orgs.go). Query panels have none.
	vals := s.varValues(d, r.URL.Query(), guest)
	org := orgID(d.Org)
	var ids []string
	for _, wd := range d.Widgets {
		if id := resolveFeed(wd.Feed, vals); validFeed(id) && u.canSee(s.moduleOf(id)) && sameOrg(org, s.feedOrg(id)) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	var modules []string
	for _, id := range ids {
		if src, name, _ := strings.Cut(id, "/"); src == "*" && !slices.Contains(modules, name) {
			modules = append(modules, name)
		}
	}
	var feeds []*feed
	for _, id := range ids {
		src, _, _ := strings.Cut(id, "/")
		mod := s.moduleOf(id)
		if src == "*" || mod == "" || slices.Contains(modules, mod) {
			continue // a "*/<module>" widget already gets this feed
		}
		f := s.hub.ensureIn(org, id, mod, src != "server")
		if !slices.Contains(feeds, f) {
			feeds = append(feeds, f)
		}
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // tells nginx not to buffer the stream
	c := newClient(max(16<<20, 2*s.rule().MaxMessage))
	c.org = org
	s.hub.subscribe(c, d.Slug, feeds, modules)
	defer s.hub.unsubscribe(c)

	rc := http.NewResponseController(w)
	bw := bufio.NewWriterSize(w, 64<<10)
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	w.WriteHeader(http.StatusOK)
	bw.WriteString("retry: 1000\n\n") // the browser reconnects within a second when the stream ends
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
		case <-s.ending(): // draining, or stopping: the browser reconnects, through a load balancer to another instance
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
	var id string
	if i >= 0 {
		id = resolveFeed(d.Widgets[i].Feed, s.varValues(d, r.URL.Query(), guest)) // ?var-<name>=, like the events
	}
	if to := r.URL.Query().Get("feed"); to != "" && id != "" && r.PathValue("action") != "" { // a table row's button, on another feed of the widget's module
		// Not for visitors: a public dashboard's open buttons are its widgets', not every feed of their modules.
		if m := s.moduleOf(to); m != "" && m == s.moduleOf(id) && (!guest || to == id) {
			id = to
		} else {
			id = ""
		}
	}
	if !validFeed(id) || strings.HasPrefix(id, "*/") || !sameOrg(orgID(d.Org), s.feedOrg(id)) {
		http.NotFound(w, r)
		return
	}
	mod, action := s.moduleOf(id), r.PathValue("action")
	ok := u.canSee(mod) && (!guest || d.OpenControls) // to refresh
	if action != "" {
		ok = u.canRun(mod, action)
	}
	if m := s.manifest(mod); guest && action != "" && (m == nil || !slices.ContainsFunc(m.Actions, func(a Action) bool { return a.Name == action && !a.Hidden })) {
		ok = false // visitors press the module's buttons, never its hidden actions (data queries, sending messages)
	}
	if !ok {
		if guest {
			http.Error(w, "login required", http.StatusUnauthorized)
		} else {
			http.Error(w, "not allowed", http.StatusForbidden)
		}
		return
	}
	if s.elsewhere(w, r, id) { // its agent or runner is on another instance (cluster_live.go)
		return
	}
	if action != "" {
		var in struct{ Args map[string]string } // optional, for actions that take arguments
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in)
		if err == io.EOF {
			err = nil
		}
		if err == nil {
			err = checkArgs(in.Args)
		}
		if err != nil {
			http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
			return
		}
		if guest {
			in.Args = nil // a button as the module made it, without a visitor's own arguments
		}
		s.respondAction(w, r, id, action, in.Args)
	} else if err := s.refresh(id); err != nil {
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
	if builtinModules[name] != nil {
		return name
	}
	return ""
}

// manifest returns a module's manifest from this server, or else from an agent that has it.
func (s *Server) manifest(mod string) *Manifest {
	if m := s.mod(mod); m != nil {
		return &m.Manifest
	}
	if m := builtinModules[mod]; m != nil {
		return m
	}
	if m := s.mods.Load().all[mod]; m != nil { // on the server for agents only: its copy decides its widgets and reports
		return &m.Manifest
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
	id := r.PathValue("src") + "/" + r.PathValue("name")
	if s.allowed(r, id, action) {
		return true
	}
	if !sameOrg(s.orgOf(r), s.feedOrg(id)) {
		http.Error(w, "not found", http.StatusNotFound)
	} else {
		http.Error(w, "not allowed", http.StatusForbidden)
	}
	return false
}

// allowed says whether r may read a feed (action "") or run one of its actions; see feedAccess. Another
// organization's feed it may not (orgs.go).
func (s *Server) allowed(r *http.Request, id, action string) bool {
	return sameOrg(s.orgOf(r), s.feedOrg(id)) && s.mayRead(r, id, action)
}

// mayRead is allowed, leaving out organizations: for a stream, whose organization is its own (logapi.go).
func (s *Server) mayRead(r *http.Request, id, action string) bool {
	if _, u := s.who(r); u != nil {
		mod := s.moduleOf(id)
		if action == "" && u.canSee(mod) || action != "" && u.canRun(mod, action) {
			return true
		}
	}
	internal, agent := s.bearer(r)
	return internal || agent != "" && action == "" && s.rule().AgentRead && id != "server/"+auditModule
}

func (s *Server) getFeed(w http.ResponseWriter, r *http.Request) {
	if !s.feedAccess(w, r, "") || s.elsewhere(w, r, r.PathValue("src")+"/"+r.PathValue("name")) {
		return
	}
	f := s.hub.lookupIn(s.orgOf(r), r.PathValue("src")+"/"+r.PathValue("name"))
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
	if !s.feedAccess(w, r, "") || s.elsewhere(w, r, r.PathValue("src")+"/"+r.PathValue("name")) {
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
	if !s.feedAccess(w, r, r.PathValue("action")) || s.elsewhere(w, r, r.PathValue("src")+"/"+r.PathValue("name")) {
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
	ttl, key := s.cacheFor(feedID, action), actionKey(feedID, action, args)
	if out, ok := s.answers.get(key); ttl > 0 && ok {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, out)
		return
	}
	out, err := s.act(r.Context(), feedID, action, args)
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, errOffline):
		httpError(w, err)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadGateway)
	case s.returnsJSON(feedID, action):
		if !json.Valid([]byte(out)) {
			http.Error(w, "the module's answer isn't JSON: "+clip(out, 200), http.StatusBadGateway)
			return
		}
		if ttl > 0 {
			s.answers.put(key, out, ttl)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, out)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, out)
	}
}

// returnsJSON says whether a feed's action answers with data (returns: json) rather than a message.
func (s *Server) returnsJSON(feedID, action string) bool {
	m := s.manifest(s.moduleOf(feedID))
	return m != nil && m.returnsJSON(action)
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
		var off string
		s.st.view(func(st *State) {
			if inst = st.Instances[name]; inst != nil {
				off = sourceOff(st, inst) // orgs.go
			}
		})
		if inst == nil || s.mod(inst.Module) == nil {
			return "", errNotFound
		}
		if off != "" {
			return "", errors.New(off)
		}
		m := s.mod(inst.Module)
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
	org := s.orgOf(r)
	mine := func(list []feedView) []feedView { // its organization's (orgs.go)
		return slices.DeleteFunc(list, func(f feedView) bool { return !sameOrg(org, s.feedOrg(f.ID)) })
	}
	switch {
	case internal:
		writeJSON(w, mine(s.feeds(r.Context(), func(string) bool { return true })))
	case agent != "" && s.rule().AgentRead:
		writeJSON(w, mine(s.feeds(r.Context(), func(m string) bool { return m != auditModule }))) // agents never read the audit feed
	case agent != "":
		http.Error(w, "not allowed", http.StatusForbidden)
	default:
		s.need(func(*User) bool { return true }, func(w http.ResponseWriter, r *http.Request) { // for adding widgets
			_, u := s.who(r)
			writeJSON(w, mine(s.feeds(r.Context(), u.canSee)))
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
func (s *Server) feeds(ctx context.Context, see func(module string) bool) []feedView {
	out := []feedView{}
	agents := map[string]*AgentInfo{}
	s.st.view(func(st *State) {
		for name, in := range st.Instances {
			out = append(out, feedView{ID: "server/" + name, Label: "Server · " + name, Module: in.Module, Online: true})
		}
		for id := range builtinModules {
			out = append(out, feedView{ID: "server/" + id, Label: "Server · " + id, Module: id, Online: true})
		}
		maps.Copy(agents, st.Agents)
	})
	conn := s.connectedAgents(ctx) // cluster_agents.go: on any instance, in a cluster
	for name, a := range agents {
		c, online := conn[name]
		for _, mod := range a.Modules {
			out = append(out, feedView{ID: name + "/" + mod, Label: name + " · " + mod, Module: mod, Online: online && !disabled(a.Config, mod), Manifest: c.Modules[mod]})
		}
	}
	seen := map[string]bool{}
	for i := range out {
		if m := s.manifest(out[i].Module); m != nil || out[i].Manifest == nil { // else from the instance the agent is on
			out[i].Manifest = m
		}
		if m := out[i].Manifest; m != nil {
			out[i].Label = strings.Replace(out[i].Label, " · "+out[i].Module, " · "+m.Name, 1)
			if m.Keep > 1 && !seen[out[i].Module] && builtinModules[out[i].Module] == nil { // the server's own feeds are only on the server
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
	var allowed []string
	s.st.view(func(st *State) { allowed = st.OrgModules })
	org := max(s.orgOf(r), 1)
	out := map[string]*Manifest{}
	for id, m := range s.modules() {
		mf := m.Manifest
		if mf.Blocked == "" && org > 1 && !slices.Contains(allowed, id) {
			mf.Blocked = orgModuleOff(id) // orgs.go: its sources don't run in this organization
		}
		out[id] = &mf
	}
	writeJSON(w, out)
}

func (s *Server) listInstances(w http.ResponseWriter, r *http.Request) {
	type view struct {
		Name     string            `json:"name"`
		Module   string            `json:"module"`
		Settings map[string]string `json:"settings"` // secrets left out
		RunAs    string            `json:"runAs"`
		Internal bool              `json:"internal"`
		Off      string            `json:"off,omitempty"` // why it doesn't run (orgs.go sourceOff)
		PushKey  bool              `json:"pushKey"`       // it has a push key (devpush.go); never the key
		Prov
	}
	out := []view{}
	org := s.orgOf(r)
	s.st.view(func(st *State) {
		for name, in := range st.Instances {
			if !sameOrg(org, orgID(in.Org)) {
				continue
			}
			v := view{name, in.Module, map[string]string{}, in.RunAs, in.Internal, sourceOff(st, in), in.PushKey != "", in.Prov}
			for k, val := range in.Settings {
				if m := s.mod(in.Module); m == nil || !m.secret(k) {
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
	m := s.mod(in.Module)
	if !nameRe.MatchString(name) || m == nil || builtinModules[name] != nil {
		http.Error(w, "use lowercase letters, digits and dashes for the name (not unidash, push or recorded, the server's own), and an installed module", http.StatusBadRequest)
		return
	}
	var inst *Instance
	org := max(s.orgOf(r), 1)
	_, u := s.who(r)
	err := s.st.update(func(st *State) error {
		old := st.Instances[name]
		var saved map[string]string
		var prov Prov
		var pushKey string
		if old != nil && orgID(old.Org) != org { // another organization's (orgs.go)
			return errNameTaken
		}
		if old != nil {
			if err := old.locked(); err != nil {
				return err
			}
			saved, prov, pushKey = old.Settings, old.Prov, old.PushKey
		}
		if old != nil && old.Module != in.Module {
			return errors.New("a source with that name already exists")
		}
		set, err := checkSettings(&m.Manifest, in.Settings, saved, "server")
		if err != nil {
			return err
		}
		if (org > 1 || !u.isServerAdmin()) && !slices.Contains(st.OrgModules, in.Module) { // orgs.go: they run as the server's own user
			return errors.New(orgModuleOff(in.Module))
		}
		switch t := st.Users[in.RunAs]; {
		case in.RunAs == "":
		case old != nil && in.RunAs == old.RunAs && strings.HasPrefix(in.RunAs, deletedPrefix): // stays stopped (sourceOff)
		case t != nil && t.Admin && !u.isServerAdmin(): // orgs.go
			return errors.New("runs as: only a server admin can make a source run as a server admin")
		case !mayActAs(u, t, org):
			return errors.New("runs as: no such user")
		}
		// Only server admins allow internal addresses: an organization's admin saving it again takes that back.
		inst = &Instance{Module: in.Module, Settings: set, RunAs: in.RunAs, Prov: prov, Org: orgTag(org), Internal: in.Internal && u.isServerAdmin(), PushKey: pushKey}
		if err := alertRulesQuota(st, org, name, inst, s.schedRuleRows); err != nil { // quota.go
			return err
		}
		if old == nil {
			reborn(st, "server/"+name, org) // orgs.go
		}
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
	var public string
	var restricted bool
	s.st.view(func(st *State) {
		public = st.Login.PublicURL
		in := st.Instances[name]
		restricted = in != nil && orgID(in.Org) != 1 && !in.Internal
	})
	if public != "" { // links people open, like those in notifications; UNIDASH_URL is the address modules reach
		env = append(env, "UNIDASH_PUBLIC_URL="+public)
	}
	if restricted { // an organization's: no requests to the server itself or cloud metadata (docs/security.md)
		env = append(env, "UNIDASH_OUTBOUND=restricted")
	}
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
	err := s.st.update(func(st *State) error {
		if in := st.Instances[name]; in != nil {
			if err := in.locked(); err != nil {
				return err
			}
			bury(st, "server/"+name, in.Org) // orgs.go
		}
		delete(st.Instances, name)
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.sourceGone(name)
	w.WriteHeader(http.StatusNoContent)
}

// sourceGone stops a source removed from the state and deletes its key and folder.
func (s *Server) sourceGone(name string) {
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
		var back bool
		if s.st.view(func(st *State) { back = st.Instances[name] != nil }); !back {
			s.dropRecords("server/" + name) // records.go
		}
		gone()
		time.AfterFunc(6*time.Second, gone)
	}
	if f := s.hub.lookup("server/" + name); f != nil {
		s.hub.setStatus(f, true, "removed")
	}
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
		Instance string          `json:"instance,omitempty"` // in a cluster, the instance it's connected to
		Prov                     // provision_server.go
	}
	out := []view{}
	org := s.orgOf(r)
	s.st.view(func(st *State) {
		for name, a := range st.Agents {
			if sameOrg(org, orgID(a.Org)) {
				out = append(out, view{Name: name, Modules: a.Modules, Prov: a.Prov})
			}
		}
	})
	conn := s.connectedAgents(r.Context()) // cluster_agents.go: on any instance, in a cluster
	for i := range out {
		if c, ok := conn[out[i].Name]; ok {
			out[i].Online, out[i].Received, out[i].Address, out[i].Instance = true, c.Received, c.Address, c.Instance
		}
	}
	_, last := s.allAvail(r.Context(), "", 0) // with the other instances' in a cluster
	for i := range out {
		if f := s.hub.lookup(out[i].Name + "/agent"); f != nil {
			out[i].Info = f.latest()
		}
		if info := conn[out[i].Name].Info; info != nil {
			out[i].Info = info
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
	org := max(s.orgOf(r), 1)
	err := s.st.update(func(st *State) error {
		if st.Agents[in.Name] != nil {
			return errNameTaken // orgs.go: in this organization or another
		}
		if err := agentsQuota(st, org); err != nil { // quota.go
			return err
		}
		st.Agents[in.Name] = &AgentInfo{Token: hashToken(tok), Modules: []string{}, Org: orgTag(org)}
		reborn(st, in.Name, org) // orgs.go
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.agentMoved(in.Name) // orgs.go
	writeJSON(w, map[string]string{"name": in.Name, "token": tok, "pin": s.pin})
}

func (s *Server) deleteAgent(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.st.update(func(st *State) error {
		if a := st.Agents[name]; a != nil {
			bury(st, name, a.Org) // orgs.go
		}
		delete(st.Agents, name)
		return nil
	})
	s.mu.Lock()
	c := s.agents[name]
	s.mu.Unlock()
	if c != nil {
		c.kick()
	}
	s.dropRecords(name + "/") // records.go
	w.WriteHeader(http.StatusNoContent)
}

// getAgentConfig shows an agent's module settings: its reported modules and any configured ones,
// each with its manifest when known (from the agent, else this server's module of that id).
func (s *Server) getAgentConfig(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.elsewhere(w, r, name+"/agent") { // its manifests are where it's connected (cluster_live.go)
		return
	}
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
	res := map[string]any{"online": c != nil, "modules": out}
	if s.cluster != nil && c != nil {
		res["instance"] = s.cluster.name
	}
	writeJSON(w, res)
}

// agentManifest returns a module's manifest from the connected agent c (nil when offline), else
// from this server's module of the same id.
func (s *Server) agentManifest(c *agentConn, id string) *Manifest {
	if c != nil && c.mods[id] != nil {
		return c.mods[id]
	}
	if m := s.mod(id); m != nil {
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
	if s.elsewhere(w, r, name+"/agent") { // checked against its manifests where it's connected (cluster_live.go)
		return
	}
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
	in.QueryCacheURL = keepURLPassword(in.QueryCacheURL, s.rule().QueryCacheURL)
	if err := in.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.st.update(func(st *State) error {
		if in.Profile != st.Rules.Profile {
			st.History.useProfile(in.Profile) // history.go: shorter times for spans and profiles on a Pi
			st.Traces.useProfile(in.Profile)  // and less memory for spans waiting to be sampled
		}
		st.Rules = in
		return nil
	}); err != nil {
		httpError(w, err)
		return
	}
	s.applyRules(in)
	w.WriteHeader(http.StatusNoContent)
}

// applyRules puts saved rules into effect.
func (s *Server) applyRules(in Rules) {
	s.rules.Store(&in)
	in.usePush()
	s.mu.Lock() // agents learn their new spool limit
	conns := slices.Collect(maps.Values(s.agents))
	s.mu.Unlock()
	s.st.view(func(st *State) { // under the store's lock, so it can't overtake a newer setup
		for _, c := range conns {
			c.sendSetup(st.Agents[c.name])
		}
	})
}

// widgetJS serves a module's widget.js, or its elements.js (layout_custom.go), as the path asks.
func (s *Server) widgetJS(w http.ResponseWriter, r *http.Request) {
	m := s.mods.Load().all[r.PathValue("name")] // also modules on the server only for agents (docs/modules.md)
	file := filepath.Base(r.URL.Path)
	if m == nil || !map[string]bool{"widget.js": m.Widget, "elements.js": m.ElementsJS}[file] {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	http.ServeFile(w, r, filepath.Join(m.Dir, file))
}
