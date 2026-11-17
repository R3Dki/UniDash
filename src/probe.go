package unidash

// unidash probe: synthetic checks, for the probe module. It reads its checks from $SETTING_CHECKS (a JSON list, or
// one check per line as "name: target"), runs each on its own interval and prints one message per run of a check:
//
//	{"check": "site", "type": "http", "target": "https://example.com/health", "up": 1, "duration": 0.231,
//	 "dns": 0.012, "connect": 0.02, "tls": 0.045, "ttfb": 0.18, "status": 200, "days_left": 63.2,
//	 "down": 0, "checks": {"site": 1, "nas": 1}}
//
// up is 1 or 0, times are in seconds, error says why a run failed and note what it did instead (ping without ICMP).
// down is how many checks fail now and checks each one's latest up, so a rule can watch one check
// ("desk/probe checks.site") although each message is about one. Kinds: http, steps (several HTTP requests, values
// from one answer into the next as ${name}), tcp, ping, dns and cert. docs/checks.md describes them all.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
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
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	probeMaxChecks = 200
	probeMaxBody   = 1 << 20 // bytes of an answer read for its checks
)

var (
	checkNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`) // no dots: rules reach a check as checks.<name>
	varNameRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	stepVarRe   = regexp.MustCompile(`\$\{([A-Za-z0-9_.-]{1,64})\}`)

	probeRoots *x509.CertPool // certificate authorities trusted; nil means the system's (tests set their own)

	// outboundRestricted is set by the server (UNIDASH_OUTBOUND=restricted) for an organization's sources, unless a
	// server admin allowed internal addresses: they may not reach this machine, loopback or link-local addresses
	// (cloud metadata). docs/security.md
	outboundRestricted = os.Getenv("UNIDASH_OUTBOUND") == "restricted"
	metadataAddrs      = []netip.Addr{netip.MustParseAddr("fd00:ec2::254"), netip.MustParseAddr("100.100.100.200")} // AWS IPv6, Alibaba
	ownAddrs           = sync.OnceValue(func() (out []netip.Addr) {
		as, _ := net.InterfaceAddrs()
		for _, a := range as {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				out = append(out, p.Addr())
			}
		}
		return out
	})
)

// outboundCheck refuses, for a restricted source, an address it may not reach.
func outboundCheck(ip netip.Addr) error {
	ip = ip.Unmap()
	if outboundRestricted && (ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() ||
		slices.Contains(metadataAddrs, ip) || slices.Contains(ownAddrs(), ip)) {
		return fmt.Errorf("%s is internal to the server: an organization's sources may not reach it, unless a server admin allows internal addresses for the source", ip)
	}
	return nil
}

// outboundDialer checks each address it connects to after DNS, so a name (or a redirect) can't lead inside.
func outboundDialer() *net.Dialer {
	return &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		if !outboundRestricted {
			return nil
		}
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		return outboundCheck(ap.Addr())
	}}
}

// httpStep is one HTTP request with what its answer must be, shared by HTTP checks, their steps and load tests.
type httpStep struct {
	Name    string            `json:"name,omitempty"`
	Method  string            `json:"method,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
	Status  any               `json:"status,omitempty"`  // expected: 200, "200-299,301" or "2xx"; default 200-399
	Match   string            `json:"match,omitempty"`   // text the answer must contain
	Regex   string            `json:"regex,omitempty"`   // a regular expression it must match
	Extract map[string]string `json:"extract,omitempty"` // name → "json:data.token", "regex:id=(\d+)" or "header:Location"

	statuses [][2]int
	re       *regexp.Regexp
	extRe    map[string]*regexp.Regexp
}

