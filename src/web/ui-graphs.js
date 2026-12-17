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
  const box = _.tall(h('div', { class: 'box', tabIndex: 0 }, plot, tip), o.height, height);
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
    const t = e.target.closest?.('[data-i]'), i = t ? +t.dataset.i : null;
    if (i !== f.cur) f.show(i); // the same item: nothing to change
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
// so the same graph always comes out the same. Positions are 0–1. It's O(n²) a step, so only for small graphs.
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

// place lays nodes out in 0–1: left to right in layers along the links, ordered to cross less. Links that go round in
// a loop are spread by spring in a small graph; in a big one they're left out of the layers instead.
function place(ids, links) {
  const { depth, back } = layers(ids, links);
  if (back.size && ids.length <= 150) return spring(ids, links);
  const cols = [];
  for (const id of ids) (cols[depth.get(id)] ||= []).push(id);
  untangle(cols, links);
  const out = new Map();
  cols.forEach((c, x) => c.forEach((id, i) => out.set(id, [cols.length > 1 ? x / (cols.length - 1) : 0.5, (i + 0.5) / c.length])));
  return out;
}

// LINK_KINDS are how a network's readout names its links' kinds.
const LINK_KINDS = { cable: 'Cable', wifi: 'Wi-Fi', vpn: 'VPN', virtual: 'Virtual' };
// LINK_LOOK is how links look unless the theme says otherwise, and KIND_LOOK each kind's own (report_network.go has the same).
const LINK_LOOK = { shape: '', curve: 0, dash: 'none', march: 0, dots: 2.5, 'dot-gap': 60, 'dot-speed': 60, 'dot-color': '' };
const KIND_LOOK = { wifi: { curve: 0.2, march: 0.9 }, vpn: { dash: '5 4' }, virtual: { dash: '1 4' } };
// lookOf is a kind's look in the theme's computed style cs: its own variable, else every link's, else its default
function lookOf(cs, kind) {
  const d = { ...LINK_LOOK, ...KIND_LOOK[kind] }, out = {};
  for (const [name, def] of Object.entries(d)) {
    const v = (kind && /^[\w-]+$/.test(kind) && cs.getPropertyValue(`--${kind}-${name}`).trim()) || cs.getPropertyValue(`--link-${name}`).trim();
    if (typeof def === 'string') out[name] = v || def;
    else {
      const n = parseFloat(v);
      out[name] = !v || !Number.isFinite(n) ? def : name === 'march' && /ms$/.test(v) ? n / 1000 : n;
    }
  }
  const nums = out.dash === 'none' ? [] : out.dash.split(/[\s,]+/).map(Number).filter(n => n >= 0);
  out.period = nums.length && nums.some(n => n > 0) ? nums.reduce((a, b) => a + b, 0) * (nums.length % 2 ? 2 : 1) : 0; // one whole pattern
  if (!out.period) out.dash = 'none';
  return out;
}

// LINE_SHAPES are how a network's links can run (o.lines, or a theme's --link-shape): straight; curved, a bow (by the
// kind's -curve, else 0.2); s, leaving and reaching each node level, like a flow chart's; elbow, at right angles; and
// rounded, at right angles with round corners. Without one, a link with a -curve is curved, else straight.
export const LINE_SHAPES = ['straight', 'curved', 's', 'elbow', 'rounded'];

// route is the points a link runs through from a to b (node centers), as shape says: two for a straight line, the
// corners of an elbow, or enough along a curve to look smooth. bend is a bow's height in pixels, up or down by its sign.
export function route(shape, ax, ay, bx, by, bend) {
  const dx = bx - ax, dy = by - ay, d = Math.hypot(dx, dy) || 1, across = Math.abs(dx) >= Math.abs(dy), mx = (ax + bx) / 2, my = (ay + by) / 2;
  const curve = (c1x, c1y, c2x, c2y, n = 24) => Array.from({ length: n + 1 }, (_, i) => { // a cubic Bézier, sampled
    const t = i / n, q = 1 - t;
    return [q * q * q * ax + 3 * q * q * t * c1x + 3 * q * t * t * c2x + t * t * t * bx, q * q * q * ay + 3 * q * q * t * c1y + 3 * q * t * t * c2y + t * t * t * by];
  });
  const corners = across ? [[ax, ay], [mx, ay], [mx, by], [bx, by]] : [[ax, ay], [ax, my], [bx, my], [bx, by]];
  switch (shape) {
    case 'curved': {
      const cx = mx - dy / d * bend, cy = my + dx / d * bend; // the quadratic's control, as a cubic's
      return curve(ax + 2 / 3 * (cx - ax), ay + 2 / 3 * (cy - ay), bx + 2 / 3 * (cx - bx), by + 2 / 3 * (cy - by));
    }
    case 's': return across ? curve(mx, ay, mx, by) : curve(ax, my, bx, my);
    case 'elbow': return Math.abs(across ? dy : dx) < 1 ? [[ax, ay], [bx, by]] : corners;
    case 'rounded': {
      if (Math.abs(across ? dy : dx) < 1) return [[ax, ay], [bx, by]];
      const out = [corners[0]];
      for (const i of [1, 2]) { // each corner as a quarter circle, as big as the shorter of its two legs allows
        const [px, py] = corners[i - 1], [cx, cy] = corners[i], [nx, ny] = corners[i + 1];
        const r = Math.min(14, Math.hypot(cx - px, cy - py) / 2, Math.hypot(nx - cx, ny - cy) / 2);
        const ux = Math.sign(cx - px), uy = Math.sign(cy - py), vx = Math.sign(nx - cx), vy = Math.sign(ny - cy);
        const ox = cx - ux * r + vx * r, oy = cy - uy * r + vy * r; // its center
        for (let j = 0; j <= 6; j++) {
          const a = j / 6 * Math.PI / 2;
          out.push([ox - vx * r * Math.cos(a) + ux * r * Math.sin(a), oy - vy * r * Math.cos(a) + uy * r * Math.sin(a)]);
        }
      }
      out.push(corners[3]);
      return out;
    }
    default: return [[ax, ay], [bx, by]];
  }
}

