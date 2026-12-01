package unidash

// unidash load: load tests, for the load module. Its run script runs "unidash load", which waits for runs and prints
// {"state": "idle"}; the module's actions run "unidash load start" and "unidash load stop", which tell it through a
// Unix socket in a private folder named after a hash of the module's key, as the scheduler's actions do. Its
// scenarios are rows of the module's scenarios table, which its widget's form edits: start takes one's key or name in
// $ARG_SCENARIO (none: the only one), read as it starts, with the Secrets setting's values; a scenario given there as
// JSON runs without them. The old Scenario setting moves into the table once (moveScenario). While a run goes it
// prints a message every second:
//
//	{"state": "running", "run": 1763200000000, "scenario": "shop", "elapsed": 12, "planned": 100, "users": 12,
//	 "rps": 48, "errors": 0, "p50": 0.021, "p95": 0.06, "p99": 0.09, "checks": 1, "progress": 12,
//	 "thresholds": [...], "timeline": [{"t": 1, "users": 1, "rps": 4, ...}, ...]}
//
// thresholds being how they stand so far and timeline the run's seconds, for its charts. When it ends, a summary
// saved in the module's runs table and kept in its results records (the last 50):
//
//	{"table": "runs", "state": "passed", "run": 1763200000000, "scenario": "shop", "duration": 100, "users": 20,
//	 "requests": 4810, "errors": 3, "error_share": 0.0006, "rps": 48.1, "avg": 0.03, "p50": 0.021, "p90": 0.05,
//	 "p95": 0.06, "p99": 0.09, "max": 0.4, "checks": 1, "passed": true,
//	 "thresholds": [{"name": "p95", "limit": 0.5, "value": 0.06, "ok": true}]}
//
// state is passed or failed by the thresholds, or stopped when stopped early. Times are seconds, shares 0 to 1.
// $SETTING_MAX_USERS and $SETTING_MAX_DURATION keep a small machine from flattening itself. docs/checks.md describes
// scenarios.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type loadScenario struct {
	Name       string             `json:"name,omitempty"`
	VUs        int                `json:"vus,omitempty"`      // users at the start; with no stages, for all of duration
	Duration   float64            `json:"duration,omitempty"` // seconds, with no stages
	Stages     []loadStage        `json:"stages,omitempty"`
	Requests   []loadRequest      `json:"requests"`
	Think      *float64           `json:"think,omitempty"`   // seconds each user waits after a request; default 1
	Timeout    float64            `json:"timeout,omitempty"` // seconds a request may take; default 10
	Insecure   bool               `json:"insecure,omitempty"`
	Thresholds map[string]float64 `json:"thresholds,omitempty"`

	plain bool   // given with the press, not one of its scenarios: runs without the Secrets setting's values
	id    string // its key in the scenarios table, if it's one of them
}

// loadStage moves the users from where the previous stage left them to target, evenly over duration seconds.
type loadStage struct {
	Duration float64 `json:"duration"`
	Target   int     `json:"target"`
}

type loadRequest struct {
	httpStep
	Think *float64 `json:"think,omitempty"` // default the scenario's
}

// loadLimits are the thresholds a scenario may set: what each measures must stay under (or at least) its limit.
var loadLimits = map[string]bool{"avg": true, "p50": true, "p90": true, "p95": true, "p99": true, "max": true, "errors": true, "checks": false, "rps": false}

