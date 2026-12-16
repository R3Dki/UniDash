package unidash

// The firewall module's engine, "unidash firewall": what a firewall passes and blocks, by place and port, its rules
// with their hit counts, and editing them with a safety net. Backends: Linux hosts (nftables, iptables, ufw:
// firewall_netfilter.go), any firewall's syslog (firewall_syslog.go), and OPNsense, pfSense, MikroTik and OpenWrt by
// their APIs (firewall_remote.go).
//
// A change applies at once, and rolls back by itself after a while (60 seconds by default) unless it's confirmed from
// the dashboard, as a router's "confirm changes" does: a rule that locks UniDash out undoes itself. It's refused
// when it touches a rule that keeps UniDash's connection (or could block it) unless forced.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// fwEvent is a packet or connection a firewall logged: passed or blocked.
type fwEvent struct {
	T            time.Time
	Block        bool
	Dir          string // in, out or fwd, when known
	Iface        string
	Proto        string // tcp, udp, icmp…
	Src, Dst     string
	SPort, DPort int
	Rule         string // the rule's label, prefix or number, when the log says
}

// remote is the event's address on the far side: the source, unless that's local and the destination isn't.
func (e fwEvent) remote() string {
	if s, err := netip.ParseAddr(e.Src); err == nil && localAddr(s) {
		if d, err := netip.ParseAddr(e.Dst); err == nil && !localAddr(d) {
			return e.Dst
		}
	}
	return e.Src
}

// fwRule is a rule as the module shows it, the same for every backend.
type fwRule struct {
	ID        string `json:"id"` // the backend's: an nft handle, an iptables position, a UUID…
	Pos       int    `json:"pos"`
	Family    string `json:"family,omitempty"`
	Table     string `json:"table,omitempty"`
	Chain     string `json:"chain"`
	Action    string `json:"action"` // accept, drop, reject, or what else it does (jump x, log…)
	Proto     string `json:"proto,omitempty"`
	Src       string `json:"src,omitempty"`
	Dst       string `json:"dst,omitempty"`
	SPort     string `json:"sport,omitempty"`
	DPort     string `json:"dport,omitempty"`
	Iface     string `json:"iface,omitempty"`
	Comment   string `json:"comment,omitempty"`
	Enabled   bool   `json:"enabled"`
	Hits      int64  `json:"hits"`
	Bytes     int64  `json:"bytes"`
	Text      string `json:"text"`     // as the backend writes it
	Editable  bool   `json:"editable"` // its fields say all it does, so a form can edit it
	Protected bool   `json:"protected"`
	Why       string `json:"why,omitempty"` // why it's protected
	Raw       string `json:"-"`             // what the backend needs to make it again (nft's or iptables' text)
}

// fwOp is a change to the rules.
type fwOp struct {
	Op     string `json:"op"`           // add, edit, delete, move, enable, disable
	ID     string `json:"id,omitempty"` // the rule it changes
	Rule   fwRule `json:"rule"`         // add and edit: the new rule
	Before string `json:"before,omitempty"`
	Top    bool   `json:"top,omitempty"` // add: at the top of its chain, else at the end; move: before Before, or the end
	Force  bool   `json:"force,omitempty"`
}

// fwUndo is how a change is taken back: a snapshot of the rules to restore, changes to make, or the device's own
// pending rollback (Ref) to let run or cancel.
type fwUndo struct {
	Kind     string  `json:"kind"` // snapshot, ops, device
	Snapshot string  `json:"snapshot,omitempty"`
	Ops      []fwOp  `json:"ops,omitempty"`
	Ref      string  `json:"ref,omitempty"`
	Secs     int     `json:"secs,omitempty"`     // the device rolls back by itself after this long: the deadline is no later
	Disabled *string `json:"disabled,omitempty"` // the disabled rules' file as it was ("" none), when the change touched it
}

// fwPending is a change waiting to be confirmed, in $UNIDASH_STATE/pending.json.
type fwPending struct {
	ID       string `json:"id"`
	What     string `json:"what"`
	Diff     string `json:"diff"`
	By       string `json:"by,omitempty"`
	Deadline int64  `json:"deadline"` // unix ms
	Undo     fwUndo `json:"undo"`
}

// fwPoll is what a backend reads each round: interfaces' byte counters, events it polls for (remote logs), and
// connections passing now (conntrack).
type fwPoll struct {
	Ifaces map[string][2]uint64 // name → rx, tx bytes
	Events []fwEvent
}

type fwBackend interface {
	name() string
	rules(ctx context.Context) ([]fwRule, error)
	follow(ctx context.Context, emit func(fwEvent)) error // events as they come; returns nil at once when it has none
	poll(ctx context.Context) (fwPoll, error)
	editable() string // "" when it can change rules, else why it can't
	apply(ctx context.Context, op fwOp, rules []fwRule) (fwUndo, error)
	undo(ctx context.Context, u fwUndo) error
	confirm(ctx context.Context, u fwUndo) error
	lifeline() []fwLife // what keeps UniDash's connection, beside $UNIDASH_URL's and the protect setting's
}

// readOnly is a backend's editing part when it can't edit.
type readOnly string

func (r readOnly) editable() string { return string(r) }
func (r readOnly) apply(context.Context, fwOp, []fwRule) (fwUndo, error) {
	return fwUndo{}, errors.New(string(r))
}
func (r readOnly) undo(context.Context, fwUndo) error    { return nil }
func (r readOnly) confirm(context.Context, fwUndo) error { return nil }

// ---- settings and the command

type fwEnv func(string) string

func (env fwEnv) dur(key string, def time.Duration) time.Duration {
	if n, err := strconv.Atoi(env(key)); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return def
}

// fwExec runs a command, through sudo -n when it isn't root and the sudo setting isn't "no"; tests replace it.
var fwExec = func(ctx context.Context, stdin string, name string, args ...string) (string, error) {
	if os.Geteuid() != 0 && os.Getenv("SETTING_SUDO") != "no" {
		args, name = append([]string{"-n", name}, args...), "sudo"
	}
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			err = fmt.Errorf("%s: %s", strings.Join(append([]string{name}, args...), " "), clip(strings.TrimSpace(string(ee.Stderr)), 400))
		}
	}
	return string(out), err
}

