package unidash

// unidash snmp get|walk|set: SNMP v1, v2c and v3 (the user-based security model of RFC 3414, with RFC 7860's SHA-2
// and RFC 3826's AES), for routers, switches, UPSes and printers; and receive snmptrap (snmp_trap.go). Values print
// as one JSON line each, {"oid": "1.3.6.1.2.1.1.3.0", "type": "timeticks", "value": 123}, with "hex" in place of
// "value" for octets that aren't text.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/des"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash"
	"io"
	"log"
	"math"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	berInteger  = 0x02
	berOctets   = 0x04
	berNull     = 0x05
	berOID      = 0x06
	berSequence = 0x30

	snmpIPAddress      = 0x40
	snmpCounter32      = 0x41
	snmpGauge32        = 0x42
	snmpTimeTicks      = 0x43
	snmpOpaque         = 0x44
	snmpCounter64      = 0x46
	snmpNoSuchObject   = 0x80
	snmpNoSuchInstance = 0x81
	snmpEndOfMibView   = 0x82

	snmpGet      = 0xa0
	snmpGetNext  = 0xa1
	snmpResponse = 0xa2
	snmpSet      = 0xa3
	snmpTrapV1   = 0xa4
	snmpGetBulk  = 0xa5
	snmpInform   = 0xa6
	snmpTrapV2   = 0xa7
	snmpReport   = 0xa8
)

var errBER = errors.New("bad BER")

// ---- BER

func berAppend(b []byte, tag byte, v []byte) []byte {
	switch n := len(v); {
	case n < 0x80:
		b = append(b, tag, byte(n))
	case n <= 0xff:
		b = append(b, tag, 0x81, byte(n))
	case n <= 0xffff:
		b = append(b, tag, 0x82, byte(n>>8), byte(n))
	default:
		b = append(b, tag, 0x83, byte(n>>16), byte(n>>8), byte(n))
	}
	return append(b, v...)
}

func berSeq(parts ...[]byte) []byte { return berAppend(nil, berSequence, bytes.Join(parts, nil)) }

func berIntTLV(tag byte, n int64) []byte {
	b := binary.BigEndian.AppendUint64(nil, uint64(n))
	for len(b) > 1 && (b[0] == 0 && b[1] < 0x80 || b[0] == 0xff && b[1] >= 0x80) { // the shortest two's complement
		b = b[1:]
	}
	return berAppend(nil, tag, b)
}

func berUintTLV(tag byte, n uint64) []byte {
	b := binary.BigEndian.AppendUint64([]byte{0}, n)
	for len(b) > 1 && b[0] == 0 && b[1] < 0x80 {
		b = b[1:]
	}
	return berAppend(nil, tag, b)
}

// berNext splits one TLV off b: its tag, its contents and what follows. Lengths are definite, at most 3 bytes.
func berNext(b []byte) (tag byte, v, rest []byte, err error) {
	if len(b) < 2 || b[0]&0x1f == 0x1f { // multi-byte tags: SNMP has none
		return 0, nil, nil, errBER
	}
	n, i := int(b[1]), 2
	if n&0x80 != 0 {
		k := n & 0x7f
		if k == 0 || k > 3 || len(b) < 2+k {
			return 0, nil, nil, errBER
		}
		n = 0
		for _, c := range b[2 : 2+k] {
			n = n<<8 | int(c)
		}
		i += k
	}
	if n > len(b)-i {
		return 0, nil, nil, errBER
	}
	return b[0], b[i : i+n : i+n], b[i+n:], nil
}

func berExpect(b []byte, tag byte) (v, rest []byte, err error) {
	t, v, rest, err := berNext(b)
	if err == nil && t != tag {
		err = errBER
	}
	return v, rest, err
}

func berInt(v []byte) (int64, error) {
	if len(v) == 0 || len(v) > 8 {
		return 0, errBER
	}
	n := int64(int8(v[0]))
	for _, c := range v[1:] {
		n = n<<8 | int64(c)
	}
	return n, nil
}

// berUint reads an unsigned value, also from agents that leave out the leading zero of one with the top bit set.
func berUint(v []byte, bits int) (uint64, error) {
	if len(v) == 0 || len(v) > bits/8+1 || len(v) == bits/8+1 && v[0] != 0 {
		return 0, errBER
	}
	var n uint64
	for _, c := range v {
		n = n<<8 | uint64(c)
	}
	return n, nil
}

// berIntExpect reads an INTEGER off b.
func berIntExpect(b []byte) (int64, []byte, error) {
	v, rest, err := berExpect(b, berInteger)
	if err != nil {
		return 0, nil, err
	}
	n, err := berInt(v)
	return n, rest, err
}

// ---- OIDs

type snmpOID []uint32

func parseOID(s string) (snmpOID, error) {
	parts := strings.Split(strings.TrimPrefix(s, "."), ".")
	oid := make(snmpOID, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 32)
		if err != nil || len(parts) < 2 || len(parts) > 128 {
			return nil, fmt.Errorf("%q isn't a numeric OID, like 1.3.6.1.2.1.1.5.0", s)
		}
		oid[i] = uint32(n)
	}
	if oid[0] > 2 || oid[0] < 2 && oid[1] >= 40 {
		return nil, fmt.Errorf("%q isn't an OID: it starts 0, 1 or 2, then below 40 for 0 and 1", s)
	}
	return oid, nil
}

