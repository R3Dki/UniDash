package main

// run.go: the benchmark itself, run on the host: it builds UniDash and the client, starts each server in a
// container with a class's CPU and memory limits, runs the client's phases against it in another container on the
// same Docker network, and keeps the results in <work>/quick.json, or <work>/results.json for -full (see report.go).
// The quick run (the default) fits in 10 minutes; -full is the long one the write-up's tables came from (hours).

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"
)

//go:embed loki.yaml
var lokiYAML string

const (
	srvName = "ubench-srv"
	netName = "ubench"
	volName = "ubench-data"
	alpine  = "alpine:3.22"
	lokiImg = "grafana/loki:latest"
)

type target struct {
	Name       string
	Loki       bool
	Durability string // UniDash's
}

var targets = map[string]target{"unidash-safe": {"unidash-safe", false, "safe"}, "unidash-fast": {"unidash-fast", false, "fast"}, "loki": {"loki", true, ""}}

type class struct {
	Name, CPUs, Mem string
	Profile         string    // UniDash's rules profile
	GB              float64   // raw data for storage and queries
	QuickGB         float64   // the same, for the quick run
	Rates           []float64 // ingest steps, lines a second (-full; the quick run pushes as fast as it can)
	CacheMB         int       // results cache: UniDash's profile's, and Loki's the same
}

var classes = map[string]class{
	"server": {"server", "4", "4g", "server", 3, 1, []float64{5e3, 10e3, 20e3, 40e3, 60e3, 80e3, 100e3, 130e3, 160e3, 200e3, 250e3, 300e3, 400e3, 500e3, 600e3, 800e3}, 256},
	"pi":     {"pi", "1", "1g", "small", 1, 0.3, []float64{1e3, 2e3, 5e3, 10e3, 15e3, 20e3, 30e3, 40e3, 60e3, 80e3, 100e3, 130e3, 160e3, 200e3}, 16},
}

// The queries, as Grafana sends them: log queries newest first with a limit of 1000, metric queries with a step.
type benchQuery struct {
	Name, Q string
	Hours   int
	Step    string
}

func benchQueries() []benchQuery {
	return []benchQuery{
		{"selector 1h", `{service_name="search"}`, 1, ""},
		{"selector 24h", `{service_name="search"}`, 24, ""},
		{`|= "error" 1h`, `{job="bench"} |= "error"`, 1, ""},
		{`|= "error" 24h`, `{job="bench"} |= "error"`, 24, ""},
		{"regex 1h", `{job="bench"} |~ "(?i)timed? ?out|refused"`, 1, ""},
		{"regex 24h", `{job="bench"} |~ "(?i)timed? ?out|refused"`, 24, ""},
		{"json status>=500 1h", `{service_name="search"} | json | status >= 500`, 1, ""},
		{"json status>=500 24h", `{service_name="search"} | json | status >= 500`, 24, ""},
		{"needle 1h", `{job="bench"} |= "` + needleID + `"`, 1, ""},
		{"needle 24h (full scan)", `{job="bench"} |= "` + needleID + `"`, 24, ""},
		{"count by level 24h", `sum by (level) (count_over_time({job="bench"}[1m]))`, 24, "60s"},
		{"topk rate 24h", `topk(10, sum by (service_name) (rate({job="bench"}[5m])))`, 24, "300s"},
		{`count |= "error" 24h`, `sum(count_over_time({job="bench"} |= "error" [5m]))`, 24, "300s"},
		// the same kind over 400 streams, under UniDash's 1000 series in a range function before aggregation
		{"count by service, info 24h", `sum by (service_name) (count_over_time({job="bench", level="info"}[1m]))`, 24, "60s"},
		{"topk rate, info 24h", `topk(10, sum by (service_name) (rate({job="bench", level="info"}[5m])))`, 24, "300s"},
	}
}

