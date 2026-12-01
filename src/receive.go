package unidash

// unidash receive: log and trace receivers (syslog, the Loki push API, OTLP logs and traces over HTTP and
// gRPC, Zipkin, Jaeger) that run as server sources, each on its own ports, and print what they get as log module
// entries ({"lines":[...]}) or spans ({"spans":[...]}) on stdout.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	rcvMaxBody  = 10 << 20  // bytes of a request body, after decompression
	rcvMaxLine  = 1 << 20   // bytes of one line
	rcvBatch    = 512 << 10 // bytes of one printed {"lines":[...]}, well under UniDash's message limit
	rcvMaxConns = 256       // syslog TCP senders at once
)

// rcvLimits are what one push may cost, so anyone who can reach a port can't take the memory or the slots: a
// receiver's flags, or the Rules of the server's own port. One process is one or the other, so they're its own.
type rcvLimits struct {
	Items     int           // lines, spans or profiles in one request; 5 times as many attributes, JSON objects and arrays or Thrift structs
	Out       int           // bytes one request may print as, shared labels and resources counted for every line or span
	Reading   int           // HTTP bodies being read or waiting to be decoded at once
	Decoding  int           // HTTP bodies decoded at once; more wait, so memory stays bounded
	BodyTime  time.Duration // to send a request body in, so slow senders can't hold the reading slots
	Idle      time.Duration // a syslog TCP sender may wait between messages (and take to finish one, or its TLS handshake)
	HostConns int           // syslog TCP senders from one address, so one can't take them all
}

// rcvDefaultLimits are the server profile's (Rules).
var rcvDefaultLimits = rcvLimits{Items: 100_000, Out: 64 << 20, Reading: 16, Decoding: 4, BodyTime: 30 * time.Second, Idle: 5 * time.Minute, HostConns: 32}

var rcvLimitsNow atomic.Pointer[rcvLimits]

// rcvLim are the limits in effect.
func rcvLim() *rcvLimits {
	if l := rcvLimitsNow.Load(); l != nil {
		return l
	}
	return &rcvDefaultLimits
}

func (l *rcvLimits) values() int { return 5 * l.Items }

func (l *rcvLimits) check() error {
	switch {
	case l.Items < 1 || l.Items > 10_000_000:
		return errors.New("a push holds 1 to 10,000,000 lines, spans or profiles")
	case l.Out < 1<<20:
		return errors.New("a push may print as 1 MB at least")
	case l.Reading < 1 || l.Reading > 4096 || l.Decoding < 1 || l.Decoding > l.Reading:
		return errors.New("1 to 4096 pushes are read at once, and 1 to as many of them decoded")
	case l.BodyTime < time.Second || l.BodyTime > time.Hour:
		return errors.New("a push's body takes 1 second to an hour to send")
	case l.Idle < time.Second || l.HostConns < 1:
		return errors.New("a syslog sender may be idle for a second at least, and send from one connection at least")
	}
	return nil
}

// rcvOver is the error of a push over one of its limits; what it says reads the limit in effect.
type rcvOver int

const (
	errRcvItems rcvOver = iota
	errRcvKVs
	errRcvOut
)

func (e rcvOver) Error() string {
	l := rcvLim()
	switch e {
	case errRcvItems:
		return fmt.Sprintf("over %d lines, spans or profiles in one request: send smaller batches", l.Items)
	case errRcvKVs:
		return fmt.Sprintf("over %d attributes in one request: send smaller batches", l.values())
	}
	return fmt.Sprintf("the request would print as over %d MB (shared labels or resource attributes count for every line or span): send smaller batches or fewer attributes", l.Out>>20)
}

