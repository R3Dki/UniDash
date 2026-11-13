// ui-graphs.js: graphs for widgets: flows between things (sankey), parts of a whole (treemap) and services that call
// each other (network). ui.js passes them on, so widgets use ui.sankey(…), ui.treemap(…) and ui.network(…). They look
// and behave like ui.chart: the same colors, hover readout, keyboard focus and "open larger" view.
//
// ui.js re-exports this file, so the imports below are used only inside functions, never at the top level.
import { h, icon, button, format, expand, moreButton, _ } from './ui.js';

const put = (parent, tag, attrs, text) => {
  const e = _.svg(tag, attrs);
  if (text != null) e.textContent = text;
  parent.append(e);
  return e;
};
const sum = (list, f) => list.reduce((s, x) => s + f(x), 0);
const r1 = v => Math.round(v * 10) / 10;
const pct = x => format(Number.isFinite(x) ? +(x * 100).toFixed(x < 0.1 ? 1 : 0) : NaN, { unit: '%' });

// frame is the box a graph draws in: an svg, the hover readout (a .ui-tip, like charts'), keyboard focus and the open
// larger button. The graph sets f.paint(W, H) (draws, sets f.n and returns the screen reader summary), f.mark(i)
// (highlights item i and returns { x, y, title, lines: [[color, value, text]] }) and f.clear() (removes highlights).
// Under the pointer, or with the arrow keys once focused, items show in the readout; Esc hides it.
function frame(cls, o, height, copy) {
  const plot = _.svg('svg', { class: 'plot', role: 'img' }), tip = h('div', { class: 'ui-tip', hidden: true, 'aria-live': 'polite' });
  const box = h('div', { class: 'box', tabIndex: 0, style: `height: ${o.height ?? height}px` }, plot, tip);
  const f = { el: h('div', { class: 'ui-graph ' + cls }, box), box, plot, n: 0, cur: null, busy: false, clear() {} };
  f.hide = () => {
    f.cur = null;
    tip.hidden = true;
    f.clear();
  };
  f.show = i => {
    if (i == null || !f.n) return f.hide();
    f.clear();
    const m = f.mark(f.cur = Math.min(i, f.n - 1));
    tip.replaceChildren(...[m.title && h('small', {}, m.title),
      ...m.lines.map(([c, v, t]) => h('div', { style: `--c: ${c || 'transparent'}` }, h('i'), h('b', {}, v), t && h('span', {}, t)))].filter(Boolean));
    tip.hidden = false;
    const w = tip.offsetWidth, th = tip.offsetHeight;
    tip.style.left = Math.max(0, m.x + 14 + w > box.clientWidth ? m.x - 14 - w : m.x + 14) + 'px';
    tip.style.top = _.clamp(m.y - th / 2, 0, Math.max(0, box.clientHeight - th)) + 'px';
  };
  f.draw = () => {
    const W = box.clientWidth, H = box.clientHeight;
    if (!W || !H) return;
    plot.setAttribute('viewBox', `0 0 ${W} ${H}`);
    plot.replaceChildren();
    f.n = 0;
    plot.setAttribute('aria-label', f.paint(W, H));
    f.cur != null ? f.show(f.cur) : f.hide();
  };
  new ResizeObserver(f.draw).observe(box);

  const at = e => {
    if (f.busy) return;
    const t = e.target.closest?.('[data-i]');
    f.show(t ? +t.dataset.i : null);
  };
  plot.addEventListener('pointermove', at);
  plot.addEventListener('pointerdown', at);
  plot.addEventListener('pointerleave', e => e.pointerType === 'mouse' && !f.busy && f.hide());
  box.addEventListener('focus', () => box.matches(':focus-visible') && f.show(f.cur ?? 0));
  box.addEventListener('blur', f.hide);
  box.addEventListener('keydown', e => {
    if (e.target !== box) return;
    const d = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 }[e.key];
    if (d && f.n) {
      e.preventDefault();
      f.show(f.cur == null ? (d > 0 ? 0 : f.n - 1) : (f.cur + d + f.n) % f.n);
    } else if (e.key === 'Escape' && f.cur != null) {
      e.preventDefault(); // the first Esc hides the readout, the next closes a dialog around it
      f.hide();
    }
  });
  if (o.detail) box.append(moreButton(() => expand(o.label ?? 'Graph', copy({ ...o, detail: false, height: Math.round(_.clamp(innerHeight * 0.65, 240, 640)) }))));
  return f;
}

// layers gives each node its column: the longest path to it along the links. Links that close a loop are left out of
// that and returned in back (their indexes).
function layers(ids, links) {
  const out = new Map(ids.map(id => [id, []])), state = new Map(), done = [], back = new Set();
  links.forEach((l, i) => out.get(l.from)?.push([l.to, i]));
  const visit = id => {
    state.set(id, 1);
    for (const [to, i] of out.get(id)) {
      if (state.get(to) === 1) back.add(i);
      else if (!state.has(to)) visit(to);
    }
    state.set(id, 2);
    done.push(id);
  };
  ids.forEach(id => state.has(id) || visit(id));
  const depth = new Map(ids.map(id => [id, 0]));
  for (const id of done.reverse()) for (const [to, i] of out.get(id)) if (!back.has(i)) depth.set(to, Math.max(depth.get(to), depth.get(id) + 1));
  return { depth, back };
}

