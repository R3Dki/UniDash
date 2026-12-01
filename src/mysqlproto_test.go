package unidash

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeMy is a MySQL server as far as the protocol goes, checking logins the way a server does (from the hashes it
// would store, not the client's own code) and answering queries from a table of results.
type fakeMy struct {
	t       *testing.T
	ln      net.Listener
	version string
	plugin  string // what its greeting offers
	users   map[string]fakeUser
	tls     *tls.Config // nil: it doesn't offer TLS
	key     *rsa.PrivateKey
	cached  bool // caching_sha2's fast login works (the server has the password's hash cached)
	answers map[string][][]byte

	mu   sync.Mutex
	seen []string // statements run, and how each login went
}

type fakeUser struct{ plugin, password string }

type fakeMyConn struct {
	c   net.Conn
	r   *bufio.Reader
	seq byte
	tls bool
}

func (c *fakeMyConn) read() ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(c.r, h[:]); err != nil {
		return nil, err
	}
	n := int(h[0]) | int(h[1])<<8 | int(h[2])<<16
	c.seq = h[3] + 1
	p := make([]byte, n)
	_, err := io.ReadFull(c.r, p)
	return p, err
}

func (c *fakeMyConn) write(p []byte) {
	n := len(p)
	c.c.Write(append([]byte{byte(n), byte(n >> 8), byte(n >> 16), c.seq}, p...))
	c.seq++
}

func myOK() []byte  { return []byte{0, 0, 0, 2, 0, 0, 0} }
func myEOF() []byte { return []byte{0xfe, 0, 0, 2, 0} }

func myErrPacket(code uint16, state, msg string) []byte {
	b := binary.LittleEndian.AppendUint16([]byte{0xff}, code)
	return append(append(append(b, '#'), state...), msg...)
}

func lencStr(b []byte, s string) []byte { return append(appendLenc(b, uint64(len(s))), s...) }

// fakeResult is a result set's packets: columns of a name and type, and rows of text, nil being NULL.
func fakeResult(cols []myCol, rows [][]any) [][]byte {
	out := [][]byte{appendLenc(nil, uint64(len(cols)))}
	for _, c := range cols {
		b := lencStr(nil, "def")
		for _, s := range []string{"shop", "t", "t", c.name, c.name} {
			b = lencStr(b, s)
		}
		b = append(b, 0x0c)
		cs := c.charset
		if cs == 0 {
			cs = myUTF8MB4
		}
		b = binary.LittleEndian.AppendUint16(b, cs)
		b = binary.LittleEndian.AppendUint32(b, 255)
		b = append(b, c.typ)
		b = binary.LittleEndian.AppendUint16(b, c.flags)
		b = append(b, 0, 0, 0)
		out = append(out, b)
	}
	out = append(out, myEOF())
	for _, r := range rows {
		var b []byte
		for _, v := range r {
			if v == nil {
				b = append(b, 0xfb)
			} else {
				b = lencStr(b, v.(string))
			}
		}
		out = append(out, b)
	}
	return append(out, myEOF())
}

// newFakeMy starts a fake server, set up by setup before it takes connections.
func newFakeMy(t *testing.T, setup func(f *fakeMy)) *fakeMy {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeMy{t: t, ln: ln, version: "8.0.36", plugin: "caching_sha2_password", users: map[string]fakeUser{}, answers: map[string][][]byte{}}
	t.Cleanup(func() { ln.Close() })
	setup(f)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeMy) note(s string) {
	f.mu.Lock()
	f.seen = append(f.seen, s)
	f.mu.Unlock()
}

func (f *fakeMy) saw() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

func (f *fakeMy) dsn(user, pw, query string) string {
	return "mysql://" + user + ":" + pw + "@" + f.ln.Addr().String() + "/shop" + query
}

