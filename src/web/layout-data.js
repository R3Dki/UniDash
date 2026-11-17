// layout-data.js: what a module's layout shows, from its feed's data, without drawing anything. ui-layout.js draws
// it with the ui.js elements; reports read layouts the same way in Go (report_module.go), and the cases in
// src/testdata/layouts are run against both, so a layout means the same on a screen and in a report.
// It has no DOM, so node can test it (src/layout_conformance_test.mjs).

const isObj = v => v !== null && typeof v === 'object' && !Array.isArray(v);

// modData is a widget's data, as Go's newModData makes it: its kept messages, oldest first, with their times from
// ts, time or t (0 when they don't say), a log module's in time order, and its history as /api/history answers it.
export function modData({ msgs = [], history, from = 0, to = 0, logs = false } = {}) {
  let list = msgs.map(m => [m, msgTime(m)]);
  if (logs) list = list.map((x, i) => [...x, i]).sort((a, b) => a[1] - b[1] || a[2] - b[2]);
  const hist = {};
  for (const p of history?.points || []) {
    for (const [f, v] of Object.entries(p.v || {})) if (v?.length) (hist[f] ||= []).push([p.t * 1000, v[0]]);
  }
  return { msgs: list.map(x => x[0]), times: list.map(x => x[1]), hist, from, to, logs };
}

// msgTime is a message's time in ms from its ts, time or t, or 0.
export function msgTime(m) {
  if (!isObj(m)) return 0;
  for (const k of ['ts', 'time', 't']) {
    const t = m[k] != null && timeOf(m[k]);
    if (t) return t.getTime();
  }
  return 0;
}

const latest = md => md.msgs.length ? md.msgs[md.msgs.length - 1] : undefined;

// lookup follows a path like temps.cpu or load.0 into a message: [value, found].
export function lookup(msg, path) {
  for (const p of String(path).split('.')) {
    if (Array.isArray(msg)) {
      if (!/^\+?\d+$/.test(p) || +p >= msg.length) return [undefined, false];
      msg = msg[+p];
    } else if (isObj(msg)) {
      if (!Object.hasOwn(msg, p)) return [undefined, false];
      msg = msg[p];
    } else return [undefined, false];
  }
  return [msg, true];
}
const get = (msg, path) => lookup(msg, path)[0];

// toNum reads a value as a number: [n, ok]; true and false are 1 and 0, text holding a number is that number.
export function toNum(v) {
  if (typeof v === 'number') return [v, !Number.isNaN(v)];
  if (typeof v === 'boolean') return [+v, true];
  if (typeof v === 'string') {
    const s = v.trim();
    if (/^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$/.test(s) || /^[+-]?inf(inity)?$/i.test(s)) return [/inf/i.test(s) ? (s[0] === '-' ? -Infinity : Infinity) : +s, true];
  }
  return [0, false];
}

// raw writes a value as JavaScript's String() does, objects and lists as JSON with their keys in order (Go's fmtRaw),
// for comparing with a map's keys.
const raw = v => v == null ? '<nil>' : typeof v === 'object' ? stable(v) : String(v);

// withUnit puts a unit after a value: right after % and °, else after a space.
export const withUnit = (s, unit) => !unit ? s : /^[%°]/.test(unit) ? s + unit : s + ' ' + unit;

// fmtNum writes n with digits decimals (-1: none for whole numbers and 100 or more, else one), thousands separated,
// as ui.format does in English and Go's fmtNum does.
export function fmtNum(n, digits, unit = '') {
  if (!Number.isFinite(n)) return '—';
  if (digits < 0) digits = Number.isInteger(n) || Math.abs(n) >= 100 ? 0 : 1;
  const p = 10 ** digits;
  const r = Math.abs(n * p) < 2 ** 53 ? Math.sign(n) * Math.round(Math.abs(n) * p) / p : n; // halves away from zero, as Go's fmtNum
  let s = Math.abs(r) >= 1e21 ? BigInt(r) + (digits ? '.' + '0'.repeat(digits) : '') : r.toFixed(digits); // toFixed writes 1e+21 from there
  if (/^-[0.]*$/.test(s)) s = s.slice(1);
  const [i, f] = s.split('.');
  return withUnit(i.replace(/\B(?=(\d{3})+(?!\d))/g, ',') + (f ? '.' + f : ''), unit);
}