// untangle reorders columns of ids by the average place of what each links to, weighted by value: sweeps right, left
// and right again, which takes out most crossings. Ties keep their order.
function untangle(cols, links) {
  const col = new Map(), pos = new Map(), index = c => c.forEach((id, i) => pos.set(id, (i + 0.5) / c.length));
  cols.forEach((c, k) => c.forEach(id => col.set(id, k)));
  cols.forEach(index);
  const sort = (k, back) => {
    const acc = new Map();
    for (const l of links) {
      const [me, them] = back ? [l.from, l.to] : [l.to, l.from];
      if (col.get(me) !== k || col.get(them) === k) continue;
      const w = +l.value || 1, a = acc.get(me) || [0, 0];
      acc.set(me, [a[0] + pos.get(them) * w, a[1] + w]);
    }
    const at = id => acc.has(id) ? acc.get(id)[0] / acc.get(id)[1] : pos.get(id);
    cols[k].sort((a, b) => at(a) - at(b));
    index(cols[k]);
  };
  for (let pass = 0; pass < 3; pass++) for (let k = 1; k < cols.length; k++) pass % 2 ? sort(cols.length - 1 - k, true) : sort(k, false);
}

// sankey shows flows between things as ribbons as wide as the flow, like attack traffic from source countries to the
// countries they hit. links are [{ from, to, value }]; the nodes come from them, in columns by how far along they are
// (any number of columns; ends line up on the right).
//   ui.sankey([{ from: 'US', to: 'DE', value: 412 }, …], { unit: 'Gb/s', columns: ['Source', 'Target'] })
// Options:
//   nodes    [{ id, label, tone }]: names and colors for the ids in links, and their order. Use it when the same name
//            is on both sides: ids 'from US' and 'to US', both labelled US
//   columns  titles over the columns, like ['Source', 'Target']
//   detail   a button that opens a larger copy
//   unit, digits, height (px, default 240) and label (what it shows, for screen readers and the larger view)
// Ribbons take their source's color: the chart colors by place in the column, the last column is grey, unless a node
// has a tone. Hovering a ribbon shows its value and share; hovering a node shows what goes in and out and lights its
// ribbons. set(links) redraws it.
export function sankey(links, o = {}) {
  const f = frame('ui-sankey', o, 240, p => sankey(data, p)), plot = f.plot, NW = 10;
  const fv = v => format(v, { unit: o.unit ?? '', digits: o.digits });
  let data = [], N = [], L = [], cols = [], items = [], total = 0;

  f.el.set = list => {
    data = list || [];
    L = data.filter(l => l && l.from != null && l.to != null && l.from !== l.to && +l.value > 0).map(l => ({ ...l, value: +l.value }));
    const given = new Map((o.nodes || []).map(n => [n.id, n])), ids = [...new Set([...given.keys(), ...L.flatMap(l => [l.from, l.to])])];
    const { depth, back } = layers(ids, L);
    L = L.filter((l, i) => !back.has(i)); // a sankey can't draw loops
    const by = new Map(ids.map(id => [id, { id, label: String(given.get(id)?.label ?? id), tone: given.get(id)?.tone, k: depth.get(id), ins: [], outs: [] }]));
    for (const l of L) {
      (l.a = by.get(l.from)).outs.push(l);
      (l.b = by.get(l.to)).ins.push(l);
    }
    N = [...by.values()].filter(n => n.ins.length || n.outs.length);
    const last = Math.max(0, ...N.map(n => n.k));
    for (const n of N) {
      n.in = sum(n.ins, l => l.value);
      n.out = sum(n.outs, l => l.value);
      n.value = Math.max(n.in, n.out);
      if (!n.outs.length) n.k = last;
    }
    cols = Array.from({ length: last + 1 }, (_, k) => N.filter(n => n.k === k));
    cols.forEach((c, k) => c.forEach((n, i) => (n.paint = n.tone || k < last ? _.paint(n.tone, i, c.length) : [_.TONES.neutral])));
    const order = cols.map(c => c.sort((a, b) => b.value - a.value).map(n => n.id));
    untangle(order, L);
    cols = order.map(c => c.map(id => by.get(id)));
    total = sum(cols[0] || [], n => n.value);
    items = [...cols.flat(), ...[...L].sort((a, b) => b.value - a.value)];
    items.forEach((it, i) => (it.i = i));
    f.draw();
    return f.el;
  };

  f.paint = (W, H) => {
    const name = o.label ?? 'Flows', add = (tag, a, t) => put(plot, tag, a, t);
    if (!N.length) {
      add('text', { class: 'none', x: W / 2, y: H / 2, 'text-anchor': 'middle' }, 'No data yet');
      return name + ': no data yet';
    }
    const nc = cols.length, top = o.columns ? 22 : 2, bottom = H - 2, X = k => nc > 1 ? k * (W - NW) / (nc - 1) : (W - NW) / 2;
    const most = Math.max(...cols.map(c => c.length)), pad = Math.min(10, (bottom - top) * 0.3 / Math.max(1, most - 1));
    const ky = Math.min(...cols.map(c => (bottom - top - pad * (c.length - 1)) / sum(c, n => n.value)));
    for (const c of cols) {
      let y = top + (bottom - top - sum(c, n => n.value * ky) - pad * (c.length - 1)) / 2;
      for (const n of c) {
        [n.x, n.y, n.h] = [X(n.k), y, Math.max(1, n.value * ky)];
        y += n.h + pad;
      }
    }
    for (const n of N) { // ribbons leave and arrive in the order of what's at their other end, so they don't cross there
      let y = n.y + (n.h - n.out * ky) / 2;
      for (const l of [...n.outs].sort((a, b) => a.b.y - b.b.y)) [l.sy, y] = [y, y + l.value * ky];
      y = n.y + (n.h - n.in * ky) / 2;
      for (const l of [...n.ins].sort((a, b) => a.a.y - b.a.y)) [l.ty, y] = [y, y + l.value * ky];
    }
    (o.columns || []).slice(0, nc).forEach((t, k) => {
      const end = nc > 1 && k === nc - 1;
      add('text', { class: 'head', x: !k ? X(0) : end ? X(k) + NW - (o.detail ? 28 : 0) : X(k) + NW / 2, y: 12,
        'text-anchor': !k ? 'start' : end ? 'end' : 'middle' }, t);
    });
    for (const l of items.slice(N.length)) {
      const x0 = l.a.x + NW, x1 = l.b.x, xm = r1((x0 + x1) / 2), t = Math.max(0.5, l.value * ky), s = r1(l.sy), e = r1(l.ty), s2 = r1(l.sy + t), e2 = r1(l.ty + t);
      l.el = add('path', { class: 'rib', 'data-i': l.i, style: `--c: ${l.a.paint[0]}`,
        d: `M${x0} ${s}C${xm} ${s} ${xm} ${e} ${x1} ${e}V${e2}C${xm} ${e2} ${xm} ${s2} ${x0} ${s2}Z` });
      l.at = [xm, (s + e + t) / 2];
    }
    for (const n of cols.flat()) {
      n.el = add('rect', { class: 'node', 'data-i': n.i, x: r1(n.x), y: r1(n.y), width: NW, height: r1(n.h), rx: 2, style: `--c: ${n.paint[0]}` });
      if (n.h + pad < 12) continue; // no room for a label: the readout has it
      const end = nc > 1 && n.k === nc - 1;
      const t = add('text', { class: 'name', x: end ? n.x - 6 : n.x + NW + 6, y: r1(n.y + n.h / 2 + 4), 'text-anchor': end ? 'end' : 'start' }, n.label);
      put(t, 'tspan', { class: 'v', dx: 5 }, fv(n.value));
    }
    f.n = items.length;
    return name + ': ' + items.slice(N.length, N.length + 5).map(l => `${l.a.label} → ${l.b.label} ${fv(l.value)}`).join(', ')
      + (L.length > 5 ? ` and ${L.length - 5} more` : '');
  };

  f.mark = i => {
    const it = items[i];
    plot.classList.add('focus');
    if (it.a) {
      [it, it.a, it.b].forEach(x => x.el.classList.add('on'));
      return {
        x: it.at[0], y: it.at[1], title: `${it.a.label} → ${it.b.label}`,
        lines: [[it.a.paint[0], fv(it.value), `${pct(it.value / it.a.out)} of ${it.a.label}`], [null, pct(it.value / total), 'of all']],
      };
    }
    [it, ...it.ins, ...it.outs].forEach(x => x.el.classList.add('on'));
    const end = cols.length > 1 && it.k === cols.length - 1;
    return {
      x: end ? it.x : it.x + NW, y: it.y + it.h / 2, title: it.label,
      lines: [it.ins.length && [it.paint[0], fv(it.in), 'in'], it.outs.length && [it.paint[0], fv(it.out), 'out'],
        [null, pct(it.value / total), 'of all']].filter(Boolean),
    };
  };
  f.clear = () => {
    plot.classList.remove('focus');
    plot.querySelectorAll('.on').forEach(e => e.classList.remove('on'));
  };
  return f.el.set(links);
}

