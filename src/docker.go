// "unidash docker" is the docker module's engine, through the Docker Engine API on its unix socket (Podman serves the
// same API), and docker compose or podman compose for compose projects:
//
//   - "watch" follows every container's logs as docker-logs does, the engine's events as log lines (stream "events"),
//     and every -every writes the containers, images, volumes, networks, compose projects and the engine into the
//     module's records, with a message of each running container's stats for its history tables.
//   - every other subcommand is one of the module's actions, with its arguments as ARG_<KEY> (dockerActions).
package unidash

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// dockerEngine talks to the engine's API on its socket.
type dockerEngine struct {
	sock string
	c    *http.Client
}

// newDockerEngine finds the socket (a path or unix://path; "" finds it, as docker-logs does).
func newDockerEngine(sock string) (*dockerEngine, error) {
	path := strings.TrimPrefix(sock, "unix://")
	if path == "" {
		var err error
		if path, err = dockerSocket(); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("no Docker or Podman socket at %s: %v", path, errors.Unwrap(err))
	}
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
	return &dockerEngine{sock: path, c: &http.Client{Transport: &http.Transport{DialContext: dial}}}, nil
}

// do sends a request with a JSON body (nil for none); an answer of 400 or more is an error with the engine's message.
func (e *dockerEngine) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.c.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 400 {
		return resp, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var m struct{ Message string }
	if json.Unmarshal(b, &m) != nil || m.Message == "" {
		m.Message = strings.TrimSpace(string(b))
	}
	return nil, &dockerError{resp.StatusCode, cmp.Or(m.Message, resp.Status)}
}

type dockerError struct {
	code int
	msg  string
}

func (e *dockerError) Error() string { return e.msg }

// call sends a request and decodes its JSON answer into out (nil: leaves it).
func (e *dockerEngine) call(ctx context.Context, method, path string, body, out any) error {
	resp, err := e.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func dockerCmd(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: unidash docker watch [-socket PATH] [-state DIR] [-since DURATION] [-every DURATION]\n"+
			"       unidash docker ACTION, with its arguments as ARG_<KEY> and the socket as $SETTING_SOCKET; actions: "+strings.Join(slices.Sorted(maps.Keys(dockerActions)), ", "))
		os.Exit(2)
	}
	if args[0] == "watch" {
		dockerWatchCmd(args[1:])
		return
	}
	do := dockerActions[args[0]]
	if do == nil {
		fmt.Fprintf(os.Stderr, "docker: no action %q\n", args[0])
		os.Exit(2)
	}
	if args[0] != "shell" && os.Getenv("UNIDASH_DOCKER_WORKER") == "" {
		os.Exit(dockerDetach(dockerActionTime))
	}
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE) // the action that started it may have gone: writes then fail, not kill
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	e, err := newDockerEngine(os.Getenv("SETTING_SOCKET"))
	if err == nil {
		var out string
		if out, err = do(ctx, e, os.Getenv); err == nil {
			fmt.Println(out)
			return
		}
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// dockerActionTime is how long an action waits for its work: an action must end within a minute, but pulling an image
// or a compose project's can take longer, and it's better to finish than to stop halfway through recreating one.
var dockerActionTime = 50 * time.Second

// dockerDetach runs the action again in a session of its own, and waits up to wait for it: what it printed, and how
// it ended, are the action's. One that takes longer carries on alone.
func dockerDetach(wait time.Duration) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	r, w, err := os.Pipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Env = append(os.Environ(), "UNIDASH_DOCKER_WORKER=1")
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // not stopped with the action's process group
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	w.Close()
	r.SetReadDeadline(time.Now().Add(wait))
	out, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		os.Stdout.Write(out)
		fmt.Printf("\nStill going after %s: it carries on by itself, and the events in the log show when it's done.\n", wait.Round(time.Second))
		return 0
	}
	if err := cmd.Wait(); err != nil {
		os.Stderr.Write(out)
		return 1
	}
	os.Stdout.Write(out)
	return 0
}

// ---- watch

// dockerLines writes whole lines to w, one Write at a time, for the log follower and the watcher to share stdout.
type dockerLines struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *dockerLines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

