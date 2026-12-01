# Fake services for reviewing UniDash's modules on this machine only (127.0.0.1): a Prometheus (19090), an InfluxDB
# (18086, InfluxQL), a JSON API like a solar inverter (18088), and a small web site (18080) that probe checks, load
# tests hit, and notify's webhook and ntfy channels post to (what they post goes to sent.log in the data folder).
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


def serve(port, h):
    ThreadingHTTPServer(("127.0.0.1", port), h).serve_forever()


if __name__ == "__main__":
    for port, h in ((19090, Prom), (18086, Influx), (18088, Solar), (18080, Site)):
        threading.Thread(target=serve, args=(port, h), daemon=True).start()
    print("fakes: prometheus 19090, influxdb 18086, json 18088, site 18080", flush=True)
    while True:
        time.sleep(3600)
