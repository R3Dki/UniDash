# Sets up a review server: a source per module with sample settings, sample rows in their records, a dashboard per
# module with every widget it offers, and a showcase dashboard per built-in theme. Run it again any time: it changes
# what's there to match, and makes no copies.
# Usage: python3 setup.py http://127.0.0.1:8090 PASSWORD_FILE DATA_DIR
import http.cookiejar, json, os, random, sqlite3, sys, time, urllib.request

BASE, PWFILE, DATA = sys.argv[1], sys.argv[2], sys.argv[3]
HERE = os.path.dirname(os.path.abspath(__file__))
MODS = os.environ.get("UNIDASH_MODULES", os.path.join(HERE, "../../../UniDash-Modules/modules"))
THEMES = os.path.join(HERE, "../../src/web/themes")
jar = http.cookiejar.CookieJar()
op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))


def call(method, path, body=None):
    req = urllib.request.Request(BASE + "/api" + path, method=method, data=None if body is None else json.dumps(body).encode(),
                                 headers={"Content-Type": "application/json"})
    try:
        r = op.open(req, timeout=30)
        return r.status, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()


# A sample shop for the sql module: a hundred orders over the last month.
shop = os.path.join(DATA, "shop.db")
if not os.path.exists(shop):
    db = sqlite3.connect(shop)
    db.execute("CREATE TABLE orders (created INTEGER, status TEXT, total REAL)")
    now = int(time.time())
    db.executemany("INSERT INTO orders VALUES (?, ?, ?)", [(now - random.randint(0, 30 * 86400), random.choice(["paid"] * 6 + ["shipped"] * 3 + ["refunded"]),
                                                            round(random.uniform(9, 240), 2)) for _ in range(100)])
    db.commit()
    db.close()
open(os.path.join(DATA, "app.log"), "a").close()

print("login", call("POST", "/login", {"user": "admin", "password": open(PWFILE).read().strip()})[0])

L = "127.0.0.1"
SOURCES = {  # name: (module, settings)
    "system": ("system", {"every": "2"}),
    "desk": ("power", {"kind": "pc", "mac": "02:00:00:00:00:01", "host": L}),
    "pcs": ("power", {"kind": "panel"}),
    "home": ("netmap", {}),
    "weather": ("weather", {"map": "region"}),  # its places are records, below
    "journal": ("logs", {}),
    "files": ("files", {"paths": os.path.join(DATA, "app.log"), "from": "start", "multiline": r"^\d{4}-\d\d-\d\d "}),
    "docker": ("docker", {}),
    "syslog": ("syslog", {"listen": f"{L}:15514"}),
    "loki": ("loki", {"listen": f"{L}:13100"}),
    "otel": ("otlp", {"listen": f"{L}:14318", "grpc": "off"}),
    "zipkin": ("zipkin", {"listen": f"{L}:19411"}),
    "jaeger": ("jaeger", {"listen": f"{L}:24268", "grpc": "off", "compact": "off", "binary": "off"}),
    "pyroscope": ("pyroscope", {"listen": f"{L}:14040"}),
    "notify": ("notify", {"secrets": f"hook=http://{L}:18080/hook\nntfy_topic=alerts\nbroken_token=nope"}),
    "prom": ("prometheus", {"url": f"http://{L}:19090"}),
    "influx": ("influxdb", {"url": f"http://{L}:18086", "language": "influxql", "bucket": "telegraf"}),
    "solar": ("jsonapi", {"url": f"http://{L}:18088/status"}),
    "shop": ("sql", {"driver": "sqlite", "dsn": shop}),
    "scheduler": ("scheduler", {}),
    "probe": ("probe", {"every": "30"}),
    "load": ("load", {}),
    "firewall": ("firewall", {"backend": "syslog", "listen": f"{L}:15515"}),
    "k8s": ("kubernetes", {"kubeconfig": f"http://{L}:18443"}),
}

