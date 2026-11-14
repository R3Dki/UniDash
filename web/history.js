// How long history is kept (a Settings section), and a chart of one feed's history.
import { h, addStyle, api, attempt, buttons, field } from '/static/app.js';

addStyle(`
.hs-row { display: grid; grid-template-columns: 1fr 1fr auto; gap: 0.5rem; align-items: end; }
.hs-rule { display: grid; grid-template-columns: 2fr 1fr 1fr 1fr auto auto; gap: 0.5rem; align-items: end; }
.hs-rule .check { margin-bottom: 0.5rem; white-space: nowrap; }
.hs-chart { display: grid; gap: 0.4rem; }
.hs-chart .bar { display: flex; gap: 0.4rem; flex-wrap: wrap; }
.hs-chart .bar select { width: auto; flex: 1; }
.hs-chart svg { width: 100%; height: 180px; border: 1px solid var(--line); border-radius: 8px; }
.hs-chart .band { fill: var(--accent); opacity: 0.18; }
.hs-chart .line { fill: none; stroke: var(--accent); stroke-width: 1.5; vector-effect: non-scaling-stroke; }
.hs-chart text { fill: currentColor; font-size: 11px; opacity: 0.7; }
`);

const DAY = 86400;
const days = s => +(s / DAY).toFixed(2);
const num = (v, attrs) => h('input', { type: 'number', min: 0, step: 'any', value: v ?? '', ...attrs });

export async function historySection() {
  const set = await api('/history/settings');
  const raw = num(days(set.raw), { required: true }), del = num(days(set.delete), { required: true });
  const logs = num(days(set.logs), { required: true });
  const stageBox = h('div'), ruleBox = h('div');
  const stageRow = st => {
    const row = h('div', { class: 'hs-row' },
      field('From this age (days)', num(days(st.after), { required: true, class: 'after' })),
      field('One point every (minutes)', num(+(st.every / 60).toFixed(2), { required: true, min: 0.02, class: 'every' })),
      h('button', { type: 'button', 'aria-label': 'Remove this stage', onclick: () => row.remove() }, '✕'));
    stageBox.append(row);
  };
  const ruleRow = (key, r = {}) => {
    const row = h('div', { class: 'hs-rule' },
      field('Module or feed', h('input', { value: key, required: true, placeholder: 'logs or desk/system', class: 'key' })),
      field('As received (days)', num(r.raw != null ? days(r.raw) : '', { placeholder: 'Default', class: 'raw' })),
      field('Delete after (days)', num(r.delete != null ? days(r.delete) : '', { placeholder: 'Default', class: 'del' })),
      field('Log lines (days)', num(r.logs != null ? days(r.logs) : '', { placeholder: 'Default', class: 'logs' })),
      h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: !!r.off, class: 'off' }), "Don't save"),
      h('button', { type: 'button', 'aria-label': 'Remove this exception', onclick: () => row.remove() }, '✕'));
    ruleBox.append(row);
  };
  (set.stages || []).forEach(stageRow);
  Object.entries(set.rules || {}).sort().forEach(([k, r]) => ruleRow(k, r));
  const val = (row, cls) => row.querySelector('.' + cls).value;
  return h('section', {}, h('h3', {}, 'History'),
    h('p', { class: 'hint' }, 'Every message of a module with a table is saved as a row of it. After a while the numbers are averaged into fewer points (keeping the lowest and highest), and later averaged again, until they are deleted. Other text is deleted when its time as received is up. Modules that write logs, like the journal, keep their lines in the log store instead, for their own time. The storage limits under Rules can push data out earlier.'),
    h('form', {
      onsubmit: async e => {
        e.preventDefault();
        const opt = v => v === '' ? undefined : Math.round(v * DAY);
        const body = {
          raw: Math.round(raw.value * DAY), delete: Math.round(del.value * DAY), logs: Math.round(logs.value * DAY),
          stages: [...stageBox.children].map(r => ({ after: Math.round(val(r, 'after') * DAY), every: Math.round(val(r, 'every') * 60) }))
            .sort((a, b) => a.after - b.after),
          rules: Object.fromEntries([...ruleBox.children].map(r => [val(r, 'key').trim(),
            { raw: opt(val(r, 'raw')), delete: opt(val(r, 'del')), logs: opt(val(r, 'logs')), off: r.querySelector('.off').checked }])),
        };
        await attempt(() => api('/history/settings', { method: 'PUT', body }), 'History settings saved');
      },
    },
    field('Keep as received for (days)', raw),
    h('fieldset', {}, h('legend', {}, 'Then compress'), stageBox,
      h('button', { type: 'button', onclick: () => stageRow({ after: 30 * DAY, every: 3600 }) }, 'Add a stage')),
    field('Delete after (days)', del, '0 keeps it forever.'),
    field('Keep log lines for (days)', logs, 'For modules that write logs. 0 keeps them until the log store is full.'),
    h('fieldset', {}, h('legend', {}, 'Exceptions'),
      h('p', { class: 'hint' }, 'For a module everywhere (logs), or one feed (desk/logs, server/weather). Empty boxes follow the settings above; a feed\'s exception wins over its module\'s.'),
      ruleBox, h('button', { type: 'button', onclick: () => ruleRow('') }, 'Add an exception')),
    buttons(h('button', { class: 'primary' }, 'Save history settings'))));
}