func parseScenario(text string, maxUsers int, maxDuration float64) (*loadScenario, error) {
	var sc loadScenario
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sc); err != nil {
		return nil, fmt.Errorf("the scenario isn't valid: %v", err)
	}
	if len(sc.Requests) == 0 || len(sc.Requests) > 50 {
		return nil, errors.New("the scenario needs 1 to 50 requests")
	}
	think := 1.0
	if sc.Think != nil {
		think = *sc.Think
	}
	checks := false
	for i := range sc.Requests {
		q := &sc.Requests[i]
		if err := q.prepare(); err != nil {
			return nil, fmt.Errorf("request %d: %v", i+1, err)
		}
		if q.Think == nil {
			q.Think = &think
		}
		if *q.Think < 0 || *q.Think > 60 {
			return nil, fmt.Errorf("request %d: think is 0 to 60 seconds", i+1)
		}
		checks = checks || q.hasChecks()
	}
	sc.Timeout = cmp.Or(sc.Timeout, 10)
	if sc.Timeout <= 0 || sc.Timeout > 120 {
		return nil, errors.New("timeout is up to 120 seconds")
	}
	if len(sc.Stages) == 0 {
		if sc.VUs <= 0 || sc.Duration <= 0 {
			return nil, errors.New("give stages, or vus and duration")
		}
		sc.Stages = []loadStage{{sc.Duration, sc.VUs}}
	}
	if len(sc.Stages) > 20 || sc.VUs < 0 {
		return nil, errors.New("up to 20 stages, and vus can't be negative")
	}
	peak := sc.VUs
	for i, s := range sc.Stages {
		if s.Duration <= 0 || s.Target < 0 {
			return nil, fmt.Errorf("stage %d: duration must be over 0 and target 0 or more", i+1)
		}
		peak = max(peak, s.Target)
	}
	switch {
	case peak == 0:
		return nil, errors.New("no stage has any users")
	case peak > maxUsers:
		return nil, fmt.Errorf("the scenario has up to %d users; this machine allows %d (Most users, in the load module's settings)", peak, maxUsers)
	case sc.planned() > maxDuration:
		return nil, fmt.Errorf("the scenario lasts %gs; this machine allows %gs (Longest run, in the load module's settings)", sc.planned(), maxDuration)
	}
	for name, limit := range sc.Thresholds {
		if _, ok := loadLimits[name]; !ok || limit < 0 {
			return nil, fmt.Errorf("threshold %q: use avg, p50, p90, p95, p99 or max (seconds), errors or checks (shares, 0 to 1) or rps, with a limit of 0 or more", name)
		}
		if name == "checks" && !checks {
			return nil, errors.New("the checks threshold needs requests with match, regex or extract")
		}
	}
	return &sc, nil
}

func (sc *loadScenario) planned() (t float64) {
	for _, s := range sc.Stages {
		t += s.Duration
	}
	return t
}

// usersAt is how many users there should be t seconds into the run.
func (sc *loadScenario) usersAt(t float64) int {
	from := float64(sc.VUs)
	for _, s := range sc.Stages {
		if t < s.Duration {
			return int(math.Round(from + (float64(s.Target)-from)*t/s.Duration))
		}
		t -= s.Duration
		from = float64(s.Target)
	}
	return int(from)
}

// loadHist counts durations in buckets 5% wide from 100 µs up, so a run of any length takes the same memory.
// shortcut: quantiles are a bucket's upper end, up to 5% above the true value; keep the values if that's ever too rough.
type loadHist struct {
	n          [400]uint32
	count      int
	sum, worst float64
}

const histMin, histStep = 1e-4, 1.05

func (h *loadHist) add(v float64) {
	i := 0
	if v > histMin {
		i = min(int(math.Ceil(math.Log(v/histMin)/math.Log(histStep))), len(h.n)-1)
	}
	h.n[i]++
	h.count++
	h.sum += v
	h.worst = max(h.worst, v)
}

func (h *loadHist) quantile(q float64) float64 {
	rank, seen := max(int(math.Ceil(q*float64(h.count))), 1), 0
	for i, n := range h.n {
		if seen += int(n); seen >= rank && i < len(h.n)-1 { // the last bucket holds everything longer: its end is the worst
			return math.Round(min(histMin*math.Pow(histStep, float64(i)), h.worst)*1e6) / 1e6
		}
	}
	return h.worst
}

// loadCount is what the requests of a while came to.
type loadCount struct {
	hist           loadHist
	errors         int
	checks, passed int
	lastErr        string
}

func (c *loadCount) checkShare() *float64 {
	if c.checks == 0 {
		return nil
	}
	return fptr(math.Round(float64(c.passed)/float64(c.checks)*1e4) / 1e4)
}

type loadStats struct {
	mu       sync.Mutex
	sec, all loadCount
}

func (s *loadStats) add(d time.Duration, errText string, checked, passed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range []*loadCount{&s.sec, &s.all} {
		c.hist.add(d.Seconds())
		if errText != "" {
			c.errors++
			c.lastErr = errText
		}
		if checked {
			c.checks++
			if passed {
				c.passed++
			}
		}
	}
}

