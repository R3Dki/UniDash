package main

// Library widgets: one widget, with its feed or query panel options and the size it starts at, shared by several
// dashboards. A dashboard widget names its item in lib and keeps its own place and size; its feed, title, kind and
// options are the item's, copied into every dashboard that uses it whenever the item or the dashboard is saved. So
// everything that reads dashboards (viewers, the event stream, buttons, export, versions, snapshots) works as before,
// and viewers only get the widget if they may see its feed, like any widget. Items live in state.json.
//
// Anyone logged in who may change a dashboard can save a widget to the library. An item can be changed or deleted by
// those who may create dashboards, its maker and admins, if they may see its feed. Deleting one in use asks first
// (?unlink=1); the dashboards keep their copy, unlinked.

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
)

// A LibraryWidget is one shared widget. Dashboard widgets name it by its id in lib.
type LibraryWidget struct {
	ID      string          `json:"id"`
	Feed    string          `json:"feed"`
	Title   string          `json:"title"`
	Kind    string          `json:"kind,omitempty"`
	Options json.RawMessage `json:"options,omitempty"`
	W       int             `json:"w"` // the size it starts at on a dashboard; each dashboard then keeps its own
	H       int             `json:"h"`
	Owner   string          `json:"owner,omitempty"` // who made it
	Saved   int64           `json:"saved,omitempty"`
	SavedBy string          `json:"savedBy,omitempty"`
	Org     int             `json:"org,omitempty"` // 0 = 1
}

func (s *Server) libraryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/library", s.listLibrary)
	mux.HandleFunc("POST /api/library", s.createLibrary)
	mux.HandleFunc("PUT /api/library/{id}", s.putLibrary)
	mux.HandleFunc("DELETE /api/library/{id}", s.deleteLibrary)
}

// linkLibrary gives d's library widgets their items' feed, title, kind and options, and unlinks those whose item is
// gone, keeping what they show. It changes d's widgets in place, so they must be the caller's own. It says whether
// anything changed.
func linkLibrary(st *State, d *Dashboard) (changed bool) {
	for _, wd := range d.Widgets {
		if wd == nil || wd.Lib == "" {
			continue
		}
		it := st.Library[wd.Lib]
		if it == nil || orgID(it.Org) != orgID(d.Org) { // gone, or another organization's (orgs.go)
			wd.Lib, changed = "", true
		} else if wd.Feed != it.Feed || wd.Title != it.Title || wd.Kind != it.Kind || !bytes.Equal(wd.Options, it.Options) {
			wd.Feed, wd.Title, wd.Kind, wd.Options, changed = it.Feed, it.Title, it.Kind, it.Options, true
		}
	}
	return changed
}

// relink applies the library to every dashboard using item id, as new copies saved by who, and returns the
// dashboards they replace, for their versions. It fails, changing nothing, if a dashboard would become invalid
// (a feed using a variable it doesn't have).
func relink(st *State, id, who string) (old []*Dashboard, err error) {
	now := time.Now().Unix()
	fresh := map[string]*Dashboard{}
	for slug, d := range st.Dashboards {
		if d.locked() != nil || !slices.ContainsFunc(d.Widgets, func(w *Widget) bool { return w.Lib == id }) {
			continue // a provisioned dashboard is its file's (provision.go)
		}
		nd := *d
		nd.Widgets = make([]*Widget, len(d.Widgets))
		for i, w := range d.Widgets {
			c := *w
			nd.Widgets[i] = &c
		}
		if !linkLibrary(st, &nd) {
			continue
		}
		if err := checkDashboard(&nd); err != nil {
			return nil, fmt.Errorf("dashboard %s: %w", d.Name, err)
		}
		nd.Saved, nd.SavedBy = now, who
		fresh[slug] = &nd
		old = append(old, d)
	}
	for slug, d := range fresh {
		st.Dashboards[slug] = d
	}
	return old, nil
}

// unlinked copies widgets without their library links, for a dashboard file that has to work anywhere.
func unlinked(ws []*Widget) []*Widget {
	out := make([]*Widget, len(ws))
	for i, w := range ws {
		if w != nil {
			c := *w
			c.Lib = ""
			w = &c
		}
		out[i] = w
	}
	return out
}

func checkItem(it *LibraryWidget) error {
	it.Title = strings.TrimSpace(it.Title)
	if string(it.Options) == "null" {
		it.Options = nil
	}
	anyVar := func(string) (string, bool) { return "x", true } // which variables exist is up to each dashboard
	switch {
	case it.Feed != "query" && !validFeed(resolveFeed(it.Feed, anyVar)):
		return fmt.Errorf("bad feed %q", it.Feed)
	case len(it.Title) > 100:
		return errors.New("widget title too long")
	case it.Kind != "" && !kindRe.MatchString(it.Kind):
		return errors.New("bad widget kind")
	case len(it.Options) > 16<<10 || len(it.Options) > 0 && (it.Options[0] != '{' || !json.Valid(it.Options)):
		return errors.New("options must be a JSON object of up to 16 KB")
	case it.W < 1 || it.W > 48 || it.H < 1 || it.H > 50:
		return errors.New("the size is 1 to 48 columns and 1 to 50 rows")
	}
	return nil
}

// mayChangeItem says whether user name may change or delete it.
func mayChangeItem(st *State, name string, u *User, it *LibraryWidget) bool {
	return u != nil && sees(st, u, false, it.Feed) && (u.Admin || u.Edit || it.Owner == name)
}

