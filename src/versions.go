package unidash

// Dashboard versions: each save keeps the dashboard as it was, with who saved that one and when, up to
// maxVersions per dashboard (the oldest go first). They live in the log database's _versions table, so
// backups carry them and state.json stays small, created on first use; with -db, in PostgreSQL (pgstate.go). Only editors of a dashboard see
// its versions; deleting the dashboard deletes them.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"
)

const maxVersions = 50

const versionSchema = `CREATE TABLE IF NOT EXISTS _versions (slug TEXT NOT NULL, n INTEGER NOT NULL, t INTEGER NOT NULL,
	"user" TEXT NOT NULL, name TEXT NOT NULL, widgets INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY (slug, n)) WITHOUT ROWID;`

// versionedDB is the log database whose _versions table is known to exist; a restore opens a new one.
var versionedDB atomic.Pointer[logDB]

func (s *Server) versionDB() (*sqlDB, error) {
	if s.pg != nil {
		return &sqlDB{DB: s.pg, pg: true}, nil
	}
	db := s.hub.db.Load()
	if db == nil {
		return nil, errors.New("the log database isn't open, so there are no versions")
	}
	if versionedDB.Load() != db {
		if _, err := db.sql.Exec(versionSchema); err != nil {
			return nil, err
		}
		versionedDB.Store(db)
	}
	return &sqlDB{DB: db.sql}, nil
}

// keepVersion saves d, a dashboard just replaced, as its newest version and drops those past maxVersions.
// A failure is logged: the save it belongs to has already happened.
func (s *Server) keepVersion(d *Dashboard) {
	db, err := s.versionDB()
	if err == nil {
		b, _ := json.Marshal(d)
		// Saves of one dashboard at once, on two instances, can pick the same n: each that loses picks again, so it
		// waits only for the others that won.
		for {
			var res sql.Result
			if res, err = db.Exec(`INSERT INTO _versions (slug, n, t, "user", name, widgets, data)
				VALUES (?, (SELECT coalesce(max(n), 0) + 1 FROM _versions WHERE slug = ?), ?, ?, ?, ?, ?) ON CONFLICT (slug, n) DO NOTHING`,
				d.Slug, d.Slug, d.Saved, d.SavedBy, d.Name, len(d.Widgets), string(b)); err != nil {
				break
			}
			if n, rerr := res.RowsAffected(); n > 0 || rerr != nil {
				err = rerr
				break
			}
		}
	}
	if err == nil {
		_, err = db.Exec(`DELETE FROM _versions WHERE slug = ? AND n <= (SELECT max(n) FROM _versions WHERE slug = ?) - ?`, d.Slug, d.Slug, maxVersions)
	}
	if err != nil {
		log.Printf("dashboard %s: keeping the previous version: %v", d.Slug, err)
	}
}

// dropVersions deletes a deleted dashboard's versions.
func (s *Server) dropVersions(slug string) {
	if db, err := s.versionDB(); err == nil {
		if _, err := db.Exec(`DELETE FROM _versions WHERE slug = ?`, slug); err != nil {
			log.Printf("dashboard %s: deleting its versions: %v", slug, err)
		}
	}
}

// listVersions lists a dashboard's versions, newest first: GET /api/dashboards/{slug}/versions.
func (s *Server) listVersions(w http.ResponseWriter, r *http.Request) {
	d, _ := s.editable(w, r)
	if d == nil {
		return
	}
	db, err := s.versionDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	rows, err := db.Query(`SELECT n, t, "user", name, widgets FROM _versions WHERE slug = ? ORDER BY n DESC`, d.Slug)
	if err != nil {
		httpError(w, err)
		return
	}
	defer rows.Close()
	type version struct {
		N       int    `json:"n"`
		Time    int64  `json:"time"` // unix seconds it was saved; 0 = before versions were kept
		User    string `json:"user"`
		Name    string `json:"name"`
		Widgets int    `json:"widgets"`
	}
	out := []version{}
	for rows.Next() {
		var v version
		if err := rows.Scan(&v.N, &v.Time, &v.User, &v.Name, &v.Widgets); err != nil {
			httpError(w, err)
			return
		}
		out = append(out, v)
	}
	writeJSON(w, out)
}

// version reads version {n} of the dashboard r may change, or writes an error and returns nil.
func (s *Server) version(w http.ResponseWriter, r *http.Request) (*Dashboard, *User) {
	d, u := s.editable(w, r)
	if d == nil {
		return nil, nil
	}
	db, err := s.versionDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return nil, nil
	}
	n, _ := strconv.Atoi(r.PathValue("n"))
	var data string
	err = db.QueryRow(`SELECT data FROM _versions WHERE slug = ? AND n = ?`, d.Slug, n).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "no such version", http.StatusNotFound)
		return nil, nil
	}
	var v Dashboard
	if err == nil {
		err = json.Unmarshal([]byte(data), &v)
	}
	if err != nil {
		httpError(w, err)
		return nil, nil
	}
	return &v, u
}

// getVersion sends one version, without the widgets the editor may not see, as getDashboard leaves them out.
func (s *Server) getVersion(w http.ResponseWriter, r *http.Request) {
	v, u := s.version(w, r)
	if v == nil {
		return
	}
	shown := []*Widget{}
	s.st.view(func(st *State) {
		for _, wd := range v.Widgets {
			if sees(st, u, false, wd.Feed) {
				shown = append(shown, wd)
			}
		}
	})
	v.Widgets = shown
	writeJSON(w, v)
}

// restoreVersion makes a version the dashboard again; the one it replaces becomes a version, like any save.
// The owner and background stay the dashboard's own.
func (s *Server) restoreVersion(w http.ResponseWriter, r *http.Request) {
	v, _ := s.version(w, r)
	if v == nil {
		return
	}
	name, _ := s.who(r)
	v.Saved, v.SavedBy = time.Now().Unix(), name
	if err := checkDashboard(v); err != nil {
		httpError(w, err)
		return
	}
	slug := r.PathValue("slug")
	var old *Dashboard
	err := s.st.update(func(st *State) error {
		if old = st.Dashboards[slug]; old == nil {
			return errNotFound
		}
		if err := old.locked(); err != nil {
			return err
		}
		v.Slug, v.Owner, v.Background, v.Prov, v.Org = slug, old.Owner, old.Background, old.Prov, old.Org
		linkLibrary(st, v) // library widgets show their item as it is now, or keep their copy if it's gone
		st.Dashboards[slug] = v
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.keepVersion(old)
	s.hub.reload(slug)
	w.WriteHeader(http.StatusNoContent)
}

// sameDashboard says whether a save changes nothing but who saved it and when.
func sameDashboard(a, b *Dashboard) bool {
	x, y := *a, *b
	x.Saved, x.SavedBy, y.Saved, y.SavedBy = 0, "", 0, ""
	bx, _ := json.Marshal(x)
	by, _ := json.Marshal(y)
	return bytes.Equal(bx, by)
}
