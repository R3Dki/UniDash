package unidash

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// testPG, when set, puts the state of servers made by newTestServer and newLogTestServer in PostgreSQL there.
var testPG string

// pgURL makes a schema of its own on the test database (UNIDASH_TEST_PG) and returns a URL that uses it. The
// schema is dropped after the test.
func pgURL(t *testing.T) string {
	t.Helper()
	base := os.Getenv("UNIDASH_TEST_PG")
	if base == "" {
		t.Skip("set UNIDASH_TEST_PG to a PostgreSQL URL to run this test")
	}
	db, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	schema := "test_" + strings.ToLower(rand.Text()[:12])
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
		db.Close()
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// usePGForTest moves st to testPG, if it's set.
func usePGForTest(t *testing.T, st *store) {
	t.Helper()
	if testPG == "" {
		return
	}
	if err := st.usePG(testPG); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.pg.db.Close() })
}

// pgStore opens a data folder with the state in PostgreSQL.
func pgStore(t *testing.T, dir, url string) *store {
	t.Helper()
	st, err := openStoreDB(dir, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		st.pg.db.Close()
		st.lock.Close()
	})
	return st
}

func stateJSON(st *store) (s string) {
	st.view(func(state *State) {
		b, _ := json.Marshal(state)
		s = string(b)
	})
	return s
}

// within waits up to 5 s for ok.
func within(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited 5 s for %s", what)
		}
	}
}

