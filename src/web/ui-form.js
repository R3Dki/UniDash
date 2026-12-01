// ui-form.js: a module's forms (docs/modules.md, Forms) in a dialog: one row of a records table, edited field by field
// and saved through the widget's records, which checks who may. form-data.js says what a form means; this file draws
// it. ui.js re-exports ui-layout.js, which imports this file, and this file imports ui.js back, so it only uses those
// imports inside functions.
import * as ui from './ui.js';
import { field as fieldOf, variantOf, pick, blank, shows, missing, problems, columns, prune, newKey, isObj, keysOf } from './form-data.js';

const DURATION = 'like 30s, 15m, 2h or 1d';
const OPS = [['=', 'is'], ['!=', 'is not'], ['=~', 'matches'], ['!~', "doesn't match"]];
const PRESET = { m: 6e4, h: 36e5, d: 864e5, w: 6048e5 };
const pad = n => String(n).padStart(2, '0');
const localTime = ms => { const d = new Date(ms); return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`; };
// typed reads a text as what it says: true, false, a number, else the text
const typed = s => s === 'true' ? true : s === 'false' ? false : s.trim() !== '' && !isNaN(+s) ? +s : s;

// openForm opens form (a module's forms entry) on a row of its table: key's (a new row without one, or a copy of
// copy's), with values over what it has. ctx is the widget's: records, the key column of each table (keyOf), the
// user's name. It resolves when the dialog closes: true when it saved.
export async function openForm(form, { key, copy, values, records, keyCol = 'id', title, user = '', feed }) {
  const table = form.table, defs = form.defs || {};
  const isNew = key == null || key === '';
  let row = {};
  if (!isNew || copy) {
    const had = await records.get(table, isNew ? copy : key).catch(e => (e.status === 404 ? null : Promise.reject(e)));
    if (had) row = Object.fromEntries(Object.entries(had).filter(([k]) => k !== keyCol));
    else if (!isNew) row = {}; // a row that isn't there any more is made again
  } else row = structuredClone(isObj(form.new) ? form.new : {});
  for (const [k, v] of Object.entries(isObj(values) ? values : {})) if (k !== keyCol) row[k] = structuredClone(v);
  fillTop(form, row, defs, user);

  const loads = new Map(); // what pickers asked the server, by path: a promise, then the answer
  const ctx = { defs, loads, redraw: () => draw(), pairs: new WeakMap(), self: feed };
  let asJSON = false, text = null;
  const body = ui.h('div', { class: 'ui-col ui-form-body' });
  const draw = () => {
    if (asJSON) {
      text = ui.textarea(JSON.stringify(row, null, 2), null, { mono: true, rows: 18, label: 'As JSON' });
      return body.replaceChildren(ui.text('The row as JSON, as the module reads it.', { muted: true, size: 'sm' }), text);
    }
    body.replaceChildren(...(form.fields || []).map(f => drawField(f, row, fieldOf(f, defs).key, ctx)).filter(Boolean));
  };
  const readJSON = () => {
    try {
      const v = JSON.parse(text.value);
      if (!isObj(v)) throw new Error('an object');
      row = v;
      return true;
    } catch (e) {
      ui.toast(`That isn't JSON: ${e.message}`, { tone: 'bad' });
      return false;
    }
  };
  draw();
  return new Promise(done => {
    let saved = false;
    const jsonBtn = ui.button('JSON', () => {
      if (asJSON && !readJSON()) return;
      asJSON = !asJSON;
      jsonBtn.setAttribute('aria-pressed', asJSON);
      draw();
    }, { kind: 'ghost', small: true });
    const d = ui.h('dialog', { class: 'modal ui-form', 'aria-label': title || form.title || 'Edit', onclose: () => { ui.leave(d); done(saved); } },
      ui.h('h2', {}, title || form.title || (isNew ? 'New' : 'Edit')), body,
      ui.h('div', { class: 'buttons' }, jsonBtn, ui.h('span', { class: 'grow' }), ui.button('Cancel', () => d.close()), ui.button('Save', async () => {
        if (asJSON && !readJSON()) return;
        const need = missing(form, row, defs), bad = problems(form, row, defs);
        if (need.length || bad.length) return void ui.toast([need.length && `Fill in ${need.join(', ')}`, ...bad].filter(Boolean).join('. '), { tone: 'bad' });
        try {
          const k = isNew ? String(values?.[keyCol] || newKey(form.prefix || table[0])) : key;
          await records.put(table, k, columns(form, prune(form, structuredClone(row), defs), keyCol));
          saved = true;
          d.close();
        } catch (e) {
          ui.toast(e.message, { tone: 'bad' });
        }
      }, { kind: 'primary' })));
    document.body.append(d);
    d.showModal();
  });
}

