// layout-data.js: what a module's layout shows, from its feed's data, without drawing anything. ui-layout.js draws
// it with the ui.js elements; reports read layouts the same way in Go (report_module.go), and the cases in
// src/testdata/layouts are run against both, so a layout means the same on a screen and in a report.
// It has no DOM, so node can test it (src/layout_conformance_test.mjs).

const isObj = v => v !== null && typeof v === 'object' && !Array.isArray(v);

// modData is a widget's data, as Go's newModData makes it: its kept messages, oldest first, with their times from
// ts, time or t (0 when they don't say), a log module's in time order, its history as /api/history answers it (with
// keys or without: a field's points split by its history keys' values are keyed, by field), its feed's records (rows
// by table, read as records:<table>, and each table's key column by table in recordKeys, id when it doesn't say), and
// its options and choices (options, as module.json declares them) from values: the card's options with a viewer's
// choices over them. A log module's logs elements read feed (the widget's, for their LogQL) and volume: the log
// store's counts by level for each of their queries, as /api/query/volume answers. feeds, kept messages by feed, can
// stand for msgs (feedMsgs).
export function modData({ msgs = [], feeds, history, from = 0, to = 0, logs = false, records = {}, recordKeys = {}, options = [], values = {}, feed = '', volume = {} } = {}) {
  if (feeds) msgs = feedMsgs(feeds, feed, logs);
  let list = msgs.map(m => [m, msgTime(m)]);
  if (logs) list = list.map((x, i) => [...x, i]).sort((a, b) => a[1] - b[1] || a[2] - b[2]);
  const hist = {}, split = {}, keyed = {};
  for (const p of history?.points || []) {
    for (const [f, v] of Object.entries(p.v || {})) if (v?.length) ((f.includes('{') ? split : hist)[f] ||= []).push([p.t * 1000, v[0]]);
  }
  for (const f of Object.keys(split).sort()) {
    const i = f.indexOf('{'), key = (() => { try { const k = JSON.parse(f.slice(i)); return isObj(k) ? k : {}; } catch { return {}; } })(); // as Go's pointField, which ignores a bad one
    const short = Object.fromEntries(Object.entries(key).map(([k, v]) => [k.includes('/') ? k.slice(k.indexOf('/') + 1) : k, v]));
    (keyed[f.slice(0, i)] ||= []).push({ field: f, key, short, pts: split[f] });
  }
  const md = { msgs: list.map(x => x[0]), times: list.map(x => x[1]), hist, keyed, keyVals: history?.keys || {}, from, to, logs, records: isObj(records) ? records : {}, recordKeys: isObj(recordKeys) ? recordKeys : {}, opts: {}, decls: options, feed: str(feed), volume: isObj(volume) ? volume : {} };
  setOpts(md, options, values);
  return md;
}

// feedMsgs are the messages a widget's feed shows, from kept messages by feed (an object or a Map, each oldest
// first): all of them, or on a */ feed every machine's of the module, each with its machine as agent (a log line's
// agent label, but not the server's, as the log store labels them), by machine name backwards, so "rows": "*" lists
// them in name order. Go's feedMsgs makes the same.
export function feedMsgs(feeds, feed = '', logs = false) {
  const all = feeds instanceof Map ? [...feeds] : Object.entries(isObj(feeds) ? feeds : {});
  if (!String(feed).startsWith('*/')) return all.flatMap(([, l]) => l);
  return all.filter(([f]) => f.endsWith(feed.slice(1))).sort(([a], [b]) => a < b ? 1 : a > b ? -1 : 0).flatMap(([f, l]) => l.map(m => {
    const src = f.split('/')[0];
    if (!isObj(m) || logs && src === 'server') return m;
    return logs ? { ...m, labels: { ...isObj(m.labels) ? m.labels : {}, agent: src } } : { ...m, agent: src };
  }));
}

// read reads a path, [value, found]: opt.<key> from the options and choices, records:<table> the feed's rows of that
// table (records:<table>/<key>.<path> into the row of that key: the shortest key before a dot that names one),
// anything else from the latest message.
const read = (md, path) => {
  const p = String(path);
  if (!p.startsWith('records:')) return p.startsWith('opt.') ? lookup(md.opts, p.slice(4)) : lookup(latest(md), path);
  const s = p.slice(8), cut = s.indexOf('/'), t = cut < 0 ? s : s.slice(0, cut), rows = Object.hasOwn(md.records, t) ? md.records[t] : undefined;
  if (cut < 0) return rows !== undefined ? [rows, true] : [undefined, false];
  const rest = s.slice(cut + 1), col = str(md.recordKeys[t]) || 'id';
  for (let i = rest.indexOf('.'); ; i = rest.indexOf('.', i + 1)) {
    const key = i < 0 ? rest : rest.slice(0, i), row = (Array.isArray(rows) ? rows : []).find(r => isObj(r) && r[col] != null && raw(r[col]) === key);
    if (row) return i < 0 ? [row, true] : lookup(row, rest.slice(i + 1));
    if (i < 0) return [undefined, false];
  }
};

// recordTables are the records tables a layout reads (records:<table>, records:<table>/…, also as an option picks
// it), sorted: what a widget loads, as Go's recordTables records for snapshots and reports.
export function recordTables(layout, md) {
  const out = new Set();
  for (const el of (layout || []).filter(isObj)) for (const m of JSON.stringify(withOpts(el, md.opts)).matchAll(/"records:([a-z0-9_]{1,64})["/]/g)) out.add(m[1]);
  return [...out].sort();
}

const scalar = v => typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean';
const item = it => Array.isArray(it) && it.length === 2 ? [it[0], String(it[1])] : [it, raw(it)];