func (s *httpStep) prepare() error {
	s.Method = strings.ToUpper(cmp.Or(s.Method, "GET"))
	if !strings.HasPrefix(s.URL, "http://") && !strings.HasPrefix(s.URL, "https://") {
		return fmt.Errorf("url must start with http:// or https://, not %q", clip(s.URL, 60))
	}
	s.statuses = [][2]int{{200, 399}}
	if s.Status != nil {
		var err error
		if s.statuses, err = parseStatuses(fmt.Sprint(s.Status)); err != nil {
			return err
		}
	}
	var err error
	if s.Regex != "" {
		if s.re, err = regexp.Compile(s.Regex); err != nil {
			return fmt.Errorf("regex: %v", err)
		}
	}
	if len(s.Extract) > 20 {
		return errors.New("extract takes up to 20 values")
	}
	s.extRe = map[string]*regexp.Regexp{}
	for name, spec := range s.Extract {
		kind, expr, _ := strings.Cut(spec, ":")
		switch {
		case !varNameRe.MatchString(name):
			return fmt.Errorf("extract: bad name %q: letters, digits, _, . and -", name)
		case expr == "" || kind != "json" && kind != "regex" && kind != "header":
			return fmt.Errorf("extract %s: write json:path, regex:expression or header:Name", name)
		case kind == "regex":
			if s.extRe[name], err = regexp.Compile(expr); err != nil {
				return fmt.Errorf("extract %s: %v", name, err)
			}
		}
	}
	return nil
}

// parseStatuses reads "200", "200-299,301" or "2xx".
func parseStatuses(text string) ([][2]int, error) {
	var out [][2]int
	for _, part := range strings.Split(text, ",") {
		part = strings.TrimSpace(part)
		lo, hi, ok := strings.Cut(part, "-")
		if c, found := strings.CutSuffix(part, "xx"); found && len(c) == 1 {
			lo, hi, ok = c+"00", c+"99", true
		}
		if !ok {
			hi = lo
		}
		a, err1 := strconv.Atoi(strings.TrimSpace(lo))
		b, err2 := strconv.Atoi(strings.TrimSpace(hi))
		if err1 != nil || err2 != nil || a < 100 || b > 999 || a > b {
			return nil, fmt.Errorf("status: write codes and ranges like 200, 200-299,301 or 2xx, not %q", text)
		}
		out = append(out, [2]int{a, b})
	}
	return out, nil
}

func (s *httpStep) statusOK(code int) bool {
	return slices.ContainsFunc(s.statuses, func(r [2]int) bool { return code >= r[0] && code <= r[1] })
}

func (s *httpStep) expected() string {
	var parts []string
	for _, r := range s.statuses {
		if r[0] == r[1] {
			parts = append(parts, strconv.Itoa(r[0]))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", r[0], r[1]))
		}
	}
	return strings.Join(parts, ",")
}

// hasChecks says whether the answer's body is looked at: for load tests, which count these as checks.
func (s *httpStep) hasChecks() bool { return s.Match != "" || s.re != nil || len(s.Extract) > 0 }

