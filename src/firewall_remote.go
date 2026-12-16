package unidash

// The firewall module's backends for firewalls and routers it reaches over the network, from a server source:
//
//   - OPNsense: its REST API (a key and secret). Rules of Firewall → Automation → Filter are listed, added, edited,
//     moved, deleted and switched on and off; each change is applied with OPNsense's own savepoint, which OPNsense
//     rolls back by itself after 60 seconds unless UniDash confirms it, even when the change cut UniDash off. Rules
//     made under Firewall → Rules (the older pages) aren't in that API: they show in the log only.
//   - pfSense: the community REST API package (pfSense-pkg-RESTAPI, v2, an API key). Read-only: it numbers rules by
//     their place, which shifts as rules come and go, and has no rollback of its own, so a change can't be undone
//     safely from here.
//   - MikroTik RouterOS 7: its REST API (a user and password). Rules are changed one call at a time and undone by
//     the opposite calls, from UniDash: a change that cuts UniDash off from the router can't be undone from here,
//     which the protection is there to prevent.
//   - OpenWrt: ubus over HTTP (rpcd, a user with the firewall's uci and log ACLs). Changes are applied with uci's
//     rollback, which the router undoes by itself unless confirmed, as LuCI does.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// fwHTTP is a device's HTTP API.
type fwHTTP struct {
	base   *url.URL
	client *http.Client
	auth   func(*http.Request)
}

func newFwHTTP(env fwEnv, scheme string) (*fwHTTP, error) {
	host := env("SETTING_HOST")
	if host == "" {
		return nil, errors.New("give the firewall's address in the host setting, like https://192.168.1.1")
	}
	if !strings.Contains(host, "://") {
		host = scheme + "://" + host
	}
	u, err := url.Parse(strings.TrimRight(host, "/"))
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("host %q: an address like https://192.168.1.1", host)
	}
	tr := &http.Transport{DialContext: outboundDialer().DialContext, TLSClientConfig: &tls.Config{InsecureSkipVerify: env("SETTING_INSECURE") == "yes"}}
	return &fwHTTP{base: u, client: &http.Client{Timeout: 30 * time.Second, Transport: tr}}, nil
}

// call sends a request with a JSON body (nil: none) and reads a JSON answer into out (nil: ignored).
func (h *fwHTTP) call(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base.String()+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if h.auth != nil {
		h.auth(req)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, clip(strings.TrimSpace(string(b)), 300))
	}
	if out == nil || len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s %s: not JSON: %v", method, path, err)
	}
	return nil
}

// lifeline is the device's API itself: rules blocking its address and port would cut UniDash off.
func (h *fwHTTP) lifeline() []fwLife {
	port, _ := strconv.Atoi(cmp.Or(h.base.Port(), map[string]string{"https": "443", "http": "80"}[h.base.Scheme]))
	var out []fwLife
	if a, err := netip.ParseAddr(strings.Trim(h.base.Hostname(), "[]")); err == nil {
		out = append(out, fwLife{Addr: netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), Port: port, Self: true, What: "UniDash's way to its API"})
	} else if addrs, err := net.LookupHost(h.base.Hostname()); err == nil {
		for _, s := range addrs {
			if a, err := netip.ParseAddr(s); err == nil {
				out = append(out, fwLife{Addr: netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), Port: port, Self: true, What: "UniDash's way to its API"})
			}
		}
	}
	return append(out, fwLife{Port: port, Self: true, What: "its API's port"})
}

func (h *fwHTTP) follow(context.Context, func(fwEvent)) error { return nil }

func fwStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case []any:
		var p []string
		for _, e := range x {
			p = append(p, fwStr(e))
		}
		return strings.Join(p, ",")
	}
	return ""
}

func anyAddr(s string) string {
	if s == "any" || s == "Any" {
		return ""
	}
	return s
}

// seenSet remembers the log entries read already, to take each once.
type seenSet struct {
	mu   sync.Mutex
	keys map[string]bool
	old  map[string]bool
}

func (s *seenSet) fresh(k string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys == nil {
		s.keys = map[string]bool{}
	}
	if s.keys[k] || s.old[k] {
		return false
	}
	s.keys[k] = true
	if len(s.keys) > 20000 { // two generations: the newest 20,000 to 40,000
		s.old, s.keys = s.keys, map[string]bool{}
	}
	return true
}

// ---- OPNsense

type opnsense struct {
	*fwHTTP
	seen  seenSet
	first bool
}

func newOPNsense(env fwEnv) (fwBackend, error) {
	h, err := newFwHTTP(env, "https")
	if err != nil {
		return nil, err
	}
	key, secret := env("SETTING_KEY"), env("SETTING_SECRET")
	if key == "" || secret == "" {
		return nil, errors.New("OPNsense needs an API key and secret (System → Access → Users → API keys): the key and secret settings")
	}
	h.auth = func(r *http.Request) { r.SetBasicAuth(key, secret) }
	return &opnsense{fwHTTP: h, first: true}, nil
}