// optList is what an option or choice offers, [value, text] pairs: its fixed list, then the values from the data:
// in the latest message's array (each element's value path, shown by its text template), in the kept messages
// (from "*", sorted), or those a history key has had.
export function optList(d, md) {
  const fixed = (d.options || []).map(item);
  if (!d.from) return fixed;
  let list = [], value = d.value, text = d.text;
  if (String(d.from).startsWith('history:')) {
    const key = d.from.slice(8), col = key.slice(key.indexOf('/') + 1);
    list = (md.keyVals[key] || []).map(v => ({ [col]: v }));
    value = col;
  } else if (d.from === '*') {
    list = [...md.msgs].reverse(); // the newest, past 256 of them
  } else {
    const v = read(md, d.from)[0];
    list = Array.isArray(v) ? v : [];
  }
  const out = [...fixed], seen = new Set(fixed.map(it => raw(it[0])));
  for (const el of list) {
    const v = value ? lookup(el, value)[0] : el;
    if (!scalar(v) || seen.has(raw(v)) || out.length === 256) continue;
    seen.add(raw(v));
    out.push([raw(v), text ? fillTpl(text, el) : raw(v)]);
  }
  if (d.from === '*') { // in their order, not as they last came: a list being picked from stays as it is
    const data = out.splice(fixed.length).sort((a, b) => a[0] < b[0] ? -1 : a[0] > b[0] ? 1 : 0);
    out.push(...data);
  }
  return out;
}

// fits says whether v is a value option d can have: one of values, for a list (from the data: when there's any).
function fits(d, v, values) {
  const one = x => scalar(x) && raw(x).length <= 200 && (values.length ? values.includes(raw(x)) : d.type === 'number' ? typeof x === 'number' : d.type === 'bool' ? typeof x === 'boolean' : true);
  return d.multiple ? Array.isArray(v) && v.length <= 100 && v.every(one) : one(v);
}

// setOpts works out the options and choices from values: one it can't have takes its default (for a list from the
// data, a value that's no longer there too), and without a default a list's first item, none of a multiple one, no
// number, empty text or off, as Go's setOpts does.
export function setOpts(md, decls = [], values = {}) {
  md.decls = decls;
  md.opts = {};
  for (const d of decls) {
    const items = optList(d, md), vals = items.map(it => raw(it[0]));
    let v = values?.[d.key];
    if (!(Object.hasOwn(values || {}, d.key) && fits(d, v, vals))) {
      v = d.default != null ? d.default : d.multiple ? [] : d.type === 'bool' ? false : d.type === 'text' ? '' : !d.type && items.length ? items[0][0] : null;
    }
    md.opts[d.key] = v;
  }
  return md;
}

// optLabel is the label of value in the fixed list of the option at path (opt.<key>), or ''.
const optLabel = (md, path, value) => {
  const d = md.decls.find(x => 'opt.' + x.key === path && x.options?.length);
  return d ? optList(d, md).find(it => raw(it[0]) === value)?.[1] || '' : '';
};

const OPT = /\{opt\.([\w.@-]+)(?:\|(\w+))?\}/g;

// withOpts is v with each {opt.key} (or {opt.key|format}) in its texts replaced by that option's value, as it is (a
// list's joined by ", ") or in that format, so an option can pick what a path reads as well as what a text says. In a
// column's link template the value is URL-encoded, as the row's values are (linkOf), unless it's the whole template.
export function withOpts(v, opts, url = false) {
  if (typeof v === 'string') {
    const whole = url && /^\{opt\.[\w.@-]+(?:\|\w+)?\}$/.test(v);
    return !v.includes('{opt.') ? v : v.replace(OPT, (_, p, how) => {
      const [o, ok] = lookup(opts, p);
      const s = !ok || o == null ? '—' : how ? formatAs(o, how) : Array.isArray(o) ? o.map(raw).join(', ') : raw(o);
      return url && !whole ? encodeURIComponent(s) : s;
    });
  }
  if (Array.isArray(v)) return v.map(x => withOpts(x, opts));
  if (isObj(v)) return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, withOpts(x, opts, k === 'link' && typeof x === 'string')]));
  return v;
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

// formatAs writes a value in one of a layout's formats: decimals, bytes, kb, duration, time, day, upper, series or join.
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
    case 'join': // a list as text: 1.1.1.1, 8.8.8.8
      if (!Array.isArray(v)) break;
      return v.length ? v.map(x => fmtVal(x)).join(', ') : '—';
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

