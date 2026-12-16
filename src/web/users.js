// Settings sections for users, groups and their permissions, signed-in devices and the login options (passwords,
// single sign-on, a logging-in proxy). app.js imports this file late, as it does backups.js; each section gets fill()
// to redraw Settings after a change.
import { h, api, attempt, modal, buttons, field, cancel, provLocked, provBadge } from '/static/app.js';

const badge = text => h('span', { class: 'badge' }, text);
const count = (list, what) => list.includes('*') ? `all ${what}s` : `${list.length} ${what}${list.length === 1 ? '' : 's'}`;
const summary = p => `${count(p.modules || [], 'module')} · ${count(p.actions || [], 'action')}`;

const remover = fill => async (what, name) => {
  if (confirm(`Remove the ${what} ${name}?`) && await attempt(() => api(`/${what}s/` + encodeURIComponent(name), { method: 'DELETE' })) !== undefined) fill();
};

// usersSection is the server's users, and the groups of the organization Settings is in. With organizations on
// (orgsOn), the permissions a user's dialog edits are organization 1's; Members (orgs.js) has every organization's.
export async function usersSection(fill, orgsOn) {
  const [list, groups, perms, boards] = await Promise.all([api('/users'), api('/groups'), api('/permissions'), api('/dashboards')]);
  const mods = perms.modules || {};
  const remove = remover(fill);
  const limits = async name => (await import('/static/orgs.js')).userLimitsDialog(name);
  return h('section', {}, h('h3', {}, 'Users'),
    h('p', { class: 'hint' }, 'Who can log in, and what each one may see and do. Their groups add to that.'),
    h('ul', { class: 'list' }, list.map(u => h('li', {},
      h('span', {}, u.name, u.admin ? badge('Admin')
        : [u.edit && badge('Creates dashboards'), ' ', h('small', {}, summary(u) + (u.groups?.length ? ' · ' + u.groups.join(', ') : ''))],
      !u.password && badge('single sign-on only'), u.twoFactor && badge('two-factor'), provBadge(u)),
      h('button', { onclick: () => userDialog(u, mods, boards, groups, fill, orgsOn), disabled: provLocked(u) }, 'Edit'),
      h('button', { onclick: () => limits(u.name), disabled: provLocked(u) }, 'Limits'),
      h('button', { onclick: () => remove('user', u.name), disabled: provLocked(u) }, 'Remove')))),
    h('div', {}, h('button', { onclick: () => userDialog(null, mods, boards, groups, fill, orgsOn) }, 'Add user')),
    groupsPart(groups, mods, boards, list, fill));
}

// groupsSection is the groups alone, for an organization's admins, who don't manage the server's users.
export async function groupsSection(fill) {
  const [list, groups, perms, boards] = await Promise.all([api('/users'), api('/groups'), api('/permissions'), api('/dashboards')]);
  return h('section', {}, groupsPart(groups, perms.modules || {}, boards, list, fill));
}

function groupsPart(groups, mods, boards, list, fill) {
  const remove = remover(fill);
  return [
    h('h3', {}, 'Groups'),
    h('p', { class: 'hint' }, 'Permissions given to several users at once. Single sign-on and a logging-in proxy can put users in groups.'),
    h('ul', { class: 'list' }, groups.map(g => h('li', {},
      h('span', {}, g.name, g.edit && badge('Creates dashboards'), ' ', h('small', {}, `${summary(g)} · ${g.members.length} member${g.members.length === 1 ? '' : 's'}`), provBadge(g)),
      h('button', { onclick: () => groupDialog(g, mods, boards, list, fill), disabled: provLocked(g) }, 'Edit'),
      h('button', { onclick: () => remove('group', g.name), disabled: provLocked(g) }, 'Remove')))),
    h('div', {}, h('button', { onclick: () => groupDialog(null, mods, boards, list, fill) }, 'Add group'))];
}

const on = l => l.firstChild.checked;
const val = l => l.firstChild.value;
const check = (text, checked, value, onchange) => h('label', { class: 'check' }, h('input', { type: 'checkbox', checked, value, onchange }), text);

