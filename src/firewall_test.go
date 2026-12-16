package unidash

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The real starter runs os.Executable(), which in tests is this test binary: it would run the whole suite again,
// and each run would start more. No test may start a real timer.
func init() { fwStartTimer = func(fwEnv) error { return nil } }

// ---- parsers

func TestFirewallParsers(t *testing.T) {
	cases := []struct {
		name, line string
		want       fwEvent
	}{
		{"ufw", `Dec 16 10:00:01 host kernel: [ 1234.5678] [UFW BLOCK] IN=eth0 OUT= MAC=aa:bb SRC=203.0.113.9 DST=10.0.0.2 LEN=60 TOS=0x00 PROTO=TCP SPT=51515 DPT=22 WINDOW=64240 SYN`,
			fwEvent{Block: true, Dir: "in", Iface: "eth0", Proto: "tcp", Src: "203.0.113.9", Dst: "10.0.0.2", SPort: 51515, DPort: 22, Rule: "UFW BLOCK"}},
		{"openwrt fw4", `kernel: reject wan in: IN=eth1 OUT= MAC=x SRC=198.51.100.7 DST=192.0.2.1 LEN=40 PROTO=UDP SPT=53 DPT=40000 LEN=20`,
			fwEvent{Block: true, Dir: "in", Iface: "eth1", Proto: "udp", Src: "198.51.100.7", Dst: "192.0.2.1", SPort: 53, DPort: 40000, Rule: "reject wan in"}},
		{"edgerouter accept", `[WAN_LOCAL-10-A]IN=eth0 OUT= MAC=x SRC=198.51.100.8 DST=192.0.2.1 LEN=60 PROTO=TCP SPT=1000 DPT=443`,
			fwEvent{Dir: "in", Iface: "eth0", Proto: "tcp", Src: "198.51.100.8", Dst: "192.0.2.1", SPort: 1000, DPort: 443, Rule: "WAN_LOCAL-10-A"}},
		{"filterlog v4", `<134>Dec 16 10:00:00 fw filterlog[123]: 5,,,1000000103,igb0,match,block,in,4,0x0,,64,0,0,DF,6,tcp,60,203.0.113.5,192.0.2.10,40000,3389,0,S,1,,64240,,mss`,
			fwEvent{Block: true, Dir: "in", Iface: "igb0", Proto: "tcp", Src: "203.0.113.5", Dst: "192.0.2.10", SPort: 40000, DPort: 3389, Rule: "1000000103"}},
		{"filterlog v6", `filterlog: 7,,,1000000104,igb0,match,pass,out,6,0x00,0x00000,64,udp,17,40,2001:db8::1,2001:db8::2,5353,53,40`,
			fwEvent{Dir: "out", Iface: "igb0", Proto: "udp", Src: "2001:db8::1", Dst: "2001:db8::2", SPort: 5353, DPort: 53, Rule: "1000000104"}},
		{"fortinet", `date=2026-12-16 time=10:00:00 devname="FG" type="traffic" subtype="forward" srcip=203.0.113.4 srcport=4444 srcintf="wan1" dstip=10.0.0.9 dstport=445 proto=6 action="deny" policyid=0`,
			fwEvent{Block: true, Iface: "wan1", Proto: "tcp", Src: "203.0.113.4", Dst: "10.0.0.9", SPort: 4444, DPort: 445, Rule: "0"}},
		{"asa 106023", `%ASA-4-106023: Deny tcp src outside:203.0.113.3/5555 dst inside:10.0.0.1/23 by access-group "outside_in" [0x0, 0x0]`,
			fwEvent{Block: true, Iface: "outside", Proto: "tcp", Src: "203.0.113.3", Dst: "10.0.0.1", SPort: 5555, DPort: 23, Rule: "outside_in"}},
		{"asa 106001", `%ASA-2-106001: Inbound TCP connection denied from 203.0.113.2/1234 to 10.0.0.1/80 flags SYN  on interface outside`,
			fwEvent{Block: true, Iface: "outside", Proto: "tcp", Src: "203.0.113.2", Dst: "10.0.0.1", SPort: 1234, DPort: 80}},
		{"asa 106100", `%ASA-6-106100: access-list inside_in permitted tcp inside/10.0.0.5(5000) -> outside/198.51.100.1(443) hit-cnt 1 first hit`,
			fwEvent{Iface: "inside", Proto: "tcp", Src: "10.0.0.5", Dst: "198.51.100.1", SPort: 5000, DPort: 443, Rule: "inside_in"}},
		{"asa built inbound", `%ASA-6-302013: Built inbound TCP connection 99 for outside:198.51.100.9/6000 (198.51.100.9/6000) to inside:10.0.0.7/443 (192.0.2.7/443)`,
			fwEvent{Dir: "in", Iface: "outside", Proto: "tcp", Src: "198.51.100.9", Dst: "10.0.0.7", SPort: 6000, DPort: 443}},
		{"mikrotik", `DROP input: in:ether1 out:(unknown 0), src-mac 00:11:22:33:44:55, proto TCP (SYN), 203.0.113.8:5151->192.0.2.1:8291, len 60`,
			fwEvent{Block: true, Dir: "in", Iface: "ether1", Proto: "tcp", Src: "203.0.113.8", Dst: "192.0.2.1", SPort: 5151, DPort: 8291, Rule: "input"}},
		{"mikrotik icmp", `forward: in:ether1 out:bridge, proto ICMP (type 8, code 0), 203.0.113.8->192.0.2.5, len 84`,
			fwEvent{Block: true, Dir: "fwd", Iface: "ether1", Proto: "icmp", Src: "203.0.113.8", Dst: "192.0.2.5", Rule: "forward"}},
	}
	for _, c := range cases {
		got, ok := parseFwLine(c.line, nil, "")
		if !ok || got != c.want {
			t.Errorf("%s: got %+v %v\nwant %+v", c.name, got, ok, c.want)
		}
	}
	if _, ok := parseFwLine("sshd[1]: Accepted password for x from 1.2.3.4", nil, ""); ok {
		t.Error("a line that isn't a firewall's was read")
	}
	pats, bad := compilePatterns([]map[string]any{
		{"id": "p1", "name": "sophos", "regex": `action="(?P<action>\w+)".*src_ip="(?P<src>[^"]+)".*dst_port="(?P<dport>\d+)"`},
		{"id": "p2", "regex": `(`},
		{"id": "p3", "regex": `x`, "enabled": false},
	})
	if len(pats) != 1 || len(bad) != 1 {
		t.Fatalf("patterns %v, bad %v", pats, bad)
	}
	e, ok := parseFwLine(`device="SFW" action="Denied" src_ip="203.0.113.1" dst_port="25"`, pats, "")
	if !ok || !e.Block || e.Src != "203.0.113.1" || e.DPort != 25 || e.Rule != "sophos" {
		t.Errorf("a pattern: %+v %v", e, ok)
	}
}

