package unidash

// MQTT 3.1.1 (and 3.1) for devices that can't run an agent: "unidash receive mqtt" subscribes to a broker the user
// runs (-broker) or is a small broker itself (-listen, mqtt_broker.go), printing each message as one JSON line, and
// "unidash mqtt publish" sends one message, for module actions. MQTT 5 clients are told the version isn't spoken, and
// fall back to 3.1.1, which every device and broker speaks.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	mqttCONNECT = 1 + iota
	mqttCONNACK
	mqttPUBLISH
	mqttPUBACK
	mqttPUBREC
	mqttPUBREL
	mqttPUBCOMP
	mqttSUBSCRIBE
	mqttSUBACK
	mqttUNSUBSCRIBE
	mqttUNSUBACK
	mqttPINGREQ
	mqttPINGRESP
	mqttDISCONNECT
)

var (
	errMQTT        = errors.New("malformed MQTT packet")
	errMQTTVersion = errors.New("an MQTT version other than 3.1.1 and 3.1") // answered with return code 1
	errMQTTSize    = errors.New("a packet over the most")
)

// mqttRead reads one packet, its type and flags in head. One over most bytes is refused before it's read, and a
// long one is grown as it comes, not by the length the sender claims.
func mqttRead(r *bufio.Reader, most int) (head byte, body []byte, err error) {
	if head, err = r.ReadByte(); err != nil {
		return 0, nil, err
	}
	n := 0
	for i := 0; ; i++ {
		c, err := r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		n |= int(c&0x7f) << (7 * i)
		if c&0x80 == 0 {
			break
		}
		if i == 3 {
			return 0, nil, errMQTT
		}
	}
	if n > most {
		return 0, nil, fmt.Errorf("%w: %d bytes, of %d at most", errMQTTSize, n, most)
	}
	if n <= 4096 {
		body = make([]byte, n)
		_, err = io.ReadFull(r, body)
	} else if body, err = io.ReadAll(io.LimitReader(r, int64(n))); err == nil && len(body) < n {
		err = io.ErrUnexpectedEOF
	}
	return head, body, err
}

// mqttFlagsOK checks a packet's type and the flags its first byte must have.
func mqttFlagsOK(head byte) bool {
	switch head >> 4 {
	case 0, 15:
		return false
	case mqttPUBLISH:
		return head&6 != 6 // QoS 3
	case mqttPUBREL, mqttSUBSCRIBE, mqttUNSUBSCRIBE:
		return head&15 == 2
	}
	return head&15 == 0
}

// mqttPacket is a packet: head, the remaining length, and the parts of its body.
func mqttPacket(head byte, parts ...[]byte) []byte {
	n := 0
	for _, b := range parts {
		n += len(b)
	}
	p := append(make([]byte, 0, 5+n), head)
	for {
		c := byte(n & 0x7f)
		if n >>= 7; n > 0 {
			c |= 0x80
		}
		p = append(p, c)
		if n == 0 {
			break
		}
	}
	for _, b := range parts {
		p = append(p, b...)
	}
	return p
}

func mqttStr(b []byte, s string) []byte {
	return append(binary.BigEndian.AppendUint16(b, uint16(len(s))), s...)
}
func mqttID(id uint16) []byte { return binary.BigEndian.AppendUint16(nil, id) }

// mqttDec reads a packet's fields; bad says one was cut short or isn't valid.
type mqttDec struct {
	b   []byte
	bad bool
}

func (d *mqttDec) u8() byte {
	if len(d.b) < 1 {
		d.bad = true
		return 0
	}
	c := d.b[0]
	d.b = d.b[1:]
	return c
}

func (d *mqttDec) u16() uint16 {
	if len(d.b) < 2 {
		d.bad = true
		return 0
	}
	v := binary.BigEndian.Uint16(d.b)
	d.b = d.b[2:]
	return v
}