// fmtVal writes any value: numbers as fmtNum, missing ones and empty text as —.
export function fmtVal(v, digits = -1, unit = '') {
  if (v == null) return '—';
  if (typeof v === 'number') return fmtNum(v, digits, unit);
  if (typeof v === 'string') return v === '' ? '—' : withUnit(v, unit);
  if (typeof v === 'boolean') return String(v);
  return raw(v);
}

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
const DAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
const pad = n => String(n).padStart(2, '0');

// timeOf reads a time: Unix seconds or milliseconds, or ISO text (a date alone is noon, so its weekday is right).
// Times without a zone are the viewer's (a report's are its time zone's).
export function timeOf(v) {
  const [n, ok] = toNum(v);
  if (ok && (typeof v !== 'string' || n > 1e8)) return new Date(Math.trunc(n < 1e11 ? n * 1000 : n));
  if (typeof v !== 'string') return null;
  if (/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/.test(v)) return new Date(v);
  const m = /^(\d{4})-(\d\d)-(\d\d)(?:([T ])(\d\d):(\d\d)(?::(\d\d))?)?$/.exec(v);
  if (!m || m[4] === 'T' && m[7] != null || m[4] === ' ' && m[7] == null) return null; // Go's 2006-01-02T15:04 and 2006-01-02 15:04:05
  return m[4] ? new Date(+m[1], m[2] - 1, +m[3], +m[5], +m[6], +(m[7] || 0)) : new Date(+m[1], m[2] - 1, +m[3], 12);
}

const dayTime = t => `${MONTHS[t.getMonth()]} ${t.getDate()} ${pad(t.getHours())}:${pad(t.getMinutes())}`;

// formatAs writes a value in one of a layout's formats: decimals, bytes, kb, duration, time, day, upper or series.
export function formatAs(v, how = '') {
  if (typeof v === 'boolean') return String(v);
  let [n, isNum] = toNum(v);
  if (/^[+-]?\d+$/.test(how) && isNum) return fmtNum(n, Math.min(+how, 10));
  switch (how) {
    case 'bytes': case 'kb': {
      if (!isNum) break;
      if (how === 'kb') n *= 1024;
      const units = [[2 ** 40, 'TB'], [2 ** 30, 'GB'], [2 ** 20, 'MB'], [1024, 'KB']];
      for (const [u, name] of units) if (n >= u) return fmtNum(n / u, 1, name);
      return fmtNum(n, 0, 'B');
    }
    case 'duration': {
      if (!isNum) break;
      const s = Math.trunc(n), d = Math.trunc(s / 86400), h = Math.trunc(s % 86400 / 3600), m = Math.trunc(s % 3600 / 60);
      return d > 0 ? `${d}d ${h}h` : h > 0 ? `${h}h ${m}m` : `${m}m`;
    }
    case 'time': case 'day': {
      const t = timeOf(v);
      if (!t) break;
      return how === 'day' ? DAYS[t.getDay()] : dayTime(t);
    }
    case 'upper':
      return fmtVal(v).toUpperCase();
    case 'series': { // a series' labels as a data source widget names it: name{k="v", …}
      if (!isObj(v)) break;
      const parts = Object.keys(v).sort().filter(k => !['name', 'feed', 'module', 'agent', 'level'].includes(k)).map(k => `${k}=${JSON.stringify(raw(v[k]))}`);
      const name = v.name != null ? raw(v.name) : '';
      return parts.length ? `${name}{${parts.join(',')}}` : name || '—';
    }
  }
  if (isNum && typeof v !== 'string') return fmtNum(n, -1);
  return fmtVal(v);
}

// fillTpl puts the values of a template's {path} and {path|format} in, from msg; a missing value is —.
export function fillTpl(s, msg) {
  if (!s.includes('{')) return s;
  return s.replace(/\{([\w.@-]+)(?:\|(\w+))?\}/g, (_, path, how) => {
    const [v, ok] = lookup(msg, path);
    return !ok || v == null ? '—' : formatAs(v, how || '');
  });
}

