package main

// unidash receive: log receivers (syslog, the Loki push API, OTLP logs) that run as server
// sources, each on its own port, and print what they get as log module entries on stdout.

import (
	"bufio"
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
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	rcvMaxBody  = 10 << 20  // bytes of a request body, after decompression
	rcvMaxLine  = 1 << 20   // bytes of one line
	rcvBatch    = 512 << 10 // bytes of one printed {"lines":[...]}, well under UniDash's message limit
	rcvMaxConns = 256       // syslog TCP senders at once
	rcvDecoding = 4         // HTTP bodies decoded at once; more wait, so memory stays bounded
)

// rcvEntry is one log line as log modules print it.
type rcvEntry struct {
	TS     string            `json:"ts,omitempty"`
	Line   string            `json:"line"`
	Level  string            `json:"level,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	Fields map[string]any    `json:"fields,omitempty"`
}

type rcvConfig struct {
	kind   string          // syslog, loki or otlp
	key    string          // what HTTP clients must send as a bearer token or basic auth password
	labels map[string]bool // labels kept as labels; the others become fields
}

var rcvDefaults = map[string][2]string{ // listen address and labels
	"syslog": {":5514", "host,app,facility"},
	"loki":   {":3100", "service_name,job,host,container,app,namespace,level"},
	"otlp":   {":4318", "service_name,job,host,container,app,namespace,level"},
}

func receiveCmd(args []string) {
	if len(args) == 0 || rcvDefaults[args[0]][0] == "" {
		fmt.Fprintln(os.Stderr, "usage: unidash receive syslog|loki|otlp [-listen ADDR] [-key SECRET] [-tls-cert FILE -tls-key FILE] [-labels a,b,c]")
		os.Exit(2)
	}
	kind, def := args[0], rcvDefaults[args[0]]
	fs := flag.NewFlagSet("receive "+kind, flag.ExitOnError)
	listen := fs.String("listen", def[0], "address to listen on (syslog: UDP and TCP)")
	key := fs.String("key", "", "key HTTP clients must send, as a bearer token or basic auth password (default $SETTING_KEY)")
	cert := fs.String("tls-cert", "", "TLS certificate file (HTTP, and syslog over TCP)")
	certKey := fs.String("tls-key", "", "TLS key file")
	labels := fs.String("labels", def[1], "labels kept as labels; the others become fields")
	fs.Parse(args[1:])
	if *key == "" {
		*key = os.Getenv("SETTING_KEY") // so the key doesn't show in ps
	}
	c := rcvConfig{kind: kind, key: *key, labels: map[string]bool{}}
	for _, l := range strings.Split(*labels, ",") {
		if l = strings.TrimSpace(l); l != "" {
			c.labels[l] = true
		}
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("receive %s: %v", kind, err)
	}
	if *cert != "" || *certKey != "" {
		pair, err := tls.LoadX509KeyPair(*cert, *certKey)
		if err != nil {
			log.Fatalf("receive %s: %v", kind, err)
		}
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12})
	}
	var pc net.PacketConn
	if kind == "syslog" {
		if pc, err = net.ListenPacket("udp", *listen); err != nil {
			log.Fatalf("receive %s: %v", kind, err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := receiveServe(ctx, c, ln, pc, os.Stdout); err != nil {
		log.Fatalf("receive %s: %v", kind, err)
	}
}

// receiveServe runs a receiver on ln (TCP or HTTP) and pc (syslog over UDP; may be nil) until ctx
// ends, printing entries to w. It closes both.
func receiveServe(ctx context.Context, c rcvConfig, ln net.Listener, pc net.PacketConn, w io.Writer) error {
	outer := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &rcvOut{w: bufio.NewWriterSize(w, 64<<10)}
	errc := make(chan error, 2)
	var wg sync.WaitGroup
	if c.kind == "syslog" {
		if pc != nil {
			wg.Go(func() { errc <- rcvUDP(ctx, pc, c, out) })
		}
		wg.Go(func() { errc <- rcvTCP(ctx, ln, c, out) })
	} else {
		srv := &http.Server{Handler: rcvHandler(c, out), ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
		context.AfterFunc(ctx, func() {
			sctx, done := context.WithTimeout(context.Background(), 5*time.Second)
			defer done()
			srv.Shutdown(sctx)
		})
		wg.Go(func() { errc <- srv.Serve(ln) })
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
	mu sync.Mutex
	w  *bufio.Writer
}

// emit prints one entry as one line, or several as {"lines":[...]} messages, and flushes.
func (o *rcvOut) emit(es []rcvEntry) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0 // bytes in the open {"lines":[...]}
	for _, e := range es {
		b, err := json.Marshal(e)
		if err != nil {
			continue
		}
		if len(es) == 1 {
			o.w.Write(b)
			o.w.WriteByte('\n')
			break
		}
		if n > 0 && n+len(b) > rcvBatch {
			o.w.WriteString("]}\n")
			n = 0
		}
		if n == 0 {
			o.w.WriteString(`{"lines":[`)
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

// ---- HTTP receivers (loki, otlp)

func rcvHandler(c rcvConfig, out *rcvOut) http.Handler {
	mux := http.NewServeMux()
	sem := make(chan struct{}, rcvDecoding)
	push := func(decode func(body []byte, proto bool) ([]rcvEntry, error), reply func(w http.ResponseWriter, proto bool)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !c.authorized(r) {
				w.Header().Set("WWW-Authenticate", `Basic realm="unidash"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			sem <- struct{}{}
			defer func() { <-sem }()
			body, status, err := rcvBody(w, r)
			proto := strings.Contains(r.Header.Get("Content-Type"), "protobuf")
			var es []rcvEntry
			if err == nil {
				if es, err = decode(body, proto); err != nil {
					status = http.StatusBadRequest
				}
			}
			if err != nil {
				http.Error(w, err.Error(), status)
				return
			}
			out.emit(es)
			reply(w, proto)
		}
	}
	switch c.kind {
	case "loki":
		mux.HandleFunc("POST /loki/api/v1/push", push(c.loki, func(w http.ResponseWriter, _ bool) { w.WriteHeader(http.StatusNoContent) }))
		mux.HandleFunc("GET /ready", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ready\n") })
	case "otlp":
		mux.HandleFunc("POST /v1/logs", push(c.otlp, func(w http.ResponseWriter, proto bool) {
			if proto { // an empty ExportLogsServiceResponse
				w.Header().Set("Content-Type", "application/x-protobuf")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, "{}")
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
	b, err := io.ReadAll(io.LimitReader(rd, rcvMaxBody+1))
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

func rcvNanos(ns int64) string {
	if ns <= 0 {
		return ""
	}
	return time.Unix(0, ns).UTC().Format(time.RFC3339Nano)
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
