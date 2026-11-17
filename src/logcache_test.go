package unidash

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// cacheRig is queryRig with three days of journal lines, one every 7 minutes from two units, and
// a user bob who may see the logs module.
func cacheRig(t *testing.T) (*Server, func(path, session string) (int, string), int64) {
	s, get := queryRig(t)
	s.st.update(func(st *State) error {
		st.Users["bob"] = &User{Modules: []string{"logs"}}
		st.Logins[hashToken("bob")] = &Login{User: "bob"}
		return nil
	})
	f := s.hub.ensure("desk/logs", "logs", false)
	now := time.Now().Unix()
	start := now - 3*86400
	for i := int64(0); start+i*420 < now-3600; i++ {
		s.hub.publish(f, journal(start+i*420, "6", []string{"a.service", "b.service"}[i%2], fmt.Sprint("line ", i)))
	}
	ls := s.hub.logs.Load()
	ls.sync()
	ls.flushDue(true)
	return s, get, now
}

func setQueryRules(s *Server, split int64, cache int64) {
	r := *s.rule()
	r.QuerySplit, r.QueryParallel, r.QueryCache = split, 3, cache
	s.rules.Store(&r)
}

func TestQuerySplitSameResult(t *testing.T) {
	t.Parallel()
	s, _, now := cacheRig(t)
	ls := s.hub.logs.Load()
	from, to := (now-3*86400)*1e9, now*1e9
	run := func(split int64, q string, step int64, limit int, forward bool) string {
		t.Helper()
		setQueryRules(s, split, 0)
		e, err := parseLogQL(q)
		if err != nil {
			t.Fatal(err)
		}
		rq := &runQuery{ls: ls, see: s.visibleStreams(nil), history: s.historyLines(nil), from: from, to: to, step: step, limit: limit, forward: forward}
		res, err := rq.run(context.Background(), e)
		if err != nil {
			t.Fatalf("%s (split %d): %v", q, split, err)
		}
		res.Stats = queryStats{}
		b, _ := json.Marshal(res)
		return string(b)
	}
	for _, c := range []struct {
		q       string
		step    int64
		limit   int
		forward bool
	}{
		{`{feed="desk/logs"}`, 0, 50, false},
		{`{feed="desk/logs"}`, 0, 50, true},
		{`{feed="desk/logs"}`, 0, 5000, false},
		{`{feed="desk/logs"} |= "line 1"`, 0, 100, false},
		{`{feed="desk/logs"} | line_format "{{.unit}}: {{__line__}}"`, 0, 300, true},
		{`sum by (unit) (count_over_time({feed="desk/logs"}[30m]))`, 600e9, 0, false},
		{`rate({feed="desk/logs"}[2h])`, 900e9, 0, false},
		{`topk(1, sum by (unit) (count_over_time({feed="desk/logs"}[1h])))`, 1800e9, 0, false},
		{`count_over_time({feed="desk/logs"}[30m]) > 2`, 300e9, 0, false},
		{`sort_desc(sum by (unit) (count_over_time({feed="desk/logs"}[1h])))`, 3600e9, 0, false},
	} {
		whole, split := run(0, c.q, c.step, c.limit, c.forward), run(3600, c.q, c.step, c.limit, c.forward)
		if whole != split || len(whole) < 100 {
			t.Errorf("%s: split differs or is empty:\n%.300s\n%.300s", c.q, whole, split)
		}
	}
}

func TestQueryCache(t *testing.T) { testQueryCache(t, "") }

