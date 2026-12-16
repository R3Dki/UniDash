package unidash

// The floating address (serve -vip, docs/cluster.md "One address for the cluster"): the instances of a cluster
// share one more IP address, held by one of them at a time, so browsers and agents always reach a live one.
//
// Who holds it: the live members that gossip the same -vip stand for it; the one with the lowest name is the first
// choice. Holding it needs its lease, vip:<address>, in PostgreSQL (lease.go), which settles a split brain: an
// instance that loses the database stops counting on the lease before the database lets another take it, and gives
// the address up first. The address itself is put on the interface by `unidash vip-helper` (viphelper_linux.go),
// a small root process that adds and removes only the address and interface in its own unit file. The server keeps
// a connection to it while it holds the address and tells it every vipEvery how long it may keep it: a little less
// than its lease has left. The helper takes it off when that runs out, when the connection drops, or when told, so
// a server that hangs or dies loses the address before another instance can take the lease.

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	vipEvery   = time.Second      // how often the holder looks at its lease and tells the helper
	vipMargin  = vipLeaseEvery    // the address is given up while this much of its lease is left
	vipBackoff = 30 * time.Second // after the helper failed, this instance doesn't stand for the address for this long
)

// vipSocket is where the server finds the helper by default; the helper's unit file makes it.
const vipSocket = "/run/unidash-vip/vip.sock"

type vip struct {
	c     *cluster
	addr  string // -vip, normalized, like 192.168.1.50/24
	lease string // "vip:" + the address without its prefix length
	dial  func() (net.Conn, error)

	mu     sync.Mutex
	conn   net.Conn
	rd     *bufio.Reader
	on     string    // the interface, as the helper says, while this instance holds the address
	since  time.Time // when it took it
	err    string    // the helper's last error, for Settings → Cluster
	ok     bool      // the helper answered, with this address, since it last failed
	failed time.Time // when the helper last failed
	gave   string    // the first choice (name#incarnation) it was last handed to
}

// parseVIP checks -vip: an address with its prefix length, like 192.168.1.50/24 or fd00::50/64.
func parseVIP(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(s))
	if err != nil || p.Addr().Zone() != "" || p.Addr().IsUnspecified() || p.Addr().IsLoopback() || p.Addr().IsMulticast() {
		return netip.Prefix{}, fmt.Errorf("-vip %q: give an address with its prefix length, like 192.168.1.50/24", s)
	}
	return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()), nil
}

// startVIP turns on the floating address for a cluster that has started.
func (c *cluster) startVIP(addr, socket, role string) error {
	p, err := parseVIP(addr)
	if err != nil {
		return err
	}
	if role == "" {
		role = "web"
	}
	if !slices.Contains(roleNames, role) {
		return fmt.Errorf("-vip-role: %q isn't a role", role)
	}
	if me := c.self(); !me.has(role) {
		return fmt.Errorf("-vip: this instance doesn't have the %s role (-vip-role), so it can't hold the floating address", role)
	}
	if socket == "" {
		socket = vipSocket
	}
	v := &vip{c: c, addr: p.String(), lease: "vip:" + p.Addr().String(),
		dial: func() (net.Conn, error) { return net.DialTimeout("unix", socket, 2*time.Second) }}
	c.vip = v
	c.s.wg.Add(1)
	go func() {
		defer c.s.wg.Done()
		v.loop()
	}()
	log.Printf("cluster: standing for the floating address %s", v.addr)
	return nil
}

func (v *vip) loop() {
	tick := time.NewTicker(vipEvery)
	defer tick.Stop()
	for {
		select {
		case <-v.c.s.ctx.Done():
			v.release("this instance stopped")
			return
		case <-tick.C:
		}
		v.step()
	}
}

// vipFirst is the member that should hold the floating address: the live one with the lowest name among those
// standing for it. members is by name (cluster.alive).
func vipFirst(members []member, addr string) member {
	for _, m := range members {
		if m.Vip == addr {
			return m
		}
	}
	return member{}
}