// quickQueries are the ones the quick run asks: one of each kind, over the whole day.
var quickQueries = map[string]bool{`|= "error" 24h`: true, "regex 24h": true, "json status>=500 24h": true,
	"needle 24h (full scan)": true, "count by level 24h": true, "topk rate 24h": true}

// ---- results

type Results map[string]*Result // by "target/class"

type Result struct {
	Target, Class string
	Ingest        []IngestStep
	MaxRate       float64 // the fastest step that kept up, lines a second
	Fill          *fillResult
	FillUsage     Usage
	Flush         float64 // seconds to write what's in memory and stop, after the fill
	Disk          map[string]int64
	Queries       []QueryResult
	Tail          []TailStep
	IdleEmpty     *Idle
	IdleLoaded    *Idle
	Profiles      []string
	Notes         []string
}

type IngestStep struct {
	ingestResult
	Usage
	Drain float64 // seconds the server kept working after the step
	OK    bool
	Load  float64 // the host's load average before the step
}

type QueryResult struct {
	benchQuery
	Cold  queryRun
	Warm  queryRun // the median of the runs after the first
	Usage Usage
	Load  float64
}

type TailStep struct {
	tailResult
	Usage
}

type Idle struct {
	Usage
	RSSMB float64 // the processes' resident memory, from docker top
}

func loadResults(path string) Results {
	r := Results{}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &r)
	}
	return r
}

func (r Results) save(path string) {
	b, _ := json.MarshalIndent(r, "", "  ")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		log.Print(err)
	}
}

// ---- the run

type orch struct {
	work    string
	t       target
	c       class
	api     *http.Client
	stats   *sampler
	token   string
	pw      string
	repo    string
	pprofOn bool
	full    bool // the long run: ingest ramp, all queries, longer waits
}