func (o snmpOID) String() string {
	b := make([]byte, 0, 4*len(o))
	for i, n := range o {
		if i > 0 {
			b = append(b, '.')
		}
		b = strconv.AppendUint(b, uint64(n), 10)
	}
	return string(b)
}

// under says if o is below root.
func (o snmpOID) under(root snmpOID) bool {
	return len(o) > len(root) && slices.Equal(o[:len(root)], root)
}

func (o snmpOID) ber() []byte {
	var b []byte
	put := func(n uint64) {
		var t [10]byte
		i := len(t) - 1
		t[i] = byte(n & 0x7f)
		for n >>= 7; n > 0; n >>= 7 {
			i--
			t[i] = byte(n&0x7f) | 0x80
		}
		b = append(b, t[i:]...)
	}
	put(uint64(o[0])*40 + uint64(o[1]))
	for _, n := range o[2:] {
		put(uint64(n))
	}
	return b
}

func berParseOID(v []byte) (snmpOID, error) {
	if len(v) == 0 || len(v) > 128*5 {
		return nil, errBER
	}
	oid := make(snmpOID, 0, min(len(v)+1, 128))
	var n uint64
	k := 0 // bytes of the sub-identifier
	for i, c := range v {
		if k++; k > 5 {
			return nil, errBER
		}
		n = n<<7 | uint64(c&0x7f)
		if c&0x80 != 0 {
			if i == len(v)-1 {
				return nil, errBER
			}
			continue
		}
		if len(oid) == 0 { // the first two arcs, as 40 a + b
			a := min(n/40, 2)
			oid = append(oid, uint32(a))
			n -= 40 * a
		}
		if n > math.MaxUint32 || len(oid) == 128 {
			return nil, errBER
		}
		oid = append(oid, uint32(n))
		n, k = 0, 0
	}
	return oid, nil
}

// ---- PDUs and messages

// snmpVar is a variable binding; val is the value's contents, of type tag.
type snmpVar struct {
	oid snmpOID
	tag byte
	val []byte
}

type snmpPDU struct {
	tag    byte
	id     int64
	status int64 // GETBULK: non-repeaters
	index  int64 // GETBULK: max-repetitions
	vars   []snmpVar
	// a v1 trap's
	enterprise snmpOID
	agent      []byte
	generic    int64
	specific   int64
	stamp      uint64
}

func (p *snmpPDU) encode() []byte {
	var vbs []byte
	for _, v := range p.vars {
		vbs = append(vbs, berSeq(berAppend(nil, berOID, v.oid.ber()), berAppend(nil, v.tag, v.val))...)
	}
	var b []byte
	if p.tag == snmpTrapV1 {
		b = bytes.Join([][]byte{berAppend(nil, berOID, p.enterprise.ber()), berAppend(nil, snmpIPAddress, p.agent),
			berIntTLV(berInteger, p.generic), berIntTLV(berInteger, p.specific), berUintTLV(snmpTimeTicks, p.stamp)}, nil)
	} else {
		b = bytes.Join([][]byte{berIntTLV(berInteger, p.id), berIntTLV(berInteger, p.status), berIntTLV(berInteger, p.index)}, nil)
	}
	return berAppend(nil, p.tag, append(b, berAppend(nil, berSequence, vbs)...))
}

// snmpParsePDU reads a PDU, which must be all of b.
func snmpParsePDU(b []byte) (p snmpPDU, err error) {
	tag, body, rest, err := berNext(b)
	if err != nil || len(rest) != 0 || tag < snmpGet || tag > snmpReport {
		return p, errBER
	}
	p.tag = tag
	if tag == snmpTrapV1 {
		var v []byte
		if v, body, err = berExpect(body, berOID); err == nil {
			p.enterprise, err = berParseOID(v)
		}
		if err == nil {
			if p.agent, body, err = berExpect(body, snmpIPAddress); err == nil && len(p.agent) != 4 {
				err = errBER
			}
		}
		if err == nil {
			p.generic, body, err = berIntExpect(body)
		}
		if err == nil {
			p.specific, body, err = berIntExpect(body)
		}
		if err == nil {
			if v, body, err = berExpect(body, snmpTimeTicks); err == nil {
				p.stamp, err = berUint(v, 32)
			}
		}
	} else {
		for _, n := range []*int64{&p.id, &p.status, &p.index} {
			if err == nil {
				*n, body, err = berIntExpect(body)
			}
		}
	}
	if err != nil {
		return p, errBER
	}
	vbs, rest, err := berExpect(body, berSequence)
	if err != nil || len(rest) != 0 {
		return p, errBER
	}
	for len(vbs) > 0 {
		var vb, o []byte
		if vb, vbs, err = berExpect(vbs, berSequence); err != nil {
			return p, err
		}
		if o, vb, err = berExpect(vb, berOID); err != nil {
			return p, err
		}
		v := snmpVar{}
		if v.oid, err = berParseOID(o); err != nil {
			return p, err
		}
		if v.tag, v.val, vb, err = berNext(vb); err != nil || len(vb) != 0 {
			return p, errBER
		}
		p.vars = append(p.vars, v)
	}
	return p, nil
}

// snmpMsg is a message: v1 or v2c with its community and PDU, or v3.
type snmpMsg struct {
	version   int64 // 0 is v1, 1 v2c, 3 v3
	community string
	pdu       snmpPDU
	v3        *snmpV3
}

