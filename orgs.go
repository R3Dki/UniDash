package main

// Organizations (Settings → Organizations, docs/organizations.md) split one server between teams or customers.
// Users and logins stay server-wide; a user is a member of some organizations, with a role and permissions in
// each: a Membership, where organization 1's are the User's own fields, so nothing moved when organizations came.
// Whatever belongs to an organization carries its id in Org (0 means 1), and a request acts in one organization
// (requestOrg below). who() returns the user as they are there, so the permission checks written before keep
// working; User.access, feedOrgIn and Server.allowed keep the rest apart. Names stay unique across the server.
//
// While organizations are off (the default) everything is organization 1 and who() is what it always was.

import (
	"errors"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type Org struct {
	Name    string           `json:"name"`
	Limits  Limits           `json:"limits"`            // quota.go
	History *HistorySettings `json:"history,omitempty"` // its own (history.go), nil: the server's; replaced, never changed in place
	Prov                     // from a provisioning file? See provision_server.go
}

// A Membership is what a user may do in an organization other than 1.
type Membership struct {
	Admin      bool              `json:"admin"` // administers the organization: its sources, agents, groups, tokens and members
	Edit       bool              `json:"edit"`
	Modules    []string          `json:"modules"`
	Actions    []string          `json:"actions"`
	Dashboards map[string]string `json:"dashboards"`
	Favorites  []string          `json:"favorites,omitempty"`
	Home       string            `json:"home,omitempty"`
	Groups     []string          `json:"groups,omitempty"`
}

// errNameTaken is the answer when a name is in use, in this organization or another, without saying which.
var errNameTaken = errors.New("that name is taken")

// orgID is an item's organization: 0, from before organizations, is 1.
func orgID(n int) int { return max(n, 1) }

// orgTag is what an item made in org saves as its Org: 0 for organization 1, so its items stay as they were.
func orgTag(org int) int {
	if org <= 1 {
		return 0
	}
	return org
}

func (u *User) inOrg() int { return orgID(u.org) }

// isServerAdmin says whether u administers the whole server, not only the organization it acts in.
func (u *User) isServerAdmin() bool { return u != nil && (u.server || u.org == 0 && u.Admin) }

// orgByID returns an organization, nil if there's none with that id. Organization 1 always exists.
func orgByID(st *State, id int) *Org {
	if o := st.Orgs[strconv.Itoa(id)]; o != nil {
		return o
	}
	if id == 1 {
		return &Org{Name: "Main"}
	}
	return nil
}

func orgIDs(st *State) []int {
	ids := []int{1}
	for k := range st.Orgs {
		if n, err := strconv.Atoi(k); err == nil && n != 1 {
			ids = append(ids, n)
		}
	}
	slices.Sort(ids)
	return ids
}

// membershipOf returns u's membership of an organization (organization 1's from its own fields), nil if it has none.
func membershipOf(u *User, org int) *Membership {
	if org > 1 {
		return u.Orgs[org]
	}
	if u.NoMain {
		return nil
	}
	return &Membership{u.OrgAdmin, u.Edit, u.Modules, u.Actions, u.Dashboards, u.Favorites, u.Home, u.Groups}
}

// isMember says whether the stored user u may act in an organization: a member, or an admin of the server.
func isMember(u *User, org int) bool { return u.Admin || membershipOf(u, org) != nil }

// setMember returns a copy of u with m as its membership of org; nil takes it out.
func setMember(u *User, org int, m *Membership) *User {
	nu := *u
	if org > 1 {
		nu.Orgs = maps.Clone(u.Orgs)
		if m == nil {
			delete(nu.Orgs, org)
		} else {
			if nu.Orgs == nil {
				nu.Orgs = map[int]*Membership{}
			}
			nu.Orgs[org] = m
		}
		return &nu
	}
	nu.NoMain = m == nil
	if m == nil {
		m = &Membership{Modules: []string{}, Actions: []string{}, Dashboards: map[string]string{}}
	}
	nu.OrgAdmin, nu.Edit, nu.Modules, nu.Actions, nu.Dashboards, nu.Favorites, nu.Home, nu.Groups =
		m.Admin, m.Edit, m.Modules, m.Actions, m.Dashboards, m.Favorites, m.Home, m.Groups
	return &nu
}

// effective returns u as it acts in org: a copy with its membership's permissions, admin of the organization
// as Admin. A server admin who isn't a member acts there as its admin too.
func effective(u *User, org int) *User {
	if org <= 1 && !u.OrgAdmin && !u.NoMain {
		return u
	}
	m := membershipOf(u, org)
	if m == nil {
		m = &Membership{}
	}
	e := *u
	e.org, e.server, e.Admin = org, u.Admin, u.Admin || m.Admin
	e.Edit, e.Modules, e.Actions, e.Dashboards, e.Favorites, e.Home, e.Groups = m.Edit, m.Modules, m.Actions, m.Dashboards, m.Favorites, m.Home, m.Groups
	return &e
}

// defaultOrg is where u acts when nothing says: the organization it last switched to, else its first.
func defaultOrg(st *State, u *User) int {
	if u.LastOrg > 0 && orgByID(st, u.LastOrg) != nil && isMember(u, u.LastOrg) {
		return u.LastOrg
	}
	for _, id := range orgIDs(st) {
		if membershipOf(u, id) != nil {
			return id
		}
	}
	return 1
}

// askedOrg is the organization r names in X-Unidash-Org, else in Loki's tenant header X-Scope-OrgID (an id or a
// name, as Grafana sends it): 0 for none, -1 for one that doesn't exist.
func askedOrg(st *State, r *http.Request) int {
	v := r.Header.Get("X-Unidash-Org")
	if v == "" {
		v = r.Header.Get("X-Scope-OrgID")
	}
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 && orgByID(st, n) != nil {
		return n
	}
	for _, id := range orgIDs(st) {
		if strings.EqualFold(orgByID(st, id).Name, v) {
			return id
		}
	}
	return -1
}

// ssoGroups returns u with the groups single sign-on gave it: organization 1's as its own, other organizations'
// in its memberships there, which a group of an organization it isn't in makes (with only the group's permissions).
func ssoGroups(st *State, u *User, groups []string) *User {
	by := map[int][]string{}
	for _, g := range groups {
		org := orgID(st.Groups[g].Org)
		by[org] = append(by[org], g)
	}
	nu := *u
	nu.Groups, nu.Orgs = append([]string{}, by[1]...), maps.Clone(u.Orgs)
	for org, m := range u.Orgs {
		if by[org] == nil && len(m.Groups) > 0 {
			nm := *m
			nm.Groups = nil
			nu.Orgs[org] = &nm
		}
	}
	for org, gs := range by {
		if org == 1 {
			continue
		}
		nm := Membership{Modules: []string{}, Actions: []string{}, Dashboards: map[string]string{}}
		if m := u.Orgs[org]; m != nil {
			nm = *m
		}
		nm.Groups = gs
		if nu.Orgs == nil {
			nu.Orgs = map[int]*Membership{}
		}
		nu.Orgs[org] = &nm
	}
	return &nu
}

// sameGroups says whether u already has the groups single sign-on gave it, as ssoGroups puts them.
func sameGroups(st *State, u *User, groups []string) bool {
	n := ssoGroups(st, u, groups)
	if !slices.Equal(n.Groups, u.Groups) {
		return false
	}
	for org, m := range n.Orgs {
		if u.Orgs[org] == nil || !slices.Equal(m.Groups, u.Orgs[org].Groups) {
			return false
		}
	}
	return true
}

// actingIn returns the stored user u as it acts in r's organization: fixed (its token's or source's) if not 0,
// else the one r asks for, else its org cookie's, else u's default. nil if u isn't a member of it.
func actingIn(st *State, r *http.Request, u *User, fixed int) *User {
	if !st.OrgsOn {
		return u
	}
	org := fixed
	if org == 0 {
		org = askedOrg(st, r)
	}
	if org == 0 {
		org = defaultOrg(st, u)
		if c, err := r.Cookie("org"); err == nil {
			if n, err := strconv.Atoi(c.Value); err == nil && orgByID(st, n) != nil && isMember(u, n) {
				org = n
			}
		}
	}
	if org < 1 || orgByID(st, org) == nil || !isMember(u, org) {
		return nil
	}
	return effective(u, org)
}

// orgOf is the organization r acts in. 0 is the server itself (its own token, or another instance for its own
// modules), which reads every organization's.
func (s *Server) orgOf(r *http.Request) int {
	if r == nil {
		return 0
	}
	if _, u := s.who(r); u != nil {
		return u.inOrg()
	}
	internal, agent := s.bearer(r)
	src := s.sourceOf(r)
	org := 1
	s.st.view(func(st *State) {
		switch {
		case agent != "":
			if a := st.Agents[agent]; a != nil && st.OrgsOn {
				org = orgID(a.Org)
			}
		case !internal:
		case s.peerAuth(r) != "" && r.Header.Get("X-Unidash-As") == "*":
			org, _ = strconv.Atoi(r.Header.Get("X-Unidash-Org"))
		case src != "" && st.Instances[src] != nil && st.OrgsOn:
			org = orgID(st.Instances[src].Org)
		case src == "":
			org = 0
		}
	})
	return org
}

// perOrgFeed says whether a feed is one of the server's own log feeds (server/push, server/recorded,
// server/audit), of which each organization has its own.
func perOrgFeed(id string) bool {
	src, name, _ := strings.Cut(id, "/")
	return src == "server" && builtinModules[name] != nil && builtinModules[name].Logs != nil
}

// feedOrgIn is the organization a feed belongs to: its agent's or server source's, 1 for the server's own
// monitoring, and 0 (each organization's own) for "*/<module>" and the per-organization feeds.
func feedOrgIn(st *State, id string) int {
	src, name, _ := strings.Cut(id, "/")
	switch {
	case src == "*" || perOrgFeed(id):
		return 0
	case src == "server":
		if in := st.Instances[name]; in != nil {
			return orgID(in.Org)
		}
		return 1
	case st.Agents[src] != nil:
		return orgID(st.Agents[src].Org)
	}
	return 1
}

// agentMoved gives the agent's feeds here its organization as saved now: one deleted and made again in another
// organization, here or on another instance of a cluster, mustn't show in the old one's "*/<module>" widgets.
func (s *Server) agentMoved(name string) {
	org := 1
	s.st.view(func(st *State) {
		if a := st.Agents[name]; a != nil {
			org = orgID(a.Org)
		}
	})
	s.hub.mu.RLock()
	defer s.hub.mu.RUnlock()
	for _, f := range s.hub.feeds {
		if strings.HasPrefix(f.id, name+"/") {
			f.orgN.Store(int32(org))
		}
	}
}

// orgExists says whether there's an organization id; 0 is 1.
func (s *Server) orgExists(id int) (ok bool) {
	s.st.view(func(st *State) { ok = orgByID(st, orgID(id)) != nil })
	return ok
}

func (s *Server) feedOrg(id string) (org int) {
	s.st.view(func(st *State) { org = feedOrgIn(st, id) })
	return org
}

// sameOrg says whether something of organization have is seen from organization want; 0 on either side is any.
func sameOrg(want, have int) bool { return want == 0 || have == 0 || want == have }

// ---- requests

func (s *Server) serverAdmin(h http.HandlerFunc) http.HandlerFunc {
	return s.need(func(u *User) bool { return u.isServerAdmin() }, h)
}

// own answers 404 unless the item the path's {name} names is in r's organization or doesn't exist yet. org gives
// an item's organization, and whether it exists.
func (s *Server) own(org func(st *State, name string) (int, bool), h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		want, other := s.orgOf(r), false
		s.st.view(func(st *State) {
			have, ok := org(st, r.PathValue("name"))
			other = ok && !sameOrg(want, have)
		})
		if other {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		h(w, r)
	}
}

func agentOrg(st *State, name string) (int, bool) {
	if a := st.Agents[name]; a != nil {
		return orgID(a.Org), true
	}
	return 0, false
}

func sourceOrg(st *State, name string) (int, bool) {
	if in := st.Instances[name]; in != nil {
		return orgID(in.Org), true
	}
	return 0, false
}

func groupOrg(st *State, name string) (int, bool) {
	if g := st.Groups[name]; g != nil {
		return orgID(g.Org), true
	}
	return 0, false
}

// orgGate refuses (403) a request naming an organization (X-Unidash-Org, X-Scope-OrgID) its user isn't a member
// of, or another than its token's, and holds queries to their limits (quota.go).
func (s *Server) orgGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.peerAuth(r) == "" && (r.Header.Get("X-Unidash-Org") != "" || r.Header.Get("X-Scope-OrgID") != "") {
			var on bool
			asked := 0
			s.st.view(func(st *State) { on, asked = st.OrgsOn, askedOrg(st, r) })
			if _, raw, _ := s.account(r); on && raw != nil {
				if _, u := s.who(r); u == nil || u.inOrg() != asked {
					http.Error(w, "not a member of that organization", http.StatusForbidden)
					return
				}
			}
		}
		release, err := s.queryQuota(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusTooManyRequests)
			return
		}
		defer release()
		next.ServeHTTP(w, r)
	})
}

