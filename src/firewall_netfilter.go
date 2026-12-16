package unidash

// The firewall module's Linux backend: nftables, iptables (and ip6tables) or ufw, whichever the machine uses. Rules
// from "nft -j list ruleset", "iptables-save -c" or "ufw status numbered"; events from the kernel's log lines
// (LOG and log rules: journald, /dev/kmsg or a file like /var/log/ufw.log) and new connections from conntrack;
// interfaces from /proc/net/dev. Changes run through sudo -n when it isn't root (see the module's README for the
// sudoers line), and roll back from a snapshot of the table (nftables, iptables) or by the opposite ufw commands.

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type netfilter struct {
	env   fwEnv
	state string
	mu    sync.Mutex
	kind  string // nftables, iptables or ufw; "" until found
	seen  map[string]time.Time
	first bool
}

func newNetfilter(env fwEnv, b string) (*netfilter, error) {
	n := &netfilter{env: env, state: env("UNIDASH_STATE"), seen: map[string]time.Time{}, first: true}
	if b != "linux" {
		n.kind = b
	}
	return n, nil
}

func (n *netfilter) name() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return cmp.Or(n.kind, "linux")
}

func (n *netfilter) lifeline() []fwLife { return nil }

// which is the firewall the machine uses: ufw when it's active, iptables when iptables-save has rules, else nftables.
func (n *netfilter) which(ctx context.Context) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.kind != "" {
		return n.kind
	}
	if fwLookPath("ufw") {
		if out, err := fwExec(ctx, "", "ufw", "status"); err == nil && strings.Contains(out, "Status: active") {
			n.kind = "ufw"
			return n.kind
		}
	}
	if fwLookPath("iptables-save") {
		if out, err := fwExec(ctx, "", "iptables-save"); err == nil && regexp.MustCompile(`(?m)^-A `).MatchString(out) || !fwLookPath("nft") {
			n.kind = "iptables"
			return n.kind
		}
	}
	n.kind = "nftables"
	return n.kind
}

func (n *netfilter) editable() string { return "" }

func (n *netfilter) rules(ctx context.Context) ([]fwRule, error) {
	switch n.which(ctx) {
	case "ufw":
		out, err := fwExec(ctx, "", "ufw", "status", "numbered")
		if err != nil {
			return nil, err
		}
		return parseUfw(out), nil
	case "iptables":
		out, err := fwExec(ctx, "", "iptables-save", "-c")
		if err != nil {
			return nil, err
		}
		rules := parseIptables(out, "4")
		if fwLookPath("ip6tables-save") {
			if out6, err := fwExec(ctx, "", "ip6tables-save", "-c"); err == nil {
				rules = append(rules, parseIptables(out6, "6")...)
			}
		}
		return rules, nil
	}
	js, err := fwExec(ctx, "", "nft", "-j", "list", "ruleset")
	if err != nil {
		return nil, err
	}
	txt, err := fwExec(ctx, "", "nft", "-a", "list", "ruleset")
	if err != nil {
		return nil, err
	}
	return parseNft(js, txt)
}

// ---- nftables

type nftItem struct {
	Chain *struct {
		Family, Table, Name, Hook, Policy string
		Handle                            int
	} `json:"chain"`
	Rule *struct {
		Family, Table, Chain, Comment string
		Handle                        int
		Expr                          []map[string]json.RawMessage `json:"expr"`
	} `json:"rule"`
}

var nftHandleRe = regexp.MustCompile(`\s+# handle (\d+)$`)

// parseNft reads "nft -j list ruleset" for each rule's parts and counters, and "nft -a list ruleset" for its text.
func parseNft(js, txt string) ([]fwRule, error) {
	var doc struct {
		Nftables []nftItem `json:"nftables"`
	}
	if err := json.Unmarshal([]byte(js), &doc); err != nil {
		return nil, fmt.Errorf("nft's JSON: %v", err)
	}
	texts := map[string]string{} // family table chain handle → text
	fam, tbl, chain := "", "", ""
	for _, line := range strings.Split(txt, "\n") {
		t := strings.TrimSpace(line)
		switch f := strings.Fields(t); {
		case len(f) >= 3 && f[0] == "table":
			fam, tbl = f[1], f[2]
		case len(f) >= 2 && f[0] == "chain":
			chain = f[1]
		default:
			if m := nftHandleRe.FindStringSubmatch(t); m != nil && !strings.HasPrefix(t, "type ") && !strings.HasSuffix(strings.TrimSuffix(t, m[0]), "{") {
				texts[fam+" "+tbl+" "+chain+" "+m[1]] = strings.TrimSpace(strings.TrimSuffix(t, m[0]))
			}
		}
	}
	var out []fwRule
	pos := map[string]int{}
	for _, it := range doc.Nftables {
		r := it.Rule
		if r == nil {
			continue
		}
		key := r.Family + " " + r.Table + " " + r.Chain
		pos[key]++
		fr := fwRule{ID: fmt.Sprintf("%s/%s/%s/%d", r.Family, r.Table, r.Chain, r.Handle), Pos: pos[key], Family: r.Family, Table: r.Table,
			Chain: r.Chain, Comment: r.Comment, Enabled: true, Editable: true}
		fr.Raw = texts[fmt.Sprintf("%s %d", key, r.Handle)]
		for _, e := range r.Expr {
			if !nftExpr(&fr, e) {
				fr.Editable = false
			}
		}
		fr.Text = cmp.Or(fr.Raw, fr.describe())
		if fr.Action == "" {
			fr.Action, fr.Editable = "continue", false
		}
		out = append(out, fr)
	}
	return out, nil
}