// fillTop gives the form's top fields their defaults where the row has none: a field whose default is "{user}" the
// viewer's name, "now+1h" a time an hour from now.
function fillTop(form, row, defs, user) {
  for (const raw of form.fields || []) {
    const f = fieldOf(raw, defs);
    if (f.key == null && f.type === 'choice' && variantOf(f, row, defs) < 0) pick(f, row, 0, defs); // a choice in the row itself starts on its first
    if (f.key == null || Object.hasOwn(row, f.key)) continue;
    if (f.default === '{user}') row[f.key] = user;
    else if (typeof f.default === 'string' && /^now\+\d+[mhdw]$/.test(f.default)) row[f.key] = localTime(Date.now() + +f.default.slice(4, -1) * PRESET[f.default.at(-1)]);
    else if (f.type === 'choice' || f.type === 'group' || 'default' in f) row[f.key] = blank(f, defs);
  }
}

// options are a select's choices: its own, then those its "from" asks the server for (feeds, a feed's buttons, on-call's
// escalation chains), once each; null while they load. The value it has is kept among them.
function options(f, obj, ctx) {
  const own = (Array.isArray(f.options) ? f.options : []).map(o => Array.isArray(o) ? [o[0], String(o[1] ?? o[0])] : [o, String(o)]);
  let more = [];
  if (f.from) {
    const got = load(f.from === 'chains' ? '/oncall' : '/feeds', ctx);
    if (got === null) return null;
    if (f.from === 'chains') more = (got.chains || []).map(c => [c.name, c.name]);
    else if (f.from === 'actions') {
      const feed = (Array.isArray(got) ? got : []).find(x => x.id === obj?.[f.feed || 'feed']);
      more = (feed?.manifest?.actions || []).filter(a => !a.hidden).map(a => [a.name, a.label || a.name]);
    } else more = feedChoices(f, got, ctx);
  }
  return [...own, ...more];
}

// feedChoices are the feeds a picker offers: of a module, server sources only, those with buttons, never the form's own.
function feedChoices(f, list, ctx) {
  return (Array.isArray(list) ? list : []).filter(x => !String(x.id).startsWith('*/') && (!f.module || x.module === f.module)
    && (!f.server || String(x.id).startsWith('server/')) && (!f.buttons || x.manifest?.actions?.some(a => !a.hidden)) && x.id !== ctx.self)
    .map(x => [x.id, x.label && x.label !== x.id ? `${x.label} (${x.id})` : x.id]);
}

// load is what the server answers at path, once: null until then, when the form is drawn again.
function load(path, ctx) {
  const l = ctx.loads.get(path);
  if (l && !(l instanceof Promise)) return l.v;
  if (!l) ctx.loads.set(path, fetch('/api' + path).then(r => r.ok ? r.json() : null).catch(() => null).then(v => { ctx.loads.set(path, { v }); ctx.redraw(); }));
  return null;
}

