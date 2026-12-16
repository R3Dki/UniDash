package unidash

import (
	"bufio"
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeVIP stands in for the helper's netlink part: it notes when its node had the address.
type fakeVIP struct {
	name      string
	log       *vipLog
	mu        sync.Mutex
	up        bool
	announced int
}

// vipLog keeps when each fake had the address, to check two never had it at once.
type vipLog struct {
	mu   sync.Mutex
	from map[string]time.Time // name → since when it has it
	had  [][3]any             // name, from, to
}

func (f *fakeVIP) String() string { return "192.0.2.50/24 test0" }
func (f *fakeVIP) add() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.up && f.log != nil {
		f.log.mu.Lock()
		f.log.from[f.name] = time.Now()
		f.log.mu.Unlock()
	}
	f.up = true
	return nil
}
func (f *fakeVIP) remove() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.up && f.log != nil {
		f.log.mu.Lock()
		f.log.had = append(f.log.had, [3]any{f.name, f.log.from[f.name], time.Now()})
		delete(f.log.from, f.name)
		f.log.mu.Unlock()
	}
	f.up = false
	return nil
}
func (f *fakeVIP) announce() {
	f.mu.Lock()
	f.announced++
	f.mu.Unlock()
}
func (f *fakeVIP) has() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.up
}

// overlaps says whether two names had the address at once, by the log.
func (l *vipLog) overlaps() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	had := append([][3]any(nil), l.had...)
	for n, t := range l.from {
		had = append(had, [3]any{n, t, time.Now()})
	}
	for i, a := range had {
		for _, b := range had[i+1:] {
			if a[0] != b[0] && a[1].(time.Time).Before(b[2].(time.Time)) && b[1].(time.Time).Before(a[2].(time.Time)) {
				return fmt.Sprintf("%s and %s both had the address", a[0], b[0])
			}
		}
	}
	return ""
}