// squarify lays values (largest first) out in a rectangle as rows of cells as square as it can; [x, y, w, h] each.
function squarify(values, x, y, w, h) {
  const total = sum(values, v => v), out = [];
  if (!total || w <= 0 || h <= 0) return values.map(() => [x, y, 0, 0]);
  const A = values.map(v => v * w * h / total);
  const worst = (s, mn, mx, side) => Math.max(side * side * mx / (s * s), s * s / (side * side * mn));
  for (let i = 0; i < A.length;) {
    const side = Math.min(w, h);
    let j = i + 1, s = A[i], mn = A[i], mx = A[i], best = worst(s, mn, mx, side);
    for (; j < A.length; j++) {
      const r = worst(s + A[j], Math.min(mn, A[j]), Math.max(mx, A[j]), side);
      if (r > best) break;
      [s, mn, mx, best] = [s + A[j], Math.min(mn, A[j]), Math.max(mx, A[j]), r];
    }
    const t = s / side; // the row's thickness, along the long side
    let at = 0;
    for (let q = i; q < j; q++) {
      out.push(w >= h ? [x, y + at, t, A[q] / t] : [x + at, y, A[q] / t, t]);
      at += A[q] / t;
    }
    if (w >= h) [x, w] = [x + t, w - t];
    else [y, h] = [y + t, h - t];
    i = j;
  }
  return out;
}

