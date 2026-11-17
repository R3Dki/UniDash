// The Explore page (/explore): log and metric queries over the log store, like Grafana's Explore. Log queries show a
// volume histogram by level (drag across it to zoom), the lines (open one for its labels, fields and context), and
// Patterns and Fields tabs; metric queries show a chart and a table. The query and range live in the URL.
// ?kind=traces and ?kind=profiles switch to traces.js and profiles.js. app.js imports this file when the page first opens.
import * as ui from './ui.js';
import { h, icon, addStyle } from './ui.js';
import { api, toast, bytes, modal, buttons, cancel, attempt, field } from '/static/app.js';

addStyle(`
.ex { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; min-width: 0; padding: 8px 24px 96px; }
.home-head .ex-tools { display: flex; flex-wrap: wrap; gap: 8px; margin-left: auto; }
.explore .home-head { flex-wrap: wrap; row-gap: 10px; }
.ex-card > header { flex-wrap: wrap; }
.ex-card > header h2 { white-space: nowrap; }
.ex-q { display: flex; align-items: flex-start; gap: 8px; }
.ex-qwrap { position: relative; flex: 1; min-width: 0; }
.ex-qwrap textarea { display: block; width: 100%; min-height: 38px; padding: 8px 10px; font: 13px/1.5 var(--mono); resize: vertical; }
.ex-err { margin: 6px 0 0; color: var(--bad); font: 12px/1.4 var(--mono); overflow-wrap: anywhere; }
.ex-err:empty { display: none; }
.ex-ac { position: absolute; z-index: 30; left: 0; top: 100%; min-width: 240px; max-width: 100%; max-height: 260px; margin: 4px 0 0; padding: 4px;
  overflow: auto; list-style: none; background: var(--panel); border: 1px solid var(--line); border-radius: var(--radius-control); box-shadow: var(--shadow); font: 13px var(--mono); }
.ex-ac li { padding: 5px 10px; border-radius: 6px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; cursor: pointer; }
.ex-ac li[aria-selected=true], .ex-ac li:hover { background: var(--accent-soft); }
.ex-ac small { margin-left: 8px; color: var(--muted); font-family: var(--font); }
.ex-time { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 12px; }
.ex-time .seg span { padding: 5px 10px; }
.ex-time select { width: auto; }
.ex-span { color: var(--muted); font-size: 13px; font-variant-numeric: tabular-nums; }
.ex-custom { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.ex-custom input[type=time] { width: auto; }
.ex-card { display: grid; grid-template-columns: minmax(0, 1fr); gap: 10px; min-width: 0; padding: 14px; background: var(--card); backdrop-filter: blur(var(--blur)); -webkit-backdrop-filter: blur(var(--blur));
  border: 1px solid var(--line); border-radius: var(--radius); }
.ex-card > header { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.ex-card h2 { font-size: 15px; }
.ex-chips { display: flex; flex-wrap: wrap; gap: 6px; max-height: 168px; overflow: auto; }
.ex-chip { padding: 3px 10px; border-radius: var(--radius-pill); font-size: 12px; }
.ex-chip[aria-pressed=true] { background: var(--accent-soft); border-color: var(--accent); color: var(--text); }
.ex-pick { display: grid; gap: 6px; }
.ex-pick b { font: 600 12px var(--mono); }
.ex-sel { padding: 6px 10px; background: var(--field); border-radius: var(--radius-control); font: 12px var(--mono); overflow-wrap: anywhere; }
.ex-zoom { position: absolute; top: 0; bottom: 0; background: var(--accent-soft); border: 1px solid var(--accent); border-radius: 4px; pointer-events: none; }
.ex-opts { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 14px; }
.ex-opts .seg span { padding: 4px 10px; font-size: 12px; }
.ex-opts select { width: auto; padding-block: 5px; font-size: 13px; }
.ex-stats { margin-left: auto; color: var(--muted); font-size: 12px; font-variant-numeric: tabular-nums; }
.ex-busy { opacity: 0.55; transition: opacity 0.2s; }
.ex-wrapl { position: relative; }
.ex-list { max-height: 70vh; min-height: 120px; overflow: auto; overflow-anchor: none; background: var(--field); border: 1px solid var(--line);
  border-radius: var(--radius-control); font: 12px/18px var(--mono); font-variant-ligatures: none; user-select: text; -webkit-user-select: text; }
.ex-ln { --lv: var(--muted); display: flex; gap: 10px; padding: 1px 10px 1px 8px; border-left: 3px solid var(--lv); cursor: pointer;
  content-visibility: auto; contain-intrinsic-size: auto 20px; }
.ex-ln:hover { background: var(--control); }
.ex-ln:focus-visible { outline-offset: -2px; }
.ex-ln[aria-expanded=true] { background: var(--accent-soft); }
.ex-ln .t { flex: none; color: var(--muted); font-variant-numeric: tabular-nums; }
.ex-ln .lv { flex: none; width: 5ch; color: var(--lv); font-weight: 600; }
.ex-ln .tx { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: pre; }
.ex-list.wrap .tx, .ex-ln.pre .tx { white-space: pre-wrap; overflow-wrap: anywhere; }
.ex-ln .dup { flex: none; align-self: flex-start; padding: 0 6px; border-radius: var(--radius-pill); background: var(--control-hover); font-weight: 500; }
[data-lv=critical] { --lv: color-mix(in srgb, var(--bad) 65%, var(--text)); }
[data-lv=error] { --lv: var(--bad); }
[data-lv=warn] { --lv: var(--warn); }
[data-lv=info] { --lv: var(--accent); }
[data-lv=debug] { --lv: var(--muted); }
[data-lv=trace] { --lv: color-mix(in srgb, var(--muted) 55%, transparent); }
[data-lv=unknown] { --lv: var(--line); }
.ex-detail { display: grid; grid-template-columns: minmax(0, 1fr); gap: 8px; padding: 10px 12px 12px 22px; border-left: 3px solid var(--accent); background: var(--control); font: 13px/1.45 var(--font); cursor: auto; }
.ex-detail h4 { margin: 4px 0 0; font-size: 11px; font-weight: 600; letter-spacing: 0.06em; text-transform: uppercase; color: var(--muted); }
.ex-acts { display: flex; flex-wrap: wrap; gap: 6px; }
.ex-kv { justify-self: start; border-collapse: collapse; }
.ex-kv td, .ex-kv th { padding: 1px 8px 1px 0; text-align: left; vertical-align: top; }
.ex-kv th { font: 500 12px var(--mono); color: var(--muted); white-space: nowrap; }
.ex-kv td:last-child { font: 12px var(--mono); overflow-wrap: anywhere; }
.ex-kv .b { white-space: nowrap; }
.ex-kv button.small, .ex-val button.small { padding: 2px; }
.ex-ctx { position: relative; max-height: 320px; overflow: auto; padding: 4px 0; background: var(--field); border: 1px solid var(--line); border-radius: var(--radius-control); font: 12px/18px var(--mono); }
.ex-ctx > div { padding: 0 10px; white-space: pre-wrap; overflow-wrap: anywhere; }
.ex-ctx .t { color: var(--muted); }
.ex-ctx .hit { background: var(--accent-soft); box-shadow: inset 3px 0 var(--accent); }
.ex-new { position: absolute; left: 50%; translate: -50% 0; z-index: 2; top: 8px; gap: 6px; padding: 5px 12px; background: var(--accent); border: 0;
  border-radius: 999px; color: var(--on-accent); font-size: 12px; font-weight: 600; box-shadow: 0 4px 14px rgb(0 0 0 / 0.3); }
.ex-new.bottom { top: auto; bottom: 8px; }
.ex-pats { display: grid; gap: 4px; }
.ex-pat { display: grid; grid-template-columns: 7ch 90px minmax(0, 1fr) auto; align-items: center; gap: 12px; padding: 4px 6px; border-radius: 8px; }
.ex-pat:hover { background: var(--control); }
.ex-pat .n { font-variant-numeric: tabular-nums; text-align: right; }
.ex-pat .n small { display: block; color: var(--muted); font-size: 11px; }
.ex-pat .pt { display: block; min-width: 0; padding: 4px 6px; background: none; border: 0; font: 12px/1.45 var(--mono); text-align: left; white-space: normal; overflow-wrap: anywhere; }
.ex-pat .pt mark, .ex-pat .pt em { padding: 0 2px; border-radius: 3px; background: var(--accent-soft); color: var(--accent); font-style: normal; }
.ex-pat .acts { display: flex; gap: 4px; }
.ex-vals { display: flex; flex-wrap: wrap; gap: 4px; }
.ex-val { display: inline-flex; align-items: center; gap: 2px; padding: 1px 2px 1px 8px; border: 1px solid var(--line); border-radius: var(--radius-pill); }
.ex-val code { max-width: 22ch; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font: 12px var(--mono); }
.ex-big { font-size: 48px; font-weight: 600; font-variant-numeric: tabular-nums; }
.ex-start { display: grid; gap: 10px; justify-items: start; color: var(--muted); }
.ex-start .ex-chips { max-height: none; }
.ex-start code { font: 12px var(--mono); }
@media (max-width: 700px) {
  .ex { padding: 4px 16px 96px; }
  .explore .home-head h1 { font-size: 20px; }
  .explore .home-head .ex-tools { margin-left: 0; }
  .ex-time .seg { max-width: 100%; overflow-x: auto; scrollbar-width: none; }
  .ex-q { flex-wrap: wrap; }
  .ex-qwrap { flex-basis: 100%; order: -1; }
  .ex-browser { position: fixed; z-index: 25; left: 0; right: 0; bottom: 0; max-height: 78vh; overflow: auto;
    background: var(--panel); border-radius: var(--radius) var(--radius) 0 0; box-shadow: var(--shadow); }
  body:has(.ex-browser:not([hidden])) #pill { display: none; }
  .ex-ln .d, .ex-ln .lv { display: none; }
  .ex-list { max-height: 65vh; }
  .ex-stats { margin-left: 0; flex-basis: 100%; }
  .ex-pat { grid-template-columns: 6ch minmax(0, 1fr) auto; }
  .ex-pat .ui-sparkline { display: none; }
}
`);

