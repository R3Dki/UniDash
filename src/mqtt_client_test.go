package unidash

import (
	"bufio"
	"context"
	"encoding/binary"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMQTTClient: the client against a broker of the test's own: CONNECT with the credentials, a topic refused,
// QoS 2 taken once however often it comes, QoS 1 acknowledged, and connecting again when the broker goes.
func TestMQTTClient(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fail := make(chan string, 8)
	expect := func(r *bufio.Reader, nc net.Conn, typ byte) []byte {
		nc.SetReadDeadline(time.Now().Add(5 * time.Second))
		head, body, err := mqttRead(r, 1<<20)
		if err != nil || head>>4 != typ {
			fail <- fmt.Sprintf("the fake broker wanted a packet of type %d, got %#x (%v)", typ, head, err)
		}
		return body
	}
	go func() {
		for round := range 2 {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			r := bufio.NewReader(nc)
			cp, err := mqttParseConnect(expect(r, nc, mqttCONNECT))
			if err != nil || cp.user == nil || *cp.user != "u" || string(cp.pass) != "pw" || !cp.clean || cp.keepalive != 60 {
				fail <- fmt.Sprintf("CONNECT: %+v %v", cp, err)
			}
			nc.Write(mqttPacket(mqttCONNACK<<4, []byte{0, 0}))
			id, filters, qos, _ := mqttParseSubscribe(expect(r, nc, mqttSUBSCRIBE), true)
			if len(filters) != 2 || filters[1] != "bad/#" || qos[0] != 1 {
				fail <- fmt.Sprintf("SUBSCRIBE %q %v", filters, qos)
			}
			nc.Write(mqttPacket(mqttSUBACK<<4, mqttID(id), []byte{1, 0x80}))
			if round == 1 {
				nc.Write((&mqttMsg{topic: "a/z", payload: []byte("again")}).packet(0, false, false, 0))
				defer nc.Close()
				break
			}
			p := (&mqttMsg{topic: "a/x", payload: []byte("hello")}).packet(2, false, false, 9)
			nc.Write(p)
			expect(r, nc, mqttPUBREC)
			p[0] |= 8
			nc.Write(p)
			expect(r, nc, mqttPUBREC)
			nc.Write(mqttPacket(mqttPUBREL<<4|2, mqttID(9)))
			expect(r, nc, mqttPUBCOMP)
			nc.Write((&mqttMsg{topic: "a/y", payload: []byte(`{"v":1}`)}).packet(1, true, false, 10))
			if body := expect(r, nc, mqttPUBACK); binary.BigEndian.Uint16(body) != 10 {
				fail <- "PUBACK"
			}
			nc.Close() // the broker restarts
		}
		time.Sleep(time.Second)
	}()
	o := &mqttOpts{addr: ln.Addr().String(), id: "c", user: "u", pass: "pw", clean: true, keepalive: time.Minute, size: 1 << 20}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got := make(chan string, 8)
	sctx, stop := context.WithCancel(ctx)
	defer stop()
	go o.subscribe(sctx, []string{"a/#", "bad/#"}, 1, func(m *mqttMsg) { got <- m.topic + "=" + string(m.payload) })
	var all []string
	for len(all) < 3 {
		select {
		case s := <-got:
			all = append(all, s)
		case f := <-fail:
			t.Fatal(f)
		case <-ctx.Done():
			t.Fatalf("got %q", all)
		}
	}
	if strings.Join(all, " ") != `a/x=hello a/y={"v":1} a/z=again` {
		t.Errorf("got %q", all)
	}
	select {
	case s := <-got:
		t.Errorf("more: %s", s)
	case <-time.After(100 * time.Millisecond):
	}
	stop()

	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	go func() {
		for _, code := range []byte{5, 0} {
			nc, err := ln2.Accept()
			if err != nil {
				return
			}
			r := bufio.NewReader(nc)
			expect(r, nc, mqttCONNECT)
			nc.Write(mqttPacket(mqttCONNACK<<4, []byte{0, code}))
			if code == 0 {
				head, body, _ := mqttRead(r, 1<<20)
				m, id, err := mqttParsePublish(head, body)
				if err != nil || m.qos != 2 || !m.retain || string(m.payload) != "on" {
					fail <- "PUBLISH"
				}
				nc.Write(mqttPacket(mqttPUBREC<<4, mqttID(id)))
				expect(r, nc, mqttPUBREL)
				nc.Write(mqttPacket(mqttPUBCOMP<<4, mqttID(id)))
				expect(r, nc, mqttDISCONNECT)
			}
			nc.Close()
		}
	}()
	o.addr = ln2.Addr().String()
	m := &mqttMsg{topic: "plug/1/set", payload: []byte("on"), qos: 2, retain: true}
	if err := o.publish(ctx, m); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Errorf("refused: %v", err)
	}
	if err := o.publish(ctx, m); err != nil {
		t.Errorf("QoS 2: %v", err)
	}
	select {
	case f := <-fail:
		t.Error(f)
	default:
	}
}

func TestMQTTOutbound(t *testing.T) {
	outboundRestricted = true
	defer func() { outboundRestricted = false }()
	_, err := mqttConnect(context.Background(), &mqttOpts{addr: "127.0.0.1:1883", keepalive: time.Minute})
	if err == nil || !strings.Contains(err.Error(), "internal to the server") {
		t.Errorf("loopback, restricted: %v", err)
	}
}

func TestMQTTFlags(t *testing.T) {
	t.Setenv("SETTING_PASSWORD", "pw")
	for _, c := range []struct{ args, broker, want string }{
		{"-username u", "mqtts://broker.lan", "broker.lan:8883"},
		{"-username u", "mqtt://broker.lan", "broker.lan:1883"},
		{"", "mqtt://u@[::1]:1999", "[::1]:1999"},
		{"", "mqtt://broker.lan", "a password needs a username"},
		{"-username u", "mqtt://u:secret@broker.lan", "put the password in $SETTING_PASSWORD"},
		{"-username u", "http://broker.lan", "write the broker as"},
		{"-username u", "mqtt://[bad", "write the broker as"},
		{"-username u -clean=false", "mqtt://broker.lan", "needs a -client-id"},
		{"-username u -ca /nonexistent", "mqtts://broker.lan", "no such file"},
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		opts := mqttClientFlags(fs, "", "")
		fs.Parse(strings.Fields(c.args))
		o, err := opts(c.broker)
		if err == nil && o.addr != c.want || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: %+v %v", c.args, c.broker, o, err)
		}
	}
	t.Setenv("SETTING_USERS", "")
	f := filepath.Join(t.TempDir(), "users")
	os.WriteFile(f, []byte("# devices\nplug:p:w:d\n\nsensor: x \n"), 0o600)
	if u, err := mqttUsers(f); err != nil || u["plug"] != "p:w:d" || u["sensor"] != " x " || len(u) != 2 {
		t.Errorf("users: %q %v", u, err)
	}
	os.WriteFile(f, []byte("nocolon\n"), 0o600)
	if _, err := mqttUsers(f); err == nil {
		t.Error("a line without a password taken")
	}
}
