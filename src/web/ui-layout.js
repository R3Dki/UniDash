// ui-layout.js: ui.layout(spec, ctx) draws a module's layout (docs/modules.md, Layouts) with the ui.js elements, live.
// What each element shows comes from layout-data.js, the same reading reports make; this file only draws it.
// ui.js re-exports this file, and this file imports ui.js back, so it only uses those imports inside functions.
//
//   const view = ui.layout(manifest.layout, widget);   // widget: { feed, module, manifest, kind, options, canControl, act, range }
//   view.push(message, feed);                          // a message came: values follow it
//   view.range({ from, to });                          // history-backed elements load the range's history
//   view.options(o);                                   // the card's options changed
//
// A layout that reads records:<table> loads those rows with ctx.records (app.js gives widgets one: list, put, remove,
// batch, canWrite, onChange) and loads a table again when the event stream says it changed.
import * as ui from './ui.js';
import { modData, feedMsgs, build, shows, msgTime, toNum, fmtVal, optList, historyKeys, recordTables, logQueries, countSteps, expand, CONTAINERS, INTERACTIVE } from './layout-data.js';
import { netElement } from './ui-netedit.js';
import { openForm } from './ui-form.js';

const HISTORY = new Set(['chart', 'sparkline', 'statusHistory', 'histogram']);
const isObj = v => v !== null && typeof v === 'object' && !Array.isArray(v);
const unitShown = (el, on) => {
  const u = el.querySelector(':scope > .v > small');
  if (u) u.hidden = !on;
  return el;
};

// optionFields are the fields setting a widget's options or choices (decls, as module.json declares them) from
// values (md is the data their lists come from): a list to pick from, buttons to press for several, a box for a
// number or text, a switch. set(key, value) hears of each change. The Edit dialog shows them too.
export function optionFields(decls, md, values, set) {
  return decls.map(d => {
    const v = values[d.key], label = d.label || d.key, items = optList(d, md);
    if (d.type === 'bool') return ui.toggle(label, !!v, x => set(d.key, x));
    if (d.type) return ui.field(label, ui.input(v ?? '', x => set(d.key, x), { type: d.type === 'number' ? 'number' : 'text', label }), d.hint);
    if (d.multiple) { // not a label: a click on its text would press the first button
      let cur = [].concat(v ?? []);
      const press = x => on => set(d.key, cur = on ? [...cur, x] : cur.filter(y => String(y) !== String(x)));
      return ui.h('div', { class: 'ui-field', role: 'group', 'aria-label': label }, ui.h('span', {}, label),
        ui.row(...items.map(([x, t]) => ui.toggleButton(t, cur.some(y => String(y) === String(x)), press(x)))), d.hint && ui.h('small', {}, d.hint));
    }
    return ui.field(label, ui.select(items, v, x => set(d.key, x), { label, placeholder: items.length ? undefined : 'No data yet' }), d.hint);
  });
}

// kindOf is the module's widget ctx shows: the one it names, else the first.
const kindOf = ctx => ctx.manifest?.widgets?.find(k => k.name === (ctx.kind || '')) || ctx.manifest?.widgets?.[0] || {};