// rcvEntry is one log line as log modules print it.
type rcvEntry struct {
	TS     string            `json:"ts,omitempty"`
	Line   string            `json:"line"`
	Level  string            `json:"level,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	Fields map[string]any    `json:"fields,omitempty"`
	ns     int64             // the time in unix nanoseconds while TS is "": decoders leave TS to the entries printed (dated)
}

// dated sets TS from ns, for printing.
func (e *rcvEntry) dated() {
	if e.TS == "" {
		e.TS = rcvNanos(e.ns)
	}
}

type rcvConfig struct {
	kind   string          // syslog, loki, otlp, zipkin or jaeger
	key    string          // what HTTP and gRPC clients must send as a bearer token or basic auth password
	labels map[string]bool // labels kept as labels; the others become fields

	more      []net.Listener    // more ports the HTTP handler serves, like OTLP's and Jaeger's gRPC ports
	jaegerUDP [2]net.PacketConn // Jaeger's agent ports: Thrift compact (6831) and binary (6832); either may be nil
	stats     *rcvStats         // what it takes in and refuses, for its module's widgets (receive_stats.go); nil: not kept
}

var rcvDefaults = map[string][2]string{ // listen address and labels
	"syslog":    {":5514", "host,app,facility"},
	"loki":      {":3100", "service_name,job,host,container,app,namespace,level"},
	"otlp":      {":4318", "service_name,job,host,container,app,namespace,level"},
	"zipkin":    {":9411", ""},
	"jaeger":    {":14268", ""},
	"pyroscope": {":4040", ""},
}

// rcvPorts are a receiver's other ports: flag, default address and what it's for. "off" turns one off.
var rcvPorts = map[string][][3]string{
	"otlp":   {{"grpc", ":4317", "address for OTLP over gRPC (logs, traces and profiles)"}},
	"jaeger": {{"grpc", ":14250", "address for Jaeger's gRPC (api_v2 PostSpans)"}, {"compact", ":6831", "UDP address for the agent's Thrift compact"}, {"binary", ":6832", "UDP address for the agent's Thrift binary"}},
}

func receiveCmd(args []string) {
	if len(args) > 0 && args[0] == "mqtt" { // mqtt.go and snmp_trap.go: for devices
		receiveMQTT(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "snmptrap" {
		receiveSNMPTrap(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "test" { // the syslog and loki modules' Send a test line
		receiveTest(args[1:])
		return
	}
	if len(args) == 0 || rcvDefaults[args[0]][0] == "" {
		fmt.Fprintln(os.Stderr, "usage: unidash receive syslog|loki|otlp|zipkin|jaeger|pyroscope [-listen ADDR] [-grpc ADDR] [-compact ADDR] [-binary ADDR] [-key SECRET] [-tls-cert FILE -tls-key FILE] [-labels a,b,c] "+
			"[-max-items N] [-max-output MB] [-reading N] [-decoding N] [-body-time 30s] [-idle 5m] [-host-conns N]\n"+
			"       unidash receive mqtt [-broker URL | -listen :1883] [-topic T]... (unidash receive mqtt -h lists its flags)\n"+
			"       unidash receive snmptrap [-listen :1162] [-users FILE]")
		os.Exit(2)
	}
	kind, def := args[0], rcvDefaults[args[0]]
	fs := flag.NewFlagSet("receive "+kind, flag.ExitOnError)
	listen := fs.String("listen", def[0], "address to listen on (syslog: UDP and TCP)")
	key := fs.String("key", "", "key HTTP and gRPC clients must send, as a bearer token or basic auth password (default $SETTING_KEY)")
	cert := fs.String("tls-cert", "", "TLS certificate file (HTTP, gRPC, and syslog over TCP)")
	certKey := fs.String("tls-key", "", "TLS key file")
	labels := fs.String("labels", def[1], "labels kept as labels; the others become fields")
	ports := map[string]*string{}
	for _, p := range rcvPorts[kind] {
		ports[p[0]] = fs.String(p[0], p[1], p[2]+`; "off" for none`)
	}
	limits := rcvLimitFlags(fs)
	fs.Parse(args[1:])
	lim, err := limits()
	if err != nil {
		log.Fatalf("receive %s: %v", kind, err)
	}
	rcvLimitsNow.Store(&lim)
	if *key == "" {
		*key = os.Getenv("SETTING_KEY") // so the key doesn't show in ps
	}
	c := rcvConfig{kind: kind, key: *key, labels: map[string]bool{}, stats: newRcvStats(kind)}
	for _, l := range strings.Split(*labels, ",") {
		if l = strings.TrimSpace(l); l != "" {
			c.labels[l] = true
		}
	}
	var tc *tls.Config
	if *cert != "" || *certKey != "" {
		var err error
		if tc, err = rcvTLS(*cert, *certKey); err != nil {
			log.Fatalf("receive %s: %v", kind, err)
		}
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("receive %s: %v", kind, err)
	}
	if tc != nil {
		ln = tls.NewListener(ln, tc)
	}
	var pc net.PacketConn
	if kind == "syslog" {
		if pc, err = net.ListenPacket("udp", *listen); err != nil {
			log.Fatalf("receive %s: %v", kind, err)
		}
	}
	addrs := map[string]string{}
	for p, a := range ports {
		addrs[p] = *a
	}
	c.openMore(addrs, tc)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := receiveServe(ctx, c, ln, pc, os.Stdout); err != nil {
		log.Fatalf("receive %s: %v", kind, err)
	}
}

// receiveTest sends one test line to this machine's syslog or Loki receiver listening on -listen, for its module's
// Send a test line: what it prints is what the person who pressed it reads.
func receiveTest(args []string) {
	send := map[string]func(addr, key string) error{"syslog": rcvTestSyslog, "loki": rcvTestLoki}
	if len(args) == 0 || send[args[0]] == nil {
		fmt.Fprintln(os.Stderr, "usage: unidash receive test syslog|loki [-listen ADDR] [-key KEY]")
		os.Exit(2)
	}
	kind := args[0]
	fs := flag.NewFlagSet("receive test "+kind, flag.ExitOnError)
	listen := fs.String("listen", rcvDefaults[kind][0], "the address the receiver listens on")
	key := fs.String("key", "", "the Loki receiver's push key (default $SETTING_KEY)")
	fs.Parse(args[1:])
	if *key == "" {
		*key = os.Getenv("SETTING_KEY")
	}
	addr, err := rcvLocal(*listen)
	if err == nil {
		err = send[kind](addr, *key)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "The test line didn't get there: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Sent a test line to %s. It shows in the widget in a moment, from the app unidash.\n", addr)
}

// rcvLocal is where this machine reaches a receiver listening on listen: one listening on every address (:5514,
// 0.0.0.0, [::]) on its loopback.
func rcvLocal(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			host = "::1"
		}
	}
	return net.JoinHostPort(host, port), nil
}

const rcvTestLine = "UniDash test line: the receiver works"

// rcvLimitFlags adds the flags of what one push may cost to fs, the server profile's by default (a module's settings
// may pass them); limits reads them once fs is parsed.
func rcvLimitFlags(fs *flag.FlagSet) (limits func() (rcvLimits, error)) {
	lim := rcvDefaultLimits
	fs.IntVar(&lim.Items, "max-items", lim.Items, "lines, spans or profiles one request may hold (and 5 times as many attributes, JSON objects or Thrift structs)")
	outMB := fs.Int("max-output", lim.Out>>20, "MB one request may print as, the labels and resource attributes its lines or spans share counted for each")
	fs.IntVar(&lim.Reading, "reading", lim.Reading, "HTTP and gRPC bodies read at once")
	fs.IntVar(&lim.Decoding, "decoding", lim.Decoding, "of them decoded at once")
	fs.DurationVar(&lim.BodyTime, "body-time", lim.BodyTime, "time to send a request body in")
	fs.DurationVar(&lim.Idle, "idle", lim.Idle, "syslog over TCP: time a sender may go without a message before it's let go")
	fs.IntVar(&lim.HostConns, "host-conns", lim.HostConns, fmt.Sprintf("syslog over TCP: senders from one address at once (of %d)", rcvMaxConns))
	return func() (rcvLimits, error) {
		lim.Out = *outMB << 20
		return lim, lim.check()
	}
}

// openMore opens a receiver's other ports (rcvPorts) at addrs into c. One that can't be opened, like :4317 taken
// by a collector on the same machine, is left out with a word in the log: only -listen is a must.
func (c *rcvConfig) openMore(addrs map[string]string, tc *tls.Config) {
	for _, p := range rcvPorts[c.kind] {
		name, addr := p[0], addrs[p[0]]
		if addr == "" || addr == "off" {
			continue
		}
		var err error
		if name == "grpc" {
			var ln net.Listener
			if ln, err = net.Listen("tcp", addr); err == nil {
				if tc != nil {
					ln = tls.NewListener(ln, tc)
				}
				c.more = append(c.more, ln)
			}
		} else { // compact or binary: Jaeger's UDP
			var pc net.PacketConn
			if pc, err = net.ListenPacket("udp", addr); err == nil {
				c.jaegerUDP[map[string]int{"compact": 0, "binary": 1}[name]] = pc
			}
		}
		if err != nil {
			log.Printf("receive %s: port %s (-%s) can't be used, so it's left out and the rest go on: %v. "+
				"Set it to off, or to a port that's free.", c.kind, addr, name, err)
		}
	}
}

// rcvTLS loads the certificate for a receiver's TCP ports, offering h2, as gRPC needs it.
func rcvTLS(cert, key string) (*tls.Config, error) {
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return nil, err
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}, nil
}

// receiveServe runs a receiver on ln (TCP or HTTP), pc (syslog over UDP; may be nil) and the sockets in c
// until ctx ends, printing entries to w. It closes them all.
func receiveServe(ctx context.Context, c rcvConfig, ln net.Listener, pc net.PacketConn, w io.Writer) error {
	outer := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &rcvOut{w: bufio.NewWriterSize(w, 64<<10), stats: c.stats}
	errc := make(chan error, 4+len(c.more))
	var wg sync.WaitGroup
	if c.stats != nil {
		c.stats.print = out.line
		wg.Go(func() { c.stats.run(ctx) })
	}
	if c.kind == "syslog" {
		if pc != nil {
			wg.Go(func() {
				errc <- rcvUDP(ctx, pc, func(msg []byte, from net.Addr) {
					if msg = bytes.TrimRight(msg, "\r\n\x00"); len(msg) > 0 {
						out.emit([]rcvEntry{c.syslog(string(msg), rcvHost(from), time.Now())})
					}
				})
			})
		}
		wg.Go(func() { errc <- rcvTCP(ctx, ln, c, out) })
	} else {
		srv := &http.Server{Handler: c.stats.counted(rcvHandler(c, out)), ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
		srv.Protocols = new(http.Protocols) // HTTP/2 without TLS too, for gRPC
		srv.Protocols.SetHTTP1(true)
		srv.Protocols.SetHTTP2(true)
		srv.Protocols.SetUnencryptedHTTP2(true)
		context.AfterFunc(ctx, func() {
			sctx, done := context.WithTimeout(context.Background(), 5*time.Second)
			defer done()
			srv.Shutdown(sctx)
		})
		for _, l := range append([]net.Listener{ln}, c.more...) {
			wg.Go(func() { errc <- srv.Serve(l) })
		}
		for i, u := range c.jaegerUDP {
			if u != nil {
				wg.Go(func() {
					errc <- rcvUDP(ctx, u, func(pkt []byte, from net.Addr) {
						if _, err := out.took(jaegerAgentSpans(pkt, i == 0)); err != nil {
							rcvWarn("bad packet from a Jaeger client: %v", err) // UDP: nobody to tell
							c.stats.refuse("UDP", rcvHost(from), []string{"Thrift compact", "Thrift binary"}[i], 0, err.Error(), "")
						}
					})
				})
			}
		}
	}
	var err error
	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	cancel()
	wg.Wait()
	out.emit(nil)
	if outer.Err() != nil {
		return nil
	}
	return err
}

// rcvOut prints entries for UniDash, one message per line, from any goroutine.
type rcvOut struct {
	mu    sync.Mutex
	w     *bufio.Writer
	stats *rcvStats // counts what it prints; nil: not kept
}

// emit prints one entry as one line, or several as {"lines":[...]} messages, and flushes.
func (o *rcvOut) emit(es []rcvEntry) {
	for i := range es {
		es[i].dated()
	}
	rcvPrint(o, "lines", es)
	o.stats.linesIn(es)
}

// rcvSpan is a span as modules print it, in {"spans":[...]}: the traceSpan JSON with its start (unix ns) and name.
type rcvSpan struct {
	Start int64  `json:"start"`
	Name  string `json:"name"`
	traceSpan
}

// took prints the spans a decoder gave. Spans it refused don't fail the push: they're logged, and returned for
// OTLP's partial success.
func (o *rcvOut) took(ss []traceSpan, err error) (*droppedSpans, error) {
	var d *droppedSpans
	if errors.As(err, &d) {
		rcvWarn("%v", d)
		err = nil
	}
	if err != nil {
		return nil, err
	}
	msgs := make([]rcvSpan, len(ss))
	for i, sp := range ss {
		msgs[i] = rcvSpan{sp.Start, sp.Name, sp}
	}
	rcvPrint(o, "spans", msgs)
	o.stats.spansIn(ss, d)
	return d, nil
}

// rcvPrint prints xs as {"<key>":[...]} messages of about rcvBatch bytes at most, and flushes. A single log line
// goes out alone.
func rcvPrint[T any](o *rcvOut, key string, xs []T) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0 // bytes in the open message
	for _, x := range xs {
		b, err := json.Marshal(x)
		if err != nil {
			continue
		}
		if len(xs) == 1 && key == "lines" {
			o.w.Write(b)
			o.w.WriteByte('\n')
			break
		}
		if n > 0 && n+len(b) > rcvBatch {
			o.w.WriteString("]}\n")
			n = 0
		}
		if n == 0 {
			o.w.WriteString(`{"` + key + `":[`)
		} else {
			o.w.WriteByte(',')
		}
		o.w.Write(b)
		n += len(b) + 1
	}
	if n > 0 {
		o.w.WriteString("]}\n")
	}
	o.w.Flush()
}

var rcvWarned atomic.Int64 // unix ns of the last warning

// rcvWarn logs what senders can't be told about, like a bad UDP packet or refused spans, at most once a minute.
func rcvWarn(format string, a ...any) {
	now, last := time.Now().UnixNano(), rcvWarned.Load()
	if now-last >= int64(time.Minute) && rcvWarned.CompareAndSwap(last, now) {
		log.Printf(format, a...)
	}
}

// keep leaves the configured labels as labels and moves the others to fields; a level or
// detected_level label becomes the line's level. Empty labels go.
func (c *rcvConfig) keep(e *rcvEntry) {
	for k, v := range e.Labels {
		switch {
		case v == "":
		case k == "level" || k == "detected_level":
			e.Level = v
		case !c.labels[k]:
			if e.Fields == nil {
				e.Fields = map[string]any{}
			}
			e.Fields[k] = v
		default:
			continue
		}
		delete(e.Labels, k)
	}
}

// ---- HTTP and gRPC receivers (loki, otlp, zipkin, jaeger)

// rcvSlots bound pushes, to the limits in effect even as they change: so many bodies read at once, each within
// the body time so slow senders can't keep a slot, and so many of them decoded at once, a slot taken only once the
// body is in.
type rcvSlots struct {
	mu                sync.Mutex
	freed             *sync.Cond
	reading, decoding int
}

func newRcvSlots() *rcvSlots {
	s := &rcvSlots{}
	s.freed = sync.NewCond(&s.mu)
	return s
}

// wait takes a slot of n, as many as most allows.
func (s *rcvSlots) wait(n *int, most func(l *rcvLimits) int) {
	s.mu.Lock()
	for *n >= most(rcvLim()) {
		s.freed.Wait()
	}
	*n++
	s.mu.Unlock()
}

func (s *rcvSlots) free(ns ...*int) {
	s.mu.Lock()
	for _, n := range ns {
		*n--
	}
	s.mu.Unlock()
	s.freed.Broadcast()
}

// take reads r's body into memory (a few bytes past the most, for the readers after to refuse) with a reading slot,
// and waits for a decoding slot. release frees both; on error the body didn't come in time, and nothing is held.
func (s *rcvSlots) take(w http.ResponseWriter, r *http.Request) (release func(), err error) {
	s.wait(&s.reading, func(l *rcvLimits) int { return l.Reading })
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(rcvLim().BodyTime)) // not every writer can; then ReadTimeout bounds it
	b, err := io.ReadAll(io.LimitReader(r.Body, rcvMaxBody+6))
	if err != nil {
		s.free(&s.reading)
		return nil, fmt.Errorf("reading the body: %w", err)
	}
	r.Body = rcvTaken{bytes.NewReader(b), b}
	s.wait(&s.decoding, func(l *rcvLimits) int { return l.Decoding })
	return func() { s.free(&s.decoding, &s.reading) }, nil
}

// rcvTaken is a request body take read in, which rcvBody needn't read again.
type rcvTaken struct {
	*bytes.Reader
	b []byte
}

func (rcvTaken) Close() error { return nil }

func rcvHandler(c rcvConfig, out *rcvOut) http.Handler {
	mux := http.NewServeMux()
	sem := newRcvSlots()
	// push takes a request body; take decodes and prints it and replies, or fails without writing.
	push := func(take func(w http.ResponseWriter, body []byte, ctype string) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !c.authorized(r) {
				w.Header().Set("WWW-Authenticate", `Basic realm="unidash"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			release, err := sem.take(w, r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusRequestTimeout)
				return
			}
			defer release()
			body, status, err := rcvBody(w, r)
			if err == nil {
				if err = take(w, body, r.Header.Get("Content-Type")); err != nil {
					status = http.StatusBadRequest
				}
			}
			if err != nil {
				http.Error(w, err.Error(), status)
			}
		}
	}
	logs := func(decode func(body []byte, proto bool) ([]rcvEntry, error), reply func(w http.ResponseWriter, proto bool)) http.HandlerFunc {
		return push(func(w http.ResponseWriter, body []byte, ctype string) error {
			proto := strings.Contains(ctype, "protobuf")
			es, err := decode(body, proto)
			if err != nil {
				return err
			}
			out.emit(es)
			reply(w, proto)
			return nil
		})
	}
	spans := func(decode func(body []byte, ctype string) ([]traceSpan, error), code int) http.HandlerFunc {
		return push(func(w http.ResponseWriter, body []byte, ctype string) error {
			if _, err := out.took(decode(body, ctype)); err != nil {
				return err
			}
			w.WriteHeader(code)
			return nil
		})
	}
	grpc := func(call func(msg []byte) ([]byte, error)) http.HandlerFunc { return c.grpc(sem, call) }
	switch c.kind {
	case "loki":
		mux.HandleFunc("POST /loki/api/v1/push", logs(c.loki, func(w http.ResponseWriter, _ bool) { w.WriteHeader(http.StatusNoContent) }))
		mux.HandleFunc("GET /ready", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ready\n") })
	case "otlp":
		mux.HandleFunc("POST /v1/logs", logs(c.otlp, func(w http.ResponseWriter, proto bool) { otlpReply(w, proto, nil) }))
		mux.HandleFunc("POST /v1/traces", push(func(w http.ResponseWriter, body []byte, ctype string) error {
			proto := strings.Contains(ctype, "protobuf")
			d, err := out.took(otlpTraces(body, proto))
			if err == nil {
				otlpReply(w, proto, d)
			}
			return err
		}))
		mux.HandleFunc("POST /opentelemetry.proto.collector.logs.v1.LogsService/Export", grpc(func(msg []byte) ([]byte, error) {
			es, err := c.otlp(msg, true)
			out.emit(es)
			return nil, err
		}))
		mux.HandleFunc("POST /opentelemetry.proto.collector.trace.v1.TraceService/Export", grpc(func(msg []byte) ([]byte, error) {
			d, err := out.took(otlpTraces(msg, true))
			return otlpPartial(d), err
		}))
		otlpProfileRoutes(mux, out, push, grpc) // receive_otlp_profiles.go: /v1development/profiles, /v1/profiles and gRPC
	case "pyroscope": // receive_pyroscope.go
		mux.HandleFunc("POST /ingest", c.pyroscopeHandler(sem, out, func(r *http.Request) ([]profileMsg, error) {
			return pyroscopeIngest(r, rcvBases.baser(), pprofRcvBytes)
		}, false))
		mux.HandleFunc("POST /push.v1.PusherService/Push", c.pyroscopeHandler(sem, out, pyroscopePush, true))
	case "zipkin":
		mux.HandleFunc("POST /api/v2/spans", spans(zipkinSpans, http.StatusAccepted))
		mux.HandleFunc("POST /api/v1/spans", spans(zipkinSpans, http.StatusAccepted))
	case "jaeger":
		mux.HandleFunc("POST /api/traces", spans(func(body []byte, _ string) ([]traceSpan, error) { return jaegerThriftSpans(body) }, http.StatusAccepted))
		mux.HandleFunc("POST /jaeger.api_v2.CollectorService/PostSpans", grpc(func(msg []byte) ([]byte, error) {
			_, err := out.took(jaegerProtoSpans(msg))
			return nil, err
		}))
	}
	return mux
}

