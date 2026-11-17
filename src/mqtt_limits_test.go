package unidash

// What MQTT clients may cost the broker: connections, idle ones, packet size, subscriptions, messages in flight and
// waiting, memory; and a fuzzer feeding it anything.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestMQTTLimits(t *testing.T) {
	lim := mqttDefaultLimits
	lim.HostConns, lim.Idle = 2, 2*time.Second
	addr, _, _ := startBrokerT(t, lim, nil)
	c1, _ := dialMQTTT(t, addr), dialMQTTT(t, addr)
	if c3 := dialMQTTT(t, addr); !c3.closed(time.Second) {
		t.Error("a third client from one address taken")
	}
	start := time.Now()
	if !c1.closed(4*time.Second) || time.Since(start) < time.Second {
		t.Errorf("a client that doesn't CONNECT is let go after -idle, not %v", time.Since(start))
	}

	lim = mqttDefaultLimits
	lim.Size, lim.Subs, lim.Inflight, lim.Queue = 1024, 2, 2, 3
	addr, _, b := startBrokerT(t, lim, nil)
	b.lim.Memory = 4000 // under what the flag allows
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	o := testOptsT(addr, "pub")
	o.user, o.pass = "", ""

	k := dialMQTTT(t, addr)
	k.connectT("k", true, 1, "", "", nil)
	start = time.Now()
	if !k.closed(4*time.Second) || time.Since(start) < time.Second {
		t.Errorf("keepalive 1s: let go after %v", time.Since(start))
	}

	big := dialMQTTT(t, addr)
	big.connectT("big", true, 0, "", "", nil)
	big.send((&mqttMsg{topic: "a", payload: make([]byte, 2000)}).packet(0, false, false, 0))
	if !big.closed(time.Second) {
		t.Error("a packet over -max-size taken")
	}

	slow := dialMQTTT(t, addr)
	slow.connectT("slow", true, 0, "", "", nil)
	if codes := slow.subscribeT(1, 1, "f/#", "a/#/b", "g/#", "h/#"); !bytes.Equal(codes, []byte{1, 0x80, 1, 0x80}) {
		t.Errorf("past -max-subs and a bad filter: SUBACK %x", codes)
	}
	for i := range 6 {
		if err := o.publish(ctx, &mqttMsg{topic: "f/x", payload: []byte{byte('0' + i)}, qos: 1}); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for {
		var ids []uint16
		for {
			head, body, ok := slow.next(300 * time.Millisecond)
			if !ok {
				break
			}
			m, id, err := mqttParsePublish(head, body)
			if err != nil {
				t.Fatal(err)
			}
			got, ids = append(got, string(m.payload)), append(ids, id)
		}
		if len(ids) > lim.Inflight {
			t.Errorf("%d messages in flight at once", len(ids))
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			slow.send(mqttPacket(mqttPUBACK<<4, mqttID(id)))
		}
	}
	if strings.Join(got, "") != "01234" {
		t.Errorf("2 in flight and 3 queued: got %q", got)
	}

	for i := range 10 {
		if err := o.publish(ctx, &mqttMsg{topic: fmt.Sprintf("r/%d", i), payload: make([]byte, 900), retain: true}); err != nil {
			t.Fatal(err)
		}
	}
	rs := dialMQTTT(t, addr)
	rs.connectT("rs", true, 0, "", "", nil)
	rs.subscribeT(1, 0, "r/#")
	n := 0
	for !rs.quiet(300 * time.Millisecond) {
		n++
	}
	b.mu.Lock()
	used := b.used
	b.mu.Unlock()
	if n != 3 || used > b.lim.Memory { // 967 bytes each and 48 for its place: 3 fit, and queued for rs, 48 bytes more each
		t.Errorf("3 retained messages fit in -max-memory, not %d (%d bytes kept)", n, used)
	}
	rs.nc.Close()
	waitForT(t, "rs gone", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.sessions["rs"] == nil })
	b.mu.Lock()
	used = b.used
	b.mu.Unlock()
	if used != 3*(967+mqttEntryCost) {
		t.Errorf("%d bytes kept, not the 3 retained messages' only", used)
	}
}

// TestMQTTSessionsKept: sessions of clients away are kept up to -max-conns of them, the oldest dropped first.
func TestMQTTSessionsKept(t *testing.T) {
	lim := mqttDefaultLimits
	lim.Conns = 2
	addr, _, b := startBrokerT(t, lim, nil)
	for _, id := range []string{"s1", "s2", "s3"} {
		c := dialMQTTT(t, addr)
		c.connectT(id, false, 0, "", "", nil)
		c.send(mqttPacket(mqttDISCONNECT << 4))
		c.closed(time.Second)
		time.Sleep(10 * time.Millisecond)
	}
	waitForT(t, "s1 dropped", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return len(b.sessions) == 2 && b.sessions["s1"] == nil && b.sessions["s3"] != nil
	})
}

// FuzzMQTTBroker: whatever a client sends, the broker answers or lets it go, in bounded time and memory.
func FuzzMQTTBroker(f *testing.F) {
	conn := mqttPacket(mqttCONNECT<<4, connectBodyT("MQTT", 4, "f", false, 10, "", "", &mqttMsg{topic: "w", payload: []byte("x"), retain: true}))
	sub := mqttPacket(mqttSUBSCRIBE<<4|2, append(mqttStr(mqttID(1), "#"), 2))
	pub := (&mqttMsg{topic: "a/b", payload: []byte("1")}).packet(2, true, false, 5)
	f.Add(bytes.Join([][]byte{conn, sub, pub, pub, mqttPacket(mqttPUBREL<<4|2, mqttID(5)), mqttPacket(mqttPUBACK<<4, mqttID(1)),
		mqttPacket(mqttPUBREC<<4, mqttID(2)), mqttPacket(mqttUNSUBSCRIBE<<4|2, mqttStr(mqttID(2), "#")), mqttPacket(mqttPINGREQ << 4)}, nil))
	f.Add(bytes.Join([][]byte{conn, (&mqttMsg{topic: "r", payload: []byte("1")}).packet(1, true, false, 1), sub, mqttPacket(mqttDISCONNECT << 4)}, nil))
	f.Add(mqttPacket(mqttCONNECT<<4, connectBodyT("MQTT", 5, "", true, 0, "", "", nil)))
	f.Fuzz(func(t *testing.T, in []byte) {
		b, _ := newMQTTBroker(mqttDefaultLimits, []string{"#"}, rcvFuzzOut())
		boundedT(t, "mqtt broker", rcvFuzzMost(len(in)), rcvFuzzTime, func() {
			for range 2 { // the second time, to a session kept
				client, server := net.Pipe()
				done := make(chan struct{})
				go func() { b.conn(server); close(done) }()
				go io.Copy(io.Discard, client)
				client.SetWriteDeadline(time.Now().Add(time.Second))
				client.Write(in)
				client.Close()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					buf := make([]byte, 1<<20)
					t.Fatalf("stuck on %x:\n%s", in, buf[:runtime.Stack(buf, true)])
				}
			}
		})
	})
}
