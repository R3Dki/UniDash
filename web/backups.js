// Settings sections for backups and the availability log.
import { h, addStyle, api, attempt, toast, modal, buttons, field, cancel, bytes } from '/static/app.js';

addStyle(`
.bk-form [hidden] { display: none; }
.bk-amount { display: grid; grid-template-columns: 1fr 1fr; gap: 0.5rem; }
.bk-events { max-height: 18rem; overflow: auto; border: 1px solid var(--line); border-radius: 8px; }
.bk-events table { width: 100%; border-collapse: collapse; font-size: 0.85rem; }
.bk-events th, .bk-events td { padding: 0.25rem 0.6rem; text-align: left; white-space: nowrap; border-bottom: 1px solid var(--line); }
.bk-events th { position: sticky; top: 0; background: var(--panel); font-weight: 600; }
.bk-events td:last-child { white-space: normal; overflow-wrap: anywhere; }
.bk-events tr:last-child td { border-bottom: 0; }
`);

const when = t => new Date(t * 1000).toLocaleString();
const machine = who => who === 'server' ? 'This server' : who;
const REASONS = { auto: 'Scheduled', manual: 'Manual', 'before-restore': 'Before a restore' };

// amount is a number and a unit select under one label, shown in the largest unit that fits; secs() reads it back.
function amount(label, secs, units, min, hint) {
  const [, u] = units.findLast(([, s]) => secs % s === 0) || units[0];
  const num = h('input', { type: 'number', min, step: 'any', required: true, value: secs / u });
  const unit = h('select', { 'aria-label': label + ' (unit)' }, units.map(([name, s]) => h('option', { value: s, selected: s === u }, name)));
  const el = h('label', {}, h('span', {}, label), h('div', { class: 'bk-amount' }, num, unit), hint && h('small', {}, hint));
  el.secs = () => Math.round(num.value * unit.value);
  return el;
}

export async function backupsSection(fill) {
  const { settings: s, backups, next } = await api('/backups');
  const enabled = h('input', { type: 'checkbox', checked: s.enabled });
  const every = h('select', { onchange: () => sync() }, [['daily', 'Daily'], ['weekly', 'Weekly'], ['monthly', 'Monthly'], ['custom', 'Every…']]
    .map(([v, t]) => h('option', { value: v, selected: s.every === v }, t)));
  // min 1 of the smallest unit (minutes) keeps the interval at 60 seconds or more
  const interval = amount('Back up every', s.interval || 3600, [['minutes', 60], ['hours', 3600], ['days', 86400]], 1);
  const sync = () => {
    interval.hidden = every.value !== 'custom';
    for (const i of interval.querySelectorAll('input, select')) i.disabled = interval.hidden; // so hidden inputs skip validation
  };
  sync();
  const maxAge = amount('Delete backups older than', s.maxAge, [['days', 86400], ['weeks', 604800], ['months (30 days)', 2592000]], 0, '0 means never.');
  const limit = h('input', { type: 'number', min: 0, step: 1, required: true, value: s.limit });
  const nextLine = h('p', { class: 'hint' });
  const showNext = n => (nextLine.textContent = n ? 'Next scheduled backup: ' + when(n) : 'No backup is scheduled.');
  showNext(next);
  const now = h('button', {
    onclick: async () => {
      now.disabled = true;
      if (await attempt(() => api('/backups', { method: 'POST' }), 'Backup made') !== undefined) return fill();
      now.disabled = false;
    },
  }, 'Back up now');
  return h('section', {}, h('h3', {}, 'Backups'),
    h('p', { class: 'hint' }, 'Each backup holds the log history, the availability log and the settings (users, dashboards, sources, agents and the server\'s HTTPS key). They are stored on this server: copy the backups folder elsewhere to survive a broken disk.'),
    h('form', {
      class: 'bk-form', 'data-setting': 'backup',
      onsubmit: e => {
        e.preventDefault();
        const body = { enabled: enabled.checked, every: every.value, interval: interval.hidden ? 0 : interval.secs(), maxAge: maxAge.secs(), limit: +limit.value };
        attempt(async () => {
          await api('/backups/settings', { method: 'PUT', body });
          showNext((await api('/backups')).next);
        }, 'Backup settings saved');
      },
    },
    h('label', { class: 'check' }, enabled, 'Back up automatically'),
    field('Frequency', every),
    interval,
    maxAge,
    field('Keep at most this many backups', limit, '0 means no limit. When the limit is reached, a new backup replaces the oldest one.'),
    buttons(h('button', { class: 'primary' }, 'Save backup settings'))),
    nextLine,
    backups.length
      ? h('ul', { class: 'list' }, backups.map(b => h('li', {},
        h('span', {}, when(b.time), ' ', h('small', {}, `${REASONS[b.reason] || b.reason} · ${bytes(b.size)}`)),
        h('button', { 'aria-label': 'Restore the backup from ' + when(b.time), onclick: () => restoreDialog(b, fill) }, 'Restore'))))
      : h('p', { class: 'hint' }, 'No backups yet.'),
    h('div', {}, now));
}