func (o *opnsense) name() string     { return "opnsense" }
func (o *opnsense) editable() string { return "" }

func (o *opnsense) rules(ctx context.Context) ([]fwRule, error) {
	var page struct {
		Rows []map[string]any `json:"rows"`
	}
	if err := o.call(ctx, "GET", "/api/firewall/filter/search_rule?current=1&rowCount=-1", nil, &page); err != nil {
		return nil, err
	}
	var stats struct {
		Stats map[string]struct {
			Packets, Bytes float64
		} `json:"stats"`
	}
	o.call(ctx, "GET", "/api/firewall/filter_util/rule_stats", nil, &stats) // newer versions; without it, no hit counts
	sort.SliceStable(page.Rows, func(i, j int) bool {
		a, _ := strconv.Atoi(fwStr(page.Rows[i]["sequence"]))
		b, _ := strconv.Atoi(fwStr(page.Rows[j]["sequence"]))
		return a < b
	})
	var out []fwRule
	for i, r := range page.Rows {
		fr := fwRule{ID: fwStr(r["uuid"]), Pos: i + 1, Chain: cmp.Or(fwStr(r["interface"]), "floating"), Action: map[string]string{"pass": "accept", "block": "drop", "reject": "reject"}[strings.ToLower(fwStr(r["action"]))],
			Proto: strings.ToLower(fwStr(r["protocol"])), Src: anyAddr(fwStr(r["source_net"])), Dst: anyAddr(fwStr(r["destination_net"])), SPort: fwStr(r["source_port"]),
			DPort: fwStr(r["destination_port"]), Comment: fwStr(r["description"]), Enabled: fwStr(r["enabled"]) != "0", Editable: true, Family: fwStr(r["ipprotocol"])}
		if fr.Proto == "any" {
			fr.Proto = ""
		}
		if fwStr(r["source_not"]) == "1" || fwStr(r["destination_not"]) == "1" || strings.Contains(fr.Chain, ",") || fwStr(r["direction"]) == "out" {
			fr.Editable = false
		}
		if s, ok := stats.Stats[fr.ID]; ok {
			fr.Hits, fr.Bytes = int64(s.Packets), int64(s.Bytes)
		}
		fr.Text = fr.describe()
		fr.Raw = fwStr(r["sequence"])
		out = append(out, fr)
	}
	return out, nil
}

func opnRule(r fwRule, seq string) map[string]any {
	ipp := "inet"
	if addrFamily(r.Src, r.Dst) == "ip6" {
		ipp = "inet6"
	}
	m := map[string]any{"enabled": "1", "action": map[string]string{"accept": "pass", "drop": "block", "reject": "reject"}[r.Action], "interface": r.Chain,
		"direction": "in", "ipprotocol": ipp, "protocol": strings.ToUpper(cmp.Or(r.Proto, "any")), "source_net": cmp.Or(r.Src, "any"), "source_port": r.SPort,
		"destination_net": cmp.Or(r.Dst, "any"), "destination_port": r.DPort, "description": r.Comment, "quick": "1"}
	if m["protocol"] == "ANY" {
		m["protocol"] = "any"
	}
	if seq != "" {
		m["sequence"] = seq
	}
	return m
}

