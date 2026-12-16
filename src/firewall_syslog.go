package unidash

// The firewall module's syslog backend: it listens for any firewall's syslog (UDP and TCP) and reads its log lines
// with the parsers here: the kernel's netfilter lines (iptables and nftables LOG, ufw, OpenWrt, Ubiquiti
// EdgeRouter/USG/UniFi), pfSense's and OPNsense's filterlog, FortiGate's key=value traffic logs, Cisco ASA's deny,
// access-list and connection messages and MikroTik's firewall log; and before them the patterns users add to its
// records (a regular expression with named groups). It can't see or change rules: it's read-only.

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- parsers

var (
	nfVerdictRe = regexp.MustCompile(`(?i)\b(block|drop|deny|denied|reject|refuse)|-(?:D|R)\]`)
	nfPassRe    = regexp.MustCompile(`(?i)\b(allow|accept|pass|permit)|-A\]`)
	nfStampRe   = regexp.MustCompile(`^\[\s*\d+\.\d+\]\s*`)
)

// parseNetfilterLine reads a kernel log line of the LOG target or an nftables log rule: "[UFW BLOCK] IN=eth0 OUT=
// SRC=1.2.3.4 DST=10.0.0.2 … PROTO=TCP SPT=5555 DPT=22". Its prefix says whether it passed or was blocked; without a
// word for it, logged says ("passed", else blocked: log rules usually log what they drop).
func parseNetfilterLine(line, logged string) (fwEvent, bool) {
	i := strings.Index(line, "IN=")
	if i < 0 || !strings.Contains(line, " SRC=") {
		return fwEvent{}, false
	}
	prefix := line[:i]
	if j := strings.LastIndex(prefix, "kernel:"); j >= 0 {
		prefix = prefix[j+7:]
	}
	prefix = strings.TrimSpace(nfStampRe.ReplaceAllString(strings.TrimSpace(prefix), ""))
	kv := map[string]string{}
	for _, f := range strings.Fields(line[i:]) {
		if k, v, ok := strings.Cut(f, "="); ok {
			if _, dup := kv[k]; !dup {
				kv[k] = v
			}
		}
	}
	e := fwEvent{Src: kv["SRC"], Dst: kv["DST"], Proto: strings.ToLower(kv["PROTO"]), Rule: strings.Trim(prefix, "[]: ")}
	e.SPort, _ = strconv.Atoi(kv["SPT"])
	e.DPort, _ = strconv.Atoi(kv["DPT"])
	switch {
	case kv["IN"] != "" && kv["OUT"] != "":
		e.Dir, e.Iface = "fwd", kv["IN"]
	case kv["IN"] != "":
		e.Dir, e.Iface = "in", kv["IN"]
	case kv["OUT"] != "":
		e.Dir, e.Iface = "out", kv["OUT"]
	}
	if e.Proto == "icmpv6" || e.Proto == "58" {
		e.Proto = "icmpv6"
	}
	switch {
	case nfVerdictRe.MatchString(prefix):
		e.Block = true
	case nfPassRe.MatchString(prefix):
	default:
		e.Block = logged != "passed"
	}
	return e, e.Src != ""
}

var filterlogRe = regexp.MustCompile(`filterlog(?:\[\d+\])?:\s*(.+)$`)

// parseFilterlog reads pfSense's and OPNsense's filterlog CSV: rule, sub-rule, anchor, tracker, interface, reason,
// action, direction, IP version, then IPv4's or IPv6's fields, and for TCP and UDP the ports.
func parseFilterlog(line string) (fwEvent, bool) {
	m := filterlogRe.FindStringSubmatch(line)
	if m == nil {
		return fwEvent{}, false
	}
	f := strings.Split(m[1], ",")
	if len(f) < 9 {
		return fwEvent{}, false
	}
	e := fwEvent{Iface: f[4], Block: f[6] == "block" || f[6] == "reject", Dir: f[7], Rule: cmp.Or(f[3], f[0])}
	var at, src int // where the protocol's name and the source address are
	switch f[8] {
	case "4":
		at, src = 16, 18
	case "6":
		at, src = 12, 15
	default:
		return fwEvent{}, false
	}
	if len(f) < src+2 {
		return fwEvent{}, false
	}
	e.Proto = strings.ToLower(f[at])
	e.Src, e.Dst = f[src], f[src+1]
	if (e.Proto == "tcp" || e.Proto == "udp") && len(f) > src+3 {
		e.SPort, _ = strconv.Atoi(f[src+2])
		e.DPort, _ = strconv.Atoi(f[src+3])
	}
	return e, e.Src != ""
}

