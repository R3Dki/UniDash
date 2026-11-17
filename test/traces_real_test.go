//go:build linux

package test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/pprof"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	rpprof "runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Real tracing and profiling programs against UniDash, in containers named unidash-test-*: OpenTelemetry's
// telemetrygen, Jaeger's HotROD demo, the OpenTelemetry Collector's zipkin and otlp_http exporters, Grafana Alloy
// scraping this test's own net/http/pprof, and Grafana's Tempo and Pyroscope data sources. They need Docker, the
// images below, and UniDash-Modules beside this repo (or UNIDASH_TEST_MODULES).
// Run: UNIDASH_TEST_TRACES=1 go test -p 1 -run TestTracesReal ./test/

const (
	telemetrygenImage = "ghcr.io/open-telemetry/opentelemetry-collector-contrib/telemetrygen:latest"
	hotrodImage       = "jaegertracing/example-hotrod:latest"
	collectorImage    = "otel/opentelemetry-collector-contrib:latest"
	alloyImage        = "grafana/alloy:latest"
	grafanaImage      = "grafana/grafana:latest"
)

// traceRig is shipRig's server with the otlp (and its gRPC port), zipkin and pyroscope modules' receivers.
type traceRig struct {
	*shipRig
	otlpGRPC, zipkinPort, pyroPort int
}

func newTraceRig(t *testing.T) *traceRig {
	if os.Getenv("UNIDASH_TEST_TRACES") != "1" {
		t.Skip("set UNIDASH_TEST_TRACES=1 to test traces and profiles with real programs in Docker")
	}
	r := &traceRig{shipRig: startShipRig(t, []string{"otlp", "zipkin", "pyroscope"})}
	r.otlpPort = r.receiver("otlp", "otlpkey", &r.otlpGRPC)
	r.zipkinPort = r.receiver("zipkin", "zipkey", nil)
	r.pyroPort = r.receiver("pyroscope", "pyrokey", nil)
	return r
}

// get calls UniDash's API with the admin's token.
func (r *traceRig) get(path string, params ...string) (int, []byte) {
	r.t.Helper()
	q := url.Values{}
	for i := 0; i+1 < len(params); i += 2 {
		q.Set(params[i], params[i+1])
	}
	u := fmt.Sprintf("http://127.0.0.1:%d%s", r.port, path)
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("Authorization", "Bearer "+r.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// getJSON gets path into out, failing the test on anything but 200.
func (r *traceRig) getJSON(out any, path string, params ...string) {
	r.t.Helper()
	code, b := r.get(path, params...)
	if code != 200 {
		r.t.Fatalf("%s %v: %d %s", path, params, code, b)
	}
	if err := json.Unmarshal(b, out); err != nil {
		r.t.Fatalf("%s: %v: %s", path, err, b)
	}
}

// runContainer runs image to its end as unidash-test-<name>, with docker's options opts, failing with its output
// if it fails.
func runContainer(t *testing.T, name, image string, opts []string, args ...string) string {
	t.Helper()
	if exec.Command("docker", "image", "inspect", image).Run() != nil {
		t.Skipf("no local image %s", image)
	}
	name = "unidash-test-" + name
	exec.Command("docker", "rm", "-f", name).Run()
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", name).Run() })
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", slices.Concat([]string{"run", "--rm", "--name", name}, opts, []string{image}, args)...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", name, err, out)
	}
	return string(out)
}

// hostPort is where a container's port is published on the host.
func hostPort(t *testing.T, name string, port int) string {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		out, err := exec.Command("docker", "port", "unidash-test-"+name, fmt.Sprint(port)).Output()
		if f := strings.Fields(string(out)); err == nil && len(f) > 0 {
			return f[0]
		}
		if time.Now().After(end) {
			t.Fatalf("%s's port %d isn't published: %v", name, port, err)
		}
	}
}

type spanSearch struct {
	Traces []struct {
		TraceID, RootService, RootName string
		Start, Duration                int64
		Spans                          int
		Services                       map[string]svcStat
		Matched                        []struct {
			Spans   []json.RawMessage
			Matched int
		}
	}
	Partial bool
}

type spanTrace struct {
	TraceID string
	Spans   []spanOfTrace
}

type spanOfTrace struct {
	traceSpan
	Start int64
	Name  string
}

// traceIDRe is a trace id as UniDash gives them: 32 hex digits, lower case.
var traceIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// series sums each series' points, by its labels as a string.
func seriesSums(res queryResult) map[string]float64 {
	out := map[string]float64{}
	for _, s := range res.Series {
		k := fmt.Sprint(s.Labels)
		for _, p := range s.Points {
			out[k] += p.V
		}
	}
	return out
}

func TestTracesReal(t *testing.T) {
	r := newTraceRig(t)
	t.Run("telemetrygen", func(t *testing.T) { testTelemetrygen(t, r) })
	t.Run("hotrod", func(t *testing.T) { testHotROD(t, r) })
	t.Run("collector", func(t *testing.T) { testCollectorZipkin(t, r) })
	t.Run("alloy", func(t *testing.T) { testAlloyProfiles(t, r) })
	t.Run("grafana", func(t *testing.T) { testGrafana(t, r) })
	t.Run("tailsampling", func(t *testing.T) { testTailSampling(t, r) })
	t.Run("cluster", testTracesCluster)
}

