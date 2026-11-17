package unidash

// Tests against a real S3-compatible server. They run only when UNIDASH_TEST_S3 is set:
//
//	UNIDASH_TEST_S3         the endpoint, like http://127.0.0.1:3900
//	UNIDASH_TEST_S3_KEY     the access key
//	UNIDASH_TEST_S3_SECRET  the secret key
//	UNIDASH_TEST_S3_BUCKET  the bucket (default unidash)
//	UNIDASH_TEST_S3_REGION  its region (default garage)
//	UNIDASH_TEST_S3_VHOST   optional: the domain it serves buckets under as virtual hosts, like s3.garage.localhost
//
// test/s3.sh starts Garage in Docker with these set, runs the tests and removes the container. Each test keeps its
// objects under a prefix of its own and deletes them after. With UNIDASH_TEST_S3 set, the tests built on newTestS3
// (object storage on one instance, shared storage in a cluster) use the real server too.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// realS3 returns settings for the real server, with a prefix of the test's own, or skips the test without one.
func realS3(t *testing.T) ObjectStoreSettings {
	t.Helper()
	ep := os.Getenv("UNIDASH_TEST_S3")
	if ep == "" {
		t.Skip("set UNIDASH_TEST_S3 and its key variables to test against a real S3-compatible server")
	}
	o := defaultObjectStore
	o.Enabled, o.Endpoint, o.PathStyle = true, ep, true
	o.Bucket = cmp.Or(os.Getenv("UNIDASH_TEST_S3_BUCKET"), "unidash")
	o.Region = cmp.Or(os.Getenv("UNIDASH_TEST_S3_REGION"), "garage")
	o.AccessKey, o.SecretKey = os.Getenv("UNIDASH_TEST_S3_KEY"), os.Getenv("UNIDASH_TEST_S3_SECRET")
	o.Prefix = "test-" + strings.ToLower(rand.Text()[:10]) + "/"
	if err := o.check(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c := newS3Client(o)
		keys, err := c.list(context.Background(), o.Prefix, 1<<20)
		for _, k := range keys {
			if err == nil {
				err = c.del(context.Background(), k)
			}
		}
		if err != nil {
			t.Errorf("cleaning up: %v", err)
		}
	})
	return o
}

