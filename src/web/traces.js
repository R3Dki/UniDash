// Explore's traces (/explore?kind=traces): a search, by a builder that writes TraceQL or by the text; the traces found;
// a trace's waterfall with the picked span's details; and the service graph. explore.js opens it, and its styles
// (.ex-…) are explore.js's. The query, range, tab and open trace live in the URL.
import * as ui from './ui.js';
import { h, addStyle } from './ui.js';
import { api, toast } from '/static/app.js';
import { head, copy, addToDashboard, quote, rangeOf, rangeParams, spanOf, rangePicker } from './explore.js';

addStyle(`
.tr-build { display: grid; grid-template-columns: repeat(auto-fill, minmax(170px, 1fr)); gap: 10px; }
.tr-attrs { display: grid; gap: 6px; }
.tr-attr { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; }
.tr-attr > .ui-input { flex: 1 1 160px; }
.tr-attr > select { flex: none; width: auto; }
.tr-hits { display: grid; gap: 2px; margin: 0; padding: 0; list-style: none; }
.tr-hit { display: grid; grid-template-columns: minmax(0, 2fr) minmax(0, 1.4fr) 10ch minmax(90px, 1fr) 14ch; align-items: center; gap: 12px; width: 100%;
  padding: 7px 10px; background: none; border: 0; border-radius: 8px; color: var(--text); font: inherit; font-size: 13px; text-align: left; cursor: pointer; }
.tr-hit:hover { background: var(--control); }
.tr-hit .nm { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.tr-hit .nm small { color: var(--muted); }
.tr-hit .when, .tr-hit .n { color: var(--muted); font-size: 12px; font-variant-numeric: tabular-nums; white-space: nowrap; }
.tr-hit .n { display: flex; align-items: center; gap: 6px; }
.tr-hit .dur { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; gap: 6px; font-size: 12px; font-variant-numeric: tabular-nums; }
.tr-hit .dur i { height: 6px; border-radius: 3px; background: var(--accent); }
.tr-hit.err .dur i { background: var(--bad); }
.tr-chips { display: flex; flex-wrap: wrap; gap: 4px; overflow: hidden; max-height: 22px; }
.tr-chip { display: inline-flex; align-items: center; gap: 4px; padding: 0 7px; border-radius: var(--radius-pill); background: var(--control); font-size: 11px; line-height: 20px; white-space: nowrap; }
.tr-chip i { width: 7px; height: 7px; border-radius: 2px; background: var(--c); }
.tr-head { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 12px; }
.tr-head h2 { flex: 1 1 auto; min-width: 0; overflow-wrap: anywhere; }
.tr-sub { color: var(--muted); font-size: 13px; font-variant-numeric: tabular-nums; }
.tr-span h3 { margin: 0; font-size: 15px; overflow-wrap: anywhere; }
.tr-event { display: grid; gap: 4px; padding: 6px 0; border-top: 1px solid var(--line); }
@media (max-width: 700px) {
  .tr-hit { grid-template-columns: minmax(0, 1fr) auto; }
  .tr-hit .tr-chips, .tr-hit .when { display: none; }
}
`);

const sec = ms => (ms / 1000).toFixed(3);
const listOf = (r, k) => Array.isArray(r) ? r : r?.[k] || []; // { values: […] } or the list itself
const here = p => '/explore?' + new URLSearchParams({ kind: 'traces', ...p });
const go = p => { // a new view in the address, which app.js draws from it (the same one again: run it again)
  if (here(p) !== location.pathname + location.search) history.pushState(null, '', here(p));
  dispatchEvent(new PopStateEvent('popstate'));
};

// ---- the API's answers, each read in one place