// testTelemetrygen sends 50 traces of a root and 3 children over OTLP gRPC to the otlp module and 50 over OTLP
// HTTP to UniDash's port, and searches them.
func testTelemetrygen(t *testing.T, r *traceRig) {
	gen := func(name string, args ...string) {
		runContainer(t, name, telemetrygenImage, []string{"--add-host=host.docker.internal:host-gateway"},
			slices.Concat([]string{"traces", "--traces", "50", "--child-spans", "3", "--rate", "0", "--otlp-insecure"}, args)...)
	}
	gen("tg-grpc", "--otlp-endpoint", fmt.Sprintf("host.docker.internal:%d", r.otlpGRPC),
		"--otlp-header", `Authorization="Bearer otlpkey"`, "--otlp-attributes", `test.via="grpc"`, "--span-links", "2")
	gen("tg-http", "--otlp-http", "--otlp-endpoint", fmt.Sprintf("host.docker.internal:%d", r.port),
		"--otlp-header", `Authorization="Bearer `+r.token+`"`, "--otlp-attributes", `test.via="http"`,
		"--span-duration", "50ms", "--status-code", "Error")
	rng := []string{"from", fmt.Sprint(time.Now().Add(-10 * time.Minute).Unix()), "to", fmt.Sprint(time.Now().Add(time.Minute).Unix())}

	var counts queryResult
	waitFor(t, 20*time.Second, "200 spans each way", func() error {
		r.getJSON(&counts, "/api/spans/query", append([]string{"q", `{ resource.service.name = "telemetrygen" } | count_over_time() by (resource.test.via)`}, rng...)...)
		if got := seriesSums(counts); got["map[resource.test.via:grpc]"] != 200 || got["map[resource.test.via:http]"] != 200 {
			return fmt.Errorf("counted %v", got)
		}
		return nil
	})
	if len(counts.Series) != 2 || len(counts.Series[0].Exemplars) == 0 {
		t.Errorf("count_over_time: %+v", counts.Series)
	}

	var found spanSearch
	r.getJSON(&found, "/api/spans/search", append([]string{"q", `{ resource.service.name = "telemetrygen" }`, "limit", "100"}, rng...)...)
	if len(found.Traces) != 100 || found.Partial {
		t.Fatalf("search found %d traces, partial %v", len(found.Traces), found.Partial)
	}
	for _, tr := range found.Traces {
		if tr.Spans != 4 || tr.RootService != "telemetrygen" || tr.RootName != "lets-go" {
			t.Errorf("trace %+v", tr)
			break
		}
	}
	r.getJSON(&found, "/api/spans/search", append([]string{"q", `{ resource.service.name = "telemetrygen" && duration > 40ms && status = error }`, "limit", "100"}, rng...)...)
	if len(found.Traces) != 50 {
		t.Errorf("duration > 40ms found %d traces, want 50", len(found.Traces))
	}
	r.getJSON(&found, "/api/spans/search", append([]string{"q", `{ name = "lets-go" } > { name =~ "okey-dokey-.*" && resource.test.via = "grpc" }`, "limit", "100"}, rng...)...)
	if len(found.Traces) != 50 || len(found.Traces[0].Matched) == 0 || found.Traces[0].Matched[0].Matched != 3 {
		t.Errorf("structural query: %d traces, %+v", len(found.Traces), found.Traces[0].Matched)
	}

	var tr spanTrace
	r.getJSON(&tr, "/api/spans/trace/"+found.Traces[0].TraceID)
	if len(tr.Spans) != 4 {
		t.Fatalf("trace %s has %d spans", found.Traces[0].TraceID, len(tr.Spans))
	}
	slices.SortStableFunc(tr.Spans, func(a, b spanOfTrace) int { return strings.Compare(a.ParentID, b.ParentID) }) // the root first: it starts with its first child
	root := tr.Spans[0]
	if root.Name != "lets-go" || root.ParentID != "" || root.Kind != "client" || root.Resource["service.name"] != "telemetrygen" ||
		root.Scope == "" {
		t.Errorf("root %+v", root)
	}
	links := 0
	for _, sp := range tr.Spans[1:] {
		if sp.ParentID != root.SpanID || sp.Kind != "server" || !strings.HasPrefix(sp.Name, "okey-dokey-") {
			t.Errorf("child %+v", sp)
		}
		for _, l := range sp.Links {
			if traceIDRe.MatchString(l.TraceID) && len(l.SpanID) == 16 {
				links++
			}
		}
	}
	if links == 0 {
		t.Errorf("no span links in %+v", tr.Spans)
	}

	var rate queryResult
	r.getJSON(&rate, "/api/spans/query", append([]string{"q", `{ resource.service.name = "telemetrygen" } | quantile_over_time(duration, 0.5, 0.99) by (resource.test.via)`}, rng...)...)
	if len(rate.Series) != 4 {
		t.Errorf("quantiles: %+v", rate.Series)
	}
}

// testHotROD runs Jaeger's HotROD demo, its four services sending OTLP over HTTP to the otlp module, and drives a few
// dispatches through its frontend.
func testHotROD(t *testing.T, r *traceRig) {
	testContainer(t, "hotrod", hotrodImage, nil, []string{"-p", "127.0.0.1::8080",
		"-e", fmt.Sprintf("OTEL_EXPORTER_OTLP_ENDPOINT=http://host.docker.internal:%d", r.otlpPort),
		"-e", "OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer%20otlpkey"}, "all")
	front := "http://" + hostPort(t, "hotrod", 8080)
	for i := range 8 {
		var resp *http.Response
		waitFor(t, 20*time.Second, "HotROD's dispatch", func() (err error) {
			resp, err = http.Get(fmt.Sprintf("%s/dispatch?customer=%d&nonse=%d", front, []int{123, 392, 731, 567}[i%4], i))
			return err
		})
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("dispatch: %d %s", resp.StatusCode, b)
		}
	}
	rng := []string{"from", fmt.Sprint(time.Now().Add(-10 * time.Minute).Unix()), "to", fmt.Sprint(time.Now().Add(time.Minute).Unix())}
	// Its database and cache calls are client spans of services of their own, mysql and redis-manual, under the
	// caller's server span; redis-manual's name redis by db.system.name, a virtual node.
	want := []string{"customer>mysql", "driver>redis-manual", "frontend>customer", "frontend>driver", "frontend>route", "redis-manual>redis"}
	var g serviceGraph
	waitFor(t, 30*time.Second, "HotROD's service graph", func() error { // its batch exporter sends every 5 seconds
		r.getJSON(&g, "/api/spans/servicegraph", rng...)
		var edges []string
		for _, e := range g.Edges {
			edges = append(edges, e.Source+">"+e.Target)
		}
		if fmt.Sprint(edges) != fmt.Sprint(want) {
			return fmt.Errorf("edges %v", edges)
		}
		return nil
	})
	for _, n := range g.Nodes {
		if n.Virtual != (n.ID == "redis") || n.Rate <= 0 || n.P95 <= 0 {
			t.Errorf("node %+v", n)
		}
	}

	// Its logs are span events, and redis-manual fails now and then (a "redis timeout", with an exception event).
	var found spanSearch
	r.getJSON(&found, "/api/spans/search", append([]string{"q", `{ resource.service.name = "redis-manual" && status = error && event:name = "exception" }`, "limit", "100"}, rng...)...)
	if len(found.Traces) == 0 {
		t.Fatal("no failed redis call")
	}
	var tr spanTrace
	r.getJSON(&tr, "/api/spans/trace/"+found.Traces[0].TraceID)
	var failed, logged, precise int
	for _, sp := range tr.Spans {
		if sp.Status == "error" {
			failed++
			if sp.StatusMsg == "" || len(sp.Events) == 0 || sp.Events[0].Attrs["exception.message"] == nil {
				t.Errorf("failed span %+v", sp)
			}
		}
		// HotROD's SDK ends a span at its start plus the monotonic time since, but stamps events with the wall clock,
		// so a log just before End can land past the end (seen once): the end gets a millisecond's slack, and what we
		// control, keeping the nanoseconds we were sent, is checked below (and exactly in TestSpanTimesKept).
		for _, e := range sp.Events {
			if e.T < sp.Start || e.T > sp.Start+sp.Dur+1e6 || e.Name == "" {
				t.Errorf("event %+v of span %s at %d", e, sp.Name, sp.Start)
			}
			if e.T%1000 != 0 {
				precise++
			}
		}
		if len(sp.Events) > 0 {
			logged++
		}
	}
	if len(tr.Spans) < 20 || failed == 0 || logged < 5 || precise == 0 {
		t.Errorf("trace of %d spans, %d failed, %d with events, %d event times not whole µs", len(tr.Spans), failed, logged, precise)
	}
}

