package main

import (
	"bufio"
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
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

func TestQueryCache(t *testing.T) {
	s, get, now := cacheRig(t)
	setQueryRules(s, 3600, 1<<20)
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
			c.auth = []string{"AUTH", "secret"}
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
	down := &remoteCache{addr: "127.0.0.1:1", redis: true}
	if _, ok := down.get("k"); ok {
		t.Error("an unreachable cache is a miss")
	}
}