// testQueryCache runs queries through the results cache, in memory or at cacheURL.
func testQueryCache(t *testing.T, cacheURL string) {
	s, get, now := cacheRig(t)
	setQueryRules(s, 3600, 1<<20)
	r := *s.rule()
	r.QueryCacheURL = cacheURL
	s.rules.Store(&r)
	q := "/api/query?" + url.Values{"q": {`sum(count_over_time({feed="desk/logs"}[1h]))`},
		"from": {fmt.Sprint(now - 3*86400)}, "to": {fmt.Sprint(now)}, "step": {"3600"}}.Encode()
	type answer struct {
		Series []metricSeries
		Stats  queryStats
	}
	ask := func(session string) (total float64, cached int) {
		t.Helper()
		code, body := get(q, session)
		var a answer
		if code != 200 || json.Unmarshal([]byte(body), &a) != nil {
			t.Fatalf("%s: %d %s", session, code, body)
		}
		for _, sr := range a.Series {
			for _, p := range sr.Points {
				total += p.V
			}
		}
		return total, a.Stats.Cached
	}
	lines, cached := ask("sess")
	if lines == 0 || cached != 0 {
		t.Fatalf("first run: %v lines, %d parts cached", lines, cached)
	}
	if again, cached := ask("sess"); again != lines || cached < 60 {
		t.Fatalf("second run should come from the cache: %v lines, %d parts cached", again, cached)
	}
	if n, cached := ask("ann"); n != 0 || cached != 0 {
		t.Errorf("ann may not see the logs, cached or not: %v lines, %d cached", n, cached)
	}
	if n, cached := ask("bob"); n != lines || cached != 0 {
		t.Errorf("bob sees the same streams, but has his own entries: %v lines, %d cached", n, cached)
	}

	// a line arriving late, two days back
	s.hub.publish(s.hub.ensure("desk/logs", "logs", false), journal(now-2*86400+5, "6", "a.service", "late"))
	s.hub.logs.Load().sync()
	if n, _ := ask("sess"); n != lines+1 {
		t.Errorf("a late line should show: %v lines, want %v", n, lines+1)
	}

	// a delete
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	body := fmt.Sprintf(`{"query":"{feed=\"desk/logs\"} |= \"late\"","from":%d,"to":%d}`, now-3*86400, now)
	req, _ := http.NewRequest("POST", ts.URL+"/api/query/delete", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("delete: %v %v", resp, err)
	}
	if n, _ := ask("sess"); n != lines {
		t.Errorf("a delete should show: %v lines, want %v", n, lines)
	}

	// retention: keep half an hour, which removes the chunks
	ls := s.hub.logs.Load()
	ls.flushDue(true)
	keep := func(string, string) int64 { return 1800 }
	if err := ls.retain(now, keep); err != nil {
		t.Fatal(err)
	}
	ls.cacheRetained(now, keep)
	if n, _ := ask("sess"); n != 0 {
		t.Errorf("retention should show: %v lines of %v left", n, lines)
	}
}

func TestCacheLRU(t *testing.T) {
	c := &queryCache{store: &lruCache{max: 4000, ll: list.New(), items: map[string]*list.Element{}}, marks: map[string]map[[2]int64]*cacheMark{}}
	series := []metricSeries{{Labels: map[string]string{"a": "b"}, Points: []metricPoint{{1, 2}}}}
	for i := range 50 {
		c.set(fmt.Sprint(i), &cacheEntry{At: time.Now().UnixNano(), Lo: 0, Hi: 10, Feeds: []string{"x/y"}, Series: series})
	}
	if _, ok := c.get("0"); ok {
		t.Error("the oldest should be gone")
	}
	if s, ok := c.get("49"); !ok || s[0].Points[0].V != 2 {
		t.Error("the newest should be there")
	}
	c.mark("other/feed", 0, 100)
	if _, ok := c.get("49"); !ok {
		t.Error("a mark on a feed it didn't read shouldn't touch it")
	}
	c.mark("x/y", 5, 6)
	if _, ok := c.get("49"); ok {
		t.Error("a mark on its feed and times should")
	}
}

// fakeCache serves just enough of Redis's or memcached's protocol to keep values in a map.
func fakeCache(t *testing.T, redis bool) (addr string, cmds *[]string) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	t.Cleanup(func() { ln.Close() })
	vals, seen := map[string]string{}, &[]string{}
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					line, err := cacheLine(r)
					if err != nil {
						return
					}
					mu.Lock()
					if redis { // *n then n bulk strings
						n, _ := strconv.Atoi(line[1:])
						var args []string
						for range n {
							l, _ := cacheLine(r)
							size, _ := strconv.Atoi(l[1:])
							b := make([]byte, size+2)
							io.ReadFull(r, b)
							args = append(args, string(b[:size]))
						}
						*seen = append(*seen, args[0])
						switch v, ok := vals[args[len(args)-1]]; {
						case args[0] == "GET" && ok:
							fmt.Fprintf(c, "$%d\r\n%s\r\n", len(v), v)
						case args[0] == "GET":
							io.WriteString(c, "$-1\r\n")
						case args[0] == "SET":
							vals[args[1]] = args[2]
							io.WriteString(c, "+OK\r\n")
						default:
							io.WriteString(c, "+OK\r\n")
						}
					} else {
						f := strings.Fields(line)
						*seen = append(*seen, f[0])
						if f[0] == "set" {
							size, _ := strconv.Atoi(f[4])
							b := make([]byte, size+2)
							io.ReadFull(r, b)
							vals[f[1]] = string(b[:size])
							io.WriteString(c, "STORED\r\n")
						} else if v, ok := vals[f[1]]; ok {
							fmt.Fprintf(c, "VALUE %s 0 %d\r\n%s\r\nEND\r\n", f[1], len(v), v)
						} else {
							io.WriteString(c, "END\r\n")
						}
					}
					mu.Unlock()
				}
			}()
		}
	}()
	return ln.Addr().String(), seen
}

