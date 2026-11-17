package unidash

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSNMPBER(t *testing.T) {
	for n, want := range map[int64]string{0: "020100", 127: "02017f", 128: "02020080", -1: "0201ff", -128: "020180", -129: "0202ff7f",
		256: "02020100", math.MaxInt32: "02047fffffff", math.MinInt64: "02088000000000000000"} {
		b := berIntTLV(berInteger, n)
		if hex.EncodeToString(b) != want {
			t.Errorf("%d: %x, want %s", n, b, want)
		}
		if got, err := berInt(b[2:]); err != nil || got != n {
			t.Errorf("%x read as %d %v", b, got, err)
		}
	}
	if b := berUintTLV(snmpCounter32, math.MaxUint32); hex.EncodeToString(b) != "410500ffffffff" {
		t.Errorf("counter32 max: %x", b)
	}
	for v, want := range map[string]uint64{"ffffffff": math.MaxUint32, "00ffffffff": math.MaxUint32, "05": 5} { // with and without the leading zero
		if got, err := berUint(hexT(v), 32); err != nil || got != want {
			t.Errorf("%s: %d %v", v, got, err)
		}
	}
	for _, v := range []string{"0100000000", "", "000000000000"} {
		if _, err := berUint(hexT(v), 32); err == nil {
			t.Errorf("%s read as 32 bits", v)
		}
	}
	for s, want := range map[string]string{"1.3.6.1.2.1.1.1.0": "2b06010201010100", "2.999.3": "883703", "1.3.6.1.4.1.4294967295": "2b06010401 8fffffff7f", "0.0": "00"} {
		o, err := parseOID(s)
		if err != nil || hex.EncodeToString(o.ber()) != strings.ReplaceAll(want, " ", "") {
			t.Errorf("%s: %x %v", s, o.ber(), err)
			continue
		}
		if back, err := berParseOID(o.ber()); err != nil || back.String() != s {
			t.Errorf("%s came back as %s %v", s, back, err)
		}
	}
	for _, s := range []string{"1", "3.1", "1.40", "1.3.x", "", "1.3.6.4294967296"} {
		if _, err := parseOID(s); err == nil {
			t.Errorf("OID %q taken", s)
		}
	}
	for _, v := range []string{"", "2b8f", "2b8080808080808001", strings.Repeat("01", 129)} {
		if _, err := berParseOID(hexT(v)); err == nil {
			t.Errorf("OID bytes %s taken", v)
		}
	}
	for _, b := range []string{"04", "0402aa", "048400000001aa", "0480aa", "1f0100", "04830000"} {
		if _, _, _, err := berNext(hexT(b)); err == nil {
			t.Errorf("TLV %s taken", b)
		}
	}
	if b := berAppend(nil, berOctets, make([]byte, 300)); hex.EncodeToString(b[:4]) != "0482012c" {
		t.Errorf("a long length: %x", b[:4])
	}
	// A v2c GET of sysDescr.0 with request id 1, byte for byte.
	o, _ := parseOID("1.3.6.1.2.1.1.1.0")
	msg := snmpCommunityMsg(1, "public", &snmpPDU{tag: snmpGet, id: 1, vars: []snmpVar{{oid: o, tag: berNull}}})
	if want := "302602010104067075626c6963a019020101020100020100300e300c06082b060102010101000500"; hex.EncodeToString(msg) != want {
		t.Errorf("GET:\n%x\nwant\n%s", msg, want)
	}
	m, err := snmpParse(msg)
	if err != nil || m.version != 1 || m.community != "public" || m.pdu.tag != snmpGet || m.pdu.id != 1 || m.pdu.vars[0].oid.String() != o.String() {
		t.Errorf("read back: %+v %v", m, err)
	}
	if _, err := snmpParse(append(bytes.Clone(msg), 0)); err == nil {
		t.Error("a byte past the message taken")
	}
}