// expand puts values in for ${name}; unknown names stay as they are, so the mistake shows.
func expand(s string, vars map[string]string) string {
	if !strings.Contains(s, "${") {
		return s
	}
	return stepVarRe.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := vars[m[2:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

func (s *httpStep) request(ctx context.Context, vars map[string]string) (*http.Request, error) {
	var body io.Reader
	if s.Body != "" {
		body = strings.NewReader(expand(s.Body, vars))
	}
	req, err := http.NewRequestWithContext(ctx, s.Method, expand(s.URL, vars), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "UniDash/"+version)
	for k, v := range s.Headers {
		if strings.EqualFold(k, "Host") {
			req.Host = expand(v, vars)
		} else {
			req.Header.Set(k, expand(v, vars))
		}
	}
	return req, nil
}

// checkBody checks the answer against match (with values put in) and regex.
func (s *httpStep) checkBody(body []byte, vars map[string]string) error {
	if m := expand(s.Match, vars); m != "" && !bytes.Contains(body, []byte(m)) {
		return fmt.Errorf("the answer doesn't contain %q", clip(m, 80))
	}
	if s.re != nil && !s.re.Match(body) {
		return fmt.Errorf("the answer doesn't match %s", clip(s.Regex, 80))
	}
	return nil
}

var jsonPathFix = strings.NewReplacer("[", ".", "]", "")

// extract takes the values extract names out of an answer, into vars.
func (s *httpStep) extract(h http.Header, body []byte, vars map[string]string) error {
	var doc any
	parsed := false
	for _, name := range slices.Sorted(maps.Keys(s.Extract)) {
		kind, expr, _ := strings.Cut(s.Extract[name], ":")
		v, ok := "", false
		switch kind {
		case "header":
			v = h.Get(expr)
			ok = v != ""
		case "regex":
			if m := s.extRe[name].FindSubmatch(body); m != nil {
				v, ok = string(m[min(1, len(m)-1)]), true // the first group, else the whole match
			}
		case "json":
			if !parsed {
				dec := json.NewDecoder(bytes.NewReader(body))
				dec.UseNumber() // ids stay exact
				dec.Decode(&doc)
				parsed = true
			}
			var x any
			if x, ok = lookup(doc, strings.FieldsFunc(jsonPathFix.Replace(strings.TrimPrefix(expr, "$.")), func(r rune) bool { return r == '.' })); ok {
				switch t := x.(type) {
				case string:
					v = t
				case json.Number:
					v = t.String()
				default:
					b, _ := json.Marshal(t)
					v = string(b)
				}
			}
		}
		if !ok {
			return fmt.Errorf("extract %s: nothing found for %s", name, s.Extract[name])
		}
		vars[name] = v
	}
	return nil
}

// probeCheck is one check of the Checks setting.
type probeCheck struct {
	httpStep
	Type      string     `json:"type"`
	Every     float64    `json:"every,omitempty"`     // seconds between runs; default the module's, else 60
	Timeout   float64    `json:"timeout,omitempty"`   // seconds a run may take; default 10
	Redirects *int       `json:"redirects,omitempty"` // how many to follow; default 10, 0 = none
	Insecure  bool       `json:"insecure,omitempty"`  // don't verify certificates
	Steps     []httpStep `json:"steps,omitempty"`
	Host      string     `json:"host,omitempty"`    // tcp and cert: host:port; ping and dns: a name or address
	Port      int        `json:"port,omitempty"`    // ping: the TCP port tried when ICMP isn't allowed; default 80
	Send      string     `json:"send,omitempty"`    // tcp: sent once connected
	Expect    string     `json:"expect,omitempty"`  // tcp: text the answer must contain
	Count     int        `json:"count,omitempty"`   // ping: echoes; default 3
	Record    string     `json:"record,omitempty"`  // dns: A, AAAA, CNAME, MX, TXT, NS or SRV; default A
	Server    string     `json:"server,omitempty"`  // dns: the resolver, host[:port]; default the system's
	Answers   []string   `json:"answers,omitempty"` // dns: each must be among the answers
	Days      *float64   `json:"days,omitempty"`    // cert: fewer days left fails; default 7
}

func (c *probeCheck) target() string {
	switch c.Type {
	case "http":
		return c.URL
	case "steps":
		return c.Steps[0].URL
	case "dns":
		return c.Record + " " + c.Host
	}
	return c.Host
}

func (c *probeCheck) prepare(every float64) error {
	if !checkNameRe.MatchString(c.Name) {
		return fmt.Errorf("bad name %q: letters, digits, _ and -, up to 64", c.Name)
	}
	if c.Type == "" { // plain enough to tell
		c.Type = map[bool]string{true: "steps", false: "http"}[len(c.Steps) > 0]
	}
	c.Every = cmp.Or(c.Every, every, 60)
	c.Timeout = cmp.Or(c.Timeout, 10)
	if c.Every < 1 || c.Timeout <= 0 || c.Timeout > 120 {
		return errors.New("every is at least 1 second, and timeout up to 120")
	}
	hostPort := func(port string) error {
		if c.Host == "" {
			return errors.New("it needs a host")
		}
		if _, _, err := net.SplitHostPort(c.Host); err != nil {
			if port == "" {
				return fmt.Errorf("host must be host:port, not %q", c.Host)
			}
			c.Host = net.JoinHostPort(strings.Trim(c.Host, "[]"), port)
		}
		return nil
	}
	switch c.Type {
	case "http":
		return c.httpStep.prepare()
	case "steps":
		if len(c.Steps) == 0 || len(c.Steps) > 20 {
			return errors.New("steps takes 1 to 20 steps")
		}
		for i := range c.Steps {
			if err := c.Steps[i].prepare(); err != nil {
				return fmt.Errorf("step %d: %v", i+1, err)
			}
		}
	case "tcp":
		return hostPort("")
	case "cert":
		return hostPort("443")
	case "ping":
		c.Count, c.Port = cmp.Or(c.Count, 3), cmp.Or(c.Port, 80)
		if c.Host == "" || c.Count < 1 || c.Count > 20 || c.Port < 1 || c.Port > 65535 {
			return errors.New("it needs a host, count is 1 to 20 and port 1 to 65535")
		}
	case "dns":
		c.Record = strings.ToUpper(cmp.Or(c.Record, "A"))
		if c.Host == "" || !slices.Contains([]string{"A", "AAAA", "CNAME", "MX", "TXT", "NS", "SRV"}, c.Record) {
			return errors.New("it needs a host, and record is A, AAAA, CNAME, MX, TXT, NS or SRV")
		}
		if _, _, err := net.SplitHostPort(c.Server); c.Server != "" && err != nil {
			c.Server = net.JoinHostPort(strings.Trim(c.Server, "[]"), "53")
		}
	default:
		return fmt.Errorf("type must be http, steps, tcp, ping, dns or cert, not %q", c.Type)
	}
	return nil
}

// parseChecks reads the Checks setting: a JSON list, or one check per line as "name: target", like
// "site: https://example.com", "nas: tcp nas.lan:445", "gw: ping 192.168.1.1", "mail: dns example.com MX @1.1.1.1"
// or "shop: cert shop.example.com". every is the default seconds between runs.
func parseChecks(text string, every float64) ([]*probeCheck, error) {
	var checks []*probeCheck
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "[") {
		dec := json.NewDecoder(strings.NewReader(text))
		dec.DisallowUnknownFields() // a misspelt key would otherwise be dropped without a word
		if err := dec.Decode(&checks); err != nil {
			return nil, fmt.Errorf("the checks aren't a valid JSON list: %v", err)
		}
	} else {
		for n, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			name, rest, _ := strings.Cut(line, ":")
			f := strings.Fields(rest)
			if len(f) == 0 || !checkNameRe.MatchString(strings.TrimSpace(name)) {
				return nil, fmt.Errorf("line %d: write it as name: target, like site: https://example.com", n+1)
			}
			c := &probeCheck{Type: f[0]}
			c.Name = strings.TrimSpace(name)
			if strings.HasPrefix(f[0], "http://") || strings.HasPrefix(f[0], "https://") {
				c.Type, f = "http", append([]string{"http"}, f...)
			}
			if len(f) < 2 {
				return nil, fmt.Errorf("line %d: %s needs a target", n+1, f[0])
			}
			c.URL, c.Host = f[1], f[1]
			for _, a := range f[2:] {
				if s, ok := strings.CutPrefix(a, "@"); ok && c.Type == "dns" {
					c.Server = s
				} else if c.Type == "dns" && c.Record == "" {
					c.Record = a
				} else {
					return nil, fmt.Errorf("line %d: what's %q? Use the JSON list for more options", n+1, a)
				}
			}
			checks = append(checks, c)
		}
	}
	if len(checks) > probeMaxChecks {
		return nil, fmt.Errorf("more than %d checks", probeMaxChecks)
	}
	seen := map[string]bool{}
	for i, c := range checks {
		if c == nil {
			return nil, fmt.Errorf("check %d is empty", i+1)
		}
		if err := c.prepare(every); err != nil {
			return nil, fmt.Errorf("check %d (%s): %v", i+1, c.Name, err)
		}
		if seen[c.Name] {
			return nil, fmt.Errorf("two checks are called %s", c.Name)
		}
		seen[c.Name] = true
	}
	return checks, nil
}

// parseSecrets reads name=value lines, the values checks and scenarios use as ${name}.
func parseSecrets(text string) (map[string]string, error) {
	vars := map[string]string{}
	for n, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if k = strings.TrimSpace(k); !ok || !varNameRe.MatchString(k) {
			return nil, fmt.Errorf("secrets, line %d: write it as name=value", n+1)
		}
		vars[k] = strings.TrimSpace(v)
	}
	return vars, nil
}