// helperOn serves a fake helper on a socket in dir.
func helperOn(t *testing.T, f *fakeVIP) string {
	path := filepath.Join(t.TempDir(), "vip.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go serveVIPHelper(ln, f)
	return path
}

// TestVIPHelper: the helper holds the address only as long as the server said, takes it off when the connection
// goes or when told, and announces it when it puts it on.
func TestVIPHelper(t *testing.T) {
	f := &fakeVIP{}
	path := helperOn(t, f)
	dial := func() (net.Conn, *bufio.Reader) {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		return c, bufio.NewReader(c)
	}
	say := func(c net.Conn, rd *bufio.Reader, line string) string {
		fmt.Fprintf(c, "%s\n", line)
		s, err := rd.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(s)
	}

	c, rd := dial()
	if got := say(c, rd, "up 300"); got != "ok 192.0.2.50/24 test0" || !f.has() {
		t.Fatalf("up: %q, has %v", got, f.has())
	}
	say(c, rd, "up 300")
	if f.announced != 1 {
		t.Errorf("announced %d times, want once", f.announced)
	}
	waitForT(t, "the address to go when its time ran out", func() bool { return !f.has() })
	c.Close()

	c, rd = dial()
	say(c, rd, "up 10000")
	c.Close()
	waitForT(t, "the address to go with the connection", func() bool { return !f.has() })

	c, rd = dial()
	defer c.Close()
	say(c, rd, "up 10000")
	if got := say(c, rd, "down"); got != "ok 192.0.2.50/24 test0" || f.has() {
		t.Errorf("down: %q, has %v", got, f.has())
	}
	for _, bad := range []string{"up", "up -5", "add 10.0.0.1/8 eth9", "up 1000 10.0.0.1/8"} {
		if got := say(c, rd, bad); !strings.HasPrefix(got, "error ") || f.has() {
			t.Errorf("%q: %q, has %v", bad, got, f.has())
		}
	}
}

func TestVIPFirst(t *testing.T) {
	ms := []member{{Name: "a"}, {Name: "b", Vip: "10.0.0.5/24"}, {Name: "c", Vip: "10.0.0.5/24"}, {Name: "d", Vip: "10.0.0.6/24"}}
	if got := vipFirst(ms, "10.0.0.5/24").Name; got != "b" {
		t.Errorf("first choice %q, want b", got)
	}
	if got := vipFirst(ms, "10.0.0.7/24").Name; got != "" {
		t.Errorf("first choice %q for an address nobody stands for", got)
	}
	if _, err := parseVIP("10.0.0.5"); err == nil {
		t.Error("-vip without a prefix length was taken")
	}
	if p, err := parseVIP("::ffff:10.0.0.5/24"); err != nil || p.String() != "10.0.0.5/24" {
		t.Errorf("parseVIP: %v %v", p, err)
	}
}

// TestVIPElection: the live instance with the lowest name holds the address; it moves when the holder loses the
// database, never to two at once; a drained instance hands it over at once; one that comes back gets it once it has
// been up a while; and one whose helper fails doesn't stand for it.
func TestVIPElection(t *testing.T) {
	u := pgURL(t)
	fastGossip(t)
	oldFor, oldEvery, oldTick, oldMargin, oldSettle := vipLeaseFor, vipLeaseEvery, vipEvery, vipMargin, settleFor
	vipLeaseFor, vipLeaseEvery, vipEvery, vipMargin, settleFor = 900*time.Millisecond, 300*time.Millisecond, 50*time.Millisecond, 300*time.Millisecond, time.Second
	t.Cleanup(func() {
		vipLeaseFor, vipLeaseEvery, vipEvery, vipMargin, settleFor = oldFor, oldEvery, oldTick, oldMargin, oldSettle
	})
	open := func() *sql.DB {
		db, err := sql.Open("pgx", u)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	vl := &vipLog{from: map[string]time.Time{}}
	fakes := map[string]*fakeVIP{}
	nodes := map[string]*node{}
	var peers []string
	start := func(name string, broken bool) *node {
		n := newNode(t, name, nodeOpts{roles: "web", pg: open(), peers: peers})
		peers = append(peers, n.host())
		f := &fakeVIP{name: name, log: vl}
		sock := filepath.Join(t.TempDir(), "none.sock")
		if !broken {
			sock = helperOn(t, f)
		}
		if err := n.s.cluster.startVIP("192.0.2.50/24", sock, ""); err != nil {
			t.Fatal(err)
		}
		fakes[name], nodes[name] = f, n
		return n
	}
	holder := func() string {
		var h []string
		for n, f := range fakes {
			if f.has() {
				h = append(h, n)
			}
		}
		return strings.Join(h, ",")
	}
	a, b := start("a", false), start("b", false)
	start("c", false)
	waitForT(t, "a, the lowest name, to hold the address", func() bool { return holder() == "a" })
	if fakes["a"].announced != 1 {
		t.Errorf("a announced the address %d times", fakes["a"].announced)
	}
	waitForT(t, "b to say a holds the address", func() bool {
		code, body := b.get(t, "/api/cluster/status", map[string]string{"Cookie": "session=sess"})
		return code == http.StatusOK && strings.Contains(body, `"vip":{"address":"192.0.2.50/24","holder":"a","on":"test0"`)
	})

	// a loses the database: it gives the address up before b, next in line, can take the lease.
	a.s.pg.Close()
	waitForT(t, "b to take the address", func() bool { return holder() == "b" })
	if o := vl.overlaps(); o != "" {
		t.Error(o)
	}
	a.stop()

	// b drains: c takes the address at once, without waiting for b's lease to run out.
	time.Sleep(2 * vipLeaseEvery)
	drained := time.Now()
	b.s.drainNow(0)
	waitForT(t, "c to take the address from the drained b", func() bool { return holder() == "c" })
	if d := time.Since(drained); d >= vipLeaseFor {
		t.Errorf("c took the address %s after b drained", d)
	}

	// a0, whose helper isn't there, stands down; a1 comes and gets the address once it has been up settleFor.
	start("a0", true)
	a1 := start("a1", false)
	came := time.Now()
	waitForT(t, "a1 to get the address", func() bool { return holder() == "a1" })
	if d := time.Since(came); d < settleFor {
		t.Errorf("a1 got the address %s after it came, before it had been up %s", d, settleFor)
	}
	time.Sleep(3 * vipLeaseFor)
	if h := holder(); h != "a1" {
		t.Errorf("the address moved on to %q", h)
	}
	if o := vl.overlaps(); o != "" {
		t.Error(o)
	}
	for _, m := range a1.s.cluster.list() {
		if m.Name == "a0" && m.Vip != "" {
			t.Error("a0 stands for the address without a helper")
		}
	}
}