var fortiKVRe = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|\S+)`)

// parseFortinet reads a FortiGate traffic log line: srcip=… dstip=… srcport=… dstport=… proto=6 action="deny"…
func parseFortinet(line string) (fwEvent, bool) {
	if !strings.Contains(line, "srcip=") || !strings.Contains(line, "dstip=") || !strings.Contains(line, "action=") {
		return fwEvent{}, false
	}
	kv := map[string]string{}
	for _, m := range fortiKVRe.FindAllStringSubmatch(line, -1) {
		kv[m[1]] = strings.Trim(m[2], `"`)
	}
	if t := kv["type"]; t != "" && t != "traffic" {
		return fwEvent{}, false
	}
	e := fwEvent{Src: kv["srcip"], Dst: kv["dstip"], Proto: ipProtoName(kv["proto"]), Iface: kv["srcintf"], Rule: kv["policyid"]}
	e.SPort, _ = strconv.Atoi(kv["srcport"])
	e.DPort, _ = strconv.Atoi(kv["dstport"])
	switch kv["action"] {
	case "deny", "block", "blocked", "drop", "dropped", "reject", "ip-conn":
		e.Block = true
	}
	return e, e.Src != ""
}

func ipProtoName(p string) string {
	if n := map[string]string{"1": "icmp", "6": "tcp", "17": "udp", "58": "icmpv6", "132": "sctp"}[p]; n != "" {
		return n
	}
	return strings.ToLower(p)
}

var (
	asaAddr = `([0-9a-fA-F.:]+)`
	asaREs  = []struct {
		re    *regexp.Regexp
		block bool
		f     func(m []string) fwEvent
	}{
		{regexp.MustCompile(`%ASA-\d-106023: Deny (\w+) src ([^:\s]+):` + asaAddr + `(?:/(\d+))? dst ([^:\s]+):` + asaAddr + `(?:/(\d+))?(?:\s+by access-group "([^"]*)")?`), true,
			func(m []string) fwEvent { return asaEvent(m[1], m[3], m[4], m[6], m[7], m[2], m[8]) }},
		{regexp.MustCompile(`%ASA-\d-106001: Inbound (\w+) connection denied from ` + asaAddr + `/(\d+) to ` + asaAddr + `/(\d+) .*on interface (\S+)`), true,
			func(m []string) fwEvent { return asaEvent(m[1], m[2], m[3], m[4], m[5], m[6], "") }},
		{regexp.MustCompile(`%ASA-\d-10600[67]: Deny inbound (\w+) from ` + asaAddr + `/(\d+) to ` + asaAddr + `/(\d+) .*on interface (\S+)`), true,
			func(m []string) fwEvent { return asaEvent(m[1], m[2], m[3], m[4], m[5], m[6], "") }},
		{regexp.MustCompile(`%ASA-\d-106100: access-list (\S+) (permitted|denied|est-allowed) (\w+) ([^/\s]+)/` + asaAddr + `\((\d+)\) -> ([^/\s]+)/` + asaAddr + `\((\d+)\)`), false,
			func(m []string) fwEvent {
				e := asaEvent(m[3], m[5], m[6], m[8], m[9], m[4], m[1])
				e.Block = m[2] == "denied"
				return e
			}},
		{regexp.MustCompile(`%ASA-\d-30201[35]: Built (inbound|outbound) (\w+) connection \d+ for ([^:\s]+):` + asaAddr + `/(\d+) \([^)]*\) to ([^:\s]+):` + asaAddr + `/(\d+)`), false,
			func(m []string) fwEvent {
				if m[1] == "outbound" { // the first end is the outside one: where it goes
					e := asaEvent(m[2], m[7], m[8], m[4], m[5], m[6], "")
					e.Dir = "out"
					return e
				}
				e := asaEvent(m[2], m[4], m[5], m[7], m[8], m[3], "")
				e.Dir = "in"
				return e
			}},
		{regexp.MustCompile(`%ASA-\d-710003: (\w+) access denied by ACL from ` + asaAddr + `/(\d+) to ([^:\s]+):` + asaAddr + `/(\d+)`), true,
			func(m []string) fwEvent { return asaEvent(m[1], m[2], m[3], m[5], m[6], m[4], "") }},
	}
)

func asaEvent(proto, src, sport, dst, dport, iface, rule string) fwEvent {
	e := fwEvent{Proto: strings.ToLower(proto), Src: src, Dst: dst, Iface: iface, Rule: rule}
	e.SPort, _ = strconv.Atoi(sport)
	e.DPort, _ = strconv.Atoi(dport)
	return e
}