// fwLookPath says a program is there; tests replace it.
var fwLookPath = func(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func newFwBackend(env fwEnv) (fwBackend, error) {
	switch b := cmp.Or(env("SETTING_BACKEND"), "linux"); b {
	case "linux", "nftables", "iptables", "ufw":
		return newNetfilter(env, b)
	case "syslog":
		return newFwSyslog(env)
	case "opnsense":
		return newOPNsense(env)
	case "pfsense":
		return newPfSense(env)
	case "mikrotik":
		return newMikroTik(env)
	case "openwrt":
		return newOpenWrt(env)
	default:
		return nil, fmt.Errorf("no backend %q: linux, nftables, iptables, ufw, syslog, opnsense, pfsense, mikrotik or openwrt", b)
	}
}

func firewallCmd(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: unidash firewall watch | unidash firewall ACTION, with the module's settings as SETTING_* and the action's arguments as ARG_*\n"+
			"       actions: "+strings.Join(slices.Sorted(maps.Keys(fwActions)), ", "))
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	env := fwEnv(os.Getenv)
	b, err := newFwBackend(env)
	if err != nil {
		log.Fatalf("firewall: %v", err)
	}
	if args[0] == "watch" {
		w := newFwWatch(b, env, os.Stdout)
		w.run(ctx)
		return
	}
	if args[0] == "rollback-timer" { // started by an action, in a session of its own: rolls back unless confirmed
		fwTimer(ctx, b, env)
		return
	}
	do := fwActions[args[0]]
	if do == nil {
		fmt.Fprintf(os.Stderr, "firewall: no action %q\n", args[0])
		os.Exit(2)
	}
	out, err := do(ctx, b, env)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(out)
}

// ---- protection: what keeps UniDash's connection

// fwLife is an address and port UniDash's connection uses; an empty address is any, port 0 any.
type fwLife struct {
	Addr netip.Prefix
	Port int
	Self bool // Addr is this end's (a device's API), not the far end's
	What string
}

var fwPortsRe = regexp.MustCompile(`^\d{1,5}(-\d{1,5})?(,\s*\d{1,5}(-\d{1,5})?)*$`)

// lifelines are the endpoints of UniDash's connection here: the server's addresses an agent reaches
// ($UNIDASH_SERVERS, else $UNIDASH_URL), the server's own port on the server, the backend's (a device's API), and the
// protect setting's "ADDR", "PORT" or "ADDR:PORT" entries.
func fwLifelines(env fwEnv, b fwBackend) []fwLife {
	var out []fwLife
	add := func(host, port, what string) {
		p, _ := strconv.Atoi(port)
		if host == "" { // a port of this machine's that others reach
			out = append(out, fwLife{Port: p, Self: true, What: what})
			return
		}
		ips := []netip.Addr{}
		if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
			ips = append(ips, a)
		} else if addrs, err := net.LookupHost(host); err == nil {
			for _, s := range addrs {
				if a, err := netip.ParseAddr(s); err == nil {
					ips = append(ips, a)
				}
			}
		}
		for _, a := range ips {
			if a.IsLoopback() {
				continue
			}
			a = a.Unmap()
			out = append(out, fwLife{Addr: netip.PrefixFrom(a, a.BitLen()), Port: p, What: what})
		}
	}
	urls := strings.Split(env("UNIDASH_SERVERS"), ",")
	if env("UNIDASH_SERVERS") == "" {
		urls = []string{env("UNIDASH_URL")}
	}
	for _, s := range urls {
		if u, err := url.Parse(strings.TrimSpace(s)); err == nil && u.Host != "" {
			port := cmp.Or(u.Port(), map[string]string{"https": "443"}[u.Scheme], "80")
			if env("UNIDASH_ROLE") == "server" {
				add("", port, "UniDash's port") // its own: anyone reaching it
			} else {
				add(u.Hostname(), port, "the UniDash server")
			}
		}
	}
	if u, err := url.Parse(env("UNIDASH_PUBLIC_URL")); err == nil && u.Host != "" && env("UNIDASH_ROLE") == "server" {
		add("", cmp.Or(u.Port(), map[string]string{"https": "443"}[u.Scheme], "80"), "UniDash's public port")
	}
	for _, x := range strings.FieldsFunc(env("SETTING_PROTECT"), func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		if _, err := strconv.Atoi(x); err == nil {
			add("", x, "the protect setting")
		} else if h, p, err := net.SplitHostPort(x); err == nil {
			add(h, p, "the protect setting")
		} else if pf, err := netip.ParsePrefix(x); err == nil {
			out = append(out, fwLife{Addr: pf, What: "the protect setting"})
		} else {
			add(x, "", "the protect setting")
		}
	}
	return append(out, b.lifeline()...)
}

// portsHave says a rule's ports ("22", "1000-2000", "22,80"; "" any) take in port (0: any port).
func portsHave(spec string, port int) bool {
	if spec == "" || port == 0 {
		return true
	}
	return inPorts(float64(port), spec)
}

// highPorts says a rule's ports can be a client's own: the ephemeral ports a connection's client end uses (Linux
// from 32768, Windows and BSDs from 49152).
func highPorts(spec string) bool {
	if spec == "" {
		return true
	}
	for _, part := range strings.Split(spec, ",") {
		_, hi, ok := strings.Cut(strings.TrimSpace(part), "-")
		if !ok {
			hi = strings.TrimSpace(part)
		}
		if n, _ := strconv.Atoi(strings.TrimSpace(hi)); n >= 32768 {
			return true
		}
	}
	return false
}

// addrHas says a rule's address ("" any, an address or a prefix) can be one in pre; an invalid pre is any address.
func addrHas(spec string, pre netip.Prefix) bool {
	if spec == "" || !pre.IsValid() {
		return true
	}
	spec = strings.TrimPrefix(spec, "!")
	if p, err := netip.ParsePrefix(spec); err == nil {
		return p.Overlaps(pre)
	}
	if a, err := netip.ParseAddr(spec); err == nil {
		return pre.Contains(a)
	}
	return true // a name or a set it can't read: maybe
}