// authorized says if r carries the key, as a bearer token or as a basic auth password.
func (c *rcvConfig) authorized(r *http.Request) bool {
	if c.key == "" {
		return true
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if _, p, basic := r.BasicAuth(); basic {
		got, ok = p, true
	}
	return ok && subtle.ConstantTimeCompare([]byte(got), []byte(c.key)) == 1
}

// rcvBody reads a request body, gunzipping or unsnappying it, up to rcvMaxBody bytes. Loki's
// protobuf is snappy whether or not the header says so (Vector says so), so its decoder unsnappies it.
func rcvBody(w http.ResponseWriter, r *http.Request) ([]byte, int, error) {
	var rd io.Reader = http.MaxBytesReader(w, r.Body, rcvMaxBody)
	enc := r.Header.Get("Content-Encoding")
	switch enc {
	case "", "identity", "snappy":
	case "gzip":
		zr, err := gzip.NewReader(rd)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		defer zr.Close()
		rd = zr
	default:
		return nil, http.StatusUnsupportedMediaType, errors.New("unsupported Content-Encoding")
	}
	var b []byte
	var err error
	if t, ok := r.Body.(rcvTaken); ok && enc != "gzip" && len(t.b) <= rcvMaxBody {
		b = t.b // what reading it again would give, without the copy
	} else {
		b, err = io.ReadAll(io.LimitReader(rd, rcvMaxBody+1))
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) || len(b) > rcvMaxBody {
		return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("body over %d bytes", rcvMaxBody)
	}
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	if enc == "snappy" && !strings.HasPrefix(r.URL.Path, "/loki/") {
		if b, err = rcvSnappy(b, rcvMaxBody); err != nil {
			return nil, http.StatusBadRequest, err
		}
	}
	return b, 0, nil
}

// rcvUnmarshal decodes a JSON body into v, refusing one of too many objects and arrays first (rcvLimits): decoded, tiny
// ones like [{},{},…] take a hundred times their bytes.
func rcvUnmarshal(b []byte, v any) error {
	n := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"': // on to the string's end: the next quote after an even number of backslashes
			for {
				j := bytes.IndexByte(b[i+1:], '"')
				if j < 0 {
					i = len(b)
					break
				}
				i += 1 + j
				k := i
				for b[k-1] == '\\' { // the string's own quote stops it
					k--
				}
				if (i-k)%2 == 0 {
					break
				}
			}
		case '{', '[':
			if n++; n > rcvLim().values() {
				return fmt.Errorf("over %d JSON objects and arrays in one request: send smaller batches", rcvLim().values())
			}
		}
	}
	return json.Unmarshal(b, v)
}