// parseASA reads Cisco ASA's (and FTD's) deny, access-list and built-connection messages.
func parseASA(line string) (fwEvent, bool) {
	if !strings.Contains(line, "%ASA-") && !strings.Contains(line, "%FTD-") {
		return fwEvent{}, false
	}
	line = strings.Replace(line, "%FTD-", "%ASA-", 1)
	for _, x := range asaREs {
		if m := x.re.FindStringSubmatch(line); m != nil {
			e := x.f(m)
			if x.block {
				e.Block = true
			}
			return e, e.Src != ""
		}
	}
	return fwEvent{}, false
}

var mikrotikRe = regexp.MustCompile(`(?:^|\s)([\w-]+): in:(\S+?),? out:(\S+?),?\s.*?proto (\w+)(?: \([^)]*\))?, \[?([0-9a-fA-F.:]+?)\]?(?::(\d+))?->\[?([0-9a-fA-F.:]+?)\]?(?::(\d+))?,`)

// parseMikroTik reads RouterOS's firewall log: "DROP input: in:ether1 out:(unknown 0), … proto TCP (SYN),
// 1.2.3.4:5555->10.0.0.1:22, len 60". Its log prefix says whether it passed or was blocked, else logged does.
func parseMikroTik(line, logged string) (fwEvent, bool) {
	m := mikrotikRe.FindStringSubmatchIndex(line)
	if m == nil {
		return fwEvent{}, false
	}
	g := func(i int) string {
		if m[2*i] < 0 {
			return ""
		}
		return line[m[2*i]:m[2*i+1]]
	}
	e := fwEvent{Rule: g(1), Iface: g(2), Proto: strings.ToLower(g(4)), Src: g(5), Dst: g(7)}
	if strings.HasPrefix(e.Iface, "(unknown") {
		e.Iface = g(3)
	}
	e.SPort, _ = strconv.Atoi(g(6))
	e.DPort, _ = strconv.Atoi(g(8))
	switch e.Rule {
	case "input":
		e.Dir = "in"
	case "output":
		e.Dir = "out"
	case "forward":
		e.Dir = "fwd"
	}
	prefix := line[:m[2]]
	switch {
	case nfVerdictRe.MatchString(prefix):
		e.Block = true
	case nfPassRe.MatchString(prefix):
	default:
		e.Block = logged != "passed"
	}
	return e, true
}

// fwPattern is one of the user's patterns: a regular expression with named groups src, dst, sport, dport, proto,
// iface, dir, rule and action; action's value is blocked when block (a regular expression) matches it.
type fwPattern struct {
	name  string
	re    *regexp.Regexp
	block *regexp.Regexp
	pass  bool // no action group: every line it matches passed (else blocked)
}

var fwBlockWords = regexp.MustCompile(`(?i)deny|denied|drop|block|reject|refuse`)

func newFwPattern(row map[string]any) (fwPattern, error) {
	s := func(k string) string { v, _ := row[k].(string); return v }
	p := fwPattern{name: cmp.Or(s("name"), s("id")), block: fwBlockWords, pass: s("verdict") == "passed"}
	if on, ok := row["enabled"].(bool); ok && !on {
		return p, errors.New("off")
	}
	re, err := regexp.Compile(s("regex"))
	if err != nil {
		return p, fmt.Errorf("pattern %s: %v", p.name, err)
	}
	if !slices.Contains(re.SubexpNames(), "src") {
		return p, fmt.Errorf("pattern %s: it needs a named group src, like (?P<src>[0-9.]+)", p.name)
	}
	p.re = re
	if b := s("block"); b != "" {
		if p.block, err = regexp.Compile(b); err != nil {
			return p, fmt.Errorf("pattern %s's block words: %v", p.name, err)
		}
	}
	return p, nil
}

func (p fwPattern) parse(line string) (fwEvent, bool) {
	m := p.re.FindStringSubmatch(line)
	if m == nil {
		return fwEvent{}, false
	}
	g := map[string]string{}
	for i, n := range p.re.SubexpNames() {
		if n != "" && m[i] != "" {
			g[n] = m[i]
		}
	}
	e := fwEvent{Src: g["src"], Dst: g["dst"], Proto: ipProtoName(g["proto"]), Iface: g["iface"], Dir: strings.ToLower(g["dir"]), Rule: cmp.Or(g["rule"], p.name)}
	e.SPort, _ = strconv.Atoi(g["sport"])
	e.DPort, _ = strconv.Atoi(g["dport"])
	if a, ok := g["action"]; ok {
		e.Block = p.block.MatchString(a)
	} else {
		e.Block = !p.pass
	}
	return e, e.Src != ""
}

