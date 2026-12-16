package unidash

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBackupEncryption(t *testing.T) {
	t.Parallel()
	for kdf := range backupKDFs {
		for ciph := range backupCiphers {
			t.Run(kdf+"+"+ciph, func(t *testing.T) { t.Parallel(); testBackupEncryption(t, kdf, ciph) })
		}
	}
}

func testBackupEncryption(t *testing.T, kdf, ciph string) {
	enc := func(data []byte, pass string) []byte {
		var buf bytes.Buffer
		e, err := newEncWriter(&buf, BackupEncryption{Passphrase: pass, KDF: kdf, Cipher: ciph})
		if err != nil {
			t.Fatal(err)
		}
		e.Write(data[:len(data)/3]) // in pieces, across chunk ends
		e.Write(data[len(data)/3:])
		e.Close()
		return buf.Bytes()
	}
	dec := func(b []byte, pass string) ([]byte, error) {
		d, err := newDecReader(bufio.NewReader(bytes.NewReader(b)), pass)
		if err != nil {
			return nil, err
		}
		return io.ReadAll(d)
	}
	big := bytes.Repeat([]byte("0123456789abcdef"), encChunk/16*2) // exactly two chunks: the last one full
	for _, data := range [][]byte{{}, []byte("x"), big, append(big, 'y')} {
		c := enc(data, "correct horse battery")
		if bytes.Contains(c, data[:min(len(data), 32)]) && len(data) > 8 {
			t.Error("the plain text shows in the encrypted file")
		}
		if got, err := dec(c, "correct horse battery"); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%d bytes: round trip gave %d bytes, %v", len(data), len(got), err)
		}
	}
	c := enc(append(big, 'y'), "correct horse battery")
	if _, err := dec(c, "wrong horse battery"); !errors.Is(err, errPassphrase) {
		t.Errorf("a wrong passphrase: %v", err)
	}
	cut := c[:len(c)-17] // the last chunk dropped: the one before isn't marked last
	if _, err := dec(cut, "correct horse battery"); err == nil {
		t.Error("a file cut at a chunk's end opened")
	}
	flipped := slices.Clone(c)
	flipped[encHeaderLen+100] ^= 1
	if _, err := dec(flipped, "correct horse battery"); err == nil {
		t.Error("a changed file opened")
	}
	if _, err := dec(append(slices.Clone(c), 0), "correct horse battery"); err == nil {
		t.Error("a file with a byte added opened")
	}
	hdr := slices.Clone(c) // the header is bound to every chunk: another cipher id, or other parameters, fail
	hdr[len(encMagic2)+1] ^= 3
	if _, err := dec(hdr, "correct horse battery"); err == nil {
		t.Error("a file with its header changed opened")
	}
}

// TestBackupEncryptionV1 opens a file the first format made (PBKDF2-SHA256, AES-256-GCM), as before.
func TestBackupEncryptionV1(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("testdata/backup-v1.enc")
	if err != nil {
		t.Fatal(err)
	}
	open := func(b []byte, pass string) ([]byte, error) {
		d, err := newDecReader(bufio.NewReader(bytes.NewReader(b)), pass)
		if err != nil {
			return nil, err
		}
		return io.ReadAll(d)
	}
	if got, err := open(b, "correct horse battery"); err != nil || !bytes.Equal(got, bytes.Repeat([]byte("unidash v1 backup "), 5000)) {
		t.Fatalf("v1 file: %d bytes, %v", len(got), err)
	}
	if _, err := open(b, "wrong horse battery"); !errors.Is(err, errPassphrase) {
		t.Errorf("v1, a wrong passphrase: %v", err)
	}
	c := slices.Clone(b)
	c[len(c)-5] ^= 1
	if _, err := open(c, "correct horse battery"); err == nil {
		t.Error("a changed v1 file opened")
	}
	// A v2 header with an id this version doesn't know, or parameters that ask too much, is refused before deriving.
	unknown := append([]byte(encMagic2), 9, 1, 0, 0)
	unknown = append(unknown, make([]byte, 32)...)
	if _, err := open(unknown, "x"); err == nil || !strings.Contains(err.Error(), "doesn't know") {
		t.Errorf("unknown algorithm: %v", err)
	}
	greedy := append([]byte(encMagic2), 2, 1, 0, 9, 0, 0, 0, 3, 0, 0x40, 0, 0, 4) // Argon2id with 4 GiB
	greedy = append(greedy, make([]byte, 32)...)
	if _, err := open(greedy, "x"); err == nil || !strings.Contains(err.Error(), "1 GiB") {
		t.Errorf("greedy parameters: %v", err)
	}
	e := BackupEncryption{Enabled: true, Passphrase: "long enough passphrase", KDF: "md5"}
	if e.check() == nil {
		t.Error("an unknown key derivation was taken")
	}
}

