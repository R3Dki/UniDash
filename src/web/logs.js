// The audit log section of Settings, and the logs of one server source or one agent.
// app.js imports this file late, as it does users.js.
import { h, addStyle, api, attempt, modal, buttons, field } from '/static/app.js';
import { chart } from '/static/history.js';

addStyle(`
.lg-table { max-height: 20rem; overflow: auto; border: 1px solid var(--line); border-radius: 8px; }
.lg-table table { width: 100%; border-collapse: collapse; font-size: 0.85rem; }
.lg-table th, .lg-table td { padding: 0.25rem 0.6rem; text-align: left; vertical-align: top; border-bottom: 1px solid var(--line); }
.lg-table th { position: sticky; top: 0; background: var(--panel); font-weight: 600; }
.lg-table td:first-child { white-space: nowrap; }
.lg-table td:last-child { overflow-wrap: anywhere; }
.lg-table tr:last-child td { border-bottom: 0; }
.lg-table .bad { color: var(--bad); }
.lg-data { max-height: 14rem; overflow: auto; margin: 0; padding: 0.5rem; border: 1px solid var(--line); border-radius: 8px; font: 0.78rem/1.35 ui-monospace, monospace; white-space: pre-wrap; overflow-wrap: anywhere; }
.lg-journal { height: 18rem; }
`);

const when = t => new Date(t * 1000).toLocaleString();
const table = (heads, rows, empty) => h('div', { class: 'lg-table', role: 'region', 'aria-label': heads.join(', '), tabindex: 0 },
  h('table', {}, h('thead', {}, h('tr', {}, heads.map(t => h('th', { scope: 'col' }, t)))),
    h('tbody', {}, rows.length ? rows : h('tr', {}, h('td', { colspan: heads.length }, empty)))));
const who = e => e.via ? [e.user, e.user ? `through ${e.via}` : `${e.via} (full access)`].filter(Boolean).join(' ') : e.user || 'someone not logged in';

export async function auditSection(server) {
  const STEP = 200;
  let limit = STEP, seq = 0;
  // An organization's admin sees its entries, and no settings: those are the server's admins'.
  const [entries, users, set] = await Promise.all([api('/audit?limit=' + STEP), api('/users'), server ? api('/audit/settings').catch(() => null) : null]);
  const user = h('select', { onchange: () => { limit = STEP; load(); } },
    h('option', { value: '' }, 'Everyone'), users.map(u => h('option', { value: u.name }, u.name)));
  const box = h('div');
  const more = h('button', { onclick: () => { limit = Math.min(limit * 5, 5000); load(); } }, 'Show more');
  const show = list => {
    box.replaceChildren(table(['Time', 'Who', 'What', 'From'], list.map(e => h('tr', {},
      h('td', {}, when(e.t)), h('td', {}, who(e)),
      h('td', { class: e.ok ? '' : 'bad' }, e.what, !e.ok && e.error && `: ${e.error}`), h('td', {}, e.device || ''))), 'Nothing recorded yet.'));
    more.hidden = list.length < limit || limit >= 5000;
  };
  const load = async () => {
    const n = ++seq;
    const q = new URLSearchParams(user.value ? { user: user.value, limit } : { limit });
    const r = await attempt(() => api('/audit?' + q));
    if (r && n === seq) show(r);
  };
  show(entries);
  const hint = h('p', { class: 'hint' }, 'What each user did: logins, buttons pressed and settings changed. Restoring a backup never removes these entries.');
  if (!set) return h('section', {}, h('h3', {}, 'Audit'), hint, field('Show', user), box, h('div', {}, more));
  const keep = h('input', { type: 'number', min: 0, step: 1, value: Math.round(set.keep / 86400), required: true });
  const fwd = h('input', { value: set.forward, placeholder: 'udp://siem:514, tls://siem:6514 or https://siem/hook' });
  const auth = h('input', { type: 'password', autocomplete: 'off', placeholder: set.hasAuth ? 'unchanged' : 'none' });
  const settings = h('form', {
    'data-setting': 'audit', // a provisioning file may set it (app.js)
    onsubmit: e => {
      e.preventDefault();
      const body = { keep: keep.value * 86400, forward: fwd.value.trim() };
      if (auth.value) body.auth = auth.value;
      attempt(() => api('/audit/settings', { method: 'PUT', body }), 'Audit settings saved');
    },
  }, field('Keep in the log store (days)', keep, 'As the feed server/audit, which admins can search in Explore and alert on with query rules. 0 means until the log store is full.'),
  field('Send on to a SIEM', fwd, 'Each entry as RFC 5424 syslog over UDP, TCP or TLS, or as JSON to a webhook. Empty sends nothing.'),
  field('Webhook Authorization header', auth, 'Like Bearer … or Splunk …, if the webhook needs one.'),
  set.error && h('p', { class: 'warn' }, 'The last entry could not be sent: ' + set.error),
  buttons(h('button', { class: 'primary' }, 'Save audit settings')));
  return h('section', {}, h('h3', {}, 'Audit'), hint, field('Show', user), box, h('div', {}, more), settings);
}