// couldMatch says r may match packets of l's connection, either way: its protocol TCP or any, its chain one this
// machine's own packets go through, its addresses and ports those of the connection's ends or any. A connection with
// anyone (a port people reach) is matched only by rules for any address, not by one blocking a single address.
func (r fwRule) couldMatch(l fwLife) bool {
	if r.Proto != "" && r.Proto != "tcp" {
		return false
	}
	c := strings.ToLower(r.Chain)
	if strings.Contains(c, "forward") { // passing through: not this machine's own connections
		return false
	}
	inOnly, outOnly := strings.Contains(c, "input") || strings.Contains(c, "prerouting"), strings.Contains(c, "output") || strings.Contains(c, "postrouting")
	peer, self := l.Addr, netip.Prefix{}
	if l.Self {
		peer, self = self, peer
	}
	peerHas := func(spec string) bool { return peer.IsValid() && addrHas(spec, peer) || !peer.IsValid() && spec == "" }
	in := !outOnly && peerHas(r.Src) && addrHas(r.Dst, self)
	out := !inOnly && addrHas(r.Src, self) && peerHas(r.Dst)
	// l.Port is the server end's: this machine's own when l.Self, else the peer's
	toServer := portsHave(r.DPort, l.Port) && highPorts(r.SPort)
	fromServer := portsHave(r.SPort, l.Port) && highPorts(r.DPort)
	if l.Self {
		return in && toServer || out && fromServer
	}
	return in && fromServer || out && toServer
}

func blocking(action string) bool {
	return action == "drop" || action == "reject" || action == "block" || action == "deny"
}

// protect marks the rules that keep UniDash's connection: those letting established connections and loopback
// through, and those passing its addresses and ports.
func protect(rules []fwRule, lives []fwLife) {
	for i := range rules {
		r := &rules[i]
		if r.Action != "accept" && r.Action != "pass" {
			continue
		}
		t := strings.ToLower(r.Text)
		switch {
		case strings.Contains(t, "established") || strings.Contains(t, "related"):
			r.Protected, r.Why = true, "it lets established connections through, UniDash's among them"
		case r.Iface == "lo":
			r.Protected, r.Why = true, "it lets loopback through"
		default:
			open := r.Src == "" && r.Dst == "" && r.SPort == "" && r.DPort == "" && r.Proto == "" // lets everything through
			for _, l := range lives {
				aimed := l.Port != 0 && (r.DPort != "" || r.SPort != "") || l.Addr.IsValid() && (r.Src != "" || r.Dst != "")
				if (aimed || open) && r.couldMatch(l) {
					r.Protected, r.Why = true, "it lets "+l.What+" through"
					break
				}
			}
		}
	}
}

// guard says why op isn't safe without force: it removes, disables, moves or changes a protected rule, or makes one
// that could block UniDash's connection.
func guard(op fwOp, rules []fwRule, lives []fwLife) error {
	if op.Force {
		return nil
	}
	if op.Op != "add" {
		if i := slices.IndexFunc(rules, func(r fwRule) bool { return r.ID == op.ID }); i >= 0 && rules[i].Protected && op.Op != "enable" {
			return fmt.Errorf("rule %q is protected: %s. Force it to %s it anyway", rules[i].Text, rules[i].Why, op.Op)
		}
	}
	if op.Op == "add" || op.Op == "edit" {
		if blocking(op.Rule.Action) {
			for _, l := range lives {
				if op.Rule.couldMatch(l) {
					return fmt.Errorf("the rule could block %s (%s). Force it to apply it anyway", l.What, l.describe())
				}
			}
		}
	}
	return nil
}

func (l fwLife) describe() string {
	switch {
	case l.Addr.IsValid() && l.Port != 0:
		return fmt.Sprintf("%s port %d", l.Addr.Addr(), l.Port)
	case l.Port != 0:
		return fmt.Sprintf("port %d", l.Port)
	}
	return l.Addr.String()
}

// ---- checking rules

var (
	fwNameRe    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	fwIfaceRe   = regexp.MustCompile(`^[A-Za-z0-9_.:@+-]{1,15}\*?$`)
	fwCommentRe = regexp.MustCompile(`^[^"'\\\x00-\x1f]{0,128}$`)
	fwProtos    = map[string]bool{"": true, "any": true, "tcp": true, "udp": true, "icmp": true, "icmpv6": true, "sctp": true}
	fwVerdicts  = map[string]bool{"accept": true, "drop": true, "reject": true}
)

// check says what's wrong with a rule a form or the API gave, so nothing unchecked reaches a command line.
func (r *fwRule) check() error {
	r.Proto, r.Action = strings.ToLower(strings.TrimSpace(r.Proto)), strings.ToLower(strings.TrimSpace(r.Action))
	for _, p := range []*string{&r.Src, &r.Dst, &r.SPort, &r.DPort, &r.Iface, &r.Chain, &r.Comment} {
		*p = strings.TrimSpace(*p)
	}
	if r.Proto == "any" {
		r.Proto = ""
	}
	switch {
	case !fwNameRe.MatchString(r.Chain):
		return fmt.Errorf("chain %q: letters, digits, _ . and -", r.Chain)
	case r.Table != "" && !fwNameRe.MatchString(r.Table):
		return fmt.Errorf("table %q: letters, digits, _ . and -", r.Table)
	case !map[string]bool{"": true, "ip": true, "ip6": true, "inet": true}[r.Family]:
		return fmt.Errorf("family %q: ip, ip6 or inet", r.Family)
	case !fwVerdicts[r.Action]:
		return fmt.Errorf("action %q: accept, drop or reject", r.Action)
	case !fwProtos[r.Proto]:
		return fmt.Errorf("protocol %q: tcp, udp, icmp, icmpv6, sctp or any", r.Proto)
	case r.Iface != "" && !fwIfaceRe.MatchString(r.Iface):
		return fmt.Errorf("interface %q isn't a name", r.Iface)
	case !fwCommentRe.MatchString(r.Comment):
		return errors.New("a comment is up to 128 characters, without quotes or backslashes")
	case (r.SPort != "" || r.DPort != "") && r.Proto != "tcp" && r.Proto != "udp" && r.Proto != "sctp":
		return errors.New("ports need the protocol tcp, udp or sctp")
	}
	for _, p := range []string{r.SPort, r.DPort} {
		if p == "" {
			continue
		}
		if !fwPortsRe.MatchString(p) {
			return fmt.Errorf("ports %q: like 22, 80,443 or 8000-8100", p)
		}
		for _, n := range regexp.MustCompile(`\d+`).FindAllString(p, -1) {
			if v, _ := strconv.Atoi(n); v < 1 || v > 65535 {
				return fmt.Errorf("port %s: 1 to 65535", n)
			}
		}
	}
	for _, a := range []string{r.Src, r.Dst} {
		if a == "" {
			continue
		}
		if _, err := netip.ParsePrefix(a); err != nil {
			if _, err := netip.ParseAddr(a); err != nil {
				return fmt.Errorf("address %q: an IP address or a network like 10.0.0.0/8", a)
			}
		}
	}
	if fam := addrFamily(r.Src, r.Dst); fam == "mixed" {
		return errors.New("source and destination are of different IP versions")
	}
	return nil
}

