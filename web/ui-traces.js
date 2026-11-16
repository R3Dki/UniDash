// ui-traces.js: a trace's spans on a time axis (waterfall) and profiles as flame graphs (flame). ui.js passes them on,
// so widgets use ui.waterfall(…) and ui.flame(…). They look and behave like ui.chart: the chart colors (--s1…--s8),
// the .ui-tip readout, keyboard focus and the theme's light or dark.
//
// ui.js re-exports this file, so the imports below are used only inside functions, never at the top level.
import { h, input, format, ICONS, _ } from './ui.js';

const esc = s => String(s).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c]);
const pct = x => format(Number.isFinite(x) ? +(x * 100).toFixed(Math.abs(x) < 0.1 ? 1 : 0) : NaN, { unit: '%' });

// duration shows nanoseconds in the largest unit that fits: 850 ns, 12.5 µs, 1.25 ms, 3.4 s, 2.5 min.
const UNITS = [[36e11, 'h'], [6e10, 'min'], [1e9, 's'], [1e6, 'ms'], [1e3, 'µs'], [1, 'ns']];
export function duration(ns) {
  if (ns == null || !Number.isFinite(+ns)) return '—';
  const [k, u] = UNITS.find(([k]) => Math.abs(ns) >= k) || UNITS.at(-1), v = ns / k;
  return `${+v.toFixed(Math.abs(v) < 10 ? 2 : Math.abs(v) < 100 ? 1 : 0)} ${u}`;
}

// spanColor is the color a service's spans have: services take the eight chart colors in the order they first show on
// the page, then hues a golden angle apart (darker on light themes), so a service keeps its color in every waterfall
// and list on the page, and colors don't repeat until there are dozens of services.
const services = new Map();
const paintOf = service => { // [color, text color on it]
  if (!services.has(service)) services.set(service, services.size);
  const i = services.get(service), hue = Math.round((i - 8) * 137.508 + 20) % 360;
  return i < 8 ? _.paint(null, i, 8) : [`light-dark(hsl(${hue} 60% 40%), hsl(${hue} 65% 64%))`, 'light-dark(#fff, #0b0b0b)'];
};
export const spanColor = service => paintOf(service)[0];

// readout fills tip with a title and lines of [color, value, text] and puts it by x, y in box, like the charts' own.
function readout(tip, box, x, y, title, lines) {
  tip.replaceChildren(h('small', {}, title), ...lines.filter(Boolean).map(([c, v, t]) => h('div', { style: `--c: ${c || 'transparent'}` }, h('i'), h('b', {}, v), t && h('span', {}, t))));
  tip.hidden = false;
  const w = tip.offsetWidth, th = tip.offsetHeight;
  tip.style.left = Math.max(0, x + 14 + w > box.clientWidth ? x - 14 - w : x + 14) + 'px';
  tip.style.top = _.clamp(y - th / 2, 0, Math.max(0, box.clientHeight - th)) + 'px';
}

// ---- waterfall

// spanOf reads a span as /api/spans/trace/{id} gives it (span.go's traceSpan, with start and name): hex ids, start
// and dur in ns, the service from service or resource["service.name"]. Keep reading the API's shape here only.
const spanOf = s => ({ s, id: String(s.span_id), parent: s.parent_id || '', start: +s.start || 0, dur: Math.max(0, +s.dur || 0), name: s.name ?? '',
  service: s.service ?? s.resource?.['service.name'] ?? '', error: s.status === 'error', kids: [],
  events: (s.events || []).filter(e => Number.isFinite(+e?.t)) });

const ROW = 24; // px a span; rows are drawn only near the scrolled-to part, so traces of thousands of spans stay quick

