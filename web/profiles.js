// Explore's profiles (/explore?kind=profiles): a profile type, labels and a range; the total over time, a flame graph
// and a table of functions, and Compare, a diff against an earlier range. explore.js opens it, and its styles (.ex-…)
// are explore.js's. The type, labels, range and comparison live in the URL.
import * as ui from './ui.js';
import { h, addStyle } from './ui.js';
import { api, bytes } from '/static/app.js';
import { head, copy, addToDashboard, withMatcher, rangeOf, rangeParams, spanOf, rangePicker } from './explore.js';

addStyle(`
.pr-pick { display: grid; grid-template-columns: minmax(200px, 1.2fr) minmax(200px, 1.5fr) repeat(3, minmax(130px, 1fr)); gap: 10px; align-items: end; }
@media (max-width: 900px) { .pr-pick { grid-template-columns: repeat(auto-fill, minmax(180px, 1fr)); } }
.pr-pick select { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
.pr-fn { padding: 0; background: none; border: 0; color: var(--accent); font: 12px var(--mono); text-align: left; overflow-wrap: anywhere; cursor: pointer; }
.pr-fn:hover { text-decoration: underline; }
.pr-fns { max-height: 420px; overflow: auto; }
.pr-fns td.num { white-space: nowrap; }
`);

const sec = ms => (ms / 1000).toFixed(3);
const listOf = (r, k) => Array.isArray(r) ? r : r?.[k] || [];
const pct = x => Number.isFinite(x) ? +(x * 100).toFixed(Math.abs(x) < 0.1 ? 1 : 0) + '%' : '—';

// ---- the API's answers, each read in one place

// typesOf reads /api/profiles/types: Pyroscope's type ids (name:sample_type:sample_unit:period_type:period_unit), as
// strings or { id }.
const typesOf = r => listOf(r, 'types').map(t => typeof t === 'string' ? t : t?.id).filter(Boolean);
const typeText = id => {
  const [name, sample, unit] = id.split(':');
  return `${name} · ${sample}` + (unit ? ` (${unit})` : '');
};
// rowsOf reads /api/profiles/series, shaped like /api/query's ({ series: [{ labels, points: [{ t (ns), v }] }] }), as
// chart rows of the total
const rowsOf = r => {
  const at = new Map();
  for (const s of r.series || []) for (const p of s.points || []) at.set(p.t, (at.get(p.t) || 0) + p.v);
  return [...at].sort((a, b) => a[0] - b[0]).map(([t, v]) => ({ t: new Date(t / 1e6), v }));
};

const BASELINES = [['', 'Off'], ['before', 'The time just before'], ['day', 'A day earlier'], ['week', 'A week earlier']];
const shift = { before: s => s.to - s.from, day: () => 864e5, week: () => 6048e5 };

