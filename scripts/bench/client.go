package main

// client.go: the load, run inside a container on the servers' Docker network (`bench client MODE …`), so traffic
// never goes through Docker Desktop's port forwarding. Each mode prints one JSON result on stdout.

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxBatch = 1 << 20 // bytes of lines in one push, as Alloy's loki.write batches (batch_size 1 MiB, batch_wait 1s)

var httpc = &http.Client{Timeout: 10 * time.Minute, Transport: &http.Transport{MaxIdleConnsPerHost: 256}}

func clientCmd(args []string) {
	if len(args) == 0 {
		log.Fatal("client wait|setup|ingest|fill|query|tail|fetch [flags]")
	}
	mode := args[0]
	fs := flag.NewFlagSet("client "+mode, flag.ExitOnError)
	base := fs.String("url", "", "server URL")
	kind := fs.String("kind", "loki", "loki or unidash")
	token := fs.String("token", "", "UniDash API token")
	path := fs.String("path", "/ready", "wait: the path that answers 200 once ready")
	profile := fs.String("profile", "server", "setup: UniDash's rules profile")
	rules := fs.String("rules", "{}", "setup: rules to set on top of the profile, as JSON")
	rate := fs.Float64("rate", 1000, "ingest, tail: lines a second")
	dur := fs.Duration("dur", 30*time.Second, "ingest, tail: how long")
	workers := fs.Int("workers", 16, "senders at once (each owns its share of the streams, as one shipper would)")
	seed := fs.Int64("seed", 1, "data seed")
	size := fs.Int64("bytes", 1<<30, "fill: raw bytes of lines to push")
	span := fs.Duration("span", 26*time.Hour, "fill: the time the lines cover")
	end := fs.Int64("end", 0, "fill: the newest line's time, unix ns (default now)")
	slice := fs.Int("slice", 0, "fill: which part of the span to push")
	slices := fs.Int("slices", 1, "fill: the span's parts (the server cuts its chunks between parts)")
	query := fs.String("q", "", "query, tail: LogQL")
	start := fs.Int64("start", 0, "query: from, unix ns")
	stop := fs.Int64("stop", 0, "query: to, unix ns")
	step := fs.String("step", "", "query: step, for metric queries")
	limit := fs.Int("limit", 1000, "query: lines")
	n := fs.Int("n", 1, "query: runs; tail: clients")
	match := fs.String("match", "", "tail: the services the tail query picks, separated by commas")
	out := fs.String("out", "", "fetch: file to write")
	method := fs.String("method", "GET", "fetch: HTTP method")
	fs.Parse(args[1:])
	auth := func(r *http.Request) {
		if *token != "" {
			r.Header.Set("Authorization", "Bearer "+*token)
		}
	}
	var res any
	switch mode {
	case "wait":
		res = waitReady(*base + *path)
	case "setup":
		res = setupUniDash(*base, os.Getenv("BENCH_PASSWORD"), *profile, *rules)
	case "ingest":
		res = ingest(*base, auth, *rate, *dur, *workers, *seed)
	case "fill":
		if *end == 0 {
			*end = time.Now().UnixNano()
		}
		res = fill(*base, auth, *size, *span, *end, *workers, *seed, *slice, *slices)
	case "query":
		res = runQuery(*base, auth, *query, *start, *stop, *step, *limit, *n)
	case "tail":
		res = tailTest(*base, *kind, *token, auth, *query, strings.Split(*match, ","), *n, *rate, *dur, *seed)
	case "fetch":
		req, _ := http.NewRequest(*method, *base, nil)
		resp, err := httpc.Do(req)
		if err != nil {
			log.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			log.Fatalf("%s: %s", resp.Status, b)
		}
		if err := os.WriteFile(*out, b, 0o644); err != nil {
			log.Fatal(err)
		}
		res = map[string]int{"bytes": len(b)}
	default:
		log.Fatalf("no mode %q", mode)
	}
	json.NewEncoder(os.Stdout).Encode(res)
}