// waterfall draws a trace's spans as a tree on a time axis: a row each, indented under its parent, its bar from its
// start to its end, colored by service, errors marked.
//   ui.waterfall(spans, { onSelect: span => showDetails(span) })
// spans are the trace's spans as the API gives them: { trace_id, span_id, parent_id, start, dur (ns), name, kind,
// status, resource: { 'service.name' }, span, events, links }; a span whose parent isn't there starts a tree of its own.
// Events are marks on their span's bar (red for exceptions), and pointing at one shows its name, time and attributes.
// Click a row's ▸ to fold or unfold its children; click a row (or Enter) to select it, which calls onSelect(span).
// Keys once focused: ↑ ↓ move, → unfolds or goes to the first child, ← folds or goes to the parent, + unfolds all
// under it, − folds it, Home, End, Page Up, Page Down. Options: onSelect, legend (false hides the services), height
// (px or 'fill'; default fits up to 20 rows), label. set(spans) redraws it, keeping what's folded and selected.
export function waterfall(spans, o = {}) {
  const id = 'wf' + Math.random().toString(36).slice(2, 8);
  const tip = h('div', { class: 'ui-tip', hidden: true, 'aria-live': 'polite' });
  const ruler = h('div', { class: 'wf-ruler', 'aria-hidden': 'true' }), lines = h('div', { class: 'wf-grid', 'aria-hidden': 'true' });
  const rowsEl = h('div', { class: 'wf-rows' }), space = h('div', { class: 'wf-space' }, lines, rowsEl);
  const scroll = h('div', { class: 'wf-scroll', tabIndex: 0, role: 'tree' }, space);
  const head = h('div', { class: 'wf-head', 'aria-hidden': 'true' }, h('span', {}, 'Span'), ruler);
  const box = h('div', { class: 'box' }, head, scroll, tip), keys = h('div', { class: 'ui-legend' });
  const el = h('div', { class: 'ui-waterfall' }, keys, box);
  let roots = [], rows = [], t0 = 0, total = 1, cur = null, sel = null, tipAt = null, win = '';
  const folded = new Set();
  if (o.height != null) _.tall(box, o.height, 320);
  const chev = `<svg viewBox="0 0 24 24" width="12" height="12" class="ic" aria-hidden="true">${ICONS['chevron-right']}</svg>`;

  // flatten lists the rows shown: every span, in tree order, but not those under a folded one
  const flatten = () => {
    rows = [];
    const stack = [...roots].reverse();
    while (stack.length) {
      const n = stack.pop();
      rows.push(n);
      if (!folded.has(n.id)) for (let i = n.kids.length - 1; i >= 0; i--) stack.push(n.kids[i]);
    }
    space.style.height = rows.length * ROW + 'px';
    if (o.height == null) box.style.height = Math.min(20, Math.max(3, rows.length)) * ROW + 28 + 'px';
    win = '';
  };

  const rowHTML = (n, i) => {
    const p0 = (n.start - t0) / total * 100, p1 = (n.start + n.dur - t0) / total * 100, open = !folded.has(n.id);
    const at = p1 <= 70 ? `left: calc(${p1}% + 4px)` : p0 >= 30 ? `right: calc(${100 - p0}% + 4px)` : `left: calc(${p0}% + 4px); color: var(--ink)`;
    const label = `${n.service} ${n.name}, ${duration(n.dur)}${n.error ? ', error' : ''}${n.events.length ? `, ${n.events.length} event${n.events.length === 1 ? '' : 's'}` : ''}`
      + (n.kids.length && !open ? `, ${n.size - 1} spans folded` : '');
    return `<div class="wf-row${n === sel ? ' on' : ''}${i === cur ? ' cur' : ''}${n.error ? ' err' : ''}" role="treeitem" id="${id}-${i}" data-i="${i}"`
      + ` aria-level="${n.depth + 1}"${n.kids.length ? ` aria-expanded="${open}"` : ''} aria-selected="${n === sel}" aria-label="${esc(label)}"`
      + ` style="--c: ${n.color[0]}; --ink: ${n.color[1]}; --d: ${Math.min(n.depth, 16)}">`
      + `<div class="wf-name"><span class="wf-fold">${n.kids.length ? chev : ''}</span><i></i>${n.error ? '<b class="wf-err">!</b>' : ''}`
      + `<span class="wf-svc">${esc(n.service)}</span><span class="wf-nm">${esc(n.name)}</span>${n.kids.length && !open ? `<small class="wf-n">+${n.size - 1}</small>` : ''}</div>`
      + `<div class="wf-track"><div class="wf-bar" style="left: ${p0}%; width: max(2px, ${p1 - p0}%)"></div>`
      + n.events.map((e, j) => `<i class="wf-ev${/exception|error/i.test(e.name) ? ' x' : ''}" data-e="${j}" style="left: ${(e.t - t0) / total * 100}%"></i>`).join('')
      + `<span class="wf-dur" style="${at}">${duration(n.dur)}</span></div></div>`;
  };

  const paint = force => {
    const top = scroll.scrollTop, a = Math.max(0, Math.floor(top / ROW) - 8), b = Math.min(rows.length, Math.ceil((top + scroll.clientHeight) / ROW) + 8);
    if (!force && win === a + ':' + b) return;
    win = a + ':' + b;
    rowsEl.style.transform = `translateY(${a * ROW}px)`;
    rowsEl.innerHTML = rows.length ? rows.slice(a, b).map((n, j) => rowHTML(n, a + j)).join('') : '<p class="none">No spans</p>';
  };

  // ruler and gridlines at round durations from the trace's start; the head leaves room for the rows' scrollbar
  const measure = () => {
    head.style.paddingRight = scroll.offsetWidth - scroll.clientWidth + 'px';
    const w = ruler.clientWidth, t = _.ticks(0, total, Math.max(2, Math.floor(w / 90)), true, true);
    const at = v => `left: ${v / total * 100}%`;
    ruler.innerHTML = t.out.map(v => `<span style="${at(v)}">${duration(v)}</span>`).join('');
    lines.innerHTML = t.out.map(v => `<i style="${at(v)}"></i>`).join('');
    paint(true);
  };
  new ResizeObserver(measure).observe(box);

  const evLine = e => [/exception|error/i.test(e.name) ? 'var(--bad)' : 'var(--text)', '+' + duration(e.t - t0), e.name];
  const showTip = (i, e) => {
    const n = rows[i], r = n && rowsEl.querySelector(`[data-i="${i}"]`);
    if (!r) return hideTip();
    tipAt = i;
    const b = box.getBoundingClientRect(), bar = r.querySelector('.wf-bar').getBoundingClientRect(), x = e ? e.clientX - b.left : bar.right - b.left;
    const y = e ? e.clientY - b.top : bar.top + bar.height / 2 - b.top, ev = n.events[e?.target.closest?.('.wf-ev')?.dataset.e];
    if (ev) return readout(tip, box, x, y, `Event of ${n.name}`, [evLine(ev), ...Object.entries(ev.attrs || {}).slice(0, 6).map(([k, v]) => [null, String(v), k])]);
    readout(tip, box, x, y, n.name || '(no name)', [
      [n.color[0], n.service || 'no service', n.s.kind], [null, duration(n.dur), 'long'], [null, '+' + duration(n.start - t0), 'after the trace starts'],
      n.error && ['var(--bad)', 'Error', n.s.status_message], n.kids.length && [null, String(n.size - 1), n.size === 2 ? 'span under it' : 'spans under it'],
      ...n.events.slice(0, 4).map(evLine), n.events.length > 4 && [null, String(n.events.length - 4), 'more events']]);
  };
  const hideTip = () => {
    tipAt = null;
    tip.hidden = true;
  };

  const select = i => {
    sel = rows[i];
    paint(true);
    o.onSelect?.(sel.s);
  };
  // fold folds or unfolds row i; deep unfolds everything under it too
  const fold = (i, shut, deep) => {
    const n = rows[i];
    if (shut) folded.add(n.id);
    else {
      folded.delete(n.id);
      if (deep) for (const st = [...n.kids]; st.length;) {
        const k = st.pop();
        folded.delete(k.id);
        st.push(...k.kids);
      }
    }
    flatten();
    move(i);
  };
  const move = i => {
    cur = _.clamp(i, 0, rows.length - 1);
    const y = cur * ROW;
    if (y < scroll.scrollTop) scroll.scrollTop = y;
    else if (y + ROW > scroll.scrollTop + scroll.clientHeight) scroll.scrollTop = y + ROW - scroll.clientHeight;
    paint(true);
    scroll.setAttribute('aria-activedescendant', `${id}-${cur}`);
    showTip(cur);
  };

  scroll.addEventListener('scroll', () => {
    paint();
    if (tipAt != null) showTip(tipAt);
  }, { passive: true });
  scroll.addEventListener('pointermove', e => {
    const r = e.target.closest?.('.wf-row');
    r ? showTip(+r.dataset.i, e) : hideTip();
  });
  scroll.addEventListener('pointerleave', e => e.pointerType === 'mouse' && hideTip());
  scroll.addEventListener('click', e => {
    const r = e.target.closest('.wf-row');
    if (!r) return;
    const i = +r.dataset.i;
    cur = i;
    if (e.target.closest('.wf-fold') && rows[i].kids.length) fold(i, !folded.has(rows[i].id));
    else select(i);
  });
  scroll.addEventListener('focus', () => scroll.matches(':focus-visible') && rows.length && move(cur ?? 0));
  scroll.addEventListener('blur', hideTip);
  scroll.addEventListener('keydown', e => {
    if (!rows.length) return;
    const c = cur ?? 0, n = rows[c], page = Math.max(1, Math.floor(scroll.clientHeight / ROW) - 1), open = n.kids.length && !folded.has(n.id);
    const go = {
      ArrowDown: () => move(cur == null ? 0 : c + 1), ArrowUp: () => move(cur == null ? rows.length - 1 : c - 1),
      PageDown: () => move(c + page), PageUp: () => move(c - page), Home: () => move(0), End: () => move(rows.length - 1),
      ArrowRight: () => n.kids.length && (open ? move(c + 1) : fold(c, false)),
      ArrowLeft: () => open ? fold(c, true) : n.up && move(rows.indexOf(n.up)),
      '+': () => n.kids.length && fold(c, false, true), '-': () => n.kids.length && fold(c, true),
      Enter: () => select(c), ' ': () => select(c),
      Escape: () => tipAt != null ? hideTip() : false, // the next Esc closes a dialog around it
    }[e.key === '=' ? '+' : e.key === '_' ? '-' : e.key];
    if (go && go() !== false) e.preventDefault();
  });

  el.set = list => {
    const S = (list || []).filter(s => s?.span_id != null).map(spanOf), by = new Map(S.map(n => [n.id, n]));
    roots = [];
    for (const n of S) {
      const p = by.get(n.parent);
      if (p && p !== n) (n.up = p).kids.push(n);
      else roots.push(n);
    }
    const order = (a, b) => a.start - b.start, seen = new Set(), all = [];
    roots.sort(order);
    // depths and sizes, in tree order
    const walk = r => {
      for (const st = [[r, 0]]; st.length;) {
        const [n, d] = st.pop();
        if (seen.has(n)) continue;
        seen.add(n);
        all.push(n);
        n.depth = d;
        n.kids.sort(order);
        for (let i = n.kids.length - 1; i >= 0; i--) st.push([n.kids[i], d + 1]);
      }
    };
    roots.forEach(walk);
    for (const n of S) if (!seen.has(n)) walk(roots[roots.push(n) - 1]); // in a loop of parents, which no root reaches
    for (let i = all.length - 1; i >= 0; i--) all[i].size = 1 + all[i].kids.reduce((s, k) => s + (k.size || 0), 0);
    t0 = S.reduce((m, n) => Math.min(m, n.start), Infinity);
    total = Math.max(1, S.reduce((m, n) => Math.max(m, n.start + n.dur), -Infinity) - t0);
    for (const n of S) n.color = paintOf(n.service);
    for (const f of [...folded]) if (!by.has(f)) folded.delete(f);
    sel = sel && by.get(sel.id) || null;
    flatten();
    cur = cur == null ? null : Math.min(cur, rows.length - 1);
    const svc = [...new Set(all.map(n => n.service))], errs = S.filter(n => n.error).length;
    keys.hidden = o.legend === false || !svc.length;
    keys.replaceChildren(...svc.map(s => h('span', { style: `--tone: ${spanColor(s)}` }, h('i'), s || 'no service', h('small', {}, String(S.filter(n => n.service === s).length)))));
    scroll.setAttribute('aria-label', `${o.label ?? 'Trace'}: ${S.length} spans, ${svc.length} services, ${duration(S.length ? total : 0)}`
      + (errs ? `, ${errs} with errors` : '') + '. Arrow keys move and fold, Enter selects.');
    measure();
    return el;
  };
  return el.set(spans);
}