const LEVELS = ['critical', 'error', 'warn', 'info', 'debug', 'trace', 'unknown'];
const TAG = { critical: 'crit', error: 'error', warn: 'warn', info: 'info', debug: 'debug', trace: 'trace', unknown: '—' };
// the histogram's colors: the theme's tones, as in the [data-lv] rules above
const TONE = { critical: 'color-mix(in srgb, var(--bad) 65%, var(--text))', error: 'bad', warn: 'warn', info: 'accent', debug: 'neutral',
  trace: 'color-mix(in srgb, var(--muted) 55%, transparent)', unknown: 'off' };
export const RANGES = { '5m': 300, '15m': 900, '1h': 3600, '6h': 21600, '24h': 86400, '7d': 604800 };
export const RANGE_TEXT = { '5m': 'Last 5 minutes', '15m': 'Last 15 minutes', '1h': 'Last hour', '6h': 'Last 6 hours', '24h': 'Last 24 hours', '7d': 'Last 7 days' };

const saved = (k, def) => {
  try {
    return JSON.parse(localStorage.getItem(k)) ?? def;
  } catch {
    return def;
  }
};
const save = (k, v) => {
  try {
    localStorage.setItem(k, JSON.stringify(v));
  } catch { /* private mode: not kept */ }
};
const qs = o => new URLSearchParams(o).toString();
const sec = ms => (ms / 1000).toFixed(3);
const esc = s => s.replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c]);
export const quote = s => '"' + String(s).replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/\n/g, '\\n') + '"';
const p2 = n => String(n).padStart(2, '0');
const labelText = l => Object.entries(l || {}).map(([k, v]) => `${k}=${quote(v)}`).join(', ');

export async function copy(text, done) {
  try {
    if (navigator.clipboard && isSecureContext) await navigator.clipboard.writeText(text);
    else { // plain http has no clipboard API
      const t = h('textarea', { value: text, style: 'position: fixed; opacity: 0' });
      document.body.append(t);
      t.select();
      document.execCommand('copy');
      t.remove();
    }
    toast(done);
  } catch (e) {
    toast('Couldn’t copy: ' + e.message, true);
  }
}

// addToDashboard puts the query on a dashboard as a query panel, below its widgets: one you may change, or a new one.
// kind is the shown result's kind ('lines' for a log query), so the panel starts as logs or a time series; more are
// other panel options, like { lang: 'traceql', viz: 'traces' }.
export async function addToDashboard(q, kind, more = {}) {
  if (!q && !more.viz) return toast('Write a query first', true);
  const list = await attempt(() => api('/dashboards'));
  if (!list) return;
  const NEW = ' new'; // not a slug
  const mine = list.filter(d => d.edit);
  const pick = h('select', {}, mine.map(d => h('option', { value: d.slug }, d.name)), h('option', { value: NEW }, 'New dashboard…'));
  const name = h('input', { maxlength: 100, placeholder: 'Logs', 'aria-label': 'New dashboard name' });
  const newField = field('Name of the new dashboard', name);
  const title = h('input', { maxlength: 100, placeholder: kind === 'lines' ? 'Latest lines' : 'Query panel' });
  const open = h('input', { type: 'checkbox', checked: true });
  const sync = () => (newField.hidden = pick.value !== NEW, name.required = pick.value === NEW);
  pick.addEventListener('change', sync);
  sync();
  const box = modal('Add to dashboard', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const added = await attempt(async () => {
        const slug = pick.value === NEW ? (await api('/dashboards', { method: 'POST', body: { name: name.value.trim() } })).slug : pick.value;
        const d = await api('/dashboards/' + slug);
        const cols = +d.theme?.cols || 12, w = Math.min(cols, kind === 'lines' ? 12 : 6);
        d.widgets.push({ id: Math.random().toString(36).slice(2, 10), feed: 'query', title: title.value.trim(), x: 0,
          y: Math.max(0, ...d.widgets.map(x => x.y + x.h)), w, h: kind === 'lines' ? 5 : 4,
          options: { query: q, viz: kind === 'lines' ? 'logs' : 'timeseries', ...more } });
        await api('/dashboards/' + slug, { method: 'PUT', body: d });
        return d;
      });
      if (!added) return;
      box.close();
      if (open.checked) location.assign('/d/' + added.slug);
      else toast(`Added to ${added.name}`);
    },
  }, h('p', { class: 'hint' }, 'A query panel shows this query with the dashboard’s time range; change how it looks with its Edit button.'),
  field('Dashboard', pick), newField, field('Panel title', title, 'Optional'),
  h('label', { class: 'check' }, open, 'Open the dashboard afterwards'),
  buttons(cancel(() => box), h('button', { class: 'primary' }, 'Add'))));
}

