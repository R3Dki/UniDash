package unidash

// With -db, the state lives in PostgreSQL instead of state.json, so several instances can share it (docs/cluster.md).
//
// unidash_state has a row per entry of each map field of State (kind "users" and key the user's name, and so on)
// and one per other field (kind "settings", key its JSON name), found by reflection: a field added later needs
// nothing here. A row whose doc is null was deleted. update writes only the rows whose JSON changed, in a
// transaction under an advisory lock and with a new rev from unidash_state_rev, and notifies the other instances,
// which apply the rows newer than theirs and react to them (statechange.go). Dashboard backgrounds are rows of
// unidash_files, copied to each data folder; dashboard versions, snapshots and annotations have tables of their own.

import (
	"cmp"
	"context"
	"crypto/md5"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

const pgTables = `SELECT pg_advisory_xact_lock(1970170212); -- instances starting together don't make the tables twice
CREATE SEQUENCE IF NOT EXISTS unidash_state_rev;
CREATE TABLE IF NOT EXISTS unidash_state (org INT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL, doc JSONB,
	rev BIGINT NOT NULL, PRIMARY KEY (org, kind, key));
CREATE INDEX IF NOT EXISTS unidash_state_by_rev ON unidash_state (rev);
CREATE TABLE IF NOT EXISTS unidash_files (path TEXT PRIMARY KEY, data BYTEA, rev BIGINT NOT NULL);
CREATE INDEX IF NOT EXISTS unidash_files_by_rev ON unidash_files (rev);
`

// Advisory locks: one writer of the state, and of the files, at a time. Rows then get their revs in the order
// they're committed, so "rev > the last one applied" never skips one.
const (
	pgStateLock = 1970170212
	pgFilesLock = pgStateLock + 1
)

// dashTables hold dashboard data: in PostgreSQL with -db, else in the log database.
var dashTables = []string{"_versions", "_snapshots", "_annotations", "_incidents"} // _incidents: incidents.go

const dashSchema = versionSchema + snapshotSchema + annotationSchema + incidentSchema

type pgState struct {
	db      *sql.DB
	rev     int64                  // the newest row of unidash_state applied
	docs    map[stateChange]string // each row's JSON as last saved or applied, so update writes only what changed
	pending []stateChange          // others' changes that update applied, for the listener to pass on

	filesMu sync.Mutex // one writer of the data folder's shared files at a time; guards fileRev
	fileRev int64      // the newest row of unidash_files copied to the data folder
}

// A stateChange names a row of the shared state: kind "dashboards" and the slug as key, or kind "settings" and a
// field such as "rules".
type stateChange struct{ Kind, Key string }

type pgRow struct {
	stateChange
	doc *string // nil: deleted
	rev int64
}

// openStoreDB opens the data folder, with the state in PostgreSQL when url isn't "".
func openStoreDB(dir, url string) (*store, error) {
	st, err := openStore(dir)
	if err == nil && url != "" {
		if err = st.usePG(url); err != nil {
			st.lock.Close()
		}
	}
	return st, err
}

// usePG moves the store to the PostgreSQL database at url. The first instance to use an empty database moves its
// data folder in: state.json, the dashboard backgrounds, and the versions, snapshots and annotations.
func (st *store) usePG(url string) error {
	db, err := sql.Open("pgx", url)
	if err != nil {
		return err
	}
	if err := st.openPG(&pgState{db: db, docs: map[stateChange]string{}}); err != nil {
		db.Close()
		st.pg = nil
		return fmt.Errorf("PostgreSQL: %w", err)
	}
	return nil
}

func (st *store) openPG(p *pgState) error {
	if _, err := p.db.Exec(pgTables + pgSchema(dashSchema)); err != nil {
		return err
	}
	st.pg = p
	var empty bool
	if err := p.db.QueryRow(`SELECT NOT EXISTS (SELECT 1 FROM unidash_state)`).Scan(&empty); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(st.dir, "state.json")); err == nil && empty {
		if err := st.moveIn(); err != nil {
			return err
		}
	}
	rows, err := newerRows(context.Background(), p.db, 0)
	if err != nil {
		return err
	}
	// As one state.json, so whatever the rows lack gets its default, as parseState gives it.
	doc := map[string]any{}
	for _, r := range rows {
		p.rev = max(p.rev, r.rev)
		switch {
		case r.doc == nil:
		case r.Kind == "settings":
			doc[r.Key] = json.RawMessage(*r.doc)
		default:
			m, _ := doc[r.Kind].(map[string]json.RawMessage)
			if m == nil {
				m = map[string]json.RawMessage{}
				doc[r.Kind] = m
			}
			m[r.Key] = json.RawMessage(*r.doc)
		}
	}
	b, err := json.Marshal(doc)
	if err == nil {
		st.s, err = parseState(b)
	}
	if err == nil {
		p.docs, err = stateRows(st.s)
	}
	if err != nil {
		return err
	}
	p.filesMu.Lock()
	defer p.filesMu.Unlock()
	return p.syncFiles(context.Background(), st.dir)
}