// ---- a fake machine: commands answered from fixtures, each one kept

type fakeCmds struct {
	mu    sync.Mutex
	ran   []string // "name args… <<stdin"
	reply map[string]string
	fail  map[string]bool
}

func (f *fakeCmds) install(t *testing.T) {
	oldExec, oldLook, oldTimer := fwExec, fwLookPath, fwStartTimer
	fwExec = func(_ context.Context, stdin, name string, args ...string) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		k := strings.Join(append([]string{name}, args...), " ")
		line := k
		if stdin != "" {
			line += " <<" + stdin
		}
		f.ran = append(f.ran, line)
		if f.fail[k] {
			return "", io.ErrUnexpectedEOF
		}
		return f.reply[k], nil
	}
	fwLookPath = func(name string) bool { _, ok := f.reply["have "+name]; return ok }
	fwStartTimer = func(fwEnv) error { return nil }
	t.Cleanup(func() { fwExec, fwLookPath, fwStartTimer = oldExec, oldLook, oldTimer })
}

func (f *fakeCmds) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.ran
	f.ran = nil
	return out
}

const nftJSON = `{"nftables": [{"metainfo": {"version": "1.0.9"}},
 {"table": {"family": "inet", "name": "filter", "handle": 1}},
 {"chain": {"family": "inet", "table": "filter", "name": "input", "handle": 1, "type": "filter", "hook": "input", "prio": 0, "policy": "drop"}},
 {"rule": {"family": "inet", "table": "filter", "chain": "input", "handle": 4, "expr": [{"match": {"op": "in", "left": {"ct": {"key": "state"}}, "right": ["established", "related"]}}, {"accept": null}]}},
 {"rule": {"family": "inet", "table": "filter", "chain": "input", "handle": 5, "expr": [{"match": {"op": "==", "left": {"meta": {"key": "iifname"}}, "right": "lo"}}, {"accept": null}]}},
 {"rule": {"family": "inet", "table": "filter", "chain": "input", "handle": 6, "comment": "ssh", "expr": [{"match": {"op": "==", "left": {"payload": {"protocol": "tcp", "field": "dport"}}, "right": 22}}, {"counter": {"packets": 12, "bytes": 720}}, {"accept": null}]}},
 {"rule": {"family": "inet", "table": "filter", "chain": "input", "handle": 7, "expr": [{"match": {"op": "==", "left": {"payload": {"protocol": "ip", "field": "saddr"}}, "right": {"prefix": {"addr": "203.0.113.0", "len": 24}}}}, {"match": {"op": "==", "left": {"payload": {"protocol": "tcp", "field": "dport"}}, "right": {"set": [80, 443, {"range": [8000, 8100]}]}}}, {"counter": {"packets": 3, "bytes": 180}}, {"drop": null}]}}
]}`

const nftText = `table inet filter { # handle 1
	chain input { # handle 1
		type filter hook input priority filter; policy drop;
		ct state { established, related } accept # handle 4
		iifname "lo" accept # handle 5
		tcp dport 22 counter packets 12 bytes 720 accept comment "ssh" # handle 6
		ip saddr 203.0.113.0/24 tcp dport { 80, 443, 8000-8100 } counter packets 3 bytes 180 drop # handle 7
	}
}
`