// apply makes a savepoint, changes the rule, and applies it with OPNsense's rollback: undone by OPNsense after 60
// seconds unless confirmed (cancel_rollback).
func (o *opnsense) apply(ctx context.Context, op fwOp, rules []fwRule) (fwUndo, error) {
	var sp struct {
		Revision string `json:"revision"`
	}
	if err := o.call(ctx, "POST", "/api/firewall/filter/savepoint", map[string]any{}, &sp); err != nil {
		return fwUndo{}, err
	}
	if sp.Revision == "" {
		return fwUndo{}, errors.New("OPNsense made no savepoint")
	}
	u := fwUndo{Kind: "device", Ref: sp.Revision, Secs: 55}
	id := url.PathEscape(op.ID)
	seqOf := func(id string) int {
		i := slices.IndexFunc(rules, func(r fwRule) bool { return r.ID == id })
		if i < 0 {
			return -1
		}
		n, _ := strconv.Atoi(rules[i].Raw)
		return n
	}
	var err error
	switch op.Op {
	case "add":
		seq := ""
		if op.Top && len(rules) > 0 {
			seq = strconv.Itoa(max(seqOf(rules[0].ID)-1, 1))
		}
		var res map[string]any
		err = o.call(ctx, "POST", "/api/firewall/filter/add_rule", map[string]any{"rule": opnRule(op.Rule, seq)}, &res)
		if err == nil && fwStr(res["result"]) != "saved" {
			err = fmt.Errorf("OPNsense didn't save it: %v", res)
		}
	case "edit":
		var res map[string]any
		err = o.call(ctx, "POST", "/api/firewall/filter/set_rule/"+id, map[string]any{"rule": opnRule(op.Rule, strconv.Itoa(seqOf(op.ID)))}, &res)
		if err == nil && fwStr(res["result"]) != "saved" {
			err = fmt.Errorf("OPNsense didn't save it: %v", res)
		}
	case "delete":
		err = o.call(ctx, "POST", "/api/firewall/filter/del_rule/"+id, map[string]any{}, nil)
	case "enable", "disable":
		err = o.call(ctx, "POST", "/api/firewall/filter/toggle_rule/"+id+"/"+map[string]string{"enable": "1", "disable": "0"}[op.Op], map[string]any{}, nil)
	case "move":
		seq := seqOf(rules[len(rules)-1].ID) + 1
		if op.Before != "" {
			b := seqOf(op.Before)
			prev := 0
			for _, r := range rules {
				if n, _ := strconv.Atoi(r.Raw); n < b && r.ID != op.ID {
					prev = max(prev, n)
				}
			}
			if b-prev < 2 {
				return u, errors.New("no room in OPNsense's sequence numbers before that rule: give the rules sequence numbers with gaps in OPNsense first")
			}
			seq = (prev + b) / 2
		}
		err = o.call(ctx, "POST", "/api/firewall/filter/set_rule/"+id, map[string]any{"rule": map[string]any{"sequence": strconv.Itoa(seq)}}, nil)
	}
	if err != nil {
		o.call(ctx, "POST", "/api/firewall/filter/revert/"+url.PathEscape(sp.Revision), map[string]any{}, nil)
		return u, err
	}
	return u, o.call(ctx, "POST", "/api/firewall/filter/apply/"+url.PathEscape(sp.Revision), map[string]any{}, nil)
}

func (o *opnsense) undo(ctx context.Context, u fwUndo) error {
	return o.call(ctx, "POST", "/api/firewall/filter/revert/"+url.PathEscape(u.Ref), map[string]any{}, nil)
}

func (o *opnsense) confirm(ctx context.Context, u fwUndo) error {
	return o.call(ctx, "POST", "/api/firewall/filter/cancel_rollback/"+url.PathEscape(u.Ref), map[string]any{}, nil)
}

func (o *opnsense) poll(ctx context.Context) (fwPoll, error) {
	var p fwPoll
	var logs []map[string]any
	err := o.call(ctx, "GET", "/api/diagnostics/firewall/log?limit=1000", nil, &logs)
	for i := len(logs) - 1; i >= 0; i-- { // oldest first
		l := logs[i]
		k := fwStr(l["__digest__"]) + fwStr(l["__timestamp__"]) + fwStr(l["src"]) + fwStr(l["srcport"]) + fwStr(l["dst"]) + fwStr(l["dstport"])
		if !o.seen.fresh(k) || o.first {
			continue
		}
		e := fwEvent{Src: fwStr(l["src"]), Dst: fwStr(l["dst"]), Proto: strings.ToLower(fwStr(l["protoname"])), Iface: fwStr(l["interface"]), Dir: fwStr(l["dir"]),
			Block: fwStr(l["action"]) == "block" || fwStr(l["action"]) == "reject", Rule: cmp.Or(fwStr(l["label"]), fwStr(l["rid"]))}
		e.SPort, _ = strconv.Atoi(fwStr(l["srcport"]))
		e.DPort, _ = strconv.Atoi(fwStr(l["dstport"]))
		if t, err := time.Parse(time.RFC3339, fwStr(l["__timestamp__"])); err == nil {
			e.T = t
		}
		p.Events = append(p.Events, e)
	}
	o.first = false
	var tr struct {
		Interfaces map[string]map[string]any `json:"interfaces"`
	}
	if o.call(ctx, "GET", "/api/diagnostics/traffic/interface", nil, &tr) == nil {
		p.Ifaces = map[string][2]uint64{}
		for k, v := range tr.Interfaces {
			rx, _ := strconv.ParseUint(fwStr(v["bytes received"]), 10, 64)
			tx, _ := strconv.ParseUint(fwStr(v["bytes transmitted"]), 10, 64)
			p.Ifaces[cmp.Or(fwStr(v["name"]), k)] = [2]uint64{rx, tx}
		}
	}
	return p, err
}

// ---- pfSense (read-only)

type pfsense struct {
	*fwHTTP
	readOnly
	seen  seenSet
	first bool
}

