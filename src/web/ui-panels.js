// ui-panels.js: elements for dashboard panels like Grafana's: states over time (stateTimeline), values or states in a
// grid by time (statusHistory), values bucketed (histogram), text (markdown), alerts (alertList) and dashboards
// (dashboardList). ui.js passes them on, so widgets use ui.stateTimeline(…) and so on. The charts among them look and
// behave like ui.chart: the same colors, .ui-tip hover readout, keyboard focus and "open larger" view.
//
// ui.js re-exports this file, so the imports below are used only inside functions, never at the top level.
import { h, icon, format, level, input, empty, expand, moreButton, button, _ } from './ui.js';

const ms = t => t instanceof Date ? +t : typeof t === 'string' && isNaN(t) ? Date.parse(t) : +t;

// dur is a length of time in its two largest units: 45 s, 12 min, 3 h 20 min, 2 d 4 h.
function dur(t) {
  let s = Math.max(0, Math.round(t / 1000)), first = '';
  for (const [k, u] of [[86400, 'd'], [3600, 'h'], [60, 'min'], [1, 's']]) {
    const n = Math.floor(s / k);
    s %= k;
    if (first) return n ? `${first} ${n} ${u}` : first;
    if (n) first = `${n} ${u}`;
  }
  return first || '0 s';
}

// timeTicks are [ms, text] at round times (1 s … 1 week apart, on the local clock) from a to b, about n of them.
const STEPS = [1, 5, 15, 30, 60, 300, 900, 1800, 3600, 10800, 21600, 43200, 86400, 172800, 604800].map(s => s * 1000);
function timeTicks(a, b, n) {
  const step = STEPS.find(s => s >= (b - a) / Math.max(1, n)) || STEPS.at(-1), tz = new Date(a).getTimezoneOffset() * 6e4, out = [];
  const f = step >= 864e5 ? { month: 'short', day: 'numeric' } : { hour: '2-digit', minute: '2-digit', second: step < 6e4 ? '2-digit' : undefined };
  for (let t = Math.ceil((a - tz) / step) * step + tz; t <= b && out.length < 60; t += step) out.push([t, new Date(t).toLocaleString([], f)]);
  return out;
}

// readout fills tip (a .ui-tip, like charts') with a title and lines of [color, value, text], and puts it by x, y in box.
function readout(tip, box, x, y, title, lines) {
  tip.replaceChildren(h('small', {}, title), ...lines.map(([c, v, t]) => h('div', { style: `--c: ${c || 'transparent'}` }, h('i'), h('b', {}, v), t && h('span', {}, t))));
  tip.hidden = false;
  const w = tip.offsetWidth, th = tip.offsetHeight;
  tip.style.left = Math.max(0, x + 14 + w > box.clientWidth ? x - 14 - w : x + 14) + 'px';
  tip.style.top = _.clamp(y - th / 2, 0, Math.max(0, box.clientHeight - th)) + 'px';
}

// painter gives each state its [color, text color]: from states ({ online: 'good' }, tones or CSS colors), else the
// next chart color, kept for the element's life so a state doesn't change color between updates.
function painter(states = {}) {
  const seen = new Map();
  return s => {
    if (!seen.has(s)) seen.set(s, states[s] ? _.paint(states[s]) : _.paint(null, [...seen.keys()].filter(k => !states[k]).length, 8));
    return seen.get(s);
  };
}
const byStates = (list, states = {}) => { // states in the order states lists them, then as they come
  const at = s => Object.keys(states).indexOf(String(s)) + 1 || 1e9;
  return [...new Set(list)].sort((a, b) => at(a) - at(b));
};

// cells wires the readout of items with data-r (row) and data-i in box: under the pointer or a tap, or with the arrow
// keys once box is focused (left and right along a row, up and down to the same time in the next row, Home, End);
// Esc hides it. info(r, i) returns { title, lines }. refresh() shows the same item again after a redraw.
function cells(box, tip, info) {
  let cur = null;
  const at = c => c && box.querySelector(`[data-r="${c[0]}"][data-i="${c[1]}"]`);
  const show = (c, x, y) => {
    box.querySelector('.on')?.classList.remove('on');
    const e = at(c);
    cur = e ? c : null;
    if (!e) return void (tip.hidden = true);
    e.classList.add('on');
    const b = box.getBoundingClientRect(), q = e.getBoundingClientRect(), m = info(+c[0], +c[1]);
    readout(tip, box, x ?? q.left + q.width / 2 - b.left, y ?? q.top + q.height / 2 - b.top, m.title, m.lines);
  };
  const point = e => {
    const t = e.target.closest?.('[data-r]'), b = box.getBoundingClientRect();
    if (t) show([t.dataset.r, t.dataset.i], e.clientX - b.left, e.clientY - b.top);
    else if (!e.target.closest?.('.track')) show(null); // the gaps between cells keep it
  };
  box.addEventListener('pointermove', point);
  box.addEventListener('pointerdown', point);
  box.addEventListener('pointerleave', e => e.pointerType === 'mouse' && show(null));
  box.addEventListener('blur', () => show(null));
  const items = () => [...box.querySelectorAll('[data-r]')];
  const key = q => q && [q.dataset.r, q.dataset.i];
  box.addEventListener('focus', () => { // the latest item of the first row
    const all = items();
    if (box.matches(':focus-visible') && !cur && all.length) show(key(all.filter(q => q.dataset.r === all[0].dataset.r).at(-1)));
  });
  const ends = q => {
    const r = q.getBoundingClientRect();
    return [r.left, r.right];
  };
  const off = (q, x) => { // how far x is from q's span
    const [l, r] = ends(q);
    return x < l ? l - x : x > r ? x - r : 0;
  };
  box.addEventListener('keydown', e => {
    if (e.target !== box) return;
    if (e.key === 'Escape' && cur) return void (e.preventDefault(), show(null));
    const all = items(), now = at(cur), row = r => all.filter(q => q.dataset.r === r);
    if (!all.length) return;
    let next;
    if (!now) next = { ArrowRight: all[0], ArrowDown: all[0], Home: all[0], ArrowLeft: all.at(-1), ArrowUp: all.at(-1), End: all.at(-1) }[e.key];
    else if (/^(ArrowLeft|ArrowRight|Home|End)$/.test(e.key)) {
      const list = row(now.dataset.r), k = list.indexOf(now);
      next = list[_.clamp({ Home: 0, End: list.length - 1, ArrowLeft: k - 1, ArrowRight: k + 1 }[e.key], 0, list.length - 1)];
    } else if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
      const rows = [...new Set(all.map(q => q.dataset.r))], r = rows[rows.indexOf(now.dataset.r) + (e.key === 'ArrowDown' ? 1 : -1)];
      const x = ends(now).reduce((a, b) => (a + b) / 2);
      next = r == null ? now : row(r).reduce((a, q) => off(q, x) < off(a, x) ? q : a);
    }
    if (next) {
      e.preventDefault();
      show(key(next));
    }
  });
  return { refresh: () => cur && show(cur) };
}

