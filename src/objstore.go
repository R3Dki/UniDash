package unidash

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Object storage: once a chunk is older than a setting, it moves to an S3-compatible bucket (AWS,
// MinIO, Ceph, R2, B2, and GCS or Azure through their S3 APIs). Its row keeps the stream, times,
// line count and size, and gets the object's key instead of the data; the index (streams and
// labels) stays in logs.sqlite. Reads go through a cache folder on local disk. It's off by
// default, and then nothing here runs: every chunk stays in logs.sqlite.
//
// Whatever removes a row with a key (retention, a delete, a rewrite) leaves the key in chunk_gone,
// by the triggers below, and the bucket loop deletes those objects. So a failed delete or a stop
// halfway never leaves objects behind, and every path that deletes chunks gets this for free.
// A restore lists in chunk_orphans the objects only the replaced store knew of, which go once the
// backup made before the restore is pruned (orphansInto).
const objSchema = `
CREATE TABLE IF NOT EXISTS chunk_gone (key TEXT PRIMARY KEY) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS chunk_orphans (key TEXT PRIMARY KEY, backup TEXT NOT NULL) WITHOUT ROWID;
CREATE TRIGGER IF NOT EXISTS chunk_deleted AFTER DELETE ON chunks WHEN old.key IS NOT NULL
	BEGIN INSERT OR IGNORE INTO chunk_gone VALUES (old.key); END;
CREATE TRIGGER IF NOT EXISTS chunk_rekeyed AFTER UPDATE OF key ON chunks WHEN old.key IS NOT NULL AND new.key IS NOT old.key
	BEGIN INSERT OR IGNORE INTO chunk_gone VALUES (old.key); END;
`

// bucketSchema gives chunks their key column (stores from before it lack it) and adds chunk_gone.
func bucketSchema(db *sql.DB) error {
	var n int
	db.QueryRow("SELECT count(*) FROM pragma_table_info('chunks') WHERE name = 'key'").Scan(&n)
	if n == 0 {
		if _, err := db.Exec("ALTER TABLE chunks ADD COLUMN key TEXT"); err != nil {
			return err
		}
	}
	_, err := db.Exec(objSchema)
	return err
}

// ---- settings

// ObjectStoreSettings move older log chunks to a bucket. The keys never go to browsers.
type ObjectStoreSettings struct {
	Enabled    bool   `json:"enabled"`  // moves chunks; when off, chunks already moved are still read and deleted
	Endpoint   string `json:"endpoint"` // like https://s3.eu-west-1.amazonaws.com or http://nas:9000
	Region     string `json:"region"`   // "" = us-east-1; R2 uses auto
	Bucket     string `json:"bucket"`
	Prefix     string `json:"prefix"`              // keys start with it: "" or folders, like unidash/
	PathStyle  bool   `json:"pathStyle"`           // endpoint/bucket/key instead of bucket.endpoint/key; MinIO, Ceph and Garage want it, IP addresses always get it
	AccessKey  string `json:"accessKey,omitempty"` // never sent to browsers
	SecretKey  string `json:"secretKey,omitempty"` // never sent to browsers
	Encryption string `json:"encryption"`          // server-side encryption: "", "AES256" or "aws:kms"
	After      int64  `json:"after"`               // seconds: chunks whose newest line is older than this move
	Cache      int64  `json:"cache"`               // bytes of chunks read from the bucket kept on local disk
}

var defaultObjectStore = ObjectStoreSettings{After: 86400, Cache: 1 << 30}

var (
	bucketNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)
	regionRe     = regexp.MustCompile(`^[a-z0-9-]{0,40}$`)
	prefixRe     = regexp.MustCompile(`^([A-Za-z0-9._-]+/)*$`)
)