const RANGES = [['1 hour', 3600], ['1 day', DAY], ['1 week', 7 * DAY], ['1 month', 30 * DAY], ['1 year', 365 * DAY]];

// chart shows one number of a feed over time: the average as a line, the lowest and highest as a band.
export function chart(feed) {
  const fieldSel = h('select', { 'aria-label': 'Value', onchange: () => draw() });
  const range = h('select', { 'aria-label': 'Time span', onchange: () => load() },
    RANGES.map(([t, s], i) => h('option', { value: s, selected: i === 1 }, t)));
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 600 180');
  svg.setAttribute('preserveAspectRatio', 'none');
  svg.setAttribute('role', 'img');
  const box = h('div', { class: 'hs-chart' }, h('h4', {}, 'History'), h('div', { class: 'bar' }, fieldSel, range), svg);
  let data = { fields: [], points: [] };
  const el = (tag, attrs, text) => {
    const e = document.createElementNS('http://www.w3.org/2000/svg', tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    if (text != null) e.textContent = text;
    return e;
  };
  const draw = () => {
    const f = fieldSel.value, to = data.to, from = data.from;
    const pts = data.points.filter(p => p.v[f]).map(p => ({ t: p.t, v: p.v[f] }));
    svg.replaceChildren();
    if (!pts.length) {
      svg.append(el('text', { x: 300, y: 95, 'text-anchor': 'middle' }, f ? 'No history for this value yet' : 'No numbers in this feed yet'));
      svg.setAttribute('aria-label', 'No history');
      return;
    }
    let lo = Math.min(...pts.map(p => p.v[1])), hi = Math.max(...pts.map(p => p.v[2]));
    if (lo === hi) { lo -= 1; hi += 1; }
    const x = t => 40 + (t - from) / (to - from) * 555, y = v => 165 - (v - lo) / (hi - lo) * 150;
    const band = pts.map(p => `${x(p.t)},${y(p.v[2])}`).concat(pts.slice().reverse().map(p => `${x(p.t)},${y(p.v[1])}`)).join(' ');
    svg.append(el('polygon', { class: 'band', points: band }),
      el('polyline', { class: 'line', points: pts.map(p => `${x(p.t)},${y(p.v[0])}`).join(' ') }),
      el('text', { x: 2, y: 14 }, +hi.toFixed(2)), el('text', { x: 2, y: 168 }, +lo.toFixed(2)),
      el('text', { x: 40, y: 178 }, new Date(from * 1000).toLocaleString()),
      el('text', { x: 595, y: 178, 'text-anchor': 'end' }, new Date(to * 1000).toLocaleString()));
    const last = pts[pts.length - 1].v;
    svg.setAttribute('aria-label', `${f} from ${+lo.toFixed(2)} to ${+hi.toFixed(2)}, last ${+last[0].toFixed(2)}`);
  };
  const load = async () => {
    const to = Math.floor(Date.now() / 1000), from = to - +range.value;
    const r = await attempt(() => api(`/history?feed=${encodeURIComponent(feed)}&from=${from}&to=${to}&points=300`));
    if (!r) return;
    data = { ...r, from, to };
    const keep = fieldSel.value;
    fieldSel.replaceChildren(...(r.fields || []).map(f => h('option', { value: f, selected: f === keep }, f)));
    draw();
  };
  load();
  return box;
}