// TestSNMPKeys: keys from passwords and localized to an engine, by RFC 3414 A.3's samples (MD5 and SHA-1) and, for
// RFC 7860's SHA-2, the same computation done apart (Python's hashlib).
func TestSNMPKeys(t *testing.T) {
	engine := hexT("000000000000000000000002")
	for proto, want := range map[string][2]string{
		"MD5": {"9faf3283884e92834ebc9847d8edd963", "526f5eed9fcce26f8964c2930787d82b"},
		"SHA": {"9fb5cc0381497b3793528939ff788d5d79145211", "6695febc9288e36282235fc7151f128497b38f3f"},
		"SHA224": {"282a5867ee9aac639ad59df9572c7d3ac0fbc13a905b6df07dbbf00b",
			"0bd8827c6e29f8065e08e09237f177e410f69b90e1782be682075674"},
		"SHA256": {"ab51014d1e077f6017df2b12bee5f5aa72993177e9bb569c4dff5a4ca0b4afac",
			"8982e0e549e866db361a6b625d84cccc11162d453ee8ce3a6445c2d6776f0f8b"},
		"SHA384": {"e06eccdf2c68a06ed034723c9c26e0db3b669e1e2efed49150b55377a2e98f383c86fb836857444654b287c93f51ff64",
			"3b298f16164a11184279d5432bf169e2d2a48307de02b3d3f7e2b4f36eb6f0455a53689a3937eea07319a633d2ccba78"},
		"SHA512": {"7e4396de5aadc77be853819b98c9406265b3a9c37cc3176569847a4e4f6fba63dd3a73d04924d31a63f95a601f9385af6be4ed1b37f87d040f7c6ed6f8d38a91",
			"22a5a36cedfcc085807a128d7bc6c2382167ad6c0dbc5fdff856740f3d84c099ad1ea87a8db096714d9788bd544047c9021e4229ce27e4c0a69250adfcffbb0b"},
	} {
		u, err := newSNMPUser("u", proto, "maplesyrup", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if ku := hex.EncodeToString(u.authKu); ku != want[0] {
			t.Errorf("%s Ku: %s, want %s", proto, ku, want[0])
		}
		if kul, _ := u.keys(engine); hex.EncodeToString(kul) != want[1] {
			t.Errorf("%s Kul: %x, want %s", proto, kul, want[1])
		}
	}
	if u, err := newSNMPUser("u", "sha-1", "maplesyrup", "aes128", "maplesyrup"); err != nil || u.flags() != 3 || u.auth.size != 12 || u.priv != "AES" {
		t.Errorf("SHA-1 and AES-128 by other names: %+v %v", u, err)
	}
	for _, args := range [][4]string{{"SHA", "short", "", ""}, {"SHA", "maplesyrup", "AES", "short"}, {"", "", "AES", "maplesyrup"}, {"SHA3", "maplesyrup", "", ""}, {"SHA", "maplesyrup", "3DES", "maplesyrup"}} {
		if _, err := newSNMPUser("u", args[0], args[1], args[2], args[3]); err == nil {
			t.Errorf("%q taken", args)
		}
	}

	key := hexT("000102030405060708090a0b0c0d0e0f1011")
	salt := hexT("0000000100000002")
	if iv := (&snmpUser{priv: "AES"}).iv(key, 5, 7, salt); hex.EncodeToString(iv) != "00000005000000070000000100000002" {
		t.Errorf("AES IV: %x", iv)
	}
	if iv := (&snmpUser{priv: "DES"}).iv(key, 5, 7, salt); hex.EncodeToString(iv) != "08090a0a0c0d0e0d" {
		t.Errorf("DES IV: %x", iv)
	}
	for _, priv := range []string{"DES", "AES"} {
		u := &snmpUser{priv: priv}
		data := []byte("a scoped PDU of 29 bytes, say")
		enc, salt := u.encrypt(key, 5, 7, data)
		if priv == "DES" && (len(enc) != 32 || binary32T(salt) != 5) || priv == "AES" && len(enc) != len(data) {
			t.Errorf("%s: %d bytes, salt %x", priv, len(enc), salt)
		}
		if dec, err := u.decrypt(key, 5, 7, salt, enc); err != nil || !bytes.HasPrefix(dec, data) {
			t.Errorf("%s round trip: %q %v", priv, dec, err)
		}
		if _, err := u.decrypt(key, 5, 7, salt[:4], enc); err == nil {
			t.Errorf("%s: a short salt taken", priv)
		}
	}
	if _, err := (&snmpUser{priv: "DES"}).decrypt(key, 5, 7, salt, make([]byte, 12)); err == nil {
		t.Error("DES of 12 bytes taken")
	}
}

func binary32T(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func TestSNMPSetValue(t *testing.T) {
	for _, c := range []struct{ typ, s, want string }{
		{"int", "-5", "02 fb"}, {"i", "300", "02 012c"}, {"uint", "4294967295", "42 00ffffffff"}, {"counter", "1", "41 01"},
		{"t", "100", "43 64"}, {"ip", "10.0.0.1", "40 0a000001"}, {"oid", "1.3.6.1", "06 2b0601"}, {"s", "hi", "04 6869"},
		{"hex", "00:1a:2B", "04 001a2b"},
	} {
		tag, v, err := snmpSetValue(c.typ, c.s)
		if got := fmt.Sprintf("%02x %x", tag, v); err != nil || got != c.want {
			t.Errorf("%s %s: %s %v", c.typ, c.s, got, err)
		}
	}
	for _, c := range [][2]string{{"int", "x"}, {"int", "3000000000"}, {"uint", "-1"}, {"ip", "::1"}, {"oid", "9.9"}, {"hex", "zz"}, {"float", "1"}} {
		if _, _, err := snmpSetValue(c[0], c[1]); err == nil {
			t.Errorf("%q taken", c)
		}
	}
}

// ---- a fake agent

func varT(oid string, tag byte, val []byte) snmpVar {
	o, err := parseOID(oid)
	if err != nil {
		panic(err)
	}
	return snmpVar{oid: o, tag: tag, val: val}
}

// snmpAgentT answers v1, v2c and v3 requests from a MIB of its own, as an agent does.
type snmpAgentT struct {
	mu        sync.Mutex
	community string
	mib       []snmpVar // in order
	engine    []byte
	boots     int64
	start     time.Time
	users     map[string]*snmpUser
	zeroTime  bool // discovery says boots and time 0, as some agents do
	tamper    bool // break the digest of what it answers
	got       int  // requests
}

func newSNMPAgentT(t *testing.T) (*snmpAgentT, string) {
	t.Helper()
	a := &snmpAgentT{community: "public", engine: hexT("80001f888059dc486145a26322"), boots: 7, start: time.Now(), users: map[string]*snmpUser{},
		mib: []snmpVar{
			varT("1.3.6.1.2.1.1.1.0", berOctets, []byte("Test agent\r\n")),
			varT("1.3.6.1.2.1.1.2.0", berOID, snmpOID{1, 3, 6, 1, 4, 1, 8072}.ber()),
			varT("1.3.6.1.2.1.1.3.0", snmpTimeTicks, berUintTLV(0, 123456)[2:]),
			varT("1.3.6.1.2.1.1.5.0", berOctets, []byte("router")),
			varT("1.3.6.1.2.1.2.2.1.6.1", berOctets, []byte{0, 0x11, 0x22, 0x33, 0x44, 0x55}),
			varT("1.3.6.1.2.1.2.2.1.10.1", snmpCounter32, berUintTLV(0, math.MaxUint32)[2:]),
			varT("1.3.6.1.2.1.2.2.1.10.2", snmpCounter32, []byte{5}),
			varT("1.3.6.1.2.1.4.20.1.1.10.0.0.1", snmpIPAddress, []byte{10, 0, 0, 1}),
			varT("1.3.6.1.2.1.31.1.1.1.6.1", snmpCounter64, berUintTLV(0, 1<<63+5)[2:]),
			varT("1.3.6.1.4.1.1.0", berInteger, berIntTLV(0, -5)[2:]),
		}}
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 65536)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if reply := a.handle(bytes.Clone(buf[:n])); reply != nil {
				pc.WriteTo(reply, from)
			}
		}
	}()
	return a, pc.LocalAddr().String()
}