// snmpV3 is a v3 message's header and security parameters; its scoped PDU is still to open (snmpUser.open).
type snmpV3 struct {
	id     int64
	flags  byte // 1 authenticated, 2 encrypted, 4 reportable
	engine []byte
	boots  int64
	time   int64
	user   string
	auth   []byte // the digest, in the message itself: checking it zeroes it
	salt   []byte
	data   []byte // the scoped PDU, or the encrypted one
}

func snmpParse(b []byte) (m snmpMsg, err error) {
	body, rest, err := berExpect(b, berSequence)
	if err != nil || len(rest) != 0 {
		return m, errBER
	}
	if m.version, body, err = berIntExpect(body); err != nil {
		return m, err
	}
	switch m.version {
	case 0, 1:
		var c []byte
		if c, body, err = berExpect(body, berOctets); err != nil {
			return m, err
		}
		m.community = string(c)
		m.pdu, err = snmpParsePDU(body)
	case 3:
		m.v3, err = snmpParseV3(body)
	default:
		err = fmt.Errorf("SNMP version %d", m.version+1)
	}
	return m, err
}

// snmpParseV3 reads what follows a v3 message's version.
func snmpParseV3(body []byte) (m *snmpV3, err error) {
	m = &snmpV3{}
	global, body, err := berExpect(body, berSequence)
	var flags, sec, sp []byte
	var maxSize, model int64
	if err == nil {
		m.id, global, err = berIntExpect(global)
	}
	if err == nil {
		maxSize, global, err = berIntExpect(global)
	}
	if err == nil {
		flags, global, err = berExpect(global, berOctets)
	}
	if err == nil {
		model, global, err = berIntExpect(global)
	}
	if err == nil {
		sp, body, err = berExpect(body, berOctets)
	}
	if err == nil {
		sec, _, err = berExpect(sp, berSequence)
	}
	if err != nil || len(global) != 0 || len(flags) != 1 || model != 3 || maxSize < 484 || flags[0]&3 == 2 {
		return nil, errBER
	}
	m.flags = flags[0]
	var user []byte
	if m.engine, sec, err = berExpect(sec, berOctets); err == nil {
		if m.boots, sec, err = berIntExpect(sec); err == nil {
			if m.time, sec, err = berIntExpect(sec); err == nil {
				if user, sec, err = berExpect(sec, berOctets); err == nil {
					if m.auth, sec, err = berExpect(sec, berOctets); err == nil {
						m.salt, sec, err = berExpect(sec, berOctets)
					}
				}
			}
		}
	}
	if err != nil || len(sec) != 0 || len(m.engine) > 32 || len(user) > 32 || m.boots < 0 || m.time < 0 {
		return nil, errBER
	}
	m.user = string(user)
	if m.flags&2 != 0 {
		var rest []byte
		if m.data, rest, err = berExpect(body, berOctets); err != nil || len(rest) != 0 {
			return nil, errBER
		}
	} else {
		m.data = body // a scoped PDU, read by snmpParseScoped
	}
	return m, nil
}

// snmpParseScoped reads a scoped PDU: the context's engine and name, and the PDU. What follows it is padding.
func snmpParseScoped(b []byte) (p snmpPDU, err error) {
	body, _, err := berExpect(b, berSequence)
	if err == nil {
		_, body, err = berExpect(body, berOctets)
	}
	if err == nil {
		_, body, err = berExpect(body, berOctets)
	}
	if err != nil {
		return p, errBER
	}
	return snmpParsePDU(body)
}

func snmpScoped(engine []byte, context string, pdu *snmpPDU) []byte {
	return berSeq(berAppend(nil, berOctets, engine), berAppend(nil, berOctets, []byte(context)), pdu.encode())
}

func snmpCommunityMsg(version int64, community string, pdu *snmpPDU) []byte {
	return berSeq(berIntTLV(berInteger, version), berAppend(nil, berOctets, []byte(community)), pdu.encode())
}

// ---- values

// snmpVal is a value as printed.
type snmpVal struct {
	OID   string `json:"oid"`
	Type  string `json:"type"`
	Value any    `json:"value,omitempty"`
	Hex   string `json:"hex,omitempty"`
}

var snmpTypes = map[byte]string{berInteger: "int", berOctets: "octets", berNull: "null", berOID: "oid", snmpIPAddress: "ip",
	snmpCounter32: "counter32", snmpGauge32: "gauge32", snmpTimeTicks: "timeticks", snmpOpaque: "opaque", snmpCounter64: "counter64",
	snmpNoSuchObject: "nosuchobject", snmpNoSuchInstance: "nosuchinstance", snmpEndOfMibView: "endofmibview"}