func TestRemoteCaches(t *testing.T) {
	val := "binary\r\n\x00value"
	for _, redis := range []bool{true, false} {
		addr, seen := fakeCache(t, redis)
		c := &remoteCache{addr: addr, redis: redis}
		if redis {
			c.login = [][]string{{"AUTH", "secret"}}
		}
		if _, ok := c.get("k"); ok {
			t.Errorf("redis %v: found a key never set", redis)
		}
		c.set("k", []byte(val))
		if got, ok := c.get("k"); !ok || string(got) != val {
			t.Errorf("redis %v: got %q %v", redis, got, ok)
		}
		if redis && (*seen)[0] != "AUTH" {
			t.Errorf("redis should log in first: %v", *seen)
		}
	}
	for raw, ok := range map[string]bool{"redis://h/3": true, "redis://h/": true, "redis://h/x": false, "redis://h/3/4": false, "memcached://h/1": false, "memcached://h": true,
		"rediss://h/2?ca=/c.pem": true, "memcacheds://a:b@h?ca=/c.pem": true, "redis://h?ca=/c.pem": false, "rediss://h?x=1": false,
		"memcached://a@h": false, "memcached://:b@h": false, "memcached://a:b@h": true, "redi://h": false} {
		if _, _, err := cacheAddr(raw); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
	down := &remoteCache{addr: "127.0.0.1:1", redis: true}
	if _, ok := down.get("k"); ok {
		t.Error("an unreachable cache is a miss")
	}
}

// ---- against real servers

// eachRealCache runs f against the Redis at UNIDASH_TEST_REDIS and the memcached at
// UNIDASH_TEST_MEMCACHED (host:port), skipping those not set.
func eachRealCache(t *testing.T, f func(t *testing.T, scheme, addr string)) {
	for _, s := range [][2]string{{"redis", "UNIDASH_TEST_REDIS"}, {"memcached", "UNIDASH_TEST_MEMCACHED"}} {
		t.Run(s[0], func(t *testing.T) {
			addr := os.Getenv(s[1])
			if addr == "" {
				t.Skip(s[1] + " is not set")
			}
			f(t, s[0], addr)
		})
	}
}

// testKey is a key no other run of the tests uses, as the servers keep them.
func testKey(name string) string {
	return "unidash-test:" + strconv.FormatInt(time.Now().UnixNano(), 36) + ":" + name
}

// urlCache is the results cache the rules make for a QueryCacheURL.
func urlCache(t *testing.T, raw string) *queryCache {
	ls := &logStore{rules: &atomic.Pointer[Rules]{}}
	ls.rules.Store(&Rules{QueryCacheURL: raw})
	c := ls.cache()
	t.Cleanup(c.store.close)
	return c
}

// rawCommands sends command lines to a cache server on one connection, and returns the first line
// of each reply.
func rawCommands(t *testing.T, addr string, cmds ...string) []string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	r := bufio.NewReader(conn)
	var out []string
	for _, cmd := range cmds {
		io.WriteString(conn, cmd+"\r\n")
		line, err := cacheLine(r)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, line)
	}
	return out
}

// cacheProxy forwards connections to addr. cut drops them all and refuses new ones, as a server
// that went away; mend lets them in again.
func cacheProxy(t *testing.T, addr string) (at string, cut, mend func()) {
	var mu sync.Mutex
	var ln net.Listener
	var conns []net.Conn
	listen := func(at string) {
		l, err := net.Listen("tcp", at)
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		ln = l
		mu.Unlock()
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				s, err := net.Dial("tcp", addr)
				if err != nil {
					c.Close()
					continue
				}
				mu.Lock()
				conns = append(conns, c, s)
				mu.Unlock()
				go func() { io.Copy(s, c); s.Close() }()
				go func() { io.Copy(c, s); c.Close() }()
			}
		}()
	}
	listen("127.0.0.1:0")
	at = ln.Addr().String()
	cut = func() {
		mu.Lock()
		defer mu.Unlock()
		ln.Close()
		for _, c := range conns {
			c.Close()
		}
		conns = nil
	}
	t.Cleanup(cut)
	return at, cut, func() { listen(at) }
}