func newPfSense(env fwEnv) (fwBackend, error) {
	h, err := newFwHTTP(env, "https")
	if err != nil {
		return nil, err
	}
	key := env("SETTING_KEY")
	if key == "" {
		return nil, errors.New("pfSense needs the REST API package (pfSense-pkg-RESTAPI) and an API key from it: the key setting")
	}
	h.auth = func(r *http.Request) { r.Header.Set("X-API-Key", key) }
	return &pfsense{fwHTTP: h, first: true, readOnly: "pfSense's REST API numbers rules by their place, which shifts as rules come and go, and has no rollback of its own: " +
		"a change couldn't be undone safely from here, so UniDash only reads pfSense's rules. Change them in pfSense"}, nil
}

func (p *pfsense) name() string { return "pfsense" }

func (p *pfsense) rules(ctx context.Context) ([]fwRule, error) {
	var res struct {
		Data []map[string]any `json:"data"`
	}
	if err := p.call(ctx, "GET", "/api/v2/firewall/rules?limit=0", nil, &res); err != nil {
		return nil, err
	}
	var out []fwRule
	for i, r := range res.Data {
		disabled, _ := r["disabled"].(bool)
		fr := fwRule{ID: fwStr(r["id"]), Pos: i + 1, Chain: cmp.Or(fwStr(r["interface"]), "floating"), Action: map[string]string{"pass": "accept", "block": "drop", "reject": "reject"}[fwStr(r["type"])],
			Proto: strings.ToLower(fwStr(r["protocol"])), Src: anyAddr(fwStr(r["source"])), Dst: anyAddr(fwStr(r["destination"])), SPort: fwStr(r["source_port"]),
			DPort: fwStr(r["destination_port"]), Comment: fwStr(r["descr"]), Enabled: !disabled, Family: fwStr(r["ipprotocol"])}
		fr.Text = fr.describe()
		out = append(out, fr)
	}
	return out, nil
}

func (p *pfsense) poll(ctx context.Context) (fwPoll, error) {
	var out fwPoll
	var logs struct {
		Data []map[string]any `json:"data"`
	}
	err := p.call(ctx, "GET", "/api/v2/status/logs/firewall?limit=1000", nil, &logs)
	for _, l := range logs.Data {
		line := fwStr(l["text"])
		if !p.seen.fresh(line) || p.first {
			continue
		}
		if e, ok := parseFilterlog(line); ok {
			out.Events = append(out.Events, e)
		}
	}
	p.first = false
	var ifs struct {
		Data []map[string]any `json:"data"`
	}
	if p.call(ctx, "GET", "/api/v2/status/interfaces", nil, &ifs) == nil {
		out.Ifaces = map[string][2]uint64{}
		for _, i := range ifs.Data {
			rx, _ := strconv.ParseUint(fwStr(i["inbytes"]), 10, 64)
			tx, _ := strconv.ParseUint(fwStr(i["outbytes"]), 10, 64)
			out.Ifaces[cmp.Or(fwStr(i["descr"]), fwStr(i["name"]))] = [2]uint64{rx, tx}
		}
	}
	return out, err
}

// ---- MikroTik RouterOS

type mikrotik struct {
	*fwHTTP
	seen  seenSet
	first bool
}

func newMikroTik(env fwEnv) (fwBackend, error) {
	h, err := newFwHTTP(env, "https")
	if err != nil {
		return nil, err
	}
	user, pass := cmp.Or(env("SETTING_USER"), "admin"), env("SETTING_PASSWORD")
	h.auth = func(r *http.Request) { r.SetBasicAuth(user, pass) }
	return &mikrotik{fwHTTP: h, first: true}, nil
}

func (m *mikrotik) name() string     { return "mikrotik" }
func (m *mikrotik) editable() string { return "" }

// mtKnown are the properties a form edits; a rule with others (connection-state, address lists…) is shown, moved,
// switched and deleted, but not edited.
var mtKnown = map[string]bool{".id": true, "chain": true, "action": true, "protocol": true, "src-address": true, "dst-address": true, "src-port": true,
	"dst-port": true, "in-interface": true, "out-interface": true, "comment": true, "disabled": true, "bytes": true, "packets": true, "dynamic": true,
	"invalid": true, ".nextid": true, "log": true, "log-prefix": true}

func mtPath(id string) (base, rid string) {
	if r, ok := strings.CutPrefix(id, "6:"); ok {
		return "/rest/ipv6/firewall/filter", r
	}
	return "/rest/ip/firewall/filter", id
}