type loadSecond struct {
	State      string          `json:"state"`
	Run        int64           `json:"run"`
	Scenario   string          `json:"scenario,omitempty"`
	ScenarioID string          `json:"scenario_id,omitempty"` // its key in the scenarios table
	Elapsed    float64         `json:"elapsed"`
	Planned    float64         `json:"planned"`
	Progress   float64         `json:"progress"` // elapsed as a percentage of planned
	Users      int             `json:"users"`
	RPS        float64         `json:"rps"`
	Errors     int             `json:"errors"`
	P50        float64         `json:"p50"`
	P95        float64         `json:"p95"`
	P99        float64         `json:"p99"`
	Checks     *float64        `json:"checks,omitempty"`
	LastError  string          `json:"last_error,omitempty"`
	Thresholds []loadThreshold `json:"thresholds"` // how they stand so far
	Timeline   []loadPoint     `json:"timeline"`   // the run so far, for its charts
}

// loadPoint is a second of a run (or a few, in a long one), for the widget's charts of the run going.
type loadPoint struct {
	T      float64 `json:"t"` // seconds from the start
	Users  int     `json:"users"`
	RPS    float64 `json:"rps"`
	P50    float64 `json:"p50,omitempty"` // none in a second with no answers, and at the start
	P95    float64 `json:"p95,omitempty"`
	P99    float64 `json:"p99,omitempty"`
	Errors int     `json:"errors"`
}

// loadTimeline keeps a run's seconds in up to 120 points: once full, each two become one, and each point holds twice
// the seconds from then on, so a run of hours takes as little as one of minutes.
type loadTimeline struct {
	done []loadPoint
	part []loadPoint // the seconds of the point being made
	span int         // seconds a point holds
}

func (tl *loadTimeline) add(p loadPoint) {
	tl.span = max(tl.span, 1)
	if tl.part = append(tl.part, p); len(tl.part) < tl.span {
		return
	}
	tl.done, tl.part = append(tl.done, mergePoints(tl.part)), nil
	if len(tl.done) == 120 {
		var half []loadPoint
		for i := 0; i < len(tl.done); i += 2 {
			half = append(half, mergePoints(tl.done[i:i+2]))
		}
		tl.done, tl.span = half, tl.span*2
	}
}

// points are the run so far, from its start at 0 (its users, nothing answered yet): the points made and the one being
// made.
func (tl *loadTimeline) points() []loadPoint {
	out := slices.Clone(tl.done)
	if len(tl.part) > 0 {
		out = append(out, mergePoints(tl.part))
	}
	if len(out) == 0 {
		return []loadPoint{}
	}
	return append([]loadPoint{{T: 0, Users: out[0].Users}}, out...)
}

// mergePoints makes a point of several seconds: at the last one's time, requests a second and the median averaged,
// the slowest p95 and p99, the most users and the errors added up.
func mergePoints(ps []loadPoint) loadPoint {
	out := ps[len(ps)-1]
	out.RPS, out.P50, out.Errors = 0, 0, 0
	for _, p := range ps {
		out.RPS += p.RPS / float64(len(ps))
		out.P50 += p.P50 / float64(len(ps))
		out.P95, out.P99, out.Users, out.Errors = max(out.P95, p.P95), max(out.P99, p.P99), max(out.Users, p.Users), out.Errors+p.Errors
	}
	out.RPS, out.P50 = roundTo(out.RPS, 2), roundTo(out.P50, 6)
	return out
}

type loadSummary struct {
	Table      string          `json:"table"`
	State      string          `json:"state"`
	Run        int64           `json:"run"`
	Scenario   string          `json:"scenario,omitempty"`
	ScenarioID string          `json:"scenario_id,omitempty"`
	Duration   float64         `json:"duration"`
	Users      int             `json:"users"` // the most at once
	Requests   int             `json:"requests"`
	Errors     int             `json:"errors"`
	ErrorShare float64         `json:"error_share"`
	RPS        float64         `json:"rps"`
	Avg        float64         `json:"avg"`
	P50        float64         `json:"p50"`
	P90        float64         `json:"p90"`
	P95        float64         `json:"p95"`
	P99        float64         `json:"p99"`
	Max        float64         `json:"max"`
	Checks     *float64        `json:"checks,omitempty"`
	Passed     bool            `json:"passed"`
	LastError  string          `json:"last_error,omitempty"`
	Thresholds []loadThreshold `json:"thresholds"`
	Timeline   []loadPoint     `json:"timeline,omitempty"`
}