func (d *mqttDec) bytes() []byte {
	n := int(d.u16())
	if d.bad || len(d.b) < n {
		d.bad = true
		return nil
	}
	v := d.b[:n:n]
	d.b = d.b[n:]
	return v
}

// str reads a string, which must be UTF-8 without U+0000.
func (d *mqttDec) str() string {
	v := d.bytes()
	if !utf8.Valid(v) || bytes.IndexByte(v, 0) >= 0 {
		d.bad = true
	}
	return string(v)
}

// mqttTopicOK checks a topic name, or a filter with + for one level and # for the rest.
func mqttTopicOK(t string, filter bool) bool {
	if t == "" || len(t) > 65535 || !utf8.ValidString(t) || strings.IndexByte(t, 0) >= 0 {
		return false
	}
	if !filter {
		return !strings.ContainsAny(t, "+#")
	}
	for rest, more := t, true; more; {
		var l string
		l, rest, more = strings.Cut(rest, "/")
		if strings.Contains(l, "#") && (l != "#" || more) || strings.Contains(l, "+") && l != "+" {
			return false
		}
	}
	return true
}

// mqttMatch says if a topic matches a filter. Filters starting with a wildcard don't match topics starting with $.
func mqttMatch(filter, topic string) bool {
	if strings.HasPrefix(topic, "$") && (strings.HasPrefix(filter, "+") || strings.HasPrefix(filter, "#")) {
		return false
	}
	for {
		f, frest, fmore := strings.Cut(filter, "/")
		if f == "#" {
			return true
		}
		t, trest, tmore := strings.Cut(topic, "/")
		if f != "+" && f != t {
			return false
		}
		if !fmore || !tmore {
			return !fmore && !tmore || !tmore && frest == "#" // a/# matches a
		}
		filter, topic = frest, trest
	}
}

// mqttMsg is an application message.
type mqttMsg struct {
	topic   string
	payload []byte
	qos     byte
	retain  bool
	refs    int // places a broker keeps it in, under its lock
}

// cost is what keeping the message counts against a broker's memory.
func (m *mqttMsg) cost() int64 { return int64(len(m.topic) + len(m.payload) + 64) }

func (m *mqttMsg) packet(qos byte, retain, dup bool, id uint16) []byte {
	head := byte(mqttPUBLISH<<4) | qos<<1
	if retain {
		head |= 1
	}
	if dup {
		head |= 8
	}
	vh := mqttStr(nil, m.topic)
	if qos > 0 {
		vh = binary.BigEndian.AppendUint16(vh, id)
	}
	return mqttPacket(head, vh, m.payload)
}

// mqttParsePublish reads a PUBLISH; its payload is part of body.
func mqttParsePublish(head byte, body []byte) (m mqttMsg, id uint16, err error) {
	d := mqttDec{b: body}
	m.topic, m.qos, m.retain = d.str(), head>>1&3, head&1 == 1
	if m.qos > 0 {
		if id = d.u16(); id == 0 {
			d.bad = true
		}
	}
	if d.bad || m.qos == 3 || !mqttTopicOK(m.topic, false) {
		return m, 0, errMQTT
	}
	m.payload = d.b
	return m, id, nil
}

// mqttConnectPkt is what a CONNECT says.
type mqttConnectPkt struct {
	level     byte // 4 for 3.1.1, 3 for 3.1
	clean     bool
	keepalive uint16 // seconds
	id        string
	will      *mqttMsg
	user      *string
	pass      []byte
	hasPass   bool
}