// nftExpr reads one of a rule's statements into r; false when it's one a form can't edit.
func nftExpr(r *fwRule, e map[string]json.RawMessage) bool {
	for k, raw := range e {
		switch k {
		case "counter":
			var c struct{ Packets, Bytes int64 }
			json.Unmarshal(raw, &c)
			r.Hits, r.Bytes = r.Hits+c.Packets, r.Bytes+c.Bytes
			return true
		case "accept", "drop":
			r.Action = k
			return true
		case "reject":
			r.Action = "reject"
			return true
		case "jump", "goto":
			var t struct{ Target string }
			json.Unmarshal(raw, &t)
			r.Action = k + " " + t.Target
			return false
		case "return", "log", "limit", "notrack", "queue", "masquerade", "snat", "dnat", "redirect", "mangle", "meta", "ct":
			if r.Action == "" && k == "return" {
				r.Action = "return"
			}
			return false
		case "match":
			var m struct {
				Op    string
				Left  map[string]json.RawMessage
				Right json.RawMessage
			}
			if json.Unmarshal(raw, &m) != nil {
				return false
			}
			neg := m.Op == "!="
			val, ok := nftValue(m.Right)
			if !ok || neg {
				return false
			}
			if p, has := m.Left["payload"]; has {
				var pl struct{ Protocol, Field string }
				json.Unmarshal(p, &pl)
				switch {
				case pl.Field == "saddr" && (pl.Protocol == "ip" || pl.Protocol == "ip6"):
					r.Src = val
				case pl.Field == "daddr" && (pl.Protocol == "ip" || pl.Protocol == "ip6"):
					r.Dst = val
				case pl.Field == "dport":
					r.Proto, r.DPort = pl.Protocol, strings.ReplaceAll(val, " ", "")
				case pl.Field == "sport":
					r.Proto, r.SPort = pl.Protocol, strings.ReplaceAll(val, " ", "")
				default:
					return false
				}
				return true
			}
			if p, has := m.Left["meta"]; has {
				var mt struct{ Key string }
				json.Unmarshal(p, &mt)
				switch mt.Key {
				case "iifname", "oifname":
					r.Iface = val
				case "l4proto", "nfproto":
					if mt.Key == "l4proto" {
						r.Proto = val
					}
				default:
					return false
				}
				return true
			}
			return false // ct state and the like: shown in its text, not edited by the form
		}
	}
	return false
}

// nftValue is a match's right side as the module writes it: 22, 1000-2000, 22,80, 10.0.0.0/8, eth0.
func nftValue(raw json.RawMessage) (string, bool) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return "", false
	}
	var one func(v any) (string, bool)
	one = func(v any) (string, bool) {
		switch x := v.(type) {
		case string:
			return x, !strings.HasPrefix(x, "@") // a named set: not editable here
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64), true
		case map[string]any:
			if p, ok := x["prefix"].(map[string]any); ok {
				a, _ := p["addr"].(string)
				l, _ := p["len"].(float64)
				return fmt.Sprintf("%s/%d", a, int(l)), a != ""
			}
			if r, ok := x["range"].([]any); ok && len(r) == 2 {
				a, ok1 := one(r[0])
				b, ok2 := one(r[1])
				return a + "-" + b, ok1 && ok2
			}
			if s, ok := x["set"].([]any); ok {
				var parts []string
				for _, e := range s {
					p, ok := one(e)
					if !ok {
						return "", false
					}
					parts = append(parts, p)
				}
				return strings.Join(parts, ","), true
			}
		}
		return "", false
	}
	return one(v)
}

// nftStatement is a rule as nft writes it, from a form's fields (checked already).
func nftStatement(r fwRule) string {
	var s []string
	if r.Iface != "" {
		k := "iifname"
		if strings.Contains(strings.ToLower(r.Chain), "output") || strings.Contains(strings.ToLower(r.Chain), "postrouting") {
			k = "oifname"
		}
		s = append(s, fmt.Sprintf("%s %q", k, r.Iface))
	}
	ipv := "ip"
	if addrFamily(r.Src, r.Dst) == "ip6" || r.Family == "ip6" {
		ipv = "ip6"
	}
	if r.Src != "" {
		s = append(s, ipv+" saddr "+r.Src)
	}
	if r.Dst != "" {
		s = append(s, ipv+" daddr "+r.Dst)
	}
	set := func(p string) string {
		if strings.Contains(p, ",") {
			return "{ " + strings.ReplaceAll(strings.ReplaceAll(p, " ", ""), ",", ", ") + " }"
		}
		return p
	}
	switch {
	case r.SPort != "" || r.DPort != "":
		if r.SPort != "" {
			s = append(s, r.Proto+" sport "+set(r.SPort))
		}
		if r.DPort != "" {
			s = append(s, r.Proto+" dport "+set(r.DPort))
		}
	case r.Proto == "icmp" && ipv == "ip" || r.Proto == "icmpv6" && ipv == "ip6":
		s = append(s, "meta l4proto "+r.Proto)
	case r.Proto != "":
		s = append(s, "meta l4proto "+r.Proto)
	}
	s = append(s, "counter", r.Action)
	if r.Comment != "" {
		s = append(s, fmt.Sprintf("comment %q", r.Comment))
	}
	return strings.Join(s, " ")
}