function restoreDialog(b, fill) {
  const withSettings = h('input', { type: 'checkbox' });
  const ok = h('button', {
    class: 'primary',
    onclick: async () => {
      ok.disabled = true;
      const settings = withSettings.checked;
      const r = await attempt(() => api(`/backups/${encodeURIComponent(b.name)}/restore`, { method: 'POST', body: { settings } }));
      if (r === undefined) return (ok.disabled = false);
      if (!r?.restart) {
        toast('Backup restored');
        d.close();
        return fill();
      }
      d.replaceChildren(h('h2', {}, 'Restarting'), h('p', {}, 'Settings restored. The server is restarting to load them; this page reloads when it is back.'));
      await new Promise(ok => setTimeout(ok, 1500));
      for (let i = 0; i < 60; i++) { // wait up to a minute for the server to answer again
        if (await fetch('/api/me').then(r => r.ok, () => false)) break;
        await new Promise(ok => setTimeout(ok, 1000));
      }
      location.reload();
    },
  }, 'Restore');
  const d = modal('Restore a backup',
    h('p', {}, `The current log data (log history and the availability log) is replaced by the backup from ${when(b.time)}.`),
    b.settings
      ? [h('label', { class: 'check' }, withSettings, 'Also restore the settings'),
        h('p', { class: 'hint' }, 'Users, dashboards, sources, agents, rules and the rest go back to how they were then; devices signed in now stay signed in, if their user existed then. Agents added since stop connecting. The server restarts.')]
      : h('p', { class: 'hint' }, 'This backup has only log data: it was made before settings were backed up.'),
    h('p', { class: 'hint' }, 'A backup of the current data and settings is made first, so you can undo this by restoring that one. Dashboards that are open reload.'),
    buttons(cancel(() => d), ok));
}

export async function availabilitySection() {
  const STEP = 200, MAX = 5000;
  let limit = STEP, seq = 0;
  const { machines, events } = await api('/availability?limit=' + STEP);
  const who = h('select', { onchange: () => { limit = STEP; load(); } },
    h('option', { value: '' }, 'All machines'), machines.map(m => h('option', { value: m.who }, machine(m.who))));
  const rows = h('tbody');
  const more = h('button', { onclick: () => { limit = Math.min(limit * 5, MAX); load(); } }, 'Show more');
  const show = list => {
    rows.replaceChildren(...list.map(e => h('tr', {},
      h('td', {}, when(e.t)), h('td', {}, machine(e.who)), h('td', {}, e.up ? 'Online' : 'Offline'), h('td', {}, e.note))));
    if (!list.length) rows.append(h('tr', {}, h('td', { colspan: 4 }, 'No events yet.')));
    more.hidden = list.length < limit || limit >= MAX;
  };
  const load = async () => {
    const n = ++seq; // a slower earlier response must not overwrite a newer one
    const q = new URLSearchParams(who.value ? { who: who.value, limit } : { limit });
    const r = await attempt(() => api('/availability?' + q));
    if (r && n === seq) show(r.events);
  };
  show(events);
  return h('section', {}, h('h3', {}, 'Availability'),
    h('p', { class: 'hint' }, 'When this server and each agent were online, and when they stopped or were turned off.'),
    h('ul', { class: 'list' }, machines.map(m => h('li', {}, h('span', {},
      h('i', { class: 'dot' + (m.up ? ' on' : '') }), machine(m.who), ' ',
      h('small', {}, m.since ? `${m.up ? 'Online' : 'Offline'} since ${when(m.since)}` : 'never seen', m.note && ' · ' + m.note))))),
    field('Events for', who),
    h('div', { class: 'bk-events', role: 'region', 'aria-label': 'Availability events', tabindex: 0 },
      h('table', {},
        h('thead', {}, h('tr', {}, ['Time', 'Machine', 'State', 'Note'].map(t => h('th', { scope: 'col' }, t)))),
        rows)),
    h('div', {}, more));
}
