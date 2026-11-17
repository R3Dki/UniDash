// panel.js: the query panel, a dashboard widget made from a LogQL or TraceQL query instead of a module, so it ships
// with the server. A widget with "feed": "query" shows a <w-panel>. app.js gives it this.options, this.range ({ from, to } in
// ms), this.vars (the dashboard's variables) and this.size, and calls options(o), range(r), vars(v) and resize(size)
// when they change. QueryPanel.editor(options) is the form in the widget's Edit dialog; its .value is the options.
//
// Options, all optional (the editor writes them; anything else is dropped):
//   query       LogQL, or TraceQL with lang. $name and ${name} are replaced by the dashboard's variables (a list joins
//               with |). For viz flame it's the profiles' labels, like {service_name="api"}
//   lang        'traceql': the query is TraceQL. A metrics query (ending in | rate(), | quantile_over_time(…) and the like)
//               charts like a LogQL one; a search shows the traces found as a table
//   profile     the profile type of viz flame, like process_cpu:cpu:nanoseconds:cpu:nanoseconds
//   source      a data-source feed (like server/prom) whose module has a query action that returns json: the query is
//               sent to it instead (PromQL, SQL, Flux…), and it answers like /api/query, or with a table
//   step        seconds between points; left out it's automatic, about one point per 4 pixels
//   limit       lines for a log query (default 100)
//   viz         timeseries · bars · stat · gauge · bargauge · table · logs · heatmap · pie · timeline (state timeline) ·
//               status (status history) · histogram · text · traces (a TraceQL search) · servicegraph (no query) ·
//               flame (a profile's flame graph) (default timeseries)
//   text        Markdown for viz text, with $name and ${name} filled in; it runs no query
//   buckets     how many bars a histogram has (default: round widths)    marks  percentiles it marks, like [50, 95, 99]
//   style       line or area (time series), donut (pie)      stacked  true or 'percent' (time series, bars)
//   by          'series' draws one bar per series instead of bars over time
//   unit, decimals, min, max
//   thresholds  [{ value, tone }]: tone from value up; one without a value is the base. Tones: accent, good, warn, bad,
//               neutral, off or a CSS color. Charts show them as bands, stat, gauge and bar gauge take their color
//   mappings    [{ value, text, tone }] or [{ from, to, text, tone }]: text shown instead of a number (stat, gauge,
//               bar gauge, table, and the states of a state timeline or status history; thresholds color the rest)
//   overrides   [{ match, color, unit, axis: 'right', hide: true }]: match is a series name, a /regex/ or labels
//               like level=error
//   legend      none · list · table (last, mean and max per series); left out, a list for two or more series
//   reduce      last · mean · max · min · sum · count: the one value per series of stat, gauge, bar gauge, pie, bars by
//               series and tables (default last)
//   name        a series name template: '{{level}} on {{host}}' (default its labels)
//   transform   applied in order: { type: 'reduce', reduce } · { type: 'rename', from (regex), to ($1 for groups) } ·
//               { type: 'filter', match (regex), exclude } · { type: 'join' } (tables: a row per time) ·
//               { type: 'calc', name, expr: 'a / b * 100' } (series names; "quote" names with spaces) ·
//               { type: 'group', label, reduce } · { type: 'sort', by: 'name' | 'value', desc } · { type: 'limit', n }
//   annotations 'off' hides the dashboard's annotations, which time charts (time series, bars over time) show
//               to those logged in, as ui.annotations fetches them
//   links       [{ title, url }]: data links, a menu on a click (or Enter) on a point, a series, a band, a cell, a bar or a
//               row. Placeholders: ${__series.name} ${__series.labels.x} ${__value} ${__value.time} ${__from} ${__to}
//               ${__vars.x}, and on a histogram's bar ${__bucket.from} ${__bucket.to} (${__value} is how many it holds)
import * as ui from './ui.js';
import { h, addStyle, api, attempt, bytes, toast } from './app.js';

const VIZ = { timeseries: 'Time series', bars: 'Bars', stat: 'Stat', gauge: 'Gauge', bargauge: 'Bar gauge', table: 'Table', logs: 'Logs', heatmap: 'Heatmap', pie: 'Pie',
  timeline: 'State timeline', status: 'Status history', histogram: 'Histogram', text: 'Text', traces: 'Traces', servicegraph: 'Service graph', flame: 'Flame graph' };
const NO_QUERY = { text: 1, servicegraph: 1 }; // vizzes that run no query
const CALCS = { last: 'Last', mean: 'Mean', max: 'Max', min: 'Min', sum: 'Total', count: 'Count' };
const TONES = { accent: 'Accent', good: 'Good', warn: 'Warning', bad: 'Bad', neutral: 'Neutral', off: 'Off' };
const COLOR = { '': 'Default', ...TONES };
// Fields of list items: [key, label, kind], kind being text (left out), 'number', 'check' or the choices of a select.
const LISTS = {
  thresholds: [['value', 'From (empty: the base)', 'number'], ['tone', 'Color', TONES]],
  mappings: [['value', 'Value'], ['from', 'Or from', 'number'], ['to', 'To', 'number'], ['text', 'Show as'], ['tone', 'Color', COLOR]],
  overrides: [['match', 'Series: name, /regex/ or label=value'], ['color', 'Color', COLOR], ['unit', 'Unit'], ['axis', 'Axis', { '': 'Left', right: 'Right' }], ['hide', 'Hide', 'check']],
  links: [['title', 'Title'], ['url', 'URL, like /d/host?var-host=${__series.labels.agent}']],
};
const STEPS = { // transformations: their names and fields
  reduce: ['Reduce', [['reduce', 'Calculation', CALCS]]],
  rename: ['Rename', [['from', 'Match (regex)'], ['to', 'New name ($1 for groups)']]],
  filter: ['Filter by name', [['match', 'Series name (regex)'], ['exclude', 'Leave these out', 'check']]],
  join: ['Join by time', []],
  calc: ['Calculate field', [['name', 'Name'], ['expr', 'Expression, like a / b * 100']]],
  group: ['Group by label', [['label', 'Label'], ['reduce', 'Combine with', { sum: 'Sum', mean: 'Mean', max: 'Max', min: 'Min', count: 'Count' }]]],
  sort: ['Sort', [['by', 'By', { name: 'Name', value: 'Value' }], ['desc', 'Descending', 'check']]],
  limit: ['Limit', [['n', 'Series to keep', 'number']]],
};

// ---- options

const given = v => v != null && v !== '' && v !== false;
const numOr = v => given(v) && Number.isFinite(+v) ? +v : undefined;
// pick keeps an item's filled fields, numbers as numbers
const pick = (x, fields) => Object.fromEntries(fields.map(([k, , kind]) => [k, kind === 'number' ? numOr(x[k]) : kind === 'check' ? x[k] === true || undefined
  : given(x[k]) && typeof x[k] !== 'object' ? x[k] : undefined]).filter(([, v]) => v !== undefined));

// clean makes valid options of anything: a half-filled editor, or JSON edited by hand.
export function clean(src) {
  const o = src && (typeof src === 'object' || typeof src === 'function') ? src : {}, out = {}; // a function: el.options read back
  const put = (k, v) => given(v) && !(Array.isArray(v) && !v.length) && (out[k] = v);
  for (const k of ['query', 'unit', 'name', 'profile']) put(k, typeof o[k] === 'string' && o[k].trim());
  put('lang', o.lang === 'traceql' && 'traceql');
  put('source', typeof o.source === 'string' && /^[\w.-]+\/[\w.-]+$/.test(o.source) && o.source);
  put('viz', VIZ[o.viz] && o.viz);
  put('style', ['line', 'area', 'donut'].includes(o.style) && o.style);
  put('by', o.by === 'series' && 'series');
  put('annotations', o.annotations === 'off' && 'off');
  put('legend', ['none', 'list', 'table'].includes(o.legend) && o.legend);
  put('reduce', CALCS[o.reduce] && o.reduce);
  put('stacked', o.stacked === true || o.stacked === 'true' || o.stacked === 'percent' && 'percent'); // 'true' from a select
  put('decimals', numOr(o.decimals) != null && Math.min(10, Math.max(0, Math.round(o.decimals))));
  put('min', numOr(o.min));
  put('max', numOr(o.max));
  put('step', numOr(o.step) > 0 && +o.step);
  put('limit', numOr(o.limit) > 0 && Math.min(5000, Math.round(o.limit)));
  put('text', typeof o.text === 'string' && o.text.trim() && o.text);
  put('buckets', numOr(o.buckets) >= 1 && Math.min(500, Math.round(o.buckets)));
  const marks = Array.isArray(o.marks) ? o.marks : typeof o.marks === 'string' ? o.marks.split(/[\s,]+/) : []; // the editor gives "50, 95, 99"
  put('marks', [...new Set(marks.filter(given).map(Number).filter(p => p > 0 && p <= 100))].slice(0, 10));
  const list = (k, ok, fields) => put(k, (Array.isArray(o[k]) ? o[k] : []).filter(x => x && typeof x === 'object' && ok(x)).map(x => pick(x, fields(x))));
  list('thresholds', x => TONES[x.tone] || typeof x.tone === 'string' && x.tone, () => LISTS.thresholds);
  list('mappings', x => given(x.text) && (given(x.value) || numOr(x.from) != null || numOr(x.to) != null), () => LISTS.mappings);
  list('overrides', x => given(x.match), () => LISTS.overrides);
  list('transform', x => STEPS[x.type], x => [['type'], ...STEPS[x.type][1]]);
  list('links', x => given(x.url), () => LISTS.links);
  return out;
}

