// Settings sections for users and their permissions, signed-in devices and the login options.
// app.js imports this file late, as it does backups.js; each section gets fill() to redraw Settings after a change.
import { h, api, attempt, modal, buttons, field, cancel } from '/static/app.js';

const badge = text => h('span', { class: 'badge' }, text);
const count = (list, what) => list.includes('*') ? `all ${what}s` : `${list.length} ${what}${list.length === 1 ? '' : 's'}`;

export async function usersSection(fill) {
  const [list, perms, boards] = await Promise.all([api('/users'), api('/permissions'), api('/dashboards')]);
  const mods = perms.modules || {};
  const remove = async u => {
    if (confirm(`Remove the user ${u.name}?`) && await attempt(() => api('/users/' + encodeURIComponent(u.name), { method: 'DELETE' })) !== undefined) fill();
  };
  return h('section', {}, h('h3', {}, 'Users'),
    h('p', { class: 'hint' }, 'Who can log in, and what each one may see and do.'),
    h('ul', { class: 'list' }, list.map(u => h('li', {},
      h('span', {}, u.name, u.admin ? badge('Admin')
        : [u.edit && badge('Creates dashboards'), ' ', h('small', {}, `${count(u.modules || [], 'module')} · ${count(u.actions || [], 'action')}`)]),
      h('button', { onclick: () => userDialog(u, mods, boards, fill) }, 'Edit'),
      h('button', { onclick: () => remove(u) }, 'Remove')))),
    h('div', {}, h('button', { onclick: () => userDialog(null, mods, boards, fill) }, 'Add user')));
}

// userDialog adds (u null) or edits a user. mods is GET /api/permissions' modules, boards GET /api/dashboards.
function userDialog(u, mods, boards, fill) {
  const um = u ? u.modules || [] : ['*'], ua = u?.actions || []; // a new user sees everything and presses nothing
  const on = l => l.firstChild.checked;
  const val = l => l.firstChild.value;
  const check = (text, checked, value) => h('label', { class: 'check' }, h('input', { type: 'checkbox', checked, value, onchange: () => show() }), text);
  const name = h('input', { value: u?.name || '', required: true, maxlength: 64, autocomplete: 'off', autocapitalize: 'none', disabled: !!u });
  const pw = h('input', { type: 'password', autocomplete: 'new-password', required: !u, minlength: 8 });
  const admin = check('Administrator', u?.admin), edit = check('Can create their own dashboards', u?.edit);
  const ud = u?.dashboards || { '*': 'view' }; // a new user sees the shared dashboards
  const access = (key, label, none) => field(label, h('select', { name: key },
    [['', none], ['view', 'Can view'], ['edit', 'Can view and change']].map(([v, t]) => h('option', { value: v, selected: (ud[key] || '') === v }, t))));
  const allBoards = access('*', 'All shared dashboards', 'None');
  const boardRows = boards.filter(b => !b.owner || b.owner !== u?.name).map(b =>
    access(b.slug, b.name + (b.owner ? ` (${b.owner}'s)` : ''), b.owner ? 'No access' : 'As for all shared dashboards'));
  const boardBox = h('fieldset', {}, h('legend', {}, 'Dashboards'),
    h('p', { class: 'hint' }, 'Which dashboards this user sees. Shared dashboards are those made by an admin; their own dashboards they can always change.'),
    allBoards, boardRows);
  const allMods = check('All modules', um.includes('*'));
  const modRows = Object.entries(mods).map(([id, m]) => check(m.name || id, um.includes(id), id));
  const allActs = check('All actions', ua.includes('*'));
  const actRows = Object.entries(mods).flatMap(([id, m]) => (m.actions || []).filter(a => !a.hidden).map(a => Object.assign(
    check(`${m.name || id}: ${a.label || a.name}`, ua.includes(`${id}/${a.name}`) || ua.includes(id + '/*'), `${id}/${a.name}`), { mod: id })));
  const noActs = h('p', { class: 'hint' }, 'None of these modules has actions.');
  const modBox = h('fieldset', {}, h('legend', {}, 'Modules'), h('p', { class: 'hint' }, 'Whose widgets this user sees.'), allMods, modRows);
  const actBox = h('fieldset', {}, h('legend', {}, 'Actions'), h('p', { class: 'hint' }, 'Buttons this user may press, such as turning a PC on.'),
    allActs, actRows, noActs);
  const allowed = () => new Set(on(allMods) ? Object.keys(mods) : modRows.filter(on).map(val));
  const show = () => {
    for (const el of [edit, boardBox, modBox, actBox]) el.hidden = on(admin); // an admin can do everything
    for (const l of modRows) l.hidden = on(allMods);
    const ok = allowed();
    for (const l of actRows) l.hidden = on(allActs) || !ok.has(l.mod);
    noActs.hidden = on(allActs) || actRows.some(l => !l.hidden);
  };
  show();
  // Entries the dialog doesn't list (a module not known right now, say an agent that is offline, or a hidden action) are kept as they are.
  const unknown = v => {
    const [id, act] = v.split('/');
    return v !== '*' && (!Object.hasOwn(mods, id) || !!mods[id].actions?.some(a => a.hidden && a.name === act));
  };
  const d = modal(u ? `Edit ${u.name}` : 'Add user', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const ok = allowed();
      const body = {
        password: pw.value, admin: on(admin), edit: on(edit),
        dashboards: Object.fromEntries([...boardBox.querySelectorAll('select')].filter(s => s.value).map(s => [s.name, s.value])),
        modules: on(allMods) ? ['*'] : [...modRows.filter(on).map(val), ...um.filter(unknown)],
        actions: on(allActs) ? ['*'] : [...actRows.filter(l => on(l) && ok.has(l.mod)).map(val), ...ua.filter(unknown)],
      };
      if (await attempt(() => api('/users/' + encodeURIComponent(name.value.trim()), { method: 'PUT', body }), 'Saved') === undefined) return;
      d.close();
      fill();
    },
  }, field('Username', name), field('Password', pw, u ? 'Leave empty to keep it.' : 'At least 8 characters'), admin, edit, boardBox, modBox, actBox,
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
      h('span', {}, l.user, l.expires === 0 && badge('automatic login'), l.current && badge('this device'), ' ',
        h('small', {}, `${l.device || 'Unknown device'} · since ${new Date(l.created * 1000).toLocaleString()}`)),
      h('button', { onclick: () => remove(l) }, 'Remove')))));
}

export async function loginSection(fill) {
  const s = await api('/login-settings');
  const off = h('input', { type: 'checkbox', checked: s.disabled, disabled: !s.onlyAdmin && !s.disabled });
  const auto = h('input', { type: 'checkbox', checked: s.autoLogin });
  return h('section', {}, h('h3', {}, 'Login'),
    h('form', {
      onsubmit: async e => {
        e.preventDefault();
        const ask = off.checked && !s.disabled ? 'Turn off login? Anyone who can reach this server gets full admin control.'
          : !off.checked && s.disabled ? 'Turn login back on? Everyone, you too, then needs a password.' : '';
        if (ask && !confirm(ask)) return;
        const body = { disabled: off.checked, autoLogin: auto.checked };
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
    buttons(h('button', { class: 'primary' }, 'Save login settings'))));
}