const KINDS = { error: 'Error', ok: 'Working', off: 'Turned off', action: 'Button', change: 'Change', online: 'Online', offline: 'Offline' };

// logsDialog shows everything one server source ({ feed: 'server/<name>' }) or one agent ({ agent, modules })
// has done: errors and recoveries, what users did to it, when it came and went, its latest data and,
// for an agent with the logs module, its system log.
export async function logsDialog({ feed, agent, modules = [] }) {
  const activity = h('div', {}, 'Loading…'), data = h('div'), graph = h('div'), journal = h('div');
  const pick = agent && h('select', { onchange: () => load() },
    h('option', { value: '' }, 'The agent and all its modules'),
    modules.filter(m => m !== 'agent').map(m => h('option', { value: `${agent}/${m}` }, m)));
  const load = async () => {
    const id = pick ? pick.value : feed;
    const q = id ? 'feed=' + encodeURIComponent(id) : 'agent=' + encodeURIComponent(agent);
    const [lines, latest] = await Promise.all([api('/logs?limit=500&' + q), api('/feeds/' + (id || agent + '/agent')).catch(() => null)]);
    activity.replaceChildren(table(['Time', 'What', 'Details'], lines.map(l => h('tr', {},
      h('td', {}, when(l.t)), h('td', { class: l.kind === 'error' || l.kind === 'offline' ? 'bad' : '' }, KINDS[l.kind] || l.kind),
      h('td', {}, [l.feed && !id && l.feed.split('/')[1] + ': ', l.text, l.user && ` (${who(l)})`].filter(Boolean).join('')))), 'Nothing recorded yet.'));
    graph.replaceChildren(chart(id || agent + '/agent'));
    const msgs = latest?.data || [];
    data.replaceChildren(h('h4', {}, msgs.length > 1 ? `Last ${msgs.length} messages` : 'Latest message'),
      latest?.error ? h('p', { class: 'warn' }, latest.error) : '',
      h('pre', { class: 'lg-data' }, msgs.length ? msgs.map(m => JSON.stringify(m, null, 1)).join('\n') : 'No data yet.'));
  };
  if (agent && modules.includes('logs')) await showJournal(journal, `${agent}/logs`);
  const d = modal(`Logs: ${feed || agent}`, pick && field('Show', pick), h('h4', {}, 'Activity'), activity, graph, data, journal,
    buttons(h('button', { class: 'primary', onclick: () => d.close() }, 'Close')));
  attempt(load);
}

// showJournal fills box with the logs module's widget and the lines the feed keeps, so they can be
// filtered by service and text.
async function showJournal(box, id) {
  try {
    const { default: Logs } = await import('/modules/logs/widget.js');
    if (!customElements.get('w-logs')) customElements.define('w-logs', Logs);
    const r = await api('/feeds/' + id);
    const el = Object.assign(document.createElement('w-logs'), { feed: id, className: 'lg-journal' });
    box.replaceChildren(h('h4', {}, 'System log'), el);
    for (const m of r.data || []) el.push(m, id);
  } catch (e) {
    box.replaceChildren(h('h4', {}, 'System log'), h('p', { class: 'hint' }, `Not available: ${e.message}`));
  }
}
