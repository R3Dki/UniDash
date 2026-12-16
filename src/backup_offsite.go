package unidash

// Off-site copies: after each backup (scheduled or made by hand), the newest one goes to an S3-compatible bucket
// as one file (backup_archive.go), encrypted when backup encryption is on, under the prefix as
// "<name>.tar.gz" or "<name>.tar.gz.enc". A copy that fails is tried again after a minute, then after twice as long
// each time, up to an hour. The bucket keeps as many copies, and for as long, as its own settings say. In a cluster
// only the holder of the "offsite" lease copies, its own backups (which with -db hold the shared settings).
// A copy is restored by importing it first: it's downloaded and checked into a new local backup, as an upload is.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OffsiteSettings say where backups are copied. The keys never go to browsers.
type OffsiteSettings struct {
	Enabled   bool   `json:"enabled"`
	Endpoint  string `json:"endpoint"` // like https://s3.eu-west-1.amazonaws.com or http://nas:9000
	Region    string `json:"region"`   // "" = us-east-1
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"` // "" or folders, like unidash-backups/
	PathStyle bool   `json:"pathStyle"`
	AccessKey string `json:"accessKey,omitempty"` // never sent to browsers
	SecretKey string `json:"secretKey,omitempty"` // never sent to browsers
	Limit     int    `json:"limit"`               // most copies kept in the bucket, the oldest go first; 0 = no limit
	MaxAge    int64  `json:"maxAge"`              // seconds a copy is kept; 0 = forever
}

// objectStore is o as the log store's settings, for the checks and the S3 client they share.
func (o OffsiteSettings) objectStore() ObjectStoreSettings {
	return ObjectStoreSettings{Enabled: o.Enabled, Endpoint: o.Endpoint, Region: o.Region, Bucket: o.Bucket, Prefix: o.Prefix,
		PathStyle: o.PathStyle, AccessKey: o.AccessKey, SecretKey: o.SecretKey, After: 3600}
}

func (o *OffsiteSettings) check() error {
	if o.Limit < 0 || o.MaxAge < 0 {
		return errors.New("how long off-site copies are kept and how many can't be negative")
	}
	st := o.objectStore()
	return st.check()
}

// keepKeys fills in keys left empty from old, unless the endpoint changed (as ObjectStoreSettings.keepKeys).
func (o *OffsiteSettings) keepKeys(old OffsiteSettings) {
	if o.Endpoint == old.Endpoint {
		o.AccessKey = cmp.Or(o.AccessKey, old.AccessKey)
		o.SecretKey = cmp.Or(o.SecretKey, old.SecretKey)
	}
}

func (o OffsiteSettings) configured() bool { return o.Endpoint != "" && o.Bucket != "" }

// client is an S3 client without the log store's whole-request timeout: a backup can take long to send.
func (o OffsiteSettings) client() *s3Client {
	c := newS3Client(o.objectStore())
	c.http = &http.Client{}
	return c
}

// offsiteState is how copying went, for the Backups page.
type offsiteState struct {
	mu      sync.Mutex
	wake    chan struct{}
	Last    string `json:"last,omitempty"`    // the backup last copied
	LastOK  int64  `json:"lastOk,omitempty"`  // when copying last worked
	Error   string `json:"error,omitempty"`   // why the last try failed; "" once it works again
	ErrorAt int64  `json:"errorAt,omitempty"` // when
	Busy    bool   `json:"busy,omitempty"`    // copying now
}

func (o *offsiteState) wakeCh() chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.wake == nil {
		o.wake = make(chan struct{}, 1)
	}
	return o.wake
}

// poke has the loop look for a backup to copy now.
func (o *offsiteState) poke() {
	select {
	case o.wakeCh() <- struct{}{}:
	default:
	}
}

func (o *offsiteState) status() map[string]any {
	o.mu.Lock()
	defer o.mu.Unlock()
	return map[string]any{"last": o.Last, "lastOk": o.LastOK, "error": o.Error, "errorAt": o.ErrorAt, "busy": o.Busy}
}

// offsiteName reads a copy's key: the backup's name, and whether it's encrypted.
var offsiteFileRe = regexp.MustCompile(`^(\d{8}-\d{6}-[a-z-]+(?:-\d+)?)\.tar\.gz(\.enc)?$`)

func offsiteName(prefix, key string) (name string, encrypted, ok bool) {
	m := offsiteFileRe.FindStringSubmatch(strings.TrimPrefix(key, prefix))
	if !strings.HasPrefix(key, prefix) || m == nil || !backupRe.MatchString(m[1]) {
		return "", false, false
	}
	return m[1], m[2] != "", true
}

// offsiteLoop copies backups as they're made, and retries failures.
func (s *Server) offsiteLoop() {
	if s.cluster != nil {
		s.cluster.want("offsite")
	}
	wake := s.offsite.wakeCh()
	retry, wait := time.Minute, 30*time.Second // a first look soon after starting
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-wake:
		case <-time.After(wait):
		}
		wait = 10 * time.Minute
		if !s.backupSettings().Offsite.Enabled || !s.holds("offsite") {
			continue
		}
		ctx, cancel := context.WithTimeout(s.ctx, 12*time.Hour)
		err := s.copyOffsite(ctx)
		cancel()
		if err != nil {
			log.Printf("backup: off-site copy: %v", err)
			wait, retry = retry, min(retry*2, time.Hour)
		} else {
			retry = time.Minute
		}
	}
}