// testCollectorZipkin sends telemetrygen's traces through the OpenTelemetry Collector, which passes each span three
// ways: its zipkin exporter in JSON and in protobuf to the zipkin module, and its otlp_http exporter to UniDash's port
// with an API token. The three copies of each span must agree.
func testCollectorZipkin(t *testing.T, r *traceRig) {
	config := fmt.Sprintf(`
receivers:
  otlp:
    protocols:
      grpc: {endpoint: "0.0.0.0:4317"}
processors:
  batch: {timeout: 200ms}
  resource/zj: {attributes: [{key: test.via, value: zipkin-json, action: insert}]}
  resource/zp: {attributes: [{key: test.via, value: zipkin-proto, action: insert}]}
  resource/oh: {attributes: [{key: test.via, value: otlphttp, action: insert}]}
exporters:
  zipkin/json:
    endpoint: http://host.docker.internal:%[1]d/api/v2/spans
    format: json
    headers: {Authorization: "Bearer zipkey"}
  zipkin/proto:
    endpoint: http://host.docker.internal:%[1]d/api/v2/spans
    format: proto
    headers: {Authorization: "Bearer zipkey"}
  otlp_http:
    endpoint: http://host.docker.internal:%[2]d
    headers: {Authorization: "Bearer %[3]s"}
service:
  pipelines:
    traces/zj: {receivers: [otlp], processors: [resource/zj, batch], exporters: [zipkin/json]}
    traces/zp: {receivers: [otlp], processors: [resource/zp, batch], exporters: [zipkin/proto]}
    traces/oh: {receivers: [otlp], processors: [resource/oh, batch], exporters: [otlp_http]}
`, r.zipkinPort, r.port, r.token)
	testContainer(t, "otelcol", collectorImage, map[string]string{"config.yaml": config}, nil, "--config=/data/config.yaml")
	gen := func() error {
		cmd := exec.Command("docker", "run", "--rm", "--name", "unidash-test-tg-col", "--network", "container:unidash-test-otelcol",
			telemetrygenImage, "traces", "--traces", "20", "--child-spans", "2", "--rate", "0", "--otlp-insecure",
			"--otlp-endpoint", "localhost:4317", "--status-code", "Error", "--service", "tg-collector",
			"--telemetry-attributes", `http.request.method="GET"`, "--telemetry-attributes", "http.response.status_code=503")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%v\n%s", err, out)
		}
		return nil
	}
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", "unidash-test-tg-col").Run() })
	waitFor(t, 30*time.Second, "telemetrygen through the collector", gen) // till the collector listens
	rng := []string{"from", fmt.Sprint(time.Now().Add(-10 * time.Minute).Unix()), "to", fmt.Sprint(time.Now().Add(time.Minute).Unix())}

	var counts queryResult
	waitFor(t, 30*time.Second, "60 spans each way", func() error {
		got := map[string]float64{}
		for _, via := range []string{"zipkin-json", "zipkin-proto", "otlphttp"} {
			r.getJSON(&counts, "/api/spans/query", append([]string{"q", `{ resource.service.name = "tg-collector" && .test.via = "` + via + `" } | count_over_time()`}, rng...)...)
			got[via] = seriesSums(counts)["map[]"]
		}
		if got["zipkin-json"] != 60 || got["zipkin-proto"] != 60 || got["otlphttp"] != 60 {
			return fmt.Errorf("counted %v", got)
		}
		return nil
	})
	var found spanSearch
	r.getJSON(&found, "/api/spans/search", append([]string{"q", `{ resource.service.name = "tg-collector" }`, "limit", "100"}, rng...)...)
	if len(found.Traces) < 20 {
		t.Fatalf("found %d traces", len(found.Traces))
	}
	for _, f := range found.Traces[:5] {
		var tr spanTrace
		r.getJSON(&tr, "/api/spans/trace/"+f.TraceID)
		copies := map[string]map[string]spanOfTrace{} // span id → via → span
		for _, sp := range tr.Spans {
			via, _ := cmpOr(sp.Attrs["test.via"], sp.Resource["test.via"]).(string)
			if copies[sp.SpanID] == nil {
				copies[sp.SpanID] = map[string]spanOfTrace{}
			}
			copies[sp.SpanID][via] = sp
		}
		if len(tr.Spans) != 9 || len(copies) != 3 {
			t.Fatalf("trace %s: %d spans, %d ids", f.TraceID, len(tr.Spans), len(copies))
		}
		show := func(sp spanOfTrace) string {
			// Zipkin has microseconds: its exporter rounds them.
			return fmt.Sprintf("%s %s parent=%s start=%dus dur=%dus kind=%s status=%s %q scope=%s method=%v code=%v",
				sp.Resource["service.name"], sp.Name, sp.ParentID, (sp.Start+500)/1000, (sp.Dur+500)/1000, sp.Kind, sp.Status, sp.StatusMsg, sp.Scope,
				sp.Attrs["http.request.method"], sp.Attrs["http.response.status_code"])
		}
		for id, vias := range copies {
			want := show(vias["otlphttp"])
			for _, via := range []string{"zipkin-json", "zipkin-proto"} {
				if got := show(vias[via]); got != want {
					t.Errorf("span %s by %s:\n got %s\nwant %s", id, via, got, want)
				}
			}
		}
	}
}