func TestCacheRealRoundTrip(t *testing.T) {
	eachRealCache(t, func(t *testing.T, scheme, addr string) {
		c := &remoteCache{addr: addr, redis: scheme == "redis"}
		defer c.close()
		if _, ok := c.get(testKey("never")); ok {
			t.Error("found a key never set")
		}
		var all []byte
		for i := range 256 {
			all = append(all, byte(i))
		}
		vals := map[string][]byte{
			"empty":  {},
			"binary": append([]byte("VALUE x 0 1\r\nEND\r\n$-1\r\n+OK\r\n"), all...),
			"big":    bytes.Repeat([]byte("x"), 1<<20-512), // as big as memcached takes, with the key and its header
		}
		keys := map[string]string{}
		for name, v := range vals {
			keys[name] = testKey(name)
			c.set(keys[name], v)
		}
		for name, v := range vals {
			if got, ok := c.get(keys[name]); !ok || !bytes.Equal(got, v) {
				t.Errorf("%s: got %d bytes %v, want %d", name, len(got), ok, len(v))
			}
		}
		c.set(keys["binary"], []byte("new"))
		if got, _ := c.get(keys["binary"]); string(got) != "new" {
			t.Errorf("overwritten: got %q", got)
		}
		if scheme == "redis" {
			k := testKey("bin\x00ary key\r\n$3\r\n")
			c.set(k, []byte("v"))
			if got, _ := c.get(k); string(got) != "v" {
				t.Errorf("binary key: got %q", got)
			}
			if _, ok := c.get(k[:len(k)-1]); ok {
				t.Error("binary key: found one a byte shorter")
			}
		}

		// over memcached's 1 MB items: it keeps nothing, and the connection goes on
		huge := testKey("huge")
		c.set(huge, bytes.Repeat([]byte("y"), 2<<20))
		got, ok := c.get(huge)
		if scheme == "redis" && len(got) != 2<<20 || scheme == "memcached" && ok {
			t.Errorf("2 MB: got %d bytes %v", len(got), ok)
		}
		if _, ok := c.get(keys["empty"]); !ok || !c.failed.IsZero() {
			t.Errorf("the connection should go on after a value too big: %v, failed at %v", ok, c.failed)
		}
	})
}

func TestCacheRealEntries(t *testing.T) {
	eachRealCache(t, func(t *testing.T, scheme, addr string) {
		c := urlCache(t, scheme+"://"+addr)
		now := time.Now().UnixNano()
		entry := func(at int64, v float64) *cacheEntry {
			return &cacheEntry{At: at, Hi: 10, Series: []metricSeries{{Labels: map[string]string{"k": "a\x00b"}, Points: []metricPoint{{1, v}, {2, math.NaN()}}}}}
		}
		keys := []string{"a\x00b", "a\x00c", "a b\r\nset x 0 0 1\r\n", strings.Repeat("\xff", 1000), ""}
		for i, k := range keys {
			c.set(k, entry(now, float64(i)))
		}
		for i, k := range keys {
			if s, ok := c.get(k); !ok || s[0].Points[0].V != float64(i) || !math.IsNaN(s[0].Points[1].V) {
				t.Errorf("key %q: got %v %v", k, s, ok)
			}
		}
		if _, ok := c.get("a"); ok {
			t.Error("found a key never set")
		}

		// expiry: the server forgets entries after cacheTTL, and one older than that is a miss anyway
		cmd := "TTL " + c.name(keys[0])
		if scheme == "memcached" {
			cmd = "mg " + c.name(keys[0]) + " t"
		}
		line := rawCommands(t, addr, cmd)[0] // ":86400" or "HD t86400"
		if n, err := strconv.Atoi(line[strings.LastIndexAny(line, ":t")+1:]); err != nil || n < int(cacheTTL.Seconds())-60 || n > int(cacheTTL.Seconds()) {
			t.Errorf("the server should forget it in %v: %q", cacheTTL, line)
		}
		c.set("old", entry(now-int64(cacheTTL)-1e9, 1))
		if _, ok := c.get("old"); ok {
			t.Error("an entry older than cacheTTL is a miss")
		}
	})
}