// ---- flame graphs

// flameTree reads a flame graph as /api/profiles/merge and /diff give it (pprof.go). Keep reading the API's shape here:
//   { names: ['total', 'main.main', …], nodes: [[name, depth, self, total], …], unit, diff }
// nodes depth first, each one's children right after it; a diff's nodes are [name, depth, self, total, self2, total2],
// the first range being the one compared with. Nested { name, self, total (or value), children } works too.
// It returns nested { name, self, total, kids }, with base and baseSelf (the first range) in a diff.
export function flameTree(raw) {
  if (!raw) return { name: 'total', self: 0, total: 0, kids: [] };
  if (!Array.isArray(raw.nodes)) {
    const walk = n => ({ name: String(n.name ?? ''), self: +n.self || 0, total: +(n.total ?? n.value) || 0, kids: (n.children || []).map(walk) });
    return walk(raw);
  }
  const names = raw.names || [], up = [];
  for (const [name, d, self, total, self2, total2] of raw.nodes) {
    if (d > up.length || d && !up[d - 1]) continue; // a depth with no parent: not a tree
    const n = { name: String(names[name] ?? name), self: +(raw.diff ? self2 : self) || 0, total: +(raw.diff ? total2 : total) || 0, kids: [] };
    if (raw.diff) Object.assign(n, { base: +total || 0, baseSelf: +self || 0 });
    if (d) up[d - 1].kids.push(n);
    else if (up[0]) break; // one root
    up.length = d;
    up.push(n);
  }
  return up[0] || flameTree(null);
}