// snmpText says if octets are text to show as it is: UTF-8 without control characters but tabs and line ends.
func snmpText(b []byte) bool {
	return utf8.Valid(b) && !bytes.ContainsFunc(b, func(r rune) bool { return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' })
}

func (v *snmpVar) json() (j snmpVal, err error) {
	j = snmpVal{OID: v.oid.String(), Type: snmpTypes[v.tag]}
	switch v.tag {
	case berInteger:
		j.Value, err = berInt(v.val)
	case berOctets:
		if snmpText(v.val) {
			j.Value = string(v.val)
		} else {
			j.Hex = hex.EncodeToString(v.val)
		}
	case berOID:
		var o snmpOID
		if o, err = berParseOID(v.val); err == nil {
			j.Value = o.String()
		}
	case snmpIPAddress:
		if len(v.val) != 4 {
			return j, errBER
		}
		j.Value = net.IP(v.val).String()
	case snmpCounter32, snmpGauge32, snmpTimeTicks:
		j.Value, err = berUint(v.val, 32)
	case snmpCounter64:
		j.Value, err = berUint(v.val, 64)
	case berNull, snmpNoSuchObject, snmpNoSuchInstance, snmpEndOfMibView:
	default: // opaque, and types SNMP doesn't have
		j.Type = cmp.Or(j.Type, fmt.Sprintf("0x%02x", v.tag))
		j.Hex = hex.EncodeToString(v.val)
	}
	return j, err
}

// snmpSetValue makes a value to set from its type (a word, or Net-SNMP's letter) and text.
func snmpSetValue(typ, s string) (tag byte, v []byte, err error) {
	num := func(bits int) (uint64, error) {
		n, err := strconv.ParseUint(s, 10, bits)
		if err != nil {
			return 0, fmt.Errorf("%q isn't a whole number from 0 to %d", s, uint64(1)<<bits-1)
		}
		return n, nil
	}
	var n uint64
	switch typ {
	case "int", "i":
		i, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			return 0, nil, fmt.Errorf("%q isn't a whole number", s)
		}
		return berInteger, berIntTLV(berInteger, i)[2:], nil
	case "uint", "gauge", "u":
		n, err = num(32)
		tag = snmpGauge32
	case "counter", "c":
		n, err = num(32)
		tag = snmpCounter32
	case "timeticks", "t":
		n, err = num(32)
		tag = snmpTimeTicks
	case "ip", "a":
		ip := net.ParseIP(s).To4()
		if ip == nil {
			return 0, nil, fmt.Errorf("%q isn't an IPv4 address", s)
		}
		return snmpIPAddress, ip, nil
	case "oid", "o":
		o, err := parseOID(s)
		if err != nil {
			return 0, nil, err
		}
		return berOID, o.ber(), nil
	case "string", "s":
		return berOctets, []byte(s), nil
	case "hex", "x":
		b, err := hex.DecodeString(strings.NewReplacer(" ", "", ":", "").Replace(s))
		return berOctets, b, err
	default:
		return 0, nil, fmt.Errorf("type %q: int, uint, counter, timeticks, ip, oid, string or hex", typ)
	}
	if err != nil {
		return 0, nil, err
	}
	return tag, berUintTLV(tag, n)[2:], nil
}

// ---- the user-based security model

type snmpAuthProto struct {
	hash func() hash.Hash
	size int // bytes of the digest sent: RFC 3414's 12, RFC 7860's 16 to 48
}

var snmpAuthProtos = map[string]snmpAuthProto{"MD5": {md5.New, 12}, "SHA": {sha1.New, 12}, "SHA224": {sha256.New224, 16},
	"SHA256": {sha256.New, 24}, "SHA384": {sha512.New384, 32}, "SHA512": {sha512.New, 48}}

type snmpUser struct {
	name   string
	auth   *snmpAuthProto // nil: noAuthNoPriv
	priv   string         // "", "DES" or "AES"
	authKu []byte         // the passwords' keys, not yet localized to an engine
	privKu []byte
}

// newSNMPUser makes a user from its protocols and passwords: none, auth's, or both.
func newSNMPUser(name, auth, authPass, priv, privPass string) (*snmpUser, error) {
	u := &snmpUser{name: name}
	if len(name) > 32 {
		return nil, errors.New("a user name is up to 32 bytes")
	}
	if auth == "" {
		if priv != "" {
			return nil, errors.New("privacy needs authentication too")
		}
		return u, nil
	}
	a := strings.ToUpper(strings.ReplaceAll(auth, "-", ""))
	p, ok := snmpAuthProtos[strings.Replace(a, "SHA1", "SHA", 1)]
	if !ok {
		return nil, fmt.Errorf("auth protocol %q: MD5, SHA, SHA224, SHA256, SHA384 or SHA512", auth)
	}
	if len(authPass) < 8 {
		return nil, errors.New("the auth password needs 8 characters at least (RFC 3414)")
	}
	u.auth, u.authKu = &p, snmpPasswordKey(p.hash, authPass)
	if priv != "" {
		if u.priv = strings.TrimSuffix(strings.ToUpper(priv), "128"); u.priv != "DES" && u.priv != "AES" {
			return nil, fmt.Errorf("privacy protocol %q: DES or AES", priv)
		}
		if len(privPass) < 8 {
			return nil, errors.New("the privacy password needs 8 characters at least (RFC 3414)")
		}
		u.privKu = snmpPasswordKey(p.hash, privPass)
	}
	return u, nil
}

func (u *snmpUser) flags() byte {
	switch {
	case u.priv != "":
		return 3
	case u.auth != nil:
		return 1
	}
	return 0
}

// snmpPasswordKey turns a password into a key: the hash of a megabyte of it repeated (RFC 3414 A.2).
func snmpPasswordKey(h func() hash.Hash, password string) []byte {
	d := h()
	buf := make([]byte, 64)
	for i := 0; i < 1<<20; i += len(buf) {
		for j := range buf {
			buf[j] = password[(i+j)%len(password)]
		}
		d.Write(buf)
	}
	return d.Sum(nil)
}

func snmpLocalize(h func() hash.Hash, ku, engine []byte) []byte {
	d := h()
	d.Write(ku)
	d.Write(engine)
	d.Write(ku)
	return d.Sum(nil)
}

// keys are the user's keys localized to an engine.
func (u *snmpUser) keys(engine []byte) (authKey, privKey []byte) {
	if u.auth == nil {
		return nil, nil
	}
	authKey = snmpLocalize(u.auth.hash, u.authKu, engine)
	if u.priv != "" {
		privKey = snmpLocalize(u.auth.hash, u.privKu, engine)
	}
	return authKey, privKey
}

// snmpSalt counts messages encrypted, from anywhere, for their salts (RFC 3414 8.1.1.1, RFC 3826 3.1.2.1).
var snmpSalt = func() *atomic.Uint64 {
	var b [8]byte
	rand.Read(b[:])
	s := new(atomic.Uint64)
	s.Store(binary.BigEndian.Uint64(b[:]))
	return s
}()

// iv is the initialization vector of DES (the key's second half and the salt) or AES (boots, time and the salt).
func (u *snmpUser) iv(key []byte, boots, etime int64, salt []byte) []byte {
	if u.priv == "DES" {
		iv := bytes.Clone(key[8:16])
		for i := range iv {
			iv[i] ^= salt[i]
		}
		return iv
	}
	return append(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, uint32(boots)), uint32(etime)), salt...)
}

