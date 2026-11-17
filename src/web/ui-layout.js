// ui-layout.js: ui.layout(spec, ctx) draws a module's layout (docs/modules.md, Layouts) with the ui.js elements, live.
// What each element shows comes from layout-data.js, the same reading reports make; this file only draws it.
// ui.js re-exports this file, and this file imports ui.js back, so it only uses those imports inside functions.
//
//   const view = ui.layout(manifest.layout, widget);   // widget: { feed, manifest, canControl, act, range }
//   view.push(message, feed);                          // a message came: values follow it
//   view.range({ from, to });                          // history-backed elements load the range's history
import * as ui from './ui.js';
import { modData, build, shows, msgTime, toNum, fmtVal, CONTAINERS, INTERACTIVE } from './layout-data.js';

const HISTORY = new Set(['chart', 'sparkline', 'statusHistory', 'histogram']);
const isObj = v => v !== null && typeof v === 'object' && !Array.isArray(v);

// layout draws spec, a list of elements (or one), for ctx: the widget it's in, or anything with its feed, its
// module's manifest (keep, logs, actions), canControl, act(name, args) and range. The element it returns has
// push(message, feed) for each message, range(r) when the time range changes, and set(data) to show data of your own:
// { msgs, history, from, to } as layout-data.js's modData takes it.
export function layout(spec, ctx = {}) {
  spec = [].concat(spec || []).filter(isObj);
  const feeds = new Map(); // feed → its kept messages, oldest first
  let given = null, history = null, fields = new Set(), live = [], range = null, queued = 0, seq = 0;
  const env = { ctx, notes: null, charts: new Set() }; // notes: the dashboard's annotations, for the time charts drawn
  const top = spec.map(s => slot(s, env, [new Map()]));
  const el = ui.col(...top.map(s => s.node));
  el.classList.add('ui-layout');
  const span = () => range || ctx.range || { from: Date.now() - 36e5, to: Date.now() };
  const refresh = () => {
    queued = 0;
    const r = span(), md = modData(given || {
      msgs: [...feeds.values()].flat(), from: r.from, to: r.to, logs: !!ctx.manifest?.logs,
      history: history && { points: [...history.points || [], ...live] },
    });
    for (const s of top) s.update(md);
  };
  const later = () => queued ||= requestAnimationFrame(refresh);
  // History, for charts, sparklines, status history and histograms: what reports read, over the dashboard's range.
  const any = (list, fn) => list.some(s => fn(s) || CONTAINERS.has(s.element) && Array.isArray(s.items) && any(s.items.filter(isObj), fn));
  const wants = list => any(list, s => HISTORY.has(s.element));
  // The dashboard's annotations, on time charts as on query panels' (and in reports); a guest may not read them.
  const notes = async () => {
    const r = span();
    if (given || !ctx.dashboard || !any(spec, s => s.element === 'chart' && !s.rows && s.annotations !== false)) return;
    const list = await ui.annotations(r.from, r.to, { dashboard: ctx.dashboard }).catch(() => null);
    if (!list || r !== span()) return;
    env.notes = list;
    for (const c of env.charts) el.contains(c) ? c.setAnnotations(list) : env.charts.delete(c);
  };
  const load = async () => {
    const r = span(), feed = ctx.feed, mine = ++seq;
    if (given || !feed || feed.startsWith('*/') || !wants(spec)) return;
    try {
      const res = await fetch('/api/history?' + new URLSearchParams({ feed, from: Math.floor(r.from / 1000), to: Math.ceil(r.to / 1000), points: 300 }));
      if (!res.ok || mine !== seq) return;
      history = await res.json();
      fields = new Set((history.points || []).flatMap(p => Object.keys(p.v || {})));
      live = [];
      later();
    } catch {
      // no history (the log database is off): kept messages instead
    }
  };
  el.push = (msg, feed = '') => {
    const list = feeds.get(feed) || [];
    list.push(msg);
    feeds.set(feed, list.slice(-Math.max(1, ctx.manifest?.keep || 1)));
    if (fields.size && isObj(msg)) { // the latest readings join the history until it's loaded again
      const v = {};
      for (const f of fields) {
        const x = f.split('.').reduce((o, k) => o?.[k], msg);
        if (typeof x === 'number') v[f] = [x];
      }
      live = [...live, { t: (msgTime(msg) || Date.now()) / 1000, v }].slice(-1000);
    }
    later();
    return el;
  };
  el.range = r => {
    range = r;
    load();
    notes();
    later();
    return el;
  };
  el.set = data => {
    given = data;
    later();
    return el;
  };
  refresh();
  load();
  notes();
  return el;
}

// may says whether the viewer may press one of the module's actions: the dashboard sends only those.
const may = (ctx, name) => !!ctx.canControl && ctx.manifest?.actions?.some(a => a.name === name);