// parseFwLine tries the user's patterns, then the parsers it ships.
func parseFwLine(line string, patterns []fwPattern, logged string) (fwEvent, bool) {
	for _, p := range patterns {
		if e, ok := p.parse(line); ok {
			return e, true
		}
	}
	if e, ok := parseFilterlog(line); ok {
		return e, true
	}
	if e, ok := parseASA(line); ok {
		return e, true
	}
	if e, ok := parseFortinet(line); ok {
		return e, true
	}
	if e, ok := parseNetfilterLine(line, logged); ok {
		return e, true
	}
	return parseMikroTik(line, logged)
}

// ---- the backend

type fwSyslog struct {
	readOnly
	env      fwEnv
	listen   string
	mu       sync.Mutex
	patterns []fwPattern
	bad      []string // what's wrong with the user's patterns
	unparsed int64
	samples  []string // lines no parser read lately, to write a pattern from
}

func newFwSyslog(env fwEnv) (*fwSyslog, error) {
	return &fwSyslog{readOnly: "a firewall's syslog says what it passed and blocked, not its rules: choose its API's backend to see and change them",
		env: env, listen: cmp.Or(env("SETTING_LISTEN"), ":5514")}, nil
}

func (s *fwSyslog) name() string                            { return "syslog" }
func (s *fwSyslog) lifeline() []fwLife                      { return nil }
func (s *fwSyslog) rules(context.Context) ([]fwRule, error) { return nil, nil }
func (s *fwSyslog) poll(ctx context.Context) (fwPoll, error) {
	s.loadPatterns(ctx)
	return fwPoll{}, s.problem()
}
func (s *fwSyslog) setPatterns(rows []map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.patterns, s.bad = compilePatterns(rows)
}
func (s *fwSyslog) take(line string, emit func(fwEvent)) {
	s.mu.Lock()
	pats := s.patterns
	s.mu.Unlock()
	if e, ok := parseFwLine(line, pats, s.env("SETTING_LOGGED")); ok {
		emit(e)
		return
	}
	s.mu.Lock()
	s.unparsed++
	if len(s.samples) < 5 {
		s.samples = append(s.samples, clip(line, 300))
	}
	s.mu.Unlock()
}

// problem is what to show on its widget: patterns that don't compile, and lines nothing read.
func (s *fwSyslog) problem() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var parts []string
	if len(s.bad) > 0 {
		parts = append(parts, strings.Join(s.bad, "; "))
	}
	if s.unparsed > 0 {
		parts = append(parts, fmt.Sprintf("%d lines matched no parser or pattern, like: %s", s.unparsed, strings.Join(s.samples, " | ")))
		s.unparsed, s.samples = 0, nil
	}
	if len(parts) == 0 {
		return nil
	}
	return errors.New(strings.Join(parts, ". "))
}

func compilePatterns(rows []map[string]any) ([]fwPattern, []string) {
	var out []fwPattern
	var bad []string
	for _, r := range rows {
		p, err := newFwPattern(r)
		switch {
		case err == nil:
			out = append(out, p)
		case err.Error() != "off":
			bad = append(bad, err.Error())
		}
	}
	return out, bad
}

// loadPatterns reads the user's patterns from the module's records, each round.
func (s *fwSyslog) loadPatterns(ctx context.Context) {
	own := fwOwnAPI(s.env)
	if own == nil {
		return
	}
	rows, ok, err := own.records(ctx, "patterns")
	if err == nil && ok {
		s.setPatterns(rows)
	}
}

// follow listens on UDP and TCP and reads each message.
func (s *fwSyslog) follow(ctx context.Context, emit func(fwEvent)) error {
	pc, err := net.ListenPacket("udp", s.listen)
	if err != nil {
		return fmt.Errorf("listening on %s: %v", s.listen, err)
	}
	ln, err := net.Listen("tcp", s.listen)
	if err != nil {
		pc.Close()
		return fmt.Errorf("listening on %s: %v", s.listen, err)
	}
	go rcvUDP(ctx, pc, func(pkt []byte, _ net.Addr) { s.take(strings.TrimRight(string(pkt), "\r\n\x00"), emit) })
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	sem := make(chan struct{}, 256)
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case sem <- struct{}{}:
		default:
			c.Close() // too many senders at once
			continue
		}
		go func() {
			defer func() { c.Close(); <-sem }()
			br := bufio.NewReaderSize(c, 64<<10)
			for {
				c.SetReadDeadline(time.Now().Add(5 * time.Minute))
				msg, err := rcvFrame(br)
				if len(msg) > 0 {
					s.take(string(msg), emit)
				}
				if err != nil {
					return
				}
			}
		}()
	}
}
