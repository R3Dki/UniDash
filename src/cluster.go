package unidash

// Cluster mode (serve -peers): instances find each other by gossip and sign every request to each other with
// the cluster key. See docs/cluster.md, and docs/plans/cluster.md for the design. Without -peers, s.cluster is
// nil and none of this runs.
//
// For the rest of the server:
//
//	s.cluster == nil                       not in cluster mode
//	s.cluster.self() member                this instance
//	s.cluster.alive(role) []member         live members with the role ("" = any), this one included, by name
//	s.cluster.owners(key, n) []string      the n ingesters that keep key (a log stream: org \x00 labelKey), from the ring
//	s.cluster.call(ctx, m, method, path, body) (*http.Response, error)
//	                                       a signed request to member m, over a connection that shows m's TLS pin
//	s.cluster.want(lease)                  this instance tries to hold the lease from now on (lease.go)
//	s.holds(lease) bool                    this instance holds the lease; always true outside cluster mode
//	s.peerAuth(r) string                   the instance that signed r, or ""
//	s.heldHere(feed) bool                  the feed comes from here: its agent is connected, or its source runs (cluster_live.go)
//	s.elsewhere(w, r, feed) bool           passes r on to the member the feed comes from, if that's another; true if it did
//
// A signed request may carry X-Unidash-As: the user it's for (auth.go's account believes it only when signed),
// or "*" for the forwarding instance itself, like its own modules' key (server.go's bearer), with X-Unidash-Org,
// the organization it acts in (orgs.go; 0 with "*": every one). X-Unidash-Forwarded
// says the sender already audited it, for a feed this instance holds (elsewhere). X-Unidash-Client is the address
// the user's request came from (auth.go's remoteHost). The signature covers all of them (signedHeaders).

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"maps"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ClusterSettings are State.Cluster, the same for every instance of a cluster.
type ClusterSettings struct {
	Key      string `json:"key,omitempty"` // signs requests between instances; made on first start, never sent to browsers
	Replicas int    `json:"replicas"`      // ingesters that keep each log stream; capped at how many there are
	Storage  string `json:"storage"`       // "local" or "shared"
	// FolderMax is the most bytes of a server source's folder copied to follow it (cluster_sources.go); 0: 64 MB.
	FolderMax int64 `json:"folderMax,omitempty"`
}

// clusterTimes are a cluster's timings, copied when it starts, so tests can shorten them for the next cluster
// while an earlier one is still stopping.
type clusterTimes struct {
	gossipEvery, suspectAfter, deadAfter time.Duration
	forgetAfter                          time.Duration // dead and left members are dropped this long after
	resolveEvery                         time.Duration
}

var clusterTiming = clusterTimes{time.Second, 5 * time.Second, 15 * time.Second, time.Hour, 30 * time.Second}

const (
	ringTokens  = 128
	maxPeerBody = 64 << 20
	peerSkew    = 30 // seconds a signed request may be off
	peerReads   = 16 // signed bodies read at once
	strangerMax = 1 << 20
)

var (
	memberNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	errNotPeer   = errors.New("not a member of this cluster")
	errOldSig    = errors.New("signed the way UniDash before 2026.11.17 did: every instance of a cluster must run 2026.11.17 or later (docs/cluster.md, Upgrading)")
)

// A member is an instance of the cluster, as gossiped.
type member struct {
	Name    string   `json:"name"`
	Addr    string   `json:"addr"` // how other instances reach it, like https://host:8080
	Roles   []string `json:"roles"`
	Pin     string   `json:"pin,omitempty"` // its TLS key's pin; "" without built-in HTTPS
	Version string   `json:"version"`
	Started int64    `json:"started"`        // unix seconds
	Inc     int64    `json:"inc"`            // incarnation: higher after a restart, or to deny news of its death
	Beat    int64    `json:"beat"`           // heartbeat: grows every round while it runs
	State   string   `json:"state"`          // alive, suspect, dead or left
	Mods    []string `json:"mods,omitempty"` // the server modules it can run: installed, and allowed by its policy
	// Use is its counts of what limits hold (quota.go's report), so limits hold for the cluster as a whole.
	Use map[string][2]float64 `json:"use,omitempty"`
	// The floating address (vip.go): the -vip it stands for, and the interface it's on here and since when, while
	// it holds it.
	Vip      string `json:"vip,omitempty"`
	VipOn    string `json:"vipOn,omitempty"`
	VipSince int64  `json:"vipSince,omitempty"`

	heard time.Time // when its heartbeat last grew, here
	up    time.Time // when it came up, as seen here: its start, or its return from dead or left
}