// addrFamily is "ip", "ip6", "" (no addresses) or "mixed".
func addrFamily(addrs ...string) string {
	fam := ""
	for _, a := range addrs {
		if a == "" {
			continue
		}
		f := "ip"
		if strings.Contains(a, ":") {
			f = "ip6"
		}
		if fam != "" && fam != f {
			return "mixed"
		}
		fam = f
	}
	return fam
}

// describe is a rule in words, for diffs: "accept tcp from 1.2.3.4 to port 22 on eth0".
func (r fwRule) describe() string {
	s := []string{cmp.Or(r.Action, "?")}
	if r.Proto != "" {
		s = append(s, r.Proto)
	}
	if r.Src != "" || r.SPort != "" {
		s = append(s, "from", strings.TrimSpace(cmp.Or(r.Src, "any")+portWord(r.SPort)))
	}
	if r.Dst != "" || r.DPort != "" {
		s = append(s, "to", strings.TrimSpace(cmp.Or(r.Dst, "any")+portWord(r.DPort)))
	}
	if r.Iface != "" {
		s = append(s, "on", r.Iface)
	}
	if r.Comment != "" {
		s = append(s, "("+r.Comment+")")
	}
	return strings.Join(s, " ") + " in " + r.Chain
}

func portWord(p string) string {
	if p == "" {
		return ""
	}
	return " port " + p
}

// diffOf is a change in words, as a dashboard shows it before it's applied.
func diffOf(op fwOp, rules []fwRule) string {
	old := fwRule{}
	if i := slices.IndexFunc(rules, func(r fwRule) bool { return r.ID == op.ID }); i >= 0 {
		old = rules[i]
	}
	txt := func(r fwRule) string { return cmp.Or(r.Text, r.describe()) }
	switch op.Op {
	case "add":
		where := "at the end of " + op.Rule.Chain
		if op.Top {
			where = "at the top of " + op.Rule.Chain
		}
		return "+ " + op.Rule.describe() + " (" + where + ")"
	case "edit":
		return "- " + txt(old) + "\n+ " + op.Rule.describe()
	case "delete":
		return "- " + txt(old)
	case "disable":
		return "- " + txt(old) + " (disabled: kept to enable again)"
	case "enable":
		return "+ " + txt(old) + " (enabled again)"
	case "move":
		to := "to the end of " + old.Chain
		if j := slices.IndexFunc(rules, func(r fwRule) bool { return r.ID == op.Before }); j >= 0 {
			to = fmt.Sprintf("before %q", txt(rules[j]))
		}
		return fmt.Sprintf("↕ %s: from position %d %s", txt(old), old.Pos, to)
	}
	return op.Op
}

// ---- the watcher

type fwWatch struct {
	b     fwBackend
	env   fwEnv
	out   *json.Encoder
	own   *ownAPI
	every time.Duration
	state string

	mu      sync.Mutex
	buckets []fwBucket // a minute each, the newest last
	recent  []fwEvent
	total   [2]int64 // passed, blocked since the last message
	ports   map[string][2]int64
	places  map[string]Place // address → place
	asked   map[string]time.Time
	ready   bool
	prevIf  map[string][2]uint64
	prevAt  time.Time
	rules   []fwRule
	ruleErr string
	written map[string]map[string]string
	poke    chan struct{}
	lives   []fwLife
}

// fwBucket is a minute's counts: remote address → port/proto → passed, blocked.
type fwBucket struct {
	min  int64
	hits map[string]map[string][2]int64
}

func newFwWatch(b fwBackend, env fwEnv, out io.Writer) *fwWatch {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	w := &fwWatch{b: b, env: env, out: enc, every: env.dur("SETTING_EVERY", 15*time.Second), state: env("UNIDASH_STATE"),
		ports: map[string][2]int64{}, places: map[string]Place{}, asked: map[string]time.Time{}, written: map[string]map[string]string{},
		poke: make(chan struct{}, 1)}
	if base, token := env("UNIDASH_URL"), env("UNIDASH_TOKEN"); base != "" && token != "" {
		w.own = &ownAPI{base: strings.TrimRight(base, "/"), token: token, module: "firewall", client: &http.Client{Timeout: 30 * time.Second}}
		if dir, err := os.Getwd(); err == nil && filepath.Base(dir) != "" && fwNameRe.MatchString(filepath.Base(dir)) && env("UNIDASH_STATE") != "" {
			w.own.module = filepath.Base(dir) // its run script runs in its module's folder, named as the module
		}
	}
	w.lives = fwLifelines(env, b)
	return w
}

// window is how far back the map, the top lists and the ports per place count.
func (w *fwWatch) window() int64 {
	return int64(w.env.dur("SETTING_WINDOW", 60*60*time.Second) / time.Minute)
}

func (w *fwWatch) add(e fwEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e.T.IsZero() {
		e.T = time.Now()
	}
	m := e.T.Unix() / 60
	i := slices.IndexFunc(w.buckets, func(b fwBucket) bool { return b.min == m })
	if i < 0 { // late events make their own minute: buckets go by their minute, not their order
		w.buckets, i = append(w.buckets, fwBucket{min: m, hits: map[string]map[string][2]int64{}}), len(w.buckets)
	}
	b := &w.buckets[i]
	v := 0
	if e.Block {
		v = 1
	}
	w.total[v]++
	pk := portKey(e.DPort, e.Proto)
	pc := w.ports[pk]
	pc[v]++
	w.ports[pk] = pc
	r := e.remote()
	if b.hits[r] == nil && len(b.hits) >= 20000 { // a flood of addresses: the minute keeps its first ones apart
		r = "other"
	}
	if b.hits[r] == nil {
		b.hits[r] = map[string][2]int64{}
	}
	c := b.hits[r][pk]
	c[v]++
	b.hits[r][pk] = c
	w.recent = append(w.recent, e)
	if len(w.recent) > 200 {
		w.recent = slices.Clone(w.recent[len(w.recent)-100:])
	}
}

func portKey(port int, proto string) string {
	if port == 0 {
		return "0/" + cmp.Or(proto, "ip")
	}
	return strconv.Itoa(port) + "/" + cmp.Or(proto, "ip")
}