// fillTpl puts the values of a template's {path} and {path|format} in, from msg; a missing value is —. A path may hold
// — where a missing option was (withOpts): {at.—.sky} is then missing too, not left as it is.
export function fillTpl(s, msg) {
  if (!s.includes('{')) return s;
  return s.replace(/\{([\w.@—-]+)(?:\|(\w+))?\}/g, (_, path, how) => {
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

// shows says whether an element is drawn by its "when": a path whose value is there (not missing, empty or false), or
// {path: value} or {path: [values]}, each path's value being one of those (a list's having one).
export function shows(spec, md) {
  const when = withOpts(spec.when, md.opts);
  if (isObj(when)) return Object.entries(when).every(([p, want]) => wanted(read(md, p)[0], want));
  if (typeof when !== 'string') return true;
  return there(...read(md, when));
}
const there = (v, found) => !(!found || v == null || v === false || v === '' || isObj(v) && !Object.keys(v).length);

// wanted says whether v is what a when or a where asks of it: a value, or one of a list of them (a list v having
// one), or with { "not": … } none of those.
function wanted(v, want) {
  if (isObj(want) && Object.hasOwn(want, 'not')) return !wanted(v, want.not);
  if (isObj(want) && Object.hasOwn(want, 'ports')) return inPorts(v, want.ports);
  const wants = [].concat(want).map(raw);
  return (Array.isArray(v) ? v : [v]).some(x => wants.includes(raw(x)));
}

// inPorts says whether v (a number, or a list having one) is in spec, port numbers and ranges like "22, 80, 8000-8100";
// an empty spec, or an option without a value, lets everything through. As Go's inPorts.
export function inPorts(v, spec) {
  if (!isSet(spec) || raw(spec).trim() === '') return true;
  const parts = raw(spec).split(',').map(p => {
    const [lo, hi = lo] = p.trim().split('-').map(x => x.trim());
    const a = /^[+-]?(\d+\.?\d*|\.\d+)$/.test(lo) ? +lo : NaN, b = /^[+-]?(\d+\.?\d*|\.\d+)$/.test(hi) ? +hi : NaN;
    return [a, b];
  });
  return (Array.isArray(v) ? v : [v]).some(x => {
    const [n, ok] = toNum(x);
    return ok && parts.some(([a, b]) => n >= a && n <= b);
  });
}

const TEXT_KEYS = ['text', 'label', 'detail', 'sub', 'unit', 'empty', 'title'];
export const CONTAINERS = new Set(['row', 'col', 'grid', 'tabs', 'script']); // a tab of tabs is any element, named by its label; a script element's items are its fallback
export const INTERACTIVE = new Set(['button', 'select', 'input']);

// resolve is a layout's elements with their data: each spec's options with its text filled in and its value, tone,
// rows, series and children worked out (null when its "when" fails), as Go's moduleElems makes them.
export const resolve = (layout, md) => (layout || []).map(spec => build(spec, md)).filter(Boolean);

// build is one element with its data, or null.
export function build(spec, md) {
  if (!shows(spec, md)) return null;
  spec = Object.fromEntries(Object.entries(spec).map(([k, v]) => [k, k === 'items' ? v : withOpts(v, md.opts)])); // the items get theirs as they're built
  const msg = latest(md), kind = spec.element, path = typeof spec.value === 'string' ? spec.value : '';
  const e = { ...spec };
  delete e.value;
  for (const k of ['warn', 'bad', 'min', 'max']) { // "{opt.warn}" fills in text: compare it as the number it says, as reports do
    if (typeof e[k] === 'string' && e[k].trim() !== '' && Number.isFinite(+e[k])) e[k] = +e[k];
  }
  for (const k of TEXT_KEYS) if (typeof spec[k] === 'string') e[k] = fillTpl(spec[k], msg);
  let value = path ? read(md, path)[0] : undefined;
  const given = value; // the text is the value's (an indicator's becomes its tone below), else its tone's
  const tone = mapped(spec.tones, given);
  if (tone !== undefined) {
    e.tone = tone;
    if (kind === 'indicator') value = tone;
  }
  let text = mapped(spec.map, given);
  if (text === undefined && kind === 'indicator' && tone !== undefined) text = mapped(spec.map, tone);
  if (text !== undefined) {
    if (kind === 'indicator') { if (!('label' in spec)) e.label = text; }
    else if (kind === 'badge' || kind === 'text') e.text = text;
    else value = text;
  }
  if (kind === 'badge' && e.text == null) e.text = fmtVal(value);
  if (value != null) e.value = value;
  const rows = () => listRows(spec, md);
  switch (kind) {
    case 'script': // drawn by the module's elements.js, with its params filled in as a form button's values are
      e.params = fillValues(isObj(spec.params) ? spec.params : {}, msg);
      // fall through: its items are its fallback, as reports draw it
    case 'row': case 'col': case 'grid': case 'tabs':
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
            alert: { name: raw(m.name ?? ''), state, since: m.since, labels: isObj(m.labels) ? m.labels : {}, value: m.value ?? undefined, severity: m.severity ?? undefined, silenced: !!m.silenced, held: !!m.held },
            ...Array.isArray(spec.buttons) && { buttons: rowButtons(spec.buttons, m, md) }, // on screens only: what ui.alertList draws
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
      e.parts = (Array.isArray(spec.parts) ? spec.parts : []).map(p => ({ label: fillTpl(str(p?.label), msg), value: read(md, str(p?.value))[0] ?? null, tone: str(p?.tone) }));
      break;
    case 'chart':
      chart(e, spec, md);
      break;
    case 'sparkline':
      e.points = pointsOf(md, path, spec.where);
      break;
    case 'columns':
      e.values = array(md, spec.value).map(v => { const [n, ok] = toNum(v); return ok ? n : NaN; });
      e.labels = array(md, spec.labels).map(l => formatAs(l, str(spec.labelFormat)));
      break;
    case 'histogram': {
      const a = array(md, spec.value);
      e.values = a.length ? a.map(toNum).filter(x => x[1]).map(x => x[0]) : pointsOf(md, path, spec.where).map(p => p[1]);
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
      const pts = pointsOf(md, path, spec.where);
      e.buckets = pts.map(p => p[0]);
      e.rows = pts.length ? [{ label: str(e.label) || path, values: pts.map(p => p[1]) }] : [];
      break;
    }
    case 'worldMap':
      if (spec.rows) Object.assign(e, mapRows(spec, md));
      else if (isObj(value)) e.regions = Object.fromEntries(Object.entries(value).map(([k, x]) => [k, toNum(x)]).filter(([, x]) => x[1]).map(([k, x]) => [k, x[0]]));
      else if (Array.isArray(value)) {
        e.points = value.map(x => isObj(x) ? x : {}).map(m => ({ lat: num(m.lat, NaN), lon: num(m.lon, NaN), value: num(m.value, 0), label: str(m.label), at: m.at, ...str(m.set) && { set: str(m.set) } }))
          .filter(p => !Number.isNaN(p.lat) && !Number.isNaN(p.lon) || p.at); // shortcut: points "at" a country are placed by the drawing (ui.worldMap's at), not here
      }
      break;
    case 'flame':
      if (spec.rows) { // a tree in a row, like a records table's: the first row where lets through, its value path
        const row = listRows(spec, md)[0];
        delete e.value;
        if (row && path && lookup(row, path)[1]) e.value = get(row, path);
      }
      break;
    case 'logs':
      logsElem(e, spec, md);
      break;
    case 'network':
      Object.assign(e, graph(spec, md));
      break;
    case 'button':
      e.args = Object.fromEntries(Object.entries(isObj(spec.args) ? spec.args : {}).map(([k, v]) => [k, typeof v === 'string' ? fillTpl(v, msg) : raw(v)]));
      for (const k of ['confirm', 'feed', 'key', 'copy']) if (typeof spec[k] === 'string') e[k] = fillTpl(spec[k], msg);
      if (isObj(spec.values)) e.values = fillValues(spec.values, msg);
      break;
  }
  return e;
}

// expand is a layout with its module's custom elements (module.json "elements", docs/modules.md, Custom elements) put
// in, as Go's expandLayout puts them in when a module loads (so a layout from the server has none left; this is for
// layouts a widget.js builds itself): a template's elements with the use's params filled in, one as it is and several
// in a col, and a script element as { element: 'script', name, params, items: its fallback }, the use's when on what
// it becomes. Go checks what this lets through: here a use that's wrong becomes an empty element saying why.
const PARAM = /\{param\.([A-Za-z0-9_]+)\}/g, ONE_PARAM = /^\{param\.([A-Za-z0-9_]+)\}$/;
export function expand(layout, defs, stack = [], n = { count: 0 }) {
  if (!isObj(defs) || !Object.keys(defs).length) return layout;
  return (layout || []).filter(isObj).map(el => {
    const d = Object.hasOwn(defs, el.element) && isObj(defs[el.element]) ? defs[el.element] : null;
    const no = why => ({ element: 'empty', text: `${el.element}: ${why}` });
    if (++n.count > 1000) return no('its custom elements make more than 1000 elements');
    if (!d) return CONTAINERS.has(el.element) && Array.isArray(el.items) ? { ...el, items: expand(el.items, defs, stack, n) } : el;
    if (stack.includes(el.element) || stack.length >= 8) return no('custom elements nest up to 8 deep, and never in themselves');
    const params = isObj(d.params) ? d.params : {}, { element, when, ...given } = el;
    const bad = Object.keys(given).find(k => !Object.hasOwn(params, k)) ?? Object.keys(params).find(k => params[k] == null && !Object.hasOwn(given, k));
    if (bad) return no(`${bad} isn't one of its params, or it needs it`);
    const vals = Object.fromEntries(Object.keys(params).map(k => [k, Object.hasOwn(given, k) ? given[k] : params[k]]));
    const inner = (list, more) => expand(fillParams(Array.isArray(list) ? list : [], vals), defs, [...stack, element], n);
    let got;
    if (d.script) got = { element: 'script', name: element, params: vals, ...Array.isArray(d.fallback) && { items: inner(d.fallback) } };
    else {
      const body = inner(d.layout);
      got = body.length === 1 && !('when' in el && 'when' in body[0]) ? { ...body[0] } : { element: 'col', items: body };
    }
    if ('when' in el) got.when = when;
    return got;
  });
}
const fillParams = (v, vals) => {
  if (typeof v === 'string') {
    const one = ONE_PARAM.exec(v);
    if (one && Object.hasOwn(vals, one[1])) return vals[one[1]];
    return v.replace(PARAM, (m, k) => !Object.hasOwn(vals, k) ? m : vals[k] == null ? '' : raw(vals[k]));
  }
  if (Array.isArray(v)) return v.map(x => fillParams(x, vals));
  return isObj(v) ? Object.fromEntries(Object.entries(v).map(([k, x]) => [k, fillParams(x, vals)])) : v;
};

// mapRows is a world map of rows, like a firewall's traffic by place and port: those its where lets through, each
// row's "value" key (default value) summed by place: by its "region" key's country code when it has one, else as
// points by lat and lon, rounded to an "area" grid of that many degrees when it has one. As Go's mapRows.
function mapRows(spec, md) {
  const vk = str(spec.value) || 'value', region = str(spec.region), area = num(spec.area, 0), sk = str(spec.set);
  const regions = {}, points = new Map();
  for (const r of listRows(spec, md)) {
    const m = isObj(r) ? r : {}, [n, ok] = toNum(m[vk]);
    if (!ok) continue;
    if (region) {
      const c = str(m[region]);
      if (c) regions[c] = (regions[c] ?? 0) + n;
      continue;
    }
    let lat = num(m.lat, NaN), lon = num(m.lon, NaN);
    if (Number.isNaN(lat) || Number.isNaN(lon)) continue;
    if (area > 0) [lat, lon] = [Math.floor(lat / area) * area + area / 2, Math.floor(lon / area) * area + area / 2];
    const set = sk ? str(m[sk]) : '', k = lat + ',' + lon + ',' + set, p = points.get(k); // each set its own points, even at one place
    if (p) p.value += n;
    else points.set(k, { lat, lon, value: n, label: str(m.label), ...set && { set } });
  }
  return region ? { regions: Object.keys(regions).length ? regions : undefined } : { points: [...points.values()] };
}

const str = v => typeof v === 'string' ? v : typeof v === 'number' || typeof v === 'boolean' ? String(v) : '';

// fillValues fills a form button's values from the message: a text that's one {path} alone takes the value there as it
// is (an object, a number), other texts are filled as text options are.
function fillValues(v, msg) {
  if (Array.isArray(v)) return v.map(x => fillValues(x, msg));
  if (isObj(v)) return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, fillValues(x, msg)]));
  if (typeof v !== 'string') return v;
  const one = /^\{([\w.@-]+)\}$/.exec(v);
  if (one) { const [x, ok] = lookup(msg, one[1]); return ok ? x : null; }
  return fillTpl(v, msg);
}
const num = (v, def) => { const [n, ok] = toNum(v); return ok && !(typeof v === 'boolean') ? n : def; };