func mqttParseConnect(body []byte) (c mqttConnectPkt, err error) {
	d := mqttDec{b: body}
	name := d.str()
	c.level = d.u8()
	flags := d.u8()
	c.keepalive = d.u16()
	switch {
	case d.bad:
		return c, errMQTT
	case name == "MQTT" && c.level == 4, name == "MQIsdp" && c.level == 3:
	case name == "MQTT" || name == "MQIsdp":
		return c, errMQTTVersion
	default:
		return c, errMQTT
	}
	willQoS := flags >> 3 & 3
	if flags&1 != 0 || willQoS == 3 || flags&4 == 0 && flags&0x38 != 0 || flags&0x80 == 0 && flags&0x40 != 0 {
		return c, errMQTT
	}
	c.clean = flags&2 != 0
	c.id = d.str()
	if flags&4 != 0 {
		c.will = &mqttMsg{topic: d.str(), qos: willQoS, retain: flags&0x20 != 0}
		c.will.payload = d.bytes()
		if !mqttTopicOK(c.will.topic, false) {
			d.bad = true
		}
	}
	if flags&0x80 != 0 {
		u := d.str()
		c.user = &u
	}
	if flags&0x40 != 0 {
		c.pass, c.hasPass = d.bytes(), true
	}
	if d.bad || len(d.b) > 0 {
		return c, errMQTT
	}
	return c, nil
}

// mqttLine is a message as receive mqtt prints it: the payload as JSON when it is, else as text, else in base64.
type mqttLine struct {
	Time    string `json:"time"`
	Topic   string `json:"topic"`
	QoS     byte   `json:"qos"`
	Retain  bool   `json:"retain"`
	Payload any    `json:"payload,omitempty"`
	Base64  []byte `json:"payload_base64,omitempty"`
}

func (o *rcvOut) mqtt(m *mqttMsg) {
	l := mqttLine{Time: time.Now().UTC().Format(time.RFC3339Nano), Topic: m.topic, QoS: m.qos, Retain: m.retain}
	switch {
	case json.Valid(m.payload):
		l.Payload = json.RawMessage(m.payload)
	case utf8.Valid(m.payload):
		l.Payload = string(m.payload)
	default:
		l.Base64 = m.payload
	}
	o.line(l)
}

// line prints v as one JSON line, and flushes.
func (o *rcvOut) line(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.w.Write(append(b, '\n'))
	o.w.Flush()
}

// mqttTopics is a repeatable -topic flag.
type mqttTopics []string

func (t *mqttTopics) String() string { return strings.Join(*t, " ") }
func (t *mqttTopics) Set(s string) error {
	if !mqttTopicOK(s, true) {
		return errors.New("not a topic filter: + stands for a whole level and # for the rest, at the end")
	}
	*t = append(*t, s)
	return nil
}

// ---- the client

var mqttRefusals = [...]string{1: "it doesn't speak MQTT 3.1.1", 2: "it refused the client id", 3: "it's unavailable",
	4: "bad username or password", 5: "not authorized"}

// mqttOpts are how a client connects.
type mqttOpts struct {
	addr      string      // host:port
	tls       *tls.Config // mqtts
	id        string
	user      string
	pass      string
	clean     bool
	keepalive time.Duration
	size      int // the longest packet taken
}

