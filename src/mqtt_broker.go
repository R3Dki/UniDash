package unidash

// The MQTT broker of "unidash receive mqtt -listen": small but real, for devices that publish to a broker (Shelly,
// Tasmota, ESPHome, Zigbee2MQTT): users with passwords, QoS 0 to 2, retained messages, wills, wildcards, sessions
// kept for clients away and taken over by client id. It keeps everything in memory, as Mosquitto does by default.

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

// mqttLimits are what clients may cost the broker, as anyone who can reach its port may connect.
type mqttLimits struct {
	Conns     int           // clients at once, and sessions kept for clients away
	HostConns int           // clients from one address
	Size      int           // bytes of a packet
	Idle      time.Duration // without a packet (a client's keepalive and a half, if shorter), and to connect in
	Subs      int           // subscriptions of a client
	Inflight  int           // QoS 1 and 2 messages to a client not yet acknowledged, and from it not yet released
	Queue     int           // messages waiting for a client
	Memory    int64         // bytes of messages kept: retained and waiting, for all clients
}

var mqttDefaultLimits = mqttLimits{Conns: 1024, HostConns: 64, Size: 1 << 20, Idle: 5 * time.Minute, Subs: 1000,
	Inflight: 32, Queue: 1000, Memory: 128 << 20}

const mqttWriteTime = 30 * time.Second // a client must take what's sent to it in this, or it's let go

type mqttBroker struct {
	lim     mqttLimits
	users   map[string]string // name → password; without any, anyone may connect
	printed []string          // topic filters of the messages printed
	out     *rcvOut

	mu       sync.Mutex
	sessions map[string]*mqttSession
	retained map[string]*mqttMsg
	used     int64 // bytes of the messages kept (cost)
}

type mqttSession struct {
	id       string
	user     string // who made it: another user can't take it over
	clean    bool
	subs     map[string]byte // filter → QoS granted
	conn     *mqttConn       // nil while the client is away
	queue    []mqttOut       // to send
	inflight []*mqttOut      // sent, not yet acknowledged
	nextID   uint16
	got      map[uint16]bool // QoS 2 messages taken from the client, until it releases them
	away     time.Time
}

// mqttOut is a message on its way to a client.
type mqttOut struct {
	m        *mqttMsg
	qos      byte
	retain   bool
	id       uint16
	released bool      // QoS 2: PUBREC came and PUBREL went, waiting for PUBCOMP
	on       *mqttConn // the connection it was last sent on
}

type mqttConn struct {
	nc   net.Conn
	wmu  sync.Mutex
	w    *bufio.Writer
	kick chan struct{} // there's more to send
	done chan struct{}
	sess *mqttSession
	will *mqttMsg
}

func newMQTTBroker(lim mqttLimits, printed []string, out *rcvOut) (*mqttBroker, error) {
	switch {
	case lim.Conns < 1 || lim.HostConns < 1:
		return nil, errors.New("-max-conns and -host-conns are 1 at least")
	case lim.Idle < time.Second:
		return nil, errors.New("-idle is a second at least")
	case lim.Subs < 1 || lim.Inflight < 1 || lim.Inflight > 65535 || lim.Queue < 1:
		return nil, errors.New("-max-subs and -queue are 1 at least, -inflight 1 to 65535")
	case lim.Memory < 1<<20:
		return nil, errors.New("-max-memory is 1 MB at least")
	case lim.Size < 1<<10 || lim.Size > 256<<20:
		return nil, errors.New("-max-size is 1 KB to 256 MB")
	}
	return &mqttBroker{lim: lim, printed: printed, out: out, sessions: map[string]*mqttSession{}, retained: map[string]*mqttMsg{}}, nil
}