// nftWhere finds the table a new rule goes in: the one with its chain, an inet one first.
func nftWhere(r fwRule, rules []fwRule, chains []string) (fam, tbl string, err error) {
	var cands [][2]string
	for _, c := range chains { // "family table chain"
		f := strings.Fields(c)
		if len(f) == 3 && strings.EqualFold(f[2], r.Chain) && (r.Table == "" || r.Table == f[1]) && (r.Family == "" || r.Family == f[0]) {
			cands = append(cands, [2]string{f[0], f[1]})
		}
	}
	slices.SortStableFunc(cands, func(a, b [2]string) int {
		rank := func(f string) int { return map[string]int{"inet": 0, "ip": 1, "ip6": 2}[f] }
		return rank(a[0]) - rank(b[0])
	})
	if fam := addrFamily(r.Src, r.Dst); fam != "" { // an IPv6 address can't go in an ip table, nor IPv4 in ip6
		cands = slices.DeleteFunc(cands, func(c [2]string) bool { return c[0] != "inet" && c[0] != fam })
	}
	if len(cands) == 0 {
		return "", "", fmt.Errorf("no chain %q: it must exist first (chains: %s)", r.Chain, strings.Join(chains, "; "))
	}
	return cands[0][0], cands[0][1], nil
}

// nftChains are "family table chain" of every chain.
func nftChains(ctx context.Context) ([]string, error) {
	js, err := fwExec(ctx, "", "nft", "-j", "list", "chains")
	if err != nil {
		return nil, err
	}
	var doc struct{ Nftables []nftItem }
	if err := json.Unmarshal([]byte(js), &doc); err != nil {
		return nil, err
	}
	var out []string
	for _, it := range doc.Nftables {
		if it.Chain != nil {
			out = append(out, it.Chain.Family+" "+it.Chain.Table+" "+it.Chain.Name)
		}
	}
	return out, nil
}

func splitNftID(id string) (fam, tbl, chain, handle string, ok bool) {
	p := strings.Split(id, "/")
	if len(p) != 4 {
		return "", "", "", "", false
	}
	return p[0], p[1], p[2], p[3], true
}

// ---- iptables

var iptCounters = regexp.MustCompile(`^\[(\d+):(\d+)\]\s+`)

func parseIptables(out, v string) []fwRule {
	var rules []fwRule
	table := ""
	pos := map[string]int{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "*") {
			table = line[1:]
			continue
		}
		var hits, bytes int64
		if m := iptCounters.FindStringSubmatch(line); m != nil {
			hits, _ = strconv.ParseInt(m[1], 10, 64)
			bytes, _ = strconv.ParseInt(m[2], 10, 64)
			line = line[len(m[0]):]
		}
		if !strings.HasPrefix(line, "-A ") {
			continue
		}
		args := shellWords(line)
		if len(args) < 2 {
			continue
		}
		chain := args[1]
		pos[table+" "+chain]++
		fam := "ip"
		if v == "6" {
			fam = "ip6"
		}
		r := fwRule{ID: fmt.Sprintf("%s/%s/%s/%d", v, table, chain, pos[table+" "+chain]), Pos: pos[table+" "+chain], Family: fam, Table: table,
			Chain: chain, Enabled: true, Editable: table == "filter", Hits: hits, Bytes: bytes, Text: line}
		r.Raw = strings.TrimSpace(strings.TrimPrefix(line, "-A "+chain))
		iptArgs(&r, args[2:])
		rules = append(rules, r)
	}
	return rules
}

// iptArgs reads a rule's arguments into r; what it doesn't know makes it not editable by the form.
func iptArgs(r *fwRule, a []string) {
	for i := 0; i < len(a); i++ {
		next := func() string {
			if i+1 < len(a) {
				i++
				return a[i]
			}
			return ""
		}
		switch a[i] {
		case "-p":
			r.Proto = next()
		case "-s":
			r.Src = strings.TrimSuffix(strings.TrimSuffix(next(), "/32"), "/128")
		case "-d":
			r.Dst = strings.TrimSuffix(strings.TrimSuffix(next(), "/32"), "/128")
		case "-i", "-o":
			r.Iface = next()
		case "--dport", "--dports", "--destination-port":
			r.DPort = strings.ReplaceAll(next(), ":", "-")
		case "--sport", "--sports", "--source-port":
			r.SPort = strings.ReplaceAll(next(), ":", "-")
		case "--comment":
			r.Comment = next()
		case "-m":
			if m := next(); m != "tcp" && m != "udp" && m != "multiport" && m != "comment" {
				r.Editable = false
			}
		case "-j":
			switch t := next(); t {
			case "ACCEPT", "DROP", "REJECT":
				r.Action = strings.ToLower(t)
			default:
				r.Action, r.Editable = "jump "+t, false
			}
		default:
			r.Editable = false
		}
	}
	if r.Action == "" {
		r.Action, r.Editable = "continue", false
	}
}

