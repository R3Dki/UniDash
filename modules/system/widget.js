import { h, addStyle } from '/static/app.js';

addStyle(`
w-system { display: grid; gap: 0.55rem; }
w-system .row { display: flex; justify-content: space-between; gap: 0.5rem; font-size: 0.9rem; }
w-system .row span:last-child { opacity: 0.75; font-variant-numeric: tabular-nums; }
w-system .meter { height: 0.35rem; margin-top: 0.2rem; border-radius: 1rem; background: rgb(255 255 255 / 0.12); overflow: hidden; }
w-system .meter i { display: block; height: 100%; background: var(--accent); border-radius: inherit; }
w-system .temps { display: flex; flex-wrap: wrap; gap: 0.2rem 0.9rem; font-size: 0.85rem; }
w-system .temps b { font-weight: 600; font-variant-numeric: tabular-nums; }
w-system .muted { opacity: 0.6; font-size: 0.8rem; }
`);

const gb = kb => (kb / 1048576).toFixed(1) + ' GB';

function uptime(s) {
  const d = Math.floor(s / 86400), hr = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
  return d ? `${d}d ${hr}h` : `${hr}h ${m}m`;
}

function meter(label, value, detail) {
  const v = Math.min(100, Math.max(0, value ?? 0));
  return h('div', {},
    h('div', { class: 'row' }, h('span', {}, label), h('span', {}, detail)),
    h('div', { class: 'meter', role: 'meter', 'aria-label': label, 'aria-valuenow': Math.round(v), 'aria-valuemin': 0, 'aria-valuemax': 100 },
      h('i', { style: `width: ${v}%` })));
}

export default class extends HTMLElement {
  push(d) {
    const temps = Object.entries(d.temps || {}).sort(([a], [b]) => a.localeCompare(b));
    this.replaceChildren(
      meter('CPU', d.cpu, `${Math.round(d.cpu)}% · load ${d.load?.[0] ?? '–'}`),
      meter('Memory', d.mem, `${gb(d.memUsed)} / ${gb(d.memTotal)}`),
      meter('Disk', d.disk, `${gb(d.diskUsed)} / ${gb(d.diskTotal)}`),
      temps.length && h('div', { class: 'temps' }, temps.map(([k, v]) => h('span', {}, k + ' ', h('b', {}, `${Math.round(v)}°C`)))),
      h('div', { class: 'row muted' }, h('span', {}, d.host), h('span', {}, 'up ' + uptime(d.uptime))));
  }
}