// permissionFields are the inputs for what a user or group p may do: create dashboards, dashboards, modules and actions.
// mods is GET /api/permissions' modules, boards GET /api/dashboards; owner is the user's name, whose own dashboards
// aren't listed. read() returns them for the API; hide(true) hides them all (for an admin).
export function permissionFields(p, mods, boards, owner) {
  const um = p.modules || [], ua = p.actions || [], ud = p.dashboards || {};
  const c = (text, checked, value) => check(text, checked, value, () => show());
  const edit = c('Can create their own dashboards', p.edit);
  const access = (key, label, none) => field(label, h('select', { name: key },
    [['', none], ['view', 'Can view'], ['edit', 'Can view and change']].map(([v, t]) => h('option', { value: v, selected: (ud[key] || '') === v }, t))));
  const boardBox = h('fieldset', {}, h('legend', {}, 'Dashboards'),
    h('p', { class: 'hint' }, 'Which dashboards they see. Shared dashboards are those made by an admin; their own dashboards they can always change.'),
    access('*', 'All shared dashboards', 'None'),
    boards.filter(b => !b.owner || b.owner !== owner).map(b =>
      access(b.slug, b.name + (b.owner ? ` (${b.owner}'s)` : ''), b.owner ? 'No access' : 'As for all shared dashboards')));
  const allMods = c('All modules', um.includes('*'));
  const modRows = Object.entries(mods).map(([id, m]) => c(m.name || id, um.includes(id), id));
  const allActs = c('All actions', ua.includes('*'));
  const actRows = Object.entries(mods).flatMap(([id, m]) => (m.actions || []).filter(a => !a.hidden).map(a => Object.assign(
    c(`${m.name || id}: ${a.label || a.name}`, ua.includes(`${id}/${a.name}`) || ua.includes(id + '/*'), `${id}/${a.name}`), { mod: id })));
  const noActs = h('p', { class: 'hint' }, 'None of these modules has actions.');
  const modBox = h('fieldset', {}, h('legend', {}, 'Modules'), h('p', { class: 'hint' }, 'Whose widgets they see.'), allMods, modRows);
  const actBox = h('fieldset', {}, h('legend', {}, 'Actions'), h('p', { class: 'hint' }, 'Buttons they may press, such as turning a PC on.'),
    allActs, actRows, noActs);
  const allowed = () => new Set(on(allMods) ? Object.keys(mods) : modRows.filter(on).map(val));
  let hidden = false;
  const show = () => {
    for (const el of [edit, boardBox, modBox, actBox]) el.hidden = hidden;
    for (const l of modRows) l.hidden = on(allMods);
    const ok = allowed();
    for (const l of actRows) l.hidden = on(allActs) || !ok.has(l.mod);
    noActs.hidden = on(allActs) || actRows.some(l => !l.hidden);
  };
  show();
  // Entries not listed here (a module not known right now, say an agent that is offline, or a hidden action) are kept as they are.
  const unknown = v => {
    const [id, act] = v.split('/');
    return v !== '*' && (!Object.hasOwn(mods, id) || !!mods[id].actions?.some(a => a.hidden && a.name === act));
  };
  return {
    els: [edit, boardBox, modBox, actBox],
    hide: v => { hidden = v; show(); },
    read: () => {
      const ok = allowed();
      return {
        edit: on(edit),
        dashboards: Object.fromEntries([...boardBox.querySelectorAll('select')].filter(s => s.value).map(s => [s.name, s.value])),
        modules: on(allMods) ? ['*'] : [...modRows.filter(on).map(val), ...um.filter(unknown)],
        actions: on(allActs) ? ['*'] : [...actRows.filter(l => on(l) && ok.has(l.mod)).map(val), ...ua.filter(unknown)],
      };
    },
  };
}

// picker is a fieldset of checkboxes, one per name; read() returns those ticked.
export function picker(legend, hint, names, picked) {
  const rows = names.map(n => check(n, picked.includes(n), n));
  return { el: h('fieldset', { hidden: !names.length }, h('legend', {}, legend), h('p', { class: 'hint' }, hint), rows), read: () => rows.filter(on).map(val) };
}