func (w *fwWatch) run(ctx context.Context) {
	if w.state != "" {
		go func() { // a change left pending when it stopped rolls back once due
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for {
				fwRollbackDue(ctx, w.b, w.env, time.Second)
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}()
	}
	go func() {
		if err := w.b.follow(ctx, w.add); err != nil && ctx.Err() == nil {
			log.Printf("firewall: following its log: %v", err)
		}
	}()
	if w.own != nil {
		go w.own.follow(ctx, []string{"drafts"}, func(string) { w.wake() })
	}
	tick := time.NewTicker(w.every)
	defer tick.Stop()
	lastRules := time.Time{}
	for {
		p, err := w.b.poll(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("firewall: %v", err)
		}
		for _, e := range p.Events {
			w.add(e)
		}
		if time.Since(lastRules) >= w.env.dur("SETTING_RULES_EVERY", time.Minute) {
			w.readRules(ctx)
			lastRules = time.Now()
		}
		w.syncDrafts(ctx)
		w.print(ctx, p, err)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-w.poke:
			lastRules = time.Time{}
		}
	}
}

func (w *fwWatch) wake() {
	select {
	case w.poke <- struct{}{}:
	default:
	}
}

// readRules lists the rules and writes them into the module's records, with their hit counts.
func (w *fwWatch) readRules(ctx context.Context) {
	rules, err := w.b.rules(ctx)
	w.mu.Lock()
	w.ruleErr = ""
	if err != nil {
		w.ruleErr = err.Error()
	} else {
		rules = append(rules, fwDisabled(w.state, w.b.name())...)
		protect(rules, w.lives)
		w.rules = rules
	}
	w.mu.Unlock()
	if err != nil {
		log.Printf("firewall: reading its rules: %v", err)
		return
	}
	if w.own == nil {
		return
	}
	if err := w.sync(ctx, "rules", "key", ruleRows(rules)); err != nil {
		log.Printf("firewall: %v", err)
	}
}

func ruleRows(rules []fwRule) []map[string]any {
	rows := make([]map[string]any, 0, len(rules))
	for _, r := range rules {
		var m map[string]any
		b, _ := json.Marshal(r)
		json.Unmarshal(b, &m)
		m["key"] = fmt.Sprintf("%s/%s/%05d/%s", cmp.Or(r.Table, "-"), r.Chain, r.Pos, r.ID)
		rows = append(rows, m)
	}
	return rows
}

// sync writes a records table's changed rows and deletes those no longer there (dockerWatch's sync, for this one).
func (w *fwWatch) sync(ctx context.Context, table, key string, rows []map[string]any) error {
	old := w.written[table]
	if old == nil {
		have, ok, err := w.own.records(ctx, table)
		if err != nil || !ok {
			return err
		}
		old = map[string]string{}
		for _, r := range have {
			if k, _ := r[key].(string); k != "" {
				old[k] = ""
			}
		}
	}
	now := map[string]string{}
	var up []map[string]any
	for _, r := range rows {
		k, _ := r[key].(string)
		b, _ := json.Marshal(r)
		if now[k] = string(b); old[k] != now[k] {
			up = append(up, r)
		}
	}
	var del []string
	for k := range old {
		if _, ok := now[k]; !ok {
			del = append(del, k)
		}
	}
	for len(up) > 0 || len(del) > 0 {
		u, d := up[:min(len(up), 1000)], del[:min(len(del), max(0, 1000-min(len(up), 1000)))]
		if err := w.own.batch(ctx, table, u, d); err != nil {
			return err
		}
		up, del = up[len(u):], del[len(d):]
	}
	w.written[table] = now
	return nil
}

// syncDrafts works out each draft's diff, and what's wrong with it, for the dashboard to show before it's applied.
func (w *fwWatch) syncDrafts(ctx context.Context) {
	if w.own == nil {
		return
	}
	drafts, ok, err := w.own.records(ctx, "drafts")
	if err != nil || !ok {
		return
	}
	w.mu.Lock()
	rules := slices.Clone(w.rules)
	w.mu.Unlock()
	var up []map[string]any
	for _, d := range drafts {
		op, err := draftOp(d)
		diff, problem := "", ""
		if err == nil {
			diff = diffOf(op, rules)
			err = guard(op, rules, w.lives)
		}
		if err == nil {
			err = errors.New(w.b.editable())
			if err.Error() == "" {
				err = nil
			}
		}
		if err != nil {
			problem = err.Error()
		}
		if d["diff"] != diff || cmp.Or(d["problem"], any("")) != problem {
			up = append(up, map[string]any{"id": d["id"], "diff": diff, "problem": problem})
		}
	}
	if len(up) > 0 {
		if err := w.own.batch(ctx, "drafts", up, nil); err != nil {
			log.Printf("firewall: %v", err)
		}
	}
}

// draftOp is the change a draft row asks for.
func draftOp(d map[string]any) (fwOp, error) {
	s := func(k string) string { v, _ := d[k].(string); return v }
	r := fwRule{Chain: s("chain"), Action: s("action"), Proto: s("proto"), Src: s("src"), Dst: s("dst"), SPort: s("sport"),
		DPort: s("dport"), Iface: s("iface"), Comment: s("comment"), Table: s("table"), Family: s("family"), Enabled: true}
	op := fwOp{Op: cmp.Or(s("op"), "add"), ID: s("target"), Rule: r, Top: s("position") == "top"}
	op.Force, _ = d["force"].(bool)
	if op.Op != "add" && op.Op != "edit" {
		return op, fmt.Errorf("a draft adds or edits a rule, not %q", op.Op)
	}
	if op.Op == "edit" && op.ID == "" {
		return op, errors.New("which rule does it edit?")
	}
	return op, op.Rule.check()
}

