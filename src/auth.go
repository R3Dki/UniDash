package unidash

import (
	"cmp"
	"crypto/rand"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// userRe is what user and group names look like: lowercase, and also email addresses, which single
// sign-on often uses as names.
var userRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._@-]{0,63}$`)

// readOnlyRPC says whether a POST to path only reads, so a read token may send it: Pyroscope's queries and Tempo's
// streaming ones, as Grafana sends them (Connect and gRPC calls are POSTs), and Loki's series, which may be a form.
func readOnlyRPC(path string) bool {
	return strings.HasPrefix(path, "/querier.v1.QuerierService/") || strings.HasPrefix(path, "/tempopb.StreamingQuerier/") ||
		path == "/loki/api/v1/series" || path == "/api/v1/series"
}

// who returns the logged-in user as they act in the request's organization (orgs.go), with their groups'
// permissions added (see account and withGroups); nil if they aren't a member of the one it names.
func (s *Server) who(r *http.Request) (string, *User) {
	name, u, org := s.account(r)
	if u != nil {
		bound := org > 1 && s.actingAs(r) == "" // a token's, a source's or a report's organization; not another instance's request
		s.st.view(func(st *State) {
			e := actingIn(st, r, u, org)
			if bound && e != nil && e.server && membershipOf(u, org) == nil {
				c := *e // made in an organization the server admin isn't in: it acts as that organization's admin only
				c.server = false
				e = &c
			}
			u = withGroups(st, e)
		})
	}
	return name, u
}

// account returns the logged-in user, or, while login is turned off, the admin for everyone without a
// valid login. Users are replaced on change, never edited, so u can be read after unlocking. org is the
// organization its credentials act in (a token's, a source's, another instance's for it), 0 if they don't say.
func (s *Server) account(r *http.Request) (name string, u *User, org int) {
	if as, ok := r.Context().Value(runAsKey{}).(runAs); ok { // a scheduled report, as its owner (reports.go); only Go code sets it
		s.st.view(func(st *State) {
			if st.Users[as.user] != nil {
				name, u = as.user, st.Users[as.user]
			}
		})
		return name, u, as.org
	}
	if as := s.actingAs(r); as != "" { // another instance of the cluster, passing on this user's request
		org, _ = strconv.Atoi(r.Header.Get("X-Unidash-Org"))
		s.st.view(func(st *State) {
			if st.Users[as] != nil {
				name, u = as, st.Users[as]
			}
		})
		return name, u, org
	}
	if src := s.sourceOf(r); src != "" { // a server source's key: its Runs as user, never anyone else
		s.st.view(func(st *State) {
			if in := st.Instances[src]; in != nil && in.RunAs != "" && st.Users[in.RunAs] != nil {
				name, u, org = in.RunAs, st.Users[in.RunAs], orgID(in.Org)
			}
		})
		return name, u, org
	}
	if t := apiTokenOf(r); t != "" { // a program with an API token: that token's user, within its scope
		now, h := time.Now().Unix(), hashToken(t)
		s.st.view(func(st *State) {
			tok := st.Tokens[h]
			if tok == nil || tok.Expires != 0 && now >= tok.Expires || st.Users[tok.User] == nil {
				return
			}
			if tok.Scope == "read" && r.Method != http.MethodGet && r.Method != http.MethodHead && !readOnlyRPC(r.URL.Path) {
				return
			}
			name, u, org = tok.User, st.Users[tok.User], orgID(tok.Org)
		})
		if u != nil {
			return name, u, org
		}
	}
	if name, u, ok := s.proxyUser(r); ok { // a trusted reverse proxy that logged them in
		return name, u, 0
	}
	c, err := r.Cookie("session")
	now := time.Now().Unix()
	s.st.view(func(st *State) {
		if err == nil {
			if l := st.Logins[hashToken(c.Value)]; l != nil && (l.Expires == 0 || now < l.Expires) && st.Users[l.User] != nil {
				name, u = l.User, st.Users[l.User]
				return
			}
		}
		if loginOff(st) && localName(r.Host, st.Login.PublicURL) {
			for n, x := range st.Users {
				name, u = n, x
			}
		}
	})
	return name, u, 0
}

// onlyAdmin says whether the admin is the only user, which is when login may be turned off.
func onlyAdmin(st *State) bool {
	for _, u := range st.Users {
		return len(st.Users) == 1 && u.Admin
	}
	return false
}

func loginOff(st *State) bool { return st.Login.Disabled && onlyAdmin(st) }

// localName says whether host (a request's Host) names this server as only its own network can: an IP address, a
// name without dots or under .local, .lan, .home, .internal, .localhost or .home.arpa, the machine's own name, or the
// public address setting's. Only such requests are the admin while login is off, so a web page elsewhere can't point
// a name of its own at this server (DNS rebinding) and use it.
func localName(host, public string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	h = strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
	if _, err := netip.ParseAddr(h); err == nil || !strings.Contains(h, ".") {
		return true
	}
	for _, sfx := range []string{".local", ".lan", ".home", ".internal", ".localhost", ".home.arpa"} {
		if strings.HasSuffix(h, sfx) {
			return true
		}
	}
	if me, err := os.Hostname(); err == nil && strings.EqualFold(me, h) {
		return true
	}
	u, err := url.Parse(public)
	return public != "" && err == nil && strings.EqualFold(u.Hostname(), h)
}

func admins(st *State) (n int) {
	for _, u := range st.Users {
		if u.Admin {
			n++
		}
	}
	return n
}

func dropLogins(st *State, user string) {
	maps.DeleteFunc(st.Logins, func(_ string, l *Login) bool { return l.User == user })
}

// access says what the user called name may do with a dashboard: "edit", "view" or "" for nothing. Another
// organization's dashboard is nothing.
func (u *User) access(name string, d *Dashboard) string {
	switch {
	case u == nil || orgID(d.Org) != u.inOrg():
		return ""
	case u.Admin || d.Owner != "" && d.Owner == name:
		return "edit"
	case u.Dashboards[d.Slug] != "":
		return u.Dashboards[d.Slug]
	case d.Owner == "":
		return u.Dashboards["*"]
	}
	return ""
}

// canSee says whether the user may see a module's widgets and data.
func (u *User) canSee(module string) bool {
	return u != nil && (u.Admin || module != auditModule && (slices.Contains(u.Modules, "*") || slices.Contains(u.Modules, module)))
}

// canRun says whether the user may run a module's action. Only modules the user may see count.
func (u *User) canRun(module, action string) bool {
	return u.canSee(module) && (u.Admin || slices.ContainsFunc(u.Actions, func(a string) bool {
		return a == "*" || a == module+"/*" || a == module+"/"+action
	}))
}

func (s *Server) need(ok func(*User) bool, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, u := s.who(r)
		switch {
		case u == nil:
			http.Error(w, "login required", http.StatusUnauthorized)
		case !ok(u):
			http.Error(w, "not allowed", http.StatusForbidden)
		default:
			h(w, r)
		}
	}
}

func (s *Server) admin(h http.HandlerFunc) http.HandlerFunc {
	return s.need(func(u *User) bool { return u.Admin }, h)
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	var off, auto, adminPw bool
	sso := ""
	s.st.view(func(st *State) {
		off, auto, adminPw = loginOff(st) && localName(r.Host, st.Login.PublicURL), st.Login.AutoLogin, st.Login.AdminPasswordsOnly
		if st.Login.OIDC.Enabled {
			sso = cmp.Or(st.Login.OIDC.Label, "Log in with single sign-on")
		}
	})
	out := map[string]any{"user": name, "admin": u != nil && u.Admin, "create": u != nil && (u.Admin || u.Edit),
		"noLogin": off, "autoLogin": auto, "sso": sso, "adminPasswordsOnly": adminPw}
	if name != "" && u != nil {
		out["ssoLinked"] = u.SSO != "" && u.SSO != "*" // oidc.go: their account takes single sign-on
		out["invites"] = len(s.invitesFor(name))       // orgs.go: invitations waiting for an answer
		out["twoFactor"] = u.TOTP != nil               // totp.go
	}
	maps.Copy(out, s.orgInfo(name, u)) // orgs.go
	if t := s.tokenOf(r); t != nil && u != nil {
		out["token"] = map[string]any{"id": t.ID, "name": t.Name, "scope": t.Scope, "expires": t.Expires} // tokens.go
	}
	if out["serverAdmin"] == true && s.cluster != nil {
		out["cluster"] = true // Settings → Cluster (cluster.js); a single instance has no /api/cluster/status
	}
	writeJSON(w, out)
}

// dummyHash is checked for unknown user names, so the time taken doesn't tell which names exist.
var dummyHash = sync.OnceValue(func() string { return hashPassword(rand.Text()) })

// loginSlots is how many passwords are checked at once: hashing is slow on purpose, so more only queue up.
var loginSlots = make(chan struct{}, 4)

// loginThrottle slows password guessing without holding anyone else up. Each key has 5 tries free, then waits 1 s,
// 2 s, 4 s … (at most its own longest) after its last one before the next. A try counts as failed until the password
// turns out right; an hour without one forgets them.
type loginThrottle struct {
	mu    sync.Mutex
	fails map[string]loginFails
}

type loginFails struct {
	n    int
	last time.Time
}

// A tryKey is something tries are counted by, and the longest it waits after failures.
type tryKey struct {
	key  string
	most time.Duration
}

const loginFree = 5

// loginKeys are what a login's tries count against: the name from this address, the main brake (up to 15
// minutes); the address, for one guessing many names (up to 15 minutes); and the name from anywhere, for guesses
// from many addresses, only up to 30 seconds, so a stranger guessing can't keep the owner out for long.
func loginKeys(user, addr string) []tryKey {
	return []tryKey{{"pair " + user + "\x00" + addr, 15 * time.Minute}, {"addr " + addr, 15 * time.Minute}, {"user " + user, 30 * time.Second}}
}

// try counts a try for each key and returns 0, or how long one of them must still wait (counting nothing).
func (t *loginThrottle) try(now time.Time, keys []tryKey) (wait time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.fails == nil {
		t.fails = map[string]loginFails{}
	}
	if len(t.fails) > 10_000 {
		maps.DeleteFunc(t.fails, func(_ string, f loginFails) bool { return now.Sub(f.last) > time.Hour })
	}
	get := func(k string) loginFails {
		if f := t.fails[k]; now.Sub(f.last) <= time.Hour {
			return f
		}
		return loginFails{}
	}
	for _, k := range keys {
		if f := get(k.key); f.n >= loginFree {
			wait = max(wait, f.last.Add(min(time.Second<<min(f.n-loginFree, 10), k.most)).Sub(now))
		}
	}
	if wait > 0 {
		return wait
	}
	for _, k := range keys {
		t.fails[k.key] = loginFails{get(k.key).n + 1, now}
	}
	return 0
}

// right takes back the try counted for a password that was right: the name starts over, the address forgets that
// one try.
func (t *loginThrottle) right(keys []tryKey) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, k := range keys {
		if f, ok := t.fails[k.key]; ok && f.n > 1 && strings.HasPrefix(k.key, "addr ") {
			f.n--
			t.fails[k.key] = f
		} else {
			delete(t.fails, k.key)
		}
	}
}

// clientAddr is where a login comes from: the connection's address, or the last one a trusted proxy (Login →
// proxy addresses) adds to X-Forwarded-For, so people behind the proxy don't share one address's tries.
func (s *Server) clientAddr(r *http.Request) string {
	var trusted []string
	s.st.view(func(st *State) { trusted = st.Login.Proxy.Trusted })
	if vs := r.Header.Values("X-Forwarded-For"); len(vs) > 0 && trustedProxy(trusted, r) {
		f := strings.Split(vs[len(vs)-1], ",")
		if a := strings.TrimSpace(f[len(f)-1]); a != "" {
			return a
		}
	}
	return remoteHost(r)
}

// slot waits for one of loginSlots; false if the request went away first. Put it back with <-loginSlots.
func slot(r *http.Request) bool {
	select {
	case loginSlots <- struct{}{}:
		return true
	case <-r.Context().Done():
		return false
	}
}

// tooMany answers that a login must wait.
func tooMany(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
	http.Error(w, "too many failed tries: try again in "+human(max(wait.Round(time.Second), time.Second)), http.StatusTooManyRequests)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		User, Password string
		Remember       bool
		loginStep      // totp.go: the second step, with the first's ticket
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Ticket != "" {
		s.loginCode(w, r, in.loginStep, in.Remember)
		return
	}
	keys := loginKeys(in.User, s.clientAddr(r))
	if wait := s.logins.try(time.Now(), keys); wait > 0 {
		tooMany(w, wait)
		return
	}
	if !slot(r) {
		return
	}
	defer func() { <-loginSlots }()
	hash, auto, adminOnly := "", false, false
	s.st.view(func(st *State) {
		if u := st.Users[in.User]; u != nil {
			hash, adminOnly = u.Password, !u.Admin && st.Login.AdminPasswordsOnly
		}
		auto = st.Login.AutoLogin
	})
	if ok := checkPassword(cmp.Or(hash, dummyHash()), in.Password); !ok || hash == "" {
		s.logAudit(auditEntry{User: in.User, Device: device(r), What: "Failed to log in", Error: "wrong user name or password"})
		http.Error(w, "wrong user name or password", http.StatusUnauthorized)
		return
	}
	s.logins.right(keys)
	if adminOnly {
		s.logAudit(auditEntry{User: in.User, Device: device(r), What: "Failed to log in", Error: "passwords are for admins only"})
		http.Error(w, "passwords are for admins only here; log in with single sign-on", http.StatusForbidden)
		return
	}
	if s.login2FA(w, r, in.User, hash) { // totp.go: a code first
		return
	}
	l, err := s.session(w, r, in.User, "", in.Remember && auto, func(st *State) error {
		if st.Users[in.User].Password != hash {
			return errors.New("the user just changed, try again")
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	what := "Logged in"
	if l.Expires == 0 {
		what += ", automatically from now on on this device"
	}
	s.logAudit(auditEntry{User: in.User, Device: l.Device, What: what, OK: true})
	w.WriteHeader(http.StatusNoContent)
}

// session logs r's browser in as user: a session cookie and an entry in the logins list. via says how
// ("" for a password); forever is automatic login on that device. check, if given, runs under the state
// lock first and can refuse.
func (s *Server) session(w http.ResponseWriter, r *http.Request, user, via string, forever bool, check func(*State) error) (*Login, error) {
	tok, now := rand.Text(), time.Now()
	l := &Login{User: user, Device: device(r), Created: now.Unix(), Via: via}
	c := &http.Cookie{Name: "session", Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r)}
	if forever {
		c.MaxAge = 10 * 365 * 24 * 3600
	} else {
		l.Expires = now.Add(7 * 24 * time.Hour).Unix()
	}
	err := s.st.update(func(st *State) error {
		if st.Users[user] == nil {
			return errors.New("the user just changed, try again")
		}
		if check != nil {
			if err := check(st); err != nil {
				return err
			}
		}
		maps.DeleteFunc(st.Logins, func(_ string, x *Login) bool {
			return x.Expires != 0 && x.Expires < now.Unix() || st.Users[x.User] == nil
		})
		st.Logins[hashToken(tok)] = l
		return nil
	})
	if err != nil {
		return nil, err
	}
	http.SetCookie(w, c)
	return l, nil
}

var (
	browsers = [][2]string{{"Edg/", "Edge"}, {"OPR/", "Opera"}, {"Firefox/", "Firefox"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"}}
	systems  = [][2]string{{"Windows", "Windows"}, {"Android", "Android"}, {"iPhone", "iPhone"}, {"iPad", "iPad"},
		{"Mac OS", "macOS"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"}}
)

// device describes where a login came from: a rough browser and system, and the address. Behind a
// reverse proxy that address is the proxy's; X-Forwarded-For can't be trusted.
func device(r *http.Request) string {
	ua := r.UserAgent()
	pick := func(names [][2]string) string {
		for _, n := range names {
			if strings.Contains(ua, n[0]) {
				return n[1]
			}
		}
		return "unknown"
	}
	return clip(pick(browsers)+" on "+pick(systems)+", "+remoteHost(r), 100)
}

// remoteHost returns the address a request came from, without the port: for one another instance of the cluster
// passed on (roles.go's forward), the address it came to that instance from, which the signature covers.
func remoteHost(r *http.Request) string {
	if c := r.Header.Get("X-Unidash-Client"); c != "" && r.Context().Value(peerKey{}) != nil {
		return c
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("session"); err == nil {
		s.st.update(func(st *State) error {
			delete(st.Logins, hashToken(c.Value))
			return nil
		})
	}
	http.SetCookie(w, &http.Cookie{Name: "session", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

// password changes the logged-in user's own password. Only a person logged in may: a program's token or key
// mustn't take over its user's login (an admin resets another's with PUT /api/users/{name}).
func (s *Server) password(w http.ResponseWriter, r *http.Request) {
	if byKey(r) {
		http.Error(w, "change your password in the web app; an API token can't", http.StatusForbidden)
		return
	}
	name, _ := s.who(r)
	if name == "" {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	var in struct{ Old, New string }
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.New) < 8 {
		http.Error(w, "the new password needs at least 8 characters", http.StatusBadRequest)
		return
	}
	keys := loginKeys(name, s.clientAddr(r))
	if wait := s.logins.try(time.Now(), keys); wait > 0 { // the same tries as logging in
		tooMany(w, wait)
		return
	}
	if !slot(r) {
		return
	}
	defer func() { <-loginSlots }()
	// Hashing is slow, so it happens outside the state lock that every request needs.
	var cur string
	s.st.view(func(st *State) {
		if u := st.Users[name]; u != nil {
			cur = u.Password
		}
	})
	if !checkPassword(cur, in.Old) {
		http.Error(w, "the current password is wrong", http.StatusBadRequest)
		return
	}
	s.logins.right(keys)
	hash := hashPassword(in.New)
	err := s.st.update(func(st *State) error {
		u := st.Users[name]
		if u == nil || u.Password != cur {
			return errors.New("the password just changed elsewhere, try again")
		}
		nu := *u
		nu.Password = hash
		st.Users[name] = &nu
		dropLogins(st, name) // log out everywhere
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- users, logins and login settings (admins only)

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	type view struct {
		Name       string            `json:"name"`
		Admin      bool              `json:"admin"`
		Edit       bool              `json:"edit"`
		Modules    []string          `json:"modules"`
		Actions    []string          `json:"actions"`
		Dashboards map[string]string `json:"dashboards"`
		Groups     []string          `json:"groups"`
		Password   bool              `json:"password"`      // has one; single sign-on users may not
		SSO        string            `json:"sso,omitempty"` // single sign-on: "linked", "next" (its next one links it) or ""
		TwoFactor  bool              `json:"twoFactor"`     // totp.go: has it on
		Require2FA bool              `json:"require2fa"`    // must have it, by their own setting
		Prov                         // provision_server.go
	}
	out := []view{}
	_, me := s.who(r)
	s.st.view(func(st *State) {
		for name, u := range st.Users {
			if !me.isServerAdmin() { // an organization's admin gets its members, as they are there (orgs.go)
				if membershipOf(u, me.inOrg()) == nil {
					continue
				}
				u = effective(u, me.inOrg())
			}
			out = append(out, view{name, u.Admin, u.Edit, append([]string{}, u.Modules...), append([]string{}, u.Actions...), maps.Clone(u.Dashboards),
				append([]string{}, u.Groups...), u.Password != "", ssoState(u.SSO), u.TOTP != nil, u.Require2FA, u.Prov})
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, out)
}

func (s *Server) putUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var in struct {
		Password         string
		Admin, Edit      bool
		Modules, Actions []string
		Dashboards       map[string]string
		Groups           []string // nil keeps them
		Require2FA       *bool    // nil keeps it (totp.go)
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := checkUser(name, in.Password, in.Modules, in.Actions, in.Dashboards); err != nil {
		httpError(w, err)
		return
	}
	hash := ""
	if in.Password != "" {
		hash = hashPassword(in.Password)
	}
	err := s.st.update(func(st *State) error {
		old := st.Users[name]
		switch {
		case old == nil && hash == "" && !st.Login.OIDC.Enabled && st.Login.Proxy.Header == "":
			return errors.New("a new user needs a password")
		case old != nil && old.Admin && !in.Admin && admins(st) == 1:
			return errors.New("there must be at least one admin")
		case old == nil:
			if err := usersQuota(st, 1); err != nil { // quota.go: a new user is in organization 1
				return err
			}
		}
		u := &User{}
		if old != nil {
			*u = *old // what this form doesn't set, like their favorites, stays
		}
		u.Password, u.Admin, u.Edit = hash, in.Admin, in.Edit
		u.Modules, u.Actions, u.Dashboards = append([]string{}, in.Modules...), append([]string{}, in.Actions...), map[string]string{}
		for slug, a := range in.Dashboards { // these are organization 1's (orgs.go)
			if d := st.Dashboards[slug]; slug == "*" || d != nil && orgID(d.Org) == 1 { // a dashboard deleted meanwhile drops out
				u.Dashboards[slug] = a
			}
		}
		if in.Groups != nil {
			u.Groups = []string{}
			for _, g := range in.Groups {
				if st.Groups[g] == nil || orgID(st.Groups[g].Org) != 1 {
					return errors.New("no group " + g)
				}
				u.Groups = append(u.Groups, g)
			}
			slices.Sort(u.Groups)
			u.Groups = slices.Compact(u.Groups)
		}
		if in.Require2FA != nil {
			u.Require2FA = *in.Require2FA
		}
		if hash == "" && old != nil {
			u.Password = old.Password
		} else if hash != "" {
			dropLogins(st, name)
		}
		forgetLeftOrgs(st, name, old, u, time.Now()) // oncall.go: no longer an admin, so out of organizations they weren't in
		st.Users[name] = u
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func ssoState(v string) string {
	switch v {
	case "":
		return ""
	case "*":
		return "next"
	}
	return "linked"
}

// putUserSSO lets a user's next single sign-on link their account, or unlinks it: {"link": true}. An account with a
// password takes single sign-on only once linked (oidc.go ssoAccount).
func (s *Server) putUserSSO(w http.ResponseWriter, r *http.Request) {
	var in struct{ Link bool }
	if !readJSON(w, r, &in) {
		return
	}
	name := r.PathValue("name")
	err := s.st.update(func(st *State) error {
		u := st.Users[name]
		if u == nil {
			return errNotFound
		}
		nu := *u
		if nu.SSO = ""; in.Link {
			nu.SSO = "*"
		}
		st.Users[name] = &nu
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func checkUser(name, password string, modules, actions []string, dashboards map[string]string) error {
	if !userRe.MatchString(name) {
		return errors.New("use lowercase letters, digits, dashes, dots, underscores and @ for the name")
	}
	if password != "" && len(password) < 8 {
		return errors.New("the password needs at least 8 characters")
	}
	for _, m := range modules {
		if m != "*" && !nameRe.MatchString(m) {
			return errors.New("bad module " + m)
		}
	}
	for _, a := range actions {
		mod, act, ok := strings.Cut(a, "/")
		if a != "*" && !(ok && nameRe.MatchString(mod) && (act == "*" || nameRe.MatchString(act))) {
			return errors.New("bad action " + a)
		}
	}
	for slug, a := range dashboards {
		if a != "view" && a != "edit" || len(slug) > 64 {
			return errors.New("dashboard access must be view or edit")
		}
	}
	return nil
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var gone, stopped []string // their own dashboards; sources that ran as them
	err := s.st.update(func(st *State) error {
		u := st.Users[name]
		if u == nil {
			return errNotFound
		}
		if u.Admin && admins(st) == 1 {
			return errors.New("there must be at least one admin")
		}
		delete(st.Users, name)
		dropLogins(st, name)
		forgetOnCallUser(st, name, 0, time.Now()) // oncall.go
		// Nothing of theirs passes to a new user of that name: their tokens, own dashboards and invitations go; what
		// runs as them (sources, reports) runs as nobody, stopped until an admin picks someone (deletedName); what they
		// made for others (playlists, library widgets) becomes admins'.
		maps.DeleteFunc(st.Tokens, func(_ string, t *APIToken) bool { return t.User == name })
		maps.DeleteFunc(st.Invites, func(_ string, x *Invite) bool { return x.User == name }) // orgs.go
		for id, in := range st.Instances {
			if in.RunAs == name {
				c := *in
				c.RunAs = deletedPrefix + name
				st.Instances[id] = &c
				stopped = append(stopped, id)
			}
		}
		for id, rp := range st.Reports {
			if rp.Owner == name {
				c := *rp
				c.Owner = deletedPrefix + name
				st.Reports[id] = &c
			}
		}
		for id, p := range st.Playlists {
			if p.Owner == name {
				c := *p
				c.Owner = ""
				st.Playlists[id] = &c
			}
		}
		for id, it := range st.Library {
			if it.Owner == name {
				c := *it
				c.Owner = ""
				st.Library[id] = &c
			}
		}
		for slug, d := range st.Dashboards {
			if d.Owner == name && d.locked() == nil {
				delete(st.Dashboards, slug)
				forgetDashboard(st, slug) // playlists.go
				gone = append(gone, slug)
			}
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	for _, slug := range gone { // as deleteDashboard
		s.st.putFile("backgrounds/"+slug, nil)
		s.dropVersions(slug)
		s.dropSnapshots(slug)
		s.hub.reload(slug)
	}
	for _, src := range stopped { // they stop, saying why (sourceOff)
		var in *Instance
		s.st.view(func(st *State) { in = st.Instances[src] })
		if in != nil {
			s.startRunner(src, in)
		}
	}
	if db, err := s.snapshotDB(); err == nil { // snapshots.go: the links they took aren't listed for a new user of the name
		db.Exec(`UPDATE _snapshots SET "user" = ? WHERE "user" = ?`, deletedPrefix+name, name)
	}
	if db, err := s.assistantDB(); err == nil { // assistant.go: their conversations
		db.Exec(`DELETE FROM _assistant WHERE "user" = ?`, name)
		db.Exec(`DELETE FROM _assistant_proposals WHERE conv NOT IN (SELECT id FROM _assistant)`)
	}
	w.WriteHeader(http.StatusNoContent)
}

// listPermissions lists every module known, installed here or reported by an agent, with its
// actions, for choosing what a user may do.
func (s *Server) listPermissions(w http.ResponseWriter, r *http.Request) {
	type mod struct {
		Name    string   `json:"name"`
		Actions []Action `json:"actions"`
	}
	ids := slices.Collect(maps.Keys(s.modules()))
	org, mine := s.orgOf(r), map[string]bool{}
	s.st.view(func(st *State) {
		for name, a := range st.Agents {
			if sameOrg(org, orgID(a.Org)) { // its organization's agents (orgs.go)
				ids = append(ids, a.Modules...)
				mine[name] = true
			}
		}
	})
	s.mu.Lock()
	for name, a := range s.agents {
		if mine[name] {
			ids = slices.AppendSeq(ids, maps.Keys(a.mods))
		}
	}
	s.mu.Unlock()
	out := map[string]mod{}
	for _, id := range ids {
		m := mod{id, []Action{}}
		if mf := s.manifest(id); mf != nil {
			m = mod{mf.Name, slices.DeleteFunc(append(m.Actions, mf.Actions...), func(a Action) bool { return a.Hidden })}
		}
		out[id] = m
	}
	out["oncall"] = mod{"On-call", []Action{{Name: "page", Label: "Page an escalation chain"}}} // oncall.go's mayPage
	writeJSON(w, map[string]any{"modules": out})
}

func (s *Server) listLogins(w http.ResponseWriter, r *http.Request) {
	type view struct {
		ID      string `json:"id"`
		User    string `json:"user"`
		Device  string `json:"device"`
		Created int64  `json:"created"`
		Expires int64  `json:"expires"`
		Current bool   `json:"current"`
		Via     string `json:"via"`
	}
	cur := ""
	if c, err := r.Cookie("session"); err == nil {
		cur = hashToken(c.Value)
	}
	now := time.Now().Unix()
	out := []view{}
	s.st.view(func(st *State) {
		for id, l := range st.Logins {
			if l.Expires == 0 || now < l.Expires {
				out = append(out, view{id, l.User, l.Device, l.Created, l.Expires, id == cur, l.Via})
			}
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Created > out[j].Created })
	writeJSON(w, out)
}

func (s *Server) deleteLogin(w http.ResponseWriter, r *http.Request) {
	s.st.update(func(st *State) error {
		delete(st.Logins, r.PathValue("id"))
		return nil
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getLoginSettings(w http.ResponseWriter, r *http.Request) {
	var v struct {
		LoginSettings
		OnlyAdmin bool   `json:"onlyAdmin"`
		HasSecret bool   `json:"hasSecret"` // the client secret itself never leaves the server
		Callback  string `json:"callback"`  // the redirect URI to register at the provider
	}
	s.st.view(func(st *State) { v.LoginSettings, v.OnlyAdmin = st.Login, onlyAdmin(st) })
	v.HasSecret, v.OIDC.ClientSecret = v.OIDC.ClientSecret != "", ""
	v.Callback = baseURL(r, v.LoginSettings) + "/login/oidc/callback"
	writeJSON(w, v)
}

func (s *Server) putLoginSettings(w http.ResponseWriter, r *http.Request) {
	var in LoginSettings
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.check(); err != nil {
		httpError(w, err)
		return
	}
	err := s.st.update(func(st *State) error {
		if in.Disabled && !st.Login.Disabled && !onlyAdmin(st) {
			return errors.New("login can only be turned off while the admin is the only user")
		}
		if in.OIDC.ClientSecret == "" && in.OIDC.Issuer == st.Login.OIDC.Issuer { // empty keeps it, but never for another provider
			in.OIDC.ClientSecret = st.Login.OIDC.ClientSecret
		}
		st.Login = in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var headerRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// check says what's wrong with the login settings, if anything.
func (l *LoginSettings) check() error {
	o, p := l.OIDC, l.Proxy
	if l.PublicURL != "" && !webURL(l.PublicURL) {
		return errors.New("the public address must look like https://dash.example.com")
	}
	if o.Enabled && (!webURL(o.Issuer) || o.ClientID == "") {
		return errors.New("single sign-on needs the provider's issuer address and a client ID")
	}
	if o.Scopes != "" && !slices.Contains(strings.Fields(o.Scopes), "openid") {
		return errors.New("the scopes must include openid")
	}
	if len(o.Label) > 100 || len(o.UserClaim) > 100 || len(o.GroupsClaim) > 100 || len(l.GroupMap) > 1000 {
		return errors.New("a single sign-on setting is too long")
	}
	for _, h := range []string{p.Header, p.GroupsHeader} {
		if h != "" && !headerRe.MatchString(h) {
			return errors.New("bad header name " + clip(h, 64))
		}
	}
	if err := check2FAReq(l.Require2FA); err != nil || l.Grace2FA < 0 || l.Grace2FA > 365 {
		return cmp.Or(err, errors.New("the days to put two-factor login off are 0 to 365"))
	}
	if p.Header != "" && len(p.Trusted) == 0 {
		return errors.New("logging in through a proxy needs the proxy's addresses")
	}
	for _, t := range p.Trusted {
		if _, err := netip.ParsePrefix(t); err != nil {
			if _, err := netip.ParseAddr(t); err != nil {
				return errors.New("not an address or CIDR: " + clip(t, 64))
			}
		}
	}
	return nil
}

// ---- server sources' keys

// sourceKey returns the API key a server source's module gets as $UNIDASH_TOKEN, made on first
// use. Keys live as long as the server process.
func (s *Server) sourceKey(name string) string {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if k := s.keyOf[name]; k != "" {
		return k
	}
	k := rand.Text()
	s.keyOf[name], s.keys[hashToken(k)] = k, name
	return k
}

func (s *Server) keyOwner(hash string) (string, bool) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	name, ok := s.keys[hash]
	return name, ok
}

func (s *Server) dropKey(name string) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	delete(s.keys, hashToken(s.keyOf[name]))
	delete(s.keyOf, name)
}

// sourceOf returns the server source whose key r carries, or "".
func (s *Server) sourceOf(r *http.Request) string {
	t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || t == "" {
		return ""
	}
	name, _ := s.keyOwner(hashToken(t))
	return name
}
