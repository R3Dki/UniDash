// Settings sections for organizations (orgs.go): server admins turn them on, make, rename and delete them and set
// their limits; an organization's admins manage its members and see its usage. Also each user's limits (quota.go),
// which users.js opens. app.js imports this file late, as it does users.js.
import { h, api, attempt, modal, buttons, field, cancel, bytes, provLocked, provBadge } from '/static/app.js';
import { permissionFields, picker } from '/static/users.js';

const badge = text => h('span', { class: 'badge' }, text);
const count = (n = 0, what) => `${n} ${what}${n === 1 ? '' : 's'}`;
const check = (text, checked, onchange) => h('label', { class: 'check' }, h('input', { type: 'checkbox', checked, onchange }), text);

// LIMITS: each limit's key, label, unit and whether users have it too.
const LIMITS = [
  ['linesPerSec', 'Log lines a second', 'n', true],
  ['bytesPerSec', 'Log bytes a second', 'kb', true],
  ['spansPerSec', 'Spans a second', 'n', true],
  ['profileBytesPerSec', 'Profile bytes a second', 'kb', true],
  ['streams', 'Log streams', 'n'],
  ['storedBytes', 'Stored log bytes', 'bytes'],
  ['retention', 'Longest retention', 'days'],
  ['queries', 'Queries at once', 'n', true],
  ['queriesPerMin', 'Queries a minute', 'n', true],
  ['queryRange', 'Longest query range', 'days', true],
  ['dashboards', 'Dashboards', 'n', true],
  ['users', 'Users', 'n'],
  ['agents', 'Agents', 'n'],
  ['alertRules', 'Alert rules', 'n'],
  ['assistantTokens', 'Assistant tokens a day', 'n', true],
];
const scale = unit => ({ bytes: 1 << 20, kb: 1024, days: 86400 })[unit] || 1;
const unitName = unit => ({ bytes: ' (MB)', kb: ' (KB)', days: ' (days)' })[unit] || '';
const amount = (key, unit, v) => (unit === 'bytes' || unit === 'kb' ? bytes(Math.round(v)) : String(Math.round(v * 10) / 10)) + (key.endsWith('PerSec') ? ' a second' : '');

// limitsFields are the inputs for limits, each with its usage; read() returns them for the API.
function limitsFields(lim = {}, use = {}, forUser) {
  const rows = LIMITS.filter(l => !forUser || l[3]).map(([key, label, unit]) => {
    const input = h('input', { type: 'number', min: 0, step: 'any', value: lim[key] ? +(lim[key] / scale(unit)).toFixed(3) : '', placeholder: 'No limit' });
    return { key, unit, input, el: field(label + unitName(unit), input, use[key] !== undefined && 'Uses ' + amount(key, unit, use[key])) };
  });
  return { els: rows.map(r => r.el), read: () => Object.fromEntries(rows.map(r => [r.key, Math.round((+r.input.value || 0) * scale(r.unit))])) };
}

// usageList shows limits next to what's used, read-only.
const usageList = (lim, use) => h('ul', { class: 'list' }, LIMITS.filter(([key]) => lim[key] || use[key] !== undefined).map(([key, label, unit]) =>
  h('li', {}, h('span', {}, label, ' ', h('small', {}, [use[key] !== undefined && 'uses ' + amount(key, unit, use[key]),
    lim[key] ? 'limit ' + (unit === 'days' ? amount(key, 'n', lim[key] / 86400) + ' days' : amount(key, unit, lim[key])) : 'no limit'].filter(Boolean).join(' · '))))));