func (u *snmpUser) encrypt(key []byte, boots, etime int64, data []byte) (out, salt []byte) {
	salt = binary.BigEndian.AppendUint64(nil, snmpSalt.Add(1))
	if u.priv == "DES" {
		binary.BigEndian.PutUint32(salt, uint32(boots))
		block, _ := des.NewCipher(key[:8])
		out = make([]byte, (len(data)+7)/8*8) // padded
		copy(out, data)
		cipher.NewCBCEncrypter(block, u.iv(key, boots, etime, salt)).CryptBlocks(out, out)
		return out, salt
	}
	block, _ := aes.NewCipher(key[:16])
	out = make([]byte, len(data))
	cipher.NewCFBEncrypter(block, u.iv(key, boots, etime, salt)).XORKeyStream(out, data)
	return out, salt
}

func (u *snmpUser) decrypt(key []byte, boots, etime int64, salt, data []byte) ([]byte, error) {
	if len(salt) != 8 {
		return nil, errors.New("decryption error: bad privacy parameters")
	}
	out := make([]byte, len(data))
	if u.priv == "DES" {
		if len(data) == 0 || len(data)%8 != 0 {
			return nil, errors.New("decryption error: not whole DES blocks")
		}
		block, _ := des.NewCipher(key[:8])
		cipher.NewCBCDecrypter(block, u.iv(key, boots, etime, salt)).CryptBlocks(out, data)
	} else {
		block, _ := aes.NewCipher(key[:16])
		cipher.NewCFBDecrypter(block, u.iv(key, boots, etime, salt)).XORKeyStream(out, data)
	}
	return out, nil
}

var errSNMPDigest = errors.New("wrong digest: check the auth protocol and password")

// encode makes a v3 message of a scoped PDU, encrypted and signed as flags say with the user's keys localized to
// engine, the authoritative one: the agent's for requests, the sender's own for traps.
func (u *snmpUser) encode(id int64, flags byte, engine []byte, boots, etime int64, scoped []byte) []byte {
	authKey, privKey := u.keys(engine)
	data, salt := scoped, []byte(nil)
	if flags&2 != 0 {
		data, salt = u.encrypt(privKey, boots, etime, scoped)
		data = berAppend(nil, berOctets, data)
	}
	var digest []byte
	if flags&1 != 0 {
		digest = make([]byte, u.auth.size)
	}
	sec := berSeq(berAppend(nil, berOctets, engine), berIntTLV(berInteger, boots), berIntTLV(berInteger, etime),
		berAppend(nil, berOctets, []byte(u.name)), berAppend(nil, berOctets, digest), berAppend(nil, berOctets, salt))
	global := berSeq(berIntTLV(berInteger, id), berIntTLV(berInteger, 65507), berAppend(nil, berOctets, []byte{flags}), berIntTLV(berInteger, 3))
	msg := berSeq(berIntTLV(berInteger, 3), global, berAppend(nil, berOctets, sec), data)
	if flags&1 != 0 {
		if m, err := snmpParse(msg); err == nil { // to find the digest's place in it
			mac := hmac.New(u.auth.hash, authKey)
			mac.Write(msg)
			copy(m.v3.auth, mac.Sum(nil))
		}
	}
	return msg
}

// open checks a v3 message's digest and decrypts its scoped PDU, as its flags say, with keys localized to its
// engine. msg is the whole message, of which m was read.
func (u *snmpUser) open(m *snmpV3, msg, authKey, privKey []byte) (scoped []byte, err error) {
	if m.flags&1 != 0 {
		if u.auth == nil || len(m.auth) != u.auth.size {
			return nil, errSNMPDigest
		}
		got := bytes.Clone(m.auth)
		clear(m.auth)
		mac := hmac.New(u.auth.hash, authKey)
		mac.Write(msg)
		copy(m.auth, got)
		if !hmac.Equal(mac.Sum(nil)[:u.auth.size], got) {
			return nil, errSNMPDigest
		}
	}
	if m.flags&2 != 0 {
		if u.priv == "" {
			return nil, errors.New("encrypted, and the user has no privacy password")
		}
		return u.decrypt(privKey, m.boots, m.time, m.salt, m.data)
	}
	return m.data, nil
}