func (f *fakeMy) serve(raw net.Conn) {
	defer raw.Close()
	raw.SetDeadline(time.Now().Add(10 * time.Second))
	c := &fakeMyConn{c: raw, r: bufio.NewReader(raw)}
	scramble := make([]byte, 20)
	for i := range scramble {
		scramble[i] = byte('A' + i) // printable, no NUL, as servers make them
	}
	caps := uint32(myLongPassword | myLongFlag | myConnectWithDB | myProtocol41 | myTransactions | mySecureConn | myPluginAuth | myPluginAuthLenc)
	if f.tls != nil {
		caps |= mySSL
	}
	g := append([]byte{10}, f.version...)
	g = append(g, 0, 7, 0, 0, 0)
	g = append(g, scramble[:8]...)
	g = append(g, 0)
	g = binary.LittleEndian.AppendUint16(g, uint16(caps))
	g = append(g, myUTF8MB4, 2, 0)
	g = binary.LittleEndian.AppendUint16(g, uint16(caps>>16))
	g = append(g, 21)
	g = append(g, make([]byte, 10)...)
	g = append(append(g, scramble[8:]...), 0)
	g = append(append(g, f.plugin...), 0)
	c.write(g)
	p, err := c.read()
	if err != nil {
		return
	}
	if len(p) == 32 && binary.LittleEndian.Uint32(p)&mySSL != 0 {
		t := tls.Server(&peekedConn{raw, c.r}, f.tls) // the client's hello may be in the reader already
		if t.Handshake() != nil {
			return
		}
		c.c, c.r, c.tls = t, bufio.NewReader(t), true
		if p, err = c.read(); err != nil {
			return
		}
	}
	r := &myReader{b: p}
	ccaps := binary.LittleEndian.Uint32(r.bytes(4))
	r.skip(4 + 1 + 23)
	user := r.cstring()
	auth := r.str()
	db := ""
	if ccaps&myConnectWithDB != 0 {
		db = r.cstring()
	}
	plugin := r.cstring()
	f.note("login " + user + " db=" + db + " plugin=" + plugin)
	u, ok := f.users[user]
	if !ok {
		c.write(myErrPacket(1045, "28000", "Access denied for user '"+user+"'"))
		return
	}
	if plugin != u.plugin { // switch it to the user's own, with new random bytes
		scramble = []byte("zyxwvutsrqponmlkjihg")
		c.write(append(append(append([]byte{0xfe}, u.plugin...), 0), append(scramble, 0)...))
		if auth, err = c.read(); err != nil {
			return
		}
		f.note("switched to " + u.plugin)
	}
	good := false
	switch u.plugin {
	case "mysql_native_password":
		stage2 := sha1.Sum(func() []byte { h := sha1.Sum([]byte(u.password)); return h[:] }())
		h := sha1.New()
		h.Write(scramble)
		h.Write(stage2[:])
		x := h.Sum(nil)
		if len(auth) == 20 {
			for i := range x {
				x[i] ^= auth[i]
			}
			got := sha1.Sum(x)
			good = got == stage2
		} else {
			good = u.password == "" && len(auth) == 0
		}
	case "caching_sha2_password":
		m1 := sha256.Sum256([]byte(u.password))
		m2 := sha256.Sum256(m1[:])
		h := sha256.New()
		h.Write(m2[:])
		h.Write(scramble)
		x := h.Sum(nil)
		fast := false
		if len(auth) == 32 {
			for i := range x {
				x[i] ^= auth[i]
			}
			got := sha256.Sum256(x)
			fast = got == m2
		}
		switch {
		case f.cached && fast:
			c.write([]byte{1, 3})
			f.note("fast login")
			good = true
		case !fast:
		case c.tls:
			c.write([]byte{1, 4})
			p, err := c.read()
			if err != nil {
				return
			}
			good = string(p) == u.password+"\x00"
			f.note("full login in the clear")
		default:
			c.write([]byte{1, 4})
			p, err := c.read()
			if err != nil || string(p) != "\x02" {
				return
			}
			der, _ := x509.MarshalPKIXPublicKey(&f.key.PublicKey)
			c.write(append([]byte{1}, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})...))
			if p, err = c.read(); err != nil {
				return
			}
			plain, err := rsa.DecryptOAEP(sha1.New(), nil, f.key, p, nil)
			if err != nil {
				return
			}
			for i := range plain {
				plain[i] ^= scramble[i%len(scramble)]
			}
			good = string(plain) == u.password+"\x00"
			f.note("full login with the RSA key")
		}
	}
	if !good {
		c.write(myErrPacket(1045, "28000", "Access denied for user '"+user+"'"))
		return
	}
	c.write(myOK())
	for {
		p, err := c.read()
		if err != nil || len(p) == 0 {
			return
		}
		switch p[0] {
		case 0x01:
			f.note("quit")
			return
		case 0x0e:
			c.write(myOK())
		case 0x03:
			q := string(p[1:])
			f.note(q)
			switch {
			case strings.HasPrefix(q, "SET "):
				c.write(myOK())
			case q == "LOAD":
				c.write(append([]byte{0xfb}, "/etc/passwd"...))
				if p, err := c.read(); err != nil || len(p) != 0 {
					f.note("sent a file")
					return
				}
				c.write(myErrPacket(1148, "42000", "no file, no load"))
			case q == "HANG":
				time.Sleep(3 * time.Second)
			case f.answers[q] != nil:
				for _, b := range f.answers[q] {
					c.write(b)
				}
			default:
				c.write(myErrPacket(1064, "42000", "You have an error in your SQL syntax near '"+q+"'"))
			}
		}
	}
}