func TestCacheRealRedisURL(t *testing.T) {
	addr := os.Getenv("UNIDASH_TEST_REDIS")
	if addr == "" {
		t.Skip("UNIDASH_TEST_REDIS is not set")
	}
	user := "unidash-test-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if r := rawCommands(t, addr, "ACL SETUSER "+user+" on >pw ~* +@all"); r[0] != "+OK" {
		t.Fatal(r)
	}
	t.Cleanup(func() { rawCommands(t, addr, "ACL DELUSER "+user) })
	e := &cacheEntry{At: time.Now().UnixNano(), Series: []metricSeries{{Points: []metricPoint{{1, 1}}}}}

	c := urlCache(t, "redis://"+user+":pw@"+addr+"/3")
	c.set("k", e)
	if _, ok := c.get("k"); !ok {
		t.Error("logged in, in db 3: should keep it")
	}
	if r := rawCommands(t, addr, "SELECT 3", "EXISTS "+c.name("k")); r[1] != ":1" {
		t.Errorf("should be in db 3: %v", r)
	}
	if r := rawCommands(t, addr, "EXISTS "+c.name("k")); r[0] != ":0" {
		t.Errorf("shouldn't be in db 0: %v", r)
	}

	// an error reply to SET (out of memory, a read-only replica, here no permission): nothing kept,
	// and the connection goes on
	rawCommands(t, addr, "ACL SETUSER "+user+" -set")
	c.set("k2", e)
	if _, ok := c.get("k"); !ok || !c.store.(*remoteCache).failed.IsZero() {
		t.Error("a SET refused should leave the connection working")
	}
	if _, ok := c.get("k2"); ok {
		t.Error("a SET refused shouldn't keep it")
	}

	wrong := urlCache(t, "redis://"+user+":wrong@"+addr)
	start := time.Now()
	wrong.set("k", e)
	if _, ok := wrong.get("k"); ok || time.Since(start) > time.Second {
		t.Errorf("a wrong password is a miss, at once: %v after %v", ok, time.Since(start))
	}
}

func TestCacheRealGoingAway(t *testing.T) {
	eachRealCache(t, func(t *testing.T, scheme, addr string) {
		at, cut, mend := cacheProxy(t, addr)
		c := &remoteCache{addr: at, redis: scheme == "redis"}
		defer c.close()
		k := testKey("k")
		c.set(k, []byte("v"))
		if _, ok := c.get(k); !ok {
			t.Fatal("not kept")
		}

		// a restart, or the server's idle timeout: the connection is gone, not the server
		cut()
		mend()
		if _, ok := c.get(k); !ok {
			t.Error("after a restart: should find it on a new connection")
		}

		// down: a miss, at once
		cut()
		start := time.Now()
		c.set(k, []byte("w"))
		if _, ok := c.get(k); ok || time.Since(start) > time.Second {
			t.Errorf("down: found %v after %v", ok, time.Since(start))
		}

		// back, once the wait after a failure is over
		mend()
		c.mu.Lock()
		c.failed = c.failed.Add(-time.Minute)
		c.mu.Unlock()
		if v, ok := c.get(k); !ok || string(v) != "v" {
			t.Errorf("back: got %q %v", v, ok)
		}

		// hung: takes the connection, never answers
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		hung := &remoteCache{addr: ln.Addr().String(), redis: c.redis}
		start = time.Now()
		hung.set(k, []byte("v"))
		if _, ok := hung.get(k); ok || time.Since(start) > 5*time.Second {
			t.Errorf("hung: found %v after %v", ok, time.Since(start))
		}
	})
}

func TestCacheRealConcurrent(t *testing.T) {
	eachRealCache(t, func(t *testing.T, scheme, addr string) {
		at, cut, mend := cacheProxy(t, addr)
		c := urlCache(t, scheme+"://"+at)
		rc := c.store.(*remoteCache)
		var wg sync.WaitGroup
		var hits atomic.Int64
		for g := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 100 {
					k, v := fmt.Sprint(g, " ", i), float64(g*1000+i)
					c.set(k, &cacheEntry{At: time.Now().UnixNano(), Series: []metricSeries{{Points: []metricPoint{{0, v}}}}})
					if s, ok := c.get(k); ok {
						hits.Add(1)
						if s[0].Points[0].V != v {
							t.Errorf("%s: got %v, another key's", k, s[0].Points[0].V)
						}
					}
					if g == 0 && i == 50 { // the server restarts between two exchanges
						rc.mu.Lock()
						cut()
						mend()
						rc.mu.Unlock()
					}
				}
			}()
		}
		wg.Wait()
		if hits.Load() != 800 {
			t.Errorf("%d of 800 found", hits.Load())
		}
	})
}