func TestFirewallNftables(t *testing.T) {
	rules, err := parseNft(nftJSON, nftText)
	if err != nil || len(rules) != 4 {
		t.Fatalf("%v %v", rules, err)
	}
	ssh, web := rules[2], rules[3]
	if ssh.ID != "inet/filter/input/6" || ssh.DPort != "22" || ssh.Proto != "tcp" || ssh.Hits != 12 || ssh.Comment != "ssh" || !ssh.Editable || ssh.Action != "accept" ||
		ssh.Raw != `tcp dport 22 counter packets 12 bytes 720 accept comment "ssh"` || ssh.Pos != 3 {
		t.Errorf("ssh: %+v", ssh)
	}
	if web.Src != "203.0.113.0/24" || web.DPort != "80,443,8000-8100" || web.Action != "drop" || !web.Editable {
		t.Errorf("web: %+v", web)
	}
	if rules[0].Editable || rules[0].Action != "accept" {
		t.Errorf("ct state: %+v", rules[0])
	}
	if s := nftStatement(fwRule{Chain: "input", Action: "drop", Proto: "tcp", Src: "198.51.100.0/24", DPort: "22,80", Iface: "eth0", Comment: "no"}); s !=
		`iifname "eth0" ip saddr 198.51.100.0/24 tcp dport { 22, 80 } counter drop comment "no"` {
		t.Errorf("statement: %s", s)
	}

	f := &fakeCmds{reply: map[string]string{"have nft": "", "nft -j list ruleset": nftJSON, "nft -a list ruleset": nftText,
		"nft list table inet filter": "table inet filter {…}", "nft -j list chains": `{"nftables": [{"chain": {"family": "inet", "table": "filter", "name": "input"}}]}`}}
	f.install(t)
	state := t.TempDir()
	env := fwEnv(func(k string) string {
		return map[string]string{"UNIDASH_STATE": state, "UNIDASH_ROLE": "agent", "UNIDASH_SERVERS": "http://192.0.2.50:8080", "SETTING_BACKEND": "nftables",
			"ARG_CHAIN": "input", "ARG_ACTION": "drop", "ARG_PROTO": "tcp", "ARG_DPORT": "23", "ARG_POSITION": "top", "ARG_ID": "inet/filter/input/6", "ARG_TO": "down"}[k]
	})
	b, _ := newFwBackend(env)
	out, err := fwChange("add")(t.Context(), b, env)
	if err != nil {
		t.Fatal(err)
	}
	ran := f.took()
	if !slices.Contains(ran, "nft -f - <<insert rule inet filter input tcp dport 23 counter drop\n") {
		t.Errorf("add ran %q", ran)
	}
	p := fwReadPending(state)
	if p == nil || p.Undo.Snapshot != "flush table inet filter\ntable inet filter {…}" || !strings.Contains(out, "Confirm it within 1m0s") {
		t.Fatalf("pending %+v, %s", p, out)
	}
	if _, err := fwChange("move")(t.Context(), b, env); err == nil || !strings.Contains(err.Error(), "waiting to be confirmed") {
		t.Errorf("a second change while one waits: %v", err)
	}
	if msg, err := fwConfirm(t.Context(), b, env); err != nil || !strings.Contains(msg, "Confirmed") || fwReadPending(state) != nil {
		t.Errorf("confirm: %s %v", msg, err)
	}
	// move it down: deleted and inserted again before the rule after the next, in one transaction
	if _, err := fwChange("move")(t.Context(), b, env); err != nil {
		t.Fatal(err)
	}
	if ran := f.took(); !slices.Contains(ran, "nft -f - <<delete rule inet filter input handle 6\nadd rule inet filter input "+ssh.Raw+"\n") {
		t.Errorf("move ran %q", ran)
	}
	// not confirmed: rolled back from the snapshot once due
	p = fwReadPending(state)
	p.Deadline = time.Now().Add(-time.Minute).UnixMilli()
	bs, _ := json.Marshal(p)
	os.WriteFile(fwPendingFile(state), bs, 0o600)
	fwRollbackDue(t.Context(), b, env, 0)
	if ran := f.took(); !slices.Contains(ran, "nft -f - <<flush table inet filter\ntable inet filter {…}") || fwReadPending(state) != nil {
		t.Errorf("rollback ran %q", ran)
	}
	// disable keeps it, and enable puts it back where it was
	envD := func(k string) string {
		if k == "ARG_ID" {
			return "inet/filter/input/6"
		}
		return env(k)
	}
	if _, err := fwChange("disable")(t.Context(), b, envD); err != nil {
		t.Fatal(err)
	}
	fwConfirm(t.Context(), b, env)
	off := fwDisabled(state, "nftables")
	if len(off) != 1 || off[0].Enabled || !strings.HasPrefix(off[0].ID, "off-") {
		t.Fatalf("disabled: %+v", off)
	}
	f.took()
	if _, err := fwChange("enable")(t.Context(), b, func(k string) string {
		if k == "ARG_ID" {
			return off[0].ID
		}
		return env(k)
	}); err != nil {
		t.Fatal(err)
	}
	if ran := f.took(); !slices.Contains(ran, "nft -f - <<insert rule inet filter input position 6 "+ssh.Raw+"\n") {
		t.Errorf("enable ran %q", ran)
	}
	fwRollbackNow(t.Context(), b, env) // undone: the rule is disabled again, as it was
	if off := fwDisabled(state, "nftables"); len(off) != 1 {
		t.Errorf("after rolling back an enable: %+v", off)
	}
}