func dockerWatchCmd(args []string) {
	flags := flag.NewFlagSet("docker watch", flag.ExitOnError)
	sock := flags.String("socket", os.Getenv("SETTING_SOCKET"), "the Docker or Podman API socket, a path or unix://PATH (default: as docker-logs finds it)")
	state := flags.String("state", os.Getenv("UNIDASH_STATE"), "folder to keep each container's last log time and the last event's in")
	since := flags.Duration("since", 0, "how far back containers seen for the first time start, like 1h")
	every := flags.Duration("every", 15*time.Second, "how often it reads the containers and their stats")
	logs := flags.Bool("logs", true, "follow the containers' logs too")
	flags.Parse(args)
	e, err := newDockerEngine(*sock)
	if err != nil {
		log.Fatalf("docker: %v", err) // said now, rather than retried in silence: it's started again later
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	out := &dockerLines{w: os.Stdout}
	w := newDockerWatch(e, out, *state, max(*every, time.Second))
	if base, token := os.Getenv("UNIDASH_URL"), os.Getenv("UNIDASH_TOKEN"); base != "" && token != "" {
		dir, _ := os.Getwd() // its run script runs in its module's folder, named as the module
		w.own = &ownAPI{base: strings.TrimRight(base, "/"), token: token, module: filepath.Base(dir), client: &http.Client{Timeout: 30 * time.Second}}
	}
	var wg sync.WaitGroup
	if *logs {
		wg.Go(func() { newDockerTail(e.sock, *state, time.Now().Add(-*since)).run(ctx, out) })
	}
	wg.Go(func() { w.events(ctx) })
	w.loop(ctx)
	wg.Wait()
}

type dockerWatch struct {
	e     *dockerEngine
	enc   *json.Encoder
	own   *ownAPI // the records; nil when not run as a module
	state string
	every time.Duration
	poke  chan struct{}

	prev        map[string]dockerSample      // container id → its last stats, for rates
	written     map[string]map[string]string // records table → key → the row as written
	missing     map[string]bool              // records tables its module.json doesn't have
	composeOnce sync.Once
	composeCmd  string
	last        int64 // the last event's time, unix ns
	saved       int64
	mu          sync.Mutex
}

type dockerSample struct {
	at                         time.Time
	cpu, sys                   uint64
	rx, tx, rd, wr             uint64
	cpuPct, rxs, txs, rds, wrs float64
}

func newDockerWatch(e *dockerEngine, out io.Writer, state string, every time.Duration) *dockerWatch {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return &dockerWatch{e: e, enc: enc, state: state, every: every, poke: make(chan struct{}, 1),
		prev: map[string]dockerSample{}, written: map[string]map[string]string{}, missing: map[string]bool{}}
}

// loop reads everything every w.every, and soon after an event.
func (w *dockerWatch) loop(ctx context.Context) {
	tick := time.NewTicker(w.every)
	defer tick.Stop()
	for {
		if err := w.read(ctx); err != nil && ctx.Err() == nil {
			log.Printf("docker: %v", err)
		}
		w.saveEvents()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-w.poke:
			select { // events come in bursts: take them together
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}

// Engine answers, as far as they're read.
type (
	dkPort struct {
		IP          string
		PrivatePort int
		PublicPort  int
		Type        string
	}
	dkContainer struct {
		ID      string `json:"Id"`
		Names   []string
		Image   string
		ImageID string
		Created int64
		State   string
		Ports   []dkPort
		Labels  map[string]string
	}
	dkInspect struct {
		ID           string `json:"Id"`
		Name         string
		RestartCount int
		State        struct {
			Running, Paused, OOMKilled bool
			ExitCode                   int
			StartedAt, FinishedAt      string
			Health                     *struct{ Status string }
		}
		HostConfig struct{ RestartPolicy struct{ Name string } }
		Mounts     []struct {
			Type, Name, Source, Destination string
			RW                              bool
		}
		NetworkSettings struct {
			Networks map[string]struct{ IPAddress string }
		}
		Config struct {
			Cmd, Entrypoint any
		}
	}
	dkStats struct {
		CPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemUsage uint64 `json:"system_cpu_usage"`
			OnlineCPUs  int    `json:"online_cpus"`
		} `json:"cpu_stats"`
		MemoryStats struct {
			Usage uint64            `json:"usage"`
			Limit uint64            `json:"limit"`
			Stats map[string]uint64 `json:"stats"`
		} `json:"memory_stats"`
		Networks map[string]struct {
			RX uint64 `json:"rx_bytes"`
			TX uint64 `json:"tx_bytes"`
		} `json:"networks"`
		Blkio struct {
			Bytes []struct {
				Op    string `json:"op"`
				Value uint64 `json:"value"`
			} `json:"io_service_bytes_recursive"`
		} `json:"blkio_stats"`
		Pids struct {
			Current int `json:"current"`
		} `json:"pids_stats"`
	}
)

func (c *dkContainer) name() string {
	if len(c.Names) == 0 {
		return c.ID[:min(12, len(c.ID))]
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

func composeLabel(l map[string]string, k string) string {
	return cmp.Or(l["com.docker.compose."+k], l["io.podman.compose."+k])
}

// ports writes a container's published ports as "8080→80/tcp", the same port on IPv4 and IPv6 once.
func dockerPorts(ps []dkPort) string {
	var out []string
	for _, p := range ps {
		s := fmt.Sprintf("%d/%s", p.PrivatePort, p.Type)
		if p.PublicPort > 0 {
			s = fmt.Sprintf("%d→%s", p.PublicPort, s)
			if p.IP != "" && p.IP != "0.0.0.0" && p.IP != "::" {
				s = p.IP + ":" + s
			}
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

func unixOf(t string) any {
	at, err := time.Parse(time.RFC3339Nano, t)
	if err != nil || at.Year() < 1971 {
		return nil
	}
	return at.Unix()
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// read reads everything once: records, and a message of stats.
func (w *dockerWatch) read(ctx context.Context) error {
	var info struct {
		Name, ServerVersion, OperatingSystem, KernelVersion, Architecture, Driver  string
		NCPU                                                                       int
		MemTotal                                                                   int64
		Containers, ContainersRunning, ContainersPaused, ContainersStopped, Images int
	}
	var ver struct {
		Version    string
		APIVersion string `json:"ApiVersion"`
		Platform   struct{ Name string }
		Components []struct{ Name string }
	}
	var list []dkContainer
	var images []struct {
		ID       string `json:"Id"`
		RepoTags []string
		Size     int64
		Created  int64
	}
	var vols struct {
		Volumes []struct {
			Name, Driver, Mountpoint, CreatedAt string
			Labels                              map[string]string
		}
	}
	var nets []struct {
		ID                  string `json:"Id"`
		Name, Driver, Scope string
		IPAM                struct{ Config []struct{ Subnet string } }
		Labels              map[string]string
	}
	for _, c := range []struct {
		path string
		v    any
	}{{"/info", &info}, {"/version", &ver}, {"/containers/json?all=1", &list}, {"/images/json", &images}, {"/volumes", &vols}, {"/networks", &nets}} {
		if err := w.e.call(ctx, "GET", c.path, nil, c.v); err != nil {
			return fmt.Errorf("%s: %w", c.path, err)
		}
	}
	podman := strings.Contains(ver.Platform.Name, "Podman") || slices.ContainsFunc(ver.Components, func(c struct{ Name string }) bool { return strings.Contains(c.Name, "Podman") })

	// each container's details and stats, a few at a time
	type more struct {
		in    dkInspect
		stats *dkStats
	}
	details := make([]more, len(list))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i := range list {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			id := url.PathEscape(list[i].ID)
			if w.e.call(ctx, "GET", "/containers/"+id+"/json", nil, &details[i].in) != nil {
				details[i].in.ID = "" // gone meanwhile
			}
			if list[i].State == "running" {
				var st dkStats
				if w.e.call(ctx, "GET", "/containers/"+id+"/stats?stream=false&one-shot=true", nil, &st) == nil {
					details[i].stats = &st
				}
			}
		})
	}
	wg.Wait()

	now := time.Now()
	used := map[string]int{}   // image id → containers
	volUse := map[string]int{} // volume name → containers
	netUse := map[string]int{} // network name → containers
	projects := map[string]map[string]any{}
	var rows, stats []map[string]any
	var totCPU float64
	var totMem uint64
	seen := map[string]bool{}
	for i, c := range list {
		in := details[i].in
		if in.ID == "" {
			continue
		}
		seen[c.ID] = true
		used[c.ImageID]++
		var netNames []string
		for n, s := range in.NetworkSettings.Networks {
			netUse[n]++
			netNames = append(netNames, strings.TrimSpace(n+" "+s.IPAddress))
		}
		slices.Sort(netNames)
		var mounts []string
		for _, m := range in.Mounts {
			if m.Type == "volume" {
				volUse[m.Name]++
			}
			ro := ""
			if !m.RW {
				ro = " (read-only)"
			}
			mounts = append(mounts, cmp.Or(m.Name, m.Source)+" → "+m.Destination+ro)
		}
		health := ""
		if in.State.Health != nil {
			health = in.State.Health.Status
		}
		name := c.name()
		row := map[string]any{"id": c.ID, "name": name, "image": c.Image, "image_id": c.ImageID, "state": c.State, "health": health,
			"exit_code": in.State.ExitCode, "oom": in.State.OOMKilled, "created": c.Created, "started": unixOf(in.State.StartedAt),
			"finished": unixOf(in.State.FinishedAt), "restarts": in.RestartCount, "restart_policy": in.HostConfig.RestartPolicy.Name,
			"ports": clip(dockerPorts(c.Ports), 1000), "project": composeLabel(c.Labels, "project"), "service": composeLabel(c.Labels, "service"),
			"cmd":      clip(strings.TrimSpace(dockerWords(in.Config.Entrypoint)+" "+dockerWords(in.Config.Cmd)), 1000),
			"networks": clip(strings.Join(netNames, ", "), 1000), "mounts": clip(strings.Join(mounts, ", "), 2000)}
		if s := details[i].stats; s != nil {
			p := w.sample(c.ID, s, now)
			mem := s.MemoryStats.Usage - min(s.MemoryStats.Usage, cmp.Or(s.MemoryStats.Stats["inactive_file"], s.MemoryStats.Stats["total_inactive_file"]))
			row["cpu"], row["mem"], row["mem_limit"], row["pids"] = round1(p.cpuPct), mem, s.MemoryStats.Limit, s.Pids.Current
			row["net_rx"], row["net_tx"], row["blk_r"], row["blk_w"] = math.Round(p.rxs), math.Round(p.txs), math.Round(p.rds), math.Round(p.wrs)
			if s.MemoryStats.Limit > 0 {
				row["mem_pct"] = round1(100 * float64(mem) / float64(s.MemoryStats.Limit))
			}
			stats = append(stats, map[string]any{"container": name, "cpu": row["cpu"], "mem": mem, "mem_pct": row["mem_pct"],
				"net_rx": row["net_rx"], "net_tx": row["net_tx"], "blk_r": row["blk_r"], "blk_w": row["blk_w"], "pids": s.Pids.Current})
			totCPU += p.cpuPct
			totMem += mem
		}
		rows = append(rows, row)
		if pr := composeLabel(c.Labels, "project"); pr != "" {
			p := projects[pr]
			if p == nil {
				p = map[string]any{"name": pr, "working_dir": clip(composeLabel(c.Labels, "project.working_dir"), 1000),
					"config_files": clip(composeLabel(c.Labels, "project.config_files"), 1000), "running": 0, "total": 0, "services": []string{}}
				projects[pr] = p
			}
			p["total"] = p["total"].(int) + 1
			if c.State == "running" {
				p["running"] = p["running"].(int) + 1
			}
			if sv := composeLabel(c.Labels, "service"); sv != "" && !slices.Contains(p["services"].([]string), sv) {
				p["services"] = append(p["services"].([]string), sv)
			}
		}
	}
	for id := range w.prev {
		if !seen[id] {
			delete(w.prev, id)
		}
	}
	var prows []map[string]any
	for _, p := range projects {
		sv := p["services"].([]string)
		slices.Sort(sv)
		p["services"] = strings.Join(sv, ", ")
		switch r, t := p["running"].(int), p["total"].(int); {
		case r == t:
			p["state"] = "running"
		case r == 0:
			p["state"] = "stopped"
		default:
			p["state"] = "partly running"
		}
		prows = append(prows, p)
	}
	var irows []map[string]any
	for _, im := range images {
		tags := slices.DeleteFunc(slices.Clone(im.RepoTags), func(t string) bool { return t == "<none>:<none>" })
		irows = append(irows, map[string]any{"id": im.ID, "short": strings.TrimPrefix(im.ID, "sha256:")[:min(12, len(strings.TrimPrefix(im.ID, "sha256:")))],
			"tags": clip(strings.Join(tags, ", "), 1000), "size": im.Size, "created": im.Created, "dangling": len(tags) == 0,
			"containers": used[im.ID], "in_use": used[im.ID] > 0})
	}
	var vrows []map[string]any
	for _, v := range vols.Volumes {
		vrows = append(vrows, map[string]any{"name": v.Name, "driver": v.Driver, "mountpoint": clip(v.Mountpoint, 1000), "created": v.CreatedAt,
			"containers": volUse[v.Name], "in_use": volUse[v.Name] > 0, "project": composeLabel(v.Labels, "project")})
	}
	var nrows []map[string]any
	for _, n := range nets {
		var subnets []string
		for _, c := range n.IPAM.Config {
			if c.Subnet != "" {
				subnets = append(subnets, c.Subnet)
			}
		}
		nrows = append(nrows, map[string]any{"id": n.ID, "name": n.Name, "driver": n.Driver, "scope": n.Scope, "subnet": strings.Join(subnets, ", "),
			"containers": netUse[n.Name], "project": composeLabel(n.Labels, "project")})
	}
	product := "Docker"
	if podman {
		product = "Podman"
	}
	engine := map[string]any{"id": "engine", "name": info.Name, "product": product, "version": cmp.Or(ver.Version, info.ServerVersion),
		"api": ver.APIVersion, "os": info.OperatingSystem, "kernel": info.KernelVersion, "arch": info.Architecture, "cpus": info.NCPU,
		"memory": info.MemTotal, "containers": len(rows), "running": info.ContainersRunning, "paused": info.ContainersPaused,
		"stopped": info.ContainersStopped, "images": len(irows), "volumes": len(vrows), "networks": len(nrows), "driver": info.Driver,
		"socket": w.e.sock, "compose": w.compose(podman)}

	if len(stats) > 0 || len(rows) > 0 {
		w.enc.Encode(map[string]any{"table": "stats", "stats": stats, "totals": []map[string]any{{"running": info.ContainersRunning,
			"stopped": info.ContainersStopped, "paused": info.ContainersPaused, "cpu": round1(totCPU), "mem": totMem}}})
	}
	if w.own == nil {
		return nil
	}
	var errs []error
	for _, t := range []struct {
		name, key string
		rows      []map[string]any
	}{{"containers", "name", rows}, {"images", "id", irows}, {"volumes", "name", vrows}, {"networks", "id", nrows}, {"projects", "name", prows}, {"engine", "id", []map[string]any{engine}}} {
		if err := w.sync(ctx, t.name, t.key, t.rows); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// compose is the compose command there is, looked for once.
func (w *dockerWatch) compose(podman bool) string {
	w.composeOnce.Do(func() { w.composeCmd = strings.Join(composeTool(podman), " ") })
	return w.composeCmd
}

// dockerWords writes a command, as the engine has it (a list, or text), as one line.
func dockerWords(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case []any:
		var s []string
		for _, w := range v {
			s = append(s, fmt.Sprint(w))
		}
		return strings.Join(s, " ")
	}
	return ""
}

// sample turns a container's counters into rates since its last sample.
func (w *dockerWatch) sample(id string, s *dkStats, now time.Time) dockerSample {
	p := dockerSample{at: now, cpu: s.CPUStats.CPUUsage.TotalUsage, sys: s.CPUStats.SystemUsage}
	for _, n := range s.Networks {
		p.rx += n.RX
		p.tx += n.TX
	}
	for _, b := range s.Blkio.Bytes {
		switch strings.ToLower(b.Op) {
		case "read":
			p.rd += b.Value
		case "write":
			p.wr += b.Value
		}
	}
	old, ok := w.prev[id]
	w.prev[id] = p
	if !ok {
		return p
	}
	rate := func(a, b uint64) float64 {
		if dt := p.at.Sub(old.at).Seconds(); a >= b && dt > 0 {
			return float64(a-b) / dt
		}
		return 0
	}
	if p.sys > old.sys && p.cpu >= old.cpu {
		p.cpuPct = 100 * float64(p.cpu-old.cpu) / float64(p.sys-old.sys) * float64(max(1, s.CPUStats.OnlineCPUs))
	}
	p.rxs, p.txs, p.rds, p.wrs = rate(p.rx, old.rx), rate(p.tx, old.tx), rate(p.rd, old.rd), rate(p.wr, old.wr)
	w.prev[id] = p
	return p
}

// sync writes a records table's changed rows and deletes the rows no longer there, what's there before its first
// write included. What fails is tried again next time.
func (w *dockerWatch) sync(ctx context.Context, table, key string, rows []map[string]any) error {
	if w.missing[table] {
		return nil
	}
	old := w.written[table]
	if old == nil {
		old = map[string]string{}
		have, ok, err := w.own.records(ctx, table)
		if err != nil {
			return err
		}
		if !ok {
			w.missing[table] = true
			log.Printf("docker: its module.json has no records table %s", table)
			return nil
		}
		for _, r := range have {
			if k, _ := r[key].(string); k != "" {
				old[k] = ""
			}
		}
	}
	now := map[string]string{}
	var up []map[string]any
	for _, r := range rows {
		k, _ := r[key].(string)
		b, _ := json.Marshal(r)
		now[k] = string(b)
		if old[k] != now[k] {
			up = append(up, r)
		}
	}
	var del []string
	for k := range old {
		if _, ok := now[k]; !ok {
			del = append(del, k)
		}
	}
	for len(up) > 0 || len(del) > 0 { // up to 1000 at once
		u, d := up[:min(len(up), 1000)], del[:min(len(del), max(0, 1000-min(len(up), 1000)))]
		if err := w.own.batch(ctx, table, u, d); err != nil {
			return err
		}
		for _, r := range u {
			k, _ := r[key].(string)
			old[k] = now[k]
		}
		for _, k := range d {
			delete(old, k)
		}
		up, del = up[len(u):], del[len(d):]
	}
	w.written[table] = old
	return nil
}

// ---- events

// events follows the engine's events as log lines, from where it stopped, until ctx ends.
func (w *dockerWatch) events(ctx context.Context) {
	if w.state != "" {
		if b, err := os.ReadFile(filepath.Join(w.state, "events.json")); err == nil {
			json.Unmarshal(b, &w.last)
		}
	}
	w.mu.Lock()
	if w.last == 0 || time.Since(time.Unix(0, w.last)) > 24*time.Hour {
		w.last = time.Now().UnixNano()
	}
	w.saved = w.last
	w.mu.Unlock()
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := w.followEvents(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		log.Printf("docker: events: %v (again in %s)", err, delay)
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

type dkEvent struct {
	Type, Action string
	Actor        struct {
		ID         string
		Attributes map[string]string
	}
	Time     int64 `json:"time"`
	TimeNano int64 `json:"timeNano"`
}

func (w *dockerWatch) followEvents(ctx context.Context) error {
	w.mu.Lock()
	since := w.last + 1
	w.mu.Unlock()
	q := url.Values{"since": {fmt.Sprintf("%d.%09d", since/1e9, since%1e9)}, "filters": {`{"type":["container","image","volume","network"]}`}}
	resp, err := w.e.do(ctx, "GET", "/events?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	for {
		var ev dkEvent
		if err := dec.Decode(&ev); err != nil {
			return err
		}
		at := cmp.Or(ev.TimeNano, ev.Time*1e9)
		if line := dockerEventLine(&ev, at); line != nil {
			w.enc.Encode(line)
			select {
			case w.poke <- struct{}{}:
			default:
			}
		}
		w.mu.Lock()
		w.last = max(w.last, at)
		w.mu.Unlock()
	}
}

// saveEvents keeps the last event's time, so a restart carries on from there.
func (w *dockerWatch) saveEvents() {
	w.mu.Lock()
	last, changed := w.last, w.last != w.saved
	w.saved = w.last
	w.mu.Unlock()
	if changed && w.state != "" {
		b, _ := json.Marshal(last)
		if err := writeAtomic(filepath.Join(w.state, "events.json"), b); err != nil {
			log.Printf("docker: %v", err)
		}
	}
}

// dockerEventVerbs are the events kept, as they're written; others (exec_*, attach, resize, connect…) are left out.
var dockerEventVerbs = map[string]string{
	"container create": "created", "container start": "started", "container restart": "restarted", "container stop": "stopped",
	"container die": "died", "container kill": "killed", "container oom": "ran out of memory", "container pause": "paused",
	"container unpause": "unpaused", "container destroy": "removed", "container remove": "removed", "container rename": "renamed",
	"container update": "updated", "container health_status": "health",
	"image pull": "pulled", "image delete": "deleted", "image remove": "deleted", "image untag": "untagged", "image tag": "tagged",
	"image load": "loaded", "image import": "imported",
	"volume create": "created", "volume destroy": "removed", "volume remove": "removed", "volume prune": "pruned",
	"network create": "created", "network destroy": "removed", "network remove": "removed", "network prune": "pruned",
}

// dockerEntry is an event as a log line.
type dockerEntry struct {
	sourceEntry
	Level  string         `json:"level"`
	Fields map[string]any `json:"fields"`
}

// dockerEventLine is an event as a log line, or nil for one left out.
func dockerEventLine(ev *dkEvent, at int64) *dockerEntry {
	action, detail, _ := strings.Cut(ev.Action, ": ") // Docker's "health_status: healthy"
	verb, ok := dockerEventVerbs[ev.Type+" "+action]
	if !ok {
		return nil
	}
	a := ev.Actor.Attributes
	level, text := "info", verb
	name := cmp.Or(a["name"], ev.Actor.ID[:min(12, len(ev.Actor.ID))])
	labels := map[string]string{"stream": "events"}
	fields := map[string]any{"event": ev.Type + " " + action}
	switch ev.Type {
	case "container":
		labels["container"] = name
		for k, v := range map[string]string{"image": a["image"], "compose_project": composeLabel(a, "project"), "compose_service": composeLabel(a, "service")} {
			if v != "" {
				labels[k] = v
			}
		}
		switch action {
		case "die":
			if code := a["exitCode"]; code != "" && code != "0" {
				level, text = "warn", fmt.Sprintf("died (exit code %s)", code)
				fields["exit_code"] = code
			}
		case "oom":
			level = "error"
		case "health_status":
			h := cmp.Or(detail, a["health_status"])
			text = h
			if h == "unhealthy" {
				level = "error"
			}
		case "kill":
			if s := a["signal"]; s != "" {
				text += " (signal " + s + ")"
			}
		}
	default:
		name = ev.Type + " " + name
	}
	return &dockerEntry{sourceEntry{TS: time.Unix(0, at).UTC().Format(time.RFC3339Nano), Line: name + ": " + text, Labels: labels}, level, fields}
}

// ---- actions

// dockerDo is an action: what it says it did, or why it couldn't. arg reads its arguments (ARG_<KEY>).
type dockerDo func(ctx context.Context, e *dockerEngine, env func(string) string) (string, error)

var dockerActions = map[string]dockerDo{
	"start":           dockerSimple("start", "Started", "was running already"),
	"stop":            dockerSimple("stop", "Stopped", "was stopped already"),
	"restart":         dockerSimple("restart", "Restarted", ""),
	"pause":           dockerSimple("pause", "Paused", ""),
	"unpause":         dockerSimple("unpause", "Unpaused", ""),
	"kill":            dockerSimple("kill", "Killed", ""),
	"remove":          dockerRemove,
	"update":          dockerUpdate,
	"remove-image":    dockerRemoveImage,
	"prune-images":    dockerPrune("images", `{"dangling":["false"]}`),
	"prune-volumes":   dockerPrune("volumes", ""),
	"prune-networks":  dockerPrune("networks", ""),
	"compose-up":      dockerCompose("up", "-d"),
	"compose-down":    dockerCompose("down"),
	"compose-restart": dockerCompose("restart"),
	"compose-pull":    dockerCompose("pull"),
	"exec":            dockerExec,
	"shell":           dockerShellAction,
}

// container finds the container ARG_ID names (an id or a name).
func dockerContainer(ctx context.Context, e *dockerEngine, env func(string) string) (dkInspect, error) {
	var c dkInspect
	id := env("ARG_ID")
	if id == "" {
		return c, errors.New("which container? give its id or name as id")
	}
	err := e.call(ctx, "GET", "/containers/"+url.PathEscape(id)+"/json", nil, &c)
	c.Name = strings.TrimPrefix(c.Name, "/")
	return c, err
}

func dockerSimple(verb, did, already string) dockerDo {
	return func(ctx context.Context, e *dockerEngine, env func(string) string) (string, error) {
		c, err := dockerContainer(ctx, e, env)
		if err != nil {
			return "", err
		}
		resp, err := e.do(ctx, "POST", "/containers/"+c.ID+"/"+verb, nil)
		if err != nil {
			return "", fmt.Errorf("%s: %w", c.Name, err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotModified && already != "" {
			return c.Name + " " + already, nil
		}
		return did + " " + c.Name, nil
	}
}

func dockerRemove(ctx context.Context, e *dockerEngine, env func(string) string) (string, error) {
	c, err := dockerContainer(ctx, e, env)
	if err != nil {
		return "", err
	}
	if err := e.call(ctx, "DELETE", "/containers/"+c.ID+"?force=1", nil, nil); err != nil { // its volumes stay
		return "", fmt.Errorf("%s: %w", c.Name, err)
	}
	return "Removed " + c.Name + " (its volumes are still there)", nil
}

func dockerRemoveImage(ctx context.Context, e *dockerEngine, env func(string) string) (string, error) {
	id := env("ARG_ID")
	if id == "" {
		return "", errors.New("which image? give its id or name as id")
	}
	var gone []map[string]string
	if err := e.call(ctx, "DELETE", "/images/"+url.PathEscape(id), nil, &gone); err != nil {
		return "", err
	}
	n := 0
	for _, g := range gone {
		if g["Deleted"] != "" {
			n++
		}
	}
	return fmt.Sprintf("Removed image %s (%d layers deleted)", id, n), nil
}

func dockerPrune(what, filters string) dockerDo {
	return func(ctx context.Context, e *dockerEngine, env func(string) string) (string, error) {
		path := "/" + what + "/prune"
		if filters != "" {
			path += "?filters=" + url.QueryEscape(filters)
		}
		var res map[string]any
		if err := e.call(ctx, "POST", path, nil, &res); err != nil {
			return "", err
		}
		n := 0
		for k, v := range res {
			if list, ok := v.([]any); ok && strings.HasSuffix(k, "Deleted") {
				n += len(list)
			}
		}
		s := fmt.Sprintf("Removed %d unused %s", n, what)
		if b, _ := res["SpaceReclaimed"].(float64); b > 0 {
			s += fmt.Sprintf(", %.1f MB freed", b/1e6)
		}
		return s, nil
	}
}

// update pulls the newest image of a container's image name, and if it's new, makes the container again on it with
// the same settings, name, networks and volumes (anonymous ones too), started if it was running. When anything fails
// on the way, the old container comes back as it was.
func dockerUpdate(ctx context.Context, e *dockerEngine, env func(string) string) (string, error) {
	c, err := dockerContainer(ctx, e, env)
	if err != nil {
		return "", err
	}
	var raw struct {
		Image      string
		Config     map[string]any
		HostConfig map[string]any
		Mounts     []struct {
			Type, Name, Destination string
			RW                      bool
		}
		NetworkSettings struct{ Networks map[string]map[string]any }
	}
	if err := e.call(ctx, "GET", "/containers/"+c.ID+"/json", nil, &raw); err != nil {
		return "", err
	}
	ref, _ := raw.Config["Image"].(string)
	if ref == "" || strings.HasPrefix(ref, "sha256:") || len(ref) == 64 && !strings.ContainsAny(ref, ":/") {
		return "", fmt.Errorf("%s was made from an image id, not a name: there's nothing to pull", c.Name)
	}
	if strings.Contains(ref, "@") {
		return c.Name + " is pinned to a digest (" + ref + "): change it where it's made to update it", nil
	}
	repo, tag := ref, "latest"
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		repo, tag = ref[:i], ref[i+1:]
	}
	resp, err := e.do(ctx, "POST", "/images/create?"+url.Values{"fromImage": {repo}, "tag": {tag}}.Encode(), nil)
	if err != nil {
		return "", fmt.Errorf("pulling %s: %w", ref, err)
	}
	dec := json.NewDecoder(resp.Body)
	for { // the pull's progress, to its end; an error comes as a message
		var m struct{ Error, Message string }
		if err := dec.Decode(&m); err == io.EOF {
			break
		} else if err != nil {
			resp.Body.Close()
			return "", fmt.Errorf("pulling %s: %w", ref, err)
		}
		if m.Error != "" {
			resp.Body.Close()
			return "", fmt.Errorf("pulling %s: %s", ref, m.Error)
		}
	}
	resp.Body.Close()
	var img struct {
		ID string `json:"Id"`
	}
	if err := e.call(ctx, "GET", "/images/"+url.PathEscape(ref)+"/json", nil, &img); err != nil {
		return "", err
	}
	if img.ID == raw.Image {
		return fmt.Sprintf("%s is up to date (%s)", c.Name, ref), nil
	}

	cfg := maps.Clone(raw.Config)
	if h, _ := cfg["Hostname"].(string); h == c.ID[:min(12, len(c.ID))] {
		delete(cfg, "Hostname") // the engine's default, the old id: the new one gets its own
	}
	host := maps.Clone(raw.HostConfig)
	binds, _ := host["Binds"].([]any)
	named := map[string]bool{}
	for _, b := range binds {
		src, _, _ := strings.Cut(fmt.Sprint(b), ":")
		named[src] = true
	}
	if ms, ok := host["Mounts"].([]any); ok {
		for _, m := range ms {
			if mm, ok := m.(map[string]any); ok {
				named[fmt.Sprint(mm["Source"])] = true
			}
		}
	}
	for _, m := range raw.Mounts { // anonymous volumes: the new container takes the old one's, as compose does
		if m.Type == "volume" && m.Name != "" && !named[m.Name] {
			b := m.Name + ":" + m.Destination
			if !m.RW {
				b += ":ro"
			}
			binds = append(binds, b)
		}
	}
	if len(binds) > 0 {
		host["Binds"] = binds
	}
	cfg["HostConfig"] = host
	eps := map[string]any{}
	for n, ep := range raw.NetworkSettings.Networks {
		keep := map[string]any{}
		for _, k := range []string{"IPAMConfig", "Links", "Aliases", "DriverOpts"} {
			if v := ep[k]; v != nil {
				keep[k] = v
			}
		}
		if al, ok := keep["Aliases"].([]any); ok { // the old id was one of them
			keep["Aliases"] = slices.DeleteFunc(al, func(a any) bool { return strings.HasPrefix(c.ID, fmt.Sprint(a)) })
		}
		eps[n] = keep
	}
	cfg["NetworkingConfig"] = map[string]any{"EndpointsConfig": eps}

	running := c.State.Running || c.State.Paused
	old := c.Name + "-old-" + c.ID[:min(8, len(c.ID))]
	steps := []string{}
	undo := func(why error) (string, error) {
		for i := len(steps) - 1; i >= 0; i-- {
			switch steps[i] {
			case "renamed":
				e.call(ctx, "POST", "/containers/"+c.ID+"/rename?name="+url.QueryEscape(c.Name), nil, nil)
			case "stopped":
				e.call(ctx, "POST", "/containers/"+c.ID+"/start", nil, nil)
			}
		}
		return "", fmt.Errorf("updating %s: %w; it's back as it was", c.Name, why)
	}
	if running {
		if err := e.call(ctx, "POST", "/containers/"+c.ID+"/stop", nil, nil); err != nil {
			return undo(err)
		}
		steps = append(steps, "stopped")
	}
	if err := e.call(ctx, "POST", "/containers/"+c.ID+"/rename?name="+url.QueryEscape(old), nil, nil); err != nil {
		return undo(err)
	}
	steps = append(steps, "renamed")
	var made struct {
		ID string `json:"Id"`
	}
	if err := e.call(ctx, "POST", "/containers/create?name="+url.QueryEscape(c.Name), cfg, &made); err != nil {
		return undo(err)
	}
	if running {
		if err := e.call(ctx, "POST", "/containers/"+made.ID+"/start", nil, nil); err != nil {
			e.call(ctx, "DELETE", "/containers/"+made.ID+"?force=1", nil, nil)
			return undo(err)
		}
	}
	if err := e.call(ctx, "DELETE", "/containers/"+c.ID, nil, nil); err != nil {
		return fmt.Sprintf("Updated %s to the newest %s; the old container, %s, is still there: %v", c.Name, ref, old, err), nil
	}
	short := func(id string) string { id = strings.TrimPrefix(id, "sha256:"); return id[:min(12, len(id))] }
	return fmt.Sprintf("Updated %s to the newest %s (%s, was %s)", c.Name, ref, short(img.ID), short(raw.Image)), nil
}

// composeTool finds docker compose or podman compose, the engine's own first: the command to run, or nil.
func composeTool(podman bool) []string {
	tools := [][]string{{"docker", "compose"}, {"docker-compose"}, {"podman", "compose"}, {"podman-compose"}}
	if podman {
		tools = append(tools[2:], tools[:2]...)
	}
	for _, t := range tools {
		if _, err := exec.LookPath(t[0]); err != nil {
			continue
		}
		if len(t) == 2 { // a plugin: the command may be there without it
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := exec.CommandContext(ctx, t[0], t[1], "version").Run()
			cancel()
			if err != nil {
				continue
			}
		}
		return t
	}
	return nil
}

// dockerCompose runs a compose command on the project ARG_PROJECT, from its compose files on this machine, as its
// containers' labels say where they are.
func dockerCompose(args ...string) dockerDo {
	return func(ctx context.Context, e *dockerEngine, env func(string) string) (string, error) {
		project := env("ARG_PROJECT")
		if project == "" {
			return "", errors.New("which compose project? give its name as project")
		}
		var list []dkContainer
		for _, label := range []string{"com.docker.compose.project", "io.podman.compose.project"} {
			f, _ := json.Marshal(map[string][]string{"label": {label + "=" + project}})
			if err := e.call(ctx, "GET", "/containers/json?all=1&filters="+url.QueryEscape(string(f)), nil, &list); err != nil {
				return "", err
			}
			if len(list) > 0 {
				break
			}
		}
		if len(list) == 0 {
			return "", fmt.Errorf("no containers of compose project %s here", project)
		}
		dir, files := composeLabel(list[0].Labels, "project.working_dir"), composeLabel(list[0].Labels, "project.config_files")
		if dir == "" {
			return "", fmt.Errorf("compose project %s's containers don't say where its compose file is", project)
		}
		var ver struct{ Platform struct{ Name string } }
		e.call(ctx, "GET", "/version", nil, &ver)
		tool := composeTool(strings.Contains(ver.Platform.Name, "Podman"))
		if tool == nil {
			return "", errors.New("there's no docker compose or podman compose on this machine: install the Docker Compose plugin, or podman-compose, for compose projects")
		}
		cmdArgs := append(slices.Clone(tool[1:]), "-p", project)
		for f := range strings.SplitSeq(files, ",") {
			if f = strings.TrimSpace(f); f == "" {
				continue
			}
			if !filepath.IsAbs(f) {
				f = filepath.Join(dir, f)
			}
			if _, err := os.Stat(f); err != nil {
				return "", fmt.Errorf("compose project %s's file %s isn't there, or UniDash may not read it: %v", project, f, errors.Unwrap(err))
			}
			cmdArgs = append(cmdArgs, "-f", f)
		}
		cmdArgs = append(cmdArgs, args...)
		cmd := exec.CommandContext(ctx, tool[0], cmdArgs...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "DOCKER_HOST=unix://"+e.sock, "CONTAINER_HOST=unix://"+e.sock)
		out, err := cmd.CombinedOutput()
		text := strings.TrimSpace(string(out))
		if err != nil {
			return "", fmt.Errorf("%s %s: %v\n%s", strings.Join(tool, " "), strings.Join(args, " "), err, clip(text, 4000))
		}
		return strings.TrimSpace(fmt.Sprintf("%s %s on %s: done\n%s", strings.Join(tool, " "), args[0], project, clip(text, 4000))), nil
	}
}

// dockerExecTime is how long a command run with exec may take before it's left to itself.
var dockerExecTime = 45 * time.Second

// dockerExec runs ARG_CMD with sh -c in container ARG_ID, and says what it printed and how it ended.
func dockerExec(ctx context.Context, e *dockerEngine, env func(string) string) (string, error) {
	c, err := dockerContainer(ctx, e, env)
	if err != nil {
		return "", err
	}
	cmd := env("ARG_CMD")
	if cmd == "" {
		return "", errors.New("what should it run? give the command as cmd")
	}
	var ex struct {
		ID string `json:"Id"`
	}
	if err := e.call(ctx, "POST", "/containers/"+c.ID+"/exec", map[string]any{"AttachStdout": true, "AttachStderr": true, "Cmd": []string{"sh", "-c", cmd}}, &ex); err != nil {
		return "", fmt.Errorf("%s: %w", c.Name, err)
	}
	ctx, cancel := context.WithTimeout(ctx, dockerExecTime)
	defer cancel()
	resp, err := e.do(ctx, "POST", "/exec/"+ex.ID+"/start", map[string]any{"Detach": false, "Tty": false})
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	err = dockerDemux(&cappedWriter{&out, 64 << 10}, resp.Body)
	resp.Body.Close()
	text := strings.TrimRight(out.String(), "\n")
	if out.Len() >= 64<<10 {
		text += "\n… (cut at 64 KB)"
	}
	if ctx.Err() != nil {
		return text + fmt.Sprintf("\n… still running after %s: it carries on in the container", dockerExecTime), nil
	}
	if err != nil && err != io.EOF {
		return "", err
	}
	var st struct {
		ExitCode int
		Running  bool
	}
	e.call(context.Background(), "GET", "/exec/"+ex.ID+"/json", nil, &st)
	if st.ExitCode != 0 {
		return "", fmt.Errorf("%s\n(exit code %d)", text, st.ExitCode)
	}
	return text, nil
}

type cappedWriter struct {
	w io.Writer
	n int
}

func (c *cappedWriter) Write(b []byte) (int, error) {
	if c.n > 0 {
		k := min(len(b), c.n)
		c.w.Write(b[:k])
		c.n -= k
	}
	return len(b), nil
}

// dockerDemux copies an exec's or attach's output without a TTY: stdout and stderr in frames, each with an 8-byte header
// of its stream and size. Output that doesn't start with such a header (an engine that sends it raw) is copied as it is.
func dockerDemux(w io.Writer, r io.Reader) error {
	br := bufio.NewReader(r)
	var hdr [8]byte
	for first := true; ; first = false {
		if n, err := io.ReadFull(br, hdr[:]); err != nil {
			if first {
				w.Write(hdr[:n]) // short and raw
			}
			if err == io.ErrUnexpectedEOF {
				err = io.EOF
			}
			return err
		}
		if hdr[0] > 2 || hdr[1] != 0 || hdr[2] != 0 || hdr[3] != 0 {
			if !first {
				return fmt.Errorf("bad stream header % x", hdr)
			}
			w.Write(hdr[:])
			_, err := io.Copy(w, br)
			return err
		}
		if _, err := io.CopyN(w, br, int64(binary.BigEndian.Uint32(hdr[4:]))); err != nil {
			return err
		}
	}
}

// dockerShellAction opens a shell in container ARG_ID, or runs ARG_CMD, on this process's terminal: the module's
// terminal action (terminal.go).
func dockerShellAction(ctx context.Context, e *dockerEngine, env func(string) string) (string, error) {
	c, err := dockerContainer(ctx, e, env)
	if err != nil {
		return "", err
	}
	if !c.State.Running {
		return "", fmt.Errorf("%s isn't running", c.Name)
	}
	cmd := []string{"/bin/sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash; else exec sh; fi"}
	if s := env("ARG_CMD"); s != "" {
		cmd = []string{"/bin/sh", "-c", s}
	}
	code, err := dockerShell(ctx, e, c.ID, cmd, os.Stdin, os.Stdout)
	if err != nil {
		return "", err
	}
	if code != 0 {
		os.Exit(code)
	}
	return "", nil
}

// dockerShell runs cmd in a container with a TTY, through tty: in raw mode, so the container's terminal does the
// echoing and editing, at its size and following it. It returns the command's exit code.
func dockerShell(ctx context.Context, e *dockerEngine, id string, cmd []string, tty, out *os.File) (int, error) {
	cols, rows, err := termSize(tty)
	if err != nil {
		return 0, errors.New("shell opens a terminal: open it from a dashboard")
	}
	restore, err := makeRaw(tty)
	if err != nil {
		return 0, err
	}
	defer restore()
	var ex struct {
		ID string `json:"Id"`
	}
	if err := e.call(ctx, "POST", "/containers/"+url.PathEscape(id)+"/exec", map[string]any{"AttachStdin": true, "AttachStdout": true, "AttachStderr": true,
		"Tty": true, "Cmd": cmd, "Env": []string{"TERM=xterm-256color"}, "ConsoleSize": []int{rows, cols}}, &ex); err != nil {
		return 0, err
	}
	// The start upgrades its connection to a raw stream both ways, which http.Client doesn't do: by hand.
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", e.sock)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	body := `{"Detach":false,"Tty":true}`
	fmt.Fprintf(conn, "POST /exec/%s/start HTTP/1.1\r\nHost: docker\r\nContent-Type: application/json\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: %d\r\n\r\n%s", ex.ID, len(body), body)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return 0, fmt.Errorf("%s: %s", resp.Status, bytes.TrimSpace(b))
	}
	resize := func() {
		if c, r, err := termSize(tty); err == nil {
			e.call(ctx, "POST", fmt.Sprintf("/exec/%s/resize?h=%d&w=%d", ex.ID, r, c), nil, nil)
		}
	}
	resize()
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for range winch {
			resize()
		}
	}()
	go io.Copy(conn, tty)
	io.Copy(out, br) // until the command ends
	var st struct{ ExitCode int }
	e.call(context.Background(), "GET", "/exec/"+ex.ID+"/json", nil, &st)
	return st.ExitCode, nil
}