// newTestS3 is newFakeS3, or with UNIDASH_TEST_S3 set, a proxy that passes requests on to the real server unchanged
// (signed for the proxy's address, which the server checks as it would its own) and fails them while fail is set.
func newTestS3(t *testing.T) *fakeS3 {
	t.Helper()
	if os.Getenv("UNIDASH_TEST_S3") == "" {
		return newFakeS3(t)
	}
	set := realS3(t)
	u, _ := url.Parse(set.Endpoint)
	f := &fakeS3{real: &set, proxy: httputil.NewSingleHostReverseProxy(u)}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func TestRealS3Client(t *testing.T) {
	set := realS3(t)
	ctx := t.Context()
	c := newS3Client(set)
	p := set.Prefix
	if err := c.test(ctx, p); err != nil {
		t.Fatal(err)
	}

	// Keys with characters that need escaping, each written, checked, listed, read and deleted.
	for _, k := range []string{"a/b/c", "with space", "plus+sign", "ünïcödé/日本語", "100%", "q?x=1&y=2#frag", "semi;colon:at@dollar$",
		"quote'bang!(paren)*star,comma", "tilde~under_dash-dot.", "a//double", "trailing/", "eq=amp&"} {
		key, data := p+"odd/"+k, []byte("data of "+k)
		if err := c.put(ctx, key, data); err != nil {
			t.Errorf("%q: put: %v", k, err)
			continue
		}
		if n, err := c.head(ctx, key); err != nil || n != int64(len(data)) {
			t.Errorf("%q: head %d %v", k, n, err)
		}
		if got, err := c.get(ctx, key); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%q: get %q %v", k, got, err)
		}
		if keys, err := c.list(ctx, key, 10); err != nil || len(keys) == 0 || keys[0] != key {
			t.Errorf("%q: listed %q %v", k, keys, err)
		}
		if err := c.del(ctx, key); err != nil {
			t.Errorf("%q: delete: %v", k, err)
		}
		if _, err := c.get(ctx, key); err != errNoObject {
			t.Errorf("%q: after the delete: %v", k, err)
		}
	}

	// Missing objects.
	if _, err := c.get(ctx, p+"nothing"); err != errNoObject {
		t.Errorf("get of a missing object: %v", err)
	}
	if _, err := c.head(ctx, p+"nothing"); err != errNoObject {
		t.Errorf("head of a missing object: %v", err)
	}
	if err := c.del(ctx, p+"nothing"); err != nil {
		t.Errorf("deleting a missing object: %v", err)
	}

	// More objects than a page of a listing holds (1000).
	const many = 1005
	var wg sync.WaitGroup
	errs := make(chan error, many)
	sem := make(chan struct{}, 16)
	for i := range many {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := c.put(ctx, fmt.Sprintf("%smany/%05d", p, i), []byte{byte(i)}); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	for _, max := range []int{many + 100, 1002, 1000, 10} {
		keys, err := c.list(ctx, p+"many/", max)
		want := min(max, many)
		if err != nil || len(keys) != want || keys[0] != p+"many/00000" || keys[want-1] != fmt.Sprintf("%smany/%05d", p, want-1) {
			t.Errorf("listing up to %d: %d keys, %v", max, len(keys), err)
		}
	}

	// A large object, in one PUT.
	big := make([]byte, 24<<20)
	rand.Read(big)
	if err := c.put(ctx, p+"big", big); err != nil {
		t.Fatalf("a large object: %v", err)
	}
	if got, err := c.get(ctx, p+"big"); err != nil || !bytes.Equal(got, big) {
		t.Errorf("a large object read back: %d bytes, %v", len(got), err)
	}

	// Virtual-host style, with the bucket's name in the host.
	if vhost := os.Getenv("UNIDASH_TEST_S3_VHOST"); vhost != "" {
		u, _ := url.Parse(set.Endpoint)
		v := set
		v.PathStyle, v.Endpoint = false, u.Scheme+"://"+vhost+":"+u.Port()
		vc := newS3Client(v)
		vc.http.Transport = &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, u.Host)
		}}
		if err := vc.test(ctx, p); err != nil {
			t.Errorf("virtual-host style: %v", err)
		}
	}
}

// TestRealS3Errors checks the settings' Test connection says what's wrong in plain words, and what a clock that's
// off does. The client doesn't correct for one: the bucket's own limit applies (AWS: 15 minutes; Garage refuses only
// requests dated over a day back).
// TestRealS3HTTPS reaches the bucket over HTTPS, through a TLS proxy with a certificate of its own in front of it.
func TestRealS3HTTPS(t *testing.T) {
	set := realS3(t)
	u, _ := url.Parse(set.Endpoint)
	srv := httptest.NewTLSServer(httputil.NewSingleHostReverseProxy(u))
	t.Cleanup(srv.Close)
	o := set
	o.Endpoint = srv.URL
	ctx := t.Context()
	c := newS3Client(o)
	if err := c.test(ctx, o.Prefix); err == nil || !strings.Contains(err.Error(), "isn't trusted") {
		t.Errorf("a certificate from no known CA: %v", err)
	}
	c.http.Transport = srv.Client().Transport // trusts the proxy's certificate, as SSL_CERT_FILE would
	if err := c.test(ctx, o.Prefix); err != nil {
		t.Fatal(err)
	}
	key := o.Prefix + "over https/ünï+x"
	if err := c.put(ctx, key, []byte("data")); err != nil {
		t.Fatal(err)
	}
	if got, err := c.get(ctx, key); err != nil || string(got) != "data" {
		t.Errorf("get %q %v", got, err)
	}
	if keys, err := c.list(ctx, o.Prefix+"over", 10); err != nil || len(keys) != 1 || keys[0] != key {
		t.Errorf("listed %q %v", keys, err)
	}
	if err := c.del(ctx, key); err != nil {
		t.Error(err)
	}
}

