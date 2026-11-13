// ui-3d.js: 3D charts, drawn on a canvas. ui.js passes them on, and this file imports ui.js back, so it only uses
// those imports inside functions, never while it loads.
import { h, format, expand, moreButton, _ } from './ui.js';

const HZ = 1; // the box's height; its floor is 2 × 2 at most
const D = 7; // how far the camera is from the middle: further is flatter
const VIEW = { yaw: -0.62, pitch: 0.52, zoom: 1 };
const LIGHT = [-0.45, 0.75, 0.5].map(v => v / Math.hypot(0.45, 0.75, 0.5)); // from the upper left: right, up, out
const RAMP = ['color-mix(in srgb, var(--accent) 22%, var(--panel))', 'var(--accent)', 'color-mix(in srgb, var(--accent) 45%, var(--text))'];

// rgba is a CSS color as [r, g, b, a], read back from one painted pixel, so any color the browser knows works.
let px;
function rgba(css) {
  px ||= Object.assign(document.createElement('canvas'), { width: 1, height: 1 }).getContext('2d', { willReadFrequently: true });
  px.clearRect(0, 0, 1, 1);
  px.fillStyle = '#000';
  px.fillStyle = css;
  px.fillRect(0, 0, 1, 1);
  const d = px.getImageData(0, 0, 1, 1).data;
  return [d[0], d[1], d[2], d[3] / 255];
}
const ink = (c, k = 1, a = 1) => `rgb(${c[0] * k} ${c[1] * k} ${c[2] * k} / ${c[3] * a})`;
const mix = (a, b, t) => a.map((v, i) => v + (b[i] - v) * t);
const range = (n, f) => Array.from({ length: n }, (_x, i) => f(i));
const extent = a => a.reduce(([l, g], v) => [Math.min(l, v), Math.max(g, v)], [Infinity, -Infinity]);
const sub = (a, b) => a.map((v, i) => v - b[i]);
const dot = (a, b) => a[0] * b[0] + a[1] * b[1] + a[2] * b[2];
const cross = (a, b) => [a[1] * b[2] - a[2] * b[1], a[2] * b[0] - a[0] * b[2], a[0] * b[1] - a[1] * b[0]];

// themed calls fn when the theme changes: the page's style on <html> (a preset) or the system's light or dark.
let watchers;
function themed(fn) {
  if (!watchers) {
    watchers = new Set();
    const all = () => watchers.forEach(f => f());
    new MutationObserver(all).observe(document.documentElement, { attributes: true, attributeFilter: ['style', 'class', 'data-theme'] });
    matchMedia('(prefers-color-scheme: dark)').addEventListener('change', all);
  }
  watchers.add(fn);
}

function inPoly(p, x, y) {
  let ins = false;
  for (let i = 0, j = p.length - 1; i < p.length; j = i++) {
    if ((p[i][1] > y) !== (p[j][1] > y) && x < (p[j][0] - p[i][0]) * (y - p[i][1]) / (p[j][1] - p[i][1]) + p[i][0]) ins = !ins;
  }
  return ins;
}

// boxFaces are a column's top and four sides, each with its outward normal and middle.
function boxFaces(x, y, hx, hy, z0, z1) {
  const X0 = x - hx, X1 = x + hx, Y0 = y - hy, Y1 = y + hy, zm = (z0 + z1) / 2;
  return [
    { n: [0, 0, 1], c: [x, y, z1], p: [[X0, Y0, z1], [X1, Y0, z1], [X1, Y1, z1], [X0, Y1, z1]] },
    { n: [0, -1, 0], c: [x, Y0, zm], p: [[X0, Y0, z0], [X1, Y0, z0], [X1, Y0, z1], [X0, Y0, z1]] },
    { n: [0, 1, 0], c: [x, Y1, zm], p: [[X0, Y1, z0], [X1, Y1, z0], [X1, Y1, z1], [X0, Y1, z1]] },
    { n: [-1, 0, 0], c: [X0, y, zm], p: [[X0, Y0, z0], [X0, Y1, z0], [X0, Y1, z1], [X0, Y0, z1]] },
    { n: [1, 0, 0], c: [X1, y, zm], p: [[X1, Y0, z0], [X1, Y1, z0], [X1, Y1, z1], [X1, Y0, z1]] },
  ];
}

