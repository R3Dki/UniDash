package unidash

// "unidash kubernetes watch": the kubernetes module's reader (kube.go has the client).

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

func kubeCmd(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: unidash kubernetes watch [-kubeconfig PATH] [-context NAME] [-namespaces a,b] [-logs '*'|a,b] [-state DIR] [-since DURATION] [-every DURATION]\n"+
			"       unidash kubernetes ACTION, with its arguments as ARG_<KEY> and the settings as SETTING_<KEY>; actions: "+strings.Join(slices.Sorted(maps.Keys(kubeActions)), ", "))
		os.Exit(2)
	}
	if args[0] == "watch" {
		kubeWatchCmd(args[1:])
		return
	}
	kubeActionCmd(args[0])
}

func kubeWatchCmd(args []string) {
	flags := flag.NewFlagSet("kubernetes watch", flag.ExitOnError)
	cfg := flags.String("kubeconfig", os.Getenv("SETTING_KUBECONFIG"), "a kubeconfig's path, in-cluster, or the API server's address (default: $KUBECONFIG, ~/.kube/config, else a pod's service account)")
	kctx := flags.String("context", os.Getenv("SETTING_CONTEXT"), "the kubeconfig's context (default: its current one)")
	nss := flags.String("namespaces", os.Getenv("SETTING_NAMESPACES"), "only these namespaces, comma-separated (default: all)")
	logs := flags.String("logs", os.Getenv("SETTING_LOGS"), "follow the logs of the pods of these namespaces, comma-separated, or * for all (default: none)")
	state := flags.String("state", os.Getenv("UNIDASH_STATE"), "folder to keep the last event's and each container's last log line's time in")
	since := flags.Duration("since", 0, "how far back the logs of containers running when it starts begin, like 1h")
	every := flags.Duration("every", 15*time.Second, "how often it reads the cluster")
	flags.Parse(args)
	k, err := newKubeClient(*cfg, *kctx)
	if err != nil {
		log.Fatalf("kubernetes: %v", err) // said now, rather than retried in silence: it's started again later
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	w := newKubeWatch(k, os.Stdout, *state, max(*every, time.Second))
	w.namespaces, w.logNS, w.since = kubeList(*nss), kubeList(*logs), *since
	if base, token := os.Getenv("UNIDASH_URL"), os.Getenv("UNIDASH_TOKEN"); base != "" && token != "" {
		dir, _ := os.Getwd() // its run script runs in its module's folder, named as the module
		w.rec.own = &ownAPI{base: strings.TrimRight(base, "/"), token: token, module: filepath.Base(dir), client: &http.Client{Timeout: 30 * time.Second}}
	}
	w.loop(ctx)
	w.logs.Wait()
}

// kubeList splits a comma-separated setting.
func kubeList(s string) []string {
	var out []string
	for v := range strings.SplitSeq(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

type kubeWatch struct {
	k          *kubeClient
	enc        *json.Encoder
	mu         sync.Mutex // the encoder, shared with the log followers
	rec        *dockerWatch
	state      string
	every      time.Duration
	namespaces []string // only these; nil for all
	logNS      []string // the pods whose logs it follows: their namespaces, or "*"; nil for none
	since      time.Duration
	missing    string // what it may not read, as said last

	evFloor time.Time       // events before this were written before it started
	evSeen  map[string]bool // events (uid/resourceVersion) written, or too old, of the last list
	evLast  time.Time       // the newest event written, kept in events.json
	evSaved time.Time

	lmu       sync.Mutex
	following map[string]context.CancelFunc // namespace/pod/container → stops following it
	logLast   map[string]time.Time          // namespace/pod/container → its last line's time, kept in logs.json
	logDirty  bool
	started   bool // after its first read: containers seen later are read from their start
	logs      sync.WaitGroup
	noted     bool
}

// kubeMaxFollow is how many containers' logs it follows at once.
// shortcut: a stream each, over one HTTP/2 connection or a few; a cluster with more running containers wants a log
// shipper (Alloy, Fluent Bit) pushing to UniDash instead.
const kubeMaxFollow = 200

func newKubeWatch(k *kubeClient, out io.Writer, state string, every time.Duration) *kubeWatch {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return &kubeWatch{k: k, enc: enc, state: state, every: every, evSeen: map[string]bool{},
		rec:       &dockerWatch{written: map[string]map[string]string{}, missing: map[string]bool{}}, // its records' writer
		following: map[string]context.CancelFunc{}, logLast: map[string]time.Time{}}
}

func (w *kubeWatch) print(v any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.enc.Encode(v)
}

// loop reads the cluster every w.every until ctx ends.
func (w *kubeWatch) loop(ctx context.Context) {
	w.loadState()
	tick := time.NewTicker(w.every)
	defer tick.Stop()
	for {
		if err := w.read(ctx); err != nil && ctx.Err() == nil {
			log.Printf("kubernetes: %v", err)
		}
		w.saveState()
		select {
		case <-ctx.Done():
			w.saveState()
			return
		case <-tick.C:
		}
	}
}

// The API's objects, as far as they're read. JSON's names match the fields without regard to case.
type (
	kMeta struct {
		Name, Namespace, UID, ResourceVersion string
		CreationTimestamp                     time.Time
		DeletionTimestamp                     *time.Time
		Labels                                map[string]string
		OwnerReferences                       []struct{ Kind, Name string }
	}
	kNamespace struct {
		Metadata kMeta
		Status   struct{ Phase string }
	}
	kNode struct {
		Metadata kMeta
		Spec     struct{ Unschedulable bool }
		Status   struct {
			Capacity, Allocatable map[string]string
			Conditions            []struct{ Type, Status, Reason, Message string }
			Addresses             []struct{ Type, Address string }
			NodeInfo              struct {
				KubeletVersion, OSImage, KernelVersion, ContainerRuntimeVersion, Architecture string
			}
		}
	}
	kContainerStatus struct {
		Name         string
		Ready        bool
		RestartCount int
		State        struct {
			Waiting    *struct{ Reason string }
			Running    *struct{ StartedAt time.Time }
			Terminated *struct {
				Reason   string
				ExitCode int
			}
		}
	}
	kPod struct {
		Metadata kMeta
		Spec     struct {
			NodeName   string
			Containers []struct{ Name, Image string }
		}
		Status struct {
			Phase, Reason, PodIP                     string
			StartTime                                *time.Time
			ContainerStatuses, InitContainerStatuses []kContainerStatus
		}
	}
	kWorkload struct { // a deployment, statefulset or daemonset
		Kind     string
		Metadata kMeta
		Spec     struct {
			Replicas *int
			Template struct {
				Spec struct {
					Containers []struct{ Name, Image string }
				}
			}
		}
		Status struct {
			Replicas, ReadyReplicas, UpdatedReplicas, AvailableReplicas                  int
			DesiredNumberScheduled, NumberReady, UpdatedNumberScheduled, NumberAvailable int
		}
	}
	kService struct {
		Metadata kMeta
		Spec     struct {
			Type, ClusterIP string
			ExternalIPs     []string
			Selector        map[string]string
			Ports           []struct {
				Name, Protocol string
				Port, NodePort int
				TargetPort     any
			}
		}
		Status struct {
			LoadBalancer struct {
				Ingress []struct{ IP, Hostname string }
			}
		}
	}
	kIngress struct {
		Metadata kMeta
		Spec     struct {
			IngressClassName *string
			TLS              []struct{ Hosts []string }
			Rules            []struct {
				Host string
				HTTP *struct {
					Paths []struct {
						Path    string
						Backend struct {
							Service *struct {
								Name string
								Port struct {
									Number int
									Name   string
								}
							}
						}
					}
				}
			}
		}
		Status struct {
			LoadBalancer struct {
				Ingress []struct{ IP, Hostname string }
			}
		}
	}
	kJob struct { // a job or a cronjob
		Metadata kMeta
		Spec     struct {
			Schedule    string
			Suspend     *bool
			Completions *int
		}
		Status struct {
			Active                               any // a job's count, a cronjob's list
			Succeeded, Failed                    int
			StartTime, CompletionTime            *time.Time
			LastScheduleTime, LastSuccessfulTime *time.Time
			Conditions                           []struct{ Type, Status string }
		}
	}
	kEvent struct {
		Metadata              kMeta
		InvolvedObject        struct{ Kind, Namespace, Name string }
		Reason, Message, Type string
		Count                 int
		FirstTimestamp        *time.Time
		LastTimestamp         *time.Time
		EventTime             *time.Time
		Series                *struct {
			Count            int
			LastObservedTime *time.Time
		}
		Source             struct{ Component string }
		ReportingComponent string
	}
	kUsage      struct{ CPU, Memory string }
	kNodeMetric struct {
		Metadata kMeta
		Usage    kUsage
	}
	kPodMetric struct {
		Metadata   kMeta
		Containers []struct{ Usage kUsage }
	}
)

// kubeQuantity reads a Kubernetes quantity (250m, 2, 1.5, 129e6, 512Mi, 1G) as a number: cores, bytes, pods.
func kubeQuantity(s string) float64 {
	s = strings.TrimSpace(s)
	mult := 1.0
	for _, u := range []struct {
		suffix string
		m      float64
	}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"Pi", 1 << 50}, {"Ei", 1 << 60},
		{"n", 1e-9}, {"u", 1e-6}, {"m", 1e-3}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"P", 1e15}, {"E", 1e18}} {
		if strings.HasSuffix(s, u.suffix) {
			s, mult = strings.TrimSuffix(s, u.suffix), u.m
			break
		}
	}
	var v float64
	if _, err := fmt.Sscan(s, &v); err != nil {
		return 0
	}
	return v * mult
}