SITE = f"http://{L}:18080"
RECORDS = {
    "prom": {"queries": [
        {"id": "q1", "name": "cpu", "query": "100 - avg(rate(node_cpu_seconds_total{mode=\"idle\"}[5m])) * 100", "unit": "%", "warn": 80, "bad": 95, "enabled": True},
        {"id": "q2", "name": "memory", "query": "node_memory_used_percent", "unit": "%", "warn": 85, "enabled": True},
        {"id": "q3", "name": "temperature", "query": "max(node_hwmon_temp_celsius)", "unit": "°C", "warn": 60, "bad": 68, "enabled": True},
        {"id": "q4", "name": "up", "query": "up", "enabled": True},
        {"id": "q5", "name": "network", "query": "rate(node_network_receive_bytes_total[5m])", "unit": "B/s", "enabled": True},
        {"id": "q6", "name": "broken", "query": "error(", "enabled": True}]},
    "influx": {"queries": [
        {"id": "q1", "name": "cpu", "query": "SELECT last(usage_user) FROM cpu", "unit": "%", "warn": 50, "bad": 58, "enabled": True},
        {"id": "q2", "name": "memory", "query": "SELECT last(used_percent) FROM mem", "unit": "%", "enabled": True},
        {"id": "q3", "name": "disk", "query": "SELECT last(used_percent) FROM disk", "unit": "%", "warn": 85, "enabled": True},
        {"id": "q4", "name": "missing", "query": "SELECT last(x) FROM nope", "enabled": True}]},
    "solar": {"paths": [
        {"id": "p1", "name": "power", "path": "inverter[\"AC Power\"]", "unit": "W", "enabled": True},
        {"id": "p2", "name": "inverter_temp", "path": "inverter.temp", "unit": "°C", "warn": 48, "bad": 51, "enabled": True},
        {"id": "p3", "name": "battery", "path": "battery.soc", "unit": "%", "enabled": True},
        {"id": "p4", "name": "state", "path": "inverter.state", "enabled": True},
        {"id": "p5", "name": "export", "path": "grid.export", "unit": "W", "enabled": True}]},
    "shop": {"queries": [
        {"id": "q1", "name": "orders", "label": "Orders", "sql": "SELECT count(*) AS orders FROM orders", "unit": "orders", "enabled": True},
        {"id": "q2", "name": "revenue", "label": "Revenue", "sql": "SELECT round(sum(total), 2) AS revenue FROM orders", "unit": "€", "enabled": True},
        {"id": "q3", "name": "average", "label": "Average order", "sql": "SELECT round(avg(total), 2) AS average FROM orders", "unit": "€", "enabled": True},
        {"id": "q4", "name": "by_status", "label": "By status", "sql": "SELECT status, count(*) AS orders, round(sum(total), 2) AS total FROM orders GROUP BY status", "enabled": True},
        {"id": "q5", "name": "latest", "label": "Latest orders", "sql": "SELECT datetime(created, 'unixepoch') AS created, status, total FROM orders ORDER BY created DESC LIMIT 10", "enabled": True},
        {"id": "q6", "name": "version", "label": "SQLite", "sql": "SELECT sqlite_version() AS version", "enabled": True}]},
    "probe": {"checks": [
        {"id": "c1", "name": "shop", "group": "local", "enabled": True, "http": {"url": f"{SITE}/health", "status": "2xx", "match": "ok"}},
        {"id": "c2", "name": "flaky", "group": "local", "enabled": True, "http": {"url": f"{SITE}/flaky"}},
        {"id": "c3", "name": "slow", "group": "local", "enabled": True, "timeout": 5, "http": {"url": f"{SITE}/slow"}},
        {"id": "c4", "name": "checkout", "group": "local", "enabled": True, "steps": {"steps": [{"name": "home", "url": f"{SITE}/"}, {"name": "buy", "url": f"{SITE}/checkout", "method": "POST", "body": "{}"}]}},
        {"id": "c5", "name": "closed-port", "group": "local", "enabled": True, "tcp": {"host": f"{L}:1"}},
        {"id": "c6", "name": "router", "group": "lan", "enabled": True, "ping": {"host": "192.168.1.1"}},
        {"id": "c7", "name": "router-web", "group": "lan", "enabled": True, "tcp": {"host": "192.168.1.1:80"}},
        {"id": "c8", "name": "example", "group": "internet", "enabled": True, "every": 120, "http": {"url": "https://example.com/"}},
        {"id": "c9", "name": "example-cert", "group": "internet", "enabled": True, "every": 600, "cert": {"host": "example.com:443", "days": 14}},
        {"id": "c10", "name": "dns", "group": "internet", "enabled": True, "every": 120, "dns": {"host": "example.com", "record": "A", "server": "1.1.1.1"}}]},
    "load": {"scenarios": [
        {"id": "s1", "name": "quick", "note": "Three users browsing for 40 seconds", "vus": 3, "duration": 40, "think": 0.2,
         "requests": [{"name": "home", "url": f"{SITE}/"}, {"name": "product", "url": f"{SITE}/products/1"}], "thresholds": {"errors": 0.01, "p95": 0.5}},
        {"id": "s2", "name": "ramp", "note": "Up to 8 users buying, then back down", "think": 0.3,
         "stages": [{"target": 2, "duration": 15}, {"target": 8, "duration": 20}, {"target": 0, "duration": 15}],
         "requests": [{"name": "checkout", "url": f"{SITE}/checkout", "method": "POST", "body": "{}"}, {"name": "flaky", "url": f"{SITE}/flaky"}],
         "thresholds": {"errors": 0.05, "p95": 1}}]},
    "notify": {"channels": [
        {"id": "c1", "name": "hook", "default": True, "note": "A local webhook that writes what it gets to sent.log", "webhook": {"url": "${hook}"}},
        {"id": "c2", "name": "phone", "default": True, "note": "ntfy, to the same local sink", "ntfy": {"server": SITE, "topic": "${ntfy_topic}"}},
        {"id": "c3", "name": "gotify", "default": False, "note": "A server that isn't there, to see a failure", "gotify": {"server": f"http://{L}:9", "token": "${broken_token}"}}]},
    "scheduler": {
        "rules": [
            {"id": "morning", "order": 1, "name": "Good morning", "enabled": True, "when": {"every": {"n": 1, "unit": "day", "at": ["08:00"]}}, "do": [{"notify": "Good morning", "tone": "good"}]},
            {"id": "tick", "order": 2, "name": "Every five minutes", "enabled": True, "when": {"every": {"n": 5, "unit": "minute"}}, "do": [{"notify": "Still here", "tone": "info"}]},
            {"id": "errors", "order": 3, "name": "Errors by service", "enabled": True,
             "when": {"query": "sum by (service) (count_over_time({feed=\"server/otel\"} | level=\"error\" [5m]))", "op": ">", "value": 0, "for": "1m", "every": "1m", "resolved": True},
             "do": [{"notify": "{{.labels.service}} logged {{.value}} errors in 5 minutes", "tone": "bad", "send": "route"}]},
            {"id": "cpu", "order": 4, "name": "Busy CPU", "enabled": True, "when": {"data": "server/system", "for": "1m", "again": "30m"},
             "if": {"value": "server/system cpu", "above": 85}, "do": [{"notify": "The CPU has been busy for a minute", "tone": "warn", "send": "server/notify", "channels": "hook"}]},
            {"id": "shutdown", "order": 5, "name": "Desk off at night", "enabled": False, "when": {"week": {d: ["23:30"] for d in ("mon", "tue", "wed", "thu", "fri")}},
             "if": {"all": [{"stale": "server/system", "for": "10m"}]}, "do": [{"press": "server/desk", "button": "shutdown"}, {"wait": "30s"}, {"notify": "Desk shut down"}]}],
        "routes": [
            {"id": "route1", "order": 1, "match": {"severity": "critical"}, "send": "server/notify", "channels": "hook", "continue": True},
            {"id": "route2", "order": 2, "send": "server/notify", "group_by": ["service"], "group_wait": "30s", "repeat": "4h"}],
        "quiet": [{"id": "q1", "from": "22:00", "to": "07:00", "except": {"severity": "critical"}}]},
}

