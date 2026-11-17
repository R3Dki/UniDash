package unidash

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// backupHas tells whether any file of a backup contains s.
func backupHas(t *testing.T, s *Server, name, text string) bool {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(s.backupDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(s.backupDir(), name, e.Name()))
		if bytes.Contains(b, []byte(text)) {
			return true
		}
	}
	return false
}

func TestBackupCopies(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.openLogDB()
	defer s.closeLogDB()
	s.record(1, "pc", true, "note-before")
	f := s.hub.ensure("pc/logs", "logs", false)
	f.setKeep(3)
	s.hub.publish(f, []byte(`{"n":"msg-before"}`))

	b, err := s.backup("manual")
	if err != nil {
		t.Fatal(err)
	}
	s.hub.publish(f, []byte(`{"n":"msg-after"}`))
	s.record(2, "pc", false, "note-after")
	s.hub.db.Load().flush()

	if !backupRe.MatchString(b.Name) || b.Reason != "manual" || b.Size == 0 || time.Since(time.Unix(b.Time, 0)) > time.Minute {
		t.Errorf("bad backup %+v", b)
	}
	if !backupHas(t, s, b.Name, "msg-before") || backupHas(t, s, b.Name, "msg-after") ||
		!backupHas(t, s, b.Name, "note-before") || backupHas(t, s, b.Name, "note-after") {
		t.Error("the backup should hold exactly the messages and availability from before it")
	}
	for _, f := range []string{filepath.Join(s.backupDir(), b.Name, "logdb.sqlite"), filepath.Join(s.backupDir(), b.Name, "settings", "audit.sqlite"),
		s.logDBPath(), s.logDBPath() + "-wal", filepath.Join(s.st.dir, "audit.sqlite")} {
		if fi, err := os.Stat(f); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s should exist, readable only by its owner: %v %v", filepath.Base(f), fi.Mode(), err)
		}
	}
	if b2, _ := s.backup("manual"); b2.Name == b.Name || len(s.backups()) != 2 {
		t.Errorf("a second backup got name %q", b2.Name)
	}
}

func TestBackupSettingsAndPrune(t *testing.T) {
	s := newTestServer(t)
	now := time.Now()
	add := func(age time.Duration, reason string) string {
		name := now.Add(-age).Format(backupTime) + "-" + reason
		os.MkdirAll(filepath.Join(s.backupDir(), name), 0o750)
		return name
	}
	b1, b2, b3 := add(time.Hour, "auto"), add(26*time.Hour, "manual"), add(50*time.Hour, "auto")
	add(40*24*time.Hour, "before-restore")
	os.MkdirAll(filepath.Join(s.backupDir(), "keep-me"), 0o750)

	put := func(body string) int {
		w := httptest.NewRecorder()
		s.putBackupSettings(w, httptest.NewRequest("PUT", "/api/backups/settings", strings.NewReader(body)))
		return w.Code
	}
	names := func() (out []string) {
		for _, b := range s.backups() {
			out = append(out, b.Name)
		}
		return out
	}
	for _, body := range []string{`{"every":"hourly"}`, `{"every":"custom","interval":59}`, `{"every":"daily","maxAge":-1}`, `{"every":"daily","limit":-1}`, `nope`} {
		if code := put(body); code != 400 {
			t.Errorf("%s: got %d, want 400", body, code)
		}
	}
	if len(names()) != 4 {
		t.Fatal("rejected settings pruned backups")
	}
	for _, c := range []struct {
		body string
		want []string
	}{
		{`{"every":"daily","maxAge":2592000}`, []string{b1, b2, b3}}, // 30 days
		{`{"every":"daily","limit":2}`, []string{b1, b2}},
		{`{"enabled":true,"every":"custom","interval":3600,"maxAge":86400}`, []string{b1}},
	} {
		if code := put(c.body); code != 204 || !slices.Equal(names(), c.want) {
			t.Errorf("%s: got %d %v, want %v", c.body, code, names(), c.want)
		}
	}
	if set := s.backupSettings(); !set.Enabled || set.Every != "custom" || set.Interval != 3600 || set.MaxAge != 86400 {
		t.Errorf("settings not saved: %+v", set)
	}
	if next := s.nextBackup().Unix(); next != now.Unix() {
		t.Errorf("next backup at %v, want %v", time.Unix(next, 0), now)
	}
	if _, err := os.Stat(filepath.Join(s.backupDir(), "keep-me")); err != nil {
		t.Error("pruning deleted a folder that isn't a backup")
	}
}