// orgInfo is what /api/me says about organizations: whether they're on, the one u acts in, and those it may
// switch to.
func (s *Server) orgInfo(name string, u *User) map[string]any {
	out := map[string]any{"serverAdmin": u.isServerAdmin()}
	if u == nil {
		return out
	}
	type item struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	s.st.view(func(st *State) {
		raw := st.Users[name]
		if !st.OrgsOn || raw == nil {
			return
		}
		list := []item{}
		for _, id := range orgIDs(st) {
			if isMember(raw, id) {
				list = append(list, item{id, orgByID(st, id).Name})
			}
		}
		out["orgsOn"], out["org"], out["orgName"], out["orgs"] = true, u.inOrg(), orgByID(st, u.inOrg()).Name, list
	})
	return out
}

// ---- API

func (s *Server) orgRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/me/org", s.switchOrg)
	mux.HandleFunc("GET /api/orgs", s.serverAdmin(s.listOrgs))
	mux.HandleFunc("POST /api/orgs", s.serverAdmin(s.createOrg))
	mux.HandleFunc("PUT /api/orgs/settings", s.serverAdmin(s.putOrgSettings))
	mux.HandleFunc("PUT /api/orgs/{id}", s.serverAdmin(s.putOrg))
	mux.HandleFunc("DELETE /api/orgs/{id}", s.serverAdmin(s.deleteOrg))
	mux.HandleFunc("GET /api/org", s.admin(s.getOrg))
	mux.HandleFunc("GET /api/org/members", s.admin(s.listMembers))
	mux.HandleFunc("PUT /api/org/members/{name}", s.admin(s.putMember))
	mux.HandleFunc("DELETE /api/org/members/{name}", s.admin(s.deleteMember))
	mux.HandleFunc("GET /api/org/history", s.admin(s.getOrgHistory)) // history.go
	mux.HandleFunc("PUT /api/org/history", s.admin(s.putOrgHistory))
	mux.HandleFunc("DELETE /api/org/history", s.admin(s.deleteOrgHistory))
	mux.HandleFunc("GET /api/users/{name}/limits", s.serverAdmin(s.getUserLimits)) // quota.go
	mux.HandleFunc("PUT /api/users/{name}/limits", s.serverAdmin(s.putUserLimits))
}