NAMES = {"system": "System", "power": "Power", "netmap": "Network map", "weather": "Weather", "logs": "Journal", "files": "Log files",
         "docker": "Docker", "syslog": "Syslog", "loki": "Loki", "otlp": "OpenTelemetry", "zipkin": "Zipkin", "jaeger": "Jaeger",
         "pyroscope": "Pyroscope", "notify": "Notify", "prometheus": "Prometheus", "influxdb": "InfluxDB", "jsonapi": "JSON API",
         "sql": "SQL", "scheduler": "Scheduler", "probe": "Probe", "load": "Load",
         "firewall": "Firewall", "kubernetes": "Kubernetes"}
# Widgets that belong to one source of a module only, as power's PC and panel sources do.
ONLY = {"server/desk": ["status", "button", "compact"], "server/pcs": ["panel", "list"]}

for name, (mod, settings) in SOURCES.items():
    print("source", name, call("PUT", "/instances/" + name, {"module": mod, "settings": settings})[0])
# Weather's first place, unless it has places already (moved from an old City setting, or added by hand).
code, b = call("GET", "/feeds/server/weather/records/places")
if code == 200 and not (json.loads(b or "{}").get("rows") or []):  # the records API answers {"rows": [...], "next": ...}
    RECORDS["weather"] = {"places": [{"id": "p1", "name": None, "place": {"name": "Rome, Lazio, Italy", "lat": 41.8919, "lon": 12.5113, "tz": "Europe/Rome"}}]}
