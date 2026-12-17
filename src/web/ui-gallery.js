// The gallery at /static/ui.html: every standard element from ui.js, in any preset, with live data.
import * as ui from '/static/ui.js';

const { h } = ui;
const wait = ms => new Promise(r => setTimeout(r, ms));
const demo = (title, code, ...kids) => h('section', { class: 'demo' }, ui.label(title), ui.col(...kids), code && h('code', {}, code));
const wide = (title, code, ...kids) => { // a demo across the page
  const d = demo(title, code, ...kids);
  d.classList.add('wide');
  return d;
};
const two = (title, code, ...kids) => { // a demo two columns wide
  const d = demo(title, code, ...kids);
  d.classList.add('two');
  return d;
};
const said = ui.text('Use a control: its callback shows here.', { muted: true, size: 'sm' });
const tell = what => v => said.set(`${what} → ${JSON.stringify(v)}`);

function preset(name) {
  const p = ui.PRESETS[name], s = document.documentElement.style;
  const rgb = [1, 3, 5].map(i => parseInt(p.cardColor.slice(i, i + 2), 16)).join(' ');
  const vars = {
    '--base': p.base, '--accent': p.accent, '--text': p.text, '--good': p.good, '--warn': p.warn, '--bad': p.bad,
    '--panel': p.cardColor, '--card': `rgb(${rgb} / 0.72)`, '--bg': `radial-gradient(circle at 20% 0%, ${p.glow}, ${p.base} 65%)`,
    'color-scheme': name === 'Daylight' ? 'light' : 'dark',
  };
  for (const [k, v] of Object.entries(vars)) s.setProperty(k, v);
}