// probeResult is one run of a check: the message printed.
type probeResult struct {
	Check    string          `json:"check"`
	Type     string          `json:"type"`
	Target   string          `json:"target,omitempty"`
	Up       int             `json:"up"`
	Duration float64         `json:"duration"`
	DNS      float64         `json:"dns,omitempty"`
	Connect  float64         `json:"connect,omitempty"`
	TLS      float64         `json:"tls,omitempty"`
	TTFB     float64         `json:"ttfb,omitempty"`
	Status   int             `json:"status,omitempty"`
	DaysLeft *float64        `json:"days_left,omitempty"`
	Loss     *float64        `json:"loss,omitempty"`
	Answers  []string        `json:"answers,omitempty"`
	Steps    []probeStepDone `json:"steps,omitempty"`
	Error    string          `json:"error,omitempty"`
	Note     string          `json:"note,omitempty"`
	Down     int             `json:"down"`
	Checks   map[string]int  `json:"checks"`
}

type probeStepDone struct {
	Name     string  `json:"name"`
	Status   int     `json:"status,omitempty"`
	Duration float64 `json:"duration"`
	Error    string  `json:"error,omitempty"`
}

func secs(d time.Duration) float64 { return math.Round(d.Seconds()*1e6) / 1e6 }

func fptr(f float64) *float64 { return &f }