// iptRuleArgs is a rule as iptables' arguments, from a form's fields (checked already).
func iptRuleArgs(r fwRule) []string {
	var a []string
	if r.Proto != "" {
		a = append(a, "-p", r.Proto)
	}
	if r.Src != "" {
		a = append(a, "-s", r.Src)
	}
	if r.Dst != "" {
		a = append(a, "-d", r.Dst)
	}
	if r.Iface != "" {
		if strings.Contains(strings.ToLower(r.Chain), "output") || strings.Contains(strings.ToLower(r.Chain), "postrouting") {
			a = append(a, "-o", r.Iface)
		} else {
			a = append(a, "-i", r.Iface)
		}
	}
	ports := func(flag, p string) {
		if p == "" {
			return
		}
		p = strings.ReplaceAll(strings.ReplaceAll(p, " ", ""), "-", ":")
		if strings.Contains(p, ",") {
			a = append(a, "-m", "multiport", flag+"s", p)
		} else {
			a = append(a, "-m", r.Proto, flag, p)
		}
	}
	ports("--sport", r.SPort)
	ports("--dport", r.DPort)
	if r.Comment != "" {
		a = append(a, "-m", "comment", "--comment", r.Comment)
	}
	return append(a, "-j", strings.ToUpper(r.Action))
}

// shellWords splits iptables-save's line as its shell quoting says.
func shellWords(s string) []string {
	var out []string
	var cur strings.Builder
	in, quote, esc := false, rune(0), false
	for _, c := range s {
		switch {
		case esc:
			cur.WriteRune(c)
			esc, in = false, true
		case c == '\\' && quote != '\'':
			esc = true
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur.WriteRune(c)
			}
		case c == '"' || c == '\'':
			quote, in = c, true
		case c == ' ' || c == '\t':
			if in {
				out, in = append(out, cur.String()), false
				cur.Reset()
			}
		default:
			cur.WriteRune(c)
			in = true
		}
	}
	if in {
		out = append(out, cur.String())
	}
	return out
}

func splitIptID(id string) (v, table, chain string, n int, ok bool) {
	p := strings.Split(id, "/")
	if len(p) != 4 {
		return "", "", "", 0, false
	}
	n, err := strconv.Atoi(p[3])
	return p[0], p[1], p[2], n, err == nil
}

func iptTool(v string) string {
	if v == "6" {
		return "ip6tables"
	}
	return "iptables"
}

// ---- ufw

var ufwLineRe = regexp.MustCompile(`^\[\s*(\d+)\]\s+(.+?)\s{2,}(ALLOW|DENY|REJECT|LIMIT)(?:\s+(IN|OUT|FWD))?\s{2,}(.+?)(?:\s+#\s*(.*))?$`)

func parseUfw(out string) []fwRule {
	var rules []fwRule
	for _, line := range strings.Split(out, "\n") {
		m := ufwLineRe.FindStringSubmatch(strings.TrimRight(line, " "))
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		dir := cmp.Or(m[4], "IN")
		r := fwRule{ID: m[1], Pos: n, Chain: map[string]string{"IN": "input", "OUT": "output", "FWD": "forward"}[dir], Action: map[string]string{
			"ALLOW": "accept", "DENY": "drop", "REJECT": "reject", "LIMIT": "limit"}[m[3]], Comment: strings.TrimSpace(m[6]), Enabled: true,
			Editable: m[3] != "LIMIT" && dir != "FWD", Text: strings.TrimSpace(strings.TrimPrefix(line, "["+strings.Split(line, "]")[0][1:]+"]"))}
		to, from := strings.TrimSpace(m[2]), strings.TrimSpace(m[5])
		v6 := strings.Contains(to, "(v6)") || strings.Contains(from, "(v6)")
		if v6 {
			r.Family = "ip6"
		}
		var ok1, ok2 bool
		r.Dst, r.DPort, r.Proto, r.Iface, ok1 = ufwEnd(to)
		var proto2, iface2 string
		r.Src, r.SPort, proto2, iface2, ok2 = ufwEnd(from)
		r.Proto, r.Iface = cmp.Or(r.Proto, proto2), cmp.Or(r.Iface, iface2)
		if !ok1 || !ok2 || v6 { // app profiles, and the (v6) twin ufw makes of a rule for any address
			r.Editable = false
		}
		rules = append(rules, r)
	}
	return rules
}

// ufwEnd reads one side of a ufw rule: "Anywhere", "10.0.0.1", "22/tcp", "10.0.0.0/8 22,80/tcp", "Anywhere on eth0".
func ufwEnd(s string) (addr, port, proto, iface string, ok bool) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "(v6)", ""))
	if a, b, found := strings.Cut(s, " on "); found {
		s, iface = strings.TrimSpace(a), strings.TrimSpace(b)
	}
	ok = true
	for _, f := range strings.Fields(s) {
		switch {
		case f == "Anywhere":
		case regexp.MustCompile(`^[\d,:]+(/(tcp|udp))?$`).MatchString(f):
			p, pr, _ := strings.Cut(f, "/")
			port, proto = strings.ReplaceAll(p, ":", "-"), pr
		default:
			if _, err := netip.ParsePrefix(f); err == nil {
				addr = f
			} else if _, err := netip.ParseAddr(f); err == nil {
				addr = f
			} else {
				ok = false // an application profile, like OpenSSH
			}
		}
	}
	if port != "" && proto == "" {
		ok = false // tcp and udp both: two rules in one
	}
	return
}