// diffTree lays two trees over each other by their stacks (names from the root down): total and self from now, base
// and baseSelf from before.
function diffTree(a, b) {
  const n = { name: (a || b).name, total: a?.total || 0, self: a?.self || 0, base: b?.total || 0, baseSelf: b?.self || 0, kids: [] }, by = new Map();
  for (const k of a?.kids || []) by.set(k.name, [k, null]);
  for (const k of b?.kids || []) (by.get(k.name) || by.set(k.name, [null, null]).get(k.name))[1] = k;
  n.kids = [...by.values()].map(([x, y]) => diffTree(x, y));
  return n;
}

// the theme's colors as canvas colors, resolved again when the page's style or the system's light or dark changes
let themeWatch;
function themed(fn) {
  if (!themeWatch) {
    themeWatch = new Set();
    const all = () => themeWatch.forEach(f => f());
    new MutationObserver(all).observe(document.documentElement, { attributes: true, attributeFilter: ['style', 'class', 'data-theme'] });
    matchMedia('(prefers-color-scheme: dark)').addEventListener('change', all);
  }
  themeWatch.add(fn);
}
// pkg is a frame's package, which picks its color: runtime.mallocgc → runtime, github.com/a/b.(*T).M → github.com/a/b
const pkg = s => {
  s = s.split(/[ (]/)[0];
  const i = Math.max(s.lastIndexOf('.'), s.lastIndexOf('::'));
  return i > 0 ? s.slice(0, i) : s;
};
const hash = s => {
  let x = 2166136261;
  for (let i = 0; i < s.length; i++) x = Math.imul(x ^ s.charCodeAt(i), 16777619);
  return x >>> 0;
};

const FH = 18; // px a frame's row

// flame draws a profile as a flame graph: each function a box as wide as its share of the samples, standing on the
// function that called it (icicle: true hangs them down from the top instead).
//   ui.flame(await api('/profiles/merge?…'), { unit: 'nanoseconds' })
//   ui.flame(now, { base: before })   // a diff: red grew, green shrank, by share of the total
// tree is the flame graph JSON of /api/profiles/merge (or /diff, a diff), read by flameTree (above). Click a box (or Enter) to zoom into
// it; the path above it, Reset or Esc go back out. Find a function to light up its boxes and see their share.
// Keys once focused: the arrows move between boxes, Enter zooms, Esc zooms out a step. Options: base (a tree to
// compare with), icicle, unit (nanoseconds, bytes, or what's counted, like samples; default the tree's), height (px or 'fill';
// default as tall as the boxes it shows), label. set(tree, base) redraws it; find(text) searches; functions() lists { name, self, total } (and baseSelf
// and baseTotal in a diff) by function, a function's total counted once however deep it recurses.
export function flame(tree, o = {}) {
  const cv = h('canvas', { role: 'img' }), probe = h('i', { hidden: true });
  const hovEl = h('i', { class: 'fl-mark', hidden: true }), curEl = h('i', { class: 'fl-mark cur', hidden: true });
  const tip = h('div', { class: 'ui-tip', hidden: true, 'aria-live': 'polite' }), scroll = h('div', { class: 'fl-scroll' }, cv, hovEl, curEl);
  const box = h('div', { class: 'box', tabIndex: 0 }, scroll, tip, probe);
  if (o.height != null) _.tall(box, o.height, 360); // else as tall as the boxes drawn
  const crumbs = h('nav', { class: 'crumbs', 'aria-label': 'Zoomed into' }), found = h('span', { class: 'fl-found', 'aria-live': 'polite' });
  const search = input('', v => find(v), { type: 'search', placeholder: 'Find a function', label: 'Find a function', live: true });
  const keys = h('div', { class: 'ui-legend', hidden: true },
    h('span', { style: '--tone: var(--bad)' }, h('i'), 'More than before'), h('span', { style: '--tone: var(--good)' }, h('i'), 'Less than before'));
  const el = h('div', { class: 'ui-flame' }, h('div', { class: 'fl-bar' }, search, found), crumbs, box, keys);
  let F = [], fns = null, diff = false, RT = 1, RB = 1, focus = 0, cur = null, query = '', drawn = [], T = null, path = [];
  let unit = '';
  const fv = v => /^(ns|nanoseconds)$/.test(unit) ? duration(v) : unit === 'bytes' ? _.bytes(v) : format(v >= 1e4 ? _.compact.format(v) : v, { unit });
  themed(() => (T = null, el.isConnected && draw()));
  const C = css => {
    if (!T.c[css]) {
      probe.style.color = '';
      probe.style.color = css;
      T.c[css] = getComputedStyle(probe).color;
    }
    return T.c[css];
  };
  const share = n => diff ? [n.total / RT, n.base / RB] : [n.total / RT];
  const matches = n => query && n.name.toLowerCase().includes(query);
  // fill is a box's color: by package, by its change in a diff, gray when a search leaves it out
  const fill = n => {
    if (query && !matches(n)) return C('color-mix(in srgb, var(--text) 10%, var(--panel))');
    if (diff) {
      const [a, b] = share(n), r = (a - b) / (Math.max(a, b) || 1), p = Math.round(Math.abs(r) * 6) * 10;
      return C(p ? `color-mix(in srgb, var(${r > 0 ? '--bad' : '--good'}) ${20 + p}%, var(--panel))` : 'color-mix(in srgb, var(--text) 14%, var(--panel))');
    }
    return C(`color-mix(in srgb, var(--s${hash(pkg(n.name)) % 8 + 1}) 60%, var(--panel))`);
  };

  // F is every box in tree order: { n, x (left, in value units), w, d (depth), p (parent), k (children), end (one past
  // its last descendant) }, so a box's subtree is F[i] … F[end - 1].
  const build = (t, base) => {
    let root = flameTree(t);
    unit = o.unit || t?.unit || '';
    diff = base != null || !!t?.diff;
    if (base != null) root = diffTree(root, flameTree(base));
    RT = root.total || 1;
    RB = root.base || 1;
    const V = n => diff ? n.total / RT + n.base / RB : n.total;
    F = [];
    fns = null;
    for (const st = [[root, 0, 0, -1]]; st.length;) {
      const [n, x, d, p] = st.pop(), i = F.length;
      F.push({ n, x, w: V(n), d, p, k: [] });
      if (p >= 0) F[p].k.push(i);
      const kids = [...n.kids].sort((a, b) => a.name.localeCompare(b.name)), at = [];
      kids.reduce((cx, k) => (at.push(cx), cx + V(k)), x);
      for (let j = kids.length - 1; j >= 0; j--) st.push([kids[j], at[j], d + 1, i]);
    }
    for (let i = F.length - 1; i >= 0; i--) F[i].end = F[i].k.length ? F[F[i].k.at(-1)].end : i + 1;
    focus = 0; // back into the same stack, if the new tree has it
    for (const name of path) {
      const k = F[focus].k.find(j => F[j].n.name === name);
      if (k == null) break;
      focus = k;
    }
    cur = null;
  };

  el.functions = () => (fns ||= (() => {
    const by = new Map(), open = [], on = new Map(); // on: how many times a name is on the stack from the root to here
    F.forEach((f, i) => {
      while (open.length && F[open.at(-1)].end <= i) {
        const name = F[open.pop()].n.name;
        on.set(name, on.get(name) - 1);
      }
      const n = f.n, r = by.get(n.name) || by.set(n.name, { name: n.name, self: 0, total: 0, ...diff && { baseSelf: 0, baseTotal: 0 } }).get(n.name);
      r.self += n.self;
      if (diff) r.baseSelf += n.baseSelf;
      if (!on.get(n.name)) { // not called from itself: recursion counts once
        r.total += n.total;
        if (diff) r.baseTotal += n.base;
      }
      if (i) {
        open.push(i);
        on.set(n.name, (on.get(n.name) || 0) + 1);
      }
    });
    return [...by.values()];
  })()).slice(); // a copy: callers sort it

  const ancestors = i => {
    const out = [];
    for (let p = F[i].p; p >= 0; p = F[p].p) out.unshift(p);
    return out;
  };
  const zoom = i => {
    if (i == null || !F[i]) return;
    focus = i;
    path = ancestors(i).slice(1).map(j => F[j].n.name).concat(i ? [F[i].n.name] : []);
    crumbs.replaceChildren(...(i ? [h('button', { type: 'button', onclick: () => zoom(0) }, 'Reset'),
      ...ancestors(i).slice(1).map(j => h('button', { type: 'button', onclick: () => zoom(j) }, F[j].n.name)), h('b', {}, F[i].n.name)] : []));
    const top = el.functions().filter(r => r.self > 0).sort((a, b) => b.self - a.self).slice(0, 5);
    cv.setAttribute('aria-label', `${o.label ?? 'Flame graph'}: ${F.length && F[0].n.total ? fv(F[0].n.total) : 'no data'}` + (i ? `, zoomed into ${F[i].n.name}` : '')
      + (top.length ? '. Most time on their own: ' + top.map(r => `${r.name} ${pct(r.self / RT)}`).join(', ') : ''));
    draw();
    if (!o.icicle) scroll.scrollTop = scroll.scrollHeight;
  };

  // mark outlines box i (or hides the mark), on top of the canvas so pointing doesn't redraw it
  const mark = (m, i) => {
    const b = i != null && drawn.find(x => x.i === i);
    m.hidden = !b;
    if (b) Object.assign(m.style, { left: b.x0 + 'px', top: b.y + 'px', width: Math.max(2, b.x1 - b.x0) + 'px' });
    return b;
  };

  const draw = () => {
    const W = scroll.clientWidth;
    if (!W) return;
    T ||= { c: {}, font: `11px ${getComputedStyle(el).fontFamily}` };
    const ctx = cv.getContext('2d'), dpr = devicePixelRatio || 1;
    drawn = [];
    let maxD = 0;
    if (F.length && F[0].w > 0) {
      const f = F[focus], k = W / (f.w || 1);
      for (const p of [...ancestors(focus), focus]) drawn.push({ i: p, x0: 0, x1: W, up: p !== focus });
      for (let j = focus + 1; j < f.end; j++) {
        const q = F[j], x0 = (q.x - f.x) * k, x1 = x0 + q.w * k;
        if (x1 - x0 < 0.6) { // too thin to see, and so is all under it
          j = q.end - 1;
          continue;
        }
        drawn.push({ i: j, x0, x1 });
        maxD = Math.max(maxD, q.d);
      }
      maxD = Math.max(maxD, f.d);
    }
    const H = o.height == null ? (maxD + 1) * FH : Math.max((maxD + 1) * FH, scroll.clientHeight);
    if (o.height == null) box.style.height = H + 'px';
    cv.width = Math.round(W * dpr);
    cv.height = Math.round(H * dpr);
    cv.style.width = W + 'px';
    cv.style.height = H + 'px';
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.font = T.font;
    ctx.textBaseline = 'middle';
    const ink = C('var(--text)');
    for (const b of drawn) {
      const n = F[b.i].n, d = F[b.i].d;
      b.y = o.icicle ? d * FH : H - (d + 1) * FH;
      ctx.globalAlpha = b.up ? 0.6 : 1; // the path down to a zoomed-into box
      ctx.fillStyle = fill(n);
      ctx.fillRect(b.x0 + 0.5, b.y + 0.5, Math.max(0.5, b.x1 - b.x0 - 1), FH - 1);
      const room = Math.floor((b.x1 - b.x0 - 8) / 6.3); // about how many characters fit
      if (room >= 3) {
        ctx.fillStyle = ink;
        ctx.fillText(n.name.length > room ? n.name.slice(0, room - 1) + '…' : n.name, b.x0 + 4, b.y + FH / 2 + 0.5);
      }
    }
    ctx.globalAlpha = 1;
    mark(hovEl, null);
    mark(curEl, box.matches(':focus-visible') ? cur : null);
    // what a search finds: its boxes, and their share, counting a box inside another found one once
    if (query) {
      let n = 0, v = 0, base = 0;
      for (let i = 0; i < F.length; i++) if (matches(F[i].n)) {
        n++;
        v += F[i].n.total;
        base += F[i].n.base || 0;
        for (let j = i + 1; j < F[i].end; j++) if (matches(F[j].n)) n++;
        i = F[i].end - 1;
      }
      found.textContent = n ? `${n.toLocaleString()} box${n === 1 ? '' : 'es'}, ${pct(v / RT)} of the total` + (diff ? ` (before: ${pct(base / RB)})` : '') : 'Not found';
    } else found.textContent = '';
    keys.hidden = !diff;
  };
  new ResizeObserver(() => draw()).observe(scroll);

  const showTip = (i, x, y) => {
    const n = F[i].n, [a, b] = share(n), f = F[focus].n;
    readout(tip, box, x, y, n.name, diff ? [
      [fill(n), pct(a), `now (${fv(n.total)})`], [null, pct(b), `before (${fv(n.base)})`], [null, (a >= b ? '+' : '−') + pct(Math.abs(a - b)), 'change in share']] : [
      [fill(n), fv(n.total), `total, ${pct(a)}`], [null, fv(n.self), `self, ${pct(n.self / RT)}`],
      focus && i !== focus && [null, pct(n.total / (f.total || 1)), 'of ' + f.name]]);
  };
  const at = e => {
    const r = cv.getBoundingClientRect(), x = e.clientX - r.left, y = e.clientY - r.top;
    return drawn.find(b => y >= b.y && y < b.y + FH && x >= b.x0 && x < b.x1);
  };
  cv.addEventListener('pointermove', e => {
    const b = mark(hovEl, at(e)?.i), bx = box.getBoundingClientRect();
    b ? showTip(b.i, e.clientX - bx.left, e.clientY - bx.top) : (tip.hidden = true);
  });
  cv.addEventListener('pointerleave', e => e.pointerType === 'mouse' && (mark(hovEl, null), tip.hidden = true));
  cv.addEventListener('click', e => at(e) && zoom(at(e).i));

  // keys: cur moves between drawn boxes; up and down follow the picture (towards the callers or the callees)
  const move = i => {
    const b = mark(curEl, i);
    if (!b) return;
    cur = i;
    if (b.y < scroll.scrollTop) scroll.scrollTop = b.y;
    else if (b.y + FH > scroll.scrollTop + scroll.clientHeight) scroll.scrollTop = b.y + FH - scroll.clientHeight;
    const bx = box.getBoundingClientRect(), r = cv.getBoundingClientRect();
    showTip(i, r.left - bx.left + Math.min(b.x1, (b.x0 + b.x1) / 2 + 60), r.top - bx.top + b.y + FH / 2);
  };
  box.addEventListener('focus', () => box.matches(':focus-visible') && F.length && move(cur ?? focus));
  box.addEventListener('blur', () => (tip.hidden = true, mark(curEl, null)));
  box.addEventListener('keydown', e => {
    if (e.target !== box || !F.length) return;
    const c = cur ?? focus, me = drawn.find(x => x.i === c), d = F[c].d;
    const callee = () => F[c].k.filter(j => drawn.some(x => x.i === j)).sort((a, b) => F[b].w - F[a].w)[0];
    const side = s => {
      const row = drawn.filter(x => F[x.i].d === d).sort((a, b) => a.x0 - b.x0);
      return row[row.indexOf(me) + s]?.i;
    };
    const go = { ArrowUp: () => o.icicle ? F[c].p : callee(), ArrowDown: () => o.icicle ? callee() : F[c].p, ArrowLeft: () => side(-1), ArrowRight: () => side(1) }[e.key];
    if (go) {
      e.preventDefault();
      const i = go();
      if (i != null && i >= 0) move(i);
    } else if (e.key === 'Enter') {
      e.preventDefault();
      zoom(c);
      move(c);
    } else if (e.key === 'Escape' && (!tip.hidden || focus)) {
      e.preventDefault(); // the first Esc hides the readout, the next ones zoom out; at the top a dialog around it closes
      if (!tip.hidden) tip.hidden = true;
      else {
        zoom(F[focus].p);
        mark(curEl, cur = focus);
      }
    }
  });

  const find = text => {
    query = (text || '').trim().toLowerCase();
    draw();
  };
  el.find = text => {
    search.set(text);
    find(text);
    return el;
  };
  el.set = (t, base = o.base) => {
    build(t, base);
    zoom(focus);
    return el;
  };
  return el.set(tree);
}