func waitReady(u string) map[string]any {
	start := time.Now()
	for time.Since(start) < 10*time.Minute {
		resp, err := http.Get(u)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return map[string]any{"ms": time.Since(start).Milliseconds()}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	log.Fatalf("%s not ready after 10 minutes", u)
	return nil
}

// setupUniDash logs in as admin, sets the rules (the profile's log store limits, then rules on top) and makes an
// API token for pushes and queries.
func setupUniDash(base, password, profile, rules string) map[string]any {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: time.Minute}
	call := func(method, path string, in, out any) {
		var body io.Reader
		if in != nil {
			b, _ := json.Marshal(in)
			body = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, base+path, body)
		resp, err := c.Do(req)
		if err != nil {
			log.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			log.Fatalf("%s %s: %s %s", method, path, resp.Status, b)
		}
		if out != nil {
			json.Unmarshal(b, out)
		}
	}
	call("POST", "/api/login", map[string]string{"user": "admin", "password": password}, nil)
	var cur map[string]any
	var profiles map[string]map[string]any
	call("GET", "/api/rules", nil, &cur)
	call("GET", "/api/rules/profiles", nil, &profiles)
	p, ok := profiles[profile]
	if !ok {
		log.Fatalf("no profile %q", profile)
	}
	for k, v := range p { // a profile only fills in the log store's limits; its other fields are zero
		if v != nil && v != "" && v != float64(0) && v != false {
			cur[k] = v
		}
	}
	var more map[string]any
	if err := json.Unmarshal([]byte(rules), &more); err != nil {
		log.Fatal(err)
	}
	for k, v := range more {
		cur[k] = v
	}
	cur["profile"] = profile
	call("PUT", "/api/rules", cur, nil)
	var tok struct{ Token string }
	call("POST", "/api/tokens", map[string]string{"name": "bench", "user": "admin", "scope": "full"}, &tok)
	return map[string]any{"token": tok.Token, "rules": cur}
}

// ---- pushing

type pushStats struct {
	Lines, Bytes, Pushes, Errors, Retries int64
	ErrSample                             string    `json:",omitempty"`
	lat                                   []float64 // ms
}

func (p *pushStats) add(q *pushStats) {
	p.Lines += q.Lines
	p.Bytes += q.Bytes
	p.Pushes += q.Pushes
	p.Errors += q.Errors
	p.Retries += q.Retries
	if p.ErrSample == "" {
		p.ErrSample = q.ErrSample
	}
	p.lat = append(p.lat, q.lat...)
}