// outputs that the live data moves
const cpu = ui.bar(23, { label: 'CPU', warn: 70, bad: 90 });
const mem = ui.bar(11.2, { label: 'Memory', max: 32, unit: 'GB' });
const gauges = [ui.gauge(23, { label: 'CPU', warn: 70, bad: 90 }), ui.gauge(52, { label: 'GPU', unit: '°C', warn: 70, bad: 85 }), ui.gauge(91, { label: 'Disk', warn: 80, bad: 90, size: 96 })];
let series = Array.from({ length: 40 }, (_, i) => 30 + 14 * Math.sin(i / 4) + 8 * Math.sin(i / 1.7));
const spark = ui.sparkline(series, { height: 48 });
const week = ui.columns([4.2, 6.8, 5.1, 9.4, 7.7, 3.2, 2.5], { labels: ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'], warn: 9, unit: 'kWh' });
const load = ui.stat(23, { label: 'CPU', icon: 'cpu', unit: '%', sub: '8 cores · 3.4 GHz', trend: 4, warn: 70, bad: 90 });
const down = ui.stat(42.1, { label: 'Download', icon: 'arrow-down', unit: 'Mb/s', size: 'lg', sub: 'nas · eth0' });
const live = ui.indicator('off', { pulse: true, label: 'Paused' });

// charts
const days = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'];
const minute = 60000, now = Date.now();
const hour = Array.from({ length: 60 }, (_, i) => {
  const cpu = 34 + 14 * Math.sin(i / 7) + 6 * Math.sin(i / 2.3);
  return { t: new Date(now - (59 - i) * minute), cpu: +cpu.toFixed(1), low: +(cpu - 5 - 3 * Math.abs(Math.sin(i))).toFixed(1), high: +(cpu + 6 + 5 * Math.abs(Math.cos(i / 2))).toFixed(1) };
});
const net = Array.from({ length: 40 }, (_, i) => ({ t: new Date(now - (39 - i) * minute), down: +(30 + 25 * Math.sin(i / 5) ** 2 + 8 * Math.sin(i)).toFixed(1), up: +(6 + 4 * Math.cos(i / 4) ** 2).toFixed(1) }));
const room = Array.from({ length: 48 }, (_, i) => ({ t: new Date(now - (47 - i) * 30 * minute), temp: +(20.4 + 1.6 * Math.sin(i / 8) + 0.3 * Math.sin(i)).toFixed(1), target: i < 14 ? 18 : i < 34 ? 21 : 19.5 }));
const energy = days.map((day, i) => ({ day, used: [7.2, 8.1, 6.4, 9.6, 8.8, 4.3, 3.9][i], solar: [2.1, 3.4, 1.2, 4.2, 3.8, 4.9, 5.2][i], grid: [5.1, 4.7, 5.2, 5.4, 5, 1.2, 0.8][i] }));
energy.forEach((d, i) => (d.average = +(energy.slice(0, i + 1).reduce((a, b) => a + b.used, 0) / (i + 1)).toFixed(1)));
const rooms = days.map((day, i) => ({ day, Kitchen: [2.1, 2.4, 1.9, 2.8, 2.2, 1.4, 1.2][i], Office: [3.2, 3.6, 2.9, 4.1, 3.8, 0.4, 0.3][i], Living: [1.9, 2.1, 1.6, 2.7, 2.8, 2.5, 2.4][i] }));
const disks = [{ machine: 'nas', used: 6.9 }, { machine: 'gaming-pc', used: 1.6 }, { machine: 'laptop', used: 0.4 }, { machine: 'raspberry', used: 0.06 }];
const storage = [{ kind: 'Media', tb: 4.1 }, { kind: 'Backups', tb: 1.8 }, { kind: 'Photos', tb: 0.9 }, { kind: 'Other', tb: 0.4 }];
const heating = Array.from({ length: 36 }, (_, i) => { const temp = -4 + i * 0.5; return { temp, kw: +Math.max(0.2, 4.2 - temp * 0.22 + Math.sin(i * 1.7) * 0.5).toFixed(2) }; });
const cores = Array.from({ length: 8 }, (_, i) => ({ core: 'CPU ' + i, desk: [62, 48, 71, 39, 55, 44, 80, 36][i], nas: [12, 18, 9, 22, 15, 11, 7, 19][i] }));
const byHour = Array.from({ length: 24 }, (_, hr) => Object.fromEntries([['hour', String(hr).padStart(2, '0')],
  ...days.map((d, j) => [d, +(0.2 + (hr > 6 && hr < 23 ? 0.5 : 0) + (hr > 17 && hr < 22 ? 0.9 : 0) + (j < 5 && hr > 8 && hr < 18 ? 0.6 : 0) + 0.15 * Math.sin(hr * j)).toFixed(2)])]));

// more charts: a server's day (like a node dashboard), status codes, health, code activity
const noise = i => Math.abs(Math.sin(i * 12.9898) * 43758.5453) % 1; // the same "random" every time
const day = Array.from({ length: 96 }, (_, i) => new Date(now - (95 - i) * 15 * minute));
const sysCpu = day.map((t, i) => {
  const system = 0.8 + Math.abs(Math.sin(i / 9)), user = 1.2 + 1.6 * Math.abs(Math.sin(i / 7)) + (i === 80 ? 28 : 0), iowait = 0.3 + (i === 80 ? 14 : i === 81 ? 4 : 0), irq = 0.2;
  return { t, system: +system.toFixed(1), user: +user.toFixed(1), iowait: +iowait.toFixed(1), irq, idle: +(100 - system - user - iowait - irq).toFixed(1) };
});
const sysMem = day.map((t, i) => {
  const used = 0.24 + 0.02 * noise(i), cache = Math.min(1.7, 1.1 + i * 0.005 + (i > 84 ? 0.2 : 0));
  return { t, used: +used.toFixed(2), cache: +cache.toFixed(2), free: +(2.1 - used - cache).toFixed(2) };
});
const sysNet = day.map((t, i) => ({ t, recv: +(8 + 10 * noise(i) + (i % 23 === 0 ? 80 : 0)).toFixed(1), sent: +(5 + 6 * noise(i + 7) + (i === 74 ? 160 : 0)).toFixed(1) }));
const sysDisk = day.map((t, i) => ({ t, boot: 6, root: +(7 + i * 0.02).toFixed(2), run: 1.2 }));
const codes = Array.from({ length: 48 }, (_, i) => {
  const bump = [5, 14, 28, 39].some(k => Math.abs(i - k) < 2) ? 22 : 0;
  return { t: new Date(now - (47 - i) * 60 * minute), 200: 46 + bump + 6 * noise(i), 403: 20 - bump / 2 + 3 * noise(i + 1), 404: 11 - bump / 3, 301: 7, 429: 3.3, 302: 2.7, Other: 3.2 };
});
const bots = [['OpenAI', true, true, true], ['Anthropic', true, true, true], ['Google', true, false, true], ['Perplexity', false, true, false],
  ['Meta', true, true, true], ['Apple', true, false, true], ['ByteDance', false, false, false]].map(([name, verified, purpose, metrics], i) => ({ name, verified, purpose, metrics, rule: ['Allowed', 'Allowed', 'Allowed', 'Challenged', 'Allowed', 'Allowed', 'Blocked'][i] }));
const heart = day.map((t, i) => ({ t, bpm: Math.round(i < 30 ? 76 + 14 * noise(i) + (i === 18 ? 22 : 0) : i < 60 ? 56 + 6 * noise(i) : 78 + 16 * noise(i) + (i === 72 ? 26 : 0)) }));
const stress = day.map((t, i) => ({ t, stress: Math.round(i > 30 && i < 60 ? 12 + 10 * noise(i) : 40 + 40 * noise(i + 3)), battery: Math.round(i < 30 ? 40 - i * 0.6 : i < 62 ? 22 + (i - 30) * 2.2 : 92 - (i - 62) * 1.8) }));
const stepsDay = day.map((t, i) => ({ t, steps: i > 30 && i < 62 ? 0 : Math.round(noise(i + 9) < 0.7 ? 20 * noise(i) : noise(i) * 160 + (i === 72 ? 520 : 0)) }));
const temps = day.map((t, i) => ({ t, cpu: +(52 + 22 * Math.sin(i / 11) ** 2 + 8 * noise(i)).toFixed(1) }));
const battery = Array.from({ length: 28 }, (_, i) => ({ day: new Date(now - (27 - i) * 864e5).toLocaleDateString([], { month: 'short', day: 'numeric' }), charged: Math.round(30 + 65 * noise(i)), drained: -Math.round(25 + 70 * noise(i + 4)) }));
const weeks = Array.from({ length: 520 }, (_, i) => new Date(now - (519 - i) * 7 * 864e5));
const activity = weeks.map((t, i) => ({ t, deleted: Math.round(Math.exp(Math.log(1000) * Math.min(1, i / 320 + 0.6 * noise(i)))), added: Math.round(Math.exp(Math.log(1000) * Math.min(1, i / 300 + 0.6 * noise(i + 2)))) }));
const people = ['Ana', 'Bruno', 'Chiara', 'Dario', 'Elena', 'Fabio', 'Giulia', 'Hugo'];
const commits = weeks.slice(-260).map((t, i) => Object.fromEntries([['t', t], ...people.map((p, j) => {
  const from = j * 26, to = from + 90 + (j % 3) * 60;
  return [p, i >= from && i <= to && noise(i * (j + 3)) > 0.35 ? Math.round(1 + 40 * noise(i + j * 31)) : null];
})]));

// flows, parts and services: attack traffic between countries, by state and by network, services behind a gateway
const srcs = ['US', 'CN', 'RU', 'BR', 'NL', 'IN', 'VN'], dsts = ['US', 'DE', 'GB', 'SG', 'JP'];
const attacks = [['US', 'DE', 412], ['US', 'GB', 198], ['US', 'JP', 64], ['CN', 'US', 380], ['CN', 'DE', 120], ['CN', 'SG', 88], ['RU', 'US', 260], ['RU', 'GB', 90],
  ['BR', 'US', 150], ['BR', 'DE', 40], ['NL', 'US', 110], ['NL', 'DE', 70], ['IN', 'SG', 140], ['IN', 'US', 52], ['VN', 'JP', 46], ['VN', 'SG', 30]]
  .map(([from, to, value]) => ({ from: 'from ' + from, to: 'to ' + to, value }));
const countries = [...srcs.map(c => ({ id: 'from ' + c, label: c })), ...dsts.map(c => ({ id: 'to ' + c, label: c }))];
const states = [
  { label: 'California', children: [{ label: 'Los Angeles', value: 42, sub: 'AS16509' }, { label: 'San Francisco', value: 31 }, { label: 'San Jose', value: 18 }, { label: 'San Diego', value: 9 }, { label: 'Fresno', value: 0.6 }, { label: 'Bakersfield', value: 0.4 }] },
  { label: 'Texas', children: [{ label: 'Dallas', value: 28 }, { label: 'Houston', value: 21 }, { label: 'Austin', value: 12 }, { label: 'San Antonio', value: 6 }] },
  { label: 'Virginia', children: [{ label: 'Ashburn', value: 52, sub: 'data centers' }, { label: 'Reston', value: 8 }] },
  { label: 'New York', children: [{ label: 'New York City', value: 33 }, { label: 'Buffalo', value: 3 }] },
  { label: 'Washington', children: [{ label: 'Seattle', value: 19 }, { label: 'Quincy', value: 7 }] },
  { label: 'Illinois', children: [{ label: 'Chicago', value: 14 }] },
  { label: 'Florida', children: [{ label: 'Miami', value: 9 }, { label: 'Tampa', value: 3 }] },
  { label: 'Oregon', value: 5 },
];
const networks = [['AS13335', 'Cloudflare', 9.4], ['AS16509', 'Amazon', 8.1], ['AS15169', 'Google', 6.6], ['AS8075', 'Microsoft', 5.2], ['AS14061', 'DigitalOcean', 4.8],
  ['AS24940', 'Hetzner', 4.1], ['AS16276', 'OVH', 3.7], ['AS4134', 'Chinanet', 3.2], ['AS9009', 'M247', 2.4], ['AS63949', 'Akamai Linode', 2.1], ['AS45102', 'Alibaba', 1.6],
  ['AS20473', 'Vultr', 1.4], ['AS51167', 'Contabo', 1.1], ['AS7922', 'Comcast', 0.6], ['AS3320', 'Deutsche Telekom', 0.5], ['AS701', 'Verizon', 0.4], ['AS6939', 'Hurricane', 0.3]]
  .map(([label, sub, value]) => ({ label, sub, value }));
// a network map: an ISP, a firewall, switches with hosts (grouped behind each switch), an access point and a VPN
const lan = (() => {
  const nodes = [{ id: 'isp', label: 'ISP', kind: 'isp', icon: 'globe' }, { id: 'fw', label: 'firewall', sub: '10.0.0.1', icon: 'firewall', stats: [{ label: 'WAN', value: '84 Mb/s' }, { label: 'Loss', value: '1.4%', tone: 'warn' }] },
    { id: 'ap', label: 'office-ap', icon: 'access-point' }, { id: 'branch', label: 'branch', icon: 'globe' }];
  const links = [{ from: 'isp', to: 'fw', value: 84, label: 'wan' }, { from: 'fw', to: 'branch', kind: 'vpn', value: 3 }];
  ['core', 'office', 'lab'].forEach((sw, s) => {
    nodes.push({ id: sw, label: sw, sub: `10.0.${s}.2`, icon: 'switch' });
    links.push({ from: 'fw', to: sw, value: 40 - s * 12 });
    for (let i = 0; i < [40, 24, 12][s]; i++) nodes.push({ id: `${sw}${i}`, label: `host-${s}${i}`, sub: `10.0.${s}.${i + 10}`, icon: 'desktop', tone: s === 2 && i === 4 ? 'bad' : undefined });
    for (let i = 0; i < [40, 24, 12][s]; i++) links.push({ from: sw, to: `${sw}${i}`, value: (i * 7) % 10 });
  });
  links.push({ from: 'core', to: 'ap', value: 6 }, { from: 'core', to: 'office', kind: 'virtual' });
  for (let i = 0; i < 3; i++) nodes.push({ id: 'ph' + i, label: 'phone-' + i, icon: 'smartphone' }), links.push({ from: 'ap', to: 'ph' + i, kind: 'wifi', value: 2 });
  return { nodes, links };
})();
const services = {
  nodes: [
    { id: 'gw', label: 'api-gateway', icon: 'cloud', stats: { Requests: 288, Errors: 0, p95: '42 ms' } },
    { id: 'auth', label: 'auth', icon: 'lock', stats: { Requests: 120, Errors: 0 } },
    { id: 'orders', label: 'orders', icon: 'file', stats: { Requests: 96, Errors: 3 } },
    { id: 'catalog', label: 'catalog', icon: 'grid', stats: { Requests: 72, Errors: 0 } },
    { id: 'pg', label: 'postgres', icon: 'disk', stats: { Queries: 410, Errors: 0 } },
    { id: 'redis', label: 'redis', icon: 'bolt', stats: { Hits: 930, Misses: 41 } },
  ],
  links: [
    { from: 'gw', to: 'auth', value: 120 }, { from: 'gw', to: 'orders', value: 96 }, { from: 'gw', to: 'catalog', value: 72 }, { from: 'auth', to: 'redis', value: 120 },
    { from: 'orders', to: 'pg', value: 96, tone: 'bad', label: '3 err/s' }, { from: 'catalog', to: 'pg', value: 40 }, { from: 'catalog', to: 'redis', value: 32 },
  ],
};

// a trace: a request through the gateway to the services behind it (times in ns), and one of thousands of spans
let spanNo = 0;
const traceSpan = (parent, service, name, at, ms, more = {}) => ({ trace_id: '4bf92f3577b34da6a3ce929d0e0e4736', span_id: (++spanNo).toString(16).padStart(16, '0'),
  parent_id: parent?.span_id, start: now * 1e6 + at * 1e6, dur: ms * 1e6, name, kind: parent ? 'client' : 'server', resource: { 'service.name': service }, ...more });
const request = (() => {
  const gw = traceSpan(null, 'api-gateway', 'GET /api/orders/42', 0, 48, { span: { 'http.method': 'GET', 'http.status_code': 200 } });
  const auth = traceSpan(gw, 'auth', 'auth.Check', 1, 5, { events: [{ t: now * 1e6 + 2.9e6, name: 'cache miss', attrs: { key: 'session:42' } }] }), orders = traceSpan(gw, 'orders', 'orders.Get', 7, 38.5);
  const cat = traceSpan(orders, 'catalog', 'catalog.Items', 21, 19);
  return [gw, auth, traceSpan(auth, 'redis', 'GET session', 2, 0.8), orders, traceSpan(orders, 'postgres', 'SELECT orders', 8, 12), cat,
    traceSpan(cat, 'redis', 'MGET item:*', 22, 1.6), traceSpan(cat, 'postgres', 'SELECT items', 24, 6, { status: 'error', status_message: 'deadlock detected',
      events: [{ t: now * 1e6 + 29.5e6, name: 'exception', attrs: { 'exception.type': 'DeadlockError', 'exception.message': 'deadlock detected' } }] }),
    traceSpan(cat, 'postgres', 'SELECT items (retry)', 31, 8.5), traceSpan(orders, 'orders', 'render', 41, 3.5, { kind: 'internal' })];
})();
const bigTrace = n => {
  const out = [traceSpan(null, 'api-gateway', 'POST /api/import', 0, 9000)], names = ['parse', 'validate', 'INSERT row', 'cache.Set', 'notify'];
  const svcs = ['orders', 'postgres', 'redis', 'catalog', 'auth', 'billing', 'search', 'kafka', 'mailer', 'images', 'cdn', 'geo', 'audit', 'ledger']; // past the 8 chart colors
  for (let i = 1; i < n; i++) {
    const p = out[Math.floor(noise(i * 7) * Math.min(i, 400))], at = (p.start - now * 1e6) / 1e6 + noise(i) * p.dur / 1e6 * 0.8;
    out.push(traceSpan(p, svcs[i % svcs.length], names[i % 5], at, Math.max(0.05, (p.dur / 1e6 - (at - (p.start - now * 1e6) / 1e6)) * noise(i * 3)),
      i % 97 ? {} : { status: 'error', status_message: 'timeout' }));
  }
  return out;
};
// a CPU profile from folded stacks ("main;serve;db.Query 120"), and the same an hour later for the diff
const stacksTree = text => {
  const root = { name: 'total', self: 0, total: 0, children: [] };
  for (const [stack, n] of text.trim().split('\n').map(l => l.trim().split(' '))) {
    let at = root;
    root.total += +n;
    for (const name of stack.split(';')) {
      at = at.children.find(c => c.name === name) || at.children[at.children.push({ name, self: 0, total: 0, children: [] }) - 1];
      at.total += +n;
    }
    at.self += +n;
  }
  return root;
};
const cpuStacks = `
  runtime.main;main.main;net/http.(*Server).Serve;net/http.(*conn).serve;main.handleOrders;main.loadOrders;database/sql.(*DB).Query;runtime.netpoll 420
  runtime.main;main.main;net/http.(*Server).Serve;net/http.(*conn).serve;main.handleOrders;main.loadOrders;encoding/json.Marshal;encoding/json.(*encodeState).reflectValue 260
  runtime.main;main.main;net/http.(*Server).Serve;net/http.(*conn).serve;main.handleOrders;main.render;html/template.(*Template).Execute 180
  runtime.main;main.main;net/http.(*Server).Serve;net/http.(*conn).serve;main.handleItems;main.loadItems;database/sql.(*DB).Query;runtime.netpoll 150
  runtime.main;main.main;net/http.(*Server).Serve;net/http.(*conn).serve;main.handleItems;compress/gzip.(*Writer).Write;compress/flate.(*compressor).deflate 210
  runtime.main;main.main;net/http.(*Server).Serve;net/http.(*conn).serve;net/http.(*response).finishRequest 40
  runtime.gcBgMarkWorker;runtime.gcDrain;runtime.scanobject 190
  runtime.gcBgMarkWorker;runtime.gcDrain;runtime.markroot 60
  runtime.mcall;runtime.schedule;runtime.findRunnable 70`;
const cpuNow = stacksTree(cpuStacks), cpuBefore = stacksTree(cpuStacks.replace(' 260', ' 120').replace(' 210', ' 330').replace(' 190', ' 90'));

// 3D: a week of energy, a ripple surface, a spiral of points; and a server log that keeps growing
const energy3d = days.map((day, i) => ({ day, solar: [2.1, 3.4, 1.2, 4.2, 3.8, 4.9, 5.2][i], grid: [5.1, 4.7, 5.2, 5.4, 5, 1.2, 0.8][i], battery: [1, 1.4, 0.6, 2, 1.7, 2.2, 2.5][i] }));
const spiral = Array.from({ length: 120 }, (_, i) => ({ x: +((1 + i / 40) * Math.cos(i / 7)).toFixed(2), y: +((1 + i / 40) * Math.sin(i / 7)).toFixed(2), z: +(i / 10).toFixed(1), label: 'Sample ' + i, tone: i % 17 ? undefined : 'bad' }));
const LOG = [
  ['INFO', 'web', () => `GET /api/widgets 200 ${5 + Math.round(Math.random() * 40)}ms from 192.168.1.${20 + Math.round(Math.random() * 30)}`],
  ['INFO', 'agent', () => `desk connected, latency=${1 + Math.round(Math.random() * 9)}ms version="1.8.2"`],
  ['INFO', 'backup', () => `backup of /srv/photos finished: ${(Math.random() * 3).toFixed(1)} GB in ${20 + Math.round(Math.random() * 60)}s`],
  ['DEBUG', 'db', () => `cache hit key=user:${Math.round(Math.random() * 99)} took=0.${Math.round(Math.random() * 9)}ms`],
  ['DEBUG', 'kernel', () => 'tick 0x1f queue=0'],
  ['WARN', 'nas', () => `disk /dev/sda1 is ${88 + Math.round(Math.random() * 8)}% full`],
  ['WARN', 'db', () => `slow query took ${1200 + Math.round(Math.random() * 2000)}ms: "SELECT * FROM events"`],
  ['ERROR', 'db', () => 'connection refused to 10.0.0.5:5432 after 3 retries'],
  ['ERROR', 'agent', () => 'pi: panic: runtime error\n    at main.go:42\n    at server.go:118'],
];
const logLine = () => { // mostly info, some debug, a few warnings and errors
  const r = Math.random(), [lv, src, text] = LOG[r < 0.6 ? Math.floor(r / 0.2) : r < 0.8 ? 3 + Math.floor((r - 0.6) / 0.1) : r < 0.93 ? 5 + Math.floor((r - 0.8) / 0.065) : 7 + Math.floor((r - 0.93) / 0.035)];
  return `${new Date().toISOString().slice(11, 23)} ${lv.padEnd(5)} ${src}: ${text()}`;
};
const serverLog = ui.logs(Array.from({ length: 80 }, logLine), { label: 'Server log', numbers: true });
setInterval(() => serverLog.push(logLine()), 1500);

// panels: machines over the last day, services' uptime by day, request times, a README, alerts and dashboards
const hr = 3600e3, dayAgo = now - 24 * hr;
const machines = Object.entries({
  nas: [[0, 'online'], [13.2, 'updating'], [13.6, 'online']],
  desk: [[0, 'sleeping'], [7.5, 'online'], [12.5, 'sleeping'], [13.4, 'online'], [19, 'offline'], [19.3, 'online'], [23.2, 'sleeping']],
  laptop: [[0, 'offline'], [8.8, 'online'], [17.6, 'sleeping'], [20, 'online'], [22.5, 'offline']],
  raspberry: [[0, 'online'], [3.1, 'offline'], [3.5, 'online']],
  'gaming-pc': [[0, 'offline'], [18, 'online'], [23.6, 'offline']],
}).map(([label, pts]) => ({ label, points: pts.map(([at, state]) => ({ t: dayAgo + at * hr, state })) }));
const machineStates = { online: 'good', offline: 'bad', sleeping: 'neutral' };
const month = Array.from({ length: 30 }, (_, i) => new Date(now - (29 - i) * 864e5));
const uptime = ['web', 'api', 'auth', 'database', 'mail'].map((label, k) => ({ label, values: month.map((d, i) => {
  const r = noise(i * 7 + k * 31 + 3);
  return k === 4 && i === 12 ? null : r > 0.985 ? +(96 + (r - 0.985) * 180).toFixed(2) : r > 0.9 ? +(99.5 + (r - 0.9) * 4.9).toFixed(2) : 100;
}) }));
const hours = Array.from({ length: 24 }, (_, i) => new Date(now - (23 - i) * hr));
const links = ['router', 'vpn', 'backup'].map((label, k) => ({ label, values: hours.map((d, i) => {
  const r = noise(i * 3 + k * 17);
  return k === 2 && i === 3 ? 'maintenance' : r > 0.95 ? 'down' : r > 0.85 ? 'degraded' : 'up';
}) }));
const latency = Array.from({ length: 1500 }, (_, i) => { // log-normal around 100 ms, with a slow tail
  const g = Math.sqrt(-2 * Math.log(noise(i) || 1e-9)) * Math.cos(2 * Math.PI * noise(i + 5000));
  return +Math.exp(4.6 + 0.45 * g + (noise(i + 9000) > 0.97 ? 1.2 : 0)).toFixed(1);
});
const pageSizes = [[12, 340], [18, 520], [25, 610], [33, 480], [41, 300], [56, 190], [72, 120], [95, 60], [130, 25], [180, 8]].map(([value, weight]) => ({ value, weight }));
const readme = `# Home server

The **nas** keeps the family's photos and the *nightly* backups. Ask in the \`#home\` chat before restarting it.

## Restarting

1. Stop the backup: \`systemctl stop backup.timer\`
2. Press **Restart** on the power widget
   - wait for the green light
   - then check the disks
3. Start the backup again

\`\`\`sh
sudo systemctl start backup.timer
journalctl -u backup -f
\`\`\`

| Disk | Size | Use |
|------|-----:|-----|
| sda | 4 TB | photos |
| sdb | 8 TB | backups |

> Backups run at 03:00. Don't restart between 03:00 and 04:00.

---

More in the [UniDash docs](https://example.com/docs) or the [rules page](/rules). <b>HTML</b> and [this](javascript:alert(1)) stay text.`;
const alertsNow = [
  { name: 'Disk almost full', state: 'firing', since: now - 72 * 60e3, labels: { host: 'nas', mount: '/srv' }, value: '94 %', severity: 'critical' },
  { name: 'High CPU', state: 'firing', since: now - 12 * 60e3, labels: { host: 'desk' }, value: 92.4, severity: 'warning' },
  { name: 'Backup late', state: 'pending', since: now - 4 * 60e3, labels: { host: 'nas', job: 'nightly' }, severity: 'warning' },
  { name: 'Temperature', state: 'pending', since: now - 90e3, labels: { host: 'raspberry' }, value: '71 °C', severity: 'info' },
  { name: 'Agent offline', state: 'resolved', since: now - 26 * 60e3, labels: { host: 'laptop' }, severity: 'critical' },
];
const boards = [
  { slug: 'home', name: 'Home', tags: ['home'], starred: true }, { slug: 'servers', name: 'Servers', tags: ['infra', 'linux'], starred: true },
  { slug: 'network', name: 'Network', tags: ['infra'] }, { slug: 'energy', name: 'Energy', tags: ['home', 'power'] },
  { slug: 'garden', name: 'Garden', tags: ['home'] }, { slug: 'logs', name: 'Logs', tags: ['infra', 'logs'] },
  { slug: 'web-traffic', name: 'Web traffic', tags: ['web'] }, { slug: 'kitchen', name: 'Kitchen display', tags: [] },
];

// world maps: requests by country with routes between them, cities as points, a fixed and an auto scale
const traffic = { US: 920, DE: 310, GB: 280, FR: 260, IN: 220, JP: 190, BR: 140, IT: 120, CA: 110, AU: 60 };
const routes = [
  { from: 'US', to: 'DE', value: 90 }, { from: 'IN', to: 'GB', value: 60 }, { from: 'BR', to: 'US', value: 25 },
  { from: 'JP', to: 'AU', value: 15 }, { from: 'CN', to: 'IT', value: 40, tone: 'bad', label: 'Attacks' },
];
const worldRegions = ui.worldMap(traffic, { label: 'Requests by country', unit: 'req', links: routes, detail: true, onclick: tell('worldMap') });
const worldPoints = ui.worldMap([
  { lat: 45.46, lon: 9.19, value: 30, label: 'Milan' }, { lat: 41.9, lon: 12.5, value: 22, label: 'Rome' },
  { lat: 48.86, lon: 2.35, value: 50, label: 'Paris' }, { lat: 51.51, lon: -0.13, value: 70, label: 'London' },
  { lat: 52.52, lon: 13.4, value: 40, label: 'Berlin' }, { lat: 40.71, lon: -74.0, value: 80, label: 'New York' },
], {
  label: 'Visitors', unit: 'k', view: 'europe', legend: { points: 'Cities', links: 'Calls' },
  links: [{ from: [51.51, -0.13], to: [40.71, -74.0], value: 8 }, { from: [48.86, 2.35], to: [45.46, 9.19], value: 3 }],
});
const regionLoad = { US: 45, BR: 30, IN: 72, ZA: 12, AU: 20 };
const hubs = [{ at: 'US', value: 9, label: 'Virginia' }, { at: 'DE', value: 7, label: 'Frankfurt' }, { at: 'SG', value: 5, label: 'Singapore' },
  { at: 'BR', value: 3, label: 'São Paulo' }, { at: 'AU', value: 2, label: 'Sydney' }];
const hubLinks = [{ from: 'US', to: 'DE', value: 9 }, { from: 'DE', to: 'SG', value: 6 }, { from: 'US', to: 'BR', value: 3 }, { from: 'SG', to: 'AU', value: 2 }];
const italy = [{ lat: 45.46, lon: 9.19, value: 30, label: 'Milan', color: 'good' }, { lat: 41.9, lon: 12.5, value: 22, label: 'Rome' },
  { lat: 40.85, lon: 14.27, value: 12, label: 'Naples', color: 'warn' }, { lat: 45.07, lon: 7.69, value: 9, label: 'Turin' },
  { lat: 38.12, lon: 13.36, value: 6, label: 'Palermo', color: 'bad' }];

const cpuChart = ui.chart(hour, { x: 't', series: [{ key: 'cpu', label: 'CPU', band: ['low', 'high'] }], unit: '%', min: 0, max: 100, curve: 'smooth', label: 'CPU, last hour', keep: 60, detail: true });
const placed = h('div');
const place = v => placed.replaceChildren(ui.chart(energy, { type: 'bar', x: 'day', series: [{ key: 'used', label: 'Used' }], unit: 'kWh', warn: 9, values: v === 'off' ? undefined : v, label: 'Energy used this week' }));
place('over');

// each newer demo shows its own callbacks
const echo = () => {
  const t = ui.text('Use it: its callback shows here.', { muted: true, size: 'sm' });
  return [t, what => v => t.set(`${what} → ${JSON.stringify(v)}`)];
};
const [tSaid, tTell] = echo(), [dSaid, dTell] = echo(), [rSaid, rTell] = echo(), [uSaid, uTell] = echo();
const [kSaid, kTell] = echo(), [cSaid, cTell] = echo(), [mSaid, mTell] = echo(), [pSaid, pTell] = echo(), [wSaid, wTell] = echo(), [fSaid, fTell] = echo();
const logBox = ui.output('unidash: started\nweb: listening on :8443\nagent desk: connected', { height: 120, label: 'Log' });
const stepNames = ['Download', 'Verify', { label: 'Install', sub: 'about 2 min' }, 'Restart'];
let stepAt = 1;
const progress = ui.steps(stepNames, stepAt, { running: true });
const runSteps = async () => { // each step runs for a while, then the next
  for (stepAt = 0; stepAt < stepNames.length; stepAt++) {
    progress.set(stepAt, { running: true });
    await wait(1400);
  }
  progress.set(stepAt);
};
const picture = 'data:image/svg+xml,' + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 180"><defs><linearGradient id="s" x2="0" y2="1"><stop offset="0" stop-color="#3b6cf6"/><stop offset="1" stop-color="#f5a3c7"/></linearGradient></defs><rect width="320" height="180" fill="url(#s)"/><circle cx="236" cy="62" r="24" fill="#ffe08a"/><path d="M0 140 70 80l50 44 46-36 74 52 80-40v80H0z" fill="#1f2b47"/><path d="m0 160 90-34 70 22 80-30 80 26v36H0z" fill="#121826"/></svg>');
const slide = (ic, title, sub, hue) => h('div', { class: 'slide-demo', style: `--h: ${hue}` }, ui.icon(ic, 26), h('b', {}, title), h('small', {}, sub));
const page = ui.browser('', { height: 220 });
const notice = ui.alert('nas has 6 % disk space left.', { tone: 'warn', title: 'Almost full', actions: ui.button('Open', null, { small: true }), onclose: () => {} });

let timer = 0, v = 23;
function tick() {
  v = Math.max(2, Math.min(99, v + (Math.random() - 0.45) * 22));
  const prev = series.at(-1);
  series = [...series.slice(1), v];
  cpu.set(v);
  gauges[0].set(v);
  gauges[1].set(40 + v / 2);
  load.set(v, { trend: v - prev });
  down.set(20 + Math.random() * 60);
  mem.set(8 + Math.random() * 12);
  spark.push(v);
  cpuChart.push({ t: new Date(), cpu: +v.toFixed(1), low: +Math.max(0, v - 6).toFixed(1), high: +Math.min(100, v + 9).toFixed(1) });
  week.set(Array.from({ length: 7 }, () => 2 + Math.random() * 9));
  logBox.push(`${new Date().toLocaleTimeString()} cpu ${v.toFixed(1)} %`);
}

const iconNames = Object.keys(ui.ICONS), firstDevice = iconNames.indexOf('router');
const icons = iconNames.slice(0, firstDevice).map(n => h('span', {}, ui.icon(n, 20), n));
const devices = iconNames.slice(firstDevice).map(n => h('span', {}, ui.icon(n, 24), n));
const tones = ['good', 'warn', 'bad', 'accent', 'neutral', 'off'];

document.getElementById('main').append(
  h('header', { class: 'gallery-head' }, h('span', { class: 'logo' }, ui.icon('grid')), h('h1', {}, 'UI elements'),
    ui.segmented(Object.keys(ui.PRESETS), 'Midnight', preset, { label: 'Preset' }),
    ui.toggle('Live data', false, on => {
      clearInterval(timer);
      if (on) timer = setInterval(tick, 1200);
      live.set(on ? 'good' : 'off', on ? 'Live' : 'Paused');
    })),
  h('div', { class: 'gallery' },
    demo('Buttons', "ui.button('Restart', () => this.act('restart'), { icon: 'refresh' })\nui.actions(this)  // the module's actions",
      ui.row(ui.button('Default'), ui.button('Primary', null, { kind: 'primary' }), ui.button('Danger', null, { kind: 'danger' }), ui.button('Soft', null, { kind: 'soft' }), ui.button('Ghost', null, { kind: 'ghost' })),
      ui.row(ui.button('Small', null, { small: true }), ui.button('With icon', null, { icon: 'plus', small: true }),
        ui.button('', null, { icon: 'refresh', title: 'Refresh' }), ui.button('', null, { icon: 'pencil', title: 'Edit' }), ui.button('', null, { icon: 'trash', title: 'Delete' })),
      ui.row(ui.button('Busy while it runs', () => wait(1500), { icon: 'refresh' }), ui.button('Asks first', () => wait(800), { kind: 'danger', icon: 'power', confirm: 'Shut down gaming-pc?' })),
      ui.actions({ canControl: true, act: () => wait(1200), manifest: { actions: [{ name: 'on', label: 'Turn on' }, { name: 'restart', label: 'Restart' }, { name: 'off', label: 'Shut down', confirm: true }] } })),
    demo('Choices', "ui.toggle('Lights', true, on => …)\nui.radios(['Low', 'Medium', 'High'], 'Medium', v => …)\nui.segmented(['1 h', '24 h', '7 d'], '1 h', v => …)",
      ui.toggle('Lights', true, tell('toggle')),
      ui.checkbox('Notify me', false, tell('checkbox')),
      ui.radios(['Low', 'Medium', 'High'], 'Medium', tell('radios'), { label: 'Fan speed' }),
      ui.radios([['heat', 'Heat'], ['cool', 'Cool'], ['auto', 'Automatic']], 'auto', tell('radios'), { label: 'Mode', inline: false }),
      ui.segmented(['1 h', '24 h', '7 d'], '1 h', tell('segmented'), { label: 'Range' }),
      said),
    demo('Inputs', "ui.select(['Kitchen', 'Bedroom'], 'Kitchen', v => …)\nui.input(30, v => …, { type: 'number', unit: 's' })\nui.slider(60, v => …, { unit: '%' })\nui.stepper(21.5, v => …, { step: 0.5, unit: '°C' })  // also the mouse wheel",
      ui.field('Room (combobox)', ui.select(['Living room', 'Kitchen', 'Bedroom'], 'Kitchen', tell('select'), { label: 'Room' })),
      ui.field('Machine', ui.input('', tell('input'), { placeholder: 'gaming-pc', suggestions: ['gaming-pc', 'nas', 'raspberry'], label: 'Machine' }), 'Suggests as you type'),
      ui.field('Every', ui.input(30, tell('number'), { type: 'number', unit: 's', min: 5, label: 'Every' })),
      ui.field('Brightness', ui.slider(60, tell('slider'), { unit: '%', label: 'Brightness' })),
      ui.spread(ui.text('Set point'), ui.stepper(21.5, tell('stepper'), { step: 0.5, min: 10, max: 30, unit: '°C', label: 'Set point' }))),
    demo('Bars', "ui.bar(42, { label: 'CPU', warn: 70, bad: 90 })\nui.bar(null)  // busy\nbar.set(57)",
      cpu, mem,
      ui.bar(86, { label: 'nas:/media', detail: '6.9 / 8 TB · almost full', warn: 80, bad: 95 }),
      ui.bar(12, { label: 'Battery (low is bad)', warn: 30, bad: 15 }),
      ui.bar(64, { thin: true, detail: false }),
      ui.bar(null, { label: 'Updating…' }),
      ui.stackedBar([{ label: 'Media', value: 4.1 }, { label: 'Backups', value: 1.8 }, { label: 'Photos', value: 0.9 }, { label: 'Free', value: 1.2, tone: 'off' }], { unit: 'TB' }),
      ui.text('Memory by use: thick, with shares; and standing up', { muted: true, size: 'sm' }),
      ui.stackedBar([{ label: 'Active', value: 9.1 }, { label: 'Standby', value: 5.2 }, { label: 'Modified', value: 0.6 }, { label: 'Free', value: 1.1, tone: 'off' }], { unit: 'GB', size: 22, share: true }),
      ui.stackedBar([{ label: 'Process', value: 5.3 }, { label: 'Mapped file', value: 3.1 }, { label: 'Driver', value: 0.7 }, { label: 'Paged pool', value: 0.4 }, { label: 'Free', value: 2.5, tone: 'off' }],
        { unit: 'GB', vertical: true, height: 150, share: true })),
    demo('Indicators', "ui.indicator(true, { label: 'Online' })\nui.indicator('warn', { shape: 'icon', icon: 'alert' })\nind.set('bad', 'Offline')",
      ...['dot', 'square', 'ring', 'led', 'bar'].map(shape => ui.spread(ui.text(shape, { muted: true, size: 'sm' }), ui.row(...tones.map(t => ui.indicator(t, { shape, size: 12 }))))),
      ui.spread(ui.text('icon', { muted: true, size: 'sm' }), ui.row(...[['good', 'check-circle'], ['warn', 'alert'], ['bad', 'x-circle'], ['accent', 'info'], ['neutral', 'clock'], ['off', 'power']].map(([t, i]) => ui.indicator(t, { shape: 'icon', icon: i })))),
      ui.divider(),
      ui.row(ui.indicator(true, { label: 'Online' }), ui.indicator(false, { shape: 'square', label: 'Offline' }), live),
      ui.indicator('good', { shape: 'icon', icon: 'power', size: 28, label: ui.text('On', { size: 'xl' }) })),
    demo('Gauges', "ui.gauge(23, { label: 'CPU', warn: 70, bad: 90 })\n// warn and bad (or zones) draw the levels around it",
      ui.row({ gap: 16 }, ...gauges),
      ui.row({ gap: 16 }, ui.gauge(20, { label: 'RAM used', warn: 75, bad: 90, size: 96 }), ui.gauge(0.087, { label: 'Swap used', digits: 3, warn: 25, bad: 50, size: 96 }),
        ui.gauge(7, { label: 'Root FS', warn: 80, bad: 95, size: 96 }))),
    demo('Stats', "ui.stat(23, { label: 'CPU', unit: '%', trend: 4, sub: '8 cores' })", ui.grid(2, load, down),
      ui.grid(3, ui.stat(14, { label: 'Rome', icon: 'sun', unit: '°', size: 'md' }), ui.stat(3, { label: 'Agents', icon: 'server', size: 'md' }), ui.stat(2, { label: 'Alerts', icon: 'bell', size: 'md', tone: 'bad' }))),
    demo('Small charts', "ui.sparkline(values)  // then .push(v)\nui.columns(values, { labels })",
      ui.text('CPU, last minute', { muted: true, size: 'sm' }), spark, week),
    demo('Line charts', "ui.chart(rows, { x: 't', series: [{ key: 'cpu', band: ['low', 'high'] }],\n  curve: 'smooth', unit: '%', detail: true })\nui.chart(rows, { type: 'area', stacked: true })\n{ key: 'target', curve: 'step' }",
      ui.text('CPU with lowest and highest · hover, arrow keys, ⤢ for details', { muted: true, size: 'sm' }), cpuChart,
      ui.text('Network, stacked areas', { muted: true, size: 'sm' }),
      ui.chart(net, { type: 'area', x: 't', stacked: true, curve: 'smooth', unit: 'Mb/s', series: [{ key: 'down', label: 'Download' }, { key: 'up', label: 'Upload' }], label: 'Network' }),
      ui.text('Room temperature and set point (step)', { muted: true, size: 'sm' }),
      ui.chart(room, { x: 't', unit: '°C', series: [{ key: 'temp', label: 'Temperature', curve: 'smooth' }, { key: 'target', label: 'Set point', curve: 'step' }], label: 'Living room' })),
    demo('Annotations', "ui.chart(rows, { x: 't', annotations: [\n  { t: deployed, text: 'Deployed web v2.4', tone: 'accent' },\n  { t: from, end: to, text: 'Nightly backup' }] })\nchart.setAnnotations(await ui.annotations(from, to))",
      ui.text('Events on a time chart · hover or Tab to a marker', { muted: true, size: 'sm' }),
      ui.chart(hour, { x: 't', series: [{ key: 'cpu', label: 'CPU' }], unit: '%', min: 0, max: 100, curve: 'smooth', label: 'CPU with events',
        annotations: [{ t: now - 18 * minute, text: 'Deployed web v2.4', tone: 'accent' }, { t: now - 46 * minute, end: now - 37 * minute, text: 'Nightly backup', tone: 'warn' }] })),
    demo('Bar values', "ui.chart(rows, { type: 'bar', x: 'day', warn: 9,\n  values: 'over' })  // or 'inside', 'under'",
      ui.segmented([['off', 'Off'], ['over', 'Over'], ['inside', 'Inside'], ['under', 'Under']], 'over', place, { label: 'Values' }), placed,
      ui.text('Grouped, values inside', { muted: true, size: 'sm' }),
      ui.chart(energy, { type: 'bar', x: 'day', series: [{ key: 'solar', label: 'Solar' }, { key: 'grid', label: 'Grid' }], unit: 'kWh', values: 'inside', height: 180, label: 'Solar and grid' })),
    demo('Bar charts', "ui.chart(rows, { type: 'bar', stacked: true, values: 'under' })\nui.chart(rows, { type: 'hbar', values: 'over' })\n{ key: 'average', type: 'line' }  // mixed",
      ui.text('Stacked by room, totals under', { muted: true, size: 'sm' }),
      ui.chart(rooms, { type: 'bar', x: 'day', stacked: true, unit: 'kWh', values: 'under', label: 'Energy by room' }),
      ui.text('Sideways', { muted: true, size: 'sm' }),
      ui.chart(disks, { type: 'hbar', x: 'machine', series: [{ key: 'used', label: 'Used' }], unit: 'TB', values: 'over', height: 120, label: 'Disk used' }),
      ui.text('Bars with a line: day and running average', { muted: true, size: 'sm' }),
      ui.chart(energy, { type: 'bar', x: 'day', unit: 'kWh', series: [{ key: 'used', label: 'Used' }, { key: 'average', label: 'Average', type: 'line', curve: 'smooth' }], label: 'Energy and average' })),
    demo('Parts and shapes', "ui.chart(rows, { type: 'donut', x: 'kind', values: true })\nui.chart(rows, { type: 'radar', x: 'core' })\nui.chart(rows, { type: 'scatter', x: 'temp' })",
      ui.grid(2, ui.chart(storage, { type: 'pie', x: 'kind', unit: 'TB', values: true, label: 'Storage' }),
        ui.chart(storage, { type: 'donut', x: 'kind', unit: 'TB', label: 'TB used' })),
      ui.text('Load per core', { muted: true, size: 'sm' }),
      ui.chart(cores, { type: 'radar', x: 'core', unit: '%', max: 100, height: 220, label: 'Load per core' }),
      ui.text('Heating power by outside temperature', { muted: true, size: 'sm' }),
      ui.chart(heating, { type: 'scatter', x: 'temp', series: [{ key: 'kw', label: 'Heating' }], unit: 'kW', xFormat: v => v + '°', label: 'Heating' })),
    demo('Heatmap', "ui.chart(rows, { type: 'heatmap', x: 'hour', series: days })",
      ui.text('Power by hour and day', { muted: true, size: 'sm' }),
      ui.chart(byHour, { type: 'heatmap', x: 'hour', series: days, unit: 'kW', height: 200, label: 'Power by hour' })),
    wide('A server’s day', "ui.chart(rows, { type: 'area', stacked: 'percent' })  // CPU, filling the chart\n{ key: 'sent', below: true }  // mirrored under the axis\nui.chart(rows, { …, sync: 'server' })  // point at one, all follow",
      ui.grid(2,
        ui.col({ gap: 4 }, ui.label('CPU'), ui.chart(sysCpu, { type: 'area', x: 't', stacked: 'percent', curve: 'smooth', height: 170, sync: 'server', label: 'CPU',
          series: [{ key: 'system', label: 'System' }, { key: 'user', label: 'User' }, { key: 'iowait', label: 'I/O wait' }, { key: 'irq', label: 'IRQs' }, { key: 'idle', label: 'Idle' }] })),
        ui.col({ gap: 4 }, ui.label('Memory'), ui.chart(sysMem, { type: 'area', x: 't', stacked: true, unit: 'GB', digits: 2, height: 170, sync: 'server', label: 'Memory',
          series: [{ key: 'used', label: 'Used' }, { key: 'cache', label: 'Cache and buffers' }, { key: 'free', label: 'Free', tone: 'off' }] })),
        ui.col({ gap: 4 }, ui.label('Network'), ui.chart(sysNet, { type: 'area', x: 't', unit: 'kb/s', height: 170, sync: 'server', label: 'Network',
          series: [{ key: 'recv', label: 'Received' }, { key: 'sent', label: 'Sent', below: true }] })),
        ui.col({ gap: 4 }, ui.label('Disk space used'), ui.chart(sysDisk, { x: 't', unit: '%', min: 0, max: 100, height: 170, sync: 'server', label: 'Disk space',
          series: [{ key: 'boot', label: '/boot/efi' }, { key: 'root', label: '/' }, { key: 'run', label: '/run' }] })))),
    wide('Shares over time', "ui.chart(rows, { type: 'area', stacked: 'percent', legend: 'share' })",
      ui.chart(codes, { type: 'area', x: 't', stacked: 'percent', legend: 'share', curve: 'smooth', height: 200, label: 'Response status',
        series: ['200', '403', '404', '301', '429', '302', 'Other'].map(k => ({ key: k, label: k })) })),
    two('Table with checks', "ui.table([{ key: 'name', href: r => url }, { key: 'verified', type: 'check' },\n  { key: 'rule', type: 'badge', tones: { Blocked: 'bad' } }], rows, { striped: true })",
      ui.table([{ key: 'name', label: 'Operator', href: r => 'https://www.google.com/search?q=' + encodeURIComponent(r.name + ' crawler') },
        { key: 'verified', label: 'Verified', type: 'check' }, { key: 'purpose', label: 'Bots by purpose', type: 'check' }, { key: 'metrics', label: 'Usage metrics', type: 'check' }, { key: 'rule', label: 'Rule', type: 'badge', tones: { Allowed: 'good', Challenged: 'warn', Blocked: 'bad' } }], bots, { striped: true })),
    wide('Health: linked charts with zones', "{ zones: [{ to: 60, tone: 'accent' }, { from: 60, to: 70, tone: 'good' }, …], color: 'value' }\n{ key: 'battery', axis: 'right' }  // its own scale\nsync: 'health'  // the same moment in each",
      ui.label('Heart rate'),
      ui.chart(heart, { type: 'area', x: 't', unit: 'bpm', color: 'value', curve: 'smooth', min: 40, height: 140, sync: 'health', label: 'Heart rate',
        zones: [{ to: 60, tone: 'accent' }, { from: 60, to: 70, tone: 'good' }, { from: 70, to: 100, tone: 'warn' }, { from: 100, tone: 'bad' }], series: [{ key: 'bpm', label: 'Heart rate' }] }),
      ui.label('Stress and body battery'),
      ui.chart(stress, { type: 'area', x: 't', curve: 'smooth', height: 140, sync: 'health', label: 'Stress', max: 100, right: { min: 0, max: 100, unit: '%' },
        zones: [{ to: 25, tone: 'good' }, { from: 25, to: 50, tone: 'accent' }, { from: 50, to: 75, tone: 'warn' }, { from: 75, tone: 'bad' }],
        series: [{ key: 'stress', label: 'Stress', color: 'value' }, { key: 'battery', label: 'Body battery', type: 'line', axis: 'right', tone: 'good' }] }),
      ui.label('Steps'),
      ui.chart(stepsDay, { type: 'bar', x: 't', color: 'value', height: 110, sync: 'health', label: 'Steps', zones: [{ to: 100, tone: 'good' }, { from: 100, to: 400, tone: 'warn' }, { from: 400, tone: 'bad' }],
        series: [{ key: 'steps', label: 'Steps' }] })),
    demo('Colored by value', "ui.chart(rows, { color: 'value', warn: 70, bad: 80 })  // the line changes color\nui.chart(rows, { type: 'bar', color: 'value', colors: 'heat' })",
      ui.chart(temps, { x: 't', unit: '°C', color: 'value', warn: 70, bad: 80, zones: true, curve: 'smooth', height: 150, label: 'CPU temperature', series: [{ key: 'cpu', label: 'CPU' }] }),
      ui.chart(energy, { type: 'bar', x: 'day', unit: 'kWh', color: 'value', colors: 'heat', height: 130, label: 'Energy used', series: [{ key: 'used', label: 'Used' }] })),
    demo('Gradients', "ui.chart(rows, { type: 'area', gradient: true })  // fades towards the axis\nui.chart(rows, { color: 'value', warn: 70, bad: 80, gradient: true })  // colors blend\nui.chart(rows, { type: 'bar', color: 'value', colors: 'heat', gradient: true })",
      ui.chart(net, { type: 'area', x: 't', unit: 'Mb/s', curve: 'smooth', gradient: true, height: 130, label: 'Network', series: [{ key: 'down', label: 'Download' }, { key: 'up', label: 'Upload' }] }),
      ui.chart(temps, { x: 't', unit: '°C', color: 'value', warn: 70, bad: 80, gradient: true, curve: 'smooth', height: 140, label: 'CPU temperature, blended', series: [{ key: 'cpu', label: 'CPU' }] }),
      ui.chart(energy, { type: 'bar', x: 'day', unit: 'kWh', color: 'value', colors: 'heat', gradient: true, height: 120, label: 'Energy used, faded', series: [{ key: 'used', label: 'Used' }] })),
    demo('Centered bars', "ui.chart(rows, { type: 'bar', stacked: true, legend: 'table' })  // ups and downs\nstats: ['mean', 'max', 'min']",
      ui.chart(battery, { type: 'bar', x: 'day', stacked: true, unit: '%', legend: 'table', height: 180, label: 'Body battery',
        series: [{ key: 'charged', label: 'Charged', tone: 'good' }, { key: 'drained', label: 'Drained', tone: 'bad' }] })),
    wide('Activity over the years', "ui.chart(rows, { type: 'heatmap', x: 't', colors: 'heat', log: true })\nui.chart(rows, { type: 'heatmap', colors: 'traffic' })  // empty weeks stay blank",
      ui.label('Code change activity'),
      ui.chart(activity, { type: 'heatmap', x: 't', colors: 'heat', log: true, height: 110, label: 'Code change activity', series: [{ key: 'deleted', label: 'Lines deleted' }, { key: 'added', label: 'Lines added' }] }),
      ui.label('Top committers'),
      ui.chart(commits, { type: 'heatmap', x: 't', colors: ['good', 'warn', 'bad'], height: 200, label: 'Commits', series: people })),
    wide('World map: regions and links', "ui.worldMap({ US: 920, IT: 120 }, { unit: 'req', detail: true,\n  links: [{ from: 'US', to: 'DE', value: 90 }] })  // animated links\nmap.zoomTo('europe')  // a continent, a country code or [lon0, lat0, lon1, lat1]",
      ui.row(...['europe', 'asia', 'north-america', 'IT', 'world'].map(t => ui.button(t, () => worldRegions.zoomTo(t), { small: true }))), worldRegions),
    wide('World map: points', "ui.worldMap([{ lat: 45.46, lon: 9.19, value: 30, label: 'Milan' }, …],\n  { view: 'europe', legend: { points: 'Cities' } })", worldPoints),
    wide('World map: sets of points', "ui.worldMap([{ lat: 45.46, lon: 9.19, value: 30, label: 'Milan', set: 'Servers' }, …],\n  { sets: { Servers: 'good', Attackers: 'bad' } })  // a color per set; the legend's buttons hide or show each\n// sets without a color take the chart colors in turn",
      ui.worldMap([
        { lat: 45.46, lon: 9.19, value: 30, label: 'Milan', set: 'Servers' }, { lat: 50.11, lon: 8.68, value: 50, label: 'Frankfurt', set: 'Servers' },
        { lat: 40.71, lon: -74.0, value: 20, label: 'New York', set: 'Servers' }, { lat: 1.35, lon: 103.8, value: 15, label: 'Singapore', set: 'Servers' },
        { lat: 55.75, lon: 37.62, value: 80, label: 'Moscow', set: 'Attackers' }, { lat: 39.9, lon: 116.4, value: 60, label: 'Beijing', set: 'Attackers' },
        { lat: -23.55, lon: -46.63, value: 25, label: 'São Paulo', set: 'Attackers' }, { lat: 6.52, lon: 3.38, value: 18, label: 'Lagos', set: 'Attackers' },
        { lat: 51.51, lon: -0.13, value: 40, label: 'London', set: 'Users' }, { lat: 34.05, lon: -118.24, value: 35, label: 'Los Angeles', set: 'Users' },
        { lat: -33.87, lon: 151.21, value: 22, label: 'Sydney', set: 'Users' }, { lat: 35.68, lon: 139.69, value: 45, label: 'Tokyo', set: 'Users' },
      ], { sets: { Servers: 'good', Attackers: 'bad' }, label: 'Servers, attackers and users', height: 340 })),
    demo('Map scales', "ui.worldMap(data, { scale: { min: 0, max: 100 }, tone: 'warn' })  // fixed\nui.worldMap(data)  // auto: 0 to the highest value",
      ui.label('Fixed 0–100 %'), ui.worldMap(regionLoad, { scale: { min: 0, max: 100 }, tone: 'warn', unit: '%', label: 'Load, fixed 0–100%' }),
      ui.label('Auto'), ui.worldMap(regionLoad, { unit: '%', label: 'Load, auto scale' })),
    demo('Map: links and what runs on them', "ui.worldMap(points, { links, flow: 'comet',\n  linkColor: '#22d3ee', flowColor: '#fff', flowSpeed: 1.5 })\n// flow: 'dashes' (default), 'comet', 'pulse' or 'none'",
      ui.label("flow: 'comet', own colors"), ui.worldMap(hubs, { links: hubLinks, flow: 'comet', linkColor: '#22d3ee', flowColor: '#fff', pointColor: '#22d3ee', flowSpeed: 1.5, legend: false, label: 'Comets' }),
      ui.label("flow: 'pulse', tone colors"), ui.worldMap(hubs, { links: hubLinks, flow: 'pulse', linkColor: 'warn', pointColor: 'warn', legend: false, label: 'Pulses' })),
    demo('Map: points, a set frame, static', "ui.worldMap(cities, { zoom: false,\n  view: { lat: 42, lon: 12.5, zoom: 7 }, glow: 0.5 })\n// each point: color, glow; or pointColor for all",
      ui.label('Static, framed on Italy, glow 0.5'), ui.worldMap(italy, { zoom: false, view: { lat: 42.2, lon: 12.5, zoom: 7 }, glow: 0.5, unit: 'k', legend: false, label: 'Italy' }),
      ui.label('No glow, only the dots: glow 0'), ui.worldMap(italy, { view: { lat: 42.2, lon: 12.5, zoom: 7 }, glow: 0, pointColor: 'bad', unit: 'k', legend: false, label: 'Italy, dots' })),
    demo('Map: highlight', "ui.worldMap(data, { highlight: 'europe' })  // a continent\nui.worldMap(cities, { highlight: 'IT' })  // a country, or a list\n// the rest is grayed out (--land-dim)",
      ui.label("highlight: 'europe'"), ui.worldMap(traffic, { highlight: 'europe', unit: 'req', legend: false, label: 'Europe' }),
      ui.label("highlight: 'IT', with points"), ui.worldMap(italy, { highlight: 'IT', unit: 'k', legend: false, label: 'Italy highlighted' })),
    demo('Sankey', "ui.sankey([{ from: 'US', to: 'DE', value: 412 }, …],\n  { columns: ['Source', 'Target'], unit: 'Gb/s', detail: true })\n// a name on both sides: nodes: [{ id: 'from US', label: 'US' }, …]",
      ui.sankey(attacks, { nodes: countries, columns: ['Source', 'Target'], unit: 'Gb/s', label: 'Attack traffic by country', detail: true })),
    demo('Treemap', "ui.treemap([{ label: 'Texas', children: [{ label: 'Dallas', value: 28 }, …] }, …],\n  { unit: 'Gb/s', other: 0.02 })  // click a group to open it",
      ui.treemap(states, { unit: 'Gb/s', other: 0.02, label: 'Attack traffic by state', detail: true })),
    demo('Treemap by value', "ui.treemap(networks, { color: 'value', unit: '%', min: 0, max: 10,\n  other: 0.01 })",
      ui.treemap(networks, { color: 'value', unit: '%', min: 0, max: 10, other: 0.01, label: 'DDoS attack share by network', detail: true })),
    wide('Network', "ui.network({ nodes: [{ id: 'gw', label: 'api-gateway', icon: 'cloud',\n  stats: { Requests: 288, Errors: 0 } }, …],\n  links: [{ from: 'gw', to: 'auth', value: 120 }, …] }, { unit: 'req/s' })\n// wheel or +/− to zoom, drag to pan or move a node",
      ui.network(services, { unit: 'req/s', label: 'Services', detail: true, height: 340 })),
    wide('Network map', "ui.network({ nodes: [{ id: 'fw', label: 'firewall', sub: '10.0.0.1', icon: 'firewall',\n  stats: [{ label: 'Loss', value: '1.4%', tone: 'warn' }] }, …],\n  links: [{ from: 'ap', to: 'phone', kind: 'wifi' }, …] }, { layout: 'tree' })\n// top down from the ISP; a switch's hosts are one node (click to open); the search button finds a node by name or IP, ⌂ fits it back;\n// names and stats show as there's room, so zoom in for more. Quick with thousands of nodes",
      ui.network(lan, { layout: 'tree', unit: 'Mb/s', label: 'Office network', detail: true, height: 380, group: 8 })),
    (() => { // the same two graphs with each way links can run
      const box = ui.h('div', { class: 'shapes' }), names = { straight: 'Straight', curved: 'Curved', s: 'S', elbow: 'Elbow', rounded: 'Rounded' };
      const draw = lines => box.replaceChildren(ui.grid(2,
        ui.network(lan, { layout: 'tree', unit: 'Mb/s', label: 'Office network', height: 360, group: 8, lines }),
        ui.network(services, { unit: 'req/s', label: 'Services', height: 360, lines })));
      draw('s');
      return wide('Link shapes', "ui.network(graph, { lines: 's' })  // 'straight', 'curved', 's', 'elbow' or 'rounded'\nui.network(graph, { lines: { wifi: 'curved', link: 'elbow' } })  // by kind\n// or a theme's --link-shape and --wifi-shape",
        ui.col(ui.segmented(Object.entries(names), 's', draw, { label: 'Lines' }), box));
    })(),
    wide('Trace waterfall', "ui.waterfall(spans, { onSelect: span => … })  // spans as /api/spans/trace/{id} gives them\n// ▸ or ← → fold, + unfolds all under a span, − folds it; click or Enter selects\nwf.set(spans)  // keeps what's folded and selected",
      (() => {
        const picked = ui.text('Click a span: it shows here.', { muted: true, size: 'sm' });
        const wf = ui.waterfall(request, { label: 'GET /api/orders/42', onSelect: s => picked.set(`${s.resource['service.name']} · ${s.name}${s.status === 'error' ? ' · ' + s.status_message : ''}`) });
        return ui.col(wf, ui.spread(picked, ui.segmented([['small', '10 spans'], ['big', '5,000 spans']], 'small', v => wf.set(v === 'big' ? bigTrace(5000) : request), { label: 'Trace' })));
      })()),
    two('Flame graph', "ui.flame(await api('/profiles/merge?type=…&q={…}'), { unit: 'nanoseconds' })\n// click a box to zoom in, find a function, ← → ↑ ↓ and Enter\nui.flame(tree, { icicle: true })  // from the top down",
      ui.flame(cpuNow, { unit: 'samples', label: 'CPU' })),
    demo('Flame graph: compare', "ui.flame(now, { base: before })\n// red grew, green shrank: by share of the total",
      ui.flame(cpuNow, { base: cpuBefore, unit: 'samples', icicle: true, label: 'CPU, now against an hour ago' })),
    demo('3D charts', "ui.chart3d(rows, { x: 'day', unit: 'kWh', detail: true })  // drag to turn, wheel or pinch to zoom\nui.chart3d((x, y) => …, { type: 'surface', xRange: [-5, 5], yRange: [-5, 5] })\nui.chart3d(points, { type: 'scatter', spin: true })  // points: { x, y, z, label, tone }",
      ui.chart3d(energy3d, { x: 'day', unit: 'kWh', label: 'Energy this week', detail: true }),
      ui.chart3d((x, y) => Math.sin(Math.hypot(x, y) * 1.4) / (1 + Math.hypot(x, y) * 0.3), { type: 'surface', xRange: [-5, 5], yRange: [-5, 5], unit: 'm', label: 'Ripple', detail: true }),
      ui.chart3d(spiral, { type: 'scatter', spin: true, label: 'Spiral', detail: true })),
    wide('Log viewer', "const log = ui.logs([], { label: 'nas', numbers: true })\nlog.push('12:00:01 ERROR backup: disk full')  // or a list, or { time, level, source, text }\n// levels, search, wrap, follow, copy, download, and ⤢ for a larger live view",
      serverLog),
    two('State timeline', "ui.stateTimeline([{ label: 'desk', points: [{ t, state: 'online' }, …] }, …],\n  { states: { online: 'good', offline: 'bad', sleeping: 'neutral' }, detail: true })\n// a state lasts until the next point; states not listed take chart colors",
      ui.stateTimeline(machines, { states: machineStates, label: 'Machines, last 24 hours', detail: true })),
    two('Status history', "ui.statusHistory([{ label: 'api', values: [100, 99.7, null, …] }, …],\n  { buckets: days, warn: 99.9, bad: 99, unit: '%' })  // lower is worse here\nui.statusHistory(rows, { buckets: hours, states: { up: 'good', down: 'bad' } })",
      ui.statusHistory(uptime, { buckets: month, warn: 99.9, bad: 99, unit: '%', digits: 2, label: 'Uptime, last 30 days', detail: true }),
      ui.statusHistory(links, { buckets: hours, states: { up: 'good', degraded: 'warn', down: 'bad' }, label: 'Links, last 24 hours' })),
    demo('Histogram', "ui.histogram(times, { unit: 'ms', marks: [50, 95, 99], warn: 300, bad: 600 })\nui.histogram([{ value: 12, weight: 340 }, …], { buckets: 8, unit: 'KB' })",
      ui.histogram(latency, { unit: 'ms', marks: [50, 95, 99], warn: 300, bad: 600, label: 'Request time', detail: true }),
      ui.histogram(pageSizes, { buckets: 8, unit: 'KB', height: 120, tone: 'good', label: 'Page size' })),
    demo('Markdown', "ui.markdown(text)  // headings, lists, code, tables, quotes, links\n// HTML stays text; only http, https and relative links",
      ui.markdown(readme)),
    demo('Alerts', "ui.alertList([{ name: 'Disk almost full', state: 'firing', since,\n  labels: { host: 'nas' }, value: '94 %', severity: 'critical' }, …])\nui.alertList(alerts, { group: 'host' })",
      ui.alertList(alertsNow), ui.label('Grouped by host'), ui.alertList(alertsNow.slice(0, 4), { group: 'host' }),
      ui.alertList([], { empty: 'All quiet' })),
    demo('Dashboard list', "ui.dashboardList([{ slug: 'home', name: 'Home', tags: ['home'], starred: true }, …])\n// search, tag chips, starred first; links to /d/<slug>",
      ui.dashboardList(boards)),
    wide('Filling a card', "ui.chart(rows, { height: 'fill' })  // also worldMap, sankey, treemap, network, chart3d, logs,\n// stateTimeline, statusHistory and histogram\n// in a widget it takes the height its card leaves free, and follows the card as it's resized",
      ui.text('Drag the card’s corner: the chart keeps filling it.', { muted: true, size: 'sm' }),
      h('section', { class: 'card gallery-fill' }, h('div', { class: 'body' }, ui.col(
        ui.stat(23, { label: 'CPU now', unit: '%' }),
        ui.chart(series.map((y, i) => ({ i, cpu: +y.toFixed(1) })), { x: 'i', series: [{ key: 'cpu', label: 'CPU' }], unit: '%', curve: 'smooth', height: 'fill', label: 'CPU' }))))),
    wide('More variants', "Options the demos above don't show, one each",
      ui.grid(3,
        ui.col({ gap: 4 }, ui.label('Gauge: lower is worse, custom zones'), ui.row({ gap: 12 },
          ui.gauge(22, { label: 'Battery', warn: 30, bad: 15, size: 96 }),
          ui.gauge(21.5, { label: 'Room', unit: '°C', min: 10, max: 32, digits: 1, size: 96, zones: [{ to: 18, tone: 'accent' }, { to: 24, tone: 'good' }, { to: 28, tone: 'warn' }, { tone: 'bad' }] }))),
        ui.col({ gap: 4 }, ui.label('Percent bars, totals and last in a table'), ui.chart(rooms, { type: 'bar', x: 'day', stacked: 'percent', legend: 'table', stats: ['last', 'sum'], unit: 'kWh', height: 150, label: 'Share by room' })),
        ui.col({ gap: 4 }, ui.label("Heatmap with colors: 'cool'"), ui.chart(byHour, { type: 'heatmap', x: 'hour', series: days, colors: 'cool', unit: 'kW', height: 160, label: 'Power by hour, cool' })),
        ui.col({ gap: 4 }, ui.label("Points zoomed on a country: view: 'IT'"), ui.worldMap([
          { lat: 45.46, lon: 9.19, value: 30, label: 'Milan' }, { lat: 41.9, lon: 12.5, value: 22, label: 'Rome' }, { lat: 40.85, lon: 14.27, value: 12, label: 'Naples' },
          { lat: 45.07, lon: 7.69, value: 9, label: 'Turin' }, { lat: 44.49, lon: 11.34, value: 8, label: 'Bologna' }, { lat: 38.12, lon: 13.36, value: 5, label: 'Palermo' }],
          { view: 'IT', unit: 'k', label: 'Visitors in Italy', legend: { points: 'Cities' } })),
        ui.col({ gap: 4 }, ui.label('Map with custom colors'), ui.worldMap(traffic, { colors: ['#fde7d4', '#e8590c'], unit: 'req', label: 'Requests, orange' })),
        ui.col({ gap: 4 }, ui.label('Sankey over three columns'), ui.sankey([
          { from: 'Europe', to: 'Milan DC', value: 60 }, { from: 'Europe', to: 'Frankfurt DC', value: 80 }, { from: 'America', to: 'Frankfurt DC', value: 30 },
          { from: 'America', to: 'Virginia DC', value: 90 }, { from: 'Milan DC', to: 'Web', value: 40 }, { from: 'Milan DC', to: 'API', value: 20 },
          { from: 'Frankfurt DC', to: 'Web', value: 70 }, { from: 'Frankfurt DC', to: 'API', value: 40 }, { from: 'Virginia DC', to: 'API', value: 90 }],
          { columns: ['Region', 'Data center', 'Service'], unit: 'Gb/s', height: 200, label: 'Traffic by hop' })),
        ui.col({ gap: 4 }, ui.label("Treemap showing shares: values: 'share'"), ui.treemap(states, { values: 'share', unit: 'Gb/s', height: 200, label: 'Attack share by state' })),
        ui.col({ gap: 4 }, ui.label('Network with set positions (x, y)'), ui.network({
          nodes: [{ id: 'router', label: 'router', icon: 'wifi', x: 0.1, y: 0.5 }, { id: 'nas', label: 'nas', icon: 'disk', x: 0.55, y: 0.2, stats: { Disk: '94 %' }, tone: 'warn' },
            { id: 'desk', label: 'desk', icon: 'cpu', x: 0.55, y: 0.8 }, { id: 'cloud', label: 'backup', icon: 'cloud', x: 0.92, y: 0.2 }],
          links: [{ from: 'router', to: 'nas', value: 40 }, { from: 'router', to: 'desk', value: 120 }, { from: 'nas', to: 'cloud', value: 15, label: 'nightly' }] },
          { unit: 'Mb/s', height: 220, label: 'Home network' })),
        ui.col({ gap: 4 }, ui.label('3D: wireframe surface; bars from a matrix'), ui.chart3d((x, y) => Math.cos(x) * Math.sin(y), { type: 'surface', wire: true, xRange: [-3, 3], yRange: [-3, 3], height: 160, label: 'Waves, wireframe' }),
          ui.chart3d([[3, 5, 2], [4, 6, 3], [6, 8, 5]], { x: ['Jan', 'Feb', 'Mar'], series: ['nas', 'desk', 'pi'], unit: 'GB', height: 160, label: 'Backups by month' })),
        ui.col({ gap: 4 }, ui.label('Logs without the toolbar, wrapped'), ui.logs(Array.from({ length: 12 }, logLine), { toolbar: false, wrap: true, height: 160, label: 'Short log' })))),
    demo('Text and labels', "ui.label('Network')\nui.text('42.1 Mb/s', { size: 'xl' })\nui.badge('Online', 'good')",
      ui.label('Section label', 'activity'),
      ui.text('42.1 Mb/s', { size: 'xl' }), ui.text('Large text', { size: 'lg' }), ui.text('Body text, the default.'),
      ui.text('Muted small text for details', { muted: true, size: 'sm' }),
      ui.row(ui.text('good', { tone: 'good' }), ui.text('warn', { tone: 'warn' }), ui.text('bad', { tone: 'bad' }), ui.text('accent', { tone: 'accent' }), ui.text('mono 19:42:07', { mono: true })),
      ui.row(ui.badge('Online', 'good'), ui.badge('Busy', 'warn'), ui.badge('Offline', 'bad'), ui.badge('Idle', 'neutral'), ui.badge('v1.2.0'), ui.badge('Locked', 'accent', { icon: 'lock' }))),
    demo('Data', "ui.keyValue({ Host: 'nas' })\nui.table(['name', { key: 'cpu', unit: '%' }], rows)",
      ui.keyValue({ Host: 'nas', System: 'Debian 13', Uptime: '3 d 4 h', Modules: ['system', 'logs', 'power'] }),
      ui.table([{ key: 'name', label: 'Machine' }, { key: 'cpu', label: 'CPU', unit: '%' }, { key: 'state', label: 'State', format: v => ui.indicator(v === 'Online' ? 'good' : v === 'Busy' ? 'warn' : 'off', { label: v }) }],
        [{ name: 'gaming-pc', cpu: 23, state: 'Online' }, { name: 'nas', cpu: 7.5, state: 'Online' }, { name: 'raspberry', cpu: 64, state: 'Busy' }, { name: 'laptop', cpu: null, state: 'Offline' }], { sort: true })),
    demo('Knobs', "ui.knob(40, v => …, { unit: '%', label: 'Volume' })\nui.knob(21, v => …, { look: 'dial', min: 10, max: 30,\n  step: 0.5, unit: '°C' })  // drag, arrow keys, mouse wheel",
      ui.row({ gap: 28 }, ui.knob(40, kTell('knob'), { unit: '%', label: 'Volume' }), ui.knob(21, kTell('dial'), { look: 'dial', min: 10, max: 30, step: 0.5, unit: '°C', label: 'Heating' })),
      ui.row({ gap: 20 }, ui.knob(70, kTell('small'), { size: 80, label: 'Fan', tone: 'good' }), ui.knob(3, kTell('steps'), { size: 80, look: 'dial', min: 0, max: 5, label: 'Speed' })),
      kSaid),
    demo('Choice buttons', "ui.choice([{ value: 'heat', label: 'Heat', icon: 'sun' }, …], 'heat', v => …)\nui.choice(options, v, fn, { round: true })\nui.toggleButton('Mute', false, on => …, { icon: 'mic',\n  on: { text: 'Unmute', icon: 'mic-off' } })",
      ui.choice([{ value: 'heat', label: 'Heat', icon: 'sun' }, { value: 'cool', label: 'Cool', icon: 'cloud' }, { value: 'off', label: 'Off', icon: 'power' }], 'heat', cTell('choice'), { label: 'Mode' }),
      ui.choice([{ value: 'cam', label: 'Camera', icon: 'image' }, { value: 'mic', label: 'Microphone', icon: 'mic' }, { value: 'none', label: 'Neither', icon: 'x' }], 'mic', cTell('round'), { label: 'Share', round: true }),
      ui.row(ui.toggleButton('Mute', false, cTell('toggleButton'), { icon: 'mic', on: { text: 'Unmute', icon: 'mic-off' } }), ui.toggleButton('Notify', true, cTell('pressed'), { icon: 'bell' })),
      ui.row({ gap: 18 }, ui.toggleButton('Mute', false, cTell('round'), { round: true, icon: 'mic', on: { text: 'Unmute', icon: 'mic-off' } }), ui.toggleButton('Lights', true, cTell('round'), { round: true, icon: 'sun' })),
      cSaid),
    demo('Menus', "ui.menu('Actions', [{ label: 'Restart', icon: 'refresh', onclick },\n  { label: 'Power', items: [...] }, '-', { label: 'Remove', danger: true }])\nui.splitButton('Restart', fn, items)\nui.menu('', items, { title: 'More' })  // a ⋯ button",
      ui.row(
        ui.menu('Actions', [{ label: 'Restart', icon: 'refresh', onclick: () => mTell('menu')('restart') },
          { label: 'Power', icon: 'power', items: [{ label: 'Wake', onclick: () => mTell('menu')('wake') }, { label: 'Sleep', onclick: () => mTell('menu')('sleep') }, { label: 'Shut down', danger: true, onclick: () => mTell('menu')('shutdown') }] },
          { label: 'Show in', icon: 'grid', items: [{ label: 'Kitchen', onclick: () => mTell('menu')('kitchen') }, { label: 'Office', items: [{ label: 'Desk', onclick: () => mTell('menu')('desk') }, { label: 'Shelf', onclick: () => mTell('menu')('shelf') }] }] },
          { label: 'Notifications', checked: true, onclick: mTell('checked') }, '-',
          { label: 'Remove', icon: 'trash', danger: true, onclick: () => mTell('menu')('remove') }, { label: 'Can’t do this', disabled: true }]),
        ui.menu('', [{ label: 'Edit', icon: 'pencil', onclick: () => mTell('more')('edit') }, { label: 'Copy', icon: 'copy', onclick: () => mTell('more')('copy') }], { title: 'More' })),
      ui.row(ui.splitButton('Restart', () => mTell('split')('restart'), [{ label: 'Restart in 5 min', onclick: () => mTell('split')('later') }, { label: 'Shut down', danger: true, onclick: () => mTell('split')('shutdown') }], { icon: 'refresh' }),
        ui.splitButton('Save', () => mTell('split')('save'), [{ label: 'Save as copy', onclick: () => mTell('split')('copy') }], { kind: 'primary' })),
      mSaid),
    demo('Tips and tooltips', "ui.field(['Every', ui.tip('How often it checks')], control)\nui.tooltip(element, 'Restart the service')",
      ui.field(['Check every ', ui.tip('How often the module asks the device for new values. Shorter is fresher but busier.')], ui.input(30, null, { type: 'number', unit: 's', label: 'Check every' })),
      ui.spread(ui.text('Hover or focus these'), ui.row(...[['refresh', 'Restart the service'], ['power', 'Shut down'], ['trash', 'Remove']].map(([i, t]) => ui.tooltip(ui.button('', null, { icon: i, title: t }), t))))),
    demo('Tabs', "ui.col(status, ui.tabs([{ label: 'Now', content },\n  { label: 'History', content: () => build() }]))  // status stays",
      ui.indicator('good', { label: 'desk · online, shown on every page' }),
      ui.tabs([
        { label: 'Now', icon: 'activity', content: ui.col(ui.bar(42, { label: 'CPU', warn: 70, bad: 90 }), ui.bar(61, { label: 'Memory' })) },
        { label: 'History', icon: 'clock', content: () => ui.chart(hour.slice(-30), { x: 't', series: [{ key: 'cpu', label: 'CPU' }], unit: '%', height: 110, label: 'CPU' }) },
        { label: 'Settings', icon: 'sliders', content: ui.col(ui.toggle('Notify me', true), ui.field('Name', ui.input('desk', null, { label: 'Name' }))) },
      ], { label: 'desk' })),
    demo('Spinners', "ui.spinner()  ui.spinner('Loading', { kind: 'dots' })\nui.spinner('Loading', { kind: 'scan' })  // back and forth\nui.spinner('Loading', { kind: 'spokes', size: 32 })\nui.bar(null)  // busy bar",
      ui.row({ gap: 24 }, ui.spinner(), ui.spinner('Loading', { kind: 'dots' }), ui.spinner('Loading', { kind: 'scan' }), ui.spinner('Loading', { kind: 'spokes' })),
      ui.row({ gap: 24 }, ui.spinner('Loading', { size: 32 }), ui.spinner('Loading', { kind: 'dots', size: 32 }), ui.spinner('Loading', { kind: 'scan', size: 32 }), ui.spinner('Loading', { kind: 'spokes', size: 32 })),
      ui.bar(null, { label: 'Updating…' })),
    demo('Color', "ui.colorPicker('#3b6cf6', c => …, { swatches })\nui.colorPicker(c, fn, { inline: true })",
      ui.field('Light color', ui.colorPicker('#ff8a4c', pTell('color'), { label: 'Light color', swatches: ['#ff8a4c', '#ffd27a', '#ffffff', '#7c9cff', '#4ade80', '#f87171'] })),
      ui.colorPicker('#7c9cff', pTell('inline'), { inline: true, live: true }), pSaid),
    demo('2D pad', "ui.pad({ x: 0, y: 70 }, p => …, { x: { min: -100, max: 100, label: 'Balance' },\n  y: { label: 'Volume', unit: '%' } })  // each axis its own range\nui.pad(points, list => …, { curve: true,\n  x: { min: 20, max: 90, unit: '°C' } })  // drag or arrow keys",
      ui.pad({ x: 0, y: 70 }, pTell('pad'), { x: { min: -100, max: 100, label: 'Balance' }, y: { label: 'Volume', unit: '%' }, height: 150, label: 'Sound' }),
      ui.text('Fan curve: temperature → fan speed', { muted: true, size: 'sm' }),
      ui.pad([{ x: 30, y: 20 }, { x: 50, y: 30 }, { x: 65, y: 55 }, { x: 80, y: 100 }], pTell('curve'), { curve: true, x: { min: 20, max: 90, label: 'Temperature', unit: '°C' }, y: { label: 'Fan', unit: '%' }, height: 160, label: 'Fan curve' })),
    demo('Text boxes', "ui.textarea('', text => …, { rows: 3 })\nui.output(text)  // then .push(line); read-only, copy button",
      ui.field('Note', ui.textarea('', wTell('textarea'), { rows: 3, placeholder: 'Write something', label: 'Note' })),
      logBox, ui.row(ui.button('Add a line', () => logBox.push(`${new Date().toLocaleTimeString()} hello`), { small: true }), ui.text('Live data adds lines too', { muted: true, size: 'sm' })), wSaid),
    demo('Time of day', "ui.timePicker('07:30', t => …, { step: 5 })  // format 'h:m', the default\nui.timePicker('07:30:15', fn, { format: 'h:m:s' })\nui.timePicker('07', fn, { format: 'h', wheel: true })",
      ui.grid(2, ui.field('Hour', ui.timePicker('07', tTell('h'), { format: 'h', label: 'Hour' })), ui.field('Wake at', ui.timePicker('07:30', tTell('h:m'), { step: 5, label: 'Wake at' }))),
      ui.grid(2, ui.field('To the second', ui.timePicker('07:30:15', tTell('h:m:s'), { format: 'h:m:s', label: 'To the second' })), ui.field('On wheels', ui.timePicker('22:45', tTell('wheel'), { wheel: true, step: 5, label: 'On wheels' }))),
      ui.timePicker('18:00', tTell('inline'), { inline: true, step: 5, label: 'Lights on' }), tSaid),
    demo('Wheels', "ui.wheel(['Off', 'Low', 'Medium', 'High'], 'Low', v => …)\nui.timePicker(t, fn, { inline: true, wheel: true, format: 'h:m:s' })",
      ui.row({ gap: 20 }, ui.wheel(['Off', 'Low', 'Medium', 'High', 'Turbo'], 'Medium', tTell('wheel'), { label: 'Fan', rows: 5 }),
        ui.timePicker('07:30:00', tTell('time wheels'), { inline: true, wheel: true, format: 'h:m:s' })),
      ui.field('Birthday', ui.datePicker('1990-04-12', tTell('date wheels'), { wheel: true, label: 'Birthday' }))),
    demo('Days of the week and month', "ui.weekdays(['mon', 'wed'], days => …, { format: 'narrow' })  // or 'short', 'long'\nui.weekdays('sat', fn, { multiple: false })\nui.monthDays([1, 15], days => …)  // 1…31 and 'last'",
      ui.weekdays(['mon', 'tue', 'wed', 'thu', 'fri'], dTell('narrow'), { format: 'narrow' }),
      ui.weekdays(['sat', 'sun'], dTell('short')),
      ui.weekdays('wed', dTell('one, long'), { format: 'long', multiple: false }),
      ui.monthDays([1, 15, 'last'], dTell('monthDays')), dSaid),
    demo('Calendar and periods', "ui.datePicker(day, fn)  // a field that opens the calendar\nui.calendar(null, ({ from, to }) => …, { range: true, marks })\nui.datePicker(null, fn, { range: true, wheel: true })\n// header: false, today: false leave those out",
      ui.grid(2, ui.field('Run on', ui.datePicker(null, rTell('day'), { label: 'Run on' })), ui.field('Holiday', ui.datePicker({ from: '2026-12-21', to: '2027-01-06' }, rTell('period'), { range: true, label: 'Holiday' }))),
      ui.field('Period on wheels', ui.datePicker(null, rTell('period wheels'), { range: true, wheel: true, label: 'Period on wheels' })),
      ui.calendar(null, rTell('calendar range'), { range: true, label: 'Away', marks: Object.fromEntries([2, 5, 9].map((n, i) => { const d = new Date(); d.setDate(d.getDate() + n); return [d.toISOString().slice(0, 10), ['accent', 'warn', 'good'][i]]; })) }),
      rSaid),
    demo('Weeks, months and years', "ui.weekPicker(null, w => …, { inline: true })  // '2026-W46'\nui.monthPicker('2026-11', fn, { range: true })  // also wheel: true\nui.yearPicker('2026', fn)",
      ui.weekPicker(null, uTell('week'), { inline: true }),
      ui.grid(2, ui.field('Month', ui.monthPicker('2026-11', uTell('month'), { label: 'Month' })), ui.field('Year', ui.yearPicker('2026', uTell('year'), { label: 'Year' }))),
      ui.grid(2, ui.field('Months', ui.monthPicker({ from: '2026-06', to: '2026-09' }, uTell('months'), { range: true, label: 'Months' })), ui.field('Week (wheels)', ui.weekPicker('2026-W46', uTell('week wheels'), { wheel: true, label: 'Week' }))),
      ui.monthPicker({ from: '2026-11', to: '2027-02' }, uTell('month grid'), { inline: true, range: true }),
      uSaid),
    demo('Carousel', "ui.carousel([el, el, el], { auto: 6000 })  // swipe, arrows, dots, keys",
      ui.carousel([slide('sun', 'Rome', '14° · clear', 35), slide('cloud', 'London', '9° · cloudy', 210), slide('bolt', 'Solar', '3.4 kWh today', 140), slide('server', 'nas', '6.9 of 8 TB', 260), slide('home', 'Home', 'All doors locked', 330)], { label: 'Highlights' })),
    demo('Image', "ui.image(url, { caption, refresh: 10 })\n// click: wheel or pinch to zoom, drag to move, Esc",
      ui.image(picture, { alt: 'Hills at sunset', caption: 'Camera · front garden' }),
      ui.grid(2, ui.image('/no-such-picture.jpg', { alt: 'Missing', ratio: '4 / 3' }), ui.image('', { ratio: '4 / 3' }))),
    demo('Files', "ui.upload(files => send(files), { accept: '.json', hint })\nui.upload(fn, { compact: true })\nui.download('Export', () => data, { filename: 'rules.json' })",
      ui.upload(files => (fTell('upload')(files.map(f => f.name)), wait(1500)), { hint: 'JSON or YAML, up to 1 MB', accept: '.json,.yaml,.yml' }),
      ui.upload(files => fTell('compact')(files.map(f => f.name)), { compact: true, multiple: true, label: 'Choose files' }),
      ui.row(ui.download('Export rules', () => ({ rules: ['every 30m: press server/desk-power wake'] }), { filename: 'rules.json', type: 'application/json' }), ui.download('Save log', () => logBox.textContent, { filename: 'log.txt', small: true })),
      fSaid),
    demo('List', "ui.list([{ label: 'desk', sub: 'Fedora', tone: 'good', value: '23 %', onclick }])",
      ui.list([{ label: 'desk', sub: 'Fedora 45 · agent 1.4', tone: 'good', value: '23 %', onclick: () => ui.toast('desk') },
        { label: 'nas', sub: 'Debian 13', tone: 'warn', value: ui.badge('Disk 94 %', 'warn') },
        { label: 'laptop', sub: 'Last seen 2 h ago', tone: false, value: 'Offline' },
        { label: 'Backups', icon: 'disk', sub: 'Every night at 03:00', onclick: () => ui.toast('Backups') }, 'Just text'])),
    demo('Progress steps', "ui.steps(['Download', 'Verify', 'Install'], 1, { running: true })\nsteps.set(2, { running: true })  steps.set(2, { failed: true })",
      progress,
      ui.row(ui.button('Run', runSteps, { small: true, kind: 'primary', icon: 'play' }),
        ui.button('Next', () => progress.set(stepAt = Math.min(stepNames.length, stepAt + 1), { running: true }), { small: true }),
        ui.button('Fail', () => progress.set(stepAt, { failed: true }), { small: true, kind: 'danger' }),
        ui.button('Reset', () => progress.set(stepAt = 0), { small: true, kind: 'ghost' }))),
    demo('Toasts and alerts', "ui.toast('Saved', { tone: 'good' })\nui.toast(text, { action: { label: 'Undo', onclick } })\nui.alert(text, { tone: 'bad', title, actions, onclose })",
      ui.row(ui.button('Toast', () => ui.toast('Dashboard saved'), { small: true }), ui.button('Good', () => ui.toast('Backup finished', { tone: 'good' }), { small: true }),
        ui.button('Problem', () => ui.toast('desk went offline', { tone: 'bad' }), { small: true }),
        ui.button('With undo', () => ui.toast('Widget removed', { action: { label: 'Undo', onclick: () => ui.toast('Put back', { tone: 'good' }) } }), { small: true })),
      notice, ui.alert('The weather source can’t reach Open-Meteo.', { tone: 'bad', title: 'Weather is failing' }),
      ui.alert('Rules run in the server’s time zone, Europe/Rome.', { tone: 'accent' })),
    demo('Browser window', "ui.browser('http://192.168.1.1')  // many public sites refuse",
      ui.input('', u => page.set(u), { placeholder: 'https://… then Enter', label: 'Address' }), page),
    demo('Layout and feedback', "ui.spread(a, b)  ui.row(…)  ui.col(…)  ui.grid(3, …)\nui.spinner()  ui.empty('No data yet')",
      ui.spread(ui.text('Download'), ui.text('42.1 Mb/s', { weight: 600 })),
      ui.spread(ui.text('Upload'), ui.text('3.2 Mb/s', { weight: 600 })),
      ui.divider(),
      ui.row(ui.spinner(), ui.text('Loading…', { muted: true })),
      ui.empty('No data yet. It shows up as soon as the module sends some.')),
    h('section', { class: 'demo wide' }, ui.label('Icons'), h('div', { class: 'icons' }, icons), h('code', {}, "ui.icon('power', 20)  ·  ui.indicator('good', { shape: 'icon', icon: 'power' })  ·  ui.button('', fn, { icon: 'trash', title: 'Delete' })")),
    h('section', { class: 'demo wide' }, ui.label('Device icons'), h('div', { class: 'icons' }, devices),
      h('code', {}, "ui.icon('router', 24)  // as it looks\nui.icon('router-net', 24)  // as a network diagram draws it\nui.network({ nodes: [{ id: 'fw', label: 'firewall', icon: 'firewall-net' }, …] })"))));
