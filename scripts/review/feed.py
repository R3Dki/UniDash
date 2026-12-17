# Feeds the review server's receivers and log modules on this machine, every few seconds: OTLP traces and logs (14318),
# Zipkin spans (19411), Jaeger spans in Thrift (24268), Pyroscope profiles (14040), syslog over UDP (15514), Loki
# pushes (13100), firewall log lines over UDP (15515), and lines appended to app.log in the data folder for the files module. Now and then a bad push, so
# "refused" shows too. Usage: python3 feed.py DATA_DIR
import json, os, random, socket, struct, sys, time, urllib.error, urllib.request

DATA = sys.argv[1] if len(sys.argv) > 1 else os.path.dirname(os.path.abspath(__file__))
ops = {"shop": [("GET /cart", 20, 0.0), ("POST /checkout", 120, 0.06), ("GET /products/{id}", 35, 0.0)],
       "payments": [("charge", 300, 0.15), ("refund", 80, 0.0)],
       "search": [("query", 60, 0.02), ("SELECT products", 900, 0.0)]}


def post(url, body, ctype="application/json"):
    data = body if isinstance(body, bytes) else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, headers={"Content-Type": ctype}, method="POST")
    try:
        return urllib.request.urlopen(req, timeout=5).status
    except urllib.error.HTTPError as e:
        return e.code
    except OSError as e:
        return str(e)[:40]


def spans_of(svc):
    """A few calls of each of a service's operations: (trace, span, name, start ns, duration ns, error)."""
    out, now = [], time.time_ns()
    for name, ms, err in ops[svc]:
        for _ in range(random.randint(2, 8)):
            d = max(1, int(random.expovariate(1 / ms) * 1e6))
            out.append((os.urandom(16), os.urandom(8), name, now - d, d, random.random() < err))
    return out