// jsonLen is how many bytes json.Marshal prints e as, dated, counted without printing it: a push counts every entry
// for the bytes quota and the most it may print as. Where json.Marshal fails, n is 0 and ok false.
// TestRcvEntryLen and FuzzRcvEntryLen hold it to json.Marshal.
func (e *rcvEntry) jsonLen() (n int, ok bool) {
	n = len(`{"line":}`) + jsonStrLen(e.Line)
	if e.TS != "" {
		n += len(`"ts":,`) + jsonStrLen(e.TS)
	} else if e.ns > 0 {
		n += len(`"ts":"",`) + rcvNanosLen(e.ns)
	}
	if e.Level != "" {
		n += len(`,"level":`) + jsonStrLen(e.Level)
	}
	if len(e.Labels) > 0 {
		n += len(`,"labels":{}`) + len(e.Labels) - 1 // and a comma between each two
		for k, v := range e.Labels {
			n += jsonStrLen(k) + len(":") + jsonStrLen(v)
		}
	}
	if len(e.Fields) > 0 {
		f, ok := jsonAnyLen(e.Fields, 0)
		if !ok { // a value of another kind, or one json.Marshal refuses: printed, as the count must be its
			d := *e
			d.dated()
			b, err := json.Marshal(d)
			return len(b), err == nil
		}
		n += len(`,"fields":`) + f
	}
	return n, true
}

