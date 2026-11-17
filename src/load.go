package unidash

// unidash load: load tests, for the load module. Its run script runs "unidash load", which waits for runs and prints
// {"state": "idle"}; the module's actions run "unidash load start" and "unidash load stop", which tell it through a
// Unix socket in a private folder named after a hash of the module's key, as the scheduler's actions do. start takes
// the scenario in $ARG_SCENARIO (run without the Secrets setting's values), else $SETTING_SCENARIO. While a run goes
// it prints a message every second:
//
//	{"state": "running", "run": 1763200000000, "scenario": "shop", "elapsed": 12, "planned": 100, "users": 12,
//	 "rps": 48, "errors": 0, "p50": 0.021, "p95": 0.06, "p99": 0.09, "checks": 1}
//
// and when it ends, a summary saved in the module's runs table:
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

	plain bool // given with the press, not the admin's setting: runs without the Secrets setting's values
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
	State     string   `json:"state"`
	Run       int64    `json:"run"`
	Scenario  string   `json:"scenario,omitempty"`
	Elapsed   float64  `json:"elapsed"`
	Planned   float64  `json:"planned"`
	Users     int      `json:"users"`
	RPS       float64  `json:"rps"`
	Errors    int      `json:"errors"`
	P50       float64  `json:"p50"`
	P95       float64  `json:"p95"`
	P99       float64  `json:"p99"`
	Checks    *float64 `json:"checks,omitempty"`
	LastError string   `json:"last_error,omitempty"`
}

type loadSummary struct {
	Table      string          `json:"table"`
	State      string          `json:"state"`
	Run        int64           `json:"run"`
	Scenario   string          `json:"scenario,omitempty"`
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
}

type loadThreshold struct {
	Name  string  `json:"name"`
	Limit float64 `json:"limit"`
	Value float64 `json:"value"`
	OK    bool    `json:"ok"`
}

type loadEngine struct {
	out      io.Writer
	vars     map[string]string // the secrets
	maxUsers int
	maxDur   float64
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
	peak := 0
	start := time.Now()
	last := start
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	second := func(now time.Time) {
		st.mu.Lock()
		c := st.sec
		st.sec = loadCount{}
		st.mu.Unlock()
		e.print(loadSecond{State: "running", Run: run, Scenario: sc.Name, Elapsed: roundTo(now.Sub(start).Seconds(), 1), Planned: planned,
			Users: len(users), RPS: roundTo(float64(c.hist.count)/now.Sub(last).Seconds(), 2), Errors: c.errors,
			P50: c.hist.quantile(0.5), P95: c.hist.quantile(0.95), P99: c.hist.quantile(0.99), Checks: c.checkShare(), LastError: c.lastErr})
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
	e.print(sum)
	return sum
}

func (e *loadEngine) summarize(sc *loadScenario, c *loadCount, run int64, took float64, peak int) loadSummary {
	h := &c.hist
	s := loadSummary{Table: "runs", Run: run, Scenario: sc.Name, Duration: roundTo(took, 1), Users: peak, Requests: h.count, Errors: c.errors,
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
		t := loadThreshold{Name: name, Limit: sc.Thresholds[name], Value: values[name]}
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

// start begins a run of the scenario in text, unless one is going; plain runs it without the secrets.
func (e *loadEngine) start(ctx context.Context, text string, plain bool) (string, error) {
	sc, err := parseScenario(text, e.maxUsers, e.maxDur)
	if err != nil {
		return "", err
	}
	sc.plain = plain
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

// loadDir is the engine's folder: the module's own $UNIDASH_STATE, private to the service and given to its actions
// too, or without one a folder in /tmp named after the module's key, so that only its own actions find it. In a
// shared /tmp another user could make that folder first.
func loadDir(token string) string {
	if d := os.Getenv("UNIDASH_STATE"); d != "" && len(d) < 90 { // a socket's path has room for about 100 bytes
		return d
	}
	sum := sha256.Sum256([]byte("unidash load " + token))
	return filepath.Join(os.TempDir(), "unidash-load-"+hex.EncodeToString(sum[:8]))
}

// listen answers the actions: "start <scenario as one line of JSON>", "start-plain <scenario>" (without the secrets)
// and "stop".
func (e *loadEngine) listen(ctx context.Context, dir string) error {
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
				var reply string
				var err error
				switch cmd {
				case "start", "start-plain":
					reply, err = e.start(ctx, arg, cmd == "start-plain")
				case "stop":
					reply, err = e.stop()
				default:
					err = fmt.Errorf("unknown command %q: use start or stop", cmd)
				}
				if err != nil {
					reply = "error: " + err.Error()
				}
				io.WriteString(c, reply+"\n")
			}()
		}
	}()
	return nil
}

// tellLoad sends a command to the running engine and returns its reply.
func tellLoad(dir, cmd, arg string) (string, error) {
	if err := privateDir(dir, 0o022); err != nil { // a folder someone else may write: its socket may not be the engine's
		return "", fmt.Errorf("the load module isn't running: %v", err)
	}
	c, err := net.DialTimeout("unix", filepath.Join(dir, "control.sock"), 3*time.Second)
	if err != nil {
		return "", fmt.Errorf("the load module isn't running: %v", err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "%s %s\n", cmd, arg)
	reply, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("no answer from the load module: %v", err)
	}
	reply = strings.TrimSpace(reply)
	if msg, ok := strings.CutPrefix(reply, "error: "); ok {
		return "", errors.New(msg)
	}
	return reply, nil
}

func loadCmd(args []string) {
	if len(args) > 0 && (args[0] == "start" || args[0] == "stop") { // an action, for the running engine
		token := os.Getenv("UNIDASH_TOKEN")
		if token == "" {
			log.Fatal("unidash load start and stop are the load module's actions: they need UNIDASH_TOKEN")
		}
		var arg bytes.Buffer
		cmd := args[0]
		if cmd == "start" {
			text, setting := strings.TrimSpace(os.Getenv("ARG_SCENARIO")), strings.TrimSpace(os.Getenv("SETTING_SCENARIO"))
			if text != "" && text != setting {
				cmd = "start-plain" // anyone who may press Start can write it, so it doesn't get the admin's secrets
			}
			text = cmp.Or(text, setting)
			if text == "" {
				fmt.Fprintln(os.Stderr, "there's no scenario: write one in the load module's Scenario setting")
				os.Exit(1)
			}
			if err := json.Compact(&arg, []byte(text)); err != nil { // one line, for the socket
				fmt.Fprintln(os.Stderr, "the scenario isn't valid JSON:", err)
				os.Exit(1)
			}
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
	dir := loadDir(token)
	if err := ownDir(dir); err != nil {
		log.Fatalf("load: start and stop can't reach it: %v", err)
	}
	if err := e.listen(ctx, dir); err != nil {
		log.Fatalf("load: start and stop can't reach it: %v", err)
	}
	e.print(map[string]string{"state": "idle"})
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
