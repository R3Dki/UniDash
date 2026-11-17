package main

// gen.go: the benchmark's log lines. The same seed gives the same lines, so every system gets the same data.
//
// 50 services × 8 hosts × 4 levels = 1600 streams, labeled {job, service_name, host, level}. Services get lines by a
// Zipf-like weight (the first is ~10 times as busy as the last), levels 72% info, 15% debug, 9% warn, 4% error. Each
// line is an nginx-style access line, a JSON line or a plain application line (the mix depends on the service),
// 150 to 400 bytes, with high-cardinality ids (request, trace, user) and words drawn from a Zipf distribution.

import (
	"math"
	"math/rand"
	"sort"
	"strconv"
	"time"
)

const needleID = "feedfacecafebeef0123456789abcdef" // stands in for a request id now and then: a needle to search for

var services = []string{"checkout", "payments", "auth", "cart", "catalog", "search", "inventory", "shipping", "orders", "users",
	"notifications", "email", "recommendations", "reviews", "pricing", "billing", "invoices", "gateway", "frontend", "admin",
	"reports", "analytics", "ingest", "scheduler", "worker", "media", "thumbnails", "uploads", "sessions", "tokens",
	"ledger", "fraud", "risk", "kyc", "loyalty", "coupons", "ads", "tracking", "geo", "maps",
	"chat", "support", "tickets", "audit", "config", "flags", "metrics-api", "webhooks", "partners", "exports"}

var levels = []struct {
	name, upper string
	w           float64
}{{"info", "INFO ", .72}, {"debug", "DEBUG", .15}, {"warn", "WARN ", .09}, {"error", "ERROR", .04}}

const hostsPerService = 8

type benchStream struct {
	labels string // as Loki's push takes them
	svc    int
	host   string
	level  int
	weight float64
}

func benchStreams() []benchStream {
	var out []benchStream
	for si, svc := range services {
		for h := range hostsPerService {
			host := "ip-10-" + strconv.Itoa(si) + "-" + strconv.Itoa(h*17%250) + "-" + strconv.Itoa(10+h)
			for li, lv := range levels {
				out = append(out, benchStream{
					labels: `{job="bench", service_name="` + svc + `", host="` + host + `", level="` + lv.name + `"}`,
					svc:    si, host: host, level: li,
					weight: lv.w / math.Pow(float64(si+1), 0.6) / hostsPerService,
				})
			}
		}
	}
	return out
}

// partition shares the streams out to n senders with about the same weight each, as n shippers would.
func partition(streams []benchStream, n int) [][]int {
	order := make([]int, len(streams))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return streams[order[a]].weight > streams[order[b]].weight })
	parts, load := make([][]int, n), make([]float64, n)
	for _, i := range order {
		k := 0
		for j := range load {
			if load[j] < load[k] {
				k = j
			}
		}
		parts[k] = append(parts[k], i)
		load[k] += streams[i].weight
	}
	return parts
}

var (
	nouns = []string{"order", "payment", "user", "session", "cart", "item", "invoice", "request", "token", "account", "product",
		"shipment", "customer", "job", "batch", "record", "event", "message", "file", "image", "report", "cache", "connection",
		"query", "transaction", "refund", "coupon", "review", "price", "stock", "warehouse", "address", "profile", "subscription",
		"notification", "email", "webhook", "upload", "export", "import", "index", "document", "ticket", "queue", "worker", "lock",
		"lease", "snapshot", "checkpoint", "partition", "replica", "shard", "node", "cluster", "pod", "container", "volume",
		"bucket", "object", "key", "secret", "certificate", "config", "flag", "rule", "policy", "quota", "limit", "metric", "span",
		"trace", "alert", "incident", "schedule", "task", "retry", "handler", "route", "endpoint", "client", "server",
		"upstream", "database", "table", "row", "migration", "schema", "template", "page", "response", "header", "payload",
		"signature", "digest", "nonce", "login", "password", "role", "group", "permission", "tenant", "organization", "region",
		"zone", "balance", "ledger", "entry", "error", "status", "delivery", "carrier", "label", "discount", "basket", "wishlist"}
	verbs = []string{"created", "updated", "deleted", "processed", "received", "sent", "fetched", "stored", "loaded", "validated",
		"rejected", "accepted", "queued", "started", "finished", "completed", "scheduled", "retried", "skipped", "cached", "evicted",
		"refreshed", "synced", "published", "consumed", "acknowledged", "resolved", "expired", "renewed", "opened", "closed",
		"reserved", "released", "charged", "captured", "settled", "indexed", "compressed", "uploaded", "downloaded"}
	errVerbs = []string{"create", "update", "delete", "process", "send", "fetch", "store", "load", "validate", "charge",
		"connect to", "reserve", "publish", "sync", "refresh", "capture"}
	adjectives = []string{"new", "pending", "active", "stale", "expired", "partial", "full", "empty", "large", "small", "primary",
		"secondary", "remote", "local", "cached", "default", "temporary", "invalid", "valid", "duplicate"}
	errorMsgs = []string{"connection refused", "context deadline exceeded", "i/o timeout", "connection reset by peer",
		"too many open files", "no such host", "upstream timed out", "deadlock detected", "unique constraint violation",
		"permission denied", "invalid token signature", "rate limit exceeded", "out of memory", "broken pipe",
		"certificate has expired", "unexpected EOF", "lock wait timeout exceeded", "service unavailable",
		"nil pointer dereference", "disk quota exceeded"}
	warnMsgs = []string{"slow query took", "retrying after", "cache miss after", "deprecated endpoint called, took",
		"high memory usage while waiting", "queue depth growing, waited", "request timed out, retrying in",
		"falling back to replica after", "token expires soon, renewed in", "circuit breaker half-open after"}
	methods  = []string{"GET", "GET", "GET", "GET", "POST", "POST", "PUT", "DELETE", "PATCH"}
	referers = []string{"-", "https://shop.example.com/", "https://shop.example.com/cart", "https://www.google.com/",
		"https://shop.example.com/account/orders", "-"}
	agents = []string{"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:144.0) Gecko/20100101 Firefox/144.0",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 19_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.1 Mobile/15E148 Safari/604.1",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 15_6) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.0 Safari/605.1.15",
		"okhttp/4.12.0", "Go-http-client/2.0", "curl/8.11.1", "python-requests/2.32.3"}
	statuses = [][]int{{200, 200, 200, 200, 200, 200, 200, 201, 204, 301, 304, 404}, {200}, {404, 409, 429, 499}, {500, 502, 503, 504}}
	threads  = []string{"main", "http-nio-8080-exec-3", "http-nio-8080-exec-11", "pool-3-thread-7", "scheduler-1", "kafka-consumer-2", "grpc-default-executor-5", "worker-12"}
)