func (a *snmpAgentT) etime() int64 { return 1000 + int64(time.Since(a.start)/time.Second) }

func (a *snmpAgentT) handle(pkt []byte) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.got++
	m, err := snmpParse(pkt)
	if err != nil {
		return nil
	}
	if m.v3 == nil {
		if m.community != a.community {
			return nil
		}
		resp := a.answer(m.pdu, m.version)
		return snmpCommunityMsg(m.version, m.community, &resp)
	}
	v := m.v3
	reqID := func(scoped []byte) int64 {
		p, _ := snmpParseScoped(scoped)
		return p.id
	}
	report := func(stat int, u *snmpUser, scoped []byte) []byte {
		p := snmpPDU{tag: snmpReport, id: reqID(scoped), vars: []snmpVar{varT(fmt.Sprintf("1.3.6.1.6.3.15.1.1.%d.0", stat), snmpCounter32, []byte{1})}}
		boots, etime, flags := a.boots, a.etime(), byte(0)
		if a.zeroTime && stat == 4 {
			boots, etime = 0, 0
		}
		if u == nil {
			u = &snmpUser{}
		} else {
			flags = 1 // RFC 3414 3.2.6 c: authNoPriv
		}
		return u.encode(v.id, flags, a.engine, boots, etime, snmpScoped(a.engine, "", &p))
	}
	if len(v.engine) == 0 {
		return report(4, nil, v.data)
	}
	u := a.users[v.user]
	switch {
	case u == nil:
		return report(3, nil, nil)
	case v.flags&3 != u.flags():
		return report(1, nil, nil)
	}
	authKey, privKey := u.keys(a.engine)
	scoped, err := u.open(v, pkt, authKey, privKey)
	if errors.Is(err, errSNMPDigest) {
		return report(5, nil, nil)
	}
	p, perr := snmpParseScoped(scoped)
	if err != nil || perr != nil {
		return report(6, nil, nil)
	}
	if v.flags&1 != 0 && (v.boots != a.boots || v.time < a.etime()-150 || v.time > a.etime()+150) {
		return report(2, u, scoped)
	}
	resp := a.answer(p, 3)
	reply := u.encode(v.id, v.flags&3, a.engine, a.boots, a.etime(), snmpScoped(a.engine, "", &resp))
	if a.tamper {
		reply[len(reply)-1] ^= 1
	}
	return reply
}

