//go:build linux

package unidash

// unidash vip-helper: the root part of the floating address (vip.go). It puts one address on one interface, both
// given on its own command line (its root-owned unit file), never anything the server says, and announces it.
// Netlink and the announcements go through the syscall package.

import (
	"encoding/binary"
	"flag"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"
)

func vipHelperCmd(args []string) {
	fs := flag.NewFlagSet("vip-helper", flag.ExitOnError)
	addr := fs.String("vip", "", "the floating address with its prefix length, like 192.168.1.50/24")
	ifname := fs.String("interface", "", "the network interface to put it on, like eth0")
	socket := fs.String("socket", vipSocket, "the socket the server talks to")
	group := fs.String("group", "unidash", "the group allowed to use the socket: the server's")
	fs.Parse(args)
	p, err := parseVIP(*addr)
	if err != nil {
		log.Fatal(err)
	}
	ifc, err := net.InterfaceByName(*ifname)
	if err != nil {
		log.Fatalf("-interface %q: %v", *ifname, err)
	}
	g, err := user.LookupGroup(*group)
	if err != nil {
		log.Fatalf("-group: %v", err)
	}
	gid, _ := strconv.Atoi(g.Gid)
	ops := &linuxVIP{p: p, ifc: ifc}
	if err := ops.remove(); err != nil { // left on by a helper that was killed
		log.Fatalf("vip-helper: %v (it runs as root, or with CAP_NET_ADMIN and CAP_NET_RAW)", err)
	}
	ln, err := vipListen(*socket, gid)
	if err != nil {
		log.Fatal(err)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		ln.Close()
		ops.remove()
		os.Exit(0)
	}()
	log.Printf("vip-helper: %s, for the group %s on %s", ops, *group, *socket)
	log.Fatal(serveVIPHelper(ln, ops))
}

type linuxVIP struct {
	p   netip.Prefix
	ifc *net.Interface
	on  atomic.Bool // announcements stop once it's off
}

func (l *linuxVIP) String() string { return l.p.String() + " " + l.ifc.Name }

func (l *linuxVIP) add() error {
	err := l.netlink(syscall.RTM_NEWADDR, syscall.NLM_F_CREATE|syscall.NLM_F_EXCL)
	if err == syscall.EEXIST {
		err = nil
	}
	l.on.Store(err == nil)
	return err
}

func (l *linuxVIP) remove() error {
	l.on.Store(false)
	err := l.netlink(syscall.RTM_DELADDR, 0)
	if err == syscall.EADDRNOTAVAIL || err == syscall.ENOENT {
		return nil
	}
	return err
}

// netlink adds or deletes the address: an ifaddrmsg with IFA_LOCAL and IFA_ADDRESS, as `ip addr add` sends.
func (l *linuxVIP) netlink(typ, flags int) error {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	ne := binary.NativeEndian
	a := l.p.Addr()
	fam := syscall.AF_INET
	if a.Is6() {
		fam = syscall.AF_INET6
	}
	attr := func(t uint16, data []byte) []byte {
		b := make([]byte, (4+len(data)+3)&^3)
		ne.PutUint16(b, uint16(4+len(data)))
		ne.PutUint16(b[2:], t)
		copy(b[4:], data)
		return b
	}
	msg := make([]byte, 16+8)
	msg[16], msg[17] = byte(fam), byte(l.p.Bits()) // ifaddrmsg: family, prefix length, flags, scope (universe)
	ne.PutUint32(msg[20:], uint32(l.ifc.Index))
	msg = append(msg, attr(syscall.IFA_LOCAL, a.AsSlice())...)
	msg = append(msg, attr(syscall.IFA_ADDRESS, a.AsSlice())...)
	if a.Is6() {
		msg = append(msg, attr(8 /* IFA_FLAGS */, ne.AppendUint32(nil, 0x02 /* IFA_F_NODAD: usable at once */))...)
	}
	ne.PutUint32(msg, uint32(len(msg)))
	ne.PutUint16(msg[4:], uint16(typ))
	ne.PutUint16(msg[6:], uint16(syscall.NLM_F_REQUEST|syscall.NLM_F_ACK|flags))
	ne.PutUint32(msg[8:], 1) // sequence
	if err := syscall.Sendto(fd, msg, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 8192)
	for {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			return err
		}
		ms, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return err
		}
		for _, m := range ms {
			if m.Header.Type == syscall.NLMSG_ERROR && len(m.Data) >= 4 {
				if e := int32(ne.Uint32(m.Data)); e != 0 {
					return syscall.Errno(-e)
				}
				return nil
			}
		}
	}
}

// announce tells the network the address moved, three times a second apart, as keepalived does: switches and the
// neighbours' caches then send it here at once.
func (l *linuxVIP) announce() {
	go func() {
		for i := range 3 {
			if i > 0 {
				time.Sleep(time.Second)
			}
			if !l.on.Load() {
				return
			}
			var err error
			if l.p.Addr().Is4() {
				err = l.arp()
			} else {
				err = l.advertise()
			}
			if err != nil {
				log.Printf("vip-helper: announcing %s: %v", l, err)
				return
			}
		}
	}()
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

// arp sends a gratuitous ARP request for the address, from the interface's MAC address, to everyone.
func (l *linuxVIP) arp() error {
	mac := l.ifc.HardwareAddr
	if len(mac) != 6 {
		return nil // no Ethernet (a tunnel): nothing to tell
	}
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, int(htons(syscall.ETH_P_ARP)))
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	ip := l.p.Addr().AsSlice()
	f := make([]byte, 0, 42)
	f = append(f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff)
	f = append(f, mac...)
	f = append(f, 0x08, 0x06)                   // ARP
	f = append(f, 0, 1, 0x08, 0x00, 6, 4, 0, 1) // Ethernet, IPv4, request
	f = append(f, mac...)
	f = append(f, ip...)
	f = append(f, 0, 0, 0, 0, 0, 0)
	f = append(f, ip...)
	sa := &syscall.SockaddrLinklayer{Protocol: htons(syscall.ETH_P_ARP), Ifindex: l.ifc.Index, Halen: 6}
	copy(sa.Addr[:], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	return syscall.Sendto(fd, f, 0, sa)
}

// advertise sends an unsolicited neighbour advertisement (RFC 4861 7.2.6) for the address to all nodes. The kernel
// fills in the ICMPv6 checksum.
func (l *linuxVIP) advertise() error {
	fd, err := syscall.Socket(syscall.AF_INET6, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.IPPROTO_ICMPV6)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if err := syscall.SetsockoptInt(fd, syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_HOPS, 255); err != nil {
		return err
	}
	if err := syscall.SetsockoptInt(fd, syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_IF, l.ifc.Index); err != nil {
		return err
	}
	ip := l.p.Addr().As16()
	if err := syscall.Bind(fd, &syscall.SockaddrInet6{Addr: ip, ZoneId: uint32(l.ifc.Index)}); err != nil {
		return err
	}
	m := []byte{136, 0, 0, 0, 0x20, 0, 0, 0} // neighbour advertisement, override
	m = append(m, ip[:]...)
	if mac := l.ifc.HardwareAddr; len(mac) == 6 {
		m = append(m, 2, 1) // target link-layer address
		m = append(m, mac...)
	}
	all := [16]byte{0xff, 0x02, 15: 1}
	return syscall.Sendto(fd, m, 0, &syscall.SockaddrInet6{Addr: all, ZoneId: uint32(l.ifc.Index)})
}