// kubePodStatus is a pod's state as kubectl's STATUS column says it: a container's reason (CrashLoopBackOff,
// ImagePullBackOff, Completed, OOMKilled…), Terminating, else its phase.
func kubePodStatus(p *kPod) string {
	if p.Metadata.DeletionTimestamp != nil {
		return "Terminating"
	}
	for _, c := range p.Status.InitContainerStatuses {
		if w := c.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" {
			return "Init:" + w.Reason
		}
		if t := c.State.Terminated; t != nil && t.ExitCode != 0 {
			return "Init:" + cmp.Or(t.Reason, "Error")
		}
	}
	status := cmp.Or(p.Status.Reason, p.Status.Phase, "Unknown")
	for _, c := range slices.Backward(p.Status.ContainerStatuses) {
		if w := c.State.Waiting; w != nil && w.Reason != "" {
			return w.Reason
		}
		if t := c.State.Terminated; t != nil && t.Reason != "" {
			status = t.Reason
		}
	}
	return status
}

// kubeWorkloadOf names what made a pod: a deployment (through its replicaset), statefulset, daemonset or job.
func kubeWorkloadOf(p *kPod) string {
	for _, o := range p.Metadata.OwnerReferences {
		if o.Kind == "ReplicaSet" {
			if h := p.Metadata.Labels["pod-template-hash"]; h != "" {
				return strings.TrimSuffix(o.Name, "-"+h)
			}
		}
		return o.Name
	}
	return p.Metadata.Name
}