// gen makes one sender's lines: from its streams, by weight.
type gen struct {
	r       *rand.Rand
	streams []int     // indexes into all
	cum     []float64 // their cumulative weights
	all     []benchStream
	words   *rand.Zipf
}

func newGen(seed int64, all []benchStream, mine []int) *gen {
	g := &gen{r: rand.New(rand.NewSource(seed)), streams: mine, all: all}
	sum := 0.0
	for _, i := range mine {
		sum += all[i].weight
		g.cum = append(g.cum, sum)
	}
	g.words = rand.NewZipf(g.r, 1.1, 2, uint64(len(nouns)-1))
	return g
}

func (g *gen) weight() float64 { return g.cum[len(g.cum)-1] }

// next picks a stream and appends a line of it, dated ts, to b; with needle, needleID is its request id.
func (g *gen) next(b []byte, ts int64, needle bool) ([]byte, int) {
	k := g.streams[min(sort.SearchFloat64s(g.cum, g.r.Float64()*g.weight()), len(g.streams)-1)]
	return g.line(b, &g.all[k], ts, needle), k
}

func (g *gen) pick(list []string) string { return list[g.r.Intn(len(list))] }
func (g *gen) noun() string              { return nouns[g.words.Uint64()] }

func (g *gen) line(b []byte, s *benchStream, ts int64, needle bool) []byte {
	t := time.Unix(0, ts).UTC()
	status := statuses[s.level][g.r.Intn(len(statuses[s.level]))]
	f := 2                                 // 0 access, 1 JSON, 2 application
	switch p := g.r.Intn(100); s.svc % 3 { // web services log access lines, APIs JSON, the rest plain application lines
	case 0:
		f = 1
		if p < 60 {
			f = 0
		}
	case 1:
		if p < 80 {
			f = 1
		}
	default:
		if p >= 85 {
			f = 1
		}
	}
	switch f {
	case 0: // access
		b = append(b, "10."...)
		b = strconv.AppendInt(b, int64(s.svc), 10)
		b = append(b, '.')
		b = strconv.AppendInt(b, int64(g.r.Intn(256)), 10)
		b = append(b, '.')
		b = strconv.AppendInt(b, int64(g.r.Intn(256)), 10)
		b = append(b, " - - ["...)
		b = t.AppendFormat(b, "02/Jan/2006:15:04:05 -0700")
		b = append(b, `] "`...)
		b = append(b, g.pick(methods)...)
		b = append(b, ' ')
		b = g.path(b)
		b = append(b, ` HTTP/1.1" `...)
		b = strconv.AppendInt(b, int64(status), 10)
		b = append(b, ' ')
		b = strconv.AppendInt(b, int64(200+g.r.Intn(40000)), 10)
		b = append(b, ` "`...)
		b = append(b, g.pick(referers)...)
		b = append(b, `" "`...)
		b = append(b, g.pick(agents)...)
		b = append(b, `" rt=`...)
		b = strconv.AppendFloat(b, g.r.ExpFloat64()*0.05, 'f', 3, 64)
		b = append(b, " req_id="...)
		b = g.id(b, needle)
	case 1: // JSON
		b = append(b, `{"ts":"`...)
		b = t.AppendFormat(b, time.RFC3339Nano)
		b = append(b, `","level":"`...)
		b = append(b, levels[s.level].name...)
		b = append(b, `","logger":"`...)
		b = append(b, services[s.svc]...)
		b = append(b, '.')
		b = append(b, g.noun()...)
		b = append(b, `","msg":"`...)
		b = g.msg(b, s.level)
		b = append(b, `","request_id":"`...)
		b = g.id(b, needle)
		b = append(b, `","trace_id":"`...)
		b = appendHex(b, g.r.Uint64(), 16)
		b = append(b, `","user_id":`...)
		b = strconv.AppendInt(b, int64(g.r.Intn(500000)), 10)
		b = append(b, `,"method":"`...)
		b = append(b, g.pick(methods)...)
		b = append(b, `","path":"`...)
		b = g.path(b)
		b = append(b, `","status":`...)
		b = strconv.AppendInt(b, int64(status), 10)
		b = append(b, `,"duration_ms":`...)
		b = strconv.AppendInt(b, int64(g.r.ExpFloat64()*40), 10)
		if s.level == 3 {
			b = append(b, `,"error":"`...)
			b = append(b, g.pick(errorMsgs)...)
			b = append(b, '"')
		}
		b = append(b, '}')
	default: // application
		b = t.AppendFormat(b, "2006-01-02T15:04:05.000Z07:00")
		b = append(b, ' ')
		b = append(b, levels[s.level].upper...)
		b = append(b, " ["...)
		b = append(b, g.pick(threads)...)
		b = append(b, "] com.example."...)
		b = append(b, services[s.svc]...)
		b = append(b, '.')
		n := g.noun()
		b = append(b, n[0]-32)
		b = append(b, n[1:]...)
		b = append(b, "Service - "...)
		b = g.msg(b, s.level)
		b = append(b, " (user="...)
		b = strconv.AppendInt(b, int64(g.r.Intn(500000)), 10)
		b = append(b, ", req="...)
		b = g.id(b, needle)
		b = append(b, ')')
	}
	return b
}