func runCmd(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	home, _ := os.UserHomeDir()
	work := fs.String("work", filepath.Join(home, ".cache", "unidash-bench"), "folder for the binaries, profiles and results.json (Docker must be able to mount it)")
	full := fs.Bool("full", false, "the long run (hours): Loki too, an ingest ramp, 3 GB, every query, longer waits; results in results.json instead of quick.json")
	tlist := fs.String("targets", "", "what to measure: unidash-safe, unidash-fast, loki (default: unidash-safe,unidash-fast, and loki with -full)")
	clist := fs.String("classes", "server,pi", "resource classes: server (4 CPUs, 4 GB) and pi (1 CPU, 1 GB)")
	phases := fs.String("phases", "", "phases: ingest, fill, query and tail (which need fill's data), profile (UniDash only, after tail), idle (default: all but profile; unidash-fast only ingest in the quick run)")
	gb := fs.Float64("gb", 0, "raw GB for fill instead of the class's")
	step := fs.Duration("step", 0, "each ingest step's length (default 20s, 30s with -full)")
	rates := fs.String("rates", "", "ingest steps, lines a second, separated by commas, instead of the class's")
	bin := fs.String("bin", "", "a UniDash binary (static, linux/amd64) to measure instead of building this tree")
	label := fs.String("label", "", "a suffix for the results' keys, to keep runs apart (say \"after\")")
	fs.Parse(args)
	if *tlist == "" {
		*tlist = map[bool]string{false: "unidash-safe,unidash-fast", true: "unidash-safe,unidash-fast,loki"}[*full]
	}
	if *step == 0 {
		*step = map[bool]time.Duration{false: 20 * time.Second, true: 30 * time.Second}[*full]
	}
	os.MkdirAll(filepath.Join(*work, "profiles"), 0o755)
	repo, _ := os.Getwd()
	builds := [][]string{{filepath.Join(*work, "unidash"), "."}, {filepath.Join(*work, "bench"), "./scripts/bench"}}
	if *bin != "" {
		b, err := os.ReadFile(*bin)
		if err == nil {
			err = os.WriteFile(filepath.Join(*work, "unidash"), b, 0o755)
		}
		if err != nil {
			log.Fatal(err)
		}
		builds = builds[1:]
	}
	for _, b := range builds {
		cmd := exec.Command("go", "build", "-trimpath", "-o", b[0], b[1])
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
		if out, err := cmd.CombinedOutput(); err != nil {
			log.Fatalf("go build %s: %v\n%s", b[1], err, out)
		}
	}
	docker("network", "create", netName) // fine if it's there
	resPath := resultsPath(*work, *full)
	results := loadResults(resPath)
	api := dockerAPI()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stats := watch(ctx, api, srvName)
	for _, cn := range strings.Split(*clist, ",") {
		c, ok := classes[cn]
		if !ok {
			log.Fatalf("no class %q", cn)
		}
		if !*full {
			c.GB, c.Rates = c.QuickGB, nil
		}
		if *gb > 0 {
			c.GB = *gb
		}
		if *rates != "" {
			c.Rates = nil
			for _, x := range strings.Split(*rates, ",") {
				v, _ := strconv.ParseFloat(x, 64)
				c.Rates = append(c.Rates, v)
			}
		}
		var y bytes.Buffer
		template.Must(template.New("").Parse(lokiYAML)).Execute(&y, c)
		os.WriteFile(filepath.Join(*work, "loki-"+c.Name+".yaml"), y.Bytes(), 0o644)
		for _, tn := range strings.Split(*tlist, ",") {
			t, ok := targets[tn]
			if !ok {
				log.Fatalf("no target %q", tn)
			}
			key := t.Name + "/" + c.Name + *label
			if results[key] == nil {
				results[key] = &Result{Target: t.Name, Class: c.Name}
			}
			r := results[key]
			o := &orch{work: *work, t: t, c: c, api: api, stats: stats, repo: repo, pw: randText(), full: *full}
			phs := *phases
			if phs == "" {
				phs = "ingest,fill,query,tail,idle"
				if !*full { // fast and safe differ only in how pushes are written; an empty idle is measured before ingest
					phs = map[bool]string{false: "ingest,fill,query,tail", true: "ingest"}[t.Durability == "fast"]
				}
			}
			for _, ph := range strings.Split(phs, ",") {
				log.Printf("== %s: %s", key, ph)
				switch ph {
				case "ingest":
					o.phaseIngest(r, *step)
				case "fill":
					o.phaseFill(r)
				case "query":
					o.phaseQuery(r)
				case "tail":
					o.phaseTail(r)
				case "idle":
					o.phaseIdle(r)
				case "profile":
					o.phaseProfile(r, key)
				default:
					log.Fatalf("no phase %q", ph)
				}
				results.save(resPath)
			}
			o.remove()
		}
	}
	log.Printf("results in %s; `go run ./scripts/bench report%s` prints the tables", resPath, map[bool]string{false: "", true: " -full"}[*full])
}

func resultsPath(work string, full bool) string {
	return filepath.Join(work, map[bool]string{false: "quick.json", true: "results.json"}[full])
}

func randText() string {
	b := make([]byte, 12)
	f, _ := os.Open("/dev/urandom")
	f.Read(b)
	f.Close()
	return fmt.Sprintf("%x", b)
}

func (o *orch) url() string {
	if o.t.Loki {
		return "http://" + srvName + ":3100"
	}
	return "http://" + srvName + ":8080"
}

