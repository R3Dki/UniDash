package unidash

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestMQTTTopics(t *testing.T) {
	for _, c := range []struct {
		f, t string
		want bool
	}{
		{"#", "a/b", true}, {"#", "$SYS/x", false}, {"+/b", "$SYS/b", false}, {"$SYS/#", "$SYS/x", true},
		{"a/#", "a", true}, {"a/#", "a/b/c", true}, {"a/+", "a", false}, {"a/+", "a/b", true}, {"a/+", "a/b/c", false},
		{"+", "a", true}, {"+", "a/b", false}, {"a/+/c", "a//c", true}, {"a/b", "a/b", true}, {"a/b", "a/b/", false},
		{"a/b", "a", false}, {"+/+", "/a", true}, {"/+", "/a", true}, {"a/b/#", "a/b", true}, {"a/b/#", "a/c", false},
	} {
		if got := mqttMatch(c.f, c.t); got != c.want {
			t.Errorf("%q matches %q: %v", c.f, c.t, got)
		}
	}
	for _, f := range []string{"a/#", "#", "+", "a/+/b", "+/+", "/", "a b/c"} {
		if !mqttTopicOK(f, true) {
			t.Errorf("filter %q refused", f)
		}
	}
	for _, f := range []string{"a#", "a/#/b", "a+", "", "a/b#", "a/\x00", "\xff"} {
		if mqttTopicOK(f, true) {
			t.Errorf("filter %q taken", f)
		}
	}
	if !mqttTopicOK("a/b", false) || mqttTopicOK("a/+", false) || mqttTopicOK("a/#", false) || mqttTopicOK("", false) {
		t.Error("topic names: wildcards and empty ones are refused, the rest taken")
	}
}