// selectorOf finds a query's stream selector, the first {…}: where it is and its matchers.
export function selectorOf(q) {
  const a = q.indexOf('{');
  if (a < 0) return null;
  let i = a + 1, inq = null;
  for (; i < q.length; i++) {
    const c = q[i];
    if (inq) {
      if (c === '\\' && inq === '"') i++;
      else if (c === inq) inq = null;
    } else if (c === '"' || c === '`') inq = c;
    else if (c === '}') break;
  }
  if (i >= q.length) return null;
  const ms = [...q.slice(a + 1, i).matchAll(/([A-Za-z_]\w*)\s*(=~|!~|!=|=)\s*("(?:[^"\\]|\\.)*"|`[^`]*`)/g)].map(m => ({ name: m[1], op: m[2], raw: m[3] }));
  return { a, b: i + 1, ms };
}
const unq = raw => raw[0] === '`' ? raw.slice(1, -1) : JSON.parse(raw);

// withMatcher is q with name="value" in its selector (replacing the label's matchers), or name!="value" with neg.
export function withMatcher(q, name, value, neg) {
  q = q.trim();
  const s = selectorOf(q) || { a: 0, b: 0, ms: [] };
  const ms = s.ms.filter(m => m.name !== name || neg && !((m.op === '=' || m.op === '!=') && unq(m.raw) === value));
  ms.push({ name, op: neg ? '!=' : '=', raw: quote(value) });
  return q.slice(0, s.a) + '{' + ms.map(m => m.name + m.op + m.raw).join(', ') + '}' + (s.b ? q.slice(s.b) : q ? ' ' + q : '');
}

// withFilter is q with a label filter for a parsed field at the end, after its parser (json or logfmt) if q has none.
export function withFilter(q, name, value, neg, parser) {
  q = q.trim();
  if ((parser === 'json' || parser === 'logfmt') && !new RegExp(`\\|\\s*${parser}\\b`).test(q)) q += ' | ' + parser;
  return `${q} | ${name}${neg ? '!=' : '='}${quote(value)}`;
}

// parseLine finds a line's fields as LogQL's json and logfmt parsers name them.
function parseLine(s) {
  const t = s.trim(), out = {};
  const key = k => k.replace(/[^\w]/g, '_');
  if (t[0] === '{') {
    try {
      const flat = (o, pre) => {
        for (const [k, v] of Object.entries(o)) {
          const n = pre + key(k);
          if (v && typeof v === 'object' && !Array.isArray(v)) flat(v, n + '_');
          else out[n] = typeof v === 'string' ? v : JSON.stringify(v);
        }
      };
      flat(JSON.parse(t), '');
      return { parser: 'json', fields: out };
    } catch { /* not JSON after all */ }
  }
  for (const m of s.matchAll(/(?:^|\s)([A-Za-z_][\w.-]*)=("(?:[^"\\]|\\.)*"|[^\s"]*)/g)) {
    let v = m[2];
    if (v[0] === '"') {
      try {
        v = JSON.parse(v);
      } catch {
        v = v.slice(1, -1);
      }
    }
    out[key(m[1])] = v;
  }
  return Object.keys(out).length ? { parser: 'logfmt', fields: out } : null;
}

// completion finds what to offer at pos: label names inside a selector, or a label's values inside its quotes.
export function completion(text, pos) {
  const before = text.slice(0, pos), open = before.lastIndexOf('{');
  if (open < 0 || before.lastIndexOf('}') > open) return null;
  const inner = before.slice(open + 1);
  let m = inner.match(/([A-Za-z_]\w*)\s*(?:=~|!~|!=|=)\s*"((?:[^"\\]|\\.)*)$/);
  if (m) return { kind: 'value', label: m[1], prefix: m[2], start: pos - m[2].length };
  if (/"(?:[^"\\]|\\.)*$/.test(inner.replace(/"(?:[^"\\]|\\.)*"/g, ''))) return null; // in some other string
  m = inner.match(/(?:^|,)\s*([A-Za-z_]\w*)?$/);
  return m ? { kind: 'label', prefix: m[1] || '', start: pos - (m[1] || '').length } : null;
}

// ---- the time range, shared by logs, traces and profiles: { rel: '1h' } (a key of RANGES) or { from, to } in ms

const fmtShort = ms => new Date(ms).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' });
const when = v => !v ? NaN : /^\d+(\.\d+)?$/.test(v) ? (+v > 1e14 ? +v / 1e6 : +v > 1e11 ? +v : +v * 1000) : Date.parse(v); // ns, ms, s or RFC 3339
// rangeOf reads the range in the address (?range=1h, or from and to), rangeParams writes it there, spanOf is its
// { from, to } now
export function rangeOf(params) {
  const from = when(params.get('from')), to = when(params.get('to'));
  return from < to ? { from, to } : { rel: RANGES[params.get('range')] ? params.get('range') : '1h' };
}
export const rangeParams = r => r.rel ? { range: r.rel } : { from: new Date(r.from).toISOString(), to: new Date(r.to).toISOString() };
export const spanOf = r => r.rel ? { to: Date.now(), from: Date.now() - RANGES[r.rel] * 1000 } : { ...r };

// rangePicker picks a range: 5 minutes to 7 days, or Custom for days and times. pick(range) gets the new one. It
// returns { quick (the buttons), text (what they mean), custom (the days and times row, to put after them), show(range) }.
export function rangePicker(range, pick) {
  const text = h('span', { class: 'ex-span' }), custom = h('div', { class: 'ex-custom', hidden: true });
  const isoDay = d => `${d.getFullYear()}-${p2(d.getMonth() + 1)}-${p2(d.getDate())}`, hm = d => `${p2(d.getHours())}:${p2(d.getMinutes())}`;
  const drawCustom = () => {
    const s = spanOf(range), a = new Date(s.from), b = new Date(s.to);
    const days = ui.datePicker({ from: isoDay(a), to: isoDay(b) }, null, { range: true, label: 'Days' });
    const tFrom = h('input', { type: 'time', value: hm(a), 'aria-label': 'From time' }), tTo = h('input', { type: 'time', value: hm(b), 'aria-label': 'To time' });
    custom.replaceChildren(days, tFrom, h('span', { class: 'ex-span' }, 'to'), tTo, ui.button('Apply', () => {
      const d = days.value, from = d && Date.parse(`${d.from}T${tFrom.value || '00:00'}`), to = d && Date.parse(`${d.to}T${tTo.value || '23:59'}`);
      if (!(from < to)) return toast('Pick days, and a start before the end', true);
      custom.hidden = true;
      pick({ from, to });
    }, { kind: 'primary', small: true }));
  };
  const quick = ui.segmented([...Object.keys(RANGES), ['custom', 'Custom']], range.rel || 'custom', v => {
    custom.hidden = v !== 'custom';
    if (v === 'custom') drawCustom();
    else pick({ rel: v });
  }, { label: 'Time range' });
  const show = r => {
    range = r;
    quick.value = r.rel || 'custom';
    text.textContent = r.rel ? RANGE_TEXT[r.rel] : `${fmtShort(r.from)} – ${fmtShort(r.to)}`;
  };
  custom.addEventListener('keydown', e => e.key === 'Escape' && (e.preventDefault(), custom.hidden = true, show(range)));
  show(range);
  return { quick, text, custom, show };
}