func (a *snmpAgentT) answer(p snmpPDU, version int64) snmpPDU {
	r := snmpPDU{tag: snmpResponse, id: p.id}
	find := func(o snmpOID) (int, bool) {
		return slices.BinarySearchFunc(a.mib, o, func(v snmpVar, o snmpOID) int { return slices.Compare(v.oid, o) })
	}
	fail := func(status int64, i int) snmpPDU {
		return snmpPDU{tag: snmpResponse, id: p.id, status: status, index: int64(i + 1), vars: p.vars}
	}
	switch p.tag {
	case snmpGet:
		for i, v := range p.vars {
			if j, ok := find(v.oid); ok {
				r.vars = append(r.vars, a.mib[j])
			} else if version == 0 {
				return fail(2, i)
			} else {
				r.vars = append(r.vars, snmpVar{oid: v.oid, tag: snmpNoSuchObject})
			}
		}
	case snmpGetNext, snmpGetBulk:
		reps, o := 1, p.vars[0].oid
		if p.tag == snmpGetBulk {
			reps = int(p.index)
		}
		for range reps {
			j, ok := find(o)
			if ok {
				j++
			}
			if j == len(a.mib) {
				if version == 0 {
					return fail(2, 0)
				}
				r.vars = append(r.vars, snmpVar{oid: o, tag: snmpEndOfMibView})
				break
			}
			r.vars, o = append(r.vars, a.mib[j]), a.mib[j].oid
		}
	case snmpSet:
		for i, v := range p.vars {
			j, ok := find(v.oid)
			if !ok {
				return fail(17, i)
			}
			if a.mib[j].tag != v.tag {
				return fail(7, i)
			}
			a.mib[j] = v
			r.vars = append(r.vars, v)
		}
	}
	return r
}

func (a *snmpAgentT) requests() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.got
}

// runT runs a command of unidash snmp against addr and returns what it prints.
func (c *snmpClient) runT(t *testing.T, cmd string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := snmpRun(c, cmd, args, 3, &out)
	return out.String(), err
}