// array is the array at a path in the latest message (or the options).
function array(md, p) {
  if (typeof p !== 'string' || !p) return [];
  const v = read(md, p)[0];
  return Array.isArray(v) ? v : [];
}

// listRows are a table's or list's rows: the array at its "rows" path, or with "*" the kept messages, newest first,
// only the newest of each value of its "unique" path when it has one; then those its "where" lets through, each of
// its paths' values being what it asks (wanted), but for an empty one (an option without a value).
function listRows(spec, md) {
  const w = Object.entries(isObj(spec.where) ? spec.where : {}).filter(([, v]) => isSet(v));
  const keep = list => w.length ? list.filter(r => w.every(([p, want]) => wanted(get(r, p), want))) : list;
  if (spec.rows !== '*') return keep(array(md, spec.rows));
  const out = [], seen = new Set(), u = str(spec.unique);
  for (let i = md.msgs.length - 1; i >= 0; i--) {
    if (u) {
      const k = stable(get(md.msgs[i], u));
      if (seen.has(k)) continue;
      seen.add(k);
    }
    out.push(md.msgs[i]);
  }
  return keep(out);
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

// keyOf is the field of a history key named by its column in a where or each, for the field it splits: mount of
// filesystems/used is filesystems/mount.
const keyOf = (field, col) => field.includes('/') ? field.slice(0, field.indexOf('/') + 1) + col : col;
const matches = (kp, field, where) => Object.entries(isObj(where) ? where : {}).every(([c, want]) => Object.hasOwn(kp.key, keyOf(field, c)) && kp.key[keyOf(field, c)] === raw(want));

// pointsOf is a field's points over the range: of the key values in where, or over all of them (over).
function pointsOf(md, field, where) {
  if (!isObj(where) || !Object.keys(where).length) return over(md, field);
  return (md.keyed[field] || []).find(kp => matches(kp, field, where))?.pts || [];
}

// eachOf are a field's points for each value of the key named by its column, among those of where, by that value.
function eachOf(md, field, col, where) {
  const k = keyOf(field, col), list = (md.keyed[field] || []).filter(kp => Object.hasOwn(kp.key, k) && matches(kp, field, where));
  return list.sort((a, b) => a.key[k] < b.key[k] ? -1 : a.key[k] > b.key[k] ? 1 : 0);
}

const MAX_SERIES = 32; // a chart draws this many series, and says how many more it left out

// seriesSpecs are a chart's series: keys, or objects, the series option being one of them too, where one with "keys"
// (a path to a list, like opt.metrics) stands for a series of each key in it, labeled by its "labels", else by the
// option's list.
export function seriesSpecs(spec, md) {
  const list = Array.isArray(spec.series) ? spec.series : isObj(spec.series) ? [spec.series] : [];
  return list.flatMap(s => {
    if (typeof s === 'string') return [{ key: s }];
    if (!isObj(s)) return [];
    if (typeof s.keys !== 'string') return [s];
    const { keys, labels, ...rest } = s, v = read(md, keys)[0];
    return (Array.isArray(v) ? v : []).map(k => ({ ...rest, key: raw(k), label: str(isObj(labels) ? labels[raw(k)] : '') || optLabel(md, keys, raw(k)) || raw(k) }));
  });
}

// historyKeys are the history keys a layout splits the history by (a series' or an element's where and each, a list
// from history:), and the fields it reads so: what to ask /api/history with keys for.
export function historyKeys(layout, md) {
  const keys = [], fields = [], add = (list, s) => s && !list.includes(s) && list.push(s);
  const split = sp => {
    const field = str(sp.key) || str(sp.value), w = isObj(sp.where) ? sp.where : {};
    for (const c of Object.keys(w).sort()) add(keys, keyOf(field, c));
    if (str(sp.each)) add(keys, keyOf(field, str(sp.each)));
    if (Object.keys(w).length || str(sp.each)) add(fields, field);
  };
  for (const d of md.decls) if (String(d.from).startsWith('history:')) add(keys, d.from.slice(8));
  const walk = list => (list || []).filter(isObj).forEach(el => {
    el = withOpts(el, md.opts);
    if (el.element === 'chart' && !str(el.rows)) seriesSpecs(el, md).forEach(split);
    if (['sparkline', 'statusHistory', 'histogram'].includes(el.element)) split(el);
    if (CONTAINERS.has(el.element)) walk(Array.isArray(el.items) ? el.items : []);
  });
  walk(layout);
  return { keys, fields };
}

function chart(e, spec, md) {
  const specs = seriesSpecs(spec, md);
  const rows = array(md, spec.rows);
  const draw = sp => ({ ...sp, key: undefined, where: undefined, each: undefined }); // its other options (type, band, color…) for the drawing
  const series = (sp, extra) => ({ label: str(sp.label) || str(sp.key), ...sp.tone && { tone: str(sp.tone) }, ...sp.unit && { unit: str(sp.unit) }, ...sp.axis && { axis: str(sp.axis) }, spec: draw(sp), ...extra });
  if (rows.length) { // rows in the message, like a forecast: x and a value per key
    const xk = str(spec.x) || 'x';
    e.labels = rows.map(r => formatAs(get(r, xk), str(spec.xFormat)));
    e.series = specs.map(sp => series(sp, { points: rows.map((r, i) => { const [n, ok] = toNum(get(r, str(sp.key))); return [i, ok ? n : NaN]; }) }));
    return;
  }
  if (!(Array.isArray(spec.series) && spec.series.length) && !isObj(spec.series)) for (const k of Object.keys(md.hist).sort()) specs.push({ key: k }); // every field of the history (not when keys picked none)
  e.series = specs.flatMap(sp => {
    const base = series(sp);
    if (!str(sp.each)) return [{ ...base, points: pointsOf(md, str(sp.key), sp.where) }];
    return eachOf(md, str(sp.key), str(sp.each), sp.where).map(kp => ({ ...base, label: fillTpl(str(sp.label) || `{${str(sp.each)}}`, kp.short), points: kp.pts }));
  });
  if (e.series.length > MAX_SERIES) {
    e.cut = e.series.length - MAX_SERIES;
    e.series = e.series.slice(0, MAX_SERIES);
  }
  e.type ??= 'line';
}

// table fills a table from an array of objects (rows) or an array per column.
function table(e, spec, md) {
  const cols = Array.isArray(spec.columns) ? spec.columns : [], rows = listRows(spec, md);
  let parallel = 0;
  e.columns = cols.map((c, i) => {
    const m = isObj(c) ? c : {};
    if (str(m.value)) parallel = Math.max(parallel, array(md, m.value).length);
    return { key: str(m.key) || 'c' + i, label: typeof m.label === 'string' ? m.label : str(m.key), unit: str(m.unit), type: Array.isArray(m.buttons) ? 'buttons' : str(m.type), ...num(m.digits) != null && { digits: num(m.digits) }, ...m.menu === true && { menu: true } };
  });
  if (!cols.length) e.columns = [...new Set(rows.filter(isObj).flatMap(r => Object.keys(r)))].sort().map(k => ({ key: k, label: k, unit: '', type: '' })); // every row's keys: a records row leaves out its empty columns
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
    e.rows = rows.map(r => Object.fromEntries(e.columns.map((c, i) => [c.key, Array.isArray(cols[i]?.buttons) ? rowButtons(cols[i].buttons, r, md) : cell(c, isObj(cols[i]) ? cols[i] : null, get(r, c.key))])));
    e.columns.forEach((c, i) => { // a badge's tone by its value (a layout's tones), kept by the text it shows
      if (!isObj(cols[i]?.tones)) return;
      rows.forEach((r, j) => {
        const t = mapped(cols[i].tones, get(r, c.key)), s = e.rows[j][c.key];
        if (t !== undefined && s != null) (c.tones ||= {})[String(s)] = t; // as ui.table looks it up
      });
    });
    const linked = e.columns.filter((c, i) => typeof cols[i]?.link === 'string');
    if (linked.length) e.links = rows.map(r => Object.fromEntries(linked.map(c => [c.key, linkOf(cols[e.columns.indexOf(c)].link, r)]))); // each row's, by column ('' for none): on screens only
  }
}