func (o *ObjectStoreSettings) check() error {
	switch {
	case o.Endpoint != "" && !webURL(o.Endpoint):
		return errors.New("the endpoint must look like https://s3.eu-west-1.amazonaws.com")
	case o.Bucket != "" && !bucketNameRe.MatchString(o.Bucket):
		return errors.New("a bucket name is letters, digits, dots, dashes and underscores")
	case !regionRe.MatchString(o.Region):
		return errors.New("a region is lowercase letters, digits and dashes, like eu-west-1")
	case len(o.Prefix) > 200 || !prefixRe.MatchString(o.Prefix):
		return errors.New("the prefix is empty or folders ending in /, like unidash/")
	case !slices.Contains([]string{"", "AES256", "aws:kms"}, o.Encryption):
		return errors.New(`encryption is "", "AES256" or "aws:kms"`)
	case o.After < 3600 || o.After > 10*365*86400:
		return errors.New("chunks move after an hour at the earliest, and 10 years at the latest")
	case o.Cache < 0:
		return errors.New("the cache can't be negative")
	case len(o.AccessKey) > 256 || len(o.SecretKey) > 256:
		return errors.New("a key is too long")
	case o.Enabled && (o.Endpoint == "" || o.Bucket == "" || o.AccessKey == "" || o.SecretKey == ""):
		return errors.New("object storage needs an endpoint, a bucket and both keys")
	}
	return nil
}

// keepKeys fills in keys left empty from old, the saved settings, unless the endpoint changed:
// keys are never sent to another server without being typed in again.
func (o *ObjectStoreSettings) keepKeys(old ObjectStoreSettings) {
	if o.Endpoint == old.Endpoint {
		o.AccessKey = cmp.Or(o.AccessKey, old.AccessKey)
		o.SecretKey = cmp.Or(o.SecretKey, old.SecretKey)
	}
}

func (s *Server) objectStoreSettings() (o ObjectStoreSettings) {
	s.st.view(func(st *State) { o = st.ObjStore })
	return o
}

// applyObjectStore gives the log store its bucket as the settings say.
func (s *Server) applyObjectStore(ls *logStore) {
	set := s.objectStoreSettings()
	set.Prefix += s.memberPrefix() // cluster_logs.go; chunks already moved keep the key in their row
	ls.setBucket(newBucket(set, filepath.Join(s.st.dir, "logs-cache")))
}

func (s *Server) getObjectStore(w http.ResponseWriter, r *http.Request) {
	var v struct {
		ObjectStoreSettings
		HasKeys bool           `json:"hasKeys"` // the keys themselves never leave the server
		Status  map[string]any `json:"status,omitempty"`
	}
	v.ObjectStoreSettings = s.objectStoreSettings()
	v.HasKeys = v.AccessKey != "" && v.SecretKey != ""
	v.AccessKey, v.SecretKey = "", ""
	if ls := s.hub.logs.Load(); ls != nil {
		v.Status = ls.bucketStatus()
	}
	writeJSON(w, v)
}

