package unidash

// Exporting and importing dashboards: a dashboard as one JSON file, with its name, look, widgets (and their
// options), time range, variables, folder, tags and background, to keep as a copy or to bring to another
// UniDash server. Versions stay behind too. Sharing (public, open controls) and the owner stay behind; the importer owns the copy, like one they made.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// dashboardFile is the exported file's content.
type dashboardFile struct {
	Kind       string            `json:"unidash"` // always "dashboard"
	Version    int               `json:"version"`
	Exported   time.Time         `json:"exported"`
	Name       string            `json:"name"`
	Theme      map[string]string `json:"theme"`
	CSS        string            `json:"css,omitempty"`
	Widgets    []*Widget         `json:"widgets"` // with their options
	Time       *TimeRange        `json:"time,omitempty"`
	Variables  []*Variable       `json:"variables,omitempty"`
	Folder     string            `json:"folder,omitempty"`
	Tags       []string          `json:"tags,omitempty"`
	Background *fileBackground   `json:"background,omitempty"`
}

type fileBackground struct {
	Type string `json:"type"`
	Data string `json:"data"` // base64
}

// exportDashboard sends a dashboard as a file, to anyone logged in who may see it.
func (s *Server) exportDashboard(w http.ResponseWriter, r *http.Request) {
	d, u, guest, _ := s.board(w, r)
	if d == nil {
		return
	}
	if guest {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	shown := []*Widget{} // only those getDashboard shows this viewer
	s.st.view(func(st *State) {
		for _, wd := range d.Widgets {
			if sees(st, u, false, wd.Feed) || queriesNothing(wd) {
				shown = append(shown, wd)
			}
		}
	})
	f := dashboardFile{Kind: "dashboard", Version: 1, Exported: time.Now().UTC().Truncate(time.Second),
		Name: d.Name, Theme: d.Theme, CSS: d.CSS, Widgets: unlinked(shown), Time: d.Time, Variables: d.Variables, // library widgets as copies
		Folder: d.Folder, Tags: d.Tags}
	if d.Background != "" {
		if b, err := os.ReadFile(s.backgroundPath(d.Slug)); err == nil {
			f.Background = &fileBackground{Type: d.Background, Data: base64.StdEncoding.EncodeToString(b)}
		}
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.unidash.json"`, d.Slug))
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(f)
}

// importDashboard makes a new dashboard from an exported file. Widgets keep their sources by name; any
// this server doesn't have show as missing until a source with that name is added.
func (s *Server) importDashboard(w http.ResponseWriter, r *http.Request) {
	var f dashboardFile
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&f); err != nil {
		http.Error(w, "that isn't a dashboard file: "+err.Error(), http.StatusBadRequest)
		return
	}
	d, bg, err := f.dashboard()
	if err != nil {
		httpError(w, err)
		return
	}
	name, u := s.who(r)
	if !u.Admin {
		d.Owner = name
	}
	d.Saved, d.SavedBy, d.Org = time.Now().Unix(), name, orgTag(u.inOrg())
	err = s.st.update(func(st *State) error {
		if err := dashboardsQuota(st, u.inOrg(), name, u); err != nil { // quota.go
			return err
		}
		if err := mayAddWidgets(st, u, d.Widgets, nil); err != nil { // server.go
			return err
		}
		base := slugify(d.Name)
		d.Slug = base
		for i := 2; st.Dashboards[d.Slug] != nil; i++ {
			d.Slug = fmt.Sprintf("%s-%d", base, i)
		}
		if bg != nil {
			if err := s.st.putFile("backgrounds/"+d.Slug, bg); err != nil {
				return err
			}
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

// dashboard checks the file and turns it into a dashboard (without a slug) and its background, if any.
func (f *dashboardFile) dashboard() (*Dashboard, []byte, error) {
	if f.Kind != "dashboard" {
		return nil, nil, errors.New("that isn't a UniDash dashboard file")
	}
	if f.Version > 1 {
		return nil, nil, errors.New("this dashboard file is from a newer UniDash; update this server first")
	}
	d := &Dashboard{Name: f.Name, Theme: f.Theme, CSS: f.CSS, Widgets: unlinked(f.Widgets), Time: f.Time, Variables: f.Variables,
		Folder: f.Folder, Tags: f.Tags}
	if d.Widgets == nil {
		d.Widgets = []*Widget{}
	}
	for _, wd := range d.Widgets {
		if wd != nil && wd.Feed != "query" && !strings.Contains(wd.Feed, "/") {
			return nil, nil, fmt.Errorf("widget %q has a bad source", wd.ID)
		}
	}
	if err := checkDashboard(d); err != nil {
		return nil, nil, err
	}
	if f.Background == nil {
		return d, nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(f.Background.Data)
	if err != nil || len(b) > 20<<20 {
		return nil, nil, errors.New("the background in the file is damaged or too large")
	}
	ct := http.DetectContentType(b)
	if !backgroundTypes[ct] {
		return nil, nil, errors.New("the background in the file isn't an image or video UniDash can show")
	}
	d.Background = ct
	return d, b, nil
}
