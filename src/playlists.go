package unidash

// Playlists show dashboards in turn, every so many seconds, at /play/<slug>: for wall screens, often in kiosk
// mode. Admins and users who may create dashboards make them; the maker (or an admin) changes them, and an
// admin's belong to no one, so only admins change those. Anyone logged in may play any playlist, a public one
// guests too, and each viewer only gets the dashboards they may see (guests: the public ones).
//
// Also here: each user's favorite dashboards and home dashboard.

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
)

type Playlist struct {
	Slug       string   `json:"slug"`
	Name       string   `json:"name"`
	Owner      string   `json:"owner,omitempty"` // who made it; "" = an admin, and only admins change it
	Public     bool     `json:"public"`          // guests may play it, with its public dashboards
	Dashboards []string `json:"dashboards"`      // slugs, in order; one may come more than once
	Seconds    int      `json:"seconds"`         // each dashboard shows this long
	Kiosk      bool     `json:"kiosk"`           // played without the menu button and bar
	Org        int      `json:"org,omitempty"`   // 0 = 1
}

// playlistView is a playlist as one viewer gets it: only the dashboards they may see.
type playlistView struct {
	Playlist
	Edit bool `json:"edit"` // they may change or delete it
}

// viewOf returns p as name (u nil: a guest) sees it, or false if they may not play it.
func viewOf(st *State, p *Playlist, name string, u *User) (playlistView, bool) {
	v := playlistView{Playlist: *p, Edit: u != nil && (u.Admin || p.Owner != "" && p.Owner == name)}
	if u == nil && !p.Public {
		return v, false
	}
	if u == nil {
		v.Owner = "" // guests don't learn account names
	}
	v.Dashboards = []string{}
	for _, slug := range p.Dashboards {
		if d := st.Dashboards[slug]; d != nil && orgID(d.Org) == orgID(p.Org) && (d.Public || u.access(name, d) != "") {
			v.Dashboards = append(v.Dashboards, slug)
		}
	}
	return v, true
}

func (s *Server) listPlaylists(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	org := 1 // without a login, organization 1's public playlists, as for dashboards
	if u != nil {
		org = u.inOrg()
	}
	out := []playlistView{}
	s.st.view(func(st *State) {
		for _, p := range st.Playlists {
			if v, ok := viewOf(st, p, name, u); ok && orgID(p.Org) == org && (v.Edit || len(v.Dashboards) > 0) {
				out = append(out, v)
			}
		}
	})
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	writeJSON(w, out)
}

func (s *Server) getPlaylist(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	var v playlistView
	found, ok := false, false
	s.st.view(func(st *State) {
		if p := st.Playlists[r.PathValue("slug")]; p != nil && (u == nil || p.Public || orgID(p.Org) == u.inOrg()) {
			found = true
			v, ok = viewOf(st, p, name, u)
		}
	})
	switch {
	case !found:
		http.Error(w, "no such playlist", http.StatusNotFound)
	case !ok:
		http.Error(w, "login required", http.StatusUnauthorized)
	default:
		writeJSON(w, v)
	}
}

// checkPlaylist checks p as name (u) would save it: each dashboard must be one they may see.
func checkPlaylist(st *State, p *Playlist, name string, u *User) error {
	p.Name = strings.TrimSpace(p.Name)
	switch {
	case p.Name == "" || len(p.Name) > 100:
		return errors.New("the name must be 1 to 100 characters")
	case len(p.Dashboards) == 0 || len(p.Dashboards) > 100:
		return errors.New("a playlist has 1 to 100 dashboards")
	case p.Seconds < 5 || p.Seconds > 86400:
		return errors.New("each dashboard shows for 5 seconds to a day")
	}
	for _, slug := range p.Dashboards {
		if d := st.Dashboards[slug]; d == nil || orgID(d.Org) != orgID(p.Org) || !d.Public && u.access(name, d) == "" {
			return fmt.Errorf("there's no dashboard %q", slug)
		}
	}
	return nil
}