// ---- the client

type snmpClient struct {
	conn      net.Conn // UDP, connected to the agent
	version   int64
	community string
	user      *snmpUser
	flags     byte // v3: 1 authenticated, 2 encrypted
	context   string
	timeout   time.Duration
	retries   int
	buf       []byte

	// the agent's engine, found out by the first v3 request
	engine           []byte
	boots, etime     int64
	timeAt           time.Time // when etime was its time
	authKey, privKey []byte
}

var errSNMPTimeWindow = errors.New("not in the agent's time window (usmStatsNotInTimeWindows)")

var snmpReports = map[string]error{
	"1.3.6.1.6.3.15.1.1.1.0": errors.New("the agent doesn't take this security level for the user (usmStatsUnsupportedSecLevels)"),
	"1.3.6.1.6.3.15.1.1.2.0": errSNMPTimeWindow,
	"1.3.6.1.6.3.15.1.1.3.0": errors.New("the agent doesn't know the user (usmStatsUnknownUserNames)"),
	"1.3.6.1.6.3.15.1.1.4.0": errors.New("the agent doesn't know the engine id (usmStatsUnknownEngineIDs)"),
	"1.3.6.1.6.3.15.1.1.5.0": errors.New("the agent found the digest wrong: check the auth protocol and password (usmStatsWrongDigests)"),
	"1.3.6.1.6.3.15.1.1.6.0": errors.New("the agent couldn't decrypt the request: check the privacy protocol and password (usmStatsDecryptionErrors)"),
	"1.3.6.1.6.3.12.1.4.0":   errors.New("the agent doesn't have the context (snmpUnavailableContexts)"),
	"1.3.6.1.6.3.12.1.5.0":   errors.New("the agent doesn't know the context (snmpUnknownContexts)"),
}

var snmpErrors = [...]string{"noError", "tooBig", "noSuchName", "badValue", "readOnly", "genErr", "noAccess", "wrongType",
	"wrongLength", "wrongEncoding", "wrongValue", "noCreation", "inconsistentValue", "resourceUnavailable", "commitFailed",
	"undoFailed", "authorizationError", "notWritable", "inconsistentName"}

// err is a response's error status as an error.
func (p *snmpPDU) err() error {
	if p.status == 0 {
		return nil
	}
	name := fmt.Sprintf("error %d", p.status)
	if p.status > 0 && p.status < int64(len(snmpErrors)) {
		name = snmpErrors[p.status]
	}
	if p.index >= 1 && p.index <= int64(len(p.vars)) {
		name += " for " + p.vars[p.index-1].oid.String()
	}
	return fmt.Errorf("the agent answered %s", name)
}

func snmpNewID() int64 {
	var b [4]byte
	rand.Read(b[:])
	return int64(binary.BigEndian.Uint32(b[:]) >> 1)
}

