// Load ring's script elements (docs/modules.md, Custom elements). load-ring draws the 1, 5 and 15 minute load
// averages as rings, outside in, each full at one per core; reports draw its fallback, the bars in module.json.
const svg = (tag, attrs) => {
  const e = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
};
const tone = pct => pct >= 100 ? 'var(--bad)' : pct >= 70 ? 'var(--warn)' : 'var(--good)';

export default {
  'load-ring': {
    render(params) {
      const el = svg('svg', { viewBox: '0 0 120 120', role: 'img' });
      el.style.cssText = 'display:block;width:100%;max-height:140px';
      el.rings = [52, 40, 28].map(r => {
        el.append(svg('circle', { cx: 60, cy: 60, r, fill: 'none', stroke: 'var(--line)', 'stroke-width': 8 }));
        return el.appendChild(svg('circle', { cx: 60, cy: 60, r, fill: 'none', 'stroke-width': 8, 'stroke-linecap': 'round', pathLength: 100, transform: 'rotate(-90 60 60)' }));
      });
      el.label = el.appendChild(svg('text', { x: 60, y: 66, 'text-anchor': 'middle', 'font-size': 18, fill: 'var(--text)' }));
      this.update(el, params);
      return el;
    },
    update(el, { use, load }) {
      const pct = i => Math.max(0, Number(Array.isArray(use) ? use[i] : 0) || 0);
      el.rings.forEach((arc, i) => {
        arc.setAttribute('stroke-dasharray', `${Math.min(100, pct(i))} 100`);
        arc.setAttribute('stroke', tone(pct(i)));
      });
      el.label.textContent = Array.isArray(load) ? String(load[0]) : '—';
      el.setAttribute('aria-label', Array.isArray(load) ? `Load ${load.join(', ')}` : 'No load yet');
    },
  },
};