func (m *member) has(role string) bool { return role == "" || slices.Contains(m.Roles, role) }

// newer says whether a is later news about a member than b.
func newer(a, b *member) bool { return a.Inc > b.Inc || a.Inc == b.Inc && a.Beat > b.Beat }

type cluster struct {
	s               *Server
	kmu             sync.Mutex // the keys below: the current one, and the one before it and when it went
	curKey, prevKey string
	keyAt           time.Time
	name            string
	peers           []string // -peers as given
	port            string   // ours, for peers given without one
	seed            *http.Client

	mu      sync.Mutex
	members map[string]*member // this one included
	seeds   []string           // -peers resolved to URLs
	ring    *ring
	clients map[string]*http.Client // by pin
	held    map[string]time.Time    // lease → until when it's surely ours (lease.go)
	wanted  []string                // leases to hold
	late    map[string]time.Time    // wanted leases this instance isn't the first choice for → since when (lease.go)
	due     map[string]time.Time    // wanted lease → when to try for it next (lease.go)
	poke    chan struct{}           // wakes the lease loop for a lease newly wanted
	live    *live                   // live data from the other members (cluster_live.go)
	vip     *vip                    // the floating address (-vip, vip.go); nil without
	dbDown  bool                    // the last lease taken or renewed failed: the database can't be reached (lease.go)
	old     map[string]time.Time    // names that signed the old way (errOldSig) → when, for the cluster page
	tm      clusterTimes
	use     atomic.Pointer[clusterUse] // the others' counts, added up, for quota.go

	seenMu    sync.Mutex
	seen      map[string]int64 // signatures of requests taken in → their time, to refuse replays
	pruned    int64
	reads     chan struct{} // peerReads: signed bodies being read
	strangers chan struct{} // bodies of requests without credentials being read to pass on (roles.go's forward)
}

// clusterUse is what the other live members last said of their counts (member.Use), added up.
type clusterUse struct {
	sum     map[string][2]float64
	members int // the live members, this one included
}

// startCluster turns on cluster mode. It runs before handler(), which adds the cluster's routes.
func (s *Server) startCluster(peers, roles, advertise, name string, addr net.Addr) error {
	rs, err := parseRoles(roles)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	if name == "" {
		name = host
	}
	if !memberNameRe.MatchString(name) {
		return fmt.Errorf("the instance name %q needs letters, digits, dots, dashes or underscores (up to 64); set one with -name", name)
	}
	_, port, _ := net.SplitHostPort(addr.String())
	if advertise == "" {
		scheme := "http"
		if s.pin != "" {
			scheme = "https"
		}
		advertise = scheme + "://" + net.JoinHostPort(host, port)
	}
	advertise = strings.TrimRight(advertise, "/")
	if u, err := url.Parse(advertise); err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("-advertise %q: give an address like https://host:8080", advertise)
	}
	err = s.st.update(func(st *State) error {
		if st.Cluster.Key != "" {
			return errUnchanged
		}
		st.Cluster.Key = rand.Text()
		return nil
	})
	if err != nil {
		return err
	}
	now := time.Now()
	c := &cluster{s: s, name: name, tm: clusterTiming, peers: serverList(peers), port: port, members: map[string]*member{},
		clients: map[string]*http.Client{}, held: map[string]time.Time{}, late: map[string]time.Time{}, due: map[string]time.Time{},
		poke: make(chan struct{}, 1), old: map[string]time.Time{}, seen: map[string]int64{},
		reads: make(chan struct{}, peerReads), strangers: make(chan struct{}, 16),
		// The first contact with a seed takes any certificate; gossip checks it against the pin in the seed's signed reply.
		seed: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}}}}
	c.key() // the key in use at start, so a later change has a previous one to keep for a while
	var mods []string
	for id, m := range s.modules() {
		if m.Blocked == "" {
			mods = append(mods, id)
		}
	}
	slices.Sort(mods)
	c.members[name] = &member{Name: name, Addr: advertise, Roles: rs, Pin: s.pin, Version: version, Started: now.Unix(),
		Inc: now.UnixNano(), State: "alive", Mods: mods, heard: now, up: now}
	for _, l := range []string{"rules", "compact"} {
		if slices.Contains(rs, l) {
			c.want(l)
		}
	}
	c.refresh(now)
	c.live = newLive(s)
	s.cluster = c
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		c.gossipLoop()
	}()
	if s.pg != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			c.leaseLoop()
		}()
	}
	log.Printf("cluster: this instance is %s at %s, roles %s", name, advertise, strings.Join(rs, ","))
	return nil
}

