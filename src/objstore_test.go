package unidash

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func sha256hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// TestSigV4 checks the signer against AWS's published examples: the SigV4 test suite
// (aws-sig-v4-test-suite) and the S3 documentation's signature calculations.
func TestSigV4(t *testing.T) {
	const suiteSecret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
	const s3Secret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	empty := sha256hex("")
	suite := map[string]string{"X-Amz-Date": "20150830T123600Z"}
	s3 := map[string]string{"X-Amz-Date": "20130524T000000Z", "X-Amz-Content-Sha256": empty}
	put := sha256hex("Welcome to Amazon S3.")
	for _, c := range []struct {
		name, method, url string
		headers           map[string]string
		payload           string
		access, secret    string
		service, sig      string
	}{
		{"get-vanilla", "GET", "https://example.amazonaws.com/", suite, empty, "AKIDEXAMPLE", suiteSecret, "service",
			"5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"},
		{"post-vanilla", "POST", "https://example.amazonaws.com/", suite, empty, "AKIDEXAMPLE", suiteSecret, "service",
			"5da7c1a2acd57cee7505fc6676e4e544621c30862966e37dddb68e92efbe5d6b"},
		{"get-vanilla-query-order-key-case", "GET", "https://example.amazonaws.com/?Param2=value2&Param1=value1", suite, empty,
			"AKIDEXAMPLE", suiteSecret, "service", "b97d918cfa904a5beff61c982a1b6f458b799221646efd99d3219ec94cdf2500"},
		{"S3 GET Object", "GET", "https://examplebucket.s3.amazonaws.com/test.txt",
			map[string]string{"X-Amz-Date": "20130524T000000Z", "X-Amz-Content-Sha256": empty, "Range": "bytes=0-9"}, empty,
			"AKIAIOSFODNN7EXAMPLE", s3Secret, "s3", "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"},
		{"S3 PUT Object", "PUT", "https://examplebucket.s3.amazonaws.com/test$file.text",
			map[string]string{"X-Amz-Date": "20130524T000000Z", "X-Amz-Content-Sha256": put, "Date": "Fri, 24 May 2013 00:00:00 GMT",
				"X-Amz-Storage-Class": "REDUCED_REDUNDANCY"}, put,
			"AKIAIOSFODNN7EXAMPLE", s3Secret, "s3", "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd"},
		{"S3 GET Bucket Lifecycle", "GET", "https://examplebucket.s3.amazonaws.com/?lifecycle", s3, empty,
			"AKIAIOSFODNN7EXAMPLE", s3Secret, "s3", "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543"},
		{"S3 List Objects", "GET", "https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J", s3, empty,
			"AKIAIOSFODNN7EXAMPLE", s3Secret, "s3", "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"},
	} {
		req, _ := http.NewRequest(c.method, c.url, nil)
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		signV4(req, c.payload, c.access, c.secret, "us-east-1", c.service)
		if got := req.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature="+c.sig) {
			t.Errorf("%s: %s", c.name, got)
		}
	}
}

// fakeS3 is enough of S3 for the client: one bucket "b", path-style or virtual-host style. It
// checks every request's signature and body hash, and fails while fail is set.
type fakeS3 struct {
	srv     *httptest.Server
	mu      sync.Mutex
	objects map[string][]byte
	sse     string // the encryption header of the last PUT
	fail    atomic.Bool
	real    *ObjectStoreSettings // newTestS3 against a real server: requests go on to it, unchanged
	proxy   http.Handler
}