// jsonEscaped is what json.Marshal prints each ASCII byte as in a string when not as itself (\", \n, \u0001, <
// and the like), jsonBadByte an invalid UTF-8 byte (U+FFFD; � before Go 1.25's JSON) and jsonSeparators U+2028
// and U+2029 (\u2028): asked of json.Marshal, so what's counted and printed without it follows the Go it's built with.
var jsonEscaped, jsonBadByte, jsonSeparators = func() (t [utf8.RuneSelf]string, bad string, seps [2]string) {
	inner := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b[1 : len(b)-1])
	}
	for c := range t {
		if s := string(rune(c)); inner(s) != s {
			t[c] = inner(s)
		}
	}
	return t, inner("\xff"), [2]string{inner("\u2028"), inner("\u2029")}
}()

// jsonExtra is how many more bytes than itself each ASCII byte is printed as in a string, jsonMulti for the bytes of
// characters past ASCII (looked at as characters).
var jsonExtra = func() (t [256]uint8) {
	for c := range t {
		if c >= utf8.RuneSelf {
			t[c] = jsonMulti
		} else if e := jsonEscaped[c]; e != "" {
			t[c] = uint8(len(e) - 1)
		}
	}
	return t
}()

const jsonMulti = 0xff

// jsonPlain says how many of s's first bytes json.Marshal prints as they are, at least: by 8 at a time, mostly.
func jsonPlain(s string) int {
	i := 0
	for ; i+8 <= len(s); i += 8 {
		if jsonExtra[s[i]]|jsonExtra[s[i+1]]|jsonExtra[s[i+2]]|jsonExtra[s[i+3]]|jsonExtra[s[i+4]]|jsonExtra[s[i+5]]|jsonExtra[s[i+6]]|jsonExtra[s[i+7]] != 0 {
			break
		}
	}
	return i
}