func (c *cluster) key() (k string) {
	c.s.st.view(func(st *State) { k = st.Cluster.Key })
	c.kmu.Lock()
	if k != c.curKey {
		if c.curKey != "" {
			c.prevKey, c.keyAt = c.curKey, time.Now()
		}
		c.curKey = k
	}
	c.kmu.Unlock()
	return k
}

// After a new cluster key, an instance signs with the old one for keySwitch, and takes either for keyGrace: every
// instance has the new one within keySwitch (the shared state's catch-up), so none refuses a request meanwhile.
// In nanoseconds, atomic so a test may shorten them while instances run.
var keySwitch, keyGrace atomic.Int64

func init() { keySwitch.Store(int64(15 * time.Second)); keyGrace.Store(int64(time.Minute)) }

// signKey is the key requests are signed with: the previous one for keySwitch after a change.
func (c *cluster) signKey() string {
	k := c.key()
	c.kmu.Lock()
	defer c.kmu.Unlock()
	if c.prevKey != "" && time.Since(c.keyAt) < time.Duration(keySwitch.Load()) {
		return c.prevKey
	}
	return k
}

// verifyKeys are the keys a signature may be made with: the current one, and the previous one for keyGrace.
func (c *cluster) verifyKeys() []string {
	k := c.key()
	c.kmu.Lock()
	defer c.kmu.Unlock()
	if c.prevKey != "" && time.Since(c.keyAt) < time.Duration(keyGrace.Load()) {
		return []string{k, c.prevKey}
	}
	return []string{k}
}

func (c *cluster) self() member {
	c.mu.Lock()
	defer c.mu.Unlock()
	return *c.members[c.name]
}