export async function orgsSection(fill) {
  const [{ on, orgs, modules = [] }, prov, mods] = await Promise.all([api('/orgs'), api('/provisioning').catch(() => ({})), // provisioning files (provision_server.go)
    api('/modules').catch(() => ({}))]);
  const pOrgs = prov.orgs || {}, pOn = prov.settings?.orgsOn, pMods = prov.settings?.orgModules;
  // Organizations' server sources run only these modules (orgs.go sourceOff).
  const allowed = picker('Modules organizations may use for server sources', 'Server sources run on this server as its own user, with ' +
    'the settings an organization’s admin chooses: allow only modules that can’t read this server’s files or reach what they shouldn’t. ' +
    'The main organization’s sources aren’t limited.', Object.keys(mods).sort(), modules);
  const modForm = on && h('form', {
    onsubmit: async e => {
      e.preventDefault();
      if (await attempt(() => api('/orgs/modules', { method: 'PUT', body: { modules: allowed.read() } }), 'Saved') !== undefined) fill();
    },
  }, provBadge(pMods), allowed.el, buttons(h('button', { class: 'primary', disabled: provLocked(pMods) }, 'Save modules')));
  const toggle = h('input', {
    type: 'checkbox', checked: on, disabled: on && orgs.length > 1 || provLocked(pOn),
    onchange: async () => {
      if (await attempt(() => api('/orgs/settings', { method: 'PUT', body: { on: toggle.checked } })) === undefined) toggle.checked = !toggle.checked;
      else location.reload(); // the menu and the settings change with them
    },
  });
  const name = h('input', { required: true, maxlength: 100, placeholder: 'Another team' });
  const remove = async o => {
    const c = o.counts, what = Object.entries(c).filter(([k, n]) => n && k !== 'members').map(([k, n]) => `${n} ${k}`).join(', ');
    if (!confirm(`Delete the organization ${o.name} for good? Everything in it goes: ${what || 'nothing in it yet'}, with its log lines, ` +
      `versions, snapshots and annotations. Its ${c.members || 0} members stay users. This can't be undone.`)) return;
    if (await attempt(() => api('/orgs/' + o.id, { method: 'DELETE' }), 'Organization deleted') !== undefined) fill();
  };
  return h('section', {}, h('h3', {}, 'Organizations'),
    h('p', { class: 'hint' }, 'Separate teams or customers on one server. Each organization has its own dashboards, sources, agents, groups, tokens and logs, and its own members; a user can be in several and switches in the menu.'),
    h('label', { class: 'check' }, toggle, 'Turn on organizations', provBadge(pOn)),
    on && orgs.length > 1 && h('p', { class: 'hint' }, 'To turn them off, delete the other organizations first.'),
    h('p', { class: 'hint' }, 'Limits apply with organizations off too, as organization 1’s.'), modForm,
    h('ul', { class: 'list' }, orgs.map(o => h('li', {},
      h('span', {}, o.name, ' ', h('small', {}, [`#${o.id}`, ...['member', 'dashboard', 'agent', 'source'].map(k => count(o.counts[k + 's'], k))].join(' · ')),
        provBadge(pOrgs[o.id])),
      h('button', { onclick: () => orgDialog(o, fill), disabled: provLocked(pOrgs[o.id]) }, 'Edit'),
      o.id !== 1 && h('button', { onclick: () => remove(o), disabled: provLocked(pOrgs[o.id]) }, 'Delete')))),
    on && h('form', {
      onsubmit: async e => {
        e.preventDefault();
        if (await attempt(() => api('/orgs', { method: 'POST', body: { name: name.value.trim() } }), 'Organization added') !== undefined) fill();
      },
    }, field('New organization', name), buttons(h('button', { class: 'primary' }, 'Add organization'))));
}

