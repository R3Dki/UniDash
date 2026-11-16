// Command unidash (UniDash) is a modular home dashboard. "serve" runs the web server, which shows data
// from module scripts; "agent" runs modules on another machine and streams their output to it.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// version is set by build.sh.
var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "serve":
		serveCmd(args)
	case "agent":
		agentCmd(args)
	case "passwd":
		passwdCmd(args)
	case "wol":
		wolCmd(args)
	case "watch":
		watchCmd(args)
	case "schedule":
		scheduleCmd(args)
	case "tail":
		tailCmd(args)
	case "docker-logs":
		dockerLogsCmd(args)
	case "receive":
		receiveCmd(args)
	case "pipe":
		pipeCmd(args)
	case "probe":
		probeCmd(args)
	case "load":
		loadCmd(args)
	case "module":
		moduleCmd(args)
	case "policy":
		policyCmd(args)
	case "catalog":
		catalogCmd(args)
	case "update":
		updateCmd(args)
	case "version":
		fmt.Println(version)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  unidash serve  [-addr :8080] [-data DIR] [-modules DIR] [-policy FILE] [-release DIR] [-tls=false]
                 [-provision DIR] [-provision-delete-removed=false] [-db URL (or UNIDASH_DB)]
                 [-peers LIST -roles all|web,ingest,query,rules,compact -advertise URL -name NAME]
                 (cluster mode; each also from UNIDASH_PEERS, UNIDASH_ROLES, UNIDASH_ADVERTISE, UNIDASH_NAME)
  unidash agent  [-server URL] [-token TOKEN] [-pin PIN] [-modules DIR] [-policy FILE]
                 (or set UNIDASH_SERVER, UNIDASH_TOKEN and UNIDASH_PIN; URL and PIN may be
                 comma-separated lists, to fail over between servers)
  unidash passwd [-data DIR] [-db URL] [-user admin]
                 reads the user's new password from stdin; a new user is an admin
  unidash passwd -hash           reads a password from stdin and prints its hash, for provisioning
  unidash wol MAC [ADDRESS]      sends a Wake-on-LAN packet (default address 255.255.255.255)
  unidash wol -check MAC [IP]    exits 0 if the PC seems to be on one of this machine's networks
  unidash watch FEED...          inside a module: prints the feeds' data as it arrives, one
                 JSON line each ({"f":feed,"d":data}), like desk/system or */logs
  unidash schedule               the scheduler module's engine: runs the rules in $SETTING_RULES
  unidash tail [-state DIR] [-multiline REGEX] [-from end|start] GLOB...
                 inside a log module: follows files, through rotation, as log entries
  unidash docker-logs [-socket PATH] [-state DIR] [-since DURATION]
                 inside a log module: follows every Docker or Podman container's logs
  unidash receive syslog|loki|otlp [-listen ADDR] [-key KEY] [-labels a,b] [-tls-cert F -tls-key F]
                 inside a log module: takes logs pushed to it (syslog, Loki push, OpenTelemetry)
  unidash pipe [-config FILE | -stages JSON]
                 inside a log module: parses, labels, drops, redacts and rate-limits log entries
  unidash probe [-checks JSON] [-once]
                 the probe module's engine: runs the checks in $SETTING_CHECKS (docs/checks.md)
  unidash load [start|stop] [-run FILE]
                 the load module's engine: runs load tests its start action asks for (docs/checks.md)
  unidash module install [-y] FOLDER...
                 shows what each module can do and needs, installs it and approves it
  unidash policy update [-y]     approves every installed module as it is now
  unidash policy on | off        turns checking modules against the local policy on or off
  unidash policy trust -publisher NAME KEY | untrust KEY
                 trusts a publisher's key: modules it signed run without approving each one
  unidash policy updates server | off
                 whether the agent takes new versions of itself from the server
                 (module and policy take -modules DIR and -policy FILE, default /etc/unidash/policy.json)
  unidash catalog keygen [-out FILE]   makes a publisher's key pair (docs/catalog.md)
  unidash catalog sign [-key FILE] [-publisher NAME] FOLDER...
                 signs module folders, or every module of a catalog folder (module.sig)
  unidash update                 the agent's root updater, run by unidash-agent-update.service
  unidash version                prints the version