func TestFirewallProtection(t *testing.T) {
	env := fwEnv(func(k string) string {
		return map[string]string{"UNIDASH_ROLE": "agent", "UNIDASH_SERVERS": "https://192.0.2.50:8443,http://127.0.0.1:9", "SETTING_PROTECT": "22"}[k]
	})
	lives := fwLifelines(env, &netfilter{})
	if len(lives) != 2 || lives[0].Port != 8443 || lives[0].Addr.String() != "192.0.2.50/32" || lives[1].Port != 22 {
		t.Fatalf("lifelines %+v", lives)
	}
	rules, _ := parseNft(nftJSON, nftText)
	protect(rules, lives)
	if !rules[0].Protected || !rules[1].Protected || !rules[2].Protected || rules[3].Protected {
		t.Errorf("protected: %v %v %v %v", rules[0].Protected, rules[1].Protected, rules[2].Protected, rules[3].Protected)
	}
	for _, c := range []struct {
		op   fwOp
		safe bool
	}{
		{fwOp{Op: "delete", ID: rules[0].ID}, false},
		{fwOp{Op: "delete", ID: rules[0].ID, Force: true}, true},
		{fwOp{Op: "delete", ID: rules[3].ID}, true},
		{fwOp{Op: "add", Rule: fwRule{Chain: "input", Action: "drop", Proto: "tcp", Src: "192.0.2.50"}}, false},  // the server's replies
		{fwOp{Op: "add", Rule: fwRule{Chain: "input", Action: "drop", Proto: "tcp", Src: "198.51.100.1"}}, true}, // someone else
		{fwOp{Op: "add", Rule: fwRule{Chain: "input", Action: "drop"}}, false},                                   // everything
		{fwOp{Op: "add", Rule: fwRule{Chain: "input", Action: "drop", Proto: "tcp", DPort: "22"}}, false},        // the protect setting's port
		{fwOp{Op: "add", Rule: fwRule{Chain: "input", Action: "drop", Proto: "tcp", DPort: "3389"}}, true},
		{fwOp{Op: "add", Rule: fwRule{Chain: "input", Action: "drop", Proto: "udp"}}, true},
		{fwOp{Op: "add", Rule: fwRule{Chain: "output", Action: "reject", Proto: "tcp", Dst: "192.0.2.0/24"}}, false},
		{fwOp{Op: "add", Rule: fwRule{Chain: "forward", Action: "drop"}}, true},
		{fwOp{Op: "add", Rule: fwRule{Chain: "input", Action: "accept"}}, true},
	} {
		if err := guard(c.op, rules, lives); (err == nil) != c.safe {
			t.Errorf("%+v: %v", c.op, err)
		}
	}
	// on the server: its own port, anyone reaching it
	srv := fwLifelines(func(k string) string {
		return map[string]string{"UNIDASH_ROLE": "server", "UNIDASH_URL": "http://127.0.0.1:8080"}[k]
	}, &netfilter{})
	if err := guard(fwOp{Op: "add", Rule: fwRule{Chain: "input", Action: "drop", Proto: "tcp", DPort: "8000-9000"}}, nil, srv); err == nil {
		t.Error("blocking the server's own port")
	}
	if err := guard(fwOp{Op: "add", Rule: fwRule{Chain: "input", Action: "drop", Proto: "tcp", Src: "203.0.113.9"}}, nil, srv); err != nil {
		t.Errorf("blocking one address on the server: %v", err)
	}
	bad := []fwRule{{Chain: "in put", Action: "drop"}, {Chain: "input", Action: "jump x"}, {Chain: "input", Action: "drop", DPort: "22"},
		{Chain: "input", Action: "drop", Proto: "tcp", DPort: "70000"}, {Chain: "input", Action: "drop", Src: "1.2.3.4; reboot"},
		{Chain: "input", Action: "drop", Comment: `a" ; flush ruleset`}, {Chain: "input", Action: "drop", Src: "10.0.0.1", Dst: "::1"}, {Chain: "input", Action: "drop", Iface: "eth0 x"}}
	for _, r := range bad {
		if r.check() == nil {
			t.Errorf("%+v passed its check", r)
		}
	}
}

const iptSave = `# Generated by iptables-save
*filter
:INPUT DROP [0:0]
:FORWARD DROP [0:0]
:OUTPUT ACCEPT [0:0]
[100:5000] -A INPUT -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
[7:420] -A INPUT -p tcp -m tcp --dport 22 -m comment --comment "ssh in" -j ACCEPT
[2:120] -A INPUT -s 203.0.113.0/24 -p tcp -m multiport --dports 80,443 -j DROP
COMMIT
`

func TestFirewallIptables(t *testing.T) {
	rules := parseIptables(iptSave, "4")
	if len(rules) != 3 || rules[0].Editable || rules[1].Comment != "ssh in" || rules[1].DPort != "22" || !rules[1].Editable || rules[1].Hits != 7 ||
		rules[2].DPort != "80,443" || rules[2].Src != "203.0.113.0/24" || rules[2].ID != "4/filter/INPUT/3" || rules[1].Raw != `-p tcp -m tcp --dport 22 -m comment --comment "ssh in" -j ACCEPT` {
		t.Fatalf("%+v", rules)
	}
	f := &fakeCmds{reply: map[string]string{"have iptables-save": "", "iptables-save": iptSave, "iptables-save -c": iptSave, "iptables-save -c -t filter": iptSave}}
	f.install(t)
	state := t.TempDir()
	env := fwEnv(func(k string) string {
		return map[string]string{"UNIDASH_STATE": state, "SETTING_BACKEND": "linux", "ARG_ID": "4/filter/INPUT/3", "ARG_TO": "up"}[k]
	})
	b, _ := newFwBackend(env)
	if _, err := fwChange("move")(t.Context(), b, env); err != nil {
		t.Fatal(err)
	}
	ran := f.took()
	if !slices.Equal(ran[len(ran)-2:], []string{"iptables -w -t filter -D INPUT 3", "iptables -w -t filter -I INPUT 2 -s 203.0.113.0/24 -p tcp -m multiport --dports 80,443 -j DROP"}) {
		t.Errorf("move ran %q", ran)
	}
	fwRollbackNow(t.Context(), b, env)
	if ran := f.took(); !slices.Equal(ran, []string{"iptables-restore -w -c <<" + iptSave}) {
		t.Errorf("rollback ran %q", ran)
	}
	if a := iptRuleArgs(fwRule{Chain: "OUTPUT", Action: "reject", Proto: "udp", Dst: "198.51.100.1", DPort: "1000-2000", Iface: "eth0", Comment: "x y"}); strings.Join(a, "|") !=
		"-p|udp|-d|198.51.100.1|-o|eth0|-m|udp|--dport|1000:2000|-m|comment|--comment|x y|-j|REJECT" {
		t.Errorf("args %q", a)
	}
}