// sayErr words an error for people: a timeout as one, without Go's "Get <url>:" in front.
func sayErr(err error, timeout float64) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Sprintf("timed out after %gs", timeout)
	}
	return err.Error()
}

type prober struct {
	out   io.Writer
	vars  map[string]string // the secrets
	mu    sync.Mutex
	state map[string]int    // each check's latest up
	hide  *strings.Replacer // the secrets' values, out of what it prints; made on the first report
}

// secretHider hides secrets' values in text the modules print: an error can quote what was sent, like a host name or
// an expected answer made with ${name}. Values under 4 characters stay, as hiding them would garble every message.
func secretHider(vars map[string]string) *strings.Replacer {
	var vals []string
	for _, v := range vars {
		if len(v) >= 4 {
			vals = append(vals, v)
			if e := url.QueryEscape(v); e != v {
				vals = append(vals, e) // as it is in a URL
			}
		}
	}
	slices.SortFunc(vals, func(a, b string) int { return len(b) - len(a) }) // the longest first: one inside another goes whole
	var pairs []string
	for _, v := range vals {
		pairs = append(pairs, v, "***")
	}
	return strings.NewReplacer(pairs...)
}

func probeCmd(args []string) {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	text := fs.String("checks", os.Getenv("SETTING_CHECKS"), "the checks: a JSON list, or one per line as name: target")
	once := fs.Bool("once", false, "run each check once, print the results and exit")
	fs.Parse(args)
	every, _ := strconv.ParseFloat(os.Getenv("SETTING_EVERY"), 64)
	checks, err := parseChecks(*text, every)
	if err != nil {
		log.Fatalf("probe: %v", err)
	}
	vars, err := parseSecrets(os.Getenv("SETTING_SECRETS"))
	if err != nil {
		log.Fatalf("probe: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p := &prober{out: os.Stdout, vars: vars, state: map[string]int{}}
	if len(checks) == 0 {
		fmt.Println(`{"down":0,"checks":{},"note":"No checks yet: add them in the probe module's Checks setting"}`)
		if !*once {
			<-ctx.Done()
		}
		return
	}
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Go(func() {
			if *once {
				p.report(p.run(ctx, c))
				return
			}
			p.loop(ctx, c, time.Duration(i)*200*time.Millisecond) // not all at once
		})
	}
	wg.Wait()
}

// loop runs a check every c.Every seconds, from its start to the next one's.
func (p *prober) loop(ctx context.Context, c *probeCheck, wait time.Duration) {
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		start := time.Now()
		r := p.run(ctx, c)
		if ctx.Err() != nil {
			return // stopped meanwhile: not a failure of the check
		}
		p.report(r)
		t.Reset(max(time.Duration(c.Every*float64(time.Second))-time.Since(start), 0))
	}
}

// report prints a run's result, with every check's latest up.
func (p *prober) report(r probeResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state[r.Check] = r.Up
	if p.hide == nil {
		p.hide = secretHider(p.vars)
	}
	r.Error, r.Note = p.hide.Replace(r.Error), p.hide.Replace(r.Note)
	for i := range r.Steps {
		r.Steps[i].Error = p.hide.Replace(r.Steps[i].Error)
	}
	r.Checks, r.Down = maps.Clone(p.state), 0
	for _, up := range p.state {
		r.Down += 1 - up
	}
	b, _ := json.Marshal(r)
	p.out.Write(append(b, '\n'))
}