// ufwArgs is a rule as ufw's arguments, after "insert N" or alone.
func ufwArgs(r fwRule) []string {
	a := []string{map[string]string{"accept": "allow", "drop": "deny", "reject": "reject"}[r.Action]}
	a = append(a, map[bool]string{true: "out", false: "in"}[strings.Contains(r.Chain, "out")])
	if r.Iface != "" {
		a = append(a, "on", r.Iface)
	}
	if r.Proto != "" {
		a = append(a, "proto", r.Proto)
	}
	a = append(a, "from", cmp.Or(r.Src, "any"))
	if r.SPort != "" {
		a = append(a, "port", strings.ReplaceAll(r.SPort, "-", ":"))
	}
	a = append(a, "to", cmp.Or(r.Dst, "any"))
	if r.DPort != "" {
		a = append(a, "port", strings.ReplaceAll(r.DPort, "-", ":"))
	}
	if r.Comment != "" {
		a = append(a, "comment", r.Comment)
	}
	return a
}

// ---- changes

// apply changes the rules and says how to undo it: nftables and iptables restore a snapshot of the table taken
// before, ufw runs the opposite commands.
func (n *netfilter) apply(ctx context.Context, op fwOp, rules []fwRule) (fwUndo, error) {
	kind := n.which(ctx)
	var u fwUndo
	old := fwRule{}
	if i := slices.IndexFunc(rules, func(r fwRule) bool { return r.ID == op.ID }); i >= 0 {
		old = rules[i]
	}
	disabled := fwReadDisabled(n.state)
	if op.Op == "enable" || op.Op == "disable" || strings.HasPrefix(op.ID, "off-") {
		b, err := os.ReadFile(fwDisabledFile(n.state))
		prev := string(b)
		if err != nil {
			prev = ""
		}
		u.Disabled = &prev
	}
	if strings.HasPrefix(op.ID, "off-") { // a disabled rule: kept here, not in the firewall
		i := slices.IndexFunc(disabled, func(d fwDisabledRule) bool { return d.ID == op.ID })
		if i < 0 {
			return u, fmt.Errorf("no disabled rule %q", op.ID)
		}
		switch op.Op {
		case "delete":
			u.Kind = "none"
			return u, fwWriteDisabled(n.state, slices.Delete(disabled, i, i+1))
		case "enable":
		default:
			return u, errors.New("a disabled rule can be enabled or deleted")
		}
	} else if op.Op == "enable" {
		return u, errors.New("it's enabled already")
	}
	if op.Op == "disable" && old.Raw == "" && kind != "ufw" {
		return u, errors.New("this rule can't be made again from its text, so it can't be disabled: delete it instead")
	}
	var err error
	switch kind {
	case "ufw":
		u.Kind = "ops"
		err = n.ufwApply(ctx, op, old, rules, disabled, &u)
	case "iptables":
		u.Kind = "snapshot"
		err = n.iptApply(ctx, op, old, rules, disabled, &u)
	default:
		u.Kind = "snapshot"
		err = n.nftApply(ctx, op, old, rules, disabled, &u)
	}
	return u, err
}

// keepDisabled moves a rule into the disabled ones, or (enable) out of them.
func (n *netfilter) keepDisabled(disabled []fwDisabledRule, old fwRule, enable bool) error {
	if enable {
		return fwWriteDisabled(n.state, slices.DeleteFunc(disabled, func(d fwDisabledRule) bool { return d.ID == old.ID }))
	}
	d := fwDisabledRule{fwRule: old, Raw: old.Raw}
	d.ID, d.Enabled, d.Text = fmt.Sprintf("off-%d", time.Now().UnixNano()), false, old.Text
	return fwWriteDisabled(n.state, append(disabled, d))
}

func disabledRaw(disabled []fwDisabledRule, id string) (fwDisabledRule, bool) {
	i := slices.IndexFunc(disabled, func(d fwDisabledRule) bool { return d.ID == id })
	if i < 0 {
		return fwDisabledRule{}, false
	}
	return disabled[i], true
}