// mqttClientFlags adds the flags of a client to fs; opts reads them once it's parsed, for the broker URL.
// what starts the client flags' help; certWhat says what -tls-cert is.
func mqttClientFlags(fs *flag.FlagSet, what, certWhat string) (opts func(broker string) (*mqttOpts, error)) {
	user := fs.String("username", os.Getenv("SETTING_USERNAME"), what+"username, its password in $SETTING_PASSWORD (default $SETTING_USERNAME)")
	id := fs.String("client-id", "", what+"client id (default unidash-<random>)")
	clean := fs.Bool("clean", true, what+"a clean session; false has the broker keep QoS 1 and 2 messages while away (with -client-id)")
	keepalive := fs.Duration("keepalive", time.Minute, what+"how often to show the broker the connection is alive")
	ca := fs.String("ca", "", what+"mqtts: certificate authority file to trust, like a broker's self-signed certificate")
	insecure := fs.Bool("insecure", false, what+"mqtts: don't verify the broker's certificate")
	cert := fs.String("tls-cert", "", certWhat)
	key := fs.String("tls-key", "", "its key file")
	size := fs.Int("max-size", 1024, "KB a message may have")
	return func(broker string) (*mqttOpts, error) {
		u, err := url.Parse(broker)
		if err != nil {
			u = &url.URL{}
		}
		port := map[string]string{"mqtt": "1883", "mqtts": "8883"}[u.Scheme]
		if u.Hostname() == "" || port == "" {
			return nil, fmt.Errorf("write the broker as mqtt://host:1883 or mqtts://host:8883, not %q", broker)
		}
		if _, set := u.User.Password(); set {
			return nil, errors.New("put the password in $SETTING_PASSWORD, not in the URL: anyone on the machine can read command lines")
		}
		o := &mqttOpts{addr: u.Host, id: *id, user: cmp.Or(*user, u.User.Username()), pass: os.Getenv("SETTING_PASSWORD"),
			clean: *clean, keepalive: *keepalive, size: *size << 10}
		if u.Port() == "" {
			o.addr = net.JoinHostPort(u.Hostname(), port)
		}
		switch {
		case o.pass != "" && o.user == "":
			return nil, errors.New("a password needs a username (-username)")
		case !o.clean && o.id == "":
			return nil, errors.New("-clean=false needs a -client-id, for the broker to know it again")
		case o.keepalive < time.Second || o.keepalive > 65535*time.Second:
			return nil, errors.New("-keepalive is 1s to 18h")
		case *size < 1 || *size > 256<<10:
			return nil, errors.New("-max-size is 1 KB to 256 MB")
		}
		if o.id == "" {
			o.id = "unidash-" + strings.ToLower(rand.Text()[:12])
		}
		if u.Scheme == "mqtts" {
			o.tls = &tls.Config{ServerName: u.Hostname(), InsecureSkipVerify: *insecure, MinVersion: tls.VersionTLS12}
			if *ca != "" {
				pem, err := os.ReadFile(*ca)
				if err != nil {
					return nil, err
				}
				o.tls.RootCAs = x509.NewCertPool()
				if !o.tls.RootCAs.AppendCertsFromPEM(pem) {
					return nil, fmt.Errorf("%s: no PEM certificate", *ca)
				}
			}
			if *cert != "" || *key != "" {
				pair, err := tls.LoadX509KeyPair(*cert, *key)
				if err != nil {
					return nil, err
				}
				o.tls.Certificates = []tls.Certificate{pair}
			}
		}
		return o, nil
	}
}

func (o *mqttOpts) connectPacket() []byte {
	flags := byte(0)
	if o.clean {
		flags |= 2
	}
	pl := mqttStr(nil, o.id)
	if o.user != "" {
		flags |= 0x80
		pl = mqttStr(pl, o.user)
	}
	if o.pass != "" {
		flags |= 0x40
		pl = mqttStr(pl, o.pass)
	}
	vh := append(mqttStr(nil, "MQTT"), 4, flags)
	return mqttPacket(mqttCONNECT<<4, binary.BigEndian.AppendUint16(vh, uint16(o.keepalive/time.Second)), pl)
}

type mqttClient struct {
	*mqttOpts
	nc  net.Conn
	r   *bufio.Reader
	wmu sync.Mutex
}

func (c *mqttClient) send(p []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err := c.nc.Write(p)
	return err
}