type loadThreshold struct {
	Name  string  `json:"name"`
	Must  string  `json:"must"` // at most or at least, the limit
	Limit float64 `json:"limit"`
	Value float64 `json:"value"`
	OK    bool    `json:"ok"`
}

type loadEngine struct {
	out      io.Writer
	vars     map[string]string // the secrets
	maxUsers int
	maxDur   float64
	own      *ownAPI // its records: the scenarios Start runs and the results it keeps; nil without the tables
	setting  string  // the old Scenario setting, while it isn't in the records: what Start runs without them
	problem  string  // what's wrong with its scenarios or its setting, shown while it waits
	printMu  sync.Mutex
	mu       sync.Mutex
	cancel   context.CancelFunc // the run going; nil when idle
	done     chan struct{}      // closed when it has ended
	hideOnce sync.Once
	hide     *strings.Replacer // the secrets' values, out of last_error
}

func (e *loadEngine) print(v any) {
	b, _ := json.Marshal(v)
	e.printMu.Lock()
	e.out.Write(append(b, '\n'))
	e.printMu.Unlock()
}

func roundTo(v float64, digits float64) float64 {
	p := math.Pow(10, digits)
	return math.Round(v*p) / p
}

// execute runs a scenario to its end or until ctx is done, printing every second and a summary at the end.
func (e *loadEngine) execute(ctx context.Context, sc *loadScenario) loadSummary {
	run, planned := time.Now().UnixMilli(), sc.planned()
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: outboundDialer().DialContext, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: e.maxUsers,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: sc.Insecure, RootCAs: probeRoots}}
	defer tr.CloseIdleConnections()
	st := &loadStats{}
	var wg sync.WaitGroup
	var users []context.CancelFunc
	var tl loadTimeline
	peak := 0
	start := time.Now()
	last := start
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	second := func(now time.Time) {
		st.mu.Lock()
		c, all := st.sec, st.all
		st.sec = loadCount{}
		st.mu.Unlock()
		elapsed := roundTo(now.Sub(start).Seconds(), 1)
		p := loadPoint{T: math.Round(elapsed), Users: len(users), RPS: roundTo(float64(c.hist.count)/now.Sub(last).Seconds(), 2), Errors: c.errors,
			P50: c.hist.quantile(0.5), P95: c.hist.quantile(0.95), P99: c.hist.quantile(0.99)}
		tl.add(p)
		e.print(loadSecond{State: "running", Run: run, Scenario: sc.Name, ScenarioID: sc.id, Elapsed: elapsed, Planned: planned,
			Progress: roundTo(min(100, elapsed/planned*100), 1), Users: p.Users, RPS: p.RPS, Errors: p.Errors, P50: p.P50, P95: p.P95, P99: p.P99,
			Checks: c.checkShare(), LastError: c.lastErr, Thresholds: e.summarize(sc, &all, run, elapsed, max(peak, len(users))).Thresholds,
			Timeline: tl.points()})
		last = now
	}
	for {
		elapsed := time.Since(start).Seconds()
		over := elapsed >= planned || ctx.Err() != nil
		want := 0
		if !over {
			want = sc.usersAt(elapsed)
		}
		for len(users) < want {
			uctx, cancel := context.WithCancel(ctx)
			users = append(users, cancel)
			wg.Go(func() { e.user(uctx, sc, tr, st) })
		}
		for len(users) > want {
			users[len(users)-1]()
			users = users[:len(users)-1]
		}
		peak = max(peak, len(users))
		if over {
			break
		}
		if now := time.Now(); now.Sub(last) >= time.Second {
			second(now)
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	wg.Wait()
	if now := time.Now(); now.Sub(last) >= 100*time.Millisecond {
		second(now) // the last part of a second
	}
	sum := e.summarize(sc, &st.all, run, time.Since(start).Seconds(), peak)
	if ctx.Err() != nil {
		sum.State = "stopped"
	}
	sum.Timeline = tl.points()
	e.print(sum)
	e.keepResult(sum)
	return sum
}

func (e *loadEngine) summarize(sc *loadScenario, c *loadCount, run int64, took float64, peak int) loadSummary {
	h := &c.hist
	s := loadSummary{Table: "runs", Run: run, Scenario: sc.Name, ScenarioID: sc.id, Duration: roundTo(took, 1), Users: peak, Requests: h.count, Errors: c.errors,
		P50: h.quantile(0.5), P90: h.quantile(0.9), P95: h.quantile(0.95), P99: h.quantile(0.99), Max: roundTo(h.worst, 6),
		Checks: c.checkShare(), LastError: c.lastErr, Passed: h.count > 0, Thresholds: []loadThreshold{}}
	if h.count > 0 {
		s.ErrorShare, s.Avg = roundTo(float64(c.errors)/float64(h.count), 4), roundTo(h.sum/float64(h.count), 6)
	}
	if took > 0 {
		s.RPS = roundTo(float64(h.count)/took, 2)
	}
	values := map[string]float64{"avg": s.Avg, "p50": s.P50, "p90": s.P90, "p95": s.P95, "p99": s.P99, "max": s.Max, "errors": s.ErrorShare, "rps": s.RPS}
	if s.Checks != nil {
		values["checks"] = *s.Checks
	}
	for _, name := range slices.Sorted(maps.Keys(sc.Thresholds)) {
		t := loadThreshold{Name: name, Must: map[bool]string{true: "at most", false: "at least"}[loadLimits[name]], Limit: sc.Thresholds[name], Value: values[name]}
		t.OK = h.count > 0 && (loadLimits[name] && t.Value <= t.Limit || !loadLimits[name] && t.Value >= t.Limit) // no requests passes nothing
		s.Passed = s.Passed && t.OK
		s.Thresholds = append(s.Thresholds, t)
	}
	s.State = map[bool]string{true: "passed", false: "failed"}[s.Passed]
	return s
}

// user is one virtual user: the requests in order, again and again, with its own cookies and extracted values.
func (e *loadEngine) user(ctx context.Context, sc *loadScenario, tr http.RoundTripper, st *loadStats) {
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Transport: tr, Jar: jar, Timeout: time.Duration(sc.Timeout * float64(time.Second))}
	vars := map[string]string{} // its own: extracted values differ between users
	if !sc.plain {
		maps.Copy(vars, e.vars)
	}
	for {
		for i := range sc.Requests {
			q := &sc.Requests[i]
			if ctx.Err() != nil {
				return
			}
			e.request(ctx, client, q, vars, st, sc.Timeout)
			if *q.Think > 0 {
				t := time.NewTimer(time.Duration(*q.Think * float64(time.Second)))
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
			}
		}
	}
}