// serve takes clients on ln until ctx ends, so many at once and from one address.
func (b *mqttBroker) serve(ctx context.Context, ln net.Listener) error {
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	var mu sync.Mutex
	conns, hosts := 0, map[string]int{}
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			time.Sleep(50 * time.Millisecond) // out of file descriptors, say
			continue
		}
		from := rcvHost(nc.RemoteAddr())
		mu.Lock()
		ok := conns < b.lim.Conns && hosts[from] < b.lim.HostConns
		if ok {
			conns++
			hosts[from]++
		}
		mu.Unlock()
		if !ok {
			rcvWarn("receive mqtt: a client from %s refused: over -max-conns (%d) or -host-conns (%d)", from, b.lim.Conns, b.lim.HostConns)
			nc.Close()
			continue
		}
		wg.Go(func() {
			defer func() {
				mu.Lock()
				conns--
				if hosts[from]--; hosts[from] == 0 {
					delete(hosts, from)
				}
				mu.Unlock()
			}()
			stop := context.AfterFunc(ctx, func() { nc.Close() })
			defer stop()
			b.conn(nc)
		})
	}
}

func (c *mqttConn) send(pkts ...[]byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.nc.SetWriteDeadline(time.Now().Add(mqttWriteTime))
	for _, p := range pkts {
		c.w.Write(p)
	}
	return c.w.Flush()
}

func (c *mqttConn) wake() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// conn serves one client, from its CONNECT to the end of its connection.
func (b *mqttBroker) conn(nc net.Conn) {
	defer nc.Close()
	nc.SetDeadline(time.Now().Add(min(b.lim.Idle, 30*time.Second))) // the TLS handshake and CONNECT
	r := bufio.NewReader(nc)
	head, body, err := mqttRead(r, b.lim.Size)
	if err != nil || head != mqttCONNECT<<4 {
		return
	}
	c := &mqttConn{nc: nc, w: bufio.NewWriter(nc), kick: make(chan struct{}, 1), done: make(chan struct{})}
	cp, err := mqttParseConnect(body)
	var code byte
	switch {
	case errors.Is(err, errMQTTVersion):
		code = 1
	case err != nil:
		return
	case cp.id == "" && !cp.clean:
		code = 2 // a session kept needs an id to find it again
	default:
		code = b.auth(&cp)
	}
	if code == 4 || code == 5 {
		rcvWarn("receive mqtt: a client from %s refused: %s", rcvHost(nc.RemoteAddr()), mqttRefusals[code])
		time.Sleep(time.Second) // slows guessing passwords
	}
	if code != 0 {
		c.send(mqttPacket(mqttCONNACK<<4, []byte{0, code}))
		return
	}
	if cp.id == "" {
		cp.id = "auto-" + strings.ToLower(rand.Text()[:16])
	}
	present, ok := b.attach(c, &cp)
	if !ok {
		c.send(mqttPacket(mqttCONNACK<<4, []byte{0, 2})) // another user's client id
		return
	}
	ack := []byte{0, 0}
	if present && cp.level == 4 { // 3.1 has no session present flag
		ack[0] = 1
	}
	disconnected := false
	if c.send(mqttPacket(mqttCONNACK<<4, ack)) == nil {
		var wg sync.WaitGroup
		wg.Go(func() { b.writer(c) })
		c.wake()
		disconnected = b.read(c, r, cp.keepalive)
		close(c.done)
		nc.Close()
		wg.Wait()
	}
	b.detach(c, disconnected)
}

// auth checks a CONNECT's username and password: 0 lets it in, else the return code refusing it.
func (b *mqttBroker) auth(cp *mqttConnectPkt) byte {
	if len(b.users) == 0 {
		return 0
	}
	if cp.user == nil {
		return 5 // not authorized
	}
	want, ok := b.users[*cp.user]
	if subtle.ConstantTimeCompare([]byte(want), cp.pass) != 1 || !ok || !cp.hasPass {
		return 4 // bad username or password
	}
	return 0
}

// attach gives c its client's session: the one kept, unless either asks for a clean one. A client still connected
// with that id is let go, without its will: it would come after the new connection's messages, saying it's gone.
// Another user's session isn't taken (ok false).
func (b *mqttBroker) attach(c *mqttConn, cp *mqttConnectPkt) (present, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	user := ""
	if cp.user != nil {
		user = *cp.user
	}
	s := b.sessions[cp.id]
	if s != nil && s.user != user {
		return false, false
	}
	if s != nil && s.conn != nil {
		s.conn.will = nil
		s.conn.nc.Close()
	}
	if s != nil && (cp.clean || s.clean) {
		b.drop(s)
		s = nil
	}
	if s == nil {
		s = &mqttSession{id: cp.id, user: user, subs: map[string]byte{}, got: map[uint16]bool{}}
		b.sessions[cp.id] = s
	} else {
		present = true
	}
	s.clean, s.conn = cp.clean, c
	c.sess, c.will = s, cp.will
	return present, true
}