// mapped is a value's text by a layout's map (or tone by its tones): the value's own key, else a range of numbers it's
// in ("1-2", "45-48"), else "*". undefined when none applies.
export function mapped(m, v) {
  if (!isObj(m) || !Object.keys(m).length) return undefined;
  const key = v == null ? '' : raw(v);
  if (Object.hasOwn(m, key)) return raw(m[key]);
  const [n, ok] = toNum(v);
  if (ok && v != null) {
    for (const [k, x] of Object.entries(m)) {
      const r = /^\s*(-?\d+(?:\.\d+)?)\s*-\s*(-?\d+(?:\.\d+)?)\s*$/.exec(k);
      if (r && n >= +r[1] && n <= +r[2]) return raw(x);
    }
  }
  return Object.hasOwn(m, '*') ? raw(m['*']) : undefined;
}

// shows says whether an element is drawn: its "when" path's value is there (not missing, empty or false).
export function shows(spec, md) {
  if (typeof spec.when !== 'string') return true;
  const [v, found] = lookup(latest(md), spec.when);
  return !(!found || v == null || v === false || v === '' || isObj(v) && !Object.keys(v).length);
}

const TEXT_KEYS = ['text', 'label', 'detail', 'sub', 'unit', 'empty', 'title'];
export const CONTAINERS = new Set(['row', 'col', 'grid']);
export const INTERACTIVE = new Set(['button', 'select', 'input']);

// resolve is a layout's elements with their data: each spec's options with its text filled in and its value, tone,
// rows, series and children worked out (null when its "when" fails), as Go's moduleElems makes them.
export const resolve = (layout, md) => (layout || []).map(spec => build(spec, md)).filter(Boolean);