func (n *netfilter) nftApply(ctx context.Context, op fwOp, old fwRule, rules []fwRule, disabled []fwDisabledRule, u *fwUndo) error {
	fam, tbl, chain, handle, ok := splitNftID(op.ID)
	if d, isOff := disabledRaw(disabled, op.ID); isOff {
		fam, tbl, chain, ok = d.Family, d.Table, d.Chain, true
	}
	if op.Op == "add" {
		chains, err := nftChains(ctx)
		if err != nil {
			return err
		}
		if fam, tbl, err = nftWhere(op.Rule, rules, chains); err != nil {
			return err
		}
		chain, ok = op.Rule.Chain, true
		for _, c := range chains { // the chain's own spelling
			if f := strings.Fields(c); len(f) == 3 && f[0] == fam && f[1] == tbl && strings.EqualFold(f[2], chain) {
				chain = f[2]
			}
		}
	}
	if !ok {
		return fmt.Errorf("no rule %q", op.ID)
	}
	if op.Op == "edit" && op.Rule.Chain != chain {
		return errors.New("an edit keeps a rule in its chain: add one in the other chain and delete this one")
	}
	snap, err := fwExec(ctx, "", "nft", "list", "table", fam, tbl)
	if err != nil {
		return err
	}
	u.Snapshot = "flush table " + fam + " " + tbl + "\n" + snap
	where := fam + " " + tbl + " " + chain
	beforeHandle := func(id string) string {
		if _, _, _, h, ok := splitNftID(id); ok {
			return h
		}
		return ""
	}
	var script string
	switch op.Op {
	case "add":
		if op.Top {
			script = "insert rule " + where + " " + nftStatement(op.Rule)
		} else {
			script = "add rule " + where + " " + nftStatement(op.Rule)
		}
	case "edit":
		script = "replace rule " + where + " handle " + handle + " " + nftStatement(op.Rule)
	case "delete":
		script = "delete rule " + where + " handle " + handle
	case "disable":
		script = "delete rule " + where + " handle " + handle
	case "move":
		script = "delete rule " + where + " handle " + handle + "\n"
		if h := beforeHandle(op.Before); h != "" {
			script += "insert rule " + where + " position " + h + " " + old.Raw
		} else {
			script += "add rule " + where + " " + old.Raw
		}
	case "enable":
		d, _ := disabledRaw(disabled, op.ID)
		script = "add rule " + where + " " + d.Raw
		k := 0
		for _, r := range rules { // back where it was: before the rule now at its place
			if r.Enabled && r.Family == fam && r.Table == tbl && r.Chain == chain {
				if k++; k == d.Pos {
					script = "insert rule " + where + " position " + beforeHandle(r.ID) + " " + d.Raw
				}
			}
		}
	}
	if _, err := fwExec(ctx, script+"\n", "nft", "-f", "-"); err != nil {
		return err
	}
	switch op.Op {
	case "disable":
		return n.keepDisabled(disabled, old, false)
	case "enable":
		return n.keepDisabled(disabled, fwRule{ID: op.ID}, true)
	}
	return nil
}

func (n *netfilter) iptApply(ctx context.Context, op fwOp, old fwRule, rules []fwRule, disabled []fwDisabledRule, u *fwUndo) error {
	v, table, chain, num, ok := splitIptID(op.ID)
	if d, isOff := disabledRaw(disabled, op.ID); isOff {
		v, table, chain, num, ok = map[string]string{"ip6": "6"}[d.Family], d.Table, d.Chain, d.Pos, true
		v = cmp.Or(v, "4")
	}
	if op.Op == "add" {
		v, table, chain, ok = "4", cmp.Or(op.Rule.Table, "filter"), op.Rule.Chain, true
		if addrFamily(op.Rule.Src, op.Rule.Dst) == "ip6" || op.Rule.Family == "ip6" {
			v = "6"
		}
		for _, r := range rules { // the chain's own spelling: INPUT, not input
			if r.Table == table && strings.EqualFold(r.Chain, chain) {
				chain = r.Chain
			}
		}
		if chain == strings.ToLower(chain) && slices.Contains([]string{"input", "output", "forward"}, chain) {
			chain = strings.ToUpper(chain)
		}
	}
	if !ok {
		return fmt.Errorf("no rule %q", op.ID)
	}
	tool := iptTool(v)
	snap, err := fwExec(ctx, "", tool+"-save", "-c", "-t", table)
	if err != nil {
		return err
	}
	u.Snapshot, u.Ref = snap, tool+"-restore"
	run := func(args ...string) error {
		_, err := fwExec(ctx, "", tool, append([]string{"-w", "-t", table}, args...)...)
		return err
	}
	raw := func(s string) []string { return shellWords(s) }
	switch op.Op {
	case "add":
		if op.Top {
			return run(append([]string{"-I", chain, "1"}, iptRuleArgs(op.Rule)...)...)
		}
		return run(append([]string{"-A", chain}, iptRuleArgs(op.Rule)...)...)
	case "edit":
		return run(append([]string{"-R", chain, strconv.Itoa(num)}, iptRuleArgs(op.Rule)...)...)
	case "delete":
		return run("-D", chain, strconv.Itoa(num))
	case "disable":
		if err := run("-D", chain, strconv.Itoa(num)); err != nil {
			return err
		}
		return n.keepDisabled(disabled, old, false)
	case "move":
		to := 0
		if _, _, _, b, ok := splitIptID(op.Before); ok {
			to = b
			if b > num {
				to-- // after taking it out, the one it goes before moved up
			}
		}
		if err := run("-D", chain, strconv.Itoa(num)); err != nil {
			return err
		}
		if to == 0 {
			return run(append([]string{"-A", chain}, raw(old.Raw)...)...)
		}
		return run(append([]string{"-I", chain, strconv.Itoa(to)}, raw(old.Raw)...)...)
	case "enable":
		d, _ := disabledRaw(disabled, op.ID)
		count := 0
		for _, r := range rules {
			if r.Enabled && r.Table == table && r.Chain == chain && r.Family == d.Family {
				count++
			}
		}
		var err error
		if d.Pos <= count {
			err = run(append([]string{"-I", chain, strconv.Itoa(max(d.Pos, 1))}, raw(d.Raw)...)...)
		} else {
			err = run(append([]string{"-A", chain}, raw(d.Raw)...)...)
		}
		if err != nil {
			return err
		}
		return n.keepDisabled(disabled, fwRule{ID: op.ID}, true)
	}
	return fmt.Errorf("no change %q", op.Op)
}