// run runs a check once.
func (p *prober) run(ctx context.Context, c *probeCheck) probeResult {
	res := probeResult{Check: c.Name, Type: c.Type, Target: c.target()}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.Timeout*float64(time.Second)))
	defer cancel()
	start := time.Now()
	var err error
	switch c.Type {
	case "http":
		err = p.probeHTTP(ctx, c, []httpStep{c.httpStep}, &res)
	case "steps":
		err = p.probeHTTP(ctx, c, c.Steps, &res)
	case "tcp":
		err = probeTCP(ctx, c, &res)
	case "ping":
		err = probePing(ctx, c, &res)
	case "dns":
		err = probeDNS(ctx, c, &res)
	case "cert":
		err = probeCert(ctx, c, &res)
	}
	if res.Duration == 0 { // ping's is its average round trip
		res.Duration = secs(time.Since(start))
	}
	if err != nil {
		res.Error = clip(sayErr(err, c.Timeout), 500)
	} else {
		res.Up = 1
	}
	return res
}

// probeHTTP makes the requests of an HTTP check (one) or of a steps check (several, in order), timing their phases.
func (p *prober) probeHTTP(ctx context.Context, c *probeCheck, steps []httpStep, res *probeResult) error {
	var mu sync.Mutex // the trace's callbacks may come from the transport's goroutines
	var dnsAt, connAt, tlsAt time.Time
	t0 := time.Now()
	add := func(to *float64, since time.Time) {
		mu.Lock()
		*to += secs(time.Since(since))
		mu.Unlock()
	}
	at := func(t *time.Time) { mu.Lock(); *t = time.Now(); mu.Unlock() }
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { at(&dnsAt) },
		DNSDone:           func(httptrace.DNSDoneInfo) { add(&res.DNS, dnsAt) },
		ConnectStart:      func(_, _ string) { at(&connAt) },
		ConnectDone:       func(_, _ string, err error) { add(&res.Connect, connAt) },
		TLSHandshakeStart: func() { at(&tlsAt) },
		TLSHandshakeDone:  func(tls.ConnectionState, error) { add(&res.TLS, tlsAt) },
		GotFirstResponseByte: func() {
			mu.Lock()
			res.TTFB = secs(time.Since(t0)) // the last answer's, when redirects are followed
			mu.Unlock()
		},
	})
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: outboundDialer().DialContext, ForceAttemptHTTP2: true, DisableKeepAlives: len(steps) == 1,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: c.Insecure, RootCAs: probeRoots}} // a new connection each run: its phases are timed
	defer tr.CloseIdleConnections()
	jar, _ := cookiejar.New(nil)
	follow := 10
	if c.Redirects != nil {
		follow = *c.Redirects
	}
	client := &http.Client{Transport: tr, Jar: jar, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if follow == 0 {
			return http.ErrUseLastResponse // the redirect is the answer
		}
		if len(via) > follow {
			return fmt.Errorf("more than %d redirects", follow)
		}
		return nil
	}}
	vars := map[string]string{}
	maps.Copy(vars, p.vars)
	for i := range steps {
		s := &steps[i]
		t := time.Now()
		err := p.step(ctx, client, s, vars, res)
		if len(steps) > 1 {
			done := probeStepDone{Name: cmp.Or(s.Name, s.Method+" "+s.URL), Status: res.Status, Duration: secs(time.Since(t))}
			if err != nil {
				done.Error = sayErr(err, c.Timeout)
			}
			res.Steps = append(res.Steps, done)
			if err != nil {
				return fmt.Errorf("step %d (%s): %s", i+1, done.Name, done.Error)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *prober) step(ctx context.Context, client *http.Client, s *httpStep, vars map[string]string, res *probeResult) error {
	req, err := s.request(ctx, vars)
	if err != nil {
		return err
	}
	res.Status = 0
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, probeMaxBody))
	resp.Body.Close()
	res.Status = resp.StatusCode
	if resp.TLS != nil {
		res.DaysLeft = daysLeft(resp.TLS.PeerCertificates, res.DaysLeft)
	}
	if err != nil {
		return err
	}
	if !s.statusOK(resp.StatusCode) {
		return fmt.Errorf("status %d, expected %s", resp.StatusCode, s.expected())
	}
	if err := s.checkBody(body, vars); err != nil {
		return err
	}
	return s.extract(resp.Header, body, vars)
}

// daysLeft is the days until the first of these certificates expires, or until was, if sooner.
func daysLeft(certs []*x509.Certificate, was *float64) *float64 {
	for _, c := range certs {
		d := math.Round(time.Until(c.NotAfter).Hours()/24*100) / 100
		if was == nil || d < *was {
			was = &d
		}
	}
	return was
}

