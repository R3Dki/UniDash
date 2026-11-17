package unidash

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
)

// accessRoutes registers groups and single sign-on. Proxy logins need no route: see who.
func (s *Server) accessRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/groups", s.admin(s.listGroups))
	mux.HandleFunc("PUT /api/groups/{name}", s.admin(s.putGroup))
	mux.HandleFunc("DELETE /api/groups/{name}", s.admin(s.own(groupOrg, s.deleteGroup)))
	mux.HandleFunc("GET /login/oidc", s.oidcStart)
	mux.HandleFunc("GET /login/oidc/callback", s.oidcCallback)
}

// withGroups returns u with its groups' permissions added: modules, actions, creating dashboards, and per
// dashboard the best access any of them gives. Users are never edited, so it's a copy when there's anything to add.
func withGroups(st *State, u *User) *User {
	if u == nil || len(u.Groups) == 0 {
		return u
	}
	srcs := []map[string]string{u.Dashboards}
	e := *u
	e.Modules, e.Actions = slices.Clone(u.Modules), slices.Clone(u.Actions)
	for _, n := range u.Groups {
		if g := st.Groups[n]; g != nil {
			e.Edit = e.Edit || g.Edit
			e.Modules = append(e.Modules, g.Modules...)
			e.Actions = append(e.Actions, g.Actions...)
			srcs = append(srcs, g.Dashboards)
		}
	}
	// Each source's own entry for a dashboard beats its "*" (that's how one dashboard is limited), so the
	// union is taken per dashboard, after each source has been resolved.
	e.Dashboards = map[string]string{}
	for _, src := range srcs {
		e.Dashboards["*"] = better(e.Dashboards["*"], src["*"])
		for slug := range src {
			if slug == "*" || e.Dashboards[slug] != "" {
				continue
			}
			shared := st.Dashboards[slug] != nil && st.Dashboards[slug].Owner == ""
			best := ""
			for _, o := range srcs {
				a := o[slug]
				if a == "" && shared {
					a = o["*"]
				}
				best = better(best, a)
			}
			e.Dashboards[slug] = best
		}
	}
	if e.Dashboards["*"] == "" {
		delete(e.Dashboards, "*")
	}
	return &e
}

// better returns the more of two dashboard accesses: "edit", "view" or "".
func better(a, b string) string {
	if a == "edit" || b == "" {
		return a
	}
	return b
}

// mapGroups turns the groups a provider or proxy names into UniDash groups that exist, through the group
// map, or by the same name (in lowercase) when the map is empty.
func mapGroups(st *State, given []string) []string {
	out := []string{}
	for _, g := range given {
		g = strings.TrimSpace(g)
		if len(st.Login.GroupMap) > 0 {
			g = st.Login.GroupMap[g]
		} else {
			g = strings.ToLower(g)
		}
		if st.Groups[g] != nil {
			out = append(out, g)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// dropDashboardFromGroups forgets a deleted dashboard in every group, so a new one with its slug starts
// without their access.
func dropDashboardFromGroups(st *State, slug string) {
	for n, g := range st.Groups {
		if _, ok := g.Dashboards[slug]; ok {
			ng := *g
			ng.Dashboards = maps.Clone(g.Dashboards)
			delete(ng.Dashboards, slug)
			st.Groups[n] = &ng
		}
	}
}

func (s *Server) listGroups(w http.ResponseWriter, r *http.Request) {
	type view struct {
		Name    string   `json:"name"`
		Members []string `json:"members"`
		Group
	}
	out := []view{}
	org := s.orgOf(r)
	s.st.view(func(st *State) {
		for name, g := range st.Groups {
			if !sameOrg(org, orgID(g.Org)) { // an organization's own (orgs.go)
				continue
			}
			v := view{Name: name, Members: []string{}, Group: *g}
			for un, u := range st.Users {
				if m := membershipOf(u, orgID(g.Org)); m != nil && slices.Contains(m.Groups, name) {
					v.Members = append(v.Members, un)
				}
			}
			sort.Strings(v.Members)
			out = append(out, v)
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, out)
}

// putGroup saves a group's permissions, and its members when given (nil keeps them).
func (s *Server) putGroup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var in struct {
		Group
		Members []string
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := checkUser(name, "", in.Modules, in.Actions, in.Dashboards); err != nil {
		httpError(w, err)
		return
	}
	org := max(s.orgOf(r), 1)
	err := s.st.update(func(st *State) error {
		if old := st.Groups[name]; old != nil && orgID(old.Org) != org {
			return errNameTaken
		}
		g := &Group{Org: orgTag(org), Edit: in.Edit, Modules: append([]string{}, in.Modules...), Actions: append([]string{}, in.Actions...), Dashboards: map[string]string{}}
		for slug, a := range in.Dashboards {
			if d := st.Dashboards[slug]; slug == "*" || d != nil && orgID(d.Org) == org {
				g.Dashboards[slug] = a
			}
		}
		if old := st.Groups[name]; old != nil {
			g.Prov = old.Prov // an editable provisioned one stays its file's (provision_server.go)
		}
		for _, m := range in.Members {
			if st.Users[m] == nil || membershipOf(st.Users[m], org) == nil {
				return errors.New("no user " + m)
			}
		}
		st.Groups[name] = g
		if in.Members != nil {
			for un, u := range st.Users {
				if m := membershipOf(u, org); m != nil && u.locked() == nil { // a provisioned user's groups are its file's
					if member := slices.Contains(in.Members, un); member != slices.Contains(m.Groups, name) {
						setGroup(st, un, org, name, member)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteGroup removes a group, and it from its members.
func (s *Server) deleteGroup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	err := s.st.update(func(st *State) error {
		if st.Groups[name] == nil {
			return errNotFound
		}
		org := orgID(st.Groups[name].Org)
		delete(st.Groups, name)
		for un := range st.Users {
			setGroup(st, un, org, name, false)
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// setGroup adds the user to an organization's group or takes them out, replacing the user.
func setGroup(st *State, user string, org int, group string, in bool) {
	u := st.Users[user]
	m := membershipOf(u, org)
	if m == nil || slices.Contains(m.Groups, group) == in {
		return
	}
	nm := *m
	nm.Groups = slices.DeleteFunc(slices.Clone(m.Groups), func(g string) bool { return g == group })
	if in {
		nm.Groups = append(nm.Groups, group)
		slices.Sort(nm.Groups)
	}
	st.Users[user] = setMember(u, org, &nm)
}