// trim cuts ra pixels off pts' start and rb off its end (the nodes' rings), measured straight from each end's node, so
// a line starts at the ring whichever way it leaves; null when nothing is left
export function trim(pts, ra, rb) {
  const cut = (ps, r) => {
    const [x0, y0] = ps[0];
    for (let i = 1; i < ps.length; i++) {
      const d = Math.hypot(ps[i][0] - x0, ps[i][1] - y0);
      if (d < r) continue;
      const [px, py] = ps[i - 1], dp = Math.hypot(px - x0, py - y0), t = (r - dp) / (d - dp || 1);
      return [[px + (ps[i][0] - px) * t, py + (ps[i][1] - py) * t], ...ps.slice(i)];
    }
    return null;
  };
  const a = cut(pts, ra);
  const b = a && a.length > 1 && cut(a.reverse(), rb);
  return b && b.length > 1 ? b.reverse() : null;
}

// ROOTS are the kinds a network's tree hangs from, the first there is.
const ROOTS = ['isp', 'firewall', 'router'];

// tree lays a network out top down as a tidy tree, whichever way its links point: from its root (an ISP, else a
// firewall or a router, else the node with the most links), each node over its children, leaves side by side.
// Links that close a loop are left out of that; other parts go beside it, nodes with no links on a row under all.
function tree(nodes, links) {
  const nb = new Map(nodes.map(n => [n.id, []]));
  for (const l of links) {
    nb.get(l.from).push(l.to);
    nb.get(l.to).push(l.from);
  }
  const rank = n => (ROOTS.indexOf(n.kind) + 1 || ROOTS.length + 1);
  const order = nodes.map((_, i) => i).sort((a, b) => rank(nodes[a]) - rank(nodes[b]) || nb.get(nodes[b].id).length - nb.get(nodes[a].id).length || a - b);
  const depth = new Map(), kids = new Map(), roots = [], alone = [];
  let deepest = 0;
  for (const i of order) {
    const id = nodes[i].id;
    if (depth.has(id)) continue;
    if (!nb.get(id).length) {
      alone.push(id);
      continue;
    }
    roots.push(id);
    depth.set(id, 0);
    for (let q = [id], j = 0; j < q.length; j++) { // breadth first, so each node hangs from the nearest way to the root
      const u = q[j], d = depth.get(u) + 1;
      kids.set(u, []);
      for (const v of nb.get(u)) {
        if (depth.has(v)) continue;
        depth.set(v, d);
        deepest = Math.max(deepest, d);
        kids.get(u).push(v);
        q.push(v);
      }
    }
  }
  const x = new Map();
  let slot = 0;
  for (const r of roots) { // after its children (depth first, without recursion): a leaf takes the next slot, a parent sits over its children
    for (const stack = [[r, 0]]; stack.length;) {
      const top = stack.at(-1), [u, i] = top, c = kids.get(u);
      if (i < c.length) {
        top[1]++;
        stack.push([c[i], 0]);
        continue;
      }
      stack.pop();
      x.set(u, c.length ? (x.get(c[0]) + x.get(c.at(-1))) / 2 : slot++);
    }
  }
  const rows = deepest + (alone.length && roots.length ? 1 : 0), out = new Map();
  for (const [id, d] of depth) out.set(id, [(x.get(id) + 0.5) / slot, rows ? d / rows : 0.5]);
  alone.forEach((id, i) => out.set(id, [(i + 0.5) / alone.length, roots.length ? 1 : 0.5]));
  return out;
}

// nearest is the distance from each point to the nearest other one (Infinity for a single point), found in a grid of
// cells about one point big, so it takes about as long as there are points.
function nearest(pts, cell) {
  const grid = new Map(), key = (x, y) => x * 1e6 + y;
  pts.forEach(([x, y], i) => {
    const k = key(Math.floor(x / cell), Math.floor(y / cell));
    (grid.get(k) || grid.set(k, []).get(k)).push(i);
  });
  return pts.map(([x, y], i) => {
    const cx = Math.floor(x / cell), cy = Math.floor(y / cell);
    let best = Infinity;
    for (let r = 0; r < 64 && best > (r - 1) * cell; r++) { // rings of cells outwards, until none can hold a nearer one
      for (let gx = cx - r; gx <= cx + r; gx++) {
        for (let gy = cy - r; gy <= cy + r; gy += gx === cx - r || gx === cx + r ? 1 : 2 * r) {
          for (const j of grid.get(key(gx, gy)) || []) if (j !== i) best = Math.min(best, Math.hypot(pts[j][0] - x, pts[j][1] - y));
        }
      }
    }
    return best;
  });
}

// crosses says whether the line from (ax, ay) to (bx, by) passes through the box x0, y0 to x1, y1 (Liang–Barsky).
function crosses(ax, ay, bx, by, x0, y0, x1, y1) {
  let t0 = 0, t1 = 1;
  const dx = bx - ax, dy = by - ay;
  for (const [p, q] of [[-dx, ax - x0], [dx, x1 - ax], [-dy, ay - y0], [dy, y1 - ay]]) {
    if (p === 0) {
      if (q < 0) return false;
    } else if (p < 0) t0 = Math.max(t0, q / p);
    else t1 = Math.min(t1, q / p);
    if (t0 > t1) return false;
  }
  return true;
}

const cut = (s, w) => { // s cut with an … to about w pixels of 11px text
  const n = Math.floor((w - 2) / 6.4);
  return s.length <= n ? s : n > 3 ? s.slice(0, n - 1) + '…' : '';
};
const ARROW = 7;

