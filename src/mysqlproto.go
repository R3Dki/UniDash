package unidash

// MySQL and MariaDB's client/server protocol, written by hand for the sql module (sqlsource.go), so UniDash needs no
// driver for them: the handshake (v10), mysql_native_password and caching_sha2_password logins (fast, and full with
// TLS, a unix socket or the server's RSA key), optional TLS, and COM_QUERY with text result sets. Only what reading
// takes: no prepared statements, no several statements at once (never asked for, so the server refuses them), no
// LOCAL INFILE (refused when a server asks).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Capability flags, as the protocol numbers them.
const (
	myLongPassword   = 1 << 0
	myLongFlag       = 1 << 2
	myConnectWithDB  = 1 << 3
	myProtocol41     = 1 << 9
	mySSL            = 1 << 11
	myTransactions   = 1 << 13
	mySecureConn     = 1 << 15
	myPluginAuth     = 1 << 19
	myPluginAuthLenc = 1 << 21
)

const (
	myUTF8MB4  = 45       // utf8mb4_general_ci: every MySQL since 5.5.3 and every MariaDB has it
	myBinary   = 63       // the binary character set: bytes, not text
	myMaxBytes = 16 << 20 // the most one result may take, so a huge one can't take all the memory
)

var errMyTooBig = errors.New("the answer is over 16 MB: narrow the query")

// myConfig is where and how to log in, from a DSN (parseMyDSN).
type myConfig struct {
	user, password, database string
	network, addr, host      string // tcp and host:port, or unix and the socket's path; host for TLS
	tls                      string // preferred (the default), true, skip-verify or false
	ca                       string // a PEM file of the authorities to trust, which turns verifying on
}

// parseMyDSN reads mysql://user:password@host:3306/database?tls=…&ca=…&socket=…. Its errors never quote the DSN,
// which holds the password.
func parseMyDSN(dsn string) (*myConfig, error) {
	how := errors.New("write the DSN like mysql://user:password@host:3306/database")
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "mysql" && u.Scheme != "mariadb" || u.Opaque != "" {
		return nil, how
	}
	q := u.Query()
	pw, _ := u.User.Password()
	c := &myConfig{user: u.User.Username(), password: pw, database: strings.TrimPrefix(u.Path, "/"), network: "tcp",
		host: u.Hostname(), tls: cmpOrS(q.Get("tls"), "preferred"), ca: q.Get("ca")}
	switch {
	case q.Get("socket") != "":
		c.network, c.addr = "unix", q.Get("socket")
	case c.host == "":
		return nil, how
	default:
		c.addr = net.JoinHostPort(c.host, cmpOrS(u.Port(), "3306"))
	}
	switch c.tls {
	case "preferred", "true", "skip-verify", "false":
	default:
		return nil, errors.New("tls in the DSN is preferred, true, skip-verify or false")
	}
	if strings.Contains(c.database, "/") {
		return nil, how
	}
	return c, nil
}

// myCol is a result's column: its name, type and flags.
type myCol struct {
	name    string
	typ     byte
	flags   uint16
	charset uint16
}

// myConn is a logged-in connection.
type myConn struct {
	c       net.Conn
	r       *bufio.Reader
	seq     byte
	version string // the server's, as its handshake says
	secure  bool   // over TLS or a unix socket, where a password may go in the clear
	broken  bool   // a read or write failed half way: only closing is left
}

// myError is an error the server sent.
type myError struct {
	code  uint16
	state string
	msg   string
}

func (e *myError) Error() string {
	if e.state != "" {
		return fmt.Sprintf("ERROR %d (%s): %s", e.code, e.state, e.msg)
	}
	return fmt.Sprintf("ERROR %d: %s", e.code, e.msg)
}

// myDial connects and logs in, with ctx's deadline for all of it.
func myDial(ctx context.Context, cfg *myConfig) (m *myConn, err error) {
	if cfg.network == "unix" && outboundRestricted {
		return nil, errors.New("a socket on the server is internal to it: an organization's sources may not reach it")
	}
	d := outboundDialer()
	c, err := d.DialContext(ctx, cfg.network, cfg.addr)
	if err != nil {
		return nil, err
	}
	m = &myConn{c: c, r: bufio.NewReader(c), secure: cfg.network == "unix"}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	stop := m.watch(ctx)
	defer stop()
	if err := m.login(cfg); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("connecting took too long: %w", ctx.Err())
		}
		return nil, err
	}
	return m, nil
}