// client runs the client in a container on the servers' network and decodes its result into out.
func (o *orch) client(out any, mode string, args ...string) error {
	full := append([]string{"run", "--rm", "--network", netName, "-e", "BENCH_PASSWORD=" + o.pw, "-v", o.work + ":/w", alpine,
		"/w/bench", "client", mode, "-url", o.url(), "-token", o.token}, args...)
	cmd := exec.Command("docker", full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("client %s: %v: %s", mode, err, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if out == nil {
		return nil
	}
	return json.Unmarshal([]byte(lines[len(lines)-1]), out)
}

func (o *orch) must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func (o *orch) remove() { docker("rm", "-f", srvName) }

// start runs the server, on a new empty volume if fresh, and waits until it's ready.
func (o *orch) start(fresh bool) {
	o.remove()
	if fresh {
		docker("volume", "rm", "-f", volName)
		o.must(func() error { _, err := docker("volume", "create", volName); return err }())
	}
	lim := []string{"--cpus", o.c.CPUs, "--memory", o.c.Mem, "--memory-swap", o.c.Mem}
	if o.t.Loki {
		args := append([]string{"run", "-d", "--name", srvName, "--network", netName}, lim...)
		args = append(args, "-v", volName+":/loki", "-v", filepath.Join(o.work, "loki-"+o.c.Name+".yaml")+":/etc/loki/bench.yaml:ro", lokiImg, "-config.file=/etc/loki/bench.yaml")
		_, err := docker(args...)
		o.must(err)
	} else {
		bin := filepath.Join(o.work, "unidash") + ":/unidash:ro"
		if fresh {
			cmd := exec.Command("docker", "run", "--rm", "-i", "-v", volName+":/data", "-v", bin, alpine, "/unidash", "passwd", "-data", "/data", "-user", "admin")
			cmd.Stdin = strings.NewReader(o.pw + "\n")
			if out, err := cmd.CombinedOutput(); err != nil {
				log.Fatalf("passwd: %v %s", err, out)
			}
		}
		args := append([]string{"run", "-d", "--name", srvName, "--network", netName}, lim...)
		args = append(args, "-v", volName+":/data", "-v", bin, alpine, "/unidash", "serve", "-addr", "0.0.0.0:8080", "-data", "/data",
			"-tls=false", "-modules", "/tmp", "-policy", "/tmp/none.json", "-pprof", "0.0.0.0:6060")
		_, err := docker(args...)
		o.must(err)
	}
	o.waitReady()
	if !o.t.Loki && fresh {
		var s struct{ Token string }
		rules := fmt.Sprintf(`{"logDurability": %q, "maxLogRate": 0, "maxStreams": 100000, "maxLogStore": 0}`, o.t.Durability)
		o.must(o.client(&s, "setup", "-profile", o.c.Profile, "-rules", rules))
		o.token = s.Token
		os.WriteFile(filepath.Join(o.work, "token-"+o.t.Name+"-"+o.c.Name), []byte(o.token), 0o600)
	} else if !o.t.Loki && o.token == "" {
		b, _ := os.ReadFile(filepath.Join(o.work, "token-"+o.t.Name+"-"+o.c.Name))
		o.token = strings.TrimSpace(string(b))
	}
}

func (o *orch) waitReady() float64 {
	var w struct{ MS float64 }
	o.must(o.client(&w, "wait", "-path", "/ready"))
	return w.MS / 1000
}

// running says whether the server's container is still up (not killed for its memory, say).
func (o *orch) running() (bool, string) {
	out, _ := docker("inspect", "--format", "{{.State.Running}} {{.State.OOMKilled}} {{.State.ExitCode}}", srvName)
	f := strings.Fields(out)
	return len(f) > 0 && f[0] == "true", strings.TrimSpace(out)
}

// quiet waits until the host's load average is low, so other work doesn't skew a run; it returns the load. The quick
// run doesn't wait: it only says so when the load is high.
func (o *orch) quiet() float64 {
	tries := map[bool]int{false: 0, true: 60}[o.full]
	for i := 0; ; i++ {
		b, _ := os.ReadFile("/proc/loadavg")
		l, _ := strconv.ParseFloat(strings.Fields(string(b))[0], 64)
		if l < 6 || i == tries {
			if l >= 6 {
				log.Printf("host load %.1f: other work may skew this step", l)
			}
			return l
		}
		time.Sleep(5 * time.Second)
	}
}

// drain waits until the server's CPU falls under a quarter of a core, and says how long that took.
func (o *orch) drain() float64 {
	start := time.Now()
	time.Sleep(2 * time.Second)
	for time.Since(start) < map[bool]time.Duration{false: 30 * time.Second, true: 3 * time.Minute}[o.full] && o.stats.cores(2*time.Second) > 0.25 {
		time.Sleep(time.Second)
	}
	return time.Since(start).Seconds() - 2
}

func (o *orch) phaseIngest(r *Result, step time.Duration) {
	o.start(true)
	r.Ingest, r.MaxRate = nil, 0
	rates, flat := o.c.Rates, len(o.c.Rates) == 0
	if flat { // the quick run: one step, every sender pushing its next batch as soon as the last is in
		rates = []float64{1e7}
		r.IdleEmpty = o.idle()
		log.Printf("idle: %.3f cores %.0f MB rss", r.IdleEmpty.Cores, r.IdleEmpty.RSSMB)
	}
	for _, rate := range rates {
		load := o.quiet()
		var res ingestResult
		t0 := time.Now()
		err := o.client(&res, "ingest", "-rate", fmt.Sprint(rate), "-dur", step.String())
		t1 := time.Now()
		if err != nil {
			log.Print(err)
			break
		}
		s := IngestStep{ingestResult: res, Usage: o.stats.window(t0, t1), Load: load}
		s.Drain = o.drain()
		s.OK = res.Achieved >= 0.95*rate && res.Errors == 0 && res.P99 < 2000 && s.Drain < 10
		if flat { // what it took, over the time it pushed plus the time it then took to finish writing it
			f := res.Seconds / (res.Seconds + max(0, s.Drain-1))
			s.Achieved, s.MBps = res.Achieved*f, res.MBps*f
			s.OK = res.Errors == 0
		}
		log.Printf("ingest %.0f/s: got %.0f/s %.1f MB/s p50 %.0f p99 %.0f ms errors %d, %.2f cores, %.0f MB, drain %.0fs ok=%v",
			rate, s.Achieved, s.MBps, res.P50, res.P99, res.Errors, s.Cores, s.MemMaxMB, s.Drain, s.OK)
		r.Ingest = append(r.Ingest, s)
		if up, state := o.running(); !up {
			r.Notes = append(r.Notes, fmt.Sprintf("ingest at %.0f lines/s: the server stopped (%s)", rate, state))
			break
		}
		if !s.OK {
			break
		}
		r.MaxRate = rate
		if flat {
			r.MaxRate = s.Achieved
		}
	}
	o.remove()
}

// fillSlices is how many parts the fill's day goes in: the server cuts its chunks after each, as it would cut them
// within about an hour running live (Loki at 2 hours, UniDash at 15 minutes), so neither has day-long chunks that
// every hour of a query reads again (Loki splits even a day-long query by the hour, each part reading every chunk
// that overlaps it). The quick run, with a third of the data, cuts them every 4 hours or so.
func (o *orch) fillSlices() int { return map[bool]int{false: 6, true: 26}[o.full] }

func (o *orch) phaseFill(r *Result) {
	o.start(true)
	o.quiet()
	end := time.Now().UnixNano()
	total := &fillResult{From: end - int64(26*time.Hour), To: end}
	var p50s []float64
	var busy time.Duration
	var cpu float64
	parts := o.fillSlices()
	for k := range parts {
		var res fillResult
		t0 := time.Now()
		o.must(o.client(&res, "fill", "-bytes", fmt.Sprint(int64(o.c.GB*1e9)), "-span", "26h", "-end", fmt.Sprint(end),
			"-slice", fmt.Sprint(k), "-slices", fmt.Sprint(parts)))
		u := o.stats.window(t0, time.Now())
		busy += time.Duration(res.Seconds * float64(time.Second))
		cpu += u.Cores * res.Seconds
		r.FillUsage.MemMaxMB = max(r.FillUsage.MemMaxMB, u.MemMaxMB)
		r.FillUsage.AnonMaxMB = max(r.FillUsage.AnonMaxMB, u.AnonMaxMB)
		total.Lines += res.Lines
		total.Bytes += res.Bytes
		total.Needles += res.Needles
		total.Pushes += res.Pushes
		total.Retries += res.Retries
		total.Errors += res.Errors
		if res.ErrSample != "" {
			total.ErrSample = res.ErrSample
		}
		p50s = append(p50s, res.P50)
		total.P99, total.Max = max(total.P99, res.P99), max(total.Max, res.Max)
		log.Printf("fill %d/%d: %.0f lines/s, %.1f MB/s, p99 %.0f ms, %.2f cores, %.0f MB, %d retries %s", k+1, parts, res.LinesPerSec, res.MBps, res.P99, u.Cores, u.MemMaxMB, res.Retries, res.ErrSample)
		if k < parts-1 { // cut the chunks
			if o.t.Loki {
				o.lokiFlush(false)
			} else {
				_, err := docker("restart", "-t", "900", srvName) // a clean stop writes every head as a chunk
				o.must(err)
				o.waitReady()
			}
		}
	}
	slices.Sort(p50s)
	total.P50 = p50s[len(p50s)/2]
	total.Seconds = busy.Seconds()
	total.LinesPerSec, total.MBps = float64(total.Lines)/total.Seconds, float64(total.Bytes)/total.Seconds/1e6
	r.Fill, r.FillUsage.Cores = total, cpu/total.Seconds
	log.Printf("fill: %d lines, %.2f GB in %.0fs of pushing: %.0f lines/s, %.1f MB/s, %d needles, %d retries, %d errors (%s)",
		total.Lines, float64(total.Bytes)/1e9, total.Seconds, total.LinesPerSec, total.MBps, total.Needles, total.Retries, total.Errors, total.ErrSample)
	t1 := time.Now()
	if o.t.Loki { // Loki keeps chunks in memory (and its WAL) until they're full or old: write them out first
		o.lokiFlush(o.full) // the quick run doesn't wait for a WAL checkpoint: its disk leaves the WAL out instead
	}
	docker("stop", "-t", "900", srvName) // UniDash writes every head as chunks on a clean stop
	r.Flush = time.Since(t1).Seconds()
	r.Disk = diskUsage()
	if o.t.Loki && !o.full { // what's in its WAL is in chunks too now, and a checkpoint would drop it
		r.Disk["total"] -= r.Disk["wal"]
	}
	if !o.t.Loki {
		r.Disk["logs.sqlite used"] = sqliteUsed("/d/logs.sqlite")
	}
	log.Printf("flush and stop %.0fs; disk %v", r.Flush, r.Disk)
}

// lokiFlush has Loki write every chunk in memory to the store and waits for it; with checkpoint, also for a WAL
// checkpoint after that, so its WAL no longer holds the flushed lines (a restart would replay them).
func (o *orch) lokiFlush(checkpoint bool) {
	var x any
	o.must(o.client(&x, "fetch", "-method", "POST", "-url", o.url()+"/flush", "-out", "/w/flush.txt"))
	for i := 0; i < 600; i++ {
		time.Sleep(2 * time.Second)
		o.must(o.client(&x, "fetch", "-url", o.url()+"/metrics", "-out", "/w/metrics.txt"))
		b, _ := os.ReadFile(filepath.Join(o.work, "metrics.txt"))
		if metric(b, "loki_ingester_memory_chunks") == 0 && metric(b, "loki_ingester_flush_queue_length") == 0 {
			if !checkpoint {
				return
			}
			cp := metric(b, "loki_ingester_checkpoint_creations_total")
			for range 90 {
				time.Sleep(2 * time.Second)
				o.must(o.client(&x, "fetch", "-url", o.url()+"/metrics", "-out", "/w/metrics.txt"))
				if b, _ := os.ReadFile(filepath.Join(o.work, "metrics.txt")); metric(b, "loki_ingester_checkpoint_creations_total") > cp {
					return
				}
			}
			log.Print("no Loki WAL checkpoint in 3 minutes")
			return
		}
	}
	log.Print("Loki still had chunks in memory after 20 minutes")
}

// metric adds up a Prometheus metric's series.
func metric(b []byte, name string) float64 {
	sum := 0.0
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, name+" ") || strings.HasPrefix(l, name+"{") {
			f := strings.Fields(l)
			v, _ := strconv.ParseFloat(f[len(f)-1], 64)
			sum += v
		}
	}
	return sum
}

