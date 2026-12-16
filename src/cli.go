// Package unidash is all of UniDash, a modular home dashboard: the command's main calls Main. "serve" runs the
// web server, which shows data from module scripts; "agent" runs modules on another machine and streams their
// output to it.
package unidash

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// version is set by build.sh (-ldflags "-X unidash/src.version=...").
var version = "dev"

// Main runs the command line in os.Args.
func Main() {
	if len(os.Args) < 2 {
		usage()
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "serve":
		serveCmd(args)
	case "vip-helper":
		vipHelperCmd(args) // vip.go: the floating address's root part
	case "agent":
		agentCmd(args)
	case "passwd":
		passwdCmd(args)
	case "wol":
		wolCmd(args)
	case "watch":
		watchCmd(args)
	case "api":
		apiCmd(args)
	case "schedule":
		scheduleCmd(args)
	case "tail":
		tailCmd(args)
	case "docker-logs":
		dockerLogsCmd(args)
	case "docker":
		dockerCmd(args) // docker.go: the docker module's engine
	case "kubernetes":
		kubeCmd(args) // kube.go: the kubernetes module's engine
	case "firewall":
		firewallCmd(args) // firewall.go: the firewall module's engine
	case "receive":
		receiveCmd(args)
	case "pipe":
		pipeCmd(args)
	case "probe":
		probeCmd(args)
	case "sql":
		sqlCmd(args)
	case "mqtt":
		mqttCmd(args)
	case "modbus":
		modbusCmd(args)
	case "snmp":
		snmpCmd(args)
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
                 [-db-file FILE (or UNIDASH_DB_FILE): the URL from a file only root and the service read]
                 [-peers LIST -roles all|web,ingest,query,rules,compact -advertise URL -name NAME]
                 (cluster mode; each also from UNIDASH_PEERS, UNIDASH_ROLES, UNIDASH_ADVERTISE, UNIDASH_NAME)
                 [-vip ADDR/LEN -vip-role web -vip-socket PATH] (a floating address, Linux; also UNIDASH_VIP…)
                 [-drain 15s] (how long a stop drains: UNIDASH_DRAIN)
  unidash vip-helper -vip ADDR/LEN -interface IF [-socket PATH] [-group unidash]
                 as root: puts the floating address on IF for the server (docs/cluster.md)
  unidash agent  [-server URL] [-token TOKEN] [-pin PIN] [-modules DIR] [-policy FILE]
                 (or set UNIDASH_SERVER, UNIDASH_TOKEN and UNIDASH_PIN; URL and PIN may be
                 comma-separated lists, to fail over between servers)
  unidash passwd [-data DIR] [-db URL | -db-file FILE] [-user admin]
                 reads the user's new password from stdin; a new user is an admin
  unidash passwd -hash           reads a password from stdin and prints its hash, for provisioning
  unidash wol MAC [ADDRESS]      sends a Wake-on-LAN packet (default address 255.255.255.255)
  unidash wol -check MAC [IP]    exits 0 if the PC seems to be on one of this machine's networks
  unidash api METHOD PATH [BODY] inside a module: one API request with $UNIDASH_URL and $UNIDASH_TOKEN
                 (never on a command line); BODY - is stdin. Prints the answer; exits 0 for 2xx,
                 3, 4 or 5 for 3xx, 4xx or 5xx, 1 without an answer
  unidash watch [-tick SECONDS] FEED...
                 inside a module: prints the feeds' data as it arrives, one JSON line each
                 ({"f":feed,"d":data}), like desk/system or */logs; -tick (1 to 3600) adds
                 {"tick":<unix seconds>} that often, also while reconnecting
  unidash schedule               the scheduler module's engine: runs the rules in $SETTING_RULES
  unidash tail [-state DIR] [-multiline REGEX] [-from end|start] GLOB...
                 inside a log module: follows files, through rotation, as log entries
  unidash docker-logs [-socket PATH] [-state DIR] [-since DURATION]
  unidash docker watch [-socket PATH] [-state DIR] [-since DURATION] [-every DURATION] | docker ACTION (ARG_* variables)
  unidash kubernetes watch [-kubeconfig PATH] [-context NAME] [-namespaces a,b] [-logs '*'|a,b] [-state DIR] [-every DURATION] | kubernetes ACTION
                 inside a log module: follows every Docker or Podman container's logs
  unidash firewall watch | firewall ACTION (ARG_* variables)
                 the firewall module's engine: its rules, what it passes and blocks, changes rolled back unless confirmed
  unidash receive syslog|loki|otlp [-listen ADDR] [-key KEY] [-labels a,b] [-tls-cert F -tls-key F]
                 inside a log module: takes logs pushed to it (syslog, Loki push, OpenTelemetry)
  unidash receive mqtt [-broker mqtt://HOST:1883 | -listen :1883] [-topic T]...
                 prints MQTT messages as JSON lines: from the user's broker, or as a broker itself
  unidash receive snmptrap [-listen :1162] [-users FILE]
                 prints SNMP traps and informs as JSON lines
  unidash mqtt publish [-broker URL] [-qos 0|1|2] [-retain] TOPIC [MESSAGE|-]
                 publishes one MQTT message, for module actions ($SETTING_PASSWORD)
  unidash modbus read|write [-unit 1] [-kind holding|input|coil|discrete] [-address N] HOST[:502] ...
                 reads or writes a Modbus TCP device's registers and coils (docs/modules.md)
  unidash snmp get|walk|set [-v 1|2c|3] HOST[:161] OID...
                 asks an SNMP agent ($SETTING_COMMUNITY, or v3's user and passwords)
  unidash pipe [-config FILE | -stages JSON]
                 inside a log module: parses, labels, drops, redacts and rate-limits log entries
  unidash probe [-checks JSON] [-once]
                 the probe module's engine: runs the checks in $SETTING_CHECKS (docs/checks.md)
  unidash sql [query]            the sql module's engine: polls the queries in its records ($SETTING_DRIVER,
                 $SETTING_DSN); "query" runs $ARG_Q for the query panel
  unidash load [start|stop] [-run FILE]
                 the load module's engine: runs load tests its start action asks for (docs/checks.md)
  unidash module install [-y] FOLDER...
                 shows what each module can do and needs, installs it and approves it
  unidash module new NAME [-kind data|log|action|source] [-dir PATH]
                 writes a small working module to start from (docs/modules.md)
  unidash module dev DIR [-port N] [-settings k=v,...] [-role server|agent]
                 runs the module in a throwaway UniDash on 127.0.0.1 that reloads it on every save
  unidash module check [-strict] DIR...
                 checks modules without running them, as the server loads them and more; exits 1 on errors
  unidash module test DIR [-settings k=v,...] [-for 5s] [-action NAME -args k=v,...] [-role server|agent]
                 [-preview FILE] [-pdf] [-v] [-strict]
                 runs the module, checks what it prints, draws preview.png and runs its test.json
  unidash policy update [-y]     approves every installed module as it is now
  unidash policy on | off        turns checking modules against the local policy on or off
  unidash policy trust [-releases] -publisher NAME KEY | untrust KEY
                 trusts a publisher's key: modules it signed run without approving each one;
                 with -releases, agent versions it signed may replace the agent instead
  unidash policy updates signed | server | off
                 whether the agent takes new versions of itself from the server: signed by a
                 release key trusted here (recommended), any it offers, or none
  unidash policy downgrades allow | refuse
                 whether a roll-out may replace a module with an older version
  unidash policy privileges      gives the service users the shutdown rule and journal access that
                 installed modules need, and takes away the rest
                 (module and policy take -modules DIR and -policy FILE, default /etc/unidash/policy.json)
  unidash catalog keygen [-out FILE]   makes a publisher's key pair (docs/catalog.md)
  unidash catalog sign [-key FILE] [-publisher NAME] FOLDER...
                 signs module folders, or every module of a catalog folder (module.sig)
  unidash catalog sign-release [-key FILE] [-publisher NAME] -version V BINARY...
                 signs release binaries (unidash-<arch>.sig), for "updates": "signed"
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
	dbFile := fs.String("db-file", os.Getenv("UNIDASH_DB_FILE"), "a file holding the PostgreSQL URL, readable only by root and the service: keeps its password out of the process list")
	peers := fs.String("peers", os.Getenv("UNIDASH_PEERS"), "other instances, host:port separated by commas, or a DNS name with all their addresses: turns on cluster mode, which needs -db")
	roles := fs.String("roles", os.Getenv("UNIDASH_ROLES"), "in a cluster: all (the default), or some of web,ingest,query,rules,compact")
	advertise := fs.String("advertise", os.Getenv("UNIDASH_ADVERTISE"), "in a cluster: how other instances reach this one (default https://<hostname>:<port>)")
	name := fs.String("name", os.Getenv("UNIDASH_NAME"), "in a cluster: this instance's name (default the hostname)")
	vipAddr := fs.String("vip", os.Getenv("UNIDASH_VIP"), "in a cluster, on Linux: a floating address one instance holds, like 192.168.1.50/24; needs unidash vip-helper")
	vipRole := fs.String("vip-role", os.Getenv("UNIDASH_VIP_ROLE"), "the role an instance needs to hold the floating address (default web)")
	vipSock := fs.String("vip-socket", os.Getenv("UNIDASH_VIP_SOCKET"), "the vip-helper's socket (default "+vipSocket+")")
	drainFor := fs.Duration("drain", 15*time.Second, "how long a stop drains: a third for load balancers to see /ready fail (in a cluster), the rest for requests to finish (or UNIDASH_DRAIN)")
	args, pprofAddr := pprofFlag(args)
	if d, err := time.ParseDuration(os.Getenv("UNIDASH_DRAIN")); err == nil {
		*drainFor = d
	}
	fs.Parse(args)
	*db = dbURL(*db, *dbFile)
	if pprofAddr != "" {
		go servePprof(pprofAddr)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		if n := memoryLimit("/"); n > 0 {
			debug.SetMemoryLimit(n)
		}
	}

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
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	ctx, stop := context.WithCancel(context.Background())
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
		if *vipAddr != "" {
			if runtime.GOOS != "linux" {
				log.Fatal("-vip, the floating address, works on Linux only: put a load balancer in front instead (docs/cluster.md)")
			}
			if err := s.cluster.startVIP(*vipAddr, *vipSock, *vipRole); err != nil {
				log.Fatal(err)
			}
		}
	} else if *vipAddr != "" {
		log.Fatal("-vip needs a cluster (-peers): its instances decide which one holds the address")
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
	stopped := make(chan struct{})
	go func() { // SIGTERM or POST /api/cluster/drain drains first (drain.go); a restart or a second signal doesn't
		defer close(stopped)
		select {
		case <-sig:
		case <-s.drain.ask:
		case <-ctx.Done():
		}
		if ctx.Err() == nil {
			go func() {
				<-sig
				log.Print("stopping now, without waiting for the drain")
				stop()
			}()
			wait := s.drainWait(*drainFor)
			s.drainNow(wait)
			sctx, cancel := context.WithTimeout(ctx, *drainFor-wait)
			var wg sync.WaitGroup
			wg.Go(func() { srv.Shutdown(sctx) })
			wg.Go(func() { ownSrv.Shutdown(sctx) })
			wg.Wait()
			cancel()
		}
		stop()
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
		stop()
	}
	<-stopped // Serve returns as soon as a drain's Shutdown starts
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

// pprofFlag takes -pprof ADDR (or -pprof=ADDR) out of serve's arguments: Go's /debug/pprof/ served on ADDR, for
// profiling (docs/benchmarks.md). It's left out of -h on purpose: it has no login, so bind it to loopback.
func pprofFlag(args []string) (rest []string, addr string) {
	for i := 0; i < len(args); i++ {
		a := strings.TrimLeft(args[i], "-")
		switch {
		case a == args[i]: // not a flag
			rest = append(rest, args[i])
		case a == "pprof" && i+1 < len(args):
			addr = args[i+1]
			i++
		case strings.HasPrefix(a, "pprof="):
			addr = strings.TrimPrefix(a, "pprof=")
		default:
			rest = append(rest, args[i])
		}
	}
	return rest, addr
}

// memoryLimit is a soft limit for Go's heap: 85% of the memory the process may use, its cgroup's limit (a container's,
// or a systemd unit's MemoryMax) or else the machine's, under root ("/"; tests give another); 0 when neither is known.
// Without one the heap may grow to twice what's live before the garbage collector runs, so a big query on a small
// machine gets the server killed for its memory (docs/benchmarks.md); with it, the collector works harder near the
// limit instead. GOMEMLIMIT, Go's own setting, wins.
func memoryLimit(root string) int64 {
	read := func(path string) string {
		b, _ := os.ReadFile(filepath.Join(root, path))
		return strings.TrimSpace(string(b))
	}
	limit := int64(math.MaxInt64)
	if f := strings.Fields(read("proc/meminfo")); len(f) > 1 && f[0] == "MemTotal:" { // MemTotal: 16303544 kB
		if kb, err := strconv.ParseInt(f[1], 10, 64); err == nil && kb > 0 {
			limit = kb << 10
		}
	}
	for _, l := range strings.Split(read("proc/self/cgroup"), "\n") { // "0::/system.slice/unidash.service" (v2), "4:memory:/…" (v1)
		f := strings.SplitN(l, ":", 3)
		if len(f) != 3 {
			continue
		}
		path := "sys/fs/cgroup" + f[2] + "/memory.max"
		if f[1] == "memory" {
			path = "sys/fs/cgroup/memory" + f[2] + "/memory.limit_in_bytes"
		} else if f[1] != "" {
			continue
		}
		if n, err := strconv.ParseInt(read(path), 10, 64); err == nil && n > 0 { // v2 says "max" for none, v1 a huge number
			limit = min(limit, n)
		}
	}
	if limit == math.MaxInt64 {
		return 0
	}
	return limit / 100 * 85
}

// servePprof serves Go's profiles on addr, on a mux of its own so they never reach UniDash's port.
func servePprof(addr string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index) // and the named profiles: heap, allocs, goroutine, mutex, block
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	log.Printf("pprof on http://%s/debug/pprof/", addr)
	log.Printf("pprof: %v", http.ListenAndServe(addr, mux))
}

// dbURL is -db, or with -db-file the URL in that file. A file only root and the service may read keeps the password
// out of ps and systemctl show, which every local user can run (docs/cluster.md).
func dbURL(url, file string) string {
	if file == "" {
		return url
	}
	b, err := os.ReadFile(file)
	if err != nil {
		log.Fatalf("-db-file: %v", err)
	}
	if fi, err := os.Stat(file); err == nil && fi.Mode().Perm()&0o004 != 0 {
		log.Printf("-db-file: every user of this machine can read %s: chmod 600 it", file)
	}
	return strings.TrimSpace(string(b))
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
	dbFile := fs.String("db-file", os.Getenv("UNIDASH_DB_FILE"), "a file holding the PostgreSQL URL")
	only := fs.Bool("hash", false, "print the hash, for a users file's passwordHash (docs/provisioning.md), instead of setting it")
	fs.Parse(args)
	*db = dbURL(*db, *dbFile)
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

// apiCmd is "unidash api METHOD PATH [BODY]": a request to the API as the module running it. The token comes from
// the environment, never the command line, where any local user would read it (ps shows curl's -H).
func apiCmd(args []string) {
	if len(args) < 2 || len(args) > 3 {
		usage()
	}
	var body io.Reader
	if len(args) == 3 {
		body = strings.NewReader(args[2])
		if args[2] == "-" {
			body = os.Stdin
		}
	}
	os.Exit(apiCall(os.Getenv("UNIDASH_URL"), os.Getenv("UNIDASH_TOKEN"), args[0], args[1], body, os.Stdout, os.Stderr))
}

// apiCall sends the request and copies a 2xx answer to out, any other to errs after its status. It returns the
// exit status: 0 for 2xx, 3, 4 or 5 for 3xx, 4xx or 5xx, 1 without an answer, 2 for a bad call.
func apiCall(base, token, method, path string, body io.Reader, out, errs io.Writer) int {
	switch {
	case base == "" || token == "":
		fmt.Fprintln(errs, "unidash api runs inside a module: it needs UNIDASH_URL and UNIDASH_TOKEN")
		return 2
	case !strings.HasPrefix(path, "/"):
		fmt.Fprintln(errs, "the path starts with /, like /api/feeds: the token goes only to $UNIDASH_URL")
		return 2
	}
	req, err := http.NewRequest(strings.ToUpper(method), strings.TrimRight(base, "/")+path, body)
	if err != nil {
		fmt.Fprintln(errs, err)
		return 2
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(errs, err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		io.Copy(out, resp.Body)
		return 0
	}
	fmt.Fprintf(errs, "%s: ", resp.Status)
	io.Copy(errs, resp.Body)
	return min(max(resp.StatusCode/100, 3), 5)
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