// orgDialog renames an organization and sets its limits, each shown with its usage.
function orgDialog(o, fill) {
  const name = h('input', { value: o.name, required: true, maxlength: 100 });
  const lim = limitsFields(o.limits, o.usage);
  const req = h('select', {}, [['', 'Nobody'], ['admins', 'Its administrators'], ['all', 'Everyone in it']].map(([v, t]) => h('option', { value: v, selected: (o.require2fa || '') === v }, t)));
  const d = modal(`Edit ${o.name}`, h('form', {
    onsubmit: async e => {
      e.preventDefault();
      if (await attempt(() => api('/orgs/' + o.id, { method: 'PUT', body: { name: name.value.trim(), limits: lim.read(), require2fa: req.value } }), 'Saved') === undefined) return;
      d.close();
      fill();
    },
  }, field('Name', name, 'Not a number: Grafana can name it in the X-Scope-OrgID header.'),
  h('fieldset', {}, h('legend', {}, 'Limits'), h('p', { class: 'hint' }, 'Empty or 0 is no limit. Lines over the rate wait, pushes get “too many requests”, and things over a count aren’t made.'), lim.els),
  field('Must use two-factor login', req, 'For those who log in with a password; they set it up at their next login. Single sign-on leaves it to the provider.'),
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
}

// usageSection shows an organization's admins its limits and what it uses.
export async function usageSection() {
  const o = await api('/org');
  return h('section', {}, h('h3', {}, `Limits of ${o.name}`),
    h('p', { class: 'hint' }, 'Set by the server’s administrators.'), usageList(o.limits, o.usage));
}

export async function membersSection(fill) {
  const [org, list, users, groups, perms, boards, invites, who] = await Promise.all([api('/org'), api('/org/members'), api('/users'), api('/groups'),
    api('/permissions'), api('/dashboards'), api('/org/invites').catch(() => []), api('/me')]);
  const mods = perms.modules || {};
  const summary = m => ['modules', 'actions'].map(k => (m[k] || []).includes('*') ? `all ${k}` : `${(m[k] || []).length} ${k}`).join(' · ');
  const remove = async m => {
    if (confirm(`Take ${m.name} out of ${org.name}? They stay a user; their tokens here stop working.`) &&
      await attempt(() => api('/org/members/' + encodeURIComponent(m.name), { method: 'DELETE' })) !== undefined) fill();
  };
  const others = users.filter(u => !list.some(m => m.name === u.name)); // to suggest: users not in it yet
  const dialog = (m, invite) => memberDialog(m, org, mods, boards, groups, others, fill, invite);
  const takeBack = async x => {
    if (await attempt(() => api('/org/invites/' + encodeURIComponent(x.user), { method: 'DELETE' })) !== undefined) fill();
  };
  return h('section', {}, h('h3', {}, `Members of ${org.name}`),
    h('p', { class: 'hint' }, 'Who may use this organization, and what each may see and do in it. Administrators of the server are administrators here too.'),
    h('ul', { class: 'list' }, list.map(m => h('li', {},
      h('span', {}, m.name, m.serverAdmin ? badge('Server admin') : m.admin ? badge('Admin')
        : [m.edit && badge('Creates dashboards'), ' ', h('small', {}, summary(m) + (m.groups?.length ? ' · ' + m.groups.join(', ') : ''))], provBadge(m)),
      h('button', { onclick: () => dialog(m), disabled: provLocked(m) }, 'Edit'),
      m.modules && h('button', { onclick: () => remove(m), disabled: provLocked(m) }, 'Remove')))),
    invites.length > 0 && [h('h4', {}, 'Invited'), h('ul', { class: 'list' }, invites.map(x => h('li', {},
      h('span', {}, x.user, x.admin && badge('Admin'), ' ', h('small', {}, `by ${x.by}, ${new Date(x.created * 1000).toLocaleDateString()}`)),
      h('button', { onclick: () => takeBack(x) }, 'Take back'))))],
    h('div', {}, h('button', { onclick: () => dialog(null, true) }, 'Invite'), who.serverAdmin && h('button', { onclick: () => dialog(null) }, 'Add member')));
}

// memberDialog invites someone (m null, invite), adds an existing user to the organization (m null; server admins) or
// changes what a member may do in it.
function memberDialog(m, org, mods, boards, groups, users, fill, invite) {
  // A new member sees everything and presses nothing, and sees the shared dashboards, as a new user does.
  const perms = permissionFields(m?.modules ? m : { modules: ['*'], actions: [], dashboards: { '*': 'view' } }, mods, boards, m?.name);
  const name = h('input', { value: m?.name || '', required: true, maxlength: 64, list: 'org-users', autocomplete: 'off', autocapitalize: 'none', disabled: !!m });
  const known = h('datalist', { id: 'org-users' }, users.filter(u => !m).map(u => h('option', { value: u.name })));
  const groupBox = picker('Groups', 'Their permissions add to this member’s.', groups.map(g => g.name), m?.groups || []);
  const admin = check(`Administrator of ${org.name}`, m?.admin, () => { perms.hide(admin.firstChild.checked); groupBox.el.hidden = admin.firstChild.checked || !groups.length; });
  perms.hide(!!m?.admin);
  groupBox.el.hidden ||= !!m?.admin;
  const d = modal(m ? `${m.name} in ${org.name}` : invite ? `Invite to ${org.name}` : `Add a member to ${org.name}`, h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const body = { admin: admin.firstChild.checked, groups: groupBox.read(), ...perms.read() };
      const call = invite ? () => api('/org/invites', { method: 'POST', body: { user: name.value.trim(), ...body } })
        : () => api('/org/members/' + encodeURIComponent(name.value.trim()), { method: 'PUT', body });
      if (await attempt(call, invite ? 'Invited' : 'Saved') === undefined) return;
      d.close();
      fill();
    },
  }, field('User', name, m ? '' : invite ? 'Their user name (an email address, for accounts single sign-on names by email). They’re a member once ' +
    'they accept, under Your account; it says the same whether or not the name exists.' : 'An existing user, added at once. The server’s administrators make new ones.'), known,
  admin, h('p', { class: 'hint' }, 'Administrators of an organization manage its sources, agents, groups, tokens, recording rules and members.'),
  groupBox.el, ...perms.els,
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
}

// userLimitsDialog sets a user's own limits, shown with what they use.
export async function userLimitsDialog(user) {
  const { limits, usage } = await api(`/users/${encodeURIComponent(user)}/limits`);
  const lim = limitsFields(limits, usage, true);
  const d = modal(`Limits of ${user}`, h('form', {
    onsubmit: async e => {
      e.preventDefault();
      if (await attempt(() => api(`/users/${encodeURIComponent(user)}/limits`, { method: 'PUT', body: lim.read() }), 'Limits saved') !== undefined) d.close();
    },
  }, h('p', { class: 'hint' }, 'What this user may push and query, and how many dashboards they may own. Empty or 0 is no limit; their organization’s limits apply too.'),
  ...lim.els, buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
}