func (s *Server) createPlaylist(w http.ResponseWriter, r *http.Request) {
	var p Playlist
	if !readJSON(w, r, &p) {
		return
	}
	name, u := s.who(r)
	p.Owner, p.Org = "", orgTag(u.inOrg())
	if !u.Admin {
		p.Owner = name
	}
	err := s.st.update(func(st *State) error {
		if err := checkPlaylist(st, &p, name, u); err != nil {
			return err
		}
		if st.Playlists == nil {
			st.Playlists = map[string]*Playlist{}
		}
		base := slugify(p.Name)
		p.Slug = base
		for i := 2; st.Playlists[p.Slug] != nil; i++ {
			p.Slug = fmt.Sprintf("%s-%d", base, i)
		}
		st.Playlists[p.Slug] = &p
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, p)
}

// changePlaylist runs fn on a copy of the playlist r may change, saved if fn returns nil.
func (s *Server) changePlaylist(w http.ResponseWriter, r *http.Request, fn func(st *State, p *Playlist, name string, u *User) error) {
	name, u := s.who(r)
	if u == nil {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	slug := r.PathValue("slug")
	err := s.st.update(func(st *State) error {
		old := st.Playlists[slug]
		switch {
		case old == nil || orgID(old.Org) != u.inOrg():
			return errNotFound
		case !u.Admin && (old.Owner == "" || old.Owner != name):
			return errForbidden
		}
		p := *old
		return fn(st, &p, name, u)
	})
	switch {
	case errors.Is(err, errForbidden):
		http.Error(w, "only its maker or an admin can change it", http.StatusForbidden)
	case err != nil:
		httpError(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

var errForbidden = errors.New("not allowed")

func (s *Server) putPlaylist(w http.ResponseWriter, r *http.Request) {
	var in Playlist
	if !readJSON(w, r, &in) {
		return
	}
	s.changePlaylist(w, r, func(st *State, p *Playlist, name string, u *User) error {
		p.Name, p.Public, p.Dashboards, p.Seconds, p.Kiosk = in.Name, in.Public, in.Dashboards, in.Seconds, in.Kiosk
		if err := checkPlaylist(st, p, name, u); err != nil {
			return err
		}
		st.Playlists[p.Slug] = p
		return nil
	})
}

func (s *Server) deletePlaylist(w http.ResponseWriter, r *http.Request) {
	s.changePlaylist(w, r, func(st *State, p *Playlist, _ string, _ *User) error {
		delete(st.Playlists, p.Slug)
		return nil
	})
}

// forgetDashboard takes a deleted dashboard out of users' access, favorites and home, groups, and playlists, so a
// new dashboard with its slug inherits none of it. It runs in a store update.
func forgetDashboard(st *State, slug string) {
	dropDashboardFromGroups(st, slug)
	for name, u := range st.Users {
		for _, org := range append([]int{1}, slices.Collect(maps.Keys(u.Orgs))...) { // each organization's (orgs.go)
			m := membershipOf(u, org)
			if m == nil {
				continue
			}
			if _, shared := m.Dashboards[slug]; !shared && m.Home != slug && !slices.Contains(m.Favorites, slug) {
				continue
			}
			nm := *m
			nm.Dashboards = maps.Clone(m.Dashboards)
			delete(nm.Dashboards, slug)
			nm.Favorites = slices.DeleteFunc(slices.Clone(m.Favorites), func(s string) bool { return s == slug })
			if nm.Home == slug {
				nm.Home = ""
			}
			u = setMember(u, org, &nm)
			st.Users[name] = u
		}
	}
	for k, p := range st.Playlists {
		if slices.Contains(p.Dashboards, slug) {
			np := *p
			np.Dashboards = slices.DeleteFunc(slices.Clone(p.Dashboards), func(s string) bool { return s == slug })
			st.Playlists[k] = &np
		}
	}
}

// putFavorites sets the logged-in user's starred dashboards: {"favorites": ["home", "power"]}.
func (s *Server) putFavorites(w http.ResponseWriter, r *http.Request) {
	var in struct{ Favorites []string }
	if !readJSON(w, r, &in) {
		return
	}
	s.changeMe(w, r, func(st *State, u *User, name string) error {
		if len(in.Favorites) > 500 {
			return errors.New("too many favorites")
		}
		u.Favorites = []string{}
		for _, slug := range in.Favorites {
			if d := st.Dashboards[slug]; d == nil || !d.Public && u.access(name, d) == "" {
				return fmt.Errorf("there's no dashboard %q", slug)
			}
			if !slices.Contains(u.Favorites, slug) {
				u.Favorites = append(u.Favorites, slug)
			}
		}
		return nil
	})
}

// putHome sets the dashboard / opens for the logged-in user: {"home": "power"}, or "" for the list.
func (s *Server) putHome(w http.ResponseWriter, r *http.Request) {
	var in struct{ Home string }
	if !readJSON(w, r, &in) {
		return
	}
	s.changeMe(w, r, func(st *State, u *User, name string) error {
		if d := st.Dashboards[in.Home]; in.Home != "" && (d == nil || !d.Public && u.access(name, d) == "") {
			return fmt.Errorf("there's no dashboard %q", in.Home)
		}
		u.Home = in.Home
		return nil
	})
}

// changeMe runs fn on a copy of the logged-in user as they are in the request's organization, and saves its
// favorites and home there if it returns nil.
func (s *Server) changeMe(w http.ResponseWriter, r *http.Request, fn func(st *State, u *User, name string) error) {
	name, u := s.who(r)
	if u == nil || name == "" {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	org := u.inOrg()
	err := s.st.update(func(st *State) error {
		old := st.Users[name]
		if old == nil {
			return errNotFound
		}
		nu := *effective(old, org)
		if err := fn(st, &nu, name); err != nil {
			return err
		}
		m := Membership{Modules: []string{}, Actions: []string{}, Dashboards: map[string]string{}} // a server admin's first there
		if was := membershipOf(old, org); was != nil {
			m = *was
		}
		m.Favorites, m.Home = nu.Favorites, nu.Home
		st.Users[name] = setMember(old, org, &m)
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