// diskUsage is the bytes the data volume takes, in all ("total") and by top-level file or folder.
func diskUsage() map[string]int64 {
	out, _ := docker("run", "--rm", "-v", volName+":/d", alpine, "sh", "-c", "du -sb /d; for f in /d/*; do du -sb $f; done")
	m := map[string]int64{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 {
			n, _ := strconv.ParseInt(f[0], 10, 64)
			name := strings.TrimPrefix(f[1], "/d/")
			if f[1] == "/d" {
				name = "total"
			}
			m[name] = n
		}
	}
	return m
}

// sqliteUsed is the bytes of an SQLite file on the volume that hold data, leaving out free pages it reuses: page size
// at offset 16, page count at 28 and free pages at 36 of its header.
func sqliteUsed(path string) int64 {
	h, err := docker("run", "--rm", "-v", volName+":/d", alpine, "head", "-c", "100", path)
	if err != nil || len(h) < 40 {
		return 0
	}
	be := func(b string) int64 {
		var n int64
		for i := range len(b) {
			n = n<<8 | int64(b[i])
		}
		return n
	}
	size := be(h[16:18])
	if size == 1 {
		size = 65536
	}
	return size * (be(h[28:32]) - be(h[36:40]))
}

func (o *orch) phaseQuery(r *Result) {
	if r.Fill == nil {
		log.Print("query needs fill first")
		return
	}
	r.Queries = nil
	o.start(false)
	runs := map[bool]string{false: "3", true: "4"}[o.full]
	for _, q := range benchQueries() {
		if !o.full && !quickQueries[q.Name] {
			continue
		}
		docker("restart", "-t", "900", srvName) // cold: nothing cached in the process (the OS's page cache stays)
		o.waitReady()
		load := o.quiet()
		end := r.Fill.To + 1e9
		var got []queryRun
		t0 := time.Now()
		args := []string{"-q", q.Q, "-start", fmt.Sprint(end - int64(q.Hours)*int64(time.Hour)), "-stop", fmt.Sprint(end), "-n", runs}
		if q.Step != "" {
			args = append(args, "-step", q.Step)
		}
		if err := o.client(&got, "query", args...); err != nil || len(got) == 0 {
			log.Print(err)
			continue
		}
		qr := QueryResult{benchQuery: q, Cold: got[0], Usage: o.stats.window(t0, time.Now()), Load: load}
		warm := got[1:]
		slices.SortFunc(warm, func(a, b queryRun) int { return int(a.Total*1000 - b.Total*1000) })
		qr.Warm = warm[len(warm)/2]
		log.Printf("%-24s cold %8.0f ms  warm %8.0f ms  %d results  %.1f MB processed %s", q.Name, qr.Cold.Total, qr.Warm.Total, qr.Cold.Results,
			float64(qr.Cold.BytesProcessed)/1e6, qr.Cold.Error)
		r.Queries = append(r.Queries, qr)
	}
}