// mqttConnect connects to the broker, through the outbound check, and says CONNECT.
func mqttConnect(ctx context.Context, o *mqttOpts) (*mqttClient, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var nc net.Conn
	var err error
	if o.tls == nil {
		nc, err = outboundDialer().DialContext(ctx, "tcp", o.addr)
	} else {
		nc, err = (&tls.Dialer{NetDialer: outboundDialer(), Config: o.tls}).DialContext(ctx, "tcp", o.addr)
	}
	if err != nil {
		return nil, err
	}
	c := &mqttClient{mqttOpts: o, nc: nc, r: bufio.NewReader(nc)}
	d, _ := ctx.Deadline()
	nc.SetDeadline(d)
	if err = c.send(o.connectPacket()); err == nil {
		var head byte
		var body []byte
		head, body, err = mqttRead(c.r, 2)
		switch {
		case err != nil:
		case head != mqttCONNACK<<4 || len(body) != 2:
			err = errors.New("the broker didn't answer CONNECT as MQTT 3.1.1 does")
		case body[1] != 0:
			err = fmt.Errorf("the broker refused the connection: return code %d", body[1])
			if int(body[1]) < len(mqttRefusals) {
				err = fmt.Errorf("the broker refused the connection: %s", mqttRefusals[body[1]])
			}
		}
	}
	if err != nil {
		nc.Close()
		return nil, err
	}
	nc.SetDeadline(time.Time{})
	return c, nil
}

// subscribe follows the broker until ctx ends, connecting again with growing waits (1s to a minute) when the
// connection fails, and hands each message to out.
func (o *mqttOpts) subscribe(ctx context.Context, topics []string, qos byte, out func(*mqttMsg)) {
	wait := time.Second
	for {
		err := o.subscribeOnce(ctx, topics, qos, out, func() { wait = time.Second })
		if ctx.Err() != nil {
			return
		}
		log.Printf("receive mqtt: %s: %v; connecting again in %v", o.addr, err, wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, time.Minute)
	}
}

func (o *mqttOpts) subscribeOnce(ctx context.Context, topics []string, qos byte, out func(*mqttMsg), connected func()) error {
	c, err := mqttConnect(ctx, o)
	if err != nil {
		return err
	}
	defer c.nc.Close()
	stop := context.AfterFunc(ctx, func() { c.nc.Close() })
	defer stop()
	connected()
	sub := mqttID(1)
	for _, t := range topics {
		sub = append(mqttStr(sub, t), qos)
	}
	if err := c.send(mqttPacket(mqttSUBSCRIBE<<4|2, sub)); err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(o.keepalive)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				c.send(mqttPacket(mqttPINGREQ << 4))
			}
		}
	}()
	got := map[uint16]bool{} // QoS 2 messages taken, until the broker releases them
	for {
		c.nc.SetReadDeadline(time.Now().Add(o.keepalive * 3 / 2))
		head, body, err := mqttRead(c.r, o.size)
		if err != nil {
			return err
		}
		if !mqttFlagsOK(head) {
			return errMQTT
		}
		switch head >> 4 {
		case mqttPUBLISH:
			m, id, err := mqttParsePublish(head, body)
			if err != nil {
				return err
			}
			if m.qos < 2 || !got[id] {
				out(&m)
			}
			switch m.qos {
			case 1:
				err = c.send(mqttPacket(mqttPUBACK<<4, mqttID(id)))
			case 2:
				got[id] = true
				err = c.send(mqttPacket(mqttPUBREC<<4, mqttID(id)))
			}
			if err != nil {
				return err
			}
		case mqttPUBREL:
			if len(body) != 2 {
				return errMQTT
			}
			delete(got, binary.BigEndian.Uint16(body))
			if err := c.send(mqttPacket(mqttPUBCOMP<<4, body)); err != nil {
				return err
			}
		case mqttSUBACK:
			if len(body) != 2+len(topics) {
				return errMQTT
			}
			var refused []string
			for i, code := range body[2:] {
				if code > 2 {
					refused = append(refused, topics[i])
				}
			}
			if len(refused) == len(topics) {
				return fmt.Errorf("the broker refused every topic (%s)", strings.Join(refused, " "))
			} else if len(refused) > 0 {
				log.Printf("receive mqtt: the broker refused %s; the other topics go on", strings.Join(refused, " "))
			}
		case mqttPINGRESP:
		default:
			return fmt.Errorf("the broker sent a packet of type %d, which brokers don't send", head>>4)
		}
	}
}