// treemap shows parts of a whole as rectangles sized by value, like attack traffic by US state and city.
// items are [{ label, value, sub, tone, children: [items] }]; a group's value is its children's sum.
//   ui.treemap([{ label: 'Texas', children: [{ label: 'Dallas', value: 31 }, …] }, …], { unit: 'Gb/s' })
//   ui.treemap(networks, { color: 'value', unit: '%', min: 0, max: 10, other: 0.01 })
// Options:
//   color    'group' (default): each top item gets a chart color (or its tone) and its children shades of it by
//            value. 'value': every cell is shaded light to dark by its value, with a scale under it
//   colors   [low, high] colors for color: 'value' (default a faint accent to the accent)
//   min, max the ends of that scale (default the smallest and largest value)
//   values   what cells show under their label: 'value' (default), 'share' of the total, or false
//   other    merges items smaller than this share of their group into one "Other", like 0.01 for under 1%
//   detail   a button that opens a larger copy
//   unit, digits, height (px, default 240) and label (what it shows, for screen readers and the larger view)
// Text that doesn't fit its cell is left to the hover readout, which shows the value, the share of the total and of
// its group. Clicking a group (or Enter) opens it, with a path above to go back. set(items) redraws it.
export function treemap(items, o = {}) {
  const f = frame('ui-treemap', o, 240, p => treemap(data, p)), plot = f.plot;
  const crumbs = h('nav', { class: 'crumbs', 'aria-label': 'Group shown', hidden: true }), keys = h('div', { class: 'ui-legend', hidden: true });
  f.el.prepend(crumbs);
  f.el.append(keys);
  const byValue = o.color === 'value', fv = v => format(v, { unit: o.unit ?? '', digits: o.digits });
  let data = [], root = { kids: [] }, view = root, R = [], hov = null, lo = 0, hi = 1;

  const tree = (list, parent) => {
    let kids = (list || []).filter(Boolean).map(it => {
      const n = { label: String(it.label ?? ''), sub: it.sub, tone: it.tone, parent };
      n.kids = it.children?.length ? tree(it.children, n) : null;
      n.value = n.kids?.length ? sum(n.kids, k => k.value) : Math.max(0, +it.value || 0);
      if (!n.kids?.length) n.kids = null;
      return n;
    }).filter(n => n.value > 0);
    const all = sum(kids, n => n.value), small = o.other ? kids.filter(n => n.value < all * o.other) : [];
    if (small.length > 1) {
      kids = [...kids.filter(n => !small.includes(n)), { label: 'Other', value: sum(small, n => n.value), parent, kids: null, other: small.length, tone: 'off' }];
    }
    return kids;
  };
  const walk = (n, fn) => n.kids?.forEach(k => (fn(k), walk(k, fn)));
  const path = () => {
    const p = [];
    for (let n = view; n; n = n.parent) p.unshift(n);
    return p;
  };
  // the group a click on n opens: n's ancestor (or n) that's a child of what's shown, when it has children
  const target = n => {
    while (n && n.parent !== view) n = n.parent;
    return n?.kids ? n : null;
  };
  const zoom = n => {
    if (!n) return;
    view = n;
    f.cur = null;
    crumbs.hidden = view === root;
    crumbs.replaceChildren(...path().flatMap((n, i, all) => [i > 0 && icon('chevron-right', 12),
      i < all.length - 1 ? h('button', { type: 'button', onclick: () => zoom(n) }, n.label) : h('b', { 'aria-current': 'location' }, n.label)]).filter(Boolean));
    f.draw();
  };

  f.el.set = list => {
    data = list || [];
    const was = path().slice(1).map(n => n.label);
    root = { label: 'All', parent: null };
    root.kids = tree(data, root);
    root.value = sum(root.kids, k => k.value);
    root.kids.forEach((k, i) => (k.paint = _.paint(k.tone, i, root.kids.length)));
    walk(root, k => (k.paint ||= k.tone ? _.paint(k.tone) : k.parent.paint));
    const leaves = [];
    walk(root, k => k.kids || k.other || leaves.push(k.value));
    lo = o.min ?? Math.min(...leaves);
    hi = o.max ?? Math.max(...leaves);
    keys.hidden = !byValue || !leaves.length;
    const ramp = o.colors ? `background: linear-gradient(90deg, ${o.colors[0]}, ${o.colors[1]})` : null;
    if (byValue) keys.replaceChildren(h('span', { class: 'scale' }, fv(lo), h('i', { style: ramp }), fv(hi)));
    let v = root; // stay in the group that was open, when it's still there
    for (const l of was) v = v.kids?.find(k => k.label === l && k.kids) || v;
    zoom(v);
    return f.el;
  };

  // fill is [color, text color] for a cell: by value, or its group's color, a little darker the larger it is.
  const fill = r => {
    if (r.strip) return [byValue ? 'color-mix(in srgb, var(--text) 9%, var(--panel))' : `color-mix(in srgb, ${r.n.paint[0]} 30%, var(--panel))`, 'var(--text)'];
    if (byValue && !r.n.other) {
      const t = _.clamp((r.n.value - lo) / (hi - lo || 1), 0, 1);
      // shortcut: the text color assumes custom colors run light to dark like the default; pass contrasting colors
      return [o.colors ? `color-mix(in oklab, ${o.colors[1]} ${Math.round(t * 100)}%, ${o.colors[0]})`
        : `color-mix(in srgb, var(--accent) ${Math.round(12 + 88 * t)}%, var(--panel))`,
        t > 0.55 ? 'var(--on-accent)' : 'var(--text)'];
    }
    return [`color-mix(in srgb, ${r.n.paint[0]} ${Math.round(68 + 32 * r.t)}%, var(--panel))`, r.n.other ? 'var(--text)' : r.n.paint[1] || 'var(--text)'];
  };
  const valueText = n => o.values === false ? null : o.values === 'share' ? pct(n.value / root.value) : fv(n.value);

  f.paint = (W, H) => {
    const name = o.label ?? 'Treemap', add = (tag, a, t) => put(plot, tag, a, t);
    R = [];
    if (!view.kids?.length) {
      add('text', { class: 'none', x: W / 2, y: H / 2, 'text-anchor': 'middle' }, 'No data yet');
      return name + ': no data yet';
    }
    const lay = (node, x, y, w, h) => {
      const kids = [...node.kids].sort((a, b) => b.value - a.value), mn = kids.at(-1).value, mx = kids[0].value;
      squarify(kids.map(k => k.value), x, y, w, h).forEach(([cx, cy, cw, ch], j) => {
        const n = kids[j], r = { n, x: cx, y: cy, w: cw, h: ch, t: (n.value - mn) / (mx - mn || 1) };
        R.push(r);
        if (!n.kids || cw < 24 || ch < 24) return; // too small to show inside: a cell that opens the group
        r.strip = ch >= 44 && cw >= 40 ? 18 : 2;
        lay(n, cx + 2, cy + r.strip, cw - 4, ch - r.strip - 2);
      });
    };
    lay(view, 0, 0, W, H);
    R.forEach((r, i) => {
      const { n } = r, [bg, ink] = r.color = fill(r), w = r.w - 10;
      add('rect', { class: (r.strip ? 'group' : 'leaf') + (target(n) ? ' open' : ''), 'data-i': i, x: r1(r.x + 1), y: r1(r.y + 1), width: r1(Math.max(0, r.w - 2)),
        height: r1(Math.max(0, r.h - 2)), rx: r1(Math.min(4, r.w / 4, r.h / 4)), style: `fill: ${bg}` });
      if (r.strip) {
        if (r.strip < 18 || _.textW(n.label) > w) return;
        const t = add('text', { class: 'strip', x: r.x + 6, y: r.y + 14 }, n.label), v = valueText(n);
        if (v && _.textW(n.label + v) + 6 <= w) put(t, 'tspan', { class: 'v', dx: 6 }, v);
        return;
      }
      const fs = Math.min(20, r.h * 0.3, w / (0.66 * n.label.length || 1)); // bold text is about 0.66em a letter
      if (fs < 9 || r.h < fs + 8) return;
      let y = r.y + 4 + fs;
      add('text', { class: 'name', x: r.x + 6, y, style: `font-size: ${r1(fs)}px; fill: ${ink}` }, n.label);
      const small = _.clamp(fs * 0.72, 9, 13);
      for (const s of [valueText(n), n.other ? `${n.other} items` : n.sub]) {
        if (s == null || s === '') continue;
        if (y + small + 3 > r.y + r.h - 4 || String(s).length * small * 0.6 > w) break;
        add('text', { class: 'sub', x: r.x + 6, y: y += small + 3, style: `font-size: ${r1(small)}px; fill: ${ink}` }, s);
      }
    });
    hov = add('g', { class: 'hov' });
    f.n = R.length;
    const top = [...view.kids].sort((a, b) => b.value - a.value);
    return `${name}${view === root ? '' : ', ' + view.label}: ` + top.slice(0, 6).map(n => `${n.label} ${fv(n.value)}`).join(', ')
      + (top.length > 6 ? ` and ${top.length - 6} more` : '');
  };

  f.mark = i => {
    const r = R[i], n = r.n, p = n.parent;
    put(hov, 'rect', { class: 'lift', x: r1(r.x + 1), y: r1(r.y + 1), width: r1(Math.max(0, r.w - 2)), height: r1(Math.max(0, r.h - 2)),
      rx: r1(Math.min(4, r.w / 4, r.h / 4)) });
    return {
      x: r.x + r.w / 2, y: r.y + Math.min(r.h / 2, 40), title: n.label,
      lines: [[r.color[0], fv(n.value), n.other ? `${n.other} smaller items` : n.sub], [null, pct(n.value / root.value), 'of all'],
        p && p !== root && [null, pct(n.value / p.value), 'of ' + p.label]].filter(Boolean),
    };
  };
  f.clear = () => hov?.replaceChildren();
  plot.addEventListener('click', e => {
    const t = e.target.closest('[data-i]');
    if (t) zoom(target(R[+t.dataset.i]?.n));
  });
  f.box.addEventListener('keydown', e => e.key === 'Enter' && e.target === f.box && f.cur != null && zoom(target(R[f.cur]?.n)));
  return f.el.set(items);
}