func kubeUnix(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.Unix()
}

func kubeLB(ing []struct{ IP, Hostname string }) []string {
	var out []string
	for _, i := range ing {
		out = append(out, cmp.Or(i.IP, i.Hostname))
	}
	return out
}

// read reads the cluster: its records, a message for its history tables, its new events, and the log followers.
func (w *kubeWatch) read(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, max(w.every, 30*time.Second))
	defer cancel()
	var version struct{ GitVersion, Platform string }
	if err := w.k.call(ctx, "GET", "/version", "", nil, &version); err != nil {
		return fmt.Errorf("the API server at %s: %w", w.k.base, err)
	}
	var missing []string
	var firstErr error
	// list reads one kind of object, in w.namespaces when it's namespaced; one it may not read is left empty, and said.
	list := func(path, what string, namespaced bool, out any) {
		paths := []string{path}
		if namespaced && len(w.namespaces) > 0 {
			paths = nil
			i := strings.LastIndexByte(path, '/')
			for _, ns := range w.namespaces {
				paths = append(paths, path[:i]+"/namespaces/"+url.PathEscape(ns)+path[i:])
			}
		}
		var items []json.RawMessage
		for _, p := range paths { // shortcut: whole lists, no paging; fine for thousands of objects
			var l struct{ Items []json.RawMessage }
			if err := w.k.call(ctx, "GET", p, "", nil, &l); err != nil {
				switch kubeCode(err) {
				case http.StatusForbidden:
					missing = append(missing, what+" (not allowed)")
				case http.StatusNotFound, http.StatusServiceUnavailable:
					if what != "metrics" {
						missing = append(missing, what+" (not in this cluster)")
					}
				default:
					firstErr = cmp.Or(firstErr, fmt.Errorf("%s: %w", what, err))
				}
				return
			}
			items = append(items, l.Items...)
		}
		b, _ := json.Marshal(items)
		json.Unmarshal(b, out)
	}
	var (
		nodes          []kNode
		nss            []kNamespace
		pods           []kPod
		deps, sts, dss []kWorkload
		svcs           []kService
		ings           []kIngress
		jobs, crons    []kJob
		events         []kEvent
		nodeMetrics    []kNodeMetric
		podMetrics     []kPodMetric
	)
	if len(w.namespaces) == 0 {
		list("/api/v1/namespaces", "namespaces", false, &nss)
	} else {
		for _, ns := range w.namespaces {
			nss = append(nss, kNamespace{Metadata: kMeta{Name: ns}})
		}
	}
	list("/api/v1/nodes", "nodes", false, &nodes)
	list("/api/v1/pods", "pods", true, &pods)
	list("/apis/apps/v1/deployments", "deployments", true, &deps)
	list("/apis/apps/v1/statefulsets", "statefulsets", true, &sts)
	list("/apis/apps/v1/daemonsets", "daemonsets", true, &dss)
	list("/api/v1/services", "services", true, &svcs)
	list("/apis/networking.k8s.io/v1/ingresses", "ingresses", true, &ings)
	list("/apis/batch/v1/jobs", "jobs", true, &jobs)
	list("/apis/batch/v1/cronjobs", "cronjobs", true, &crons)
	list("/api/v1/events", "events", true, &events)
	nm := len(missing)
	list("/apis/metrics.k8s.io/v1beta1/nodes", "metrics", false, &nodeMetrics)
	list("/apis/metrics.k8s.io/v1beta1/pods", "metrics", true, &podMetrics)
	metrics := len(missing) == nm && (len(nodeMetrics) > 0 || len(podMetrics) > 0)
	if firstErr != nil {
		return firstErr
	}
	if m := strings.Join(slices.Compact(missing), ", "); m != w.missing {
		w.missing = m
		if m != "" {
			log.Printf("kubernetes: it may not read %s: see the module's README for the role it needs", m)
		}
	}

	// nodes, with their use
	nodeUse := map[string]kUsage{}
	for _, m := range nodeMetrics {
		nodeUse[m.Metadata.Name] = m.Usage
	}
	podsOn := map[string]int{}
	for _, p := range pods {
		if p.Spec.NodeName != "" && p.Status.Phase != "Succeeded" && p.Status.Phase != "Failed" {
			podsOn[p.Spec.NodeName]++
		}
	}
	pct := func(a, b float64) any {
		if b <= 0 {
			return nil
		}
		return round1(100 * a / b)
	}
	var nodeRows, nodeStats []map[string]any
	var totCPU, totMem, usedCPU, usedMem float64
	ready := 0
	for _, n := range nodes {
		status, problems := "Unknown", []string{}
		for _, c := range n.Status.Conditions {
			switch {
			case c.Type == "Ready":
				status = map[string]string{"True": "Ready", "False": "NotReady"}[c.Status]
				status = cmp.Or(status, "Unknown")
			case c.Status == "True": // MemoryPressure, DiskPressure, PIDPressure, NetworkUnavailable
				problems = append(problems, c.Type)
			}
		}
		if status == "Ready" {
			ready++
		}
		var roles []string
		for l := range n.Metadata.Labels {
			if r, ok := strings.CutPrefix(l, "node-role.kubernetes.io/"); ok && r != "" {
				roles = append(roles, r)
			}
		}
		slices.Sort(roles)
		ip := ""
		for _, a := range n.Status.Addresses {
			if a.Type == "InternalIP" && ip == "" {
				ip = a.Address
			}
		}
		cpus, mem := kubeQuantity(n.Status.Allocatable["cpu"]), kubeQuantity(n.Status.Allocatable["memory"])
		totCPU, totMem = totCPU+cpus, totMem+mem
		row := map[string]any{"name": n.Metadata.Name, "status": status, "schedulable": !n.Spec.Unschedulable,
			"roles": strings.Join(roles, ", "), "version": n.Status.NodeInfo.KubeletVersion, "os": n.Status.NodeInfo.OSImage,
			"kernel": n.Status.NodeInfo.KernelVersion, "runtime": n.Status.NodeInfo.ContainerRuntimeVersion, "arch": n.Status.NodeInfo.Architecture,
			"ip": ip, "cpus": round1(cpus), "memory": int64(mem), "max_pods": int(kubeQuantity(n.Status.Allocatable["pods"])),
			"pods": podsOn[n.Metadata.Name], "problems": strings.Join(problems, ", "), "created": n.Metadata.CreationTimestamp.Unix()}
		if u, ok := nodeUse[n.Metadata.Name]; ok {
			c, m := kubeQuantity(u.CPU)*1000, kubeQuantity(u.Memory)
			usedCPU, usedMem = usedCPU+c, usedMem+m
			row["cpu"], row["mem"], row["cpu_pct"], row["mem_pct"] = math.Round(c), int64(m), pct(c/1000, cpus), pct(m, mem)
			nodeStats = append(nodeStats, map[string]any{"node": n.Metadata.Name, "cpu": row["cpu"], "cpu_pct": row["cpu_pct"], "mem": row["mem"], "mem_pct": row["mem_pct"]})
		}
		nodeRows = append(nodeRows, row)
	}

	// pods, with their use
	podUse := map[string][2]float64{}
	for _, m := range podMetrics {
		var c, mem float64
		for _, ct := range m.Containers {
			c += kubeQuantity(ct.Usage.CPU) * 1000
			mem += kubeQuantity(ct.Usage.Memory)
		}
		podUse[m.Metadata.Namespace+"/"+m.Metadata.Name] = [2]float64{c, mem}
	}
	var podRows, podStats []map[string]any
	phases := map[string]int{}
	podsIn := map[string]int{}
	restarts := 0
	for i := range pods {
		p := &pods[i]
		id := p.Metadata.Namespace + "/" + p.Metadata.Name
		phases[p.Status.Phase]++
		podsIn[p.Metadata.Namespace]++
		n, rd, rs := len(p.Spec.Containers), 0, 0
		var names, images []string
		for _, c := range p.Spec.Containers {
			names, images = append(names, c.Name), append(images, c.Image)
		}
		for _, c := range p.Status.ContainerStatuses {
			if c.Ready {
				rd++
			}
			rs += c.RestartCount
		}
		restarts += rs
		row := map[string]any{"id": id, "namespace": p.Metadata.Namespace, "name": p.Metadata.Name, "status": kubePodStatus(p),
			"phase": p.Status.Phase, "ready": fmt.Sprintf("%d/%d", rd, n), "restarts": rs, "node": p.Spec.NodeName, "ip": p.Status.PodIP,
			"workload": kubeWorkloadOf(p), "containers": clip(strings.Join(names, ", "), 1000), "images": clip(strings.Join(images, ", "), 1000),
			"created": p.Metadata.CreationTimestamp.Unix(), "started": kubeUnix(p.Status.StartTime)}
		if u, ok := podUse[id]; ok {
			row["cpu"], row["mem"] = math.Round(u[0]), int64(u[1])
			podStats = append(podStats, map[string]any{"pod": id, "namespace": p.Metadata.Namespace, "cpu": row["cpu"], "mem": row["mem"]})
		}
		podRows = append(podRows, row)
	}

	// deployments, statefulsets and daemonsets
	var wlRows []map[string]any
	wlReady := 0
	for _, g := range []struct {
		kind string
		list []kWorkload
	}{{"deployment", deps}, {"statefulset", sts}, {"daemonset", dss}} {
		for _, d := range g.list {
			desired, rd, up, av := 1, d.Status.ReadyReplicas, d.Status.UpdatedReplicas, d.Status.AvailableReplicas
			if d.Spec.Replicas != nil {
				desired = *d.Spec.Replicas
			}
			if g.kind == "daemonset" {
				desired, rd, up, av = d.Status.DesiredNumberScheduled, d.Status.NumberReady, d.Status.UpdatedNumberScheduled, d.Status.NumberAvailable
			}
			state := "partly ready"
			switch {
			case desired == 0:
				state = "scaled to 0"
			case rd >= desired && up >= desired:
				state = "ready"
			case rd >= desired:
				state = "updating"
			case rd == 0:
				state = "down"
			}
			if state == "ready" || state == "scaled to 0" {
				wlReady++
			}
			var images []string
			for _, c := range d.Spec.Template.Spec.Containers {
				images = append(images, c.Image)
			}
			wlRows = append(wlRows, map[string]any{"id": g.kind + "/" + d.Metadata.Namespace + "/" + d.Metadata.Name, "kind": g.kind,
				"namespace": d.Metadata.Namespace, "name": d.Metadata.Name, "state": state, "ready": fmt.Sprintf("%d/%d", rd, desired),
				"desired": desired, "ready_n": rd, "updated": up, "available": av, "images": clip(strings.Join(images, ", "), 1000),
				"created": d.Metadata.CreationTimestamp.Unix()})
		}
	}

	// services and ingresses
	var svcRows []map[string]any
	for _, s := range svcs {
		var ports []string
		for _, p := range s.Spec.Ports {
			t := fmt.Sprint(p.Port)
			if p.NodePort > 0 {
				t += fmt.Sprintf(":%d", p.NodePort)
			}
			ports = append(ports, t+"/"+cmp.Or(p.Protocol, "TCP"))
		}
		var sel []string
		for k, v := range s.Spec.Selector {
			sel = append(sel, k+"="+v)
		}
		slices.Sort(sel)
		svcRows = append(svcRows, map[string]any{"id": s.Metadata.Namespace + "/" + s.Metadata.Name, "namespace": s.Metadata.Namespace,
			"name": s.Metadata.Name, "type": s.Spec.Type, "cluster_ip": s.Spec.ClusterIP,
			"external": clip(strings.Join(append(slices.Clone(s.Spec.ExternalIPs), kubeLB(s.Status.LoadBalancer.Ingress)...), ", "), 1000),
			"ports":    clip(strings.Join(ports, ", "), 1000), "selector": clip(strings.Join(sel, ", "), 1000), "created": s.Metadata.CreationTimestamp.Unix()})
	}
	var ingRows []map[string]any
	for _, in := range ings {
		var hosts, routes []string
		for _, r := range in.Spec.Rules {
			hosts = append(hosts, cmp.Or(r.Host, "*"))
			if r.HTTP == nil {
				continue
			}
			for _, p := range r.HTTP.Paths {
				to := "?"
				if s := p.Backend.Service; s != nil {
					to = s.Name + ":" + cmp.Or(s.Port.Name, fmt.Sprint(s.Port.Number))
				}
				routes = append(routes, r.Host+cmp.Or(p.Path, "/")+" → "+to)
			}
		}
		class := ""
		if in.Spec.IngressClassName != nil {
			class = *in.Spec.IngressClassName
		}
		ingRows = append(ingRows, map[string]any{"id": in.Metadata.Namespace + "/" + in.Metadata.Name, "namespace": in.Metadata.Namespace,
			"name": in.Metadata.Name, "class": class, "hosts": clip(strings.Join(slices.Compact(hosts), ", "), 1000),
			"address": strings.Join(kubeLB(in.Status.LoadBalancer.Ingress), ", "), "routes": clip(strings.Join(routes, ", "), 1000),
			"tls": len(in.Spec.TLS) > 0, "created": in.Metadata.CreationTimestamp.Unix()})
	}

	// jobs and cronjobs
	var jobRows []map[string]any
	for _, j := range crons {
		active := 0
		if a, ok := j.Status.Active.([]any); ok {
			active = len(a)
		}
		state := "scheduled"
		if j.Spec.Suspend != nil && *j.Spec.Suspend {
			state = "suspended"
		} else if active > 0 {
			state = "running"
		}
		jobRows = append(jobRows, map[string]any{"id": "cronjob/" + j.Metadata.Namespace + "/" + j.Metadata.Name, "kind": "cronjob",
			"namespace": j.Metadata.Namespace, "name": j.Metadata.Name, "schedule": j.Spec.Schedule, "state": state, "active": active,
			"last": kubeUnix(j.Status.LastScheduleTime), "last_success": kubeUnix(j.Status.LastSuccessfulTime), "created": j.Metadata.CreationTimestamp.Unix()})
	}
	for _, j := range jobs {
		active, _ := j.Status.Active.(float64)
		state := "running"
		for _, c := range j.Status.Conditions {
			if c.Status == "True" && (c.Type == "Complete" || c.Type == "Failed") {
				state = map[string]string{"Complete": "complete", "Failed": "failed"}[c.Type]
			}
		}
		owner := ""
		for _, o := range j.Metadata.OwnerReferences {
			if o.Kind == "CronJob" {
				owner = o.Name
			}
		}
		jobRows = append(jobRows, map[string]any{"id": "job/" + j.Metadata.Namespace + "/" + j.Metadata.Name, "kind": "job",
			"namespace": j.Metadata.Namespace, "name": j.Metadata.Name, "state": state, "active": int(active), "succeeded": j.Status.Succeeded,
			"failed": j.Status.Failed, "last": kubeUnix(j.Status.StartTime), "finished": kubeUnix(j.Status.CompletionTime), "cronjob": owner,
			"created": j.Metadata.CreationTimestamp.Unix()})
	}

	var nsRows []map[string]any
	for _, n := range nss {
		nsRows = append(nsRows, map[string]any{"name": n.Metadata.Name, "status": n.Status.Phase, "pods": podsIn[n.Metadata.Name],
			"created": kubeUnix(&n.Metadata.CreationTimestamp)})
	}
	server := w.k.base
	if strings.HasPrefix(w.k.source, "unix://") {
		server = w.k.source
	}
	cluster := map[string]any{"id": "cluster", "server": server, "context": w.k.context, "contexts": clip(strings.Join(w.k.contexts, ", "), 1000),
		"version": version.GitVersion, "platform": version.Platform, "nodes": len(nodes), "nodes_ready": ready, "namespaces": len(nsRows),
		"pods": len(pods), "pods_running": phases["Running"], "pods_pending": phases["Pending"], "pods_failed": phases["Failed"],
		"workloads": len(wlRows), "workloads_ready": wlReady, "services": len(svcRows), "ingresses": len(ingRows), "jobs": len(jobRows),
		"restarts": restarts, "cpus": round1(totCPU), "memory": int64(totMem), "metrics": metrics, "missing": clip(w.missing, 1000),
		"only": strings.Join(w.namespaces, ", ")}
	totals := map[string]any{"nodes": len(nodes), "nodes_ready": ready, "pods": len(pods), "pods_running": phases["Running"],
		"pods_pending": phases["Pending"], "pods_failed": phases["Failed"], "restarts": restarts}
	if metrics {
		cluster["cpu"], cluster["mem"], cluster["cpu_pct"], cluster["mem_pct"] = math.Round(usedCPU), int64(usedMem), pct(usedCPU/1000, totCPU), pct(usedMem, totMem)
		totals["cpu"], totals["mem"], totals["cpu_pct"], totals["mem_pct"] = cluster["cpu"], cluster["mem"], cluster["cpu_pct"], cluster["mem_pct"]
	}
	w.print(map[string]any{"table": "totals", "totals": []map[string]any{totals}, "nodestats": nodeStats, "podstats": podStats})

	w.writeEvents(events)
	w.followLogs(parent, pods) // not ctx: they outlast the read

	if w.rec.own == nil {
		return nil
	}
	var errs []error
	for _, t := range []struct {
		name, key string
		rows      []map[string]any
	}{{"cluster", "id", []map[string]any{cluster}}, {"nodes", "name", nodeRows}, {"namespaces", "name", nsRows}, {"pods", "id", podRows},
		{"workloads", "id", wlRows}, {"services", "id", svcRows}, {"ingresses", "id", ingRows}, {"jobs", "id", jobRows}} {
		if err := w.rec.sync(ctx, t.name, t.key, t.rows); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("records: %w", errs[0])
	}
	return nil
}