func (n *netfilter) ufwApply(ctx context.Context, op fwOp, old fwRule, rules []fwRule, disabled []fwDisabledRule, u *fwUndo) error {
	count := 0
	for _, r := range rules {
		if r.Enabled {
			count++
		}
	}
	at := func(pos int, r fwRule) []string { // insert at pos, or at the end past the last
		if pos >= 1 && pos <= count {
			return append([]string{"insert", strconv.Itoa(pos)}, ufwArgs(r)...)
		}
		return ufwArgs(r)
	}
	del := func(pos int) []string { return []string{"--force", "delete", strconv.Itoa(pos)} }
	if op.Op != "add" && op.Op != "enable" && !old.Editable {
		return errors.New("ufw's rule can't be made again from what ufw status says (an application profile, a LIMIT or IPv6 twin): change it with ufw")
	}
	var do, undo [][]string
	switch op.Op {
	case "add":
		pos := count + 1
		if op.Top {
			pos = 1
		}
		do, undo = [][]string{at(pos, op.Rule)}, [][]string{del(pos)}
	case "edit":
		do, undo = [][]string{del(old.Pos), at(old.Pos, op.Rule)}, [][]string{del(old.Pos), at(old.Pos, old)}
	case "delete":
		do, undo = [][]string{del(old.Pos)}, [][]string{at(old.Pos, old)}
	case "disable":
		do, undo = [][]string{del(old.Pos)}, [][]string{at(old.Pos, old)}
	case "move":
		to := count // past the last, once it's out
		if j := slices.IndexFunc(rules, func(r fwRule) bool { return r.ID == op.Before }); j >= 0 {
			to = rules[j].Pos
			if to > old.Pos {
				to--
			}
		}
		count-- // while it's out
		do = [][]string{del(old.Pos), at(to, old)}
		count++
		undo = [][]string{del(to), at(old.Pos, old)}
	case "enable":
		d, _ := disabledRaw(disabled, op.ID)
		do, undo = [][]string{at(d.Pos, d.fwRule)}, [][]string{del(min(d.Pos, count+1))}
	}
	for i, c := range do {
		if _, err := fwExec(ctx, "", "ufw", c...); err != nil {
			if i > 0 { // halfway: put it back as it was
				for _, c := range undo[len(undo)-i:] {
					fwExec(ctx, "", "ufw", c...)
				}
			}
			return err
		}
	}
	for _, c := range undo {
		b, _ := json.Marshal(c)
		u.Ops = append(u.Ops, fwOp{Op: "ufw", ID: string(b)}) // its arguments, as JSON
	}
	switch op.Op {
	case "disable":
		return n.keepDisabled(disabled, old, false)
	case "enable":
		return n.keepDisabled(disabled, fwRule{ID: op.ID}, true)
	}
	return nil
}

func (n *netfilter) undo(ctx context.Context, u fwUndo) error {
	switch u.Kind {
	case "snapshot":
		if u.Ref != "" { // iptables-restore: only the table it holds
			_, err := fwExec(ctx, u.Snapshot, u.Ref, "-w", "-c")
			return err
		}
		_, err := fwExec(ctx, u.Snapshot, "nft", "-f", "-")
		return err
	case "ops":
		for _, op := range u.Ops {
			var args []string
			if err := json.Unmarshal([]byte(op.ID), &args); err != nil {
				return fmt.Errorf("undo: %q", op.ID)
			}
			if _, err := fwExec(ctx, "", "ufw", args...); err != nil {
				return err
			}
		}
	}
	return nil
}

func (n *netfilter) confirm(context.Context, fwUndo) error { return nil }

// ---- events and counters

var fwProcNetDev = "/proc/net/dev"

func (n *netfilter) poll(ctx context.Context) (fwPoll, error) {
	p := fwPoll{Ifaces: readNetDev(fwProcNetDev)}
	if n.env("SETTING_CONNTRACK") == "no" {
		return p, nil
	}
	out, err := os.ReadFile("/proc/net/nf_conntrack")
	if err != nil && fwLookPath("conntrack") {
		var s string
		s, err = fwExec(ctx, "", "conntrack", "-L", "-o", "extended")
		out = []byte(s)
	}
	if err != nil {
		return p, nil // no conntrack: events from the log only
	}
	now := time.Now()
	for _, line := range strings.Split(string(out), "\n") {
		e, key, ok := parseConntrack(line)
		if !ok {
			continue
		}
		e.T = now
		if _, seen := n.seen[key]; !seen && !n.first {
			p.Events = append(p.Events, e)
		}
		n.seen[key] = now
	}
	for k, t := range n.seen {
		if t != now {
			delete(n.seen, k)
		}
	}
	n.first = false
	if len(n.seen) > 200000 {
		n.seen = map[string]time.Time{}
	}
	return p, nil
}