// listLibrary lists the items whose feed the user may see, with their module, how many dashboards use each, and
// whether the user may change it.
func (s *Server) listLibrary(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	if u == nil {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	type view struct {
		*LibraryWidget
		Module   string    `json:"module"`
		Manifest *Manifest `json:"manifest,omitempty"`
		Uses     int       `json:"uses"` // dashboards that show it
		Edit     bool      `json:"edit"`
	}
	out := []view{}
	s.st.view(func(st *State) {
		for _, it := range st.Library {
			if !sees(st, u, false, it.Feed) || orgID(it.Org) != u.inOrg() {
				continue
			}
			v := view{LibraryWidget: it, Module: moduleIn(st, it.Feed), Edit: mayChangeItem(st, name, u, it)}
			for _, d := range st.Dashboards {
				if slices.ContainsFunc(d.Widgets, func(w *Widget) bool { return w.Lib == it.ID }) {
					v.Uses++
				}
			}
			out = append(out, v)
		}
	})
	for i := range out {
		out[i].Manifest = s.manifest(out[i].Module) // takes s.mu, so not under the store's lock
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Title+" "+out[i].Feed), strings.ToLower(out[j].Title+" "+out[j].Feed)
		return a < b || a == b && out[i].ID < out[j].ID
	})
	writeJSON(w, out)
}

// createLibrary saves a widget to the library: {"feed", "title", "kind", "options", "w", "h"}. It answers with the
// item, whose id the dashboard widget then names in lib.
func (s *Server) createLibrary(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	if u == nil {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	var it LibraryWidget
	if !readJSON(w, r, &it) {
		return
	}
	if err := checkItem(&it); err != nil {
		httpError(w, err)
		return
	}
	it.ID, it.Owner, it.Saved, it.SavedBy, it.Org = rand.Text()[:12], name, time.Now().Unix(), name, orgTag(u.inOrg())
	err := s.st.update(func(st *State) error {
		may := u.Admin || u.Edit
		for _, d := range st.Dashboards {
			may = may || u.access(name, d) == "edit"
		}
		if !may {
			return errNotAllowed
		}
		if st.Library == nil {
			st.Library = map[string]*LibraryWidget{}
		}
		st.Library[it.ID] = &it
		return nil
	})
	if errors.Is(err, errNotAllowed) {
		http.Error(w, "only those who may change a dashboard can add to the library", http.StatusForbidden)
		return
	}
	if err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, it)
}

var errNotAllowed = errors.New("not allowed")

// putLibrary changes an item: {"feed", "title", "kind", "options"}, and "w" and "h" when they change. Every
// dashboard that uses it changes with it, keeping a version of how it was, and its viewers reload it.
func (s *Server) putLibrary(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	if u == nil {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	var in LibraryWidget
	if !readJSON(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	var old []*Dashboard
	err := s.st.update(func(st *State) error {
		cur := st.Library[id]
		if cur == nil || orgID(cur.Org) != u.inOrg() || !sees(st, u, false, cur.Feed) {
			return errNotFound
		}
		if !mayChangeItem(st, name, u, cur) {
			return errNotAllowed
		}
		it := *cur
		it.Feed, it.Title, it.Kind, it.Options, it.Saved, it.SavedBy = in.Feed, in.Title, in.Kind, in.Options, time.Now().Unix(), name
		if in.W > 0 && in.H > 0 {
			it.W, it.H = in.W, in.H
		}
		if err := checkItem(&it); err != nil {
			return err
		}
		st.Library[id] = &it
		var err error
		if old, err = relink(st, id, name); err != nil {
			st.Library[id] = cur
		}
		return err
	})
	s.afterRelink(w, err, old)
}

// deleteLibrary deletes an item. One in use needs ?unlink=1: its dashboards keep their copy, unlinked.
func (s *Server) deleteLibrary(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	if u == nil {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	id, uses := r.PathValue("id"), 0
	var old []*Dashboard
	err := s.st.update(func(st *State) error {
		it := st.Library[id]
		if it == nil || orgID(it.Org) != u.inOrg() || !sees(st, u, false, it.Feed) {
			return errNotFound
		}
		if !mayChangeItem(st, name, u, it) {
			return errNotAllowed
		}
		for _, d := range st.Dashboards {
			if slices.ContainsFunc(d.Widgets, func(w *Widget) bool { return w.Lib == id }) {
				uses++
			}
		}
		if uses > 0 && r.URL.Query().Get("unlink") == "" {
			return errInUse
		}
		delete(st.Library, id)
		var err error
		if old, err = relink(st, id, name); err != nil {
			st.Library[id] = it
		}
		return err
	})
	if errors.Is(err, errInUse) {
		http.Error(w, fmt.Sprintf("%d dashboards use it: delete it with ?unlink=1, and they keep their copy", uses), http.StatusConflict)
		return
	}
	s.afterRelink(w, err, old)
}

var errInUse = errors.New("in use")

// afterRelink answers a change to the library, then keeps the versions of the dashboards it changed and reloads them.
func (s *Server) afterRelink(w http.ResponseWriter, err error, old []*Dashboard) {
	switch {
	case errors.Is(err, errNotAllowed):
		http.Error(w, "only its maker, admins and those who may create dashboards can change it", http.StatusForbidden)
		return
	case err != nil:
		httpError(w, err)
		return
	}
	for _, d := range old {
		s.keepVersion(d)
		s.hub.reload(d.Slug)
	}
	w.WriteHeader(http.StatusNoContent)
}