// switchOrg makes the logged-in user act in another organization from now on: {"org": 2}.
func (s *Server) switchOrg(w http.ResponseWriter, r *http.Request) {
	var in struct{ Org int }
	if !readJSON(w, r, &in) {
		return
	}
	name, u, _ := s.account(r)
	if u == nil || name == "" {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	err := s.st.update(func(st *State) error {
		raw := st.Users[name]
		switch {
		case raw == nil || !st.OrgsOn || orgByID(st, in.Org) == nil || !isMember(raw, in.Org):
			return errors.New("no such organization")
		case raw.LastOrg == in.Org:
			return errUnchanged
		}
		nu := *raw
		nu.LastOrg = in.Org
		st.Users[name] = &nu
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "org", Value: strconv.Itoa(in.Org), Path: "/", MaxAge: 10 * 365 * 24 * 3600, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r)})
	w.WriteHeader(http.StatusNoContent)
}

type orgView struct {
	ID     int            `json:"id"`
	Name   string         `json:"name"`
	Limits Limits         `json:"limits"`
	Usage  Usage          `json:"usage"`
	Counts map[string]int `json:"counts"` // what it has, which deleting it removes
}

// orgCounts counts what an organization has. The caller holds the store's lock.
func orgCounts(st *State, id int) map[string]int {
	c := map[string]int{}
	in := func(n int) bool { return orgID(n) == id }
	for _, d := range st.Dashboards {
		if in(d.Org) {
			c["dashboards"]++
		}
	}
	for _, x := range st.Agents {
		if in(x.Org) {
			c["agents"]++
		}
	}
	for _, x := range st.Instances {
		if in(x.Org) {
			c["sources"]++
		}
	}
	for _, x := range st.Groups {
		if in(x.Org) {
			c["groups"]++
		}
	}
	for _, x := range st.Tokens {
		if in(x.Org) {
			c["tokens"]++
		}
	}
	for _, x := range st.Playlists {
		if in(x.Org) {
			c["playlists"]++
		}
	}
	for _, x := range st.Library {
		if in(x.Org) {
			c["library"]++
		}
	}
	for _, x := range st.Recording {
		if in(x.Org) {
			c["recording"]++
		}
	}
	for _, x := range st.SLOs {
		if in(x.Org) {
			c["SLOs"]++
		}
	}
	for _, x := range st.Schedules {
		if in(x.Org) {
			c["on-call schedules"]++
		}
	}
	for _, x := range st.Chains {
		if in(x.Org) {
			c["escalation chains"]++
		}
	}
	for _, u := range st.Users {
		if membershipOf(u, id) != nil {
			c["members"]++
		}
	}
	return c
}