// fakeBackupS3 is enough of S3 for off-site copies: objects, listing, and multipart uploads.
type fakeBackupS3 struct {
	mu      sync.Mutex
	objs    map[string][]byte
	uploads map[string]map[int][]byte
	fail    bool
	auth    string
}

func newFakeBackupS3(t *testing.T) (*fakeBackupS3, *httptest.Server) {
	f := &fakeBackupS3{objs: map[string][]byte{}, uploads: map[string]map[int][]byte{}}
	ts := httptest.NewServer(f)
	t.Cleanup(ts.Close)
	return f, ts
}

func (f *fakeBackupS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = r.Header.Get("Authorization")
	if f.fail {
		http.Error(w, "<Error><Code>InternalError</Code><Message>down</Message></Error>", 500)
		return
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if bucket != "bk" {
		http.Error(w, "<Error><Code>NoSuchBucket</Code></Error>", 404)
		return
	}
	q := r.URL.Query()
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == "GET" && key == "":
		var out struct {
			XMLName  xml.Name   `xml:"ListBucketResult"`
			Contents []s3Object `xml:"Contents"`
		}
		for k, v := range f.objs {
			if strings.HasPrefix(k, q.Get("prefix")) {
				out.Contents = append(out.Contents, s3Object{Key: k, Size: int64(len(v))})
			}
		}
		sort.Slice(out.Contents, func(i, j int) bool { return out.Contents[i].Key < out.Contents[j].Key })
		xml.NewEncoder(w).Encode(out)
	case r.Method == "POST" && q.Has("uploads"):
		id := strconv.Itoa(len(f.uploads) + 1)
		f.uploads[id] = map[int][]byte{}
		w.Write([]byte("<InitiateMultipartUploadResult><UploadId>" + id + "</UploadId></InitiateMultipartUploadResult>"))
	case r.Method == "PUT" && q.Has("uploadId"):
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.uploads[q.Get("uploadId")][n] = body
		w.Header().Set("ETag", `"e`+q.Get("partNumber")+`"`)
	case r.Method == "POST" && q.Has("uploadId"):
		parts := f.uploads[q.Get("uploadId")]
		var all []byte
		for i := 1; i <= len(parts); i++ {
			all = append(all, parts[i]...)
		}
		f.objs[key] = all
		delete(f.uploads, q.Get("uploadId"))
		w.Write([]byte("<CompleteMultipartUploadResult/>"))
	case r.Method == "DELETE" && q.Has("uploadId"):
		delete(f.uploads, q.Get("uploadId"))
		w.WriteHeader(204)
	case r.Method == "PUT":
		f.objs[key] = body
	case r.Method == "GET" || r.Method == "HEAD":
		b, ok := f.objs[key]
		if !ok {
			http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", 404)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Write(b)
	case r.Method == "DELETE":
		delete(f.objs, key)
		w.WriteHeader(204)
	}
}

func (f *fakeBackupS3) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.objs {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// backupRig is a server with a log database and a store, an admin session and tokens, and a call that keeps bodies
// as they are.
func backupRig(t *testing.T) (*Server, func(method, path, auth string, body io.Reader, hdr ...string) (int, []byte)) {
	s, _ := orgsRig(t)
	s.st.update(func(st *State) error {
		st.Tokens[hashToken("udt_root")] = &APIToken{ID: "t8", Name: "ci", User: "admin", Scope: "full"}
		st.Tokens[hashToken("udt_rootread")] = &APIToken{ID: "t9", Name: "ro", User: "admin", Scope: "read"}
		return nil
	})
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	return s, func(method, path, auth string, body io.Reader, hdr ...string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, body)
		if strings.HasPrefix(auth, "udt_") {
			req.Header.Set("Authorization", "Bearer "+auth)
		} else if auth != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: auth})
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp.StatusCode, b
	}
}