// spring lays out a graph with loops by forces: linked nodes pull together, all push apart. It starts from a circle,
// so the same graph always comes out the same. Positions are 0–1.
function spring(ids, links) {
  const n = ids.length, at = new Map(ids.map((id, i) => [id, i])), K = Math.sqrt(1 / Math.max(1, n));
  const P = ids.map((_, i) => [0.5 + 0.4 * Math.cos(2 * Math.PI * i / n), 0.5 + 0.4 * Math.sin(2 * Math.PI * i / n)]);
  for (let it = 0, T = 0.1; it < 300; it++, T *= 0.985) {
    const D = P.map(() => [0, 0]), push = (a, b, f) => {
      const dx = P[a][0] - P[b][0], dy = P[a][1] - P[b][1], d = Math.hypot(dx, dy) || 1e-3, s = f(d) / d;
      D[a][0] += dx * s; D[a][1] += dy * s; D[b][0] -= dx * s; D[b][1] -= dy * s;
    };
    for (let a = 0; a < n; a++) for (let b = a + 1; b < n; b++) push(a, b, d => K * K / d);
    for (const l of links) push(at.get(l.from), at.get(l.to), d => -d * d / K);
    P.forEach((p, i) => {
      const d = Math.hypot(...D[i]) || 1, m = Math.min(d, T);
      p[0] += D[i][0] / d * m;
      p[1] += D[i][1] / d * m;
    });
  }
  const span = k => [Math.min(...P.map(p => p[k])), Math.max(...P.map(p => p[k]))], [x0, x1] = span(0), [y0, y1] = span(1);
  return new Map(ids.map((id, i) => [id, [x1 > x0 ? (P[i][0] - x0) / (x1 - x0) : 0.5, y1 > y0 ? (P[i][1] - y0) / (y1 - y0) : 0.5]]));
}