def otlp(r):
    attr = lambda k, v: {"key": k, "value": {"stringValue": v}}
    rs, rl = [], []
    for svc in ops:
        spans = []
        for tid, sid, name, start, d, bad in spans_of(svc):
            spans.append({"traceId": tid.hex(), "spanId": sid.hex(), "name": name, "kind": 2, "startTimeUnixNano": str(start),
                          "endTimeUnixNano": str(start + d), "status": {"code": 2, "message": "connection reset by peer"} if bad else {}})
            spans.append({"traceId": tid.hex(), "spanId": os.urandom(8).hex(), "parentSpanId": sid.hex(), "name": "db query", "kind": 3,
                          "startTimeUnixNano": str(start + d // 4), "endTimeUnixNano": str(start + d // 2)})
        rs.append({"resource": {"attributes": [attr("service.name", svc)]}, "scopeSpans": [{"scope": {"name": "review"}, "spans": spans}]})
        recs = [{"timeUnixNano": str(time.time_ns()), "severityText": random.choice(["INFO", "INFO", "INFO", "WARN", "ERROR", "DEBUG"]),
                 "body": {"stringValue": f"{svc}: handled request {random.randint(1, 999)} in {random.randint(3, 400)} ms"}} for _ in range(random.randint(2, 6))]
        rl.append({"resource": {"attributes": [attr("service.name", svc), attr("host.name", "web1")]}, "scopeLogs": [{"logRecords": recs}]})
    a = post("http://127.0.0.1:14318/v1/traces", {"resourceSpans": rs})
    b = post("http://127.0.0.1:14318/v1/logs", {"resourceLogs": rl})
    if r % 9 == 0:
        post("http://127.0.0.1:14318/v1/traces", b"{not json")
    return a, b


def zipkin(r):
    out = []
    for svc in ("shop", "search"):
        for tid, sid, name, start, d, bad in spans_of(svc):
            s = {"traceId": tid.hex(), "id": sid.hex(), "name": name.lower(), "kind": "SERVER", "timestamp": start // 1000,
                 "duration": max(1, d // 1000), "localEndpoint": {"serviceName": svc}}
            if bad:
                s["tags"] = {"error": "timeout talking to the database"}
            out.append(s)
    a = post("http://127.0.0.1:19411/api/v2/spans", out)
    if r % 11 == 0:
        post("http://127.0.0.1:19411/api/v2/spans", [{"id": "nope"}])
    return a


# Thrift's binary protocol, enough for a jaeger.thrift Batch.
def t_field(t, i, v):
    return struct.pack(">bh", t, i) + v


def t_str(s):
    b = s.encode()
    return struct.pack(">i", len(b)) + b


def t_list(et, items):
    return struct.pack(">bi", et, len(items)) + b"".join(items)


def t_struct(fields):
    return b"".join(fields) + b"\x00"


def jaeger(r):
    out = []
    for svc in ("payments", "shop"):
        spans = []
        for tid, sid, name, start, d, bad in spans_of(svc):
            tags = [t_struct([t_field(11, 1, t_str("error")), t_field(8, 2, struct.pack(">i", 2)), t_field(2, 5, b"\x01")])] if bad else []
            f = [t_field(10, 1, tid[8:]), t_field(10, 2, tid[:8]), t_field(10, 3, sid), t_field(10, 4, b"\x00" * 8),
                 t_field(11, 5, t_str(name)), t_field(8, 7, struct.pack(">i", 1)), t_field(10, 8, struct.pack(">q", start // 1000)),
                 t_field(10, 9, struct.pack(">q", max(1, d // 1000)))]
            if tags:
                f.append(t_field(15, 10, t_list(12, tags)))
            spans.append(t_struct(f))
        batch = t_struct([t_field(12, 1, t_struct([t_field(11, 1, t_str(svc))])), t_field(15, 2, t_list(12, spans))])
        out.append(post("http://127.0.0.1:24268/api/traces", batch, "application/x-thrift"))
    if r % 13 == 0:
        post("http://127.0.0.1:24268/api/traces", b"garbage", "application/x-thrift")
    return out


def pyroscope(r):
    now = int(time.time())
    a = post(f"http://127.0.0.1:14040/ingest?name=checkout.cpu%7Benv%3Dprod%7D&format=folded&from={now - 10}&until={now}",
             f"main;handle;json.Marshal {random.randint(40, 80)}\nmain;handle;db.Query {random.randint(20, 50)}\nmain;gc 15\nmain;handle;tls.Read {random.randint(5, 20)}\n".encode(), "text/plain")
    b = post(f"http://127.0.0.1:14040/ingest?name=search.alloc_space&format=folded&from={now - 10}&until={now}",
             f"main;cache.Put {random.randint(150, 250)}\nmain;decode {random.randint(20, 60)}\n".encode(), "text/plain")
    if r % 10 == 0:
        post("http://127.0.0.1:14040/ingest?name=broken.cpu&format=pprof", b"garbage", "application/octet-stream")
    return a, b


SYSLOG = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)


def syslog(r):
    host, app, msg = random.choice([("router", "dnsmasq", "query[A] example.com from 192.168.1.53"), ("router", "dropbear", "Password auth succeeded for 'root'"),
                                    ("nas", "smbd", "connect to service media initiated"), ("nas", "kernel", "ata1.00: exception Emask 0x0 SAct 0x0"),
                                    ("firewall", "filterlog", "block in on igb0: 203.0.113.9 > 192.168.1.10 tcp 445")])
    sev = random.choice([6, 6, 6, 5, 4, 3])
    SYSLOG.sendto(f"<{8 + sev}>1 {time.strftime('%Y-%m-%dT%H:%M:%S%z')} {host} {app} - - - {msg}".encode(), ("127.0.0.1", 15514))
    return "sent"


def firewall(r):
    for _ in range(random.randint(3, 12)):
        src = f"{random.choice([45, 61, 89, 103, 141, 185, 193, 201])}.{random.randint(0, 255)}.{random.randint(0, 255)}.{random.randint(1, 254)}"
        proto, dpt = random.choice([("TCP", 22), ("TCP", 22), ("TCP", 23), ("TCP", 445), ("TCP", 3389), ("TCP", 443), ("TCP", 8080), ("UDP", 53), ("UDP", 123)])
        tag = "[UFW ALLOW]" if dpt in (443, 53) else "[UFW BLOCK]"
        msg = f"{tag} IN=eth0 OUT= MAC=aa:bb SRC={src} DST=192.0.2.10 LEN=60 TOS=0x00 PROTO={proto} SPT={random.randint(1024, 65535)} DPT={dpt}"
        SYSLOG.sendto(f"<12>1 {time.strftime('%Y-%m-%dT%H:%M:%S%z')} gateway kernel - - - {msg}".encode(), ("127.0.0.1", 15515))
    return "sent"


def loki(r):
    now = time.time_ns()
    streams = []
    for job, svc in (("docker", "nginx"), ("varlogs", "auth"), ("k8s", "api")):
        lvl = random.choice(["info", "info", "warn", "error"])
        streams.append({"stream": {"job": job, "service": svc, "host": "srv1", "level": lvl},
                        "values": [[str(now - i * 1000), f"{svc} {lvl}: request {random.randint(1, 9999)} took {random.randint(1, 900)}ms"] for i in range(random.randint(1, 4))]})
    return post("http://127.0.0.1:13100/loki/api/v1/push", {"streams": streams})


def applog(r):
    with open(os.path.join(DATA, "app.log"), "a") as f:
        lvl = random.choice(["INFO", "INFO", "INFO", "WARN", "ERROR", "DEBUG"])
        f.write(f"{time.strftime('%Y-%m-%d %H:%M:%S')} {lvl} worker-{random.randint(1, 4)} processed job {random.randint(1000, 9999)}\n")
        if lvl == "ERROR" and random.random() < 0.5:
            f.write("Traceback (most recent call last):\n  File \"worker.py\", line 42, in run\n    job.process()\nValueError: bad input\n")
    return "ok"


if __name__ == "__main__":
    r = 0
    while True:
        res = {}
        for name, fn in (("otlp", otlp), ("zipkin", zipkin), ("jaeger", jaeger), ("pyroscope", pyroscope), ("syslog", syslog), ("firewall", firewall), ("loki", loki), ("applog", applog)):
            try:
                res[name] = fn(r)
            except Exception as e:  # one receiver down shouldn't stop the others
                res[name] = repr(e)[:60]
        if r % 12 == 0:
            print(time.strftime("%H:%M:%S"), res, flush=True)
        r += 1
        time.sleep(5)