// userDialog adds (u null) or edits a user.
function userDialog(u, mods, boards, groups, fill, orgsOn) {
  // A new user sees everything and presses nothing, and sees the shared dashboards.
  const perms = permissionFields(u || { modules: ['*'], actions: [], dashboards: { '*': 'view' } }, mods, boards, u?.name);
  const name = h('input', { value: u?.name || '', required: true, maxlength: 64, autocomplete: 'off', autocapitalize: 'none', disabled: !!u });
  const pw = h('input', { type: 'password', autocomplete: 'new-password', minlength: 8 });
  const admin = check('Administrator', u?.admin, undefined, () => { perms.hide(on(admin)); groupBox.el.hidden = on(admin) || !groups.length; });
  const groupBox = picker('Groups', 'Their permissions add to this user’s. Single sign-on replaces them at each login when the provider sends groups.',
    groups.map(g => g.name), u?.groups || []);
  perms.hide(on(admin));
  groupBox.el.hidden ||= on(admin);
  // Single sign-on logs into an account with a password only once it's linked (oidc.go ssoAccount).
  const sso = async link => {
    if (await attempt(() => api(`/users/${encodeURIComponent(u.name)}/sso`, { method: 'PUT', body: { link } }), link ? 'Its next single sign-on links it' : 'Unlinked') === undefined) return;
    d.close();
    fill();
  };
  const ssoRow = u && h('p', { class: 'hint' }, 'Single sign-on: ', { linked: 'linked. ', next: 'its next login links it. ', '': u.password ? 'not linked (it has a password, so it must be linked first). ' : 'its first login links it. ' }[u.sso || ''],
    u.sso !== 'next' && h('button', { type: 'button', onclick: () => sso(true) }, u.sso ? 'Link again' : 'Let its next login link it'), ' ',
    u.sso && h('button', { type: 'button', onclick: () => sso(false) }, 'Unlink'));
  // Two-factor login (totp.go): required of this user, and an admin's reset for a lost phone.
  const req2fa = check('Must use two-factor login', u?.require2fa);
  const reset2fa = async () => {
    if (!confirm(`Turn off two-factor login for ${u.name}? They log in with only their password until they set it up again (at once, if it's required).`)) return;
    if (await attempt(() => api(`/users/${encodeURIComponent(u.name)}/2fa`, { method: 'DELETE' }), 'Two-factor login reset') === undefined) return;
    d.close();
    fill();
  };
  const twoRow = u?.twoFactor && h('p', { class: 'hint' }, 'Two-factor login is on. ', h('button', { type: 'button', onclick: reset2fa }, 'Reset it'));
  const d = modal(u ? `Edit ${u.name}` : 'Add user', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const body = { password: pw.value, admin: on(admin), groups: groupBox.read(), require2fa: on(req2fa), ...perms.read() };
      if (await attempt(() => api('/users/' + encodeURIComponent(name.value.trim()), { method: 'PUT', body }), 'Saved') === undefined) return;
      d.close();
      fill();
    },
  }, field('Username', name), field('Password', pw, u ? 'Leave empty to keep it.' : 'At least 8 characters. Leave empty for a user who only logs in with single sign-on.'), ssoRow,
  req2fa, twoRow,
  admin, orgsOn && h('p', { class: 'hint' }, 'Administrators manage the whole server and every organization. The groups and permissions below are in organization 1; Members sets them in the others.'),
  groupBox.el, ...perms.els,
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
}

// groupDialog adds (g null) or edits a group and its members. users is GET /api/users.
function groupDialog(g, mods, boards, users, fill) {
  const perms = permissionFields(g || { modules: [], actions: [], dashboards: {} }, mods, boards);
  const name = h('input', { value: g?.name || '', required: true, maxlength: 64, autocomplete: 'off', autocapitalize: 'none', disabled: !!g });
  const members = picker('Members', 'Admins can do everything anyway.', users.filter(u => !u.admin).map(u => u.name), g?.members || []);
  const d = modal(g ? `Edit group ${g.name}` : 'Add group', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const body = { members: members.read(), ...perms.read() };
      if (await attempt(() => api('/groups/' + encodeURIComponent(name.value.trim()), { method: 'PUT', body }), 'Saved') === undefined) return;
      d.close();
      fill();
    },
  }, field('Name', name, 'Lowercase. With single sign-on, a provider group of the same name puts users in it, unless the group map says otherwise.'),
  members.el, ...perms.els,
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
}