// exchange sends req and hands each answer to match until it takes one, asking again when none comes in time.
func (c *snmpClient) exchange(req []byte, match func(b []byte) (bool, error)) error {
	if c.buf == nil {
		c.buf = make([]byte, 65536)
	}
	for range c.retries + 1 {
		if _, err := c.conn.Write(req); err != nil {
			return err
		}
		c.conn.SetReadDeadline(time.Now().Add(c.timeout))
		for {
			n, err := c.conn.Read(c.buf)
			if errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
			if err != nil {
				return err
			}
			if ok, err := match(bytes.Clone(c.buf[:n])); ok || err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("no answer in %v, asked %d times: check the address, the version, and the community or user", c.timeout, c.retries+1)
}

// do sends a request and returns the agent's response.
func (c *snmpClient) do(p snmpPDU) (snmpPDU, error) {
	if c.version != 3 {
		p.id = snmpNewID()
		var resp snmpPDU
		err := c.exchange(snmpCommunityMsg(c.version, c.community, &p), func(b []byte) (bool, error) {
			m, err := snmpParse(b)
			if err != nil || m.v3 != nil || m.version != c.version || m.pdu.tag != snmpResponse || m.pdu.id != p.id {
				return false, nil // another's answer, or garbled
			}
			resp = m.pdu
			return true, nil
		})
		return resp, err
	}
	if c.engine == nil {
		if err := c.discover(); err != nil {
			return snmpPDU{}, err
		}
	}
	resp, err := c.doV3(p)
	if errors.Is(err, errSNMPTimeWindow) { // the report brought the agent's time
		resp, err = c.doV3(p)
	}
	return resp, err
}

// discover asks the agent its engine id, boots and time (RFC 3414 4).
func (c *snmpClient) discover() error {
	id := snmpNewID()
	req := (&snmpUser{}).encode(id, 4, nil, 0, 0, snmpScoped(nil, "", &snmpPDU{tag: snmpGet, id: snmpNewID()}))
	return c.exchange(req, func(b []byte) (bool, error) {
		m, err := snmpParse(b)
		if err != nil || m.v3 == nil || m.v3.id != id {
			return false, nil
		}
		if len(m.v3.engine) == 0 {
			return true, errors.New("the agent didn't say its engine id")
		}
		c.engine, c.boots, c.etime, c.timeAt = m.v3.engine, m.v3.boots, m.v3.time, time.Now()
		c.authKey, c.privKey = c.user.keys(c.engine)
		return true, nil
	})
}

func (c *snmpClient) doV3(p snmpPDU) (snmpPDU, error) {
	p.id = snmpNewID()
	id := snmpNewID()
	now := c.etime + int64(time.Since(c.timeAt)/time.Second)
	req := c.user.encode(id, c.flags|4, c.engine, c.boots, now, snmpScoped(c.engine, c.context, &p))
	var resp snmpPDU
	err := c.exchange(req, func(b []byte) (bool, error) {
		m, err := snmpParse(b)
		if err != nil || m.v3 == nil || m.v3.id != id {
			return false, nil
		}
		v := m.v3
		var scoped []byte
		switch lvl := v.flags & 3; {
		case lvl == c.flags || lvl == 1 && c.flags == 3: // reports of the time window come signed, not encrypted
			if lvl != 0 && !bytes.Equal(v.engine, c.engine) {
				return false, nil
			}
			if scoped, err = c.user.open(v, b, c.authKey, c.privKey); err != nil {
				return true, fmt.Errorf("the agent's answer: %w", err)
			}
		case lvl == 0: // only reports may come unauthenticated
			scoped = v.data
		default:
			return true, errors.New("the agent answered at another security level")
		}
		pdu, err := snmpParseScoped(scoped)
		if err != nil {
			return true, fmt.Errorf("the agent's answer: %w", err)
		}
		if v.flags&1 != 0 { // RFC 3414 3.2.7 b: the agent's clock moves only forward
			now := c.etime + int64(time.Since(c.timeAt)/time.Second)
			switch {
			case v.boots == math.MaxInt32 || v.boots < c.boots || v.boots == c.boots && v.time < now-150:
				return true, errors.New("the agent's answer is outside its time window: an old one, replayed?")
			case v.boots > c.boots || v.time > now:
				c.boots, c.etime, c.timeAt = v.boots, v.time, time.Now()
			}
		}
		switch {
		case pdu.tag == snmpReport:
			if len(pdu.vars) > 0 {
				if e := snmpReports[pdu.vars[0].oid.String()]; e != nil {
					return true, e
				}
				return true, fmt.Errorf("the agent reported %s", pdu.vars[0].oid)
			}
			return true, errors.New("the agent sent an empty report")
		case pdu.tag == snmpResponse && v.flags&3 == c.flags && pdu.id == p.id:
			resp = pdu
			return true, nil
		}
		return false, nil
	})
	return resp, err
}

// ---- commands

func snmpCmd(args []string) {
	if len(args) == 0 || args[0] != "get" && args[0] != "walk" && args[0] != "set" {
		fmt.Fprintln(os.Stderr, "usage: unidash snmp get [flags] HOST[:161] OID...\n"+
			"       unidash snmp walk [flags] HOST[:161] [OID]\n"+
			"       unidash snmp set [flags] HOST[:161] OID TYPE VALUE [OID TYPE VALUE...]\n"+
			"  flags: [-v 1|2c|3] [-user NAME] [-level noAuthNoPriv|authNoPriv|authPriv] [-auth MD5|SHA|SHA224|SHA256|SHA384|SHA512]\n"+
			"         [-priv DES|AES] [-context NAME] [-timeout 2s] [-retries 1] [-max-repetitions 10]\n"+
			"  the community comes from $SETTING_COMMUNITY (default public), v3 passwords from $SETTING_AUTH_PASSWORD and\n"+
			"  $SETTING_PRIV_PASSWORD; set's TYPE is int, uint, counter, timeticks, ip, oid, string or hex")
		os.Exit(2)
	}
	cmd := args[0]
	fs := flag.NewFlagSet("snmp "+cmd, flag.ExitOnError)
	version := fs.String("v", "2c", "version: 1, 2c or 3")
	user := fs.String("user", os.Getenv("SETTING_USER"), "v3: the user (default $SETTING_USER)")
	level := fs.String("level", "", "v3: noAuthNoPriv, authNoPriv or authPriv (default as the passwords given)")
	auth := fs.String("auth", "SHA", "v3: MD5, SHA, SHA224, SHA256, SHA384 or SHA512, the password in $SETTING_AUTH_PASSWORD")
	priv := fs.String("priv", "AES", "v3: DES or AES, the password in $SETTING_PRIV_PASSWORD")
	ctxName := fs.String("context", "", "v3: the context")
	timeout := fs.Duration("timeout", 2*time.Second, "time to wait for each answer")
	retries := fs.Int("retries", 1, "times to ask again when no answer comes")
	reps := fs.Int("max-repetitions", 10, "walk, on v2c and v3: values asked for at once")
	fs.Parse(args[1:])
	c := &snmpClient{community: cmp.Or(os.Getenv("SETTING_COMMUNITY"), "public"), context: *ctxName, timeout: *timeout, retries: *retries}
	err := func() error {
		var ok bool
		if c.version, ok = map[string]int64{"1": 0, "2c": 1, "3": 3}[*version]; !ok {
			return errors.New("-v is 1, 2c or 3")
		}
		if *timeout <= 0 || *retries < 0 || *retries > 10 || *reps < 1 || *reps > 1000 {
			return errors.New("-timeout is over 0, -retries 0 to 10 and -max-repetitions 1 to 1000")
		}
		if c.version == 3 {
			ap, pp := os.Getenv("SETTING_AUTH_PASSWORD"), os.Getenv("SETTING_PRIV_PASSWORD")
			lvl := *level
			switch {
			case lvl != "":
			case pp != "":
				lvl = "authPriv"
			case ap != "":
				lvl = "authNoPriv"
			default:
				lvl = "noAuthNoPriv"
			}
			switch lvl {
			case "noAuthNoPriv":
				*auth, *priv = "", ""
			case "authNoPriv":
				*priv = ""
			case "authPriv":
			default:
				return errors.New("-level is noAuthNoPriv, authNoPriv or authPriv")
			}
			var err error
			if c.user, err = newSNMPUser(*user, *auth, ap, *priv, pp); err != nil {
				return err
			}
			if *user == "" {
				return errors.New("v3 needs a -user")
			}
			c.flags = c.user.flags()
		}
		host := fs.Arg(0)
		if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(strings.Trim(host, "[]"), "161")
		}
		if fs.Arg(0) == "" {
			return errors.New("give the agent's address")
		}
		conn, err := outboundDialer().DialContext(context.Background(), "udp", host)
		if err != nil {
			return err
		}
		c.conn = conn
		return nil
	}()
	if err != nil {
		log.Fatalf("snmp %s: %v", cmd, err)
	}
	defer c.conn.Close()
	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()
	if err := snmpRun(c, cmd, fs.Args()[1:], *reps, w); err != nil {
		w.Flush()
		log.Fatalf("snmp %s: %v", cmd, err)
	}
}

// snmpRun runs get, walk or set with the command line's arguments after the host, printing the values to w.
func snmpRun(c *snmpClient, cmd string, args []string, reps int, w io.Writer) error {
	show := func(vs []snmpVar) error {
		for _, v := range vs {
			j, err := v.json()
			if err != nil {
				return fmt.Errorf("the agent's value for %s: %v", j.OID, err)
			}
			b, _ := json.Marshal(j)
			w.Write(append(b, '\n'))
		}
		return nil
	}
	var p snmpPDU
	switch cmd {
	case "walk":
		root := snmpOID{1, 3, 6, 1, 2, 1}
		if len(args) > 1 {
			return errors.New("walk takes one OID")
		}
		if len(args) == 1 {
			var err error
			if root, err = parseOID(args[0]); err != nil {
				return err
			}
		}
		return c.walk(root, reps, show)
	case "get":
		if len(args) == 0 {
			return errors.New("give the OIDs to get")
		}
		p.tag = snmpGet
		for _, a := range args {
			o, err := parseOID(a)
			if err != nil {
				return err
			}
			p.vars = append(p.vars, snmpVar{oid: o, tag: berNull})
		}
	case "set":
		if len(args) == 0 || len(args)%3 != 0 {
			return errors.New("give OID TYPE VALUE for each value to set")
		}
		p.tag = snmpSet
		for i := 0; i < len(args); i += 3 {
			o, err := parseOID(args[i])
			if err != nil {
				return err
			}
			v := snmpVar{oid: o}
			if v.tag, v.val, err = snmpSetValue(args[i+1], args[i+2]); err != nil {
				return fmt.Errorf("%s: %v", args[i], err)
			}
			p.vars = append(p.vars, v)
		}
	}
	resp, err := c.do(p)
	if err == nil {
		err = resp.err()
	}
	if err != nil {
		return err
	}
	return show(resp.vars)
}

// walk prints the values below root, in order: GETNEXT on v1, GETBULK of reps at once on v2c and v3. When there's
// none below it, root itself is one, if it has a value.
func (c *snmpClient) walk(root snmpOID, reps int, show func([]snmpVar) error) error {
	next, n := root, 0
	for {
		p := snmpPDU{tag: snmpGetBulk, index: int64(reps), vars: []snmpVar{{oid: next, tag: berNull}}}
		if c.version == 0 {
			p = snmpPDU{tag: snmpGetNext, vars: p.vars}
		}
		resp, err := c.do(p)
		if err != nil {
			return err
		}
		if c.version == 0 && resp.status == 2 { // noSuchName: v1's end of the MIB
			break
		}
		if err := resp.err(); err != nil {
			return err
		}
		i := slices.IndexFunc(resp.vars, func(v snmpVar) bool { return v.tag == snmpEndOfMibView || !v.oid.under(root) })
		in := resp.vars
		if i >= 0 {
			in = in[:i]
		}
		for _, v := range in {
			if slices.Compare(v.oid, next) <= 0 {
				return fmt.Errorf("the agent's OIDs don't increase: %s came after %s", v.oid, next)
			}
			next = v.oid
		}
		if err := show(in); err != nil {
			return err
		}
		if n += len(in); i >= 0 || len(in) == 0 {
			break
		}
	}
	if n == 0 {
		resp, err := c.do(snmpPDU{tag: snmpGet, vars: []snmpVar{{oid: root, tag: berNull}}})
		if err == nil && resp.status == 0 && len(resp.vars) == 1 && resp.vars[0].tag < snmpNoSuchObject {
			return show(resp.vars)
		}
	}
	return nil
}