// print sends the message: counts since the last one, the map's rows, the top lists, interfaces, recent events.
func (w *fwWatch) print(ctx context.Context, p fwPoll, perr error) {
	w.mu.Lock()
	now := time.Now()
	cut := now.Unix()/60 - w.window()
	w.buckets = slices.DeleteFunc(w.buckets, func(b fwBucket) bool { return b.min <= cut })
	perIP := map[string]map[string][2]int64{}
	for _, b := range w.buckets {
		for ip, ports := range b.hits {
			if perIP[ip] == nil {
				perIP[ip] = map[string][2]int64{}
			}
			for k, c := range ports {
				x := perIP[ip][k]
				perIP[ip][k] = [2]int64{x[0] + c[0], x[1] + c[1]}
			}
		}
	}
	total, ports := w.total, w.ports
	w.total, w.ports = [2]int64{}, map[string][2]int64{}
	recent := slices.Clone(w.recent)
	rules, ruleErr := slices.Clone(w.rules), w.ruleErr
	w.mu.Unlock()

	w.lookPlaces(ctx, slices.Collect(maps.Keys(perIP)))
	msg := map[string]any{"backend": w.b.name(), "passed": total[0], "blocked": total[1], "places_ready": w.ready,
		"credit": placesCredit, "credit_link": placesLink, "editable": w.b.editable() == "", "read_only": w.b.editable(), "error": ""}
	if perr != nil {
		msg["error"] = perr.Error()
	} else if ruleErr != "" {
		msg["error"] = "reading the rules: " + ruleErr
	}
	// by place and port
	type flowKey struct{ place, port string }
	flows := map[flowKey]map[string]any{}
	srcs := []map[string]any{}
	portTot := map[string][2]int64{}
	var winPassed, winBlocked int64
	for ip, pm := range perIP {
		pl := w.places[ip]
		var sp, sb int64
		for pk, c := range pm {
			sp, sb = sp+c[0], sb+c[1]
			x := portTot[pk]
			portTot[pk] = [2]int64{x[0] + c[0], x[1] + c[1]}
			if !pl.Known || pl.Local {
				continue
			}
			k := flowKey{fmt.Sprintf("%.2f,%.2f", pl.Lat, pl.Lon), pk}
			f := flows[k]
			if f == nil {
				port, proto, _ := strings.Cut(pk, "/")
				n, _ := strconv.Atoi(port)
				f = map[string]any{"lat": pl.Lat, "lon": pl.Lon, "country": pl.Country, "city": pl.City, "label": placeLabel(pl),
					"port": n, "proto": proto, "passed": int64(0), "blocked": int64(0), "value": int64(0)}
				flows[k] = f
			}
			f["passed"], f["blocked"], f["value"] = f["passed"].(int64)+c[0], f["blocked"].(int64)+c[1], f["value"].(int64)+c[0]+c[1]
		}
		winPassed, winBlocked = winPassed+sp, winBlocked+sb
		srcs = append(srcs, map[string]any{"ip": ip, "place": placeLabel(pl), "country": pl.Country, "passed": sp, "blocked": sb, "value": sp + sb})
	}
	fl := slices.Collect(maps.Values(flows))
	sort.Slice(fl, func(i, j int) bool { return fl[i]["value"].(int64) > fl[j]["value"].(int64) })
	msg["flows"] = fl[:min(len(fl), 500)]
	msg["window_passed"], msg["window_blocked"] = winPassed, winBlocked
	sort.Slice(srcs, func(i, j int) bool {
		if srcs[i]["blocked"].(int64) != srcs[j]["blocked"].(int64) {
			return srcs[i]["blocked"].(int64) > srcs[j]["blocked"].(int64)
		}
		return srcs[i]["value"].(int64) > srcs[j]["value"].(int64)
	})
	msg["sources"] = srcs[:min(len(srcs), 25)]
	pl := []map[string]any{}
	for pk, c := range portTot {
		port, proto, _ := strings.Cut(pk, "/")
		n, _ := strconv.Atoi(port)
		now := ports[pk]
		pl = append(pl, map[string]any{"port": n, "proto": proto, "name": pk, "passed": c[0], "blocked": c[1], "value": c[0] + c[1],
			"now_passed": now[0], "now_blocked": now[1]})
	}
	sort.Slice(pl, func(i, j int) bool {
		if pl[i]["blocked"].(int64) != pl[j]["blocked"].(int64) {
			return pl[i]["blocked"].(int64) > pl[j]["blocked"].(int64)
		}
		return pl[i]["value"].(int64) > pl[j]["value"].(int64)
	})
	msg["ports"] = pl[:min(len(pl), 25)]
	// interfaces: bytes a second since the last round
	ifs := []map[string]any{}
	if p.Ifaces != nil {
		secs := now.Sub(w.prevAt).Seconds()
		for _, name := range slices.Sorted(maps.Keys(p.Ifaces)) {
			c, prev := p.Ifaces[name], w.prevIf[name]
			row := map[string]any{"name": name, "rx_total": c[0], "tx_total": c[1]}
			if w.prevIf != nil && secs > 0 && c[0] >= prev[0] && c[1] >= prev[1] {
				row["rx"], row["tx"] = round1(float64(c[0]-prev[0])/secs), round1(float64(c[1]-prev[1])/secs)
			}
			ifs = append(ifs, row)
		}
		w.prevIf, w.prevAt = p.Ifaces, now
	}
	msg["ifaces"] = ifs
	// the newest events first
	ev := []map[string]any{}
	for i := len(recent) - 1; i >= 0 && len(ev) < 50; i-- {
		e := recent[i]
		pl := w.places[e.remote()]
		ev = append(ev, map[string]any{"t": e.T.UnixMilli(), "verdict": map[bool]string{true: "blocked", false: "passed"}[e.Block], "dir": e.Dir,
			"iface": e.Iface, "proto": e.Proto, "src": e.Src, "sport": e.SPort, "dst": e.Dst, "dport": e.DPort, "rule": e.Rule, "place": placeLabel(pl), "country": pl.Country})
	}
	msg["events"] = ev
	// the busiest rules
	hot := slices.Clone(rules)
	sort.SliceStable(hot, func(i, j int) bool { return hot[i].Hits > hot[j].Hits })
	top := []map[string]any{}
	for _, r := range hot[:min(len(hot), 15)] {
		top = append(top, map[string]any{"id": r.ID, "text": r.Text, "chain": r.Chain, "hits": r.Hits, "bytes": r.Bytes, "action": r.Action})
	}
	msg["top_rules"], msg["rules"] = top, len(rules)
	if pe := fwReadPending(w.state); pe != nil {
		msg["pending"] = map[string]any{"what": pe.What, "diff": pe.Diff, "deadline": pe.Deadline, "by": pe.By}
	}
	w.out.Encode(msg)
}

func placeLabel(p Place) string {
	switch {
	case p.Local:
		return "Local network"
	case !p.Known:
		return ""
	case p.City != "" && p.Country != "":
		return p.City + ", " + p.Country
	}
	return cmp.Or(p.CountryName, p.Country)
}