// ---- events

// writeEvents writes the events it hasn't yet as log lines. The API server keeps events for an hour, and this polls
// them, so one is told apart by its uid and resourceVersion (which changes as it repeats).
func (w *kubeWatch) writeEvents(events []kEvent) {
	seen := map[string]bool{}
	for i := range events {
		ev := &events[i]
		key := ev.Metadata.UID + "/" + ev.Metadata.ResourceVersion
		at := ev.Metadata.CreationTimestamp
		for _, t := range []*time.Time{ev.EventTime, ev.FirstTimestamp, ev.LastTimestamp} {
			if t != nil && t.After(at) {
				at = *t
			}
		}
		if ev.Series != nil && ev.Series.LastObservedTime != nil && ev.Series.LastObservedTime.After(at) {
			at = *ev.Series.LastObservedTime
		}
		seen[key] = true
		if w.evSeen[key] || at.Before(w.evFloor) {
			continue
		}
		w.print(kubeEventLine(ev, at))
		if at.After(w.evLast) {
			w.evLast = at
		}
	}
	w.evSeen = seen
}

// kubeEventLine is an event as a log line.
func kubeEventLine(ev *kEvent, at time.Time) *dockerEntry {
	o := ev.InvolvedObject
	level := "info"
	if ev.Type == "Warning" {
		level = "warn"
	}
	count := ev.Count
	if ev.Series != nil {
		count = max(count, ev.Series.Count)
	}
	text := strings.TrimSpace(o.Kind+" "+o.Name) + ": " + ev.Reason
	if m := strings.TrimSpace(ev.Message); m != "" {
		text += ": " + m
	}
	if count > 1 {
		text += fmt.Sprintf(" (%d times)", count)
	}
	labels := map[string]string{"stream": "events"}
	for k, v := range map[string]string{"namespace": cmp.Or(o.Namespace, ev.Metadata.Namespace), "kind": o.Kind} {
		if v != "" {
			labels[k] = v
		}
	}
	return &dockerEntry{sourceEntry{TS: at.UTC().Format(time.RFC3339Nano), Line: clip(text, 8000), Labels: labels}, level,
		map[string]any{"object": o.Name, "reason": ev.Reason, "count": count, "component": cmp.Or(ev.ReportingComponent, ev.Source.Component)}}
}