func TestRealS3Errors(t *testing.T) {
	set := realS3(t)
	s := newLogTestServer(t, t.TempDir())
	defer s.closeLogDB()
	defer s.closeLogStore()
	try := func(o ObjectStoreSettings) (int, string) {
		b, _ := json.Marshal(o)
		w := httptest.NewRecorder()
		s.testObjectStore(w, httptest.NewRequest("POST", "/", bytes.NewReader(b)))
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	if code, body := try(set); code != http.StatusNoContent {
		t.Fatalf("the right settings: %d %s", code, body)
	}
	u, _ := url.Parse(set.Endpoint)
	for _, c := range []struct {
		name, want string // want: in the answer
		change     func(*ObjectStoreSettings)
	}{
		{"a wrong secret key", "wrong", func(o *ObjectStoreSettings) { o.SecretKey = "x" + o.SecretKey[1:] }},
		{"an unknown access key", "wrong", func(o *ObjectStoreSettings) { o.AccessKey = "GK000000000000000000000000" }},
		{"a wrong region", "the region is wrong", func(o *ObjectStoreSettings) { o.Region = "eu-west-1" }},
		{"the default region", "the region is wrong", func(o *ObjectStoreSettings) { o.Region = "" }},
		{"a missing bucket", "there's no bucket of that name", func(o *ObjectStoreSettings) { o.Bucket = "no-such-bucket-here" }},
		{"nothing listening", "connection refused", func(o *ObjectStoreSettings) { o.Endpoint = "http://127.0.0.1:1" }},
		{"https to an http port", "HTTPS", func(o *ObjectStoreSettings) { o.Endpoint = "https://" + u.Host }},
		{"virtual-host style with an IP address", "", func(o *ObjectStoreSettings) { o.PathStyle = false }},
		{"a trailing slash", "", func(o *ObjectStoreSettings) { o.Endpoint += "/" }},
	} {
		o := set
		c.change(&o)
		code, body := try(o)
		t.Logf("%s: %d %s", c.name, code, body)
		if c.want == "" && code != http.StatusNoContent || c.want != "" && (code != http.StatusBadGateway || !strings.HasPrefix(body, "writing a test object: ") || !strings.Contains(body, c.want)) {
			t.Errorf("%s: %d %s", c.name, code, body)
		}
	}
	o := set
	o.Encryption = "AES256" // Garage ignores it; AWS keeps such objects encrypted
	code, body := try(o)
	t.Logf("server-side encryption: %d %s", code, body)

	// A clock off: a request dated two days back is refused everywhere; less is up to the bucket.
	ctx := t.Context()
	for _, d := range []time.Duration{-48 * time.Hour, -20 * time.Minute, 20 * time.Minute} {
		c := newS3Client(set)
		c.http.Transport = skewTransport{set, d}
		err := c.test(ctx, set.Prefix)
		t.Logf("a clock %v off: %v", d, err)
		if d == -48*time.Hour && err == nil {
			t.Error("a request dated two days back worked")
		}
	}
}

// skewTransport signs requests again as a client whose clock is off by d would.
type skewTransport struct {
	set ObjectStoreSettings
	d   time.Duration
}

func (s skewTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Del("Authorization")
	r.Header.Set("X-Amz-Date", time.Now().Add(s.d).UTC().Format(amzTime))
	signV4(r, r.Header.Get("X-Amz-Content-Sha256"), s.set.AccessKey, s.set.SecretKey, s.set.Region, "s3")
	return http.DefaultTransport.RoundTrip(r)
}