// fill puts the dashboard's variables in for $name and ${name}, like Grafana; unknown names stay as they are.
const fill = (s, vars, enc = String) => s.replace(/\$\{(\w+)\}|\$(\w+)/g, (m, a, b) => {
  const k = a ?? b;
  return Object.hasOwn(vars, k) ? enc(Array.isArray(vars[k]) ? vars[k].join('|') : String(vars[k])) : m;
});

// The host may assign this.options (and range and vars) or call options(o): the getter returns a function that sets
// it, which also reads as the value itself, so both work.
const both = (value, set) => new Proxy(set, {
  get: (f, k) => k in value ? value[k] : f[k],
  has: (f, k) => k in value,
  ownKeys: () => Reflect.ownKeys(value),
  getOwnPropertyDescriptor: (f, k) => Object.hasOwn(value, k) ? { value: value[k], enumerable: true, configurable: true, writable: true } : undefined,
});

// ---- data: series are { name, labels, points: [[ms, value], …] }

const total = v => v.reduce((a, b) => a + b, 0);
const CALC = {
  last: v => v.at(-1), mean: v => total(v) / v.length, sum: total, count: v => v.length,
  max: v => v.reduce((a, b) => Math.max(a, b), -Infinity), min: v => v.reduce((a, b) => Math.min(a, b), Infinity),
};
const reduce = (points, how) => {
  const v = points.map(p => p[1]).filter(Number.isFinite);
  return v.length ? (CALC[how] || CALC.last)(v) : null;
};
const labelText = l => Object.entries(l || {}).map(([k, v]) => `${k}=${v}`).join(', ');
const nameOf = (labels, tpl) => tpl ? tpl.replace(/\{\{\s*([\w.]+)\s*\}\}/g, (_, k) => labels[k] ?? '')
  : Object.keys(labels).length === 1 ? Object.values(labels)[0] : labelText(labels) || 'Value';
const regex = s => {
  try {
    return new RegExp(s);
  } catch {
    return new RegExp(s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')); // not a regex: the text itself
  }
};

// matches says whether an override's match picks a series: its name, a /regex/, or labels like level=error, host!="a"
function matches(m, s) {
  m = String(m).trim();
  if (m === s.name) return true;
  if (/^\/.+\/$/.test(m)) return regex(m.slice(1, -1)).test(s.name);
  const pairs = [...m.replace(/^\{|\}$/g, '').matchAll(/([\w.]+)\s*(!?=)\s*"?([^",]*)"?/g)];
  return pairs.length > 0 && pairs.every(([, k, op, v]) => (String(s.labels?.[k] ?? '') === v.trim()) === (op === '='));
}
const overrideFor = (o, s) => Object.assign({}, ...(o.overrides || []).filter(x => matches(x.match, s)));

// parseExpr reads a calculation like 'a / b * 100' or '"errors" / (total + 1)': numbers, series names, + - * /, signs
// and parentheses, without eval. It returns the names used and fn(get), which works it out with get(name) as values.
export function parseExpr(src) {
  const toks = [], re = /\s*(?:(\d*\.?\d+(?:e[+-]?\d+)?)|"((?:[^"\\]|\\.)*)"|`([^`]*)`|([A-Za-z_][\w.]*)|([-+*/()]))\s*/iy;
  while (re.lastIndex < src.length) {
    const at = re.lastIndex, m = re.exec(src);
    if (!m) throw new Error(`Calculate field: can't read "${src.slice(at).trim()}"`);
    toks.push(m[1] != null ? { n: +m[1] } : m[2] != null ? { name: m[2].replace(/\\(.)/g, '$1') } : m[3] != null ? { name: m[3] } : m[4] ? { name: m[4] } : { op: m[5] });
  }
  let i = 0;
  const peek = () => toks[i]?.op, fail = what => { throw new Error(`Calculate field: ${what} in "${src}"`); };
  const atom = () => {
    const t = toks[i++];
    if (!t) fail('it ends too soon');
    if (t.op === '-') {
      const a = atom();
      return g => -a(g);
    }
    if (t.op === '+') return atom();
    if (t.op === '(') {
      const e = sum();
      if (toks[i++]?.op !== ')') fail('a ( has no )');
      return e;
    }
    if (t.n != null) return () => t.n;
    if (t.name != null) return g => g(t.name);
    fail(`an unexpected ${t.op}`);
  };
  const chain = (next, ops) => () => {
    let a = next();
    while (ops.includes(peek())) {
      const op = toks[i++].op, l = a, r = next();
      a = op === '+' ? g => l(g) + r(g) : op === '-' ? g => l(g) - r(g) : op === '*' ? g => l(g) * r(g) : g => l(g) / r(g);
    }
    return a;
  };
  const sum = chain(chain(atom, '*/'), '+-');
  const fn = sum();
  if (i < toks.length) fail(`an unexpected ${toks[i].op ?? toks[i].name ?? toks[i].n}`);
  return { fn, names: toks.filter(t => t.name != null).map(t => t.name) };
}

function calc(S, t) {
  const { fn, names } = parseExpr(t.expr || '');
  const by = new Map(S.map(s => [s.name, new Map(s.points)]));
  for (const n of names) if (!by.has(n)) throw new Error(`Calculate field: no series is called "${n}"`);
  const times = [...new Set((names.length ? names : [...by.keys()]).flatMap(n => [...by.get(n).keys()]))].sort((a, b) => a - b);
  return { name: t.name || t.expr, labels: {}, points: times.map(ts => [ts, fn(n => by.get(n).get(ts) ?? NaN)]).filter(p => Number.isFinite(p[1])) };
}

function groupBy(S, t) {
  const groups = new Map();
  for (const s of S) {
    const k = s.labels?.[t.label] ?? '';
    groups.set(k, [...groups.get(k) || [], s]);
  }
  return [...groups].map(([k, list]) => {
    const at = new Map();
    for (const s of list) for (const [ts, v] of s.points) at.set(ts, [...at.get(ts) || [], v]);
    return { name: k || '(none)', labels: { [t.label]: k }, points: [...at].sort((a, b) => a[0] - b[0]).map(([ts, v]) => [ts, CALC[t.reduce || 'sum'](v)]) };
  });
}

const TRANSFORM = {
  reduce: (S, t) => S.map(s => ({ ...s, points: s.points.length ? [[s.points.at(-1)[0], reduce(s.points, t.reduce)]] : [] })),
  rename: (S, t) => t.from ? S.map(s => ({ ...s, name: s.name.replace(regex(t.from), t.to ?? '') })) : S,
  filter: (S, t) => t.match ? S.filter(s => regex(t.match).test(s.name) !== !!t.exclude) : S,
  calc: (S, t) => [...S, calc(S, t)],
  group: (S, t) => t.label ? groupBy(S, t) : S,
  sort: (S, t, o) => [...S].sort((a, b) => (t.by === 'value' ? (reduce(a.points, o.reduce) ?? -Infinity) - (reduce(b.points, o.reduce) ?? -Infinity)
    : a.name.localeCompare(b.name, undefined, { numeric: true })) * (t.desc ? -1 : 1)),
  limit: (S, t) => S.slice(0, Math.max(0, t.n ?? 10)),
};

