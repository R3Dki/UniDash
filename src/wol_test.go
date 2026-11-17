package unidash

import (
	"net"
	"strings"
	"testing"
)

func TestLocalTarget(t *testing.T) {
	var addrs []net.Addr
	for _, s := range []string{"127.0.0.1/8", "192.168.1.20/24", "fd00::5/64"} {
		ip, n, _ := net.ParseCIDR(s)
		n.IP = ip // like net.InterfaceAddrs: the address itself, with its mask
		addrs = append(addrs, n)
	}
	arp := []byte(`IP address       HW type     Flags       HW address            Mask     Device
192.168.1.30     0x1         0x2         aa:bb:cc:dd:ee:01     *        eth0
192.168.1.31     0x1         0x0         aa:bb:cc:dd:ee:02     *        eth0
`)
	for _, c := range []struct {
		mac, ip, want string // want: start of the reason, "" = not local, "error" = bad input
	}{
		{"aa:bb:cc:dd:ee:09", "192.168.1.77", "192.168.1.77 is on this machine's network 192.168.1.0/24"},
		{"aa:bb:cc:dd:ee:09", "192.168.1.255", "192.168.1.255 is on"}, // the subnet's broadcast
		{"aa:bb:cc:dd:ee:09", "10.0.0.7", ""},
		{"aa:bb:cc:dd:ee:09", "127.0.0.1", ""}, // loopback doesn't count
		{"aa:bb:cc:dd:ee:09", "", ""},
		{"AA-BB-CC-DD-EE-01", "", "AA-BB-CC-DD-EE-01 was seen at 192.168.1.30 on eth0"},
		{"aa:bb:cc:dd:ee:01", "10.0.0.7", "aa:bb:cc:dd:ee:01 was seen"}, // IP elsewhere, but ARP knows it
		{"aa:bb:cc:dd:ee:02", "", ""},                                   // incomplete entry
		{"aa:bb:cc:dd:ee", "", "error"},
		{"01:23:45:67:89:ab:cd:ef", "", "error"}, // EUI-64, not Ethernet
		{"aa:bb:cc:dd:ee:01", "192.168.1", "error"},
		{"aa:bb:cc:dd:ee:01", "fd00::7", "error"},
	} {
		got, err := localTarget(c.mac, c.ip, addrs, arp)
		if err != nil {
			got = "error"
		}
		if c.want == "" && got != "" || !strings.HasPrefix(got, c.want) {
			t.Errorf("localTarget(%q, %q) = %q, %v; want %q", c.mac, c.ip, got, err, c.want)
		}
	}
	if got, _ := localTarget("aa:bb:cc:dd:ee:01", "", addrs, nil); got != "" { // no /proc/net/arp
		t.Errorf("without an ARP table: %q", got)
	}
}