// moveIn copies the data folder into the empty database.
func (st *store) moveIn() error {
	path := filepath.Join(st.dir, "logdb.sqlite")
	if _, err := os.Stat(path); err == nil {
		if err := copyDashData(st.pg.db, path, false); err != nil {
			return err
		}
	}
	if err := st.pushFiles("backgrounds"); err != nil {
		return err
	}
	moved := false
	err := st.update(func(*State) error {
		if st.pg.rev > 0 {
			return errUnchanged // another instance moved in meanwhile
		}
		moved = true // every row differs from none saved, so all are written
		return nil
	})
	if err == nil && moved {
		log.Printf("moved %s into PostgreSQL: state.json, dashboard backgrounds, versions, snapshots, annotations, incidents and module records", st.dir)
	}
	return err
}

// copyDashData copies the dashboard data, and modules' records, between PostgreSQL and path, an SQLite log database:
// into the file for a backup, out of it for a restore or when moving in.
func copyDashData(pg *sql.DB, path string, intoFile bool) error {
	f, err := openSQLite(path, dashSchema)
	if err != nil {
		return err
	}
	defer f.Close()
	src, dst := &sqlDB{DB: pg, pg: true}, &sqlDB{DB: f}
	if !intoFile {
		src, dst = dst, src
	}
	for _, t := range dashTables {
		if err := copyTable(src, dst, t); err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
	}
	return copyRecords(src, dst) // records.go
}

// pgUpdate is update with PostgreSQL. The advisory lock is taken before st.mu, so waiting for another instance
// doesn't hold up this one's readers.
func (st *store) pgUpdate(fn func(*State) error) error {
	p := st.pg
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, pgStateLock); err != nil {
		return err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rows, err := newerRows(ctx, tx, p.rev)
	if err != nil {
		return err
	}
	p.pending = append(p.pending, st.applyRows(rows)...)
	if err := fn(st.s); err != nil {
		if err == errUnchanged {
			return nil
		}
		return err
	}
	var kinds, keys []string
	var docs []*string
	now, err := stateRows(st.s)
	for c, doc := range now {
		if old, ok := p.docs[c]; !ok || old != doc {
			kinds, keys, docs = append(kinds, c.Kind), append(keys, c.Key), append(docs, &doc)
		}
	}
	for c := range p.docs {
		if _, ok := now[c]; !ok {
			kinds, keys, docs = append(kinds, c.Kind), append(keys, c.Key), append(docs, nil)
		}
	}
	var rev int64
	if err == nil && len(kinds) == 0 {
		return nil
	}
	if err == nil {
		err = tx.QueryRowContext(ctx, `SELECT nextval('unidash_state_rev')`).Scan(&rev)
	}
	if err == nil {
		// shortcut: jsonb refuses \u0000 in a string, so a setting holding one fails to save; make doc json if that matters.
		_, err = tx.ExecContext(ctx, `INSERT INTO unidash_state (org, kind, key, doc, rev)
			SELECT 1, k, key, d::jsonb, $4::bigint FROM unnest($1::text[], $2::text[], $3::text[]) AS u(k, key, d)
			ON CONFLICT (org, kind, key) DO UPDATE SET doc = excluded.doc, rev = excluded.rev`, kinds, keys, docs, rev)
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, `SELECT pg_notify('unidash_state', '')`)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		// Back to the state as last saved. If the commit happened after all, catching up brings it back.
		for i := range kinds {
			c := stateChange{kinds[i], keys[i]}
			var old *string
			if doc, ok := p.docs[c]; ok {
				old = &doc
			}
			applyRow(st.s, c, old)
		}
		return err
	}
	for i, doc := range docs {
		if c := (stateChange{kinds[i], keys[i]}); doc == nil {
			delete(p.docs, c)
		} else {
			p.docs[c] = *doc
		}
	}
	p.rev = rev
	return nil
}