// place lays nodes out in 0–1: left to right in layers along the links, ordered to cross less, or by spring when the
// links go round in a loop.
function place(ids, links) {
  const { depth, back } = layers(ids, links);
  if (back.size) return spring(ids, links);
  const cols = [];
  for (const id of ids) (cols[depth.get(id)] ||= []).push(id);
  untangle(cols, links);
  const out = new Map();
  cols.forEach((c, x) => c.forEach((id, i) => out.set(id, [cols.length > 1 ? x / (cols.length - 1) : 0.5, (i + 0.5) / c.length])));
  return out;
}

// network draws services (or machines) and the calls (or traffic) between them: rings with an icon, a name and a few
// numbers, joined by lines with dots flowing from → to.
//   ui.network({ nodes: [{ id: 'api', label: 'api-gateway', icon: 'server', stats: { Requests: 288, Errors: 0 } }, …],
//                links: [{ from: 'api', to: 'auth', value: 120, label: '120 req/s' }, …] })
// Nodes: { id, label, icon (a ui icon name), stats ({ name: value } lines beside it), tone, x, y }. A node with a stat
// named like errors above 0, or tone 'bad', shows red. x and y (0–1) place it; otherwise nodes go left to right along
// the links, or are spread by forces when the links loop. Links: { from, to, label, value, tone }; the label (or the
// value) sits on the line, and more value means more and faster dots (still for reduced motion).
// Options:
//   detail   a button that opens a larger copy
//   unit and digits for link values, height (px, default 320) and label (for screen readers and the larger view)
// Zoom with + and −, or the mouse wheel; drag to pan when zoomed in; drag a node to move it. Hovering a node lights
// its links. set(graph) updates it, keeping the layout, zoom and moved nodes while the nodes and links stay the same.
export function network(graph, o = {}) {
  const f = frame('ui-network', o, 320, p => network(snapshot(), p)), { plot, box } = f, RING = 18;
  const fv = v => format(v, { unit: o.unit ?? '', digits: o.digits });
  let N = [], E = [], pos = new Map(), moved = new Set(), shape = '', k = 1, tx = 0, ty = 0;
  let world = null, geo = null, nodeEls = [], edgeEls = [], at = [], mids = [], flows = [], raf = 0, seen = false, drag = null;
  const statsOf = n => Object.entries(n.stats || {});
  const isBad = n => n.tone === 'bad' || statsOf(n).some(([key, v]) => /error|fail/i.test(key) && +v > 0);
  const nodeColor = n => isBad(n) ? 'var(--bad)' : _.paint(n.tone, 0, 1)[0];
  const edgeColor = l => l.tone ? _.TONES[l.tone] || l.tone : null;
  const snapshot = () => ({ nodes: N.map(n => ({ ...n, x: pos.get(n.id)[0], y: pos.get(n.id)[1] })), links: E });

  f.el.set = g => {
    N = (g?.nodes || []).filter(n => n?.id != null);
    const ids = N.map(n => n.id), known = new Set(ids);
    E = (g?.links || []).filter(l => l && known.has(l.from) && known.has(l.to) && l.from !== l.to);
    const s = JSON.stringify([N.map(n => [n.id, n.x, n.y]), E.map(l => [l.from, l.to])]);
    if (s !== shape) {
      shape = s;
      const auto = place(ids, E), given = n => Number.isFinite(n.x) && Number.isFinite(n.y);
      pos = new Map(N.map(n => [n.id, moved.has(n.id) && pos.get(n.id) || (given(n) ? [n.x, n.y] : auto.get(n.id))]));
    }
    f.draw();
    return f.el;
  };

  const pill = (parent, x, y, t, cls, ht = 18) => {
    const w = _.textW(t) + 12, g = put(parent, 'g', { class: 'pill ' + cls });
    put(g, 'rect', { x: r1(x - w / 2), y: y - ht / 2, width: r1(w), height: ht, rx: ht / 2 });
    put(g, 'text', { x, y: y + 4, 'text-anchor': 'middle' }, t);
  };

  f.paint = (W, H) => {
    const name = o.label ?? 'Network';
    nodeEls = [];
    edgeEls = [];
    flows = [];
    if (!N.length) {
      world = null;
      put(plot, 'text', { class: 'none', x: W / 2, y: H / 2, 'text-anchor': 'middle' }, 'No data yet');
      return name + ': no data yet';
    }
    // stats sit to the right of each ring when the columns leave room for them; else only the readout has them
    const swOf = n => Math.max(0, ...statsOf(n).map(([key, v]) => _.textW(`${key} ${format(v, { digits: o.digits })}`))), sw = Math.max(0, ...N.map(swOf));
    const pw = Math.max(...N.map(n => _.textW(n.label ?? n.id) + 12)), left = Math.max(RING, pw / 2) + 6;
    const cols = new Set(N.map(n => Math.round(pos.get(n.id)[0] * 20))).size;
    const roomy = sw > 0 && (W - left - RING - 10 - sw) / Math.max(1, cols - 1) >= sw + 2 * RING + 16;
    // the zoom buttons are on the right
    const w = Math.max(1, W - left - (roomy ? RING + 10 + sw : Math.max(left, RING + 40))), ht = Math.max(1, H - 2 * RING - 36);
    geo = { w, h: ht, x: u => r1(left + u * w), y: v => r1(RING + 8 + v * ht) };
    tx = _.clamp(tx, W - W * k, 0);
    ty = _.clamp(ty, H - H * k, 0);
    world = put(plot, 'g', { class: 'world', transform: `translate(${tx} ${ty}) scale(${k})` });
    const edgesG = put(world, 'g', {}), nodesG = put(world, 'g', {});
    at = N.map(n => [geo.x(pos.get(n.id)[0]), geo.y(pos.get(n.id)[1])]);
    const index = new Map(N.map((n, i) => [n.id, i])), most = Math.max(0, ...E.map(l => +l.value || 0));
    mids = E.map((l, j) => {
      const [ax, ay] = at[index.get(l.from)], [bx, by] = at[index.get(l.to)], d = Math.hypot(bx - ax, by - ay) || 1, ux = (bx - ax) / d, uy = (by - ay) / d;
      const x0 = r1(ax + ux * (RING + 3)), y0 = r1(ay + uy * (RING + 3)), x1 = r1(bx - ux * (RING + 3)), y1 = r1(by - uy * (RING + 3)), c = edgeColor(l);
      const g = put(edgesG, 'g', { class: 'edge', 'data-i': N.length + j, style: c ? `--c: ${c}` : null });
      put(g, 'line', { class: 'hit', x1: x0, y1: y0, x2: x1, y2: y1 });
      put(g, 'line', { class: 'ln', x1: x0, y1: y0, x2: x1, y2: y1 });
      const hx = x1 - 7 * ux, hy = y1 - 7 * uy; // the arrowhead's back
      put(g, 'path', { class: 'head', d: `M${x1} ${y1}L${r1(hx - 4 * uy)} ${r1(hy + 4 * ux)}L${r1(hx + 4 * uy)} ${r1(hy - 4 * ux)}Z` });
      const share = most ? (+l.value || 0) / most : 0.5, len = Math.hypot(x1 - x0, y1 - y0), count = Math.max(1, Math.round(len * (0.4 + share) / 60));
      flows.push({ x0, y0, x1, y1, len, speed: 24 + 36 * share, dots: Array.from({ length: count }, () => put(g, 'circle', { class: 'bead', r: 2.5 })) });
      // the label goes midway along the part of the line past the source's stats
      const t = l.label ?? (l.value != null ? fv(+l.value) : null);
      const s0 = roomy && ux > 0.2 ? _.clamp((RING + 12 + swOf(N[index.get(l.from)])) / ux - RING - 3, 0, len * 0.6) : 0;
      if (t != null && len - s0 > _.textW(t) + (s0 ? 20 : 2 * RING + 16)) pill(g, r1(x0 + ux * (s0 + len) / 2), r1(y0 + uy * (s0 + len) / 2), String(t), 'tag', 16);
      edgeEls.push(g);
      return [(x0 + x1) / 2, (y0 + y1) / 2];
    });
    N.forEach((n, i) => {
      const g = put(nodesG, 'g', { class: 'node', 'data-i': i, transform: `translate(${at[i][0]} ${at[i][1]})`, style: `--c: ${nodeColor(n)}` });
      put(g, 'circle', { class: 'ring', r: RING });
      if (n.icon) {
        const ic = icon(n.icon, 18);
        ic.setAttribute('x', -9);
        ic.setAttribute('y', -9);
        g.append(ic);
      } else put(g, 'circle', { class: 'core', r: 5 });
      pill(g, 0, RING + 14, String(n.label ?? n.id), 'name');
      const rows = roomy ? statsOf(n) : [];
      if (rows.length) {
        const t = put(g, 'text', { class: 'stats', y: r1(4 - (rows.length - 1) * 6.5) });
        rows.forEach(([key, v], j) => {
          put(t, 'tspan', { class: 'k', x: RING + 8, dy: j ? 13 : 0 }, key);
          put(t, 'tspan', { class: 'v' + (/error|fail/i.test(key) && +v > 0 ? ' bad' : ''), dx: 5 }, format(v, { digits: o.digits }));
        });
      }
      nodeEls.push(g);
    });
    f.n = N.length + E.length;
    run();
    const bad = N.filter(isBad).map(n => n.label ?? n.id);
    return `${name}: ${N.length} nodes, ${E.length} links` + (bad.length ? `; trouble at ${bad.join(', ')}` : '');
  };

  // the dots: each link's run along it, spaced evenly, faster for more value; standing still for reduced motion
  const tick = time => {
    raf = 0;
    if (!seen || !f.el.isConnected) return;
    const still = _.still();
    for (const fl of flows) fl.dots.forEach((c, j) => {
      const p = still ? (j + 0.5) / fl.dots.length : (time / 1000 * fl.speed / Math.max(1, fl.len) + j / fl.dots.length) % 1;
      c.setAttribute('cx', r1(fl.x0 + (fl.x1 - fl.x0) * p));
      c.setAttribute('cy', r1(fl.y0 + (fl.y1 - fl.y0) * p));
    });
    if (!still) raf = requestAnimationFrame(tick);
  };
  const run = () => raf || (raf = requestAnimationFrame(tick));
  new IntersectionObserver(([e]) => {
    seen = e.isIntersecting;
    if (seen) return run();
    cancelAnimationFrame(raf);
    raf = 0;
  }).observe(box);

  const toBox = ([x, y]) => [tx + k * x, ty + k * y];
  f.mark = i => {
    plot.classList.add('focus');
    if (i < N.length) {
      const n = N[i], [x, y] = toBox(at[i]), c = nodeColor(n), stats = statsOf(n);
      nodeEls[i].classList.add('on');
      E.forEach((l, j) => {
        if (l.from !== n.id && l.to !== n.id) return;
        edgeEls[j].classList.add('on');
        nodeEls[N.findIndex(m => m.id === (l.from === n.id ? l.to : l.from))].classList.add('on');
      });
      const deg = E.filter(l => l.from === n.id || l.to === n.id).length;
      return {
        x: x + RING * k, y, title: n.label ?? n.id,
        lines: stats.length ? stats.map(([key, v]) => [/error|fail/i.test(key) && +v > 0 ? 'var(--bad)' : c, format(v, { digits: o.digits }), key])
          : [[c, String(deg), deg === 1 ? 'link' : 'links']],
      };
    }
    const j = i - N.length, l = E[j], [x, y] = toBox(mids[j]), name = id => N.find(n => n.id === id)?.label ?? id;
    edgeEls[j].classList.add('on');
    nodeEls.forEach((g, m) => (N[m].id === l.from || N[m].id === l.to) && g.classList.add('on'));
    const v = l.value != null ? fv(+l.value) : null;
    const line = [edgeColor(l) || 'var(--accent)', v ?? l.label ?? '', v != null && l.label !== v ? l.label : null];
    return { x, y, title: `${name(l.from)} → ${name(l.to)}`, lines: [line] };
  };
  f.clear = () => {
    plot.classList.remove('focus');
    plot.querySelectorAll('.on').forEach(e => e.classList.remove('on'));
  };

  // zoom and pan: zooming keeps the point under the pointer (or the middle) still, and the view stays on the graph
  const apply = () => {
    const W = box.clientWidth, H = box.clientHeight;
    tx = _.clamp(tx, W - W * k, 0);
    ty = _.clamp(ty, H - H * k, 0);
    world?.setAttribute('transform', `translate(${tx} ${ty}) scale(${k})`);
    if (f.cur != null) f.show(f.cur);
  };
  const zoomBy = (z, [cx, cy] = [box.clientWidth / 2, box.clientHeight / 2]) => {
    const k2 = _.clamp(k * z, 1, 5);
    tx = cx - (cx - tx) * k2 / k;
    ty = cy - (cy - ty) * k2 / k;
    k = k2;
    apply();
  };
  box.append(h('div', { class: 'zoom' },
    button('', () => zoomBy(1.4), { icon: 'plus', title: 'Zoom in', small: true }),
    button('', () => zoomBy(1 / 1.4), { icon: 'minus', title: 'Zoom out', small: true })));
  plot.addEventListener('wheel', e => {
    if (e.ctrlKey || !e.deltaY || e.deltaY > 0 && k <= 1) return; // ctrl zooms the page; fully out, the page scrolls on
    e.preventDefault();
    const b = box.getBoundingClientRect();
    zoomBy(Math.exp(-_.clamp(e.deltaY * (e.deltaMode ? 40 : 1), -100, 100) / 300), [e.clientX - b.left, e.clientY - b.top]);
  }, { passive: false });

  plot.addEventListener('pointerdown', e => {
    if (e.button || !world) return;
    const g = e.target.closest('.node'), i = g ? +g.dataset.i : -1;
    drag = i < 0 && k === 1 ? null : { i, x: e.clientX, y: e.clientY, t: [tx, ty], p: i < 0 ? null : pos.get(N[i].id), id: e.pointerId, moving: false };
  });
  plot.addEventListener('pointermove', e => {
    if (!drag) return;
    const dx = e.clientX - drag.x, dy = e.clientY - drag.y;
    if (!drag.moving) {
      if (Math.hypot(dx, dy) < 4) return;
      drag.moving = f.busy = true;
      plot.setPointerCapture(drag.id);
      box.classList.add('dragging');
    }
    if (drag.i < 0) {
      [tx, ty] = [drag.t[0] + dx, drag.t[1] + dy];
      return apply();
    }
    const id = N[drag.i].id;
    pos.set(id, [_.clamp(drag.p[0] + dx / k / geo.w, 0, 1), _.clamp(drag.p[1] + dy / k / geo.h, 0, 1)]);
    moved.add(id);
    f.draw();
  });
  const end = () => {
    drag = null;
    f.busy = false;
    box.classList.remove('dragging');
  };
  plot.addEventListener('pointerup', end);
  plot.addEventListener('pointercancel', end);
  return f.el.set(graph);
}