func (s *Server) orgView(id int) (v orgView, ok bool) {
	s.st.view(func(st *State) {
		if o := orgByID(st, id); o != nil {
			v, ok = orgView{ID: id, Name: o.Name, Limits: o.Limits, Counts: orgCounts(st, id)}, true
		}
	})
	if ok {
		v.Usage = s.orgUsage(id)
	}
	return v, ok
}

// listOrgs lists every organization with its limits, usage and contents, and whether organizations are on.
func (s *Server) listOrgs(w http.ResponseWriter, r *http.Request) {
	var ids []int
	var on bool
	s.st.view(func(st *State) { ids, on = orgIDs(st), st.OrgsOn })
	out := []orgView{}
	for _, id := range ids {
		if v, ok := s.orgView(id); ok {
			out = append(out, v)
		}
	}
	writeJSON(w, map[string]any{"on": on, "orgs": out})
}

// getOrg is the organization r acts in, with its limits and usage, for its admins.
func (s *Server) getOrg(w http.ResponseWriter, r *http.Request) {
	v, ok := s.orgView(max(s.orgOf(r), 1))
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, v)
}

// checkOrgName says what's wrong with an organization's name: it's how X-Scope-OrgID may name it, so not a number.
func checkOrgName(name string) error {
	if _, err := strconv.Atoi(name); err == nil || name == "" || len(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		return errors.New("an organization's name is 1 to 100 characters, and not a number")
	}
	return nil
}