// build is one element with its data, or null.
export function build(spec, md) {
  if (!shows(spec, md)) return null;
  const msg = latest(md), kind = spec.element, path = typeof spec.value === 'string' ? spec.value : '';
  const e = { ...spec };
  delete e.value;
  for (const k of TEXT_KEYS) if (typeof spec[k] === 'string') e[k] = fillTpl(spec[k], msg);
  let value = path ? get(msg, path) : undefined;
  const tone = mapped(spec.tones, value);
  if (tone !== undefined) {
    e.tone = tone;
    if (kind === 'indicator') value = tone;
  }
  const text = mapped(spec.map, value);
  if (text !== undefined) {
    if (kind === 'indicator') { if (!('label' in spec)) e.label = text; }
    else if (kind === 'badge' || kind === 'text') e.text = text;
    else value = text;
  }
  if (kind === 'badge' && e.text == null) e.text = fmtVal(value);
  if (value != null) e.value = value;
  const rows = () => listRows(spec, md);
  switch (kind) {
    case 'row': case 'col': case 'grid':
      e.items = (Array.isArray(spec.items) ? spec.items : []).filter(isObj).map(k => build(k, md)).filter(Boolean);
      break;
    case 'keyValue':
      if (Array.isArray(spec.items)) e.rows = spec.items.filter(p => Array.isArray(p) && p.length === 2).map(([l, v]) => ({ label: raw(l), value: fillTpl(raw(v), msg) }));
      else if (isObj(spec.items)) e.rows = Object.keys(spec.items).sort().map(k => ({ label: k, value: fillTpl(raw(spec.items[k]), msg) }));
      else if (isObj(value)) e.rows = Object.keys(value).sort().map(k => ({ label: k, value: withUnit(formatAs(value[k], str(spec.format)), str(e.unit)) }));
      else e.rows = [];
      break;
    case 'table':
      table(e, spec, md);
      break;
    case 'list': case 'alertList':
      e.rows = rows().map(r => {
        if (kind === 'alertList') {
          const m = isObj(r) ? r : {}, state = raw(m.state ?? '');
          return {
            label: raw(m.name ?? ''), tone: { firing: 'bad', pending: 'warn' }[state] || 'good', value: state,
            ...isObj(m.labels) && { sub: Object.keys(m.labels).sort().map(k => k + '=' + raw(m.labels[k])).join(', ') },
          };
        }
        if (!isObj(spec.item)) return { label: formatAs(r) };
        const it = {};
        for (const [k, v] of Object.entries(spec.item)) if (typeof v === 'string') it[k] = fillTpl(v, r);
        const t = mapped(spec.item.tones, it.tone);
        if (t !== undefined) it.tone = t;
        return it;
      });
      break;
    case 'stackedBar':
      e.parts = (Array.isArray(spec.parts) ? spec.parts : []).map(p => ({ label: fillTpl(str(p?.label), msg), value: get(msg, str(p?.value)) ?? null, tone: str(p?.tone) }));
      break;
    case 'chart':
      chart(e, spec, md);
      break;
    case 'sparkline':
      e.points = over(md, path);
      break;
    case 'columns':
      e.values = array(md, spec.value).map(v => { const [n, ok] = toNum(v); return ok ? n : NaN; });
      e.labels = array(md, spec.labels).map(l => formatAs(l, str(spec.labelFormat)));
      break;
    case 'histogram': {
      const a = array(md, spec.value);
      e.values = a.length ? a.map(toNum).filter(x => x[1]).map(x => x[0]) : over(md, path).map(p => p[1]);
      break;
    }
    case 'stateTimeline': {
      const r = { label: str(e.label) || path, points: [] };
      md.msgs.forEach((m, i) => {
        const [v, ok] = lookup(m, path);
        if (!ok || !md.times[i]) return;
        const s = formatAs(v);
        if (!r.points.length || r.points.at(-1).state !== s) r.points.push({ t: md.times[i], state: s });
      });
      e.rows = r.points.length ? [r] : [];
      break;
    }
    case 'statusHistory': {
      const pts = over(md, path);
      e.buckets = pts.map(p => p[0]);
      e.rows = pts.length ? [{ label: str(e.label) || path, values: pts.map(p => p[1]) }] : [];
      break;
    }
    case 'worldMap':
      if (isObj(value)) e.regions = Object.fromEntries(Object.entries(value).map(([k, x]) => [k, toNum(x)]).filter(([, x]) => x[1]).map(([k, x]) => [k, x[0]]));
      else if (Array.isArray(value)) {
        e.points = value.map(x => isObj(x) ? x : {}).map(m => ({ lat: num(m.lat, NaN), lon: num(m.lon, NaN), value: num(m.value, 0), label: str(m.label), at: m.at }))
          .filter(p => !Number.isNaN(p.lat) && !Number.isNaN(p.lon) || p.at); // shortcut: points "at" a country are placed by the drawing (ui.worldMap's at), not here
      }
      break;
    case 'logs':
      e.lines = logLines(spec, md);
      break;
    case 'button':
      e.args = Object.fromEntries(Object.entries(isObj(spec.args) ? spec.args : {}).map(([k, v]) => [k, typeof v === 'string' ? fillTpl(v, msg) : raw(v)]));
      break;
  }
  return e;
}

const str = v => typeof v === 'string' ? v : typeof v === 'number' || typeof v === 'boolean' ? String(v) : '';
const num = (v, def) => { const [n, ok] = toNum(v); return ok && !(typeof v === 'boolean') ? n : def; };

// array is the array at a path in the latest message.
function array(md, p) {
  if (typeof p !== 'string' || !p) return [];
  const v = get(latest(md), p);
  return Array.isArray(v) ? v : [];
}

// listRows are a table's or list's rows: the array at its "rows" path, or with "*" the kept messages, newest first,
// only the newest of each value of its "unique" path when it has one.
function listRows(spec, md) {
  if (spec.rows !== '*') return array(md, spec.rows);
  const out = [], seen = new Set(), u = str(spec.unique);
  for (let i = md.msgs.length - 1; i >= 0; i--) {
    if (u) {
      const k = stable(get(md.msgs[i], u));
      if (seen.has(k)) continue;
      seen.add(k);
    }
    out.push(md.msgs[i]);
  }
  return out;
}
// stable is a value as text with its keys in order, so equal objects are equal text.
const stable = v => JSON.stringify(v, (k, x) => isObj(x) ? Object.fromEntries(Object.keys(x).sort().map(k => [k, x[k]])) : x) ?? '';