func (c *cluster) alive(role string) []member {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []member
	for _, m := range c.members {
		if m.State == "alive" && m.has(role) {
			out = append(out, *m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (c *cluster) owners(key string, n int) []string {
	c.mu.Lock()
	r := c.ring
	c.mu.Unlock()
	return r.owners(key, n)
}

// list is every member as this instance sees it.
func (c *cluster) list() []member {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]member, 0, len(c.members))
	for _, m := range c.members {
		out = append(out, *m)
	}
	return out
}

// ---- membership

func (c *cluster) gossipLoop() {
	tick := time.NewTicker(c.tm.gossipEvery)
	defer tick.Stop()
	var resolved time.Time
	for {
		select {
		case <-c.s.ctx.Done():
			c.leave()
			return
		case now := <-tick.C:
			if now.Sub(resolved) >= c.tm.resolveEvery {
				c.resolve()
				resolved = now
			}
			c.round(c.s.ctx)
		}
	}
}

// leave tells a few members this instance is stopping, so they don't wait for it to die.
func (c *cluster) leave() {
	c.mu.Lock()
	c.members[c.name].State = "left"
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c.round(ctx)
}

// round sends this instance's member list to up to 3 live members, and to a seed while it knows fewer
// members than there are seeds, and merges their lists.
func (c *cluster) round(ctx context.Context) {
	now := time.Now()
	use := c.s.quota.report(now)
	c.s.tailUse(use) // tailsample.go: for Settings → Traces' counts
	c.mu.Lock()
	me := c.members[c.name]
	me.Beat++
	me.heard = now
	me.Use = use
	c.refresh(now)
	var live []member
	for _, m := range c.members {
		if m.Name != c.name && (m.State == "alive" || m.State == "suspect") {
			live = append(live, *m)
		}
	}
	seed := ""
	if len(live) < len(c.seeds) {
		seed = c.seeds[mrand.IntN(len(c.seeds))]
	}
	mrand.Shuffle(len(live), func(i, j int) { live[i], live[j] = live[j], live[i] })
	live = live[:min(3, len(live))]
	c.mu.Unlock()
	// shortcut: the whole member list, quota counts included, goes in every round, fine up to a few hundred members
	// and busy organizations and users; send only changes beyond that.
	body, _ := json.Marshal(c.list())
	var wg sync.WaitGroup
	for _, m := range live {
		wg.Go(func() { c.gossip(ctx, m, false, body) })
	}
	if seed != "" {
		wg.Go(func() {
			if err := c.gossip(ctx, member{Addr: seed}, true, body); errors.Is(err, errNotPeer) {
				log.Printf("cluster: %v", err)
			}
		})
	}
	wg.Wait()
}

// gossip posts body, this instance's member list, to member m and merges the list it answers with. A seed is
// contacted before its name and pin are known: the certificate it shows must then match the pin in its signed reply.
func (c *cluster) gossip(ctx context.Context, m member, seed bool, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	url := m.Addr
	req, err := c.request(ctx, "POST", m, "/api/cluster/gossip", body, nil)
	if err != nil {
		return err
	}
	client := c.client(m.Pin)
	if seed && c.s.pin != "" {
		client = c.seed
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s %s", url, resp.Status, clip(string(b), 200))
	}
	from, err := c.check("REPLY", req.Header.Get("X-Unidash-Sig"), resp.Header) // a reply is signed for its request
	if err == nil && bodySum(b) != resp.Header.Get("X-Unidash-Body") {
		err = errors.New("the body isn't the one signed")
	}
	if err != nil {
		return fmt.Errorf("%w: %s's reply: %v", errNotPeer, url, err)
	}
	var list []member
	if err := json.Unmarshal(b, &list); err != nil {
		return fmt.Errorf("%s's reply: %w", url, err)
	}
	if client == c.seed && resp.TLS != nil {
		i := slices.IndexFunc(list, func(m member) bool { return m.Name == from })
		if i < 0 || len(resp.TLS.PeerCertificates) == 0 || list[i].Pin != keyPin(resp.TLS.PeerCertificates[0]) {
			return fmt.Errorf("%w: the certificate %s showed isn't %s's: someone may be in between", errNotPeer, url, from)
		}
	}
	c.merge(list)
	return nil
}

// merge takes news from another member's list: for each name, the higher (incarnation, heartbeat) wins.
func (c *cluster) merge(list []member) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, in := range list {
		if !memberNameRe.MatchString(in.Name) {
			continue
		}
		old := c.members[in.Name]
		switch {
		case in.Name == c.name:
			if newer(&in, old) && old.State != "left" { // news of our death, or another instance with our name
				old.Inc = in.Inc + 1
			}
			continue
		case old != nil && !newer(&in, old), old == nil && in.State == "dead":
			continue
		}
		// It was last heard by the sender about this long ago.
		in.heard = now.Add(-map[string]time.Duration{"suspect": c.tm.suspectAfter, "dead": c.tm.deadAfter}[in.State])
		in.up = now
		if old != nil && old.Inc == in.Inc && old.State != "dead" && old.State != "left" {
			in.up = old.up
		}
		c.members[in.Name] = &in
	}
	c.refresh(now)
}

// refresh moves members on to suspect and dead, forgets old ones, and rebuilds the ring when its ingesters
// change. The caller holds c.mu.
func (c *cluster) refresh(now time.Time) {
	var ingesters []string
	for name, m := range c.members {
		age := now.Sub(m.heard)
		switch {
		case name == c.name:
		case m.State == "left":
			if age > c.tm.forgetAfter {
				delete(c.members, name)
			}
		case age > c.tm.deadAfter+c.tm.forgetAfter:
			delete(c.members, name)
		case age >= c.tm.deadAfter:
			m.State = "dead"
		case age >= c.tm.suspectAfter:
			m.State = "suspect"
		default:
			m.State = "alive"
		}
		if (m.State == "alive" || m.State == "suspect") && m.has("ingest") && c.members[name] != nil {
			ingesters = append(ingesters, name)
		}
	}
	sort.Strings(ingesters)
	if c.ring == nil || !slices.Equal(c.ring.members, ingesters) {
		c.ring = newRing(ingesters)
	}
	use := &clusterUse{sum: map[string][2]float64{}, members: 1}
	for name, m := range c.members {
		if name == c.name || m.State != "alive" || now.Sub(m.heard) > 3*c.tm.gossipEvery { // its counts are stale
			continue
		}
		use.members++
		for k, v := range m.Use {
			sum := use.sum[k]
			use.sum[k] = [2]float64{sum[0] + v[0], sum[1] + v[1]}
		}
	}
	c.use.Store(use)
}

// resolve turns -peers into seed URLs. A name with several addresses is a seed at each.
func (c *cluster) resolve() {
	scheme := "http"
	if c.s.pin != "" {
		scheme = "https"
	}
	var seeds []string
	for _, p := range c.peers {
		sch := scheme
		if s, rest, ok := strings.Cut(p, "://"); ok {
			sch, p = s, rest
		}
		host, port, err := net.SplitHostPort(p)
		if err != nil {
			host, port = p, c.port
		}
		ctx, cancel := context.WithTimeout(c.s.ctx, 5*time.Second)
		addrs, err := net.DefaultResolver.LookupHost(ctx, host)
		cancel()
		if err != nil {
			log.Printf("cluster: peer %s: %v", p, err)
			continue
		}
		for _, a := range addrs {
			seeds = append(seeds, sch+"://"+net.JoinHostPort(a, port))
		}
	}
	c.mu.Lock()
	c.seeds = seeds
	c.mu.Unlock()
}

// ---- requests between instances

// signedHeaders are what a signature covers besides the method and path: who sent it, when, a nonce, the body's
// SHA-256, the member it's for ("" for a seed or a reply), and the headers saying who and what it's for. Each is ""
// when absent. They're checked before the body is read.
var signedHeaders = []string{"X-Unidash-Peer", "X-Unidash-Time", "X-Unidash-Nonce", "X-Unidash-Body", "X-Unidash-To",
	"X-Unidash-As", "X-Unidash-Org", "X-Unidash-Forwarded", "X-Unidash-Client"}

// peerSig is the signature of a message: hex HMAC-SHA256 with the cluster key over its method, path?query (a reply's:
// its request's signature) and signedHeaders, one per line. HTTP header values can't hold a newline.
func peerSig(key, method, uri string, h http.Header) string {
	m := hmac.New(sha256.New, []byte(key))
	fmt.Fprintf(m, "unidash-2\n%s\n%s", method, uri)
	for _, k := range signedHeaders {
		fmt.Fprintf(m, "\n%s", h.Get(k))
	}
	return hex.EncodeToString(m.Sum(nil))
}

func bodySum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// sign signs a message whose headers that signedHeaders lists are already set.
func (c *cluster) sign(h http.Header, method, uri string, body []byte) {
	h.Set("X-Unidash-Peer", c.name)
	h.Set("X-Unidash-Time", strconv.FormatInt(time.Now().Unix(), 10))
	h.Set("X-Unidash-Nonce", rand.Text())
	h.Set("X-Unidash-Body", bodySum(body))
	h.Set("X-Unidash-Sig", peerSig(c.signKey(), method, uri, h))
}

// request is a signed request to member m, with the headers in h, for m only (a seed, whose name isn't known yet,
// has none).
func (c *cluster) request(ctx context.Context, method string, m member, path string, body []byte, h http.Header) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, m.Addr+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	maps.Copy(req.Header, h)
	if m.Name != "" {
		req.Header.Set("X-Unidash-To", m.Name)
	}
	c.sign(req.Header, method, req.URL.RequestURI(), body)
	return req, nil
}