func cmpOr(a, b any) any {
	if a != nil {
		return a
	}
	return b
}

// tracesRealBurn keeps a CPU busy until stop closes, for the profiles to show it.
//
//go:noinline
func tracesRealBurn(stop chan struct{}) (x float64) {
	for {
		select {
		case <-stop:
			return x
		default:
		}
		for i := range 100_000 {
			x += float64(i%7) * 1.0001
		}
	}
}

// testAlloyProfiles serves this test's own net/http/pprof, burning a CPU, for Grafana Alloy's pyroscope.scrape, whose
// pyroscope.write pushes to the pyroscope module (Connect, basic auth) and to UniDash's port (an API token).
func testAlloyProfiles(t *testing.T, r *traceRig) {
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go tracesRealBurn(stop)
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	pport := r.serve(mux)
	config := fmt.Sprintf(`
pyroscope.scrape "self" {
  targets         = [{"__address__" = "host.docker.internal:%[1]d", "service_name" = "tracesreal", "env" = "test"}]
  forward_to      = [pyroscope.write.module.receiver, pyroscope.write.main.receiver]
  scrape_interval = "5s"
  scrape_timeout  = "4s"
  delta_profiling_duration = "3s"
}
pyroscope.write "module" {
  endpoint {
    url = "http://host.docker.internal:%[2]d"
    basic_auth {
      username = "alloy"
      password = "pyrokey"
    }
  }
}
pyroscope.write "main" {
  endpoint {
    url          = "http://host.docker.internal:%[3]d"
    bearer_token = %[4]q
  }
}
`, pport, r.pyroPort, r.port, r.token)
	testContainer(t, "alloy", alloyImage, map[string]string{"config.alloy": config}, nil,
		"run", "/data/config.alloy", "--storage.path=/tmp/alloy")
	rng := func() []string {
		return []string{"from", fmt.Sprint(time.Now().Add(-10 * time.Minute).Unix()), "to", fmt.Sprint(time.Now().Add(time.Minute).Unix())}
	}
	cpu := "process_cpu:cpu:nanoseconds:cpu:nanoseconds"
	for _, feed := range []string{"server/pyroscopemod", "server/push"} {
		sel := fmt.Sprintf(`{feed=%q, service_name="tracesreal"}`, feed)
		waitFor(t, 60*time.Second, "profile types from "+feed, func() error {
			var types struct{ Types []struct{ ID string } }
			r.getJSON(&types, "/api/profiles/types", append([]string{"q", sel}, rng()...)...)
			var ids []string
			for _, ty := range types.Types {
				ids = append(ids, ty.ID)
			}
			for _, want := range []string{cpu, "memory:alloc_space:bytes:space:bytes", "memory:inuse_space:bytes:space:bytes", "goroutine:goroutine:count:goroutine:count"} { // goroutine: as Alloy names it
				if !slices.Contains(ids, want) {
					return fmt.Errorf("types %v, no %s", ids, want)
				}
			}
			return nil
		})
		var tree struct {
			Total    int64
			Profiles int
			Names    []string
			Nodes    [][4]int64
		}
		r.getJSON(&tree, "/api/profiles/merge", append([]string{"type", cpu, "q", sel}, rng()...)...)
		var burn int64
		for _, n := range tree.Nodes {
			if strings.Contains(tree.Names[n[0]], "tracesRealBurn") {
				burn += n[3]
			}
		}
		if tree.Total <= 0 || tree.Profiles == 0 || burn < tree.Total/4 {
			t.Errorf("%s: cpu flame graph of %d profiles, total %d, tracesRealBurn %d; names %v", feed, tree.Profiles, tree.Total, burn, tree.Names[:min(20, len(tree.Names))])
		}
		var labels struct{ Labels []string }
		r.getJSON(&labels, "/api/profiles/labels", append([]string{"type", cpu, "q", sel}, rng()...)...)
		t.Logf("%s labels %v", feed, labels.Labels)
	}
}

// grafanaFrames is Grafana's answer to /api/ds/query.
type grafanaFrames struct {
	Results map[string]struct {
		Status int
		Error  string
		Frames []struct {
			Schema struct {
				Name   string
				Fields []struct{ Name string }
			}
			Data struct{ Values [][]any }
		}
	}
}

// rows says how many rows the answer's frames have, and what they are.
func (g grafanaFrames) rows() (n int, about []string) {
	for ref, res := range g.Results {
		for _, f := range res.Frames {
			var fields []string
			for _, fl := range f.Schema.Fields {
				fields = append(fields, fl.Name)
			}
			rows := 0
			if len(f.Data.Values) > 0 {
				rows = len(f.Data.Values[0])
			}
			n += rows
			about = append(about, fmt.Sprintf("%s %q %d rows %v", ref, f.Schema.Name, rows, fields))
		}
	}
	return n, about
}