// push sends one request; the error says why it didn't go in.
func push(ctx context.Context, base string, auth func(*http.Request), body []byte) (time.Duration, error) {
	req, _ := http.NewRequestWithContext(ctx, "POST", base+"/loki/api/v1/push", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-protobuf")
	auth(req)
	t0 := time.Now()
	resp, err := httpc.Do(req)
	if err != nil {
		return time.Since(t0), err
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	d := time.Since(t0)
	if resp.StatusCode >= 300 {
		return d, fmt.Errorf("%s: %.200s", resp.Status, b)
	}
	return d, nil
}

// senders runs fn for each of n senders, each with its own generator over its share of the streams, and adds up
// what they pushed. fn gets the sender's share of the total weight.
func senders(n int, seed int64, fn func(w int, g *gen, share float64, st *pushStats)) (*pushStats, []benchStream) {
	all := benchStreams()
	parts := partition(all, n)
	total := 0.0
	for _, s := range all {
		total += s.weight
	}
	stats := make([]pushStats, n)
	var wg sync.WaitGroup
	for w := range n {
		wg.Go(func() {
			g := newGen(seed*1000+int64(w), all, parts[w])
			fn(w, g, g.weight()/total, &stats[w])
		})
	}
	wg.Wait()
	sum := &pushStats{}
	for w := range stats {
		sum.add(&stats[w])
	}
	return sum, all
}

type ingestResult struct {
	Target, Achieved, MBps float64 // lines a second asked and pushed, and the raw MB a second pushed
	Seconds                float64
	P50, P99, Max          float64 // push latency, ms
	pushStats
}

// ingest pushes rate lines a second for dur, dating lines when they're sent. A sender that falls behind sends its
// next batch at once, so the rate it reaches says how much the server takes.
func ingest(base string, auth func(*http.Request), rate float64, dur time.Duration, workers int, seed int64) ingestResult {
	start := time.Now()
	deadline := start.Add(dur)
	// a server that stalls (Loki at its memory limit, say) mustn't stretch the step: a push still out 10 s after it is an error
	pushCtx, cancel := context.WithDeadline(context.Background(), deadline.Add(10*time.Second))
	defer cancel()
	st, _ := senders(workers, seed, func(_ int, g *gen, share float64, st *pushStats) {
		per := rate * share // this sender's lines a second
		var b batch
		var last int64
		sent := 0.0
		for {
			due := start.Add(time.Duration(sent / per * float64(time.Second)))
			if !due.Before(deadline) || time.Now().After(deadline) {
				return
			}
			time.Sleep(time.Until(due))
			b.reset()
			for want := max(1, int(per)); len(b.lines) < want && b.bytes < maxBatch; {
				from := len(b.arena)
				var s int
				b.arena, s = g.next(b.arena, 0, false)
				b.lines = append(b.lines, batchLine{stream: s, from: from, to: len(b.arena)})
				b.bytes += len(b.arena) - from
			}
			t := max(time.Now().UnixNano(), last+1)
			body := b.pushRequest(g.all, func(i int) int64 { return t + int64(i) })
			last = t + int64(len(b.lines))
			d, err := push(pushCtx, base, auth, body)
			st.Pushes++
			st.lat = append(st.lat, float64(d.Microseconds())/1000)
			if err != nil {
				st.Errors++
				st.ErrSample = err.Error()
			} else {
				st.Lines += int64(len(b.lines))
				st.Bytes += int64(b.bytes)
			}
			sent += float64(len(b.lines))
		}
	})
	secs := max(time.Since(start), dur).Seconds() // the last batch, sent before the end, holds lines for up to a second after it
	p50, p99, mx := percentiles(st.lat)
	return ingestResult{Target: rate, Achieved: float64(st.Lines) / secs, MBps: float64(st.Bytes) / secs / 1e6, Seconds: secs, P50: p50, P99: p99, Max: mx, pushStats: *st}
}

type fillResult struct {
	Lines, Bytes, Needles int64
	From, To              int64 // the lines' times, unix ns
	Seconds, LinesPerSec  float64
	MBps                  float64
	P50, P99, Max         float64
	pushStats
}

// fill pushes part slice of slices of size raw bytes of lines covering span up to end, as fast as the server takes
// them, each sender's lines evenly spread over the part; a failed push is tried again (up to 20 times) so every
// line goes in. About ten lines of the whole span carry the needle id.
func fill(base string, auth func(*http.Request), size int64, span time.Duration, end int64, workers int, seed int64, slice, slices int) fillResult {
	// how many lines size bytes is, from a sample of the same lines
	all := benchStreams()
	every := make([]int, len(all))
	for i := range every {
		every[i] = i
	}
	g0 := newGen(seed*1000+999, all, every)
	var sample []byte
	for range 20000 {
		sample, _ = g0.next(sample, 0, false)
	}
	lines := size * 20000 / int64(len(sample))
	partSpan := int64(span) / int64(slices)
	from := end - int64(span) + int64(slice)*partSpan
	var needles int64
	var nmu sync.Mutex
	start := time.Now()
	st, _ := senders(workers, seed*100+int64(slice), func(w int, g *gen, share float64, st *pushStats) {
		mine := int64(float64(lines) * share / float64(slices))
		step := float64(partSpan) / float64(mine)
		nth := max(1, mine*int64(slices)/10)
		var b batch
		for j := int64(0); j < mine; {
			b.reset()
			for ; j < mine && b.bytes < maxBatch; j++ {
				off := len(b.arena)
				needle := w == 0 && (int64(slice)*mine+j)%nth == nth/2
				var s int
				b.arena, s = g.next(b.arena, 0, needle)
				b.lines = append(b.lines, batchLine{stream: s, from: off, to: len(b.arena), ts: from + int64(float64(j)*step)})
				b.bytes += len(b.arena) - off
				if needle {
					nmu.Lock()
					needles++
					nmu.Unlock()
				}
			}
			body := b.pushRequest(g.all, nil)
			for try := 0; ; try++ {
				d, err := push(context.Background(), base, auth, body)
				st.Pushes++
				st.lat = append(st.lat, float64(d.Microseconds())/1000)
				if err == nil {
					break
				}
				st.ErrSample = err.Error()
				if try == 20 {
					st.Errors++
					break
				}
				st.Retries++
				time.Sleep(time.Duration(try+1) * 500 * time.Millisecond)
			}
			st.Lines += int64(len(b.lines))
			st.Bytes += int64(b.bytes)
		}
	})
	secs := time.Since(start).Seconds()
	p50, p99, mx := percentiles(st.lat)
	return fillResult{Lines: st.Lines, Bytes: st.Bytes, Needles: needles, From: from, To: from + partSpan, Seconds: secs,
		LinesPerSec: float64(st.Lines) / secs, MBps: float64(st.Bytes) / secs / 1e6, P50: p50, P99: p99, Max: mx, pushStats: *st}
}

// ---- queries

type queryRun struct {
	TTFB, Total    float64 // ms: to the response's first byte, and to its last
	Status         int
	Kind           string // streams, matrix…
	Results        int    // lines, or series
	Points         int    // a matrix's points
	BytesProcessed int64  // as the server counts them
	LinesProcessed int64
	Error          string `json:",omitempty"`
}

func runQuery(base string, auth func(*http.Request), q string, from, to int64, step string, limit, n int) []queryRun {
	v := url.Values{"query": {q}, "start": {strconv.FormatInt(from, 10)}, "end": {strconv.FormatInt(to, 10)},
		"limit": {strconv.Itoa(limit)}, "direction": {"backward"}}
	if step != "" {
		v.Set("step", step)
	}
	var out []queryRun
	for range n {
		var r queryRun
		var first time.Time
		req, _ := http.NewRequest("GET", base+"/loki/api/v1/query_range?"+v.Encode(), nil)
		auth(req)
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotFirstResponseByte: func() { first = time.Now() }}))
		t0 := time.Now()
		resp, err := httpc.Do(req)
		if err != nil {
			r.Error = err.Error()
			out = append(out, r)
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		r.Total = ms(time.Since(t0))
		r.TTFB = ms(first.Sub(t0))
		r.Status = resp.StatusCode
		var res struct {
			Data struct {
				ResultType string            `json:"resultType"`
				Result     []json.RawMessage `json:"result"`
				Stats      struct {
					Summary struct {
						TotalBytesProcessed int64 `json:"totalBytesProcessed"`
						TotalLinesProcessed int64 `json:"totalLinesProcessed"`
					} `json:"summary"`
				} `json:"stats"`
			} `json:"data"`
		}
		if resp.StatusCode != 200 || json.Unmarshal(body, &res) != nil {
			r.Error = fmt.Sprintf("%.300s", body)
		}
		r.Kind = res.Data.ResultType
		r.BytesProcessed, r.LinesProcessed = res.Data.Stats.Summary.TotalBytesProcessed, res.Data.Stats.Summary.TotalLinesProcessed
		for _, x := range res.Data.Result {
			var s struct {
				Values []json.RawMessage `json:"values"`
			}
			json.Unmarshal(x, &s)
			if r.Kind == "streams" {
				r.Results += len(s.Values)
			} else {
				r.Results++
				r.Points += len(s.Values)
			}
		}
		out = append(out, r)
	}
	return out
}