// slot is one element of a layout where it stands on the page: update(md) draws it again when its data changed, in
// place when only its values did, and leaves a placeholder while its "when" is false. forms are the inputs of the
// rows, columns and grids it's in, by their arg, which feed the buttons there.
function slot(spec, env, forms) {
  const ctx = env.ctx;
  const s = { node: document.createComment(spec.element || '') };
  const swap = n => {
    s.node.replaceWith(n);
    s.node = n;
  };
  if (CONTAINERS.has(spec.element)) {
    const inner = [...forms, new Map()];
    const kids = (Array.isArray(spec.items) ? spec.items : []).filter(isObj).map(k => slot(k, env, inner));
    const els = kids.map(k => k.node);
    const box = spec.element === 'grid' ? ui.grid(+spec.n || 2, ...els) : ui[spec.element](...spec.gap != null ? [{ gap: spec.gap }] : [], ...els);
    s.update = md => {
      const on = shows(spec, md);
      if (on) kids.forEach(k => k.update(md));
      if (on !== (s.node === box)) swap(on ? box : document.createComment(spec.element));
    };
    return s;
  }
  let last = null, key;
  s.update = md => {
    let n = build(spec, md);
    if (INTERACTIVE.has(n?.element) && !(ctx.canControl && (n.element !== 'button' || may(ctx, n.action)))) n = null; // only for viewers who may press
    const k = JSON.stringify(n);
    if (k === key) return;
    key = k;
    if (!n) {
      last = null;
      if (s.node.nodeType === 1) swap(document.createComment(spec.element || ''));
      return;
    }
    const d = KINDS[n.element];
    try {
      if (last && d?.set && sameBut(last, n, d.live || []) && d.set(s.node, n) !== false) return void (last = n);
      swap(d ? d.make(n, spec, env, forms) : ui.empty(`No element called ${n.element}`));
      last = n;
    } catch (err) {
      console.error(err);
      swap(ui.empty(`${n.element}: ${err.message}`));
      last = null; // drawn again from the start next time
    }
  };
  return s;
}

const sameBut = (a, b, keys) => {
  const strip = x => JSON.stringify(Object.fromEntries(Object.entries(x).filter(([k]) => !keys.includes(k))));
  return strip(a) === strip(b);
};
const num = v => { const [n, ok] = toNum(v); return ok ? n : null; };
const fill = n => ({ ...n, height: n.height ?? 'fill' }); // as in reports, charts and lists share the card's height

// Charts take rows: an x and a value per series. Times are Dates; a chart of rows in the message has its labels.
function chartRows(n) {
  if (n.labels) return n.labels.map((x, i) => Object.fromEntries([['x', x], ...n.series.map((s, j) => [`s${j}`, numOrNull(s.points[i]?.[1])])]));
  const at = new Map();
  n.series.forEach((s, j) => s.points.forEach(([t, v]) => {
    if (!at.has(t)) at.set(t, { x: new Date(t) });
    at.get(t)[`s${j}`] = numOrNull(v);
  }));
  return [...at.keys()].sort((a, b) => a - b).map(t => at.get(t));
}
const numOrNull = v => Number.isFinite(v) ? v : null;

const listItem = r => ({
  label: r.label ?? '', sub: r.sub && r.sub !== '—' ? r.sub : undefined, value: r.value != null ? fmtVal(r.value) : undefined, icon: r.icon,
  ...'tone' in r && { tone: r.tone === true ? 'good' : r.tone === false ? 'off' : r.tone || 'off' },
});

// A table's columns: plain ones (and time ones, written already) write their cells as reports do, with their unit.
const columnsOf = n => n.columns.map(c => ({
  ...c, label: c.label || c.key, ...!c.type || c.type === 'time' ? { format: v => fmtVal(v, c.digits ?? -1, c.unit) } : {},
}));

// input is a select or an input: its value feeds the buttons of the rows, columns and grids it's in. It follows its
// "value" path until the viewer changes it.
function input(n, forms, make) {
  let touched = false;
  const control = make(() => (touched = true));
  for (const f of forms) f.set(n.arg, () => control.value);
  const el = n.label ? ui.field(n.label, control) : control;
  el.follow = v => touched || control.set(v);
  return el;
}