func probeTCP(ctx context.Context, c *probeCheck, res *probeResult) error {
	t := time.Now()
	conn, err := outboundDialer().DialContext(ctx, "tcp", c.Host)
	if err != nil {
		return err
	}
	defer conn.Close()
	res.Connect = secs(time.Since(t))
	if d, ok := ctx.Deadline(); ok {
		conn.SetDeadline(d)
	}
	if c.Send != "" {
		if _, err := io.WriteString(conn, c.Send); err != nil {
			return err
		}
	}
	if c.Expect == "" {
		return nil
	}
	var got []byte
	buf := make([]byte, 4096)
	for len(got) < 64<<10 {
		n, err := conn.Read(buf)
		got = append(got, buf[:n]...)
		if bytes.Contains(got, []byte(c.Expect)) {
			return nil
		}
		if err != nil {
			if err == io.EOF || errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
			return err
		}
	}
	return fmt.Errorf("the answer doesn't contain %q (got %q)", clip(c.Expect, 80), clip(string(got), 80))
}

func probeDNS(ctx context.Context, c *probeCheck, res *probeResult) error {
	r := net.DefaultResolver
	if c.Server != "" {
		r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return outboundDialer().DialContext(ctx, network, c.Server)
		}}
	}
	var got []string
	var err error
	switch c.Record {
	case "A", "AAAA":
		var ips []net.IP
		if ips, err = r.LookupIP(ctx, map[string]string{"A": "ip4", "AAAA": "ip6"}[c.Record], c.Host); err == nil {
			for _, ip := range ips {
				got = append(got, ip.String())
			}
		}
	case "CNAME":
		var name string
		if name, err = r.LookupCNAME(ctx, c.Host); err == nil {
			got = []string{name}
		}
	case "MX":
		var mx []*net.MX
		if mx, err = r.LookupMX(ctx, c.Host); err == nil {
			for _, m := range mx {
				got = append(got, m.Host)
			}
		}
	case "TXT":
		got, err = r.LookupTXT(ctx, c.Host)
	case "NS":
		var ns []*net.NS
		if ns, err = r.LookupNS(ctx, c.Host); err == nil {
			for _, n := range ns {
				got = append(got, n.Host)
			}
		}
	case "SRV":
		var srv []*net.SRV
		if _, srv, err = r.LookupSRV(ctx, "", "", c.Host); err == nil {
			for _, s := range srv {
				got = append(got, net.JoinHostPort(s.Target, strconv.Itoa(int(s.Port))))
			}
		}
	}
	if err != nil {
		return err
	}
	norm := func(s string) string { return strings.ToLower(s) }
	have := map[string]bool{}
	for i, g := range got {
		got[i] = strings.TrimSuffix(strings.Replace(g, ".:", ":", 1), ".") // names without the root's dot
		have[norm(got[i])] = true
	}
	res.Answers = got
	if len(got) == 0 {
		return fmt.Errorf("no %s records", c.Record)
	}
	for _, want := range c.Answers {
		if !have[norm(strings.TrimSuffix(want, "."))] {
			return fmt.Errorf("%s isn't among the answers (%s)", want, clip(strings.Join(got, ", "), 200))
		}
	}
	return nil
}

func probeCert(ctx context.Context, c *probeCheck, res *probeResult) error {
	host, _, _ := net.SplitHostPort(c.Host)
	t := time.Now()
	d := tls.Dialer{NetDialer: outboundDialer(), Config: &tls.Config{InsecureSkipVerify: true, ServerName: host}} // verified below, to report the days left either way
	conn, err := d.DialContext(ctx, "tcp", c.Host)
	if err != nil {
		return err
	}
	defer conn.Close()
	res.TLS = secs(time.Since(t))
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return errors.New("the server sent no certificate")
	}
	res.DaysLeft = daysLeft(certs, nil)
	if !c.Insecure {
		opts := x509.VerifyOptions{DNSName: host, Roots: probeRoots, Intermediates: x509.NewCertPool()}
		for _, ic := range certs[1:] {
			opts.Intermediates.AddCert(ic)
		}
		if _, err := certs[0].Verify(opts); err != nil {
			return err
		}
	}
	least := 7.0
	if c.Days != nil {
		least = *c.Days
	}
	if *res.DaysLeft < least {
		return fmt.Errorf("a certificate expires in %.1f days, fewer than %g", *res.DaysLeft, least)
	}
	return nil
}