func (s *Server) putObjectStore(w http.ResponseWriter, r *http.Request) {
	var in ObjectStoreSettings
	if !readJSON(w, r, &in) {
		return
	}
	ls := s.hub.logs.Load()
	if ls != nil && (in.Endpoint == "" || in.Bucket == "") {
		var n int64
		ls.sql.QueryRow("SELECT count(*) FROM chunks WHERE key IS NOT NULL").Scan(&n)
		if n > 0 {
			http.Error(w, fmt.Sprintf("%d chunks are in the bucket: without its endpoint and name they couldn't be read", n), http.StatusBadRequest)
			return
		}
	}
	err := s.st.update(func(st *State) error {
		if s.cluster != nil && st.Cluster.Storage == "shared" && (in.Endpoint == "" || in.Bucket == "") {
			return errors.New("the cluster's shared storage keeps its log chunks in the bucket: without its endpoint and name they couldn't be read")
		}
		in.keepKeys(st.ObjStore)
		if err := in.check(); err != nil {
			return err
		}
		st.ObjStore = in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	if ls != nil {
		s.applyObjectStore(ls)
	}
	w.WriteHeader(http.StatusNoContent)
}

// testObjectStore tries the settings sent, saved or not: it writes, reads, lists and deletes a
// small object.
func (s *Server) testObjectStore(w http.ResponseWriter, r *http.Request) {
	var in ObjectStoreSettings
	if !readJSON(w, r, &in) {
		return
	}
	in.keepKeys(s.objectStoreSettings())
	in.Enabled = true // so check asks for everything a connection needs
	if err := in.check(); err != nil {
		httpError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := newS3Client(in).test(ctx, in.Prefix); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- the store's side

// An objectStore keeps chunks by key. The S3 client is the only one; local disk is the chunk's
// own row in logs.sqlite.
type objectStore interface {
	put(ctx context.Context, key string, data []byte) error
	get(ctx context.Context, key string) ([]byte, error) // errNoObject when it isn't there
	del(ctx context.Context, key string) error           // nil when it isn't there
	list(ctx context.Context, prefix string, max int) ([]string, error)
}

// A bucket is object storage as set up: where chunks go, and the cache they're read through.
type bucket struct {
	set   ObjectStoreSettings
	store objectStore
	cache *chunkCache
	mu    sync.Mutex
	err   string // the bucket loop's last failure; "" once it works again
}

// newBucket returns the bucket the settings describe, or nil without one.
func newBucket(set ObjectStoreSettings, cacheDir string) *bucket {
	if set.Endpoint == "" || set.Bucket == "" {
		return nil
	}
	return &bucket{set: set, store: newS3Client(set), cache: newChunkCache(cacheDir, set.Cache)}
}

// chunkKey names a chunk's object. The organization and the day of its first line come first, so
// a day's chunks (and later a per-day index file next to them) can be listed together; its row
// and a hash of its data make the name unique, so a store restored from a backup, whose rows
// reuse ids, never overwrites another's objects.
func (b *bucket) chunkKey(stream, id, t0 int64, data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%schunks/1/%s/%d/%d-%x", b.set.Prefix, time.Unix(0, t0).UTC().Format(time.DateOnly), stream, id, sum[:8])
}

func (b *bucket) setErr(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.err = ""
	if err != nil {
		b.err = err.Error()
	}
}

// bucketState is the log store's side of object storage.
type bucketState struct {
	cur    atomic.Pointer[bucket] // nil: no bucket
	wake   chan struct{}
	cancel context.CancelFunc // ends the bucket loop; nil while it doesn't run. Under the store's mu
	wg     sync.WaitGroup

	// Since self-monitoring last took them.
	uploads, uploadBytes, failures, hits, misses, fetchBytes atomic.Int64
}

// setBucket switches the store to b (nil: none), starting the bucket loop the first time.
func (ls *logStore) setBucket(b *bucket) {
	if b != nil && b.set.Enabled { // only stores that move chunks pay for this index
		if _, err := ls.sql.Exec("CREATE INDEX IF NOT EXISTS chunks_local ON chunks (t1) WHERE key IS NULL"); err != nil {
			log.Printf("log store: %v", err)
		}
	}
	ls.obj.cur.Store(b)
	if b == nil {
		return
	}
	ls.mu.Lock()
	if !ls.closed && ls.obj.cancel == nil {
		var ctx context.Context
		ctx, ls.obj.cancel = context.WithCancel(context.Background())
		ls.obj.wake = make(chan struct{}, 1)
		ls.obj.wg.Add(1)
		go ls.bucketLoop(ctx, ls.obj.wake)
	}
	wake := ls.obj.wake
	ls.mu.Unlock()
	if wake != nil {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

// stopBucket ends the bucket loop; the store is closed, so it doesn't start again.
func (ls *logStore) stopBucket() {
	ls.mu.Lock()
	cancel := ls.obj.cancel
	ls.mu.Unlock()
	if cancel != nil {
		cancel()
		ls.obj.wg.Wait()
	}
}

// bucketLoop deletes the objects of deleted chunks and moves old chunks, every minute or when
// woken. After a failure it waits longer each time, up to 15 minutes; nothing is lost meanwhile.
func (ls *logStore) bucketLoop(ctx context.Context, wake chan struct{}) {
	defer ls.obj.wg.Done()
	var backoff time.Duration
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			backoff = 0
		case <-time.After(cmp.Or(backoff, time.Minute)):
		}
		b := ls.obj.cur.Load()
		if b == nil {
			continue
		}
		err := ls.deleteGone(ctx, b)
		if err == nil && b.set.Enabled {
			err = ls.moveOld(ctx, b, time.Now())
		}
		if ctx.Err() != nil {
			return
		}
		b.setErr(err)
		if err == nil {
			backoff = 0
			continue
		}
		log.Printf("log store: object storage: %v", err)
		backoff = min(max(2*backoff, 30*time.Second), 15*time.Minute)
	}
}

// moveOld uploads the chunks older than the bucket's setting, oldest first, one at a time.
func (ls *logStore) moveOld(ctx context.Context, b *bucket, now time.Time) error {
	cutoff := now.Add(-time.Duration(b.set.After) * time.Second).UnixNano()
	type todo struct{ id, stream, t0 int64 }
	for {
		rows, err := ls.sql.QueryContext(ctx, "SELECT id, stream, t0 FROM chunks WHERE key IS NULL AND t1 < ? ORDER BY t1 LIMIT 100", cutoff)
		if err != nil {
			return err
		}
		var list []todo
		for rows.Next() {
			var c todo
			if err := rows.Scan(&c.id, &c.stream, &c.t0); err != nil {
				rows.Close()
				return err
			}
			list = append(list, c)
		}
		rows.Close()
		if len(list) == 0 {
			return rows.Err()
		}
		for _, c := range list {
			if err := ls.moveChunk(ctx, b, c.id, c.stream, c.t0); err != nil {
				return err
			}
		}
	}
}

// moveChunk uploads one chunk. Its data leaves its row only once the bucket confirmed it has it.
func (ls *logStore) moveChunk(ctx context.Context, b *bucket, id, stream, t0 int64) error {
	var data []byte
	err := ls.sql.QueryRowContext(ctx, "SELECT data FROM chunks WHERE id = ? AND key IS NULL", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // deleted meanwhile
	} else if err != nil {
		return err
	}
	up := data // the bucket keeps deflate: the recompaction job doesn't look at chunks there (chunkcodec.go)
	if d, changed, err := deflated(data); err == nil && changed {
		up = d
	}
	key := b.chunkKey(stream, id, t0, up)
	if err := b.store.put(ctx, key, up); err != nil {
		ls.obj.failures.Add(1)
		return fmt.Errorf("uploading a chunk: %w", err)
	}
	ls.obj.uploads.Add(1)
	ls.obj.uploadBytes.Add(int64(len(up)))
	// Only if the row still holds what was uploaded: a delete may have rewritten it meanwhile.
	res, err := ls.sql.ExecContext(ctx, "UPDATE chunks SET key = ?, data = x'' WHERE id = ? AND key IS NULL AND data = ?", key, id, data)
	if err != nil {
		return err // the next try uploads it under the same key
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = ls.sql.ExecContext(ctx, "INSERT OR IGNORE INTO chunk_gone (key) VALUES (?)", key)
	}
	return err
}

// deleteGone deletes the objects of chunks that are gone from the store.
func (ls *logStore) deleteGone(ctx context.Context, b *bucket) error {
	for {
		rows, err := ls.sql.QueryContext(ctx, "SELECT key FROM chunk_gone LIMIT 100")
		if err != nil {
			return err
		}
		var keys []string
		for rows.Next() {
			var k string
			rows.Scan(&k)
			keys = append(keys, k)
		}
		rows.Close()
		if len(keys) == 0 {
			return rows.Err()
		}
		for _, k := range keys {
			if err := b.store.del(ctx, k); err != nil {
				ls.obj.failures.Add(1)
				return fmt.Errorf("deleting a chunk: %w", err)
			}
			b.cache.remove(k)
			if _, err := ls.sql.ExecContext(ctx, "DELETE FROM chunk_gone WHERE key = ?", k); err != nil {
				return err
			}
		}
	}
}

// orphansInto lists in dst, a store file about to replace this one in a restore, the objects only this store knows
// of: the keys of its rows, chunk_gone and chunk_orphans that no row of dst has. No row would delete them. They stay
// while backup, this store's copy made before the restore, does, so restoring it still reads them; releaseOrphans
// hands them to the bucket loop once it's gone.
// shortcut: a chunk the bucket loop moves after this, before the store closes, isn't listed and stays in the bucket;
// stop the loop first if restores while many chunks move leave too many.
func (ls *logStore) orphansInto(dst, backup string) error {
	db, err := sql.Open("sqlite", "file:"+dst)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1) // ATTACH holds for one connection
	if err := bucketSchema(db); err != nil {
		return err
	}
	if _, err := db.Exec("ATTACH ? AS cur", ls.path); err != nil {
		return err
	}
	// REPLACE: a key dst lists already now waits for this newer backup, which has it too.
	_, err = db.Exec(`INSERT OR REPLACE INTO chunk_orphans (key, backup) SELECT key, ? FROM (SELECT key FROM cur.chunks
		WHERE key IS NOT NULL UNION SELECT key FROM cur.chunk_gone UNION SELECT key FROM cur.chunk_orphans)
		WHERE key NOT IN (SELECT key FROM main.chunks WHERE key IS NOT NULL)`, backup)
	return err
}

// releaseOrphans moves the objects orphansInto listed into chunk_gone once their backup is gone from dir, unless a
// row has their key again.
func (ls *logStore) releaseOrphans(dir string) error {
	rows, err := ls.sql.Query("SELECT DISTINCT backup FROM chunk_orphans")
	if err != nil {
		return err
	}
	var gone []string
	for rows.Next() {
		var name string
		rows.Scan(&name)
		if _, err := os.Stat(filepath.Join(dir, name)); errors.Is(err, fs.ErrNotExist) {
			gone = append(gone, name)
		}
	}
	rows.Close()
	for _, name := range gone {
		if _, err := ls.sql.Exec(`INSERT OR IGNORE INTO chunk_gone (key) SELECT key FROM chunk_orphans
			WHERE backup = ? AND key NOT IN (SELECT key FROM chunks WHERE key IS NOT NULL)`, name); err != nil {
			return err
		}
		if _, err := ls.sql.Exec("DELETE FROM chunk_orphans WHERE backup = ?", name); err != nil {
			return err
		}
	}
	return rows.Err()
}

// chunkData returns a chunk's compressed lines: from its row, or from the bucket through the
// cache. sql.ErrNoRows or errNoObject: it's gone, deleted meanwhile.
func (ls *logStore) chunkData(ctx context.Context, id int64) ([]byte, error) {
	var data []byte
	var key sql.NullString
	if err := ls.sql.QueryRowContext(ctx, "SELECT data, key FROM chunks WHERE id = ?", id).Scan(&data, &key); err != nil {
		return nil, err
	}
	if len(data) > 0 || !key.Valid {
		return data, nil
	}
	data, err := ls.objectData(ctx, key.String)
	if errors.Is(err, errNoObject) {
		log.Printf("log store: chunk %d isn't in the bucket (%s)", id, key.String)
	}
	return data, err
}

// objectData returns the object with key from the bucket, through the cache.
func (ls *logStore) objectData(ctx context.Context, key string) ([]byte, error) {
	b := ls.obj.cur.Load()
	if b == nil {
		return nil, errors.New("a chunk is in object storage, which isn't set up")
	}
	if data, ok := b.cache.get(key); ok {
		ls.obj.hits.Add(1)
		return data, nil
	}
	ls.obj.misses.Add(1)
	data, err := b.store.get(ctx, key)
	if err != nil {
		return nil, err
	}
	ls.obj.fetchBytes.Add(int64(len(data)))
	b.cache.put(key, data)
	return data, nil
}

// bucketStatus says how far moving chunks has come, for the settings; nil without a bucket.
func (ls *logStore) bucketStatus() map[string]any {
	b := ls.obj.cur.Load()
	if b == nil {
		return nil
	}
	var moved, movedBytes, waiting, deleting int64
	ls.sql.QueryRow("SELECT count(*), coalesce(sum(bytes), 0) FROM chunks WHERE key IS NOT NULL").Scan(&moved, &movedBytes)
	ls.sql.QueryRow("SELECT count(*) FROM chunks WHERE key IS NULL AND t1 < ?", time.Now().Add(-time.Duration(b.set.After)*time.Second).UnixNano()).Scan(&waiting)
	ls.sql.QueryRow("SELECT count(*) FROM chunk_gone").Scan(&deleting)
	b.mu.Lock()
	e := b.err
	b.mu.Unlock()
	return map[string]any{"moved": moved, "movedBytes": movedBytes, "waiting": waiting, "deleting": deleting, "cacheBytes": b.cache.bytes(), "error": e}
}

// bucketStats adds object storage's numbers to self-monitoring's, when there's a bucket.
func (ls *logStore) bucketStats(st map[string]any) {
	if ls.obj.cur.Load() == nil {
		return
	}
	o := &ls.obj
	st["uploads"], st["uploadBytes"], st["uploadErrors"] = o.uploads.Swap(0), o.uploadBytes.Swap(0), o.failures.Swap(0)
	st["cacheHits"], st["cacheMisses"], st["fetchBytes"] = o.hits.Swap(0), o.misses.Swap(0), o.fetchBytes.Swap(0)
}

// ---- the local cache

// A chunkCache keeps chunks read from the bucket as files in a folder, up to max bytes, dropping
// the least recently used. Files are named by a hash of their key.
type chunkCache struct {
	dir  string
	max  int64
	mu   sync.Mutex
	size int64
	used map[string]cached
}

type cached struct {
	size int64
	at   time.Time // last used
}

func newChunkCache(dir string, max int64) *chunkCache {
	c := &chunkCache{dir: dir, max: max, used: map[string]cached{}}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		log.Printf("log store: chunk cache: %v", err)
		c.max = 0
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
			c.used[e.Name()] = cached{fi.Size(), fi.ModTime()} // shortcut: the last use before a restart is when it was written
			c.size += fi.Size()
		}
	}
	c.mu.Lock()
	c.evict()
	c.mu.Unlock()
	return c
}

func cacheName(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

func (c *chunkCache) get(key string) ([]byte, bool) {
	name := cacheName(key)
	data, err := os.ReadFile(filepath.Join(c.dir, name))
	if err != nil {
		return nil, false
	}
	c.mu.Lock()
	if e, ok := c.used[name]; ok {
		e.at = time.Now()
		c.used[name] = e
	}
	c.mu.Unlock()
	return data, true
}

func (c *chunkCache) put(key string, data []byte) {
	if c.max == 0 || int64(len(data)) > c.max {
		return
	}
	name := cacheName(key)
	f, err := os.CreateTemp(c.dir, "new-")
	if err != nil {
		return
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(c.dir, name))
	}
	if err != nil {
		os.Remove(f.Name())
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.size += int64(len(data)) - c.used[name].size
	c.used[name] = cached{int64(len(data)), time.Now()}
	c.evict()
}

func (c *chunkCache) remove(key string) {
	name := cacheName(key)
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.used[name]; ok {
		os.Remove(filepath.Join(c.dir, name))
		c.size -= e.size
		delete(c.used, name)
	}
}

func (c *chunkCache) bytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.size
}

// evict drops the least recently used files while over max, down to 90 % so it doesn't run on
// every put. The caller holds mu.
func (c *chunkCache) evict() {
	if c.size <= c.max {
		return
	}
	names := slices.Collect(maps.Keys(c.used))
	slices.SortFunc(names, func(a, b string) int { return c.used[a].at.Compare(c.used[b].at) })
	for _, n := range names {
		if c.size <= c.max*9/10 {
			break
		}
		os.Remove(filepath.Join(c.dir, n))
		c.size -= c.used[n].size
		delete(c.used, n)
	}
}

// ---- a small S3 client

var errNoObject = errors.New("no such object")

type s3Client struct {
	base           *url.URL // the endpoint
	bucket, region string
	pathStyle      bool
	access, secret string
	sse            string
	http           *http.Client
}

func newS3Client(o ObjectStoreSettings) *s3Client {
	u, _ := url.Parse(strings.TrimRight(o.Endpoint, "/"))        // check made sure it parses
	pathStyle := o.PathStyle || net.ParseIP(u.Hostname()) != nil // a bucket can't be a host under an IP address
	return &s3Client{base: u, bucket: o.Bucket, region: cmp.Or(o.Region, "us-east-1"), pathStyle: pathStyle,
		access: o.AccessKey, secret: o.SecretKey, sse: o.Encryption, http: &http.Client{Timeout: 5 * time.Minute}}
}

// s3Hints say in plain words what the bucket's error codes most likely mean.
var s3Hints = map[string]string{
	"AccessDenied":                 "the keys are wrong, or may not use this bucket",
	"InvalidAccessKeyId":           "the access key is wrong",
	"SignatureDoesNotMatch":        "the secret key is wrong",
	"AuthorizationHeaderMalformed": "the region is wrong",
	"NoSuchBucket":                 "there's no bucket of that name",
	"RequestTimeTooSkewed":         "this server's clock is off",
}

// do sends a signed request about key ("" for the bucket itself) and reads the answer. A missing
// object is errNoObject; other failures carry the bucket's own error code and message.
func (c *s3Client) do(ctx context.Context, method, key string, q url.Values, body []byte) ([]byte, *http.Response, error) {
	resp, err := c.send(ctx, method, key, q, body)
	if err != nil {
		return nil, resp, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	return b, resp, err
}

// send is do that leaves a successful answer's body open for the caller to read and close, for large objects.
func (c *s3Client) send(ctx context.Context, method, key string, q url.Values, body []byte) (*http.Response, error) {
	u := *c.base
	if c.pathStyle {
		u.Path += "/" + c.bucket
	} else {
		u.Host = c.bucket + "." + u.Host
	}
	u.Path += "/" + key
	u.RawPath = uriEncode(u.Path, false) // sent exactly as signed
	u.RawQuery = canonicalQuery(q)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body) // S3 also checks the body against it
	req.Header.Set("X-Amz-Date", time.Now().UTC().Format(amzTime))
	req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(sum[:]))
	if method == "PUT" && c.sse != "" {
		req.Header.Set("X-Amz-Server-Side-Encryption", c.sse)
	}
	signV4(req, hex.EncodeToString(sum[:]), c.access, c.secret, c.region, "s3")
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.As(err, new(*tls.CertificateVerificationError)) {
			err = fmt.Errorf("its certificate isn't trusted here: add its CA to this machine's certificates, or point SSL_CERT_FILE at it (%w)", err)
		}
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var e struct{ Code, Message string }
	xml.Unmarshal(b, &e)
	if resp.StatusCode == http.StatusNotFound && (e.Code == "NoSuchKey" || method == "HEAD") { // not NoSuchBucket
		return resp, errNoObject
	}
	if hint := s3Hints[e.Code]; hint != "" {
		return resp, fmt.Errorf("%s (%s: %s)", hint, e.Code, cmp.Or(e.Message, resp.Status))
	} else if e.Code != "" {
		return resp, fmt.Errorf("%s: %s", e.Code, cmp.Or(e.Message, resp.Status))
	}
	return resp, fmt.Errorf("the bucket answered %s", resp.Status)
}