func TestMQTTPackets(t *testing.T) {
	for _, n := range []int{0, 127, 128, 16383, 16384, 2097151, 2097152} {
		p := mqttPacket(0x30, make([]byte, n))
		head, body, err := mqttRead(bufio.NewReader(bytes.NewReader(p)), 4<<20)
		want := 2 + map[bool]int{true: 1}[n >= 128] + map[bool]int{true: 1}[n >= 16384] + map[bool]int{true: 1}[n >= 2097152]
		if err != nil || head != 0x30 || len(body) != n || len(p)-n != want {
			t.Errorf("%d bytes: %x %d %v (a header of %d bytes, not %d)", n, head, len(body), err, len(p)-n, want)
		}
	}
	for _, bad := range [][]byte{{0x30, 0xff, 0xff, 0xff, 0xff, 0x01}, {0x30, 5, 1, 2}, {0x30, 0x80}} {
		if _, _, err := mqttRead(bufio.NewReader(bytes.NewReader(bad)), 1<<20); err == nil {
			t.Errorf("%x: read", bad)
		}
	}
	if _, _, err := mqttRead(bufio.NewReader(bytes.NewReader(mqttPacket(0x30, make([]byte, 2000)))), 1000); !errors.Is(err, errMQTTSize) {
		t.Errorf("a packet over the most: %v", err)
	}
	for head, ok := range map[byte]bool{0x62: true, 0x60: false, 0x82: true, 0x80: false, 0x36: false, 0x3b: true, 0x00: false, 0xf0: false, 0xc0: true, 0xc1: false} {
		if mqttFlagsOK(head) != ok {
			t.Errorf("flags of %#x: want %v", head, ok)
		}
	}

	will := &mqttMsg{topic: "dev/status", payload: []byte("offline"), qos: 1, retain: true}
	cp, err := mqttParseConnect(connectBodyT("MQTT", 4, "id1", false, 30, "u", "p", will))
	if err != nil || cp.level != 4 || cp.clean || cp.keepalive != 30 || cp.id != "id1" || *cp.user != "u" || string(cp.pass) != "p" ||
		cp.will.topic != "dev/status" || string(cp.will.payload) != "offline" || cp.will.qos != 1 || !cp.will.retain {
		t.Errorf("CONNECT: %+v %v", cp, err)
	}
	if cp, err := mqttParseConnect(connectBodyT("MQIsdp", 3, "old", true, 0, "", "", nil)); err != nil || cp.level != 3 || cp.user != nil {
		t.Errorf("3.1's CONNECT: %+v %v", cp, err)
	}
	if _, err := mqttParseConnect(connectBodyT("MQTT", 5, "new", true, 0, "", "", nil)); !errors.Is(err, errMQTTVersion) {
		t.Errorf("MQTT 5: %v", err)
	}
	good := connectBodyT("MQTT", 4, "x", true, 0, "u", "p", will)
	flagsAt := 2 + 4 + 1
	for name, mod := range map[string]func(b []byte) []byte{
		"reserved flag":           func(b []byte) []byte { b[flagsAt] |= 1; return b },
		"password without a user": func(b []byte) []byte { return connectBodyT("MQTT", 4, "x", true, 0, "", "p", nil) },
		"will QoS 3":              func(b []byte) []byte { b[flagsAt] |= 0x18; return b },
		"will flags, no will": func(b []byte) []byte {
			return setFlagsT(connectBodyT("MQTT", 4, "x", true, 0, "", "", nil), flagsAt, 0x20)
		},
		"unknown protocol":     func(b []byte) []byte { return connectBodyT("MQTX", 4, "x", true, 0, "", "", nil) },
		"bytes past the end":   func(b []byte) []byte { return append(b, 0) },
		"cut short":            func(b []byte) []byte { return b[:len(b)-1] },
		"wildcard in the will": func(b []byte) []byte { return connectBodyT("MQTT", 4, "x", true, 0, "", "", &mqttMsg{topic: "a/#"}) },
	} {
		if _, err := mqttParseConnect(mod(bytes.Clone(good))); !errors.Is(err, errMQTT) {
			t.Errorf("%s: %v", name, err)
		}
	}
	m := mqttMsg{topic: "a/b", payload: []byte("x"), qos: 1}
	p := m.packet(1, true, true, 7)
	head, body, _ := mqttRead(bufio.NewReader(bytes.NewReader(p)), 1<<20)
	if got, id, err := mqttParsePublish(head, body); err != nil || id != 7 || got.topic != "a/b" || string(got.payload) != "x" || !got.retain || head&8 == 0 {
		t.Errorf("PUBLISH: %+v %d %v", got, id, err)
	}
	if _, _, err := mqttParsePublish(0x32, append(mqttStr(nil, "a"), 0, 0)); err == nil {
		t.Error("QoS 1 with packet id 0 taken")
	}
	if _, _, err := mqttParsePublish(0x30, mqttStr(nil, "a/+")); err == nil {
		t.Error("a wildcard in a topic name taken")
	}
	if id, f, q, err := mqttParseSubscribe(append(mqttStr(mqttID(3), "a/#"), 2), true); err != nil || id != 3 || f[0] != "a/#" || q[0] != 2 {
		t.Errorf("SUBSCRIBE: %d %v %v %v", id, f, q, err)
	}
	if _, _, _, err := mqttParseSubscribe(append(mqttStr(mqttID(3), "a/#"), 4), true); err == nil {
		t.Error("SUBSCRIBE with reserved QoS bits taken")
	}
}

func setFlagsT(b []byte, at int, f byte) []byte { b[at] |= f; return b }

// connectBodyT is a CONNECT's body.
func connectBodyT(name string, level byte, id string, clean bool, keepalive uint16, user, pass string, will *mqttMsg) []byte {
	flags := byte(0)
	if clean {
		flags |= 2
	}
	pl := mqttStr(nil, id)
	if will != nil {
		flags |= 4 | will.qos<<3
		if will.retain {
			flags |= 0x20
		}
		pl = append(mqttStr(pl, will.topic), mqttStr(nil, string(will.payload))...)
	}
	if user != "" {
		flags |= 0x80
		pl = mqttStr(pl, user)
	}
	if pass != "" {
		flags |= 0x40
		pl = mqttStr(pl, pass)
	}
	vh := append(mqttStr(nil, name), level, flags)
	return append(binary.BigEndian.AppendUint16(vh, keepalive), pl...)
}