// testGrafana points Grafana's Tempo and Pyroscope data sources at UniDash, with API tokens, and queries them through
// Grafana's API as its pages do. Its own traces and profile come first: telemetrygen's, and this test's CPU.
func testGrafana(t *testing.T, r *traceRig) {
	runContainer(t, "tg-grafana", telemetrygenImage, []string{"--add-host=host.docker.internal:host-gateway"}, "traces",
		"--traces", "20", "--child-spans", "2", "--rate", "0", "--otlp-insecure", "--otlp-http", "--service", "tg-grafana",
		"--span-duration", "20ms", "--otlp-endpoint", fmt.Sprintf("host.docker.internal:%d", r.port),
		"--otlp-header", `Authorization="Bearer `+r.token+`"`)
	stop := make(chan struct{})
	go tracesRealBurn(stop)
	var prof bytes.Buffer
	if err := rpprof.StartCPUProfile(&prof); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	rpprof.StopCPUProfile()
	close(stop)
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/ingest?name=grafana-test.cpu{env=test}&format=pprof", r.port), &prof)
	req.Header.Set("Authorization", "Bearer "+r.token)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("ingest: %v %v", err, resp)
	}
	read := r.makeToken("admin", "read")

	// UniDash with its built-in HTTPS, its certificate its own as on a real install: a second server, as one serves
	// either HTTPS or plain HTTP, with telemetrygen's traces too, and a read token of its own.
	tlsPort := freePorts(t, 1)[0]
	tlsSrv := startUnidash(t, "tls-server", "0.0.0.0:"+strconv.Itoa(tlsPort), t.TempDir(), true)
	var tok struct{ Token string }
	var tlsRead struct{ Token string }
	for tk, scope := range map[*struct{ Token string }]string{&tok: "full", &tlsRead: "read"} {
		if err := tlsSrv.do("POST", "/api/tokens", 0, map[string]string{"name": "grafana", "user": "admin", "scope": scope}, tk); err != nil {
			t.Fatal(err)
		}
	}
	runContainer(t, "tg-grafana-tls", telemetrygenImage, []string{"--add-host=host.docker.internal:host-gateway"}, "traces",
		"--traces", "20", "--child-spans", "2", "--rate", "0", "--otlp-insecure-skip-verify", "--otlp-http", "--service", "tg-grafana",
		"--span-duration", "20ms", "--otlp-endpoint", fmt.Sprintf("host.docker.internal:%d", tlsPort),
		"--otlp-header", `Authorization="Bearer `+tok.Token+`"`)
	cert, err := os.ReadFile(filepath.Join(tlsSrv.data, "tls.crt"))
	if err != nil {
		t.Fatal(err)
	}

	indent := func(pem []byte) string { return strings.ReplaceAll(strings.TrimSpace(string(pem)), "\n", "\n        ") }
	ds := fmt.Sprintf(`apiVersion: 1
datasources:
  - name: Tempo
    uid: tempo
    type: tempo
    url: http://host.docker.internal:%[1]d
    basicAuth: true
    basicAuthUser: grafana
    secureJsonData:
      basicAuthPassword: %[2]s
    jsonData:
      streamingEnabled: {search: false, metrics: false}
  - name: Tempo h2c streaming
    uid: tempo-h2c
    type: tempo
    url: http://host.docker.internal:%[1]d
    jsonData:
      httpHeaderName1: Authorization
      streamingEnabled: {search: true, metrics: true}
    secureJsonData:
      httpHeaderValue1: Bearer %[2]s
  - name: Tempo TLS streaming
    uid: tempo-tls
    type: tempo
    url: https://host.docker.internal:%[3]d
    basicAuth: true
    basicAuthUser: grafana
    jsonData:
      tlsAuthWithCACert: true
      serverName: localhost
      streamingEnabled: {search: true, metrics: true}
    secureJsonData:
      basicAuthPassword: %[5]s
      tlsCACert: |
        %[4]s
  - name: Tempo h2c basic
    uid: tempo-h2c-basic
    type: tempo
    url: http://host.docker.internal:%[1]d
    basicAuth: true
    basicAuthUser: grafana
    secureJsonData:
      basicAuthPassword: %[2]s
    jsonData:
      streamingEnabled: {search: true, metrics: true}
  - name: Tempo TLS header
    uid: tempo-tls-header
    type: tempo
    url: https://host.docker.internal:%[3]d
    jsonData:
      httpHeaderName1: Authorization
      tlsAuthWithCACert: true
      serverName: localhost
      streamingEnabled: {search: true, metrics: true}
    secureJsonData:
      httpHeaderValue1: Bearer %[5]s
      tlsCACert: |
        %[4]s
  - name: Pyroscope
    uid: pyro
    type: grafana-pyroscope-datasource
    url: http://host.docker.internal:%[1]d
    basicAuth: true
    basicAuthUser: grafana
    secureJsonData:
      basicAuthPassword: %[2]s
`, r.port, read, tlsPort, indent(cert), tlsRead.Token)
	testContainer(t, "grafana", grafanaImage, map[string]string{"provisioning/datasources/unidash.yaml": ds},
		[]string{"-p", "127.0.0.1::3000", "-e", "GF_PATHS_PROVISIONING=/data/provisioning", "-e", "GF_SECURITY_ADMIN_PASSWORD=admin",
			"-e", "GF_ANALYTICS_REPORTING_ENABLED=false", "-e", "GF_ANALYTICS_CHECK_FOR_UPDATES=false", "-e", "GF_PLUGINS_PREINSTALL_DISABLED=true"})
	gf := "http://" + hostPort(t, "grafana", 3000)
	call := func(method, path string, body any) (int, []byte) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, gf+path, rd)
		req.SetBasicAuth("admin", "admin")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, []byte(err.Error())
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	waitFor(t, 90*time.Second, "Grafana", func() error {
		if code, b := call("GET", "/api/datasources/uid/pyro", nil); code != 200 {
			return fmt.Errorf("%d %s", code, b)
		}
		return nil
	})
	from, to := time.Now().Add(-15*time.Minute).UnixMilli(), time.Now().Add(time.Minute).UnixMilli()
	query := func(what string, q map[string]any) grafanaFrames {
		t.Helper()
		code, b := call("POST", "/api/ds/query", map[string]any{"queries": []any{q}, "from": fmt.Sprint(from), "to": fmt.Sprint(to)})
		var out grafanaFrames
		json.Unmarshal(b, &out)
		n, about := out.rows()
		t.Logf("%s: %d, %d rows: %s", what, code, n, strings.Join(about, "; "))
		if code != 200 || n == 0 || out.Results["A"].Error != "" {
			t.Errorf("%s: %d %.2000s", what, code, b)
		}
		return out
	}
	resource := func(what, path string) []byte {
		t.Helper()
		code, b := call("GET", path, nil)
		t.Logf("%s: %d %.300s", what, code, b)
		if code != 200 || len(b) < 10 {
			t.Errorf("%s: %d %.2000s", what, code, b)
		}
		return b
	}

	tempo := map[string]any{"uid": "tempo"}
	query("TraceQL search", map[string]any{"refId": "A", "datasource": tempo, "queryType": "traceql",
		"query": `{ resource.service.name = "tg-grafana" && duration > 10ms }`, "limit": 20, "tableType": "traces"})
	var found spanSearch
	r.getJSON(&found, "/api/spans/search", "q", `{ resource.service.name = "tg-grafana" }`, "limit", "1")
	if len(found.Traces) == 0 {
		t.Fatal("no tg-grafana trace")
	}
	var found2 spanSearch // and on the HTTPS server
	waitFor(t, 20*time.Second, "a tg-grafana trace on the HTTPS server", func() error {
		if err := tlsSrv.do("GET", "/api/spans/search?limit=1&q="+url.QueryEscape(`{ resource.service.name = "tg-grafana" }`), 0, nil, &found2); err != nil {
			return err
		}
		if len(found2.Traces) == 0 {
			return fmt.Errorf("none yet")
		}
		return nil
	})
	query("trace by id", map[string]any{"refId": "A", "datasource": tempo, "queryType": "traceId", "query": found.Traces[0].TraceID})
	query("TraceQL metrics", map[string]any{"refId": "A", "datasource": tempo, "queryType": "traceql",
		"query": `{ resource.service.name = "tg-grafana" } | rate() by (name)`, "step": "15s", "metricsQueryType": "range"})
	sec := func(ms int64) string { return fmt.Sprint(ms / 1000) }
	// The data source's own resources, as its query editor asks for them.
	resource("tag names", "/api/datasources/uid/tempo/resources/tags?limit=5000&start="+sec(from)+"&end="+sec(to))
	resource("tag values", "/api/datasources/uid/tempo/resources/tag-values?limit=5000&tag=resource.service.name&start="+sec(from)+"&end="+sec(to))

	pyro := map[string]any{"uid": "pyro"}
	cpu := "process_cpu:cpu:nanoseconds:cpu:nanoseconds"
	resource("profile types", fmt.Sprintf("/api/datasources/uid/pyro/resources/profileTypes?start=%d&end=%d", from, to))
	resource("label names", fmt.Sprintf("/api/datasources/uid/pyro/resources/labelNames?query=%s&start=%d&end=%d", url.QueryEscape("{}"), from, to))
	resource("label values", fmt.Sprintf("/api/datasources/uid/pyro/resources/labelValues?label=service_name&query=%s&start=%d&end=%d", url.QueryEscape("{}"), from, to))
	fl := query("flame graph and series", map[string]any{"refId": "A", "datasource": pyro, "queryType": "both", "profileTypeId": cpu,
		"labelSelector": `{service_name="grafana-test"}`, "groupBy": []string{}})
	if n, _ := fl.rows(); n < 3 { // the series' point, and the flame graph's total and tracesRealBurn
		t.Errorf("flame graph and series: %+v", fl)
	}
	query("series by service", map[string]any{"refId": "A", "datasource": pyro, "queryType": "metrics", "profileTypeId": cpu,
		"labelSelector": `{}`, "groupBy": []string{"service_name"}})

	// Tempo's streaming search and metrics: Grafana's page subscribes to Grafana Live, whose backend calls UniDash's
	// gRPC, over TLS for an https URL (trusting UniDash's certificate, with a server name it holds) and HTTP/2 without
	// TLS (h2c) for an http one, with the token as basic auth or a header.
	timeRange := map[string]any{"from": time.UnixMilli(from).UTC().Format(time.RFC3339), "to": time.UnixMilli(to).UTC().Format(time.RFC3339)}
	for _, uid := range []string{"tempo-h2c", "tempo-tls", "tempo-h2c-basic", "tempo-tls-header"} {
		want := found.Traces[0].TraceID
		if strings.Contains(uid, "tls") {
			want = found2.Traces[0].TraceID
		}
		state, msg, results := grafanaStream(t, strings.TrimPrefix(gf, "http://"), "default/ds/"+uid+"/search/"+uid+"-1", map[string]any{
			"refId": "A", "queryType": "traceql", "query": `{ resource.service.name = "tg-grafana" }`, "limit": 20, "tableType": "traces",
			"SpansPerSpanSet": 3, "timeRange": timeRange})
		if state != "done" || msg != "" || len(results) == 0 || !strings.Contains(string(results[len(results)-1]), want[:16]) {
			t.Errorf("%s streaming search: %s %s %.1000s", uid, state, msg, results)
		}
		state, msg, results = grafanaStream(t, strings.TrimPrefix(gf, "http://"), "default/ds/"+uid+"/metrics/"+uid+"-2", map[string]any{
			"refId": "A", "queryType": "traceql", "query": `{ resource.service.name = "tg-grafana" } | rate()`, "metricsQueryType": "range",
			"step": 15e9, "timeRange": timeRange})
		if state != "done" || msg != "" || len(results) == 0 || !strings.Contains(string(results[len(results)-1]), "timeseries") {
			t.Errorf("%s streaming metrics: %s %s %.1000s", uid, state, msg, results)
		}
	}
}