const ufwStatus = `Status: active

     To                         Action      From
     --                         ------      ----
[ 1] 22/tcp                     ALLOW IN    Anywhere                   # ssh
[ 2] 80,443/tcp                 ALLOW IN    203.0.113.0/24
[ 3] OpenSSH                    ALLOW IN    Anywhere
[ 4] Anywhere on eth1           DENY IN     198.51.100.7
[ 5] 22/tcp (v6)                ALLOW IN    Anywhere (v6)              # ssh
`

func TestFirewallUfw(t *testing.T) {
	rules := parseUfw(ufwStatus)
	if len(rules) != 5 || rules[0].DPort != "22" || rules[0].Proto != "tcp" || rules[0].Comment != "ssh" || !rules[0].Editable || rules[1].Src != "203.0.113.0/24" ||
		rules[1].DPort != "80,443" || rules[2].Editable || rules[3].Iface != "eth1" || rules[3].Action != "drop" || rules[3].Src != "198.51.100.7" || rules[4].Editable {
		t.Fatalf("%+v", rules)
	}
	f := &fakeCmds{reply: map[string]string{"have ufw": "", "ufw status": ufwStatus, "ufw status numbered": ufwStatus}}
	f.install(t)
	state := t.TempDir()
	env := fwEnv(func(k string) string {
		return map[string]string{"UNIDASH_STATE": state, "ARG_ID": "4"}[k]
	})
	b, _ := newFwBackend(env)
	if _, err := fwChange("delete")(t.Context(), b, env); err != nil {
		t.Fatal(err)
	}
	if ran := f.took(); ran[len(ran)-1] != "ufw --force delete 4" {
		t.Errorf("delete ran %q", ran)
	}
	if _, err := fwRollbackNow(t.Context(), b, env); err != nil {
		t.Fatal(err)
	}
	if ran := f.took(); !slices.Equal(ran, []string{"ufw insert 4 deny in on eth1 from 198.51.100.7 to any"}) {
		t.Errorf("rollback ran %q", ran)
	}
	if _, err := fwChange("delete")(t.Context(), b, func(k string) string {
		if k == "ARG_ID" {
			return "3"
		}
		return env(k)
	}); err == nil {
		t.Error("deleted an application profile's rule it couldn't make again")
	}
}