func (e *loadEngine) request(ctx context.Context, client *http.Client, q *loadRequest, vars map[string]string, st *loadStats, timeout float64) {
	name := cmp.Or(q.Name, q.Method+" "+q.URL)
	req, err := q.request(ctx, vars)
	if err != nil {
		st.add(0, name+": "+err.Error(), false, false)
		return
	}
	t := time.Now()
	resp, err := client.Do(req)
	var body []byte
	if err == nil {
		if q.hasChecks() {
			body, err = io.ReadAll(io.LimitReader(resp.Body, probeMaxBody))
		}
		io.Copy(io.Discard, resp.Body) // the rest, so the connection is used again
		resp.Body.Close()
	}
	d := time.Since(t)
	if ctx.Err() != nil {
		return // stopped: not the server's doing
	}
	errText := ""
	if err != nil {
		errText = name + ": " + sayErr(err, timeout)
	} else if !q.statusOK(resp.StatusCode) {
		errText = fmt.Sprintf("%s: status %d, expected %s", name, resp.StatusCode, q.expected())
	}
	if errText != "" {
		e.hideOnce.Do(func() { e.hide = secretHider(e.vars) })
		errText = e.hide.Replace(errText)
	}
	checked := err == nil && q.hasChecks()
	passed := checked && q.checkBody(body, vars) == nil && q.extract(resp.Header, body, vars) == nil
	st.add(d, errText, checked, passed)
}