// lookPlaces asks the server where the addresses it doesn't know yet are, 10,000 at a time; each is asked again after
// a day, or after an hour while IP places are off.
func (w *fwWatch) lookPlaces(ctx context.Context, ips []string) {
	if w.own == nil {
		return
	}
	var ask []string
	for _, ip := range ips {
		if t, ok := w.asked[ip]; ip != "other" && (!ok || time.Since(t) > 24*time.Hour || !w.ready && time.Since(t) > time.Hour) {
			if _, err := netip.ParseAddr(ip); err == nil {
				ask = append(ask, ip)
			}
		}
	}
	if len(w.asked) > 200000 {
		w.asked, w.places = map[string]time.Time{}, map[string]Place{}
	}
	for len(ask) > 0 {
		n := min(len(ask), 10000)
		body, _ := json.Marshal(map[string]any{"ips": ask[:n]})
		resp, err := w.own.do(ctx, "POST", "/api/places", strings.NewReader(string(body)))
		if err != nil {
			return
		}
		var out struct {
			Places map[string]Place `json:"places"`
			Ready  bool             `json:"ready"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&out)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			return // an older server, or not allowed: no places
		}
		w.ready = out.Ready
		for _, ip := range ask[:n] {
			w.asked[ip], w.places[ip] = time.Now(), out.Places[ip]
		}
		ask = ask[n:]
	}
}

// ---- disabled rules: backends without a switch for it (nftables, iptables, ufw) keep them in the state folder

func fwDisabledFile(state string) string { return filepath.Join(state, "disabled.json") }

func fwDisabled(state, backend string) []fwRule {
	if state == "" {
		return nil
	}
	var list []fwRule
	b, err := os.ReadFile(fwDisabledFile(state))
	if err != nil || json.Unmarshal(b, &list) != nil {
		return nil
	}
	for i := range list {
		list[i].Enabled, list[i].Editable = false, false
	}
	return list
}

type fwDisabledRule struct {
	fwRule
	Raw string `json:"raw"`
}

func fwReadDisabled(state string) []fwDisabledRule {
	var list []fwDisabledRule
	if b, err := os.ReadFile(fwDisabledFile(state)); err == nil {
		json.Unmarshal(b, &list)
	}
	return list
}

func fwWriteDisabled(state string, list []fwDisabledRule) error {
	if state == "" {
		return errors.New("disabling needs the module's state folder ($UNIDASH_STATE)")
	}
	b, _ := json.Marshal(list)
	return writeAtomic(fwDisabledFile(state), b)
}

// ---- actions: each its own permission in module.json

type fwAction func(ctx context.Context, b fwBackend, env fwEnv) (string, error)

var fwActions = map[string]fwAction{
	"add":      fwChange("add"),
	"edit":     fwChange("edit"),
	"delete":   fwChange("delete"),
	"move":     fwChange("move"),
	"enable":   fwChange("enable"),
	"disable":  fwChange("disable"),
	"confirm":  fwConfirm,
	"rollback": fwRollbackNow,
}

func fwPendingFile(state string) string { return filepath.Join(state, "pending.json") }

func fwReadPending(state string) *fwPending {
	if state == "" {
		return nil
	}
	var p fwPending
	b, err := os.ReadFile(fwPendingFile(state))
	if err != nil || json.Unmarshal(b, &p) != nil {
		return nil
	}
	return &p
}

// fwClaim takes the pending change for one who confirms or rolls it back, so only one does.
func fwClaim(state, id string) *fwPending {
	p := fwReadPending(state)
	if p == nil || id != "" && p.ID != id {
		return nil
	}
	claimed := fwPendingFile(state) + ".claimed"
	if os.Rename(fwPendingFile(state), claimed) != nil {
		return nil
	}
	os.Remove(claimed)
	return p
}

// fwChange is one of the changes: it reads the rules, checks the change (its fields, and that it keeps UniDash's
// connection unless forced), applies it, and leaves it pending: rolled back after the confirm setting's seconds
// unless confirmed.
func fwChange(kind string) fwAction {
	return func(ctx context.Context, b fwBackend, env fwEnv) (string, error) {
		if why := b.editable(); why != "" {
			return "", errors.New(why)
		}
		state := env("UNIDASH_STATE")
		if state == "" {
			return "", errors.New("changing rules needs the module's state folder ($UNIDASH_STATE), for its roll-back")
		}
		if p := fwReadPending(state); p != nil {
			return "", fmt.Errorf("a change is waiting to be confirmed (%s): confirm it or roll it back first", p.What)
		}
		rules, err := b.rules(ctx)
		if err != nil {
			return "", fmt.Errorf("reading the rules: %w", err)
		}
		rules = append(rules, fwDisabled(state, b.name())...)
		lives := fwLifelines(env, b)
		protect(rules, lives)
		own := fwOwnAPI(env)
		op := fwOp{Op: kind, ID: env("ARG_ID"), Force: env("ARG_FORCE") == "yes" || env("ARG_FORCE") == "true"}
		draft := env("ARG_DRAFT")
		switch kind {
		case "add", "edit":
			if draft != "" {
				if own == nil {
					return "", errors.New("a draft is read from the module's records: run as a module")
				}
				d, err := own.record(ctx, "drafts", draft)
				if err != nil {
					return "", err
				}
				if op, err = draftOp(d); err != nil {
					return "", err
				}
				if op.Op != kind {
					return "", fmt.Errorf("that draft %ss a rule: press %s", op.Op, op.Op)
				}
			} else {
				op.Rule = fwRule{Chain: env("ARG_CHAIN"), Action: env("ARG_ACTION"), Proto: env("ARG_PROTO"), Src: env("ARG_SRC"), Dst: env("ARG_DST"),
					SPort: env("ARG_SPORT"), DPort: env("ARG_DPORT"), Iface: env("ARG_IFACE"), Comment: env("ARG_COMMENT"), Table: env("ARG_TABLE"),
					Family: env("ARG_FAMILY"), Enabled: true}
				op.Top = env("ARG_POSITION") == "top"
				if err := op.Rule.check(); err != nil {
					return "", err
				}
			}
		case "move":
			i := slices.IndexFunc(rules, func(r fwRule) bool { return r.ID == op.ID && r.Enabled })
			if i < 0 {
				return "", fmt.Errorf("no rule %q", op.ID)
			}
			var chain []fwRule
			for _, r := range rules {
				if r.Chain == rules[i].Chain && r.Table == rules[i].Table && r.Family == rules[i].Family && r.Enabled {
					chain = append(chain, r)
				}
			}
			at := slices.IndexFunc(chain, func(r fwRule) bool { return r.ID == op.ID })
			switch to := env("ARG_TO"); to {
			case "up":
				if at == 0 {
					return "It's at the top already.", nil
				}
				op.Before = chain[at-1].ID
			case "down":
				if at == len(chain)-1 {
					return "It's at the bottom already.", nil
				}
				if at+2 < len(chain) {
					op.Before = chain[at+2].ID
				}
			case "top":
				if at == 0 {
					return "It's at the top already.", nil
				}
				op.Before = chain[0].ID
			case "bottom":
			default:
				if j := slices.IndexFunc(chain, func(r fwRule) bool { return r.ID == to }); j >= 0 && to != op.ID {
					op.Before = to
				} else {
					return "", errors.New("move it where? to: up, down, top, bottom or the id of the rule to put it before")
				}
			}
		}
		if kind != "add" && !slices.ContainsFunc(rules, func(r fwRule) bool { return r.ID == op.ID }) {
			return "", fmt.Errorf("no rule %q", op.ID)
		}
		if err := guard(op, rules, lives); err != nil {
			return "", err
		}
		diff := diffOf(op, rules)
		undo, err := b.apply(ctx, op, rules)
		if err != nil {
			return "", err
		}
		secs := env.dur("SETTING_CONFIRM", 60*time.Second)
		if undo.Secs > 0 {
			secs = min(secs, time.Duration(undo.Secs)*time.Second)
		}
		p := fwPending{ID: strconv.FormatInt(time.Now().UnixNano(), 36), What: kind + ": " + strings.SplitN(diff, "\n", 2)[0], Diff: diff,
			By: env("UNIDASH_USER"), Deadline: time.Now().Add(secs).UnixMilli(), Undo: undo}
		bs, _ := json.Marshal(p)
		if err := writeAtomic(fwPendingFile(state), bs); err != nil {
			b.undo(ctx, undo) // it can't be rolled back later: not now either
			return "", fmt.Errorf("keeping the change to roll back: %v; undone", err)
		}
		if err := fwStartTimer(env); err != nil {
			log.Printf("firewall: the roll-back timer: %v (the module's watcher rolls it back instead)", err)
		}
		if draft != "" && own != nil {
			own.batch(ctx, "drafts", nil, []string{draft})
		}
		return fmt.Sprintf("Applied:\n%s\nConfirm it within %s, or it's rolled back.", diff, secs), nil
	}
}

// fwStartTimer starts "unidash firewall rollback-timer" in a session of its own, so it outlives the action.
var fwStartTimer = func(env fwEnv) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "firewall", "rollback-timer")
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// fwTimer waits for the pending change's deadline and rolls it back if it's still pending.
func fwTimer(ctx context.Context, b fwBackend, env fwEnv) {
	p := fwReadPending(env("UNIDASH_STATE"))
	if p == nil {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Until(time.UnixMilli(p.Deadline))):
	}
	fwRollbackDue(ctx, b, env, 0)
}

// fwRollbackDue rolls the pending change back once its deadline (and grace) has passed.
func fwRollbackDue(ctx context.Context, b fwBackend, env fwEnv, grace time.Duration) {
	state := env("UNIDASH_STATE")
	p := fwReadPending(state)
	if p == nil || time.Now().Before(time.UnixMilli(p.Deadline).Add(grace)) {
		return
	}
	if p = fwClaim(state, p.ID); p == nil {
		return
	}
	if err := fwUndoIt(ctx, b, state, p); err != nil {
		log.Printf("firewall: rolling back %q: %v", p.What, err)
	} else {
		log.Printf("firewall: rolled back %q: it wasn't confirmed in time", p.What)
	}
}

func fwUndoIt(ctx context.Context, b fwBackend, state string, p *fwPending) error {
	if d := p.Undo.Disabled; d != nil {
		if *d == "" {
			os.Remove(fwDisabledFile(state))
		} else {
			writeAtomic(fwDisabledFile(state), []byte(*d))
		}
	}
	return b.undo(ctx, p.Undo)
}

func fwConfirm(ctx context.Context, b fwBackend, env fwEnv) (string, error) {
	p := fwClaim(env("UNIDASH_STATE"), "")
	if p == nil {
		return "Nothing is waiting to be confirmed: it was confirmed or rolled back already.", nil
	}
	if time.Now().After(time.UnixMilli(p.Deadline)) {
		if err := fwUndoIt(ctx, b, env("UNIDASH_STATE"), p); err != nil {
			return "", fmt.Errorf("too late: rolling it back: %v", err)
		}
		return "", fmt.Errorf("too late: %s was rolled back", p.What)
	}
	if err := b.confirm(ctx, p.Undo); err != nil {
		bs, _ := json.Marshal(p) // still pending: it rolls back as it would have
		writeAtomic(fwPendingFile(env("UNIDASH_STATE")), bs)
		return "", fmt.Errorf("confirming: %v", err)
	}
	return "Confirmed: " + p.What, nil
}

func fwRollbackNow(ctx context.Context, b fwBackend, env fwEnv) (string, error) {
	p := fwClaim(env("UNIDASH_STATE"), "")
	if p == nil {
		return "Nothing to roll back: it was confirmed or rolled back already.", nil
	}
	if err := fwUndoIt(ctx, b, env("UNIDASH_STATE"), p); err != nil {
		return "", err
	}
	return "Rolled back: " + p.What, nil
}

func fwOwnAPI(env fwEnv) *ownAPI {
	base, token := env("UNIDASH_URL"), env("UNIDASH_TOKEN")
	if base == "" || token == "" {
		return nil
	}
	mod := "firewall"
	if dir, err := os.Getwd(); err == nil && fwNameRe.MatchString(filepath.Base(dir)) && env("UNIDASH_STATE") != "" {
		mod = filepath.Base(dir)
	}
	return &ownAPI{base: strings.TrimRight(base, "/"), token: token, module: mod, client: &http.Client{Timeout: 30 * time.Second}}
}

// record reads one row of one of its tables.
func (a ownAPI) record(ctx context.Context, table, key string) (map[string]any, error) {
	resp, err := a.do(ctx, "GET", "/api/feeds/self/"+a.module+"/records/"+table+"/"+url.PathEscape(key), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("reading its %s %q: %s", table, key, resp.Status)
	}
	var row map[string]any
	return row, json.Unmarshal(b, &row)
}