// peerStamp checks a signed message's sender and time, before its body is worth reading.
func peerStamp(h http.Header) (string, int64, error) {
	peer := h.Get("X-Unidash-Peer")
	t, err := strconv.ParseInt(h.Get("X-Unidash-Time"), 10, 64)
	switch {
	case peer == "" || err != nil || h.Get("X-Unidash-Sig") == "":
		return "", 0, errors.New("not signed")
	case max(time.Now().Unix()-t, t-time.Now().Unix()) > peerSkew:
		return "", 0, fmt.Errorf("signed more than %d seconds off this instance's clock", peerSkew)
	}
	return peer, t, nil
}

// check returns who signed a message, or why it isn't believed, from its headers alone: its body must still match
// X-Unidash-Body.
func (c *cluster) check(method, uri string, h http.Header) (string, error) {
	peer, _, err := peerStamp(h)
	if err != nil {
		return "", err
	}
	if h.Get("X-Unidash-Body") == "" {
		c.mu.Lock()
		if memberNameRe.MatchString(peer) && len(c.old) < 64 {
			c.old[peer] = time.Now()
		}
		c.mu.Unlock()
		return "", errOldSig
	}
	if to := h.Get("X-Unidash-To"); to != "" && to != c.name {
		return "", fmt.Errorf("signed for %s", to)
	}
	for _, key := range c.verifyKeys() {
		if key != "" && hmac.Equal([]byte(peerSig(key, method, uri, h)), []byte(h.Get("X-Unidash-Sig"))) {
			return peer, nil
		}
	}
	return "", errors.New("bad signature")
}