// step wants the lease (first if this instance is the first choice), hands it to a first choice that has been up a
// while, and has the helper hold the address while the lease is surely here, or let it go.
func (v *vip) step() {
	c := v.c
	if c.s.drain.on.Load() {
		v.release("this instance is draining")
		return
	}
	v.mu.Lock()
	standing, check := v.ok, !v.ok && time.Since(v.failed) >= vipBackoff
	v.mu.Unlock()
	if check { // it stands only once its helper answers, so a missing or wrong one never holds up the others
		if err := v.probe(); err != nil {
			v.fail(err)
		} else {
			standing = true
		}
	}
	c.mu.Lock()
	reach := !c.dbDown // without the database it can't hold the lease, so it doesn't make the others wait for it
	c.mu.Unlock()
	v.stand(standing && reach)
	first := vipFirst(c.alive(""), v.addr)
	switch {
	case !standing:
	case first.Name == c.name:
		c.want(v.lease)
	default:
		c.wantLate(v.lease)
	}
	left := c.heldLeft(v.lease)
	if left > vipMargin && first.Name != "" && first.Name != c.name && time.Since(first.up) >= settleFor {
		to := first.Name + "#" + strconv.FormatInt(first.Inc, 10)
		v.mu.Lock()
		give := v.gave != to
		v.gave = to
		v.mu.Unlock()
		if give { // once per incarnation: if it doesn't take it, whoever does keeps it
			v.down("handing it to " + first.Name + ", the first choice")
			c.handOver(v.lease)
			return
		}
	}
	if left > vipMargin {
		if err := v.up(left - vipMargin/2); err != nil {
			v.fail(err)
		}
		return
	}
	v.down("its lease ran out here")
}

// stand says in gossip whether this instance stands for the floating address. It doesn't for vipBackoff after its
// helper failed, so the others don't wait for it.
func (v *vip) stand(on bool) {
	c := v.c
	c.mu.Lock()
	defer c.mu.Unlock()
	me := c.members[c.name]
	if on {
		me.Vip = v.addr
	} else {
		me.Vip = ""
	}
}

// heldLeft is how much longer this instance surely holds a lease; 0 or less if it doesn't.
func (c *cluster) heldLeft(name string) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.held[name]; ok {
		return time.Until(t)
	}
	return 0
}

// up tells the helper to hold the address for keep more, connecting first if need be.
func (v *vip) up(keep time.Duration) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.conn == nil {
		conn, err := v.dial()
		if err != nil {
			return fmt.Errorf("reaching the vip-helper: %w", err)
		}
		v.conn, v.rd = conn, bufio.NewReader(conn)
	}
	reply, err := v.say(fmt.Sprintf("up %d", keep.Milliseconds()))
	if err != nil {
		return err
	}
	f := strings.Fields(reply) // ok <address> <interface>
	if len(f) != 3 {
		return fmt.Errorf("the vip-helper said %q", reply)
	}
	if f[1] != v.addr {
		return fmt.Errorf("the vip-helper holds %s, not this instance's -vip %s: give both the same address", f[1], v.addr)
	}
	if v.on == "" {
		v.on, v.since, v.err = f[2], time.Now(), ""
		v.show()
		log.Printf("cluster: this instance holds the floating address %s on %s", v.addr, v.on)
		v.c.s.logAudit(auditEntry{Via: "cluster", What: fmt.Sprintf("Took the floating address %s on %s (%s)", v.addr, v.c.name, v.on), OK: true})
	}
	return nil
}

// probe checks the helper answers, for this address, without putting it on.
func (v *vip) probe() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	conn, err := v.dial()
	if err != nil {
		return fmt.Errorf("reaching the vip-helper: %w", err)
	}
	v.conn, v.rd = conn, bufio.NewReader(conn)
	reply, err := v.say("down")
	if v.conn != nil {
		v.conn.Close()
		v.conn, v.rd = nil, nil
	}
	if err != nil {
		return err
	}
	if f := strings.Fields(reply); len(f) != 3 || f[1] != v.addr {
		return fmt.Errorf("the vip-helper holds %q, not this instance's -vip %s: give both the same address", strings.TrimPrefix(reply, "ok "), v.addr)
	}
	v.ok, v.err = true, ""
	return nil
}

// say sends the helper a line and reads its answer. The caller holds v.mu and has a connection.
func (v *vip) say(line string) (string, error) {
	v.conn.SetDeadline(time.Now().Add(2 * time.Second))
	_, err := fmt.Fprintf(v.conn, "%s\n", line)
	var reply string
	if err == nil {
		reply, err = v.rd.ReadString('\n')
	}
	if err != nil {
		v.conn.Close()
		v.conn, v.rd = nil, nil
		return "", fmt.Errorf("the vip-helper: %w", err)
	}
	reply = strings.TrimSpace(reply)
	if msg, ok := strings.CutPrefix(reply, "error "); ok {
		return "", errors.New(msg)
	}
	return reply, nil
}

// down has the helper take the address off, if this instance has it, and closes the connection: the helper takes
// it off when the connection goes in any case.
func (v *vip) down(why string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.conn != nil {
		if _, err := v.say("down"); err != nil {
			log.Printf("cluster: floating address: %v", err)
		}
		if v.conn != nil {
			v.conn.Close()
			v.conn, v.rd = nil, nil
		}
	}
	if v.on != "" {
		v.on, v.since = "", time.Time{}
		v.show()
		log.Printf("cluster: this instance gave up the floating address %s: %s", v.addr, why)
		v.c.s.logAudit(auditEntry{Via: "cluster", What: fmt.Sprintf("Gave up the floating address %s on %s: %s", v.addr, v.c.name, why), OK: true})
	}
}