// linkOf is a table cell's link, from its column's link template and its row: each {path}'s value URL-encoded into
// it (one {path} alone is the value as it is), and only a path on this site or an http(s) URL; '' for none, also when
// a value is missing.
function linkOf(tpl, row) {
  let ok = true;
  const one = /^\{[\w.@-]+\}$/.test(tpl);
  const url = tpl.replace(/\{([\w.@-]+)(?:\|(\w+))?\}/g, (_, p, how) => {
    const [v, found] = lookup(row, p);
    if (!found || v == null) ok = false;
    const s = !ok ? '' : how ? formatAs(v, how) : raw(v);
    return one ? s : encodeURIComponent(s);
  });
  // no other scheme (javascript:), nor //host or /\host, nor tabs and line breaks a browser would drop to make one
  return ok && /^(https?:\/\/|\/(?![\/\\]))/i.test(url) && !/[\\\x00-\x1f\x7f]/.test(url) ? url : '';
}

// rowButtons are a row's buttons, in a table's column of them: their texts, args and "when" read the row (opt.<key>
// still the options).
const rowButtons = (list, r, md) => list.filter(isObj).map(b => build({ ...b, element: 'button' }, { ...md, msgs: [r], times: [0] })).filter(Boolean);

const LEVELS = { critical: 'error', error: 'error', warn: 'warn', warning: 'warn', info: 'info', debug: 'debug', trace: 'debug' };
// A logs element's levels, for its level filter and counts, lowest first: a line of any other level (notice,
// unknown, none) counts as info.
const RANKS = ['debug', 'info', 'warn', 'error'];
const rankOf = lv => { const i = RANKS.indexOf(LEVELS[String(lv ?? '').toLowerCase()]); return i < 0 ? 1 : i; };
const COUNTS = [['error', 'Errors', 'bad'], ['warn', 'Warnings', 'warn'], ['info', 'Info', 'accent'], ['debug', 'Debug', 'neutral']];
const COUNT_BARS = 60; // a logs element's counts: this many bars over the range at most
const LABEL_NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;
const isSet = v => typeof v === 'string' ? v !== '' && v !== '—' : v != null; // an option with no value yet writes —