// copyOffsite copies the newest scheduled or manual backup, if the bucket doesn't have it, then prunes the bucket.
func (s *Server) copyOffsite(ctx context.Context) error {
	s.offsite.mu.Lock()
	s.offsite.Busy = true
	s.offsite.mu.Unlock()
	copied, err := s.copyOffsiteOnce(ctx)
	s.offsite.mu.Lock()
	defer s.offsite.mu.Unlock()
	s.offsite.Busy = false
	if err != nil {
		s.offsite.Error, s.offsite.ErrorAt = err.Error(), time.Now().Unix()
		return err
	}
	s.offsite.Error, s.offsite.ErrorAt, s.offsite.LastOK = "", 0, time.Now().Unix()
	if copied != "" {
		s.offsite.Last = copied
	}
	return nil
}

func (s *Server) copyOffsiteOnce(ctx context.Context) (string, error) {
	set := s.backupSettings()
	o := set.Offsite
	if !o.configured() {
		return "", errors.New("no bucket is set up")
	}
	c := o.client()
	objs, err := c.listObjects(ctx, o.Prefix, 100_000)
	if err != nil {
		return "", fmt.Errorf("listing the bucket: %w", err)
	}
	have := map[string]bool{}
	for _, obj := range objs {
		if name, _, ok := offsiteName(o.Prefix, obj.Key); ok {
			have[name] = true
		}
	}
	i := slices.IndexFunc(s.backups(), func(b backupInfo) bool { return b.Reason == "auto" || b.Reason == "manual" })
	copied := ""
	if i >= 0 {
		if b := s.backups()[i]; !have[b.Name] {
			enc := set.Encryption
			if !enc.Enabled {
				enc = BackupEncryption{}
			}
			key := o.Prefix + archiveName(b.Name, enc.Passphrase != "")
			if err := s.sendOffsite(ctx, c, b.Name, key, enc); err != nil {
				return "", fmt.Errorf("copying %s: %w", b.Name, err)
			}
			objs = append(objs, s3Object{Key: key})
			copied = b.Name
		}
	}
	return copied, pruneOffsite(ctx, c, o, objs)
}

// sendOffsite streams a backup to the bucket as key, in parts, without a copy on disk.
func (s *Server) sendOffsite(ctx context.Context, c *s3Client, name, key string, enc BackupEncryption) error {
	dir := filepath.Join(s.backupDir(), name)
	backupMu.Lock()
	files, names, err := openBackupFiles(dir)
	backupMu.Unlock()
	if err != nil {
		return err
	}
	defer closeFiles(files)
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		pw.CloseWithError(writeArchive(pw, name, files, names, enc))
	}()
	err = c.putStream(ctx, key, pr, max(16<<20, int(dirSize(dir)/9000))) // S3 takes at most 10000 parts
	pr.CloseWithError(errors.New("upload ended"))                        // stops the writer if the upload failed
	<-done
	return err
}

// pruneOffsite deletes the copies older than MaxAge, then all but the newest Limit.
func pruneOffsite(ctx context.Context, c *s3Client, o OffsiteSettings, objs []s3Object) error {
	type entry struct {
		key string
		t   time.Time
	}
	var all []entry
	for _, obj := range objs {
		if name, _, ok := offsiteName(o.Prefix, obj.Key); ok {
			t, _ := time.ParseInLocation(backupTime, name[:len(backupTime)], time.Local)
			all = append(all, entry{obj.Key, t})
		}
	}
	slices.SortFunc(all, func(a, b entry) int { return cmp.Or(b.t.Compare(a.t), strings.Compare(b.key, a.key)) })
	for i, cp := range all {
		if i > 0 && (o.MaxAge > 0 && time.Since(cp.t) > time.Duration(o.MaxAge)*time.Second || o.Limit > 0 && i >= o.Limit) { // never the newest
			if err := c.del(ctx, cp.key); err != nil {
				return fmt.Errorf("deleting old copy %s: %w", cp.key, err)
			}
		}
	}
	return nil
}