// drawField draws field f of holder[slot] (slot: a key, a list's index, or undefined for an inline group or choice).
function drawField(raw, holder, slot, ctx) {
  const f = fieldOf(raw, ctx.defs);
  if (typeof slot !== 'number' && !shows(f, holder)) return null;
  const get = () => slot == null ? holder : holder[slot];
  const set = v => { if (slot != null) holder[slot] = v; };
  const wrap = control => f.label && !['bool', 'group', 'choice', 'list'].includes(f.type) ? ui.field(f.label, control, f.hint) : control;
  const boxed = control => f.label ? box(f.label, control, f.hint) : control;
  const v = get();
  switch (f.type) {
    case 'number':
      return wrap(ui.input(v ?? '', x => set(x === '' || x == null || isNaN(+x) ? undefined : +x), { type: 'number', min: f.min, max: f.max, step: f.step, unit: f.unit, placeholder: f.placeholder, live: true }));
    case 'bool':
      return ui.toggle(f.label || '', v === true, x => { set(x); ctx.redraw(); });
    case 'select': {
      const got = options(f, holder, ctx), opts = got || []; // null while its "from" loads
      if (f.multi) {
        const cur = new Set((Array.isArray(v) ? v : []).map(String));
        return boxed(ui.row({ gap: 4 }, ...opts.map(([o, t]) => ui.toggleButton(t, cur.has(String(o)), on => {
          const now = opts.map(x => x[0]).filter(x => String(x) === String(o) ? on : cur.has(String(x)));
          set(now);
          ctx.redraw();
        }))));
      }
      if (v != null && v !== '' && !opts.some(([o]) => String(o) === String(v))) opts.unshift([v, String(v)]);
      const none = opts.some(([o]) => o === ''); // an option of its own for "nothing", like "This widget"
      return wrap(ui.select(opts, v ?? '', x => { set(x); ctx.redraw(); }, { placeholder: none ? undefined : f.placeholder || (got === null ? 'Loading…' : opts.length ? 'Pick one' : 'There are none to pick'), label: f.label }));
    }
    case 'days':
      return boxed(ui.weekdays(Array.isArray(v) ? v : [], x => set(x), { label: f.label }));
    case 'monthDays':
      return boxed(ui.monthDays(Array.isArray(v) ? v : [], x => set(x), { label: f.label }));
    case 'time': case 'date':
      return wrap(ui.input(v ?? '', x => set(x), { type: f.type, live: true }));
    case 'datetime': {
      const input = ui.input(v ?? '', x => set(x), { type: 'datetime-local', live: true });
      const presets = (f.presets || []).filter(p => /^\d+[mhdw]$/.test(p)).map(p => ui.button(`+${p}`, () => { set(localTime(Date.now() + +p.slice(0, -1) * PRESET[p.at(-1)])); ctx.redraw(); }, { small: true, kind: 'ghost' }));
      return presets.length ? boxed(ui.row({ gap: 4 }, input, ...presets)) : wrap(input);
    }
    case 'duration':
      return wrap(ui.input(v ?? '', x => set(x.trim()), { placeholder: f.placeholder || DURATION, live: true }));
    case 'list': return drawList(f, v, set, ctx);
    case 'group': {
      let obj = v;
      if (slot != null && !isObj(obj)) set(obj = {});
      const kids = (f.fields || []).map(x => drawField(x, obj, fieldOf(x, ctx.defs).key, ctx)).filter(Boolean);
      return f.label ? ui.h('fieldset', { class: 'ui-form-group' }, ui.h('legend', {}, f.label), ...kids) : ui.col(...kids);
    }
    case 'choice': return drawChoice(f, holder, slot, ctx);
    case 'map': case 'matchers': {
      let obj = v;
      if (!isObj(obj)) set(obj = {});
      return boxed(drawPairs(f, obj, ctx));
    }
    case 'value': return drawValue(f, v, set, ctx);
    case 'place': return boxed(drawPlace(f, v, set, ctx));
    case 'json': {
      const box = ui.textarea(v === undefined ? '' : JSON.stringify(v, null, 2), x => {
        try { set(x.trim() === '' ? undefined : JSON.parse(x)); box.removeAttribute('aria-invalid'); } catch { box.setAttribute('aria-invalid', 'true'); }
      }, { mono: true, rows: 4, live: true });
      return wrap(box);
    }
    default: { // text
      const cb = x => set(f.typed ? typed(x) : x);
      return wrap(f.lines ? ui.textarea(v == null ? '' : String(v), cb, { rows: f.lines === true ? 3 : +f.lines || 3, mono: f.mono, placeholder: f.placeholder, live: true })
        : ui.input(v == null ? '' : String(v), cb, { placeholder: f.placeholder, suggestions: f.suggestions, live: true }));
    }
  }
}

// drawList is a list: each item drawn with tools to move and remove it, and Add; items of one plain value sit side by
// side. "length" fixes how many there are.
function drawList(f, v, set, ctx) {
  let list = v;
  if (!Array.isArray(list)) set(list = []);
  const item = fieldOf(f.item || { type: 'text' }, ctx.defs), fixed = Number.isInteger(f.length);
  while (fixed && list.length < f.length) list.push(blank(item, ctx.defs));
  const plain = !['group', 'choice', 'list', 'map', 'matchers'].includes(item.type);
  const rows = list.map((_, i) => {
    const el = drawField(item, list, i, ctx);
    if (fixed) return el;
    const move = by => () => { list.splice(i + by, 0, list.splice(i, 1)[0]); ctx.redraw(); };
    const tools = ui.row({ gap: 2 },
      !plain && f.ordered !== false && i > 0 && ui.button('', move(-1), { icon: 'arrow-up', title: 'Earlier', small: true, kind: 'ghost' }),
      !plain && f.ordered !== false && i < list.length - 1 && ui.button('', move(1), { icon: 'arrow-down', title: 'Later', small: true, kind: 'ghost' }),
      ui.button('', () => { list.splice(i, 1); ctx.redraw(); }, { icon: plain ? 'x' : 'trash', title: 'Remove', small: true, kind: 'ghost' }));
    return ui.h('div', { class: plain ? 'ui-form-chip' : 'ui-form-item' }, el, tools);
  });
  const add = !fixed && (f.max == null || list.length < f.max) && ui.button(f.add || 'Add', () => { list.push(blank(item, ctx.defs)); ctx.redraw(); }, { small: true, icon: 'plus', kind: 'ghost' });
  const inner = plain ? ui.h('div', { class: 'ui-form-chips' }, ...rows, add) : ui.col(...rows, add);
  return f.label ? ui.h('div', { class: 'ui-form-list' }, ui.h('span', { class: 'ui-form-label' }, f.label), inner, f.hint && ui.text(f.hint, { muted: true, size: 'sm' })) : inner;
}