// logFilter is what a logs element lets through, from its options (their {opt.…} in already): where (label → the
// value it must have), level (the lowest shown: error, warn, info or debug; anything else, every level) and search
// (text the line holds, in any case), and the newest limit of them (none: all).
function logFilter(spec) {
  const where = Object.entries(isObj(spec.where) ? spec.where : {}).filter(([, v]) => isSet(v)).map(([k, v]) => [k, raw(v)]).sort((a, b) => a[0] < b[0] ? -1 : 1);
  const level = RANKS.includes(str(spec.level)) ? str(spec.level) : '', search = isSet(spec.search) ? raw(spec.search) : '';
  const [n, ok] = toNum(spec.limit);
  return { where, level, search, limit: ok && n >= 1 ? Math.floor(n) : 0 };
}

// logQuery is the LogQL of a logs element's lines in the log store: the feed's (a */ feed's: its module's, every
// machine's), with its filter's labels, levels and search. Go's logQuery makes the same text.
export function logQuery(feed, f) {
  const [src, name] = String(feed).split('/');
  if (!feed || name == null) return '';
  const q = JSON.stringify, m = [src === '*' ? `module=${q(name)}` : `feed=${q(feed)}`];
  for (const [k, v] of f.where) if (LABEL_NAME.test(k)) m.push(`${k}=${q(v)}`);
  if (f.level === 'error') m.push('level=~"critical|error"');
  if (f.level === 'warn') m.push('level=~"critical|error|warn"');
  if (f.level === 'info') m.push('level!~"debug|trace"');
  return `{${m.join(', ')}}` + (f.search ? ` |~ ${q('(?i)' + f.search.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'))}` : '');
}