// head is the page's title bar, with the switch between logs, traces and profiles and the page's tools
const KINDS = [['logs', 'Logs'], ['traces', 'Traces'], ['profiles', 'Profiles']];
export function head(kind, title, ...tools) {
  const pick = ui.segmented(KINDS, kind, k => {
    history.pushState(null, '', k === 'logs' ? '/explore' : '/explore?kind=' + k);
    dispatchEvent(new PopStateEvent('popstate')); // app.js draws the page again
  }, { label: 'What to explore' });
  document.title = title;
  return h('header', { class: 'home-head' }, h('span', { class: 'logo' }, icon('search')), h('h1', {}, title), pick, h('div', { class: 'ex-tools' }, tools));
}

// traceButton opens the trace of a log line's trace id, when it has one
const traceButton = id => /^[0-9a-f]{16,32}$/i.test(id || '') && ui.button('Open trace', () => {
  history.pushState(null, '', '/explore?' + qs({ kind: 'traces', trace: id.toLowerCase() }));
  dispatchEvent(new PopStateEvent('popstate'));
}, { small: true, icon: 'activity' });

export async function explore(main) {
  const kind = new URLSearchParams(location.search).get('kind');
  if (kind === 'traces' || kind === 'profiles') return (await import(`./${kind}.js`)).default(main);
  const opts = { utc: false, wrap: false, pretty: false, dedupe: 'none', order: 'backward', limit: 1000, ...saved('explore.options', {}) };
  const setOpt = (k, v, rerun) => {
    opts[k] = v;
    save('explore.options', opts);
    rerun ? run() : showLines();
  };
  let recent = saved('explore.recent', []);
  const params = new URLSearchParams(location.search);
  let range = rangeOf(params);
  const span = () => spanOf(range);

  // ---- labels, for completion, the label browser and telling stream labels from parsed ones
  let labelNames = [];
  const valueCache = new Map(); // label → promise of its values
  const valuesOf = name => {
    if (!valueCache.has(name)) valueCache.set(name, api(`/query/labels/${encodeURIComponent(name)}/values`).then(r => r.values || [], () => []));
    return valueCache.get(name);
  };
  const isStream = name => labelNames.includes(name);
  // filterBy shows only the lines with name=value (or without, neg): a stream label goes in the selector, a field gets
  // a label filter (after its parser).
  const filterBy = (name, value, neg, parser) => {
    tab = 'Logs';
    setQuery(isStream(name) ? withMatcher(qbox.value, name, value, neg) : withFilter(qbox.value, name, value, neg, parser));
  };
  const filterButtons = (name, value, parser) => [
    ui.button('', () => filterBy(name, value, false, parser), { icon: 'plus', small: true, title: `Filter for ${name}=${quote(value)}` }),
    ui.button('', () => filterBy(name, value, true, parser), { icon: 'minus', small: true, title: `Filter out ${name}=${quote(value)}` })];

  // ---- the query box, with completion
  const qbox = ui.textarea(params.get('q') || '', null, { label: 'Query (LogQL)', rows: 1, mono: true, placeholder: '{module="logs"} |= "error"   (Enter runs, Shift+Enter adds a line)' });
  qbox.spellcheck = false;
  qbox.setAttribute('autocapitalize', 'off');
  qbox.setAttribute('autocomplete', 'off');
  const err = h('p', { class: 'ex-err', role: 'alert' });
  const ac = h('ul', { class: 'ex-ac', id: 'ex-ac', role: 'listbox', 'aria-label': 'Suggestions', hidden: true });
  qbox.setAttribute('aria-autocomplete', 'list');
  qbox.setAttribute('aria-controls', 'ex-ac');
  let acItems = [], acAt = 0, acCtx = null, acSeq = 0;
  const grow = () => (qbox.rows = Math.min(8, qbox.value.split('\n').length));
  const closeAc = () => {
    ac.hidden = true;
    acItems = [];
    qbox.removeAttribute('aria-activedescendant');
    qbox.setAttribute('aria-expanded', 'false');
  };
  const markAc = () => [...ac.children].forEach((li, i) => {
    li.setAttribute('aria-selected', i === acAt);
    if (i === acAt) {
      qbox.setAttribute('aria-activedescendant', li.id);
      li.scrollIntoView({ block: 'nearest' });
    }
  });
  const suggest = async () => {
    const c = completion(qbox.value, qbox.selectionStart), n = ++acSeq;
    if (!c || qbox.selectionStart !== qbox.selectionEnd) return closeAc();
    const all = c.kind === 'label' ? labelNames : await valuesOf(c.label);
    if (n !== acSeq) return;
    const p = c.prefix.toLowerCase();
    acItems = all.filter(v => v.toLowerCase().includes(p)).sort((a, b) => !a.toLowerCase().startsWith(p) - !b.toLowerCase().startsWith(p)).slice(0, 60);
    if (!acItems.length || acItems.length === 1 && acItems[0] === c.prefix) return closeAc();
    acCtx = c;
    acAt = 0;
    ac.replaceChildren(...acItems.map((v, i) => h('li', { id: 'ex-ac-' + i, role: 'option', onpointerdown: e => (e.preventDefault(), accept(i)) },
      v, h('small', {}, c.kind === 'label' ? 'label' : c.label))));
    ac.hidden = false;
    qbox.setAttribute('aria-expanded', 'true');
    markAc();
  };
  const accept = i => {
    const v = acItems[i], c = acCtx, pos = qbox.selectionStart;
    if (v == null) return;
    const text = qbox.value, after = text.slice(pos);
    const put = c.kind === 'label' ? v + '="' : quote(v).slice(1, -1) + (after[0] === '"' ? '' : '"');
    qbox.value = text.slice(0, c.start) + put + after;
    const at = c.start + put.length + (c.kind === 'value' && after[0] === '"' ? 1 : 0);
    qbox.setSelectionRange(at, at);
    closeAc();
    grow();
    if (c.kind === 'label') suggest(); // straight on to its values
  };
  qbox.addEventListener('input', () => {
    grow();
    suggest();
  });
  qbox.addEventListener('blur', () => setTimeout(closeAc, 100));
  qbox.addEventListener('click', suggest);
  qbox.addEventListener('keydown', e => {
    if (e.isComposing) return;
    if (!ac.hidden && acItems.length) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        acAt = (acAt + (e.key === 'ArrowDown' ? 1 : -1) + acItems.length) % acItems.length;
        return markAc();
      }
      if (e.key === 'Enter' && !e.shiftKey || e.key === 'Tab' && !e.shiftKey) {
        e.preventDefault();
        return accept(acAt);
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        return closeAc();
      }
    }
    if (e.key === ' ' && e.ctrlKey) {
      e.preventDefault();
      suggest();
    } else if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      run();
    }
  });
  grow();

  const remember = q => {
    recent = [q, ...recent.filter(x => x !== q)].slice(0, 20);
    save('explore.recent', recent);
  };
  const setQuery = (q, go = true) => {
    qbox.value = q;
    grow();
    if (go) run();
  };

  // ---- the label browser: pick labels, then values, to build a selector
  const browser = h('section', { class: 'ex-card ex-browser', role: 'dialog', 'aria-label': 'Label browser', hidden: true });
  const browse = h('button', { type: 'button', 'aria-expanded': 'false', onclick: () => toggleBrowser() }, icon('sliders', 16), 'Labels');
  let picked = new Map(); // label → Set of values
  const toggleBrowser = async (show = browser.hidden) => {
    browser.hidden = !show;
    browse.setAttribute('aria-expanded', show);
    if (!show) return browse.focus();
    const sel = selectorOf(qbox.value);
    picked = new Map();
    for (const m of sel?.ms || []) {
      if (m.op === '=') picked.set(m.name, new Set([unq(m.raw)]));
      else if (m.op === '=~' && /^[\w.\-/@:| ]*$/.test(unq(m.raw))) picked.set(m.name, new Set(unq(m.raw).split('|')));
    }
    await drawBrowser();
    browser.querySelector('button')?.focus();
  };
  const built = () => '{' + [...picked].filter(([, vs]) => vs.size).map(([k, vs]) => vs.size === 1 ? k + '=' + quote([...vs][0])
    : k + '=~' + quote([...vs].map(v => v.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|'))).join(', ') + '}';
  const drawBrowser = async () => {
    const pickers = await Promise.all([...picked.keys()].map(async name => {
      const vals = await valuesOf(name), find = ui.input('', v => show(v), { type: 'search', placeholder: `Find a ${name}`, label: `Find a value of ${name}`, live: true });
      const box = h('div', { class: 'ex-chips', role: 'group', 'aria-label': `Values of ${name}` });
      const show = f => box.replaceChildren(...vals.filter(v => v.toLowerCase().includes((f || '').toLowerCase())).slice(0, 200).map(v => h('button', {
        type: 'button', class: 'ex-chip small', 'aria-pressed': String(picked.get(name).has(v)),
        onclick: e => {
          const s = picked.get(name);
          s.has(v) ? s.delete(v) : s.add(v);
          e.currentTarget.setAttribute('aria-pressed', s.has(v));
          preview.textContent = built();
        },
      }, v)));
      show('');
      return h('div', { class: 'ex-pick' }, h('b', {}, name), vals.length > 12 && find, box);
    }));
    const preview = h('code', { class: 'ex-sel', 'aria-live': 'polite' }, built());
    const use = () => {
      if (built() === '{}') return toast('Pick at least one value', true);
      const q = qbox.value.trim(), s = selectorOf(q);
      toggleBrowser(false);
      setQuery(s && q[0] === '{' ? built() + q.slice(s.b) : built());
    };
    browser.replaceChildren(...[
      h('header', {}, h('h2', {}, 'Label browser'), ui.button('', () => toggleBrowser(false), { icon: 'x', title: 'Close' })),
      labelNames.length ? [
        h('p', { class: 'hint' }, 'Pick labels, then the values to show. Several values of one label show lines with any of them.'),
        h('div', { class: 'ex-chips', role: 'group', 'aria-label': 'Labels' }, labelNames.map(name => h('button', {
          type: 'button', class: 'ex-chip small', 'aria-pressed': String(picked.has(name)),
          onclick: () => {
            picked.has(name) ? picked.delete(name) : picked.set(name, new Set());
            drawBrowser();
          },
        }, name))),
        ...pickers, preview,
        ui.row(ui.button('Show logs', use, { kind: 'primary', small: true }),
          ui.button('Show rate', () => {
            if (built() === '{}') return toast('Pick at least one value', true);
            toggleBrowser(false);
            setQuery(`sum by (level) (rate(${built()} [1m]))`);
          }, { small: true }),
          ui.button('Clear', () => (picked = new Map(), drawBrowser()), { kind: 'ghost', small: true }))]
        : ui.empty('No log modules have sent lines yet.')].flat());
  };
  browser.addEventListener('keydown', e => e.key === 'Escape' && (e.stopPropagation(), toggleBrowser(false)));

  // ---- the time range, live mode and run
  const rp = rangePicker(range, r => {
    range = r;
    run();
  }), custom = rp.custom;
  let es = null, watch = 0;
  const live = ui.toggle('Live', false, on => setLive(on));
  const recentMenu = ui.menu('Recent', () => recent.length ? recent.map(q => ({ label: q.length > 90 ? q.slice(0, 89) + '…' : q, onclick: () => setQuery(q) }))
    : [{ label: 'No queries yet', disabled: true }], { icon: 'clock', small: true, title: 'Recent queries' });
  const runBtn = ui.button('Run', () => run(), { kind: 'primary', icon: 'play' });

  const out = h('div', { class: 'ex-out', 'aria-live': 'polite', 'aria-busy': 'false' });
  const root = h('div', { class: 'ex' },
    h('div', { class: 'ex-q' }, browse, h('div', { class: 'ex-qwrap' }, qbox, ac, err), runBtn),
    browser,
    h('div', { class: 'ex-time' }, rp.quick, rp.text, live, recentMenu),
    custom, out);
  main.replaceChildren(
    head('logs', 'Explore logs',
      ui.button('Add to dashboard', () => addToDashboard(qbox.value.trim(), last?.q === qbox.value.trim() ? last.r.kind : undefined), { icon: 'plus', small: true, title: 'Put this query on a dashboard as a query panel' }),
      ui.button('Copy link', () => copy(location.href, 'Link copied'), { icon: 'copy', small: true, title: 'Copy a link to this view' })),
    root);

  try {
    labelNames = (await api('/query/labels')).labels || [];
  } catch (e) {
    if (e.status === 401) throw e; // app.js asks to log in
    out.replaceChildren(ui.empty(e.status === 503 ? 'The log store isn’t open on this server.' : e.message, 'alert'));
    return;
  }

  // ---- running a query
  let seq = 0, view = null, last = null, tab = 'Logs', holder = null; // holder: where the lines go, in the Logs tab
  const errorBox = e => h('div', { class: 'ex-card', role: 'alert' }, h('p', { class: 'ex-err' }, e.message || String(e)));
  async function run() {
    closeAc();
    const q = qbox.value.trim(), s = span(), n = ++seq;
    const p = new URLSearchParams({ ...q && { q }, ...rangeParams(range) });
    if ('/explore?' + p !== location.pathname + location.search) history.pushState(null, '', '/explore?' + p);
    rp.show(range);
    err.textContent = '';
    if (es) setLive(true); // follows the new query
    if (!q) return start();
    remember(q);
    const base = { q, from: sec(s.from), to: sec(s.to) }, step = Math.max(1, Math.ceil((s.to - s.from) / 1000 / 100));
    out.setAttribute('aria-busy', 'true');
    if (out.firstChild) out.classList.add('ex-busy');
    else out.replaceChildren(ui.row(ui.spinner('Running the query'), 'Running the query…'));
    const [res, vol] = await Promise.allSettled([api('/query?' + qs({ ...base, limit: opts.limit, direction: opts.order })),
      api('/query/volume?' + qs({ ...base, step }))]);
    if (n !== seq) return;
    out.classList.remove('ex-busy');
    out.setAttribute('aria-busy', 'false');
    if (res.status === 'rejected') {
      const e = res.reason;
      if (e.status === 400) {
        err.textContent = e.message;
        return out.replaceChildren();
      }
      return out.replaceChildren(errorBox(e));
    }
    last = { r: res.value, base, s, step: step * 1000, q };
    const r = res.value;
    r.lines ||= []; // left out when nothing matched
    if (r.kind === 'lines') showLogs(vol.status === 'fulfilled' ? vol.value : null);
    else if (r.kind === 'series') showSeries(r);
    else out.replaceChildren(h('div', { class: 'ex-card' }, h('span', { class: 'ui-label' }, 'Result'), h('div', { class: 'ex-big' }, (+(+r.value).toPrecision(6)).toLocaleString())));
  }

  // start is the page before a query: where to begin.
  async function start() {
    out.classList.remove('ex-busy');
    if (!labelNames.length) return out.replaceChildren(ui.empty('No log modules have sent lines yet. Add a source with a log module, like Logs, under Server settings, then come back.'));
    const mods = await valuesOf('module');
    out.replaceChildren(h('div', { class: 'ex-card ex-start' },
      h('p', {}, 'Write a LogQL query above, or pick labels with ', h('b', {}, 'Labels'), '. Type ', h('code', {}, '{'), ' for label names; Ctrl+Space suggests at any point.'),
      h('div', { class: 'ex-chips' }, [...mods.map(m => `{module=${quote(m)}}`), '{level=~"error|critical"}',
        `sum by (level) (count_over_time({module=~".+"} [5m]))`].map(q => h('button', { type: 'button', class: 'ex-chip small', onclick: () => setQuery(q) }, h('code', {}, q))))));
  }

  // ---- log results
  function showLogs(vol) {
    const { r, s, step } = last;
    const kids = [];
    if (vol && r.lines.length) kids.push(histogram(vol, s.from, s.to, step));
    const st = r.stats || {};
    const stats = h('span', { class: 'ex-stats' }, `${r.lines.length.toLocaleString()} lines shown · ${(st.matched ?? 0).toLocaleString()} matched of ${(st.lines ?? 0).toLocaleString()} read (${bytes(st.bytes || 0)}) in ${st.ms ?? 0} ms`);
    const options = h('div', { class: 'ex-opts' },
      ui.segmented([[false, 'Local'], [true, 'UTC']], opts.utc, v => setOpt('utc', v), { label: 'Time zone' }),
      ui.toggle('Wrap', opts.wrap, v => setOpt('wrap', v)),
      ui.toggle('Pretty JSON', opts.pretty, v => setOpt('pretty', v)),
      ui.select([['none', 'No dedupe'], ['exact', 'Dedupe exact'], ['numbers', 'Dedupe ignoring numbers']], opts.dedupe, v => setOpt('dedupe', v), { label: 'Dedupe repeated lines' }),
      ui.segmented([['backward', 'Newest first'], ['forward', 'Oldest first']], opts.order, v => setOpt('order', v, true), { label: 'Order' }),
      ui.select([[100, '100 lines'], [1000, '1,000 lines'], [5000, '5,000 lines']], opts.limit, v => setOpt('limit', v, true), { label: 'Line limit' }),
      stats);
    holder = h('div');
    const logsPane = h('div', { class: 'ex-card' }, options, holder);
    kids.push(ui.tabs([
      { label: 'Logs', content: logsPane },
      { label: 'Patterns', content: patternsPane },
      { label: 'Fields', content: fieldsPane },
    ], { value: tab, onchange: v => (tab = v), label: 'Result views' }));
    out.replaceChildren(...kids);
    showLines();
  }

  // histogram is the lines per level over time, as stacked bars; dragging across it zooms in to that time.
  function histogram(vol, from, to, step) {
    const n = Math.max(1, Math.round((to - from) / step)), rows = Array.from({ length: n + 1 }, (_, k) => ({ t: new Date(from + k * step) }));
    const seen = new Set();
    for (const sr of vol.series || []) {
      const lv = LEVELS.includes(sr.labels?.level) ? sr.labels.level : 'unknown';
      seen.add(lv);
      for (const pt of sr.points) {
        const k = Math.min(n, Math.max(0, Math.round((pt.t / 1e6 - from) / step)));
        rows[k][lv] = (rows[k][lv] || 0) + pt.v;
      }
    }
    const series = LEVELS.filter(l => seen.has(l)).map(l => ({ key: l, label: l, tone: TONE[l] }));
    for (const row of rows) for (const sr of series) row[sr.key] ||= 0;
    const xFormat = to - from > 864e5 ? d => d.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })
      : d => d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: step < 6e4 ? '2-digit' : undefined });
    const c = ui.chart(rows, { type: 'bar', x: 't', series, stacked: true, height: 110, label: 'Lines by level over time', xFormat });
    const box = c.querySelector('.box'), band = h('div', { class: 'ex-zoom', hidden: true });
    let picked = null; // the bar clicked: where Add note puts a note
    const add = noteButton(c, from, to, () => picked);
    showNotes(c, from, to);
    box.append(band);
    let x0 = null;
    const geo = () => {
      const ax = box.querySelector('.axis'), b = box.getBoundingClientRect();
      return { b, l: +(ax?.getAttribute('x1') ?? 0), r: +(ax?.getAttribute('x2') ?? b.width) };
    };
    const timeAt = (x, g) => from + ((x - g.l) / (g.r - g.l) * (n + 1) - 0.5) * step;
    box.addEventListener('pointerdown', e => {
      if (e.button) return;
      x0 = e.clientX - box.getBoundingClientRect().left;
      box.setPointerCapture(e.pointerId);
    });
    box.addEventListener('pointermove', e => {
      if (x0 == null) return;
      const x = e.clientX - box.getBoundingClientRect().left;
      Object.assign(band.style, { left: Math.min(x0, x) + 'px', width: Math.abs(x - x0) + 'px' });
      band.hidden = Math.abs(x - x0) < 4;
    });
    const end = e => {
      if (x0 == null) return;
      const g = geo(), x = e.clientX - g.b.left, a = Math.min(x0, x), b = Math.max(x0, x);
      x0 = null;
      band.hidden = true;
      if (e.type === 'pointerup' && b - a < 4) {
        picked = from + Math.min(n, Math.max(0, Math.round((timeAt(x, g) - from) / step))) * step;
        add.lastChild.textContent = 'Add note at ' + fmtShort(picked);
      }
      if (e.type !== 'pointerup' || b - a < 4) return;
      const f = Math.max(from, timeAt(a, g)), t = Math.min(to, timeAt(b, g) + step);
      if (t - f < 1000) return;
      range = { from: Math.round(f), to: Math.round(t) };
      run();
    };
    box.addEventListener('pointerup', end);
    box.addEventListener('pointercancel', end);
    return h('div', { class: 'ex-card' }, c, ui.spread(h('p', { class: 'hint' }, 'Drag across the bars to zoom in to that time, or click one to add a note there.'), add));
  }

  // ---- annotations: shown on the histogram and the metric chart; Add note marks a moment, now or the bar clicked
  function showNotes(c, from, to) {
    ui.annotations(from, to).then(c.setAnnotations, () => {});
  }
  function noteButton(c, from, to, pick) {
    return ui.button('Add note', () => {
      const t = pick() ?? Date.now(), text = h('input', { required: true, maxlength: 2048, placeholder: 'Deployed v2.4' });
      const d = modal('Add a note at ' + fmtShort(t), h('form', {
        onsubmit: async e => {
          e.preventDefault();
          if (!await attempt(() => api('/annotations', { method: 'POST', body: { time: t, text: text.value } }))) return;
          d.close();
          showNotes(c, from, to);
        },
      }, ui.field('Text', text), buttons(cancel(() => d), h('button', { class: 'primary' }, 'Add'))));
      text.focus();
    }, { icon: 'plus', small: true, title: 'Mark a moment on the charts: now, or the bar clicked' });
  }

  const stamp = ns => {
    const d = new Date(ns / 1e6), g = k => d[(opts.utc ? 'getUTC' : 'get') + k]();
    return [`${g('FullYear')}-${p2(g('Month') + 1)}-${p2(g('Date'))}`,
      `${p2(g('Hours'))}:${p2(g('Minutes'))}:${p2(g('Seconds'))}.${String(g('Milliseconds')).padStart(3, '0')}`];
  };
  const levelOf = l => LEVELS.includes(l.labels?.level) ? l.labels.level : 'unknown';
  const dupKey = l => opts.dedupe === 'numbers' ? l.line.replace(/\d+(?:\.\d+)?/g, '0') : l.line;
  const rowHTML = e => {
    const l = e.l, lv = levelOf(l), [d, t] = stamp(l.ts);
    let text = l.line, pre = false;
    if (opts.pretty && /^\s*[{[]/.test(text)) {
      try {
        text = JSON.stringify(JSON.parse(text), null, 2);
        pre = true;
      } catch { /* shown as it is */ }
    }
    return `<div class="ex-ln${pre ? ' pre' : ''}" role="listitem" tabindex="-1" aria-expanded="false" data-lv="${lv}"><span class="t"><span class="d">${d} </span>${t}${opts.utc ? 'Z' : ''}</span>`
      + `<span class="lv">${TAG[lv]}</span><span class="tx">${esc(text)}</span>${e.n > 1 ? `<b class="dup" title="Repeated ${e.n} times in a row">×${e.n}</b>` : ''}</div>`;
  };

  // showLines draws the lines, after an option changed or a new result. Each row is plain HTML, drawn by the browser
  // only once in sight (content-visibility), which keeps 5,000 lines quick.
  function showLines() {
    if (!holder || !last) return;
    const lines = last.r.lines, entries = [];
    for (const l of lines) {
      const k = opts.dedupe !== 'none' && dupKey(l), prev = entries.at(-1);
      if (k !== false && prev?.k === k) prev.n++;
      else entries.push({ l, k, n: 1 });
    }
    view = linesView(entries);
    holder.replaceChildren(view.el);
  }

  function linesView(entries) {
    const list = h('div', { class: 'ex-list' + (opts.wrap ? ' wrap' : ''), role: 'list', tabindex: 0, 'aria-label': 'Log lines (arrow keys move, Enter opens a line)' });
    const pill = h('button', { type: 'button', class: 'ex-new' + (opts.order === 'forward' ? ' bottom' : ''), hidden: true, onclick: () => toEdge() });
    const of = new WeakMap(), tpl = document.createElement('template');
    const top = opts.order === 'backward'; // the newest lines are at the top
    let fresh = 0;
    if (entries.length) {
      list.innerHTML = entries.map(rowHTML).join('');
      [...list.children].forEach((el, i) => of.set(el, entries[i]));
    } else list.append(ui.empty('No lines in this time range. Try a longer range, or a broader query.'));
    const atEdge = () => top ? list.scrollTop < 8 : list.scrollHeight - list.scrollTop - list.clientHeight < 8;
    const toEdge = () => {
      list.scrollTop = top ? 0 : list.scrollHeight;
      fresh = 0;
      pill.hidden = true;
    };
    list.addEventListener('scroll', () => atEdge() && (fresh = 0, pill.hidden = true), { passive: true });
    const toggle = row => {
      const open = row.nextElementSibling?.classList.contains('ex-detail');
      if (open) row.nextElementSibling.remove();
      else row.after(detail(of.get(row).l));
      row.setAttribute('aria-expanded', !open);
    };
    list.addEventListener('click', e => {
      const row = e.target.closest('.ex-ln');
      if (!row || getSelection().toString()) return; // selecting text to copy isn't a click
      row.focus({ preventScroll: true });
      toggle(row);
    });
    list.addEventListener('keydown', e => {
      const row = e.target.closest?.('.ex-ln');
      if ((e.key === 'Enter' || e.key === ' ') && row && e.target === row) {
        e.preventDefault();
        return toggle(row);
      }
      const rows = () => [...list.querySelectorAll(':scope > .ex-ln')];
      let next;
      if (e.key === 'ArrowDown') next = row ? nextRow(row, 1) : rows()[0];
      else if (e.key === 'ArrowUp') next = row && nextRow(row, -1);
      else if (e.key === 'Home') next = rows()[0];
      else if (e.key === 'End') next = rows().at(-1);
      if (next && (e.target === row || e.target === list)) {
        e.preventDefault();
        next.focus();
      }
    });
    const nextRow = (row, d) => {
      let x = d > 0 ? row.nextElementSibling : row.previousElementSibling;
      while (x && !x.classList.contains('ex-ln')) x = d > 0 ? x.nextElementSibling : x.previousElementSibling;
      return x;
    };
    // add puts live lines (oldest first) at the newest end, dropping the oldest past the limit.
    const add = lines => {
      if (!entries.length) list.replaceChildren();
      const edge = atEdge(), h0 = list.scrollHeight;
      for (const l of lines) {
        const k = opts.dedupe !== 'none' && dupKey(l), newest = top ? entries[0] : entries.at(-1);
        let el;
        if (k !== false && newest?.k === k) {
          newest.n++;
          el = [...list.children].find(x => of.get(x) === newest);
          tpl.innerHTML = rowHTML(newest);
          const nu = tpl.content.firstElementChild;
          of.set(nu, newest);
          el?.replaceWith(nu);
          continue;
        }
        const e = { l, k, n: 1 };
        tpl.innerHTML = rowHTML(e);
        el = tpl.content.firstElementChild;
        of.set(el, e);
        if (top) {
          entries.unshift(e);
          list.prepend(el);
        } else {
          entries.push(e);
          list.append(el);
        }
        fresh++;
      }
      while (entries.length > opts.limit) {
        const old = top ? entries.pop() : entries.shift(), el = [...(top ? [...list.children].reverse() : list.children)].find(x => of.get(x) === old);
        if (el?.nextElementSibling?.classList.contains('ex-detail')) el.nextElementSibling.remove();
        el?.remove();
      }
      if (edge) toEdge();
      else {
        if (top) list.scrollTop += list.scrollHeight - h0; // keeps the lines in sight where they were
        pill.replaceChildren(icon(top ? 'arrow-up' : 'arrow-down', 14), `${fresh.toLocaleString()} new line${fresh === 1 ? '' : 's'}`);
        pill.hidden = false;
      }
    };
    return { el: h('div', { class: 'ex-wrapl' }, list, pill), add };
  }

  // detail is what an opened line shows: its labels and fields with filter buttons, its context, and copy.
  function detail(l) {
    const parsed = parseLine(l.line), labels = l.labels || {};
    const rows = (pairs, parser) => h('table', { class: 'ex-kv' }, h('tbody', {}, pairs.map(([k, v]) =>
      h('tr', {}, h('td', { class: 'b' }, filterButtons(k, v, parser)), h('th', { scope: 'row' }, k), h('td', {}, v)))));
    const fields = parsed ? Object.entries(parsed.fields).filter(([k]) => !(k in labels)) : [];
    const traceId = labels.trace_id ?? fields.find(([k]) => /^trace_?id$/i.test(k))?.[1];
    const ctx = h('div', { class: 'ex-ctx', hidden: true, tabindex: 0, 'aria-label': 'Lines around this one' });
    const context = async () => {
      if (!ctx.hidden) return void (ctx.hidden = true);
      ctx.hidden = false;
      ctx.replaceChildren(ui.spinner('Loading the lines around it'));
      try {
        const r = await api('/query/context?' + qs({ stream: l.stream, ts: BigInt(Math.round(l.ts)).toString(), before: 20, after: 20 }));
        // ts loses its last digits in JavaScript, so the hit is the same text at about the same time
        const hit = c => c.line === l.line && Math.abs(c.ts - l.ts) < 1e4;
        ctx.replaceChildren(...(r.lines || []).map(c => h('div', { class: hit(c) ? 'hit' : null, 'data-lv': levelOf(c) }, h('span', { class: 't' }, stamp(c.ts)[1] + ' '), c.line)));
        if (!r.lines?.length) ctx.append(ui.empty('No lines around it.'));
        const hitRow = ctx.querySelector('.hit');
        if (hitRow) ctx.scrollTop = hitRow.offsetTop - ctx.clientHeight / 2; // not scrollIntoView: that scrolls the list too
      } catch (e) {
        ctx.replaceChildren(h('p', { class: 'ex-err' }, e.message));
      }
    };
    return h('div', { class: 'ex-detail', role: 'listitem', 'aria-label': 'Line details' },
      h('div', { class: 'ex-acts' },
        ui.button('Show context', context, { small: true, icon: 'chevron-down' }),
        ui.button('Copy line', () => copy(l.line, 'Line copied'), { small: true, icon: 'copy' }),
        ui.button('Copy as JSON', () => copy(JSON.stringify({ ts: stamp(l.ts).join('T'), line: l.line, labels }, null, 2), 'Copied'), { small: true, icon: 'copy' }),
        traceButton(traceId)),
      ctx,
      h('h4', {}, 'Labels'), rows(Object.entries(labels).sort(), 'fields'),
      fields.length > 0 && [h('h4', {}, `Fields found in the line (${parsed.parser})`), rows(fields, parsed.parser)]);
  }

  function patternsPane() {
    const box = h('div', { class: 'ex-card ex-pats' }, ui.row(ui.spinner('Finding patterns'), 'Finding patterns…'));
    const add = (p, neg) => {
      tab = 'Logs';
      setQuery(`${qbox.value.trim()} ${neg ? '!>' : '|>'} ${quote(p)}`);
    };
    api('/query/patterns?' + qs(last.base)).then(r => {
      if (!r.patterns?.length) return box.replaceChildren(ui.empty('No patterns: there are no lines in this range.'));
      box.replaceChildren(h('p', { class: 'hint' }, `${r.patterns.length} patterns in the newest ${r.lines.toLocaleString()} lines. Click one to show only its lines; − leaves them out.`),
        ...r.patterns.map(p => h('div', { class: 'ex-pat' },
          h('span', { class: 'n' }, p.count.toLocaleString(), h('small', {}, `${(p.count / r.lines * 100).toFixed(p.count / r.lines < 0.01 ? 1 : 0)}%`)),
          ui.sparkline(p.spread, { height: 24, min: 0 }),
          h('button', { type: 'button', class: 'pt', title: 'Show only these lines. For example: ' + p.sample, onclick: () => add(p.pattern) },
            p.pattern.split('<_>').flatMap((part, i) => i ? [h('em', {}, '<_>'), part] : [part])),
          h('span', { class: 'acts' },
            ui.button('', () => add(p.pattern), { icon: 'plus', small: true, title: 'Show only these lines' }),
            ui.button('', () => add(p.pattern, true), { icon: 'minus', small: true, title: 'Leave these lines out' })))));
    }, e => box.replaceChildren(h('p', { class: 'ex-err' }, e.message)));
    return box;
  }

  function fieldsPane() {
    const box = h('div', { class: 'ex-card' }, ui.row(ui.spinner('Finding fields'), 'Finding fields…'));
    const chip = (f, v) => h('span', { class: 'ex-val' }, h('code', { title: v }, v), filterButtons(f.name, v, f.parser));
    api('/query/fields?' + qs(last.base)).then(r => {
      if (!r.fields?.length) return box.replaceChildren(ui.empty('No fields found: these lines aren’t JSON or key=value.'));
      box.replaceChildren(h('p', { class: 'hint' }, 'Fields found in the newest 1,000 lines, by how many lines have them.'), ui.table([
        { key: 'name', label: 'Field' }, { key: 'type', label: 'Type' }, { key: 'count', label: 'Lines' },
        { key: 'cardinality', label: 'Distinct' },
        { key: 'values', label: 'Top values', format: (v, f) => h('div', { class: 'ex-vals' }, (v || []).slice(0, 5).map(x => chip(f, x)), !v?.length && h('span', { class: 'hint' }, 'many')) },
        { key: 'parser', label: 'From' },
      ], r.fields, { sort: true }));
    }, e => box.replaceChildren(h('p', { class: 'ex-err' }, e.message)));
    return box;
  }

  // ---- metric results: a chart and the numbers in a table
  function showSeries(r) {
    const list = r.series || [];
    if (!list.length) return out.replaceChildren(h('div', { class: 'ex-card' }, ui.empty('No data in this time range.')));
    const byT = new Map();
    const series = list.map((sr, i) => {
      for (const pt of sr.points) {
        if (!byT.has(pt.t)) byT.set(pt.t, { t: new Date(pt.t / 1e6), ns: pt.t });
        byT.get(pt.t)['s' + i] = pt.v;
      }
      return { key: 's' + i, label: labelText(sr.labels) || 'value' };
    });
    const rows = [...byT.values()].sort((a, b) => a.ns - b.ns);
    const st = r.stats || {};
    const c = ui.chart(rows, { type: 'line', x: 't', series, legend: 'table', stats: ['last', 'mean', 'max'], height: 280, label: last.q });
    showNotes(c, last.s.from, last.s.to);
    out.replaceChildren(
      h('div', { class: 'ex-card' },
        h('header', {}, h('h2', {}, `${list.length} series`), ui.row(h('span', { class: 'ex-stats' }, `${(st.lines ?? 0).toLocaleString()} lines read in ${st.ms ?? 0} ms`),
          noteButton(c, last.s.from, last.s.to, () => null))),
        c),
      h('div', { class: 'ex-card' }, ui.table([{ key: 'ns', label: 'Time', align: 'left', format: v => stamp(v).join(' ') }, ...series],
        rows.slice().reverse(), { sort: true })));
  }

  // ---- live: new lines as they come
  function setLive(on) {
    es?.close();
    es = null;
    clearInterval(watch);
    live.value = on;
    const q = qbox.value.trim();
    if (!on) return;
    if (!q) {
      live.value = false;
      return toast('Write a log query first', true);
    }
    let queue = [], frame = 0;
    es = new EventSource('/api/query/tail?' + qs({ q }));
    es.onmessage = e => {
      queue.push(JSON.parse(e.data));
      frame ||= requestAnimationFrame(() => {
        frame = 0;
        const lines = queue;
        queue = [];
        if (!view || last?.r.kind !== 'lines') return;
        const all = last.r.lines; // kept too, for redrawing when an option changes
        if (opts.order === 'backward') {
          all.unshift(...[...lines].reverse());
          all.length = Math.min(all.length, opts.limit);
        } else {
          all.push(...lines);
          all.splice(0, Math.max(0, all.length - opts.limit));
        }
        view.add(lines);
      });
    };
    es.addEventListener('dropped', e => toast(`Live: this browser missed ${e.data} lines`, true));
    es.onerror = () => {
      if (es?.readyState !== EventSource.CLOSED) return; // reconnecting by itself
      toast('Live stopped: the query can’t be followed (it needs a log query)', true);
      setLive(false);
    };
    watch = setInterval(() => root.isConnected || setLive(false), 2000); // the page was left
  }

  root.addEventListener('keydown', e => {
    if (e.key !== 'Escape' || e.defaultPrevented) return;
    if (!browser.hidden) toggleBrowser(false);
    else if (!custom.hidden) custom.hidden = true;
  });

  run();
}