// verify checks a signed request: its headers, that it isn't one taken in before, then its body, which it leaves
// readable again.
func (c *cluster) verify(r *http.Request) (string, error) {
	peer, err := c.check(r.Method, r.URL.RequestURI(), r.Header)
	if err != nil {
		return "", err
	}
	if !c.fresh(r.Header) {
		return "", errors.New("taken in before: a replay")
	}
	if r.ContentLength != 0 {
		select {
		case c.reads <- struct{}{}:
			defer func() { <-c.reads }()
		case <-r.Context().Done():
			return "", r.Context().Err()
		}
	}
	// shortcut: signed bodies are read into memory, up to 64 MB; stream them if pushes get bigger.
	b, err := io.ReadAll(io.LimitReader(r.Body, maxPeerBody+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxPeerBody {
		return "", errors.New("body too large")
	}
	if bodySum(b) != r.Header.Get("X-Unidash-Body") {
		return "", errors.New("the body isn't the one signed")
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	return peer, nil
}

// fresh says whether a request's signature is new, and remembers it while its time is within peerSkew.
func (c *cluster) fresh(h http.Header) bool {
	t, _ := strconv.ParseInt(h.Get("X-Unidash-Time"), 10, 64)
	sig, now := h.Get("X-Unidash-Sig"), time.Now().Unix()
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	if now-c.pruned >= peerSkew {
		maps.DeleteFunc(c.seen, func(_ string, at int64) bool { return at < now-peerSkew })
		c.pruned = now
	}
	if _, ok := c.seen[sig]; ok {
		return false
	}
	c.seen[sig] = t
	return true
}

type peerKey struct{}

// peerAuth returns the instance that signed r, or "" if no instance did.
func (s *Server) peerAuth(r *http.Request) string {
	p, _ := r.Context().Value(peerKey{}).(string)
	return p
}

// actingAs is the user a signed request is for (X-Unidash-As), or "".
func (s *Server) actingAs(r *http.Request) string {
	if as := r.Header.Get("X-Unidash-As"); as != "*" && s.peerAuth(r) != "" {
		return as
	}
	return ""
}

// client talks to members with this pin; with none, it checks certificates the usual way.
func (c *cluster) client(pin string) *http.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cl := c.clients[pin]; cl != nil {
		return cl
	}
	t := &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 15 * time.Second}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 16}
	if pin != "" {
		t.TLSClientConfig = pinnedTLS(pin)
	}
	cl := &http.Client{Transport: t}
	c.clients[pin] = cl
	return cl
}