// TestFirewallWatch: events in, a message out with where they came from, by port, and the records written.
func TestFirewallWatch(t *testing.T) {
	var mu sync.Mutex
	records := map[string][]map[string]any{"drafts": {{"id": "d1", "op": "add", "chain": "input", "action": "drop", "proto": "tcp", "src": "198.51.100.0/24"}}}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/api/places":
			var in struct{ IPs []string }
			json.NewDecoder(r.Body).Decode(&in)
			out := map[string]Place{}
			for _, ip := range in.IPs {
				if strings.HasPrefix(ip, "203.") {
					out[ip] = Place{Country: "IT", City: "Milan", Lat: 45.46, Lon: 9.19, Known: true}
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"places": out, "ready": true})
		case strings.HasPrefix(r.URL.Path, "/api/feeds/self/firewall/records/"):
			table := strings.TrimPrefix(r.URL.Path, "/api/feeds/self/firewall/records/")
			if r.Method == "GET" {
				json.NewEncoder(w).Encode(map[string]any{"rows": records[table]})
				return
			}
			var in struct{ Upsert []map[string]any }
			json.NewDecoder(r.Body).Decode(&in)
			for _, u := range in.Upsert {
				i := slices.IndexFunc(records[table], func(x map[string]any) bool { return x["id"] == u["id"] && table == "drafts" })
				if i >= 0 {
					for k, v := range u {
						records[table][i][k] = v
					}
				} else {
					records[table] = append(records[table], u)
				}
			}
			w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	f := &fakeCmds{reply: map[string]string{"have nft": "", "nft -j list ruleset": nftJSON, "nft -a list ruleset": nftText}}
	f.install(t)
	old := fwProcNetDev
	fwProcNetDev = filepath.Join(t.TempDir(), "dev")
	defer func() { fwProcNetDev = old }()
	os.WriteFile(fwProcNetDev, []byte("Inter-|\n face |bytes\n  eth0: 1000 10 0 0 0 0 0 0 2000 20 0 0 0 0 0 0\n    lo: 5 1 0 0 0 0 0 0 5 1 0 0 0 0 0 0\n"), 0o644)
	env := fwEnv(func(k string) string {
		return map[string]string{"UNIDASH_URL": api.URL, "UNIDASH_TOKEN": "t", "SETTING_BACKEND": "nftables", "SETTING_CONNTRACK": "no", "UNIDASH_ROLE": "agent",
			"UNIDASH_SERVERS": "http://192.0.2.50:8080"}[k]
	})
	b, _ := newFwBackend(env)
	var out bytes.Buffer
	w := newFwWatch(b, env, &out)
	for _, e := range []fwEvent{
		{Block: true, Proto: "tcp", Src: "203.0.113.9", Dst: "10.0.0.2", DPort: 22},
		{Block: true, Proto: "tcp", Src: "203.0.113.9", Dst: "10.0.0.2", DPort: 22},
		{Proto: "tcp", Src: "10.0.0.2", Dst: "203.0.113.10", DPort: 443},
		{Block: true, Proto: "udp", Src: "192.168.1.5", Dst: "10.0.0.2", DPort: 53},
	} {
		w.add(e)
	}
	ctx := t.Context()
	w.readRules(ctx)
	w.syncDrafts(ctx)
	p, _ := b.poll(ctx)
	w.print(ctx, p, nil)
	var msg map[string]any
	if err := json.Unmarshal(out.Bytes(), &msg); err != nil {
		t.Fatal(err)
	}
	if msg["passed"] != 1.0 || msg["blocked"] != 3.0 || msg["places_ready"] != true {
		t.Errorf("counts: %v", msg)
	}
	flows, _ := msg["flows"].([]any)
	if len(flows) != 2 {
		t.Fatalf("flows: %v", flows)
	}
	f0 := flows[0].(map[string]any)
	if f0["port"] != 22.0 || f0["blocked"] != 2.0 || f0["label"] != "Milan, IT" || f0["lat"] != 45.46 {
		t.Errorf("first flow: %v", f0)
	}
	src := msg["sources"].([]any)[0].(map[string]any)
	if src["ip"] != "203.0.113.9" || src["blocked"] != 2.0 {
		t.Errorf("top source: %v", src)
	}
	if ifs := msg["ifaces"].([]any); len(ifs) != 1 || ifs[0].(map[string]any)["name"] != "eth0" {
		t.Errorf("interfaces: %v", ifs)
	}
	if ev := msg["events"].([]any); len(ev) != 4 || ev[0].(map[string]any)["verdict"] != "blocked" || ev[1].(map[string]any)["place"] != "Milan, IT" {
		t.Errorf("events: %v", ev)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(records["rules"]) != 4 || records["rules"][2]["hits"] != 12.0 || records["rules"][0]["protected"] != true {
		t.Errorf("rules records: %v", records["rules"])
	}
	if d := records["drafts"][0]; d["diff"] != "+ drop tcp from 198.51.100.0/24 in input (at the end of input)" || d["problem"] != "" {
		t.Errorf("draft: %v", d)
	}
}

// ---- remote backends, against fakes of their APIs

type fwFakeAPI struct {
	mu    sync.Mutex
	calls []string
	h     func(w http.ResponseWriter, r *http.Request, body map[string]any)
}

func (f *fwFakeAPI) start(t *testing.T) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		b, _ := json.Marshal(body)
		f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI()+" "+string(b))
		f.mu.Unlock()
		f.h(w, r, body)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func (f *fwFakeAPI) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func TestFirewallOPNsense(t *testing.T) {
	f := &fwFakeAPI{h: func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		if u, p, _ := r.BasicAuth(); u != "k" || p != "s" {
			w.WriteHeader(401)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/firewall/filter/search_rule"):
			w.Write([]byte(`{"rows": [{"uuid": "u2", "enabled": "1", "sequence": "20", "action": "Block", "interface": "wan", "direction": "in", "protocol": "TCP", "source_net": "any", "destination_net": "any", "destination_port": "23", "description": "telnet"},
				{"uuid": "u1", "enabled": "1", "sequence": "10", "action": "Pass", "interface": "wan", "direction": "in", "protocol": "TCP", "source_net": "any", "destination_net": "any", "destination_port": "443", "description": "web"}]}`))
		case r.URL.Path == "/api/firewall/filter/savepoint":
			w.Write([]byte(`{"revision": "1700000000.5"}`))
		case r.URL.Path == "/api/firewall/filter/add_rule":
			w.Write([]byte(`{"result": "saved", "uuid": "u3"}`))
		case r.URL.Path == "/api/diagnostics/firewall/log":
			w.Write([]byte(`[{"__timestamp__": "2026-12-16T10:00:01+00:00", "__digest__": "a", "action": "block", "dir": "in", "interface": "igb0", "src": "203.0.113.1", "dst": "192.0.2.1", "srcport": "999", "dstport": "23", "protoname": "tcp", "label": "Default deny"}]`))
		case r.URL.Path == "/api/diagnostics/traffic/interface":
			w.Write([]byte(`{"interfaces": {"wan": {"name": "WAN", "bytes received": "100", "bytes transmitted": "200"}}}`))
		default:
			w.Write([]byte(`{"status": "ok"}`))
		}
	}}
	base := f.start(t)
	state := t.TempDir()
	env := fwEnv(func(k string) string {
		return map[string]string{"SETTING_BACKEND": "opnsense", "SETTING_HOST": base, "SETTING_KEY": "k", "SETTING_SECRET": "s", "UNIDASH_STATE": state,
			"ARG_CHAIN": "wan", "ARG_ACTION": "drop", "ARG_PROTO": "tcp", "ARG_DPORT": "3389", "SETTING_CONFIRM": "120"}[k]
	})
	b, err := newFwBackend(env)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := b.rules(t.Context())
	if err != nil || len(rules) != 2 || rules[0].ID != "u1" || rules[0].Action != "accept" || rules[1].DPort != "23" || rules[1].Action != "drop" {
		t.Fatalf("%+v %v", rules, err)
	}
	f.took()
	if _, err := fwChange("add")(t.Context(), b, env); err != nil {
		t.Fatal(err)
	}
	calls := f.took()
	want := []string{"POST /api/firewall/filter/savepoint", "POST /api/firewall/filter/add_rule", "POST /api/firewall/filter/apply/1700000000.5"}
	var got []string
	for _, c := range calls {
		if strings.HasPrefix(c, "POST") {
			got = append(got, strings.SplitN(c, " ", 3)[0]+" "+strings.SplitN(c, " ", 3)[1])
		}
	}
	if !slices.Equal(got, want) || !strings.Contains(calls[len(calls)-2], `"destination_port":"3389"`) {
		t.Errorf("add made %q", calls)
	}
	if p := fwReadPending(state); p == nil || time.Until(time.UnixMilli(p.Deadline)) > 56*time.Second {
		t.Errorf("OPNsense rolls back after 60 seconds: the deadline is before that: %+v", p)
	}
	fwConfirm(t.Context(), b, env)
	if c := f.took(); len(c) != 1 || !strings.HasPrefix(c[0], "POST /api/firewall/filter/cancel_rollback/1700000000.5") {
		t.Errorf("confirm made %q", c)
	}
	b.poll(t.Context()) // the first poll takes the log as it is
	p, _ := b.poll(t.Context())
	if len(p.Events) != 0 || p.Ifaces["WAN"] != [2]uint64{100, 200} {
		t.Errorf("poll: %+v", p)
	}
}