// ask runs what the panel shows: a LogQL or TraceQL query, the service graph or a flame graph, with params (q, from, to,
// step and limit). traces.js reads the answers of the trace APIs; frame reads what this returns.
const METRICS = /\|\s*(rate|count_over_time|sum_over_time|avg_over_time|min_over_time|max_over_time|quantile_over_time|histogram_over_time)\s*\(/;
async function ask(o, params) {
  const w = { from: params.from, to: params.to }, list = (r, k) => Array.isArray(r) ? r : r?.[k] || [];
  if (o.viz === 'flame') return { kind: 'flame', tree: await api('/profiles/merge?' + new URLSearchParams({ type: o.profile || '', q: params.q || '{}', ...w })) };
  if (o.viz === 'servicegraph') return { kind: 'graph', graph: (await import('./traces.js')).graphOf(await api('/spans/servicegraph?' + new URLSearchParams(w))) };
  if (o.lang !== 'traceql') return api('/query?' + new URLSearchParams(params));
  if (METRICS.test(params.q)) return api('/spans/query?' + new URLSearchParams({ ...w, q: params.q, step: params.step }));
  const r = await api('/spans/search?' + new URLSearchParams({ ...w, q: params.q, limit: o.limit || 20 }));
  return { kind: 'traces', traces: list(r, 'traces').map((await import('./traces.js')).found) };
}

// frame is what an answer shows: { lines } for a log query, { traces }, { graph } or { tree } (a flame graph), else
// { series, joined } after the transformations.
export function frame(r, o, to = Date.now()) {
  if (r.error) throw new Error(r.error);
  if (r.kind === 'lines') return { lines: r.lines || [] };
  if (r.kind === 'traces' || r.kind === 'graph' || r.kind === 'flame') return { [r.kind === 'flame' ? 'tree' : r.kind]: r[r.kind === 'flame' ? 'tree' : r.kind] };
  if (r.kind === 'table') return { table: { columns: r.columns || [], rows: r.rows || [] } };
  const raw = r.kind === 'scalar' ? [{ labels: {}, points: [{ t: to * 1e6, v: r.value }] }] : r.series || [];
  const f = { series: raw.map(s => ({ labels: s.labels || {}, name: nameOf(s.labels || {}, o.name), points: (s.points || []).map(p => [p.t / 1e6, p.v]) })) };
  for (const t of o.transform || []) t.type === 'join' ? (f.joined = true) : (f.series = TRANSFORM[t.type](f.series, t, o));
  return f;
}

// byTime joins series into rows, one per moment: { t: Date, s0, s1, … }
const byTime = S => {
  const m = new Map();
  S.forEach((s, i) => {
    for (const [t, v] of s.points) {
      if (!m.has(t)) m.set(t, { t: new Date(t) });
      m.get(t)['s' + i] = v;
    }
  });
  return [...m.values()].sort((a, b) => a.t - b.t);
};

// thresholds from the lowest up, a base one first
const sortedTh = o => (o.thresholds || []).map(t => ({ ...t, value: t.value ?? -Infinity })).sort((a, b) => a.value - b.value);
const toneAt = (o, v) => v == null || !Number.isFinite(+v) ? undefined : sortedTh(o).findLast(t => v >= t.value)?.tone;
const mapped = (o, v) => v == null ? undefined : (o.mappings || []).find(m => given(m.value) ? String(m.value) === String(v)
  : (m.from == null || v >= m.from) && (m.to == null || v <= m.to));
// shown is how one value reads: a mapping's text and tone, else the number with its unit and its threshold's tone
const shown = (o, v, unit) => {
  const m = mapped(o, v);
  return m ? { text: m.text, tone: m.tone || toneAt(o, v), mapped: true } : { text: ui.format(v, { unit, digits: o.decimals }), tone: toneAt(o, v) };
};
// tint gives an element a CSS color as its tone (named tones have data-tone rules already)
const tint = (el, tone) => (tone && !TONES[tone] ? el.style.setProperty('--tone', tone) : tone && (el.dataset.tone = tone), el);
const toneCell = (o, v, unit) => {
  const d = shown(o, v, unit);
  return d.tone ? tint(h('span', { class: 'pn-tone' }, d.text), d.tone) : d.text;
};

// toStates makes each series' values states, for the state timeline and status history: a mapping's text, else the
// number, with the tones they show. legend is left out (every state is listed) unless thresholds color numbers: then
// it lists the mapped states seen and the thresholds' bands instead of every number.
export function toStates(S, o) {
  const tones = {}, mapped = new Map();
  let numbers = false;
  const rows = S.map(s => {
    const unit = overrideFor(o, s).unit ?? o.unit ?? '';
    return { label: s.name, points: s.points.map(([t, v]) => {
      const d = shown(o, v, unit);
      if (d.tone) tones[d.text] = d.tone;
      if (d.mapped) mapped.set(d.text, d.tone);
      else numbers = true;
      return { t, state: d.text };
    }) };
  });
  const th = sortedTh(o), f = v => ui.format(v, { unit: o.unit, digits: o.decimals });
  const legend = numbers && th.length ? [...[...mapped].map(([text, tone]) => [tone, text]),
    ...th.map(t => [t.tone, t.value > -Infinity ? '≥ ' + f(t.value) : th[1] ? '< ' + f(th[1].value) : 'Any value'])] : undefined;
  return { rows, tones, legend };
}

const stamp = (ms, day = true) => new Date(ms).toLocaleString([], { month: day ? 'short' : undefined, day: day ? 'numeric' : undefined, hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' });
// timeFmt labels a time chart's x axis. Data links read the label of the moment pointed at back, so it shows the time
// to the second when points are less than a minute apart.
const timeFmt = (span, step) => d => !(d instanceof Date) ? String(d) : span > 2 * 864e5
  ? d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + (step < 864e5 ? ' ' + d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }) : '')
  : d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: step < 60 ? '2-digit' : undefined, hourCycle: 'h23' });
