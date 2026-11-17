package unidash

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAgentFailover(t *testing.T) {
	g := newRig(t, nil)
	old := failBackEvery
	failBackEvery = 50 * time.Millisecond
	t.Cleanup(func() { failBackEvery = old })

	lnA, _ := net.Listen("tcp", "127.0.0.1:0")
	addrA := lnA.Addr().String()
	first := &http.Server{Handler: g.s.handler()}
	go first.Serve(lnA)
	second := httptest.NewServer(g.s.handler())
	t.Cleanup(second.Close)

	a := newAgent(g.ctx, "http://"+addrA+", "+second.URL+"/", "pc-token", nil)
	if len(a.targets) != 2 {
		t.Fatalf("targets: %+v", a.targets)
	}
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		a.run()
	}()
	on := func(i int32, what string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if a.online.Load() && a.cur.Load() == i {
				return
			}
		}
		t.Fatalf("%s: online %v on address %d", what, a.online.Load(), a.cur.Load())
	}
	on(0, "the first address while it's up")
	first.Close()
	on(1, "the second address once the first is down")
	time.Sleep(200 * time.Millisecond) // a few checks of the first, which is still down
	if a.cur.Load() != 1 {
		t.Fatal("moved back to an address that's down")
	}
	lnA, err := net.Listen("tcp", addrA)
	if err != nil {
		t.Skipf("can't listen on %s again: %v", addrA, err)
	}
	again := &http.Server{Handler: g.s.handler()}
	go again.Serve(lnA)
	t.Cleanup(func() { again.Close() })
	on(0, "the first address again once it's back")
}
