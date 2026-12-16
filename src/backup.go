package unidash

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"
)

// Backups are folders in data/backups named "<local time>-<reason>": logdb.sqlite, a copy of the
// log database, logs.sqlite, a copy of the log store, and in settings/ the server's state.json, its TLS key and certificate, the
// dashboard backgrounds, and a copy of the audit log for safekeeping. With -db, the state, backgrounds, versions,
// snapshots and annotations come from PostgreSQL into the same files, and a restore writes them back there.
var (
	backupRe = regexp.MustCompile(`^\d{8}-\d{6}-(auto|manual|before-restore|uploaded|offsite)(-\d+)?$`)
	backupMu sync.Mutex // one backup or restore at a time
)

const backupTime = "20060102-150405"

type backupInfo struct {
	Name     string    `json:"name"`
	Time     int64     `json:"time"`
	Size     int64     `json:"size"`
	Reason   string    `json:"reason"`
	Settings bool      `json:"settings"` // has settings; older backups only have the log data
	made     time.Time // when the folder last changed, to order backups made in the same second
}

func (s *Server) backupDir() string { return filepath.Join(s.st.dir, "backups") }

func (s *Server) backupSettings() (b BackupSettings) {
	s.st.view(func(st *State) { b = st.Backup })
	return b
}

// backupLoop makes the scheduled backups.
func (s *Server) backupLoop() {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.offsiteLoop() // backup_offsite.go
	}()
	for {
		wait := time.Minute // also how soon changed settings take effect
		if next := s.nextBackup(); !next.IsZero() {
			if d := time.Until(next); d > 0 {
				wait = min(wait, d)
			} else {
				backupMu.Lock()
				_, err := s.backup("auto")
				backupMu.Unlock()
				if err == nil {
					s.offsite.poke()
					continue
				}
				log.Printf("backup: %v", err)
			}
		}
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// nextBackup returns when the next scheduled backup is due, or the zero time when they're off.
func (s *Server) nextBackup() time.Time {
	set := s.backupSettings()
	if !set.Enabled {
		return time.Time{}
	}
	list := s.backups()
	if len(list) == 0 {
		return time.Now()
	}
	return nextDue(set, time.Unix(list[0].Time, 0))
}

func nextDue(set BackupSettings, last time.Time) time.Time {
	switch set.Every {
	case "daily":
		return last.Add(24 * time.Hour)
	case "weekly":
		return last.Add(7 * 24 * time.Hour)
	case "monthly":
		return last.AddDate(0, 1, 0)
	}
	return last.Add(time.Duration(max(set.Interval, 60)) * time.Second)
}

// backups lists the backups, newest first.
func (s *Server) backups() []backupInfo {
	ents, _ := os.ReadDir(s.backupDir())
	out := []backupInfo{}
	for _, e := range ents {
		m := backupRe.FindStringSubmatch(e.Name())
		fi, err := e.Info()
		if m == nil || err != nil || !fi.IsDir() {
			continue
		}
		t, _ := time.ParseInLocation(backupTime, e.Name()[:len(backupTime)], time.Local)
		dir := filepath.Join(s.backupDir(), e.Name())
		_, err = os.Stat(filepath.Join(dir, "settings", "state.json"))
		out = append(out, backupInfo{e.Name(), t.Unix(), dirSize(dir), m[1], err == nil, fi.ModTime()})
	}
	slices.SortFunc(out, func(a, b backupInfo) int { return cmp.Or(cmp.Compare(b.Time, a.Time), b.made.Compare(a.made)) })
	return out
}

func dirSize(dir string) int64 {
	var total int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total
}

// backup copies the log database into a new backup, then deletes old backups as the settings
// say. The caller holds backupMu.
func (s *Server) backup(reason string) (backupInfo, error) {
	db := s.hub.db.Load()
	if db == nil {
		return backupInfo{}, errors.New("the log database isn't open")
	}
	if err := os.MkdirAll(s.backupDir(), 0o750); err != nil {
		return backupInfo{}, err
	}
	now := time.Now()
	name, err := s.freeBackupName(now.Format(backupTime)+"-"+reason, true)
	if err != nil {
		return backupInfo{}, err
	}
	dir := filepath.Join(s.backupDir(), name)
	err = db.snapshot(filepath.Join(dir, "logdb.sqlite"))
	if err == nil && s.pg != nil { // dashboard data from PostgreSQL goes where it would be without it
		err = copyDashData(s.pg, filepath.Join(dir, "logdb.sqlite"), true)
	}
	if ls := s.hub.logs.Load(); err == nil && ls != nil {
		err = ls.snapshot(filepath.Join(dir, "logs.sqlite"))
	}
	if err == nil {
		err = s.saveSettings(filepath.Join(dir, "settings"))
	}
	if err != nil {
		os.RemoveAll(dir)
		return backupInfo{}, err
	}
	s.pruneBackups()
	return backupInfo{Name: name, Time: now.Unix(), Size: dirSize(dir), Reason: reason, Settings: true}, nil
}

// freeBackupName returns base, or base-2, base-3… if that's taken; with mkdir, it makes the folder too. The caller
// holds backupMu.
func (s *Server) freeBackupName(base string, mkdir bool) (string, error) {
	name := base
	for i := 2; ; i++ {
		var err error
		if p := filepath.Join(s.backupDir(), name); mkdir {
			err = os.Mkdir(p, 0o750)
		} else if _, err = os.Lstat(p); err == nil {
			err = fs.ErrExist
		} else if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		if err == nil {
			return name, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
}

// settingsFiles are the files of the data folder that belong with the settings.
var settingsFiles = []string{"tls.key", "tls.crt"}

// saveSettings copies the settings into dst: state.json as it is in memory, the TLS key and
// certificate (so agents' pins keep working after restoring on a new machine) and the backgrounds.
func (s *Server) saveSettings(dst string) error {
	var b []byte
	s.st.view(func(st *State) {
		c := *st
		c.Cluster.Key = "" // a restore keeps the running one; a copy of a backup mustn't sign as the cluster
		b, _ = json.MarshalIndent(&c, "", "  ")
	})
	if err := writeAtomic(filepath.Join(dst, "state.json"), b); err != nil {
		return err
	}
	for _, name := range settingsFiles {
		if err := copyFile(filepath.Join(s.st.dir, name), filepath.Join(dst, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if s.auditSQL != nil { // for safekeeping only: a restore never rolls the audit log back
		copy := filepath.Join(dst, "audit.sqlite")
		if err := private(copy); err != nil {
			return err
		}
		if _, err := s.auditSQL.Exec("VACUUM INTO ?", copy); err != nil {
			return fmt.Errorf("audit log: %w", err)
		}
	}
	return copyTree(filepath.Join(s.st.dir, "backgrounds"), filepath.Join(dst, "backgrounds"))
}

// copyTree copies the regular files of src, if it exists, into dst.
func copyTree(src, dst string) error {
	if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := os.MkdirAll(dst, 0o750); err != nil {
		return err
	}
	return copyDir(src, dst)
}

// pruneBackups deletes the backups older than MaxAge, then all but the newest Limit.
func (s *Server) pruneBackups() {
	set := s.backupSettings()
	now := time.Now().Unix()
	for i, b := range s.backups() {
		if set.MaxAge > 0 && now-b.Time > set.MaxAge || set.Limit > 0 && i >= set.Limit {
			if err := os.RemoveAll(filepath.Join(s.backupDir(), b.Name)); err != nil {
				log.Printf("backup: %v", err)
			}
		}
	}
	if ls := s.hub.logs.Load(); ls != nil { // objects only pruned backups had, since a restore (objstore.go)
		if err := ls.releaseOrphans(s.backupDir()); err != nil {
			log.Printf("backup: %v", err)
		}
	}
}

// copyDir copies the regular files of src into dst.
func copyDir(src, dst string) error {
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.Type().IsRegular() {
			if err := copyFile(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

func (s *Server) listBackups(w http.ResponseWriter, r *http.Request) {
	var next int64
	if t := s.nextBackup(); !t.IsZero() {
		next = t.Unix()
	}
	set := s.backupSettings()
	var shown struct { // the keys and the passphrase never leave the server
		BackupSettings
		Offsite struct {
			OffsiteSettings
			HasKeys bool `json:"hasKeys"`
		} `json:"offsite"`
		Encryption struct {
			Enabled       bool   `json:"enabled"`
			HasPassphrase bool   `json:"hasPassphrase"`
			KDF           string `json:"kdf"`
			Cipher        string `json:"cipher"`
		} `json:"encryption"`
	}
	shown.BackupSettings, shown.Offsite.OffsiteSettings = set, set.Offsite
	shown.Offsite.HasKeys = set.Offsite.AccessKey != "" && set.Offsite.SecretKey != ""
	shown.Offsite.AccessKey, shown.Offsite.SecretKey = "", ""
	shown.Encryption.Enabled, shown.Encryption.HasPassphrase = set.Encryption.Enabled, set.Encryption.Passphrase != ""
	shown.Encryption.KDF, shown.Encryption.Cipher = cmp.Or(set.Encryption.KDF, "argon2id"), cmp.Or(set.Encryption.Cipher, "aes-256-gcm")
	writeJSON(w, map[string]any{"settings": shown, "backups": s.backups(), "next": next})
}

// check says what's wrong with the backup settings, if anything.
func (b *BackupSettings) check() error {
	switch {
	case !slices.Contains([]string{"daily", "weekly", "monthly", "custom"}, b.Every):
		return errors.New("how often must be daily, weekly, monthly or custom")
	case b.Every == "custom" && (b.Interval < 60 || b.Interval > 10*365*24*3600):
		return errors.New("a custom interval must be between 60 seconds and 10 years")
	case b.MaxAge < 0 || b.Limit < 0:
		return errors.New("how long backups are kept and how many can't be negative")
	}
	if err := b.Offsite.check(); err != nil {
		return fmt.Errorf("off-site copies: %w", err)
	}
	return b.Encryption.check()
}

func (s *Server) putBackupSettings(w http.ResponseWriter, r *http.Request) {
	var in BackupSettings
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err := s.st.update(func(st *State) error {
		in.Offsite, in.Encryption = st.Backup.Offsite, st.Backup.Encryption // their own endpoints change them
		st.Backup = in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.pruneBackups()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) createBackup(w http.ResponseWriter, r *http.Request) {
	backupMu.Lock()
	b, err := s.backup("manual")
	backupMu.Unlock()
	if err != nil {
		http.Error(w, "backup failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.offsite.poke()
	writeJSON(w, b)
}

func (s *Server) restoreBackup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Settings bool `json:"settings"` // also restore the settings, which restarts the server
	}
	if r.ContentLength != 0 && !readJSON(w, r, &in) {
		return
	}
	backupMu.Lock()
	defer backupMu.Unlock()
	name := r.PathValue("name")
	src := filepath.Join(s.backupDir(), name)
	if fi, err := os.Lstat(src); !backupRe.MatchString(name) || err != nil || !fi.IsDir() {
		http.Error(w, "no such backup", http.StatusNotFound)
		return
	}
	if _, err := os.Stat(filepath.Join(src, "settings", "state.json")); in.Settings && err != nil {
		http.Error(w, "this backup has no settings, only log data", http.StatusBadRequest)
		return
	}
	if err := s.restore(src, in.Settings); err != nil {
		http.Error(w, "restore failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if !in.Settings {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json") // before WriteHeader, which sends the headers
	w.WriteHeader(http.StatusAccepted)
	w.Write([]byte(`{"restart":true}`))
	go func() {
		time.Sleep(300 * time.Millisecond) // lets the response go out first
		if s.restart != nil {
			s.restart()
		}
	}()
}

// deleteBackup removes one backup, as pruning would; its log objects go when nothing else holds them.
func (s *Server) deleteBackup(w http.ResponseWriter, r *http.Request) {
	backupMu.Lock()
	defer backupMu.Unlock()
	name := r.PathValue("name")
	dir := filepath.Join(s.backupDir(), name)
	if fi, err := os.Lstat(dir); !backupRe.MatchString(name) || err != nil || !fi.IsDir() {
		http.Error(w, "no such backup", http.StatusNotFound)
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if ls := s.hub.logs.Load(); ls != nil {
		if err := ls.releaseOrphans(s.backupDir()); err != nil {
			log.Printf("backup: %v", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// restore replaces the log database with the backup in src, after backing up the current data
// and settings, and reloads every dashboard. With settings, it also puts back the backup's
// settings, except signed-in devices: the current ones stay, minus those of users the backup
// doesn't have. The server must then restart to apply them. The caller holds backupMu.
func (s *Server) restore(src string, settings bool) error {
	if s.hub.db.Load() == nil {
		return errors.New("the log database isn't open")
	}
	if _, err := os.Stat(filepath.Join(src, "logdb.sqlite")); err != nil {
		return errors.New("this backup is from an older version of UniDash and can't be restored")
	}
	// Copied before the before-restore backup, whose pruning may delete src.
	tmp, err := os.MkdirTemp(s.st.dir, "restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	tmpDB := filepath.Join(tmp, "logdb.sqlite")
	tmpLogs := filepath.Join(tmp, "logs.sqlite")
	tmpSettings := filepath.Join(tmp, "settings")
	if err := copyFile(filepath.Join(src, "logdb.sqlite"), tmpDB); err != nil {
		return err
	}
	hasLogs := true // backups from before the log store keep today's log lines
	if err := copyFile(filepath.Join(src, "logs.sqlite"), tmpLogs); errors.Is(err, fs.ErrNotExist) {
		hasLogs = false
	} else if err != nil {
		return err
	}
	if sdb, err := sql.Open("sqlite", "file:"+tmpDB+"?mode=ro"); err == nil {
		err = oldFormat(sdb)
		sdb.Close()
		if err != nil {
			return errors.New("this backup is from an older version of UniDash and can't be restored")
		}
	}
	if settings {
		err = copyTree(filepath.Join(src, "settings"), tmpSettings)
		if err == nil {
			err = copyTree(filepath.Join(src, "settings", "backgrounds"), filepath.Join(tmpSettings, "backgrounds"))
		}
		if err != nil {
			return err
		}
	}
	before, err := s.backup("before-restore")
	if err != nil {
		return err
	}
	if ls := s.hub.logs.Load(); hasLogs && ls != nil { // before anything changes, so a failure leaves all as it was
		if err := ls.orphansInto(tmpLogs, before.Name); err != nil {
			return err
		}
	}
	if settings {
		if err := s.restoreSettings(tmpSettings); err != nil {
			return err
		}
	}
	if s.pg != nil {
		if err := copyDashData(s.pg, tmpDB, false); err != nil {
			return err
		}
	}
	if err := s.replaceLogDB(tmpDB); err != nil {
		return err
	}
	if hasLogs && s.hub.logs.Load() != nil {
		if err := s.replaceLogStore(tmpLogs); err != nil {
			return err
		}
	}
	s.hub.forgetHistory()
	s.replay()
	if ls := s.hub.logs.Load(); ls != nil {
		s.replayLogs(ls)
	}
	if settings && s.reprovision != nil {
		s.reprovision() // the backup's provisioned items become as the files say now (provision.go)
	}
	s.hub.reloadAll()
	return nil
}

func (s *Server) restoreSettings(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return err
	}
	saved, err := parseState(b)
	if err != nil {
		return fmt.Errorf("the backup's settings: %w", err)
	}
	err = s.st.update(func(st *State) error {
		logins := map[string]*Login{}
		for k, l := range st.Logins {
			if saved.Users[l.User] != nil {
				logins[k] = l
			}
		}
		key := st.Cluster.Key // the other instances still sign with it
		// A deleted organization's id is never given again, also after a restore: its leftovers would be the new one's.
		seq := max(st.OrgSeq, slices.Max(orgIDs(st)))
		*st = *saved
		st.Logins, st.Cluster.Key, st.OrgSeq = logins, key, max(st.OrgSeq, seq)
		return nil
	})
	if err != nil {
		return err
	}
	for _, name := range settingsFiles {
		if err := copyFile(filepath.Join(dir, name), filepath.Join(s.st.dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	bg := filepath.Join(s.st.dir, "backgrounds")
	if err := os.RemoveAll(bg); err != nil {
		return err
	}
	if err := copyTree(filepath.Join(dir, "backgrounds"), bg); err != nil || s.st.pg == nil {
		return err
	}
	return s.st.pushFiles("backgrounds")
}

// forgetHistory drops the kept messages of every feed that keeps history.
func (h *hub) forgetHistory() {
	h.mu.RLock()
	feeds := slices.Collect(maps.Values(h.feeds))
	h.mu.RUnlock()
	for _, f := range feeds {
		f.mu.Lock()
		if f.keep > 1 {
			f.msgs, f.bytes = nil, 0
		}
		f.mu.Unlock()
	}
}

// reloadAll tells everyone viewing any dashboard to load it again.
func (h *hub) reloadAll() {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, clients := range h.boards {
		for c := range clients {
			c.push([]byte("data: {\"reload\":true}\n\n"))
		}
	}
}