// newerRows reads the rows saved after rev, oldest first.
func newerRows(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, rev int64) ([]pgRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT kind, key, doc, rev FROM unidash_state WHERE org = 1 AND rev > $1 ORDER BY rev`, rev)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pgRow
	for rows.Next() {
		var r pgRow
		if err := rows.Scan(&r.Kind, &r.Key, &r.doc, &r.rev); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// applyRows puts the rows newer than those applied into the state and says what changed. The caller holds st.mu.
func (st *store) applyRows(rows []pgRow) []stateChange {
	p := st.pg
	from := p.rev // one transaction's rows share a rev
	var changed []stateChange
	for _, r := range rows {
		if r.rev <= from {
			continue
		}
		p.rev = max(p.rev, r.rev)
		saved, ok, err := applyRow(st.s, r.stateChange, r.doc)
		if err != nil {
			log.Printf("PostgreSQL: %s %s: %v", r.Kind, r.Key, err)
		}
		if !ok || err != nil {
			continue
		}
		if r.doc == nil {
			delete(p.docs, r.stateChange)
		} else {
			p.docs[r.stateChange] = saved
		}
		changed = append(changed, r.stateChange)
	}
	return changed
}

// stateFields are the JSON names of State's fields, "" for one that isn't saved.
var stateFields = sync.OnceValue(func() []string {
	t := reflect.TypeFor[State]()
	names := make([]string, t.NumField())
	for i := range names {
		f := t.Field(i)
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); f.IsExported() && name != "-" {
			names[i] = cmp.Or(name, f.Name)
		}
	}
	return names
})

// stateRows is s as rows: their JSON by kind and key.
func stateRows(s *State) (map[stateChange]string, error) {
	rows := map[stateChange]string{}
	v := reflect.ValueOf(s).Elem()
	for i, name := range stateFields() {
		f := v.Field(i)
		switch {
		case name == "":
		case f.Kind() != reflect.Map:
			b, err := json.Marshal(f.Interface())
			if err != nil {
				return nil, err
			}
			rows[stateChange{"settings", name}] = string(b)
		default:
			for it := f.MapRange(); it.Next(); {
				b, err := json.Marshal(it.Value().Interface())
				if err != nil {
					return nil, err
				}
				rows[stateChange{name, it.Key().String()}] = string(b)
			}
		}
	}
	return rows, nil
}

// applyRow puts a row into s as a new value, never editing one in place, and returns its JSON as this instance
// saves it ("" when deleted). ok is false for a row this version of UniDash doesn't know.
func applyRow(s *State, c stateChange, doc *string) (saved string, ok bool, err error) {
	v := reflect.ValueOf(s).Elem()
	for i, name := range stateFields() {
		f := v.Field(i)
		switch {
		case name == "":
		case c.Kind == "settings" && c.Key == name && f.Kind() != reflect.Map:
			def, _ := parseState(nil) // what the row lacks keeps its default, as in state.json
			nv := reflect.New(f.Type())
			nv.Elem().Set(reflect.ValueOf(def).Elem().Field(i))
			if doc != nil {
				if err := json.Unmarshal([]byte(*doc), nv.Interface()); err != nil {
					return "", true, err
				}
			}
			f.Set(nv.Elem())
			b, err := json.Marshal(f.Interface())
			return string(b), true, err
		case c.Kind == name && f.Kind() == reflect.Map:
			key := reflect.ValueOf(c.Key).Convert(f.Type().Key())
			if doc == nil {
				f.SetMapIndex(key, reflect.Value{})
				return "", true, nil
			}
			nv := reflect.New(f.Type().Elem())
			if err := json.Unmarshal([]byte(*doc), nv.Interface()); err != nil {
				return "", true, err
			}
			if f.IsNil() {
				f.Set(reflect.MakeMap(f.Type()))
			}
			f.SetMapIndex(key, nv.Elem())
			b, err := json.Marshal(nv.Elem().Interface())
			return string(b), true, err
		}
	}
	return "", false, nil
}

// listen keeps the state up to date with other instances' changes until ctx ends: at once when notified, and
// every 10 s in case a notice was lost. changed reacts to them.
func (st *store) listen(ctx context.Context, changed func([]stateChange)) {
	for {
		err := st.listenConn(ctx, changed)
		if ctx.Err() != nil {
			return
		}
		log.Printf("PostgreSQL: %v", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (st *store) listenConn(ctx context.Context, changed func([]stateChange)) error {
	conn, err := st.pg.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	defer conn.Raw(func(any) error { return driver.ErrBadConn }) // not back to the pool still listening
	if _, err := conn.ExecContext(ctx, "LISTEN unidash_state"); err != nil {
		return err
	}
	for {
		if err := st.catchUp(ctx, changed); err != nil {
			return err
		}
		err := conn.Raw(func(c any) error {
			wait, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			return c.(*stdlib.Conn).Conn().PgConn().WaitForNotification(wait)
		})
		if err != nil && !pgconn.Timeout(err) {
			return err
		}
	}
}

// catchUp applies the rows other instances saved since the last ones applied, copies changed files and passes on
// what changed.
func (st *store) catchUp(ctx context.Context, changed func([]stateChange)) error {
	p := st.pg
	st.mu.Lock()
	from := p.rev
	st.mu.Unlock()
	rows, err := newerRows(ctx, p.db, from)
	if err != nil {
		return err
	}
	st.mu.Lock()
	ch := append(p.pending, st.applyRows(rows)...)
	p.pending = nil
	st.mu.Unlock()
	p.filesMu.Lock()
	err = p.syncFiles(ctx, st.dir)
	p.filesMu.Unlock()
	if len(ch) > 0 && changed != nil {
		changed(ch)
	}
	return err
}

// putFile saves rel, a file of the data folder that every instance shares (like "backgrounds/home"), or deletes it
// when data is nil. With -db it goes to PostgreSQL first, and the other instances copy it.
func (st *store) putFile(rel string, data []byte) error {
	if p := st.pg; p != nil {
		p.filesMu.Lock()
		defer p.filesMu.Unlock()
		if err := p.saveFile(rel, data); err != nil {
			return err
		}
	}
	path := filepath.Join(st.dir, rel)
	if data == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeAtomic(path, data)
}

// saveFile saves a shared file in PostgreSQL; nil data deletes it. The caller holds filesMu.
func (p *pgState) saveFile(rel string, data []byte) error {
	tx, err := p.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`SELECT pg_advisory_xact_lock($1)`, pgFilesLock)
	if err == nil {
		_, err = tx.Exec(`INSERT INTO unidash_files (path, data, rev) VALUES ($1, $2, nextval('unidash_state_rev'))
			ON CONFLICT (path) DO UPDATE SET data = excluded.data, rev = excluded.rev`, rel, data)
	}
	if err == nil {
		_, err = tx.Exec(`SELECT pg_notify('unidash_state', '')`)
	}
	if err == nil {
		err = tx.Commit()
	}
	return err
}

// pushFiles makes the files in PostgreSQL under dir (like "backgrounds") those of the data folder: when moving in,
// and after restoring a backup.
func (st *store) pushFiles(dir string) error {
	p := st.pg
	p.filesMu.Lock()
	defer p.filesMu.Unlock()
	ents, err := os.ReadDir(filepath.Join(st.dir, dir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	have := map[string]bool{}
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		rel := dir + "/" + e.Name()
		b, err := os.ReadFile(filepath.Join(st.dir, rel))
		if err == nil {
			err = p.saveFile(rel, b)
		}
		if err != nil {
			return err
		}
		have[rel] = true
	}
	rows, err := p.db.Query(`SELECT path FROM unidash_files WHERE path LIKE $1 AND data IS NOT NULL`, dir+"/%")
	if err != nil {
		return err
	}
	var gone []string
	for rows.Next() {
		var rel string
		if err := rows.Scan(&rel); err != nil {
			rows.Close()
			return err
		}
		if !have[rel] {
			gone = append(gone, rel)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, rel := range gone {
		if err := p.saveFile(rel, nil); err != nil {
			return err
		}
	}
	return nil
}

// syncFiles copies the files saved since the last ones copied into the data folder dir. The caller holds filesMu.
func (p *pgState) syncFiles(ctx context.Context, dir string) error {
	rows, err := p.db.QueryContext(ctx, `SELECT path, md5(data), rev FROM unidash_files WHERE rev > $1 ORDER BY rev`, p.fileRev)
	if err != nil {
		return err
	}
	type file struct {
		path string
		sum  *string // nil: deleted
		rev  int64
	}
	var files []file
	for rows.Next() {
		var f file
		if err := rows.Scan(&f.path, &f.sum, &f.rev); err != nil {
			rows.Close()
			return err
		}
		files = append(files, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, f := range files {
		local := filepath.Join(dir, f.path)
		switch {
		case !filepath.IsLocal(f.path):
		case f.sum == nil:
			if err := os.Remove(local); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		case fileMD5(local) != *f.sum: // md5 only spots a changed file; PostgreSQL has it built in
			var data []byte
			if err := p.db.QueryRowContext(ctx, `SELECT data FROM unidash_files WHERE path = $1`, f.path).Scan(&data); err != nil {
				return err
			}
			if data != nil {
				if err := writeAtomic(local, data); err != nil {
					return err
				}
			}
		}
		p.fileRev = f.rev
	}
	return nil
}

func fileMD5(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := md5.Sum(b)
	return hex.EncodeToString(sum[:])
}