func TestFirewallMikroTik(t *testing.T) {
	f := &fwFakeAPI{h: func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/rest/ip/firewall/filter":
			w.Write([]byte(`[{".id": "*1", "chain": "input", "action": "accept", "connection-state": "established,related", "disabled": "false", "packets": "50", "bytes": "5000"},
				{".id": "*2", "chain": "input", "action": "drop", "protocol": "tcp", "dst-port": "23", "disabled": "false", "packets": "3", "bytes": "180", "comment": "telnet"},
				{".id": "*3", "chain": "input", "action": "drop", "in-interface": "ether1", "disabled": "false"}]`))
		case r.Method == "GET":
			w.WriteHeader(404)
		case r.Method == "PUT":
			w.Write([]byte(`{".id": "*9"}`))
		default:
			w.Write([]byte(`[]`))
		}
	}}
	base := f.start(t)
	state := t.TempDir()
	env := fwEnv(func(k string) string {
		return map[string]string{"SETTING_BACKEND": "mikrotik", "SETTING_HOST": base, "SETTING_PASSWORD": "pw", "UNIDASH_STATE": state, "ARG_ID": "*2", "ARG_TO": "bottom"}[k]
	})
	b, _ := newFwBackend(env)
	rules, err := b.rules(t.Context())
	if err != nil || len(rules) != 3 || rules[0].Editable || !rules[1].Editable || rules[1].Hits != 3 || rules[1].DPort != "23" {
		t.Fatalf("%+v %v", rules, err)
	}
	if _, err := fwChange("delete")(t.Context(), b, env); err != nil {
		t.Fatal(err)
	}
	if c := f.took(); c[len(c)-1] != "DELETE /rest/ip/firewall/filter/%2A2 null" {
		t.Errorf("delete made %q", c)
	}
	fwRollbackNow(t.Context(), b, env)
	if c := f.took(); len(c) != 1 || c[0] != `PUT /rest/ip/firewall/filter {"action":"drop","chain":"input","comment":"telnet","dst-port":"23","place-before":"*3","protocol":"tcp"}` {
		t.Errorf("undo made %q", c)
	}
	if _, err := fwChange("move")(t.Context(), b, env); err != nil {
		t.Fatal(err)
	}
	if c := f.took(); c[len(c)-1] != `POST /rest/ip/firewall/filter/move {"numbers":"*2"}` {
		t.Errorf("move made %q", c)
	}
	fwRollbackNow(t.Context(), b, env)
	if c := f.took(); c[0] != `POST /rest/ip/firewall/filter/move {"destination":"*3","numbers":"*2"}` {
		t.Errorf("move back made %q", c)
	}
	// the established rule keeps UniDash's way in: deleting it is refused
	if _, err := fwChange("delete")(t.Context(), b, func(k string) string {
		if k == "ARG_ID" {
			return "*1"
		}
		return env(k)
	}); err == nil || !strings.Contains(err.Error(), "protected") {
		t.Errorf("deleting the established rule: %v", err)
	}
}