const csvCell = v => /[",\n\r]/.test(v = v == null ? '' : String(v)) ? `"${v.replace(/"/g, '""')}"` : v;
const csv = (cols, rows) => [cols.map(c => csvCell(c.label)), ...rows.map(r => cols.map(c => csvCell(c.csv ? c.csv(r[c.key]) : r[c.key])))].map(l => l.join(',')).join('\n');
const failure = e => ui.alert(e.message || String(e), {
  tone: 'bad', title: { 400: 'The query has a mistake', 401: 'Log in to see this panel', 422: 'The query failed' }[e.status] || 'This panel failed',
});

addStyle(`
w-panel { position: relative; min-width: 0; }
w-panel.pn-fit { height: 100%; }
w-panel > .pn-view { min-width: 0; height: 100%; }
w-panel.pn-wait > .pn-view { opacity: 0.6; transition: opacity 0.2s 0.3s; }
w-panel > .pn-more { position: absolute; z-index: 2; top: 0; right: 0; opacity: 0.45; }
@media (hover: hover) { w-panel > .pn-more { opacity: 0; } }
w-panel:hover > .pn-more, w-panel > .pn-more:focus-visible, w-panel > .pn-more[aria-expanded=true] { opacity: 1; }
w-panel.pn-text > .pn-more { display: none; }
w-panel > .pn-anchor { position: absolute; top: 0; left: 0; width: 1px; height: 1px; padding: 0; border: 0; opacity: 0; pointer-events: none; }
w-panel.pn-links svg.plot, w-panel.pn-links .track [data-r] { cursor: pointer; }
.pn-center { display: grid; place-items: center; height: 100%; min-height: 60px; }
.pn-stats { display: grid; gap: 8px; height: 100%; grid-template-columns: repeat(auto-fit, minmax(120px, 1fr)); grid-auto-rows: minmax(70px, 1fr); }
.pn-tile { position: relative; container-type: size; display: grid; align-content: center; min-width: 0; overflow: hidden; padding: 4px 6px; border-radius: var(--radius-control); }
.pn-tile .ui-stat { position: relative; z-index: 1; }
.pn-tile .ui-stat .v b { font-size: clamp(18px, min(34cqh, 22cqw), 96px); }
.pn-tile .ui-stat .v small { font-size: clamp(12px, 12cqh, 28px); }
@media (max-width: 700px) { .pn-stats { grid-auto-rows: 110px; } }
.pn-tile .ui-sparkline { position: absolute; inset: auto 0 0; opacity: 0.55; pointer-events: none; }
.pn-gauges { display: grid; grid-template-columns: repeat(var(--cols), minmax(0, 1fr)); place-items: center; align-content: safe center; gap: 8px; height: 100%; }
.pn-bars { display: grid; gap: 12px; align-content: safe center; height: 100%; overflow: auto; }
.pn-link { cursor: pointer; border-radius: var(--radius-control); }
.pn-link:hover { background: var(--accent-soft); }
.pn-link:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.pn-tone { color: var(--tone); font-weight: 600; }
.pn-ed { display: grid; gap: 12px; min-width: 0; width: min(720px, 80vw); }
.pn-ed textarea { font: 13px/1.5 var(--mono); }
dialog.modal:has(.pn-ed) { width: min(48rem, calc(100% - 2rem)); } /* room for the editor, which is wider than a dialog */
.pn-ed .pn-q { display: flex; flex-wrap: wrap; gap: 8px; align-items: end; }
.pn-ed .pn-q > .ui-field { flex: 1 1 120px; }
.pn-vizzes { display: grid; grid-template-columns: repeat(auto-fill, minmax(86px, 1fr)); gap: 6px; border: 0; margin: 0; padding: 0; }
.pn-viz { position: relative; display: grid; justify-items: center; gap: 4px; padding: 8px 4px 6px; border: 1px solid var(--line); border-radius: var(--radius-control); cursor: pointer; font-size: 12px; color: var(--muted); }
.pn-viz:has(:checked) { border-color: var(--accent); background: var(--accent-soft); color: var(--text); }
.pn-viz:has(:focus-visible) { outline: 2px solid var(--accent); outline-offset: 2px; }
.pn-viz input { position: absolute; opacity: 0; pointer-events: none; }
.pn-viz svg { width: 44px; height: 28px; fill: none; stroke: var(--accent); stroke-width: 2; stroke-linecap: round; stroke-linejoin: round; }
.pn-viz svg .f { fill: var(--accent); stroke: none; }
.card.pn-preview { height: 260px; border-style: solid !important; border-color: var(--line) !important; cursor: auto !important; touch-action: auto !important; user-select: auto !important; }
.pn-sec { border: 1px solid var(--line); border-radius: var(--radius-control); }
.pn-sec > summary { padding: 8px 12px; cursor: pointer; font-weight: 600; }
.pn-sec > div { display: grid; gap: 10px; padding: 2px 12px 12px; }
.pn-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(150px, 1fr)); gap: 10px; }
.pn-sec-list { display: grid; gap: 6px; }
.pn-row { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; }
.pn-row > * { flex: 1 1 120px; min-width: 0; }
.pn-row > button, .pn-row > .check { flex: none; }
`);

// ---- the panel

export default class QueryPanel extends HTMLElement {
  #o = {};
  #range = null; // { from, to } in ms, or null for the last hour
  #rangeAt = 0; // when it was set: a range that ended then follows the clock
  #vars = {};
  #last = null; // the last answer: { r or error, params, from, to, step, ms, at }
  #frame = null; // what it shows
  #seq = 0;
  #timer = 0;
  #stale = false;
  #queued = false;
  #key = '';
  #kept = null; // a chart, table or log viewer that new data can go into, while sig stays the same
  #sig = '';
  #fmt = String;
  #pick = () => [];
  #items = [];
  #view;
  #anchor;
  #ro;
  #raf = 0;

  // app.js reads these on the prototype too, looking for a method to call: there they're undefined, not an error
  get options() { return #o in this ? both(this.#o, o => (this.options = o)) : undefined; }
  set options(o) { this.#change(() => (this.#o = clean(o))); }
  get range() { return #o in this ? both(this.#range || {}, r => (this.range = r)) : undefined; }
  set range(r) {
    this.#change(() => {
      this.#range = r && Number.isFinite(+r.from) && Number.isFinite(+r.to) && +r.from < +r.to ? { from: +r.from, to: +r.to } : null;
      this.#rangeAt = Date.now();
    });
  }
  get vars() { return #o in this ? both(this.#vars, v => (this.vars = v)) : undefined; }
  set vars(v) { this.#change(() => (this.#vars = v && typeof v === 'object' ? { ...v } : {})); }

  // changes that come together (options, range and variables) make one update
  #change(f) {
    f();
    if (this.#queued || !this.isConnected) return;
    this.#queued = true;
    queueMicrotask(() => {
      this.#queued = false;
      this.#update(true);
    });
  }
  // update runs the query again if what it asks changed, else only draws again
  #update(wait) {
    const o = this.#o, key = JSON.stringify([fill(o.query || '', this.#vars), this.#range, this.#rangeAt, o.step, o.limit, o.viz === 'status', o.lang, o.profile,
      o.viz === 'flame' || o.viz === 'servicegraph' ? o.viz : '']);
    if (key !== this.#key || !this.#last) this.load(wait);
    else this.draw();
    this.#key = key;
  }

  connectedCallback() {
    if (!this.#view) {
      this.#view = h('div', { class: 'pn-view' });
      const more = ui.menu('', () => this.#menu(), { title: 'Panel menu', small: true, kind: 'ghost' });
      more.classList.add('pn-more');
      this.#anchor = ui.menu('', () => this.#items, { title: 'Data links' });
      this.#anchor.classList.add('pn-anchor');
      this.#anchor.tabIndex = -1;
      this.append(this.#view, more, this.#anchor);
    }
    document.addEventListener('visibilitychange', this.#visible);
    (this.#ro = new ResizeObserver(() => this.resize())).observe(this.parentElement || this);
    this.#key = '';
    this.#update(false);
  }
  disconnectedCallback() {
    clearTimeout(this.#timer);
    this.#seq++; // drop an answer still on its way
    this.#ro?.disconnect();
    document.removeEventListener('visibilitychange', this.#visible);
  }
  resize(size) {
    if (size) this.size = size;
    cancelAnimationFrame(this.#raf);
    this.#raf = requestAnimationFrame(() => this.#o.viz === 'gauge' && this.draw()); // the rest follow their card by CSS
  }
  #visible = () => {
    if (document.hidden || !this.#stale) return;
    this.#stale = false;
    this.load();
  };
  #box() { // on phones cards grow with their content, so only the width counts
    const b = this.parentElement, width = b?.clientWidth || this.size?.width || 300;
    return { width, height: matchMedia('(max-width: 700px)').matches ? null : b?.clientHeight || this.size?.height || 200 };
  }

  // window is the time range to ask for: the dashboard's, moved on to now if it ended when it was set
  #window() {
    const r = this.#range, now = Date.now();
    if (!r) return { from: now - 36e5, to: now };
    const shift = this.#rangeAt - r.to < 6e4 ? Math.max(0, now - this.#rangeAt) : 0;
    return { from: r.from + shift, to: r.to + shift };
  }

  // load runs the query; wait dims what's shown until the answer comes. It runs again every step, at least every
  // 10 seconds, while the page is in sight.
  async load(wait) {
    clearTimeout(this.#timer);
    const o = this.#o, q = fill(o.query || '', this.#vars).trim(), n = ++this.#seq;
    if (o.viz === 'text') {
      this.#last = this.#frame = null;
      return this.draw();
    }
    if (o.viz === 'flame' && !o.profile) {
      this.#last = this.#frame = null;
      return this.#show(ui.empty('No profile type yet: pick one with Edit'), true);
    }
    if (!q && !NO_QUERY[o.viz] && o.viz !== 'flame') {
      this.#last = this.#frame = null;
      return this.#show(ui.empty('No query yet: write one with Edit'), true);
    }
    const { from, to } = this.#window();
    const px = o.viz === 'status' ? 16 : 4; // pixels a point: status history cells need room
    const step = o.step || Math.max(1, Math.ceil((to - from) / 1000 / Math.max(20, Math.min(250, this.#box().width / px))));
    // from on a whole step, so a moving range ("last 6 hours") hits the server's cache of past intervals
    const params = { q, from: String(Math.floor(from / 1000 / step) * step), to: (to / 1000).toFixed(3), step, limit: o.limit || 100 };
    // the dashboard's annotations, for the vizzes #chart draws over time; a guest may not read them, which shows none
    const overTime = ['timeseries', 'bars'].includes(o.viz || 'timeseries') && o.by !== 'series';
    const notes = overTime && o.annotations !== 'off' && this.dashboard ? ui.annotations(from, to, { dashboard: this.dashboard }).catch(() => null) : null;
    if (!this.#last) this.#show(h('div', { class: 'pn-center' }, ui.spinner('Running the query')), true);
    this.classList.toggle('pn-wait', !!wait);
    const t0 = performance.now();
    let res;
    try {
      // to a data source, times in whole steps so screens showing the same panel share answers
      res = { r: o.source
        ? await api(`/feeds/${o.source}/actions/query`, { method: 'POST', body: { args: { q,
          from: String(Math.floor(from / 1000 / step) * step), to: String(Math.ceil(to / 1000 / step) * step), step: String(step) } } })
        : await ask(o, params) };
    } catch (error) {
      res = { error };
    }
    res.notes = await notes; // before the check below, so a newer load's answer isn't overwritten
    if (n !== this.#seq) return;
    this.classList.remove('pn-wait');
    this.#last = { ...res, params, from, to, step, ms: Math.round(performance.now() - t0), at: new Date() };
    this.draw();
    this.#timer = setTimeout(() => document.hidden ? (this.#stale = true) : this.load(), Math.max(10, step) * 1000);
  }

  // show puts el in the panel; fit makes the panel as tall as its card, for elements that center themselves
  #show(el, fit) {
    if (el !== this.#kept) this.#kept = null;
    if (this.#view.firstChild !== el || this.#view.childNodes.length > 1) this.#view.replaceChildren(el);
    this.classList.toggle('pn-fit', !!fit);
  }
  // keep reuses the element shown last when sig is the same, so a refresh keeps the legend, sorting and scrolling
  #keep(sig, make, update) {
    if (sig === this.#sig && this.#kept) return update(this.#kept), this.#kept;
    this.#sig = sig;
    return (this.#kept = make());
  }

  draw() {
    const L = this.#last, o = this.#o;
    if (!this.#view) return;
    this.classList.toggle('pn-text', o.viz === 'text');
    if (o.viz === 'text') return this.#show(this.#text(), !o.text);
    if (!L) return;
    this.classList.toggle('pn-links', !!o.links);
    if (L.error) return this.#show(failure(L.error), true);
    let f;
    try {
      f = this.#frame = frame(L.r, o, L.to);
    } catch (e) {
      this.#frame = null;
      return this.#show(failure(e), true);
    }
    const viz = o.viz || 'timeseries';
    if (f.lines) {
      if (!f.lines.length) return this.#show(h('div', { class: 'pn-center' }, ui.empty('No log lines in this time range')), true);
      return this.#show(viz === 'table' ? this.#linesTable(f.lines) : this.#logs(f.lines));
    }
    if (f.table) return this.#show(f.table.rows.length ? this.#dataTable(f.table) : h('div', { class: 'pn-center' }, ui.empty('No rows')), !f.table.rows.length);
    if (f.traces) return this.#show(f.traces.length ? this.#traces(f.traces) : h('div', { class: 'pn-center' }, ui.empty('No traces match in this time range')), !f.traces.length);
    if (f.graph) return this.#show(f.graph.nodes.length ? this.#keep('graph' + JSON.stringify(o), () => ui.network(f.graph, { height: 'fill', label: 'Service graph' }), g => g.set(f.graph))
      : h('div', { class: 'pn-center' }, ui.empty('No calls between services in this time range')), true);
    if (f.tree) return f.tree.total || f.tree.total2 ? this.#show(this.#keep('flame' + JSON.stringify(o), () => ui.flame(f.tree, { height: 'fill', label: o.profile }), fl => fl.set(f.tree)))
      : this.#show(h('div', { class: 'pn-center' }, ui.empty('No profiles in this time range')), true);
    if (viz === 'traces') return this.#show(failure(new Error('The Traces visualization shows a TraceQL search: set the language to TraceQL, and leave out the metrics function')), true);
    const S = f.series.filter(s => s.points.length && !overrideFor(o, s).hide);
    if (!S.length) return this.#show(h('div', { class: 'pn-center' }, ui.empty(f.series.some(s => s.points.length) ? 'Every series is hidden by an override' : 'No data in this time range')), true);
    if (viz === 'stat') return this.#show(this.#stats(S), true);
    if (viz === 'gauge') return this.#show(this.#gauges(S), true);
    if (viz === 'bargauge') return this.#show(this.#bars(S), true);
    if (viz === 'table') return this.#show(this.#seriesTable(S, f.joined));
    if (viz === 'timeline') return this.#show(this.#timeline(S));
    if (viz === 'status') return this.#show(this.#status(S));
    if (viz === 'histogram') return this.#show(this.#histogram(S));
    this.#show(this.#chart(S, viz));
  }

  // ---- visualizations

  #chart(S, viz) {
    const o = this.#o, L = this.#last, th = sortedTh(o), byName = viz === 'pie' || viz === 'bars' && o.by === 'series';
    const base = {
      unit: o.unit || '', digits: o.decimals, min: o.min, max: o.max, height: 'fill', label: viz === 'pie' ? undefined : o.query, xFormat: v => this.#fmt(v), // a donut writes its label in the middle
      legend: { none: false, list: true, table: 'table' }[o.legend], stats: o.legend === 'table' ? ['last', 'mean', 'max'] : undefined,
      zones: th.length && viz !== 'heatmap' && viz !== 'pie' ? th.map((t, i) => ({ from: t.value, to: th[i + 1]?.value ?? Infinity, tone: t.tone })) : undefined,
    };
    let rows, opts;
    if (byName) { // one value per series: a bar or a slice each
      rows = S.map(s => ({ name: s.name, value: reduce(s.points, o.reduce) }));
      opts = { ...base, x: 'name', series: [{ key: 'value', label: CALCS[o.reduce || 'last'] }], type: viz === 'bars' ? 'bar' : o.style === 'donut' ? 'donut' : 'pie',
        values: viz === 'pie' || undefined, color: viz === 'bars' && th.length ? 'value' : undefined, stacked: undefined };
      this.#fmt = String;
      this.#pick = title => {
        const i = rows.findIndex(r => r.name === title);
        return i < 0 ? [] : [{ s: S[i], v: rows[i].value, t: S[i].points.at(-1)[0] }];
      };
    } else {
      rows = byTime(S);
      const series = S.map((s, i) => {
        const ov = overrideFor(o, s);
        return { key: 's' + i, label: s.name, tone: ov.color || undefined, unit: ov.unit || undefined, axis: ov.axis || undefined };
      });
      const right = series.find(s => s.axis);
      opts = { ...base, x: 't', series, type: viz === 'heatmap' ? 'heatmap' : viz === 'bars' ? 'bar' : o.style === 'area' ? 'area' : 'line',
        stacked: viz !== 'heatmap' && o.stacked || undefined, right: right && { unit: right.unit ?? o.unit ?? '' } };
      this.#fmt = timeFmt(L.to - L.from, L.step);
      this.#pick = (title, names) => { // the moment by its label, the series by the names in the readout
        const r = rows.find(x => this.#fmt(x.t) === title);
        return !r ? [] : series.flatMap((sp, i) => names.some(n => n === sp.label || n.startsWith(sp.label + ' ')) && r[sp.key] != null ? [{ s: S[i], v: r[sp.key], t: +r.t }] : []);
      };
    }
    const c = this.#keep('chart' + JSON.stringify(opts) + JSON.stringify(o), () => this.#chartLinks(ui.chart(rows, opts)), c => c.set(rows));
    if (!byName && viz !== 'heatmap') c.setAnnotations(L.notes || []);
    return c;
  }

  // chartLinks opens the data links for what a click (or Enter) on a chart points at: the moment and series in its readout
  #chartLinks(chart) {
    const open = e => {
      const tip = chart.querySelector('.ui-tip');
      if (!this.#o.links || !tip || tip.hidden) return;
      const targets = this.#pick(tip.querySelector('small')?.textContent ?? '', [...tip.querySelectorAll(':scope > div > span')].map(s => s.textContent));
      const b = this.getBoundingClientRect(), r = tip.getBoundingClientRect();
      if (targets.length) this.#openLinks((e.clientX ?? r.left) - b.left, (e.clientY ?? r.top) - b.top, targets);
    };
    chart.querySelector('svg.plot')?.addEventListener('click', open);
    chart.querySelector('.box')?.addEventListener('keydown', e => e.key === 'Enter' && (e.preventDefault(), open({}))); // else its keypress picks the menu's first link
    return chart;
  }

  #stats(S) {
    const o = this.#o;
    return h('div', { class: 'pn-stats' }, S.map(s => {
      const ov = overrideFor(o, s), unit = ov.unit ?? o.unit ?? '', v = reduce(s.points, o.reduce), d = shown(o, v, unit), tone = d.tone || ov.color;
      const vals = s.points.map(p => p[1]);
      const st = ui.stat(d.mapped ? d.text : v, { label: S.length > 1 ? s.name : null, unit: d.mapped ? '' : unit, digits: o.decimals, tone });
      return this.#linkable(tint(h('div', { class: 'pn-tile' }, st, vals.length > 1 && ui.sparkline(vals, { tone, keep: vals.length, height: 36 })), tone), s, v);
    }));
  }

  #gauges(S) {
    const o = this.#o, n = S.length, { width: W, height: H } = this.#box(), vals = S.map(s => reduce(s.points, o.reduce));
    const cols = Math.max(1, Math.min(n, H ? Math.round(Math.sqrt(n * W / Math.max(1, H))) : Math.floor(W / 150))), rows = Math.ceil(n / cols);
    const size = Math.round(Math.max(60, Math.min(W / cols - 8, H ? H / rows - 8 : 220, 400)));
    const top = Math.max(0, ...vals.filter(Number.isFinite)), min = o.min ?? 0, max = o.max ?? (top <= 100 ? 100 : top);
    const th = sortedTh(o), zones = th.length ? th.map((t, i) => ({ to: th[i + 1]?.value, tone: t.tone })) : undefined;
    return h('div', { class: 'pn-gauges', style: `--cols: ${cols}` }, S.map((s, i) => {
      const ov = overrideFor(o, s), unit = ov.unit ?? o.unit ?? '', d = shown(o, vals[i], unit), tone = d.tone || ov.color;
      const g = ui.gauge(vals[i], { min, max, label: n > 1 ? s.name : undefined, unit, digits: o.decimals, tone, zones, size });
      if (d.mapped) g.querySelector('.in b').textContent = d.text;
      return this.#linkable(tint(g, tone), s, vals[i]);
    }));
  }

  #bars(S) {
    const o = this.#o, vals = S.map(s => reduce(s.points, o.reduce));
    const top = Math.max(0, ...vals.filter(Number.isFinite)), min = o.min ?? 0, max = o.max ?? (top <= 100 ? 100 : top);
    return h('div', { class: 'pn-bars' }, S.map((s, i) => {
      const ov = overrideFor(o, s), unit = ov.unit ?? o.unit ?? '', d = shown(o, vals[i], unit), tone = d.tone || ov.color;
      const b = ui.bar(vals[i], { min, max, label: s.name, unit, digits: o.decimals, tone, detail: d.mapped ? d.text : undefined });
      return this.#linkable(tint(b, tone), s, vals[i]);
    }));
  }

  #timeline(S) {
    const L = this.#last, { rows, tones, legend } = toStates(S, this.#o);
    this.#pick = band => this.#at(S[band.dataset.r], +band.dataset.t); // a band starts at its first point
    return this.#lanes('timeline', ui.stateTimeline, rows, tones, { legend, start: L.from, end: L.to });
  }

  #status(S) { // a cell per step, a row per series
    const { rows, tones, legend } = toStates(S, this.#o), times = [...new Set(rows.flatMap(r => r.points.map(p => p.t)))].sort((a, b) => a - b);
    const data = rows.map(r => {
      const at = new Map(r.points.map(p => [p.t, p.state]));
      return { label: r.label, values: times.map(t => at.get(t) ?? null) };
    });
    this.#pick = cell => this.#at(S[cell.dataset.r], times[cell.dataset.i]);
    return this.#lanes('status', ui.statusHistory, data, tones, { legend, buckets: times });
  }

  // lanes shows a state timeline or status history. Both read their options again on set(), so a refresh changes the
  // kept one's options in place (its states object too, which it keeps colors by) and the time range moves on.
  #lanes(kind, make, rows, tones, more) {
    const o = this.#o, opts = { states: tones, ...more, height: 'fill', label: o.query };
    return this.#keep(kind + JSON.stringify(o), () => this.#cellLinks(Object.assign(make(rows, opts), { opts }), '.on'), el => {
      Object.assign(el.opts.states, tones);
      Object.assign(el.opts, more);
      el.set(rows);
    });
  }

  #histogram(S) { // every value of every series; warn and bad from the thresholds of those tones
    const o = this.#o, th = sortedTh(o), at = tone => th.find(t => t.tone === tone && t.value > -Infinity)?.value;
    const values = S.flatMap(s => s.points.map(p => p[1]));
    const opts = { unit: o.unit || '', digits: o.decimals, min: o.min, max: o.max, buckets: o.buckets, marks: o.marks, warn: at('warn'), bad: at('bad'),
      tone: th[0]?.value === -Infinity ? th[0].tone : undefined, height: 'fill', label: o.query };
    // a bar is no one moment, and of every series: the series only when there's one
    this.#pick = bar => [{ s: S.length === 1 ? S[0] : undefined, v: +bar.dataset.n, b: { from: +bar.dataset.from, to: +bar.dataset.to } }];
    return this.#keep('histogram' + JSON.stringify(o), () => this.#cellLinks(ui.histogram(values, opts), '.wash'), el => el.set(values));
  }

  #text() {
    const t = fill(this.#o.text || '', this.#vars);
    if (!t.trim()) return h('div', { class: 'pn-center' }, ui.empty('No text yet: write some with Edit'));
    return this.#keep('text', () => ui.markdown(t), m => m.set(t));
  }

  #seriesTable(S, joined) {
    const o = this.#o, links = o.links && { key: '_x', label: '', align: 'left', format: (x, r) => this.#linksButton(r._targets) };
    const unitOf = s => overrideFor(o, s).unit ?? o.unit ?? '';
    let cols, rows;
    if (joined) { // a row per moment, a column per series
      cols = [{ key: 't', label: 'Time', align: 'left', format: v => stamp(v, this.#long()) }, ...S.map((s, i) => ({ key: 's' + i, label: s.name, format: v => toneCell(o, v, unitOf(s)) }))];
      rows = byTime(S).reverse().map(r => ({ ...r, t: +r.t, _targets: S.map((s, i) => ({ s, v: r['s' + i], t: +r.t })).filter(x => x.v != null) }));
    } else { // a row per series, a column per calculation
      const calcs = o.reduce ? [o.reduce] : S.every(s => s.points.length === 1) ? ['last'] : ['last', 'mean', 'max', 'min'];
      cols = [{ key: 'name', label: 'Series', align: 'left' }, ...calcs.map(c => ({ key: c, label: calcs.length === 1 ? 'Value' : CALCS[c], format: (v, r) => toneCell(o, v, unitOf(r._s)) }))];
      rows = S.map(s => ({ name: s.name, _s: s, ...Object.fromEntries(calcs.map(c => [c, reduce(s.points, c)])) }))
        .map(r => ({ ...r, _targets: [{ s: r._s, v: r[calcs[0]], t: r._s.points.at(-1)[0] }] }));
    }
    if (links) cols.push(links);
    return this.#keep('table' + JSON.stringify(cols.map(c => c.label)) + JSON.stringify(o), () => ui.table(cols, rows, { sort: true }), t => t.set(rows));
  }

  #linesTable(lines) {
    const o = this.#o, rows = lines.map(l => ({ t: l.ts / 1e6, line: l.line, labels: labelText(l.labels),
      _targets: [{ s: { name: labelText(l.labels), labels: l.labels }, v: l.line, t: l.ts / 1e6 }] }));
    const cols = [{ key: 't', label: 'Time', align: 'left', format: v => stamp(v, this.#long()) },
      { key: 'line', label: 'Line', align: 'left', format: (v, r) => h('span', { title: r.labels, class: 'pn-line' }, v) }];
    if (o.links) cols.push({ key: '_x', label: '', align: 'left', format: (x, r) => this.#linksButton(r._targets) });
    return this.#keep('lines' + JSON.stringify(o), () => ui.table(cols, rows, { sort: true }), t => t.set(rows));
  }

  // dataTable shows a data source's rows as they came
  #dataTable({ columns, rows }) {
    const cols = columns.map((c, i) => ({ key: 'c' + i, label: String(c), align: 'left' }));
    const data = rows.map(r => Object.fromEntries((Array.isArray(r) ? r : []).map((v, i) => ['c' + i, v])));
    return this.#keep('data' + JSON.stringify(columns), () => ui.table(cols, data, { sort: true }), t => t.set(data));
  }

  // traces lists a TraceQL search's traces, each linked to its view in Explore
  #traces(list) {
    const L = this.#last, url = t => '/explore?' + new URLSearchParams({ kind: 'traces', trace: t.id, from: Math.floor(t.start / 1e6) - 6e4, to: Math.ceil((t.start + t.dur) / 1e6) + 6e4 });
    const rows = list.map(t => ({ ...t, root: `${t.service}: ${t.name || '(no root span)'}`, ms: t.start / 1e6, nsvc: t.services.join(', ') }));
    const cols = [{ key: 'root', label: 'Trace', align: 'left', href: url }, { key: 'nsvc', label: 'Services', align: 'left' },
      { key: 'ms', label: 'Start', align: 'left', format: v => stamp(v, L.to - L.from > 864e5) }, { key: 'dur', label: 'Duration', format: v => ui.duration(v) },
      { key: 'count', label: 'Spans' }, { key: 'errors', label: 'Errors', format: v => v ? ui.badge(String(v), 'bad') : '0' }];
    return this.#keep('traces' + JSON.stringify(this.#o), () => ui.table(cols, rows, { sort: true }), t => t.set(rows));
  }

  #long() { // the range is longer than a day, so times need their date
    return this.#last.to - this.#last.from > 864e5;
  }
  #logs(lines) {
    const list = lines.slice().reverse().map(l => ({ time: l.ts / 1e6, level: l.labels?.level, source: l.labels?.feed, text: l.line }));
    const opts = { height: 'fill', label: this.#o.query, time: this.#long() ? 'datetime' : undefined };
    return this.#keep('logs' + JSON.stringify(opts), () => ui.logs(list, opts), v => v.set(list));
  }

  // ---- data links

  #linkItems(targets) {
    const L = this.#o.links || [], item = (l, t) => ({ label: l.title || l.url, icon: 'external', onclick: () => this.#follow(l.url, t) });
    return targets.length === 1 ? L.map(l => item(l, targets[0])) : targets.map(t => ({ label: t.s.name, items: L.map(l => item(l, t)) }));
  }
  #openLinks(x, y, targets) {
    this.#items = this.#linkItems(targets);
    Object.assign(this.#anchor.style, { left: x + 'px', top: y + 'px' });
    this.#anchor.click();
  }
  #linksButton(targets) {
    return ui.menu('', () => this.#linkItems(targets), { title: 'Data links', small: true, icon: 'external', kind: 'ghost' });
  }
  // openAt opens the links menu by the pointer, or for the keyboard by the middle of el
  #openAt(e, el, targets) {
    const b = this.getBoundingClientRect(), r = el.getBoundingClientRect();
    this.#openLinks((e.clientX || r.left + r.width / 2) - b.left, (e.clientY || r.top + r.height / 2) - b.top, targets);
  }
  // at is the target of series s at time t, if it has a point then
  #at(s, t) {
    const p = s?.points.find(p => p[0] === t);
    return p ? [{ s, v: p[1], t }] : [];
  }
  // cellLinks opens the links of what a state timeline, status history or histogram highlights (sel) on a click, or on
  // Enter once the arrow keys picked it; this.#pick reads its target from it, with the data shown now
  #cellLinks(el, sel) {
    const box = el.querySelector('.box'), open = e => {
      const cell = this.#o.links && box.querySelector(sel), targets = cell ? this.#pick(cell) : [];
      if (targets.length) this.#openAt(e, cell, targets);
    };
    box.addEventListener('click', open);
    box.addEventListener('keydown', e => e.key === 'Enter' && e.target === box && (e.preventDefault(), open({})));
    return el;
  }
  // linkable makes a stat, gauge or bar open its series' links when clicked
  #linkable(el, s, v) {
    if (!this.#o.links) return el;
    const open = e => this.#openAt(e, el, [{ s, v, t: s.points.at(-1)?.[0] }]);
    Object.assign(el, { tabIndex: 0, title: `Links for ${s.name}` });
    el.classList.add('pn-link');
    el.setAttribute('role', 'button');
    el.addEventListener('click', open);
    el.addEventListener('keydown', e => (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), open({})));
    return el;
  }
  // follow opens a data link with its placeholders filled in: only links in UniDash (/…) or on the web (http, https)
  #follow(url, t) {
    const L = this.#last || {}, enc = encodeURIComponent;
    const vals = { '__series.name': t.s?.name, __value: t.v, '__value.time': t.t != null ? Math.round(t.t) : null, __from: Math.round(L.from), __to: Math.round(L.to),
      '__bucket.from': t.b?.from, '__bucket.to': t.b?.to };
    url = fill(url.replace(/\$\{(__[\w.]+)\}/g, (m, k) => {
      const v = k.startsWith('__series.labels.') ? t.s?.labels?.[k.slice(16)] : k.startsWith('__vars.') ? this.#vars[k.slice(7)] : vals[k];
      return v == null ? '' : enc(String(v));
    }), this.#vars, enc);
    if (!/^(https?:\/\/|\/(?!\/))/i.test(url)) return toast('A data link must start with /, http:// or https://', true);
    if (/^https?:/i.test(url) && new URL(url).origin !== location.origin) window.open(url, '_blank', 'noopener');
    else location.assign(url);
  }

  // ---- the ⋯ menu: inspect, the query, Explore

  #menu() {
    const L = this.#last;
    return [
      { label: 'Inspect data', icon: 'grid', disabled: !(this.#frame?.lines || this.#frame?.series || this.#frame?.traces), onclick: () => this.#inspect() },
      { label: 'Query', icon: 'info', disabled: !L, onclick: () => this.#queryInfo() },
      { label: 'Open in Explore', icon: 'search', disabled: !L, onclick: () => location.assign('/explore?' + new URLSearchParams(this.#explore(L))) },
      '-',
      { label: 'Refresh', icon: 'refresh', onclick: () => this.load(true) },
    ];
  }

  // explore is where Open in Explore goes: logs, traces (the service graph too) or profiles
  #explore(L) {
    const o = this.#o;
    if (o.viz === 'flame') return { kind: 'profiles', type: o.profile, q: L.params.q || '{}' };
    if (o.viz === 'servicegraph') return { kind: 'traces', tab: 'graph' };
    if (o.lang === 'traceql') return { kind: 'traces', q: L.params.q };
    return { q: L.params.q, from: Math.round(L.from), to: Math.round(L.to) };
  }

  // data is what the panel shows as columns and rows, for Inspect and its CSV
  #data() {
    const f = this.#frame, o = this.#o;
    const time = { key: 't', label: 'Time', align: 'left', format: v => stamp(v), csv: v => new Date(v).toISOString() };
    if (f.traces) return { cols: [time, { key: 'id', label: 'Trace id', align: 'left' }, { key: 'root', label: 'Root span', align: 'left' },
      { key: 'dur', label: 'Duration (ns)' }, { key: 'count', label: 'Spans' }, { key: 'errors', label: 'Errors' }],
    rows: f.traces.map(t => ({ t: t.start / 1e6, id: t.id, root: `${t.service}: ${t.name}`, dur: t.dur, count: t.count, errors: t.errors })) };
    if (f.lines) return { cols: [time, { key: 'labels', label: 'Labels', align: 'left' }, { key: 'line', label: 'Line', align: 'left' }],
      rows: f.lines.map(l => ({ t: l.ts / 1e6, labels: labelText(l.labels), line: l.line })) };
    return { cols: [time, ...f.series.map((s, i) => ({ key: 's' + i, label: s.name, unit: overrideFor(o, s).unit ?? o.unit, digits: o.decimals }))],
      rows: byTime(f.series).reverse().map(r => ({ ...r, t: +r.t })) };
  }
  #inspect() {
    const { cols, rows } = this.#data(), few = rows.slice(0, 1000);
    ui.expand('Data', ui.col(
      ui.text(rows.length > few.length ? `The newest ${few.length.toLocaleString()} of ${rows.length.toLocaleString()} rows: the CSV file has them all.`
        : `${rows.length.toLocaleString()} rows, after the panel's transformations.`, { muted: true }),
      ui.table(cols, few, { sort: true, empty: 'No data' })),
    { tools: [ui.download('CSV', () => csv(cols, rows), { filename: 'panel-data.csv', type: 'text/csv', small: true })] });
  }
  #queryInfo() {
    const L = this.#last, st = L.r?.stats || {}, n = v => v == null ? '—' : v.toLocaleString();
    ui.expand('Query', ui.col(
      ui.output(L.params.q, { label: 'Query sent', height: 90, larger: false }),
      L.error && ui.alert(L.error.message, { tone: 'bad', title: 'Error' }),
      ui.keyValue({
        From: stamp(L.from), To: stamp(L.to), Step: L.params.step + ' s', 'Line limit': L.params.limit, Result: L.r?.kind ?? '—',
        'Streams read': n(st.streams), 'Lines read': n(st.lines), Matched: n(st.matched), 'Bytes read': st.bytes != null ? bytes(st.bytes) : '—',
        'Time on the server': st.ms != null ? st.ms + ' ms' : '—', 'Time with the network': L.ms + ' ms', 'Ran at': L.at.toLocaleTimeString(),
      })));
  }

  // ---- the editor, in the widget's Edit dialog. Its value is always valid options, however much is filled in.

  static editor(options) {
    const o = clean(typeof options === 'function' ? { ...options } : options);
    let ran = o.query || '';
    const preview = document.createElement('w-panel');
    const card = h('section', { class: 'card pn-preview', 'aria-label': 'Preview' }, h('div', { class: 'body' }, preview));
    const update = () => (preview.options = { ...clean(o), query: ran });
    const run = () => {
      ran = q.value;
      update();
    };
    const q = ui.textarea(o.query, v => (o.query = v), { label: 'Query', rows: 3, mono: true, live: true,
      placeholder: 'sum by (level) (count_over_time({module="logs"} [5m]))' });
    // sources: UniDash's own store, then the feeds whose module answers queries (prometheus, sql, influxdb, jsonapi)
    const pickSource = opts => ui.select(opts, o.source ?? '', v => (o.source = v, mode(), run()), { label: 'Source' });
    const source = h('span', { class: 'pn-source' }, pickSource([['', 'UniDash'], ...(o.source ? [[o.source, o.source]] : [])]));
    api('/feeds').then(feeds => {
      const ok = feeds.filter(f => !f.id.startsWith('*/') && f.manifest?.actions?.some(a => a.name === 'query' && a.returns === 'json'));
      const opts = [['', 'UniDash'], ...ok.map(f => [f.id, `${f.label} (${f.manifest.name || f.module})`])];
      if (o.source && !ok.some(f => f.id === o.source)) opts.push([o.source, o.source + ' (not found)']);
      source.replaceChildren(pickSource(opts));
    }, () => {});
    q.addEventListener('keydown', e => e.key === 'Enter' && (e.ctrlKey || e.metaKey) && (e.preventDefault(), run()));
    const lang = ui.segmented([['', 'LogQL'], ['traceql', 'TraceQL']], o.lang || '', v => (o.lang = v, run()), { label: 'Language' });
    // a flame graph's profile type, from the types the store has
    const profile = h('select', { 'aria-label': 'Profile type', onchange: () => (o.profile = profile.value, update()) },
      o.profile && h('option', { value: o.profile }, o.profile));
    api('/profiles/types?' + new URLSearchParams({ from: String(Math.floor(Date.now() / 1000) - 7 * 86400) })).then(r => { // types of the last week
      const ids = (Array.isArray(r) ? r : r?.types || []).map(t => typeof t === 'string' ? t : t?.id).filter(Boolean);
      if (o.profile && !ids.includes(o.profile)) ids.push(o.profile);
      profile.replaceChildren(...ids.map(id => h('option', { value: id }, id)));
      profile.value = o.profile || ids.find(id => id.startsWith('process_cpu')) || ids[0] || '';
    }, () => {});
    const name = 'pn' + Math.random().toString(36).slice(2);
    const pickViz = v => {
      o.viz = v;
      if (v === 'traces' && !o.source) lang.set(o.lang = 'traceql');
      if (v === 'flame' && !o.profile) o.profile = profile.value || undefined;
      mode();
      run();
    };
    const vizzes = h('fieldset', { class: 'pn-vizzes', 'aria-label': 'Visualization' }, Object.entries(VIZ).map(([v, label]) => h('label', { class: 'pn-viz' },
      h('input', { type: 'radio', name, value: v, checked: (o.viz || 'timeseries') === v, onchange: () => pickViz(v) }), thumb(v), h('span', {}, label))));
    const input = (k, label, extra) => ui.field(label, ui.input(o[k], v => (o[k] = v), { live: true, label, ...extra }));
    const pickOne = (k, label, choices) => ui.field(label, ui.select(Object.entries(choices), o[k] ?? '', v => (o[k] = v, update()), { label }));
    const text = ui.field(['Text', ui.tip('Markdown: headings, **bold**, lists, links, tables and code. $name and ${name} are the dashboard variables.')],
      ui.textarea(o.text, v => (o.text = v), { label: 'Text', rows: 8, live: true, placeholder: '## Notes\nThe backup runs at 02:00 on $host.' }));
    const sourceField = ui.field(['Source', ui.tip('Where the query runs: UniDash\'s own log store (LogQL logs, TraceQL traces), or a data-source module such as Prometheus, SQL or InfluxDB, in its own language.')], source);
    const langField = ui.field(['Language', ui.tip('LogQL for logs, TraceQL for traces. A TraceQL metrics query (ending in | rate() and the like) charts like LogQL; a search lists the traces found.')], lang);
    const profileField = ui.field('Profile type', profile);
    const forQuery = [ // what text and the service graph, which run no query, have no use for
      h('div', { class: 'pn-q' }, sourceField, langField, profileField),
      ui.field(['Query', ui.tip('LogQL or TraceQL, as in Explore: a log query shows lines, a metric query numbers over time, a TraceQL search traces. For a flame graph, the profiles\' labels, like {service_name="api"} ({} for all). A data source takes its own language. $name and ${name} are the dashboard variables. Ctrl+Enter runs it.')], q),
      h('div', { class: 'pn-q' },
        ui.button('Run', run, { icon: 'play', kind: 'primary' }),
        input('step', 'Step (seconds, empty: automatic)', { type: 'number', min: 1 }),
        input('limit', 'Limit (lines, or traces)', { type: 'number', min: 1, max: 5000, placeholder: '100' }))];
    const mode = () => {
      const v = o.viz, own = v === 'traces' || v === 'servicegraph' || v === 'flame'; // drawn their own way: no display options
      for (const x of forQuery) x.hidden = v === 'text' || v === 'servicegraph';
      for (const x of el.querySelectorAll(':scope > .pn-sec')) x.hidden = v === 'text' || own;
      text.hidden = v !== 'text';
      sourceField.hidden = v === 'flame';
      langField.hidden = !!o.source || v === 'flame';
      profileField.hidden = v !== 'flame';
    };
    const el = h('div', { class: 'pn-ed' },
      forQuery,
      text,
      vizzes,
      card,
      section('Display', h('div', { class: 'pn-grid' },
        input('unit', 'Unit', { placeholder: '%, ms, MB…' }),
        input('decimals', 'Decimals', { type: 'number', min: 0, max: 10 }),
        input('min', 'Min', { type: 'number' }),
        input('max', 'Max', { type: 'number' }),
        pickOne('reduce', 'One value per series', { '': 'Last', ...CALCS }),
        pickOne('legend', 'Legend', { '': 'Automatic', none: 'None', list: 'List', table: 'Table with stats' }),
        pickOne('style', 'Style', { '': 'Lines', area: 'Areas', donut: 'Donut (pie)' }),
        pickOne('stacked', 'Stacking', { '': 'Off', true: 'Stacked', percent: '100%' }),
        pickOne('by', 'Bars', { '': 'Over time', series: 'One per series' }),
        pickOne('annotations', 'Annotations', { '': 'Shown on time charts', off: 'Hidden' }),
        input('name', 'Series name', { placeholder: '{{level}} on {{host}}' }),
        input('buckets', 'Buckets (histogram)', { type: 'number', min: 1, max: 500, placeholder: 'Automatic' }),
        input('marks', 'Percentiles (histogram)', { placeholder: '50, 95, 99' }))),
      section('Thresholds', listEditor(o, 'thresholds', () => LISTS.thresholds, () => ({ tone: 'warn' }), update)),
      section('Value mappings', listEditor(o, 'mappings', () => LISTS.mappings, () => ({}), update)),
      section('Overrides', listEditor(o, 'overrides', () => LISTS.overrides, () => ({}), update)),
      section('Transformations', ui.text('Applied in order, top to bottom.', { muted: true }),
        listEditor(o, 'transform', x => [['type', 'Transformation', Object.fromEntries(Object.entries(STEPS).map(([k, [t]]) => [k, t]))], ...STEPS[x.type]?.[1] || []], () => ({ type: 'reduce' }), update)),
      section('Data links', ui.text('Opened from a menu on a click on a point, series, band, cell, bar or row. ${__series.name}, ${__series.labels.x}, ${__value}, ${__value.time}, ${__from}, ${__to} and ${__vars.x} are filled in, and on a histogram\'s bar ${__bucket.from} and ${__bucket.to}.', { muted: true }),
        listEditor(o, 'links', () => LISTS.links, () => ({}), update)));
    let later = 0;
    el.addEventListener('input', e => e.target !== q && !card.contains(e.target) && (clearTimeout(later), later = setTimeout(update, 500)));
    Object.defineProperty(el, 'value', { get: () => clean(o) });
    mode();
    update();
    return el;
  }
}