func jsonBody(s string) io.Reader { return strings.NewReader(s) }

func TestBackupDownloadUpload(t *testing.T) {
	t.Parallel()
	s, do := backupRig(t)
	s.record(1, "pc", true, "note-in-backup")
	b, err := s.backup("manual")
	if err != nil {
		t.Fatal(err)
	}
	orig, _ := os.ReadFile(filepath.Join(s.backupDir(), b.Name, "logdb.sqlite"))

	// Who may download: a server admin with a session or a full token; not a read-only token, not a user.
	if code, _ := do("GET", "/api/backups/"+b.Name+"/download", "udt_rootread", nil); code != 403 {
		t.Errorf("a read-only token downloaded a backup: %d", code)
	}
	if code, _ := do("GET", "/api/backups/"+b.Name+"/download", "udt_alice", nil); code != 403 {
		t.Errorf("a user downloaded a backup: %d", code)
	}
	if code, _ := do("GET", "/api/backups/nope/download", "admin", nil); code != 404 {
		t.Errorf("an unknown backup: %d", code)
	}
	code, file := do("GET", "/api/backups/"+b.Name+"/download", "udt_root", nil)
	if code != 200 || !bytes.HasPrefix(file, []byte{0x1f, 0x8b}) {
		t.Fatalf("download: %d %.40q", code, file)
	}
	if code, _ := do("POST", "/api/backups/upload", "udt_alice", bytes.NewReader(file)); code != 403 {
		t.Errorf("a user uploaded a backup: %d", code)
	}

	// On a brand-new server: upload, then restore.
	s2, do2 := backupRig(t)
	code, out := do2("POST", "/api/backups/upload", "admin", bytes.NewReader(file))
	var up backupInfo
	if json.Unmarshal(out, &up); code != 200 || up.Reason != "uploaded" || !up.Settings || !backupRe.MatchString(up.Name) {
		t.Fatalf("upload: %d %s", code, out)
	}
	got, _ := os.ReadFile(filepath.Join(s2.backupDir(), up.Name, "logdb.sqlite"))
	if !bytes.Equal(got, orig) || len(s2.backups()) != 1 {
		t.Errorf("the uploaded backup differs: %d bytes, want %d; %d backups", len(got), len(orig), len(s2.backups()))
	}
	if code, out := do2("POST", "/api/backups/"+up.Name+"/restore", "admin", jsonBody(`{"settings":false}`)); code != 204 {
		t.Fatalf("restoring the uploaded backup: %d %s", code, out)
	}
	if e := s2.lastAvail()["pc"]; e.Note != "note-in-backup" {
		t.Errorf("after restoring the upload: %+v", e)
	}
	audited := func(s *Server, what string) bool {
		return slices.ContainsFunc(s.auditEntries(50, "1"), func(e auditEntry) bool { return strings.HasPrefix(e.What, what) && e.OK })
	}
	if !audited(s, "Downloaded backup "+b.Name) || !audited(s2, "Uploaded a backup") {
		t.Errorf("not audited: %+v %+v", s.auditEntries(5, "1"), s2.auditEntries(5, "1"))
	}
}