func (m *mikrotik) rules(ctx context.Context) ([]fwRule, error) {
	var out []fwRule
	for _, fam := range []string{"ip", "ip6"} {
		var rows []map[string]any
		path, pre := "/rest/ip/firewall/filter", ""
		if fam == "ip6" {
			path, pre = "/rest/ipv6/firewall/filter", "6:"
		}
		if err := m.call(ctx, "GET", path, nil, &rows); err != nil {
			if fam == "ip6" {
				continue // no IPv6 package
			}
			return nil, err
		}
		for i, r := range rows {
			fr := fwRule{ID: pre + fwStr(r[".id"]), Pos: i + 1, Family: fam, Chain: fwStr(r["chain"]), Action: fwStr(r["action"]), Proto: fwStr(r["protocol"]),
				Src: fwStr(r["src-address"]), Dst: fwStr(r["dst-address"]), SPort: fwStr(r["src-port"]), DPort: fwStr(r["dst-port"]),
				Iface: cmp.Or(fwStr(r["in-interface"]), fwStr(r["out-interface"])), Comment: fwStr(r["comment"]), Enabled: fwStr(r["disabled"]) != "true", Editable: fwStr(r["dynamic"]) != "true"}
			fr.Hits, _ = strconv.ParseInt(fwStr(r["packets"]), 10, 64)
			fr.Bytes, _ = strconv.ParseInt(fwStr(r["bytes"]), 10, 64)
			if fr.Action != "accept" && fr.Action != "drop" && fr.Action != "reject" {
				fr.Editable = false
			}
			var extra []string
			for k, v := range r {
				if !mtKnown[k] {
					fr.Editable = false
					extra = append(extra, k+"="+fwStr(v))
				}
			}
			slices.Sort(extra)
			fr.Text = strings.TrimSpace(fr.describe() + " " + strings.Join(extra, " "))
			out = append(out, fr)
		}
	}
	return out, nil
}

func mtProps(r fwRule) map[string]any {
	p := map[string]any{"chain": r.Chain, "action": r.Action}
	set := func(k, v string) {
		if v != "" {
			p[k] = v
		}
	}
	set("protocol", r.Proto)
	set("src-address", r.Src)
	set("dst-address", r.Dst)
	set("src-port", r.SPort)
	set("dst-port", r.DPort)
	if strings.Contains(r.Chain, "output") {
		set("out-interface", r.Iface)
	} else {
		set("in-interface", r.Iface)
	}
	set("comment", r.Comment)
	return p
}

// mtCall is one REST call, kept to be done again as an undo.
type mtCall struct {
	Method string         `json:"m"`
	Path   string         `json:"p"`
	Body   map[string]any `json:"b,omitempty"`
}

func (m *mikrotik) do(ctx context.Context, c mtCall, out any) error {
	var body any
	if c.Body != nil {
		body = c.Body
	}
	return m.call(ctx, c.Method, c.Path, body, out)
}

// apply changes the rule with one or two calls, and keeps the calls that undo it.
func (m *mikrotik) apply(ctx context.Context, op fwOp, rules []fwRule) (fwUndo, error) {
	base, rid := mtPath(op.ID)
	if op.Op == "add" && (op.Rule.Family == "ip6" || addrFamily(op.Rule.Src, op.Rule.Dst) == "ip6") {
		base = "/rest/ipv6/firewall/filter"
	}
	i := slices.IndexFunc(rules, func(r fwRule) bool { return r.ID == op.ID })
	next := func(id string) string { // the rule after id in the whole list, which it goes back before
		j := slices.IndexFunc(rules, func(r fwRule) bool { return r.ID == id })
		if j >= 0 && j+1 < len(rules) && rules[j+1].Family == rules[j].Family {
			_, n := mtPath(rules[j+1].ID)
			return n
		}
		return ""
	}
	var do, undo []mtCall
	switch op.Op {
	case "add":
		p := mtProps(op.Rule)
		if op.Top {
			for _, r := range rules {
				if r.Chain == op.Rule.Chain {
					_, p["place-before"] = mtPath(r.ID)
					break
				}
			}
		}
		var made map[string]any
		if err := m.do(ctx, mtCall{"PUT", base, p}, &made); err != nil {
			return fwUndo{}, err
		}
		undo = []mtCall{{"DELETE", base + "/" + url.PathEscape(fwStr(made[".id"])), nil}}
		return mtUndo(undo), nil
	case "edit":
		old := rules[i]
		now, was := mtProps(op.Rule), mtProps(old)
		var unset, reset []string
		for k := range was {
			if _, ok := now[k]; !ok {
				unset = append(unset, k)
			}
		}
		for k := range now {
			if _, ok := was[k]; !ok {
				reset = append(reset, k)
			}
		}
		do = append(do, mtCall{"PATCH", base + "/" + url.PathEscape(rid), now})
		for _, k := range unset {
			do = append(do, mtCall{"POST", base + "/unset", map[string]any{".id": rid, "value-name": k}})
		}
		undo = append(undo, mtCall{"PATCH", base + "/" + url.PathEscape(rid), was})
		for _, k := range reset {
			undo = append(undo, mtCall{"POST", base + "/unset", map[string]any{".id": rid, "value-name": k}})
		}
	case "delete":
		p := mtProps(rules[i])
		if !rules[i].Enabled {
			p["disabled"] = "true"
		}
		if n := next(op.ID); n != "" {
			p["place-before"] = n
		}
		do, undo = []mtCall{{"DELETE", base + "/" + url.PathEscape(rid), nil}}, []mtCall{{"PUT", base, p}}
	case "enable", "disable":
		on := op.Op == "disable"
		do = []mtCall{{"PATCH", base + "/" + url.PathEscape(rid), map[string]any{"disabled": strconv.FormatBool(on)}}}
		undo = []mtCall{{"PATCH", base + "/" + url.PathEscape(rid), map[string]any{"disabled": strconv.FormatBool(!on)}}}
	case "move":
		body := map[string]any{"numbers": rid}
		if op.Before != "" {
			_, body["destination"] = mtPath(op.Before)
		}
		back := map[string]any{"numbers": rid}
		if n := next(op.ID); n != "" {
			back["destination"] = n
		}
		do, undo = []mtCall{{"POST", base + "/move", body}}, []mtCall{{"POST", base + "/move", back}}
	}
	for k, c := range do {
		if err := m.do(ctx, c, nil); err != nil {
			if k > 0 {
				m.undo(ctx, mtUndo(undo))
			}
			return fwUndo{}, err
		}
	}
	return mtUndo(undo), nil
}