func TestCacheRealQuery(t *testing.T) {
	eachRealCache(t, func(t *testing.T, scheme, addr string) { testQueryCache(t, scheme+"://"+addr) })
}

// TestCacheRealTLS runs Redis and memcached with TLS and logins in containers (UNIDASH_TEST_DOCKER=1, with the
// redis:7-alpine and memcached images), and checks the cache URLs that reach them, and that the wrong ones miss.
func TestCacheRealTLS(t *testing.T) {
	if os.Getenv("UNIDASH_TEST_DOCKER") != "1" {
		t.Skip("UNIDASH_TEST_DOCKER is not set")
	}
	dir := t.TempDir()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := filepath.Join(dir, "cert.pem")
	if _, err := issueCert(ca, key, []string{"localhost"}, []net.IP{net.IPv4(127, 0, 0, 1)}); err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalECPrivateKey(key)
	cert, _ := os.ReadFile(ca)
	files := map[string]string{"cert.pem": string(cert), "key.pem": string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})),
		"auth": "ann:s3cret\n"}
	testContainer(t, "redis-tls", "redis:7-alpine", files, []string{"-p", "127.0.0.1:56380:6380"}, "redis-server", "--port", "0", "--tls-port", "6380",
		"--tls-cert-file", "/data/cert.pem", "--tls-key-file", "/data/key.pem", "--tls-ca-cert-file", "/data/cert.pem",
		"--tls-auth-clients", "no", "--requirepass", "s3cret")
	testContainer(t, "memcached-tls", "memcached", files, []string{"-p", "127.0.0.1:51212:11211"}, "memcached", "-Z",
		"-o", "ssl_chain_cert=/data/cert.pem,ssl_key=/data/key.pem", "-Y", "/data/auth")

	e := &cacheEntry{At: time.Now().UnixNano(), Series: []metricSeries{{Points: []metricPoint{{1, 1}}}}}
	for _, c := range []struct {
		url string
		ok  bool
	}{
		{"rediss://:s3cret@127.0.0.1:56380/2?ca=" + ca, true},
		{"memcacheds://ann:s3cret@127.0.0.1:51212?ca=" + ca, true},
		{"rediss://:wrong@127.0.0.1:56380?ca=" + ca, false},
		{"memcacheds://ann:wrong@127.0.0.1:51212?ca=" + ca, false},
		{"rediss://:s3cret@127.0.0.1:56380", false},      // its certificate isn't from a CA the system knows
		{"redis://:s3cret@127.0.0.1:56380", false},       // no TLS where it's wanted
		{"memcacheds://127.0.0.1:51212?ca=" + ca, false}, // no login
	} {
		var hit bool
		for range 50 { // the containers take a moment to start
			cc := urlCache(t, c.url)
			cc.set("k", e)
			if _, hit = cc.get("k"); hit || !c.ok {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if hit != c.ok {
			t.Errorf("%s: kept %v, want %v", c.url, hit, c.ok)
		}
	}
}

// testContainer starts image as unidash-test-<name>, with docker's own options (like -p) in opts and files copied
// to /data (bind mounts from temporary folders fail on Docker Desktop, which shares only some paths), and removes it
// when the test ends.
func testContainer(t *testing.T, name, image string, files map[string]string, opts []string, args ...string) {
	t.Helper()
	if exec.Command("docker", "image", "inspect", image).Run() != nil {
		t.Skipf("no local image %s", image)
	}
	dir := filepath.Join(t.TempDir(), "data")
	os.Mkdir(dir, 0o755)
	for f, body := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	name = "unidash-test-" + name
	exec.Command("docker", "rm", "-f", name).Run()
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("docker", "logs", "--tail", "60", name).CombinedOutput()
			t.Logf("%s:\n%s", name, out)
		}
		exec.Command("docker", "rm", "-f", name).Run()
	})
	for _, c := range [][]string{
		slices.Concat([]string{"create", "--rm", "--name", name, "--add-host=host.docker.internal:host-gateway"}, opts, []string{image}, args),
		{"cp", dir + "/.", name + ":/data"}, // its contents, also where the image has a /data already
		{"start", name},
	} {
		if out, err := exec.Command("docker", c...).CombinedOutput(); err != nil {
			t.Fatalf("docker %s: %v\n%s", c[0], err, out)
		}
	}
}
