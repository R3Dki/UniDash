package main

import (
	"cmp"
	"crypto/rand"
	"errors"
	"maps"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// who returns the logged-in user, or, while login is turned off, the admin for everyone without a
// valid login. Users are replaced on change, never edited, so u can be read after unlocking.
func (s *Server) who(r *http.Request) (name string, u *User) {
	if src := s.sourceOf(r); src != "" { // a server source's key: its Runs as user, never anyone else
		s.st.view(func(st *State) {
			if in := st.Instances[src]; in != nil && in.RunAs != "" && st.Users[in.RunAs] != nil {
				name, u = in.RunAs, st.Users[in.RunAs]
			}
		})
		return name, u
	}
	if t := apiTokenOf(r); t != "" { // a program with an API token: that token's user, within its scope
		now, h := time.Now().Unix(), hashToken(t)
		s.st.view(func(st *State) {
			tok := st.Tokens[h]
			if tok == nil || tok.Expires != 0 && now >= tok.Expires || st.Users[tok.User] == nil {
				return
			}
			if tok.Scope == "read" && r.Method != http.MethodGet && r.Method != http.MethodHead {
				return
			}
			name, u = tok.User, st.Users[tok.User]
		})
		if u != nil {
			return name, u
		}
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
		if loginOff(st) {
			for n, x := range st.Users {
				name, u = n, x
			}
		}
	})
	return name, u
}

// onlyAdmin says whether the admin is the only user, which is when login may be turned off.
func onlyAdmin(st *State) bool {
	for _, u := range st.Users {
		return len(st.Users) == 1 && u.Admin
	}
	return false
}

func loginOff(st *State) bool { return st.Login.Disabled && onlyAdmin(st) }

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

// access says what the user called name may do with a dashboard: "edit", "view" or "" for nothing.
func (u *User) access(name string, d *Dashboard) string {
	switch {
	case u == nil:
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
	return u != nil && (u.Admin || slices.Contains(u.Modules, "*") || slices.Contains(u.Modules, module))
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
	var off, auto bool
	s.st.view(func(st *State) { off, auto = loginOff(st), st.Login.AutoLogin })
	writeJSON(w, map[string]any{"user": name, "admin": u != nil && u.Admin, "create": u != nil && (u.Admin || u.Edit),
		"noLogin": off, "autoLogin": auto})
}

// dummyHash is checked for unknown user names, so the time taken doesn't tell which names exist.
var dummyHash = sync.OnceValue(func() string { return hashPassword(rand.Text()) })

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		User, Password string
		Remember       bool
	}
	if !readJSON(w, r, &in) {
		return
	}
	// One attempt at a time, with a pause after a wrong one, keeps guessing slow.
	if !s.loginMu.TryLock() {
		http.Error(w, "too many attempts, try again in a moment", http.StatusTooManyRequests)
		return
	}
	defer s.loginMu.Unlock()
	hash, auto := "", false
	s.st.view(func(st *State) {
		if u := st.Users[in.User]; u != nil {
			hash = u.Password
		}
		auto = st.Login.AutoLogin
	})
	if ok := checkPassword(cmp.Or(hash, dummyHash()), in.Password); !ok || hash == "" {
		s.logAudit(auditEntry{User: in.User, Device: device(r), What: "Failed to log in", Error: "wrong user name or password"})
		time.Sleep(time.Second)
		http.Error(w, "wrong user name or password", http.StatusUnauthorized)
		return
	}
	tok, now := rand.Text(), time.Now()
	l := &Login{User: in.User, Device: device(r), Created: now.Unix()}
	c := &http.Cookie{Name: "session", Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r)}
	if in.Remember && auto {
		c.MaxAge = 10 * 365 * 24 * 3600
	} else {
		l.Expires = now.Add(7 * 24 * time.Hour).Unix()
	}
	err := s.st.update(func(st *State) error {
		if u := st.Users[in.User]; u == nil || u.Password != hash {
			return errors.New("the user just changed, try again")
		}
		maps.DeleteFunc(st.Logins, func(_ string, x *Login) bool {
			return x.Expires != 0 && x.Expires < now.Unix() || st.Users[x.User] == nil
		})
		st.Logins[hashToken(tok)] = l
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	http.SetCookie(w, c)
	what := "Logged in"
	if l.Expires == 0 {
		what += ", automatically from now on on this device"
	}
	s.logAudit(auditEntry{User: in.User, Device: l.Device, What: what, OK: true})
	w.WriteHeader(http.StatusNoContent)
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

// remoteHost returns the address a request came from, without the port.
func remoteHost(r *http.Request) string {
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

// password changes the logged-in user's own password.
func (s *Server) password(w http.ResponseWriter, r *http.Request) {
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
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	// Hashing is slow, so it happens outside the state lock that every request needs.
	var cur string
	s.st.view(func(st *State) {
		if u := st.Users[name]; u != nil {
			cur = u.Password
		}
	})
	if !checkPassword(cur, in.Old) {
		time.Sleep(time.Second)
		http.Error(w, "the current password is wrong", http.StatusBadRequest)
		return
	}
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
	}
	out := []view{}
	s.st.view(func(st *State) {
		for name, u := range st.Users {
			out = append(out, view{name, u.Admin, u.Edit, append([]string{}, u.Modules...), append([]string{}, u.Actions...), maps.Clone(u.Dashboards)})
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
		case old == nil && hash == "":
			return errors.New("a new user needs a password")
		case old != nil && old.Admin && !in.Admin && admins(st) == 1:
			return errors.New("there must be at least one admin")
		}
		u := &User{Password: hash, Admin: in.Admin, Edit: in.Edit,
			Modules: append([]string{}, in.Modules...), Actions: append([]string{}, in.Actions...), Dashboards: map[string]string{}}
		for slug, a := range in.Dashboards {
			if slug == "*" || st.Dashboards[slug] != nil { // a dashboard deleted meanwhile drops out
				u.Dashboards[slug] = a
			}
		}
		if hash == "" {
			u.Password = old.Password
		} else {
			dropLogins(st, name)
		}
		st.Users[name] = u
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func checkUser(name, password string, modules, actions []string, dashboards map[string]string) error {
	if !nameRe.MatchString(name) {
		return errors.New("use lowercase letters, digits and dashes for the name")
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
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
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
	ids := slices.Collect(maps.Keys(s.mods))
	s.st.view(func(st *State) {
		for _, a := range st.Agents {
			ids = append(ids, a.Modules...)
		}
	})
	s.mu.Lock()
	for _, a := range s.agents {
		ids = slices.AppendSeq(ids, maps.Keys(a.mods))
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
				out = append(out, view{id, l.User, l.Device, l.Created, l.Expires, id == cur})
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
		OnlyAdmin bool `json:"onlyAdmin"`
	}
	s.st.view(func(st *State) { v.LoginSettings, v.OnlyAdmin = st.Login, onlyAdmin(st) })
	writeJSON(w, v)
}

func (s *Server) putLoginSettings(w http.ResponseWriter, r *http.Request) {
	var in LoginSettings
	if !readJSON(w, r, &in) {
		return
	}
	err := s.st.update(func(st *State) error {
		if in.Disabled && !st.Login.Disabled && !onlyAdmin(st) {
			return errors.New("login can only be turned off while the admin is the only user")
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