// watch makes reads and writes give up once ctx ends (so ctx.Err says why); the function it returns stops watching.
func (m *myConn) watch(ctx context.Context) func() {
	m.c.SetDeadline(time.Time{})
	stop := context.AfterFunc(ctx, func() { m.c.SetDeadline(time.Unix(1, 0)) })
	return func() { stop() }
}

func (m *myConn) login(cfg *myConfig) error {
	p, err := m.read()
	if err != nil {
		return err
	}
	if p[0] == 0xff {
		return myErr(p)
	}
	if p[0] != 10 {
		return fmt.Errorf("the server speaks protocol %d, not MySQL's 10", p[0])
	}
	r := &myReader{b: p, i: 1}
	m.version = r.cstring()
	r.skip(4) // the connection's id
	scramble := bytes.Clone(r.bytes(8))
	r.skip(1)
	caps := uint32(r.u16())
	plugin := ""
	if r.more() {
		r.skip(1 + 2) // its character set and status
		caps |= uint32(r.u16()) << 16
		n := int(r.u8())
		r.skip(10)
		if caps&mySecureConn != 0 {
			rest := r.bytes(max(13, n-8))
			scramble = append(scramble, bytes.TrimRight(rest, "\x00")...)
		}
		if caps&myPluginAuth != 0 {
			plugin = r.cstring()
		}
	}
	if r.err != nil {
		return errors.New("the server's greeting is cut short")
	}
	if caps&myProtocol41 == 0 {
		return errors.New("the server is older than MySQL 4.1, which UniDash doesn't speak")
	}
	mine := uint32(myLongPassword | myLongFlag | myProtocol41 | myTransactions | mySecureConn | myPluginAuth | myPluginAuthLenc)
	if cfg.database != "" {
		mine |= myConnectWithDB
	}
	mine &= caps // what the server has too
	if cfg.tls != "false" && caps&mySSL != 0 {
		if err := m.startTLS(cfg, mine|mySSL); err != nil {
			return err
		}
		mine |= mySSL
	} else if cfg.tls == "true" || cfg.tls == "skip-verify" || cfg.ca != "" {
		return errors.New("the server doesn't offer TLS, and the DSN asks for it")
	}
	if plugin == "" {
		plugin = "mysql_native_password"
	}
	auth, err := m.authData(plugin, scramble, cfg.password)
	if err != nil {
		return err
	}
	var b []byte
	b = binary.LittleEndian.AppendUint32(b, mine)
	b = binary.LittleEndian.AppendUint32(b, myMaxBytes)
	b = append(b, myUTF8MB4)
	b = append(b, make([]byte, 23)...)
	b = append(append(b, cfg.user...), 0)
	if mine&myPluginAuthLenc != 0 {
		b = appendLenc(b, uint64(len(auth)))
	} else {
		b = append(b, byte(len(auth)))
	}
	b = append(b, auth...)
	if mine&myConnectWithDB != 0 {
		b = append(append(b, cfg.database...), 0)
	}
	if mine&myPluginAuth != 0 {
		b = append(append(b, plugin...), 0)
	}
	if err := m.write(b); err != nil {
		return err
	}
	return m.authResult(plugin, scramble, cfg.password)
}

// startTLS asks for TLS and starts it, verifying the server's certificate unless the DSN says not to.
func (m *myConn) startTLS(cfg *myConfig, caps uint32) error {
	var b []byte
	b = binary.LittleEndian.AppendUint32(b, caps)
	b = binary.LittleEndian.AppendUint32(b, myMaxBytes)
	b = append(b, myUTF8MB4)
	b = append(b, make([]byte, 23)...)
	if err := m.write(b); err != nil {
		return err
	}
	tc := &tls.Config{ServerName: cfg.host, InsecureSkipVerify: cfg.tls != "true" && cfg.ca == ""}
	if cfg.ca != "" {
		pemBytes, err := os.ReadFile(cfg.ca)
		if err != nil {
			return fmt.Errorf("the DSN's ca: %w", err)
		}
		tc.RootCAs = x509.NewCertPool()
		if !tc.RootCAs.AppendCertsFromPEM(pemBytes) {
			return fmt.Errorf("the DSN's ca: %s has no PEM certificates", cfg.ca)
		}
	}
	t := tls.Client(&peekedConn{m.c, m.r}, tc) // through the reader, which may hold the first bytes already
	if err := t.Handshake(); err != nil {
		return fmt.Errorf("TLS: %w", err)
	}
	m.c, m.r, m.secure = t, bufio.NewReader(t), true
	return nil
}