// KINDS: how each element is drawn from what layout-data.js gives it. make draws it; set updates it in place when only
// the keys in live changed (returning false to draw it again).
const KINDS = {
  text: { make: n => ui.text(n.text ?? '', n), live: ['text', 'tone'], set: (el, n) => el.set(n.text ?? '', n.tone ?? null) },
  markdown: { make: n => ui.markdown(n.text ?? '', n) },
  label: { make: n => ui.label(n.text ?? '', n.icon) },
  stat: { make: n => ui.stat(n.value ?? null, { ...n, unit: n.value == null ? '' : n.unit }), live: ['value', 'sub'], set: (el, n) => n.value != null && el.set(n.value, { sub: n.sub }) },
  bar: { make: n => ui.bar(num(n.value), n), live: ['value', 'detail'], set: (el, n) => el.set(num(n.value), n.detail) },
  stackedBar: {
    make: n => ui.stackedBar(KINDS.stackedBar.parts(n), n), live: ['parts'], set: (el, n) => el.set(KINDS.stackedBar.parts(n)),
    parts: n => n.parts.map(p => ({ label: p.label, value: num(p.value) ?? 0, tone: p.tone || undefined })),
  },
  gauge: { make: n => ui.gauge(num(n.value), n), live: ['value'], set: (el, n) => el.set(num(n.value)) },
  indicator: { make: n => ui.indicator(n.tone || n.value, n), live: ['value', 'tone', 'label'], set: (el, n) => el.set(n.tone || n.value, n.label ?? '') },
  badge: { make: n => ui.badge(n.text ?? '', n.tone || 'neutral', n), live: ['text', 'tone'], set: (el, n) => el.set(n.text ?? '', n.tone || 'neutral') },
  keyValue: {
    make: n => ui.keyValue(KINDS.keyValue.obj(n)), live: ['rows'], set: (el, n) => el.set(KINDS.keyValue.obj(n)),
    obj: n => Object.fromEntries(n.rows.map(r => [r.label, r.value])),
  },
  table: { make: n => ui.table(columnsOf(n), n.rows, n), live: ['rows'], set: (el, n) => el.set(n.rows) },
  list: { make: n => ui.list(n.rows.map(listItem), n), live: ['rows'], set: (el, n) => el.set(n.rows.map(listItem)) },
  chart: {
    make: (n, spec, env) => {
      const timed = !n.labels && n.annotations !== false, c = ui.chart(chartRows(n), {
        ...fill(n), x: 'x', xFormat: undefined, // the labels are written already
        series: n.series.map((s, i) => ({ ...isObj(spec.series?.[i]) ? spec.series[i] : {}, key: `s${i}`, label: s.label, tone: s.tone, unit: s.unit, axis: s.axis })),
        annotations: timed ? env.notes || [] : undefined,
      });
      if (timed) env.charts.add(c);
      return c;
    },
    live: ['series', 'labels'], set: (el, n) => el.set(chartRows(n)),
  },
  sparkline: { make: n => ui.sparkline(n.points.map(p => p[1]), { ...n, keep: n.keep ?? Infinity }), live: ['points'], set: (el, n) => el.set(n.points.map(p => p[1])) },
  columns: {
    make: n => ui.columns(n.values.map(numOrNull), { ...n, labels: n.labels.length ? n.labels : undefined }),
    live: ['values'], set: (el, n) => el.set(n.values.map(numOrNull)),
  },
  histogram: { make: n => ui.histogram(n.values, fill(n)), live: ['values'], set: (el, n) => el.set(n.values) },
  stateTimeline: { make: n => ui.stateTimeline(n.rows, fill(n)), live: ['rows'], set: (el, n) => el.set(n.rows) },
  statusHistory: { make: n => ui.statusHistory(n.rows, fill(n)) },
  worldMap: { make: n => ui.worldMap(n.regions ?? n.points ?? {}, fill(n)), live: ['regions', 'points'], set: (el, n) => el.set(n.regions ?? n.points ?? {}) },
  flame: { make: n => n.value ? ui.flame(n.value, fill(n)) : ui.empty('No profile'), live: ['value'], set: (el, n) => n.value && el.set ? void el.set(n.value) : false },
  logs: {
    make: n => ui.logs(KINDS.logs.lines(n), { ...fill(n), source: undefined }), live: ['lines'], set: (el, n) => el.set(KINDS.logs.lines(n)),
    lines: n => n.lines.map(l => ({ time: l.t || undefined, level: l.level || undefined, source: l.source || undefined, text: l.text })),
  },
  divider: { make: () => ui.divider() },
  empty: { make: n => ui.empty(n.text || 'Nothing to show') },
  // A button presses one of the module's actions with its args, and the values of the inputs beside it.
  button: {
    make: (n, spec, { ctx }, forms) => {
      const a = ctx.manifest.actions.find(x => x.name === n.action), form = forms.at(-1), text = m => m.label || a.label || m.action;
      let cur = n;
      const b = ui.button(text(n), () => {
        if (cur.confirm && !a.confirm && !confirm(typeof cur.confirm === 'string' ? cur.confirm : `${text(cur)}?`)) return; // an action that asks itself asks once
        const args = Object.fromEntries([...form].map(([k, get]) => [k, String(get() ?? '')]));
        return ctx.act(cur.action, { ...args, ...cur.args });
      }, { kind: n.kind || { bad: 'danger', accent: 'primary' }[n.tone], icon: n.icon, small: n.small });
      b.follow = m => {
        cur = m;
        b.lastChild.textContent = text(m); // its label, after the icon and the busy spinner
      };
      return b;
    },
    live: ['label', 'args'], set: (el, n) => void el.follow(n),
  },
  select: {
    make: (n, spec, ctx, forms) => input(n, forms, touch => ui.select(n.options || [], n.value ?? '', touch, { label: n.label, placeholder: n.placeholder })),
    live: ['value'], set: (el, n) => void el.follow(n.value ?? ''),
  },
  input: {
    make: (n, spec, ctx, forms) => input(n, forms, touch => ui.input(n.value ?? '', touch, { ...n, live: true })),
    live: ['value'], set: (el, n) => void el.follow(n.value ?? ''),
  },
};
KINDS.alertList = KINDS.list;