var tailServices = []string{"search", "inventory", "shipping"}

func (o *orch) phaseTail(r *Result) {
	if up, _ := o.running(); !up {
		o.start(r.Fill == nil)
	}
	r.Tail = nil
	q := `{service_name=~"` + strings.Join(tailServices, "|") + `"}`
	clients, dur := []int{10}, "15s"
	if o.full {
		clients, dur = []int{1, 10, 50}, "30s"
	}
	for _, n := range clients {
		o.quiet()
		var res tailResult
		t0 := time.Now()
		if err := o.client(&res, "tail", "-kind", map[bool]string{true: "loki", false: "unidash"}[o.t.Loki], "-q", q,
			"-match", strings.Join(tailServices, ","), "-n", fmt.Sprint(n), "-rate", "2000", "-dur", dur); err != nil {
			log.Print(err)
			continue
		}
		s := TailStep{tailResult: res, Usage: o.stats.window(t0.Add(5*time.Second), time.Now().Add(-5*time.Second))}
		log.Printf("tail %d clients: delivered %d of %d, p50 %.0f p99 %.0f max %.0f ms, %.2f cores", n, res.Delivered, res.Expected, res.P50, res.P99, res.Max, s.Cores)
		r.Tail = append(r.Tail, s)
		o.drain()
	}
	if r.Fill != nil {
		r.IdleLoaded = o.idle() // with the fill's data
	}
}