func (c *s3Client) put(ctx context.Context, key string, data []byte) error {
	_, _, err := c.do(ctx, "PUT", key, nil, data)
	return err
}

func (c *s3Client) get(ctx context.Context, key string) ([]byte, error) {
	b, _, err := c.do(ctx, "GET", key, nil, nil)
	return b, err
}

func (c *s3Client) del(ctx context.Context, key string) error {
	_, _, err := c.do(ctx, "DELETE", key, nil, nil)
	if errors.Is(err, errNoObject) {
		return nil
	}
	return err
}

func (c *s3Client) head(ctx context.Context, key string) (int64, error) {
	_, resp, err := c.do(ctx, "HEAD", key, nil, nil)
	if err != nil {
		return 0, err
	}
	return resp.ContentLength, nil
}

// list returns up to max keys that start with prefix, in order.
func (c *s3Client) list(ctx context.Context, prefix string, max int) ([]string, error) {
	objs, err := c.listObjects(ctx, prefix, max)
	keys := make([]string, len(objs))
	for i, o := range objs {
		keys[i] = o.Key
	}
	return keys, err
}

type s3Object struct {
	Key  string `xml:"Key"`
	Size int64  `xml:"Size"`
}

// listObjects is list with each object's size.
func (c *s3Client) listObjects(ctx context.Context, prefix string, max int) ([]s3Object, error) {
	q := url.Values{"list-type": {"2"}, "prefix": {prefix}, "max-keys": {fmt.Sprint(min(max, 1000))}}
	var objs []s3Object
	for {
		b, _, err := c.do(ctx, "GET", "", q, nil)
		if err != nil {
			return objs, err
		}
		var r struct {
			Objs      []s3Object `xml:"Contents"`
			Truncated bool       `xml:"IsTruncated"`
			Next      string     `xml:"NextContinuationToken"`
		}
		if err := xml.Unmarshal(b, &r); err != nil {
			return objs, err
		}
		objs = append(objs, r.Objs...)
		if !r.Truncated || r.Next == "" || len(objs) >= max {
			return objs[:min(len(objs), max)], nil
		}
		q.Set("continuation-token", r.Next)
	}
}

