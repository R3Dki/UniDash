package unidash

// unidash receive snmptrap: SNMP traps and informs over UDP, one JSON line each. v1 and v2c traps and v2c informs
// (answered) from any community, or those in $SETTING_COMMUNITY; v3 traps of the users configured, checked and
// decrypted with their keys localized to each sender's engine.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

var (
	snmpSysUpTime = snmpOID{1, 3, 6, 1, 2, 1, 1, 3, 0}
	snmpTrapOID   = snmpOID{1, 3, 6, 1, 6, 3, 1, 1, 4, 1, 0}
)

// snmpTrapLine is a trap or inform as printed.
type snmpTrapLine struct {
	Time       string    `json:"time"`
	From       string    `json:"from"`
	Version    string    `json:"version"`
	User       string    `json:"user,omitempty"`
	Type       string    `json:"type"` // trap or inform
	TrapOID    string    `json:"trap_oid,omitempty"`
	Uptime     *uint64   `json:"uptime,omitempty"` // hundredths of a second
	Enterprise string    `json:"enterprise,omitempty"`
	Agent      string    `json:"agent,omitempty"`
	Generic    *int64    `json:"generic,omitempty"`
	Specific   *int64    `json:"specific,omitempty"`
	Vars       []snmpVal `json:"vars"`
}

type snmpTrapRcv struct {
	communities []string // taken; none takes any
	users       map[string]*snmpUser
	out         *rcvOut
	engines     map[string]snmpEngineTime // the latest boots and time of each v3 sender, against replays
}

type snmpEngineTime struct {
	boots, time int64
	at          time.Time
}

func receiveSNMPTrap(args []string) {
	fs := flag.NewFlagSet("receive snmptrap", flag.ExitOnError)
	listen := fs.String("listen", ":1162", "UDP address to listen on (port 162 needs root)")
	users := fs.String("users", "", "file of v3 users, one a line: name [MD5|SHA|SHA224|SHA256|SHA384|SHA512 password [DES|AES password]] (default the lines in $SETTING_USERS)")
	fs.Parse(args)
	t, err := newSNMPTrapRcv(os.Getenv("SETTING_COMMUNITY"), *users, &rcvOut{w: bufio.NewWriterSize(os.Stdout, 64<<10)})
	if err != nil {
		log.Fatalf("receive snmptrap: %v", err)
	}
	pc, err := net.ListenPacket("udp", *listen)
	if err != nil {
		log.Fatalf("receive snmptrap: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := t.serve(ctx, pc); err != nil {
		log.Fatalf("receive snmptrap: %v", err)
	}
}

// newSNMPTrapRcv reads the communities taken (comma-separated) and the v3 users, from a file or else $SETTING_USERS.
func newSNMPTrapRcv(communities, file string, out *rcvOut) (*snmpTrapRcv, error) {
	t := &snmpTrapRcv{users: map[string]*snmpUser{}, out: out, engines: map[string]snmpEngineTime{}}
	for _, c := range strings.Split(communities, ",") {
		if c = strings.TrimSpace(c); c != "" {
			t.communities = append(t.communities, c)
		}
	}
	text := os.Getenv("SETTING_USERS")
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		text = string(b)
	}
	for n, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if len(f) != 1 && len(f) != 3 && len(f) != 5 {
			return nil, fmt.Errorf("users, line %d: write name, then the auth protocol and password, then the privacy protocol and password", n+1)
		}
		f = append(f, "", "", "", "")
		u, err := newSNMPUser(f[0], f[1], f[2], f[3], f[4])
		if err != nil {
			return nil, fmt.Errorf("users, line %d: %v", n+1, err)
		}
		t.users[u.name] = u
	}
	return t, nil
}

// serve takes traps on pc until ctx ends, answering informs.
func (t *snmpTrapRcv) serve(ctx context.Context, pc net.PacketConn) error {
	return rcvUDP(ctx, pc, func(pkt []byte, from net.Addr) {
		if reply := t.take(pkt, rcvHost(from), time.Now()); reply != nil {
			pc.WriteTo(reply, from)
		}
	})
}

// take prints a trap or inform, and returns the answer to an inform. What it can't take, it says in the log, at
// most once a minute.
func (t *snmpTrapRcv) take(pkt []byte, from string, now time.Time) (reply []byte) {
	l, reply, err := t.read(pkt, from, now)
	if err != nil {
		rcvWarn("receive snmptrap: from %s: %v", from, err)
		return nil
	}
	t.out.line(l)
	return reply
}