func (o *orch) idle() *Idle {
	wait := map[bool]time.Duration{false: 10 * time.Second, true: 30 * time.Second}[o.full]
	time.Sleep(wait)
	t0 := time.Now()
	time.Sleep(wait)
	id := &Idle{Usage: o.stats.window(t0, time.Now())}
	out, _ := docker("top", srvName, "-o", "pid,rss")
	for _, l := range strings.Split(out, "\n")[1:] {
		if f := strings.Fields(l); len(f) == 2 {
			kb, _ := strconv.ParseFloat(f[1], 64)
			id.RSSMB += kb / 1000
		}
	}
	return id
}

// phaseIdle measures the server with nothing to do on an empty volume (the tail phase measures it with data).
func (o *orch) phaseIdle(r *Result) {
	o.start(true)
	r.IdleEmpty = o.idle()
	log.Printf("idle: %.3f cores %.0f MB rss", r.IdleEmpty.Cores, r.IdleEmpty.RSSMB)
	o.remove()
}

// phaseProfile takes CPU profiles of UniDash under its heaviest queries (on the fill's data, if any) and its
// heaviest ingest (on a new volume), into <work>/profiles.
func (o *orch) phaseProfile(r *Result, key string) {
	if o.t.Loki {
		return
	}
	name := strings.ReplaceAll(key, "/", "-")
	prof := func(kind string, seconds int, load func()) {
		done := make(chan error, 1)
		go func() {
			var x any
			done <- o.client(&x, "fetch", "-url", fmt.Sprintf("http://%s:6060/debug/pprof/profile?seconds=%d", srvName, seconds), "-out", "/w/profiles/"+name+"-"+kind+".pprof")
		}()
		time.Sleep(time.Second)
		load()
		if err := <-done; err != nil { // the server died meanwhile, say for its memory
			r.Notes = append(r.Notes, fmt.Sprintf("%s profile: %v (server: %s)", kind, err, func() string { _, s := o.running(); return s }()))
			log.Print(err)
			return
		}
		var x any
		o.client(&x, "fetch", "-url", fmt.Sprintf("http://%s:6060/debug/pprof/allocs", srvName), "-out", "/w/profiles/"+name+"-"+kind+".allocs.pprof")
		r.Profiles = append(r.Profiles, name+"-"+kind+".pprof")
	}
	if r.Fill != nil {
		o.start(false)
		end := r.Fill.To + 1e9
		prof("query", 60, func() {
			for _, q := range benchQueries() {
				if q.Hours == 24 && (strings.HasPrefix(q.Name, "needle") || strings.HasPrefix(q.Name, "count") || strings.HasPrefix(q.Name, "topk") || strings.HasPrefix(q.Name, "json")) {
					var runs []queryRun
					args := []string{"-q", q.Q, "-start", fmt.Sprint(end - 24*int64(time.Hour)), "-stop", fmt.Sprint(end), "-n", "1"}
					if q.Step != "" {
						args = append(args, "-step", q.Step)
					}
					o.client(&runs, "query", args...)
				}
			}
		})
	}
	o.start(true)
	rate := 1e6 // more than it takes: every sender pushes its next batch as soon as the last is in
	prof("ingest", 30, func() {
		var x ingestResult
		o.client(&x, "ingest", "-rate", fmt.Sprint(rate), "-dur", "35s")
	})
	o.remove()
}