const section = (title, ...kids) => h('details', { class: 'pn-sec' }, h('summary', {}, title), h('div', {}, kids));

// listEditor edits o[key], a list of objects, as rows of fields(item); blank() is a new item. Rows move up and go.
function listEditor(o, key, fields, blank, changed) {
  const items = o[key] = Array.isArray(o[key]) ? o[key] : [], box = h('div', { class: 'pn-sec-list' });
  const redo = () => (draw(), changed());
  const control = (it, [k, label, kind]) => kind === 'check' ? ui.checkbox(label, it[k], v => (it[k] = v, changed()))
    : kind && typeof kind === 'object' ? ui.select(Object.entries(kind), it[k] ?? '', v => (it[k] = v, k === 'type' ? redo() : changed()), { label })
      : ui.input(it[k], v => (it[k] = v), { type: kind === 'number' ? 'number' : 'text', label, placeholder: label, live: true });
  const draw = () => box.replaceChildren(...items.map((it, i) => h('div', { class: 'pn-row' }, fields(it).map(f => control(it, f)),
    ui.button('', () => (items.splice(i - 1, 0, ...items.splice(i, 1)), redo()), { icon: 'arrow-up', small: true, title: 'Move up', disabled: !i }),
    ui.button('', () => (items.splice(i, 1), redo()), { icon: 'x', small: true, title: 'Remove' }))),
  h('div', {}, ui.button('Add', () => (items.push(blank()), redo()), { icon: 'plus', small: true, kind: 'soft' })));
  draw();
  return box;
}