for name, tables in RECORDS.items():
    for t, rows in tables.items():
        print("records", name, t, call("POST", f"/feeds/server/{name}/records/{t}", {"upsert": rows})[0])


def pack(cards):
    """Places cards of (feed, kind, w, h, options) in the board's 12 columns, left to right, row by row."""
    out, x, y, row = [], 0, 0, 0
    for feed, kind, w, h, opts in cards:
        w = min(12, max(w, 3))
        if x + w > 12:
            x, y, row = 0, y + row, 0
        c = {"id": f"w{len(out)}", "feed": feed, "kind": kind, "title": "", "x": x, "y": y, "w": w, "h": h}
        if opts:
            c["options"] = opts
        out.append(c)
        x, row = x + w, max(row, h)
    return out


def kinds_of(mod):
    m = json.load(open(os.path.join(MODS, mod, "module.json")))
    return m, m.get("widgets") or [{"name": "", "label": m.get("name")}]


def size(m, k):
    return (k.get("size") or m.get("size") or [4, 3])[:2]


have = {d["name"]: d["slug"] for d in json.loads(call("GET", "/dashboards")[1] or "[]")}


def board(name, widgets, theme=None, public=False):
    slug = have.get(name)
    if not slug:
        code, b = call("POST", "/dashboards", {"name": name})
        slug = json.loads(b)["slug"] if code == 200 else ""
        have[name] = slug
    code, b = call("GET", "/dashboards/" + slug)
    d = json.loads(b)
    d["name"], d["widgets"] = name, widgets
    if theme is not None:
        d["theme"] = theme
    d["public"] = public  # the theme boards open without a login, for screenshots from a headless browser
    print("dashboard", slug, call("PUT", "/dashboards/" + slug, d)[0])


by_mod = {}
for name, (mod, _) in SOURCES.items():
    by_mod.setdefault(mod, []).append("server/" + name)
for mod, feeds in by_mod.items():
    m, kinds = kinds_of(mod)
    cards = [(f, k.get("name", ""), *size(m, k), None) for f in feeds for k in kinds if k.get("name", "") in ONLY.get(f, [k.get("name", "")])]
    board(NAMES[mod], pack(cards))

# The showcase: a bit of everything, once per built-in theme (Midnight is UniDash's own look), to compare them.
SHOW = [("server/system", "overview", 4, 4, None), ("server/system", "chart", 8, 4, None),
        ("server/weather", "now", 4, 3, None), ("server/probe", "", 8, 5, None),
        ("server/journal", "", 6, 5, None), ("server/prom", "chart", 6, 5, None),
        ("server/home", "map", 8, 6, None), ("server/scheduler", "alerts", 4, 6, None),
        ("server/otel", "services", 6, 4, None), ("server/shop", "queries", 6, 4, None)]
board("Theme: Midnight", pack(SHOW), {}, True)
for f in sorted(os.listdir(THEMES)):
    css = open(os.path.join(THEMES, f)).read()
    tname = next((l.split("Name:", 1)[1].strip() for l in css.splitlines() if "Name:" in l), f[:-4])
    board(f"Theme: {tname}", pack(SHOW), {"sheet": css, "sheetName": tname}, True)