// start begins a run of the scenario in text (id: its key in the scenarios table), unless one is going; plain runs it
// without the secrets.
func (e *loadEngine) start(ctx context.Context, text, id string, plain bool) (string, error) {
	sc, err := parseScenario(text, e.maxUsers, e.maxDur)
	if err != nil {
		return "", err
	}
	sc.plain, sc.id = plain, id
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		return "", errors.New("a test is running: stop it first")
	}
	rctx, cancel := context.WithCancel(ctx)
	e.cancel, e.done = cancel, make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		e.execute(rctx, sc)
		e.mu.Lock()
		e.cancel = nil
		e.mu.Unlock()
		cancel()
	}(e.done)
	peak := sc.VUs
	for _, s := range sc.Stages {
		peak = max(peak, s.Target)
	}
	return fmt.Sprintf("Started %s: up to %d users for %s", cmp.Or(sc.Name, "the test"), peak, time.Duration(sc.planned()*float64(time.Second))), nil
}

// loadKeepRuns is how many runs' results the results table keeps; the runs history table keeps them all.
const loadKeepRuns = 50

// scenarioCols are the scenarios table's columns that aren't in a scenario's JSON.
var scenarioCols = []string{"id", "note"}

// scenario finds what Start runs, by a scenario's key or name (none: the only one there is), among its records, or the
// old Scenario setting without them: its JSON, and its key.
func (e *loadEngine) scenario(ctx context.Context, name string) (string, string, error) {
	if e.own == nil {
		if e.setting == "" {
			return "", "", errors.New("there's no scenario: write one in the load module's Scenario setting")
		}
		return e.setting, "", nil
	}
	rows, _, err := e.own.records(ctx, "scenarios")
	if err != nil {
		return "", "", fmt.Errorf("can't read its scenarios: %v", err)
	}
	var names []string
	var row map[string]any
	for _, r := range rows {
		id, _ := r["id"].(string)
		n, _ := r["name"].(string)
		names = append(names, cmp.Or(n, id))
		if name != "" && (id == name || n == name && row == nil) {
			row = r
		}
	}
	switch {
	case name == "" && len(rows) == 1:
		row = rows[0]
	case name == "" && len(rows) == 0:
		return "", "", errors.New("there are no scenarios yet: add one with New scenario")
	case name == "":
		return "", "", fmt.Errorf("which scenario? Say its name: %s", clip(strings.Join(names, ", "), 300))
	case row == nil:
		return "", "", fmt.Errorf("there's no scenario called %q", clip(name, 64))
	}
	sc := maps.Clone(row)
	id, _ := sc["id"].(string)
	for _, k := range scenarioCols {
		delete(sc, k)
	}
	if sc["name"] == nil {
		sc["name"] = id
	}
	b, _ := json.Marshal(sc)
	return string(b), id, nil
}

// moveScenario copies the old Scenario setting into the scenarios table as the row s1, unless that row is there
// already (a move whose setting couldn't be taken away), then takes the setting away. A setting that isn't a JSON
// object, or that the table won't take, stays as it was, and the widget says why.
func (e *loadEngine) moveScenario(ctx context.Context, rows []map[string]any) {
	var sc map[string]any
	dec := json.NewDecoder(strings.NewReader(e.setting))
	dec.UseNumber() // as the records API reads a body
	err := dec.Decode(&sc)
	if err == nil && sc == nil {
		err = errors.New("it's empty")
	}
	if err == nil && !slices.ContainsFunc(rows, func(r map[string]any) bool { return r["id"] == "s1" }) {
		row := maps.Clone(sc)
		row["id"] = "s1"
		if row["name"] == nil {
			row["name"] = "Scenario"
		}
		err = e.own.batch(ctx, "scenarios", []map[string]any{row}, nil)
	}
	if err != nil {
		e.problem = clip("Its old Scenario setting stays as it was, as it couldn't be moved into its scenarios: "+err.Error(), 400)
		return
	}
	e.setting = ""
	if err := e.own.dropSetting(ctx, "scenario"); err != nil {
		log.Printf("load: %v", err) // it's in the records: the next start tries again
	}
}