// publish sends one message, waits until the broker has it as its QoS says, and disconnects.
func (o *mqttOpts) publish(ctx context.Context, m *mqttMsg) error {
	c, err := mqttConnect(ctx, o)
	if err != nil {
		return err
	}
	defer c.nc.Close()
	if d, ok := ctx.Deadline(); ok {
		c.nc.SetDeadline(d)
	}
	if err := c.send(m.packet(m.qos, m.retain, false, 1)); err != nil {
		return err
	}
	for want := map[byte]byte{1: mqttPUBACK, 2: mqttPUBREC}[m.qos]; want != 0; {
		head, body, err := mqttRead(c.r, o.size)
		if err != nil {
			return fmt.Errorf("waiting for the broker to take it: %w", err)
		}
		if head>>4 != want || len(body) != 2 || binary.BigEndian.Uint16(body) != 1 {
			continue // a message of the session's, say
		}
		if want = 0; head>>4 == mqttPUBREC {
			if err := c.send(mqttPacket(mqttPUBREL<<4|2, body)); err != nil {
				return err
			}
			want = mqttPUBCOMP
		}
	}
	return c.send(mqttPacket(mqttDISCONNECT << 4))
}

// ---- commands

// receiveMQTT is "unidash receive mqtt": a client of the user's broker with -broker, else a broker on -listen.
func receiveMQTT(args []string) {
	fs := flag.NewFlagSet("receive mqtt", flag.ExitOnError)
	broker := fs.String("broker", "", "subscribe to this broker, mqtt://host:1883 or mqtts://host:8883, instead of being one")
	listen := fs.String("listen", ":1883", "without -broker: address to be a broker on")
	var topics mqttTopics
	fs.Var(&topics, "topic", "topic to print, with + and # wildcards; repeat for more (default #, every topic)")
	qos := fs.Int("qos", 1, "-broker: the highest QoS to take messages with, 0 to 2")
	opts := mqttClientFlags(fs, "-broker: ", "TLS certificate file: with -broker, the client's, for mqtts brokers that ask for one; else the broker's own")
	users := fs.String("users", "", "file of name:password lines, the users who may connect (default the lines in $SETTING_USERS); without any, anyone may")
	lim := mqttDefaultLimits
	fs.IntVar(&lim.Conns, "max-conns", lim.Conns, "clients connected at once (and sessions kept for clients away)")
	fs.IntVar(&lim.HostConns, "host-conns", lim.HostConns, "clients from one address at once")
	fs.DurationVar(&lim.Idle, "idle", lim.Idle, "time a client may go without a packet, its keepalive's if shorter; and to connect in")
	fs.IntVar(&lim.Subs, "max-subs", lim.Subs, "subscriptions of one client")
	fs.IntVar(&lim.Inflight, "inflight", lim.Inflight, "QoS 1 and 2 messages to or from one client not yet acknowledged")
	fs.IntVar(&lim.Queue, "queue", lim.Queue, "messages waiting for one client, while it's slow or away")
	memMB := fs.Int("max-memory", int(lim.Memory>>20), "MB of messages kept, retained and waiting, for all clients")
	fs.Parse(args)
	if len(topics) == 0 {
		topics = mqttTopics{"#"}
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "listen" && *broker != "" {
			log.Fatal("receive mqtt: give -broker to subscribe to a broker, or -listen to be one, not both")
		}
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	out := &rcvOut{w: bufio.NewWriterSize(os.Stdout, 64<<10)}
	if *broker != "" {
		o, err := opts(*broker)
		if err == nil && (*qos < 0 || *qos > 2) {
			err = errors.New("-qos is 0, 1 or 2")
		}
		if err != nil {
			log.Fatalf("receive mqtt: %v", err)
		}
		o.subscribe(ctx, topics, byte(*qos), out.mqtt)
		return
	}
	lim.Size, lim.Memory = fs.Lookup("max-size").Value.(flag.Getter).Get().(int)<<10, int64(*memMB)<<20
	b, err := newMQTTBroker(lim, topics, out)
	if err == nil {
		b.users, err = mqttUsers(*users)
	}
	if err != nil {
		log.Fatalf("receive mqtt: %v", err)
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("receive mqtt: %v", err)
	}
	if cert, key := fs.Lookup("tls-cert").Value.String(), fs.Lookup("tls-key").Value.String(); cert != "" || key != "" {
		tc, err := rcvTLS(cert, key)
		if err != nil {
			log.Fatalf("receive mqtt: %v", err)
		}
		tc.NextProtos = nil // clients asking for "mqtt" by ALPN would otherwise be refused
		ln = tls.NewListener(ln, tc)
	}
	if err := b.serve(ctx, ln); err != nil {
		log.Fatalf("receive mqtt: %v", err)
	}
}

// mqttUsers reads the users who may connect to the broker, from a file or else $SETTING_USERS: name:password lines.
func mqttUsers(file string) (map[string]string, error) {
	text := os.Getenv("SETTING_USERS")
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		text = string(b)
	}
	users := map[string]string{}
	for n, line := range strings.Split(text, "\n") {
		if line = strings.TrimRight(line, "\r"); strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, pass, ok := strings.Cut(line, ":")
		if name = strings.TrimSpace(name); !ok || name == "" {
			return nil, fmt.Errorf("users, line %d: write it as name:password", n+1)
		}
		users[name] = pass
	}
	return users, nil
}

