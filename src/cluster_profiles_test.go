package unidash

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Profiles sent whole (Alloy's Go allocations) to UniDash's port: each organization's series have bases of their own.
func TestProfileBasesByOrg(t *testing.T) {
	t.Parallel()
	s, _ := orgsRig(t)
	baser := func(token string) profileBaser {
		r := httptest.NewRequest("POST", "/push.v1.PusherService/Push", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		return s.profileBaser(r)
	}
	alice, bob := baser("udt_alice"), baser("udt_bob")
	labels := map[string]string{"__name__": "memory", "service_name": "whole", "__delta__": "false"}
	p := func(alloc int64) *pprofProfile { q, _ := decodePprof(allocPprof(alloc, 10)); return q }
	if alice(p(100), labels) != nil || bob(p(500), labels) != nil {
		t.Fatal("a series' first whole profile was kept")
	}
	if d := alice(p(130), labels); d == nil || valueSum(d, 0) != 30 {
		t.Errorf("organization 1's second: %+v", d)
	}
}

// In a cluster, a series' pushes coming in on any instance (behind a load balancer) have their base on one, its
// owner, so each profile kept is the difference from the one before, whichever instance had that one.
func TestProfileBasesCluster(t *testing.T) {
	t.Parallel()
	fastGossip(t)
	noStreamCache(t)
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
	c := logNode(t, "c", nodeOpts{peers: []string{a.host()}})
	clusterUp(t, a, b, c)
	nodes := []*node{a, b, c}
	for _, n := range nodes { // each test instance has a state of its own
		n.s.st.update(func(st *State) error {
			st.Tokens[hashToken("udt_push")] = &APIToken{ID: "p", Name: "alloy", User: "admin", Scope: "full"}
			return nil
		})
	}
	labels := `[{"name":"__name__","value":"memory"},{"name":"service_name","value":"whole"},{"name":"__delta__","value":"false"}]`
	push := func(n *node, alloc int64) {
		t.Helper()
		raw, _ := json.Marshal(allocPprof(alloc, 10))
		req, _ := http.NewRequest("POST", n.url+"/push.v1.PusherService/Push",
			strings.NewReader(`{"series":[{"labels":`+labels+`,"samples":[{"rawProfile":`+string(raw)+`}]}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer udt_push")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("push to %s: %d", n.s.cluster.name, resp.StatusCode)
		}
	}
	counts := []int64{100, 130, 150, 190, 200, 245} // differences all different: allocPprof's are at one time, and the same profile twice is kept once
	for i, v := range counts {
		push(nodes[i%3], v)
	}
	allocType := "memory:alloc_space:bytes:space:bytes"
	total := func() (n int64, profiles int) {
		ls := c.s.hub.logs.Load()
		err := readProfiles(t.Context(), ls, profileStreams(ls, allocType, nil, nil), 0, 1<<62, nil, func(_ *logStream, _ *logEntry, p *pprofProfile) error {
			n += p.total()
			profiles++
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return n, profiles
	}
	want := counts[len(counts)-1] - counts[0]
	waitForT(t, "the differences to be kept", func() bool { n, k := total(); return n == want && k == len(counts)-1 })
	time.Sleep(100 * time.Millisecond)
	if n, k := total(); n != want || k != len(counts)-1 {
		t.Errorf("kept %d in %d profiles, want %d in %d", n, k, want, len(counts)-1)
	}
	key := "org1\x00" + labelKey(map[string]string{"__name__": "memory", "service_name": "whole", "__delta__": "false"})
	owner := a.s.cluster.owners("profile:"+key, 1)[0]
	for _, n := range nodes {
		n.s.bases.Lock()
		_, has := n.s.bases.m[key]
		n.s.bases.Unlock()
		if has != (n.s.cluster.name == owner) {
			t.Errorf("%s keeps the base: %v; the owner is %s", n.s.cluster.name, has, owner)
		}
	}
}