// drawChoice is a choice: a picker of its variants (buttons for a few short ones, else a menu), then the picked
// variant's field and fields, on the object it's in (its key's, an item's, or the holder itself when inline).
function drawChoice(f, holder, slot, ctx) {
  let obj = slot == null ? holder : holder[slot];
  if (slot != null && !isObj(obj)) holder[slot] = obj = {};
  const vs = f.variants || [], i = variantOf(f, obj, ctx.defs), names = vs.map((x, j) => [j, x.label || x.key || `Variant ${j + 1}`]);
  const choose = j => { pick(f, obj, +j, ctx.defs); ctx.redraw(); };
  const short = vs.length <= 4 && names.every(([, t]) => t.length <= 14);
  const picker = short ? ui.segmented(names, i, choose, { label: f.label || 'Kind' }) : ui.select(names, i < 0 ? '' : i, choose, { label: f.label, placeholder: 'Pick one' });
  const v = vs[i], kids = [];
  if (v?.key != null && v.field && !('value' in v)) kids.push(drawField({ ...fieldOf(v.field, ctx.defs), key: v.key }, obj, v.key, ctx));
  for (const x of v?.fields || []) kids.push(drawField(x, obj, fieldOf(x, ctx.defs).key, ctx));
  const head = f.label ? box(f.label, picker, f.hint) : picker;
  return ui.h('div', { class: 'ui-form-choice' + (f.box ? ' boxed' : '') }, head, ...kids.filter(Boolean));
}

// drawPairs edits an object of texts as rows of a name and a value; matchers' values carry how they match ("=~nginx.*").
function drawPairs(f, obj, ctx) {
  if (!ctx.pairs.has(obj)) ctx.pairs.set(obj, Object.entries(obj).map(([k, x]) => [k, String(x)]));
  const pairs = ctx.pairs.get(obj);
  const write = () => {
    for (const k of Object.keys(obj)) delete obj[k];
    for (const [k, x] of pairs) if (k.trim()) obj[k.trim()] = f.type === 'map' && f.typed ? typed(x) : x;
  };
  const rows = pairs.map((p, i) => {
    const m = f.type === 'matchers' ? /^(=~|!~|!=|=)?(.*)$/s.exec(p[1]) : null;
    const op = m?.[1] || '=';
    const val = m ? m[2] : p[1];
    const setVal = (o, x) => { p[1] = f.type === 'matchers' ? (o === '=' ? x : o + x) : x; write(); };
    return ui.h('div', { class: 'ui-form-pair' + (m ? ' match' : '') },
      ui.input(p[0], x => { p[0] = x; write(); }, { placeholder: f.keyLabel || (m ? 'label' : 'name'), live: true, suggestions: f.keys }),
      m && ui.select(OPS, op, o => setVal(o, val), { label: 'How it matches' }),
      ui.input(val, x => setVal(op, x), { placeholder: f.valueLabel || 'value', live: true }),
      ui.button('', () => { pairs.splice(i, 1); write(); ctx.redraw(); }, { icon: 'x', title: 'Remove', small: true, kind: 'ghost' }));
  });
  return ui.col(...rows, ui.button(f.add || 'Add', () => { pairs.push(['', '']); ctx.redraw(); }, { small: true, icon: 'plus', kind: 'ghost' }));
}

