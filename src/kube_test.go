package unidash

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// kubeTestCert makes a self-signed client certificate and its key, as PEM.
func kubeTestCert(t *testing.T) (certPEM, keyPEM []byte) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kubernetes-admin"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
}

// kubeFake is an API server on TLS that wants a client certificate or the token "tok", and a kubeconfig for it in
// kind's form, with a second context that logs in with the token.
func kubeFake(t *testing.T, h http.Handler) (kubeconfig []byte, ts *httptest.Server) {
	ts = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.PeerCertificates) == 0 && r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			io.WriteString(w, `{"kind":"Status","message":"Unauthorized","code":401}`)
			return
		}
		h.ServeHTTP(w, r)
	}))
	ts.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	ts.EnableHTTP2 = true
	ts.StartTLS()
	t.Cleanup(ts.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	cert, key := kubeTestCert(t)
	b64 := base64.StdEncoding.EncodeToString
	return []byte(fmt.Sprintf(`apiVersion: v1
clusters:
- cluster:
    certificate-authority-data: %s
    server: %s
  name: kind-kind
contexts:
- context:
    cluster: kind-kind
    user: kind-kind
  name: kind-kind
- context:
    cluster: kind-kind
    namespace: default
    user: "tok"
  name: other   # with a token
current-context: kind-kind
kind: Config
preferences: {}
users:
- name: kind-kind
  user:
    client-certificate-data: %s
    client-key-data: %s
- name: tok
  user:
    token: 'tok'
`, b64(ca), ts.URL, b64(cert), b64(key))), ts
}