func newFakeS3(t *testing.T) *fakeS3 {
	f := &fakeS3{objects: map[string][]byte{}}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func s3Fail(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>fake</Message></Error>", code)
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.fail.Load() {
		s3Fail(w, http.StatusServiceUnavailable, "SlowDown")
		return
	}
	if f.proxy != nil {
		f.proxy.ServeHTTP(w, r)
		return
	}
	// Signed again from what arrived, so what was signed must be exactly what was sent.
	auth := r.Header.Get("Authorization")
	_, signed, _ := strings.Cut(auth, "SignedHeaders=")
	signed, _, _ = strings.Cut(signed, ",")
	check, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
	for _, h := range strings.Split(signed, ";") {
		if h != "host" {
			check.Header.Set(h, r.Header.Get(h))
		}
	}
	signV4(check, r.Header.Get("X-Amz-Content-Sha256"), "AK", "SK", "us-east-1", "s3")
	body, _ := io.ReadAll(r.Body)
	if check.Header.Get("Authorization") != auth || !strings.Contains(auth, "Credential=AK/") {
		s3Fail(w, http.StatusForbidden, "SignatureDoesNotMatch")
		return
	}
	if sha256hex(string(body)) != r.Header.Get("X-Amz-Content-Sha256") {
		s3Fail(w, http.StatusBadRequest, "XAmzContentSHA256Mismatch")
		return
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if host, _, _ := strings.Cut(r.Host, ":"); strings.HasSuffix(host, ".s3.test") {
		bucket, key = strings.TrimSuffix(host, ".s3.test"), strings.TrimPrefix(r.URL.Path, "/")
	}
	if bucket != "b" {
		s3Fail(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == "PUT":
		f.objects[key] = body
		f.sse = r.Header.Get("X-Amz-Server-Side-Encryption")
	case r.Method == "GET" && key == "":
		q := r.URL.Query()
		max, _ := strconv.Atoi(q.Get("max-keys"))
		var res struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []struct{ Key string }
			Trunc    bool   `xml:"IsTruncated"`
			Next     string `xml:"NextContinuationToken,omitempty"`
		}
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, q.Get("prefix")) && k > q.Get("continuation-token") {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		if len(keys) > max {
			keys, res.Trunc, res.Next = keys[:max], true, keys[max-1]
		}
		for _, k := range keys {
			res.Contents = append(res.Contents, struct{ Key string }{k})
		}
		xml.NewEncoder(w).Encode(res)
	case f.objects[key] == nil && r.Method != "DELETE":
		s3Fail(w, http.StatusNotFound, "NoSuchKey")
	case r.Method == "GET":
		w.Write(f.objects[key])
	case r.Method == "HEAD":
		w.Header().Set("Content-Length", fmt.Sprint(len(f.objects[key])))
	case r.Method == "DELETE":
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakeS3) keys() []string {
	if f.real != nil { // the test's own, without its prefix
		keys, err := newS3Client(*f.real).list(context.Background(), f.real.Prefix, 1<<20)
		if err != nil {
			panic(err)
		}
		for i := range keys {
			keys[i] = strings.TrimPrefix(keys[i], f.real.Prefix)
		}
		return keys
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(func(yield func(string) bool) {
		for k := range f.objects {
			if !yield(k) {
				return
			}
		}
	})
}

func (f *fakeS3) settings() ObjectStoreSettings {
	if f.real != nil {
		o := *f.real
		o.Endpoint, o.Prefix = f.srv.URL, o.Prefix+"unidash/"
		return o
	}
	o := defaultObjectStore
	o.Enabled, o.Endpoint, o.Bucket, o.PathStyle, o.AccessKey, o.SecretKey, o.Prefix = true, f.srv.URL, "b", true, "AK", "SK", "unidash/"
	return o
}

func TestS3Client(t *testing.T) {
	f := newFakeS3(t)
	ctx := t.Context()
	set := f.settings()
	set.Encryption = "AES256"
	path := newS3Client(set)
	set.PathStyle, set.Endpoint = false, "http://s3.test"
	virtual := newS3Client(set)
	virtual.http.Transport = &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, f.srv.Listener.Addr().String())
	}}
	for name, c := range map[string]*s3Client{"path-style": path, "virtual-host style": virtual} {
		if err := c.test(ctx, "unidash/"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for i := range 5 {
			if err := c.put(ctx, fmt.Sprint("p/k", i), []byte("x")); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if keys, err := c.list(ctx, "p/", 1000); err != nil || len(keys) != 5 || keys[4] != "p/k4" {
			t.Errorf("%s: listed %v, %v", name, keys, err)
		}
		if keys, err := c.list(ctx, "p/", 3); err != nil || len(keys) != 3 {
			t.Errorf("%s: listed %v, %v", name, keys, err)
		}
		if _, err := c.get(ctx, "nothing"); err != errNoObject {
			t.Errorf("%s: a missing object: %v", name, err)
		}
		if err := c.del(ctx, "nothing"); err != nil {
			t.Errorf("%s: deleting a missing object: %v", name, err)
		}
		for i := range 5 {
			c.del(ctx, fmt.Sprint("p/k", i))
		}
	}
	if f.sse != "AES256" || len(f.keys()) != 0 {
		t.Errorf("encryption %q, left %v", f.sse, f.keys())
	}
	wrong := f.settings()
	wrong.SecretKey = "nope"
	if err := newS3Client(wrong).test(ctx, ""); err == nil || !strings.Contains(err.Error(), "SignatureDoesNotMatch") {
		t.Errorf("a wrong key: %v", err)
	}
	wrong = f.settings()
	wrong.Bucket = "other"
	if _, err := newS3Client(wrong).get(ctx, "k"); err == nil || err == errNoObject {
		t.Errorf("a missing bucket isn't a missing object: %v", err)
	}
}

func TestObjectStore(t *testing.T) {
	t.Parallel()
	f := newTestS3(t)
	dir := t.TempDir()
	s := newLogTestServer(t, dir)
	defer s.closeLogDB()
	defer s.closeLogStore()
	ls := s.hub.logs.Load()
	feed := s.hub.ensure("desk/logs", "logs", false)
	old := time.Now().Add(-3 * 24 * time.Hour).Unix()
	for i := range 4 {
		s.hub.publish(feed, journal(old+int64(i), "6", []string{"a", "b"}[i%2], fmt.Sprint("line ", i)))
	}
	ls.sync()
	ls.flushDue(true)
	ctx := t.Context()
	set := f.settings()
	if err := set.check(); err != nil {
		t.Fatal(err)
	}
	b := newBucket(set, dir+"/logs-cache")
	ls.obj.cur.Store(b) // without the loop, so each step is the test's
	count := func(where string) (n int64) {
		ls.sql.QueryRow("SELECT count(*) FROM chunks WHERE " + where).Scan(&n)
		return n
	}

	// While the bucket fails, chunks stay as they are.
	f.fail.Store(true)
	if err := ls.moveOld(ctx, b, time.Now()); err == nil || count("key IS NULL AND length(data) > 0") != 2 || ls.obj.failures.Load() != 1 {
		t.Errorf("moving with the bucket down: %v", err)
	}
	f.fail.Store(false)
	if err := ls.moveOld(ctx, b, time.Now().Add(-4*24*time.Hour)); err != nil || count("key IS NULL") != 2 {
		t.Errorf("chunks younger than the setting moved: %v", err)
	}
	if err := ls.moveOld(ctx, b, time.Now()); err != nil || count("key IS NOT NULL AND data = x''") != 2 || len(f.keys()) != 2 {
		t.Errorf("moved: %v %v", err, f.keys())
	}
	if k := f.keys()[0]; !strings.HasPrefix(k, "unidash/chunks/1/"+time.Unix(old, 0).UTC().Format(time.DateOnly)+"/") {
		t.Errorf("key %s", k)
	}

	// Reads fetch through the cache.
	for range 2 {
		lines, err := ls.recent("desk/logs", 100)
		if err != nil || len(lines) != 4 || lines[0].line != "line 0" || lines[3].line != "line 3" {
			t.Fatalf("read back: %v %+v", err, lines)
		}
	}
	if ls.obj.misses.Load() != 2 || ls.obj.hits.Load() != 2 || b.cache.bytes() == 0 {
		t.Errorf("%d misses, %d hits, cache %d", ls.obj.misses.Load(), ls.obj.hits.Load(), b.cache.bytes())
	}
	st := map[string]any{}
	ls.bucketStats(st)
	if st["uploads"] != int64(2) || st["cacheHits"] != int64(2) || st["uploadErrors"] != int64(1) {
		t.Errorf("stats %v", st)
	}

	// Deleting a line rewrites its chunk on local disk; its old object goes, and it moves again.
	all := ls.streamsWhere(func(map[string]string) bool { return true })
	if n, err := ls.deleteLines(ctx, all, old*1e9, (old+1)*1e9, nil); n != 1 || err != nil {
		t.Errorf("deleted %d: %v", n, err)
	}
	if count("key IS NULL") != 1 || ls.deleteGone(ctx, b) != nil || len(f.keys()) != 1 {
		t.Errorf("after a delete: %v", f.keys())
	}
	if lines, _ := ls.recent("desk/logs", 100); len(lines) != 3 || lines[0].line != "line 1" {
		t.Errorf("after a delete: %+v", lines)
	}
	if ls.moveOld(ctx, b, time.Now()) != nil || len(f.keys()) != 2 {
		t.Errorf("moved again: %v", f.keys())
	}
	if status := ls.bucketStatus(); status["moved"] != int64(2) || status["waiting"] != int64(0) || status["error"] != "" {
		t.Errorf("status %v", status)
	}

	// A backup holds the rows; restoring it reads the same objects.
	ls.sync()
	snap := t.TempDir() + "/logs.sqlite"
	if err := ls.snapshot(snap); err != nil {
		t.Fatal(err)
	}
	if err := s.replaceLogStore(snap); err != nil {
		t.Fatal(err)
	}
	ls = s.hub.logs.Load()
	if lines, err := ls.recent("desk/logs", 100); err != nil || len(lines) != 3 {
		t.Errorf("restored: %v %+v", err, lines)
	}

	// Retention deletes the objects too, and the size limit leaves chunks in the bucket alone.
	r := *s.rule()
	r.MaxLogStore = 1
	s.rules.Store(&r)
	if err := ls.retain(time.Now().Unix(), func(string, string) int64 { return 0 }); err != nil || count("1") != 2 {
		t.Errorf("the size limit deleted chunks in the bucket: %v", err)
	}
	ls.retain(time.Now().Unix(), func(string, string) int64 { return 86400 })
	if count("1") != 0 || ls.deleteGone(ctx, b) != nil || len(f.keys()) != 0 {
		t.Errorf("after retention: %d chunks, objects %v", count("1"), f.keys())
	}

	// The loop moves chunks on its own once the settings are saved.
	s.hub.publish(feed, journal(old+10, "6", "a", "later"))
	ls.sync()
	ls.flushDue(true)
	s.st.update(func(st *State) error { st.ObjStore = set; return nil })
	s.applyObjectStore(ls)
	for i := 0; len(f.keys()) == 0 && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if len(f.keys()) != 1 {
		t.Errorf("the loop didn't move the chunk: %v", f.keys())
	}
}

// TestObjectStoreRestore checks a restore leaves no objects in the bucket that nothing deletes: those only the
// replaced store knew of stay while the backup made before the restore does, so restoring it still reads them, and
// go once it's pruned.
func TestObjectStoreRestore(t *testing.T) {
	t.Parallel()
	f := newTestS3(t)
	dir := t.TempDir()
	s := newLogTestServer(t, dir)
	defer s.closeLogDB()
	defer s.closeLogStore()
	ctx := t.Context()
	set := f.settings()
	s.st.update(func(st *State) error { st.ObjStore = set; return nil })
	b := newBucket(set, dir+"/logs-cache")
	s.hub.logs.Load().obj.cur.Store(b) // the loop starts with the first restore
	feed := s.hub.ensure("desk/logs", "logs", false)
	old := time.Now().Add(-3 * 24 * time.Hour).Unix()
	move := func(sec int64, line string) string { // a chunk of one line, moved; returns its key
		ls := s.hub.logs.Load()
		before := f.keys()
		s.hub.publish(feed, journal(sec, "6", "a", line))
		ls.sync()
		ls.flushDue(true)
		if err := ls.moveOld(ctx, b, time.Now()); err != nil {
			t.Fatal(err)
		}
		for _, k := range f.keys() {
			if !slices.Contains(before, k) {
				return k
			}
		}
		t.Fatalf("%s didn't move", line)
		return ""
	}
	lines := func() (got []string) {
		t.Helper()
		res, err := s.hub.logs.Load().recent("desk/logs", 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range res {
			got = append(got, l.line)
		}
		return got
	}
	restore := func(name string) string { // returns the backup made before it
		t.Helper()
		if err := s.restore(s.backupDir()+"/"+name, false); err != nil {
			t.Fatal(err)
		}
		return s.backups()[0].Name
	}

	kept := move(old, "kept")
	first, err := s.backup("manual")
	if err != nil {
		t.Fatal(err)
	}
	after := move(old+1, "after the backup")
	move(old+2, "deleted")
	all := s.hub.logs.Load().streamsWhere(func(map[string]string) bool { return true })
	if n, err := s.hub.logs.Load().deleteLines(ctx, all, (old+2)*1e9, (old+3)*1e9, nil); n != 1 || err != nil {
		t.Fatalf("deleted %d: %v", n, err) // its object waits in chunk_gone
	}

	// Restored, the store has only the first chunk; the second's object stays for the backup made before.
	undo := restore(first.Name)
	if got := lines(); !slices.Equal(got, []string{"kept"}) || !slices.Contains(f.keys(), after) {
		t.Fatalf("restored: %v, objects %v", got, f.keys())
	}
	redo := restore(undo)
	if got := lines(); !slices.Equal(got, []string{"kept", "after the backup"}) {
		t.Fatalf("restoring the backup made before the restore: %v", got)
	}
	restore(redo)
	if got := lines(); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("restored again: %v", got)
	}

	// Once those backups are pruned, the objects only they had go.
	s.st.update(func(st *State) error { st.Backup.Limit = 1; return nil })
	if _, err := s.backup("manual"); err != nil {
		t.Fatal(err)
	}
	if err := s.hub.logs.Load().deleteGone(ctx, b); err != nil {
		t.Fatal(err)
	}
	if keys := f.keys(); !slices.Equal(keys, []string{kept}) {
		t.Errorf("after pruning, objects %v, want only %s", keys, kept)
	}
	if got := lines(); !slices.Equal(got, []string{"kept"}) {
		t.Errorf("after pruning: %v", got)
	}
}

func TestChunkCache(t *testing.T) {
	dir := t.TempDir()
	c := newChunkCache(dir, 100)
	data := make([]byte, 40)
	c.put("a", data)
	c.put("b", data)
	c.get("a") // b is now the least recently used
	c.put("c", data)
	if _, ok := c.get("b"); ok || c.bytes() != 80 {
		t.Errorf("b should have gone: %d bytes", c.bytes())
	}
	for _, k := range []string{"a", "c"} {
		if _, ok := c.get(k); !ok {
			t.Errorf("%s should be cached", k)
		}
	}
	if c := newChunkCache(dir, 100); c.bytes() != 80 {
		t.Errorf("after a restart: %d bytes", c.bytes())
	}
	newChunkCache(dir, 0)
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("a cache of 0 keeps %d files", len(ents))
	}
}

func TestObjectStoreSettings(t *testing.T) {
	t.Parallel()
	f := newTestS3(t)
	s := newLogTestServer(t, t.TempDir())
	defer s.closeLogDB()
	defer s.closeLogStore()
	call := func(h http.HandlerFunc, method string, body any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(method, "/", strings.NewReader(string(b))))
		return w
	}
	set := f.settings()
	if w := call(s.putObjectStore, "PUT", set); w.Code != http.StatusNoContent {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w := call(s.getObjectStore, "GET", nil)
	if strings.Contains(w.Body.String(), "SK") || strings.Contains(w.Body.String(), `"AK"`) || !strings.Contains(w.Body.String(), `"hasKeys":true`) {
		t.Errorf("the keys went to the browser: %s", w.Body)
	}
	set.AccessKey, set.SecretKey = "", ""
	if w := call(s.testObjectStore, "POST", set); w.Code != http.StatusNoContent {
		t.Errorf("testing with the saved keys: %d %s", w.Code, w.Body)
	}
	set.Endpoint = "http://elsewhere.test"
	if w := call(s.testObjectStore, "POST", set); w.Code != http.StatusBadRequest {
		t.Errorf("the saved keys went to another endpoint: %d %s", w.Code, w.Body)
	}
	set.Prefix = "no-slash"
	if w := call(s.putObjectStore, "PUT", set); w.Code != http.StatusBadRequest {
		t.Errorf("a bad prefix: %d", w.Code)
	}
}