// keepResult keeps a run's summary in the results table, with the last loadKeepRuns before it.
func (e *loadEngine) keepResult(s loadSummary) {
	if e.own == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // a run stopped with the engine is kept too
	defer cancel()
	row := map[string]any{
		"id":  fmt.Sprintf("%013d", 9999999999999-s.Run), // newest first in key order, as tables list them
		"run": s.Run, "scenario": s.Scenario, "scenario_id": s.ScenarioID, "state": s.State, "passed": s.Passed, "duration": s.Duration,
		"users": s.Users, "requests": s.Requests, "errors": s.Errors, "errors_pct": roundTo(s.ErrorShare*100, 2), "rps": s.RPS,
		"p50": s.P50, "p95": s.P95, "p99": s.P99, "max": s.Max, "thresholds": s.Thresholds, "last_error": s.LastError,
	}
	if s.Checks != nil {
		row["checks_pct"] = roundTo(*s.Checks*100, 2)
	}
	old, _, err := e.own.records(ctx, "results")
	var del []string
	for i, r := range old {
		if id, _ := r["id"].(string); i >= loadKeepRuns-1 {
			del = append(del, id)
		}
	}
	if err = cmp.Or(err, e.own.batch(ctx, "results", []map[string]any{row}, del)); err != nil {
		log.Printf("load: keeping the run's result: %v", err)
	}
}

// stop ends the run going; its summary follows.
func (e *loadEngine) stop() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel == nil {
		return "", errors.New("no test is running")
	}
	e.cancel()
	return "Stopping the test", nil
}

// engineDir is the folder of an engine's control socket (kind: load, probe): the module's own $UNIDASH_STATE, private
// to the service and given to its actions too, or without one a folder in /tmp named after the module's key, so that
// only its own actions find it. In a shared /tmp another user could make that folder first.
func engineDir(kind, token string) string {
	if d := os.Getenv("UNIDASH_STATE"); d != "" && len(d) < 90 { // a socket's path has room for about 100 bytes
		return d
	}
	sum := sha256.Sum256([]byte("unidash " + kind + " " + token))
	return filepath.Join(os.TempDir(), "unidash-"+kind+"-"+hex.EncodeToString(sum[:8]))
}

// serveSocket answers an engine's actions on control.sock in dir: a line each, a command and its argument, answered
// with a line, an error as "error: …". handle may take up to wait.
func serveSocket(ctx context.Context, dir string, wait time.Duration, handle func(cmd, arg string) (string, error)) error {
	sock := filepath.Join(dir, "control.sock")
	os.Remove(sock) // left by the engine before this one
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false) // the next engine may already have its own there
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.SetDeadline(time.Now().Add(5 * time.Second))
				line, _ := bufio.NewReader(io.LimitReader(c, 256<<10)).ReadString('\n')
				cmd, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
				c.SetDeadline(time.Now().Add(wait + 5*time.Second))
				reply, err := handle(cmd, arg)
				if err != nil {
					reply = "error: " + err.Error()
				}
				io.WriteString(c, strings.ReplaceAll(reply, "\n", " ")+"\n")
			}()
		}
	}()
	return nil
}

// tellSocket sends a command to the running engine (who: what to call it in errors) and returns its reply, waiting
// up to wait.
func tellSocket(dir, who, line string, wait time.Duration) (string, error) {
	if err := privateDir(dir, 0o022); err != nil { // a folder someone else may write: its socket may not be the engine's
		return "", fmt.Errorf("%s isn't running: %v", who, err)
	}
	c, err := net.DialTimeout("unix", filepath.Join(dir, "control.sock"), 3*time.Second)
	if err != nil {
		return "", fmt.Errorf("%s isn't running: %v", who, err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(wait))
	fmt.Fprintf(c, "%s\n", strings.ReplaceAll(line, "\n", " "))
	reply, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("no answer from %s: %v", who, err)
	}
	reply = strings.TrimSpace(reply)
	if msg, ok := strings.CutPrefix(reply, "error: "); ok {
		return "", errors.New(msg)
	}
	return reply, nil
}

// listen answers the actions: "start-row <a scenario's key or name>" (one of its records, with the secrets; none:
// its only one), "start-plain <scenario as one line of JSON>" (given with the press: without them) and "stop".
func (e *loadEngine) listen(ctx context.Context, dir string) error {
	return serveSocket(ctx, dir, 5*time.Second, func(cmd, arg string) (string, error) {
		switch cmd {
		case "start-row":
			text, id, err := e.scenario(ctx, arg)
			if err != nil {
				return "", err
			}
			return e.start(ctx, text, id, false)
		case "start-plain":
			return e.start(ctx, arg, "", true)
		case "stop":
			return e.stop()
		}
		return "", fmt.Errorf("unknown command %q: use start or stop", cmd)
	})
}