func orgNameTaken(st *State, name string, except int) bool {
	for _, id := range orgIDs(st) {
		if id != except && strings.EqualFold(orgByID(st, id).Name, name) {
			return true
		}
	}
	return false
}

// createOrg makes an organization: {"name": "Customers"}. Its id is never given again, even once it's deleted.
func (s *Server) createOrg(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name string }
	if !readJSON(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if err := checkOrgName(name); err != nil {
		httpError(w, err)
		return
	}
	var id int
	err := s.st.update(func(st *State) error {
		ids := orgIDs(st)
		if orgNameTaken(st, name, 0) {
			return errNameTaken
		}
		if len(ids) >= 10_000 {
			return errors.New("too many organizations")
		}
		id = max(st.OrgSeq, ids[len(ids)-1]) + 1
		st.OrgSeq = id
		if st.Orgs == nil {
			st.Orgs = map[string]*Org{}
		}
		st.Orgs[strconv.Itoa(id)] = &Org{Name: name}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, map[string]any{"id": id, "name": name})
}

// putOrg renames an organization and sets its limits: {"name", "limits"}.
func (s *Server) putOrg(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	var in Org
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	err := checkOrgName(in.Name)
	if err == nil {
		err = in.Limits.check()
	}
	if err != nil {
		httpError(w, err)
		return
	}
	err = s.st.update(func(st *State) error {
		switch {
		case orgByID(st, id) == nil:
			return errNotFound
		case orgNameTaken(st, in.Name, id):
			return errNameTaken
		}
		if st.Orgs == nil {
			st.Orgs = map[string]*Org{}
		}
		in.History = orgByID(st, id).History // set on Settings → History only
		in.Prov = orgByID(st, id).Prov       // provision_server.go
		st.Orgs[strconv.Itoa(id)] = &in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.quota.limitsChanged()
	w.WriteHeader(http.StatusNoContent)
}

// putOrgSettings turns organizations on or off: {"on": true}. Off only while organization 1 is the only one.
func (s *Server) putOrgSettings(w http.ResponseWriter, r *http.Request) {
	var in struct{ On bool }
	if !readJSON(w, r, &in) {
		return
	}
	err := s.st.update(func(st *State) error {
		if !in.On && len(orgIDs(st)) > 1 {
			return errors.New("delete the other organizations before turning organizations off")
		}
		st.OrgsOn = in.On
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.hub.noHistory.Store(s.noHistory()) // organizations' own history settings apply only while they're on
	w.WriteHeader(http.StatusNoContent)
}

// deleteOrg deletes an organization and everything in it: dashboards (with their versions and snapshots), folders,
// playlists, library widgets, groups, agents, sources, tokens, recording rules, SLOs, incidents, annotations and log lines. Its
// members stay users. Organization 1 can't be deleted.
func (s *Server) deleteOrg(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	if id <= 1 {
		http.Error(w, "organization 1 can't be deleted", http.StatusBadRequest)
		return
	}
	var slugs, sources, agents []string
	err := s.st.update(func(st *State) error {
		if st.Orgs[strconv.Itoa(id)] == nil {
			return errNotFound
		}
		in := func(n int) bool { return orgID(n) == id }
		for k, d := range st.Dashboards {
			if in(d.Org) {
				if err := d.locked(); err != nil {
					return err
				}
				slugs = append(slugs, k)
			}
		}
		for k, x := range st.Instances {
			if in(x.Org) {
				if err := x.locked(); err != nil {
					return err
				}
				sources = append(sources, k)
			}
		}
		for _, x := range st.Recording {
			if err := x.locked(); in(x.Org) && err != nil {
				return err
			}
		}
		for _, x := range st.SLOs {
			if err := x.locked(); in(x.Org) && err != nil {
				return err
			}
		}
		for _, x := range st.Schedules {
			if err := x.locked(); in(x.Org) && err != nil {
				return err
			}
		}
		for _, x := range st.Chains {
			if err := x.locked(); in(x.Org) && err != nil {
				return err
			}
		}
		for _, k := range slugs {
			delete(st.Dashboards, k)
			forgetDashboard(st, k)
		}
		for _, k := range sources {
			delete(st.Instances, k)
		}
		for k, a := range st.Agents {
			if in(a.Org) {
				agents = append(agents, k)
				delete(st.Agents, k)
			}
		}
		maps.DeleteFunc(st.Groups, func(_ string, g *Group) bool { return in(g.Org) })
		maps.DeleteFunc(st.Tokens, func(_ string, t *APIToken) bool { return in(t.Org) })
		maps.DeleteFunc(st.Playlists, func(_ string, p *Playlist) bool { return in(p.Org) })
		maps.DeleteFunc(st.Library, func(_ string, it *LibraryWidget) bool { return in(it.Org) })
		st.Recording = slices.DeleteFunc(slices.Clone(st.Recording), func(x RecordingRule) bool { return in(x.Org) })
		maps.DeleteFunc(st.SLOs, func(_ string, o *SLO) bool { return in(o.Org) })
		maps.DeleteFunc(st.Incidents, func(_ string, x *Incident) bool { return in(x.Org) })
		dropOnCallOrg(st, id) // oncall.go: schedules, chains, pages, contact routes
		for n, u := range st.Users {
			if u.Orgs[id] != nil || u.LastOrg == id {
				nu := setMember(u, id, nil)
				if nu.LastOrg == id {
					nu.LastOrg = 0
				}
				st.Users[n] = nu
			}
		}
		delete(st.Orgs, strconv.Itoa(id))
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	for _, k := range sources {
		s.sourceGone(k)
	}
	s.mu.Lock()
	for _, k := range agents {
		if c := s.agents[k]; c != nil {
			c.kick()
		}
	}
	s.mu.Unlock()
	for _, k := range slugs {
		s.st.putFile("backgrounds/"+k, nil)
		s.dropVersions(k)
		s.dropSnapshots(k)
		s.hub.reload(k)
	}
	if db, err := s.annotationDB(); err == nil {
		db.Exec("DELETE FROM _annotations WHERE org = ?", id)
	}
	if db, err := s.incidentDB(); err == nil { // incidents.go
		db.Exec("DELETE FROM _incidents WHERE org = ?", id)
	}
	if ls := s.hub.logs.Load(); ls != nil && ls.cluster == nil {
		// shortcut: in a cluster, a deleted organization's lines stay on the ingesters until retention takes them;
		// nobody can read them, as its id is never given again. Delete them there too if disk space matters.
		ls.deleteLines(s.ctx, slices.DeleteFunc(ls.streamsWhere(func(map[string]string) bool { return true }),
			func(st *logStream) bool { return st.org != id }), math.MinInt64, math.MaxInt64, nil)
	}
	w.WriteHeader(http.StatusNoContent)
}

type memberView struct {
	Name        string `json:"name"`
	ServerAdmin bool   `json:"serverAdmin,omitempty"` // admin everywhere, member or not
	Membership
	Prov // the user's, from a provisioning file (provision_server.go)
}

// listMembers lists the members of the organization r acts in, with what each may do there.
func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	org := max(s.orgOf(r), 1)
	out := []memberView{}
	s.st.view(func(st *State) {
		for name, u := range st.Users {
			if m := membershipOf(u, org); m != nil {
				out = append(out, memberView{name, u.Admin, *m, u.Prov})
			} else if u.Admin {
				out = append(out, memberView{Name: name, ServerAdmin: true})
			}
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, out)
}

// putMember adds an existing user to the organization r acts in, or changes what they may do there: {"admin",
// "edit", "modules", "actions", "dashboards", "groups"}.
func (s *Server) putMember(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var in Membership
	if !readJSON(w, r, &in) {
		return
	}
	if err := checkUser(name, "", in.Modules, in.Actions, in.Dashboards); err != nil {
		httpError(w, err)
		return
	}
	org := max(s.orgOf(r), 1)
	err := s.st.update(func(st *State) error {
		u := st.Users[name]
		if u == nil {
			return errors.New("no such user")
		}
		old := membershipOf(u, org)
		if old == nil {
			if err := usersQuota(st, org); err != nil {
				return err
			}
		}
		m := &Membership{Admin: in.Admin, Edit: in.Edit, Modules: append([]string{}, in.Modules...), Actions: append([]string{}, in.Actions...),
			Dashboards: map[string]string{}, Groups: []string{}}
		if old != nil {
			m.Favorites, m.Home = old.Favorites, old.Home
		}
		for slug, a := range in.Dashboards {
			if d := st.Dashboards[slug]; slug == "*" || d != nil && orgID(d.Org) == org {
				m.Dashboards[slug] = a
			}
		}
		for _, g := range in.Groups {
			if gr := st.Groups[g]; gr == nil || orgID(gr.Org) != org {
				return errors.New("no group " + g)
			}
			m.Groups = append(m.Groups, g)
		}
		slices.Sort(m.Groups)
		m.Groups = slices.Compact(m.Groups)
		st.Users[name] = setMember(u, org, m)
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteMember takes a user out of the organization r acts in, with their tokens there. They stay a user.
func (s *Server) deleteMember(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	org := max(s.orgOf(r), 1)
	err := s.st.update(func(st *State) error {
		u := st.Users[name]
		if u == nil || membershipOf(u, org) == nil {
			return errNotFound
		}
		nu := setMember(u, org, nil)
		if nu.LastOrg == org {
			nu.LastOrg = 0
		}
		st.Users[name] = nu
		maps.DeleteFunc(st.Tokens, func(_ string, t *APIToken) bool { return t.User == name && orgID(t.Org) == org })
		forgetOnCallUser(st, name, org, time.Now()) // oncall.go
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