// thumb is a small drawing of a visualization, for the picker
const THUMBS = {
  timeseries: '<path d="M2 23 11 14l7 5 9-12 8 6 7-5"/>',
  bars: '<path class="f" d="M3 14h6v12H3zM12 8h6v18h-6zM21 16h6v10h-6zM30 4h6v22h-6z"/>',
  stat: '<path d="M6 21V7l-3 3M12 9a4 4 0 0 1 8 0c0 4-8 7-8 12h8"/><path d="M24 24 30 18l5 3 7-8" opacity=".5"/>',
  gauge: '<path d="M8 25a15 15 0 1 1 28 0" opacity=".35"/><path d="M8 25a15 15 0 0 1 22-15"/>',
  bargauge: '<path d="M3 6h38M3 14h38M3 22h38" opacity=".25"/><path d="M3 6h30M3 14h18M3 22h26"/>',
  table: '<path d="M3 4h38v22H3zM3 11h38M3 18h38M16 4v22"/>',
  logs: '<path d="M3 6h5M11 6h28M3 13h5M11 13h20M3 20h5M11 20h30"/>',
  heatmap: [0.3, 0.8, 0.5, 1, 0.2, 0.6, 0.9, 0.4, 0.7, 0.3, 1, 0.5].map((a, i) => `<rect class="f" x="${3 + (i % 4) * 10}" y="${3 + Math.floor(i / 4) * 8}" width="8" height="6" rx="1" opacity="${a}"/>`).join(''),
  pie: '<circle cx="22" cy="14" r="11" opacity=".35"/><path class="f" d="M22 14V3a11 11 0 0 1 10 15z"/>',
  timeline: [[3, 4, 16, 1], [20, 4, 21, 0.35], [3, 12, 8, 0.35], [12, 12, 22, 1], [35, 12, 6, 0.6], [3, 20, 26, 1], [30, 20, 11, 0.6]]
    .map(([x, y, w, a]) => `<rect class="f" x="${x}" y="${y}" width="${w}" height="5" rx="1" opacity="${a}"/>`).join(''),
  status: Array.from({ length: 24 }, (x, i) => `<rect class="f" x="${3 + (i % 8) * 5}" y="${4 + Math.floor(i / 8) * 7}" width="4" height="5" rx="1" opacity="${[5, 14, 19].includes(i) ? 0.3 : 1}"/>`).join(''),
  histogram: [4, 10, 18, 22, 14, 8, 3].map((v, i) => `<rect class="f" x="${3 + i * 5.7}" y="${26 - v}" width="4.7" height="${v}"/>`).join(''),
  text: '<path d="M3 5h20" stroke-width="3"/><path d="M3 12h38M3 18h38M3 24h24" opacity=".6"/>',
  traces: '<path d="M3 5h10M3 12h8M3 19h12M3 26h6" opacity=".5"/><path class="f" d="M17 3h24v4H17zM20 10h14v4H20zM24 17h10v4H24zM30 24h6v4h-6z"/>',
  servicegraph: '<circle cx="7" cy="14" r="4"/><circle cx="37" cy="6" r="4"/><circle cx="37" cy="22" r="4"/><path d="M11 12.5 33 7M11 15.5l22 5"/>',
  flame: [[3, 22, 38, 1], [3, 16, 24, 0.8], [28, 16, 13, 0.6], [3, 10, 14, 0.6], [18, 10, 8, 1], [6, 4, 8, 0.8]]
    .map(([x, y, w, a]) => `<rect class="f" x="${x}" y="${y}" width="${w}" height="5" rx="1" opacity="${a}"/>`).join(''),
};
function thumb(v) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('viewBox', '0 0 44 28');
  s.setAttribute('aria-hidden', 'true');
  s.innerHTML = THUMBS[v];
  return s;
}