// chart3d draws data in 3D: columns, a surface or points in a box with a floor grid and axes. Drag it to turn it,
// roll the mouse wheel or pinch to zoom, double click to put it back.
//   ui.chart3d([{ day: 'Mon', solar: 3.1, grid: 1.2 }, …], { x: 'day', unit: 'kWh' })
//   ui.chart3d((x, y) => Math.sin(x) * Math.cos(y), { type: 'surface', xRange: [-3, 3], yRange: [-3, 3] })
// Options:
//   type     bars (default), surface or scatter
//   bars     data is rows, like chart's: objects with an x value and a value for each series, which stand in a grid
//            of rows × series. Or a matrix (a list of lists of numbers), with x as the row labels
//   x        the rows' key for their label (or a matrix's row labels); xFormat(x) formats them
//   series   keys, or { key, label, tone }; default every number in the rows (a matrix: its column labels)
//   surface  data (or the z or fn option) is a list of rows of numbers (z[y][x]), or a function fn(x, y) sampled steps
//            times (default 30) over xRange and yRange (default -1 to 1; for a list, its indexes). colors are its [low, middle, high]
//            colors (default from the accent); wire: true draws it as a wireframe
//   scatter  data is points: { x, y, z, label, tone }
//   spin     turns slowly by itself, stopping while the pointer is on it (never with reduced motion)
//   detail   a button that opens a larger copy
//   min, max (of the values), unit, digits, height (px, default 240), label (what it shows, for screen readers and
//   the larger view), legend (false hides the series keys or the color scale)
// Hovering (or the arrow keys once focused) shows the nearest column, point or surface point; shift + arrows turn it,
// + and − zoom. set(data) redraws it.
export function chart3d(data, o = {}) {
  const type = o.type || 'bars', { clamp, ticks, tickText, paint, num } = _;
  const cv = h('canvas', { role: 'img' }), probe = h('i', { hidden: true });
  const tip = h('div', { class: 'ui-tip', hidden: true, 'aria-live': 'polite' });
  const box = h('div', { class: 'box', style: `height: ${o.height ?? 240}px`, tabIndex: 0 }, cv, tip, probe);
  const keys = h('div', { class: 'ui-legend', hidden: true }), el = h('div', { class: 'ui-chart3d' }, box, keys);
  const off = new Set(), pts = new Map(), ramp = o.colors || RAMP;
  let cam = { ...VIEW }, M = null, src, T = null, cur = null, hits = [];
  let queued = 0, raf = 0, last = 0, inside = false, focused = false, moved = 0, pinch = 0;
  const fv = v => format(v, { unit: o.unit ?? '', digits: o.digits });
  // C is a CSS color (var() and all) as rgba, resolved in this chart's place on the page, kept until the theme changes.
  const C = css => {
    if (!T.c[css]) {
      probe.style.color = '';
      probe.style.color = css;
      T.c[css] = rgba(getComputedStyle(probe).color);
    }
    return T.c[css];
  };
  const rampAt = t => {
    const n = ramp.length - 1, s = clamp(t, 0, 1) * n, i = Math.min(n - 1, Math.floor(s));
    return mix(C(ramp[i]), C(ramp[i + 1]), s - i);
  };

  // values gives the value axis: the range rounded to ticks, z(v) for a value's height, and the tick labels.
  const values = (vals, zero) => {
    let [lo, hi] = extent(zero ? [...vals, 0] : vals);
    lo = o.min ?? lo;
    hi = o.max ?? hi;
    if (!(hi > lo)) hi = lo + 1;
    const tk = ticks(lo, hi, 5, o.min != null, o.max != null), z = v => clamp((v - tk.lo) / (tk.hi - tk.lo), 0, 1) * HZ;
    return { lo: tk.lo, hi: tk.hi, z, zs: tk.out.map((v, i) => [tickText(v, tk.step, i === tk.out.length - 1 ? o.unit ?? '' : ''), z(v)]) };
  };
  // axis puts round values from a to b along -half…half of the floor, as [place, label].
  const axis = (a, b, half) => {
    const [lo, hi] = extent([a, b]);
    if (!(hi > lo)) return [];
    const t = ticks(lo, hi, 4, true, true);
    return t.out.map(v => [-half + 2 * half * (v - a) / (b - a), tickText(v, t.step, '')]);
  };
  const xText = v => o.xFormat ? o.xFormat(v) : v instanceof Date ? v.toLocaleDateString([], { month: 'short', day: 'numeric' })
    : typeof v === 'number' ? format(v) : String(v ?? '');

  function bars(list) {
    if (!list?.length) return null;
    const named = o.series?.map(s => typeof s === 'string' ? { key: s } : s);
    let rows, S;
    if (Array.isArray(list[0])) {
      S = range(Math.max(...list.map(r => r.length)), j => ({ ...named?.[j], label: String(named?.[j]?.label ?? named?.[j]?.key ?? j + 1) }));
      rows = list.map((r, i) => ({ label: Array.isArray(o.x) ? xText(o.x[i] ?? i + 1) : String(i + 1), v: S.map((_s, j) => num(r[j])) }));
    } else {
      S = (named || Object.keys(list[0] || {}).filter(k => k !== o.x && list.some(r => typeof r[k] === 'number')).map(key => ({ key })))
        .map(s => ({ ...s, label: String(s.label ?? s.key) }));
      rows = list.map((r, i) => ({ label: o.x != null ? xText(r[o.x]) : String(i + 1), v: S.map(s => num(r[s.key])) }));
    }
    const n = rows.length, m = S.length, vals = rows.flatMap(r => r.v).filter(Number.isFinite);
    if (!m || !vals.length) return null;
    S.forEach((s, j) => (s.paint = paint(s.tone, j, m)[0]));
    const ax = n >= m ? 1 : Math.max(0.35, n / m), ay = m >= n ? 1 : Math.max(0.35, m / n), cw = 2 * ax / n, ch = 2 * ay / m;
    return {
      kind: 'bars', n, m, rows, S, ax, ay, cw, ch, ...values(vals, true),
      xg: range(n + 1, i => -ax + i * cw), yg: range(m + 1, j => -ay + j * ch),
      xt: rows.map((r, i) => [-ax + (i + 0.5) * cw, r.label]), yt: S.map((s, j) => [-ay + (j + 0.5) * ch, s.label]),
    };
  }

  function surface(z) {
    let xr = o.xRange, yr = o.yRange, V;
    if (typeof z === 'function') {
      const k = Math.max(2, o.steps ?? 30);
      xr ||= [-1, 1];
      yr ||= [-1, 1];
      V = range(k + 1, j => range(k + 1, i => num(z(xr[0] + (xr[1] - xr[0]) * i / k, yr[0] + (yr[1] - yr[0]) * j / k))));
    } else V = (z || []).map(r => (r || []).map(num));
    const ny = V.length, nx = Math.max(0, ...V.map(r => r.length)), vals = V.flat().filter(Number.isFinite);
    if (nx < 2 || ny < 2 || !vals.length) return null;
    xr ||= [0, nx - 1];
    yr ||= [0, ny - 1];
    const va = values(vals), xt = axis(xr[0], xr[1], 1), yt = axis(yr[0], yr[1], 1);
    return {
      kind: 'surface', ax: 1, ay: 1, nx, ny, V, ...va, xt, yt,
      X: range(nx, i => -1 + 2 * i / (nx - 1)), Y: range(ny, j => -1 + 2 * j / (ny - 1)),
      xv: range(nx, i => xr[0] + (xr[1] - xr[0]) * i / (nx - 1)), yv: range(ny, j => yr[0] + (yr[1] - yr[0]) * j / (ny - 1)),
      Zw: V.map(r => range(nx, i => Number.isFinite(r[i]) ? va.z(r[i]) : NaN)),
      xg: [-1, ...xt.map(t => t[0]), 1], yg: [-1, ...yt.map(t => t[0]), 1],
    };
  }

  function scatter(list) {
    const P = (list || []).filter(p => p && [p.x, p.y, p.z].every(v => Number.isFinite(num(v))));
    if (!P.length) return null;
    const span = k => {
      let [lo, hi] = extent(P.map(p => +p[k]));
      if (!(hi > lo)) [lo, hi] = [lo - 1, hi + 1];
      return ticks(lo, hi, 4);
    };
    const tx = span('x'), ty = span('y'), lin = t => v => -1 + 2 * (v - t.lo) / (t.hi - t.lo), X = lin(tx), Y = lin(ty);
    const xt = tx.out.map(v => [X(v), tickText(v, tx.step, '')]), yt = ty.out.map(v => [Y(v), tickText(v, ty.step, '')]);
    return { kind: 'scatter', ax: 1, ay: 1, P, X, Y, ...values(P.map(p => +p.z)), xt, yt, xg: xt.map(t => t[0]), yg: yt.map(t => t[0]) };
  }

  const summary = () => {
    const name = o.label ?? 'Chart';
    if (!M) return name + ': no data yet';
    const span = `values from ${fv(M.lo)} to ${fv(M.hi)}`;
    if (M.kind === 'bars') return `${name}: 3D columns, ${M.n} rows by ${M.m} series (${M.S.map(s => s.label).join(', ')}), ${span}`;
    if (M.kind === 'surface') return `${name}: 3D surface of ${M.nx} by ${M.ny} points, ${span}`;
    return `${name}: ${M.P.length} points in 3D, ${span}`;
  };

  const legend = () => {
    keys.hidden = o.legend === false || !M || M.kind === 'scatter' || M.kind === 'bars' && M.m < 2;
    if (keys.hidden) return;
    const scale = h('i', { style: `background: linear-gradient(90deg, ${ramp.join(', ')})` });
    if (M.kind === 'surface') return keys.replaceChildren(h('span', { class: 'scale' }, fv(M.lo), scale, fv(M.hi)));
    keys.replaceChildren(...M.S.map((s, j) => h('button', {
      type: 'button', class: 'key', 'aria-pressed': String(!off.has(j)), style: `--c: ${s.paint}`,
      onclick: () => {
        off.has(j) ? off.delete(j) : off.add(j);
        legend();
        request();
      },
    }, h('i'), s.label)));
  };

  function draw() {
    queued = 0;
    const W = box.clientWidth, H = box.clientHeight, dpr = devicePixelRatio || 1;
    if (!W || !H) return;
    themed(retheme);
    if (cv.width !== Math.round(W * dpr) || cv.height !== Math.round(H * dpr)) [cv.width, cv.height] = [Math.round(W * dpr), Math.round(H * dpr)];
    const c = cv.getContext('2d');
    c.setTransform(dpr, 0, 0, dpr, 0, 0);
    c.clearRect(0, 0, W, H);
    T ||= { c: {}, font: getComputedStyle(el).fontFamily };
    c.font = `11px ${T.font}`;
    hits = [];
    if (!M) {
      c.fillStyle = ink(C('var(--muted)'));
      c.textAlign = 'center';
      c.font = `13px ${T.font}`;
      c.fillText('No data yet', W / 2, H / 2);
      tip.hidden = true;
      return;
    }

    const { ax, ay } = M, ca = Math.cos(cam.yaw), sa = Math.sin(cam.yaw), ce = Math.cos(cam.pitch), se = Math.sin(cam.pitch);
    const R = Math.hypot(ax, ay, HZ / 2);
    // the scale fits the box at this tilt whichever way it's turned, so spinning doesn't make it breathe
    let ex = 0, ey = 0;
    for (let a = 0; a < 2 * Math.PI; a += Math.PI / 8) {
      const c2 = Math.cos(a), s2 = Math.sin(a);
      for (const [x, y, z] of [[ax, ay, 0], [ax, -ay, 0], [-ax, ay, 0], [-ax, -ay, 0], [ax, ay, HZ], [ax, -ay, HZ], [-ax, ay, HZ], [-ax, -ay, HZ]]) {
        const xr = x * c2 - y * s2, yr = x * s2 + y * c2, zz = z - HZ / 2, k = D / (D + yr * ce - zz * se);
        ex = Math.max(ex, Math.abs(xr * k));
        ey = Math.max(ey, Math.abs((yr * se + zz * ce) * k));
      }
    }
    const s0 = Math.max(4, Math.min((W / 2 - 40) / ex, (H / 2 - 16) / ey) * cam.zoom);
    const P = (x, y, z) => {
      const xr = x * ca - y * sa, yr = x * sa + y * ca, zz = z - HZ / 2, depth = yr * ce - zz * se, k = D / (D + depth) * s0;
      return [W / 2 + xr * k, H / 2 - (yr * se + zz * ce) * k, depth];
    };
    const eye = [-D * ce * sa, -D * ce * ca, HZ / 2 + D * se];
    const shade = n => {
      const xr = n[0] * ca - n[1] * sa, yr = n[0] * sa + n[1] * ca;
      return 0.62 + 0.38 * Math.max(0, xr * LIGHT[0] + (yr * se + n[2] * ce) * LIGHT[1] - (yr * ce - n[2] * se) * LIGHT[2]);
    };
    const path = q => {
      c.beginPath();
      q.forEach((p, i) => i ? c.lineTo(p[0], p[1]) : c.moveTo(p[0], p[1]));
      c.closePath();
    };
    const line = (a, b) => {
      c.beginPath();
      c.moveTo(a[0], a[1]);
      c.lineTo(b[0], b[1]);
      c.stroke();
    };

    // the floor grid, and the two walls behind the data with a line at each value tick
    const fx = eye[0] < 0 ? ax : -ax, fy = eye[1] < 0 ? ay : -ay;
    c.lineWidth = 1;
    c.strokeStyle = ink(C('var(--line)'));
    for (const x of M.xg) line(P(x, -ay, 0), P(x, ay, 0));
    for (const y of M.yg) line(P(-ax, y, 0), P(ax, y, 0));
    for (const [, z] of M.zs) {
      line(P(-ax, fy, z), P(ax, fy, z));
      line(P(fx, -ay, z), P(fx, ay, z));
    }
    for (const [x, y] of [[fx, fy], [-fx, fy], [fx, -fy]]) line(P(x, y, 0), P(x, y, HZ));
    c.strokeStyle = ink(C('color-mix(in srgb, var(--text) 22%, transparent)'));
    path([P(-ax, -ay, 0), P(ax, -ay, 0), P(ax, ay, 0), P(-ax, ay, 0)]);
    c.stroke();

    // the data, farthest first (painter's algorithm); hits keeps what was drawn where, for hovering
    if (M.kind === 'bars') {
      const list = [], base = M.z(clamp(0, M.lo, M.hi)), hx = M.cw * 0.31, hy = M.ch * 0.31;
      M.rows.forEach((r, i) => r.v.forEach((v, j) => {
        if (!Number.isFinite(v) || off.has(j)) return;
        const x = -ax + (i + 0.5) * M.cw, y = -ay + (j + 0.5) * M.ch;
        list.push({ i, j, x, y, v, d: (x - eye[0]) ** 2 + (y - eye[1]) ** 2 });
      }));
      list.sort((a, b) => b.d - a.d);
      for (const b of list) {
        let [za, zb] = [base, M.z(b.v)].sort((p, q) => p - q);
        zb = Math.max(zb, za + 0.004); // a zero still shows as a sliver
        const color = C(M.S[b.j].paint), polys = [];
        for (const f of boxFaces(b.x, b.y, hx, hy, za, zb)) {
          if (dot(f.n, sub(eye, f.c)) <= 0) continue; // facing away
          const q = f.p.map(p => P(...p)), k = shade(f.n);
          path(q);
          c.fillStyle = ink(color, k);
          c.fill();
          c.strokeStyle = ink(color, k * 0.92);
          c.lineWidth = 0.6;
          c.stroke();
          polys.push(q);
        }
        hits.push({ key: [b.i, b.j], polys, top: P(b.x, b.y, zb) });
      }
    } else if (M.kind === 'surface') {
      const { X, Y, Zw, V, nx, ny } = M, quads = [];
      for (let j = 0; j < ny - 1; j++) for (let i = 0; i < nx - 1; i++) {
        const zs = [Zw[j][i], Zw[j][i + 1], Zw[j + 1][i + 1], Zw[j + 1][i]];
        if (zs.every(Number.isFinite)) quads.push({ i, j, zs, d: ((X[i] + X[i + 1]) / 2 - eye[0]) ** 2 + ((Y[j] + Y[j + 1]) / 2 - eye[1]) ** 2 });
      }
      quads.sort((a, b) => b.d - a.d);
      c.lineWidth = o.wire ? 1 : 0.5;
      for (const { i, j, zs } of quads) {
        const w = [[X[i], Y[j], zs[0]], [X[i + 1], Y[j], zs[1]], [X[i + 1], Y[j + 1], zs[2]], [X[i], Y[j + 1], zs[3]]], q = w.map(p => P(...p));
        const color = rampAt(((V[j][i] + V[j][i + 1] + V[j + 1][i + 1] + V[j + 1][i]) / 4 - M.lo) / (M.hi - M.lo));
        path(q);
        if (o.wire) c.strokeStyle = ink(color);
        else {
          const n = cross(sub(w[2], w[0]), sub(w[3], w[1])), len = Math.hypot(...n), k = 0.8 + 0.2 * (shade(n.map(v => v / len)) - 0.62) / 0.38;
          c.fillStyle = ink(color, k);
          c.fill();
          c.strokeStyle = ink(color, k * 0.88);
        }
        c.stroke();
        hits.push({ key: [i, j], polys: [q] });
      }
    } else {
      const list = M.P.map((p, k) => ({ k, p, s: P(M.X(+p.x), M.Y(+p.y), M.z(+p.z)) })).sort((a, b) => b.s[2] - a.s[2]);
      c.lineWidth = 1;
      c.strokeStyle = ink(C('var(--panel)'));
      for (const { k, p, s } of list) {
        const r = 4.5 * D / (D + s[2]);
        c.beginPath();
        c.arc(s[0], s[1], r, 0, 2 * Math.PI);
        c.fillStyle = ink(C(paint(p.tone, 0, 1)[0]), 1, 0.55 + 0.45 * clamp(0.5 - s[2] / (2 * R), 0, 1)); // farther is fainter
        c.fill();
        c.stroke();
        hits.push({ key: k, at: s });
      }
    }

    // labels: values up the side edge at the left of the screen, rows and series (or x and y) along the front edges
    c.fillStyle = ink(C('var(--muted)'));
    c.textBaseline = 'middle';
    const taken = [];
    const label = (t, x, y, align) => { // skipped where it would cover a label already written
      const w = c.measureText(t).width, l = align === 'right' ? x - w : align === 'center' ? x - w / 2 : x;
      if (taken.some(b => l < b[0] + b[2] + 4 && b[0] < l + w + 4 && Math.abs(b[1] - y) < 13)) return;
      taken.push([l, y, w]);
      c.textAlign = align;
      c.fillText(t, x, y);
    };
    const [lx, ly] = P(-fx, fy, 0)[0] < P(fx, -fy, 0)[0] ? [-fx, fy] : [fx, -fy];
    for (const [t, z] of M.zs) {
      const p = P(lx, ly, z);
      label(t, p[0] - 7, p[1], 'right');
    }
    const along = (list, at, out) => { // at(place) is the world point on the edge; out its outward step
      if (!list.length) return;
      const S = list.map(([p, t]) => [P(...at(p)), P(...sub(at(p), out)), t]);
      const d = S.length > 1 ? sub(S[1][0], S[0][0]) : [1, 0], gap = Math.hypot(d[0], d[1]) || 1;
      const w = Math.max(...list.map(([, t]) => c.measureText(t).width));
      const step = Math.max(1, Math.ceil(((w + 10) * Math.abs(d[0]) + 16 * Math.abs(d[1])) / gap / gap));
      for (let i = 0; i < S.length; i += step) {
        const [e, q, t] = S[i], v = sub(e, q), len = Math.hypot(v[0], v[1]) || 1;
        label(t, e[0] + v[0] / len * 4, e[1] + v[1] / len * 7, Math.abs(v[0]) > 2 * Math.abs(v[1]) ? (v[0] > 0 ? 'left' : 'right') : 'center');
      }
    };
    const ox = -Math.sign(fx) * 0.1, oy = -Math.sign(fy) * 0.1;
    along(M.xt, x => [x, -fy + oy, 0], [0, oy / 2, 0]);
    along(M.yt, y => [-fx + ox, y, 0], [ox / 2, 0, 0]);

    // the hovered column, point or surface point, and its readout
    const m = cur != null && mark(c, P, path, line);
    if (!m) return void (tip.hidden = true);
    tip.replaceChildren(...[m.title && h('small', {}, m.title),
      ...m.lines.map(([color, v, l]) => h('div', { style: `--c: ${color}` }, h('i'), h('b', {}, v), l && h('span', {}, l)))].filter(Boolean));
    tip.hidden = false;
    const w = tip.offsetWidth, th = tip.offsetHeight;
    tip.style.left = Math.max(0, m.x + 14 + w > W ? m.x - 14 - w : m.x + 14) + 'px';
    tip.style.top = clamp(m.y - th / 2, 0, Math.max(0, H - th)) + 'px';
  }

  function mark(c, P, path, line) {
    c.strokeStyle = ink(C('var(--text)'));
    c.lineWidth = 1.5;
    if (M.kind === 'bars') {
      const t = hits.find(t => t.key[0] === cur[0] && t.key[1] === cur[1]);
      if (!t) return null;
      t.polys.forEach(q => (path(q), c.stroke()));
      const s = M.S[cur[1]], r = M.rows[cur[0]];
      return { x: t.top[0], y: t.top[1], title: r.label, lines: [[s.paint, fv(r.v[cur[1]]), s.label]] };
    }
    let s, base, color, title, value, more;
    if (M.kind === 'scatter') {
      const p = M.P[cur];
      if (!p) return null;
      s = P(M.X(+p.x), M.Y(+p.y), M.z(+p.z));
      base = P(M.X(+p.x), M.Y(+p.y), 0);
      color = paint(p.tone, 0, 1)[0];
      [title, value, more] = [p.label, fv(+p.z), `x ${format(+p.x)} · y ${format(+p.y)}`];
    } else {
      const [i, j] = cur, v = M.V[j]?.[i];
      if (!Number.isFinite(v)) return null;
      s = P(M.X[i], M.Y[j], M.Zw[j][i]);
      base = P(M.X[i], M.Y[j], 0);
      color = ink(rampAt((v - M.lo) / (M.hi - M.lo)));
      [title, value] = [`x ${format(M.xv[i])} · y ${format(M.yv[j])}`, fv(v)];
    }
    c.setLineDash([3, 3]);
    c.lineWidth = 1;
    line(s, base);
    c.setLineDash([]);
    c.lineWidth = 2;
    c.beginPath();
    c.arc(s[0], s[1], 6, 0, 2 * Math.PI);
    c.stroke();
    return { x: s[0], y: s[1], title, lines: [[color, value, more]] };
  }

  const request = () => (queued ||= requestAnimationFrame(draw));
  const retheme = () => el.isConnected ? (T = null, request()) : watchers.delete(retheme);
  const hide = () => {
    if (cur == null) return;
    cur = null;
    request();
  };

  // spinning, paused while the pointer is on it, it's being turned or it has keyboard focus
  const spinning = () => o.spin && !inside && !pts.size && !focused && !_.still() && el.isConnected;
  const loop = t => {
    raf = 0;
    if (!spinning()) return;
    if (last) cam.yaw += Math.min(t - last, 100) * 0.00022;
    last = t;
    draw();
    raf = requestAnimationFrame(loop);
  };
  const kick = () => {
    if (raf || !spinning()) return;
    last = 0;
    raf = requestAnimationFrame(loop);
  };
  new ResizeObserver(() => (request(), kick())).observe(box);

  // pick is what's under the pointer: the front-most column or surface cell (its nearest point), or the nearest point.
  const pick = (mx, my) => {
    if (!M) return null;
    const d2 = p => (p[0] - mx) ** 2 + (p[1] - my) ** 2;
    if (M.kind === 'scatter') {
      let best = null, d = 24 ** 2;
      for (const t of hits) if (d2(t.at) <= d) [best, d] = [t.key, d2(t.at)]; // later is nearer the front
      return best;
    }
    for (let k = hits.length - 1; k >= 0; k--) {
      const t = hits[k];
      if (!t.polys.some(q => inPoly(q, mx, my))) continue;
      if (M.kind === 'bars') return t.key;
      const q = t.polys[0], n = q.reduce((b, p, i) => d2(p) < d2(q[b]) ? i : b, 0);
      return [t.key[0] + (n === 1 || n === 2 ? 1 : 0), t.key[1] + (n >= 2 ? 1 : 0)];
    }
    if (M.kind !== 'bars') return null;
    const near = hits.filter(t => d2(t.top) < 30 ** 2).sort((a, b) => d2(a.top) - d2(b.top))[0];
    return near ? near.key : null;
  };
  const at = e => {
    const b = cv.getBoundingClientRect();
    return pick(e.clientX - b.left, e.clientY - b.top);
  };
  const turn = (dx, dy) => {
    cam.yaw -= dx;
    cam.pitch = clamp(cam.pitch + dy, 0.06, 1.5);
  };
  const zoom = k => (cam.zoom = clamp(cam.zoom * k, 0.5, 4));

  cv.addEventListener('pointerdown', e => {
    pts.set(e.pointerId, [e.clientX, e.clientY]);
    cv.setPointerCapture(e.pointerId);
    moved = pinch = 0;
  });
  cv.addEventListener('pointermove', e => {
    const p = pts.get(e.pointerId);
    if (!p) {
      if (e.pointerType === 'mouse') cur = at(e), request();
      return;
    }
    const dx = e.clientX - p[0], dy = e.clientY - p[1];
    pts.set(e.pointerId, [e.clientX, e.clientY]);
    moved += Math.abs(dx) + Math.abs(dy);
    if (pts.size === 2) {
      const [a, b] = [...pts.values()], d = Math.hypot(a[0] - b[0], a[1] - b[1]);
      if (pinch) zoom(d / pinch);
      pinch = d;
    } else turn(dx * 0.009, dy * 0.006);
    if (moved > 4) {
      cv.classList.add('drag');
      cur = null;
    }
    request();
  });
  const up = e => {
    if (!pts.delete(e.pointerId) || pts.size) return;
    if (moved <= 4) cur = at(e); // a click or a tap shows what's there
    cv.classList.remove('drag');
    request();
    kick();
  };
  cv.addEventListener('pointerup', up);
  cv.addEventListener('pointercancel', up);
  cv.addEventListener('pointerenter', () => (inside = true));
  cv.addEventListener('pointerleave', e => {
    inside = false;
    if (e.pointerType === 'mouse' && !pts.size) hide();
    kick();
  });
  cv.addEventListener('dblclick', () => {
    cam = { ...VIEW };
    request();
  });
  _.wheelSteps(box, d => (zoom(d > 0 ? 1.15 : 1 / 1.15), request()));

  // the keyboard: arrows step through the columns (rows and series), points or surface points
  const step = (c, k) => {
    if (M.kind === 'scatter') return _.stepKey(c, k, M.P.length);
    const [n, m] = M.kind === 'bars' ? [M.n, M.m] : [M.nx, M.ny], [i, j] = c || [0, 0];
    const d = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, 1], ArrowDown: [0, -1] }[k];
    return d ? [clamp(i + d[0], 0, n - 1), clamp(j + d[1], 0, m - 1)] : k === 'Home' ? [0, j] : k === 'End' ? [n - 1, j] : undefined;
  };
  box.addEventListener('keydown', e => {
    if (!M) return;
    const t = e.shiftKey && { ArrowLeft: [-0.15, 0], ArrowRight: [0.15, 0], ArrowUp: [0, -0.1], ArrowDown: [0, 0.1] }[e.key];
    if (t) turn(...t);
    else if (e.key === '+' || e.key === '=') zoom(1.15);
    else if (e.key === '-') zoom(1 / 1.15);
    else {
      const c = step(cur, e.key);
      if (c == null) return void (e.key === 'Escape' && hide());
      cur = c;
    }
    e.preventDefault();
    request();
  });
  box.addEventListener('focus', () => {
    focused = box.matches(':focus-visible');
    if (focused && M && cur == null) cur = M.kind === 'scatter' ? 0 : [0, 0];
    request();
  });
  box.addEventListener('blur', () => {
    focused = false;
    hide();
    kick();
  });

  if (o.detail) {
    const big = () => chart3d(src, { ...o, detail: false, height: Math.round(clamp(innerHeight * 0.62, 260, 680)) });
    box.append(moreButton(() => expand(o.label ?? 'Chart', big())));
  }

  el.set = d => {
    src = d;
    M = d == null ? null : type === 'surface' ? surface(d) : type === 'scatter' ? scatter(d) : bars(d);
    legend();
    cv.setAttribute('aria-label', summary());
    request();
    return el;
  };
  return el.set(data ?? o.z ?? o.fn);
}