// pingSocket opens an ICMP socket: an unprivileged ping socket where the kernel lets this user have one (its group
// is in net.ipv4.ping_group_range), else a raw one (root or CAP_NET_RAW). raw says which: the two take different
// addresses. Tests replace it.
var pingSocket = func(v6 bool) (conn net.PacketConn, raw bool, err error) {
	family, proto, network, local := syscall.AF_INET, syscall.IPPROTO_ICMP, "ip4:icmp", syscall.Sockaddr(&syscall.SockaddrInet4{})
	if v6 {
		family, proto, network, local = syscall.AF_INET6, syscall.IPPROTO_ICMPV6, "ip6:ipv6-icmp", &syscall.SockaddrInet6{}
	}
	fd, err := syscall.Socket(family, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, proto)
	if err == nil {
		if err = syscall.Bind(fd, local); err == nil {
			f := os.NewFile(uintptr(fd), "ping")
			conn, err = net.FilePacketConn(f)
			f.Close()
			if err == nil {
				return conn, false, nil
			}
		} else {
			syscall.Close(fd)
		}
	}
	if c, rawErr := net.ListenPacket(network, ""); rawErr == nil {
		return c, true, nil
	}
	return nil, false, err
}

// probePing sends ICMP echoes; when this machine allows no ICMP socket, it connects to a TCP port instead, which
// shows the host is there too (a refused connection is an answer), and says so in the note.
func probePing(ctx context.Context, c *probeCheck, res *probeResult) error {
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", c.Host)
	if err != nil {
		return err
	}
	ip := ips[0].Unmap()
	if err := outboundCheck(ip); err != nil {
		return err
	}
	conn, raw, err := pingSocket(ip.Is6())
	if err != nil {
		res.Note = fmt.Sprintf("ICMP isn't allowed for this user (%v), so this is a TCP connection to port %d; allow ping with sysctl net.ipv4.ping_group_range", err, c.Port)
		t := time.Now()
		tc, err := outboundDialer().DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), strconv.Itoa(c.Port)))
		if err == nil {
			tc.Close()
		} else if !errors.Is(err, syscall.ECONNREFUSED) {
			return err
		}
		res.Connect = secs(time.Since(t))
		return nil
	}
	defer conn.Close()
	var to net.Addr = &net.UDPAddr{IP: ip.AsSlice(), Zone: ip.Zone()}
	if raw {
		to = &net.IPAddr{IP: ip.AsSlice(), Zone: ip.Zone()}
	}
	echo, reply := byte(8), byte(0)
	if ip.Is6() {
		echo, reply = 128, 129
	}
	token := make([]byte, 8)
	rand.Read(token)
	deadline, _ := ctx.Deadline()
	each := time.Until(deadline) / time.Duration(c.Count)
	var rtts []time.Duration
	buf := make([]byte, 1500)
	for seq := 1; seq <= c.Count; seq++ {
		pkt := append([]byte{echo, 0, 0, 0, token[0], token[1], byte(seq >> 8), byte(seq)}, token...)
		if !ip.Is6() { // the kernel fills in ICMPv6's checksum
			binary.BigEndian.PutUint16(pkt[2:], icmpChecksum(pkt))
		}
		t := time.Now()
		if _, err := conn.WriteTo(pkt, to); err != nil {
			return err
		}
		conn.SetReadDeadline(t.Add(each))
		for {
			n, _, err := conn.ReadFrom(buf)
			if err != nil {
				break // lost; the next one
			}
			b := buf[:n]
			if n >= 16 && b[0] == reply && int(b[6])<<8|int(b[7]) == seq && bytes.Equal(b[8:16], token) {
				rtts = append(rtts, time.Since(t))
				break
			}
		}
	}
	res.Loss = fptr(math.Round(float64(c.Count-len(rtts))/float64(c.Count)*1000) / 1000)
	if len(rtts) == 0 {
		return fmt.Errorf("no answer to %d pings", c.Count)
	}
	var sum time.Duration
	for _, d := range rtts {
		sum += d
	}
	res.Duration = secs(sum / time.Duration(len(rtts)))
	return nil
}

func icmpChecksum(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	for s > 0xffff {
		s = s>>16 + s&0xffff
	}
	return ^uint16(s)
}