func loadDir(token string) string { return engineDir("load", token) }

func tellLoad(dir, cmd, arg string) (string, error) {
	return tellSocket(dir, "the load module", cmd+" "+arg, 10*time.Second)
}

func loadCmd(args []string) {
	if len(args) > 0 && (args[0] == "start" || args[0] == "stop") { // an action, for the running engine
		token := os.Getenv("UNIDASH_TOKEN")
		if token == "" {
			log.Fatal("unidash load start and stop are the load module's actions: they need UNIDASH_TOKEN")
		}
		var arg bytes.Buffer
		cmd := args[0]
		if text := strings.TrimSpace(os.Getenv("ARG_SCENARIO")); cmd == "start" && strings.HasPrefix(text, "{") {
			cmd = "start-plain"                                      // anyone who may press Start can write it, so it doesn't get the secrets
			if err := json.Compact(&arg, []byte(text)); err != nil { // one line, for the socket
				fmt.Fprintln(os.Stderr, "the scenario isn't valid JSON:", err)
				os.Exit(1)
			}
		} else if cmd == "start" {
			cmd = "start-row" // one of its scenarios, by its key or name; none: its only one
			arg.WriteString(text)
		}
		reply, err := tellLoad(loadDir(token), cmd, arg.String())
		if err != nil {
			fmt.Fprintln(os.Stderr, err) // the widget shows it as it is
			os.Exit(1)
		}
		fmt.Println(reply)
		return
	}
	fs := flag.NewFlagSet("load", flag.ExitOnError)
	file := fs.String("run", "", "run the scenario in this file once, print its messages and exit: 0 if it passed")
	fs.Parse(args)
	vars, err := parseSecrets(os.Getenv("SETTING_SECRETS"))
	if err != nil {
		log.Fatalf("load: %v", err)
	}
	limit := func(key string, def float64) float64 {
		if v, err := strconv.ParseFloat(os.Getenv(key), 64); err == nil && v > 0 {
			return v
		}
		return def
	}
	e := &loadEngine{out: os.Stdout, vars: vars, maxUsers: int(limit("SETTING_MAX_USERS", 50)), maxDur: limit("SETTING_MAX_DURATION", 600)}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *file != "" {
		b, err := os.ReadFile(*file)
		if err != nil {
			log.Fatalf("load: %v", err)
		}
		sc, err := parseScenario(string(b), e.maxUsers, e.maxDur)
		if err != nil {
			log.Fatalf("load: %v", err)
		}
		if e.execute(ctx, sc).State != "passed" {
			os.Exit(1)
		}
		return
	}
	token := os.Getenv("UNIDASH_TOKEN")
	if token == "" {
		log.Fatal("unidash load runs as the load module, which gives it UNIDASH_TOKEN; or give it -run FILE")
	}
	e.setting = strings.TrimSpace(os.Getenv("SETTING_SCENARIO"))
	if own := (&ownAPI{base: os.Getenv("UNIDASH_URL"), token: token, module: "load"}); own.base != "" {
		if rows, has, err := own.records(ctx, "scenarios"); has { // else an older module.json: Start runs the setting
			e.own = own
			switch {
			case err != nil:
				e.problem = clip("can't read its scenarios: "+err.Error(), 300) // Start reads them again
			case e.setting != "":
				e.moveScenario(ctx, rows)
			}
		}
	}
	dir := loadDir(token)
	if err := ownDir(dir); err != nil {
		log.Fatalf("load: start and stop can't reach it: %v", err)
	}
	if err := e.listen(ctx, dir); err != nil {
		log.Fatalf("load: start and stop can't reach it: %v", err)
	}
	idle := map[string]any{"state": "idle", "users": 0, "rps": 0, "errors": 0} // nobody's loading anything: the charts over time say so
	if e.problem != "" {
		idle["problem"] = e.problem
	}
	e.print(idle)
	<-ctx.Done()
	e.mu.Lock()
	done := e.done
	e.mu.Unlock()
	if done != nil { // the run stops with ctx: print its summary before going
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}