func TestFirewallOpenWrt(t *testing.T) {
	f := &fwFakeAPI{h: func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		params, _ := body["params"].([]any)
		obj, method := fwStr(params[1]), fwStr(params[2])
		res := []any{0}
		switch obj + "." + method {
		case "session.login":
			res = append(res, map[string]any{"ubus_rpc_session": "sid1"})
		case "uci.get":
			res = append(res, map[string]any{"values": map[string]any{
				"defaults": map[string]any{".type": "defaults", ".name": "cfg01", ".index": 0},
				"r1":       map[string]any{".type": "rule", ".name": "r1", ".index": 1, "name": "Allow-SSH", "src": "wan", "proto": "tcp", "dest_port": "22", "target": "ACCEPT"},
				"r2":       map[string]any{".type": "rule", ".name": "r2", ".index": 2, "name": "Allow-ICMP", "src": "wan", "proto": "icmp", "icmp_type": []any{"echo-request"}, "target": "ACCEPT"},
			}})
		case "uci.add":
			res = append(res, map[string]any{"section": "cfg99"})
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": res})
	}}
	base := f.start(t)
	state := t.TempDir()
	env := fwEnv(func(k string) string {
		return map[string]string{"SETTING_BACKEND": "openwrt", "SETTING_HOST": base, "SETTING_PASSWORD": "pw", "UNIDASH_STATE": state, "SETTING_CONFIRM": "30",
			"ARG_CHAIN": "wan-input", "ARG_ACTION": "drop", "ARG_PROTO": "udp", "ARG_DPORT": "161", "ARG_POSITION": "top"}[k]
	})
	b, _ := newFwBackend(env)
	rules, err := b.rules(t.Context())
	if err != nil || len(rules) != 2 || rules[0].Chain != "wan-input" || rules[0].DPort != "22" || !rules[0].Editable || rules[1].Editable {
		t.Fatalf("%+v %v", rules, err)
	}
	f.took()
	if _, err := fwChange("add")(t.Context(), b, env); err != nil {
		t.Fatal(err)
	}
	var methods []string
	for _, c := range f.took() {
		var body struct{ Params []any }
		json.Unmarshal([]byte(strings.SplitN(c, " ", 3)[2]), &body)
		methods = append(methods, fwStr(body.Params[1])+"."+fwStr(body.Params[2]))
		if fwStr(body.Params[2]) == "apply" && !strings.Contains(c, `"rollback":true,"timeout":30`) {
			t.Errorf("apply: %s", c)
		}
		if fwStr(body.Params[2]) == "order" && !strings.Contains(c, `"sections":["cfg01","cfg99","r1","r2"]`) {
			t.Errorf("order: %s", c)
		}
	}
	if !slices.Equal(methods[len(methods)-4:], []string{"uci.add", "uci.get", "uci.order", "uci.apply"}) {
		t.Errorf("calls: %q", methods)
	}
	fwConfirm(t.Context(), b, env)
	if c := f.took(); len(c) != 1 || !strings.Contains(c[0], `"sid1","uci","confirm"`) {
		t.Errorf("confirm: %q", c)
	}
}

func TestFirewallPfSense(t *testing.T) {
	f := &fwFakeAPI{h: func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		if r.Header.Get("X-API-Key") != "k" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/v2/firewall/rules":
			w.Write([]byte(`{"data": [{"id": 0, "type": "block", "interface": ["wan"], "protocol": "tcp", "source": "any", "destination": "any", "destination_port": "23", "descr": "telnet", "disabled": false}]}`))
		case "/api/v2/status/logs/firewall":
			w.Write([]byte(`{"data": [{"text": "Dec 16 10:00:00 fw filterlog[1]: 5,,,1000000103,igb0,match,block,in,4,0x0,,64,0,0,DF,6,tcp,60,203.0.113.5,192.0.2.10,40000,23,0,S"}]}`))
		default:
			w.Write([]byte(`{"data": []}`))
		}
	}}
	base := f.start(t)
	env := fwEnv(func(k string) string {
		return map[string]string{"SETTING_BACKEND": "pfsense", "SETTING_HOST": base, "SETTING_KEY": "k", "UNIDASH_STATE": t.TempDir(), "ARG_ID": "0"}[k]
	})
	b, _ := newFwBackend(env)
	rules, err := b.rules(t.Context())
	if err != nil || len(rules) != 1 || rules[0].Chain != "wan" || rules[0].Action != "drop" || rules[0].DPort != "23" {
		t.Fatalf("%+v %v", rules, err)
	}
	if _, err := fwChange("delete")(t.Context(), b, env); err == nil || !strings.Contains(err.Error(), "only reads") {
		t.Errorf("pfSense is read-only: %v", err)
	}
	b.poll(t.Context())
}

func TestFirewallSyslogListener(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	b, _ := newFwSyslog(func(k string) string { return map[string]string{"SETTING_LISTEN": addr}[k] })
	got := make(chan fwEvent, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go b.follow(ctx, func(e fwEvent) { got <- e })
	time.Sleep(100 * time.Millisecond)
	u, _ := net.Dial("udp", addr)
	u.Write([]byte(`<134>Dec 16 10:00:00 fw filterlog[1]: 5,,,1000000103,igb0,match,block,in,4,0x0,,64,0,0,DF,6,tcp,60,203.0.113.5,192.0.2.10,40000,3389,0,S`))
	u.Write([]byte(`<134>Dec 16 10:00:00 fw nothing to see`))
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("<4>kernel: [UFW BLOCK] IN=eth0 OUT= SRC=198.51.100.1 DST=10.0.0.1 PROTO=UDP SPT=1 DPT=161\n"))
	c.Close()
	seen := map[string]bool{}
	for range 2 {
		select {
		case e := <-got:
			seen[e.Src] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("got %v", seen)
		}
	}
	if !seen["203.0.113.5"] || !seen["198.51.100.1"] {
		t.Errorf("got %v", seen)
	}
	time.Sleep(50 * time.Millisecond)
	if err := b.problem(); err == nil || !strings.Contains(err.Error(), "1 lines matched no parser") {
		t.Errorf("unparsed: %v", err)
	}
}