func clientT(t *testing.T, addr string, version int64, u *snmpUser) *snmpClient {
	t.Helper()
	conn, err := outboundDialer().DialContext(context.Background(), "udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c := &snmpClient{conn: conn, version: version, community: "public", user: u, timeout: time.Second, retries: 1}
	if u != nil {
		c.flags = u.flags()
	}
	return c
}

const snmpIfacesT = `{"oid":"1.3.6.1.2.1.2.2.1.6.1","type":"octets","hex":"001122334455"}
{"oid":"1.3.6.1.2.1.2.2.1.10.1","type":"counter32","value":4294967295}
{"oid":"1.3.6.1.2.1.2.2.1.10.2","type":"counter32","value":5}
`

func TestSNMPClient(t *testing.T) {
	a, addr := newSNMPAgentT(t)
	for _, version := range []int64{0, 1} {
		c := clientT(t, addr, version, nil)
		out, err := c.runT(t, "get", "1.3.6.1.2.1.1.5.0", ".1.3.6.1.2.1.1.3.0", "1.3.6.1.2.1.1.1.0", "1.3.6.1.2.1.1.2.0", "1.3.6.1.4.1.1.0",
			"1.3.6.1.2.1.4.20.1.1.10.0.0.1", "1.3.6.1.2.1.31.1.1.1.6.1")
		if want := `{"oid":"1.3.6.1.2.1.1.5.0","type":"octets","value":"router"}
{"oid":"1.3.6.1.2.1.1.3.0","type":"timeticks","value":123456}
{"oid":"1.3.6.1.2.1.1.1.0","type":"octets","value":"Test agent\r\n"}
{"oid":"1.3.6.1.2.1.1.2.0","type":"oid","value":"1.3.6.1.4.1.8072"}
{"oid":"1.3.6.1.4.1.1.0","type":"int","value":-5}
{"oid":"1.3.6.1.2.1.4.20.1.1.10.0.0.1","type":"ip","value":"10.0.0.1"}
{"oid":"1.3.6.1.2.1.31.1.1.1.6.1","type":"counter64","value":9223372036854775813}
`; err != nil || out != want {
			t.Errorf("v%d get: %v\n%s", version+1, err, out)
		}
		out, err = c.runT(t, "get", "1.3.6.1.2.1.1.99.0")
		if version == 0 && (err == nil || !strings.Contains(err.Error(), "noSuchName for 1.3.6.1.2.1.1.99.0")) ||
			version == 1 && (err != nil || out != `{"oid":"1.3.6.1.2.1.1.99.0","type":"nosuchobject"}`+"\n") {
			t.Errorf("v%d, a missing OID: %q %v", version+1, out, err)
		}
		before := a.requests()
		if out, err := c.runT(t, "walk", "1.3.6.1.2.1.2"); err != nil || out != snmpIfacesT {
			t.Errorf("v%d walk: %v\n%s", version+1, err, out)
		}
		if n := a.requests() - before; version == 0 && n != 4 || version == 1 && n != 2 {
			t.Errorf("v%d walk of 3 took %d requests", version+1, n)
		}
		if out, err := c.runT(t, "walk", "1.3.6.1.2.1.1.5.0"); err != nil || out != `{"oid":"1.3.6.1.2.1.1.5.0","type":"octets","value":"router"}`+"\n" {
			t.Errorf("v%d walk of a leaf: %q %v", version+1, out, err)
		}
		if out, err := c.runT(t, "walk", "1.3.6.1.4.1.99"); err != nil || out != "" {
			t.Errorf("v%d walk of nothing: %q %v", version+1, out, err)
		}
		if out, err := c.runT(t, "walk", "1.3.6.1.4"); err != nil || !strings.Contains(out, `"1.3.6.1.4.1.1.0"`) {
			t.Errorf("v%d walk to the end of the MIB: %q %v", version+1, out, err)
		}
	}
	c := clientT(t, addr, 1, nil)
	if out, err := c.runT(t, "set", "1.3.6.1.2.1.1.5.0", "string", "core"); err != nil || out != `{"oid":"1.3.6.1.2.1.1.5.0","type":"octets","value":"core"}`+"\n" {
		t.Errorf("set: %q %v", out, err)
	}
	if out, _ := c.runT(t, "get", "1.3.6.1.2.1.1.5.0"); !strings.Contains(out, `"core"`) {
		t.Errorf("after set: %s", out)
	}
	if _, err := c.runT(t, "set", "1.3.6.1.2.1.1.5.0", "int", "3"); err == nil || !strings.Contains(err.Error(), "wrongType for 1.3.6.1.2.1.1.5.0") {
		t.Errorf("set of the wrong type: %v", err)
	}
	if _, err := c.runT(t, "set", "1.3.6.1.9.0", "int", "3"); err == nil || !strings.Contains(err.Error(), "notWritable") {
		t.Errorf("set of nothing: %v", err)
	}
	for _, args := range [][]string{{"get"}, {"get", "x"}, {"set", "1.3.6.1", "int"}, {"walk", "1.3", "1.4"}} {
		if _, err := c.runT(t, args[0], args[1:]...); err == nil {
			t.Errorf("%q taken", args)
		}
	}
	c.community, c.timeout, c.retries = "private", 100*time.Millisecond, 1
	if _, err := c.runT(t, "get", "1.3.6.1.2.1.1.5.0"); err == nil || !strings.Contains(err.Error(), "no answer in 100ms, asked 2 times") {
		t.Errorf("a community the agent doesn't take: %v", err)
	}
}

func TestSNMPv3(t *testing.T) {
	a, addr := newSNMPAgentT(t)
	user := func(name, auth, priv string) *snmpUser {
		u, err := newSNMPUser(name, auth, "auth-pass-"+name, priv, "priv-pass-"+name)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	specs := [][3]string{{"none", "", ""}} // name, auth and privacy protocols
	for _, auth := range []string{"MD5", "SHA", "SHA224", "SHA256", "SHA384", "SHA512"} {
		specs = append(specs, [3]string{"a-" + auth, auth, ""}, [3]string{"d-" + auth, auth, "DES"}, [3]string{"p-" + auth, auth, "AES"})
	}
	for _, s := range specs {
		a.users[s[0]] = user(s[0], s[1], s[2])
	}
	for _, s := range specs {
		c := clientT(t, addr, 3, user(s[0], s[1], s[2]))
		if out, err := c.runT(t, "get", "1.3.6.1.2.1.1.5.0"); err != nil || out != `{"oid":"1.3.6.1.2.1.1.5.0","type":"octets","value":"router"}`+"\n" {
			t.Errorf("%s get: %q %v", s[0], out, err)
		}
		if out, err := c.runT(t, "walk", "1.3.6.1.2.1.2"); err != nil || out != snmpIfacesT {
			t.Errorf("%s walk: %v\n%s", s[0], err, out)
		}
	}

	refused := func(what string, c *snmpClient, want string) {
		t.Helper()
		if _, err := c.runT(t, "get", "1.3.6.1.2.1.1.5.0"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", what, err)
		}
	}
	wrong, _ := newSNMPUser("p-SHA256", "SHA256", "not-the-password", "AES", "priv-pass-p-SHA256")
	refused("a wrong auth password", clientT(t, addr, 3, wrong), "found the digest wrong")
	wrong, _ = newSNMPUser("p-SHA256", "SHA256", "auth-pass-p-SHA256", "AES", "not-the-password")
	refused("a wrong privacy password", clientT(t, addr, 3, wrong), "couldn't decrypt")
	wrong, _ = newSNMPUser("p-SHA256", "SHA256", "auth-pass-p-SHA256", "DES", "priv-pass-p-SHA256")
	refused("the wrong privacy protocol", clientT(t, addr, 3, wrong), "couldn't decrypt")
	refused("an unknown user", clientT(t, addr, 3, user("nobody", "SHA", "")), "doesn't know the user")
	refused("below the user's level", clientT(t, addr, 3, user("p-SHA", "SHA", "")), "doesn't take this security level")

	a.mu.Lock()
	a.tamper = true
	a.mu.Unlock()
	refused("an answer changed on the way", clientT(t, addr, 3, user("a-SHA", "SHA", "")), "the agent's answer: wrong digest")
	a.mu.Lock()
	a.tamper, a.zeroTime = false, true
	a.mu.Unlock()
	c := clientT(t, addr, 3, user("p-SHA512", "SHA512", "AES"))
	before := a.requests()
	if out, err := c.runT(t, "get", "1.3.6.1.2.1.1.5.0"); err != nil || !strings.Contains(out, "router") {
		t.Errorf("an agent saying time 0 when found: %q %v", out, err)
	}
	if n := a.requests() - before; n != 3 || c.boots != 7 || c.etime < 1000 {
		t.Errorf("discovery, the report of the time window, and the request again: %d requests, boots %d time %d", n, c.boots, c.etime)
	}
}

func TestSNMPTrap(t *testing.T) {
	var buf rcvSyncBufT
	t.Setenv("SETTING_USERS", "trapuser SHA256 auth-pass-1 AES priv-pass-1\n# a comment\nmd5user MD5 auth-pass-2\nplain\n")
	r, err := newSNMPTrapRcv("", "", &rcvOut{w: bufio.NewWriter(&buf)})
	if err != nil || len(r.users) != 3 {
		t.Fatalf("%v %v", r, err)
	}
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	read := func(pkt []byte) (snmpTrapLine, []byte, error) { return r.read(pkt, "10.0.0.9", now) }

	ent, _ := parseOID("1.3.6.1.4.1.8072.4")
	v1 := snmpCommunityMsg(0, "public", &snmpPDU{tag: snmpTrapV1, enterprise: ent, agent: []byte{10, 0, 0, 9}, generic: 6, specific: 17, stamp: 4200,
		vars: []snmpVar{varT("1.3.6.1.2.1.2.2.1.1.3", berInteger, []byte{3})}})
	if l, reply, err := read(v1); err != nil || reply != nil || jsonT(t, l) != `{"time":"2026-11-17T10:00:00Z","from":"10.0.0.9","version":"1","type":"trap",`+
		`"trap_oid":"1.3.6.1.4.1.8072.4.0.17","uptime":4200,"enterprise":"1.3.6.1.4.1.8072.4","agent":"10.0.0.9","generic":6,"specific":17,`+
		`"vars":[{"oid":"1.3.6.1.2.1.2.2.1.1.3","type":"int","value":3}]}` {
		t.Errorf("v1: %s %v", jsonT(t, l), err)
	}
	linkDown := snmpCommunityMsg(0, "public", &snmpPDU{tag: snmpTrapV1, enterprise: ent, agent: []byte{10, 0, 0, 9}, generic: 2})
	if l, _, err := read(linkDown); err != nil || l.TrapOID != "1.3.6.1.6.3.1.1.5.3" {
		t.Errorf("v1 linkDown: %+v %v", l, err)
	}
	v2vars := []snmpVar{{oid: snmpSysUpTime, tag: snmpTimeTicks, val: []byte{0x10, 0x68}}, {oid: snmpTrapOID, tag: berOID, val: snmpOID{1, 3, 6, 1, 6, 3, 1, 1, 5, 4}.ber()},
		varT("1.3.6.1.2.1.2.2.1.1.3", berInteger, []byte{3})}
	v2 := snmpCommunityMsg(1, "public", &snmpPDU{tag: snmpTrapV2, id: 9, vars: v2vars})
	if l, reply, err := read(v2); err != nil || reply != nil || jsonT(t, l) != `{"time":"2026-11-17T10:00:00Z","from":"10.0.0.9","version":"2c","type":"trap",`+
		`"trap_oid":"1.3.6.1.6.3.1.1.5.4","uptime":4200,"vars":[{"oid":"1.3.6.1.2.1.2.2.1.1.3","type":"int","value":3}]}` {
		t.Errorf("v2c: %s %v", jsonT(t, l), err)
	}
	for name, pkt := range map[string][]byte{
		"a v2c GET":    snmpCommunityMsg(1, "public", &snmpPDU{tag: snmpGet, vars: v2vars}),
		"a v1 inform":  snmpCommunityMsg(0, "public", &snmpPDU{tag: snmpInform, vars: v2vars}),
		"a v2c v1trap": snmpCommunityMsg(1, "public", &snmpPDU{tag: snmpTrapV1, enterprise: ent, agent: []byte{1, 2, 3, 4}}),
		"garbage":      []byte("hello"),
	} {
		if _, _, err := read(pkt); err == nil {
			t.Errorf("%s taken", name)
		}
	}

	// v3: each user at its level, in its engine's time window
	engine := hexT("80001f88804142434445")
	sender := func(name, auth, ap, priv, pp string) *snmpUser {
		u, err := newSNMPUser(name, auth, ap, priv, pp)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	trap := func(u *snmpUser, flags byte, boots, etime int64, tag byte) []byte {
		return u.encode(snmpNewID(), flags, engine, boots, etime, snmpScoped(engine, "", &snmpPDU{tag: tag, id: snmpNewID(), vars: v2vars}))
	}
	tu := sender("trapuser", "SHA256", "auth-pass-1", "AES", "priv-pass-1")
	if l, _, err := read(trap(tu, 3, 3, 500, snmpTrapV2)); err != nil || l.Version != "3" || l.User != "trapuser" || l.TrapOID != "1.3.6.1.6.3.1.1.5.4" || len(l.Vars) != 1 {
		t.Errorf("v3 authPriv: %+v %v", l, err)
	}
	if l, _, err := read(trap(sender("md5user", "MD5", "auth-pass-2", "", ""), 1, 3, 500, snmpTrapV2)); err != nil || l.User != "md5user" {
		t.Errorf("v3 authNoPriv: %+v %v", l, err)
	}
	if l, _, err := read(trap(sender("plain", "", "", "", ""), 0, 0, 0, snmpTrapV2)); err != nil || l.User != "plain" {
		t.Errorf("v3 noAuthNoPriv: %+v %v", l, err)
	}
	for name, c := range map[string]struct {
		pkt  []byte
		want string
	}{
		"an older boot":            {trap(tu, 3, 2, 900, snmpTrapV2), "time window"},
		"older than the window":    {trap(tu, 3, 3, 100, snmpTrapV2), "time window"},
		"a wrong password":         {trap(sender("trapuser", "SHA256", "auth-pass-x", "AES", "priv-pass-1"), 3, 3, 600, snmpTrapV2), "wrong digest"},
		"below the user's level":   {trap(sender("trapuser", "SHA256", "auth-pass-1", "", ""), 1, 3, 600, snmpTrapV2), "not at its security level"},
		"an unknown user":          {trap(sender("who", "", "", "", ""), 0, 0, 0, snmpTrapV2), "unknown v3 user"},
		"a v3 inform":              {trap(tu, 3, 3, 600, snmpInform), "v3 inform"},
		"a wrong privacy password": {trap(sender("trapuser", "SHA256", "auth-pass-1", "AES", "priv-pass-x"), 3, 3, 600, snmpTrapV2), "trapuser"},
	} {
		if _, _, err := read(c.pkt); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := read(trap(tu, 3, 3, 600, snmpTrapV2)); err != nil {
		t.Errorf("a newer one: %v", err)
	}

	// over UDP: informs are answered, with the community they came with; communities not taken are refused
	r, _ = newSNMPTrapRcv("public, other", "", &rcvOut{w: bufio.NewWriter(&buf)})
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.serve(ctx, pc)
	conn, err := net.Dial("udp", pc.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write(snmpCommunityMsg(1, "private", &snmpPDU{tag: snmpInform, id: 41, vars: v2vars}))
	conn.Write(snmpCommunityMsg(1, "other", &snmpPDU{tag: snmpInform, id: 42, vars: v2vars}))
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	b := make([]byte, 65536)
	n, err := conn.Read(b)
	if err != nil {
		t.Fatal(err)
	}
	m, err := snmpParse(b[:n])
	if err != nil || m.community != "other" || m.pdu.tag != snmpResponse || m.pdu.id != 42 || len(m.pdu.vars) != 3 {
		t.Errorf("the inform's answer: %+v %v", m, err)
	}
	waitForT(t, "the inform printed", func() bool { return strings.Contains(buf.String(), `"type":"inform"`) })
	if strings.Count(buf.String(), "\n") != 1 {
		t.Errorf("printed: %s", buf.String())
	}
}

func TestSNMPOutbound(t *testing.T) {
	outboundRestricted = true
	defer func() { outboundRestricted = false }()
	if _, err := outboundDialer().DialContext(context.Background(), "udp", "127.0.0.1:161"); err == nil || !strings.Contains(err.Error(), "internal to the server") {
		t.Errorf("loopback, restricted: %v", err)
	}
}

// FuzzSNMP: whatever comes, as an answer or a trap, is read or refused in bounded time and memory, without a panic.
func FuzzSNMP(f *testing.F) {
	r, _ := newSNMPTrapRcv("", "", rcvFuzzOut())
	users := []*snmpUser{}
	for _, p := range [][2]string{{"MD5", "DES"}, {"SHA", "AES"}} {
		u, _ := newSNMPUser("u-"+p[0], p[0], "fuzz-password", p[1], "fuzz-password")
		users = append(users, u)
		r.users[u.name] = u
	}
	o, _ := parseOID("1.3.6.1.2.1.1.5.0")
	vars := []snmpVar{{oid: o, tag: berOctets, val: []byte("x")}, {oid: snmpTrapOID, tag: berOID, val: o.ber()}, {oid: o, tag: snmpCounter64, val: []byte{1, 2}}}
	f.Add(snmpCommunityMsg(1, "public", &snmpPDU{tag: snmpTrapV2, vars: vars}))
	f.Add(snmpCommunityMsg(0, "public", &snmpPDU{tag: snmpTrapV1, enterprise: o, agent: []byte{1, 2, 3, 4}, vars: vars}))
	f.Add(snmpCommunityMsg(1, "public", &snmpPDU{tag: snmpInform, id: 3, vars: vars}))
	for _, u := range users {
		f.Add(u.encode(1, 3, []byte("engine"), 1, 1, snmpScoped([]byte("engine"), "", &snmpPDU{tag: snmpTrapV2, vars: vars})))
		f.Add(u.encode(1, 1, []byte("engine"), 1, 1, snmpScoped([]byte("engine"), "", &snmpPDU{tag: snmpResponse, vars: vars})))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		boundedT(t, "snmp", rcvFuzzMost(len(b)), rcvFuzzTime, func() {
			r.engines = map[string]snmpEngineTime{}
			r.read(bytes.Clone(b), "fuzz", time.Now())
			m, err := snmpParse(b)
			if err != nil {
				return
			}
			pdus := []snmpPDU{m.pdu}
			if m.v3 != nil {
				for _, u := range users {
					ak, pk := u.keys(m.v3.engine)
					if scoped, err := u.open(m.v3, b, ak, pk); err == nil {
						if p, err := snmpParseScoped(scoped); err == nil {
							pdus = append(pdus, p)
						}
					}
				}
				if p, err := snmpParseScoped(m.v3.data); err == nil {
					pdus = append(pdus, p)
				}
			}
			for _, p := range pdus {
				for _, v := range p.vars {
					if j, err := v.json(); err == nil {
						jsonT(t, j)
					}
				}
			}
		})
	})
}