func TestPGStateMoveIn(t *testing.T) {
	u := pgURL(t)
	// An instance from before -db: state.json, a background and a version in the log database.
	dir := t.TempDir()
	old, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	old.update(func(st *State) error {
		st.Users["ann"] = &User{Password: "x", Admin: true, Dashboards: map[string]string{}}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home", Background: "image/png"}
		st.Playlists = map[string]*Playlist{"tour": {Slug: "tour", Name: "Tour"}}
		st.Rules.MaxRate = 12345
		return nil
	})
	old.putFile("backgrounds/home", []byte("picture"))
	ldb, err := openSQLite(filepath.Join(dir, "logdb.sqlite"), versionSchema)
	if err != nil {
		t.Fatal(err)
	}
	ldb.Exec(`INSERT INTO _versions VALUES ('home', 1, 1, 'ann', 'Home', 0, '{}')`)
	ldb.Close()
	old.lock.Close()

	a := pgStore(t, dir, u)
	b := pgStore(t, t.TempDir(), u) // another instance, its data folder empty
	if got, want := stateJSON(b), stateJSON(a); got != want {
		t.Errorf("the other instance has\n%s\nwant\n%s", got, want)
	}
	b.view(func(st *State) {
		if st.Users["ann"] == nil || st.Rules.MaxRate != 12345 || st.Playlists["tour"] == nil || len(st.History.Stages) == 0 {
			t.Errorf("not moved in, or without defaults: %+v %+v", st.Users, st.Rules)
		}
	})
	if pic, _ := os.ReadFile(filepath.Join(b.dir, "backgrounds", "home")); string(pic) != "picture" {
		t.Errorf("background: %q", pic)
	}
	var n int
	if a.pg.db.QueryRow(`SELECT count(*) FROM unidash_versions WHERE "user" = 'ann'`).Scan(&n); n != 1 {
		t.Errorf("%d versions moved in, want 1", n)
	}

	// Changes and deletions come back the same from the rows.
	err = a.update(func(st *State) error {
		delete(st.Dashboards, "home")
		st.Users["bob"] = &User{Dashboards: map[string]string{}}
		st.Rules.MaxRate = 1
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := stateJSON(pgStore(t, t.TempDir(), u)), stateJSON(a); got != want {
		t.Errorf("read back\n%s\nwant\n%s", got, want)
	}

	// A database that has a state keeps it: another folder's state.json isn't moved in.
	dir2 := t.TempDir()
	os.WriteFile(filepath.Join(dir2, "state.json"), []byte(`{"users":{"zed":{"admin":true}}}`), 0o600)
	pgStore(t, dir2, u).view(func(st *State) {
		if st.Users["zed"] != nil || st.Users["bob"] == nil {
			t.Errorf("a second state.json was moved in: %v", st.Users)
		}
	})
}

func TestPGStateFollows(t *testing.T) {
	u := pgURL(t)
	a, b := pgStore(t, t.TempDir(), u), pgStore(t, t.TempDir(), u)
	var mu sync.Mutex
	var seen []stateChange
	go b.listen(t.Context(), func(c []stateChange) {
		mu.Lock()
		seen = append(seen, c...)
		mu.Unlock()
	})
	saw := func(c stateChange) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			return slices.Contains(seen, c)
		}
	}
	has := func(st *store, slug string) (name string) {
		st.view(func(s *State) {
			if d := s.Dashboards[slug]; d != nil {
				name = d.Name
			}
		})
		return name
	}

	// Notified.
	a.update(func(st *State) error {
		st.Dashboards["x"] = &Dashboard{Slug: "x", Name: "X"}
		return nil
	})
	within(t, "the new dashboard", saw(stateChange{"dashboards", "x"}))
	if has(b, "x") != "X" {
		t.Error("b passed the change on without having it")
	}
	mu.Lock()
	seen = nil
	mu.Unlock()
	a.update(func(st *State) error {
		delete(st.Dashboards, "x")
		return nil
	})
	within(t, "the deleted dashboard", saw(stateChange{"dashboards", "x"}))
	if has(b, "x") != "" {
		t.Error("b still has the deleted dashboard")
	}

	// A row saved without a notice is found by catching up.
	c := pgStore(t, t.TempDir(), u)
	a.pg.db.Exec(`INSERT INTO unidash_state VALUES (1, 'dashboards', 'y', '{"slug":"y","name":"Y"}', nextval('unidash_state_rev'))`)
	var got []stateChange
	if err := c.catchUp(t.Context(), func(ch []stateChange) { got = ch }); err != nil {
		t.Fatal(err)
	}
	if has(c, "y") != "Y" || !slices.Equal(got, []stateChange{{"dashboards", "y"}}) {
		t.Errorf("catching up: %q %v", has(c, "y"), got)
	}

	// An update catches up before it runs, and the change is still passed on afterwards.
	a.update(func(st *State) error {
		st.Dashboards["z"] = &Dashboard{Slug: "z", Name: "Z"}
		return nil
	})
	c.update(func(st *State) error {
		if st.Dashboards["z"] == nil {
			t.Error("the update didn't see the newer dashboard")
		}
		return errUnchanged
	})
	got = nil
	c.catchUp(t.Context(), func(ch []stateChange) { got = ch })
	if !slices.Contains(got, stateChange{"dashboards", "z"}) {
		t.Errorf("the change an update caught up with wasn't passed on: %v", got)
	}
}