func TestMQTTPrint(t *testing.T) {
	var buf bytes.Buffer
	o := &rcvOut{w: bufio.NewWriter(&buf)}
	for payload, want := range map[string]string{
		`{"t": 21.5}`: `"payload":{"t":21.5}`, `21.5`: `"payload":21.5`, `on`: `"payload":"on"`, "\xff\x00": `"payload_base64":"/wA="`,
		``: `"payload":""`, `"quoted"`: `"payload":"quoted"`, "line\nbreak": `"payload":"line\nbreak"`,
	} {
		buf.Reset()
		o.mqtt(&mqttMsg{topic: "a/b", payload: []byte(payload), qos: 1, retain: true})
		line := buf.String()
		if !strings.Contains(line, want) || !strings.Contains(line, `"topic":"a/b","qos":1,"retain":true`) || strings.Count(line, "\n") != 1 || !strings.HasPrefix(line, `{"time":"20`) {
			t.Errorf("%q printed as %s", payload, line)
		}
	}
}

// ---- the broker

// startBrokerT runs a broker on a port of loopback until the test ends.
func startBrokerT(t *testing.T, lim mqttLimits, users map[string]string) (string, *rcvSyncBufT, *mqttBroker) {
	t.Helper()
	out := &rcvSyncBufT{}
	b, err := newMQTTBroker(lim, []string{"#"}, &rcvOut{w: bufio.NewWriter(out)})
	if err != nil {
		t.Fatal(err)
	}
	b.users = users
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { b.serve(ctx, ln); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return ln.Addr().String(), out, b
}

// mqttRawT is a client speaking packets by hand.
type mqttRawT struct {
	t  *testing.T
	nc net.Conn
	r  *bufio.Reader
}

func dialMQTTT(t *testing.T, addr string) *mqttRawT {
	t.Helper()
	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nc.Close() })
	return &mqttRawT{t, nc, bufio.NewReader(nc)}
}

// connectT connects as id, with the users' password if user isn't empty, and returns the CONNACK.
func (c *mqttRawT) connectT(id string, clean bool, keepalive uint16, user, pass string, will *mqttMsg) []byte {
	c.t.Helper()
	c.send(mqttPacket(mqttCONNECT<<4, connectBodyT("MQTT", 4, id, clean, keepalive, user, pass, will)))
	head, body := c.read()
	if head != mqttCONNACK<<4 {
		c.t.Fatalf("got %#x, not CONNACK", head)
	}
	return body
}

func (c *mqttRawT) send(p []byte) {
	c.t.Helper()
	if _, err := c.nc.Write(p); err != nil {
		c.t.Fatal(err)
	}
}

func (c *mqttRawT) read() (byte, []byte) {
	c.t.Helper()
	c.nc.SetReadDeadline(time.Now().Add(5 * time.Second))
	head, body, err := mqttRead(c.r, 1<<20)
	if err != nil {
		c.t.Fatalf("reading: %v", err)
	}
	return head, body
}

// next reads a packet coming within d; ok is false when none came.
func (c *mqttRawT) next(d time.Duration) (head byte, body []byte, ok bool) {
	c.t.Helper()
	c.nc.SetReadDeadline(time.Now().Add(d))
	head, body, err := mqttRead(c.r, 1<<20)
	if ne, isNet := err.(net.Error); isNet && ne.Timeout() {
		return 0, nil, false
	}
	if err != nil {
		c.t.Fatalf("reading: %v", err)
	}
	return head, body, true
}

func (c *mqttRawT) quiet(d time.Duration) bool {
	c.t.Helper()
	_, _, ok := c.next(d)
	return !ok
}