// putStream uploads what r gives as key, in parts of size bytes (S3's multipart upload). A failure aborts the
// upload, so the bucket keeps no parts.
func (c *s3Client) putStream(ctx context.Context, key string, r io.Reader, size int) error {
	b, _, err := c.do(ctx, "POST", key, url.Values{"uploads": {""}}, nil)
	if err != nil {
		return err
	}
	var start struct {
		ID string `xml:"UploadId"`
	}
	if xml.Unmarshal(b, &start); start.ID == "" {
		return errors.New("the bucket didn't start the upload")
	}
	ok := false
	defer func() {
		if !ok {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			c.do(ctx, "DELETE", key, url.Values{"uploadId": {start.ID}}, nil)
		}
	}()
	type part struct {
		N    int    `xml:"PartNumber"`
		ETag string `xml:"ETag"`
	}
	var parts []part
	buf := make([]byte, size)
	for n := 1; ; n++ {
		k, err := io.ReadFull(r, buf)
		if err == io.EOF && n > 1 {
			break
		}
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		if n > 10000 {
			return errors.New("too large for 10000 parts")
		}
		q := url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {start.ID}}
		var resp *http.Response
		for try := 1; ; try++ { // a part that fails is sent again, twice
			if _, resp, err = c.do(ctx, "PUT", key, q, buf[:k]); err == nil || try == 3 || ctx.Err() != nil {
				break
			}
			time.Sleep(time.Duration(try) * 2 * time.Second)
		}
		if err != nil {
			return fmt.Errorf("part %d: %w", n, err)
		}
		parts = append(parts, part{n, resp.Header.Get("ETag")})
		if k < size {
			break
		}
	}
	body, _ := xml.Marshal(struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []part   `xml:"Part"`
	}{Parts: parts})
	b, _, err = c.do(ctx, "POST", key, url.Values{"uploadId": {start.ID}}, body)
	if err == nil && bytes.Contains(b, []byte("<Error>")) { // S3 may answer 200 and fail in the body
		var e struct{ Code, Message string }
		xml.Unmarshal(b, &e)
		err = fmt.Errorf("%s: %s", e.Code, e.Message)
	}
	ok = err == nil
	return err
}

// ---- handlers

type offsiteInfo struct {
	File      string `json:"file"` // the object's name under the prefix
	Name      string `json:"name"` // the backup's
	Time      int64  `json:"time"`
	Size      int64  `json:"size"`
	Reason    string `json:"reason"`
	Encrypted bool   `json:"encrypted"`
}

// listOffsite says how copying goes, and lists the copies in the bucket, newest first.
func (s *Server) listOffsite(w http.ResponseWriter, r *http.Request) {
	o := s.backupSettings().Offsite
	out := map[string]any{"status": s.offsite.status(), "backups": []offsiteInfo{}}
	if o.configured() {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		objs, err := o.client().listObjects(ctx, o.Prefix, 100_000)
		if err != nil {
			out["error"] = err.Error()
		}
		var list []offsiteInfo
		for _, obj := range objs {
			if name, enc, ok := offsiteName(o.Prefix, obj.Key); ok {
				t, _ := time.ParseInLocation(backupTime, name[:len(backupTime)], time.Local)
				list = append(list, offsiteInfo{File: strings.TrimPrefix(obj.Key, o.Prefix), Name: name, Time: t.Unix(), Size: obj.Size,
					Reason: backupRe.FindStringSubmatch(name)[1], Encrypted: enc})
			}
		}
		slices.SortFunc(list, func(a, b offsiteInfo) int {
			return cmp.Or(cmp.Compare(b.Time, a.Time), strings.Compare(b.File, a.File))
		})
		if list != nil {
			out["backups"] = list
		}
	}
	writeJSON(w, out)
}

func (s *Server) putOffsite(w http.ResponseWriter, r *http.Request) {
	var in OffsiteSettings
	if !readJSON(w, r, &in) {
		return
	}
	err := s.st.update(func(st *State) error {
		in.keepKeys(st.Backup.Offsite)
		if err := in.check(); err != nil {
			return err
		}
		st.Backup.Offsite = in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.offsite.poke()
	w.WriteHeader(http.StatusNoContent)
}

// testOffsite tries the settings sent, saved or not: it writes, reads, lists and deletes a small object.
func (s *Server) testOffsite(w http.ResponseWriter, r *http.Request) {
	var in OffsiteSettings
	if !readJSON(w, r, &in) {
		return
	}
	in.keepKeys(s.backupSettings().Offsite)
	in.Enabled = true // so check asks for everything a connection needs
	if err := in.check(); err != nil {
		httpError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := newS3Client(in.objectStore()).test(ctx, in.Prefix); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// importOffsite downloads a copy from the bucket into a new local backup, which can then be restored.
func (s *Server) importOffsite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Passphrase string `json:"passphrase"` // for an encrypted copy; "" tries the saved one
	}
	if r.ContentLength != 0 && !readJSON(w, r, &in) {
		return
	}
	file := r.PathValue("file")
	if _, _, ok := offsiteName("", file); !ok {
		http.Error(w, "no such off-site backup", http.StatusNotFound)
		return
	}
	o := s.backupSettings().Offsite
	if !o.configured() {
		http.Error(w, "no off-site bucket is set up", http.StatusBadRequest)
		return
	}
	resp, err := o.client().send(r.Context(), "GET", o.Prefix+file, nil, nil)
	if errors.Is(err, errNoObject) {
		http.Error(w, "no such off-site backup", http.StatusNotFound)
		return
	} else if err != nil {
		http.Error(w, "the bucket: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	b, err := s.importArchive(resp.Body, in.Passphrase, "offsite")
	if err != nil {
		importError(w, err)
		return
	}
	writeJSON(w, b)
}