func TestNextDue(t *testing.T) {
	last := time.Date(2026, 1, 31, 10, 0, 0, 0, time.Local)
	for _, c := range []struct {
		set  BackupSettings
		want time.Time
	}{
		{BackupSettings{Every: "daily"}, last.Add(24 * time.Hour)},
		{BackupSettings{Every: "weekly"}, last.Add(7 * 24 * time.Hour)},
		{BackupSettings{Every: "monthly"}, time.Date(2026, 3, 3, 10, 0, 0, 0, time.Local)}, // Feb 31 is Mar 3
		{BackupSettings{Every: "custom", Interval: 5400}, last.Add(90 * time.Minute)},
		{BackupSettings{Every: "custom"}, last.Add(time.Minute)}, // never back to back
	} {
		if got := nextDue(c.set, last); !got.Equal(c.want) {
			t.Errorf("%+v: got %v, want %v", c.set, got, c.want)
		}
	}
}

func TestBackupLoop(t *testing.T) { // not parallel: it waits a set time for the loop's first backup
	s := newTestServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	s.ctx = ctx
	s.openLogDB()
	defer s.closeLogDB()
	s.st.update(func(st *State) error { st.Backup = BackupSettings{Enabled: true, Every: "daily"}; return nil })
	done := make(chan struct{})
	go func() {
		s.backupLoop()
		close(done)
	}()
	for start := time.Now(); len(s.backups()) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatal("no backup made")
		}
	}
	time.Sleep(100 * time.Millisecond)
	if b := s.backups(); len(b) != 1 || b[0].Reason != "auto" {
		t.Errorf("want one auto backup, the next one a day later, got %+v", b)
	}
	cancel()
	<-done
}

func TestRestore(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.openLogDB()
	defer s.closeLogDB()
	f := s.hub.ensure("pc/logs", "logs", false)
	f.setKeep(3)
	s.record(1, "pc", false, "note-old")
	s.hub.publish(f, []byte(`{"n":"old1"}`))
	s.hub.publish(f, []byte(`{"n":"old2"}`))
	old, err := s.backup("manual")
	if err != nil {
		t.Fatal(err)
	}
	s.record(2, "pc", true, "note-new")
	s.hub.publish(f, []byte(`{"n":"new1"}`))
	viewer := newClient(1 << 20)
	s.hub.subscribe(viewer, "home", nil, nil)

	restore := func(name string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/backups/x/restore", nil)
		r.SetPathValue("name", name)
		s.restoreBackup(w, r)
		return w.Code
	}
	for _, name := range []string{"../logdb", "nope", old.Name + "x", "20991231-000000-auto"} {
		if code := restore(name); code != http.StatusNotFound {
			t.Errorf("restore %q: got %d, want 404", name, code)
		}
	}
	os.Mkdir(filepath.Join(s.backupDir(), "20200101-000000-auto"), 0o750) // made by a version before SQLite
	if code := restore("20200101-000000-auto"); code != http.StatusInternalServerError || len(s.backups()) != 2 {
		t.Errorf("an old backup should be refused before anything changes: %d %d backups", code, len(s.backups()))
	}
	os.Remove(filepath.Join(s.backupDir(), "20200101-000000-auto"))
	// Another feed keeps writing during the restore.
	busy := s.hub.ensure("pc2/logs", "logs", false)
	busy.setKeep(3)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				s.hub.publish(busy, []byte(`{"n":"busy"}`))
			}
		}
	})
	code := restore(old.Name)
	close(stop)
	wg.Wait()
	if code != http.StatusNoContent {
		t.Fatalf("restore: got %d", code)
	}
	if got, want := kept(s, "pc/logs"), `{"n":"old1"} {"n":"old2"}`; got != want {
		t.Errorf("after restore the feed has %s, want %s", got, want)
	}
	if e := s.lastAvail()["pc"]; e.Note != "note-old" {
		t.Errorf("availability after restore: %+v", e)
	}
	var before string
	for _, b := range s.backups() {
		if b.Reason == "before-restore" {
			before = b.Name
		}
	}
	if b := s.backups(); b[0].Name != before {
		t.Errorf("the before-restore backup isn't listed first: %+v", b)
	}
	if before == "" || !backupHas(t, s, before, "new1") || !backupHas(t, s, before, "note-new") {
		t.Error("no before-restore backup with the newer data")
	}
	if frames, _ := viewer.take(); !slices.ContainsFunc(frames, func(b []byte) bool { return bytes.Contains(b, []byte(`"reload":true`)) }) {
		t.Error("dashboards weren't told to reload")
	}

	// New messages go on after the restored ones, and both survive a restart.
	s.hub.publish(f, []byte(`{"n":"next"}`))
	s.closeLogDB()
	s2 := newServer(t.Context(), s.st, s.modules(), "")
	s2.openLogDB()
	defer s2.closeLogDB()
	if got, want := kept(s2, "pc/logs"), `{"n":"old1"} {"n":"old2"} {"n":"next"}`; got != want {
		t.Errorf("after restart the feed has %s, want %s", got, want)
	}
	var check string
	s2.hub.db.Load().sql.QueryRow("PRAGMA integrity_check").Scan(&check)
	if check != "ok" {
		t.Errorf("integrity check: %s", check)
	}
}