`)
	os.Exit(2)
}

func serveCmd(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", ":8080", "listen address")
	data := fs.String("data", "data", "data directory")
	mods := fs.String("modules", "modules", "modules directory")
	policy := fs.String("policy", defaultPolicy, "local policy file")
	release := fs.String("release", "/usr/local/lib/unidash/bin", "the release bundle's agent binaries, offered to agents (fleet)")
	useTLS := fs.Bool("tls", true, "serve HTTPS with a self-signed certificate; turn off behind an HTTPS reverse proxy")
	provision := fs.String("provision", "", "folder of dashboards, sources, users, agents and settings to keep in sync (default "+defaultProvision+" if it exists)")
	provDelete := fs.Bool("provision-delete-removed", true, "delete items gone from the provisioning files; false keeps them, made editable")
	db := fs.String("db", os.Getenv("UNIDASH_DB"), "PostgreSQL URL (postgres://user:pass@host/db): the state lives there instead of state.json; see docs/cluster.md")
	peers := fs.String("peers", os.Getenv("UNIDASH_PEERS"), "other instances, host:port separated by commas, or a DNS name with all their addresses: turns on cluster mode, which needs -db")
	roles := fs.String("roles", os.Getenv("UNIDASH_ROLES"), "in a cluster: all (the default), or some of web,ingest,query,rules,compact")
	advertise := fs.String("advertise", os.Getenv("UNIDASH_ADVERTISE"), "in a cluster: how other instances reach this one (default https://<hostname>:<port>)")
	name := fs.String("name", os.Getenv("UNIDASH_NAME"), "in a cluster: this instance's name (default the hostname)")
	fs.Parse(args)

	st, err := openStoreDB(*data, *db)
	if err != nil {
		log.Fatal(err)
	}
	if len(st.s.Users) == 0 {
		hint := ""
		if *db != "" {
			hint = " -db URL"
		}
		log.Fatalf("no admin password yet, set one with: unidash passwd -data %s%s", *data, hint)
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	// The server's own modules reach the API over plain HTTP on loopback, so scripts need no certificate.
	own := ln
	var tc *tls.Config
	pin := ""
	if *useTLS {
		if tc, pin, err = serverTLS(*data); err != nil {
			log.Fatal(err)
		}
		if own, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			log.Fatal(err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	modules, all := loadAll(*mods, filepath.Join(*data, "installed"), "server", *policy) // installed: from catalogs (catalog.go)
	s := newServer(ctx, st, modules, localURL(own.Addr()))
	s.setModules(modules, all)
	s.pin = pin
	s.modDir, s.policy, s.release = *mods, *policy, *release
	if *peers != "" {
		if s.pg == nil {
			log.Fatal("-peers needs -db: a cluster keeps its shared state in PostgreSQL")
		}
		if err := s.startCluster(*peers, *roles, *advertise, *name, ln.Addr()); err != nil {
			log.Fatal(err)
		}
	}
	var restarting atomic.Bool
	s.restart = func() {
		restarting.Store(true)
		stop()
	}
	s.startProvisioning(provisionDir(*provision), *provDelete)
	s.start()
	newHTTP := func(h http.Handler) *http.Server {
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, TLSConfig: tc}
		srv.Protocols = new(http.Protocols) // HTTP/2 over TLS as before, and without it too, for gRPC (Tempo's streaming)
		srv.Protocols.SetHTTP1(true)
		srv.Protocols.SetHTTP2(true)
		srv.Protocols.SetUnencryptedHTTP2(true)
		return srv
	}
	srv, ownSrv := newHTTP(s.handler()), newHTTP(s.handler())
	go func() {
		<-ctx.Done()
		srv.Close()
		ownSrv.Close()
	}()
	if tc != nil {
		go ownSrv.Serve(own)
		log.Printf("listening on https://%s, key pin for agents %s", ln.Addr(), pin)
		srv.Handler = httpsOnly(srv.Handler)
		err = srv.Serve(newMixedListener(ln, tc))
	} else {
		log.Printf("listening on http://%s", ln.Addr())
		err = srv.Serve(ln)
	}
	if err != http.ErrServerClosed {
		log.Print(err)
	}
	note := "stopped"
	if restarting.Load() {
		note = "restarted to load restored settings"
	}
	s.availabilityStop(note)
	stop()
	s.wg.Wait() // lets module processes shut down
	s.closeLogDB()
	s.closeLogStore()
	if s.auditSQL != nil {
		s.auditSQL.Close()
	}
	if s.pg != nil {
		s.pg.Close()
	}
	if restarting.Load() {
		reexec()
	}
}

// reexec replaces this process with a fresh start of the same command. Open files close on exec,
// which also releases the data folder's lock. If exec fails, exiting with an error makes systemd
// start the service again.
func reexec() {
	exe := os.Args[0]
	if !filepath.IsAbs(exe) {
		exe, _ = os.Executable()
	}
	log.Print("restarting")
	err := syscall.Exec(exe, os.Args, os.Environ())
	log.Fatalf("restart failed, exiting: %v", err)
}

// localURL is how the server's own modules reach its API.
func localURL(a net.Addr) string {
	t := a.(*net.TCPAddr)
	host := "127.0.0.1"
	if !t.IP.IsUnspecified() {
		host = t.IP.String()
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(t.Port))
}

func passwdCmd(args []string) {
	fs := flag.NewFlagSet("passwd", flag.ExitOnError)
	data := fs.String("data", "data", "data directory")
	user := fs.String("user", "admin", "user name")
	db := fs.String("db", os.Getenv("UNIDASH_DB"), "PostgreSQL URL, to set the password there")
	only := fs.Bool("hash", false, "print the hash, for a users file's passwordHash (docs/provisioning.md), instead of setting it")
	fs.Parse(args)
	if !nameRe.MatchString(*user) {
		log.Fatal("use lowercase letters, digits and dashes for the user name")
	}
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	pw := strings.TrimRight(line, "\r\n")
	if len(pw) < 8 {
		log.Fatal("the password needs at least 8 characters")
	}
	hash := hashPassword(pw)
	if *only {
		fmt.Println(hash)
		return
	}
	st, err := openStoreDB(*data, *db)
	if err != nil {
		log.Fatal(err)
	}
	err = st.update(func(s *State) error {
		u := &User{Password: hash, Admin: true, Edit: true, Modules: []string{"*"}, Actions: []string{"*"}}
		if old := s.Users[*user]; old != nil {
			nu := *old
			nu.Password = hash
			u = &nu
		}
		s.Users[*user] = u
		dropLogins(s, *user)
		return nil
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("password set")
}

func wolCmd(args []string) {
	if len(args) > 0 && args[0] == "-check" {
		wolCheck(args[1:])
		return
	}
	if len(args) < 1 {
		usage()
	}
	mac, err := net.ParseMAC(args[0])
	if err != nil || len(mac) != 6 {
		log.Fatalf("bad MAC address %q", args[0])
	}
	dst := "255.255.255.255"
	if len(args) > 1 {
		dst = args[1]
	}
	conn, err := net.Dial("udp4", net.JoinHostPort(dst, "9"))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write(magicPacket(mac)); err != nil {
		log.Fatal(err)
	}
	fmt.Println("wake-up packet sent")
}

// wolCheck tells the power module whether a wake-up packet sent from here can reach the PC.
func wolCheck(args []string) {
	if len(args) < 1 || len(args) > 2 {
		usage()
	}
	ip := ""
	if len(args) > 1 {
		ip = args[1]
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		log.Fatal(err)
	}
	arp, _ := os.ReadFile("/proc/net/arp") // missing off Linux: then only the IP counts
	reason, err := localTarget(args[0], ip, addrs, arp)
	if err != nil {
		log.Fatal(err)
	}
	if reason == "" {
		fmt.Println("not on this machine's networks")
		os.Exit(1)
	}
	fmt.Println(reason)
}

// localTarget says why the PC looks reachable from here, or returns "" if it doesn't: ip (the PC's
// address or a subnet broadcast, may be empty) is inside a local subnet, or the MAC address is a
// complete entry in arp, the contents of /proc/net/arp.
func localTarget(mac, ip string, addrs []net.Addr, arp []byte) (string, error) {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return "", fmt.Errorf("bad MAC address %q", mac)
	}
	if ip != "" {
		v4 := net.ParseIP(ip).To4()
		if v4 == nil {
			return "", fmt.Errorf("bad IPv4 address %q", ip)
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.Contains(v4) {
				ones, _ := n.Mask.Size()
				return fmt.Sprintf("%s is on this machine's network %s/%d", ip, n.IP.Mask(n.Mask), ones), nil
			}
		}
	}
	for _, line := range strings.Split(string(arp), "\n")[1:] { // IP, HW type, flags, HW address, mask, device
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		flags, _ := strconv.ParseUint(f[2], 0, 32)
		if seen, err := net.ParseMAC(f[3]); err == nil && bytes.Equal(seen, hw) && flags&0x2 != 0 { // 0x2: complete
			return fmt.Sprintf("%s was seen at %s on %s", mac, f[0], f[5]), nil
		}
	}
	return "", nil
}

func magicPacket(mac net.HardwareAddr) []byte {
	return append(bytes.Repeat([]byte{0xff}, 6), bytes.Repeat(mac, 16)...)
}