func (t *snmpTrapRcv) read(pkt []byte, from string, now time.Time) (l snmpTrapLine, reply []byte, err error) {
	m, err := snmpParse(pkt)
	if err != nil {
		return l, nil, fmt.Errorf("not SNMP: %v", err)
	}
	l = snmpTrapLine{Time: now.UTC().Format(time.RFC3339Nano), From: from, Version: map[int64]string{0: "1", 1: "2c", 3: "3"}[m.version]}
	p := m.pdu
	if m.v3 != nil {
		if p, err = t.v3(m.v3, pkt, now); err != nil {
			return l, nil, err
		}
		l.User = m.v3.user
	} else if len(t.communities) > 0 && !slices.Contains(t.communities, m.community) {
		return l, nil, errors.New("a community not taken")
	}
	vars := p.vars
	switch {
	case p.tag == snmpTrapV1 && m.version == 0:
		l.Type, l.Enterprise, l.Agent = "trap", p.enterprise.String(), net.IP(p.agent).String()
		l.Generic, l.Specific, l.Uptime = &p.generic, &p.specific, &p.stamp
		l.TrapOID = append(slices.Clone(p.enterprise), 0, uint32(p.specific)).String() // RFC 3584 3.1
		if p.generic >= 0 && p.generic < 6 {
			l.TrapOID = append(snmpOID{1, 3, 6, 1, 6, 3, 1, 1, 5}, uint32(p.generic+1)).String()
		}
	case p.tag == snmpTrapV2 && m.version > 0, p.tag == snmpInform && m.version == 1:
		l.Type = map[byte]string{snmpTrapV2: "trap", snmpInform: "inform"}[p.tag]
		if len(vars) > 0 && slices.Equal(vars[0].oid, snmpSysUpTime) && vars[0].tag == snmpTimeTicks {
			up, err := berUint(vars[0].val, 32)
			if err != nil {
				return l, nil, err
			}
			l.Uptime, vars = &up, vars[1:]
		}
		if len(vars) > 0 && slices.Equal(vars[0].oid, snmpTrapOID) && vars[0].tag == berOID {
			o, err := berParseOID(vars[0].val)
			if err != nil {
				return l, nil, err
			}
			l.TrapOID, vars = o.String(), vars[1:]
		}
	case p.tag == snmpInform && m.v3 != nil:
		return l, nil, errors.New("a v3 inform: only v3 traps are taken (informs need the receiver's engine)")
	default:
		return l, nil, fmt.Errorf("a PDU that isn't a trap (0x%02x)", p.tag)
	}
	l.Vars = make([]snmpVal, 0, len(vars))
	for _, v := range vars {
		j, err := v.json()
		if err != nil {
			return l, nil, fmt.Errorf("the value of %s: %v", j.OID, err)
		}
		l.Vars = append(l.Vars, j)
	}
	if p.tag == snmpInform {
		reply = snmpCommunityMsg(m.version, m.community, &snmpPDU{tag: snmpResponse, id: p.id, vars: p.vars})
	}
	return l, reply, nil
}

// v3 opens a v3 trap: from a user configured, at its security level, in its sender's time window.
func (t *snmpTrapRcv) v3(m *snmpV3, pkt []byte, now time.Time) (snmpPDU, error) {
	u := t.users[m.user]
	switch {
	case u == nil:
		return snmpPDU{}, fmt.Errorf("an unknown v3 user %q", m.user)
	case m.flags&3 != u.flags():
		return snmpPDU{}, fmt.Errorf("v3 user %q not at its security level", m.user)
	case u.auth != nil && len(m.engine) == 0:
		return snmpPDU{}, errors.New("a v3 trap without its engine id")
	}
	authKey, privKey := u.keys(m.engine)
	scoped, err := u.open(m, pkt, authKey, privKey)
	if err != nil {
		return snmpPDU{}, fmt.Errorf("v3 user %q: %v", m.user, err)
	}
	if u.auth != nil && !t.timely(m, now) {
		return snmpPDU{}, fmt.Errorf("v3 user %q: outside the sender's time window, an old trap replayed?", m.user)
	}
	p, err := snmpParseScoped(scoped)
	if err != nil && u.priv != "" {
		err = fmt.Errorf("v3 user %q: decryption error, check the privacy protocol and password", m.user)
	}
	return p, err
}

// timely checks an authenticated message isn't older than its engine's latest, and keeps it if it's newer
// (RFC 3414 3.2.7 b).
func (t *snmpTrapRcv) timely(m *snmpV3, now time.Time) bool {
	e, seen := t.engines[string(m.engine)]
	est := e.time + int64(now.Sub(e.at)/time.Second)
	if m.boots == math.MaxInt32 || seen && (m.boots < e.boots || m.boots == e.boots && m.time < est-150) {
		return false
	}
	if !seen || m.boots > e.boots || m.time > est {
		if len(t.engines) >= 10_000 { // only senders with a user's keys get here
			clear(t.engines)
		}
		t.engines[string(m.engine)] = snmpEngineTime{m.boots, m.time, now}
	}
	return true
}