// jsonStrLen is how many bytes json.Marshal prints s as, quotes included.
func jsonStrLen(s string) int {
	n := 2 + len(s)
	for i := 0; i < len(s); {
		if i += jsonPlain(s[i:]); i == len(s) {
			break
		}
		if x := jsonExtra[s[i]]; x != jsonMulti {
			n += int(x)
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			n += len(jsonBadByte) - 1
		} else if r == '\u2028' || r == '\u2029' {
			n += len(jsonSeparators[0]) - size
		}
		i += size
	}
	return n
}

// appendJSONString appends s as json.Marshal prints it.
func appendJSONString(b []byte, s string) []byte {
	b = append(b, '"')
	from := 0 // of what goes as it is
	for i := jsonPlain(s); i < len(s); {
		var e string
		size := 1
		if c := s[i]; c < utf8.RuneSelf {
			e = jsonEscaped[c]
		} else {
			var r rune
			r, size = utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				e = jsonBadByte
			} else if r == '\u2028' || r == '\u2029' {
				e = jsonSeparators[r-'\u2028']
			}
		}
		if e != "" {
			b = append(append(b, s[from:i]...), e...)
			from = i + size
		}
		i += size
	}
	return append(append(b, s[from:]...), '"')
}

// jsonAnyLen is how many bytes json.Marshal prints v as, for what decoders make: nil, strings, bools, ints, finite
// float64s, and []any and map[string]any of them nested at most 64 deep. ok is false for anything else.
func jsonAnyLen(v any, depth int) (n int, ok bool) {
	var num [32]byte
	switch x := v.(type) {
	case nil:
		return len("null"), true
	case string:
		return jsonStrLen(x), true
	case bool:
		if x {
			return len("true"), true
		}
		return len("false"), true
	case int:
		return len(strconv.AppendInt(num[:0], int64(x), 10)), true
	case int64:
		return len(strconv.AppendInt(num[:0], x, 10)), true
	case float64: // as encoding/json prints it: exponents for the very small and large, without a leading 0 (e-7)
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		f := byte('f')
		if a := math.Abs(x); a != 0 && (a < 1e-6 || a >= 1e21) {
			f = 'e'
		}
		b := strconv.AppendFloat(num[:0], x, f, -1, 64)
		if n := len(b); f == 'e' && n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			return n - 1, true
		}
		return len(b), true
	case []any:
		if x == nil || depth >= 64 {
			return len("null"), x == nil
		}
		n = len("[]") + max(len(x)-1, 0)
		for _, y := range x {
			m, ok := jsonAnyLen(y, depth+1)
			if !ok {
				return 0, false
			}
			n += m
		}
		return n, true
	case map[string]any:
		if x == nil || depth >= 64 {
			return len("null"), x == nil
		}
		n = len("{}") + max(len(x)-1, 0)
		for k, y := range x {
			m, ok := jsonAnyLen(y, depth+1)
			if !ok {
				return 0, false
			}
			n += jsonStrLen(k) + len(":") + m
		}
		return n, true
	}
	return 0, false
}