// authData is what a login plugin sends first: the password scrambled with the server's random bytes.
func (m *myConn) authData(plugin string, scramble []byte, pw string) ([]byte, error) {
	switch plugin {
	case "mysql_native_password":
		return nativeScramble(scramble, pw), nil
	case "caching_sha2_password":
		return sha2Scramble(scramble, pw), nil
	case "mysql_clear_password":
		if !m.secure {
			return nil, errors.New("the server asks for the password in the clear, which UniDash only sends over TLS or a socket")
		}
		return append([]byte(pw), 0), nil
	}
	return nil, fmt.Errorf("the server asks for %s logins, which UniDash doesn't do: give its user mysql_native_password or caching_sha2_password", plugin)
}

// authResult reads the server's answers to a login until it's in or out: switching plugins, and caching_sha2's fast
// and full logins.
func (m *myConn) authResult(plugin string, scramble []byte, pw string) error {
	askedKey := false
	for range 5 {
		p, err := m.read()
		if err != nil {
			return err
		}
		switch p[0] {
		case 0x00:
			return nil
		case 0xff:
			return myErr(p)
		case 0xfe: // another plugin, with its own random bytes
			r := &myReader{b: p, i: 1}
			plugin = r.cstring()
			scramble = bytes.TrimRight(p[r.i:], "\x00")
			auth, err := m.authData(plugin, scramble, pw)
			if err != nil {
				return err
			}
			if err := m.write(auth); err != nil {
				return err
			}
		case 0x01:
			if plugin != "caching_sha2_password" || len(p) < 2 {
				return errors.New("the server's login answer makes no sense")
			}
			switch {
			case askedKey: // its public key, to send the password with
				enc, err := rsaPassword(p[1:], scramble, pw)
				if err != nil {
					return err
				}
				if err := m.write(enc); err != nil {
					return err
				}
			case p[1] == 3: // fast login done: the OK comes next
			case p[1] == 4 && m.secure: // a full login: the password itself, safe here
				if err := m.write(append([]byte(pw), 0)); err != nil {
					return err
				}
			case p[1] == 4:
				askedKey = true
				if err := m.write([]byte{2}); err != nil {
					return err
				}
			default:
				return errors.New("the server's login answer makes no sense")
			}
		default:
			return errors.New("the server's login answer makes no sense")
		}
	}
	return errors.New("the login goes round in circles")
}

// nativeScramble is mysql_native_password's: SHA1(password) XOR SHA1(scramble + SHA1(SHA1(password))).
func nativeScramble(scramble []byte, pw string) []byte {
	if pw == "" {
		return nil
	}
	h1 := sha1.Sum([]byte(pw))
	h2 := sha1.Sum(h1[:])
	h := sha1.New()
	h.Write(scramble[:min(20, len(scramble))])
	h.Write(h2[:])
	out := h.Sum(nil)
	for i := range out {
		out[i] ^= h1[i]
	}
	return out
}

// sha2Scramble is caching_sha2_password's: SHA256(password) XOR SHA256(SHA256(SHA256(password)) + scramble).
func sha2Scramble(scramble []byte, pw string) []byte {
	if pw == "" {
		return nil
	}
	m1 := sha256.Sum256([]byte(pw))
	m2 := sha256.Sum256(m1[:])
	h := sha256.New()
	h.Write(m2[:])
	h.Write(scramble)
	m3 := h.Sum(nil)
	for i := range m1 {
		m1[i] ^= m3[i]
	}
	return m1[:]
}

// rsaPassword is the password for a full login without TLS: XORed with the scramble and encrypted with the server's
// public key (RSA-OAEP), so only the server reads it.
func rsaPassword(pemKey, scramble []byte, pw string) ([]byte, error) {
	block, _ := pem.Decode(pemKey)
	if block == nil {
		return nil, errors.New("the server's public key isn't PEM")
	}
	var pub *rsa.PublicKey
	if k, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		pub, _ = k.(*rsa.PublicKey)
	} else if k, err := x509.ParsePKCS1PublicKey(block.Bytes); err == nil {
		pub = k
	}
	if pub == nil || len(scramble) == 0 {
		return nil, errors.New("the server's public key isn't an RSA key")
	}
	plain := append([]byte(pw), 0)
	for i := range plain {
		plain[i] ^= scramble[i%len(scramble)]
	}
	return rsa.EncryptOAEP(sha1.New(), rand.Reader, pub, plain, nil)
}

