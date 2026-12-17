# Fake services for reviewing UniDash's modules on this machine only (127.0.0.1): a Prometheus (19090), an InfluxDB
# (18086, InfluxQL), a JSON API like a solar inverter (18088), and a small web site (18080) that probe checks, load
# tests hit, a small Kubernetes API server (18443, plain HTTP like `kubectl proxy`), and notify's webhook and ntfy channels post to (what they post goes to sent.log in the data folder).
# Usage: python3 fakes.py DATA_DIR
import json, math, os, random, sys, threading, time, urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DATA = sys.argv[1] if len(sys.argv) > 1 else os.path.dirname(os.path.abspath(__file__))
T0 = time.time()


def wave(seed, lo, hi, period=600):
    """A value that drifts between lo and hi, the same for the same seed, with a little noise."""
    h = sum(map(ord, seed)) % 97
    x = (math.sin((time.time() - T0) / period * 2 * math.pi + h) + 1) / 2
    return round(min(hi, max(lo, lo + (hi - lo) * x + random.uniform(-1, 1) * (hi - lo) * 0.03)), 2)


class Base(BaseHTTPRequestHandler):
    def send(self, code, body, ctype="application/json"):
        b = body if isinstance(body, bytes) else json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def form(self):
        q = dict(urllib.parse.parse_qsl(urllib.parse.urlsplit(self.path).query))
        n = int(self.headers.get("Content-Length") or 0)
        if n:
            q.update(urllib.parse.parse_qsl(self.rfile.read(n).decode()))
        return q

    def log_message(self, *a):
        pass


class Prom(Base):
    """Answers /api/v1/query and /api/v1/query_range for any query: series by what the query names."""
    def series(self, q):
        if "up" in q:
            return [({"__name__": "up", "job": "node", "instance": i}, v) for i, v in (("pi:9100", 1), ("nas:9100", 1 if random.random() > 0.2 else 0), ("vps:9100", 1))]
        if "bytes" in q or "network" in q:
            return [({"device": d}, wave(q + d, 1e5, 9e6)) for d in ("eth0", "wlan0")]
        lo, hi = (30, 95) if "cpu" in q else (40, 90) if "mem" in q else (35, 70) if "temp" in q else (0, 100)
        return [({}, wave(q, lo, hi))]

    def answer(self):
        f = self.form()
        q = f.get("query", "")
        path = urllib.parse.urlsplit(self.path).path
        if "error" in q:
            return self.send(400, {"status": "error", "errorType": "bad_data", "error": "1:1: parse error: unexpected identifier \"error\""})
        if path.endswith("/query_range"):
            s, e, st = float(f["start"]), float(f["end"]), max(1.0, float(f.get("step", 60)))
            res = [{"metric": m, "values": [[s + i * st, str(round(v * (0.9 + 0.2 * math.sin(i / 7)), 2))] for i in range(int((e - s) / st) + 1)]} for m, v in self.series(q)]
            return self.send(200, {"status": "success", "data": {"resultType": "matrix", "result": res}})
        if path.endswith("/query"):
            res = [{"metric": m, "value": [time.time(), str(v)]} for m, v in self.series(q)]
            return self.send(200, {"status": "success", "data": {"resultType": "vector", "result": res}})
        if path.endswith("/status/buildinfo"):
            return self.send(200, {"status": "success", "data": {"version": "2.55.0"}})
        self.send(404, {"status": "error", "error": "not found"})

    do_GET = do_POST = answer