export default async function profiles(main) {
  const params = new URLSearchParams(location.search);
  const range = rangeOf(params), s = spanOf(range);
  const when = { from: sec(s.from), to: sec(s.to) }, out = h('div', { class: 'ex-out', 'aria-live': 'polite' });
  const go = (p, r = range) => {
    const url = '/explore?' + new URLSearchParams({ kind: 'profiles', type: type.value || '', q: sel.value.trim(), ...rangeParams(r), compare: cmp.value || '', ...p });
    if (url !== location.pathname + location.search) history.pushState(null, '', url);
    dispatchEvent(new PopStateEvent('popstate'));
  };
  const times = rangePicker(range, r => go({}, r));
  const type = h('select', { 'aria-label': 'Profile type', onchange: () => go({}) }); // its options come with the types
  const sel = ui.input(params.get('q') || '{}', null, { label: 'Labels', placeholder: '{service_name="api"}' });
  sel.input.classList.add('mono');
  sel.input.addEventListener('keydown', e => e.key === 'Enter' && go({}));
  const cmp = ui.select(BASELINES, params.get('compare') || '', () => go({}), { label: 'Compare with' });
  // a label and one of its values add name="value" to the labels
  const labelPick = h('select', { 'aria-label': 'Label', onchange: async () => {
    const name = labelPick.value, vals = listOf(await api(`/profiles/labels/${encodeURIComponent(name)}/values?` + new URLSearchParams(when)).catch(() => []), 'values');
    valuePick.replaceChildren(h('option', { value: '', disabled: true, selected: true }, `Pick a ${name}`), ...vals.map(v => h('option', { value: v }, v)));
    valuePick.disabled = false;
  } }, h('option', {}, 'Add a label…'));
  const valuePick = h('select', { 'aria-label': 'Value', disabled: true, onchange: () => go({ q: withMatcher(sel.value, labelPick.value, valuePick.value) }) }, h('option', {}, 'Value'));
  main.replaceChildren(head('profiles', 'Explore profiles',
    ui.button('Add to dashboard', () => addToDashboard(sel.value.trim(), 'flame', { viz: 'flame', profile: type.value }), { icon: 'plus', small: true, title: 'Put this flame graph on a dashboard as a query panel' }),
    ui.button('Copy link', () => copy(location.href, 'Link copied'), { icon: 'copy', small: true, title: 'Copy a link to this view' })),
  h('div', { class: 'ex' },
    h('section', { class: 'ex-card' },
      h('div', { class: 'pr-pick' }, ui.field('Profile type', type), ui.field('Labels', sel), ui.field('Add a label', labelPick), ui.field('Its value', valuePick),
        ui.field('Compare with', cmp)),
      h('div', { class: 'ex-time' },
        times.quick, times.text, ui.button('Run', () => go({}), { kind: 'primary', icon: 'play' })), times.custom),
    out));

  let types;
  try {
    [types] = await Promise.all([api('/profiles/types?' + new URLSearchParams(when)).then(typesOf),
      api('/profiles/labels?' + new URLSearchParams(when)).then(r => labelPick.replaceChildren(h('option', { value: '', disabled: true, selected: true }, 'Add a label…'),
        ...listOf(r, 'labels').filter(l => !l.startsWith('__')).map(l => h('option', { value: l }, l))), () => {})]);
  } catch (e) {
    if (e.status === 401) throw e; // app.js asks to log in
    return out.replaceChildren(h('p', { class: 'ex-err', role: 'alert' }, e.message));
  }
  if (!types.length) return out.replaceChildren(ui.empty('No profiles in this time range. Send some with the pyroscope or OpenTelemetry module, or to /ingest with an API token.'));
  const t = types.includes(params.get('type')) ? params.get('type') : types.find(x => x.startsWith('process_cpu')) || types[0];
  type.replaceChildren(...types.map(x => h('option', { value: x, selected: x === t }, typeText(x))));

  // ---- the total over time, the flame graph and the functions
  const base = { type: t, q: sel.value.trim() || '{}' }, compare = shift[cmp.value];
  const chartBox = h('section', { class: 'ex-card' }, ui.spinner('Loading')), flameBox = h('section', { class: 'ex-card' }, ui.row(ui.spinner('Merging the profiles'), 'Merging the profiles…'));
  const fnBox = h('section', { class: 'ex-card' });
  out.replaceChildren(chartBox, flameBox, fnBox);
  const fail = (box, e) => box.replaceChildren(h('p', { class: 'ex-err', role: 'alert' }, e.message));
  const unit = t.split(':')[2] || '';
  const fv = v => unit === 'nanoseconds' ? ui.duration(v) : unit === 'bytes' ? bytes(v) : `${Math.round(v).toLocaleString()} ${unit}`;
  const [k, chartUnit] = unit === 'nanoseconds' ? [1e9, 's'] : unit === 'bytes' ? [2 ** 20, 'MB'] : [1, unit]; // the chart's scale

  api('/profiles/series?' + new URLSearchParams({ ...base, ...when, step: Math.max(1, Math.round((s.to - s.from) / 1000 / 120)) })).then(r => {
    const rows = rowsOf(r).map(x => ({ t: x.t, v: x.v / k }));
    const c = ui.chart(rows, { x: 't', series: [{ key: 'v', label: typeText(t) }], type: 'area', gradient: true, height: 140, unit: chartUnit, label: `${typeText(t)} over time`,
      xFormat: d => d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
    chartBox.replaceChildren(h('header', {}, h('h2', {}, 'Total over time'), h('span', { class: 'ex-stats' }, chartUnit === 's' ? 'seconds a step' : chartUnit)), rows.length ? c : ui.empty('No samples in this time range.'));
  }, e => fail(chartBox, e));

  let tree;
  try {
    const b = compare && { from: sec(s.from - compare(s)), to: sec(s.to - compare(s)) };
    // a diff's first range is the one compared with (ui.flame's base)
    tree = await api(compare ? '/profiles/diff?' + new URLSearchParams({ ...base, ...b, from2: when.from, to2: when.to }) : '/profiles/merge?' + new URLSearchParams({ ...base, ...when }));
  } catch (e) {
    return fail(flameBox, e);
  }
  const fl = ui.flame(tree, { label: typeText(t) });
  flameBox.replaceChildren(h('header', {}, h('h2', {}, compare ? `Flame graph, against ${BASELINES.find(x => x[0] === cmp.value)[1].toLowerCase()}` : 'Flame graph'),
    h('span', { class: 'ex-stats' }, fv(tree.total2 ?? tree.total ?? 0) + ' in all')), fl);
  const fns = fl.functions(), root = fns[0] || { total: 1, baseTotal: 1 }; // the first is the root: everything
  const cols = [
    { key: 'name', label: 'Function', align: 'left', format: v => h('button', { type: 'button', class: 'pr-fn', title: 'Find it in the flame graph', onclick: () => fl.find(v) }, v) },
    { key: 'self', label: 'Self', format: v => `${fv(v)} · ${pct(v / (root.total || 1))}` },
    { key: 'total', label: 'Total', format: v => `${fv(v)} · ${pct(v / (root.total || 1))}` },
    ...compare ? [{ key: 'change', label: 'Change in self', format: v => (v > 0 ? '+' : '') + pct(v) }] : []];
  const rows = fns.slice(1).map(f => ({ ...f, ...compare && { change: f.self / (root.total || 1) - f.baseSelf / (root.baseTotal || 1) } })).sort((a, b) => b.self - a.self);
  fnBox.replaceChildren(h('header', {}, h('h2', {}, 'Functions'), h('span', { class: 'ex-stats' }, `${rows.length.toLocaleString()} functions; a click finds one in the flame graph`)),
    h('div', { class: 'pr-fns' }, ui.table(cols, rows.slice(0, 1000), { sort: true, empty: 'No functions' })));
}