// detach ends c's part in its session: a clean one goes, a kept one waits for its client (the oldest kept go past
// -max-conns of them). Unless the client said DISCONNECT, its will is published.
func (b *mqttBroker) detach(c *mqttConn, disconnected bool) {
	b.mu.Lock()
	if s := c.sess; s != nil && s.conn == c {
		s.conn = nil
		if s.clean {
			b.drop(s)
		} else {
			s.away = time.Now()
			var away []*mqttSession
			for _, s := range b.sessions {
				if s.conn == nil {
					away = append(away, s)
				}
			}
			slices.SortFunc(away, func(x, y *mqttSession) int { return x.away.Compare(y.away) })
			for _, s := range away[:max(len(away)-b.lim.Conns, 0)] {
				b.drop(s)
			}
		}
	}
	will := c.will
	b.mu.Unlock()
	if !disconnected && will != nil {
		b.publish(will)
	}
}

// keep counts a message kept once more against -max-memory, under b.mu: the message itself the first time, however
// many sessions and the retained ones share it, and a little for each place. false: there's no room for it.
func (b *mqttBroker) keep(m *mqttMsg) bool {
	c := int64(mqttEntryCost)
	if m.refs == 0 {
		c += m.cost()
	}
	if b.used+c > b.lim.Memory {
		return false
	}
	b.used += c
	m.refs++
	return true
}

// free is the reverse of keep.
func (b *mqttBroker) free(m *mqttMsg) {
	b.used -= mqttEntryCost
	if m.refs--; m.refs == 0 {
		b.used -= m.cost()
	}
}

const mqttEntryCost = 48 // bytes of a place a message is kept in

// drop forgets a session, freeing what it kept.
func (b *mqttBroker) drop(s *mqttSession) {
	for _, o := range s.queue {
		b.free(o.m)
	}
	for _, o := range s.inflight {
		b.free(o.m)
	}
	s.queue, s.inflight, s.conn = nil, nil, nil
	if b.sessions[s.id] == s {
		delete(b.sessions, s.id)
	}
}

// read takes c's packets until the client disconnects (true) or the connection fails or breaks the protocol.
func (b *mqttBroker) read(c *mqttConn, r *bufio.Reader, keepalive uint16) (disconnected bool) {
	idle := b.lim.Idle
	if k := time.Duration(keepalive) * 1500 * time.Millisecond; k > 0 && k < idle {
		idle = k
	}
	for {
		c.nc.SetReadDeadline(time.Now().Add(idle))
		head, body, err := mqttRead(r, b.lim.Size)
		if errors.Is(err, errMQTTSize) {
			rcvWarn("receive mqtt: client %q let go: %v (-max-size)", c.sess.id, err)
		}
		if err != nil || !mqttFlagsOK(head) {
			return false
		}
		switch head >> 4 {
		case mqttPUBLISH:
			err = b.took(c, head, body)
		case mqttPUBACK, mqttPUBREC, mqttPUBREL, mqttPUBCOMP:
			err = b.acked(c, head>>4, body)
		case mqttSUBSCRIBE:
			err = b.subscribe(c, body)
		case mqttUNSUBSCRIBE:
			err = b.unsubscribe(c, body)
		case mqttPINGREQ:
			err = c.send(mqttPacket(mqttPINGRESP << 4))
		case mqttDISCONNECT:
			return true
		default: // CONNECT again, or what only brokers send
			return false
		}
		if err != nil {
			return false
		}
	}
}