// countSteps are a logs element's bars over md's range: their length in ms (whole seconds, as the log store counts)
// and how many.
export const countSteps = md => {
  const step = Math.max(1000, Math.ceil((md.to - md.from) / COUNT_BARS / 1000) * 1000);
  return [step, md.to > md.from ? Math.ceil((md.to - md.from) / step) : 0];
};

// logsElem fills a logs element: its lines (a log module's kept lines, { ts, line, level, labels }, oldest first, as
// its filter lets them through), each with its source (the labels named, those it has: "a|b" the first of those),
// and its counts by level over the range, from the log store's (md.volume, by its query) or else its lines'. style
// says which it shows: lines (the default), counts, or both.
function logsElem(e, spec, md) {
  const f = logFilter(spec), style = ['counts', 'both'].includes(str(spec.style)) ? str(spec.style) : 'lines';
  const srcs = (Array.isArray(spec.source) ? spec.source : [spec.source]).map(str).filter(Boolean).map(s => s.split('|'));
  const all = md.msgs.map((m, i) => {
    const obj = isObj(m) ? m : null, labels = isObj(obj?.labels) ? obj.labels : {};
    const has = k => labels[k] != null && raw(labels[k]) !== '';
    if (obj && obj.line == null) return null; // not a line: a receiver's counts, kept beside its lines
    return {
      t: md.times[i], text: obj ? raw(obj.line ?? '') : stable(m) || 'null', rank: rankOf(obj?.level), labels,
      level: typeof obj?.level === 'string' ? LEVELS[obj.level.toLowerCase()] || '' : '',
      source: srcs.map(alt => alt.find(has)).filter(Boolean).map(k => raw(labels[k])).join(' '),
    };
  }).filter(Boolean).map((l, i) => [l, i]).sort((a, b) => a[0].t - b[0].t || a[1] - b[1]).map(x => x[0]);
  const want = f.search.toLowerCase(), minRank = RANKS.indexOf(f.level);
  const lines = all.filter(l => l.rank >= minRank && f.where.every(([k, v]) => raw(l.labels[k] ?? '') === v) && (!want || l.text.toLowerCase().includes(want)));
  e.style = style;
  e.query = md.feed ? logQuery(md.feed, f) : '';
  delete e.search;
  if (f.search) e.search = f.search;
  e.lines = style === 'counts' ? [] : lines.slice(f.limit ? -f.limit : 0).map(({ t, text, level, source }) => ({ t, text, level, source }));
  if (style === 'lines') return;
  const [step, n] = countSteps(md), by = COUNTS.map(() => new Array(n).fill(0)), vol = md.volume[e.query];
  const add = (rank, k, v) => k >= 1 && k <= n && (by[3 - rank][k - 1] += v);
  if (isObj(vol) && vol.kind === 'series') { // the store's, with no series when it counted none
    for (const s of Array.isArray(vol.series) ? vol.series : []) for (const p of Array.isArray(s?.points) ? s.points : []) add(rankOf(s.labels?.level), Math.round((num(p?.t, NaN) / 1e6 - md.from) / step), num(p?.v, 0));
  } else for (const l of lines) if (l.t) add(l.rank, Math.ceil((l.t - md.from) / step), 1);
  e.counts = COUNTS.map(([level, label, tone], i) => ({ level, label, tone, points: by[i].map((v, k) => [md.from + (k + 1) * step, v]) })).filter((s, i) => by[i].some(v => v > 0));
}

// logQueries are the queries of a layout's logs elements drawn now, with how many lines each wants (0: all) and
// whether it shows counts: what a dashboard asks the log store for.
export function logQueries(layout, md) {
  const out = [];
  const walk = list => (list || []).filter(isObj).forEach(el => {
    if (!shows(el, md)) return;
    if (CONTAINERS.has(el.element)) return walk(el.items);
    if (el.element !== 'logs' || !md.feed) return;
    const s = withOpts(el, md.opts), f = logFilter(s), query = logQuery(md.feed, f);
    if (query && !out.some(x => x.query === query)) out.push({ query, limit: f.limit, counts: ['counts', 'both'].includes(str(s.style)) });
  });
  walk(layout);
  return out;
}

// KIND_ICONS are the icons of a network's nodes by their kind, when they name none.
export const KIND_ICONS = {
  router: 'router', switch: 'switch', ap: 'access-point', firewall: 'firewall', server: 'server', pc: 'desktop', laptop: 'laptop',
  printer: 'printer', phone: 'smartphone', iot: 'cpu', nas: 'nas', camera: 'camera', isp: 'globe', unknown: 'help',
};
// NODE and LINK are what a network's nodes and links read from their rows, unless its node and link say otherwise.
export const NODE = { id: '{id}', label: '{name}', sub: '{ip}', icon: '{icon}', kind: '{kind}', tone: '{tone}', hidden: 'hidden', feed: '{tied}' }; // feed: the feed a node is tied to (records keep "feed" for their own)
export const LINK = { id: '{id}', from: '{from}', to: '{to}', label: '', kind: '{kind}', tone: '{tone}', hidden: 'hidden', guess: 'guess', fromPort: '{from_port}', toPort: '{to_port}' };
export const MAIN_VIEW = 'Main';

// itemVal is a node's or link's value from its row by a template: one {path} is the value itself, as text ('' when
// missing), so ids keep their digits; anything else is filled in as texts are ('' for a lone —).
export function itemVal(tpl, row) {
  if (typeof tpl !== 'string' || !tpl) return '';
  const one = /^\{([\w.@-]+)\}$/.exec(tpl);
  if (one) {
    const [v, ok] = lookup(row, one[1]);
    return !ok || v == null ? '' : raw(v);
  }
  const s = fillTpl(tpl, row);
  return s === '—' ? '' : s;
}
// isTrue is how a hidden column reads: true, 1 or "true".
export const isTrue = v => v === true || v === 1 || v === 'true';