// grafanaStream subscribes to a Grafana Live channel of a data source, as Tempo's streaming search and metrics do from
// its pages, over a WebSocket (by hand: no dependency for it), and gives the frames it sends till it says done or
// error.
func grafanaStream(t *testing.T, addr, channel string, data any) (state, errMsg string, results []json.RawMessage) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	fmt.Fprintf(c, "GET /api/live/ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dW5pZGFzaHRlc3RrZXkxMg==\r\nSec-WebSocket-Version: 13\r\nAuthorization: Basic YWRtaW46YWRtaW4=\r\n\r\n", addr)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("Grafana Live: %v %v", err, resp)
	}
	write := func(op byte, p []byte) {
		h := []byte{0x80 | op}
		switch {
		case len(p) < 126:
			h = append(h, 0x80|byte(len(p)))
		case len(p) < 1<<16:
			h = append(h, 0x80|126, byte(len(p)>>8), byte(len(p)))
		default:
			h = binary.BigEndian.AppendUint64(append(h, 0x80|127), uint64(len(p)))
		}
		key := []byte{7, 1, 3, 9} // a client's frames are masked
		for i, b := range p {
			key = append(key, b^key[i%4])
		}
		c.Write(append(h, key...))
	}
	read := func() []byte { // a message, answering pings
		var msg []byte
		for {
			h := make([]byte, 2)
			if _, err := io.ReadFull(br, h); err != nil {
				t.Fatalf("Grafana Live: %v", err)
			}
			n := uint64(h[1] & 0x7f)
			if n >= 126 {
				ext := make([]byte, map[bool]int{true: 2, false: 8}[n == 126])
				io.ReadFull(br, ext)
				n = binary.BigEndian.Uint64(append(make([]byte, 8-len(ext)), ext...))
			}
			p := make([]byte, n)
			io.ReadFull(br, p)
			switch op := h[0] & 0x0f; {
			case op == 9:
				write(10, p)
			case op == 8:
				t.Fatalf("Grafana Live closed: %q", p)
			case op < 8:
				if msg = append(msg, p...); h[0]&0x80 != 0 {
					return msg
				}
			}
		}
	}
	sub, _ := json.Marshal(map[string]any{"id": 2, "subscribe": map[string]any{"channel": channel, "data": data}})
	write(1, []byte(`{"id":1,"connect":{"name":"unidash-test"}}`+"\n"+string(sub)))
	for {
		for _, line := range bytes.Split(read(), []byte("\n")) {
			var m struct {
				ID    int
				Error *struct{ Message string }
				Push  *struct {
					Pub struct {
						Data struct {
							Data struct{ Values [][]json.RawMessage }
						}
					}
				}
			}
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			if string(bytes.TrimSpace(line)) == "{}" { // a ping
				write(1, []byte("{}"))
				continue
			}
			if json.Unmarshal(line, &m) != nil {
				t.Fatalf("Grafana Live sent %s", line)
			}
			if m.Error != nil {
				return "error", fmt.Sprintf("command %d: %s", m.ID, m.Error.Message), nil
			}
			if m.Push == nil {
				continue
			}
			v := m.Push.Pub.Data.Data.Values // result, metrics, state, error
			if len(v) < 4 || len(v[2]) == 0 {
				continue
			}
			json.Unmarshal(v[2][0], &state)
			if len(v[3]) > 0 {
				json.Unmarshal(v[3][0], &errMsg)
			}
			if len(v[0]) > 0 {
				results = append(results, v[0][0])
			}
			if state == "done" || state == "error" {
				return state, errMsg, results
			}
		}
	}
}