// took takes a client's PUBLISH. A QoS 2 one is published once, however often it comes before its PUBREL.
func (b *mqttBroker) took(c *mqttConn, head byte, body []byte) error {
	m, id, err := mqttParsePublish(head, body)
	if err != nil {
		return err
	}
	switch m.qos {
	case 0:
		b.publish(&m)
		return nil
	case 1:
		b.publish(&m)
		return c.send(mqttPacket(mqttPUBACK<<4, mqttID(id)))
	}
	b.mu.Lock()
	s := c.sess
	again := s.got[id]
	full := !again && len(s.got) >= b.lim.Inflight
	if !again && !full {
		s.got[id] = true
	}
	b.mu.Unlock()
	if full {
		return fmt.Errorf("over %d QoS 2 messages not released", b.lim.Inflight)
	}
	if !again {
		b.publish(&m)
	}
	return c.send(mqttPacket(mqttPUBREC<<4, mqttID(id)))
}

// publish prints a message if a -topic matches it, keeps it if it's retained (an empty one removes the topic's), and
// queues it for every session subscribed, at the QoS of its highest matching subscription or the message's if lower.
func (b *mqttBroker) publish(m *mqttMsg) {
	if slices.ContainsFunc(b.printed, func(f string) bool { return mqttMatch(f, m.topic) }) {
		b.out.mqtt(m)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if m.retain {
		if old := b.retained[m.topic]; old != nil {
			b.free(old)
			delete(b.retained, m.topic)
		}
		if len(m.payload) > 0 {
			if b.keep(m) {
				b.retained[m.topic] = m
			} else {
				rcvWarn("receive mqtt: messages kept are over -max-memory (%d MB): %s isn't retained", b.lim.Memory>>20, m.topic)
			}
		}
	}
	// shortcut: every subscription is matched against every message; a topic tree when brokers carry many thousands.
	for _, s := range b.sessions {
		qos := -1
		for f, q := range s.subs {
			if int(q) > qos && mqttMatch(f, m.topic) {
				qos = int(q)
			}
		}
		if qos >= 0 {
			b.enqueue(s, m, min(m.qos, byte(qos)), false)
		}
	}
}

// enqueue queues a message for a session, under b.mu. One for a client away waits only if it's QoS 1 or 2.
func (b *mqttBroker) enqueue(s *mqttSession, m *mqttMsg, qos byte, retain bool) {
	if s.conn == nil && qos == 0 {
		return
	}
	if len(s.queue) >= b.lim.Queue || !b.keep(m) {
		rcvWarn("receive mqtt: client %q is away or too slow, and messages to it are dropped (-queue %d, -max-memory %d MB)", s.id, b.lim.Queue, b.lim.Memory>>20)
		return
	}
	s.queue = append(s.queue, mqttOut{m: m, qos: qos, retain: retain})
	if s.conn != nil {
		s.conn.wake()
	}
}

// writer sends c's client its messages as they're queued.
func (b *mqttBroker) writer(c *mqttConn) {
	for {
		select {
		case <-c.kick:
		case <-c.done:
			return
		}
		for {
			pkts := b.next(c)
			if len(pkts) == 0 {
				break
			}
			if c.send(pkts...) != nil {
				c.nc.Close()
				return
			}
		}
	}
}

// next takes what's to send to c's client, about mqttBatch bytes of it: first what it hadn't acknowledged on another
// connection (marked as sent again), then queued messages while it may have more in flight.
func (b *mqttBroker) next(c *mqttConn) (pkts [][]byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := c.sess
	if s.conn != c {
		return nil
	}
	size := 0
	add := func(o *mqttOut, p []byte) {
		o.on, size = c, size+len(p)
		pkts = append(pkts, p)
	}
	for _, o := range s.inflight {
		if size >= mqttBatch {
			return pkts
		}
		if o.on != c && o.released {
			add(o, mqttPacket(mqttPUBREL<<4|2, mqttID(o.id)))
		} else if o.on != c {
			add(o, o.m.packet(o.qos, o.retain, true, o.id))
		}
	}
	for len(s.queue) > 0 && size < mqttBatch {
		o := s.queue[0]
		if o.qos > 0 && len(s.inflight) >= b.lim.Inflight {
			break
		}
		s.queue[0] = mqttOut{}
		s.queue = s.queue[1:]
		if o.qos == 0 {
			b.free(o.m)
		} else {
			o.id = s.newID()
			s.inflight = append(s.inflight, &o)
		}
		add(&o, o.m.packet(o.qos, o.retain, false, o.id))
	}
	return pkts
}

const mqttBatch = 256 << 10 // bytes written to a client at once

// newID is a packet id not in flight.
func (s *mqttSession) newID() uint16 {
	for {
		if s.nextID++; s.nextID != 0 && !slices.ContainsFunc(s.inflight, func(o *mqttOut) bool { return o.id == s.nextID }) {
			return s.nextID
		}
	}
}

// acked takes a PUBACK, PUBREC or PUBCOMP of a message sent to the client, or a PUBREL of one it sent.
func (b *mqttBroker) acked(c *mqttConn, typ byte, body []byte) error {
	if len(body) != 2 {
		return errMQTT
	}
	id := binary.BigEndian.Uint16(body)
	b.mu.Lock()
	s := c.sess
	var reply []byte
	switch typ {
	case mqttPUBREL:
		delete(s.got, id)
		reply = mqttPacket(mqttPUBCOMP<<4, body)
	case mqttPUBREC:
		for _, o := range s.inflight {
			if o.id == id && o.qos == 2 {
				o.released = true
			}
		}
		reply = mqttPacket(mqttPUBREL<<4|2, body)
	default:
		qos := map[byte]byte{mqttPUBACK: 1, mqttPUBCOMP: 2}[typ]
		if i := slices.IndexFunc(s.inflight, func(o *mqttOut) bool { return o.id == id && o.qos == qos }); i >= 0 {
			b.free(s.inflight[i].m)
			s.inflight = slices.Delete(s.inflight, i, i+1)
			c.wake()
		}
	}
	b.mu.Unlock()
	if reply != nil {
		return c.send(reply)
	}
	return nil
}

// subscribe takes a SUBSCRIBE, answers it, and queues the retained messages its filters match.
func (b *mqttBroker) subscribe(c *mqttConn, body []byte) error {
	id, filters, qos, err := mqttParseSubscribe(body, true)
	if err != nil {
		return err
	}
	codes := make([]byte, len(filters))
	b.mu.Lock()
	s := c.sess
	for i, f := range filters {
		if _, had := s.subs[f]; !mqttTopicOK(f, true) || !had && len(s.subs) >= b.lim.Subs {
			codes[i] = 0x80
			rcvWarn("receive mqtt: client %q asked for a bad topic filter, or over -max-subs (%d) subscriptions", s.id, b.lim.Subs)
			continue
		}
		s.subs[f], codes[i] = qos[i], qos[i]
	}
	b.mu.Unlock()
	if err := c.send(mqttPacket(mqttSUBACK<<4, mqttID(id), codes)); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, f := range filters {
		if codes[i] == 0x80 {
			continue
		}
		for t, m := range b.retained {
			if mqttMatch(f, t) {
				b.enqueue(s, m, min(m.qos, codes[i]), true)
			}
		}
	}
	return nil
}

func (b *mqttBroker) unsubscribe(c *mqttConn, body []byte) error {
	id, filters, _, err := mqttParseSubscribe(body, false)
	if err != nil {
		return err
	}
	b.mu.Lock()
	for _, f := range filters {
		delete(c.sess.subs, f)
	}
	b.mu.Unlock()
	return c.send(mqttPacket(mqttUNSUBACK<<4, mqttID(id)))
}

// mqttParseSubscribe reads a SUBSCRIBE (filters each with its QoS) or an UNSUBSCRIBE (filters alone).
func mqttParseSubscribe(body []byte, sub bool) (id uint16, filters []string, qos []byte, err error) {
	d := mqttDec{b: body}
	id = d.u16()
	for !d.bad && len(d.b) > 0 {
		filters = append(filters, d.str())
		if sub {
			if qos = append(qos, d.u8()); qos[len(qos)-1] > 2 {
				d.bad = true
			}
		}
	}
	if d.bad || id == 0 || len(filters) == 0 {
		return 0, nil, nil, errMQTT
	}
	return id, filters, qos, nil
}