// levelOf is the tone a value has passed by a field's warn and bad, as ui.level: higher is worse, unless bad is
// below warn.
function levelOf(v, f) {
  const [n, ok] = toNum(v), warn = num(f.warn), bad = num(f.bad);
  if (!ok || typeof v === 'boolean') return '';
  const up = !(warn != null && bad != null && bad < warn), past = t => t != null && (up ? n >= t : n <= t);
  return past(bad) ? 'bad' : past(warn) ? 'warn' : '';
}
const worst = tones => tones.includes('bad') ? 'bad' : tones.includes('warn') ? 'warn' : '';

// graph is a network element's nodes and links (docs/modules.md, Layouts): rows read by the node and link templates,
// with the positions of its view, the stat lines of its fields from the metrics' rows by id, and the hidden nodes and
// the views there are. own holds rows by path that replace what the path reads (the browser's records, fresher).
// spec has its {opt.…} filled in already. Go's graph makes the same.
export function graph(spec, md, own) {
  const rowsOf = p => (own?.has(p) ? own.get(p) : array(md, p)).filter(isObj);
  const T = { ...NODE, ...isObj(spec.node) ? spec.node : {} }, L = { ...LINK, ...isObj(spec.link) ? spec.link : {} };
  const view = str(spec.view) && str(spec.view) !== '—' ? str(spec.view) : MAIN_VIEW;
  const at = new Map(), hide = new Set(), views = [];
  for (const r of rowsOf(spec.positions)) {
    const v = raw(r.view ?? ''), id = raw(r.element ?? '');
    if (v && !views.includes(v)) views.push(v);
    if (v !== view || !id) continue;
    const [x, okx] = toNum(r.x), [y, oky] = toNum(r.y);
    if (isTrue(r.hidden)) hide.add(id);
    else if (okx && oky && typeof r.x !== 'boolean' && typeof r.y !== 'boolean') at.set(id, [Math.min(1, Math.max(0, x)), Math.min(1, Math.max(0, y))]);
  }
  const byId = p => {
    const m = new Map();
    for (const r of rowsOf(p)) if (r.id != null && !m.has(raw(r.id))) m.set(raw(r.id), r);
    return m;
  };
  const fields = list => (Array.isArray(list) ? list : []).filter(f => isObj(f) && str(f.key) && shows(f, md));
  const from = (key, ...rows) => rows.find(x => x && lookup(x, key)[0] != null); // the metrics' row, else the item's own
  const line = (f, ...rows) => { // a field's stat line, or null without a value
    const r = from(str(f.key), ...rows);
    if (!r) return null;
    const v = lookup(r, str(f.key))[0], tone = levelOf(v, f);
    return { label: str(f.label) || str(f.key), text: withUnit(formatAs(v, str(f.format)), str(f.unit)), ...tone && { tone } };
  };
  const toned = (tpl, r) => {
    const t = itemVal(tpl.tone, r), m = mapped(tpl.tones, t);
    return m !== undefined ? m : t;
  };
  const nstats = byId(spec.nodeStats), nfields = fields(spec.nodeFields), nodes = [], hidden = [], seen = new Set();
  for (const r of rowsOf(spec.nodes)) {
    const id = itemVal(T.id, r);
    if (!id || seen.has(id)) continue;
    seen.add(id);
    const n = { id, label: itemVal(T.label, r) || id };
    for (const k of ['sub', 'kind', 'icon']) if (itemVal(T[k], r)) n[k] = itemVal(T[k], r);
    if (!n.icon && n.kind) n.icon = KIND_ICONS[n.kind] || KIND_ICONS.unknown;
    const gone = typeof T.hidden === 'string' && T.hidden && isTrue(lookup(r, T.hidden)[0]);
    if (gone || hide.has(id)) {
      hidden.push({ id, label: n.label, why: gone ? 'deleted' : 'view' });
      continue;
    }
    if (at.has(id)) [n.x, n.y] = at.get(id);
    n.stats = nfields.map(f => line(f, nstats.get(id), r)).filter(Boolean);
    const tone = toned(T, { ...r, ...nstats.get(id) }) || worst(n.stats.map(s => s.tone)); // its metrics' values win, like a state
    if (tone) n.tone = tone;
    nodes.push(n);
  }
  const lstats = byId(spec.linkStats), lfields = fields(spec.linkFields), flow = str(spec.flow), links = [], shown = new Set(nodes.map(n => n.id));
  for (const r of rowsOf(spec.links)) {
    const a = itemVal(L.from, r), b = itemVal(L.to, r);
    if (a === b || !shown.has(a) || !shown.has(b) || typeof L.hidden === 'string' && L.hidden && isTrue(lookup(r, L.hidden)[0])) continue;
    const l = { id: itemVal(L.id, r) || `${a}|${b}`, from: a, to: b }, st = lstats.get(l.id);
    const ls = lfields.map(f => [f, line(f, st, r)]).filter(x => x[1]); // a link's stat lines are its label, each with its field's label, if it has one
    const label = [itemVal(L.label, r), ...ls.filter(([f]) => f.tip !== true).map(([f, x]) => str(f.label) ? `${x.label} ${x.text}` : x.text)].filter(Boolean).join(' · ');
    if (label) l.label = label;
    const tips = ls.filter(([f]) => f.tip === true).map(x => x[1]); // fields only the hover readout shows
    if (tips.length) l.tips = tips;
    if (itemVal(L.kind, r)) l.kind = itemVal(L.kind, r);
    if (typeof L.guess === 'string' && L.guess && isTrue(lookup(r, L.guess)[0])) l.guess = true; // its kind is only likely
    const tone = toned(L, { ...r, ...st }) || worst(ls.map(x => x[1].tone));
    if (tone) l.tone = tone;
    const fr = flow && from(flow, st, r), [v, ok] = fr ? toNum(lookup(fr, flow)[0]) : [0, false];
    if (ok && typeof lookup(fr, flow)[0] !== 'boolean') l.value = v;
    links.push(l);
  }
  if (!views.includes(view)) views.push(view);
  return { view, views, nodes, links, hidden };
}