func (c *cluster) call(ctx context.Context, m member, method, path string, body []byte) (*http.Response, error) {
	req, err := c.request(ctx, method, m, path, body, nil)
	if err != nil {
		return nil, err
	}
	return c.client(m.Pin).Do(req)
}

// ---- the ring

// The ring places log streams on ingesters: each has ringTokens points on it, and a key belongs to the
// members at the first points clockwise from its hash.
type ring struct {
	members []string // by name
	tokens  []uint64 // sorted
	owner   []string // of each token
}

// ringHash is fnv64a with murmur3's finalizer: plain fnv of short, similar names bunches up on the ring.
func ringHash(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	k := h.Sum64()
	k ^= k >> 33
	k *= 0xff51afd7ed558ccd
	k ^= k >> 33
	k *= 0xc4ceb9fe1a85ec53
	return k ^ k>>33
}

func newRing(names []string) *ring {
	type tok struct {
		t uint64
		n string
	}
	var ts []tok
	for _, n := range names {
		for i := range ringTokens {
			ts = append(ts, tok{ringHash(n + "#" + strconv.Itoa(i)), n})
		}
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].t < ts[j].t })
	r := &ring{members: names}
	for _, t := range ts {
		r.tokens, r.owner = append(r.tokens, t.t), append(r.owner, t.n)
	}
	return r
}