func TestRestoreSettings(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.openLogDB()
	defer s.closeLogDB()
	restarted := make(chan bool, 1)
	s.restart = func() { restarted <- true }
	dir := s.st.dir
	os.WriteFile(filepath.Join(dir, "tls.key"), []byte("old key"), 0o600)
	os.MkdirAll(filepath.Join(dir, "backgrounds"), 0o750)
	os.WriteFile(filepath.Join(dir, "backgrounds", "home"), []byte("old picture"), 0o600)
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Users["kid"] = &User{}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Old"}
		st.Logins[hashToken("kid-then")] = &Login{User: "kid"}
		st.Cluster.Key = "cluster-secret"
		return nil
	})
	old, err := s.backup("manual")
	if err != nil || !old.Settings || !s.backups()[0].Settings {
		t.Fatalf("a backup should hold settings: %+v %v", old, err)
	}
	if b, _ := os.ReadFile(filepath.Join(s.backupDir(), old.Name, "settings", "state.json")); strings.Contains(string(b), "cluster-secret") {
		t.Error("a backup holds the cluster key") // security review, cluster info 12
	}

	// Later: kid's session ends, a new user and sessions appear, the key and picture change.
	os.WriteFile(filepath.Join(dir, "tls.key"), []byte("new key"), 0o600)
	os.WriteFile(filepath.Join(dir, "backgrounds", "home"), []byte("new picture"), 0o600)
	s.st.update(func(st *State) error {
		delete(st.Logins, hashToken("kid-then"))
		st.Users["guest"] = &User{}
		st.Dashboards["home"].Name = "New"
		st.Logins[hashToken("admin-now")] = &Login{User: "admin"}
		st.Logins[hashToken("guest-now")] = &Login{User: "guest"}
		st.OrgSeq = 7 // organization 7 was made and deleted since
		return nil
	})

	restore := func(body string) (int, string) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/backups/x/restore", strings.NewReader(body))
		r.SetPathValue("name", old.Name)
		s.restoreBackup(w, r)
		return w.Code, w.Header().Get("Content-Type") + " " + w.Body.String()
	}
	if code, _ := restore(`{"settings":false}`); code != http.StatusNoContent {
		t.Fatalf("data-only restore: %d", code)
	}
	s.st.view(func(st *State) {
		if st.Dashboards["home"].Name != "New" || st.Users["guest"] == nil {
			t.Error("a data-only restore must leave the settings alone")
		}
	})

	code, body := restore(`{"settings":true}`)
	if code != http.StatusAccepted || !strings.HasPrefix(body, "application/json ") || !strings.Contains(body, `"restart":true`) {
		t.Fatalf("settings restore: %d %s", code, body)
	}
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the server should restart after restoring settings")
	}
	s.st.view(func(st *State) {
		_, adminNow := st.Logins[hashToken("admin-now")]
		_, guestNow := st.Logins[hashToken("guest-now")]
		_, kidThen := st.Logins[hashToken("kid-then")]
		if st.Dashboards["home"].Name != "Old" || st.Users["guest"] != nil || !adminNow || guestNow || kidThen {
			t.Errorf("want old settings with today's sessions of users that existed then: %+v %v %v %v", st.Dashboards["home"], adminNow, guestNow, kidThen)
		}
		if st.OrgSeq != 7 || st.Cluster.Key != "cluster-secret" { // its leftovers mustn't go to the next organization made (cluster L8)
			t.Errorf("a restore gave organization ids back or lost the cluster key: %d %q", st.OrgSeq, st.Cluster.Key)
		}
	})
	if b, _ := os.ReadFile(filepath.Join(dir, "state.json")); !strings.Contains(string(b), `"Old"`) {
		t.Error("restored settings should be saved")
	}
	for file, want := range map[string]string{"tls.key": "old key", "backgrounds/home": "old picture"} {
		if b, _ := os.ReadFile(filepath.Join(dir, file)); string(b) != want {
			t.Errorf("%s is %q, want %q", file, b, want)
		}
	}
	var before string
	for _, b := range s.backups() {
		if b.Reason == "before-restore" {
			before = b.Name
			break
		}
	}
	if b, _ := os.ReadFile(filepath.Join(s.backupDir(), before, "settings", "state.json")); !strings.Contains(string(b), `"New"`) {
		t.Error("the before-restore backup should hold the settings being replaced")
	}
}