// closed says the broker closes the connection within d.
func (c *mqttRawT) closed(d time.Duration) bool {
	c.nc.SetReadDeadline(time.Now().Add(d))
	for {
		if _, _, err := mqttRead(c.r, 1<<20); err != nil {
			ne, isNet := err.(net.Error)
			return !isNet || !ne.Timeout()
		}
	}
}

func (c *mqttRawT) subscribeT(id uint16, qos byte, filters ...string) []byte {
	c.t.Helper()
	b := mqttID(id)
	for _, f := range filters {
		b = append(mqttStr(b, f), qos)
	}
	c.send(mqttPacket(mqttSUBSCRIBE<<4|2, b))
	head, body := c.read()
	if head != mqttSUBACK<<4 || binary.BigEndian.Uint16(body) != id {
		c.t.Fatalf("got %#x %x, not the SUBACK", head, body)
	}
	return body[2:]
}

// publishT reads a PUBLISH.
func (c *mqttRawT) publishT() (mqttMsg, uint16, byte) {
	c.t.Helper()
	head, body := c.read()
	m, id, err := mqttParsePublish(head, body)
	if head>>4 != mqttPUBLISH || err != nil {
		c.t.Fatalf("got %#x %v, not a PUBLISH", head, err)
	}
	return m, id, head
}

func testOptsT(addr, id string) *mqttOpts {
	return &mqttOpts{addr: addr, id: id, user: "dev", pass: "secret1", clean: true, keepalive: time.Minute, size: 1 << 20}
}

func subscribedT(t *testing.T, b *mqttBroker, id string, n int) {
	t.Helper()
	waitForT(t, id+" subscribed", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		s := b.sessions[id]
		return s != nil && s.conn != nil && len(s.subs) == n
	})
}

