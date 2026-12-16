// Settings → Cluster: the instances of a cluster (and draining one), how the ring is shared, who holds the leases and
// the floating address, and the cluster's settings. It shows only in cluster mode (unidash serve -peers …); see docs/cluster.md.
import { h, api, attempt, buttons, field } from '/static/app.js';
import { table } from '/static/ui.js';

const ago = t => {
  const s = Math.max(0, Math.round(Date.now() / 1000 - t));
  return s < 60 ? `${s} s ago` : s < 3600 ? `${Math.floor(s / 60)} min ago` : new Date(t * 1000).toLocaleString();
};
const STATES = { alive: 'good', suspect: 'warn', dead: 'bad', left: 'neutral' };
const MB = 1 << 20;

export async function clusterSection() {
  const c = await api('/cluster/status').catch(() => null); // 404 outside cluster mode
  if (!c) return '';
  const storage = h('select', {}, [['local', 'Local: each ingester keeps its own'], ['shared', 'Shared: object storage and PostgreSQL']]
    .map(([v, t]) => h('option', { value: v, selected: c.settings.storage === v }, t)));
  const replicas = h('input', { type: 'number', min: 1, max: 100, step: 1, required: true, value: c.settings.replicas });
  const folderMax = h('input', { type: 'number', min: 1, step: 1, required: true, value: Math.round(c.settings.folderMax / MB) });
  return h('section', {}, h('h3', {}, 'Cluster'),
    h('p', { class: 'hint' }, `The UniDash instances working together. This one is ${c.self}.`),
    c.oldSigners?.length > 0 && h('p', { class: 'warn' }, `${c.oldSigners.join(', ')} (or someone using that name) sent requests signed the old way, as UniDash before 2026.11.17 did. Versions from 2026.11.17 on and older ones refuse each other's requests: upgrade every instance.`),
    table([{ key: 'name', label: 'Instance' }, { key: 'addr', label: 'Address' }, { key: 'roles', label: 'Roles' },
      { key: 'state', label: 'State', type: 'badge', tones: STATES }, { key: 'heard', label: 'Last heard', format: ago },
      { key: 'version', label: 'Version' },
      { key: 'drain', label: '', format: (_, m) => m.state === 'alive' && h('button', {
        type: 'button',
        title: 'It stops taking requests, hands its work and the floating address over, and stops (docs/cluster.md, Draining)',
        onclick: () => confirm(`Drain ${m.id} and stop it? It stays stopped until it's started again.`) &&
          attempt(() => api(`/cluster/drain?name=${encodeURIComponent(m.id)}`, { method: 'POST' }), `Draining ${m.id}`),
      }, 'Drain') }],
    c.members.map(m => ({ ...m, id: m.name, name: m.self ? `${m.name} (this one)` : m.name, roles: m.roles.join(', ') }))),
    c.vip && h('h4', {}, 'Floating address'),
    c.vip && h('p', { class: 'hint' }, c.vip.holder
      ? `${c.vip.address} is on ${c.vip.holder} (${c.vip.on}) since ${new Date(c.vip.since * 1000).toLocaleString()}.`
      : `${c.vip.address} isn't on any instance right now.`,
    ` Standing for it, lowest name first: ${c.vip.standing?.join(', ') || 'none'}.`),
    c.vip?.error && h('p', { class: 'warn' }, `This instance's vip-helper: ${c.vip.error}`),
    h('h4', {}, 'Ring'),
    h('p', { class: 'hint' }, 'The part of the log streams each ingester is the first to keep.'),
    table([{ key: 'name', label: 'Ingester' }, { key: 'share', label: 'Share', unit: '%', digits: 1 }],
      c.ring.map(r => ({ name: r.name, share: r.share * 100 })), { empty: 'No ingester is up.' }),
    h('h4', {}, 'Leases'),
    h('p', { class: 'hint' }, 'Work that runs on one instance at a time: rules on the holder of the rules lease, compaction on the holder of the compact lease.'),
    c.leaseError ? h('p', { class: 'hint' }, 'The leases can\'t be read: ' + c.leaseError)
      : table([{ key: 'name', label: 'Lease' }, { key: 'holder', label: 'Holder' }, { key: 'until', label: 'Held until', format: t => new Date(t * 1000).toLocaleTimeString() }],
        c.leases, { empty: 'No leases yet.' }),
    h('form', {
      'data-setting': 'cluster',
      onsubmit: e => {
        e.preventDefault();
        attempt(() => api('/cluster/settings', { method: 'PUT', body: { storage: storage.value, replicas: +replicas.value, folderMax: Math.round(folderMax.value * MB) } }), 'Cluster settings saved');
      },
    },
    field('Storage', storage, 'Where logs and chart history are kept. Shared needs object storage, set up under Logs.'),
    field('Copies of each log stream', replicas, 'How many ingesters keep each log stream; at most as many as there are.'),
    field('Largest source folder copied (MB)', folderMax, "A server source's state folder goes with it to the instance it moves to, up to this size."),
    buttons(h('button', { class: 'primary' }, 'Save cluster settings'),
      h('button', {
        type: 'button',
        title: 'For when a copy of the database may have got out: every instance signs with the new key within a second',
        onclick: () => confirm('Make a new cluster key? Requests between instances fail for a moment.') &&
          attempt(() => api('/cluster/key', { method: 'POST' }), 'New cluster key made'),
      }, 'Make a new cluster key'))));
}