func TestPGStateConcurrent(t *testing.T) {
	t.Parallel()
	u := pgURL(t)
	stores := []*store{pgStore(t, t.TempDir(), u), pgStore(t, t.TempDir(), u)}
	var wg sync.WaitGroup
	for n, st := range stores {
		for i := range 20 {
			wg.Go(func() {
				err := st.update(func(s *State) error {
					s.Rules.MaxRate++
					s.Users[fmt.Sprintf("u%d-%d", n, i)] = &User{}
					return nil
				})
				if err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	want := defaultRules.MaxRate + 40
	for n, st := range stores {
		st.catchUp(t.Context(), nil)
		st.view(func(s *State) {
			if s.Rules.MaxRate != want || len(s.Users) != 40 {
				t.Errorf("store %d: rate %d, want %d; %d users, want 40", n, s.Rules.MaxRate, want, len(s.Users))
			}
		})
	}
}

func TestPGStateChanged(t *testing.T) {
	testPG = pgURL(t)
	defer func() { testPG = "" }()
	a, b := newTestServer(t), newTestServer(t)
	viewer := newClient(1 << 20)
	b.hub.subscribe(viewer, "home", nil, nil)

	a.st.update(func(st *State) error {
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home"}
		st.Rules.MaxRate = 777
		st.Instances["clock"] = &Instance{Module: "logs", Settings: map[string]string{}}
		return nil
	})
	running := func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.runners["clock"] != nil
	}
	within(t, "the rules", func() bool { return b.rule().MaxRate == 777 })
	within(t, "the source to start", running)
	within(t, "the dashboard to reload", func() bool {
		frames, _ := viewer.take()
		return slices.ContainsFunc(frames, func(f []byte) bool { return bytes.Contains(f, []byte(`"reload":true`)) })
	})
	a.st.update(func(st *State) error {
		delete(st.Instances, "clock")
		return nil
	})
	within(t, "the source to stop", func() bool { return !running() })
}

func TestPGFiles(t *testing.T) {
	u := pgURL(t)
	a, b := pgStore(t, t.TempDir(), u), pgStore(t, t.TempDir(), u)
	read := func(st *store) string {
		pic, err := os.ReadFile(filepath.Join(st.dir, "backgrounds", "home"))
		if err != nil {
			return "none"
		}
		return string(pic)
	}
	for _, pic := range []string{"one", "two", ""} {
		var data []byte
		if pic != "" {
			data = []byte(pic)
		}
		if err := a.putFile("backgrounds/home", data); err != nil {
			t.Fatal(err)
		}
		if err := b.catchUp(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		want := pic
		if pic == "" {
			want = "none"
		}
		if read(a) != want || read(b) != want {
			t.Errorf("saved %q: a has %q, b %q", pic, read(a), read(b))
		}
	}
}

// TestPGDashboardData runs the tests of versions, snapshots and annotations on PostgreSQL.
func TestPGDashboardData(t *testing.T) {
	for name, test := range map[string]func(*testing.T){"versions": TestDashboardVersions, "snapshots": TestSnapshotData,
		"snapshot list": TestSnapshotListExpiryAndLimits, "annotations": TestAnnotationAPI} {
		t.Run(name, func(t *testing.T) {
			testPG = pgURL(t)
			defer func() { testPG = "" }()
			test(t)
		})
	}
}

func TestPGBackup(t *testing.T) {
	testPG = pgURL(t)
	defer func() { testPG = "" }()
	s := newTestServer(t)
	s.openLogDB()
	defer s.closeLogDB()
	s.st.update(func(st *State) error {
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Old"}
		return nil
	})
	s.st.putFile("backgrounds/home", []byte("old picture"))
	if _, err := s.addAnnotation(annotation{Time: 1000, Text: "deploy"}); err != nil {
		t.Fatal(err)
	}
	bk, err := s.backup("manual")
	if err != nil {
		t.Fatal(err)
	}
	s.pg.Exec(`DELETE FROM unidash_annotations`)
	s.st.putFile("backgrounds/home", []byte("new picture"))
	s.st.update(func(st *State) error {
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "New"}
		return nil
	})

	if err := s.restore(filepath.Join(s.backupDir(), bk.Name), true); err != nil {
		t.Fatal(err)
	}
	var text string
	var pic []byte
	s.pg.QueryRow(`SELECT text FROM unidash_annotations`).Scan(&text)
	s.pg.QueryRow(`SELECT data FROM unidash_files WHERE path = 'backgrounds/home'`).Scan(&pic)
	other := pgStore(t, t.TempDir(), testPG) // as another instance starting now reads it
	other.view(func(st *State) {
		if text != "deploy" || string(pic) != "old picture" || st.Dashboards["home"].Name != "Old" {
			t.Errorf("restored: annotation %q, background %q, dashboard %q", text, pic, st.Dashboards["home"].Name)
		}
	})
}