func TestMQTTBroker(t *testing.T) {
	addr, out, b := startBrokerT(t, mqttDefaultLimits, map[string]string{"dev": "secret1", "guest": "secret2"})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pub := func(m mqttMsg) {
		t.Helper()
		if err := testOptsT(addr, "pub").publish(ctx, &m); err != nil {
			t.Fatalf("publishing %s: %v", m.topic, err)
		}
	}

	o := testOptsT(addr, "bad")
	o.pass = "nope"
	if _, err := mqttConnect(ctx, o); err == nil || !strings.Contains(err.Error(), "bad username or password") {
		t.Errorf("a wrong password: %v", err)
	}
	o.user, o.pass = "", ""
	if _, err := mqttConnect(ctx, o); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Errorf("no username: %v", err)
	}

	got := make(chan mqttMsg, 64)
	sctx, stop := context.WithCancel(ctx)
	defer stop()
	go testOptsT(addr, "sub").subscribe(sctx, []string{"home/+/temp", "home/#"}, 1, func(m *mqttMsg) {
		got <- mqttMsg{topic: m.topic, payload: bytes.Clone(m.payload), qos: m.qos, retain: m.retain}
	})
	subscribedT(t, b, "sub", 2)
	next := func() mqttMsg {
		t.Helper()
		select {
		case m := <-got:
			return m
		case <-time.After(5 * time.Second):
			t.Fatal("no message came")
		}
		return mqttMsg{}
	}
	pub(mqttMsg{topic: "home/kitchen/temp", payload: []byte("21.5"), qos: 1})
	if m := next(); m.topic != "home/kitchen/temp" || string(m.payload) != "21.5" || m.qos != 1 || m.retain {
		t.Errorf("subscribed: %+v", m)
	}
	pub(mqttMsg{topic: "garden/temp", payload: []byte("x")})
	pub(mqttMsg{topic: "home/light", payload: []byte("on"), retain: true})
	if m := next(); m.topic != "home/light" || m.retain || m.qos != 0 {
		t.Errorf("a topic not matched went, or a live message came retained: %+v", m)
	}
	waitForT(t, "printed", func() bool { return strings.Contains(out.String(), `"topic":"garden/temp"`) })
	if !strings.Contains(out.String(), `"topic":"home/kitchen/temp","qos":1,"retain":false,"payload":21.5`) {
		t.Errorf("printed: %s", out)
	}

	late := dialMQTTT(t, addr)
	late.connectT("late", true, 0, "dev", "secret1", nil)
	if codes := late.subscribeT(1, 2, "home/#"); !bytes.Equal(codes, []byte{2}) {
		t.Errorf("SUBACK %x", codes)
	}
	if m, _, _ := late.publishT(); m.topic != "home/light" || string(m.payload) != "on" || !m.retain {
		t.Errorf("retained: %+v", m)
	}
	pub(mqttMsg{topic: "home/light", retain: true}) // empty: removes it
	if m, _, _ := late.publishT(); m.topic != "home/light" || len(m.payload) != 0 || m.retain {
		t.Errorf("the empty retained one goes to subscribers as a live one: %+v", m)
	}
	if m := next(); m.topic != "home/light" || len(m.payload) != 0 {
		t.Errorf("the empty retained one: %+v", m)
	}
	later := dialMQTTT(t, addr)
	later.connectT("later", true, 0, "dev", "secret1", nil)
	later.subscribeT(1, 0, "home/light")
	if !later.quiet(200 * time.Millisecond) {
		t.Error("a removed retained message came")
	}

	// wills: sent when a client goes without DISCONNECT, retained if asked
	w := dialMQTTT(t, addr)
	w.connectT("w1", true, 0, "dev", "secret1", &mqttMsg{topic: "home/w1/status", payload: []byte("offline"), qos: 1, retain: true})
	w2 := dialMQTTT(t, addr)
	w2.connectT("w2", true, 0, "dev", "secret1", &mqttMsg{topic: "home/w2/status", payload: []byte("offline")})
	w2.send(mqttPacket(mqttDISCONNECT << 4))
	w2.closed(time.Second)
	w.nc.Close()
	if m := next(); m.topic != "home/w1/status" || string(m.payload) != "offline" {
		t.Errorf("will: %+v", m)
	}
	pub(mqttMsg{topic: "home/marker", payload: []byte("m")})
	if m := next(); m.topic != "home/marker" {
		t.Errorf("the will of a client that said DISCONNECT went: %+v", m)
	}
	lw := dialMQTTT(t, addr)
	lw.connectT("lw", true, 0, "dev", "secret1", nil)
	lw.subscribeT(1, 1, "home/w1/status")
	if m, _, _ := lw.publishT(); string(m.payload) != "offline" || !m.retain {
		t.Errorf("a retained will: %+v", m)
	}

	// takeover: the same client id again lets the first go
	a1 := dialMQTTT(t, addr)
	a1.connectT("same", true, 0, "dev", "secret1", nil)
	a2 := dialMQTTT(t, addr)
	a2.connectT("same", true, 0, "dev", "secret1", nil)
	if !a1.closed(2 * time.Second) {
		t.Error("the client taken over is still connected")
	}
	a2.send(mqttPacket(mqttPINGREQ << 4))
	if head, _ := a2.read(); head != mqttPINGRESP<<4 {
		t.Errorf("PINGREQ answered %#x", head)
	}
	// but another user can't take a session over by its client id
	if ack := dialMQTTT(t, addr).connectT("same", true, 0, "guest", "secret2", nil); !bytes.Equal(ack, []byte{0, 2}) {
		t.Errorf("another user's client id: CONNACK %x", ack)
	}
	if a2.quiet(100 * time.Millisecond); a2.closed(100 * time.Millisecond) {
		t.Error("another user let the client go")
	}

	// MQTT 5 is told the version isn't spoken
	v5 := dialMQTTT(t, addr)
	v5.send(mqttPacket(mqttCONNECT<<4, append(connectBodyT("MQTT", 5, "v5", true, 0, "", "", nil), 0)))
	if head, body := v5.read(); head != mqttCONNACK<<4 || !bytes.Equal(body, []byte{0, 1}) || !v5.closed(time.Second) {
		t.Errorf("MQTT 5: %#x %x", head, body)
	}
}