// sampling calls /api/sampling as the admin: GET into out, or PUT in.
func (r *traceRig) sampling(method string, in, out any) {
	r.t.Helper()
	r.do(method, "/api/sampling", in, out)
}

// testTailSampling turns tail sampling on (errors kept, none of the rest) and sends telemetrygen's traces, 20 failed
// and 30 fine, to UniDash's port: the failed ones are kept whole, the others dropped.
func testTailSampling(t *testing.T, r *traceRig) {
	type counts struct{ Counts map[string]int64 }
	var before counts
	r.sampling("GET", nil, &before)
	r.sampling("PUT", map[string]any{"tailSampling": true, "keepErrors": true, "slowerThan": 0, "share": 0, "wait": 2}, nil)
	t.Cleanup(func() { r.sampling("PUT", map[string]any{"tailSampling": false}, nil) })
	gen := func(name, status string, traces int) {
		runContainer(t, name, telemetrygenImage, []string{"--add-host=host.docker.internal:host-gateway"}, "traces",
			"--traces", fmt.Sprint(traces), "--child-spans", "2", "--rate", "0", "--otlp-insecure", "--otlp-http", "--service", "tg-tail",
			"--status-code", status, "--otlp-endpoint", fmt.Sprintf("host.docker.internal:%d", r.port),
			"--otlp-header", `Authorization="Bearer `+r.token+`"`)
	}
	gen("tg-tail-failed", "Error", 20)
	gen("tg-tail-fine", "Unset", 30)
	var now counts
	waitFor(t, 30*time.Second, "the traces to be decided", func() error {
		r.sampling("GET", nil, &now)
		if now.Counts["kept"]-before.Counts["kept"] != 20 || now.Counts["dropped"]-before.Counts["dropped"] != 30 || now.Counts["spansWaiting"] != 0 {
			return fmt.Errorf("counts %v, before %v", now.Counts, before.Counts)
		}
		return nil
	})
	if d := now.Counts["spansDropped"] - before.Counts["spansDropped"]; d != 90 {
		t.Errorf("%d spans dropped, want 90", d)
	}
	rng := []string{"from", fmt.Sprint(time.Now().Add(-10 * time.Minute).Unix()), "to", fmt.Sprint(time.Now().Add(time.Minute).Unix())}
	var found spanSearch
	waitFor(t, 10*time.Second, "the kept traces stored", func() error {
		r.getJSON(&found, "/api/spans/search", append([]string{"q", `{ resource.service.name = "tg-tail" }`, "limit", "100"}, rng...)...)
		if len(found.Traces) != 20 {
			return fmt.Errorf("%d traces", len(found.Traces))
		}
		return nil
	})
	for _, tr := range found.Traces {
		if tr.Spans != 3 || tr.Services["tg-tail"].Errors != 3 {
			t.Errorf("a kept trace: %+v", tr)
		}
	}
}