// over is a field's points over the range: its history, else its value in each kept message (spread out to the
// end of the range when a message has no time).
export function over(md, path) {
  if (md.hist[path]?.length) return md.hist[path];
  const out = [], n = md.msgs.length;
  md.msgs.forEach((m, i) => {
    const [v, found] = lookup(m, path), [x, isNum] = toNum(v);
    if (!found || !isNum) return;
    const t = md.times[i] || md.to - (n - 1 - i) * Math.max(1, Math.trunc((md.to - md.from) / Math.max(1, n)));
    out.push([t, x]);
  });
  return out;
}

function chart(e, spec, md) {
  const specs = (Array.isArray(spec.series) ? spec.series : []).map(s => typeof s === 'string' ? { key: s } : isObj(s) ? s : null).filter(Boolean);
  const rows = array(md, spec.rows);
  const series = (sp, extra) => ({ label: str(sp.label) || str(sp.key), ...sp.tone && { tone: str(sp.tone) }, ...sp.unit && { unit: str(sp.unit) }, ...extra });
  if (rows.length) { // rows in the message, like a forecast: x and a value per key
    const xk = str(spec.x) || 'x';
    e.labels = rows.map(r => formatAs(get(r, xk), str(spec.xFormat)));
    e.series = specs.map(sp => series(sp, { points: rows.map((r, i) => { const [n, ok] = toNum(get(r, str(sp.key))); return [i, ok ? n : NaN]; }) }));
    return;
  }
  if (!specs.length) for (const k of Object.keys(md.hist).sort()) specs.push({ key: k }); // every field of the history
  e.series = specs.map(sp => series(sp, { ...sp.axis && { axis: str(sp.axis) }, points: over(md, str(sp.key)) }));
  e.type ??= 'line';
}

// table fills a table from an array of objects (rows) or an array per column.
function table(e, spec, md) {
  const cols = Array.isArray(spec.columns) ? spec.columns : [], rows = listRows(spec, md);
  let parallel = 0;
  e.columns = cols.map((c, i) => {
    const m = isObj(c) ? c : {};
    if (str(m.value)) parallel = Math.max(parallel, array(md, m.value).length);
    return { key: str(m.key) || 'c' + i, label: str(m.label) || str(m.key), unit: str(m.unit), type: str(m.type), ...num(m.digits) != null && { digits: num(m.digits) } };
  });
  if (!cols.length && isObj(rows[0])) e.columns = Object.keys(rows[0]).sort().map(k => ({ key: k, label: k, unit: '', type: '' }));
  const cell = (c, m, v) => {
    if (v == null) return null;
    const t = mapped(m?.map, v);
    if (t !== undefined) return t;
    const f = str(m?.format) || (c.type === 'time' ? 'time' : ''); // a time column writes its times as the time format does
    if (f) return formatAs(v, f);
    if (typeof v === 'boolean' && c.type === 'check') return v;
    if (typeof v === 'number') return v;
    return raw(v);
  };
  if (parallel > 0) {
    e.rows = Array.from({ length: parallel }, (_, r) => {
      const row = {};
      e.columns.forEach((c, i) => {
        const a = array(md, str(cols[i]?.value));
        if (r < a.length) row[c.key] = cell(c, cols[i], a[r]);
      });
      return row;
    });
  } else {
    e.rows = rows.map(r => Object.fromEntries(e.columns.map((c, i) => [c.key, cell(c, isObj(cols[i]) ? cols[i] : null, get(r, c.key))])));
  }
}

const LEVELS = { critical: 'error', error: 'error', warn: 'warn', warning: 'warn', info: 'info', debug: 'debug', trace: 'debug' };

// logLines are a log module's kept lines ({ ts, line, level, labels }), oldest first.
function logLines(spec, md) {
  const src = str(spec.source);
  return md.msgs.map((m, i) => {
    const obj = isObj(m) ? m : null;
    return {
      t: md.times[i], text: obj ? raw(obj.line ?? '') : stable(m) || 'null',
      level: typeof obj?.level === 'string' ? LEVELS[obj.level.toLowerCase()] || '' : '',
      source: src && isObj(obj?.labels) ? raw(obj.labels[src] ?? '') : '',
    };
  }).map((l, i) => [l, i]).sort((a, b) => a[0].t - b[0].t || a[1] - b[1]).map(x => x[0]);
}