// drawValue picks a value of a feed: the feed, then a path in its latest message, offering the paths it has, written
// together as "<feed> <path>".
function drawValue(f, v, set, ctx) {
  const s = typeof v === 'string' ? v : '', at = s.indexOf(' ');
  const feed = at < 0 ? s : s.slice(0, at), path = at < 0 ? '' : s.slice(at + 1);
  const put = (a, b) => set(`${a} ${b}`.trim());
  const all = load('/feeds', ctx), opts = all ? feedChoices(f, all, ctx) : [];
  if (feed && !opts.some(([o]) => o === feed)) opts.unshift([feed, feed]);
  const msg = feed ? load('/feeds/' + feed, ctx)?.data?.at?.(-1) : undefined, paths = [], sample = {};
  (function walk(x, pre, depth) {
    if (x && typeof x === 'object' && depth < 4) for (const [k, y] of Object.entries(x).slice(0, 60)) walk(y, pre ? `${pre}.${k}` : k, depth + 1);
    else if (pre) { paths.push(pre); sample[pre] = x; }
  })(msg, '', 0);
  const now = sample[path];
  return ui.row(
    box(f.label || 'Feed', ui.select(opts, feed, x => { put(x, path); ctx.redraw(); }, { placeholder: all ? 'Pick a feed' : 'Loading…', label: f.label || 'Feed' })),
    ui.field(f.pathLabel || 'Field', ui.input(path, x => put(feed, x.trim()), { placeholder: 'like temps.cpu', suggestions: paths, live: true }),
      now !== undefined ? `Now: ${typeof now === 'object' ? JSON.stringify(now) : now}` : f.hint));
}

// drawPlace is a place, { name, lat, lon, tz }: one of those its module's search action finds by name (f.search,
// pressed on the form's own feed, so it searches from the server, not the viewer's browser, with the module's network
// and the viewer's permission to press it), a latitude and longitude typed in, or this browser's own position and
// time zone.
function drawPlace(f, v, set, ctx) {
  let obj = v;
  if (!isObj(obj)) set(obj = {});
  const put = p => { for (const k of Object.keys(obj)) delete obj[k]; Object.assign(obj, p); ctx.redraw(); };
  const found = ui.h('div', { class: 'ui-col', hidden: true }), q = ui.input('', null, { placeholder: f.placeholder || 'like Berlin, or 10115, DE', label: 'Search for a place' });
  const search = async () => {
    const text = q.value.trim();
    if (!text) return;
    found.hidden = false;
    found.replaceChildren(ui.text('Looking…', { muted: true, size: 'sm' }));
    try {
      const r = await fetch(`/api/feeds/${ctx.self}/actions/${encodeURIComponent(f.search)}`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ args: { q: text } }) });
      if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
      const got = await r.json(), list = (Array.isArray(got) ? got : []).filter(p => Number.isFinite(p?.lat) && Number.isFinite(p?.lon)).slice(0, 20);
      found.replaceChildren(...list.length ? list.map(p => ui.button(`${p.name || ''} (${p.lat}, ${p.lon})`, () => put({ ...p.name && { name: String(p.name) }, lat: p.lat, lon: p.lon, ...p.tz && { tz: String(p.tz) } }), { small: true, kind: 'ghost' }))
        : [ui.text('Nothing found', { muted: true, size: 'sm' })]);
    } catch (e) {
      found.replaceChildren(ui.text(e.message, { tone: 'bad', size: 'sm' }));
    }
  };
  q.input.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); search(); } });
  const named = ui.text(obj.name || '', { muted: true, size: 'sm' });
  // a typed position is no longer the place found, nor in its time zone
  const coord = (k, label, lim) => ui.input(obj[k] ?? '', x => { if (x == null || !Number.isFinite(x)) delete obj[k]; else obj[k] = x; delete obj.name; delete obj.tz; named.set(''); },
    { type: 'number', min: -lim, max: lim, step: 'any', placeholder: label, label, unit: k, live: true });
  const here = () => {
    if (!window.isSecureContext || !navigator.geolocation) return void ui.toast('A browser gives its location only to pages on HTTPS', { tone: 'bad' });
    navigator.geolocation.getCurrentPosition(
      pos => put({ lat: +pos.coords.latitude.toFixed(4), lon: +pos.coords.longitude.toFixed(4), tz: Intl.DateTimeFormat().resolvedOptions().timeZone }), // about 10 m
      e => ui.toast(`No location: ${e.message}`, { tone: 'bad' }), { timeout: 20000, maximumAge: 300000 });
  };
  return ui.col(
    f.search && ctx.self && ui.row({ gap: 4 }, q, ui.button('Search', search, { small: true, icon: 'search' })), found,
    ui.row({ gap: 4 }, coord('lat', 'Latitude', 90), coord('lon', 'Longitude', 180), ui.button('Use my location', here, { small: true })), named);
}

// box is a field of a control that holds several inputs: ui.field is a label, which would press the first of them.
const box = (label, control, hint) => ui.h('div', { class: 'ui-field' }, ui.h('span', {}, label), control, hint && ui.h('small', {}, hint));

// keysOf is form-data's, for the layout's checks of a form's columns.
export { keysOf };