// layout draws spec, a list of elements (or one), for ctx: the widget it's in, or anything with its feed, its
// module (the id) and manifest (keep, logs, actions, widgets with their options and choices), kind, options (the
// card's), canControl, act(name, args, feed) (feed: another of the module's, for a button that names one), range and
// records. The element it returns has push(message, feed) for each message, range(r)
// when the time range changes, options(o) when the card's options do, and set(data) to show data of your own:
// { msgs, history, records, from, to } as layout-data.js's modData takes it.
export function layout(spec, ctx = {}) {
  spec = expand([].concat(spec || []).filter(isObj), ctx.manifest?.elements); // a widget.js's own layout may use the module's custom elements
  const feeds = new Map(); // feed → its kept messages, oldest first
  let given = null, history = null, keyed = null, need = '', fields = new Set(), live = [], range = null, queued = 0, seq = 0, kseq = 0;
  let recs = {}; // table → the feed's rows of it, once loaded
  const heard = new Set(), rseq = {}; // the tables it follows; the latest load of each
  const env = { ctx, notes: null, charts: new Set() }; // notes: the dashboard's annotations, for the time charts drawn
  const top = spec.map(s => slot(s, env, [new Map()]));
  const el = ui.col(...top.map(s => s.node));
  el.classList.add('ui-layout');
  const span = () => range || ctx.range || { from: Date.now() - 36e5, to: Date.now() };
  // Choices: what this viewer picked, kept per card in this browser only, over the card's options.
  const kind = kindOf(ctx), choices = kind.choices || [], decls = [...kind.options || [], ...choices];
  const store = `unidash.choices.${ctx.dashboard || ''}.${ctx.cardId || ctx.feed + '.' + (ctx.kind || '')}`;
  let picks = {}, cardOpts = ctx.options;
  try { const p = JSON.parse(localStorage.getItem(store)); if (isObj(p)) picks = p; } catch { /* none kept, or no storage */ }
  const values = () => ({ ...isObj(cardOpts) ? cardOpts : {}, ...Object.fromEntries(choices.filter(d => Object.hasOwn(picks, d.key)).map(d => [d.key, picks[d.key]])) });
  const pick = (key, v) => {
    picks = { ...picks, [key]: v };
    try { localStorage.setItem(store, JSON.stringify(picks)); } catch { /* kept until the page closes */ }
    later();
  };
  env.pick = (key, v) => choices.some(d => d.key === key) && pick(key, v); // a network's view picked on it, when a choice picks it
  const bar = ui.row(), menu = ui.col(), corner = ui.button('', null, { icon: 'sliders', title: 'Choices', small: true });
  bar.classList.add('ui-choices');
  corner.classList.add('ui-choice-menu');
  const panel = ui.h('div', { class: 'ui-pop ui-popcard', popover: 'auto' }, menu);
  corner.addEventListener('click', ui._.toggler(corner, () => panel));
  if (choices.some(d => d.show !== 'menu')) el.prepend(bar);
  if (choices.some(d => d.show === 'menu')) el.prepend(corner);
  // In the bar a choice of several is a button saying what's picked, opening its buttons, so a long list doesn't push
  // the widget's content out of its card; kept across redraws, so its panel stays open while the viewer picks.
  // A choice from the data shows once the data has values of its own, not only its fixed items (like All units).
  const several = new Map(), offers = (d, md) => !d.from || optList(d, md).length > (d.options || []).length;
  const barField = (f, d, md) => {
    if (!d.multiple || d.type) return f;
    let s = several.get(d.key);
    if (!s) {
      const btn = ui.button('', null, { small: true }), panel = ui.h('div', { class: 'ui-pop ui-popcard', popover: 'auto' });
      btn.classList.add('ui-choice-several');
      btn.addEventListener('click', ui._.toggler(btn, () => panel));
      several.set(d.key, s = { btn, panel });
    }
    const cur = [].concat(md.opts[d.key] ?? []).map(String);
    const names = optList(d, md).filter(([x]) => cur.includes(String(x))).map(([, t]) => t);
    s.btn.textContent = `${d.label || d.key}: ${names.join(', ') || 'none'}`;
    s.btn.title = s.btn.textContent;
    s.panel.replaceChildren(f);
    return s.btn;
  };
  // Each choice is drawn again only when what it offers or shows changed, so a box being typed in stays while the
  // list beside it grows.
  const shownChoices = new Map(); // key → [what it showed, its element]
  const field = (d, md) => {
    const k = JSON.stringify([optList(d, md), md.opts[d.key]]), had = shownChoices.get(d.key);
    if (had?.[0] === k) return had[1];
    const f = optionFields([d], md, md.opts, pick)[0], e = d.show === 'menu' ? f : barField(f, d, md);
    shownChoices.set(d.key, [k, e]);
    return e;
  };
  const sync = (box, els) => {
    const cur = [...box.children];
    if (cur.length === els.length) els.forEach((e, i) => cur[i] !== e && cur[i].replaceWith(e));
    else box.replaceChildren(...els);
  };
  const drawChoices = md => {
    sync(bar, choices.filter(d => d.show !== 'menu' && offers(d, md)).map(d => field(d, md)));
    const inMenu = choices.filter(d => d.show === 'menu' && offers(d, md));
    sync(menu, inMenu.map(d => field(d, md)));
    corner.hidden = !inMenu.length;
  };
  const refresh = () => {
    queued = 0;
    const r = span(), md = modData({
      options: decls, values: values(), feed: ctx.feed, ...given || {
        msgs: withStored(feedMsgs(feeds, ctx.feed, !!ctx.manifest?.logs)), from: r.from, to: r.to, logs: !!ctx.manifest?.logs,
        history: (history || keyed) && { points: [...history ? [...history.points || [], ...live] : [], ...keyed?.points || []], keys: { ...history?.keys, ...keyed?.keys } },
        records: recs, recordKeys: Object.fromEntries(Object.entries(ctx.manifest?.records || {}).map(([t, x]) => [t, x?.key])), volume: Object.fromEntries([...stored].filter(([, x]) => x.volume).map(([q, x]) => [q, x.volume])),
      },
    });
    drawChoices(md);
    if (!given && ctx.manifest?.logs) for (const q of logQueries(spec, md)) loadLogs(q, md);
    env.md = md; // a network element reads it again with its own records' rows
    const n = JSON.stringify(historyKeys(spec, md));
    if (n !== need) {
      need = n;
      loadKeyed();
    }
    for (const t of given || !ctx.records ? [] : recordTables(spec, md)) {
      if (heard.has(t)) continue;
      heard.add(t);
      ctx.records.onChange(t, () => loadRecords(t));
      loadRecords(t);
    }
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
  // History split by its keys' values, for where, each and lists from history: (layout-data.js historyKeys).
  const loadKeyed = async () => {
    const r = span(), feed = ctx.feed, mine = ++kseq, n = JSON.parse(need || '{"keys":[]}');
    if (given || !feed || feed.startsWith('*/') || !n.keys.length) return;
    try {
      const q = { feed, from: Math.floor(r.from / 1000), to: Math.ceil(r.to / 1000), points: 300, keys: n.keys.join(), ...n.fields.length && { fields: n.fields.join() } };
      const res = await fetch('/api/history?' + new URLSearchParams(q));
      if (!res.ok || mine !== kseq) return;
      keyed = await res.json();
      later();
    } catch {
      // no history: those series stay empty
    }
  };
  // A log module's logs elements read the log store over the range, as their filters pick the lines: the newest it
  // has (more than the feed keeps, and older ones that match) and its counts by level, again when the range or the
  // filters change. Without it (a public dashboard's visitor) they read the kept lines alone; a snapshot answers from what it recorded (snapshot.js).
  const stored = new Map(); // query → { at, lines, volume }
  const loadLogs = async (q, md) => {
    const r = range || ctx.range;
    if (!r || !ctx.feed) return;
    const [step] = countSteps(md), at = `${r.from} ${r.to} ${q.limit} ${q.counts}`;
    if (stored.get(q.query)?.at === at) return;
    const mine = { at, lines: stored.get(q.query)?.lines || [] };
    stored.set(q.query, mine);
    const p = { q: q.query, from: (r.from / 1000).toFixed(3), to: (r.to / 1000).toFixed(3) };
    const ask = async (path, more) => {
      const res = await fetch(`/api/query${path}?` + new URLSearchParams({ ...p, ...more }));
      if (!res.ok) throw new Error(res.statusText);
      return res.json();
    };
    const [lines, volume] = await Promise.allSettled([ask('', { limit: Math.min(5000, q.limit || ctx.manifest.keep || 500) }), q.counts ? ask('/volume', { step: step / 1000 }) : null]);
    if (stored.get(q.query) !== mine) return;
    if (lines.status === 'fulfilled') mine.lines = (lines.value.lines || []).map(storedLine);
    if (volume.status === 'fulfilled' && volume.value) mine.volume = volume.value;
    later();
  };
  // storedLine is a line from the log store as the feed sends them; a */ feed's keep the machine they're from.
  const storedLine = l => {
    const labels = Object.fromEntries(Object.entries(l.labels || {}).filter(([k]) => !['feed', 'module', 'level'].includes(k) && !k.startsWith('__') && (k !== 'agent' || String(ctx.feed).startsWith('*/'))));
    return { ts: new Date(Math.floor(l.ts / 1e6)).toISOString(), line: l.line, level: l.labels?.level || '', labels };
  };
  const lineKey = m => msgTime(m) + '\n' + m?.line;
  const withStored = msgs => {
    if (!stored.size) return msgs;
    const seen = new Set(msgs.map(lineKey)), more = [];
    for (const x of stored.values()) for (const m of x.lines) if (!seen.has(lineKey(m))) seen.add(lineKey(m)), more.push(m);
    return [...more, ...msgs];
  };
  // Records, for records:<table>: all of the feed's rows of a table, again whenever it changes.
  const loadRecords = async t => {
    const mine = rseq[t] = (rseq[t] || 0) + 1;
    try {
      const rows = await ctx.records.list(t);
      if (mine !== rseq[t]) return;
      recs = { ...recs, [t]: rows };
      later();
    } catch {
      // not allowed, or the log database is off: the rows stay as they were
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
    loadKeyed();
    notes();
    later();
    return el;
  };
  el.options = o => {
    cardOpts = o;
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

// pressable says whether the viewer may press a button: one of the module's actions, on the widget's feed or on
// another of the module's that it names (a table row's). An agent's feed is named after its module; a server
// source's the server checks. Others are left out, said once on the console.
const refused = new Set();
function pressable(ctx, b) {
  if (b.form != null || b.remove != null) return !!writes(ctx, b) && (b.feed == null || b.feed === ctx.feed); // a form's or a delete's: who may write its table
  const f = b.feed;
  if (!may(ctx, b.action)) return false;
  if (f == null || f === ctx.feed) return true;
  if (ctx.guest) return false; // a public dashboard's visitor presses its widgets' own buttons only (the server says so too)
  const [src, name] = String(f).split('/');
  if (/^[a-z0-9][a-z0-9-]{0,63}\/[a-z0-9][a-z0-9-]{0,63}$/.test(f) && (src === 'server' || !ctx.module || name === ctx.module)) return true;
  if (!refused.has(f)) console.warn(`${b.action}: ${f} isn't a feed of the widget's module`);
  refused.add(f);
  return false;
}

// writes is the records table a form's or a delete's button writes, when the viewer may write it.
const writes = (ctx, b) => {
  const t = b.remove != null ? String(b.remove) : ctx.manifest?.forms?.[b.form]?.table;
  return t && ctx.records?.canWrite?.(t) ? t : '';
};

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
  if (CONTAINERS.has(spec.element) && spec.element !== 'script') { // a script element draws itself: its items are for reports
    const inner = [...forms, new Map()];
    const kids = (Array.isArray(spec.items) ? spec.items : []).filter(isObj).map(k => slot(k, env, inner));
    const els = kids.map(k => k.node);
    const box = spec.element === 'grid' ? ui.grid(+spec.n || 2, ...els)
      : spec.element === 'tabs' ? ui.tabs(kids.map((k, i) => ({ label: String(spec.items.filter(isObj)[i].label ?? `Tab ${i + 1}`), value: i, content: ui.col(k.node) }))) // a page holds its element, which swaps in place
      : ui[spec.element](...spec.gap != null ? [{ gap: spec.gap }] : [], ...els);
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
    if (INTERACTIVE.has(n?.element) && !(n.element === 'button' ? pressable(ctx, n) : ctx.canControl)) n = null; // only for viewers who may press
    const k = JSON.stringify(n);
    if (k === key && n?.element !== 'network') return; // a network reads the data again with its records' rows: what it shows may change all the same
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
const seriesNames = n => JSON.stringify(n.series.map(s => [s.label, s.tone, s.unit, s.axis, s.spec]));

const listItem = r => ({
  label: r.label ?? '', sub: r.sub && r.sub !== '—' ? r.sub : undefined, value: r.value != null ? fmtVal(r.value) : undefined, icon: r.icon,
  ...'tone' in r && { tone: r.tone === true ? 'good' : r.tone === false ? 'off' : r.tone || 'off' },
});

// A table's columns: plain ones (and time ones, written already) write their cells as reports do, with their unit; a
// cell with a link (layout-data.js checked it) is one.
const LINKS = Symbol('links');
const columnsOf = n => n.columns.map(c => ({
  ...c, label: c.label ?? c.key, ...!c.type || c.type === 'time' ? { format: v => fmtVal(v, c.digits ?? -1, c.unit) } : {},
  ...n.links && { href: r => r[LINKS]?.[c.key] || undefined },
}));

// rowButtons draws the buttons in a table's rows, those the viewer may press, keeping each row's while they'd show
// the same, so one being pressed stays busy as messages come. Each row takes its links along, past sorting.
function rowButtons(n, env, forms) {
  const keys = n.columns.filter(c => c.type === 'buttons').map(c => c.key), menus = new Set(n.columns.filter(c => c.menu).map(c => c.key));
  let kept = new Map(); // what a row's buttons show → their elements
  return (rows, links) => {
    const next = new Map(), out = rows.map((r, i) => {
      const row = { ...r, [LINKS]: links?.[i] };
      for (const k of keys) {
        const list = (r[k] || []).filter(b => pressable(env.ctx, b)), key = JSON.stringify(list);
        row[k] = kept.get(key)?.pop() || (!list.length ? '' : menus.has(k) ? menuOf(list, env, forms) : ui.row(...list.map(b => KINDS.button.make(b, null, env, forms))));
        next.set(key, [...next.get(key) || [], row[k]]);
      }
      return row;
    });
    kept = next;
    return out;
  };
}

// menuOf is a row's buttons in a ⋯ menu (a column with menu: true): each item presses its button.
function menuOf(list, env, forms) {
  const els = list.map(b => KINDS.button.make(b, null, env, forms));
  return ui.menu('', list.map((b, i) => ({ label: els[i].lastChild.textContent, icon: b.icon, danger: b.tone === 'bad', onclick: () => els[i].click() })), { small: true });
}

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
  // The unit waits hidden while there's no value (no "—%"), and shows with the first one.
  stat: {
    make: n => unitShown(ui.stat(n.value ?? null, n), n.value != null), live: ['value', 'sub'],
    set: (el, n) => n.value != null && unitShown(el.set(n.value, { sub: n.sub }), true),
  },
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
  table: {
    make: (n, spec, env, forms) => {
      const buttons = rowButtons(n, env, forms);
      return Object.assign(ui.table(columnsOf(n).filter(c => c.type !== 'buttons' || env.ctx.canControl), buttons(n.rows, n.links), n), { buttons });
    },
    live: ['rows', 'links'], set: (el, n) => el.set(el.buttons(n.rows, n.links)),
  },
  list: { make: n => ui.list(n.rows.map(listItem), n), live: ['rows'], set: (el, n) => el.set(n.rows.map(listItem)) },
  chart: {
    make: (n, spec, env) => {
      const timed = !n.labels && n.annotations !== false, c = ui.chart(chartRows(n), {
        ...fill(n), x: 'x', xFormat: undefined, // the labels are written already
        series: n.series.map((s, i) => ({ ...s.spec, key: `s${i}`, label: s.label, tone: s.tone, unit: s.unit, axis: s.axis })),
        annotations: timed ? env.notes || [] : undefined,
      });
      if (timed) env.charts.add(c);
      const box = n.cut ? Object.assign(ui.col(c, ui.text(`${n.cut} more not shown`, { muted: true, size: 'sm' })), { set: rows => c.set(rows) }) : c; // past 32 series
      return Object.assign(box, { names: seriesNames(n) });
    },
    live: ['series', 'labels'], set: (el, n) => el.names === seriesNames(n) ? void el.set(chartRows(n)) : false, // other series (each, keys): drawn again
  },
  sparkline: { make: n => ui.sparkline(n.points.map(p => p[1]), { ...n, keep: n.keep ?? Infinity }), live: ['points'], set: (el, n) => el.set(n.points.map(p => p[1])) },
  columns: {
    make: n => ui.columns(n.values.map(numOrNull), { ...n, labels: n.labels.length ? n.labels : undefined }),
    live: ['values'], set: (el, n) => el.set(n.values.map(numOrNull)),
  },
  histogram: { make: n => ui.histogram(n.values, fill(n)), live: ['values'], set: (el, n) => el.set(n.values) },
  stateTimeline: { make: n => ui.stateTimeline(n.rows, fill(n)), live: ['rows'], set: (el, n) => el.set(n.rows) },
  statusHistory: { make: n => ui.statusHistory(n.rows, fill(n)) },
  worldMap: { // a value that's a grid of the weather ({ lat, lon, times, … }) is drawn as fields, with layer the one in colors
    make: n => ui.worldMap(n.regions ?? n.points ?? {}, { ...fill(n), field: n.value }), live: ['regions', 'points', 'value', 'layer'],
    set: (el, n) => el.set(n.regions ?? n.points ?? {}, { field: n.value ?? null, layer: n.layer }),
  },
  flame: { make: n => n.value ? ui.flame(n.value, fill(n)) : ui.empty('No profile'), live: ['value'], set: (el, n) => n.value && el.set ? void el.set(n.value) : false },
  // a network keeps its zoom, its groups opened and an edit going as its data changes (ui-netedit.js)
  network: { make: (n, spec, env) => netElement(n, spec, env), live: ['nodes', 'links', 'hidden', 'views', 'view'], set: (el, n) => void el.update(n) },
  // A logs element shows its lines, its counts by level as bars over the range, or both (style); the level and the
  // search its layout filters by aren't the viewer's buttons too.
  logs: {
    make: (n, spec) => {
      const own = isObj(spec) && ('level' in spec || 'search' in spec);
      const log = n.style !== 'counts' && ui.logs(KINDS.logs.lines(n), { ...fill(n), source: undefined, filters: !own, mark: n.search, label: n.label || 'Log' });
      const bars = (n.style === 'counts' || n.style === 'both' && n.counts.length) && KINDS.logs.bars(n); // as in reports, both without counts is the lines alone
      const el = log && bars ? ui.col({ gap: 6 }, bars, log) : log || bars;
      return Object.assign(el, { log, bars, names: KINDS.logs.names(n) });
    },
    live: ['lines', 'counts'],
    set: (el, n) => {
      if (el.names !== KINDS.logs.names(n)) return false; // other levels counted: drawn again
      el.log?.set(KINDS.logs.lines(n));
      el.bars?.set?.(KINDS.logs.rows(n));
    },
    lines: n => n.lines.map(l => ({ time: l.t || undefined, level: l.level || undefined, source: l.source || undefined, text: l.text })),
    names: n => JSON.stringify((n.counts || []).map(c => c.level)),
    rows: n => (n.counts[0]?.points || []).map(([t], k) => Object.fromEntries([['x', new Date(t)], ...n.counts.map((c, i) => [`s${i}`, c.points[k][1]])])),
    bars: n => !n.counts?.length ? ui.empty('No lines in this time range')
      : ui.chart(KINDS.logs.rows(n), {
        type: 'bar', stacked: true, x: 'x', height: n.style === 'counts' ? fill(n).height : 72, label: 'Lines by level', legend: false, // the lines' colors say which is which
        series: n.counts.map((c, i) => ({ key: `s${i}`, label: c.label, tone: c.tone })),
      }),
  },
  divider: { make: () => ui.divider() },
  script: { make: (n, spec, env) => scriptElement(n, env), live: ['params', 'items'], set: (el, n) => void el.follow(n) },
  empty: { make: n => ui.empty(n.text || 'Nothing to show') },
  // A button presses one of the module's actions with its args, and the values of the inputs beside it.
  button: {
    make: (n, spec, env, forms) => n.form != null || n.remove != null ? KINDS.button.records(n, env) : KINDS.button.press(n, env, forms),
    // A form's button opens it on a row (its key, a copy of another's, or a new one, with values); a delete's deletes one.
    records: (n, { ctx }) => {
      let cur = n;
      const text = m => m.label || (m.remove != null ? 'Delete' : ctx.manifest.forms[m.form]?.title || 'Edit');
      const b = ui.button(text(n), async () => {
        const table = writes(ctx, cur), rt = ctx.manifest.records?.[table], keyCol = rt?.key || 'id';
        if (!table) return;
        try {
          if (cur.remove != null) {
            if (!confirm(typeof cur.confirm === 'string' ? cur.confirm : `${text(cur)}?`)) return;
            await ctx.records.remove(table, String(cur.key ?? ''));
            return;
          }
          await openForm(ctx.manifest.forms[cur.form], { key: cur.key, copy: cur.copy, values: cur.values, records: ctx.records, keyCol, title: cur.title, user: ctx.user, feed: ctx.feed });
        } catch (err) {
          ui.toast(err.message, { tone: 'bad' });
        }
      }, { kind: cur.kind || { bad: 'danger', accent: 'primary' }[cur.tone], icon: cur.icon, small: cur.small });
      b.follow = m => {
        cur = m;
        b.lastChild.textContent = text(m);
      };
      return b;
    },
    press: (n, { ctx }, forms) => {
      const a = ctx.manifest.actions.find(x => x.name === n.action), form = forms.at(-1), text = m => m.label || a.label || m.action;
      let cur = n;
      const b = ui.button(text(n), () => {
        if (cur.confirm && !a.confirm && !confirm(typeof cur.confirm === 'string' ? cur.confirm : `${text(cur)}?`)) return; // an action that asks itself asks once
        const args = Object.fromEntries([...form].map(([k, get]) => [k, String(get() ?? '')]));
        return ctx.act(cur.action, { ...args, ...cur.args }, cur.feed);
      }, { kind: n.kind || { bad: 'danger', accent: 'primary' }[n.tone], icon: n.icon, small: n.small });
      b.follow = m => {
        cur = m;
        b.lastChild.textContent = text(m); // its label, after the icon and the busy spinner
      };
      return b;
    },
    live: ['label', 'args', 'key', 'copy', 'values', 'confirm'], set: (el, n) => void el.follow(n),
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
// scriptElement draws one of the module's script elements (docs/modules.md, Custom elements) with its elements.js,
// loaded the first time one is drawn: render(params, ctx) makes its element, update(el, params, ctx) (if it has one,
// returning false to make it again) follows new data. Whatever it throws stays in its box, said there and on the
// console, so one broken element can't break the card or the page.
const scripts = new Map(); // module → its elements.js's default export, as a promise
function scriptElement(n, env) {
  const { ctx } = env, box = ui.h('div', { class: 'ui-script', 'data-element': `${ctx.module}:${n.name}` });
  let cur = n, def = null, el = null;
  const args = m => [m.params || {}, { ui, feed: ctx.feed, module: ctx.module, opts: env.md?.opts || {}, message: env.md?.msgs.at(-1), act: ctx.act }];
  const fail = err => {
    console.error(`${ctx.module} element ${n.name}:`, err);
    def = null;
    box.replaceChildren(ui.empty(`${n.name}: ${err?.message || err}`));
  };
  const draw = () => {
    try {
      el = def.render(...args(cur));
      box.replaceChildren(el instanceof Node ? el : ui.text(String(el ?? '')));
    } catch (err) {
      fail(err);
    }
  };
  box.follow = m => {
    cur = m;
    if (!def) return;
    try {
      if (def.update && el instanceof Node && def.update(el, ...args(m)) !== false) return;
    } catch (err) {
      return fail(err);
    }
    draw();
  };
  if (!ctx.module || !ctx.manifest?.elementsJS) box.append(ui.empty(`${n.name}: the module's elements.js isn't there or isn't approved`));
  else {
    if (!scripts.has(ctx.module)) scripts.set(ctx.module, import(`/modules/${encodeURIComponent(ctx.module)}/elements.js`).then(x => x.default));
    scripts.get(ctx.module).then(all => {
      const d = isObj(all) && Object.hasOwn(all, n.name) ? all[n.name] : null;
      if (typeof d?.render !== 'function') throw new Error(`elements.js has no render for ${n.name}`);
      def = d;
      draw();
    }).catch(fail);
  }
  return box;
}

// An alert list draws each alert with its state, age, severity and labels, and the buttons the viewer may press.
KINDS.alertList = {
  make: (n, spec, env) => {
    const el = ui.alertList(KINDS.alertList.alerts(n, env), { group: n.group || undefined, empty: n.empty, action: a => a.buttons });
    el.update = m => el.set(KINDS.alertList.alerts(m, env));
    return el;
  },
  alerts: (n, env) => n.rows.map(r => {
    const list = (r.buttons || []).filter(b => pressable(env.ctx, b));
    const labels = n.group === 'rule' ? { ...r.alert.labels, rule: r.alert.name } : r.alert.labels; // grouped by the alert's name
    return { ...r.alert, labels, buttons: list.length ? ui.row({ gap: 2 }, ...list.map(b => KINDS.button.make(b, null, env, [new Map()]))) : null };
  }),
  live: ['rows'], set: (el, n) => void el.update(n),
};