// ---- the dashboard list: a built-in widget (app.js offers it next to the query panel) showing GET /api/dashboards,
// starred ones first, with a star on each for whoever is logged in. Options: tag (only dashboards with it) and
// starred (only starred ones).

const listOptions = o => ({ ...typeof o?.tag === 'string' && o.tag.trim() && { tag: o.tag.trim() }, ...o?.starred === true && { starred: true } });

export class DashboardList extends HTMLElement {
  static editor(options) {
    const o = listOptions(options);
    const pick = tags => ui.select([['', 'Every dashboard'], ...tags.map(t => [t, t])], o.tag ?? '', v => (o.tag = v), { label: 'Tag' });
    const tag = h('span', {}, pick(o.tag ? [o.tag] : []));
    api('/dashboards').then(list => tag.replaceChildren(pick([...new Set([...list.flatMap(d => d.tags || []), ...o.tag ? [o.tag] : []])].sort())), () => {});
    const el = ui.col(ui.field('Only dashboards tagged', tag), ui.checkbox('Only starred dashboards', !!o.starred, v => (o.starred = v)));
    return Object.defineProperty(el, 'value', { get: () => listOptions(o) });
  }

  connectedCallback() {
    this.ready ||= api('/me').catch(() => ({})).then(me => {
      this.list = ui.dashboardList([], { onstar: me.user ? d => this.star(d) : undefined, empty: 'No dashboards to show' });
      this.append(this.list);
    });
    this.load();
  }
  async load() {
    const all = await api('/dashboards').catch(() => null);
    await this.ready;
    if (all) this.all = all;
    this.show();
  }
  options() { this.show(); }
  show() {
    const o = listOptions(this.options);
    this.list?.set((this.all || []).filter(d => (!o.tag || d.tags?.includes(o.tag)) && (!o.starred || d.favorite)).map(d => ({ ...d, starred: d.favorite })));
  }
  async star(d) { // the favorites are every starred dashboard, so the list (all the viewer may see) has them all
    const favorites = this.all.filter(b => !!b.favorite !== (b.slug === d.slug)).map(b => b.slug);
    if (await attempt(() => api('/me/favorites', { method: 'PUT', body: { favorites } })) === undefined) return;
    for (const b of this.all) if (b.slug === d.slug) b.favorite = !b.favorite;
    this.show();
  }
}

if (!customElements.get('w-panel')) customElements.define('w-panel', QueryPanel);
if (!customElements.get('w-dashlist')) customElements.define('w-dashlist', DashboardList);