// testTracesCluster runs three `unidash serve` processes on one PostgreSQL (without HTTPS, as HotROD's exporter
// can't use it): telemetrygen sends traces to the first, HotROD to the second, and the third answers searches, trace
// lookups and the service graph. It needs UNIDASH_TEST_PG.
func testTracesCluster(t *testing.T) {
	db := pgURL(t) // dropped after the processes stop: cleanups run last first
	tmp := t.TempDir()
	bin := unidashBin(t)
	password := rand.Text() // never printed
	pw := exec.Command(bin, "passwd", "-db", db, "-data", filepath.Join(tmp, "passwd"), "-user", "admin")
	pw.Stdin = strings.NewReader(password + "\n")
	if out, err := pw.CombinedOutput(); err != nil {
		t.Fatalf("passwd: %v\n%s", err, out)
	}
	ports := freePorts(t, 3)
	var peers []string
	for _, p := range ports {
		peers = append(peers, "127.0.0.1:"+strconv.Itoa(p))
	}
	mods := filepath.Join(tmp, "modules")
	os.Mkdir(mods, 0o755)
	servers := make([]*e2eServer, 3)
	for i, port := range ports {
		name := fmt.Sprintf("s%d", i+1)
		p := startProc(t, name, bin, []string{"serve", "-addr", "0.0.0.0:" + strconv.Itoa(port), "-tls=false", "-data", filepath.Join(tmp, name),
			"-modules", mods, "-policy", filepath.Join(tmp, "no-policy.json"), "-db", db, "-peers", strings.Join(peers, ","), "-name", name,
			"-advertise", "http://" + peers[i]}, nil)
		servers[i] = &e2eServer{e2eProc: p, url: "http://" + peers[i]}
	}
	for _, s := range servers {
		waitFor(t, 30*time.Second, s.name+" to listen", func() error {
			if !s.running() {
				t.Fatalf("%s stopped:\n%s", s.name, s.out.String())
			}
			if !strings.Contains(s.out.String(), "listening on") {
				return fmt.Errorf("not yet")
			}
			return nil
		})
		jar, _ := cookiejar.New(nil)
		s.c = &http.Client{Jar: jar, Timeout: 20 * time.Second}
		if err := s.do("POST", "/api/login", 0, map[string]any{"user": "admin", "password": password}, nil); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, 30*time.Second, "every server to see three alive", func() error {
		for _, s := range servers {
			st, err := s.status()
			if err != nil {
				return err
			}
			if n := strings.Count(fmt.Sprint(st.Members), "alive"); n != 3 {
				return fmt.Errorf("%s sees %+v", s.name, st.Members)
			}
		}
		return nil
	})
	if err := servers[0].do("PUT", "/api/cluster/settings", 0, ClusterSettings{Replicas: 2, Storage: "local"}, nil); err != nil {
		t.Fatal(err)
	}
	var tok struct{ Token string }
	if err := servers[0].do("POST", "/api/tokens", 0, map[string]any{"name": "senders", "user": "admin", "scope": "full"}, &tok); err != nil {
		t.Fatal(err)
	}

	runContainer(t, "tg-cluster", telemetrygenImage, []string{"--add-host=host.docker.internal:host-gateway"}, "traces",
		"--traces", "20", "--child-spans", "2", "--rate", "0", "--otlp-insecure", "--otlp-http", "--service", "tg-cluster",
		"--otlp-endpoint", fmt.Sprintf("host.docker.internal:%d", ports[0]), "--otlp-header", `Authorization="Bearer `+tok.Token+`"`)
	testContainer(t, "hotrod-cluster", hotrodImage, nil, []string{"-p", "127.0.0.1::8080",
		"-e", fmt.Sprintf("OTEL_EXPORTER_OTLP_ENDPOINT=http://host.docker.internal:%d", ports[1]),
		"-e", "OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer%20" + tok.Token}, "all")
	front := "http://" + hostPort(t, "hotrod-cluster", 8080)
	for i := range 4 {
		waitFor(t, 20*time.Second, "HotROD's dispatch", func() error {
			resp, err := http.Get(fmt.Sprintf("%s/dispatch?customer=%d&nonse=%d", front, []int{123, 392, 731, 567}[i], i))
			if err != nil {
				return err
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				return fmt.Errorf("dispatch: %d", resp.StatusCode)
			}
			return nil
		})
	}

	third := servers[2]
	rng := fmt.Sprintf("&from=%d&to=%d", time.Now().Add(-10*time.Minute).Unix(), time.Now().Add(time.Minute).Unix())
	var found spanSearch
	waitFor(t, 30*time.Second, "telemetrygen's traces on the third", func() error {
		if err := third.do("GET", "/api/spans/search?limit=100&q="+url.QueryEscape(`{ resource.service.name = "tg-cluster" }`)+rng, 0, nil, &found); err != nil {
			return err
		}
		if len(found.Traces) != 20 || found.Traces[0].Spans != 3 {
			return fmt.Errorf("%d traces", len(found.Traces))
		}
		return nil
	})
	var tr spanTrace
	if err := third.do("GET", "/api/spans/trace/"+found.Traces[0].TraceID, 0, nil, &tr); err != nil || len(tr.Spans) != 3 {
		t.Errorf("a telemetrygen trace on the third: %v %d spans", err, len(tr.Spans))
	}
	want := []string{"customer>mysql", "driver>redis-manual", "frontend>customer", "frontend>driver", "frontend>route", "redis-manual>redis"}
	waitFor(t, 30*time.Second, "HotROD's service graph on the third", func() error {
		var g serviceGraph
		if err := third.do("GET", "/api/spans/servicegraph?"+rng[1:], 0, nil, &g); err != nil {
			return err
		}
		var edges []string
		for _, e := range g.Edges {
			edges = append(edges, e.Source+">"+e.Target)
		}
		if fmt.Sprint(edges) != fmt.Sprint(want) {
			return fmt.Errorf("edges %v", edges)
		}
		return nil
	})
	if err := third.do("GET", "/api/spans/search?limit=1&q="+url.QueryEscape(`{ resource.service.name = "frontend" && name = "GET /dispatch" }`)+rng, 0, nil, &found); err != nil || len(found.Traces) == 0 {
		t.Fatalf("a HotROD trace on the third: %v %+v", err, found)
	}
	if err := third.do("GET", "/api/spans/trace/"+found.Traces[0].TraceID, 0, nil, &tr); err != nil || len(tr.Spans) != found.Traces[0].Spans || len(tr.Spans) < 20 {
		t.Errorf("a HotROD trace of %d spans on the third: %v %d", found.Traces[0].Spans, err, len(tr.Spans))
	}
}