func rcvNanos(ns int64) string {
	if ns <= 0 {
		return ""
	}
	return time.Unix(0, ns).UTC().Format(time.RFC3339Nano)
}

// rcvNanosLen is len(rcvNanos(ns)): 2006-01-02T15:04:05Z, with the fraction of a second it has, its zeros cut. Years
// are 1970 to 2262.
func rcvNanosLen(ns int64) int {
	if ns <= 0 {
		return 0
	}
	frac := ns % 1e9
	if frac == 0 {
		return len("2006-01-02T15:04:05Z")
	}
	n := len("2006-01-02T15:04:05.999999999Z")
	for ; frac%10 == 0; frac /= 10 {
		n--
	}
	return n
}

// rcvCut cuts a line to rcvMaxLine bytes (a rune cut in half is replaced when printed).
func rcvCut(s string) string {
	if len(s) > rcvMaxLine {
		return s[:rcvMaxLine]
	}
	return s
}

// ---- protobuf wire format, for the few messages Loki and OTLP need

var errRcvPB = errors.New("bad protobuf")

// rcvPB walks one protobuf message's fields, calling fn with each field's number and value: v for
// varint and fixed fields, b for length-delimited ones (strings, bytes, messages).
func rcvPB(b []byte, fn func(num int, v uint64, b []byte) error) error {
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			return errRcvPB
		}
		b = b[n:]
		var v uint64
		var d []byte
		switch tag & 7 {
		case 0:
			if v, n = binary.Uvarint(b); n <= 0 {
				return errRcvPB
			}
			b = b[n:]
		case 1:
			if len(b) < 8 {
				return errRcvPB
			}
			v, b = binary.LittleEndian.Uint64(b), b[8:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || l > uint64(len(b)-n) {
				return errRcvPB
			}
			d, b = b[n:n+int(l)], b[n+int(l):]
		case 5:
			if len(b) < 4 {
				return errRcvPB
			}
			v, b = uint64(binary.LittleEndian.Uint32(b)), b[4:]
		default:
			return errRcvPB
		}
		if err := fn(int(tag>>3), v, d); err != nil {
			return err
		}
	}
	return nil
}