// mqttCmd is "unidash mqtt publish": one message to a broker, for module actions.
func mqttCmd(args []string) {
	if len(args) == 0 || args[0] != "publish" {
		fmt.Fprintln(os.Stderr, "usage: unidash mqtt publish [-broker mqtt://host:1883] [-qos 0|1|2] [-retain] [-username NAME] [-client-id ID] "+
			"[-ca FILE] [-insecure] [-tls-cert FILE -tls-key FILE] [-timeout 10s] TOPIC [MESSAGE|-]\n"+
			"  the password comes from $SETTING_PASSWORD; a MESSAGE of - is read from stdin")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("mqtt publish", flag.ExitOnError)
	broker := fs.String("broker", "mqtt://localhost:1883", "the broker: mqtt://host:1883 or mqtts://host:8883")
	qos := fs.Int("qos", 0, "0 (at most once), 1 (at least once) or 2 (exactly once)")
	retain := fs.Bool("retain", false, "the broker keeps it for clients subscribing later")
	timeout := fs.Duration("timeout", 10*time.Second, "time to connect and publish in")
	opts := mqttClientFlags(fs, "", "mqtts: client certificate file, for brokers that ask for one")
	fs.Parse(args[1:])
	o, err := opts(*broker)
	switch {
	case err != nil:
	case fs.NArg() < 1 || fs.NArg() > 2 || !mqttTopicOK(fs.Arg(0), false):
		err = errors.New("give a topic (without wildcards) and the message")
	case *qos < 0 || *qos > 2:
		err = errors.New("-qos is 0, 1 or 2")
	}
	if err != nil {
		log.Fatalf("mqtt publish: %v", err)
	}
	m := &mqttMsg{topic: fs.Arg(0), payload: []byte(fs.Arg(1)), qos: byte(*qos), retain: *retain}
	if fs.Arg(1) == "-" {
		if m.payload, err = io.ReadAll(io.LimitReader(os.Stdin, int64(o.size)+1)); err == nil && len(m.payload) > o.size {
			err = fmt.Errorf("the message is over %d KB (-max-size)", o.size>>10)
		}
		if err != nil {
			log.Fatalf("mqtt publish: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	if err := o.publish(ctx, m); err != nil {
		log.Fatalf("mqtt publish: %s", sayErr(err, timeout.Seconds()))
	}
}
