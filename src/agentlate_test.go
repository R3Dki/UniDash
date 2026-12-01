package unidash

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestAgentLateMessages: a message an agent printed while it couldn't reach the server, sent as printed 30 s ago, is
// saved at that time and reaches viewers with that time as its ts; one that says it's from later is now, and one older
// than lateMax is dropped.
func TestAgentLateMessages(t *testing.T) {
	s := newTestServer(t)
	s.openLogDB()
	defer s.closeLogDB()
	define(t, s, "pc", Manifest{Table: Columns{"v": "int"}})
	f := s.hub.ensure("desk/pc", "pc", false)
	f.setKeep(10)
	c := &agentConn{name: "desk", feeds: map[string]*feed{"pc": f}, mods: map[string]*Manifest{"pc": {}}}
	before := time.Now()
	for _, line := range []string{
		`pc@30000` + "\t" + `{"v":1}`,
		`pc@-5000` + "\t" + `{"v":2}`,
		`pc@` + strconv.FormatInt(lateMax.Milliseconds()+1, 10) + "\t" + `{"v":3}`,
		`pc` + "\t" + `{"v":4}`,
		`pc@30000` + "\t" + `{"v":5,"time":"x"}`,
	} {
		s.ingest(c, []byte(line))
	}
	s.hub.db.Load().flush()
	ago := func(v int) time.Duration {
		return before.Sub(time.Unix(0, count(t, s, "SELECT t FROM pc WHERE v = ?", v)))
	}
	if d := ago(1); d < 29*time.Second || d > 31*time.Second {
		t.Errorf("sent as 30 s ago, saved %s before", d)
	}
	if d2, d4 := ago(2), ago(4); d2 > 0 || d4 > 0 {
		t.Errorf("from the future and on time: saved %s and %s before it came", d2, d4)
	}
	if n := count(t, s, "SELECT count(*) FROM pc"); n != 4 {
		t.Errorf("%d rows, want 4: the one past lateMax dropped", n)
	}
	msgs := strings.Split(kept(s, "desk/pc"), " ")
	var first struct{ TS time.Time }
	if len(msgs) != 4 || json.Unmarshal([]byte(msgs[0]), &first) != nil || before.Sub(first.TS) < 29*time.Second || before.Sub(first.TS) > 31*time.Second {
		t.Fatalf("viewers get the late one with its time: %q", msgs)
	}
	if msgs[1] != `{"v":2}` || msgs[2] != `{"v":4}` || msgs[3] != `{"v":5,"time":"x"}` {
		t.Errorf("only late ones without a time of their own get a ts: %q", msgs[1:])
	}
}

// TestAgentStamps: a message printed while the agent can't reach the server goes to a server that takes stamps as
// printed so long ago, by the agent's monotonic clock, and to one that doesn't without; others go as they are.
func TestAgentStamps(t *testing.T) {
	a := newAgent(t.Context(), "http://127.0.0.1:1", "x", nil)
	late := frame(a.tag("pc"), []byte(`{"v":1}`))
	a.online.Store(true)
	now := frame(a.tag("pc"), []byte(`{"v":2}`))
	time.Sleep(50 * time.Millisecond)
	var b bytes.Buffer
	w := bufio.NewWriter(&b)
	a.stamps.Store(true)
	a.put(w, late)
	a.put(w, now)
	a.stamps.Store(false)
	a.put(w, late)
	a.put(w, frame("!pc", []byte(`"broke"`)))
	w.Flush()
	lines := strings.Split(b.String(), "\n")
	tag, _, _ := strings.Cut(lines[0], "\t")
	ms, err := strconv.Atoi(strings.TrimPrefix(tag, "pc@"))
	if err != nil || ms < 50 || ms > 5000 || lines[1] != "pc\t{\"v\":2}" || lines[2] != "pc\t{\"v\":1}" || lines[3] != "!pc\t\"broke\"" {
		t.Errorf("frames: %q", lines)
	}
	if q := a.queued.Load(); q != -int64(len(late)*2+len(now)+len(`!pc`+"\t"+`"broke"`+"\n")) {
		t.Errorf("put counts what leaves the queue: %d", q) // nothing went in through send here
	}
	for setup, want := range map[string]bool{`{"agent":{}}`: false, `{"agent":{},"stamps":true}`: true} {
		var c agentCommand
		json.Unmarshal([]byte(setup), &c)
		a.handle(c)
		if a.stamps.Load() != want {
			t.Errorf("after the setup %s, stamps is %v", setup, !want) // an older server's setup has no stamps
		}
	}
}

// TestAgentLateEndToEnd: an agent that starts while the server is down sends what its module printed meanwhile once
// the server is up, and the server saves each at the time it was printed, not when it came.
func TestAgentLateEndToEnd(t *testing.T) {
	t.Setenv("STATE_DIRECTORY", t.TempDir())
	g := newRig(t, nil)
	mods := t.TempDir()
	os.MkdirAll(filepath.Join(mods, "clock"), 0o755)
	os.WriteFile(filepath.Join(mods, "clock", "module.json"), []byte(`{"name":"Clock","table":{"ms":"int"}}`), 0o644)
	os.WriteFile(filepath.Join(mods, "clock", "run"), []byte("#!/bin/sh\nwhile :; do echo \"{\\\"ms\\\":$(date +%s%3N)}\"; sleep 0.05; done\n"), 0o755)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	a := newAgent(g.ctx, "http://"+addr, "pc-token", loadModules(mods))
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		a.run()
	}()
	time.Sleep(300 * time.Millisecond) // the module prints while nothing listens; the agent tries again after a second
	if ln, err = net.Listen("tcp", addr); err != nil {
		t.Skipf("can't listen on %s again: %v", addr, err)
	}
	srv := &http.Server{Handler: g.s.handler()}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	waitFor(t, a.online.Load)
	back := time.Now().UnixMilli()
	db := g.s.hub.db.Load()
	waitFor(t, func() bool { db.flush(); return count(t, g.s, "SELECT count(*) FROM clock WHERE ms > ?", back) > 0 })
	if n := count(t, g.s, "SELECT count(*) FROM clock WHERE ms < ?", back-500); n == 0 {
		t.Fatal("nothing printed while the server was down was saved")
	}
	if n := count(t, g.s, "SELECT count(*) FROM clock WHERE abs(t / 1000000 - ms) > 300"); n > 0 {
		t.Errorf("%d rows saved more than 300 ms from when they were printed", n)
	}
}

// TestAgentQueueBytes: past agentQueueBytes waiting for the upload, modules wait until some of it is sent.
func TestAgentQueueBytes(t *testing.T) {
	a := newAgent(t.Context(), "http://127.0.0.1:1", "x", nil)
	big := frame("pc", bytes.Repeat([]byte("x"), agentQueueBytes*2/3))
	a.send(t.Context(), big)
	sent := make(chan struct{})
	go func() {
		a.send(t.Context(), big)
		close(sent)
	}()
	select {
	case <-sent:
		t.Fatal("a frame past the byte limit was queued")
	case <-time.After(200 * time.Millisecond):
	}
	a.put(bufio.NewWriter(&bytes.Buffer{}), <-a.out)
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("it still waits once there's room")
	}
	if q := a.queued.Load(); q != int64(len(big)) {
		t.Errorf("queued %d bytes, want %d", q, len(big))
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	a.send(ctx, big) // a module that stops while waiting doesn't stay stuck
	if q := a.queued.Load(); q != int64(len(big)) {
		t.Errorf("a frame given up counts: %d", q)
	}
}