func (g *gen) msg(b []byte, level int) []byte {
	switch level {
	case 3:
		b = append(b, "failed to "...)
		b = append(b, g.pick(errVerbs)...)
		b = append(b, ' ')
		b = append(b, g.noun()...)
		b = append(b, ' ')
		b = strconv.AppendInt(b, int64(g.r.Intn(100000)), 10)
		b = append(b, ": "...)
		return append(b, g.pick(errorMsgs)...)
	case 2:
		b = append(b, g.pick(warnMsgs)...)
		b = append(b, ' ')
		b = strconv.AppendInt(b, int64(200+g.r.Intn(5000)), 10)
		b = append(b, "ms for "...)
		b = append(b, g.noun()...)
		b = append(b, ' ')
		return strconv.AppendInt(b, int64(g.r.Intn(100000)), 10)
	}
	b = append(b, g.pick(verbs)...)
	b = append(b, ' ')
	if g.r.Intn(3) == 0 {
		b = append(b, g.pick(adjectives)...)
		b = append(b, ' ')
	}
	b = append(b, g.noun()...)
	b = append(b, ' ')
	if g.r.Intn(2) == 0 {
		b = append(b, "ord_"...)
		b = appendHex(b, g.r.Uint64(), 8)
	} else {
		b = strconv.AppendInt(b, int64(g.r.Intn(1000000)), 10)
	}
	b = append(b, " for "...)
	b = append(b, g.noun()...)
	b = append(b, ' ')
	b = strconv.AppendInt(b, int64(g.r.Intn(100000)), 10)
	b = append(b, " in "...)
	b = strconv.AppendInt(b, int64(g.r.ExpFloat64()*30), 10)
	return append(b, "ms"...)
}

func (g *gen) path(b []byte) []byte {
	b = append(b, "/api/v"...)
	b = strconv.AppendInt(b, int64(1+g.r.Intn(2)), 10)
	b = append(b, '/')
	b = append(b, g.noun()...)
	b = append(b, "s/"...)
	b = strconv.AppendInt(b, int64(g.r.Intn(1000000)), 10)
	if g.r.Intn(3) == 0 {
		b = append(b, '/')
		b = append(b, g.noun()...)
		b = append(b, 's')
	}
	if g.r.Intn(5) == 0 {
		b = append(b, "?page="...)
		b = strconv.AppendInt(b, int64(1+g.r.Intn(20)), 10)
	}
	return b
}

func (g *gen) id(b []byte, needle bool) []byte {
	if needle {
		return append(b, needleID...)
	}
	return appendHex(appendHex(b, g.r.Uint64(), 16), g.r.Uint64(), 16)
}

func appendHex(b []byte, x uint64, digits int) []byte {
	const hex = "0123456789abcdef"
	for i := digits - 1; i >= 0; i-- {
		b = append(b, hex[x>>(4*uint(i))&15])
	}
	return b
}