// lanes is the box rows draw in, with a label column, for stateTimeline and statusHistory.
function lanes(cls, o, rows) {
  const tip = h('div', { class: 'ui-tip', hidden: true, 'aria-live': 'polite' }), grid = h('div', { class: 'lanes' });
  const box = h('div', { class: 'box', tabIndex: 0, role: 'group' }, grid, tip), keys = h('div', { class: 'ui-legend' });
  if (o.height != null) _.tall(box, o.height, 120);
  return { el: h('div', { class: cls }, box, keys), box, tip, grid, keys, rows: n => o.height == null && (box.style.height = Math.max(1, n) * rows + 18 + 'px') };
}
const none = () => h('span', { class: 'none' }, 'No data yet');

// stateTimeline shows states over time as colored bands, a row each, like machines online and offline over a day:
//   ui.stateTimeline([{ label: 'desk', points: [{ t: Date|ms, state: 'online' }, …], end }], { states: { online: 'good' } })
// Each state lasts until the next point, the last one until the row's end (or options.end, or now); a null state is a
// gap. states maps states to tones or CSS colors, others take chart colors. Pointing at a band (or the arrow keys)
// shows its state, start, end and how long it lasted; the legend lists the states, or legend: [[tone, text], …] instead
// (a null tone paints text as a state). Options: start and end (the time shown, default the data's), height (px or
// 'fill'; default 30 px a row), label, detail (an "open larger" button). set(rows) redraws it, reading the options again.
export function stateTimeline(rows, o = {}) {
  const L = lanes('ui-timeline', o, 30), paint = painter(o.states);
  let R = [], t0 = 0, t1 = 1, data = rows;
  const when = t => new Date(t).toLocaleString([], t1 - t0 > 864e5 ? { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }
    : { hour: '2-digit', minute: '2-digit', second: t1 - t0 < 9e5 ? '2-digit' : undefined });
  const hov = cells(L.box, L.tip, (r, i) => {
    const s = R[r].segs[i];
    return { title: R[r].label, lines: [[paint(s.state)[0], String(s.state), dur(s.to - s.from)], ['', `${when(s.from)} – ${when(s.to)}`]] };
  });
  const draw = () => {
    if (!R.some(r => r.segs.length)) return L.grid.replaceChildren(none());
    const pct = t => (t - t0) / (t1 - t0) * 100, ticks = h('div', { class: 'ticks' });
    L.grid.style.setProperty('--n', R.length);
    L.grid.replaceChildren(...R.flatMap((r, ri) => [h('span', { class: 'name', title: r.label }, r.label), h('div', { class: 'track' }, r.segs.map((s, i) => {
      const [c, ink] = paint(s.state);
      return h('i', { 'data-r': ri, 'data-i': i, 'data-t': s.from, style: `left: ${pct(s.a)}%; width: ${pct(s.b) - pct(s.a)}%; --c: ${c}; color: ${ink}` }, h('span', {}, String(s.state)));
    }))]), h('span'), ticks);
    for (const seg of L.grid.querySelectorAll('.track i')) seg.firstChild.hidden = seg.offsetWidth < _.textW(seg.textContent) + 10; // names that fit
    const W = ticks.clientWidth;
    ticks.append(...timeTicks(t0, t1, Math.floor(W / 72)).filter(([t, s]) => Math.min(pct(t), 100 - pct(t)) * W / 100 >= _.textW(s) / 2)
      .map(([t, s]) => h('small', { style: `left: ${pct(t)}%` }, s)));
    hov.refresh();
  };
  new ResizeObserver(draw).observe(L.box);
  if (o.detail) L.box.append(moreButton(() => expand(o.label ?? 'State timeline', stateTimeline(data, { ...o, detail: false, height: Math.max(160, R.length * 44 + 24) }))));
  L.el.set = list => {
    data = list || [];
    const now = Date.now();
    R = data.map(r => {
      const pts = (r.points || []).map(p => ({ t: ms(p.t), state: p.state === '' ? null : p.state })).filter(p => Number.isFinite(p.t)).sort((a, b) => a.t - b.t);
      const end = ms(r.end ?? o.end ?? now), segs = [];
      pts.forEach((p, i) => {
        const to = i + 1 < pts.length ? pts[i + 1].t : Math.max(end, p.t), last = segs.at(-1);
        if (last && last.state === p.state && last.to === p.t) last.to = to; // the same state again goes on
        else if (p.state != null) segs.push({ state: p.state, from: p.t, to });
      });
      return { label: String(r.label ?? ''), segs };
    });
    const all = R.flatMap(r => r.segs);
    t0 = o.start != null ? ms(o.start) : Math.min(...all.map(s => s.from));
    t1 = o.end != null ? ms(o.end) : Math.max(...all.map(s => s.to));
    if (!(t1 > t0)) t1 = t0 + 1;
    for (const r of R) r.segs = r.segs.map(s => ({ ...s, a: Math.max(s.from, t0), b: Math.min(s.to, t1) })).filter(s => s.b > s.a);
    const keys = o.legend || byStates(R.flatMap(r => r.segs.map(s => s.state)), o.states).map(s => [null, s]);
    L.keys.replaceChildren(...keys.map(([t, s]) => h('span', { style: `--tone: ${(t ? _.paint(t) : paint(s))[0]}` }, h('i'), String(s))));
    L.rows(R.length);
    L.box.setAttribute('aria-label', `${o.label ?? 'State timeline'}, last states: ` + R.map(r => `${r.label} ${r.segs.at(-1)?.state ?? 'no data'}`).join(', '));
    draw();
    return L.el;
  };
  return L.el.set(rows);
}