func mtUndo(calls []mtCall) fwUndo {
	b, _ := json.Marshal(calls)
	return fwUndo{Kind: "ops", Ref: string(b)}
}

// undo makes the opposite calls. A deleted rule comes back as a new one, with a new id.
func (m *mikrotik) undo(ctx context.Context, u fwUndo) error {
	var calls []mtCall
	if err := json.Unmarshal([]byte(u.Ref), &calls); err != nil {
		return err
	}
	var errs []error
	for _, c := range calls {
		if err := m.do(ctx, c, nil); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *mikrotik) confirm(context.Context, fwUndo) error { return nil }

func (m *mikrotik) poll(ctx context.Context) (fwPoll, error) {
	var p fwPoll
	var logs []map[string]any
	err := m.call(ctx, "GET", "/rest/log", nil, &logs)
	for _, l := range logs {
		if !strings.Contains(fwStr(l["topics"]), "firewall") || !m.seen.fresh(fwStr(l[".id"])+fwStr(l["time"])+fwStr(l["message"])) || m.first {
			continue
		}
		if e, ok := parseMikroTik(fwStr(l["message"]), "blocked"); ok {
			p.Events = append(p.Events, e)
		}
	}
	m.first = false
	var ifs []map[string]any
	if m.call(ctx, "GET", "/rest/interface", nil, &ifs) == nil {
		p.Ifaces = map[string][2]uint64{}
		for _, i := range ifs {
			rx, _ := strconv.ParseUint(fwStr(i["rx-byte"]), 10, 64)
			tx, _ := strconv.ParseUint(fwStr(i["tx-byte"]), 10, 64)
			p.Ifaces[fwStr(i["name"])] = [2]uint64{rx, tx}
		}
	}
	return p, err
}

// ---- OpenWrt

type openwrt struct {
	*fwHTTP
	user, pass string
	timeout    int // seconds the router waits for a confirm before it rolls back by itself
	mu         sync.Mutex
	session    string
	seen       seenSet
	first      bool
}

func newOpenWrt(env fwEnv) (fwBackend, error) {
	h, err := newFwHTTP(env, "http")
	if err != nil {
		return nil, err
	}
	return &openwrt{fwHTTP: h, user: cmp.Or(env("SETTING_USER"), "root"), pass: env("SETTING_PASSWORD"), first: true,
		timeout: int(env.dur("SETTING_CONFIRM", 60*time.Second) / time.Second)}, nil
}

func (o *openwrt) name() string     { return "openwrt" }
func (o *openwrt) editable() string { return "" }

// ubus calls object.method with args in a session (sid "" logs in first), and gives its answer's data.
func (o *openwrt) ubus(ctx context.Context, sid, object, method string, args map[string]any, out any) error {
	if args == nil {
		args = map[string]any{}
	}
	if sid == "" {
		var err error
		if sid, err = o.login(ctx, false); err != nil {
			return err
		}
	}
	var res struct {
		Result []json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "call", "params": []any{sid, object, method, args}}
	if err := o.call(ctx, "POST", "/ubus", body, &res); err != nil {
		return err
	}
	if res.Error != nil {
		o.mu.Lock()
		if res.Error.Message == "Access denied" && o.session == sid {
			o.session = "" // expired: log in again next time
		}
		o.mu.Unlock()
		return fmt.Errorf("ubus %s %s: %s", object, method, res.Error.Message)
	}
	if len(res.Result) == 0 {
		return fmt.Errorf("ubus %s %s: no answer", object, method)
	}
	var code int
	json.Unmarshal(res.Result[0], &code)
	if code != 0 {
		return fmt.Errorf("ubus %s %s: %s", object, method, ubusCodes[code])
	}
	if out != nil && len(res.Result) > 1 {
		return json.Unmarshal(res.Result[1], out)
	}
	return nil
}

var ubusCodes = map[int]string{1: "invalid command", 2: "invalid argument", 3: "method not found", 4: "not found", 5: "no data",
	6: "permission denied (give the user the firewall's uci and log ACLs in rpcd)", 7: "timeout", 8: "not supported", 9: "unknown error", 10: "connection failed"}

func (o *openwrt) login(ctx context.Context, fresh bool) (string, error) {
	o.mu.Lock()
	sid := o.session
	o.mu.Unlock()
	if sid != "" && !fresh {
		return sid, nil
	}
	var s struct {
		Session string `json:"ubus_rpc_session"`
	}
	if err := o.ubus(ctx, "00000000000000000000000000000000", "session", "login", map[string]any{"username": o.user, "password": o.pass}, &s); err != nil {
		return "", fmt.Errorf("logging in to OpenWrt: %w", err)
	}
	o.mu.Lock()
	o.session = s.Session
	o.mu.Unlock()
	return s.Session, nil
}

// owChain names a rule's place: "wan-input" (to the router from a zone), "lan-wan-forward", "output".
func owChain(src, dest string) string {
	switch {
	case src != "" && dest != "":
		return src + "-" + dest + "-forward"
	case src != "":
		return src + "-input"
	}
	return "output"
}

func owZones(chain string) (src, dest string) {
	p := strings.Split(chain, "-")
	switch {
	case len(p) == 3 && p[2] == "forward":
		return p[0], p[1]
	case len(p) == 2 && p[1] == "input":
		return p[0], ""
	}
	return "", "*"
}

type owSection = map[string]any

func (o *openwrt) sections(ctx context.Context) ([]owSection, error) {
	var res struct {
		Values map[string]owSection `json:"values"`
	}
	if err := o.ubus(ctx, "", "uci", "get", map[string]any{"config": "firewall"}, &res); err != nil {
		return nil, err
	}
	var all []owSection
	for _, s := range res.Values {
		all = append(all, s)
	}
	sort.Slice(all, func(i, j int) bool {
		a, _ := all[i][".index"].(float64)
		b, _ := all[j][".index"].(float64)
		return a < b
	})
	return all, nil
}

func (o *openwrt) rules(ctx context.Context) ([]fwRule, error) {
	all, err := o.sections(ctx)
	if err != nil {
		return nil, err
	}
	var out []fwRule
	for _, s := range all {
		if fwStr(s[".type"]) != "rule" {
			continue
		}
		one := func(k string) (string, bool) {
			if l, ok := s[k].([]any); ok {
				return fwStr(l), len(l) <= 1
			}
			return fwStr(s[k]), true
		}
		r := fwRule{ID: fwStr(s[".name"]), Pos: len(out) + 1, Chain: owChain(fwStr(s["src"]), fwStr(s["dest"])), Action: strings.ToLower(fwStr(s["target"])),
			Comment: fwStr(s["name"]), Enabled: fwStr(s["enabled"]) != "0", Editable: true, Family: fwStr(s["family"])}
		var ok [5]bool
		r.Proto, ok[0] = one("proto")
		r.Src, ok[1] = one("src_ip")
		r.Dst, ok[2] = one("dest_ip")
		r.SPort, ok[3] = one("src_port")
		r.DPort, ok[4] = one("dest_port")
		r.Proto = strings.ToLower(r.Proto)
		if r.Proto == "all" || r.Proto == "any" {
			r.Proto = ""
		}
		if strings.Contains(r.Proto, " ") || r.Proto == "tcpudp" || slices.Contains(ok[:], false) || r.Action != "accept" && r.Action != "drop" && r.Action != "reject" ||
			strings.Contains(r.DPort, " ") || strings.Contains(r.SPort, " ") || s["icmp_type"] != nil || s["src_mac"] != nil || s["ipset"] != nil {
			r.Editable = false
		}
		r.DPort, r.SPort = strings.ReplaceAll(r.DPort, " ", ","), strings.ReplaceAll(r.SPort, " ", ",")
		r.Text = r.describe()
		out = append(out, r)
	}
	return out, nil
}

func owValues(r fwRule) (set map[string]any, unset []string) {
	src, dest := owZones(r.Chain)
	set = map[string]any{"target": strings.ToUpper(r.Action), "enabled": "1"}
	put := func(k, v string) {
		if v == "" {
			unset = append(unset, k)
		} else {
			set[k] = v
		}
	}
	put("src", src)
	if dest == "*" {
		put("dest", "")
	} else {
		put("dest", dest)
	}
	put("name", r.Comment)
	put("proto", cmp.Or(r.Proto, "all"))
	put("src_ip", r.Src)
	put("dest_ip", r.Dst)
	put("src_port", strings.ReplaceAll(r.SPort, ",", " "))
	put("dest_port", strings.ReplaceAll(r.DPort, ",", " "))
	return set, unset
}

// apply stages the change in a fresh session and applies it with uci's rollback: the router undoes it by itself
// after the confirm setting's seconds unless confirmed (uci confirm), as LuCI's "Save & Apply" does.
func (o *openwrt) apply(ctx context.Context, op fwOp, rules []fwRule) (fwUndo, error) {
	sid, err := o.login(ctx, true)
	if err != nil {
		return fwUndo{}, err
	}
	call := func(method string, args map[string]any, out any) error {
		args["config"] = "firewall"
		return o.ubus(ctx, sid, "uci", method, args, out)
	}
	order := func(ids []string) error {
		all, err := o.sections(ctx)
		if err != nil {
			return err
		}
		var names []string // every section, the rules in their new order where the rules were
		ri := 0
		for _, s := range all {
			if fwStr(s[".type"]) == "rule" && ri < len(ids) {
				names = append(names, ids[ri])
				ri++
			} else if fwStr(s[".type"]) != "rule" {
				names = append(names, fwStr(s[".name"]))
			}
		}
		names = append(names, ids[ri:]...) // a rule added in this session that uci get doesn't list yet
		return call("order", map[string]any{"sections": names}, nil)
	}
	ids := make([]string, 0, len(rules))
	for _, r := range rules {
		ids = append(ids, r.ID)
	}
	switch op.Op {
	case "add":
		set, _ := owValues(op.Rule)
		var res struct {
			Section string `json:"section"`
		}
		if err = call("add", map[string]any{"type": "rule", "values": set}, &res); err == nil && op.Top {
			err = order(append([]string{res.Section}, ids...))
		}
	case "edit":
		set, unset := owValues(op.Rule)
		if err = call("set", map[string]any{"section": op.ID, "values": set}, nil); err == nil && len(unset) > 0 {
			err = call("delete", map[string]any{"section": op.ID, "options": unset}, nil)
		}
	case "delete":
		err = call("delete", map[string]any{"section": op.ID}, nil)
	case "enable", "disable":
		err = call("set", map[string]any{"section": op.ID, "values": map[string]any{"enabled": map[bool]string{true: "1", false: "0"}[op.Op == "enable"]}}, nil)
	case "move":
		rest := slices.DeleteFunc(slices.Clone(ids), func(s string) bool { return s == op.ID })
		at := len(rest)
		if j := slices.Index(rest, op.Before); j >= 0 {
			at = j
		}
		err = order(slices.Insert(rest, at, op.ID))
	}
	if err != nil {
		call("revert", map[string]any{}, nil)
		return fwUndo{}, err
	}
	if err := o.ubus(ctx, sid, "uci", "apply", map[string]any{"rollback": true, "timeout": o.timeout}, nil); err != nil {
		call("revert", map[string]any{}, nil)
		return fwUndo{}, err
	}
	return fwUndo{Kind: "device", Ref: sid, Secs: max(o.timeout-5, 5)}, nil
}

func (o *openwrt) undo(ctx context.Context, u fwUndo) error {
	return o.ubus(ctx, u.Ref, "uci", "rollback", map[string]any{}, nil)
}

func (o *openwrt) confirm(ctx context.Context, u fwUndo) error {
	return o.ubus(ctx, u.Ref, "uci", "confirm", map[string]any{}, nil)
}

func (o *openwrt) poll(ctx context.Context) (fwPoll, error) {
	var p fwPoll
	var lg struct {
		Log []map[string]any `json:"log"`
	}
	err := o.ubus(ctx, "", "log", "read", map[string]any{"lines": 500, "stream": false, "oneshot": true}, &lg)
	for _, l := range lg.Log {
		msg := fwStr(l["msg"])
		if !o.seen.fresh(fwStr(l["id"])+fwStr(l["time"])+msg) || o.first {
			continue
		}
		if e, ok := parseNetfilterLine(msg, "blocked"); ok {
			if t, _ := l["time"].(float64); t > 0 {
				e.T = time.UnixMilli(int64(t))
			}
			p.Events = append(p.Events, e)
		}
	}
	o.first = false
	var devs map[string]map[string]any
	if o.ubus(ctx, "", "network.device", "status", nil, &devs) == nil {
		p.Ifaces = map[string][2]uint64{}
		for name, d := range devs {
			st, _ := d["statistics"].(map[string]any)
			rx, _ := st["rx_bytes"].(float64)
			tx, _ := st["tx_bytes"].(float64)
			if name != "lo" {
				p.Ifaces[name] = [2]uint64{uint64(rx), uint64(tx)}
			}
		}
	}
	return p, err
}