func (f *fakeMy) answer(q string, packets [][]byte) { f.answers[q] = packets }

func TestMyDSN(t *testing.T) {
	t.Parallel()
	c, err := parseMyDSN("mysql://re%27ader:p%40ss:w%2F@db.example:3307/shop?tls=skip-verify")
	if err != nil || c.user != "re'ader" || c.password != "p@ss:w/" || c.addr != "db.example:3307" || c.database != "shop" || c.tls != "skip-verify" || c.host != "db.example" {
		t.Fatalf("%+v %v", c, err)
	}
	if c, _ := parseMyDSN("mariadb://u@db"); c.addr != "db:3306" || c.tls != "preferred" || c.password != "" {
		t.Errorf("defaults: %+v", c)
	}
	if c, _ := parseMyDSN("mysql://u:p@localhost/shop?socket=/run/mysqld/mysqld.sock"); c.network != "unix" || c.addr != "/run/mysqld/mysqld.sock" {
		t.Errorf("socket: %+v", c)
	}
	for _, bad := range []string{"postgres://u:secret@db/shop", "mysql://u:secret@/shop", "mysql://u:secret@db/shop?tls=maybe", "mysql://u:sec ret@db:x/shop", "u:secret@db"} {
		if _, err := parseMyDSN(bad); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func myDialTest(t *testing.T, dsn string) (*myDB, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return myOpen(ctx, dsn)
}

func TestMyLogins(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tc, _, err := serverTLS(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name      string
		plugin    string // the greeting's
		user      fakeUser
		cached    bool
		tls       bool
		query     string
		wantNotes []string
		wantErr   string
	}{
		{name: "native", plugin: "mysql_native_password", user: fakeUser{"mysql_native_password", "s3cret"}, query: "?tls=false"},
		{name: "native, switched to", plugin: "caching_sha2_password", user: fakeUser{"mysql_native_password", "s3cret"}, wantNotes: []string{"switched to mysql_native_password"}},
		{name: "caching_sha2, fast", user: fakeUser{"caching_sha2_password", "s3cret"}, cached: true, wantNotes: []string{"fast login"}},
		{name: "caching_sha2, full with the RSA key", user: fakeUser{"caching_sha2_password", "s3cret"}, wantNotes: []string{"full login with the RSA key"}},
		{name: "caching_sha2, full over TLS", user: fakeUser{"caching_sha2_password", "s3cret"}, tls: true, wantNotes: []string{"full login in the clear"}},
		{name: "caching_sha2, switched to", plugin: "mysql_native_password", user: fakeUser{"caching_sha2_password", "s3cret"}, cached: true, wantNotes: []string{"switched to caching_sha2_password", "fast login"}},
		{name: "an empty password", plugin: "mysql_native_password", user: fakeUser{"mysql_native_password", ""}},
		{name: "a wrong password", user: fakeUser{"caching_sha2_password", "other"}, cached: true, wantErr: "ERROR 1045 (28000): Access denied for user 'reader'"},
		{name: "TLS asked for, not offered", user: fakeUser{"caching_sha2_password", "s3cret"}, query: "?tls=true", wantErr: "doesn't offer TLS"},
		{name: "TLS verified with its own authority", user: fakeUser{"caching_sha2_password", "s3cret"}, tls: true, query: "?ca=" + dir + "/tls.crt", wantNotes: []string{"full login in the clear"}},
		{name: "TLS verified fails on a self-signed certificate", user: fakeUser{"caching_sha2_password", "s3cret"}, tls: true, query: "?tls=true", wantErr: "TLS:"},
		{name: "a plugin it doesn't do", user: fakeUser{"client_ed25519", "s3cret"}, wantErr: "client_ed25519 logins"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeMy(t, func(f *fakeMy) {
				f.plugin = cmpOrS(c.plugin, f.plugin)
				f.users["reader"] = c.user
				f.cached, f.key = c.cached, key
				if c.tls {
					f.tls = tc
				}
			})
			pw := "s3cret"
			if c.user.password == "" {
				pw = ""
			}
			db, err := myDialTest(t, f.dsn("reader", pw, c.query))
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) || strings.Contains(err.Error(), "s3cret") {
					t.Fatalf("got %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			db.close()
			time.Sleep(50 * time.Millisecond) // for the quit to arrive
			saw := strings.Join(f.saw(), "\n")
			for _, n := range append(c.wantNotes, "login reader db=shop", "SET SESSION TRANSACTION READ ONLY", "SET SESSION max_execution_time = 45000", "quit") {
				if !strings.Contains(saw, n) {
					t.Errorf("no %q in\n%s", n, saw)
				}
			}
			if c.tls != db.m.secure {
				t.Errorf("secure: %v", db.m.secure)
			}
		})
	}
}

func TestMyQueries(t *testing.T) {
	t.Parallel()
	f := newFakeMy(t, func(f *fakeMy) {
		f.version = "5.5.5-10.11.6-MariaDB-0+deb12u1"
		f.users["reader"] = fakeUser{"mysql_native_password", "pw"}
		f.plugin = "mysql_native_password"
		f.answer("SELECT *", fakeResult([]myCol{
			{name: "id", typ: 8}, {name: "big", typ: 8, flags: 32}, {name: "price", typ: 246}, {name: "ratio", typ: 5}, {name: "at", typ: 12},
			{name: "day", typ: 10}, {name: "name", typ: 253}, {name: "blob", typ: 252, charset: myBinary}, {name: "flag", typ: 16}, {name: "took", typ: 11},
		}, [][]any{
			{"1", "18446744073709551615", "12.50", "0.25", "2026-11-29 08:30:00.5", "2026-11-29", "a\tb", "\xff\x00", "\x01", "01:02:03"},
			{"-2", nil, nil, "1e3", "0000-00-00 00:00:00", nil, "", "text", "\x00\x01", nil},
			{"3", "0", "0", "0", nil, nil, "x", "", "\x00", nil},
		}))
		f.answer("SELECT empty", fakeResult([]myCol{{name: "n", typ: 3}}, nil))
	})
	db, err := myDialTest(t, f.dsn("reader", "pw", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	if db.server() != "MariaDB 10.11.6" {
		t.Errorf("server: %q", db.server())
	}
	ctx := context.Background()
	cols, rows, n, err := db.query(ctx, "SELECT *", 2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 || len(rows) != 2 || strings.Join(cols, ",") != "id,big,price,ratio,at,day,name,blob,flag,took" {
		t.Fatalf("%v %d rows of %d", cols, len(rows), n)
	}
	want := []any{int64(1), uint64(18446744073709551615), 12.5, 0.25, time.Date(2026, 11, 29, 8, 30, 0, 5e8, time.UTC),
		time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC), "a\tb", "0xff00", int64(1), "01:02:03"}
	for i, v := range want {
		if rows[0][i] != v {
			t.Errorf("%s: %#v, want %#v", cols[i], rows[0][i], v)
		}
	}
	if r := rows[1]; r[0] != int64(-2) || r[1] != nil || r[3] != 1000.0 || r[4] != "0000-00-00 00:00:00" || r[6] != "" || r[7] != "text" || r[8] != int64(1) {
		t.Errorf("second row: %#v", r)
	}
	if _, rows, n, err := db.query(ctx, "SELECT empty", -1); err != nil || n != 0 || len(rows) != 0 {
		t.Errorf("empty: %v %d %v", rows, n, err)
	}
	if _, _, _, err := db.query(ctx, "SELECT nope", -1); err == nil || err.Error() != "ERROR 1064 (42000): You have an error in your SQL syntax near 'SELECT nope'" {
		t.Errorf("error: %v", err)
	}
	if _, _, _, err := db.query(ctx, "LOAD", -1); err == nil || !strings.Contains(err.Error(), "asked for a file") || !db.alive() {
		t.Errorf("local infile: %v", err)
	}
	if err := db.ping(ctx); err != nil {
		t.Error(err)
	}
	tctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, _, _, err := db.query(tctx, "HANG", -1); !errors.Is(err, context.DeadlineExceeded) || db.alive() {
		t.Errorf("a query that takes too long: %v, alive %v", err, db.alive())
	}
	saw := strings.Join(f.saw(), "\n")
	if !strings.Contains(saw, "SET SESSION max_statement_time = 45") || strings.Contains(saw, "sent a file") {
		t.Errorf("MariaDB's timeout, and no file:\n%s", saw)
	}
}

func TestMyTooBig(t *testing.T) {
	t.Parallel()
	row := strings.Repeat("x", 1<<20)
	rows := make([][]any, 17)
	for i := range rows {
		rows[i] = []any{row}
	}
	f := newFakeMy(t, func(f *fakeMy) {
		f.users["reader"] = fakeUser{"caching_sha2_password", "pw"}
		f.cached = true
		f.answer("SELECT big", fakeResult([]myCol{{name: "x", typ: 253}}, rows))
	})
	db, err := myDialTest(t, f.dsn("reader", "pw", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	if _, _, _, err := db.query(context.Background(), "SELECT big", 1); err != errMyTooBig || db.alive() {
		t.Errorf("%v, alive %v", err, db.alive())
	}
}