// found reads a trace of /api/spans/search (spanapi.go): { traceId, rootService, rootName, start, duration (ns), spans
// (how many), services: { name: { spans, errors } }, matched: [{ spans, matched }] }
export const found = t => {
  const svc = t.services || {};
  return { id: t.traceId, service: t.rootService ?? '', name: t.rootName ?? '', start: +t.start || 0, dur: +t.duration || 0, count: +t.spans || 0,
    services: Object.keys(svc), errors: Object.values(svc).reduce((n, x) => n + (+x.errors || 0), 0) };
};
// graphOf reads /api/spans/servicegraph: { nodes: [{ id, rate, errorShare, p50, p95 (s) }], edges: [{ source, target,
// rate, errors (calls a second), p95 }] }, as the network element's nodes and links
const rate = v => +(+v || 0).toPrecision(3);
export const graphOf = r => ({
  nodes: (r.nodes || []).map(n => ({ id: n.id, label: n.id || 'no service', icon: 'server', tone: n.errorShare > 0 ? 'bad' : undefined, stats: {
    'Req/s': String(rate(n.rate)), 'Errors %': +((+n.errorShare || 0) * 100).toFixed(1), p50: ui.duration(n.p50 * 1e9), p95: ui.duration(n.p95 * 1e9) } })),
  links: (r.edges || []).map(e => ({ from: e.source, to: e.target, value: +e.rate || 0, label: `${rate(e.rate)}/s` + (e.errors > 0 ? `, ${rate(e.errors)} errors/s` : ''),
    tone: e.errors > 0 ? 'bad' : undefined })),
});
// tagsOf reads /api/spans/tags ({ span: […], resource: […], intrinsic: […] }) as scoped names; valuesOf reads
// /api/spans/tags/{name}/values ({ values: [{ type, value }] })
const tagsOf = r => [...(r.span || []).map(k => 'span.' + k), ...(r.resource || []).map(k => 'resource.' + k)];
const valuesOf = r => listOf(r, 'values').map(v => v?.value ?? v);

// The builder's query: { service, name, status, min, max, attrs: [{ key, op, value }] }. traceQL writes it, parseQL
// reads it back from TraceQL that's only conditions joined by && (null for anything more).
const DUR = /^\d+(\.\d+)?(ns|us|µs|ms|s|m|h)$/;
const INTRINSIC = /^(name|status|statusMessage|kind|duration|rootName|rootServiceName|traceDuration|trace:id|span:id)$/;
const KEYWORD = /^(status|kind)$/; // their values are words, not strings
const literal = (v, key) => KEYWORD.test(key) || /^-?\d+(\.\d+)?$/.test(v) || DUR.test(v) || /^(true|false|nil)$/.test(v) || /^".*"$/.test(v) ? v : quote(v);
export function traceQL(b) {
  const c = [];
  if (b.service) c.push(`resource.service.name = ${quote(b.service)}`);
  if (b.name) c.push(`name = ${quote(b.name)}`);
  if (b.status) c.push(`status = ${b.status}`);
  if (DUR.test(b.min || '')) c.push(`duration >= ${b.min}`);
  if (DUR.test(b.max || '')) c.push(`duration <= ${b.max}`);
  for (const a of b.attrs || []) {
    const key = (a.key || '').trim(), v = (a.value || '').trim();
    if (key && v) c.push(`${/^(span|resource)?\./.test(key) || INTRINSIC.test(key) ? key : '.' + key} ${a.op || '='} ${literal(v, key)}`);
  }
  return c.length ? `{ ${c.join(' && ')} }` : '{}';
}
export function parseQL(text) {
  const m = text.trim().match(/^\{([\s\S]*)\}$/), b = { attrs: [] };
  if (!text.trim()) return b;
  if (!m) return null;
  const inner = m[1], parts = [];
  let cur = '', inq = false;
  for (let i = 0; i < inner.length; i++) { // split on && outside strings
    const ch = inner[i];
    if (inq) {
      cur += ch;
      if (ch === '\\') cur += inner[++i] ?? '';
      else if (ch === '"') inq = false;
    } else if (ch === '"') {
      inq = true;
      cur += ch;
    } else if (inner.startsWith('&&', i)) {
      parts.push(cur);
      cur = '';
      i++;
    } else cur += ch;
  }
  if (inq) return null;
  parts.push(cur);
  if (parts.length === 1 && !cur.trim()) return b;
  for (const p of parts) {
    const c = p.match(/^\s*([A-Za-z_.][\w.:]*)\s*(=~|!~|!=|>=|<=|=|>|<)\s*("(?:[^"\\]|\\.)*"|[\w.µ-]+)\s*$/);
    if (!c) return null;
    const [, key, op, raw] = c, str = raw[0] === '"';
    let v;
    try {
      v = str ? JSON.parse(raw) : raw;
    } catch {
      return null;
    }
    if (key === 'resource.service.name' && op === '=' && str && b.service == null) b.service = v;
    else if (key === 'name' && op === '=' && str && b.name == null) b.name = v;
    else if (key === 'status' && op === '=' && /^(error|ok|unset)$/.test(raw) && !b.status) b.status = v;
    else if (key === 'duration' && op === '>=' && DUR.test(raw) && !b.min) b.min = v;
    else if (key === 'duration' && op === '<=' && DUR.test(raw) && !b.max) b.max = v;
    else b.attrs.push({ key, op, value: str && literal(v, key) !== raw ? raw : v });
  }
  return b;
}