// TestMQTTQoS: QoS 1 messages not acknowledged go again, marked, when the client comes back to its session; QoS 2
// ones are published once however often they come, and each side's PUBREC, PUBREL and PUBCOMP follow.
func TestMQTTQoS(t *testing.T) {
	addr, out, _ := startBrokerT(t, mqttDefaultLimits, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pub := testOptsT(addr, "pub")
	pub.user, pub.pass = "", ""

	d := dialMQTTT(t, addr)
	if ack := d.connectT("d", false, 0, "", "", nil); !bytes.Equal(ack, []byte{0, 0}) {
		t.Errorf("a new session: CONNACK %x", ack)
	}
	d.subscribeT(1, 1, "q/#")
	if err := pub.publish(ctx, &mqttMsg{topic: "q/1", payload: []byte("x"), qos: 1}); err != nil {
		t.Fatal(err)
	}
	m, id, head := d.publishT()
	if m.topic != "q/1" || head != 0x32 || id == 0 {
		t.Fatalf("%+v %d %#x", m, id, head)
	}
	d.nc.Close() // without acknowledging it
	d = dialMQTTT(t, addr)
	if ack := d.connectT("d", false, 0, "", "", nil); !bytes.Equal(ack, []byte{1, 0}) {
		t.Errorf("the session kept: CONNACK %x", ack)
	}
	if m2, id2, head := d.publishT(); m2.topic != "q/1" || id2 != id || head != 0x3a {
		t.Errorf("sent again: %+v %d %#x", m2, id2, head)
	} else {
		d.send(mqttPacket(mqttPUBACK<<4, mqttID(id2)))
	}
	if err := pub.publish(ctx, &mqttMsg{topic: "q/2", payload: []byte("y"), qos: 1}); err != nil {
		t.Fatal(err)
	}
	if m, id3, head := d.publishT(); m.topic != "q/2" || id3 == id || head != 0x32 {
		t.Errorf("the next one: %+v %d %#x", m, id3, head)
	}

	s := dialMQTTT(t, addr)
	s.connectT("s2", true, 0, "", "", nil)
	s.subscribeT(1, 2, "z/#")
	p := dialMQTTT(t, addr)
	p.connectT("p2", true, 0, "", "", nil)
	z := (&mqttMsg{topic: "z/a", payload: []byte("1")}).packet(2, false, false, 7)
	for range 2 {
		p.send(z)
		if head, body := p.read(); head != mqttPUBREC<<4 || binary.BigEndian.Uint16(body) != 7 {
			t.Fatalf("PUBREC: %#x %x", head, body)
		}
	}
	p.send(mqttPacket(mqttPUBREL<<4|2, mqttID(7)))
	if head, body := p.read(); head != mqttPUBCOMP<<4 || binary.BigEndian.Uint16(body) != 7 {
		t.Errorf("PUBCOMP: %#x %x", head, body)
	}
	m, k, head := s.publishT()
	if m.topic != "z/a" || head != 0x34 {
		t.Fatalf("QoS 2 to a subscriber: %+v %#x", m, head)
	}
	s.send(mqttPacket(mqttPUBREC<<4, mqttID(k)))
	if head, body := s.read(); head != mqttPUBREL<<4|2 || binary.BigEndian.Uint16(body) != k {
		t.Errorf("PUBREL: %#x %x", head, body)
	}
	s.send(mqttPacket(mqttPUBCOMP<<4, mqttID(k)))
	p.send((&mqttMsg{topic: "z/b", payload: []byte("2")}).packet(0, false, false, 0))
	if m, _, _ := s.publishT(); m.topic != "z/b" {
		t.Errorf("z/a twice? %+v", m)
	}
	if n := strings.Count(out.String(), `"topic":"z/a"`); n != 1 {
		t.Errorf("z/a printed %d times", n)
	}
}