func TestBackupUploadRefusesBadFiles(t *testing.T) {
	t.Parallel()
	s, do := backupRig(t)
	man := func(format int) string {
		return `{"format":` + strconv.Itoa(format) + `,"name":"20260101-000000-auto","version":"test"}`
	}
	type ent struct {
		name, body string
		typ        byte
		link       string
	}
	archive := func(ents ...ent) []byte {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, e := range ents {
			tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body)), Typeflag: cmpOr(e.typ, tar.TypeReg), Linkname: e.link})
			tw.Write([]byte(e.body))
		}
		tw.Close()
		gz.Close()
		return buf.Bytes()
	}
	good := []ent{{name: manifestName, body: man(1)}, {name: "logdb.sqlite", body: "db"}}
	if code, out := do("POST", "/api/backups/upload", "admin", bytes.NewReader(archive(good...))); code != 200 {
		t.Fatalf("a good archive: %d %s", code, out)
	}
	with := func(e ...ent) []byte { return archive(append(slices.Clone(good), e...)...) }
	cases := map[string][]byte{
		"not gzip":         []byte("hello, this is not a backup"),
		"no manifest":      archive(ent{name: "logdb.sqlite", body: "db"}),
		"manifest later":   archive(ent{name: "logdb.sqlite", body: "db"}, ent{name: manifestName, body: man(1)}),
		"newer format":     archive(ent{name: manifestName, body: man(99)}, ent{name: "logdb.sqlite", body: "db"}),
		"no database":      archive(ent{name: manifestName, body: man(1)}),
		"parent path":      with(ent{name: "../evil", body: "x"}),
		"absolute path":    with(ent{name: "/etc/evil", body: "x"}),
		"background climb": with(ent{name: "settings/backgrounds/../../../evil", body: "x"}),
		"unknown file":     with(ent{name: "evil.sh", body: "x"}),
		"symlink":          archive(ent{name: manifestName, body: man(1)}, ent{name: "logdb.sqlite", typ: tar.TypeSymlink, link: "/etc/passwd"}),
		"hard link":        with(ent{name: "logs.sqlite", typ: tar.TypeLink, link: "logdb.sqlite"}),
		"device":           with(ent{name: "logs.sqlite", typ: tar.TypeChar}),
		"duplicate":        with(ent{name: "logdb.sqlite", body: "again"}),
		"bad settings":     with(ent{name: "settings/state.json", body: "{not json"}),
		"cut short":        archive(good...)[:60],
		"garbage after":    append(archive(good...), []byte("trailing junk")...),
	}
	for name, file := range cases {
		code, out := do("POST", "/api/backups/upload", "admin", bytes.NewReader(file))
		if code != 400 {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	if n := len(s.backups()); n != 1 {
		t.Errorf("refused uploads left %d backups, want 1", n)
	}
	ents, _ := os.ReadDir(s.backupDir())
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".import-") {
			t.Errorf("left behind: %s", e.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(s.st.dir, "evil")); err == nil {
		t.Error("a file was written outside the backup")
	}
}

func cmpOr(a, b byte) byte {
	if a != 0 {
		return a
	}
	return b
}

func TestBackupEncryptedDownloads(t *testing.T) {
	t.Parallel()
	s, do := backupRig(t)
	b, err := s.backup("manual")
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := do("PUT", "/api/backups/encryption", "admin", jsonBody(`{"enabled":true,"passphrase":"short"}`)); code != 400 {
		t.Errorf("a short passphrase: %d", code)
	}
	if code, _ := do("PUT", "/api/backups/encryption", "admin", jsonBody(`{"enabled":true}`)); code != 400 {
		t.Errorf("on without a passphrase: %d", code)
	}
	if code, _ := do("PUT", "/api/backups/encryption", "admin", jsonBody(`{"enabled":true,"passphrase":"first passphrase"}`)); code != 204 {
		t.Fatalf("turning encryption on: %d", code)
	}
	if _, out := do("GET", "/api/backups", "admin", nil); bytes.Contains(out, []byte("first passphrase")) || !bytes.Contains(out, []byte(`"hasPassphrase":true`)) {
		t.Errorf("the passphrase is shown: %s", out)
	}
	_, enc := do("GET", "/api/backups/"+b.Name+"/download", "admin", nil)
	if !bytes.HasPrefix(enc, []byte(encMagic2)) {
		t.Fatalf("not encrypted: %.40q", enc)
	}
	upload := func(file []byte, hdr ...string) (int, string) {
		code, out := do("POST", "/api/backups/upload", "admin", bytes.NewReader(file), hdr...)
		return code, string(out)
	}
	if code, out := upload(enc); code != 200 {
		t.Errorf("with the saved passphrase: %d %s", code, out)
	}
	// A new passphrase: older files need the old one typed in.
	do("PUT", "/api/backups/encryption", "admin", jsonBody(`{"enabled":true,"passphrase":"second passphrase"}`))
	if code, out := upload(enc); code != 400 || !strings.Contains(out, "passphrase is wrong") {
		t.Errorf("an old file with the new passphrase: %d %s", code, out)
	}
	if code, out := upload(enc, "X-Backup-Passphrase", "first passphrase"); code != 200 {
		t.Errorf("an old file with its passphrase: %d %s", code, out)
	}
	// Off again: downloads are plain, plain uploads always work, and an encrypted one asks for its passphrase.
	do("PUT", "/api/backups/encryption", "admin", jsonBody(`{"enabled":false}`))
	if s.backupSettings().Encryption.Passphrase != "" {
		t.Error("turning encryption off kept the passphrase")
	}
	_, plain := do("GET", "/api/backups/"+b.Name+"/download", "admin", nil)
	if !bytes.HasPrefix(plain, []byte{0x1f, 0x8b}) {
		t.Errorf("not plain with encryption off: %.40q", plain)
	}
	if code, out := upload(enc); code != 400 || !strings.Contains(out, "give the passphrase") {
		t.Errorf("an encrypted file without a passphrase: %d %s", code, out)
	}
	if code, out := upload(plain); code != 200 {
		t.Errorf("a plain file: %d %s", code, out)
	}
	if n := len(s.backups()); n != 4 {
		t.Errorf("%d backups, want 4: the one made and three uploads", n)
	}
}

func TestBackupOffsite(t *testing.T) {
	t.Parallel()
	s, do := backupRig(t)
	f, bucket := newFakeBackupS3(t)
	set := `{"enabled":true,"endpoint":"` + bucket.URL + `","bucket":"bk","prefix":"ud/","accessKey":"AKID","secretKey":"s3cret-key","limit":2}`
	if code, out := do("PUT", "/api/backups/offsite", "admin", jsonBody(set)); code != 204 {
		t.Fatalf("settings: %d %s", code, out)
	}
	if code, out := do("POST", "/api/backups/offsite/test", "admin", jsonBody(strings.Replace(set, `"secretKey":"s3cret-key",`, "", 1))); code != 204 {
		t.Errorf("test with the saved keys: %d %s", code, out)
	}
	if _, out := do("GET", "/api/backups", "admin", nil); bytes.Contains(out, []byte("s3cret-key")) || bytes.Contains(out, []byte("AKID")) || !bytes.Contains(out, []byte(`"hasKeys":true`)) {
		t.Errorf("the keys are shown: %s", out)
	}
	if code, _ := do("GET", "/api/backups/offsite", "udt_alice", nil); code != 403 {
		t.Errorf("a user listed off-site backups: %d", code)
	}

	var names []string
	for i := range 3 {
		b, err := s.backup([]string{"auto", "manual", "auto"}[i])
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, b.Name)
		if err := s.copyOffsite(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond) // backups are named by the second
	}
	if got, want := f.keys(), []string{"ud/" + names[1] + ".tar.gz", "ud/" + names[2] + ".tar.gz"}; !slices.Equal(got, want) {
		t.Errorf("bucket has %v, want %v", got, want)
	}
	if !strings.Contains(f.auth, "Credential=AKID/") {
		t.Errorf("requests aren't signed with the keys: %q", f.auth)
	}
	if err := s.copyOffsite(t.Context()); err != nil || len(f.keys()) != 2 {
		t.Errorf("a second look copied again: %v %v", err, f.keys())
	}

	// Encrypted copies; then the bucket fails, and the status says so.
	do("PUT", "/api/backups/encryption", "admin", jsonBody(`{"enabled":true,"passphrase":"off-site passphrase"}`))
	b, _ := s.backup("manual")
	if err := s.copyOffsite(t.Context()); err != nil || !slices.Contains(f.keys(), "ud/"+b.Name+".tar.gz.enc") {
		t.Fatalf("encrypted copy: %v %v", err, f.keys())
	}
	if !bytes.HasPrefix(f.objs["ud/"+b.Name+".tar.gz.enc"], []byte(encMagic2)) {
		t.Error("the off-site copy isn't encrypted")
	}
	time.Sleep(1100 * time.Millisecond)
	f.mu.Lock()
	f.fail = true
	f.mu.Unlock()
	s.backup("manual")
	if err := s.copyOffsite(t.Context()); err == nil {
		t.Error("a failing bucket worked")
	}
	_, out := do("GET", "/api/backups/offsite", "admin", nil)
	var list struct {
		Status  map[string]any
		Error   string
		Backups []offsiteInfo
	}
	json.Unmarshal(out, &list)
	if !strings.Contains(list.Status["error"].(string), "InternalError") || list.Error == "" {
		t.Errorf("the status doesn't say it failed: %s", out)
	}
	f.mu.Lock()
	f.fail = false
	f.mu.Unlock()
	_, out = do("GET", "/api/backups/offsite", "admin", nil)
	json.Unmarshal(out, &list)
	if len(list.Backups) != 2 || !list.Backups[0].Encrypted || list.Backups[0].Name != b.Name || list.Backups[1].Encrypted {
		t.Fatalf("listing: %s", out)
	}

	// Restore straight from the bucket: import, then restore as any backup.
	if code, _ := do("POST", "/api/backups/offsite/..%2Fx.tar.gz/import", "admin", nil); code != 404 {
		t.Errorf("a bad name: %d", code)
	}
	if code, _ := do("POST", "/api/backups/offsite/20990101-000000-auto.tar.gz/import", "admin", nil); code != 404 {
		t.Errorf("a missing copy: %d", code)
	}
	code, out := do("POST", "/api/backups/offsite/"+list.Backups[0].File+"/import", "admin", nil)
	var got backupInfo
	if json.Unmarshal(out, &got); code != 200 || got.Reason != "offsite" {
		t.Fatalf("import: %d %s", code, out)
	}
	if code, out := do("POST", "/api/backups/"+got.Name+"/restore", "admin", jsonBody(`{"settings":false}`)); code != 204 {
		t.Errorf("restore the imported copy: %d %s", code, out)
	}
}

func TestOffsiteMultipart(t *testing.T) {
	t.Parallel()
	f, bucket := newFakeBackupS3(t)
	c := OffsiteSettings{Endpoint: bucket.URL, Bucket: "bk", AccessKey: "a", SecretKey: "b"}.client()
	data := []byte("twelve bytes and some more")
	if err := c.putStream(t.Context(), "k", bytes.NewReader(data), 5); err != nil || !bytes.Equal(f.objs["k"], data) {
		t.Errorf("parts: %v %q", err, f.objs["k"])
	}
	if err := c.putStream(t.Context(), "k2", io.MultiReader(bytes.NewReader(data), errReader{}), 5); err == nil || len(f.uploads) != 0 || f.objs["k2"] != nil {
		t.Errorf("a failed read should abort the upload: %v %d", err, len(f.uploads))
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("disk on fire") }