class Influx(Base):
    """InfluxQL through /query: the last value of what the query selects."""
    def do_GET(self):
        f = self.form()
        path = urllib.parse.urlsplit(self.path).path
        if path == "/ping":
            self.send_response(204)
            self.send_header("X-Influxdb-Version", "1.8.10")
            self.end_headers()
            return
        q = f.get("q", "")
        if "FROM nope" in q:
            return self.send(200, {"results": [{"statement_id": 0, "error": "measurement not found: nope"}]})
        name = q.split("FROM")[-1].split()[0].strip('"') if "FROM" in q else "x"
        lo, hi = (5, 60) if "cpu" in name else (40, 80) if "mem" in name else (20, 90)
        now = int(time.time() * 1000)
        if "GROUP BY time" in q:
            vals = [[now - i * 60000, wave(q + str(i // 5), lo, hi)] for i in range(30, -1, -1)]
        else:
            vals = [[now, wave(q, lo, hi)]]
        self.send(200, {"results": [{"statement_id": 0, "series": [{"name": name, "columns": ["time", "value"], "values": vals}]}]})

    do_POST = do_GET


class Solar(Base):
    """A JSON API like a solar inverter's status page."""
    def do_GET(self):
        self.send(200, {
            "inverter": {"AC Power": round(wave("ac", 200, 3200)), "state": random.choice(["producing"] * 6 + ["throttled"]), "temp": wave("it", 35, 52)},
            "battery": {"soc": round(wave("soc", 20, 98)), "charging": wave("ch", 0, 1) > 0.5},
            "grid": {"import": wave("gi", 0, 1500), "export": wave("ge", 0, 2500)},
            "updated": int(time.time())})


class Site(Base):
    """A small web site: pages with a little delay, a health check, an endpoint that fails now and then, and a sink."""
    def page(self):
        path = urllib.parse.urlsplit(self.path).path
        if self.command == "POST" and path != "/checkout":
            body = self.rfile.read(int(self.headers.get("Content-Length") or 0)).decode(errors="replace")
            with open(os.path.join(DATA, "sent.log"), "a") as f:
                f.write(f"{time.strftime('%H:%M:%S')} {path} {self.headers.get('Content-Type', '')} {body[:500]}\n")
            return self.send(200, {"ok": True})
        time.sleep(random.uniform(0.01, 0.12) if path != "/slow" else random.uniform(0.4, 1.2))
        if path == "/health":
            return self.send(200, {"status": "ok"})
        if path == "/flaky" and random.random() < 0.3:
            return self.send(503, {"error": "busy"})
        if path == "/checkout":
            self.rfile.read(int(self.headers.get("Content-Length") or 0))
            return self.send(200 if random.random() > 0.02 else 500, {"order": random.randint(1000, 9999)})
        self.send(200, b"<html><head><title>Shop</title></head><body>ok</body></html>", "text/html")

    do_GET = do_POST = do_HEAD = page


START = time.time() - 9 * 86400


def ts(ago):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() - ago))


def meta(name, ns=None, ago=86400, **kw):
    m = {"name": name, "uid": f"uid-{ns}-{name}", "creationTimestamp": ts(ago), "labels": kw.pop("labels", {}), **kw}
    if ns:
        m["namespace"] = ns
    return m


APPS = [("shop", "web", 3, "nginx:1.27"), ("shop", "api", 2, "ghcr.io/example/api:2.4.1"), ("shop", "worker", 2, "ghcr.io/example/worker:2.4.1"),
        ("monitoring", "grafana", 1, "grafana/grafana:11.3"), ("kube-system", "coredns", 2, "coredns/coredns:1.11")]
NODES = ["pi-1", "pi-2", "pi-3"]


class Kube(Base):
    """A small Kubernetes API server, as `kubectl proxy` serves it: nodes, namespaces, pods, workloads, events and metrics."""
    def lst(self, kind, items):
        self.send(200, {"kind": kind + "List", "apiVersion": "v1", "metadata": {"resourceVersion": "1"}, "items": items})

    def pods(self):
        out = []
        for ns, app, n, image in APPS:
            for i in range(n):
                crash = app == "worker" and i == 1
                restarts = 14 if crash else random.choice([0, 0, 0, 1])
                st = {"waiting": {"reason": "CrashLoopBackOff"}} if crash else {"running": {"startedAt": ts(3600 * (i + 2))}}
                out.append({"metadata": meta(f"{app}-7d9f{i}c-x{i}q", ns, 3600 * (i + 2), labels={"app": app},
                                             ownerReferences=[{"kind": "ReplicaSet", "name": f"{app}-7d9f"}]),
                            "spec": {"nodeName": NODES[(i + len(app)) % 3], "containers": [{"name": app, "image": image}]},
                            "status": {"phase": "Running", "podIP": f"10.42.{i}.{len(app) * 7}", "startTime": ts(3600 * (i + 2)),
                                       "conditions": [{"type": "Ready", "status": "False" if crash else "True"}],
                                       "containerStatuses": [{"name": app, "image": image, "ready": not crash, "restartCount": restarts, "state": st}]}})
        out.append({"metadata": meta("backup-29170-abcde", "shop", 1800, ownerReferences=[{"kind": "Job", "name": "backup-29170"}]),
                    "spec": {"nodeName": "pi-2", "containers": [{"name": "backup", "image": "alpine:3.20"}]},
                    "status": {"phase": "Succeeded", "containerStatuses": [{"name": "backup", "ready": False, "restartCount": 0,
                                                                            "state": {"terminated": {"reason": "Completed", "exitCode": 0}}}]}})
        return out

    def do_GET(self):
        p = self.path.split("?")[0]
        if p == "/version":
            return self.send(200, {"major": "1", "minor": "31", "gitVersion": "v1.31.4+k3s1", "platform": "linux/arm64"})
        if p == "/api/v1/nodes":
            return self.lst("Node", [{"metadata": meta(n, ago=9 * 86400, labels={"node-role.kubernetes.io/control-plane": ""} if n == "pi-1" else {}),
                                      "spec": {"unschedulable": n == "pi-3" and int(time.time()) // 600 % 2 == 1},
                                      "status": {"capacity": {"cpu": "4", "memory": "8048152Ki", "pods": "110"},
                                                 "allocatable": {"cpu": "4", "memory": "7945752Ki", "pods": "110"},
                                                 "conditions": [{"type": "Ready", "status": "True"}, {"type": "MemoryPressure", "status": "False"}],
                                                 "nodeInfo": {"kubeletVersion": "v1.31.4+k3s1", "osImage": "Debian GNU/Linux 12", "architecture": "arm64",
                                                              "containerRuntimeVersion": "containerd://1.7.23"},
                                                 "addresses": [{"type": "InternalIP", "address": f"192.168.1.{21 + i}"}]}} for i, n in enumerate(NODES)])
        if p == "/api/v1/namespaces":
            return self.lst("Namespace", [{"metadata": meta(n, ago=9 * 86400), "status": {"phase": "Active"}} for n in ("default", "kube-system", "monitoring", "shop")])
        if p == "/api/v1/pods":
            return self.lst("Pod", self.pods())
        if p == "/apis/apps/v1/deployments":
            return self.lst("Deployment", [{"metadata": meta(app, ns, 5 * 86400, labels={"app": app}),
                                            "spec": {"replicas": n, "template": {"spec": {"containers": [{"name": app, "image": image}]}}},
                                            "status": {"replicas": n, "readyReplicas": n - (app == "worker"), "updatedReplicas": n, "availableReplicas": n - (app == "worker")}}
                                           for ns, app, n, image in APPS])
        if p == "/apis/apps/v1/statefulsets":
            return self.lst("StatefulSet", [{"metadata": meta("postgres", "shop", 7 * 86400), "spec": {"replicas": 1},
                                             "status": {"replicas": 1, "readyReplicas": 1}}])
        if p == "/apis/apps/v1/daemonsets":
            return self.lst("DaemonSet", [{"metadata": meta("svclb-traefik", "kube-system", 9 * 86400),
                                           "status": {"desiredNumberScheduled": 3, "numberReady": 3, "updatedNumberScheduled": 3}}])
        if p == "/api/v1/services":
            return self.lst("Service", [{"metadata": meta(app, ns, 5 * 86400), "spec": {"type": "LoadBalancer" if app == "web" else "ClusterIP",
                                                                                       "clusterIP": f"10.43.0.{10 + i}", "ports": [{"port": 80, "protocol": "TCP"}]}}
                                        for i, (ns, app, n, image) in enumerate(APPS)])
        if p == "/apis/networking.k8s.io/v1/ingresses":
            return self.lst("Ingress", [{"metadata": meta("shop", "shop", 5 * 86400),
                                         "spec": {"rules": [{"host": "shop.example.com", "http": {"paths": [{"path": "/", "backend": {"service": {"name": "web"}}}]}}]}}])
        if p == "/apis/batch/v1/jobs":
            return self.lst("Job", [{"metadata": meta("backup-29170", "shop", 1800), "status": {"succeeded": 1, "completionTime": ts(1700)}}])
        if p == "/apis/batch/v1/cronjobs":
            return self.lst("CronJob", [{"metadata": meta("backup", "shop", 7 * 86400), "spec": {"schedule": "0 */6 * * *"},
                                         "status": {"lastScheduleTime": ts(1800)}}])
        if p == "/api/v1/events":
            t = int(time.time()) // 30 * 30
            return self.lst("Event", [{"metadata": meta(f"ev{t - k * 30}", "shop", 0), "type": "Warning" if k % 3 == 0 else "Normal",
                                       "reason": "BackOff" if k % 3 == 0 else "Pulled", "message": "Back-off restarting failed container worker" if k % 3 == 0
                                       else "Container image already present on machine", "count": 1,
                                       "involvedObject": {"kind": "Pod", "name": "worker-7d9f1c-x1q", "namespace": "shop"},
                                       "lastTimestamp": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(t - k * 30))} for k in range(6)])
        if p == "/apis/metrics.k8s.io/v1beta1/nodes":
            return self.lst("NodeMetrics", [{"metadata": {"name": n}, "usage": {"cpu": f"{int(wave(n, 300, 2600))}m", "memory": f"{int(wave(n + 'm', 2e6, 6e6))}Ki"}} for n in NODES])
        if p == "/apis/metrics.k8s.io/v1beta1/pods":
            return self.lst("PodMetrics", [{"metadata": {"name": x["metadata"]["name"], "namespace": x["metadata"]["namespace"]},
                                            "containers": [{"name": x["spec"]["containers"][0]["name"],
                                                            "usage": {"cpu": f"{int(wave(x['metadata']['name'], 5, 400))}m", "memory": f"{int(wave(x['metadata']['name'] + 'm', 3e4, 4e5))}Ki"}}]}
                                           for x in self.pods() if x["status"]["phase"] == "Running"])
        self.send(404, {"kind": "Status", "status": "Failure", "reason": "NotFound", "code": 404})


def serve(port, h):
    ThreadingHTTPServer(("127.0.0.1", port), h).serve_forever()


if __name__ == "__main__":
    for port, h in ((19090, Prom), (18086, Influx), (18088, Solar), (18080, Site), (18443, Kube)):
        threading.Thread(target=serve, args=(port, h), daemon=True).start()
    print("fakes: prometheus 19090, influxdb 18086, json 18088, site 18080, kubernetes 18443", flush=True)
    while True:
        time.sleep(3600)