// fail gives the address and its lease up after the helper failed, and stands down for vipBackoff.
func (v *vip) fail(err error) {
	v.mu.Lock()
	again := v.err == err.Error()
	v.err, v.failed, v.ok = err.Error(), time.Now(), false
	v.mu.Unlock()
	if !again {
		log.Printf("cluster: floating address %s: %v (not standing for it for %s)", v.addr, err, vipBackoff)
	}
	v.down("its vip-helper failed")
	v.stand(false)
	v.c.drop(v.lease)
}

// release gives up the address and then its lease, so the next instance takes it at once, and stands down.
func (v *vip) release(why string) {
	v.down(why)
	v.stand(false)
	v.c.drop(v.lease)
}

// show puts who holds the address in this instance's gossip. The caller holds v.mu.
func (v *vip) show() {
	c := v.c
	c.mu.Lock()
	defer c.mu.Unlock()
	me := c.members[c.name]
	me.VipOn, me.VipSince = v.on, 0
	if v.on != "" {
		me.VipSince = v.since.Unix()
	}
}

// vipStatus is the floating address for Settings → Cluster: who holds it, since when, and who stands for it, from
// gossip, so an instance without -vip shows it too; nil if no instance has one.
func (c *cluster) vipStatus() map[string]any {
	ms := c.alive("")
	addr := ""
	if c.vip != nil {
		addr = c.vip.addr
	}
	for _, m := range ms {
		addr = cmp.Or(addr, m.Vip)
	}
	if addr == "" {
		return nil
	}
	out := map[string]any{"address": addr}
	stand := []string{}
	for _, m := range ms {
		if m.Vip == addr {
			stand = append(stand, m.Name)
		}
		if m.VipOn != "" {
			out["holder"], out["on"], out["since"] = m.Name, m.VipOn, m.VipSince
		}
	}
	out["standing"] = stand
	if v := c.vip; v != nil {
		v.mu.Lock()
		if v.err != "" {
			out["error"] = v.err
		}
		v.mu.Unlock()
	}
	return out
}

// ---- the helper's side, the same on every system; viphelper_linux.go puts the address on the interface

type vipOps interface {
	add() error    // puts the address on the interface; there already is fine
	remove() error // takes it off; not there is fine
	announce()     // gratuitous ARP, or an unsolicited neighbour advertisement for IPv6
	String() string
}

var vipKeepMax = 10 * time.Second // the longest the helper keeps the address without hearing from the server

// serveVIPHelper answers the server on ln, one connection at a time: "up MS" puts the address on (and announces
// it, the first time) for MS milliseconds more, "down" takes it off. The address goes when the time runs out or the
// connection ends without a word.
func serveVIPHelper(ln net.Listener, ops vipOps) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		vipSession(conn, ops)
	}
}

func vipSession(conn net.Conn, ops vipOps) {
	defer conn.Close()
	up := false
	defer func() {
		if up {
			if err := ops.remove(); err != nil {
				log.Printf("vip-helper: taking %s off: %v", ops, err)
			} else {
				log.Printf("vip-helper: took %s off: the server went quiet", ops)
			}
		}
	}()
	rd := bufio.NewReader(conn)
	conn.SetReadDeadline(time.Now().Add(vipKeepMax))
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			return // the server went, or its time ran out
		}
		reply := "ok " + ops.String()
		switch f := strings.Fields(line); {
		case len(f) == 2 && f[0] == "up":
			ms, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil || ms <= 0 {
				reply = "error up needs a time in milliseconds"
				break
			}
			conn.SetReadDeadline(time.Now().Add(min(time.Duration(ms)*time.Millisecond, vipKeepMax)))
			if err := ops.add(); err != nil {
				reply = "error " + err.Error()
				break
			}
			if !up {
				up = true
				log.Printf("vip-helper: put %s on", ops)
				ops.announce()
			}
		case len(f) == 1 && f[0] == "down":
			conn.SetReadDeadline(time.Now().Add(vipKeepMax))
			if up {
				if err := ops.remove(); err != nil {
					reply = "error " + err.Error()
					break
				}
				up = false
				log.Printf("vip-helper: took %s off", ops)
			}
		default:
			reply = "error say up MS or down"
		}
		if _, err := fmt.Fprintf(conn, "%s\n", reply); err != nil {
			return
		}
	}
}

// vipListen makes the helper's socket: only root and group may connect.
func vipListen(path string, gid int) (net.Listener, error) {
	dir := path[:max(strings.LastIndex(path, "/"), 0)]
	if dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, err
		}
		if err := os.Chown(dir, 0, gid); err != nil {
			return nil, err
		}
		if err := os.Chmod(dir, 0o750); err != nil {
			return nil, err
		}
	}
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chown(path, 0, gid); err != nil {
		ln.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