// statusHistory is a grid of cells, rows by time buckets, each colored by its value, like services' uptime by day:
//   ui.statusHistory([{ label: 'api', values: [100, 99.2, null, …] }], { buckets: days, warn: 99.9, bad: 99, unit: '%' })
// buckets name the columns: times (Dates or ms) or text. Numbers take warn and bad tones (good below them; lower is
// worse when bad is below warn), or colors (tones or CSS colors from low to high, or 'heat', 'traffic', 'cool', between
// min and max); other values are states, colored as in stateTimeline (states). null is no data. Pointing at a cell (or
// the arrow keys) shows its row, bucket and value. legend: [[tone, text], …] replaces the legend, as in stateTimeline.
// Options: unit, digits, height (px or 'fill'), label, detail. set(rows) redraws it, reading the options again.
export function statusHistory(rows, o = {}) {
  const L = lanes('ui-status', o, 24), paint = painter(o.states);
  let R = [], B = [], lo = 0, hi = 1, data = rows;
  const isTime = b => b instanceof Date || typeof b === 'number' && b > 1e11;
  const fv = v => v == null || v === '' ? 'No data' : typeof v === 'number' ? format(v, { unit: o.unit ?? '', digits: o.digits }) : String(v);
  const color = v => v == null || v === '' ? null : typeof v === 'number' ? (o.colors ? _.ramp(o.colors, (v - lo) / (hi - lo || 1)) : _.TONES[level(v, o) || 'good']) : paint(String(v))[0];
  const name = i => { // a bucket's name, its time as days or hours as they're spaced
    const b = B[i], t = B.filter(isTime).map(Number), step = t.length > 1 ? (t.at(-1) - t[0]) / (t.length - 1) : 0;
    return b == null ? `#${i + 1}` : !isTime(b) ? String(b) : new Date(+b).toLocaleString([], step >= 864e5 ? { month: 'short', day: 'numeric' }
      : t.at(-1) - t[0] > 864e5 ? { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' } : { hour: '2-digit', minute: '2-digit' });
  };
  const hov = cells(L.box, L.tip, (r, i) => ({ title: `${R[r].label} · ${name(i)}`, lines: [[color(R[r].values[i]), fv(R[r].values[i])]] }));
  const draw = () => {
    if (!R.length || !B.length) return L.grid.replaceChildren(none());
    const ticks = h('div', { class: 'ticks' }, o.buckets && [h('small', {}, name(0)), B.length > 1 && h('small', {}, name(B.length - 1))]);
    L.grid.style.setProperty('--n', R.length);
    L.grid.style.setProperty('--m', B.length);
    L.grid.replaceChildren(...R.flatMap((r, ri) => [h('span', { class: 'name', title: r.label }, r.label), h('div', { class: 'track' }, B.map((b, i) => {
      const c = color(r.values[i]);
      return h('i', { 'data-r': ri, 'data-i': i, class: c ? null : 'gap', style: c ? `--c: ${c}` : null });
    }))]), h('span'), ticks);
    const w = ticks.clientWidth / B.length; // narrow cells draw closer together
    L.grid.style.setProperty('--g', (w >= 10 ? 2 : w >= 5 ? 1 : 0) + 'px');
    hov.refresh();
  };
  new ResizeObserver(draw).observe(L.box);
  if (o.detail) L.box.append(moreButton(() => expand(o.label ?? 'Status history', statusHistory(data, { ...o, detail: false, height: Math.max(160, R.length * 36 + 24) }))));
  L.el.set = list => {
    data = list || [];
    R = data.map(r => ({ label: String(r.label ?? ''), values: r.values || [] }));
    B = Array.from({ length: Math.max(o.buckets?.length || 0, ...R.map(r => r.values.length)) }, (x, i) => o.buckets?.[i]);
    const vals = R.flatMap(r => r.values), nums = vals.filter(v => typeof v === 'number' && Number.isFinite(v));
    lo = o.min ?? Math.min(...nums);
    hi = o.max ?? Math.max(...nums);
    const f = v => format(v, { unit: o.unit ?? '', digits: o.digits }), key = (c, text) => h('span', { style: `--tone: ${c}` }, h('i'), text), legend = [];
    if (o.legend) legend.push(...o.legend.map(([t, s]) => key((t ? _.paint(t) : paint(s))[0], s)));
    else if (nums.length && o.colors) {
      const stops = [0, 0.25, 0.5, 0.75, 1].map(t => _.ramp(o.colors, t)).join(', ');
      legend.push(h('span', { class: 'scale' }, f(lo), h('i', { style: `background: linear-gradient(90deg, ${stops})` }), f(hi)));
    } else if (nums.length && (o.warn ?? o.bad) != null) { // fine, past warn, past bad (≤ when lower is worse)
      const up = !(o.warn != null && o.bad != null && o.bad < o.warn), at = up ? '≥' : '≤';
      legend.push(key(_.TONES.good, `${up ? '<' : '>'} ${f(o.warn ?? o.bad)}`));
      if (o.warn != null) legend.push(key(_.TONES.warn, `${at} ${f(o.warn)}`));
      if (o.bad != null) legend.push(key(_.TONES.bad, `${at} ${f(o.bad)}`));
    }
    if (!o.legend) legend.push(...byStates(vals.filter(v => v != null && v !== '' && typeof v !== 'number').map(String), o.states).map(s => key(paint(s)[0], s)));
    if (vals.some(v => v == null || v === '')) legend.push(key('var(--control)', 'No data'));
    L.keys.replaceChildren(...legend);
    L.rows(R.length);
    L.box.setAttribute('aria-label', `${o.label ?? 'Status history'}, latest: ` + R.map(r => `${r.label} ${fv(r.values.at(-1))}`).join(', '));
    draw();
    return L.el;
  };
  return L.el.set(rows);
}

// histogram buckets values into bars, like request times: how many fell between 100 and 150 ms. values are numbers or
// { value, weight } (weight counts it that many times). buckets is how many bars (default: round widths for about √n
// of them); min and max limit the range (values outside are left out). marks: [50, 95, 99] draws those percentiles,
// with their values in the legend. Bars past warn or bad take those tones. Pointing at a bar (or the arrow keys)
// shows its range and count. Options: unit, digits, tone, height (px or 'fill', default 160), label, detail.
// set(values) redraws it.
export function histogram(values, o = {}) {
  const plot = _.svg('svg', { class: 'plot', role: 'img' }), tip = h('div', { class: 'ui-tip', hidden: true, 'aria-live': 'polite' });
  const box = _.tall(h('div', { class: 'box', tabIndex: 0 }, plot, tip), o.height, 160), keys = h('div', { class: 'ui-legend' });
  const el = h('div', { class: 'ui-chart ui-histogram' }, box, keys);
  let data = values, B = [], P = [], total = 0, step = 1, cur = null, G = null;
  const unit = o.unit ?? '', fv = v => format(v, { unit, digits: o.digits }), edge = (v, u = '') => _.tickText(v, step, u);
  const put = (tag, attrs, text, parent = plot) => {
    const e = _.svg(tag, attrs);
    if (text != null) e.textContent = text;
    parent.append(e);
    return e;
  };
  const show = i => {
    G?.hov.replaceChildren();
    if (i == null || !G || !B[i]) return void (cur = null, tip.hidden = true);
    const b = B[i], x0 = G.x(b.from), x1 = G.x(b.to);
    cur = i;
    put('rect', { class: 'wash', x: x0, y: G.top, width: x1 - x0, height: G.bottom - G.top, 'data-from': b.from, 'data-to': b.to, 'data-n': b.n }, null, G.hov); // data: for data links
    readout(tip, box, (x0 + x1) / 2, (G.top + G.bottom) / 2, `${edge(b.from)} – ${edge(b.to, unit)}`,
      [[b.c, format(b.n, { digits: Number.isInteger(b.n) ? 0 : 1 }), format(total ? b.n / total * 100 : 0, { unit: '%', digits: 1 })]]);
  };
  const draw = () => {
    const W = box.clientWidth, H = box.clientHeight;
    if (!W || !H) return;
    plot.setAttribute('viewBox', `0 0 ${W} ${H}`);
    plot.replaceChildren();
    G = null;
    if (!B.length) return void (put('text', { class: 'none', x: W / 2, y: H / 2, 'text-anchor': 'middle' }, 'No data yet'), show(null));
    const top = P.length ? 22 : 8, bottom = H - 20, Y = _.ticks(0, Math.max(...B.map(b => b.n)) || 1, Math.max(1, Math.floor((bottom - top) / 34)), true);
    const labels = Y.out.map(v => _.tickText(v, Y.step, '')), lo = B[0].from, hi = B.at(-1).to;
    const left = 6 + Math.max(...labels.map(_.textW)), right = W - 6;
    const x = v => left + (v - lo) / (hi - lo) * (right - left), y = v => bottom - v / Y.hi * (bottom - top);
    Y.out.forEach((v, i) => {
      put('line', { class: 'rule', x1: left, x2: right, y1: y(v), y2: y(v) });
      put('text', { class: 'tick', x: left - 6, y: y(v) + 4, 'text-anchor': 'end' }, labels[i]);
    });
    for (const b of B) {
      const x0 = x(b.from), w = x(b.to) - x0, g = w > 6 ? 1 : 0;
      if (b.n > 0) put('rect', { class: 'bar', x: x0 + g, y: y(b.n), width: Math.max(0.5, w - 2 * g), height: bottom - y(b.n), rx: Math.min(2, w / 4), style: `--c: ${b.c}` });
    }
    put('line', { class: 'axis', x1: left, x2: right, y1: bottom, y2: bottom });
    const X = _.ticks(lo, hi, Math.max(1, Math.floor((right - left) / (_.textW(fv(hi)) + 14))), true, true); // round values, the unit on the last
    X.out.forEach((v, i) => {
      const t = _.tickText(v, X.step, i === X.out.length - 1 ? unit : ''), half = _.textW(t) / 2;
      put('text', { class: 'tick', x: _.clamp(x(v), left + half, right - half), y: H - 6, 'text-anchor': 'middle' }, t);
    });
    let end = -Infinity; // the right end of the last percentile name, to push the next one clear of it
    for (const [p, v] of P) {
      if (v < lo || v > hi) continue;
      const mx = x(v), t = 'p' + p, w = _.textW(t), tx = Math.max(mx, end + w / 2 + 4, w / 2);
      put('line', { class: 'mark', x1: mx, x2: mx, y1: top - 6, y2: bottom });
      if (tx + w / 2 <= W) put('text', { class: 'val', x: tx, y: top - 9, 'text-anchor': 'middle' }, t), end = tx + w / 2;
    }
    G = { x, top, bottom, left, right, lo, hi, hov: put('g', { class: 'hov' }) };
    show(cur);
  };
  new ResizeObserver(draw).observe(box);
  const pick = e => {
    if (!G) return;
    const px = e.clientX - plot.getBoundingClientRect().left, v = G.lo + (px - G.left) / (G.right - G.left) * (G.hi - G.lo), i = B.findIndex(b => v < b.to);
    show(px < G.left || px > G.right ? null : i < 0 ? B.length - 1 : i);
  };
  plot.addEventListener('pointermove', pick);
  plot.addEventListener('pointerdown', pick);
  plot.addEventListener('pointerleave', e => e.pointerType === 'mouse' && show(null));
  box.addEventListener('focus', () => G && box.matches(':focus-visible') && show(B.reduce((m, b, i) => b.n > B[m].n ? i : m, 0))); // the fullest bar
  box.addEventListener('blur', () => show(null));
  box.addEventListener('keydown', e => {
    const c = G && _.stepKey(cur, e.key, B.length);
    if (c != null) {
      e.preventDefault();
      show(c);
    } else if (e.key === 'Escape' && cur != null) {
      e.preventDefault();
      show(null);
    }
  });
  if (o.detail) box.append(moreButton(() => expand(o.label ?? 'Histogram', histogram(data, { ...o, detail: false, height: Math.round(_.clamp(innerHeight * 0.55, 200, 460)) }))));
  el.set = list => {
    data = list || [];
    const pts = data.filter(v => v != null && v !== '').map(v => typeof v === 'object' ? [+v.value, +(v.weight ?? 1)] : [+v, 1])
      .filter(([v, w]) => Number.isFinite(v) && w > 0).sort((a, b) => a[0] - b[0]);
    total = pts.reduce((s, p) => s + p[1], 0);
    P = (o.marks || []).map(p => {
      let c = 0;
      return [p, pts.find(q => (c += q[1]) >= p / 100 * total)?.[0]];
    }).filter(m => m[1] != null);
    B = [];
    if (pts.length) {
      let lo = o.min ?? pts[0][0], hi = o.max ?? pts.at(-1)[0];
      if (!(hi > lo)) hi = lo + 1;
      if (o.buckets > 0) step = (hi - lo) / Math.round(o.buckets);
      else ({ step, lo, hi } = _.ticks(lo, hi, _.clamp(Math.round(Math.sqrt(pts.length)), 5, 30), o.min != null, o.max != null));
      const n = Math.max(1, Math.ceil((hi - lo) / step - 1e-9));
      B = Array.from({ length: n }, (x, i) => ({ from: +(lo + i * step).toPrecision(12), to: +Math.min(hi, lo + (i + 1) * step).toPrecision(12), n: 0 }));
      for (const [v, w] of pts) if (v >= lo && v <= hi) B[Math.min(n - 1, Math.floor((v - lo) / step))].n += w;
      for (const b of B) b.c = _.TONES[level((b.from + b.to) / 2, o) || o.tone] || o.tone || 'var(--accent)';
    }
    keys.replaceChildren(...P.map(([p, v]) => h('span', {}, h('b', {}, 'p' + p), fv(v))));
    plot.setAttribute('aria-label', !B.length ? 'No data yet' : `${o.label ?? 'Histogram'}: ${format(total)} values from ${fv(B[0].from)} to ${fv(B.at(-1).to)}`
      + P.map(([p, v]) => `, p${p} ${fv(v)}`).join(''));
    if (cur >= B.length) cur = null;
    draw();
    return el;
  };
  return el.set(values);
}

// markdown shows Markdown text: headings, paragraphs, **bold**, *italic*, ~~struck~~, `code`, code blocks, lists
// (nested by indenting), [links](url), <https://…>, tables, > quotes and --- rules. It builds the page itself, so HTML in
// the text shows as text, and only http, https and relative links become links (http and https ones open in a new
// tab), always with rel=noopener; links: false shows them all as text. set(text) replaces it.
export function markdown(text, { links = true } = {}) {
  const el = h('div', { class: 'ui-md' });
  el.set = t => {
    el.replaceChildren(...mdBlocks(String(t ?? '').replace(/\r\n?/g, '\n').split('\n').map(l => l.replace(/^\t+/, s => '    '.repeat(s.length))), links));
    return el;
  };
  return el.set(text);
}

const FENCE = /^ {0,3}(`{3,}|~{3,})\s*([\w+-]*)/, HEAD = /^ {0,3}(#{1,6})(?:\s+(.*?))?(?:\s+#+)?\s*$/, RULE = /^ {0,3}([-*_])(?:\s*\1){2,}\s*$/;
const QUOTE = /^ {0,3}> ?/, ITEM = /^( *)([-*+]|\d{1,9}[.)])(?:\s+|$)(.*)$/, SEP = /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$/;
const blank = s => !s.trim(), lead = s => s.match(/^ */)[0].length;
const isTable = (lines, i) => lines[i].includes('|') && lines[i + 1]?.includes('|') && SEP.test(lines[i + 1]);
const opens = (lines, i) => FENCE.test(lines[i]) || HEAD.test(lines[i]) || RULE.test(lines[i]) || QUOTE.test(lines[i]) || ITEM.test(lines[i]) || isTable(lines, i);
const cellsOf = r => r.trim().replace(/^\|/, '').replace(/(?<!\\)\|$/, '').split(/(?<!\\)\|/).map(c => c.trim().replace(/\\\|/g, '|'));

function mdBlocks(lines, links) {
  const out = [];
  for (let i = 0, m; i < lines.length;) {
    const s = lines[i];
    if (blank(s)) i++;
    else if ((m = FENCE.exec(s))) {
      const body = [], close = new RegExp(`^ {0,3}${m[1][0] === '`' ? '`' : '~'}{${m[1].length},}\\s*$`);
      for (i++; i < lines.length && !close.test(lines[i]); i++) body.push(lines[i]);
      i++;
      out.push(h('pre', {}, h('code', { class: m[2] ? 'language-' + m[2] : null }, body.join('\n'))));
    } else if ((m = HEAD.exec(s))) {
      out.push(h('h' + m[1].length, {}, mdInline(m[2] || '', links)));
      i++;
    } else if (RULE.test(s)) {
      out.push(h('hr'));
      i++;
    } else if (QUOTE.test(s)) {
      const body = [];
      while (i < lines.length && QUOTE.test(lines[i])) body.push(lines[i++].replace(QUOTE, ''));
      out.push(h('blockquote', {}, mdBlocks(body, links)));
    } else if ((m = ITEM.exec(s))) {
      const ordered = /\d/.test(m[2]), indent = m[1].length, items = [], start = parseInt(m[2]);
      while (i < lines.length && (m = ITEM.exec(lines[i])) && m[1].length === indent && /\d/.test(m[2]) === ordered && !RULE.test(lines[i])) {
        const pad = indent + m[2].length + 1, body = [m[3]];
        for (i++; i < lines.length; i++) {
          const t = lines[i];
          if (blank(t)) body.push('');
          else if (lead(t) > indent) body.push(t.slice(Math.min(pad, lead(t)))); // nested lists and more paragraphs
          else if (body.at(-1) === '' || opens(lines, i)) break;
          else body.push(t.trim()); // a paragraph going on
        }
        items.push(h('li', {}, mdBlocks(body, links)));
      }
      out.push(h(ordered ? 'ol' : 'ul', { start: ordered && start !== 1 ? start : null }, items));
    } else if (isTable(lines, i)) {
      const head = cellsOf(s), align = cellsOf(lines[i + 1]).map(c => c.endsWith(':') ? c.startsWith(':') ? 'center' : 'right' : c.startsWith(':') ? 'left' : null), body = [];
      for (i += 2; i < lines.length && !blank(lines[i]) && lines[i].includes('|'); i++) body.push(cellsOf(lines[i]));
      const cell = (tag, c, k) => h(tag, { style: align[k] ? `text-align: ${align[k]}` : null }, mdInline(c ?? '', links));
      out.push(h('div', { class: 'ui-table-wrap' }, h('table', { class: 'ui-table' }, h('thead', {}, h('tr', {}, head.map((c, k) => cell('th', c, k)))),
        h('tbody', {}, body.map(r => h('tr', {}, head.map((x, k) => cell('td', r[k], k))))))));
    } else {
      const para = [s.trim()];
      for (i++; i < lines.length && !blank(lines[i]) && !opens(lines, i); i++) para.push(lines[i].replace(/^ +/, ''));
      out.push(h('p', {}, mdInline(para.join('\n'), links)));
    }
  }
  return out;
}

const INLINE = new RegExp([
  /\\(?<esc>[!-/:-@[-`{-~])/, /(?<tick>`+)(?<code>[\s\S]*?[^`])\k<tick>(?!`)/,
  /\[(?<text>[^\]]*)\]\(\s*<?(?<url>(?:[^()\s>]|\([^()\s]*\))*)>?(?:\s+"(?<title>[^"]*)")?\s*\)/, /<(?<auto>https?:\/\/[^\s>]+)>/,
  /\*\*(?<b1>[\s\S]+?)\*\*|__(?<b2>[\s\S]+?)__/, /\*(?<i1>[^*\s](?:[\s\S]*?[^*\s])?)\*|(?<!\w)_(?<i2>[^_\s](?:[\s\S]*?[^_\s])?)_(?!\w)/,
  /~~(?<del>[\s\S]+?)~~/, /(?<br> {2,}|\\)\n/,
].map(r => r.source).join('|'), 'g');

function mdInline(s, links) {
  const out = [];
  let last = 0;
  for (const m of s.matchAll(INLINE)) {
    const g = m.groups;
    out.push(s.slice(last, m.index), g.esc ?? (g.code != null ? h('code', {}, g.code.replace(/^ (.+) $/, '$1'))
      : g.text != null ? mdLink(g.url, mdInline(g.text, links), g.title, links) : g.auto != null ? mdLink(g.auto, [g.auto], null, links)
        : g.b1 ?? g.b2 ? h('strong', {}, mdInline(g.b1 ?? g.b2, links)) : g.i1 ?? g.i2 ? h('em', {}, mdInline(g.i1 ?? g.i2, links))
          : g.del != null ? h('del', {}, mdInline(g.del, links)) : h('br')));
    last = m.index + m[0].length;
  }
  out.push(s.slice(last));
  return out.filter(x => x !== '');
}

// mdLink is a link when the URL resolves (as the browser would) to http or https; anything else, like javascript:,
// shows only its text.
function mdLink(url, kids, title, links) {
  let ok = false;
  try {
    ok = links !== false && !!url && /^https?:$/.test(new URL(url, location.href).protocol);
  } catch { /* not a URL */ }
  return ok ? h('a', { href: url, title, target: /^\s*(https?:)?\/\//i.test(url) ? '_blank' : null, rel: 'noopener noreferrer' }, kids) : h('span', {}, kids);
}

// alertList shows alerts, firing ones first, then pending and resolved ones, the most severe first:
//   ui.alertList([{ name: 'Disk almost full', state: 'firing', since: Date|ms, labels: { host: 'nas' }, value: '94 %',
//     severity: 'critical' }], { group: 'host' })
// Each has a state badge, how long it's been so ("for 12 min", or "3 min ago" once resolved, kept up to date), its value,
// severity and labels as chips, and silenced or held (true) when a silence or quiet hours keep its notifications in. group puts them under a heading per value of that label. empty is the text when there
// are none. action(alert) may give a button for an alert: { label, onclick }, an element of its own, or nothing.
// set(alerts) replaces them.
const ALERT = { firing: ['Firing', 'bad', 0], pending: ['Pending', 'warn', 1], resolved: ['Resolved', 'good', 2] };
const SEVERITY = { critical: 'bad', high: 'bad', error: 'bad', warning: 'warn', warn: 'warn', medium: 'warn', info: 'accent', low: 'neutral' };
const ages = new Set(); // alert lists, whose times move on
let ticking = 0;
const age = t => (t.dataset.k === 'resolved' ? '' : 'for ') + dur(Date.now() - t.dataset.t) + (t.dataset.k === 'resolved' ? ' ago' : '');

export function alertList(alerts, { group, empty: text = 'No alerts', action } = {}) {
  const el = h('div', { class: 'ui-alerts' });
  ages.add(new WeakRef(el));
  ticking ||= setInterval(() => {
    for (const ref of ages) {
      const a = ref.deref();
      if (!a) ages.delete(ref);
      else if (a.isConnected) for (const t of a.querySelectorAll('time[data-t]')) t.textContent = age(t);
    }
  }, 15000);
  const rank = a => ALERT[a.state]?.[2] ?? 3, sev = a => {
    const k = Object.keys(SEVERITY).indexOf(String(a.severity ?? '').toLowerCase());
    return k < 0 ? 99 : k;
  };
  const order = (a, b) => rank(a) - rank(b) || sev(a) - sev(b) || (a.state === 'resolved' ? ms(b.since) - ms(a.since) : ms(a.since) - ms(b.since))
    || String(a.name ?? '').localeCompare(String(b.name ?? ''));
  const item = a => {
    const [word, tone] = ALERT[a.state] || [String(a.state ?? 'Unknown'), 'neutral'], t = ms(a.since), sv = String(a.severity ?? '').toLowerCase();
    const b = h('span', { class: 'badge', 'data-tone': tone }, word);
    return h('li', { 'data-state': a.state }, b, h('span', { class: 'name' }, String(a.name ?? ''), a.value != null && h('span', { class: 'v' }, typeof a.value === 'number' ? format(a.value) : String(a.value))),
      Number.isFinite(t) ? h('time', { dateTime: new Date(t).toISOString(), title: new Date(t).toLocaleString(), 'data-t': t, 'data-k': a.state }) : h('span'),
      h('span', { class: 'chips' }, a.severity && h('span', { class: 'ui-chip', 'data-tone': SEVERITY[sv] || 'neutral' }, String(a.severity)),
        a.silenced && h('span', { class: 'ui-chip', 'data-tone': 'off', title: 'A silence keeps its notifications in' }, 'silenced'),
        a.held && h('span', { class: 'ui-chip', 'data-tone': 'off', title: 'Quiet hours hold its notification' }, 'held'),
        Object.entries(a.labels || {}).filter(([k]) => k !== group).map(([k, v]) => h('span', { class: 'ui-chip' }, h('small', {}, k + '='), String(v))),
        (act => act instanceof Node ? act : act && button(act.label, act.onclick, { small: true, kind: 'ghost' }))(action?.(a))));
  };
  el.set = list => {
    const all = [...(list || [])].sort(order), groups = new Map();
    for (const a of all) {
      const k = group ? String(a.labels?.[group] ?? '—') : '';
      groups.has(k) ? groups.get(k).push(a) : groups.set(k, [a]); // the group of the first (worst) alert comes first
    }
    el.replaceChildren(...!all.length ? [empty(text, 'check-circle')] : [...groups].map(([k, items]) => {
      const firing = items.filter(a => a.state === 'firing').length;
      return h('section', {}, group && h('div', { class: 'head' }, h('small', {}, group), h('b', {}, k), firing > 0 && h('span', { class: 'badge', 'data-tone': 'bad' }, `${firing} firing`)),
        h('ul', { 'aria-label': group ? `${group} ${k}` : 'Alerts' }, items.map(item)));
    }));
    for (const t of el.querySelectorAll('time[data-t]')) t.textContent = age(t);
    return el;
  };
  return el.set(alerts);
}

// dashboardList lists dashboards, linked to /d/<slug>, with a search box and a chip per tag to narrow them (a dashboard
// needs every tag picked): [{ slug, name, tags: ['home'], starred: true }]. Starred ones come first under Starred,
// unless starred: false. search: false hides the search and tags; text starts the search with it. onstar(d) adds a star
// button to each, pressed for starred ones; it should save the change and set() the list again. set(list) replaces them.
export function dashboardList(dashboards, { search = true, starred = true, onstar, empty: text = 'No dashboards yet' } = {}) {
  let all = [], q = typeof search === 'string' ? search : '';
  const picked = new Set(), body = h('div'), tags = h('div', { class: 'chips', role: 'group', 'aria-label': 'Tags' });
  const find = input(q, v => {
    q = v;
    draw();
  }, { type: 'search', placeholder: 'Search dashboards', label: 'Search dashboards', live: true });
  const el = h('div', { class: 'ui-dashes' }, search !== false && h('div', { class: 'find' }, find, tags), body);
  const item = d => h('li', {}, h('a', { class: 'row', href: '/d/' + encodeURIComponent(d.slug ?? '') },
    h('span', { class: 'lead' + (d.starred && !onstar ? ' starred' : '') }, icon(d.starred && !onstar ? 'star' : 'grid', 16)), h('span', { class: 'txt' }, h('span', {}, String(d.name ?? d.slug ?? ''))),
    d.tags?.length > 0 && h('span', { class: 'val' }, d.tags.map(t => h('span', { class: 'ui-chip' }, String(t))))),
  onstar && h('button', { type: 'button', class: 'icon star' + (d.starred ? ' on' : ''), 'aria-pressed': String(!!d.starred), onclick: () => onstar(d),
    title: d.starred ? 'Starred: shown first. Press to unstar.' : 'Star: show it first', 'aria-label': `Star ${d.name ?? d.slug}` }, icon('star', 16)));
  const section = (title, list) => [title ? h('h4', {}, title) : '', h('ul', { class: 'ui-list', 'aria-label': title || 'Dashboards' }, list.map(item))];
  const draw = () => {
    const words = q.toLowerCase().split(/\s+/).filter(Boolean);
    const hit = d => [...picked].every(t => d.tags?.includes(t)) && words.every(w => [d.name, d.slug, ...d.tags || []].some(s => String(s ?? '').toLowerCase().includes(w)));
    const shown = all.filter(hit), top = starred ? shown.filter(d => d.starred) : [], rest = shown.filter(d => !top.includes(d));
    for (const b of tags.children) b.setAttribute('aria-pressed', picked.has(b.dataset.tag));
    body.replaceChildren(...!shown.length ? [empty(all.length ? 'No dashboards match' : text, all.length ? 'search' : 'grid')]
      : [...top.length ? section('Starred', top) : [], ...rest.length ? section(top.length ? 'All dashboards' : null, rest) : []]);
  };
  el.set = list => {
    all = [...(list || [])].sort((a, b) => String(a.name ?? a.slug).localeCompare(String(b.name ?? b.slug)));
    const names = [...new Set(all.flatMap(d => d.tags || []))].sort();
    for (const t of picked) if (!names.includes(t)) picked.delete(t);
    if (names.join('\n') !== [...tags.children].map(b => b.dataset.tag).join('\n')) { // rebuilt only when they change, so focus stays put
      tags.replaceChildren(...names.map(t => h('button', { type: 'button', class: 'ui-chip', 'data-tag': t, onclick: () => {
        picked.has(t) ? picked.delete(t) : picked.add(t);
        draw();
      } }, t)));
    }
    draw();
    return el;
  };
  return el.set(dashboards);
}