// read reads one packet, joining one split for being 16 MB or more.
func (m *myConn) read() ([]byte, error) {
	var p []byte
	for {
		var h [4]byte
		if _, err := io.ReadFull(m.r, h[:]); err != nil {
			m.broken = true
			return nil, err
		}
		n := int(h[0]) | int(h[1])<<8 | int(h[2])<<16
		if h[3] != m.seq {
			m.broken = true
			return nil, errors.New("the server's packets are out of order")
		}
		m.seq++
		if len(p)+n > myMaxBytes {
			m.broken = true
			return nil, errMyTooBig
		}
		start := len(p)
		p = append(p, make([]byte, n)...)
		if _, err := io.ReadFull(m.r, p[start:]); err != nil {
			m.broken = true
			return nil, err
		}
		if n < 0xffffff {
			if len(p) == 0 {
				m.broken = true
				return nil, errors.New("the server sent an empty packet")
			}
			return p, nil
		}
	}
}

// write sends one packet, split into parts under 16 MB.
func (m *myConn) write(p []byte) error {
	for {
		n := min(len(p), 0xffffff)
		b := append([]byte{byte(n), byte(n >> 8), byte(n >> 16), m.seq}, p[:n]...)
		m.seq++
		if _, err := m.c.Write(b); err != nil {
			m.broken = true
			return err
		}
		p = p[n:]
		if n < 0xffffff {
			return nil
		}
	}
}

// command starts a command: its packets count from 0.
func (m *myConn) command(cmd byte, arg string) error {
	m.seq = 0
	return m.write(append([]byte{cmd}, arg...))
}

// exec runs a statement that gives no rows, like SET.
func (m *myConn) exec(ctx context.Context, q string) error {
	_, _, _, err := m.query(ctx, q, 0)
	return err
}

// ping checks the connection with COM_PING.
func (m *myConn) ping(ctx context.Context) error {
	stop := m.watch(ctx)
	defer stop()
	if err := m.command(0x0e, ""); err != nil {
		return err
	}
	p, err := m.read()
	if err != nil {
		return err
	}
	if p[0] == 0xff {
		return myErr(p)
	}
	return nil
}

// query runs one statement with COM_QUERY: its columns, its first keep rows (every one for keep < 0), and how many
// it gave. A result over 16 MB is an error.
func (m *myConn) query(ctx context.Context, q string, keep int) (cols []myCol, rows [][]any, n int, err error) {
	if m.broken {
		return nil, nil, 0, errors.New("the connection broke")
	}
	stop := m.watch(ctx)
	defer stop()
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = fmt.Errorf("it took too long: %w", ctx.Err())
		}
	}()
	if err := m.command(0x03, q); err != nil {
		return nil, nil, 0, err
	}
	p, err := m.read()
	if err != nil {
		return nil, nil, 0, err
	}
	switch p[0] {
	case 0x00:
		return nil, nil, 0, nil
	case 0xff:
		return nil, nil, 0, myErr(p)
	case 0xfb: // LOCAL INFILE: never asked for, so refused with an empty file
		if err := m.write(nil); err != nil {
			return nil, nil, 0, err
		}
		if p, err = m.read(); err == nil && p[0] == 0xff {
			err = myErr(p)
		}
		return nil, nil, 0, errors.Join(errors.New("the server asked for a file from here, which UniDash refuses"), err)
	}
	r := &myReader{b: p}
	count := r.lenc()
	if r.err != nil || count == 0 || count > 4096 {
		m.broken = true
		return nil, nil, 0, errors.New("the server's answer makes no sense")
	}
	for range count {
		if p, err = m.read(); err != nil {
			return nil, nil, 0, err
		}
		cols = append(cols, parseMyCol(p))
	}
	if p, err = m.read(); err != nil { // the EOF after the columns
		return nil, nil, 0, err
	}
	total := 0
	for {
		if p, err = m.read(); err != nil {
			return nil, nil, 0, err
		}
		if p[0] == 0xfe && len(p) < 9 {
			return cols, rows, n, nil
		}
		if p[0] == 0xff {
			return nil, nil, 0, myErr(p)
		}
		if total += len(p); total > myMaxBytes {
			m.broken = true // the rest of the rows are still on their way
			return nil, nil, 0, errMyTooBig
		}
		n++
		if keep >= 0 && len(rows) >= keep {
			continue
		}
		row, err := parseMyRow(p, cols)
		if err != nil {
			m.broken = true
			return nil, nil, 0, err
		}
		rows = append(rows, row)
	}
}

// Close says goodbye and closes the connection.
func (m *myConn) Close() error {
	if !m.broken {
		m.c.SetDeadline(time.Now().Add(time.Second))
		m.command(0x01, "")
	}
	return m.c.Close()
}