// test writes, checks, reads, lists and deletes a small object under prefix, saying which failed.
func (c *s3Client) test(ctx context.Context, prefix string) error {
	key := prefix + "unidash-connection-test"
	data := []byte("UniDash checks that it can use this bucket.")
	if err := c.put(ctx, key, data); err != nil {
		return fmt.Errorf("writing a test object: %w", err)
	}
	if n, err := c.head(ctx, key); err != nil || n != int64(len(data)) {
		return fmt.Errorf("checking the test object: %w", cmp.Or(err, errors.New("it has the wrong size")))
	}
	if b, err := c.get(ctx, key); err != nil || !bytes.Equal(b, data) {
		return fmt.Errorf("reading the test object: %w", cmp.Or(err, errors.New("it came back different")))
	}
	if _, err := c.list(ctx, prefix, 1); err != nil {
		return fmt.Errorf("listing: %w", err)
	}
	if err := c.del(ctx, key); err != nil {
		return fmt.Errorf("deleting the test object: %w", err)
	}
	return nil
}

// ---- AWS Signature Version 4

const amzTime = "20060102T150405Z"

// signV4 adds the Authorization header of AWS Signature Version 4 to req. It signs the host and
// every header already set, which must include X-Amz-Date; payload is the body's SHA-256 in hex.
func signV4(req *http.Request, payload, access, secret, region, service string) {
	date := req.Header.Get("X-Amz-Date")
	vals := map[string]string{"host": cmp.Or(req.Host, req.URL.Host)}
	for k, vs := range req.Header {
		var clean []string
		for _, v := range vs {
			clean = append(clean, strings.Join(strings.Fields(v), " "))
		}
		vals[strings.ToLower(k)] = strings.Join(clean, ",")
	}
	names := slices.Sorted(maps.Keys(vals))
	var headers strings.Builder
	for _, k := range names {
		headers.WriteString(k + ":" + vals[k] + "\n")
	}
	signed := strings.Join(names, ";")
	creq := strings.Join([]string{req.Method, uriEncode(cmp.Or(req.URL.Path, "/"), false), canonicalQuery(req.URL.Query()),
		headers.String(), signed, payload}, "\n")
	scope := date[:8] + "/" + region + "/" + service + "/aws4_request"
	sum := sha256.Sum256([]byte(creq))
	key := []byte("AWS4" + secret)
	for _, part := range []string{date[:8], region, service, "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	sig := hmacSHA256(key, "AWS4-HMAC-SHA256\n"+date+"\n"+scope+"\n"+hex.EncodeToString(sum[:]))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+access+"/"+scope+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(sig))
}

func hmacSHA256(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}

// canonicalQuery is a query as SigV4 signs it: encoded, sorted by name, then value.
func canonicalQuery(q url.Values) string {
	type kv struct{ k, v string }
	var all []kv
	for k, vs := range q {
		for _, v := range vs {
			all = append(all, kv{uriEncode(k, true), uriEncode(v, true)})
		}
	}
	slices.SortFunc(all, func(a, b kv) int { return cmp.Or(strings.Compare(a.k, b.k), strings.Compare(a.v, b.v)) })
	parts := make([]string, len(all))
	for i, p := range all {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
}

// uriEncode percent-encodes everything but letters, digits and -_.~, and / unless slash.
func uriEncode(s string, slash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("-_.~", c) >= 0 || c == '/' && !slash {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