// owners walks the ring clockwise from key's hash and returns the first n members it meets.
func (r *ring) owners(key string, n int) []string {
	if r == nil || len(r.tokens) == 0 {
		return nil
	}
	n = min(n, len(r.members))
	h := ringHash(key)
	i := sort.Search(len(r.tokens), func(i int) bool { return r.tokens[i] >= h })
	var out []string
	for j := 0; len(out) < n; j++ {
		if o := r.owner[(i+j)%len(r.tokens)]; !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// shares is each member's part of the ring, 0 to 1: the keys whose first owner it is.
func (r *ring) shares() map[string]float64 {
	out := map[string]float64{}
	for i, t := range r.tokens {
		prev := r.tokens[(i+len(r.tokens)-1)%len(r.tokens)]
		out[r.owner[i]] += float64(t-prev) / (1 << 64) // wraps around for the first token
	}
	return out
}

// ---- API

func (s *Server) clusterRoutes(mux *http.ServeMux) {
	if s.cluster == nil {
		return
	}
	mux.HandleFunc("POST /api/cluster/gossip", s.postGossip)
	mux.HandleFunc("GET /api/cluster/kept", s.getKept) // quota.go
	mux.HandleFunc("GET /api/cluster/status", s.serverAdmin(s.getClusterStatus))
	mux.HandleFunc("PUT /api/cluster/settings", s.serverAdmin(s.putClusterSettings))
	mux.HandleFunc("POST /api/cluster/key", s.serverAdmin(s.newClusterKey))
	mux.HandleFunc("POST /api/cluster/drain", s.serverAdmin(s.postDrain))
	s.liveRoutes(mux)           // cluster_live.go: feeds from the other members, and requests for feeds they hold
	s.clusterHistoryRoutes(mux) // cluster_history.go
	s.clusterLogRoutes(mux)     // cluster_logs.go: log lines to ingesters, and reading them back
}

func (s *Server) postGossip(w http.ResponseWriter, r *http.Request) {
	if s.peerAuth(r) == "" {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	var list []member
	if !readJSON(w, r, &list) {
		return
	}
	c := s.cluster
	c.merge(list)
	b, _ := json.Marshal(c.list())
	c.sign(w.Header(), "REPLY", r.Header.Get("X-Unidash-Sig"), b)
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

func (s *Server) getClusterStatus(w http.ResponseWriter, r *http.Request) {
	type memberRow struct {
		Name    string   `json:"name"`
		Addr    string   `json:"addr"`
		Roles   []string `json:"roles"`
		State   string   `json:"state"`
		Heard   int64    `json:"heard"`
		Version string   `json:"version"`
		Self    bool     `json:"self,omitempty"`
	}
	type share struct {
		Name  string  `json:"name"`
		Share float64 `json:"share"`
	}
	c := s.cluster
	members, ring := []memberRow{}, []share{}
	c.mu.Lock()
	for _, m := range c.members {
		members = append(members, memberRow{m.Name, m.Addr, m.Roles, m.State, m.heard.Unix(), m.Version, m.Name == c.name})
	}
	for name, v := range c.ring.shares() {
		ring = append(ring, share{name, v})
	}
	maps.DeleteFunc(c.old, func(_ string, t time.Time) bool { return time.Since(t) > 10*time.Minute })
	old := slices.Collect(maps.Keys(c.old)) // anyone can claim a name here: it's a hint to look, not proof
	c.mu.Unlock()
	slices.Sort(old)
	sort.Slice(members, func(i, j int) bool { return members[i].Name < members[j].Name })
	sort.Slice(ring, func(i, j int) bool { return ring[i].Name < ring[j].Name })
	out := map[string]any{"self": c.name, "members": members, "ring": ring, "oldSigners": old}
	if v := c.vipStatus(); v != nil {
		out["vip"] = v // vip.go
	}
	if leases, err := c.leases(r.Context()); err != nil {
		out["leaseError"] = err.Error()
	} else {
		out["leases"] = leases
	}
	var set ClusterSettings
	s.st.view(func(st *State) { set = st.Cluster })
	set.Key, set.FolderMax = "", set.folderMax()
	out["settings"] = set
	writeJSON(w, out)
}

func (s *Server) putClusterSettings(w http.ResponseWriter, r *http.Request) {
	var in ClusterSettings
	if !readJSON(w, r, &in) {
		return
	}
	if in.Replicas < 1 || in.Replicas > 100 {
		http.Error(w, "keep each log stream on 1 to 100 ingesters", http.StatusBadRequest)
		return
	}
	if in.Storage != "local" && in.Storage != "shared" {
		http.Error(w, `storage is "local" or "shared"`, http.StatusBadRequest)
		return
	}
	if in.FolderMax < 0 {
		http.Error(w, "the largest source folder copied can't be negative", http.StatusBadRequest)
		return
	}
	err := s.st.update(func(st *State) error {
		if in.Storage == "shared" && (!st.ObjStore.Enabled || st.ObjStore.Bucket == "") {
			return errors.New("shared storage keeps log chunks in object storage: set that up first, under Logs")
		}
		if in.Storage == "local" && st.Cluster.Storage == "shared" {
			if err := s.leaveSharedLogs(); err != nil { // cluster_logs_shared.go
				return err
			}
		}
		in.Key = st.Cluster.Key
		st.Cluster = in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	go s.applyHistoryStorage() // cluster_history.go
	in.Key = ""
	writeJSON(w, in)
}

// newClusterKey makes a new cluster key, for when the old one may be known (a copy of the database got out). The
// other instances take it from the shared state within a second; signKey and verifyKeys keep requests working meanwhile.
func (s *Server) newClusterKey(w http.ResponseWriter, r *http.Request) {
	s.cluster.key() // notes the key in use, so it's the previous one once the new one is read
	err := s.st.update(func(st *State) error {
		st.Cluster.Key = rand.Text()
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