export async function loginsSection(fill) {
  const list = await api('/logins');
  const remove = async l => {
    if (l.current && !confirm('Remove this device? You will be logged out here.')) return;
    if (await attempt(() => api('/logins/' + l.id, { method: 'DELETE' })) !== undefined) fill();
  };
  return h('section', {}, h('h3', {}, 'Signed-in devices'),
    h('p', { class: 'hint' }, 'Browsers that are logged in. Remove one to log it out.'),
    h('ul', { class: 'list' }, list.map(l => h('li', {},
      h('span', {}, l.user, l.expires === 0 && badge('automatic login'), l.via && badge(l.via), l.current && badge('this device'), ' ',
        h('small', {}, `${l.device || 'Unknown device'} · since ${new Date(l.created * 1000).toLocaleString()}`)),
      h('button', { onclick: () => remove(l) }, 'Remove')))));
}

export async function loginSection(fill) {
  const s = await api('/login-settings');
  const o = s.oidc || {}, p = s.proxy || {};
  const box = type => (checked, text) => h('label', { class: 'check' }, h('input', { type, checked }), text);
  const input = (value, attrs = {}) => h('input', { value: value || '', autocomplete: 'off', spellcheck: false, ...attrs });
  const off = h('input', { type: 'checkbox', checked: s.disabled, disabled: !s.onlyAdmin && !s.disabled });
  const auto = h('input', { type: 'checkbox', checked: s.autoLogin });
  const adminPw = box('checkbox')(s.adminPasswordsOnly, 'Only administrators log in with a password');
  const create = box('checkbox')(s.createUsers, 'Make an account on first login, with only its groups’ permissions');
  const publicUrl = input(s.publicUrl, { placeholder: 'https://dash.example.com' });
  const sso = box('checkbox')(o.enabled, 'Single sign-on with OpenID Connect');
  const issuer = input(o.issuer, { placeholder: 'https://auth.example.com/application/o/unidash/' });
  const clientId = input(o.clientId);
  const secret = h('input', { type: 'password', autocomplete: 'new-password', placeholder: s.hasSecret ? 'Saved; leave empty to keep it' : '' });
  const scopes = input(o.scopes, { placeholder: 'openid profile email' });
  const userClaim = input(o.userClaim, { placeholder: 'preferred_username, else email' });
  const groupsClaim = input(o.groupsClaim, { placeholder: 'groups' });
  const label = input(o.label, { placeholder: 'Log in with single sign-on', maxlength: 100 });
  const header = input(p.header, { placeholder: 'Remote-User' });
  const groupsHeader = input(p.groupsHeader, { placeholder: 'Remote-Groups' });
  const trusted = input((p.trusted || []).join(', '), { placeholder: '127.0.0.1, 172.18.0.0/16' });
  const groupMap = h('textarea', { rows: 3, spellcheck: false, placeholder: 'unidash-admins = ops\n7f3c…-…-… = family',
    value: Object.entries(s.groupMap || {}).map(([k, v]) => `${k} = ${v}`).join('\n') });
  const list = v => v.split(/[\s,]+/).filter(Boolean);
  const req2fa = h('select', {}, [['', 'Nobody'], ['admins', 'Administrators'], ['all', 'Everyone']].map(([v, t]) => h('option', { value: v, selected: (s.require2fa || '') === v }, t)));
  const grace = h('input', { type: 'number', min: 0, max: 365, value: s.grace2faDays || 0 });
  return h('section', {}, h('h3', {}, 'Login'),
    h('form', {
      'data-setting': 'login',
      onsubmit: async e => {
        e.preventDefault();
        const ask = off.checked && !s.disabled ? 'Turn off login? Anyone who can reach this server gets full admin control.'
          : !off.checked && s.disabled ? 'Turn login back on? Everyone, you too, then needs a password.' : '';
        if (ask && !confirm(ask)) return;
        const body = {
          disabled: off.checked, autoLogin: auto.checked, adminPasswordsOnly: on(adminPw), createUsers: on(create), publicUrl: publicUrl.value.trim(),
          require2fa: req2fa.value, grace2faDays: +grace.value || 0,
          oidc: { enabled: on(sso), issuer: issuer.value.trim(), clientId: clientId.value.trim(), clientSecret: secret.value, scopes: scopes.value.trim(),
            userClaim: userClaim.value.trim(), groupsClaim: groupsClaim.value.trim(), label: label.value.trim() },
          proxy: { header: header.value.trim(), groupsHeader: groupsHeader.value.trim(), trusted: list(trusted.value) },
          groupMap: Object.fromEntries(groupMap.value.split('\n').map(l => l.split('=').map(x => x.trim())).filter(([k, v]) => k && v)),
        };
        if (await attempt(() => api('/login-settings', { method: 'PUT', body }), 'Login settings saved') !== undefined) fill();
      },
    },
    h('label', { class: 'check' }, off, 'Turn off login'),
    !s.onlyAdmin && h('p', { class: 'hint' }, s.disabled
      ? 'Not in effect: there are other users. Untick it, or remove the other users.'
      : 'Only possible while admin is the only user.'),
    h('p', { class: 'warn' }, "Anyone who can reach this server gets full admin control, including shutting machines down. " +
      "Only use it on a home network that can't be reached from the internet. It stops working as soon as another user exists."),
    h('label', { class: 'check' }, auto, 'Allow automatic login on devices'),
    h('p', { class: 'warn' }, 'For local setups only. Such a device stays logged in until it is removed under Signed-in devices, ' +
      "and anyone using it has that user's access."),
    field('Public address', publicUrl, 'The address people open UniDash at. Empty: taken from each request (or from a trusted proxy).'),
    h('fieldset', {}, h('legend', {}, 'Two-factor login'),
      h('p', { class: 'hint' }, 'A code from an authenticator app after the password. Anyone can turn it on under Your account; here you can require it. Single sign-on and a logging-in proxy leave it to their provider; API tokens are unaffected.'),
      field('Required of', req2fa, 'Those without it set it up at their next login. Organizations can require it of their own members too.'),
      field('Days they may put it off', grace, 'From their first login after it’s required. 0: they must set it up at once.')),
    h('fieldset', {}, h('legend', {}, 'Single sign-on'),
      sso,
      h('p', { class: 'hint' }, 'Register UniDash at your provider (Authentik, Keycloak, Google, Microsoft Entra…) as a web app with this redirect URI: ',
        h('code', {}, s.callback)),
      field('Issuer', issuer, 'The provider’s address; its /.well-known/openid-configuration is read from there.'),
      field('Client ID', clientId), field('Client secret', secret, 'Kept on the server only, in its state file.'),
      field('Scopes', scopes), field('User name claim', userClaim), field('Groups claim', groupsClaim), field('Button label', label)),
    h('fieldset', {}, h('legend', {}, 'Logging in through a proxy'),
      h('p', { class: 'hint' }, 'For a reverse proxy that logs people in itself (Authelia, Authentik’s outpost, oauth2-proxy) and passes the user name in a header.'),
      field('User header', header), field('Groups header', groupsHeader, 'Comma-separated. When set, the user’s groups follow it on every request.'),
      field('Trusted proxy addresses', trusted, 'Addresses or CIDRs. Only requests coming straight from these are believed.')),
    field('Group map', groupMap, 'One "provider group = UniDash group" per line. Empty: groups with the same names.'),
    create, adminPw,
    h('p', { class: 'hint' }, 'With passwords for administrators only, everyone else logs in with single sign-on or through the proxy.'),
    buttons(h('button', { class: 'primary' }, 'Save login settings'))));
}