// network draws machines (or services) and the links (or calls) between them: rings with an icon, a name and a few
// numbers, joined by lines with dots flowing from → to.
//   ui.network({ nodes: [{ id: 'api', label: 'api-gateway', icon: 'server', stats: { Requests: 288, Errors: 0 } }, …],
//                links: [{ from: 'api', to: 'auth', value: 120, label: '120 req/s' }, …] })
// Nodes: { id, label, sub (a second line, like an IP), icon (a ui icon name), tone, stats, x, y }. stats are lines
// beside it: { name: value } (a stat named like errors above 0 shows red), or [{ label, value, tone }] with values
// written already. A node with tone 'bad', or a stat in a tone, takes it. x and y (0–1) place it; otherwise nodes go
// left to right along the links (spread by forces when the links loop in a small graph), or top down as a tree with
// layout: 'tree'. Links: { from, to, label, value, tone, kind, guess, tips }; tips ([{ label, text, tone }]) show in
// the readout only; the label (or the value) sits on the line, more
// value means faster dots (still for reduced motion). Kind 'cable' is a solid line, 'wifi' a solid curve, 'vpn' dashed,
// 'virtual' dotted; guess: true (the kind is only likely) draws it fainter. Themes set the look, for each kind
// (--wifi-curve) or every link (--link-curve): -curve (how far a line bends, a share of its length; 0 straight), -dash
// (an SVG dash pattern, or none), -march (seconds for its dashes to move one pattern along; 0 still, and still for
// reduced motion or past 200 marching links in sight), -dots (the flowing dots' radius; 0 none), -dot-gap (line per
// dot at full traffic), -dot-speed (px a second at full traffic), -dot-color; and --link-dot-max (the busiest links
// with dots), --link-guess (a guess's opacity), --link-glow and --link-glow-color (a glow around every line, none by
// default; its tone, else the accent).
// Options:
//   layout   'tree': top down from the root (an ISP, else a firewall or router, else the node with most links), as
//            network maps are drawn, whichever way links point; nodes' kind names the root. Without arrowheads
//   group    a node with this many leaves (nodes linked to it alone) or more shows them as one node, "24 hosts", which
//            a click opens; Group again closes them. Default 8, in graphs of more than 40 nodes; 0 never
//   lines    how links run: 'straight', 'curved', 's' (leaving and reaching nodes level, like a flow chart), 'elbow'
//            (right angles) or 'rounded' (right angles, round corners); or by kind, { wifi: 'curved', link: 'elbow' }
//            (link: every other kind). Default the theme's --link-shape and --<kind>-shape, else curved where it has a curve
//   tools    elements put in a row over the graph (hidden while none of them shows)
//   onclick(item)          a node or link was clicked, tapped, or picked with Enter (not a group: that opens)
//   onmove(node, x, y)     a node was dragged and dropped at x, y (0–1)
//   detail   a button that opens a larger copy
//   unit and digits for link values, height (px, default 320) and label (for screen readers and the larger view)
// Zoom with + and −, or the mouse wheel, ⌂ fits it back; drag to pan when zoomed in; drag a node to move it; the
// search button finds a node by its name, second line or id. Names, second lines and stats show as there's room for
// them, so zooming in shows more; the readout has them all. Hovering a node lights its links. set(graph) updates it,
// keeping the layout, zoom and moved nodes while the nodes and links stay the same, and doing nothing when nothing
// changed. Big graphs stay quick: only what's in sight is drawn when zoomed in, details only where there's room,
// dots only on the busiest links, on a layer of their own.
export function network(graph, o = {}) {
  const f = frame('ui-network', o, 320, p => network(snapshot(), p)), { plot, box } = f;
  const beads = _.svg('svg', { class: 'beads', 'aria-hidden': 'true' });
  plot.after(beads);
  const fv = v => format(v, { unit: o.unit ?? '', digits: o.digits }), arrows = o.arrows ?? o.layout !== 'tree';
  // a link's shape: o.lines, for every link or { kind: shape, link: shape } by kind, else its theme's, else by its curve
  const shapeOf = (l, lk) => [o.lines && typeof o.lines === 'object' ? o.lines[l.kind] ?? o.lines.link : o.lines, lk.shape]
    .find(w => LINE_SHAPES.includes(w)) ?? (lk.curve ? 'curved' : 'straight');
  let N0 = [], E0 = [], N = [], E = [], index = new Map(), adj = new Map(), groupOf = new Map(), expanded = new Set();
  let pos = new Map(), moved = new Set(), givens = new Map(), shape = '', look = '', geo = null, at = [], room = [], kMax = 5;
  let k = 1, tx = 0, ty = 0, kd = 1, txd = 0, tyd = 0, world = null, layer = null, nodeEls = [], edgeEls = [], flows = new Map();
  let raf = 0, seen = false, drag = null, dragged = false, later = 0, sight = () => true, taken = null, pending = null, marching = true, lineLook = () => lookOf({ getPropertyValue: () => '' });

  // stats as [label, text, tone] lines; tone is the node's own, else its worst stat's
  const statsOf = n => Array.isArray(n.stats) ? n.stats.filter(s => s && s.label != null).map(s => [String(s.label), String(s.value ?? '—'), s.tone])
    : Object.entries(n.stats || {}).map(([key, v]) => [key, format(v, { digits: o.digits }), /error|fail/i.test(key) && +v > 0 ? 'bad' : undefined]);
  const toneOf = n => {
    if (n.tone) return n.tone;
    const t = statsOf(n).map(s => s[2]);
    return t.includes('bad') ? 'bad' : t.includes('warn') ? 'warn' : undefined;
  };
  const nodeColor = n => _.paint(toneOf(n), 0, 1)[0];
  const edgeColor = l => l.tone ? _.TONES[l.tone] || l.tone : null;
  const name = n => String(n.label ?? n.id);
  const snapshot = () => ({ nodes: N0.map(n => pos.has(n.id) ? { ...n, x: pos.get(n.id)[0], y: pos.get(n.id)[1] } : n), links: E0 });

  // regroup makes the nodes and links shown: those given, a node's leaves as one node unless it's opened
  const regroup = () => {
    const min = o.group === false ? 0 : o.group ?? (N0.length > 40 ? 8 : 0), nb = new Map(N0.map(n => [n.id, new Set()]));
    for (const l of E0) {
      nb.get(l.from).add(l.to);
      nb.get(l.to).add(l.from);
    }
    const under = new Map();
    if (min > 0) {
      for (const n of N0) {
        const s = nb.get(n.id), p = s.size === 1 && [...s][0];
        if (p != null && p !== false && nb.get(p).size > 1) (under.get(p) || under.set(p, []).get(p)).push(n);
      }
    }
    groupOf = new Map();
    const groups = [];
    for (const [p, kids] of under) {
      if (kids.length < min) continue;
      kids.forEach(n => groupOf.set(n.id, p));
      if (expanded.has(p)) continue;
      const one = key => kids.every(n => n[key] === kids[0][key]) ? kids[0][key] : undefined, tones = kids.map(toneOf);
      groups.push({
        id: '\u0001' + p, parent: p, group: kids, label: `${kids.length} hosts`, icon: one('icon'),
        tone: tones.includes('bad') ? 'bad' : tones.includes('warn') ? 'warn' : undefined,
      });
    }
    const hid = id => groupOf.has(id) && !expanded.has(groupOf.get(id));
    N = [...N0.filter(n => !hid(n.id)), ...groups];
    E = E0.filter(l => !hid(l.from) && !hid(l.to));
    for (const g of groups) {
      const ls = E0.filter(l => groupOf.get(l.from) === g.parent && l.to === g.parent || groupOf.get(l.to) === g.parent && l.from === g.parent);
      E.push({ from: g.parent, to: g.id, value: ls.some(l => l.value != null) ? sum(ls, l => +l.value || 0) : undefined, kind: ls.every(l => l.kind === ls[0].kind) ? ls[0].kind : undefined, group: g });
    }
    index = new Map(N.map((n, i) => [n.id, i]));
    adj = new Map(N.map(n => [n.id, []]));
    E.forEach((l, j) => {
      adj.get(l.from).push(j);
      adj.get(l.to).push(j);
    });
  };

  // relayout places the nodes shown: where they were moved to, else where they're given, else automatically (a group
  // under its node when that one has a place of its own); a node given a new place follows it
  const relayout = () => {
    const auto = o.layout === 'tree' ? tree(N, E) : place(N.map(n => n.id), E), given = n => Number.isFinite(n.x) && Number.isFinite(n.y);
    for (const n of N0) {
      const g = given(n) ? n.x + ',' + n.y : '';
      if (givens.get(n.id) !== g) moved.delete(n.id);
      givens.set(n.id, g);
    }
    const old = pos;
    pos = new Map();
    for (const n of N) {
      const set = moved.has(n.id) && old.get(n.id) || (given(n) ? [n.x, n.y] : null);
      if (set || !n.group) pos.set(n.id, set || auto.get(n.id));
    }
    for (const n of N) {
      if (pos.has(n.id)) continue;
      const p = (moved.has(n.parent) || given(N0.find(m => m.id === n.parent) || {})) && pos.get(n.parent);
      pos.set(n.id, p ? [p[0], p[1] > 0.8 ? p[1] - 0.15 : p[1] + 0.15] : auto.get(n.id));
    }
    geo = null;
  };

  f.el.set = g => {
    if (drag?.moving) { // a node being dragged keeps its place in the list until it's dropped
      pending = g;
      return f.el;
    }
    N0 = (g?.nodes || []).filter(n => n?.id != null);
    const known = new Set(N0.map(n => n.id));
    E0 = (g?.links || []).filter(l => l && known.has(l.from) && known.has(l.to) && l.from !== l.to);
    for (const p of expanded) if (!known.has(p)) expanded.delete(p);
    const s = JSON.stringify([N0.map(n => [n.id, n.x, n.y]), E0.map(l => [l.from, l.to]), [...expanded]]), lk = JSON.stringify([N0, E0]);
    if (s === shape && lk === look) return f.el; // nothing changed: no layout, no drawing
    look = lk;
    regroup();
    if (s !== shape) {
      shape = s;
      relayout();
    }
    regroupTools();
    f.draw();
    return f.el;
  };

  // geometry: each node's place in pixels at zoom 1 (at), and how far its nearest neighbour is (room), which decides
  // how big it's drawn and what it shows
  const measure = (W, H) => {
    const pw = Math.min(W / 4, Math.max(0, ...N.slice(0, 200).map(n => _.textW(name(n)) + 12)) / 2);
    const sw = N.length <= 60 ? Math.max(0, ...N.map(n => Math.max(0, ...statsOf(n).map(([key, v]) => _.textW(`${key} ${v}`))))) : 0;
    const left = Math.max(26, pw + 6), right = Math.max(44, pw + 6, sw ? Math.min(W / 4, sw + 30) : 0), top = 26, bottom = 46;
    const w = Math.max(1, W - left - right), h = Math.max(1, H - top - bottom);
    geo = { W, H, w, h, x: u => left + u * w, y: v => top + v * h };
    at = N.map(n => [geo.x(pos.get(n.id)[0]), geo.y(pos.get(n.id)[1])]);
    room = nearest(at, Math.max(4, Math.sqrt(w * h / Math.max(1, N.length))));
    const least = Math.min(...room.filter(Number.isFinite));
    kMax = Number.isFinite(least) ? _.clamp(90 / least, 5, 200) : 5; // far enough in for the closest ones' names
  };
  const space = i => Math.min(room[i], 400) * k; // pixels to the nearest node, at this zoom
  const radius = i => _.clamp(space(i) * 0.3, 4, 18);

  const pill = (parent, x, y, t, cls, ht = 18) => {
    const w = _.textW(t) + 12, g = put(parent, 'g', { class: 'pill ' + cls });
    put(g, 'rect', { x: r1(x - w / 2), y: y - ht / 2, width: r1(w), height: ht, rx: ht / 2 });
    put(g, 'text', { x, y: y + 4, 'text-anchor': 'middle' }, t);
  };

  // looks is what node i shows at this zoom, as there's room for it: its ring's radius, name, second line and stats
  const looks = i => {
    const n = N[i], s = space(i), r = radius(i), t = cut(name(n), Math.min(s, 240) - 16), rows = statsOf(n);
    const sub = t && s >= 70 && n.sub != null && cut(String(n.sub), Math.min(s, 240) - 8);
    const sw = rows.length ? Math.max(...rows.map(([key, v]) => _.textW(`${key} ${v}`))) : 0;
    return { n, r, t, sub, rows: rows.length && s >= Math.max(110, r + 30 + sw) ? rows : [], sw };
  };
  // room taken, by nodes and the links' labels drawn: a label that would cover another, or a node, is left out
  const free = b => {
    if (!taken) return true;
    if (taken.some(a => a[0] < b[2] && b[0] < a[2] && a[1] < b[3] && b[1] < a[3])) return false;
    taken.push(b);
    return true;
  };
  const block = i => {
    const { r, t, sub, rows, sw } = looks(i), x = k * at[i][0], y = k * at[i][1], w = Math.max(r, t ? (_.textW(t) + 12) / 2 : 0, sub ? _.textW(sub) / 2 : 0);
    taken.push([x - w, y - r, x + (rows.length ? r + 8 + sw : w), y + r + (sub ? 38 : t ? 22 : 0)]);
  };

  // drawNode draws node i: a ring, and its icon, name, second line and stats as there's room for them
  const drawNode = i => {
    const { n, r, t, sub, rows } = looks(i);
    const g = _.svg('g', { class: 'node' + (n.group ? ' group' : ''), 'data-i': i, transform: `translate(${r1(k * at[i][0])} ${r1(k * at[i][1])})`, style: `--c: ${nodeColor(n)}` });
    if (n.group) put(g, 'circle', { class: 'stack', cx: r1(r * 0.3), cy: r1(-r * 0.3), r });
    put(g, 'circle', { class: 'ring', r, style: r < 12 ? `stroke-width: ${r1(Math.max(1, r * 0.14))}px` : null });
    if (n.group && r >= 9) put(g, 'text', { class: 'count', y: 4 }, String(n.group.length));
    else if (n.icon && r >= 10) {
      const z = Math.round(r), ic = icon(n.icon, z);
      ic.setAttribute('x', -z / 2);
      ic.setAttribute('y', -z / 2);
      g.append(ic);
    } else if (r >= 6) put(g, 'circle', { class: 'core', r: r1(r * 0.28) });
    if (t) pill(g, 0, r + 12, t, 'name');
    if (sub) put(g, 'text', { class: 'sub', y: r + 34, 'text-anchor': 'middle' }, sub);
    if (rows.length) {
      const tt = put(g, 'text', { class: 'stats', y: r1(4 - (rows.length - 1) * 6.5) });
      rows.forEach(([key, v, tone], j) => {
        put(tt, 'tspan', { class: 'k', x: r + 8, dy: j ? 13 : 0 }, key);
        put(tt, 'tspan', { class: 'v' + (tone ? ' ' + tone : ''), dx: 5 }, v);
      });
    }
    return g;
  };

  // drawEdge draws link j: in a crowd a plain line, else with a wider line for the pointer, an arrowhead and its label;
  // its dots, if it has them, follow it
  const drawEdge = j => {
    const l = E[j], ia = index.get(l.from), ib = index.get(l.to), c = edgeColor(l), lk = lineLook(l.kind);
    const ax = k * at[ia][0], ay = k * at[ia][1], bx = k * at[ib][0], by = k * at[ib][1], d = Math.hypot(bx - ax, by - ay) || 1, ux = (bx - ax) / d, uy = (by - ay) / d;
    const ra = radius(ia) + 3, rb = radius(ib) + 3, shape = shapeOf(l, lk);
    // a curve bends the same way whichever way the link points: upward, read left to right
    const sgn = ax < bx || ax === bx && ay <= by ? -1 : 1, bend = shape === 'curved' ? (lk.curve || 0.2) * d * sgn : 0;
    const pts = (trim(route(shape, ax, ay, bx, by, bend), ra, rb) || [[ax + ux * ra, ay + uy * ra], [bx - ux * rb, by - uy * rb]]).map(p => [r1(p[0]), r1(p[1])]);
    const bent = pts.length > 2, [x0, y0] = pts[0], [x1, y1] = pts[pts.length - 1];
    const dir = (x, y, px, py) => { const n = Math.hypot(px - x, py - y) || 1; return [(px - x) / n, (py - y) / n]; };
    const [ex, ey] = bent ? dir(...pts[pts.length - 2], x1, y1) : [ux, uy]; // reaching b
    const path = 'M' + pts.map(p => p[0] + ' ' + p[1]).join('L');
    const cum = [0];
    for (let i = 1; i < pts.length; i++) cum.push(cum[i - 1] + Math.hypot(pts[i][0] - pts[i - 1][0], pts[i][1] - pts[i - 1][1]));
    const along = p => { // the point a share p of the way along
      const want = p * cum[cum.length - 1];
      let i = 1;
      while (i < cum.length - 1 && cum[i] < want) i++;
      const t = (want - cum[i - 1]) / (cum[i] - cum[i - 1] || 1);
      return [pts[i - 1][0] + (pts[i][0] - pts[i - 1][0]) * t, pts[i - 1][1] + (pts[i][1] - pts[i - 1][1]) * t];
    };
    const marches = lk.march > 0 && lk.dash !== 'none';
    const st = [c && `--c: ${c}`, marches && `--march: ${lk.march}s; --march-to: -${lk.period}px`].filter(Boolean).join('; ');
    const g = _.svg('g', { class: 'edge' + (l.kind ? ' k-' + l.kind : '') + (l.guess ? ' guess' : '') + (marches ? ' marches' : ''), 'data-i': N.length + j, style: st || null });
    const len = cum[cum.length - 1], crowd = Math.min(space(ia), space(ib)) < 40;
    if (!crowd) put(g, 'path', { class: 'hit', d: path });
    put(g, 'path', { class: 'ln', d: path, 'stroke-dasharray': lk.dash !== 'none' ? lk.dash : null });
    if (arrows && !crowd && len > 2 * ARROW) {
      const hx = x1 - ARROW * ex, hy = y1 - ARROW * ey; // the arrowhead's back, along the line's end
      put(g, 'path', { class: 'head', d: `M${x1} ${y1}L${r1(hx - 4 * ey)} ${r1(hy + 4 * ex)}L${r1(hx + 4 * ey)} ${r1(hy - 4 * ex)}Z` });
    }
    // the label goes midway along the part of the line past the source's stats, where it covers nothing else; on a
    // curve, at its middle
    const t = l.label ?? (l.value != null ? fv(+l.value) : null), src = looks(ia), sw = src.rows.length ? src.r + 12 + src.sw : 0;
    const s0 = !bent && sw && ux > 0.2 ? _.clamp(sw / ux - ra, 0, len * 0.6) : 0, tw = t == null ? 0 : _.textW(String(t)) + 12;
    const [mx, my] = (bent ? along(0.5) : [x0 + ux * (s0 + len) / 2, y0 + uy * (s0 + len) / 2]).map(r1);
    if (!crowd && t != null && sight(mx, my) && len - s0 > tw + (s0 ? 8 : 40) && free([mx - tw / 2, my - 8, mx + tw / 2, my + 8])) pill(g, mx, my, String(t), 'tag', 16);
    const fl = flows.get(j);
    if (fl) Object.assign(fl, { len, along });
    return g;
  };

  const redraw = (els, i, make) => {
    const el = make(i);
    els[i]?.replaceWith(el);
    els[i] = el;
  };

  f.paint = (W, H) => {
    const title = o.label ?? 'Network';
    nodeEls = [];
    edgeEls = [];
    flows = new Map();
    beads.replaceChildren();
    if (!N.length) {
      world = layer = null;
      put(plot, 'text', { class: 'none', x: W / 2, y: H / 2, 'text-anchor': 'middle' }, 'No data yet');
      return title + ': no data yet';
    }
    if (geo?.W !== W || geo?.H !== H) measure(W, H);
    tx = _.clamp(tx, W - W * k, 0);
    ty = _.clamp(ty, H - H * k, 0);
    [kd, txd, tyd] = [k, tx, ty];
    world = put(plot, 'g', { class: 'world', transform: `translate(${tx} ${ty})` });
    layer = put(beads, 'g', { transform: `translate(${tx} ${ty})` });
    const edgesG = put(world, 'g', {}), nodesG = put(world, 'g', {});
    // what's in sight, and half a box more each way, so panning has something to show until the next drawing
    const X0 = -tx - W / 2, X1 = -tx + W * 1.5, Y0 = -ty - H / 2, Y1 = -ty + H * 1.5;
    const sees = (x, y) => x >= X0 && x <= X1 && y >= Y0 && y <= Y1;
    const drawn = E.map((l, j) => j).filter(j => crosses(k * at[index.get(E[j].from)][0], k * at[index.get(E[j].from)][1], k * at[index.get(E[j].to)][0], k * at[index.get(E[j].to)][1], X0, Y0, X1, Y1));
    sight = sees;
    // each kind's look from the theme, read once a drawing; dashes march while in sight and few enough not to slow
    // it; a theme's glow is a filter per line, only when it sets one
    const cs = getComputedStyle(f.el), kinds = new Map();
    lineLook = kind => kinds.get(kind) || kinds.set(kind, lookOf(cs, kind)).get(kind);
    marching = drawn.filter(j => lineLook(E[j].kind).march > 0 && lineLook(E[j].kind).dash !== 'none').length <= 200;
    plot.classList.toggle('march', seen && marching);
    plot.classList.toggle('glow', parseFloat(cs.getPropertyValue('--link-glow')) > 0);
    // dots on the busiest links in sight with room for them, at most --link-dot-max (40), as their kinds' looks say
    const most = Math.max(0, ...E.map(l => +l.value || 0)), cap = parseFloat(cs.getPropertyValue('--link-dot-max'));
    drawn.filter(j => lineLook(E[j].kind).dots > 0 && Math.min(space(index.get(E[j].from)), space(index.get(E[j].to))) >= 40)
      .sort((a, b) => (+E[b].value || 0) - (+E[a].value || 0)).slice(0, Number.isFinite(cap) && cap >= 0 ? cap : 40).forEach(j => {
        const share = most ? (+E[j].value || 0) / most : 0.5, lk = lineLook(E[j].kind), c = lk['dot-color'] || edgeColor(E[j]);
        flows.set(j, { share, speed: lk['dot-speed'] * (0.4 + 0.6 * share), gap: Math.max(4, lk['dot-gap']), r: lk.dots, g: put(layer, 'g', { style: c ? `--c: ${c}` : null }) });
      });
    taken = [];
    N.forEach((n, i) => sees(k * at[i][0], k * at[i][1]) && block(i));
    for (const j of drawn) edgesG.append(edgeEls[j] = drawEdge(j));
    taken = null; // while a node is dragged, its links' labels show wherever they are
    for (const fl of flows.values()) {
      const count = Math.min(200, Math.max(1, Math.round(fl.len * (0.4 + fl.share) / fl.gap)));
      fl.dots = Array.from({ length: count }, () => put(fl.g, 'circle', { class: 'bead', r: fl.r }));
    }
    N.forEach((n, i) => sees(k * at[i][0], k * at[i][1]) && nodesG.append(nodeEls[i] = drawNode(i)));
    f.n = N.length + E.length;
    run();
    const bad = N.filter(n => toneOf(n) === 'bad').map(name);
    return `${title}: ${N0.length} nodes, ${E0.length} links` + (bad.length ? `; trouble at ${bad.slice(0, 10).join(', ')}${bad.length > 10 ? ` and ${bad.length - 10} more` : ''}` : '');
  };

  // the dots: each link's run along it, spaced evenly, faster for more value; standing still for reduced motion
  const tick = time => {
    raf = 0;
    if (!seen || !f.el.isConnected) return;
    const still = _.still();
    for (const fl of flows.values()) fl.dots?.forEach((c, j) => {
      const p = still ? (j + 0.5) / fl.dots.length : (time / 1000 * fl.speed / Math.max(1, fl.len) + j / fl.dots.length) % 1;
      const [x, y] = fl.along(p);
      c.setAttribute('cx', r1(x));
      c.setAttribute('cy', r1(y));
    });
    if (!still && flows.size) raf = requestAnimationFrame(tick);
  };
  const run = () => raf || (raf = requestAnimationFrame(tick));
  new IntersectionObserver(([e]) => {
    seen = e.isIntersecting;
    plot.classList.toggle('march', seen && marching);
    if (seen) return run();
    cancelAnimationFrame(raf);
    raf = 0;
  }).observe(box);

  const toBox = ([x, y]) => [tx + k * x, ty + k * y];
  f.mark = i => {
    plot.classList.add('focus');
    if (i < N.length) {
      const n = N[i], [x, y] = toBox(at[i]), c = nodeColor(n), stats = statsOf(n);
      nodeEls[i]?.classList.add('on');
      for (const j of adj.get(n.id)) {
        edgeEls[j]?.classList.add('on');
        nodeEls[index.get(E[j].from === n.id ? E[j].to : E[j].from)]?.classList.add('on');
      }
      const deg = adj.get(n.id).length, title = name(n) + (n.sub != null && n.sub !== '' ? ' · ' + n.sub : '');
      const lines = n.group ? [[c, String(n.group.length), 'hosts, a click opens them'], ...n.group.slice(0, 6).map(m => [nodeColor(m), name(m), m.sub != null ? String(m.sub) : null]),
        ...n.group.length > 6 ? [[null, `${n.group.length - 6} more`, null]] : []]
        : stats.length ? stats.map(([key, v, tone]) => [tone ? _.TONES[tone] || c : c, v, key]) : [[c, String(deg), deg === 1 ? 'link' : 'links']];
      return { x: x + radius(i), y, title, lines };
    }
    const j = i - N.length, l = E[j], a = at[index.get(l.from)], b = at[index.get(l.to)], [x, y] = toBox([(a[0] + b[0]) / 2, (a[1] + b[1]) / 2]);
    edgeEls[j]?.classList.add('on');
    nodeEls[index.get(l.from)]?.classList.add('on');
    nodeEls[index.get(l.to)]?.classList.add('on');
    const v = l.value != null ? fv(+l.value) : null;
    const line = [edgeColor(l) || 'var(--accent)', v ?? l.label ?? '', v != null && l.label !== v ? l.label : null];
    const kind = l.kind ? [[null, LINK_KINDS[l.kind] || l.kind, l.guess ? 'a guess' : null]] : [];
    const tips = (l.tips || []).map(s => [s.tone ? _.TONES[s.tone] || null : null, s.text, s.label]);
    return { x, y, title: `${name(N[index.get(l.from)])} → ${name(N[index.get(l.to)])}`, lines: [...line[1] !== '' ? [line] : [], ...kind, ...tips] };
  };
  f.clear = () => {
    plot.classList.remove('focus');
    plot.querySelectorAll('.on').forEach(e => e.classList.remove('on'));
  };

  // zoom and pan move what's drawn at once, and draw it again sharp, with what came into sight, once they stop: a
  // zoom after a moment, a pan when it has gone half a box from where it was drawn
  const apply = () => {
    const W = box.clientWidth, H = box.clientHeight;
    tx = _.clamp(tx, W - W * k, 0);
    ty = _.clamp(ty, H - H * k, 0);
    const t = `translate(${tx} ${ty}) scale(${k / kd})`;
    world?.setAttribute('transform', t);
    layer?.setAttribute('transform', t);
    if (f.cur != null) f.show(f.cur);
    clearTimeout(later);
    if (k !== kd) later = setTimeout(f.draw, 150);
    else if (Math.abs(tx - txd) > W / 2 || Math.abs(ty - tyd) > H / 2) f.draw();
  };
  const zoomBy = (z, [cx, cy] = [box.clientWidth / 2, box.clientHeight / 2]) => {
    const k2 = _.clamp(k * z, 1, kMax);
    tx = cx - (cx - tx) * k2 / k;
    ty = cy - (cy - ty) * k2 / k;
    k = k2;
    apply();
  };
  const now = fn => () => (fn(), clearTimeout(later), f.draw()); // the buttons draw it sharp at once
  const fit = () => [k, tx, ty] = [1, 0, 0];
  box.append(h('div', { class: 'zoom' },
    button('', now(() => zoomBy(1.4)), { icon: 'plus', title: 'Zoom in', small: true }),
    button('', now(() => zoomBy(1 / 1.4)), { icon: 'minus', title: 'Zoom out', small: true }),
    button('', now(fit), { icon: 'home', title: 'Fit to view', small: true })));
  plot.addEventListener('wheel', e => {
    if (e.ctrlKey || !e.deltaY || e.deltaY > 0 && k <= 1) return; // ctrl zooms the page; fully out, the page scrolls on
    e.preventDefault();
    const b = box.getBoundingClientRect();
    zoomBy(Math.exp(-_.clamp(e.deltaY * (e.deltaMode ? 40 : 1), -100, 100) / 300), [e.clientX - b.left, e.clientY - b.top]);
  }, { passive: false });

  // find: a node by its name, second line or id (the whole of it first, else a part), opening its group, zoomed in
  // to where its name shows
  const search = h('input', { type: 'search', placeholder: 'Name or IP', 'aria-label': 'Find a node', hidden: true, list: 'ui-net' + Math.random().toString(36).slice(2) });
  const names = h('datalist', { id: search.getAttribute('list') });
  const find = text => {
    const t = text.trim().toLowerCase(), says = (n, whole) => [n.label, n.sub, n.id].some(s => s != null && (whole ? String(s).toLowerCase() === t : String(s).toLowerCase().includes(t)));
    const n = t && (N0.find(n => says(n, true)) || N0.find(n => says(n, false)));
    search.setAttribute('aria-invalid', String(!n));
    search.title = n ? '' : 'Not found';
    if (!n) return;
    if (groupOf.has(n.id) && !expanded.has(groupOf.get(n.id))) {
      expanded.add(groupOf.get(n.id));
      shape = '';
      f.el.set({ nodes: N0, links: E0 });
    }
    const i = index.get(n.id), W = box.clientWidth, H = box.clientHeight;
    if (!geo) measure(W, H);
    k = _.clamp(Math.max(k, 90 / Math.min(room[i], 400)), 1, kMax);
    tx = W / 2 - k * at[i][0];
    ty = H / 2 - k * at[i][1];
    clearTimeout(later);
    f.draw();
    f.show(i);
  };
  search.addEventListener('change', () => find(search.value));
  search.addEventListener('keydown', e => {
    if (e.key === 'Enter') find(search.value);
    if (e.key === 'Escape' && search.value === '') search.hidden = true;
  });
  const opener = button('', () => {
    search.hidden = !search.hidden;
    if (search.hidden) return;
    names.replaceChildren(...N0.slice(0, 2000).flatMap(n => [h('option', { value: name(n) }), n.sub != null && n.sub !== '' && h('option', { value: String(n.sub) })]).filter(Boolean));
    search.focus();
  }, { icon: 'search', title: 'Find a node', small: true });
  const regroupBtn = button('Group again', () => {
    expanded.clear();
    f.el.set({ nodes: N0, links: E0 });
  }, { small: true });
  const regroupTools = () => (regroupBtn.hidden = !expanded.size);
  box.append(h('div', { class: 'tools' }, opener, search, names, regroupBtn));
  f.el.prepend(h('div', { class: 'ui-row bar' }, o.tools));

  // a click or tap, or Enter on the readout's item: a group opens, anything else goes to onclick
  const pick = i => {
    const n = N[i];
    if (n?.group) {
      expanded.add(n.parent);
      f.hide();
      return f.el.set({ nodes: N0, links: E0 });
    }
    o.onclick?.(n || E[i - N.length]);
  };
  plot.addEventListener('click', e => {
    const t = e.target.closest('[data-i]');
    if (t && !dragged) pick(+t.dataset.i);
    dragged = false;
  });
  box.addEventListener('keydown', e => e.key === 'Enter' && e.target === box && f.cur != null && pick(f.cur));

  plot.addEventListener('pointerdown', e => {
    if (e.button || !world) return;
    const g = e.target.closest('.node'), i = g ? +g.dataset.i : -1;
    dragged = false;
    drag = i < 0 && k === 1 ? null : { i, x: e.clientX, y: e.clientY, t: [tx, ty], p: i < 0 ? null : pos.get(N[i].id), id: e.pointerId, moving: false };
  });
  plot.addEventListener('pointermove', e => {
    if (!drag) return;
    const dx = e.clientX - drag.x, dy = e.clientY - drag.y;
    if (!drag.moving) {
      if (Math.hypot(dx, dy) < 4) return;
      drag.moving = f.busy = dragged = true;
      plot.setPointerCapture(drag.id);
      box.classList.add('dragging');
    }
    if (drag.i < 0) {
      [tx, ty] = [drag.t[0] + dx, drag.t[1] + dy];
      return apply();
    }
    // a moved node is drawn again where it is, with its links; the rest stays as it was until it's dropped
    const i = drag.i, id = N[i].id, p = [_.clamp(drag.p[0] + dx / k / geo.w, 0, 1), _.clamp(drag.p[1] + dy / k / geo.h, 0, 1)];
    pos.set(id, p);
    moved.add(id);
    at[i] = [geo.x(p[0]), geo.y(p[1])];
    if (kd !== k) return;
    redraw(nodeEls, i, drawNode);
    for (const j of adj.get(id)) redraw(edgeEls, j, drawEdge);
    if (f.cur != null) f.show(f.cur);
  });
  const end = () => {
    const d = drag;
    drag = null;
    f.busy = false;
    box.classList.remove('dragging');
    if (!d?.moving) return;
    if (d.i >= 0) {
      geo = null; // the nodes' room changed
      f.draw();
      o.onmove?.(N[d.i], ...pos.get(N[d.i].id));
    } else if (k > 1) f.draw();
    const g = pending;
    pending = null;
    if (g) f.el.set(g);
  };
  plot.addEventListener('pointerup', end);
  plot.addEventListener('pointercancel', end);
  f.el.positions = () => Object.fromEntries(N0.filter(n => pos.has(n.id)).map(n => [n.id, pos.get(n.id)]));
  return f.el.set(graph);
}