func parseMyCol(p []byte) myCol {
	r := &myReader{b: p}
	for range 4 { // catalog, schema, table, original table
		r.str()
	}
	c := myCol{name: string(r.str())}
	r.str() // original name
	r.lenc()
	c.charset = r.u16()
	r.skip(4) // length
	c.typ = r.u8()
	c.flags = r.u16()
	return c
}

func parseMyRow(p []byte, cols []myCol) ([]any, error) {
	r := &myReader{b: p}
	row := make([]any, len(cols))
	for i, c := range cols {
		if r.i < len(p) && p[r.i] == 0xfb {
			r.i++
			continue // NULL
		}
		b := r.str()
		if r.err != nil {
			return nil, errors.New("a row is cut short")
		}
		row[i] = myValue(c, b)
	}
	return row, nil
}

// myValue is a text-protocol value as what its column's type says: numbers, times (taken as UTC), text, and bytes
// that aren't text as 0x… hex.
func myValue(c myCol, b []byte) any {
	s := string(b)
	switch c.typ {
	case 1, 2, 3, 8, 9, 13: // TINYINT, SMALLINT, INT, BIGINT, MEDIUMINT, YEAR
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			return u
		}
	case 4, 5, 0, 246: // FLOAT, DOUBLE, DECIMAL
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsInf(f, 0) {
			return f
		}
	case 7, 10, 12, 14, 17, 18: // TIMESTAMP, DATE, DATETIME
		for _, layout := range []string{"2006-01-02 15:04:05.999999", "2006-01-02"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t
			}
		}
	case 16: // BIT, big-endian
		if len(b) <= 8 {
			var n uint64
			for _, x := range b {
				n = n<<8 | uint64(x)
			}
			return int64(n)
		}
	}
	if c.charset == myBinary && !utf8.Valid(b) {
		return "0x" + hex.EncodeToString(b)
	}
	return s
}

func myErr(p []byte) error {
	r := &myReader{b: p, i: 1}
	e := &myError{code: r.u16()}
	if r.i < len(p) && p[r.i] == '#' && len(p) >= r.i+6 {
		e.state = string(p[r.i+1 : r.i+6])
		r.i += 6
	}
	if r.i <= len(p) {
		e.msg = string(p[r.i:])
	}
	return e
}

// appendLenc appends a length-encoded integer.
func appendLenc(b []byte, n uint64) []byte {
	switch {
	case n < 251:
		return append(b, byte(n))
	case n < 1<<16:
		return append(b, 0xfc, byte(n), byte(n>>8))
	case n < 1<<24:
		return append(b, 0xfd, byte(n), byte(n>>8), byte(n>>16))
	}
	return binary.LittleEndian.AppendUint64(append(b, 0xfe), n)
}

// myReader reads a packet's fields; past its end it notes an error and gives zeros.
type myReader struct {
	b   []byte
	i   int
	err error
}

func (r *myReader) more() bool { return r.i < len(r.b) }

func (r *myReader) bytes(n int) []byte {
	if n < 0 || r.i+n > len(r.b) {
		r.err, r.i = io.ErrUnexpectedEOF, len(r.b)
		return nil
	}
	r.i += n
	return r.b[r.i-n : r.i]
}

func (r *myReader) skip(n int) { r.bytes(n) }

func (r *myReader) u8() byte {
	if b := r.bytes(1); b != nil {
		return b[0]
	}
	return 0
}

func (r *myReader) u16() uint16 {
	if b := r.bytes(2); b != nil {
		return binary.LittleEndian.Uint16(b)
	}
	return 0
}

func (r *myReader) cstring() string {
	j := bytes.IndexByte(r.b[min(r.i, len(r.b)):], 0)
	if j < 0 { // some servers end the last one with the packet
		s := string(r.b[min(r.i, len(r.b)):])
		r.i = len(r.b)
		return s
	}
	s := string(r.b[r.i : r.i+j])
	r.i += j + 1
	return s
}

func (r *myReader) lenc() uint64 {
	switch x := r.u8(); x {
	case 0xfc:
		return uint64(r.u16())
	case 0xfd:
		if b := r.bytes(3); b != nil {
			return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16
		}
	case 0xfe:
		if b := r.bytes(8); b != nil {
			return binary.LittleEndian.Uint64(b)
		}
	case 0xfb, 0xff:
		r.err = errors.New("not a length")
	default:
		return uint64(x)
	}
	return 0
}

func (r *myReader) str() []byte {
	n := r.lenc()
	if n > uint64(len(r.b)) {
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	return r.bytes(int(n))
}