func kubeFakeClient(t *testing.T, h http.Handler, context string) *kubeClient {
	cfg, _ := kubeFake(t, h)
	k, err := kubeFromConfig(cfg, t.TempDir(), context)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestKubeYAML(t *testing.T) {
	v, err := kubeYAML([]byte(`# k3s
apiVersion: v1
clusters:
- cluster:
    server: "https://127.0.0.1:6443"
    insecure-skip-tls-verify: true
  name: default
users:
- name: eks
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: aws
      args:
      - eks
      - get-token
      - --cluster-name
      - 'my cluster'
      env: []
      flow: ["a", "b"]
    empty:
`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"apiVersion": "v1",
		"clusters": []any{map[string]any{"cluster": map[string]any{"server": "https://127.0.0.1:6443", "insecure-skip-tls-verify": true}, "name": "default"}},
		"users": []any{map[string]any{"name": "eks", "user": map[string]any{"empty": nil, "exec": map[string]any{
			"apiVersion": "client.authentication.k8s.io/v1beta1", "command": "aws", "args": []any{"eks", "get-token", "--cluster-name", "my cluster"},
			"env": []any{}, "flow": []any{"a", "b"}}}}}}
	if !reflect.DeepEqual(v, want) {
		got, _ := json.MarshalIndent(v, "", " ")
		t.Errorf("got %s", got)
	}
	for _, bad := range []string{"a: 1\n  b: 2\n", "a:\n\tb: 1\n"} {
		if _, err := kubeYAML([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if v, err := kubeYAML([]byte(`{"current-context":"x"}`)); err != nil || v.(map[string]any)["current-context"] != "x" {
		t.Errorf("JSON: %v %v", v, err)
	}
}

func TestKubeQuantity(t *testing.T) {
	for s, want := range map[string]float64{"250m": 0.25, "2": 2, "1.5": 1.5, "123456789n": 0.123456789, "512Mi": 512 << 20,
		"1Gi": 1 << 30, "129e6": 129e6, "1G": 1e9, "8000Ki": 8000 << 10, "": 0, "x": 0} {
		if got := kubeQuantity(s); math.Abs(got-want) > 1e-12*math.Max(1, want) {
			t.Errorf("%q: %v, want %v", s, got, want)
		}
	}
}

func TestKubeConfigErrors(t *testing.T) {
	cfg, _ := kubeFake(t, http.NotFoundHandler())
	for ctx, want := range map[string]string{"nope": `it has no context "nope"; it has kind-kind, other`} {
		if _, err := kubeFromConfig(cfg, "", ctx); err == nil || err.Error() != want {
			t.Errorf("%s: %v", ctx, err)
		}
	}
	if _, err := kubeFromConfig([]byte("users:\n- name: x\n  user:\n    auth-provider:\n      name: gcp\ncontexts:\n- name: c\n  context:\n    cluster: k\n    user: x\nclusters:\n- name: k\n  cluster:\n    server: https://k\ncurrent-context: c\n"), "", ""); err == nil || !strings.Contains(err.Error(), "auth-provider") {
		t.Errorf("auth-provider: %v", err)
	}
	if _, err := newKubeClient(filepath.Join(t.TempDir(), "none"), ""); err == nil || !strings.Contains(err.Error(), "can't read the kubeconfig") {
		t.Errorf("missing file: %v", err)
	}
}

// TestKubeAuth: a client certificate, a token, and an exec plugin's token, each reach the API.
func TestKubeAuth(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"gitVersion":"v1.31.0","platform":"linux/amd64","who":%q}`, r.Header.Get("Authorization"))
	})
	cfg, ts := kubeFake(t, mux)
	for _, ctx := range []string{"", "other"} {
		k, err := kubeFromConfig(cfg, "", ctx)
		if err != nil {
			t.Fatal(err)
		}
		var v struct{ GitVersion, Who string }
		if err := k.call(context.Background(), "GET", "/version", "", nil, &v); err != nil || v.GitVersion != "v1.31.0" {
			t.Errorf("%q: %+v %v", ctx, v, err)
		}
	}
	// an exec plugin; with a token the server accepts, and once it's said what it expects
	dir := t.TempDir()
	script := filepath.Join(dir, "get-token")
	os.WriteFile(script, []byte("#!/bin/sh\ncase \"$KUBERNETES_EXEC_INFO\" in *ExecCredential*) ;; *) exit 3;; esac\necho '{\"apiVersion\":\"client.authentication.k8s.io/v1\",\"kind\":\"ExecCredential\",\"status\":{\"token\":\"'$TOKEN'\"}}'\n"), 0o755)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	execCfg := fmt.Sprintf("clusters:\n- name: k\n  cluster:\n    server: %s\n    certificate-authority-data: %s\nusers:\n- name: u\n  user:\n    exec:\n      command: ./get-token\n      env:\n      - name: TOKEN\n        value: tok\ncontexts:\n- name: c\n  context: {\"cluster\": \"k\", \"user\": \"u\"}\ncurrent-context: c\n",
		ts.URL, base64.StdEncoding.EncodeToString(ca))
	k, err := kubeFromConfig([]byte(execCfg), dir, "")
	if err != nil {
		t.Fatal(err)
	}
	var v struct{ Who string }
	if err := k.call(context.Background(), "GET", "/version", "", nil, &v); err != nil || v.Who != "Bearer tok" {
		t.Errorf("exec plugin: %+v %v", v, err)
	}
	// a server without the credentials says so
	k, _ = kubeConnect(ts.URL, &tls.Config{RootCAs: ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}, nil, "")
	if err := k.call(context.Background(), "GET", "/version", "", nil, nil); kubeCode(err) != 401 || !strings.Contains(err.Error(), "didn't accept the credentials") {
		t.Errorf("no credentials: %v", err)
	}
}

const kubeFakePods = `{"items":[
 {"metadata":{"name":"web-5d9f7-aaaaa","namespace":"shop","uid":"p1","creationTimestamp":"2026-12-01T10:00:00Z","labels":{"pod-template-hash":"5d9f7"},"ownerReferences":[{"kind":"ReplicaSet","name":"web-5d9f7"}]},
  "spec":{"nodeName":"cp","containers":[{"name":"nginx","image":"nginx:1.27"}]},
  "status":{"phase":"Running","podIP":"10.244.0.5","startTime":"2026-12-01T10:00:01Z","containerStatuses":[{"name":"nginx","ready":true,"restartCount":0,"state":{"running":{"startedAt":"2026-12-01T10:00:02Z"}}}]}},
 {"metadata":{"name":"web-5d9f7-bbbbb","namespace":"shop","uid":"p2","creationTimestamp":"2026-12-01T10:00:00Z","labels":{"pod-template-hash":"5d9f7"},"ownerReferences":[{"kind":"ReplicaSet","name":"web-5d9f7"}]},
  "spec":{"nodeName":"w1","containers":[{"name":"nginx","image":"nginx:1.27"}]},
  "status":{"phase":"Running","containerStatuses":[{"name":"nginx","ready":false,"restartCount":7,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}},
 {"metadata":{"name":"backup-29000-ccccc","namespace":"shop","uid":"p3","creationTimestamp":"2026-12-01T03:00:00Z","ownerReferences":[{"kind":"Job","name":"backup-29000"}]},
  "spec":{"nodeName":"cp","containers":[{"name":"backup","image":"alpine:3"}]},
  "status":{"phase":"Succeeded","containerStatuses":[{"name":"backup","ready":false,"restartCount":0,"state":{"terminated":{"reason":"Completed","exitCode":0}}}]}}]}`

// kubeFakeCluster is a small cluster's answers: two nodes, three pods, a deployment, a service, a cronjob and its
// job, two events and metrics; ingresses it may not read.
func kubeFakeCluster(t *testing.T, log *engineLog) *http.ServeMux {
	mux := http.NewServeMux()
	for path, body := range map[string]string{
		"GET /version": `{"gitVersion":"v1.31.0+k3s1","platform":"linux/amd64"}`,
		"GET /api/v1/nodes": `{"items":[
 {"metadata":{"name":"cp","creationTimestamp":"2026-11-01T00:00:00Z","labels":{"node-role.kubernetes.io/control-plane":"true"}},
  "status":{"allocatable":{"cpu":"2","memory":"4Gi","pods":"110"},"conditions":[{"type":"Ready","status":"True"},{"type":"DiskPressure","status":"False"}],
   "addresses":[{"type":"InternalIP","address":"192.168.1.10"}],"nodeInfo":{"kubeletVersion":"v1.31.0+k3s1","osImage":"Debian 13","architecture":"amd64","containerRuntimeVersion":"containerd://1.7"}}},
 {"metadata":{"name":"w1","creationTimestamp":"2026-11-02T00:00:00Z"},"spec":{"unschedulable":true},
  "status":{"allocatable":{"cpu":"4","memory":"8Gi","pods":"110"},"conditions":[{"type":"Ready","status":"False"},{"type":"MemoryPressure","status":"True"}]}}]}`,
		"GET /api/v1/namespaces": `{"items":[{"metadata":{"name":"shop","creationTimestamp":"2026-11-01T00:00:00Z"},"status":{"phase":"Active"}},{"metadata":{"name":"kube-system"},"status":{"phase":"Active"}}]}`,
		"GET /api/v1/pods":       kubeFakePods,
		"GET /apis/apps/v1/deployments": `{"items":[{"metadata":{"name":"web","namespace":"shop","creationTimestamp":"2026-12-01T10:00:00Z"},
  "spec":{"replicas":3,"template":{"spec":{"containers":[{"name":"nginx","image":"nginx:1.27"}]}}},"status":{"replicas":3,"readyReplicas":1,"updatedReplicas":3,"availableReplicas":1}}]}`,
		"GET /apis/apps/v1/statefulsets": `{"items":[]}`,
		"GET /apis/apps/v1/daemonsets":   `{"items":[{"metadata":{"name":"proxy","namespace":"kube-system"},"status":{"desiredNumberScheduled":2,"numberReady":2,"updatedNumberScheduled":2,"numberAvailable":2}}]}`,
		"GET /api/v1/services": `{"items":[{"metadata":{"name":"web","namespace":"shop"},"spec":{"type":"NodePort","clusterIP":"10.43.0.10","selector":{"app":"web"},
  "ports":[{"port":80,"nodePort":30080,"protocol":"TCP"}]}}]}`,
		"GET /apis/batch/v1/cronjobs": `{"items":[{"metadata":{"name":"backup","namespace":"shop"},"spec":{"schedule":"0 3 * * *"},"status":{"lastScheduleTime":"2026-12-01T03:00:00Z"}}]}`,
		"GET /apis/batch/v1/jobs": `{"items":[{"metadata":{"name":"backup-29000","namespace":"shop","ownerReferences":[{"kind":"CronJob","name":"backup"}]},
  "status":{"succeeded":1,"startTime":"2026-12-01T03:00:00Z","completionTime":"2026-12-01T03:00:09Z","conditions":[{"type":"Complete","status":"True"}]}}]}`,
		"GET /api/v1/events": `{"items":[
 {"metadata":{"name":"e1","namespace":"shop","uid":"e1","resourceVersion":"10"},"involvedObject":{"kind":"Pod","namespace":"shop","name":"web-5d9f7-bbbbb"},
  "reason":"BackOff","message":"Back-off restarting failed container nginx","type":"Warning","count":7,"lastTimestamp":"2026-12-01T10:05:00Z"},
 {"metadata":{"name":"e2","namespace":"shop","uid":"e2","resourceVersion":"11"},"involvedObject":{"kind":"Deployment","namespace":"shop","name":"web"},
  "reason":"ScalingReplicaSet","message":"Scaled up replica set web-5d9f7 to 3","type":"Normal","eventTime":"2026-12-01T10:00:00.123456Z"}]}`,
		"GET /apis/metrics.k8s.io/v1beta1/nodes": `{"items":[{"metadata":{"name":"cp"},"usage":{"cpu":"500m","memory":"1Gi"}}]}`,
		"GET /apis/metrics.k8s.io/v1beta1/pods":  `{"items":[{"metadata":{"name":"web-5d9f7-aaaaa","namespace":"shop"},"containers":[{"name":"nginx","usage":{"cpu":"2500000n","memory":"20Mi"}}]}]}`,
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if log != nil {
				log.add(r)
			}
			io.WriteString(w, body)
		})
	}
	mux.HandleFunc("GET /apis/networking.k8s.io/v1/ingresses", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		io.WriteString(w, `{"kind":"Status","message":"ingresses.networking.k8s.io is forbidden","reason":"Forbidden","code":403}`)
	})
	return mux
}

// kubeFakeRecords is UniDash's records API for a module, keeping each table's last upserts.
func kubeFakeRecords(t *testing.T) (*ownAPI, func() map[string][]map[string]any) {
	var mu sync.Mutex
	batches := map[string][]map[string]any{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		table := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if r.Method == "GET" {
			writeJSONTo(w, `{"rows":[],"next":null}`)
			return
		}
		var b struct{ Upsert []map[string]any }
		json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		batches[table] = b.Upsert
		mu.Unlock()
		writeJSONTo(w, `{}`)
	}))
	t.Cleanup(api.Close)
	return &ownAPI{base: api.URL, token: "tok", module: "kubernetes", client: api.Client()}, func() map[string][]map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return batches
	}
}

func TestKubeWatch(t *testing.T) {
	k := kubeFakeClient(t, kubeFakeCluster(t, nil), "")
	var out bytes.Buffer
	w := newKubeWatch(k, &out, "", time.Second)
	own, batches := kubeFakeRecords(t)
	w.rec.own = own
	w.evFloor = time.Time{}
	if err := w.read(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := batches()
	byKey := func(table, key string) map[string]any {
		for _, r := range b[table] {
			if r["id"] == key || r["name"] == key {
				return r
			}
		}
		t.Errorf("%s has no %s: %v", table, key, b[table])
		return map[string]any{}
	}
	check := func(row map[string]any, want map[string]any) {
		t.Helper()
		for k, v := range want {
			a, _ := json.Marshal(row[k])
			b, _ := json.Marshal(v)
			if string(a) != string(b) {
				t.Errorf("%v %s = %v, want %v", row["id"], k, row[k], v)
			}
		}
	}
	check(byKey("nodes", "cp"), map[string]any{"status": "Ready", "roles": "control-plane", "cpus": 2, "cpu": 500, "cpu_pct": 25, "mem_pct": 25, "pods": 1, "schedulable": true, "ip": "192.168.1.10"})
	check(byKey("nodes", "w1"), map[string]any{"status": "NotReady", "schedulable": false, "problems": "MemoryPressure", "pods": 1})
	check(byKey("pods", "shop/web-5d9f7-aaaaa"), map[string]any{"status": "Running", "workload": "web", "ready": "1/1", "cpu": 3, "mem": 20 << 20})
	check(byKey("pods", "shop/web-5d9f7-bbbbb"), map[string]any{"status": "CrashLoopBackOff", "restarts": 7, "ready": "0/1"})
	check(byKey("pods", "shop/backup-29000-ccccc"), map[string]any{"status": "Completed", "workload": "backup-29000"})
	check(byKey("workloads", "deployment/shop/web"), map[string]any{"state": "partly ready", "ready": "1/3", "desired": 3, "images": "nginx:1.27"})
	check(byKey("workloads", "daemonset/kube-system/proxy"), map[string]any{"state": "ready", "ready": "2/2"})
	check(byKey("services", "shop/web"), map[string]any{"type": "NodePort", "ports": "80:30080/TCP", "selector": "app=web"})
	check(byKey("jobs", "cronjob/shop/backup"), map[string]any{"state": "scheduled", "schedule": "0 3 * * *"})
	check(byKey("jobs", "job/shop/backup-29000"), map[string]any{"state": "complete", "cronjob": "backup", "succeeded": 1})
	check(byKey("namespaces", "shop"), map[string]any{"pods": 3})
	check(byKey("cluster", "cluster"), map[string]any{"version": "v1.31.0+k3s1", "nodes": 2, "nodes_ready": 1, "pods_running": 2, "context": "kind-kind",
		"contexts": "kind-kind, other", "metrics": true, "missing": "ingresses (not allowed)", "cpus": 6, "workloads_ready": 1})
	if len(b["ingresses"]) != 0 {
		t.Errorf("ingresses: %v", b["ingresses"])
	}

	var lines []map[string]any
	var totals map[string]any
	dec := json.NewDecoder(&out)
	for {
		var m map[string]any
		if dec.Decode(&m) != nil {
			break
		}
		if m["table"] == "totals" {
			totals = m
		} else {
			lines = append(lines, m)
		}
	}
	if fmt.Sprint(totals["totals"]) != "[map[cpu:500 cpu_pct:8.3 mem:1.073741824e+09 mem_pct:8.3 nodes:2 nodes_ready:1 pods:3 pods_failed:0 pods_pending:0 pods_running:2 restarts:7]]" ||
		fmt.Sprint(totals["nodestats"]) != "[map[cpu:500 cpu_pct:25 mem:1.073741824e+09 mem_pct:25 node:cp]]" ||
		fmt.Sprint(totals["podstats"]) != "[map[cpu:3 mem:2.097152e+07 namespace:shop pod:shop/web-5d9f7-aaaaa]]" {
		t.Errorf("stats message: %v", totals)
	}
	if len(lines) != 2 || lines[0]["line"] != "Pod web-5d9f7-bbbbb: BackOff: Back-off restarting failed container nginx (7 times)" || lines[0]["level"] != "warn" ||
		fmt.Sprint(lines[0]["labels"]) != "map[kind:Pod namespace:shop stream:events]" || lines[0]["ts"] != "2026-12-01T10:05:00Z" ||
		lines[1]["line"] != "Deployment web: ScalingReplicaSet: Scaled up replica set web-5d9f7 to 3" || lines[1]["ts"] != "2026-12-01T10:00:00.123456Z" {
		t.Errorf("event lines: %v", lines)
	}
	// the same events again aren't written again
	out.Reset()
	w.read(context.Background())
	if strings.Contains(out.String(), "BackOff") {
		t.Errorf("events written twice: %s", out.String())
	}
}

// TestKubeNamespaces: with namespaces set, namespaced lists are read in each, and nodes still cluster-wide.
func TestKubeNamespaces(t *testing.T) {
	l := &engineLog{}
	mux := kubeFakeCluster(t, l)
	mux.HandleFunc("GET /api/v1/namespaces/shop/pods", func(w http.ResponseWriter, r *http.Request) { l.add(r); io.WriteString(w, kubeFakePods) })
	k := kubeFakeClient(t, mux, "")
	w := newKubeWatch(k, io.Discard, "", time.Second)
	w.namespaces = []string{"shop"}
	w.read(context.Background())
	got := strings.Join(l.list(), " ")
	if !strings.Contains(got, "GET /api/v1/namespaces/shop/pods") || !strings.Contains(got, "GET /api/v1/nodes") || strings.Contains(got, "GET /api/v1/pods") {
		t.Errorf("requests: %s", got)
	}
}

// TestKubeLogs: the running containers' logs are followed, from where they were, each line once.
func TestKubeLogs(t *testing.T) {
	var mu sync.Mutex
	var since []string
	mux := kubeFakeCluster(t, nil)
	mux.HandleFunc("GET /api/v1/namespaces/shop/pods/web-5d9f7-aaaaa/log", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		since = append(since, q.Get("sinceTime"))
		mu.Unlock()
		if q.Get("container") != "nginx" || q.Get("follow") != "true" || q.Get("timestamps") != "true" {
			t.Errorf("log query: %s", r.URL.RawQuery)
		}
		io.WriteString(w, "2026-12-01T10:00:03.000000001Z GET / 200\n2026-12-01T10:00:04.5Z GET /x 404\n")
	})
	k := kubeFakeClient(t, mux, "")
	var out syncBuffer
	w := newKubeWatch(k, &out, t.TempDir(), time.Second)
	w.logNS = []string{"shop"}
	w.since = 365 * 24 * time.Hour * 10
	ctx, cancel := context.WithCancel(context.Background())
	w.read(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && strings.Count(out.String(), `"stream":"pods"`) < 2 {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond) // it reads again after a second: nothing new
	cancel()
	w.logs.Wait()
	if n := strings.Count(out.String(), `"stream":"pods"`); n != 2 || !strings.Contains(out.String(), `{"ts":"2026-12-01T10:00:04.5Z","line":"GET /x 404","labels":{"container":"nginx","namespace":"shop","stream":"pods","workload":"web"},"fields":{"pod":"web-5d9f7-aaaaa"}}`) {
		t.Errorf("%d lines: %s", n, out.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(since) < 2 || since[len(since)-1] != "2026-12-01T10:00:04Z" {
		t.Errorf("sinceTime: %v", since)
	}
	w.saveState()
	if b, _ := os.ReadFile(filepath.Join(w.state, "logs.json")); !strings.Contains(string(b), `"shop/web-5d9f7-aaaaa/nginx":"2026-12-01T10:00:04.5Z"`) {
		t.Errorf("logs.json: %s", b)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestKubeActions(t *testing.T) {
	var mu sync.Mutex
	last := "" // the last request: method, path, content type and body
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		last = r.Method + " " + r.URL.Path + " " + r.Header.Get("Content-Type") + " " + string(b)
		mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /apis/apps/v1/namespaces/shop/deployments/web":
			io.WriteString(w, `{"spec":{"replicas":3}}`)
		case "GET /api/v1/namespaces/shop/pods/web-1":
			io.WriteString(w, `{"metadata":{"name":"web-1","labels":{"pod-template-hash":"5d9f7"},"ownerReferences":[{"kind":"ReplicaSet","name":"web-5d9f7"}]}}`)
		case "GET /api/v1/namespaces/shop/pods/lone":
			io.WriteString(w, `{"metadata":{"name":"lone"}}`)
		case "GET /api/v1/namespaces/shop/pods/gone", "DELETE /api/v1/namespaces/shop/pods/gone":
			w.WriteHeader(404)
			io.WriteString(w, `{"kind":"Status","message":"pods \"gone\" not found","code":404}`)
		default:
			io.WriteString(w, `{}`)
		}
	})
	k := kubeFakeClient(t, mux, "other")
	for _, c := range []struct {
		action string
		args   map[string]string
		out    string
		req    string // the last request's method, path, content type and body
	}{
		{"restart", map[string]string{"ID": "deployment/shop/web"}, "Restarting deployment shop/web: its pods are replaced as its update strategy says",
			`PATCH /apis/apps/v1/namespaces/shop/deployments/web application/strategic-merge-patch+json {"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":"`},
		{"restart", map[string]string{"ID": "statefulset/db/pg"}, "Restarting statefulset db/pg", `PATCH /apis/apps/v1/namespaces/db/statefulsets/pg `},
		{"restart", map[string]string{"ID": "pod/shop/web"}, "error: pod: only a deployment or a statefulset or a daemonset", ""},
		{"scale", map[string]string{"ID": "deployment/shop/web", "REPLICAS": "+1"}, "Scaled deployment shop/web to 4 replicas (was 3)",
			`PATCH /apis/apps/v1/namespaces/shop/deployments/web/scale application/merge-patch+json {"spec":{"replicas":4}}`},
		{"scale", map[string]string{"ID": "deployment/shop/web", "REPLICAS": "0"}, "Scaled deployment shop/web to 0 replicas (was 3)", `{"spec":{"replicas":0}}`},
		{"scale", map[string]string{"ID": "deployment/shop/web", "REPLICAS": "3"}, "deployment shop/web has 3 replicas already", ""},
		{"scale", map[string]string{"ID": "deployment/shop/web", "REPLICAS": "-4"}, "error: -1 replicas: it takes 0 to 1000", ""},
		{"scale", map[string]string{"ID": "daemonset/kube-system/proxy", "REPLICAS": "2"}, "error: daemonset: only a deployment or a statefulset", ""},
		{"scale", map[string]string{"ID": "deployment/shop/web"}, "error: how many? give replicas as a number, or +1 or -1", ""},
		{"delete-pod", map[string]string{"ID": "shop/web-1"}, "Deleted pod shop/web-1: its replicaset web makes a new one", `DELETE /api/v1/namespaces/shop/pods/web-1 `},
		{"delete-pod", map[string]string{"ID": "shop/lone"}, "Deleted pod shop/lone: nothing owned it, so it doesn't come back", ""},
		{"delete-pod", map[string]string{"ID": "shop/gone"}, `error: pod shop/gone: pods "gone" not found`, ""},
		{"delete-pod", map[string]string{"ID": "web-1"}, "error: which pod? give it as id, like default/web-5d9f7-abcde", ""},
		{"cordon", map[string]string{"ID": "w1"}, "Cordoned w1: no new pods go there; the ones on it stay", `PATCH /api/v1/nodes/w1 application/merge-patch+json {"spec":{"unschedulable":true}}`},
		{"uncordon", map[string]string{"ID": "w1"}, "Uncordoned w1: new pods may go there again", `{"spec":{"unschedulable":false}}`},
		{"exec", map[string]string{"ID": "shop/web-1"}, "error: what should it run? give the command as cmd", ""},
	} {
		env := func(key string) string { return c.args[strings.TrimPrefix(key, "ARG_")] }
		out, err := kubeActions[c.action](context.Background(), k, env)
		if err != nil {
			out = "error: " + err.Error()
		}
		if !strings.HasPrefix(out, c.out) {
			t.Errorf("%s %v: %q, want %q", c.action, c.args, out, c.out)
		}
		if c.req != "" {
			mu.Lock()
			got := last
			mu.Unlock()
			if !strings.Contains(got, c.req) {
				t.Errorf("%s %v: sent %s, want %s", c.action, c.args, got, c.req)
			}
		}
	}
}

// kubeFakeExec answers exec as the API server does, over a websocket with the v5 protocol: with stdin, a shell that
// shouts back what it gets and ends with exit code 3 on "exit"; without, a command that writes to stdout and stderr.
func kubeFakeExec(t *testing.T, resized chan<- string) http.HandlerFunc {
	frame := func(p []byte) []byte { return append([]byte{0x82, byte(len(p))}, p...) } // short, unmasked
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" || !strings.Contains(r.Header.Get("Sec-WebSocket-Protocol"), "v5.channel.k8s.io") {
			t.Errorf("not a websocket: %v", r.Header)
		}
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\nSec-WebSocket-Protocol: v5.channel.k8s.io\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
		q := r.URL.Query()
		if q.Get("stdin") != "true" {
			if got := q["command"]; strings.Join(got, "|") != "sh|-c|ls /" || q.Get("container") != "nginx" || q.Get("tty") != "false" {
				t.Errorf("exec query: %v", q)
			}
			conn.Write(frame([]byte("\x01bin\netc\n")))
			conn.Write(frame([]byte("\x02a warning\n")))
			conn.Write(frame([]byte("\x03" + `{"metadata":{},"status":"Success"}`)))
			conn.Write([]byte{0x88, 0})
			return
		}
		ws := &kubeWS{c: conn, br: bufio.NewReader(brw)}
		for {
			msg, err := ws.read() // the client's frames are masked
			if err != nil {
				return
			}
			switch msg[0] {
			case 0:
				if strings.TrimSpace(string(msg[1:])) == "exit" {
					conn.Write(frame([]byte("\x03" + `{"status":"Failure","reason":"NonZeroExitCode","details":{"causes":[{"reason":"ExitCode","message":"3"}]}}`)))
					conn.Write([]byte{0x88, 0})
					return
				}
				conn.Write(frame(append([]byte{1}, bytes.ToUpper(msg[1:])...)))
			case 4:
				resized <- string(msg[1:])
			}
		}
	}
}

func TestKubeExec(t *testing.T) {
	resized := make(chan string, 4)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/shop/pods/web-1/exec", kubeFakeExec(t, resized))
	k := kubeFakeClient(t, mux, "")
	out, err := kubeExecAction(context.Background(), k, func(key string) string {
		return map[string]string{"ARG_ID": "shop/web-1", "ARG_CMD": "ls /", "ARG_CONTAINER": "nginx"}[key]
	})
	if err != nil || out != "bin\netc\na warning" {
		t.Errorf("exec: %q %v", out, err)
	}
	// with stdin and a terminal's sizes, as the shell
	pr, pw := io.Pipe()
	resize := make(chan [2]int, 1)
	resize <- [2]int{100, 30}
	var got bytes.Buffer
	done := make(chan struct{})
	var code int
	go func() {
		defer close(done)
		code, err = k.exec(context.Background(), "shop", "web-1", "", []string{"sh"}, true, pr, &got, &got, resize)
	}()
	if s := <-resized; s != `{"Height":30,"Width":100}` {
		t.Errorf("resize: %s", s)
	}
	io.WriteString(pw, "hello\n")
	io.WriteString(pw, "exit\n")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("exec didn't end")
	}
	if err != nil || code != 3 || got.String() != "HELLO\n" {
		t.Errorf("shell: %d %v %q", code, err, got.String())
	}
	// an exec the API server refuses says why
	_, err = k.exec(context.Background(), "shop", "nope", "", []string{"sh"}, false, nil, io.Discard, io.Discard, nil)
	if kubeCode(err) != 404 {
		t.Errorf("refused: %v", err)
	}
}