// parseConntrack reads one connection: its first tuple, the way it started.
func parseConntrack(line string) (fwEvent, string, bool) {
	f := strings.Fields(line)
	if len(f) < 6 {
		return fwEvent{}, "", false
	}
	e := fwEvent{Proto: f[2]}
	kv := map[string]string{}
	for _, x := range f {
		if k, v, ok := strings.Cut(x, "="); ok {
			if _, dup := kv[k]; !dup {
				kv[k] = v
			}
		}
	}
	e.Src, e.Dst = kv["src"], kv["dst"]
	e.SPort, _ = strconv.Atoi(kv["sport"])
	e.DPort, _ = strconv.Atoi(kv["dport"])
	if e.Src == "" || strings.HasPrefix(e.Src, "127.") || e.Src == "::1" {
		return e, "", false
	}
	return e, strings.Join([]string{e.Proto, e.Src, kv["sport"], e.Dst, kv["dport"]}, " "), true
}

// readNetDev reads each interface's received and sent bytes.
func readNetDev(path string) map[string][2]uint64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := map[string][2]uint64{}
	for _, line := range strings.Split(string(b), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		f := strings.Fields(rest)
		if !ok || len(f) < 9 || strings.TrimSpace(name) == "lo" {
			continue
		}
		rx, _ := strconv.ParseUint(f[0], 10, 64)
		tx, _ := strconv.ParseUint(f[8], 10, 64)
		out[strings.TrimSpace(name)] = [2]uint64{rx, tx}
	}
	return out
}

// fwStream starts a command whose output is followed, through sudo -n as fwExec does; tests replace it.
var fwStream = func(ctx context.Context, name string, args ...string) (io.ReadCloser, error) {
	if os.Geteuid() != 0 && os.Getenv("SETTING_SUDO") != "no" && name != "journalctl" {
		args, name = append([]string{"-n", name}, args...), "sudo"
	}
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go cmd.Wait()
	return out, nil
}

// follow reads the kernel's firewall log lines: from the journal, /dev/kmsg or a file (the log setting).
func (n *netfilter) follow(ctx context.Context, emit func(fwEvent)) error {
	src := cmp.Or(n.env("SETTING_LOG"), "auto")
	if src == "auto" {
		switch {
		case fwLookPath("journalctl"):
			src = "journal"
		case n.which(ctx) == "ufw":
			src = "/var/log/ufw.log"
		default:
			src = "kmsg"
		}
	}
	verdict := n.env("SETTING_LOGGED")
	take := func(line string, t time.Time) {
		if e, ok := parseNetfilterLine(line, verdict); ok {
			if !t.IsZero() {
				e.T = t
			}
			emit(e)
		}
	}
	switch src {
	case "none":
		return nil
	case "journal":
		r, err := fwStream(ctx, "journalctl", "-k", "-f", "-o", "json", "-n", "0")
		if err != nil {
			return err
		}
		defer r.Close()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var j struct {
				Message any    `json:"MESSAGE"`
				Time    string `json:"__REALTIME_TIMESTAMP"`
			}
			if json.Unmarshal(sc.Bytes(), &j) != nil {
				continue
			}
			msg, _ := j.Message.(string)
			if a, ok := j.Message.([]any); ok { // bytes that aren't UTF-8
				var b []byte
				for _, x := range a {
					f, _ := x.(float64)
					b = append(b, byte(f))
				}
				msg = string(b)
			}
			us, _ := strconv.ParseInt(j.Time, 10, 64)
			take(msg, time.UnixMicro(us))
		}
		return sc.Err()
	case "kmsg":
		f, err := os.Open("/dev/kmsg")
		if err != nil {
			return fmt.Errorf("reading the kernel's log: %v (set the log setting to journal or a file)", err)
		}
		defer f.Close()
		f.Seek(0, io.SeekEnd)
		go func() { <-ctx.Done(); f.Close() }()
		buf := make([]byte, 8192)
		for {
			k, err := f.Read(buf) // one record a read: "pri,seq,usec,flags;message"
			if err != nil {
				return err
			}
			if _, msg, ok := strings.Cut(string(buf[:k]), ";"); ok {
				take(strings.TrimRight(msg, "\n"), time.Now())
			}
		}
	default:
		return followFile(ctx, src, func(line string) { take(line, time.Time{}) })
	}
}

// followFile reads lines added to a file, from its end, through rotation.
func followFile(ctx context.Context, path string, line func(string)) error {
	var f *os.File
	var off int64
	var ino os.FileInfo
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	rest := ""
	for first := true; ; first = false {
		st, err := os.Stat(path)
		if err == nil && (f == nil || !os.SameFile(st, ino) || st.Size() < off) {
			if f != nil {
				f.Close()
			}
			if f, err = os.Open(path); err != nil {
				return err
			}
			ino, off, rest = st, 0, ""
			if first {
				off = st.Size()
			}
		}
		if f != nil {
			buf := make([]byte, 64<<10)
			for {
				k, err := f.ReadAt(buf, off)
				off += int64(k)
				rest += string(buf[:k])
				for {
					i := strings.IndexByte(rest, '\n')
					if i < 0 {
						break
					}
					line(rest[:i])
					rest = rest[i+1:]
				}
				if err != nil || k == 0 {
					break
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}