export default async function traces(main) {
  const params = new URLSearchParams(location.search);
  const range = rangeOf(params);
  const tab = () => new URLSearchParams(location.search).get('tab');
  const state = (r = range) => ({ ...q.value.trim() && { q: q.value.trim() }, ...rangeParams(r), ...tab() && { tab: tab() } });
  const out = h('div', { class: 'ex-out', 'aria-live': 'polite' });
  main.replaceChildren(head('traces', 'Explore traces',
    ui.button('Add to dashboard', () => addToDashboard(q.value.trim() || '{}', 'traces', { lang: 'traceql', viz: 'traces' }), { icon: 'plus', small: true, title: 'Put this search on a dashboard as a query panel' }),
    ui.button('Copy link', () => copy(location.href, 'Link copied'), { icon: 'copy', small: true, title: 'Copy a link to this view' })),
  h('div', { class: 'ex' }, out));

  // a trace's view, when the address names one
  const id = params.get('trace');
  if (id) return showTrace(out, id, params);

  // ---- the builder and the text box, kept in step: the builder writes the query, and shows the text's when it can
  let b = parseQL(params.get('q') || '') || { attrs: [] };
  const s0 = spanOf(range), when = { from: sec(s0.from), to: sec(s0.to) };
  const values = name => api(`/spans/tags/${encodeURIComponent(name)}/values?` + new URLSearchParams(when)).then(valuesOf, () => []);
  const tags = api('/spans/tags?' + new URLSearchParams(when)).then(tagsOf, () => []);
  const note = h('span', { class: 'hint', 'aria-live': 'polite' });
  const told = shown => (note.textContent = shown ? 'The builder and the query below change together.' : 'The builder can’t show this query: change the text, or the builder to replace it.');
  const write = () => {
    q.value = traceQL(b);
    told(true);
  };
  // listed is a text box offering the values list will give
  const listed = (label, list, value, set, placeholder) => {
    const box = ui.input(value || '', v => (set(v), write()), { label, placeholder, live: true }), dl = h('datalist', { id: 'tr-' + Math.random().toString(36).slice(2) });
    box.input.setAttribute('list', dl.id);
    box.append(dl);
    list.then(vs => dl.replaceChildren(...vs.slice(0, 500).map(v => h('option', { value: v }))));
    return box;
  };
  const fields = h('div', { class: 'tr-build' }), attrs = h('div', { class: 'tr-attrs' });
  const services = values('resource.service.name'), names = values('name');
  const drawBuilder = () => {
    fields.replaceChildren(
      ui.field('Service', listed('Service', services, b.service, v => (b.service = v), 'Any')),
      ui.field('Span name', listed('Span name', names, b.name, v => (b.name = v), 'Any')),
      ui.field('Status', ui.select([['', 'Any'], ['error', 'Error'], ['ok', 'OK'], ['unset', 'Unset']], b.status || '', v => (b.status = v, write()), { label: 'Status' })),
      ui.field('Longer than', ui.input(b.min, v => (b.min = v.trim(), write()), { label: 'Longer than', placeholder: '100ms', live: true })),
      ui.field('Shorter than', ui.input(b.max, v => (b.max = v.trim(), write()), { label: 'Shorter than', placeholder: '2s', live: true })));
    drawAttrs();
  };
  const drawAttrs = () => attrs.replaceChildren(...b.attrs.map((a, i) => h('div', { class: 'tr-attr' },
    listed('Attribute', tags, a.key, v => (a.key = v), 'span.http.status_code'),
    ui.select(['=', '!=', '>', '>=', '<', '<=', '=~', '!~'], a.op, v => (a.op = v, write()), { label: 'Comparison' }),
    ui.input(a.value || '', v => (a.value = v, write()), { label: 'Value', placeholder: '500', live: true }),
    ui.button('', () => (b.attrs.splice(i, 1), drawAttrs(), write()), { icon: 'x', small: true, title: 'Remove' }))));
  const q = ui.textarea(params.get('q') || '', null, { label: 'Query (TraceQL)', rows: 1, mono: true, placeholder: '{ resource.service.name = "api" && status = error }   (Enter runs)' });
  q.spellcheck = false;
  q.addEventListener('keydown', e => e.key === 'Enter' && !e.shiftKey && (e.preventDefault(), run()));
  q.addEventListener('input', () => {
    const p = parseQL(q.value);
    told(!!p);
    if (!p) return;
    b = p;
    drawBuilder();
  });
  const limit = ui.select([[20, '20 traces'], [50, '50 traces'], [100, '100 traces']], +params.get('limit') || 20, () => run(), { label: 'Traces' });
  const times = rangePicker(range, r => go({ ...state(r), limit: limit.value }));
  const builder = h('section', { class: 'ex-card' },
    fields,
    attrs,
    ui.row(ui.button('Attribute', () => (b.attrs.push({ op: '=' }), drawAttrs()), { icon: 'plus', small: true, kind: 'soft' }), note),
    h('div', { class: 'ex-q' }, h('div', { class: 'ex-qwrap' }, q), ui.button('Run', () => run(), { kind: 'primary', icon: 'play' })),
    h('div', { class: 'ex-time' }, times.quick, times.text, limit), times.custom);
  const run = () => go({ ...state(), limit: limit.value });
  drawBuilder();
  told(!!parseQL(q.value));

  const results = h('div', { class: 'ex-card' });
  const graph = h('div', { class: 'ex-card' });
  out.replaceChildren(ui.tabs([
    { label: 'Search', content: h('div', { class: 'ex' , style: 'padding: 0' }, builder, results) },
    { label: 'Service graph', content: () => (drawGraph(graph, when), graph) },
  ], { value: params.get('tab') === 'graph' ? 'Service graph' : 'Search', onchange: v => {
    const { tab: _, ...p } = state();
    history.replaceState(null, '', here(v === 'Search' ? p : { ...p, tab: 'graph' }));
  }, label: 'Traces views' }));

  // ---- the search
  const text = params.get('q');
  if (!text) return results.replaceChildren(ui.empty('Pick what to look for above, or write TraceQL, then Run. {} finds every trace.'));
  results.replaceChildren(ui.row(ui.spinner('Searching'), 'Searching…'));
  let r;
  try {
    r = await api('/spans/search?' + new URLSearchParams({ q: text, ...when, limit: limit.value }));
  } catch (e) {
    if (e.status === 401) throw e; // app.js asks to log in
    return results.replaceChildren(h('p', { class: 'ex-err', role: 'alert' }, e.message));
  }
  const list = listOf(r, 'traces').map(found), longest = Math.max(1, ...list.map(t => t.dur));
  const day = s0.to - s0.from > 864e5;
  results.replaceChildren(
    h('header', {}, h('h2', {}, `${list.length} trace${list.length === 1 ? '' : 's'}`), r.stats && h('span', { class: 'ex-stats' }, `${(r.stats.lines ?? 0).toLocaleString()} spans read in ${r.stats.ms ?? 0} ms` + (r.partial ? ', stopped at the most a search may read: narrow it down' : ''))),
    list.length ? h('ul', { class: 'tr-hits' }, list.map(t => h('li', {}, h('button', {
      type: 'button', class: 'tr-hit' + (t.errors ? ' err' : ''), onclick: () => go({ ...state(), trace: t.id, at: Math.round(t.start / 1e6) }),
      'aria-label': `${t.service} ${t.name}, ${ui.duration(t.dur)}, ${t.count} spans${t.errors ? `, ${t.errors} errors` : ''}`,
    },
    h('span', { class: 'nm' }, h('small', {}, t.service + ' '), t.name || '(no root span)'),
    h('span', { class: 'tr-chips' }, t.services.map(s => h('span', { class: 'tr-chip', style: `--c: ${ui.spanColor(s)}` }, h('i'), s || 'no service'))),
    h('span', { class: 'when' }, new Date(t.start / 1e6).toLocaleString([], day ? { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' } : { hour: '2-digit', minute: '2-digit', second: '2-digit' })),
    h('span', { class: 'dur' }, h('i', { style: `width: ${Math.max(2, t.dur / longest * 100)}%` }), ui.duration(t.dur)),
    h('span', { class: 'n' }, `${t.count} span${t.count === 1 ? '' : 's'}`, t.errors ? ui.badge(String(t.errors), 'bad', { icon: 'alert' }) : null)))))
      : ui.empty('No traces match in this time range.'));
}

async function drawGraph(box, when) {
  box.replaceChildren(ui.row(ui.spinner('Loading the service graph'), 'Loading…'));
  try {
    const r = await api('/spans/servicegraph?' + new URLSearchParams(when)), g = graphOf(r);
    box.replaceChildren(g.nodes.length ? ui.network(g, { label: 'Service graph', height: 460, detail: true })
      : ui.empty('No calls between services in this time range: the graph needs client and server spans of different services.'),
    h('p', { class: 'hint' }, 'Services and the calls between them, from client spans and their server children in another service. Red: errors.'
      + (r.sampled < 1 ? ` From ${(r.spans ?? 0).toLocaleString()} spans, ${Math.round(r.sampled * 100)}% of the traces: the most one graph may read.` : '')));
  } catch (e) {
    box.replaceChildren(h('p', { class: 'ex-err', role: 'alert' }, e.message));
  }
}

// ---- one trace

// logsLink is Explore's logs for the trace (and span) around its time
const logsLink = (trace, span, from, to) => '/explore?' + new URLSearchParams({
  q: `{module=~".+"} | trace_id=${quote(trace)}` + (span ? ` | span_id=${quote(span)}` : ''), from: Math.round(from), to: Math.round(to) });

async function showTrace(out, id, params) {
  const back = ui.button('Search', () => go(Object.fromEntries([...params].filter(([k]) => !['kind', 'trace', 'at'].includes(k)))), { icon: 'chevron-left', small: true });
  out.replaceChildren(ui.row(back, ui.spinner('Loading the trace'), 'Loading the trace…'));
  const p = new URLSearchParams();
  const at = +params.get('at'); // when the trace started (ms), if known: it's looked for around then
  if (at) p.set('from', sec(at - 36e5)), p.set('to', sec(at + 36e5));
  let spans;
  try {
    const r = await api(`/spans/trace/${encodeURIComponent(id)}?` + p);
    spans = listOf(r, 'spans');
  } catch (e) {
    if (e.status === 401) throw e;
    return out.replaceChildren(ui.row(back), h('p', { class: 'ex-err', role: 'alert' }, e.status === 404 ? `No trace ${id} in the store.` : e.message));
  }
  if (!spans.length) return out.replaceChildren(ui.row(back), ui.empty(`No spans of trace ${id} were found: it may be older than spans are kept.`));
  const t0 = Math.min(...spans.map(s => +s.start)), t1 = Math.max(...spans.map(s => +s.start + +s.dur));
  const ids = new Set(spans.map(s => s.span_id)), root = spans.find(s => !ids.has(s.parent_id)) || spans[0];
  const svc = s => s.resource?.['service.name'] ?? '';
  const detail = h('section', { class: 'ex-card tr-span', 'aria-live': 'polite' }, ui.empty('Click a span (or press Enter on it) for its attributes, events and links.'));
  const wf = ui.waterfall(spans, { label: `Trace ${root.name}`, onSelect: s => showSpan(detail, s, id, t0), height: Math.min(560, Math.max(160, spans.length * 24 + 28)) });
  const errs = spans.filter(s => s.status === 'error').length;
  const profile = h('section', { class: 'ex-card', hidden: true, 'aria-live': 'polite' });
  const showProfile = () => {
    profile.hidden = !profile.hidden;
    if (!profile.hidden) spanProfile(profile, [...ids], t0, t1, 'this trace');
  };
  out.replaceChildren(
    h('section', { class: 'ex-card' },
      h('div', { class: 'tr-head' }, back, h('h2', {}, `${svc(root)}: ${root.name}`),
        ui.button('Logs for this trace', () => location.assign(logsLink(id, '', t0 / 1e6 - 3e5, t1 / 1e6 + 3e5)), { icon: 'search', small: true }),
        ids.size <= 500 && ui.button('Profile for this trace', showProfile, { icon: 'activity', small: true }), // more ids make too long an address
        ui.button('Copy trace id', () => copy(id, 'Trace id copied'), { icon: 'copy', small: true })),
      h('span', { class: 'tr-sub' }, [ui.duration(t1 - t0), `${spans.length} spans`, `${new Set(spans.map(svc)).size} services`, errs && `${errs} with errors`,
        new Date(t0 / 1e6).toLocaleString(), id].filter(Boolean).join(' · ')),
      wf),
    profile,
    detail);
}

// spanProfile fills box with the CPU profile of spans (ids) that ran from t0 to t1 (ns): their samples, as profilers
// label them with span_id (Pyroscope's OpenTelemetry integration does), kept while profiles are raw
async function spanProfile(box, ids, t0, t1, what) {
  box.replaceChildren(ui.row(ui.spinner('Loading the profile'), 'Loading the profile…'));
  try {
    // a profile covers some seconds and is dated by their start, so it may begin before the span
    const t = await api('/profiles/merge?' + new URLSearchParams({ spans: ids.join(','), from: sec(t0 / 1e6 - 6e4), to: sec(t1 / 1e6 + 6e4) }));
    box.replaceChildren(h('header', {}, h('h2', {}, `CPU profile of ${what}`)), t.total ? ui.flame(t, { label: `CPU profile of ${what}` })
      : ui.empty(`No profile for ${what}. Profiles are matched to spans only when the profiler labels its samples with span_id, and only while they're kept raw (a day by default).`));
  } catch (e) {
    if (e.status === 401) throw e;
    box.replaceChildren(h('p', { class: 'ex-err', role: 'alert' }, e.message));
  }
}

// showSpan fills box with a span's details: what it is, its attributes, resource, events and links
function showSpan(box, s, trace, t0) {
  const kv = o => Object.keys(o || {}).length ? ui.table([{ key: 'k', label: 'Name', align: 'left' }, { key: 'v', label: 'Value', align: 'left' }],
    Object.entries(o).sort().map(([k, v]) => ({ k, v: typeof v === 'string' ? v : JSON.stringify(v) })), { sort: true }) : ui.text('None', { muted: true, size: 'sm' });
  const at = ns => '+' + ui.duration(ns - t0);
  box.replaceChildren(...[
    h('div', { class: 'tr-head' }, h('h3', {}, `${s.resource?.['service.name'] ?? ''} · ${s.name}`),
      s.kind && ui.badge(s.kind, 'neutral'), s.status === 'error' ? ui.badge('Error', 'bad', { icon: 'alert' }) : s.status === 'ok' && ui.badge('OK', 'good'),
      ui.button('Logs for this span', () => location.assign(logsLink(trace, s.span_id, s.start / 1e6 - 6e4, (s.start + s.dur) / 1e6 + 6e4)), { icon: 'search', small: true })),
    s.status_message && ui.alert(s.status_message, { tone: 'bad', title: 'Status message' }),
    ui.keyValue({ Duration: ui.duration(s.dur), Starts: at(s.start) + ' after the trace', 'Span id': s.span_id, 'Parent id': s.parent_id || 'none: a root span',
      ...s.scope_name && { Scope: [s.scope_name, s.scope_version].filter(Boolean).join(' ') } }),
    ui.tabs([
      { label: 'Attributes', content: kv(s.span) },
      { label: 'Resource', content: () => kv(s.resource) },
      { label: `Events (${s.events?.length || 0})`, content: () => s.events?.length ? h('div', {}, s.events.map(e => h('div', { class: 'tr-event' },
        h('b', {}, `${at(e.t)} · ${e.name}`), Object.keys(e.attrs || {}).length > 0 && kv(e.attrs)))) : ui.text('None', { muted: true, size: 'sm' }) },
      { label: `Links (${s.links?.length || 0})`, content: () => s.links?.length ? h('div', {}, s.links.map(l => h('div', { class: 'tr-event' },
        ui.row(ui.button(`Trace ${l.trace_id.slice(0, 12)}…`, () => go({ trace: l.trace_id }), { icon: 'external', small: true }), h('code', {}, 'span ' + l.span_id)),
        Object.keys(l.attrs || {}).length > 0 && kv(l.attrs)))) : ui.text('None', { muted: true, size: 'sm' }) },
      { label: 'Profile', content: () => {
        const p = h('div', { 'aria-live': 'polite' });
        spanProfile(p, [s.span_id], s.start, s.start + s.dur, 'this span');
        return p;
      } },
    ], { label: 'Span details' })].filter(Boolean));
  if (!box.matches(':focus-within')) box.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
}