// ---- live

type tailResult struct {
	Clients                              int
	Rate                                 float64
	Pushed, Matched, Delivered, Expected int64
	P50, P99, Max                        float64  // ms from the push being sent to the line reaching a tail
	Errors                               []string `json:",omitempty"`
	PushErrors                           int64
	Dropped                              int64 // lines the server said its tails left out (Loki's dropped_entries)
}

// tailTest starts n tails of query, then pushes rate lines a second for dur in small batches, dated as they're sent,
// and measures how long lines take to reach the tails.
func tailTest(base, kind, token string, auth func(*http.Request), query string, match []string, n int, rate float64, dur time.Duration, seed int64) tailResult {
	res := tailResult{Clients: n, Rate: rate}
	var mu sync.Mutex
	var lat []float64
	var errs []string
	readies := make([]chan struct{}, n)
	for i := range n {
		readies[i] = make(chan struct{})
		go func() {
			got := func(ts int64) {
				d := float64(time.Now().UnixNano()-ts) / 1e6
				mu.Lock()
				lat = append(lat, d)
				mu.Unlock()
			}
			var err error
			if kind == "loki" {
				err = tailLoki(base, query, readies[i], got, func(n int) {
					mu.Lock()
					res.Dropped += int64(n)
					mu.Unlock()
				})
			} else {
				err = tailUniDash(base, token, query, readies[i], got)
			}
			mu.Lock()
			errs = append(errs, err.Error())
			mu.Unlock()
		}()
	}
	for _, r := range readies {
		select {
		case <-r:
		case <-time.After(30 * time.Second):
			log.Print("a tail didn't start in 30 seconds")
		}
	}
	time.Sleep(2 * time.Second) // Loki's querier registers the tail with the ingesters meanwhile
	mu.Lock()
	lat, res.Dropped = lat[:0], 0
	mu.Unlock()
	picked := map[int]bool{}
	for i, s := range services {
		picked[i] = slices.Contains(match, s)
	}
	start := time.Now()
	var matched int64
	var mmu sync.Mutex
	st, _ := senders(4, seed, func(_ int, g *gen, share float64, st *pushStats) {
		per := rate * share
		var b batch
		var last int64
		sent := 0.0
		for {
			due := start.Add(time.Duration(sent / per * float64(time.Second)))
			if time.Since(start) > dur {
				return
			}
			time.Sleep(time.Until(due))
			b.reset()
			for want := max(1, int(per/10)); len(b.lines) < want; { // a tenth of a second's lines
				off := len(b.arena)
				var s int
				b.arena, s = g.next(b.arena, 0, false)
				b.lines = append(b.lines, batchLine{stream: s, from: off, to: len(b.arena)})
				if picked[g.all[s].svc] {
					mmu.Lock()
					matched++
					mmu.Unlock()
				}
			}
			t := max(time.Now().UnixNano(), last+1)
			body := b.pushRequest(g.all, func(i int) int64 { return t + int64(i) })
			last = t + int64(len(b.lines))
			if _, err := push(context.Background(), base, auth, body); err != nil {
				st.Errors++
				st.ErrSample = err.Error()
			}
			st.Lines += int64(len(b.lines))
			sent += float64(len(b.lines))
		}
	})
	time.Sleep(5 * time.Second) // stragglers
	mu.Lock()
	defer mu.Unlock()
	res.Pushed, res.Matched, res.PushErrors = st.Lines, matched, st.Errors
	res.Delivered, res.Expected = int64(len(lat)), matched*int64(n)
	res.P50, res.P99, res.Max = percentiles(lat)
	res.Errors = errs
	return res
}

func ms(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/10) / 100 }

// percentiles returns the median, 99th percentile and maximum.
func percentiles(xs []float64) (p50, p99, mx float64) {
	if len(xs) == 0 {
		return 0, 0, 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	at := func(p float64) float64 { return s[min(len(s)-1, int(p*float64(len(s))))] }
	return at(.5), at(.99), s[len(s)-1]
}