// ---- pods' logs

// followLogs follows the logs of the running containers of the pods in w.logNS, starting and stopping as they come
// and go.
func (w *kubeWatch) followLogs(ctx context.Context, pods []kPod) {
	if len(w.logNS) == 0 {
		return
	}
	type target struct {
		ns, pod, container string
		labels             map[string]string
	}
	want := map[string]target{}
	exists := map[string]bool{}
	for i := range pods {
		p := &pods[i]
		if !slices.Contains(w.logNS, "*") && !slices.Contains(w.logNS, p.Metadata.Namespace) {
			continue
		}
		exists[p.Metadata.Namespace+"/"+p.Metadata.Name] = true
		for _, c := range p.Status.ContainerStatuses {
			if c.State.Running == nil {
				continue
			}
			want[p.Metadata.Namespace+"/"+p.Metadata.Name+"/"+c.Name] = target{p.Metadata.Namespace, p.Metadata.Name, c.Name,
				map[string]string{"stream": "pods", "namespace": p.Metadata.Namespace, "workload": kubeWorkloadOf(p), "container": c.Name}}
		}
	}
	w.lmu.Lock()
	defer w.lmu.Unlock()
	for key, stop := range w.following {
		if _, ok := want[key]; !ok {
			stop()
			delete(w.following, key)
		}
	}
	for key := range w.logLast {
		if i := strings.LastIndexByte(key, '/'); !exists[key[:max(i, 0)]] {
			delete(w.logLast, key) // its pod is gone
			w.logDirty = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if w.following[key] != nil {
			continue
		}
		if len(w.following) >= kubeMaxFollow {
			if !w.noted {
				log.Printf("kubernetes: following the logs of %d containers, the most it does; name fewer namespaces in the logs setting", kubeMaxFollow)
				w.noted = true
			}
			break
		}
		if _, ok := w.logLast[key]; !ok && !w.started {
			w.logLast[key] = time.Now().Add(-w.since) // running before it started: from -since ago; later ones from their start
		}
		t := want[key]
		cctx, cancel := context.WithCancel(ctx)
		w.following[key] = cancel
		w.logs.Go(func() { w.followLog(cctx, key, t.ns, t.pod, t.container, t.labels) })
	}
	w.started = true
}

// followLog follows one container's log until ctx ends, again after it breaks or the container restarts.
func (w *kubeWatch) followLog(ctx context.Context, key, ns, pod, container string, labels map[string]string) {
	delay := time.Second
	for ctx.Err() == nil {
		w.lmu.Lock()
		last := w.logLast[key]
		w.lmu.Unlock()
		q := url.Values{"container": {container}, "follow": {"true"}, "timestamps": {"true"}}
		if !last.IsZero() {
			q.Set("sinceTime", last.UTC().Format(time.RFC3339)) // whole seconds: that second's lines come again, and are skipped
		}
		start := time.Now()
		resp, err := w.k.do(ctx, "GET", "/api/v1/namespaces/"+url.PathEscape(ns)+"/pods/"+url.PathEscape(pod)+"/log?"+q.Encode(), "", nil)
		if err == nil {
			br := bufio.NewReader(resp.Body)
			var buf []byte
			for {
				line, _, rerr := readLine(br, buf[:0])
				buf = line
				if s := strings.TrimRight(string(line), "\r\n"); s != "" {
					at := time.Now()
					if ts, text, ok := strings.Cut(s, " "); ok {
						if t, perr := time.Parse(time.RFC3339Nano, ts); perr == nil {
							at, s = t, text
						}
					}
					if !at.After(last) {
						continue
					}
					last = at
					w.print(struct {
						sourceEntry
						Fields map[string]string `json:"fields"`
					}{sourceEntry{TS: at.UTC().Format(time.RFC3339Nano), Line: s, Labels: labels}, map[string]string{"pod": pod}})
					w.lmu.Lock()
					w.logLast[key], w.logDirty = at, true
					w.lmu.Unlock()
				}
				if rerr != nil {
					break
				}
			}
			resp.Body.Close()
		} else if ctx.Err() == nil && kubeCode(err) != http.StatusBadRequest { // 400: the container is starting or gone
			log.Printf("kubernetes: logs of %s: %v", key, err)
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

// ---- state

func (w *kubeWatch) loadState() {
	w.evFloor = time.Now()
	if w.state == "" {
		return
	}
	var last time.Time
	if b, err := os.ReadFile(filepath.Join(w.state, "events.json")); err == nil && json.Unmarshal(b, &last) == nil && time.Since(last) < 2*time.Hour {
		w.evFloor, w.evLast, w.evSaved = last, last, last
	}
	if b, err := os.ReadFile(filepath.Join(w.state, "logs.json")); err == nil {
		json.Unmarshal(b, &w.logLast)
	}
}

func (w *kubeWatch) saveState() {
	if w.state == "" {
		return
	}
	if !w.evLast.Equal(w.evSaved) {
		b, _ := json.Marshal(w.evLast)
		if err := writeAtomic(filepath.Join(w.state, "events.json"), b); err == nil {
			w.evSaved = w.evLast
		}
	}
	w.lmu.Lock()
	if !w.logDirty {
		w.lmu.Unlock()
		return
	}
	b, _ := json.Marshal(w.logLast)
	w.logDirty = false
	w.lmu.Unlock()
	if err := writeAtomic(filepath.Join(w.state, "logs.json"), b); err != nil {
		log.Printf("kubernetes: %v", err)
	}
}
